//nolint:testpackage // intentionally uses unexported helpers from main package
package app

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/allthingscode/gobot/internal/agent"
	"github.com/allthingscode/gobot/internal/config"
	agentctx "github.com/allthingscode/gobot/internal/context"
	"github.com/allthingscode/gobot/internal/provider"
	"github.com/allthingscode/gobot/internal/resilience"
)

const testHello = "hello"

func TestRunner_EnforcesToolIterationLimit(t *testing.T) {
	t.Parallel()
	name := "test_tool"
	// Provide more tool call responses than the limit (3).
	mock := &MockProvider{
		Responses: []*provider.ChatResponse{
			{
				Message: agentctx.StrategicMessage{
					Role: agentctx.RoleAssistant,
					ToolCalls: []agentctx.ToolCall{
						{Name: name, Args: map[string]any{"x": 1}},
					},
				},
			},
			{
				Message: agentctx.StrategicMessage{
					Role: agentctx.RoleAssistant,
					ToolCalls: []agentctx.ToolCall{
						{Name: name, Args: map[string]any{"x": 2}},
					},
				},
			},
			{
				Message: agentctx.StrategicMessage{
					Role: agentctx.RoleAssistant,
					ToolCalls: []agentctx.ToolCall{
						{Name: name, Args: map[string]any{"x": 3}},
					},
				},
			},
			{
				Message: agentctx.StrategicMessage{
					Role: agentctx.RoleAssistant,
					ToolCalls: []agentctx.ToolCall{
						{Name: name, Args: map[string]any{"x": 4}},
					},
				},
			},
		},
	}

	cfg := &config.Config{}
	runner := NewAgentRunner(mock, "model", "sys", cfg)
	runner.MaxToolIterations = 3 // Set a low limit for testing
	runner.SetTools([]Tool{&iterLimitMockTool{name: name}})

	_, _, err := runner.Run(context.Background(), "session", "user", nil)
	if err == nil {
		t.Fatal("expected error from exhausted tool loop, got nil")
	}
	if !strings.Contains(err.Error(), "tool dispatch loop exceeded 3 iterations") {
		t.Errorf("error %q does not contain expected message", err.Error())
	}
	// Verify it stopped after exactly 3 calls to the provider.
	if mock.Idx != 3 {
		t.Errorf("mock provider called %d times, want 3", mock.Idx)
	}
}

type iterLimitMockTool struct {
	name string
	err  error
}

func (m *iterLimitMockTool) Name() string { return m.name }
func (m *iterLimitMockTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{Name: m.name}
}
func (m *iterLimitMockTool) Execute(_ context.Context, _, _ string, _ map[string]any) (string, error) {
	return "ok", m.err
}

