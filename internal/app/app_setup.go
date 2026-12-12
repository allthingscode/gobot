package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/allthingscode/gobot/internal/agent"
	"github.com/allthingscode/gobot/internal/bot"
	"github.com/allthingscode/gobot/internal/config"
	agentctx "github.com/allthingscode/gobot/internal/context"
	"github.com/allthingscode/gobot/internal/dashboard"
	"github.com/allthingscode/gobot/internal/memory/consolidator"
	"github.com/allthingscode/gobot/internal/observability"
	"gopkg.in/natefinch/lumberjack.v2"
)

type ownedLogWriter struct {
	mu     sync.Mutex
	writer *lumberjack.Logger
	closed bool
}

func (w *ownedLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return 0, os.ErrClosed
	}
	n, err := w.writer.Write(p)
	if err != nil {
		return n, fmt.Errorf("write log file: %w", err)
	}
	return n, nil
}

func (w *ownedLogWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	if err := w.writer.Close(); err != nil {
		return fmt.Errorf("close log file: %w", err)
	}
	return nil
}

// SetupLogging initializes the global structured logger based on configuration.
// The caller must close the returned log writer when logging is finished.
func SetupLogging(cfg *config.Config, hub *dashboard.Hub) io.Closer {
	opts := &slog.HandlerOptions{
		Level: cfg.LogLevel(),
	}

	logPath := cfg.LogPath("gobot.log")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o755); err != nil {
		slog.Warn("failed to create logs directory", "path", filepath.Dir(logPath), "err", err)
	}

	rotator := &lumberjack.Logger{
		Filename:   logPath,
		MaxSize:    cfg.Logging.MaxSizeMB,
		MaxBackups: cfg.Logging.MaxBackups,
		MaxAge:     cfg.Logging.MaxAgeDays,
		Compress:   cfg.Logging.Compress,
	}

	// Apply defaults
	if rotator.MaxSize == 0 {
		rotator.MaxSize = 50
	}
	if rotator.MaxBackups == 0 {
		rotator.MaxBackups = 5
	}
	if rotator.MaxAge == 0 {
		rotator.MaxAge = 30
	}
	// Default compress to true unless explicitly false in config (approximate check)
	if !cfg.Logging.Compress && cfg.Logging.MaxSizeMB == 0 {
		rotator.Compress = true
	}

	writer := &ownedLogWriter{writer: rotator}
	multi := io.MultiWriter(os.Stderr, writer)

	var handler slog.Handler = slog.NewTextHandler(multi, opts)
	if cfg.LogFormat() == "json" {
		handler = slog.NewJSONHandler(multi, opts)
	}
	handler = dashboard.NewRedactingSlogHandler(handler)

	if hub != nil {
		handler = dashboard.NewSlogHandler(hub, handler)
	}

	slog.SetDefault(slog.New(handler))
	return writer
}

// restoreLogging reinstates the previous default logger before closing the log writer,
// so a log call made after RunAgent returns (for example by a consolidation worker kept
// alive by a drain timeout) reaches the restored default rather than the closed writer.
func restoreLogging(previous *slog.Logger, writer io.Closer) {
	slog.SetDefault(previous)
	_ = writer.Close()
}

// LogBootMemory emits a single DEBUG record with the process memory footprint at
// boot (R-013 / C-330). It is silent at the default INFO level and adds no hot-path
// cost - ReadMemSnapshot is called exactly once. The logger is passed explicitly so
// tests can capture the record; RunAgent passes slog.Default().
func LogBootMemory(logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	s := observability.ReadMemSnapshot()
	logger.Debug("gobot: boot memory",
		"heap_alloc_mib", math.Round(s.HeapAllocMiB()*10)/10,
		"sys_mib", math.Round(s.SysMiB()*10)/10)
}

// SetupOTel initializes OpenTelemetry tracing and metrics if enabled in config.
func SetupOTel(ctx context.Context, cfg *config.Config) (*observability.Provider, error) {
	if !cfg.TelemetryEnabled() {
		return nil, nil
	}
	p, err := observability.NewProvider(observability.Config{
		OTLPEndpoint: cfg.OTelEndpoint(),
		ServiceName:  "gobot-strategic",
	})
	if err != nil {
		return nil, fmt.Errorf("new provider: %w", err)
	}
	return p, nil
}

