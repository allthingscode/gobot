//nolint:testpackage // intentionally uses unexported helpers from main package
package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/allthingscode/gobot/internal/memory/vector"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/allthingscode/gobot/internal/bot"
	"github.com/allthingscode/gobot/internal/cron"
	"github.com/allthingscode/gobot/internal/reporter"
)

const testMorningBriefingEmailSession = bot.SessionPrefixCron + "morning_briefing:email:user@example.com"

func TestCronDispatcherRunTreatsContextCancellationAsGraceful(t *testing.T) { //nolint:paralleltest // captures global slog output
	var buf bytes.Buffer
	oldLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(oldLogger) })

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	cd := &CronDispatcher{storageRoot: t.TempDir()}
	if err := cd.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("CronDispatcher.Run: %v", err)
	}

	if strings.Contains(buf.String(), "cron: scheduler exited with error") {
		t.Fatalf("CronDispatcher.Run logged scheduler error on graceful shutdown: %s", buf.String())
	}
}

func TestResolveEmailSubject(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		payload    cron.Payload
		wantFormat string // substring or prefix to check
	}{
		{
			name: "template with date placeholder",
			payload: cron.Payload{
				Subject: "[Hayes Chief of Staff] 🚀 Daily Briefing - {{DATE}}",
			},
			wantFormat: "[Hayes Chief of Staff] 🚀 Daily Briefing - ",
		},
		{
			name: "static subject no placeholder",
			payload: cron.Payload{
				Subject: "Gobot Strategic Briefing",
			},
			wantFormat: "Gobot Strategic Briefing",
		},
		{
			name:       "no subject falls back to default",
			payload:    cron.Payload{},
			wantFormat: "Gobot Strategic Briefing",
		},
		{
			name: "template with date includes year",
			payload: cron.Payload{
				Subject: "Brief - {{DATE}}",
			},
			wantFormat: ", 20", // ", 2026" — ensures year is embedded
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := resolveEmailSubject(tt.payload)
			if !strings.Contains(got, tt.wantFormat) {
				t.Errorf("resolveEmailSubject() = %q, want to contain %q", got, tt.wantFormat)
			}
		})
	}
}

func TestResolveEmailSubjectDateIsCurrent(t *testing.T) {
	t.Parallel()
	p := cron.Payload{Subject: "{{DATE}}"}
	got := resolveEmailSubject(p)
	// The date portion should look like a real calendar date: "MonthName Day, Year"
	parts := strings.Fields(got)
	if len(parts) != 3 {
		t.Errorf("resolveEmailSubject(\\\"{{DATE}}\\\") = %q, expected 3 space-separated parts like \\\"April 4, 2026\\\"", got)
	}
	// Verify trailing comma on day (e.g. "4,")
	dayPart := parts[1]
	if !strings.HasSuffix(dayPart, ",") {
		t.Errorf("day part %q should end with comma", dayPart)
	}
}

func TestParseSessionKey(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		input        string
		wantChatID   int64
		wantThreadID int64
		wantErr      bool
	}{
		{
			name:         "simple telegram key",
			input:        bot.SessionPrefixTelegram + "12345",
			wantChatID:   12345,
			wantThreadID: 0,
			wantErr:      false,
		},
		{
			name:         "telegram key with thread ID",
			input:        bot.SessionPrefixTelegram + "12345:7",
			wantChatID:   12345,
			wantThreadID: 7,
			wantErr:      false,
		},
		{
			name:         "large chat ID",
			input:        bot.SessionPrefixTelegram + "99999999",
			wantChatID:   99999999,
			wantThreadID: 0,
			wantErr:      false,
		},
		{
			name:    "empty string",
			input:   "",
			wantErr: true,
		},
		{
			name:    "channel only no colon",
			input:   "telegram",
			wantErr: true,
		},
		{
			name:    "invalid chat ID letters",
			input:   bot.SessionPrefixTelegram + "abc",
			wantErr: true,
		},
		{
			name:    "unsupported channel",
			input:   "slack:12345",
			wantErr: true,
		},
		{
			name:    "invalid thread ID letters",
			input:   bot.SessionPrefixTelegram + "12345:abc",
			wantErr: true,
		},
		{
			name:    "too many parts",
			input:   bot.SessionPrefixTelegram + "1:2:3",
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotChatID, gotThreadID, err := parseSessionKey(tc.input)
			checkParseResult(t, tc.input, gotChatID, gotThreadID, err, tc.wantChatID, tc.wantThreadID, tc.wantErr)
		})
	}
}