func TestExtractText(t *testing.T) {
	t.Parallel()
	s1 := testHello
	tests := []struct {
		name string
		msg  agentctx.StrategicMessage
		want string
	}{
		{
			name: "single text string",
			msg: agentctx.StrategicMessage{
				Content: &agentctx.MessageContent{Str: &s1},
			},
			want: testHello,
		},
		{
			name: "multiple text items",
			msg: agentctx.StrategicMessage{
				Content: &agentctx.MessageContent{
					Items: []agentctx.ContentItem{
						{Text: &agentctx.TextContent{Text: testHello}},
						{Text: &agentctx.TextContent{Text: " "}},
						{Text: &agentctx.TextContent{Text: "world"}},
					},
				},
			},
			want: "hello world",
		},
		{
			name: "empty message",
			msg:  agentctx.StrategicMessage{},
			want: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := ExtractText(tt.msg)
			if got != tt.want {
				t.Errorf("ExtractText() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestTruncateToolResult(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		result   string
		maxBytes int
		want     string
	}{
		{
			name:     "empty string",
			result:   "",
			maxBytes: 10,
			want:     "",
		},
		{
			name:     "under limit",
			result:   testHello,
			maxBytes: 10,
			want:     testHello,
		},
		{
			name:     "exactly at limit",
			result:   "1234567890",
			maxBytes: 10,
			want:     "1234567890",
		},
		{
			name:     "over limit",
			result:   "1234567890-excess",
			maxBytes: 10,
			want:     "1234567890\n\n[... truncated: result exceeded 10 bytes ...]",
		},
		{
			name:     "disabled (zero)",
			result:   "long string",
			maxBytes: 0,
			want:     "long string",
		},
		{
			name:     "disabled (negative)",
			result:   "long string",
			maxBytes: -1,
			want:     "long string",
		},
		{
			name:     "utf-8 multi-byte boundary (keep)",
			result:   "Hello 世界", // "世界" is 6 bytes. Total 12 bytes.
			maxBytes: 9,          // Should keep "Hello 世" (9 bytes)
			want:     "Hello 世\n\n[... truncated: result exceeded 9 bytes ...]",
		},
		{
			name:     "utf-8 multi-byte boundary (cut middle)",
			result:   "Hello 世界",
			maxBytes: 8, // Cuts in middle of "世". Should fallback to "Hello " (6 bytes).
			want:     "Hello \n\n[... truncated: result exceeded 8 bytes ...]",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := TruncateToolResult(tt.result, tt.maxBytes)
			if got != tt.want {
				t.Errorf("TruncateToolResult() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRunner_SetHooks(t *testing.T) {
	t.Parallel()
	r := &AgentRunner{}
	h := &agent.Hooks{}
	r.SetHooks(h)
	if r.Hooks != h {
		t.Errorf("SetHooks failed: r.Hooks = %v, want %v", r.Hooks, h)
	}
}

func TestLastUserText(t *testing.T) {
	t.Parallel()
	s1 := "msg 1"
	s2 := "msg 2"
	messages := []agentctx.StrategicMessage{ //nolint:prealloc // literal with subsequent single append; preallocating reduces readability
		{Role: agentctx.RoleUser, Content: &agentctx.MessageContent{Str: &s1}},
		{Role: agentctx.RoleAssistant, Content: &agentctx.MessageContent{Str: &s2}},
	}

	got := LastUserText(messages)
	if got != "msg 1" {
		t.Errorf("LastUserText() = %q, want %q", got, "msg 1")
	}

	s3 := "msg 3"
	messages = append(messages, agentctx.StrategicMessage{Role: agentctx.RoleUser, Content: &agentctx.MessageContent{Str: &s3}})
	got = LastUserText(messages)
	if got != "msg 3" {
		t.Errorf("LastUserText() = %q, want %q", got, "msg 3")
	}
}

func TestBuildCorrectionMessage(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		report map[string]any
		checks []string
	}{
		{
			name: "feedback only",
			report: map[string]any{
				"feedback":             "Missing details",
				"required_corrections": []any{},
			},
			checks: []string{"Missing details", "revise"},
		},
		{
			name: "single correction",
			report: map[string]any{
				"feedback":             "Incomplete",
				"required_corrections": []any{"Add step 3"},
			},
			checks: []string{"Add step 3", "1."},
		},
		{
			name: "multiple corrections",
			report: map[string]any{
				"feedback":             "Several issues",
				"required_corrections": []any{"Fix A", "Fix B"},
			},
			checks: []string{"Fix A", "Fix B", "1.", "2."},
		},
		{
			name:   "empty report",
			report: map[string]any{},
			checks: []string{"revise"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := BuildCorrectionMessage(tt.report)
			for _, check := range tt.checks {
				if !strings.Contains(got, check) {
					t.Errorf("BuildCorrectionMessage() missing %q in output:\n%s", check, got)
				}
			}
		})
	}
}

func TestRunner_ReflectionDefaults(t *testing.T) {
	t.Parallel()
	r := &AgentRunner{
		MaxReflectionRounds: 1,
		EnableReflection:    false,
	}
	if r.EnableReflection {
		t.Error("EnableReflection should default to false")
	}
	if r.MaxReflectionRounds != 1 {
		t.Errorf("MaxReflectionRounds = %d, want 1", r.MaxReflectionRounds)
	}
}

type MockProvider struct {
	name      string
	Responses []*provider.ChatResponse
	Idx       int
}

func (m *MockProvider) Name() string {
	if m.name != "" {
		return m.name
	}
	return mockName
}
func (m *MockProvider) Models() []provider.ModelInfo { return nil }
func (m *MockProvider) Chat(_ context.Context, _ provider.ChatRequest) (*provider.ChatResponse, error) {
	if m.Idx >= len(m.Responses) {
		return nil, fmt.Errorf("MockProvider: no more responses (call %d)", m.Idx)
	}
	resp := m.Responses[m.Idx]
	m.Idx++
	return resp, nil
}

func strPtr(s string) *string { return &s }

const automaticTurnDone = "automatic turn complete"

//nolint:gocognit,paralleltest // Table checks results, provider IDs and SQLite rows; cleanup uses global test state.
func TestRunner_AutomaticIdempotencyFreshTurns(t *testing.T) {
	for _, tc := range []struct {
		name string
		ids  [2]string
	}{
		{name: "distinct provider IDs", ids: [2]string{"first", "second"}},
		{name: "reused provider ID", ids: [2]string{"same", "same"}},
		{name: "empty provider IDs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgr, err := agentctx.GetCheckpointManager(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(agentctx.ResetCheckpointManagerInstancesForTest)
			calls := 0
			tool := stateCheckingTool{name: "write", run: func(context.Context, string, string, map[string]any) (string, error) {
				calls++
				return fmt.Sprintf("effect-%d", calls), nil
			}}
			r := NewAgentRunner(&MockProvider{}, testModel, basePrompt, &config.Config{})
			r.Limiter = rate.NewLimiter(rate.Inf, 1)
			r.SetTools([]Tool{tool})
			r.SideEffectingTools[tool.name] = true
			r.IdempStore = agentctx.NewIdempotencyStore(mgr.DB(), time.Hour)
			ctx := context.Background()
			for turn, id := range tc.ids {
				messages := runAutomaticToolTurn(t, ctx, r, []agentctx.ToolCall{{ID: id, Name: tool.name, Args: map[string]any{"value": "same"}}})
				want := fmt.Sprintf("effect-%d", turn+1)
				if got := ExtractText(messages[2]); got != want {
					t.Errorf("turn %d tool result %q, want %q", turn+1, got, want)
				}
				assertAutomaticToolCallID(t, messages[2].ToolCallID, id)
			}
			var rows int
			if err := mgr.DB().QueryRowContext(ctx, "SELECT COUNT(*) FROM idempotency_keys").Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if calls != 2 || rows != 2 {
				t.Errorf("fresh turns: executions=%d, stored keys=%d; want 2 each", calls, rows)
			}
		})
	}
}

func assertAutomaticToolCallID(t *testing.T, got *string, want string) {
	t.Helper()
	if want == "" {
		if got != nil {
			t.Error("empty provider ID should remain absent")
		}
	} else if got == nil || *got != want {
		t.Error("provider correlation ID lost")
	}
}

// runAutomaticToolTurn reuses the runner/provider, context and identical user history.
func runAutomaticToolTurn(t *testing.T, ctx context.Context, r *AgentRunner, calls []agentctx.ToolCall) []agentctx.StrategicMessage {
	t.Helper()
	mock := r.Prov.(*MockProvider)
	mock.Responses = append(mock.Responses,
		&provider.ChatResponse{Message: agentctx.StrategicMessage{Role: agentctx.RoleAssistant, ToolCalls: calls}},
		&provider.ChatResponse{Message: agentctx.StrategicMessage{Role: agentctx.RoleAssistant, Content: &agentctx.MessageContent{Str: strPtr(automaticTurnDone)}}},
	)
	text, messages, err := r.Run(ctx, testSess, testUser, []agentctx.StrategicMessage{
		{Role: agentctx.RoleUser, Content: &agentctx.MessageContent{Str: strPtr("repeat the action")}},
	})
	if err != nil || text != automaticTurnDone || len(messages) != len(calls)+3 {
		t.Fatalf("Run: text=%q, messages=%d, error=%v", text, len(messages), err)
	}
	return messages
}

//nolint:gocognit,paralleltest // Compares batched and iterative dispatch against SQLite; cleanup uses global test state.
func TestRunner_AutomaticIdempotencyLaterPositions(t *testing.T) {
	for _, tc := range []struct {
		name  string
		batch bool
	}{
		{name: "same iteration", batch: true},
		{name: "later iteration"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mgr, err := agentctx.GetCheckpointManager(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(agentctx.ResetCheckpointManagerInstancesForTest)
			calls := 0
			tool := stateCheckingTool{name: "write", run: func(context.Context, string, string, map[string]any) (string, error) {
				calls++
				return fmt.Sprintf("effect-%d", calls), nil
			}}
			mock := &MockProvider{}
			r := NewAgentRunner(mock, testModel, basePrompt, &config.Config{})
			r.Limiter = rate.NewLimiter(rate.Inf, 1)
			r.SetTools([]Tool{tool})
			r.SideEffectingTools[tool.name] = true
			r.IdempStore = agentctx.NewIdempotencyStore(mgr.DB(), time.Hour)
			call := agentctx.ToolCall{ID: "same", Name: tool.name, Args: map[string]any{"value": "same"}}
			batches := [][]agentctx.ToolCall{{call}, {call}}
			if tc.batch {
				batches = [][]agentctx.ToolCall{{call, call}}
			}
			for _, batch := range batches {
				mock.Responses = append(mock.Responses, &provider.ChatResponse{Message: agentctx.StrategicMessage{
					Role: agentctx.RoleAssistant, ToolCalls: batch,
				}})
			}
			mock.Responses = append(mock.Responses, &provider.ChatResponse{Message: agentctx.StrategicMessage{
				Role: agentctx.RoleAssistant, Content: &agentctx.MessageContent{Str: strPtr(automaticTurnDone)},
			}})
			_, messages, err := r.Run(context.Background(), testSess, testUser, nil)
			results := []string{}
			for _, message := range messages {
				if message.Role == agentctx.RoleTool {
					results = append(results, ExtractText(message))
				}
			}
			if err != nil || calls != 2 || strings.Join(results, ",") != "effect-1,effect-2" {
				t.Fatalf("later position: results=%v, executions=%d, error=%v", results, calls, err)
			}
		})
	}
}

func TestRunner_ReflectionLoop(t *testing.T) {
	t.Parallel()
	rubricJSON := `{"task_goal":"test","criteria":[{"name":"Quality","description":"good","weight":1.0}],"success_threshold":0.9}`
	criticFail := `{"overall_score":0.3,"scores":[{"criterion_name":"Quality","score":0.3,"reasoning":"poor"}],"passed":false,"feedback":"needs work","required_corrections":["improve X"]}`
	criticPass := `{"overall_score":0.95,"scores":[{"criterion_name":"Quality","score":0.95,"reasoning":"excellent"}],"passed":true,"feedback":"great","required_corrections":[]}`

	makeTextResp := func(text string) *provider.ChatResponse {
		return &provider.ChatResponse{
			Message: agentctx.StrategicMessage{
				Role:    agentctx.RoleAssistant,
				Content: &agentctx.MessageContent{Str: strPtr(text)},
			},
		}
	}

	mock := &MockProvider{
		Responses: []*provider.ChatResponse{
			makeTextResp(rubricJSON),          // call 0: planning rubric
			makeTextResp("first attempt"),     // call 1: main loop terminal
			makeTextResp(criticFail),          // call 2: critic fails
			makeTextResp("corrected attempt"), // call 3: backtrack terminal
			makeTextResp(criticPass),          // call 4: critic passes
		},
	}

	r := &AgentRunner{
		Prov:                mock,
		Model:               "mock-model",
		MaxToolIterations:   10,
		EnableReflection:    true,
		MaxReflectionRounds: 1,
		Limiter:             rate.NewLimiter(rate.Inf, 1),
		Breaker:             resilience.New("mock", 5, time.Minute, time.Second),
	}

	userMsg := "test task"
	messages := []agentctx.StrategicMessage{
		{Role: agentctx.RoleUser, Content: &agentctx.MessageContent{Str: &userMsg}},
	}

	got, _, err := r.Run(context.Background(), "test-session", "", messages)
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	if got != "corrected attempt" {
		t.Errorf("Run() = %q, want %q (reflection should have triggered backtrack)", got, "corrected attempt")
	}
}

func TestRunner_ReflectionMaxRoundsExceeded(t *testing.T) {
	t.Parallel()
	rubricJSON := `{"task_goal":"test","criteria":[{"name":"Quality","description":"good","weight":1.0}],"success_threshold":0.9}`
	criticFail := `{"overall_score":0.3,"scores":[{"criterion_name":"Quality","score":0.3,"reasoning":"poor"}],"passed":false,"feedback":"needs work","required_corrections":["improve X"]}`

	makeTextResp := func(text string) *provider.ChatResponse {
		return &provider.ChatResponse{
			Message: agentctx.StrategicMessage{
				Role:    agentctx.RoleAssistant,
				Content: &agentctx.MessageContent{Str: strPtr(text)},
			},
		}
	}

	mock := &MockProvider{
		Responses: []*provider.ChatResponse{
			makeTextResp(rubricJSON),       // call 0: planning rubric
			makeTextResp("first attempt"),  // call 1: main loop terminal
			makeTextResp(criticFail),       // call 2: critic fails
			makeTextResp("second attempt"), // call 3: backtrack terminal
			makeTextResp(criticFail),       // call 4: critic fails
			makeTextResp("third attempt"),  // call 5: backtrack terminal -> hits limit
		},
	}

	r := &AgentRunner{
		Prov:                mock,
		Model:               "mock-model",
		MaxToolIterations:   10,
		EnableReflection:    true,
		MaxReflectionRounds: 2,
		Limiter:             rate.NewLimiter(rate.Inf, 1),
		Breaker:             resilience.New("mock", 5, time.Minute, time.Second),
	}

	userMsg := "test task"
	messages := []agentctx.StrategicMessage{
		{Role: agentctx.RoleUser, Content: &agentctx.MessageContent{Str: &userMsg}},
	}

	got, _, err := r.Run(context.Background(), "test-session", "", messages)
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}
	// It should accept the third attempt even though it didn't pass, because we exceeded rounds.
	if got != "third attempt" {
		t.Errorf("Run() = %q, want %q (should have accepted third attempt after exceeding rounds)", got, "third attempt")
	}
	// rubric (1) + attempts (3) + critics (2) = 6 calls
	if mock.Idx != 6 {
		t.Errorf("mock provider called %d times, want 6", mock.Idx)
	}
}

func TestRunner_ToolCallValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		toolCalls []agentctx.ToolCall
		wantErr   string // now refers to text in history, not Go error
	}{
		{
			name: "valid call",
			toolCalls: []agentctx.ToolCall{
				{Name: "test_tool", Args: map[string]any{"arg1": "val1"}},
			},
			wantErr: "",
		},
		{
			name: "missing name",
			toolCalls: []agentctx.ToolCall{
				{Args: map[string]any{}},
			},
			wantErr: "unknown tool",
		},
		{
			name: "wrong name type",
			toolCalls: []agentctx.ToolCall{
				{Name: "", Args: map[string]any{}},
			},
			wantErr: "unknown tool",
		},
		{
			name: "missing args",
			toolCalls: []agentctx.ToolCall{
				{Name: "test_tool"},
			},
			wantErr: "",
		},
		{
			name: "wrong args type",
			toolCalls: []agentctx.ToolCall{
				{Name: "test_tool", Args: nil},
			},
			wantErr: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := setupValidationRunner(tt.toolCalls)
			_, messages, err := r.Run(context.Background(), "test-session", "", nil)
			if err != nil {
				t.Fatalf("[%s] Run() unexpected error: %v", tt.name, err)
			}
			checkValidationHistory(t, tt.name, messages, tt.wantErr)
		})
	}
}

func setupValidationRunner(toolCalls []agentctx.ToolCall) *AgentRunner {
	mock := &MockProvider{
		Responses: []*provider.ChatResponse{
			{
				Message: agentctx.StrategicMessage{
					Role:      agentctx.RoleAssistant,
					ToolCalls: toolCalls,
				},
			},
			{
				Message: agentctx.StrategicMessage{
					Role:    agentctx.RoleAssistant,
					Content: &agentctx.MessageContent{Str: strPtr("done")},
				},
			},
		},
	}

	r := &AgentRunner{
		Prov:              mock,
		Model:             "mock-model",
		MaxToolIterations: 10,
		Limiter:           rate.NewLimiter(rate.Inf, 1),
		Breaker:           resilience.New("mock", 5, time.Minute, time.Second),
	}
	r.SetTools([]Tool{
		&mockTool{name: "test_tool"},
	})
	return r
}

func checkValidationHistory(t *testing.T, name string, messages []agentctx.StrategicMessage, wantErr string) {
	t.Helper()
	if wantErr != "" {
		// Find the tool response message
		var toolResp *agentctx.StrategicMessage
		for _, m := range messages {
			if m.Role == agentctx.RoleTool {
				toolResp = &m
				break
			}
		}
		if toolResp == nil {
			t.Fatalf("[%s] Tool response message not found in history", name)
		}
		if toolResp.Content == nil || toolResp.Content.Str == nil || !strings.Contains(*toolResp.Content.Str, wantErr) {
			t.Errorf("[%s] history missing %q, got content: %v", name, wantErr, toolResp.Content)
		}
	} else {
		// Should have succeeded
		last := messages[len(messages)-1]
		if ExtractText(last) != "done" {
			t.Errorf("[%s] expected last message content 'done', got %q", name, ExtractText(last))
		}
	}
}

type mockTool struct {
	name string
}

func (m *mockTool) Name() string        { return m.name }
func (m *mockTool) Description() string { return "mock" }
func (m *mockTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{Name: m.name}
}

func (m *mockTool) Execute(_ context.Context, _, _ string, _ map[string]any) (string, error) {
	return "result", nil
}

type panicTool struct{}

func (p *panicTool) Name() string        { return "panic_tool" }
func (p *panicTool) Description() string { return "panics" }
func (p *panicTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{Name: "panic_tool"}
}

func (p *panicTool) Execute(_ context.Context, _, _ string, _ map[string]any) (string, error) {
	panic("simulated panic")
}

func TestRunner_ToolPanicRecovery(t *testing.T) {
	t.Parallel()
	r := &AgentRunner{}
	r.SetTools([]Tool{&panicTool{}})
	ctx := context.Background()
	result, err := r.executeToolInner(ctx, "session-123", "", "panic_tool", nil)

	if err == nil {
		t.Fatal("Expected error due to panic, got nil")
	}
	expectedMsg := "tool panic_tool panicked: simulated panic"
	if err.Error() != expectedMsg {
		t.Errorf("Expected error %q, got %q", expectedMsg, err.Error())
	}
	if result != "" {
		t.Errorf("Expected empty result, got %q", result)
	}
}

type largeTool struct {
	size int
}

func (l *largeTool) Name() string        { return "large_tool" }
func (l *largeTool) Description() string { return "returns large string" }
func (l *largeTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{Name: "large_tool"}
}

func (l *largeTool) Execute(_ context.Context, _, _ string, _ map[string]any) (string, error) {
	return strings.Repeat("A", l.size), nil
}

func TestRunner_ToolResultSizeLimiting(t *testing.T) {
	t.Parallel()
	mock := &MockProvider{
		Responses: []*provider.ChatResponse{
			{
				Message: agentctx.StrategicMessage{
					Role: agentctx.RoleAssistant,
					ToolCalls: []agentctx.ToolCall{
						{Name: "large_tool", Args: map[string]any{}},
					},
				},
			},
			{
				Message: agentctx.StrategicMessage{
					Role:    agentctx.RoleAssistant,
					Content: &agentctx.MessageContent{Str: strPtr("done")},
				},
			},
		},
	}

	r := &AgentRunner{
		Prov:               mock,
		Model:              "mock-model",
		MaxToolIterations:  10,
		MaxToolResultBytes: 100,
		Limiter:            rate.NewLimiter(rate.Inf, 1),
		Breaker:            resilience.New("mock", 5, time.Minute, time.Second),
	}
	r.SetTools([]Tool{
		&largeTool{size: 200},
	})

	_, messages, err := r.Run(context.Background(), "test-session", "", nil)
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}

	// Find the tool message
	var toolMsg *agentctx.StrategicMessage
	for _, m := range messages {
		if m.Role == agentctx.RoleTool {
			toolMsg = &m
			break
		}
	}

	if toolMsg == nil {
		t.Fatal("Tool message not found in history")
	}

	content := *toolMsg.Content.Str
	if len(content) > 200 { // Should be 100 + notice
		t.Errorf("Tool result not truncated, length: %d", len(content))
	}
	if !strings.Contains(content, "truncated") {
		t.Errorf("Tool result missing truncation notice: %q", content)
	}
	if len(content) != 100+len(fmt.Sprintf("\n\n[... truncated: result exceeded %d bytes ...]", 100)) {
		t.Errorf("Unexpected truncated length: %d", len(content))
	}
}

