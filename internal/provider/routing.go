package provider

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/allthingscode/gobot/internal/config"
	agentctx "github.com/allthingscode/gobot/internal/context"
	"github.com/allthingscode/gobot/internal/logattr"
)

// RoutingProvider implements the Provider interface by delegating to a cheap
// manager model for classification and simple turns, escalating to a specialist
// executor model only when tool use or complex reasoning is required.
type RoutingProvider struct {
	resolver Resolver
	executor Provider
	manager  Provider
	cfg      config.RoutingConfig
}

// NewRoutingProvider creates a new RoutingProvider wrapping the given models.
func NewRoutingProvider(executor, manager Provider, cfg config.RoutingConfig, resolver Resolver) *RoutingProvider {
	return &RoutingProvider{
		resolver: resolver,
		executor: executor,
		manager:  manager,
		cfg:      cfg,
	}
}

// Name returns "routing".
func (p *RoutingProvider) Name() string {
	return "routing"
}

// Models returns the union of models supported by both providers.
func (p *RoutingProvider) Models() []ModelInfo {
	return append(p.executor.Models(), p.manager.Models()...)
}

// Chat implements the routing logic.
func (p *RoutingProvider) Chat(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	// If the model is explicitly prefixed with "openrouter/", route to that
	// provider directly if it exists.
	if op := p.prefixProvider(req.Model); op != nil {
		slog.Info("routing: model prefix forced openrouter", "model", req.Model)
		resp, err := op.Chat(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("openrouter prefix chat: %w", err)
		}
		return resp, nil
	}

	if !p.cfg.Enabled {
		resp, err := p.executor.Chat(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("executor chat: %w", err)
		}
		return resp, nil
	}

	lastMsg := lastRoutingMessage(req)
	if len(req.Tools) == 0 && len(lastMsg) < 100 {
		slog.Debug("routing: bypass classification (conversational)", "manager", p.cfg.ManagerModel)
		return p.managerChat(ctx, req)
	}
	return p.classifyAndChat(ctx, req, lastMsg)
}

func lastRoutingMessage(req ChatRequest) string {
	if len(req.Messages) > 0 {
		return req.Messages[len(req.Messages)-1].Content.String()
	}
	return ""
}

func (p *RoutingProvider) classifyAndChat(ctx context.Context, req ChatRequest, lastMsg string) (*ChatResponse, error) {
	// 2. Classification Turn
	classifyReq := ChatRequest{
		Model:             p.cfg.ManagerModel,
		SystemInstruction: "Does the user message require tool execution, deep technical analysis, or complex reasoning? Reply ONLY with 'YES' or 'NO'.",
		Messages: []agentctx.StrategicMessage{
			{Role: agentctx.RoleUser, Content: &agentctx.MessageContent{Str: &lastMsg}},
		},
	}

	resp, err := p.manager.Chat(ctx, classifyReq)
	if err != nil {
		slog.Warn("routing: classification failed, falling back to executor", logattr.Err(err))
		return p.executorChat(ctx, req)
	}

	decision := strings.TrimSpace(resp.Message.Content.String())
	slog.Info("routing: classification result", "decision", decision, "model", p.cfg.ManagerModel)

	if strings.ToUpper(decision) == "YES" {
		return p.executorChat(ctx, req)
	}

	// Decision is NO or ambiguous
	if strings.ToUpper(decision) != "NO" {
		slog.Warn("routing: ambiguous classification result, falling back to executor", "raw", decision)
		return p.executorChat(ctx, req)
	}

	return p.managerChat(ctx, req)
}

// prefixProvider resolves an explicit override through the owning resolver.
func (p *RoutingProvider) prefixProvider(model string) Provider {
	if !strings.HasPrefix(model, "openrouter/") || p.resolver == nil {
		return nil
	}
	prov, err := p.resolver.Get("openrouter")
	if err != nil {
		return nil
	}
	return prov
}

func (p *RoutingProvider) managerChat(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	slog.Info("routing: turn handled by manager", "model", p.cfg.ManagerModel)

	// Create a copy of the request but use the manager model and NO tools.
	mReq := req
	mReq.Model = p.cfg.ManagerModel
	mReq.Tools = nil

	resp, err := p.manager.Chat(ctx, mReq)
	if err != nil {
		return nil, fmt.Errorf("manager chat: %w", err)
	}
	return resp, nil
}

func (p *RoutingProvider) executorChat(ctx context.Context, req ChatRequest) (*ChatResponse, error) {
	slog.Info("routing: turn handled by executor", "model", req.Model)
	resp, err := p.executor.Chat(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("executor chat: %w", err)
	}
	return resp, nil
}