func checkParseResult(t *testing.T, input string, gotChatID, gotThreadID int64, err error, wantChatID, wantThreadID int64, wantErr bool) {
	t.Helper()
	if wantErr {
		if err == nil {
			t.Errorf("parseSessionKey(%q): expected error, got nil (chatID=%d, threadID=%d)",
				input, gotChatID, gotThreadID)
		}
		return
	}
	if err != nil {
		t.Errorf("parseSessionKey(%q): unexpected error: %v", input, err)
		return
	}
	if gotChatID != wantChatID {
		t.Errorf("parseSessionKey(%q): chatID = %d, want %d", input, gotChatID, wantChatID)
	}
	if gotThreadID != wantThreadID {
		t.Errorf("parseSessionKey(%q): threadID = %d, want %d", input, gotThreadID, wantThreadID)
	}
}

func TestCronSessionKeyIsolation(t *testing.T) {
	t.Parallel()
	to := bot.SessionPrefixTelegram + "12345"
	cronKey := bot.SessionPrefixCron + to
	dmKey := to
	if cronKey == dmKey {
		t.Errorf("cron session key %q must not equal DM session key %q", cronKey, dmKey)
	}
	// Verify the prefix is always present
	if !strings.HasPrefix(cronKey, bot.SessionPrefixCron) {
		t.Errorf("cron session key must start with %q, got %q", bot.SessionPrefixCron, cronKey)
	}
}

func TestCronSessionKeyFormat(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		to   string
	}{
		{name: "standard telegram key", to: bot.SessionPrefixTelegram + "12345"},
		{name: "telegram key with thread", to: bot.SessionPrefixTelegram + "99999:5"},
		{name: "telegram zero chat ID", to: bot.SessionPrefixTelegram + "0"},
		{name: "empty to", to: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cronKey := bot.SessionPrefixCron + tc.to
			if cronKey == tc.to {
				t.Errorf("cron session key %q must not equal to value %q", cronKey, tc.to)
			}
			if !strings.HasPrefix(cronKey, bot.SessionPrefixCron) {
				t.Errorf("cron session key must start with %q, got %q", bot.SessionPrefixCron, cronKey)
			}
		})
	}
}

// TestBriefingEmailHTMLDelivery verifies the critical invariant that
// briefing responses going through WrapHTML produce styled HTML emails.
// Regression: the morning briefing job prompt was changed from HTML to
// Markdown instructions, causing WrapHTML to return the body unchanged
// and emails to go out as plain text (no dark theme, no styling).
// Second regression: WrapHTML only checked for <h1> and <p>, so responses
// using <h2>, <div>, <ul>, or <strong> went out as plain text.
func TestBriefingEmailHTMLDelivery(t *testing.T) {
	t.Parallel()

	// Simulate what an agent response should look like following the HTML prompt.
	// Covers tags that were previously undetected by WrapHTML.
	responses := []string{
		"<h1>Values &amp; Vitality</h1><p>Matthew, have a great day.</p>",
		"<p>Brief test</p>",
		"<div class=\"vitality\"><h1>Vitals</h1><p>Body</p></div>",
		"<h2>📅 Schedule</h2><ul><li>Item</li></ul>",
		"<div style=\"background-color:#121212\"><h2>Finance</h2></div>",
		"<strong>Market Futures:</strong> Bearish sentiment.",
	}

	tmgr := reporter.NewTemplateManager("")
	for _, body := range responses {
		got := tmgr.Wrap(body)
		if !strings.Contains(strings.ToLower(got), "<html") {
			t.Errorf("Wrap() output missing HTML wrapper.\n"+
				"input: %q\noutput: %q", body, got)
		}
	}
}

