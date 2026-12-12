//nolint:testpackage // intentionally uses unexported helpers from main package
package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/allthingscode/gobot/internal/agent"
	"github.com/allthingscode/gobot/internal/config"
	agentctx "github.com/allthingscode/gobot/internal/context"
	"github.com/allthingscode/gobot/internal/integrations/google"
	"github.com/allthingscode/gobot/internal/observability"
	"github.com/allthingscode/gobot/internal/provider"
)

func TestPrimaryCalendarLookupTool(t *testing.T) {
	t.Parallel()
	for _, query := range []string{"planning", "", "denied"} {
		t.Run(query, func(t *testing.T) {
			t.Parallel()
			tool := &lookupPrimaryCalendarTool{find: func(_ context.Context, _, query string) ([]google.PrimaryCalendarEvent, error) {
				if query == "denied" {
					return nil, fmt.Errorf("scope denied")
				}
				return []google.PrimaryCalendarEvent{fetchedCalendarEvent("first-match"), fetchedCalendarEvent("second-match")}, nil
			}}
			assertPrimaryLookupTool(t, tool, query)
		})
	}
}

func assertPrimaryLookupTool(t *testing.T, tool *lookupPrimaryCalendarTool, query string) {
	t.Helper()
	out, err := tool.Execute(context.Background(), "telegram:123", "", map[string]any{"query": query})
	if query != "planning" {
		if err == nil {
			t.Fatal("expected lookup failure")
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"primary", "first-match", "second-match", "Human selection required", "2026-11-01T10:00:00-06:00"} {
		if !strings.Contains(out, want) {
			t.Errorf("lookup omitted %q", want)
		}
	}
}

func TestRescheduleToolFailsClosed(t *testing.T) {
	t.Parallel()
	tool := &rescheduleCalendarTool{reschedule: func(context.Context, string, string, string, string, func(context.Context, google.PrimaryCalendarEvent) error) error {
		t.Error("unapproved invocation reached integration")
		return nil
	}}
	for _, change := range []string{"shared calendar", "missing calendar", "missing event", "missing approval service", "direct execution"} {
		t.Run(change, func(t *testing.T) {
			t.Parallel()
			args := calendarRescheduleArgs()
			switch change {
			case "shared calendar":
				args["calendar_id"] = "shared"
			case "missing calendar":
				delete(args, "calendar_id")
			case "missing event":
				delete(args, "event_id")
			}
			var err error
			if change == "direct execution" {
				_, err = tool.Execute(context.Background(), "telegram:123", "", args)
			} else {
				_, err = tool.executeApproved(context.Background(), "telegram:123", args, nil)
			}
			if err == nil {
				t.Fatal("unapproved invocation succeeded")
			}
		})
	}
}

func TestWebSearchTool(t *testing.T) {
	t.Parallel()
	// Mock Google Search API
	mux := http.NewServeMux()
	mux.HandleFunc("/", mockGoogleSearchHandler)

	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	type testCase struct {
		name    string
		apiKey  string
		cx      string
		args    map[string]any
		wantErr bool
		errSub  string
		wantSub string
	}
	tests := []testCase{
		{
			name:    "BasicSearch",
			apiKey:  "test-key",
			cx:      "test-cx",
			args:    map[string]any{"query": "gobot"},
			wantSub: "Gobot GitHub",
		},
		{
			name:    "EmptyResults",
			apiKey:  "test-key",
			cx:      "test-cx",
			args:    map[string]any{"query": "empty"},
			wantSub: "No results found.",
		},
		{
			name:    "MissingQuery",
			apiKey:  "test-key",
			cx:      "test-cx",
			args:    map[string]any{},
			wantErr: true,
			errSub:  "query is required",
		},
		{
			name:    "InvalidAuth",
			apiKey:  "bad-key",
			cx:      "bad-cx",
			args:    map[string]any{"query": "any"},
			wantErr: true,
			errSub:  "invalid key or cx",
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tool := newWebSearchTool(tt.apiKey, tt.cx, nil)
			tool.baseURL = server.URL // Override for testing

			res, err := tool.Execute(context.Background(), "test-session", "", tt.args)
			validateWebSearchResult(t, tt, res, err)
		})
	}
}