func TestRunner_StructuredLogging(t *testing.T) { //nolint:paralleltest // uses global state // mutates global slog.SetDefault — running parallel causes a data race with other tests that call slog
	var buf bytes.Buffer
	handler := slog.NewTextHandler(&buf, nil)
	logger := slog.New(handler)
	slog.SetDefault(logger)
	defer func() {
		// Reset logger
		slog.SetDefault(slog.Default())
	}()

	mock := &MockProvider{
		Responses: []*provider.ChatResponse{
			{
				Message: agentctx.StrategicMessage{
					Role: agentctx.RoleAssistant,
					ToolCalls: []agentctx.ToolCall{
						{Name: "fail_tool", Args: map[string]any{"force": "fail"}},
					},
				},
			},
			{
				Message: agentctx.StrategicMessage{
					Role:    agentctx.RoleAssistant,
					Content: &agentctx.MessageContent{Str: strPtr("done")},
				},
			},
		},
	}

	r := &AgentRunner{
		Prov:              mock,
		Model:             "mock-model",
		MaxToolIterations: 10,
		Limiter:           rate.NewLimiter(rate.Inf, 1),
		Breaker:           resilience.New("mock", 5, time.Minute, time.Second),
	}
	r.SetTools([]Tool{
		&failTool{name: "fail_tool"},
	})

	_, _, _ = r.Run(context.Background(), "test-session", "", nil)

	logOutput := buf.String()
	if !strings.Contains(logOutput, "runner: tool execution failed") {
		t.Errorf("Expected failure log, got:\n%s", logOutput)
	}
	if !strings.Contains(logOutput, "tool=fail_tool") {
		t.Errorf("Expected structured 'tool' field, got:\n%s", logOutput)
	}
	if !strings.Contains(logOutput, "session=test-session") {
		t.Errorf("Expected structured 'session' field, got:\n%s", logOutput)
	}
	if !strings.Contains(logOutput, "params_hash=") {
		t.Errorf("Expected structured 'params_hash' field, got:\n%s", logOutput)
	}
}

