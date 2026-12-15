package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/allthingscode/gobot/internal/agent"
	"github.com/allthingscode/gobot/internal/browser"
	"github.com/allthingscode/gobot/internal/config"
	"github.com/allthingscode/gobot/internal/integrations/google"
	"github.com/allthingscode/gobot/internal/memory"
	"github.com/allthingscode/gobot/internal/memory/vector"
	"github.com/allthingscode/gobot/internal/observability"
	"github.com/allthingscode/gobot/internal/provider"
	"github.com/allthingscode/gobot/internal/reporter"
	"github.com/allthingscode/gobot/internal/state"
)

const (
	readTextFileToolName = "read_text_file"
)

// ReadTextFileTool implements Tool and reads a file from the workspace.
type ReadTextFileTool struct {
	cfg *config.Config
}

// NewReadTextFileTool creates a new ReadTextFileTool instance.
func NewReadTextFileTool(cfg *config.Config) *ReadTextFileTool {
	return &ReadTextFileTool{cfg: cfg}
}

type readTextFileArgs struct {
	Path string `json:"file_path" schema:"The absolute or relative path to the file within the workspace."`
}

// Name returns the tool name.
func (t *ReadTextFileTool) Name() string { return readTextFileToolName }

// Declaration returns the tool declaration for the provider.
func (t *ReadTextFileTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{
		Name:        readTextFileToolName,
		Description: "Read the complete contents of a text file from the agent workspace.",
		Parameters:  agent.DeriveSchema(readTextFileArgs{}),
	}
}

// Execute reads the file from the workspace or project root.
func (t *ReadTextFileTool) Execute(ctx context.Context, sessionKey, userID string, args map[string]any) (string, error) {
	path, _ := args["file_path"].(string)
	if path == "" {
		return "", fmt.Errorf("read_text_file: file_path is required")
	}

	// Each fallback candidate gets its own root capability. Only lexical rejection
	// or absence permits fallback; containment and access failures are terminal.
	var lastErr error
	for _, root := range []string{t.cfg.WorkspacePath(userID), t.cfg.ProjectRoot()} {
		data, err := t.readFileFromRoot(path, root)
		if err == nil {
			return string(data), nil
		}
		if !errors.Is(err, errFileOutsideRoot) && !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("read_text_file: %w", err)
		}
		// An unconfigured project does not overwrite the workspace outcome.
		if root != "" {
			lastErr = err
		}
	}
	if errors.Is(lastErr, errFileOutsideRoot) {
		return "", fmt.Errorf("read_text_file: path %q is outside allowed roots (workspace and project): %w", path, lastErr)
	}
	return "", fmt.Errorf("read_text_file: file %q not found in workspace or project root: %w", path, lastErr)
}

// RegisterTools initializes all tools (spawn, shell, MCP, google, etc) and returns them.
// Callers that own runtime cleanup should use registerToolsWithCleanup so MCP
// subprocesses are stopped.
func RegisterTools(cfg *config.Config, prov provider.Provider, model string, memStore *memory.MemoryStore, vecStore *vector.Store, embedProv vector.EmbeddingProvider, registry *ToolRegistry, tmgr *reporter.TemplateManager, tracer *observability.DispatchTracer, resolver provider.Resolver) []Tool {
	tools, _ := registerToolsWithCleanup(context.Background(), cfg, prov, model, memStore, vecStore, embedProv, registry, tmgr, tracer, resolver)
	return tools
}

// registerToolsWithCleanup is RegisterTools plus an idempotent cleanup that
// stops every MCP server created during registration. ctx bounds discovery only.
func registerToolsWithCleanup(ctx context.Context, cfg *config.Config, prov provider.Provider, model string, memStore *memory.MemoryStore, vecStore *vector.Store, embedProv vector.EmbeddingProvider, registry *ToolRegistry, tmgr *reporter.TemplateManager, tracer *observability.DispatchTracer, resolver provider.Resolver) (registered []Tool, cleanup func()) {
	specialistModels := buildSpecialistModels(cfg)
	secretsRoot := cfg.SecretsRoot()
	tools := buildBaseTools(cfg, prov, model, specialistModels, memStore, vecStore, embedProv, registry, resolver)
	tools = appendCalendarTaskTools(secretsRoot, tools, tracer)
	tools, cleanup = appendMCPtools(ctx, cfg, tools)
	tools = appendMemoryTools(memStore, vecStore, embedProv, cfg, tools, tracer)
	tools = appendGoogleTools(cfg, tools, tracer)
	tools = appendGmailTools(cfg, secretsRoot, tools, registry, tmgr, tracer)
	wireSubTools(tools)
	return tools, cleanup
}