// InitIdempotency configures the idempotency store for side-effecting tools.
func InitIdempotency(ctx context.Context, cfg *config.Config, runner *AgentRunner, store agent.CheckpointStore, wg *sync.WaitGroup) {
	if store == nil {
		return
	}
	// We need to access the underlying DB from the CheckpointStore.
	mgr, ok := store.(*agentctx.CheckpointManager)
	if !ok || mgr == nil {
		slog.Warn("run: idempotency store unavailable, store is not CheckpointManager")
		return
	}
	idempStore := agentctx.NewIdempotencyStore(mgr.DB(), cfg.EffectiveIdempotencyTTL())
	runner.SetIdempotencyStore(idempStore)
	slog.Info("run: tool idempotency enabled")

	wg.Add(1)
	go func() {
		defer RecoverWithStack("idempotency-cleanup")
		defer wg.Done()
		RunIdempotencyCleanup(ctx, idempStore, 1*time.Hour)
	}()
}

// SetupHooks initializes and registers lifecycle hooks for the agent and runner.
func SetupHooks(cfg *config.Config, runner *AgentRunner, mgr *agent.SessionManager, api bot.API, store agent.CheckpointStore) (*agent.Hooks, *agent.HITLManager, error) {
	policy, err := setupHookPolicy(cfg)
	if err != nil {
		return nil, nil, err
	}
	hooks := &agent.Hooks{}
	hitlStore, _ := store.(agent.HITLStore)
	hitl := agent.NewHITLManager(api, hitlStore, cfg.HighRiskTools())
	hitl.ConfigureChannelApproval(cfg.HumanInTheLoop(), func(name string) bool {
		return runner.SideEffectingTools[name]
	})
	var approvalHooks agent.Hooks
	approvalHooks.RegisterPreTool(agent.NewPolicyHook(policy, hitl).PreToolHook)
	approvalHooks.RegisterPreTool(hitl.PreToolHook)
	hooks.RegisterPreTool(func(ctx context.Context, session, name string, args map[string]any) (string, error) {
		return authorizePreTool(ctx, session, name, args, runner, cfg, policy, hitl, &approvalHooks)
	})

	mgr.SetHooks(hooks)
	runner.SetHooks(hooks)
	return hooks, hitl, nil
}