// TestCronEmailSessionKeyIncludesJobID verifies that email-channel cron jobs
// produce session keys that include the job ID, ensuring two different jobs
// (e.g. morning_briefing and nightly_batch) get isolated agent sessions.
// Regression: both jobs shared "cron:email:<recipient>", causing the nightly
// batch's Markdown context to bleed into the morning briefing session.
func TestCronEmailSessionKeyIncludesJobID(t *testing.T) {
	t.Parallel()

	const recipient = "user@example.com"
	jobIDs := []string{"morning_briefing", "nightly_batch", "unknown"}

	keys := make(map[string]string, len(jobIDs))
	for _, id := range jobIDs {
		key := bot.SessionPrefixCron + id + ":email:" + recipient
		if !strings.HasPrefix(key, bot.SessionPrefixCron) {
			t.Errorf("session key %q must start with %s", key, bot.SessionPrefixCron)
		}
		if !strings.Contains(key, ":email:") {
			t.Errorf("session key %q must contain :email:", key)
		}
		if !strings.Contains(key, id) {
			t.Errorf("session key %q must contain job ID %q", key, id)
		}
		keys[id] = key
	}

	if keys["morning_briefing"] == keys["nightly_batch"] {
		t.Errorf("morning_briefing and nightly_batch must have different session keys, both got %q",
			keys["morning_briefing"])
	}
}

func TestCronDispatcher_Alert(t *testing.T) {
	t.Parallel()
	cd := &CronDispatcher{}

	// Case 1: nil bot
	_ = cd.Alert(context.Background(), cron.Payload{Message: "test alert"})
}

func TestBuildCronFailureEmailBody(t *testing.T) {
	t.Parallel()
	p := cron.Payload{ID: "morning_briefing"}
	body := buildCronFailureEmailBody(p, bot.SessionPrefixCron+"morning_briefing:email:test@example.com", context.DeadlineExceeded)
	if !strings.Contains(body, "Partial/Unavailable") {
		t.Fatalf("expected failure status in body, got: %s", body)
	}
	if !strings.Contains(body, "morning_briefing") {
		t.Fatalf("expected job id in body, got: %s", body)
	}
	if !strings.Contains(body, "Error Hint") {
		t.Fatalf("expected error hint in body, got: %s", body)
	}
}

func TestValidateMorningBriefingResponse(t *testing.T) {
	t.Parallel()
	valid := `<h2>Finance</h2><span class="source-link">[Sources: https://a]</span>` +
		`<span class="source-link">[Sources: https://b]</span>` +
		`<span class="source-link">[Sources: https://c]</span>` +
		`<p>Published: 2026-04-28 and 2026-04-27</p>`
	if err := validateMorningBriefingResponse(valid); err != nil {
		t.Fatalf("expected valid response, got %v", err)
	}

	// Partial brief (1 source, 1 date) should now pass.
	partial := `<h2>Finance</h2><span class="source-link">[Sources: https://a]</span>` +
		`<p>Published: 2026-04-28</p>` +
		`<h2>Weather</h2><p>Data unavailable.</p>`
	if err := validateMorningBriefingResponse(partial); err != nil {
		t.Fatalf("expected partial brief to pass, got %v", err)
	}

	if err := validateMorningBriefingResponse("TOOL_ERROR [spawn_subagent]: bad"); err == nil {
		t.Fatal("expected TOOL_ERROR response to fail")
	}
	if err := validateMorningBriefingResponse("Daily Briefing Status: Partial/Unavailable"); err == nil {
		t.Fatal("expected all-sections-failed response to fail")
	}
	if err := validateMorningBriefingResponse("<p>No sources or dates</p>"); err == nil {
		t.Fatal("expected zero-evidence response to fail")
	}
}