// wireSubTools finds the SpawnTool in the list and gives it a safe read-only subset
// of tools for sub-agents to use (excludes spawn itself and side-effecting tools).
func wireSubTools(tools []Tool) {
	var spawn *SpawnTool
	for _, t := range tools {
		if s, ok := t.(*SpawnTool); ok {
			spawn = s
			break
		}
	}
	if spawn == nil {
		return
	}
	sub := make([]Tool, 0, len(tools))
	for _, t := range tools {
		if t.Name() == spawnToolName {
			continue
		}
		if _, telegramOnly := t.(*reminderTool); telegramOnly {
			continue
		}
		if t.Declaration().SideEffecting {
			continue
		}
		sub = append(sub, t)
	}
	spawn.SetSubTools(sub)
}

func buildSpecialistModels(cfg *config.Config) map[string]string {
	specialistModels := make(map[string]string, len(cfg.Agents.Specialists))
	for agentType, sc := range cfg.Agents.Specialists {
		if sc.Model != "" {
			specialistModels[agentType] = sc.Model
		}
	}
	return specialistModels
}

func buildBaseTools(cfg *config.Config, prov provider.Provider, model string, specialistModels map[string]string, memStore *memory.MemoryStore, vecStore *vector.Store, embedProv vector.EmbeddingProvider, registry *ToolRegistry, resolver provider.Resolver) []Tool {
	tools := []Tool{
		newSpawnTool(prov, model, nil, specialistModels, memStore, cfg, resolver),
		NewReadTextFileTool(cfg),
		newShellExecTool(cfg, cfg.ExecTimeout(), registry),
	}
	return appendBrowserTools(cfg, prov, model, tools)
}

//nolint:gochecknoglobals // mockable function for testing
var enumerateMCPToolsFunc = enumerateMCPTools

// appendMCPtools registers MCP tools and returns an idempotent cleanup that
// stops every server it created.
func appendMCPtools(ctx context.Context, cfg *config.Config, tools []Tool) (registered []Tool, cleanup func()) {
	existingNames := make(map[string]bool)
	for _, t := range tools {
		existingNames[t.Name()] = true
	}

	var owned []mcpStopper
	stopAll := func() {
		for _, s := range owned {
			if err := s.stop(); err != nil {
				slog.Warn("mcp: stop failed", "err", err)
			}
		}
	}
	var once sync.Once

	for name, srvCfg := range cfg.Tools.MCPServers {
		env := cfg.MCPEnvFor(name)
		srv := &MCPServer{name: name, cfg: srvCfg, env: env}

		dctx, cancel := context.WithTimeout(ctx, mcpDiscoveryTimeout)
		proxies, err := enumerateMCPToolsFunc(dctx, srv)
		cancel()
		if err != nil {
			slog.Warn("mcp: failed to enumerate tools, registering passthrough", "server", name, "err", err)
			// The passthrough tool builds its own server, so release this one.
			_ = srv.stop()
			fallback := newMCPTool(name, srvCfg, env)
			owned = append(owned, fallback.server)
			tools = append(tools, fallback)
			continue
		}
		owned = append(owned, srv)
		for _, p := range proxies {
			finalName := sanitizeMCPToolName(p.toolName)
			if existingNames[finalName] {
				finalName = sanitizeMCPToolName(srv.serverName()) + "__" + finalName
			}
			existingNames[finalName] = true
			p.decl.Name = finalName

			tools = append(tools, p)
			slog.Info("run: registered MCP proxy tool", "server", name, "tool", p.toolName)
		}
	}
	return tools, func() { once.Do(stopAll) }
}

