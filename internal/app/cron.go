package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"sync"
	"time"

	"github.com/allthingscode/gobot/internal/agent"
	"github.com/allthingscode/gobot/internal/bot"
	"github.com/allthingscode/gobot/internal/config"
	"github.com/allthingscode/gobot/internal/cron"
	"github.com/allthingscode/gobot/internal/memory/vector"
	"github.com/allthingscode/gobot/internal/provider"
	"github.com/allthingscode/gobot/internal/reporter"
)

const (
	chanTelegram         = "telegram"
	chanEmail            = "email"
	morningBriefingJobID = "morning_briefing"
)

// CronDispatcher implements cron.Dispatcher.
// It routes job payloads to the agent SessionManager and sends
// any non-empty response back via the Telegram bot.
type CronDispatcher struct {
	resolver     provider.Resolver
	mgr          *agent.SessionManager
	b            *bot.Bot
	storageRoot  string
	secretsRoot  string
	userEmail    string
	retryMu      sync.Mutex
	retryContext context.Context
	retryClosed  bool
	retryWG      sync.WaitGroup
	retryDelays  []time.Duration

	vecStore     *vector.Store
	embedProv    vector.EmbeddingProvider
	workspaceDir string

	cfg              *config.Config
	tmgr             *reporter.TemplateManager
	runnerFactory    func(prov provider.Provider, model, systemPrompt string) *AgentRunner
	failureEmailHook func(ctx context.Context, p cron.Payload, recipient, body string)
	dispatchHook     func(ctx context.Context, sessionKey, msg string) (string, error)
	guardHook        func(sessionKey, response string) error
	deliveryHook     func(ctx context.Context, p cron.Payload, recipient, response string) error
}

// NewCronDispatcher initializes a new CronDispatcher using the given stack and bot.
func NewCronDispatcher(cfg *config.Config, mgr *agent.SessionManager, stack *AgentStack, b *bot.Bot, tmgr *reporter.TemplateManager) *CronDispatcher {
	var resolver provider.Resolver
	if stack.Providers != nil {
		resolver = stack.Providers
	}
	return &CronDispatcher{
		resolver:     resolver,
		mgr:          mgr,
		b:            b,
		storageRoot:  cfg.StorageRoot(),
		secretsRoot:  cfg.SecretsRoot(),
		userEmail:    cfg.Runtime.UserEmail,
		vecStore:     stack.VecStore,
		embedProv:    stack.EmbedProv,
		workspaceDir: cfg.WorkspacePath(""),
		cfg:          cfg,
		tmgr:         tmgr,
		runnerFactory: func(prov provider.Provider, model, systemPrompt string) *AgentRunner {
			return NewAgentRunner(prov, model, systemPrompt, cfg)
		},
	}
}

// Run starts the cron scheduler and blocks until ctx is canceled.
func (cd *CronDispatcher) Run(ctx context.Context) {
	serviceCtx, cancel := context.WithCancel(ctx)
	cd.retryMu.Lock()
	cd.retryContext = serviceCtx
	cd.retryMu.Unlock()
	defer func() {
		cancel()
		cd.stopRetries()
	}()
	scheduler := cron.NewScheduler(
		filepath.Join(cd.storageRoot, "workspace", "jobs.json"),
		filepath.Join(cd.storageRoot, "workspace", "jobs"),
		cd,
	)
	if err := scheduler.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		slog.Error("cron: scheduler exited with error", "err", err)
	}
}

// startRetry enrolls work before shutdown can begin waiting for retries.
func (cd *CronDispatcher) startRetry(worker func(context.Context)) bool {
	cd.retryMu.Lock()
	defer cd.retryMu.Unlock()
	if cd.retryClosed || cd.retryContext == nil || cd.retryContext.Err() != nil {
		return false
	}
	ctx := cd.retryContext
	cd.retryWG.Add(1)
	go func() {
		defer cd.retryWG.Done()
		defer RecoverWithStack("cron-retry")
		worker(ctx)
	}()
	return true
}

func (cd *CronDispatcher) stopRetries() {
	cd.retryMu.Lock()
	cd.retryClosed = true
	cd.retryMu.Unlock()
	cd.retryWG.Wait()
}

// Dispatch routes a cron job payload to the agent and sends the reply.
func (cd *CronDispatcher) Dispatch(ctx context.Context, p cron.Payload) error {
	p.Message = resolvePlaceholders(p.Message)

	if handled, err := cd.handleSystemJob(ctx, p); handled {
		return err
	}

	channel, to, silent := cron.ResolveRoutableChannel(p, cd.storageRoot)

	// F-121: Handle specialist dispatch if Agent is specified
	if p.Agent != "" {
		return cd.dispatchSpecialist(ctx, p, channel, to, silent)
	}

	if silent {
		return cd.dispatchSilent(ctx, p, to)
	}

	switch channel {
	case chanEmail:
		return cd.dispatchEmail(ctx, p, to)
	case chanTelegram:
		if to != "" {
			return cd.dispatchTelegram(ctx, p, to)
		}
	}

	slog.Warn("unroutable cron job", "channel", channel, "to", to)
	return nil
}

func (cd *CronDispatcher) handleSystemJob(ctx context.Context, p cron.Payload) (bool, error) {
	if p.Message != "[SYSTEM] INDEX_WORKSPACE" {
		return false, nil
	}
	if cd.vecStore == nil || cd.embedProv == nil || cd.workspaceDir == "" {
		return true, fmt.Errorf("cron: INDEX_WORKSPACE requires vector store, embedder and workspace directory")
	}
	slog.Info("cron: starting workspace vector indexing")
	err := vector.IndexWorkspaceMarkdown(ctx, cd.vecStore, cd.workspaceDir, func(c context.Context, text string) ([]float32, error) {
		return cd.embedProv.Embed(c, text)
	})
	if err != nil {
		slog.Error("cron: vector index error", "err", err)
		return true, fmt.Errorf("cron: INDEX_WORKSPACE: %w", err)
	}
	slog.Info("cron: workspace vector indexing complete")
	return true, nil
}
