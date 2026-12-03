package provider

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/allthingscode/gobot/internal/config"
	"github.com/allthingscode/gobot/internal/logattr"
	"google.golang.org/genai"
)

// Factory initializes all configured providers and registers them.
type Factory struct {
	Registry          *Registry
	GeminiAPIKey      string
	AnthropicAPIKey   string
	OpenAIAPIKey      string
	OpenAIBaseURL     string
	OpenRouterAPIKey  string
	OpenRouterBaseURL string
}

// InitAll initializes and registers all providers for which an API key is present.
func (f *Factory) InitAll(ctx context.Context, cfg *config.Config) error {
	if f.Registry == nil {
		f.Registry = NewRegistry()
	}
	registrations := []struct {
		enabled  bool
		register func() error
	}{
		{f.GeminiAPIKey != "", func() error { return f.registerGemini(ctx) }},
		{f.AnthropicAPIKey != "", func() error { return f.registerProvider("anthropic", NewAnthropicProvider(f.AnthropicAPIKey, "")) }},
		{f.OpenAIAPIKey != "" || f.OpenAIBaseURL != "", func() error { return f.registerProvider("openai", NewOpenAIProvider(f.OpenAIAPIKey, f.OpenAIBaseURL)) }},
		{f.OpenRouterAPIKey != "" || f.OpenRouterBaseURL != "", func() error {
			return f.registerProvider("openrouter", NewOpenRouterProvider(f.OpenRouterAPIKey, f.OpenRouterBaseURL))
		}},
	}
	for _, registration := range registrations {
		if registration.enabled {
			if err := registration.register(); err != nil {
				return err
			}
		}
	}

	// Cost-based Routing (F-116)
	if cfg != nil && cfg.Runtime.Routing.Enabled {
		if err := f.setupRouting(cfg); err != nil {
			slog.Warn("factory: routing setup failed, continuing with direct providers", logattr.Err(err))
		}
	}

	return nil
}

func (f *Factory) registerGemini(ctx context.Context) error {
	client, err := genai.NewClient(ctx, &genai.ClientConfig{APIKey: f.GeminiAPIKey, Backend: genai.BackendGeminiAPI})
	if err != nil {
		return fmt.Errorf("gemini client: %w", err)
	}
	return f.registerProvider("gemini", NewGeminiProvider(client))
}

func (f *Factory) registerProvider(name string, provider Provider) error {
	if err := f.Registry.Register(provider); err != nil {
		return fmt.Errorf("register %s: %w", name, err)
	}
	return nil
}

func (f *Factory) setupRouting(cfg *config.Config) error {
	rCfg := cfg.Runtime.Routing

	// Default provider is the 'executor' for routing.
	execProvName := cfg.DefaultProvider()
	execProv, err := f.Registry.Get(execProvName)
	if err != nil {
		return fmt.Errorf("executor provider %q: %w", execProvName, err)
	}

	mgrProvName := rCfg.ManagerProvider
	if mgrProvName == "" {
		mgrProvName = execProvName
	}
	mgrProv, err := f.Registry.Get(mgrProvName)
	if err != nil {
		return fmt.Errorf("manager provider %q: %w", mgrProvName, err)
	}

	routingProv := NewRoutingProvider(execProv, mgrProv, rCfg, f.Registry)
	slog.Info("factory: cost routing initialized", "manager", rCfg.ManagerModel)

	// Register the routing provider centrally. App layer can now retrieve
	// it via the owning registry if enabled.
	return f.Registry.Register(routingProv)
}