func mockGoogleSearchHandler(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	cx := r.URL.Query().Get("cx")
	query := r.URL.Query().Get("q")

	if key != "test-key" || cx != "test-cx" {
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error": map[string]any{"message": "invalid key or cx"},
		})
		return
	}

	if query == "empty" {
		_ = json.NewEncoder(w).Encode(google.SearchResponse{Items: []google.SearchResult{}})
		return
	}

	resp := google.SearchResponse{
		Items: []google.SearchResult{
			{
				Title:   "Gobot GitHub",
				Link:    "https://github.com/allthingscode/gobot",
				Snippet: "Go-native strategic agent.",
			},
			{
				Title:   "Golang Home",
				Link:    "https://go.dev",
				Snippet: "Build simple, secure, and maintainable systems.",
			},
		},
	}
	_ = json.NewEncoder(w).Encode(resp)
}

func validateWebSearchResult(t *testing.T, tt struct {
	name    string
	apiKey  string
	cx      string
	args    map[string]any
	wantErr bool
	errSub  string
	wantSub string
}, res string, err error) {
	t.Helper()
	if (err != nil) != tt.wantErr {
		t.Fatalf("Execute() error = %v, wantErr %v", err, tt.wantErr)
	}
	if tt.wantErr && tt.errSub != "" && !strings.Contains(err.Error(), tt.errSub) {
		t.Errorf("Execute() error = %v, want error containing %q", err, tt.errSub)
	}
	if !tt.wantErr && tt.wantSub != "" && !strings.Contains(res, tt.wantSub) {
		t.Errorf("Execute() = %q, want it to contain %q", res, tt.wantSub)
	}
}

func TestCompleteTaskTool_Name(t *testing.T) {
	t.Parallel()
	tool := newCompleteTaskTool("/tmp/secrets", nil)
	if tool.Name() != completeTaskToolName {
		t.Errorf("Name() = %q, want %q", tool.Name(), completeTaskToolName)
	}
}

func TestCompleteTaskTool_MissingTaskID(t *testing.T) {
	t.Parallel()
	tool := newCompleteTaskTool("/tmp/secrets", nil)
	_, err := tool.Execute(context.Background(), "session:1", "", map[string]any{"task_id": ""})
	if err == nil {
		t.Fatal("expected error for missing task_id, got nil")
	}
	if !strings.Contains(err.Error(), "task_id is required") {
		t.Errorf("error %q should contain 'task_id is required'", err.Error())
	}
}

func TestUpdateTaskTool_Name(t *testing.T) {
	t.Parallel()
	tool := newUpdateTaskTool("/tmp/secrets", nil)
	if tool.Name() != updateTaskToolName {
		t.Errorf("Name() = %q, want %q", tool.Name(), updateTaskToolName)
	}
}

func TestUpdateTaskTool_MissingTaskID(t *testing.T) {
	t.Parallel()
	tool := newUpdateTaskTool("/tmp/secrets", nil)
	_, err := tool.Execute(context.Background(), "session:1", "", map[string]any{
		"task_id": "",
		"title":   "something",
	})
	if err == nil {
		t.Fatal("expected error for missing task_id, got nil")
	}
	if !strings.Contains(err.Error(), "task_id is required") {
		t.Errorf("error %q should contain 'task_id is required'", err.Error())
	}
}

func TestCompleteTaskTool_Declaration(t *testing.T) {
	t.Parallel()
	tool := newCompleteTaskTool("/tmp/secrets", nil)
	decl := tool.Declaration()

	props, _ := decl.Parameters["properties"].(map[string]any)
	if _, ok := props["task_id"]; !ok {
		t.Error("Declaration missing task_id parameter")
	}
	found := false
	reqs, _ := decl.Parameters["required"].([]string)
	for _, r := range reqs {
		if r == "task_id" {
			found = true
		}
	}
	if !found {
		t.Error("task_id must be in Required")
	}
}