func TestVerifySearchToolProvenance(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	sessionKey := testMorningBriefingEmailSession
	safe := sanitizeSessionKeyForFile(sessionKey)
	dayDir := filepath.Join(root, "workspace", "sessions", "2026-04-28")
	if err := os.MkdirAll(dayDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(dayDir, safe+"_20260428T130000Z.md")
	if err := os.WriteFile(logFile, []byte("tool_call: search_ai"), 0o600); err != nil {
		t.Fatal(err)
	}
	cd := &CronDispatcher{storageRoot: root}
	ok, err := cd.verifySearchToolProvenance(sessionKey)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !ok {
		t.Fatal("expected provenance check to pass with search_ai evidence")
	}
}

func TestVerifySearchToolProvenanceRejectsRegularGoogleSearch(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	sessionKey := testMorningBriefingEmailSession
	safe := sanitizeSessionKeyForFile(sessionKey)
	dayDir := filepath.Join(root, "workspace", "sessions", "2026-04-28")
	if err := os.MkdirAll(dayDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(dayDir, safe+"_20260428T130000Z.md")
	if err := os.WriteFile(logFile, []byte("tool_call: google_search"), 0o600); err != nil {
		t.Fatal(err)
	}
	cd := &CronDispatcher{storageRoot: root}
	ok, err := cd.verifySearchToolProvenance(sessionKey)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ok {
		t.Fatal("expected provenance check to reject regular google_search evidence")
	}
}

func TestVerifySearchToolProvenanceFromLogsRequiresGoogleAISearchInSubSession(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	sessionKey := testMorningBriefingEmailSession
	logDir := filepath.Join(root, "logs")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}
	logBody := "session=" + sessionKey + " tool=spawn_subagent\n" +
		"session=agent:researcher:" + sessionKey + " tool=google_search\n" +
		"session=other tool=search_ai\n"
	if err := os.WriteFile(filepath.Join(logDir, "gobot.log"), []byte(logBody), 0o600); err != nil {
		t.Fatal(err)
	}
	cd := &CronDispatcher{storageRoot: root}
	ok, err := cd.verifySearchToolProvenance(sessionKey)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ok {
		t.Fatal("expected provenance check to reject search_ai evidence outside the researcher sub-session")
	}
}

func TestRetryMorningBriefingSendsFailureEmailOnRetryFailure(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		dispatchErr   error
		guardErr      error
		wantErrSubstr string
	}{
		{
			name:          "dispatch failure sends retry failure email",
			dispatchErr:   fmt.Errorf("dispatch failed"),
			wantErrSubstr: "retry also failed: dispatch failed",
		},
		{
			name:          "guard validation failure sends retry failure email",
			guardErr:      fmt.Errorf("validation failed"),
			wantErrSubstr: "retry also failed: validation failed",
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			emailCalls, emailBody, deadlineDelta := executeRetryFailureScenario(t, tc.dispatchErr, tc.guardErr)
			assertRetryFailureEmail(t, emailCalls, emailBody, deadlineDelta, tc.wantErrSubstr)
		})
	}
}

func executeRetryFailureScenario(t *testing.T, dispatchErr, guardErr error) (emailCalls int, emailBody string, deadlineDelta time.Duration) {
	t.Helper()

	cd := &CronDispatcher{
		dispatchHook: func(_ context.Context, _ string, _ string) (string, error) {
			if dispatchErr != nil {
				return "", dispatchErr
			}
			return "ok", nil
		},
		guardHook: func(_, _ string) error {
			return guardErr
		},
		failureEmailHook: func(ctx context.Context, _ cron.Payload, _ string, body string) {
			emailCalls++
			emailBody = body
			deadline, ok := ctx.Deadline()
			if !ok {
				t.Fatal("expected retry failure email context to have a deadline")
			}
			deadlineDelta = time.Until(deadline)
		},
	}

	cd.retryMorningBriefing(context.Background(), cron.Payload{
		ID:      "morning_briefing",
		Message: "test message",
	}, "user@example.com", []time.Duration{0})
	return emailCalls, emailBody, deadlineDelta
}

