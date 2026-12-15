//nolint:testpackage // requires internal tool and executor injection
package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/allthingscode/gobot/internal/config"
	agentctx "github.com/allthingscode/gobot/internal/context"
	"github.com/allthingscode/gobot/internal/integrations/google"
	"github.com/allthingscode/gobot/internal/provider"
	"github.com/allthingscode/gobot/internal/sandbox"
)

const registryFaultDone = "done"

type registryFaultExecutor struct{ run func() }

func (e registryFaultExecutor) Run(_ context.Context, _ string, _ []string) (string, error) {
	e.run()
	return registryFaultDone, nil
}

type registryFaultSender struct{ send func() }

func (s registryFaultSender) Send(_ context.Context, _ string, _ google.EmailContent) error {
	s.send()
	return nil
}

func TestRegistryErrorsStopToolsAndReportPostEffectFailure(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"shell", "email"} {
		for _, phase := range []string{"before", "after"} {
			t.Run(kind+"/"+phase, func(t *testing.T) {
				t.Parallel()
				checkRegistryToolFault(t, kind, phase)
			})
		}
	}
}

func checkRegistryToolFault(t *testing.T, kind, phase string) {
	t.Helper()
	registry := NewToolRegistry(t.TempDir())
	path := registry.getPath("session")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	corrupt := func() {
		t.Helper()
		if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if phase == "before" {
		corrupt()
	}
	effects := 0
	effect := func() {
		effects++
		if phase == "after" {
			corrupt()
		}
	}
	tool, args := registryFaultTool(t, kind, registry, effect)
	result, err := tool.Execute(context.Background(), "session", "user", args)
	checkRegistryFaultResult(t, kind, phase, path, tool, args, result, err, &effects)
}

func registryFaultTool(t *testing.T, kind string, registry *ToolRegistry, effect func()) (faultTool Tool, faultArgs map[string]any) {
	t.Helper()
	var tool Tool
	args := map[string]any{"execution_id": "id"}
	if kind == "shell" {
		cfg := &config.Config{}
		cfg.Runtime.StorageRoot = t.TempDir()
		shellTool := newShellExecTool(cfg, 0, registry)
		shellTool.newExec = func(sandbox.Config) sandbox.Executor { return registryFaultExecutor{run: effect} }
		args["command"] = "example"
		tool = shellTool
	} else {
		emailTool := newSendEmailTool(t.TempDir(), t.TempDir(), "user@example.com", registry, nil, nil)
		emailTool.sendFactory = func(context.Context, string) (emailSender, error) { return registryFaultSender{send: effect}, nil }
		args["subject"], args[draftBodyArg] = "subject", draftBodyArg
		tool = emailTool
	}
	return tool, args
}

func checkRegistryFaultResult(t *testing.T, kind, phase, path string, tool Tool, args map[string]any, result string, err error, effects *int) {
	t.Helper()
	if phase == "before" {
		if err == nil || *effects != 0 || !strings.Contains(err.Error(), path) || !strings.Contains(err.Error(), "move it aside") {
			t.Fatalf("effects = %d, error = %v", *effects, err)
		}
		if err := os.Rename(path, path+".damaged"); err != nil {
			t.Fatal(err)
		}
		if _, err := tool.Execute(context.Background(), "session", "user", args); err != nil || *effects != 1 {
			t.Fatalf("recovered effects = %d, error = %v", *effects, err)
		}
		return
	}
	if err != nil || *effects != 1 || !strings.Contains(result, "retry may repeat it") || !strings.Contains(result, path) || !strings.Contains(result, "action completed") {
		t.Fatalf("effects = %d, result = %q, error = %v", *effects, result, err)
	}
	expected := registryFaultDone
	if kind == "email" {
		expected = "Email sent to user@example.com: subject"
	}
	if !strings.HasPrefix(result, expected+"\nWarning:") {
		t.Fatalf("successful result lost: %q", result)
	}
}

func TestRegistryFailureReachesChat(t *testing.T) {
	t.Parallel()
	registry := NewToolRegistry(t.TempDir())
	path := registry.getPath("session")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	tool := newSendEmailTool(t.TempDir(), t.TempDir(), "user@example.com", registry, nil, nil)
	mock := &MockProvider{Responses: []*provider.ChatResponse{{Message: agentctx.StrategicMessage{
		Role: agentctx.RoleAssistant, ToolCalls: []agentctx.ToolCall{{Name: tool.Name(), Args: map[string]any{
			"execution_id": "id", "subject": "subject", draftBodyArg: draftBodyArg,
		}}},
	}}}}
	runner := NewAgentRunner(mock, "model", "", &config.Config{})
	runner.SetTools([]Tool{tool})
	reply, messages, err := runner.Run(context.Background(), "session", "user", nil)
	if err != nil || !strings.Contains(reply, path) || !strings.Contains(reply, "move it aside") {
		t.Fatalf("reply = %q, error = %v", reply, err)
	}
	if len(messages) != 1 || messages[0].Content == nil || *messages[0].Content.Str != reply {
		t.Fatalf("chat history = %#v", messages)
	}
}