func TestUpdateTaskTool_Declaration(t *testing.T) {
	t.Parallel()
	tool := newUpdateTaskTool("/tmp/secrets", nil)
	decl := tool.Declaration()

	props, _ := decl.Parameters["properties"].(map[string]any)
	for _, p := range []string{"task_id", "title", "notes", "due", "tasklist_id"} {
		if _, ok := props[p]; !ok {
			t.Errorf("Declaration missing parameter %q", p)
		}
	}
	reqs, _ := decl.Parameters["required"].([]string)
	if len(reqs) != 1 || reqs[0] != "task_id" {
		t.Errorf("Required should be [task_id], got %v", reqs)
	}
}

type googleSearchTransport func(*http.Request) (*http.Response, error)

func (f googleSearchTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

const googleSearchSyntheticKey = "synthetic/key+ secret"

func failingSearchTool(traced, redirect bool, cause error) *WebSearchTool {
	var tracer *observability.DispatchTracer
	if traced {
		tracer = observability.NewDispatchTracer(nil)
	}
	tool := newWebSearchTool(googleSearchSyntheticKey, "cx", tracer)
	tool.baseURL = "https://search.invalid/search"
	tool.httpClient = &http.Client{
		Transport: googleSearchTransport(func(r *http.Request) (*http.Response, error) {
			if redirect {
				return &http.Response{StatusCode: 302, Header: http.Header{"Location": {r.URL.String() + "&redirect=1"}}, Body: http.NoBody}, nil
			}
			return nil, fmt.Errorf("request %s: %w", r.URL, cause)
		}),
		CheckRedirect: func(r *http.Request, _ []*http.Request) error { return fmt.Errorf("redirect %s: %w", r.URL, cause) },
	}
	return tool
}

func assertSafeGoogleSearch(t *testing.T, text string) {
	t.Helper()
	for _, required := range []string{"google_search", "search request", "transport or redirect failure"} {
		if !strings.Contains(text, required) {
			t.Fatalf("missing %q in %q", required, text)
		}
	}
	for _, secret := range []string{googleSearchSyntheticKey, url.QueryEscape(googleSearchSyntheticKey), "https://search.invalid", "key="} {
		if strings.Contains(text, secret) {
			t.Fatalf("disclosed %q in %q", secret, text)
		}
	}
}

//nolint:gocognit // Matrix checks both tracing paths against all error classifications.
func TestWebSearchSafeErrors(t *testing.T) {
	t.Parallel()
	sentinel := errors.New("offline sentinel")
	for _, traced := range []bool{false, true} {
		for _, cause := range []error{sentinel, context.Canceled, context.DeadlineExceeded, &net.DNSError{IsTimeout: true}} {
			t.Run(fmt.Sprintf("traced=%v/%v", traced, cause), func(t *testing.T) {
				t.Parallel()
				tool := failingSearchTool(traced, false, cause)
				_, err := tool.Execute(context.Background(), "session", "user", map[string]any{"query": "q"})
				if err == nil || !errors.Is(err, cause) {
					t.Fatalf("lost cause: %v", err)
				}
				assertSafeGoogleSearch(t, err.Error())
				var timeout net.Error
				if errors.As(cause, &timeout) {
					var got net.Error
					if !errors.As(err, &got) || !got.Timeout() {
						t.Fatal("lost timeout")
					}
				}
			})
		}
	}
}

type googleSearchProvider struct{ requests []provider.ChatRequest }

func (*googleSearchProvider) Name() string                 { return "offline-search" }
func (*googleSearchProvider) Models() []provider.ModelInfo { return nil }
func (p *googleSearchProvider) Chat(_ context.Context, req provider.ChatRequest) (*provider.ChatResponse, error) {
	p.requests = append(p.requests, req)
	if len(p.requests) == 1 {
		return &provider.ChatResponse{Message: agentctx.StrategicMessage{Role: agentctx.RoleAssistant, ToolCalls: []agentctx.ToolCall{{ID: "search-1", Name: webSearchToolName, Args: map[string]any{"query": "q"}}}}}, nil
	}
	text := "Search is unavailable."
	return &provider.ChatResponse{Message: agentctx.StrategicMessage{Role: agentctx.RoleAssistant, Content: &agentctx.MessageContent{Str: &text}}}, nil
}

func assertGoogleSearchToolMessage(t *testing.T, messages []agentctx.StrategicMessage) {
	t.Helper()
	found := false
	for _, msg := range messages {
		if msg.Role == agentctx.RoleTool {
			found = true
			text := ExtractText(msg)
			if !strings.Contains(text, "TOOL_ERROR [google_search]") {
				t.Fatalf("missing actual TOOL_ERROR: %q", text)
			}
			assertSafeGoogleSearch(t, text)
		}
	}
	if !found {
		t.Fatal("missing tool message")
	}
	data, err := json.Marshal(messages)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{googleSearchSyntheticKey, url.QueryEscape(googleSearchSyntheticKey), "https://search.invalid", "key="} {
		if strings.Contains(string(data), secret) {
			t.Fatalf("history disclosed %q", secret)
		}
	}
}

//nolint:gocognit // End-to-end matrix includes real runner, model and reopened SQLite evidence.
func TestGoogleSearchPipelineBoundary(t *testing.T) {
	t.Parallel()
	for _, redirect := range []bool{false, true} {
		for _, traced := range []bool{false, true} {
			t.Run(fmt.Sprintf("redirect=%v/traced=%v", redirect, traced), func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				store, err := agentctx.GetCheckpointManager(dir)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := agentctx.EvictCheckpointManagerForTest(dir); err != nil {
						t.Errorf("evict checkpoint manager: %v", err)
					}
				})
				prov := &googleSearchProvider{}
				runner := NewAgentRunner(prov, "offline", "", &config.Config{})
				runner.SetTools([]Tool{failingSearchTool(traced, redirect, errors.New("offline"))})
				mgr := agent.NewSessionManager(runner, store, "offline")
				_, err = mgr.Dispatch(context.Background(), "search-session", "user", "search")
				if err != nil {
					t.Fatal(err)
				}
				if len(prov.requests) != 2 {
					t.Fatalf("model calls=%d, want 2", len(prov.requests))
				}
				assertGoogleSearchToolMessage(t, prov.requests[1].Messages)
				// Close and reopen the real SQLite store to prove durability.
				if err := agentctx.EvictCheckpointManagerForTest(dir); err != nil {
					t.Errorf("evict checkpoint manager: %v", err)
				}
				reopened, err := agentctx.GetCheckpointManager(dir)
				if err != nil {
					t.Fatal(err)
				}
				snap, err := reopened.LoadLatest(context.Background(), "search-session")
				if err != nil || snap == nil {
					t.Fatalf("missing stored snapshot: %v", err)
				}
				assertGoogleSearchToolMessage(t, snap.Messages)
			})
		}
	}
}