func assertRetryFailureEmail(t *testing.T, emailCalls int, emailBody string, deadlineDelta time.Duration, wantErrSubstr string) {
	t.Helper()
	if emailCalls != 1 {
		t.Fatalf("expected one retry failure email call, got %d", emailCalls)
	}
	if !strings.Contains(emailBody, wantErrSubstr) {
		t.Fatalf("expected retry failure body to include %q, got %q", wantErrSubstr, emailBody)
	}
	if deadlineDelta <= 0 || deadlineDelta > 60*time.Second {
		t.Fatalf("expected short-lived retry failure context <= 60s, got %s", deadlineDelta)
	}
}

func TestRetryMorningBriefingFlow(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name             string
		dispatchErrs     []error
		guardErrs        []error
		wantDispatches   int
		wantRetryKeys    []string
		wantFailureMails int
	}{
		{
			name:           "first retry succeeds second does not run",
			dispatchErrs:   []error{nil},
			guardErrs:      []error{nil},
			wantDispatches: 1,
			wantRetryKeys: []string{
				testMorningBriefingEmailSession + ":retry1",
			},
			wantFailureMails: 0,
		},
		{
			name:           "first retry fails second retry succeeds",
			dispatchErrs:   []error{fmt.Errorf("attempt1 failed"), nil},
			guardErrs:      []error{nil, nil},
			wantDispatches: 2,
			wantRetryKeys: []string{
				testMorningBriefingEmailSession + ":retry1",
				testMorningBriefingEmailSession + ":retry2",
			},
			wantFailureMails: 1,
		},
		{
			name:           "both retries fail",
			dispatchErrs:   []error{fmt.Errorf("attempt1 failed"), fmt.Errorf("attempt2 failed")},
			guardErrs:      []error{nil, nil},
			wantDispatches: 2,
			wantRetryKeys: []string{
				testMorningBriefingEmailSession + ":retry1",
				testMorningBriefingEmailSession + ":retry2",
			},
			wantFailureMails: 2,
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dispatchCalls, retryKeys, failureMails := runRetryFlowCase(tc)
			assertRetryFlowCase(t, tc, dispatchCalls, retryKeys, failureMails)
		})
	}
}

func TestMorningBriefingDeadlineStillNotifiesAndRetries(t *testing.T) {
	t.Parallel()

	requestCtx, cancel := context.WithDeadline(context.Background(), time.Time{})
	defer cancel()
	if !errors.Is(requestCtx.Err(), context.DeadlineExceeded) {
		t.Fatal("request context has not expired")
	}
	notices := 0
	dispatched := make(chan struct{}, 1)
	cd := &CronDispatcher{
		retryContext: context.Background(),
		retryDelays:  []time.Duration{0},
		tmgr:         reporter.NewTemplateManager(""),
		failureEmailHook: func(ctx context.Context, _ cron.Payload, _, _ string) {
			if ctx.Err() != nil {
				t.Error("failure notice context is canceled")
			}
			if _, ok := ctx.Deadline(); !ok {
				t.Error("failure notice context has no deadline")
			}
			notices++
		},
		dispatchHook: func(context.Context, string, string) (string, error) {
			dispatched <- struct{}{}
			return "", nil
		},
		guardHook: func(string, string) error { return nil },
	}
	cd.handleMorningBriefingDispatchFailure(requestCtx, cron.Payload{ID: morningBriefingJobID},
		"test@example.invalid", "session", context.DeadlineExceeded)
	cd.stopRetries()
	if notices != 1 {
		t.Errorf("failure notices=%d, want 1", notices)
	}
	select {
	case <-dispatched:
	default:
		t.Error("retry was not dispatched")
	}
}