func appendMemoryTools(memStore *memory.MemoryStore, vecStore *vector.Store, embedProv vector.EmbeddingProvider, cfg *config.Config, tools []Tool, tracer *observability.DispatchTracer) []Tool {
	if memStore != nil {
		tools = append(tools, NewSearchMemoryTool(memStore, tracer))
	}
	if memStore != nil && vecStore != nil && embedProv != nil {
		tools = append(tools, newSearchDocsTool(memStore, vecStore, embedProv, tracer))
	}
	return tools
}

func appendCalendarTaskTools(secretsRoot string, tools []Tool, tracer *observability.DispatchTracer) []Tool {
	return append(tools, []Tool{
		newListCalendarTool(secretsRoot, tracer),
		newCreateCalendarEventTool(secretsRoot, tracer),
		&lookupPrimaryCalendarTool{secretsRoot: secretsRoot, find: google.FindPrimaryCalendarEvents},
		&findPrimaryOpenTimeTool{secretsRoot: secretsRoot, find: google.FindPrimaryOpenTime},
		&rescheduleCalendarTool{secretsRoot: secretsRoot, reschedule: google.ReschedulePrimaryEvent},
		&listTaskListsTool{secretsRoot: secretsRoot, tracer: tracer},
		newListTasksTool(secretsRoot, tracer),
		newCreateTaskTool(secretsRoot, tracer),
		newCompleteTaskTool(secretsRoot, tracer),
		newUpdateTaskTool(secretsRoot, tracer),
	}...)
}

func appendGoogleTools(cfg *config.Config, tools []Tool, tracer *observability.DispatchTracer) []Tool {
	googleKey := cfg.GoogleAPIKey()
	googleCX := cfg.GoogleCX()
	if googleKey != "" && googleCX != "" {
		tools = append(tools, newWebSearchTool(googleKey, googleCX, tracer))
		slog.Info("run: registered google_search tool")
	} else {
		slog.Warn("run: google_search tool disabled -- providers.google.apiKey or customCx not set")
	}
	return tools
}

func appendGmailTools(cfg *config.Config, secretsRoot string, tools []Tool, registry *ToolRegistry, tmgr *reporter.TemplateManager, tracer *observability.DispatchTracer) []Tool {
	if userEmail := cfg.Runtime.UserEmail; userEmail != "" {
		gmailSecrets := filepath.Join(secretsRoot, "gmail")
		tools = append(tools, newSendEmailTool(gmailSecrets, cfg.StorageRoot(), userEmail, registry, tracer, tmgr))
		if cfg.Runtime.GmailReadonly {
			tools = append(tools, newSearchGmailTool(gmailSecrets, tracer))
			tools = append(tools, newReadGmailTool(gmailSecrets, tracer))
			if cfg.Runtime.GmailReplyDrafts {
				tools = append(tools, newDraftReplyTool(gmailSecrets))
			}
			slog.Info("run: registered gmail tools (send, search, read)")
		} else {
			slog.Info("run: registered gmail tools (send only; gmail_readonly=false)")
		}
	} else {
		slog.Warn("run: send_email tool disabled -- runtime.user_email not set in config")
	}
	return tools
}

func appendBrowserTools(cfg *config.Config, prov provider.Provider, model string, tools []Tool) []Tool {
	if cfg.Browser.DebugPort > 0 || cfg.Browser.Headless {
		client, err := browser.NewClient(cfg.Browser)
		if err != nil {
			slog.Warn("browser: failed to initialize client, skipping tools", "err", err)
			return tools
		}
		tools = append(tools,
			browser.NewNavigateTool(client),
			browser.NewScreenshotTool(client),
			browser.NewWaitForTool(client),
			browser.NewExtractTool(client),
			browser.NewGetTextTool(client),
			browser.NewGetTextsTool(client),
			browser.NewClickTool(client),
			browser.NewTypeTool(client),
			newWebExtractTool(cfg, prov, model),
		)
		slog.Info("run: registered browser tools")
	}
	return tools
}

// Tool is a function the agent can invoke during a conversation turn.
type Tool interface {
	// Name returns the function name.
	Name() string

	// Declaration returns the provider-agnostic tool declaration.
	Declaration() provider.ToolDeclaration

	// Execute runs the tool with the supplied arguments.
	// userID is used for workspace and memory isolation (F-073).
	Execute(ctx context.Context, sessionKey, userID string, args map[string]any) (string, error)
}