func TestGoogleSearchRunnerCancellation(t *testing.T) {
	t.Parallel()
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(cause.Error(), func(t *testing.T) {
			t.Parallel()
			prov := &googleSearchProvider{}
			runner := NewAgentRunner(prov, "offline", "", &config.Config{})
			runner.SetTools([]Tool{failingSearchTool(false, false, cause)})
			mgr := agent.NewSessionManager(runner, nil, "offline")
			result, err := mgr.Dispatch(context.Background(), "search-session", "user", "search")
			if !errors.Is(err, cause) || result != "" || len(prov.requests) != 1 {
				t.Fatalf("cancellation became tool result: result=%q err=%v calls=%d", result, err, len(prov.requests))
			}
		})
	}
}

type calendarFixtureTransport func(*http.Request) (*http.Response, error)

func (f calendarFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// installCalendarFixture swaps google.TimeoutClient for an offline Calendar API
// with one calendar per behavior (named behavior+index) and returns a secrets
// root holding a synthetic token. Callers must not run in parallel.
func installCalendarFixture(t *testing.T, behaviors []string, cancel context.CancelFunc) string {
	t.Helper()
	dir := t.TempDir()
	tok, err := json.Marshal(map[string]any{"token": "synthetic", "expiry": time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(google.GoogleTokenPath(dir), tok, 0o600); err != nil {
		t.Fatal(err)
	}
	old := google.TimeoutClient
	google.TimeoutClient = &http.Client{Transport: calendarFixtureTransport(func(r *http.Request) (*http.Response, error) {
		return calendarFixtureResponse(r, behaviors, cancel)
	})}
	t.Cleanup(func() { google.TimeoutClient = old })
	return dir
}

func calendarFixtureResponse(r *http.Request, behaviors []string, cancel context.CancelFunc) (*http.Response, error) {
	reply := func(code int, body any) (*http.Response, error) {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(bytes.NewReader(data)), Header: make(http.Header), Request: r}, nil
	}
	path := r.URL.Path
	if !strings.HasPrefix(path, "/calendar/v3/") {
		return reply(http.StatusOK, map[string]any{"items": []any{}})
	}
	if strings.HasSuffix(path, "/calendarList") {
		items := make([]map[string]string, len(behaviors))
		for i, b := range behaviors {
			name := fmt.Sprintf("%s%d", b, i)
			items[i] = map[string]string{"id": name, "summary": name}
		}
		return reply(http.StatusOK, map[string]any{"items": items})
	}
	id := strings.TrimSuffix(strings.TrimPrefix(path, "/calendar/v3/calendars/"), "/events")
	switch strings.TrimRight(id, "0123456789") {
	case "ok":
		item := map[string]any{"id": id, "summary": "Event-" + id, "start": map[string]string{"dateTime": "2026-04-01T10:00:00Z"}}
		return reply(http.StatusOK, map[string]any{"items": []any{item}})
	case "blank":
		return reply(http.StatusOK, map[string]any{"items": []any{}})
	case "abort":
		cancel()
		return nil, r.Context().Err()
	default:
		return reply(http.StatusInternalServerError, map[string]any{"error": map[string]string{"message": "backend failure"}})
	}
}

// assertCalendarText checks a rendered schedule against required and forbidden fragments.
func assertCalendarText(t *testing.T, got, exact string, want, reject []string) {
	t.Helper()
	if exact != "" && got != exact {
		t.Fatalf("got %q, want %q", got, exact)
	}
	for _, s := range want {
		if !strings.Contains(got, s) {
			t.Errorf("output %q missing %q", got, s)
		}
	}
	for _, s := range reject {
		if strings.Contains(got, s) {
			t.Errorf("output %q must not contain %q", got, s)
		}
	}
}

//nolint:paralleltest,gocognit // swaps google.TimeoutClient; matrix checks both tracing paths against every completeness outcome.
func TestListCalendarToolCompleteness(t *testing.T) {
	const complete = "No upcoming calendar events found."
	cases := []struct {
		name      string
		behaviors []string
		want      []string
		reject    []string
		exact     string
		wantErr   string
		wantCause error
	}{
		{name: "healthy", behaviors: []string{"ok", "ok"}, want: []string{"Event-ok0", "Event-ok1"}, reject: []string{"WARNING", complete}},
		{name: "healthy empty", behaviors: []string{"blank", "blank"}, exact: complete},
		{name: "mixed success", behaviors: []string{"ok", "fail"}, want: []string{"Event-ok0", "WARNING: incomplete schedule", "fail1", "not the complete schedule"}, reject: []string{complete}},
		{name: "partial with no healthy events", behaviors: []string{"blank", "fail"}, want: []string{"calendars that loaded", "WARNING: incomplete schedule", "fail1"}, reject: []string{complete}},
		{name: "all calendars failed", behaviors: []string{"fail", "fail"}, wantErr: "all 2 calendars failed"},
		{name: "canceled", behaviors: []string{"ok", "abort", "ok"}, wantErr: "list_calendar_events:", wantCause: context.Canceled},
	}
	for _, traced := range []bool{false, true} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("traced=%v/%s", traced, tc.name), func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				dir := installCalendarFixture(t, tc.behaviors, cancel)
				var tracer *observability.DispatchTracer
				if traced {
					tracer = observability.NewDispatchTracer(nil)
				}
				got, err := newListCalendarTool(dir, tracer).Execute(ctx, "", "", map[string]any{})
				if tc.wantErr == "" {
					if err != nil {
						t.Fatalf("unexpected error: %v", err)
					}
					assertCalendarText(t, got, tc.exact, tc.want, tc.reject)
					return
				}
				if err == nil || got != "" || !strings.Contains(err.Error(), "list_calendar_events:") || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("got %q err %v, want error containing %q", got, err, tc.wantErr)
				}
				if tc.wantCause != nil && !errors.Is(err, tc.wantCause) {
					t.Fatalf("err %v lost cause %v", err, tc.wantCause)
				}
			})
		}
	}
}
