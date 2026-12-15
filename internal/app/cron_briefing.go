package app

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"

	"github.com/allthingscode/gobot/internal/bot"
	"github.com/allthingscode/gobot/internal/cron"
)

func isMorningBriefingJob(jobID string) bool {
	return strings.EqualFold(strings.TrimSpace(jobID), morningBriefingJobID)
}

func shouldRetryMorningBriefingAfterError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "auth_expired") ||
		strings.Contains(msg, "invalid_grant") ||
		strings.Contains(msg, "run gobot reauth") {
		return false
	}
	return true
}

func (cd *CronDispatcher) handleMorningBriefingDispatchFailure(ctx context.Context, p cron.Payload, recipient, sessionKey string, err error) {
	cd.retryMu.Lock()
	serviceCtx, closed := cd.retryContext, cd.retryClosed
	cd.retryMu.Unlock()
	if closed {
		return
	}
	if serviceCtx == nil {
		serviceCtx = ctx
	}
	if serviceCtx.Err() != nil {
		return
	}
	noticeCtx, cancel := context.WithTimeout(serviceCtx, 30*time.Second)
	defer cancel()
	cd.sendFailureEmail(noticeCtx, p, recipient, buildCronFailureEmailBody(p, sessionKey, err))
	if isMorningBriefingJob(p.ID) && shouldRetryMorningBriefingAfterError(err) {
		delays := cd.retryDelays
		if delays == nil {
			delays = []time.Duration{30 * time.Minute, 90 * time.Minute}
		}
		cd.startRetry(func(serviceCtx context.Context) {
			cd.retryMorningBriefing(serviceCtx, p, recipient, delays)
		})
	}
}

func (cd *CronDispatcher) enforceMorningBriefingGuards(sessionKey, response string) error {
	if err := validateMorningBriefingResponse(response); err != nil {
		return err
	}
	ok, err := cd.verifySearchToolProvenance(sessionKey)
	if err != nil {
		return fmt.Errorf("provenance check failed: %w", err)
	}
	if !ok {
		return fmt.Errorf("provenance check failed: no live search tool usage found in session transcript")
	}
	return nil
}

func validateMorningBriefingResponse(response string) error {
	body := strings.TrimSpace(response)
	if body == "" {
		return fmt.Errorf("empty response")
	}
	if strings.Contains(body, "Daily Briefing Status: Partial/Unavailable") {
		return fmt.Errorf("response reports partial or unavailable briefing status")
	}
	if strings.Contains(body, "TOOL_ERROR") {
		return fmt.Errorf("response contains TOOL_ERROR marker")
	}
	// Require at least one source attribution (partial briefs may have fewer sections).
	if strings.Count(body, "[Sources:") < 1 {
		return fmt.Errorf("no source attributions found")
	}
	// Require at least one published date.
	dateRe := regexp.MustCompile(`\b20\d{2}-\d{2}-\d{2}\b`)
	if len(dateRe.FindAllString(body, -1)) < 1 {
		return fmt.Errorf("no published dates in output")
	}
	return nil
}

func (cd *CronDispatcher) retryMorningBriefing(serviceCtx context.Context, p cron.Payload, recipient string, delays []time.Duration) {
	startedAt := time.Now()
	msg := cd.buildEmailDispatchMessage(p)
	for i, delay := range delays {
		slog.Info("cron: morning briefing retry scheduled", "attempt", i+1, "delay", delay)
		if !waitUntilRetryDelay(serviceCtx.Done(), startedAt, delay) {
			slog.Info("cron: morning briefing retry cancelled (shutdown)")
			return
		}

		select {
		case <-serviceCtx.Done():
			slog.Info("cron: morning briefing retry cancelled before attempt", "attempt", i+1)
			return
		default:
		}

		if !cd.attemptMorningBriefingRetry(serviceCtx, p, recipient, msg, i+1) {
			return
		}
	}
}

func (cd *CronDispatcher) attemptMorningBriefingRetry(serviceCtx context.Context, p cron.Payload, recipient, msg string, attempt int) bool {
	ctx, cancel := context.WithTimeout(serviceCtx, 20*time.Minute)
	retryKey := fmt.Sprintf("%s%s:email:%s:retry%d", bot.SessionPrefixCron, morningBriefingJobID, recipient, attempt)

	slog.Info("cron: retrying morning briefing", "session", retryKey, "attempt", attempt)
	response, err := cd.retryDispatch(ctx, retryKey, msg)
	if serviceCtx.Err() != nil {
		cancel()
		return false
	}
	if err != nil {
		cancel()
		slog.Error("cron: morning briefing retry failed", "err", err, "attempt", attempt)
		cd.sendRetryFailureEmail(serviceCtx, p, recipient, retryKey, err)
		return true
	}
	if err := cd.retryEnforceGuards(retryKey, response); err != nil {
		cancel()
		slog.Error("cron: morning briefing retry failed validation", "err", err, "attempt", attempt)
		cd.sendRetryFailureEmail(serviceCtx, p, recipient, retryKey, err)
		return true
	}
	if serviceCtx.Err() != nil {
		cancel()
		return false
	}
	if response != "" {
		if err := cd.sendEmailResponse(ctx, p, recipient, response); err != nil {
			cancel()
			slog.Error("cron: morning briefing retry delivery failed", "attempt", attempt, "err", err)
			cd.sendRetryFailureEmail(serviceCtx, p, recipient, retryKey, err)
			return false
		}
		slog.Info("cron: morning briefing retry email delivered", "attempt", attempt)
	}
	cancel()
	return false
}

func waitUntilRetryDelay(shutdown <-chan struct{}, startedAt time.Time, targetDelay time.Duration) bool {
	wait := time.Until(startedAt.Add(targetDelay))
	if wait <= 0 {
		return true
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-shutdown:
		return false
	}
}

func (cd *CronDispatcher) retryDispatch(ctx context.Context, retryKey, msg string) (string, error) {
	if cd.dispatchHook != nil {
		return cd.dispatchHook(ctx, retryKey, msg)
	}
	response, err := cd.mgr.Dispatch(ctx, retryKey, "", msg)
	if err != nil {
		return "", fmt.Errorf("retry dispatch: %w", err)
	}
	return response, nil
}

func (cd *CronDispatcher) retryEnforceGuards(retryKey, response string) error {
	if cd.guardHook != nil {
		return cd.guardHook(retryKey, response)
	}
	return cd.enforceMorningBriefingGuards(retryKey, response)
}

func (cd *CronDispatcher) sendRetryFailureEmail(serviceCtx context.Context, p cron.Payload, recipient, retryKey string, err error) {
	if serviceCtx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(serviceCtx, 30*time.Second)
	defer cancel()
	cd.sendFailureEmail(ctx, p, recipient, buildCronFailureEmailBody(p, retryKey, fmt.Errorf("retry also failed: %w", err)))
}