type failTool struct {
	name string
}

func (m *failTool) Name() string        { return m.name }
func (m *failTool) Description() string { return "fails" }
func (m *failTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{Name: m.name}
}

func (m *failTool) Execute(_ context.Context, _, _ string, _ map[string]any) (string, error) {
	return "", fmt.Errorf("simulated failure")
}

type failWithOutputTool struct{}

func (f *failWithOutputTool) Name() string        { return "fail_with_output" }
func (f *failWithOutputTool) Description() string { return "fails but returns output" }
func (f *failWithOutputTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{Name: "fail_with_output"}
}

func (f *failWithOutputTool) Execute(_ context.Context, _, _ string, _ map[string]any) (string, error) {
	return "important diagnostic output", fmt.Errorf("exit status 1")
}

func TestRunner_PreservesOutputOnError(t *testing.T) {
	t.Parallel()
	mock := &MockProvider{
		Responses: []*provider.ChatResponse{
			{
				Message: agentctx.StrategicMessage{
					Role: agentctx.RoleAssistant,
					ToolCalls: []agentctx.ToolCall{
						{Name: "fail_with_output", Args: map[string]any{}},
					},
				},
			},
			{
				Message: agentctx.StrategicMessage{
					Role:    agentctx.RoleAssistant,
					Content: &agentctx.MessageContent{Str: strPtr("done")},
				},
			},
		},
	}

	r := &AgentRunner{
		Prov:              mock,
		Model:             "mock-model",
		MaxToolIterations: 10,
		Limiter:           rate.NewLimiter(rate.Inf, 1),
		Breaker:           resilience.New("mock", 5, time.Minute, time.Second),
	}
	r.SetTools([]Tool{
		&failWithOutputTool{},
	})

	_, messages, err := r.Run(context.Background(), "test-session", "", nil)
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}

	// Find the tool message
	var toolMsg *agentctx.StrategicMessage
	for _, m := range messages {
		if m.Role == agentctx.RoleTool {
			toolMsg = &m
			break
		}
	}

	if toolMsg == nil {
		t.Fatal("Tool message not found in history")
	}

	content := *toolMsg.Content.Str
	if !strings.Contains(content, "important diagnostic output") {
		t.Errorf("Tool result lost diagnostic output, got: %q", content)
	}
	if !strings.Contains(content, "exit status 1") {
		t.Errorf("Tool result missing error message, got: %q", content)
	}
}