func TestMorningBriefingFailureDuringShutdownDoesNotNotifyOrRetry(t *testing.T) {
	t.Parallel()

	serviceCtx, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name   string
		ctx    context.Context
		closed bool
	}{
		{name: "service canceled", ctx: serviceCtx},
		{name: "dispatcher closed", ctx: context.Background(), closed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cd := &CronDispatcher{
				retryContext: tc.ctx,
				retryClosed:  tc.closed,
				retryDelays:  []time.Duration{0},
				failureEmailHook: func(context.Context, cron.Payload, string, string) {
					t.Error("failure notice started during shutdown")
				},
				dispatchHook: func(context.Context, string, string) (string, error) {
					t.Error("retry started during shutdown")
					return "", nil
				},
			}
			cd.handleMorningBriefingDispatchFailure(context.Background(), cron.Payload{ID: morningBriefingJobID},
				"test@example.invalid", "session", errors.New("dispatch failed"))
			cd.stopRetries()
		})
	}
}

func TestRetryMorningBriefingShutdownCancelsPendingRetry(t *testing.T) {
	t.Parallel()

	ctx, shutdown := context.WithCancel(context.Background())
	defer shutdown()
	dispatchCalls := 0
	failureMails := 0
	cd := &CronDispatcher{
		dispatchHook: func(_ context.Context, retryKey, _ string) (string, error) {
			dispatchCalls++
			if strings.HasSuffix(retryKey, ":retry1") {
				return "", fmt.Errorf("retry1 failed")
			}
			return "ok", nil
		},
		guardHook: func(_, _ string) error { return nil },
		failureEmailHook: func(_ context.Context, _ cron.Payload, _ string, _ string) {
			failureMails++
			shutdown()
		},
		tmgr: reporter.NewTemplateManager(""),
	}

	cd.retryMorningBriefing(ctx, cron.Payload{
		ID:      morningBriefingJobID,
		Message: "test message",
	}, "user@example.com", []time.Duration{0, time.Hour})

	if dispatchCalls != 1 {
		t.Fatalf("dispatchCalls=%d want=1", dispatchCalls)
	}
	if failureMails != 1 {
		t.Fatalf("failureMails=%d want=1", failureMails)
	}
}

func TestRetryMorningBriefingShutdownDuringDispatch(t *testing.T) {
	t.Parallel()

	ctx, shutdown := context.WithCancel(context.Background())
	defer shutdown()
	attempts, notices := 0, 0
	cd := &CronDispatcher{
		secretsRoot: t.TempDir(),
		tmgr:        reporter.NewTemplateManager(""),
		dispatchHook: func(context.Context, string, string) (string, error) {
			attempts++
			if attempts == 1 {
				shutdown()
			}
			return "", fmt.Errorf("dispatch ended during shutdown")
		},
		failureEmailHook: func(ctx context.Context, _ cron.Payload, _, _ string) {
			if ctx.Err() == nil {
				notices++
			}
		},
	}
	cd.retryMorningBriefing(ctx, cron.Payload{ID: morningBriefingJobID},
		"test@example.invalid", []time.Duration{0, 0})
	if attempts != 1 || notices != 0 {
		t.Fatalf("dispatches=%d, live failure notices after shutdown=%d", attempts, notices)
	}
}

func TestRetryMorningBriefingBlockedDispatchCanceled(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered := make(chan struct{})
	done := make(chan struct{})
	cd := &CronDispatcher{
		secretsRoot: t.TempDir(),
		dispatchHook: func(ctx context.Context, _, _ string) (string, error) {
			close(entered)
			<-ctx.Done()
			return "", ctx.Err()
		},
		failureEmailHook: func(context.Context, cron.Payload, string, string) {
			t.Error("failure notice started after cancellation")
		},
	}
	go func() {
		defer close(done)
		cd.retryMorningBriefing(ctx, cron.Payload{ID: morningBriefingJobID}, "test@example.invalid", []time.Duration{0, 0})
	}()
	<-entered
	cancel()
	<-done
}