// ToolRegistry manages a task-scoped JSON registry for tool idempotency.
type ToolRegistry struct {
	mu         sync.Mutex
	storageDir string
	migrator   state.SessionPathMigrator
}

// NewToolRegistry creates a new ToolRegistry rooted in storageDir.
func NewToolRegistry(storageDir string) *ToolRegistry {
	return &ToolRegistry{storageDir: storageDir}
}

type toolRegistryData struct {
	Executions map[string]string `json:"executions"`
}

func (r *ToolRegistry) getPath(sessionKey string) string {
	safeKey := state.SessionPathComponent(sessionKey)
	return filepath.Join(r.storageDir, safeKey, "tool_registry.json")
}

type registryCheckError struct {
	path string
	err  error
}

func (e *registryCheckError) Error() string {
	return fmt.Sprintf("tool registry %s cannot be read: %v. Inspect the file and move it aside to recover; previously recorded actions may repeat", e.path, e.err)
}

func (e *registryCheckError) Unwrap() error { return e.err }

// Check verifies if an executionID has already been recorded for the session.
func (r *ToolRegistry) Check(sessionKey, executionID string) (result string, found bool, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	data, err := r.load(sessionKey)
	if err != nil {
		return "", false, err
	}
	res, ok := data.Executions[executionID]
	return res, ok, nil
}

// Store records a successful tool execution result for an executionID.
func (r *ToolRegistry) Store(sessionKey, executionID, result string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	data, err := r.load(sessionKey)
	if err != nil {
		return err
	}
	data.Executions[executionID] = result
	return r.save(sessionKey, data)
}

func (r *ToolRegistry) load(sessionKey string) (*toolRegistryData, error) {
	if err := r.migrate(sessionKey); err != nil {
		return nil, err
	}
	return r.read(sessionKey)
}

func (r *ToolRegistry) migrate(sessionKey string) error {
	legacy := strings.ReplaceAll(sessionKey, ":", "_")
	if err := r.migrator.Migrate(r.storageDir, legacy, state.SessionPathComponent(sessionKey)); err != nil {
		return fmt.Errorf("migrate registry: %w", err)
	}
	return nil
}

func (r *ToolRegistry) read(sessionKey string) (*toolRegistryData, error) {
	path := r.getPath(sessionKey)
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &toolRegistryData{Executions: make(map[string]string)}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read registry: %w", err)
	}
	var data toolRegistryData
	if err := json.Unmarshal(b, &data); err != nil {
		return nil, fmt.Errorf("unmarshal registry: %w", err)
	}
	if data.Executions == nil {
		return nil, errors.New("invalid registry: executions missing or null")
	}
	return &data, nil
}

func (r *ToolRegistry) save(sessionKey string, data *toolRegistryData) error {
	path := r.getPath(sessionKey)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("mkdir registry: %w", err)
	}
	if err := state.WriteFileJSON(path, data, 0o600); err != nil {
		return fmt.Errorf("write registry: %w", err)
	}
	return nil
}

// checkIdempotency returns a cached result and true if the execution ID was
// already recorded, preventing duplicate side effects.
func checkIdempotency(registry *ToolRegistry, toolName, sessionKey, executionID string) (result string, found bool, err error) {
	if executionID == "" || registry == nil {
		return "", false, nil
	}
	result, found, err = registry.Check(sessionKey, executionID)
	if err != nil {
		failure := &registryCheckError{path: registry.getPath(sessionKey), err: err}
		slog.Error(toolName+": idempotency check failed", "err", failure)
		return "", false, failure
	}
	if found {
		slog.Info(toolName+": idempotency hit", "session", sessionKey, "execution_id", executionID)
	}
	return result, found, nil
}

// storeIdempotency records a successful tool execution result for an executionID.
func storeIdempotency(registry *ToolRegistry, toolName, sessionKey, executionID, result string) string {
	if executionID == "" || registry == nil {
		return result
	}
	if err := registry.Store(sessionKey, executionID, result); err != nil {
		path := registry.getPath(sessionKey)
		slog.Error(toolName+": failed to store idempotency result", "path", path, "err", err)
		return result + fmt.Sprintf("\nWarning: the action completed, but its record could not be saved in %s; a retry may repeat it.", path)
	}
	return result
}