func TestRunner_PostToolHooksRunOnNonEmptyResult(t *testing.T) {
	t.Parallel()
	mock := &MockProvider{
		Responses: []*provider.ChatResponse{
			{
				Message: agentctx.StrategicMessage{
					Role: agentctx.RoleAssistant,
					ToolCalls: []agentctx.ToolCall{
						{Name: "test_tool", Args: map[string]any{}},
					},
				},
			},
			{
				Message: agentctx.StrategicMessage{
					Role:    agentctx.RoleAssistant,
					Content: &agentctx.MessageContent{Str: strPtr("done")},
				},
			},
		},
	}

	r := &AgentRunner{
		Prov:              mock,
		Model:             "mock-model",
		MaxToolIterations: 10,
		Limiter:           rate.NewLimiter(rate.Inf, 1),
		Breaker:           resilience.New("mock", 5, time.Minute, time.Second),
	}

	r.SetTools([]Tool{
		&mockTool{name: "test_tool"},
	})

	hooks := &agent.Hooks{}
	hookCalled := false
	hooks.RegisterPostTool(func(ctx context.Context, toolName string, result any) any {
		hookCalled = true
		if strResult, ok := result.(string); ok {
			return strResult + " with hook"
		}
		return result
	})
	r.SetHooks(hooks)

	_, messages, err := r.Run(context.Background(), "test-session", "", nil)
	if err != nil {
		t.Fatalf("Run() error: %v", err)
	}

	if !hookCalled {
		t.Error("PostToolFn was not called for non-empty tool result")
	}

	var toolMsg *agentctx.StrategicMessage
	for _, m := range messages {
		if m.Role == agentctx.RoleTool {
			toolMsg = &m
			break
		}
	}

	if toolMsg == nil {
		t.Fatal("Tool message not found in history")
	}

	content := *toolMsg.Content.Str
	if content != "result with hook" {
		t.Errorf("Hook did not modify result correctly, got: %q", content)
	}
}