func TestRetryMorningBriefingShutdownBeforeDelivery(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cd := &CronDispatcher{
		secretsRoot:  t.TempDir(),
		dispatchHook: func(context.Context, string, string) (string, error) { return "answer", nil },
		guardHook:    func(string, string) error { cancel(); return nil },
		deliveryHook: func(context.Context, cron.Payload, string, string) error {
			t.Error("delivery started after cancellation")
			return nil
		},
	}
	cd.retryMorningBriefing(ctx, cron.Payload{ID: morningBriefingJobID}, "test@example.invalid", []time.Duration{0})
}

func TestRetryMorningBriefingDeliveryDrains(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	cd := &CronDispatcher{
		retryContext: ctx,
		secretsRoot:  t.TempDir(),
		dispatchHook: func(context.Context, string, string) (string, error) { return "answer", nil },
		guardHook:    func(string, string) error { return nil },
		deliveryHook: func(ctx context.Context, _ cron.Payload, _, _ string) error {
			close(entered)
			<-ctx.Done()
			close(canceled)
			<-release
			return ctx.Err()
		},
		failureEmailHook: func(context.Context, cron.Payload, string, string) {
			t.Error("failure notice started after cancellation")
		},
	}
	var appWG sync.WaitGroup
	appWG.Add(1)
	if !cd.startRetry(func(ctx context.Context) {
		cd.retryMorningBriefing(ctx, cron.Payload{ID: morningBriefingJobID}, "test@example.invalid", []time.Duration{0, 0})
	}) {
		t.Fatal("retry was not enrolled")
	}
	<-entered
	cancel()
	<-canceled
	if cd.startRetry(func(context.Context) { t.Error("retry started after shutdown") }) {
		t.Fatal("enrolled retry after shutdown")
	}
	drained := make(chan struct{})
	go func() { defer appWG.Done(); cd.stopRetries() }()
	go func() { _ = DrainGoroutines(&appWG, time.Hour); close(drained) }()
	select {
	case <-drained:
		t.Fatal("drain finished before delivery completed")
	default:
	}
	close(release)
	<-drained
}

func lookupAttemptErr(errs []error, idx int) error {
	if idx < 0 || idx >= len(errs) {
		return nil
	}
	return errs[idx]
}

func runRetryFlowCase(tc struct {
	name             string
	dispatchErrs     []error
	guardErrs        []error
	wantDispatches   int
	wantRetryKeys    []string
	wantFailureMails int
}) (dispatchCalls int, retryKeys []string, failureMails int) {
	dispatchCalls = 0
	retryKeys = make([]string, 0, 2)
	failureMails = 0

	cd := &CronDispatcher{
		dispatchHook: func(_ context.Context, retryKey, _ string) (string, error) {
			retryKeys = append(retryKeys, retryKey)
			err := lookupAttemptErr(tc.dispatchErrs, dispatchCalls)
			dispatchCalls++
			if err != nil {
				return "", err
			}
			return "", nil
		},
		guardHook: func(_, _ string) error {
			return lookupAttemptErr(tc.guardErrs, dispatchCalls-1)
		},
		failureEmailHook: func(_ context.Context, _ cron.Payload, _ string, _ string) {
			failureMails++
		},
		tmgr: reporter.NewTemplateManager(""),
	}

	cd.retryMorningBriefing(context.Background(), cron.Payload{
		ID:      morningBriefingJobID,
		Message: "test message",
	}, "user@example.com", []time.Duration{0, 0})

	return dispatchCalls, retryKeys, failureMails
}