func setupHookPolicy(cfg *config.Config) (agent.Policy, error) {
	policyPath := agent.ResolvePolicyFilePath(cfg.PolicyFilePath(), cfg.StorageRoot())
	policy, err := agent.NewFilePolicy(policyPath)
	if cfg.PolicyFilePath() == "" && errors.Is(err, os.ErrNotExist) {
		return agent.AllowAllPolicy{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("setup hooks: %w", err)
	}
	return policy, nil
}

func authorizePreTool(ctx context.Context, session, name string, args map[string]any, runner *AgentRunner, cfg *config.Config, policy agent.Policy, hitl *agent.HITLManager, hooks *agent.Hooks) (string, error) {
	if name == draftReplyToolName {
		return authorizeDraftReply(ctx, session, args, runner, cfg, policy, hitl)
	}
	if name == rescheduleCalendarToolName {
		return authorizeCalendarReschedule(ctx, session, args, runner, cfg, policy, hitl)
	}
	if tool, ok := runner.ToolsByName[name].(*CreateTaskTool); ok {
		prepared, err := prepareTaskCreationArgs(ctx, session, args, tool, policy)
		if err != nil {
			return "", err
		}
		args = prepared
	}
	result, err := hooks.RunPreTool(ctx, session, name, args)
	if err != nil {
		return "", fmt.Errorf("approval hooks: %w", err)
	}
	return result, nil
}

func authorizeDraftReply(ctx context.Context, session string, args map[string]any, runner *AgentRunner, cfg *config.Config, policy agent.Policy, hitl *agent.HITLManager) (string, error) {
	if policy.Evaluate(ctx, agent.PolicyContext{ToolName: draftReplyToolName, SessionKey: session, Args: args}) == agent.PolicyDeny || !cfg.HumanInTheLoop() || !bot.IsTelegramSession(session) || bot.IsCronSession(session) {
		return "", fmt.Errorf("%w: draft requires interactive approval", agent.ErrToolDenied)
	}
	tool, ok := runner.ToolsByName[draftReplyToolName].(*draftReplyTool)
	if !ok {
		return "", fmt.Errorf("%w: draft tool unavailable", agent.ErrToolDenied)
	}
	return tool.executeApproved(ctx, session, args, hitl)
}

func authorizeCalendarReschedule(ctx context.Context, session string, args map[string]any, runner *AgentRunner, cfg *config.Config, policy agent.Policy, hitl *agent.HITLManager) (string, error) {
	// This operation owns one approval after fetching the actual event. Generic
	// policy/channel HITL would approve model arguments before that fetch.
	if policy.Evaluate(ctx, agent.PolicyContext{ToolName: rescheduleCalendarToolName, SessionKey: session, Args: args}) == agent.PolicyDeny {
		return "", fmt.Errorf("%w: calendar rescheduling is not permitted", agent.ErrToolDenied)
	}
	if !cfg.HumanInTheLoop() || !bot.IsTelegramSession(session) || bot.IsCronSession(session) {
		return "", fmt.Errorf("%w: calendar rescheduling requires enabled interactive Telegram approval", agent.ErrToolDenied)
	}
	tool, ok := runner.ToolsByName[rescheduleCalendarToolName].(*rescheduleCalendarTool)
	if !ok {
		return "", fmt.Errorf("%w: calendar rescheduling approval tool unavailable", agent.ErrToolDenied)
	}
	return tool.executeApproved(ctx, session, args, hitl)
}

// SetupConsolidator initializes the memory consolidation engine if a memory store is available.
func SetupConsolidator(ctx context.Context, cfg *config.Config, stack *AgentStack, mgr *agent.SessionManager, handler *DispatchHandler, otelProvider *observability.Provider, tracer *observability.DispatchTracer) *consolidator.Consolidator {
	if stack.MemStore == nil {
		return nil
	}
	h := consolidator.New(stack.Runner, stack.MemStore, stack.VecStore, stack.EmbedProv)
	if tracer != nil {
		h.SetTracer(tracer)
	}
	if cfg.Agents.Defaults.Compaction.Strategy == "memoryFlush" {
		h.SetPrompt(cfg.Agents.Defaults.Compaction.MemoryFlush.Prompt)
		h.SetTTL(cfg.Agents.Defaults.Compaction.MemoryFlush.TTL)
		h.SetGlobalTTL(cfg.Agents.Defaults.Compaction.MemoryFlush.GlobalTTL)
		h.SetGlobalPatterns(cfg.Agents.Defaults.Compaction.MemoryFlush.GlobalNamespacePatterns)
	}
	if otelProvider != nil {
		h.SetObservability(otelProvider)
	}
	h.BindLifetime(ctx)
	handler.Consolidator = h
	mgr.SetConsolidator(h)
	slog.Info("run: memory consolidation enabled")
	return h
}

// SetupGateHandler initializes the pairing handler for DM-based authentication.
func SetupGateHandler(store agent.CheckpointStore, handler *DispatchHandler) bot.Handler {
	if store == nil {
		return handler
	}
	mgr, ok := store.(*agentctx.CheckpointManager)
	if !ok {
		return handler
	}
	pairingStore, err := agentctx.NewPairingStore(mgr.DB())
	if err != nil {
		slog.Warn("run: pairing store unavailable, DM pairing disabled", "err", err)
		return handler
	}
	slog.Info("run: DM pairing enabled")
	return bot.NewPairingHandler(pairingStore, handler)
}

// ReconcileAuthorizedFromAllowFrom promotes every Telegram chat ID in
// channels.telegram.allowFrom (the trusted network whitelist) into the
// authorization database on boot, so a single-user happy path no longer requires a
// manual `gobot authorize` step. It is idempotent: already-authorized IDs are left
// untouched and only newly authorized IDs are logged. A nil or non-pairing store is
// a no-op. Returns the number of IDs newly authorized.
func ReconcileAuthorizedFromAllowFrom(cfg *config.Config, store agent.CheckpointStore) int {
	if cfg == nil || store == nil {
		return 0
	}
	mgr, ok := store.(*agentctx.CheckpointManager)
	if !ok {
		return 0
	}
	pairingStore, err := agentctx.NewPairingStore(mgr.DB())
	if err != nil {
		slog.Warn("run: allowFrom reconcile skipped, pairing store unavailable", "err", err)
		return 0
	}

	reconciled := 0
	for _, raw := range cfg.TelegramAllowedFrom() {
		chatID, perr := config.ParseTelegramChatID(raw)
		if perr != nil {
			continue // invalid and zero entries are ignored; valid entries still reconcile
		}
		authorized, aerr := pairingStore.IsAuthorized(chatID)
		if aerr != nil {
			slog.Warn("run: allowFrom reconcile: authorization check failed", "chat_id", chatID, "err", aerr)
			continue
		}
		if authorized {
			continue
		}
		if err := pairingStore.AuthorizeByChatID(chatID, "allowFrom-reconcile"); err != nil {
			slog.Warn("run: allowFrom reconcile: authorize failed", "chat_id", chatID, "err", err)
			continue
		}
		reconciled++
		slog.Info("run: authorized allowFrom chat ID from whitelist", "chat_id", chatID)
	}
	return reconciled
}