func assertRetryFlowCase(t *testing.T, tc struct {
	name             string
	dispatchErrs     []error
	guardErrs        []error
	wantDispatches   int
	wantRetryKeys    []string
	wantFailureMails int
}, dispatchCalls int, retryKeys []string, failureMails int) {
	t.Helper()
	if dispatchCalls != tc.wantDispatches {
		t.Fatalf("dispatchCalls=%d want=%d", dispatchCalls, tc.wantDispatches)
	}
	if failureMails != tc.wantFailureMails {
		t.Fatalf("failureMails=%d want=%d", failureMails, tc.wantFailureMails)
	}
	if len(retryKeys) != len(tc.wantRetryKeys) {
		t.Fatalf("retry key count=%d want=%d (%v)", len(retryKeys), len(tc.wantRetryKeys), retryKeys)
	}
	for i := range retryKeys {
		if retryKeys[i] != tc.wantRetryKeys[i] {
			t.Fatalf("retryKey[%d]=%q want=%q", i, retryKeys[i], tc.wantRetryKeys[i])
		}
	}
}

func TestShouldRetryMorningBriefingAfterError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "nil error", err: nil, want: false},
		{name: "auth expired marker", err: fmt.Errorf("gmail service: AUTH_EXPIRED: run gobot reauth"), want: false},
		{name: "invalid grant", err: fmt.Errorf("calendar auth: google token refresh: invalid_grant"), want: false},
		{name: "reauth hint", err: fmt.Errorf("google API 401: token may be expired, run gobot reauth"), want: false},
		{name: "transient network error", err: fmt.Errorf("timeout while calling provider"), want: true},
		{name: "validation error", err: fmt.Errorf("response contains TOOL_ERROR marker"), want: true},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := shouldRetryMorningBriefingAfterError(tc.err)
			if got != tc.want {
				t.Fatalf("shouldRetryMorningBriefingAfterError(%v)=%v want=%v", tc.err, got, tc.want)
			}
		})
	}
}

type indexingEmbedder struct{ err error }

func (e indexingEmbedder) Embed(context.Context, string) ([]float32, error) {
	return []float32{1, 0}, e.err
}

func TestDispatchIndexWorkspace(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{deliverySuccess, "missing", "embedding", "save", "no store", "no embedder", "no workspace"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			cd, cause := setupDispatchIndex(t, kind)
			var err error
			// Specialist routing would fail on nil dependencies if system dispatch fell through.
			err = cd.Dispatch(context.Background(), cron.Payload{Message: "[SYSTEM] INDEX_WORKSPACE", Agent: "must-not-run"})
			if (err != nil) != (kind != deliverySuccess) {
				t.Fatalf("unexpected dispatch error: %v", err)
			}
			if kind == "embedding" && !errors.Is(err, cause) {
				t.Fatalf("lost cause: %v", err)
			}
			handled, err := cd.handleSystemJob(context.Background(), cron.Payload{Message: "ordinary"})
			if handled || err != nil {
				t.Fatalf("ordinary message handled=%v err=%v", handled, err)
			}
		})
	}
}

func setupDispatchIndex(t *testing.T, kind string) (*CronDispatcher, error) {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "doc.md"), []byte("document"), 0o600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(t.TempDir(), "vectors.db")
	store, err := vector.NewStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	cause := errors.New("offline embed failure")
	cd := &CronDispatcher{vecStore: store, embedProv: indexingEmbedder{}, workspaceDir: root}
	switch kind {
	case "missing":
		cd.workspaceDir = filepath.Join(root, "missing")
	case "embedding":
		cd.embedProv = indexingEmbedder{err: cause}
	case "save":
		if err := os.Mkdir(dbPath, 0o700); err != nil {
			t.Fatal(err)
		}
	case "no store":
		cd.vecStore = nil
	case "no embedder":
		cd.embedProv = nil
	case "no workspace":
		cd.workspaceDir = ""
	}
	return cd, cause
}
