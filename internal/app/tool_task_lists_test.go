//nolint:testpackage // Exercises the registered tools, dispatch and approval hooks offline.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/allthingscode/gobot/internal/agent"
	"github.com/allthingscode/gobot/internal/bot"
	"github.com/allthingscode/gobot/internal/config"
	agentctx "github.com/allthingscode/gobot/internal/context"
	"github.com/allthingscode/gobot/internal/integrations/google"
	"github.com/allthingscode/gobot/internal/observability"
	"github.com/allthingscode/gobot/internal/provider"
)

const (
	taskFixtureSession = "telegram:123"
	taskFixtureID      = "chosen/a?b%"
	taskFixturePath    = "/tasks/v1/lists/chosen%2Fa%3Fb%25/tasks"
	taskFixtureUnique  = `{"kind":"tasks#taskLists","items":[{"id":"chosen/a?b%","title":"Work"},{"id":"other","title":"Home"}]}`
	taskFixtureDup     = `{"kind":"tasks#taskLists","items":[{"id":"chosen/a?b%","title":"Work"},{"id":"other","title":"Work"}]}`
	taskFixtureRenamed = `{"kind":"tasks#taskLists","items":[{"id":"chosen/a?b%","title":"Renamed"}]}`
	taskFixtureTitle   = "Follow up"
)

type taskListFixture struct {
	body    string
	status  int
	path    string
	lookups atomic.Int32
	reads   atomic.Int32
	writes  atomic.Int32
}

func (f *taskListFixture) install(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	token, err := json.Marshal(map[string]any{"token": "offline", "expiry": time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(google.GoogleTokenPath(dir), token, 0o600); err != nil {
		t.Fatal(err)
	}
	old := google.TimeoutClient
	google.TimeoutClient = &http.Client{Transport: calendarFixtureTransport(func(r *http.Request) (*http.Response, error) {
		return f.respond(t, r), nil
	})}
	t.Cleanup(func() { google.TimeoutClient = old })
	return dir
}

func (f *taskListFixture) respond(t *testing.T, r *http.Request) *http.Response {
	t.Helper()
	if r.Header.Get("Authorization") != "Bearer offline" {
		t.Error("missing bearer token")
	}
	if r.Method == http.MethodGet && r.URL.Path == "/tasks/v1/users/@me/lists" {
		f.lookups.Add(1)
		status := f.status
		if status == 0 {
			status = http.StatusOK
		}
		return taskFixtureResponse(status, f.body)
	}
	if r.URL.EscapedPath() != f.path {
		t.Errorf("request URL = %s, want path %s", r.URL, f.path)
	}
	if r.Method == http.MethodPost {
		f.writes.Add(1)
		assertTaskCreateRequest(t, r)
		return taskFixtureResponse(http.StatusOK, `{"id":"new-task"}`)
	}
	f.reads.Add(1)
	if r.Method != http.MethodGet || r.URL.Query().Get("showCompleted") != "false" {
		t.Errorf("unexpected list request %s %s", r.Method, r.URL)
	}
	return taskFixtureResponse(http.StatusOK, `{"items":[{"title":"Open task","status":"needsAction"},{"title":"Finished task","status":"completed"}]}`)
}

func assertTaskCreateRequest(t *testing.T, r *http.Request) {
	t.Helper()
	var req map[string]string
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req["title"] != taskFixtureTitle {
		t.Errorf("create body = %v, error = %v", req, err)
	}
}

func taskFixtureResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

//nolint:paralleltest // The fixture installs a package-level HTTP client.
func TestTaskListDiscoveryTool(t *testing.T) {
	fixture := &taskListFixture{body: `{"kind":"tasks#taskLists","items":[{"id":"one","title":"a\n\"b"},{"id":"two","title":"a\n\"b"}]}`}
	root := fixture.install(t)
	tool := &listTaskListsTool{secretsRoot: root, tracer: observability.NewDispatchTracer(nil)}
	got, err := tool.Execute(context.Background(), "", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	var lists []google.TaskList
	if err := json.Unmarshal([]byte(got), &lists); err != nil {
		t.Fatal(err)
	}
	if len(lists) != 2 || lists[0].Title != "a\n\"b" || lists[1].Title != lists[0].Title || lists[0].ID == lists[1].ID {
		t.Fatalf("discovery result = %v", lists)
	}
	fixture.status = http.StatusForbidden
	if got, err := tool.Execute(context.Background(), "", "", nil); err == nil || got != "" {
		t.Fatalf("expected a discovery failure, got %q, %v", got, err)
	}
}

type taskListToolCase struct {
	name, directory, path, userReply, errorText string
	args                                        map[string]any
	status                                      int
	lookups                                     int32
}

//nolint:paralleltest // The fixture installs a package-level HTTP client.
func TestTaskListSelectionTools(t *testing.T) {
	named := map[string]any{taskListNameArg: "Work", taskListIDArg: taskFixtureID}
	for _, tc := range []taskListToolCase{
		{name: "default", path: "/tasks/v1/lists/@default/tasks"},
		{name: "legacy ID only", args: map[string]any{taskListIDArg: taskFixtureID}, path: taskFixturePath},
		{name: "legacy empty ID", args: map[string]any{taskListIDArg: ""}, path: "/tasks/v1/lists/@default/tasks"},
		{name: "unique", args: named, directory: taskFixtureUnique, path: taskFixturePath, lookups: 1},
		{name: "duplicate without selection", args: named, directory: taskFixtureDup, errorText: "explicit user selection", lookups: 1},
		{name: "duplicate with exact user selection", args: named, directory: taskFixtureDup, path: taskFixturePath, userReply: taskListChoicePrefix + " " + taskFixtureID, lookups: 1},
		{name: "duplicate with other user selection", args: named, directory: taskFixtureDup, userReply: taskListChoicePrefix + " other", errorText: "exact ID selected"},
		{name: "explicit selection cannot fall back", userReply: taskListChoicePrefix + " " + taskFixtureID, errorText: "exact ID selected"},
		{name: "model cannot claim selection", args: map[string]any{taskListNameArg: "Work", taskListIDArg: taskFixtureID, "user_selected": true}, directory: taskFixtureDup, errorText: "explicit user selection", lookups: 1},
		{name: "not an exact match", args: map[string]any{taskListNameArg: "work", taskListIDArg: taskFixtureID}, directory: taskFixtureUnique, errorText: "no longer match", lookups: 1},
		{name: "mismatched ID", args: map[string]any{taskListNameArg: "Work", taskListIDArg: "other"}, directory: taskFixtureUnique, errorText: "no longer match", lookups: 1},
		{name: "renamed", args: named, directory: taskFixtureRenamed, errorText: "no longer match", lookups: 1},
		{name: "inaccessible", args: named, directory: `{"kind":"tasks#taskLists"}`, errorText: "no longer match", lookups: 1},
		{name: "lookup failure", args: named, status: http.StatusForbidden, errorText: "HTTP 403", lookups: 1},
		{name: "incomplete lookup", args: named, directory: `{"kind":"tasks#taskLists","nextPageToken":"again"}`, errorText: "directory incomplete", lookups: 2},
		{name: "omitted ID", args: map[string]any{taskListNameArg: "Work"}, errorText: "requires both"},
		{name: "empty ID", args: map[string]any{taskListNameArg: "Work", taskListIDArg: ""}, errorText: "requires both"},
		{name: "named default alias", args: map[string]any{taskListNameArg: "Work", taskListIDArg: google.DefaultTaskListID}, errorText: "requires both"},
		{name: "invalid ID", args: map[string]any{taskListNameArg: "Work", taskListIDArg: ".."}, errorText: "usable string ID"},
		{name: "null ID", args: map[string]any{taskListIDArg: nil}, errorText: "usable string ID"},
		{name: "empty name", args: map[string]any{taskListNameArg: "", taskListIDArg: taskFixtureID}, errorText: "requires both"},
		{name: "null name", args: map[string]any{taskListNameArg: nil, taskListIDArg: taskFixtureID}, errorText: "requires both"},
	} {
		t.Run(tc.name, func(t *testing.T) { runTaskListToolCase(t, tc) })
	}
}

func runTaskListToolCase(t *testing.T, tc taskListToolCase) {
	t.Helper()
	fixture := &taskListFixture{body: tc.directory, status: tc.status, path: tc.path}
	root := fixture.install(t)
	ctx := withTaskListChoice(context.Background(), taskFixtureSession, "123", tc.userReply)
	args := map[string]any{"title": taskFixtureTitle}
	for key, value := range tc.args {
		args[key] = value
	}
	tracer := observability.NewDispatchTracer(nil)
	gotList, listErr := newListTasksTool(root, tracer).Execute(ctx, taskFixtureSession, "123", args)
	gotCreate, createErr := newCreateTaskTool(root, tracer).Execute(ctx, taskFixtureSession, "123", args)
	if tc.errorText != "" {
		assertFailedTaskOperation(t, gotList, listErr, tc.errorText)
		assertFailedTaskOperation(t, gotCreate, createErr, tc.errorText)
		assertTaskRequests(t, fixture, tc.lookups*2, 0, 0)
		return
	}
	assertSuccessfulTaskOperations(t, gotList, listErr, gotCreate, createErr, tc.args[taskListNameArg] != nil)
	assertTaskRequests(t, fixture, tc.lookups*2, 1, 1)
}

func assertSuccessfulTaskOperations(t *testing.T, gotList string, listErr error, gotCreate string, createErr error, named bool) {
	t.Helper()
	if listErr != nil || !strings.Contains(gotList, "Open task") || strings.Contains(gotList, "Finished task") {
		t.Errorf("list = %q, %v", gotList, listErr)
	}
	if createErr != nil || !strings.Contains(gotCreate, "new-task") {
		t.Errorf("create = %q, %v", gotCreate, createErr)
	}
	if named && (!strings.Contains(gotList, `"Work"`) || !strings.Contains(gotCreate, `"Work"`)) {
		t.Errorf("named list missing from tool results: %q, %q", gotList, gotCreate)
	}
}

func assertFailedTaskOperation(t *testing.T, got string, err error, want string) {
	t.Helper()
	if got != "" || err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("want no result and error %q, got %q, %v", want, got, err)
	}
}

func assertTaskRequests(t *testing.T, f *taskListFixture, lookups, reads, writes int32) {
	t.Helper()
	if f.lookups.Load() != lookups || f.reads.Load() != reads || f.writes.Load() != writes {
		t.Errorf("requests = %d discovery, %d reads, %d writes, want %d, %d, %d", f.lookups.Load(), f.reads.Load(), f.writes.Load(), lookups, reads, writes)
	}
}

//nolint:paralleltest // The fixture installs a package-level HTTP client.
func TestTaskListChoiceThroughDispatch(t *testing.T) {
	for _, tc := range []struct {
		name, text string
		wantReads  int32
	}{
		{name: "standalone inbound selection", text: taskListChoicePrefix + " " + taskFixtureID, wantReads: 1},
		{name: "selection only in provider output", text: "Use my Work list"},
		{name: "selection embedded in text", text: "Gobot suggested " + taskListChoicePrefix + " " + taskFixtureID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := &taskListFixture{body: taskFixtureDup, path: taskFixturePath}
			root := fixture.install(t)
			prov := &MockProvider{Responses: []*provider.ChatResponse{
				{Message: agentctx.StrategicMessage{Role: agentctx.RoleAssistant, ToolCalls: []agentctx.ToolCall{{
					Name: listTasksToolName, Args: map[string]any{taskListNameArg: "Work", taskListIDArg: taskFixtureID, "selection": taskListChoicePrefix + " " + taskFixtureID},
				}}}},
				{Message: agentctx.StrategicMessage{Role: agentctx.RoleAssistant, Content: &agentctx.MessageContent{Str: strPtr("done")}}},
			}}
			runner := NewAgentRunner(prov, "test", "", &config.Config{})
			runner.SetTools([]Tool{newListTasksTool(root, nil)})
			handler := &DispatchHandler{Mgr: agent.NewSessionManager(runner, nil, "test")}
			_, err := handler.Handle(context.Background(), taskFixtureSession, bot.InboundMessage{ChatID: 123, SenderID: 123, Text: tc.text})
			if err != nil {
				t.Fatal(err)
			}
			assertTaskRequests(t, fixture, 1, tc.wantReads, 0)
		})
	}
}

type taskApprovalCase struct {
	name, action, directory, policy string
	wantErr                         error
}

//nolint:paralleltest // The fixture installs a package-level HTTP client.
func TestNamedTaskCreationAfterApproval(t *testing.T) {
	for _, tc := range []taskApprovalCase{
		{name: "approved", action: "approve", directory: taskFixtureUnique},
		{name: "rejected", action: "reject", wantErr: agent.ErrToolDenied},
		{name: "canceled", action: calendarCancelAction, wantErr: context.Canceled},
		{name: "approval deadline", action: hitlDeadlineAction, wantErr: context.DeadlineExceeded},
		{name: "policy denied", policy: "deny", wantErr: agent.ErrToolDenied},
		{name: "renamed after approval request", action: "approve", directory: taskFixtureRenamed},
		{name: "became ambiguous before write", action: "approve", directory: taskFixtureDup},
	} {
		t.Run(tc.name, func(t *testing.T) { runTaskApprovalCase(t, tc) })
	}
}

func runTaskApprovalCase(t *testing.T, tc taskApprovalCase) {
	t.Helper()
	fixture := &taskListFixture{body: taskFixtureUnique, path: taskFixturePath}
	root := fixture.install(t)
	result, err := executeTaskCreationThroughApproval(t, root, tc.action, tc.policy, func() {
		assertTaskRequests(t, fixture, 0, 0, 0)
		fixture.body = tc.directory
	})
	switch {
	case tc.wantErr != nil:
		if !errors.Is(err, tc.wantErr) {
			t.Errorf("error = %v, want %v", err, tc.wantErr)
		}
		assertTaskRequests(t, fixture, 0, 0, 0)
	case tc.directory == taskFixtureUnique:
		if err != nil || !strings.Contains(result, `list "Work"`) {
			t.Errorf("named confirmation = %q, %v", result, err)
		}
		assertTaskRequests(t, fixture, 1, 0, 1)
	default:
		if err != nil || !strings.Contains(result, "TOOL_ERROR") {
			t.Errorf("stale or ambiguous tool result = %q, %v", result, err)
		}
		assertTaskRequests(t, fixture, 1, 0, 0)
	}
}

func executeTaskCreationThroughApproval(t *testing.T, root, action, policy string, beforeApproval func()) (string, error) {
	t.Helper()
	runner, _, _, _ := newHITLLoop(t, hitlLoopCase{tool: createTaskToolName, enabled: true, policy: policy})
	api := &calendarApprovalAPI{requests: make(chan calendarApprovalRequest, 1)}
	_, hitl, err := SetupHooks(runner.Cfg, runner, &agent.SessionManager{}, api, nil)
	if err != nil {
		t.Fatal(err)
	}
	runner.SetTools([]Tool{newCreateTaskTool(root, nil)})
	args := map[string]any{"title": taskFixtureTitle, taskListNameArg: "Work", taskListIDArg: taskFixtureID}
	deadline := &calendarDeadlineContext{Context: context.Background(), done: make(chan struct{})}
	ctx, cancel := context.WithCancel(deadline)
	defer cancel()
	if action == "" {
		result, err := runner.executeSingleToolCall(ctx, taskFixtureSession, "", createTaskToolName, args, 0, 1)
		select {
		case <-api.requests:
			t.Error("policy denial prompted for approval")
		default:
		}
		return result, err
	}
	result := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		got, err := runner.executeSingleToolCall(ctx, taskFixtureSession, "", createTaskToolName, args, 0, 1)
		result <- got
		done <- err
	}()
	request := awaitCalendarApproval(t, api, done)
	if !strings.Contains(request.message.Text, `"tasklist_name": "Work"`) || !strings.Contains(request.message.Text, `"tasklist_id": "chosen/a?b%"`) {
		t.Errorf("approval is missing the exact pair: %s", request.message.Text)
	}
	beforeApproval()
	finishCalendarApproval(t, hitl, ctx, request, action, func() {
		if action == hitlDeadlineAction {
			close(deadline.done)
		} else {
			cancel()
		}
	})
	select {
	case err := <-done:
		return <-result, err
	case <-time.After(5 * time.Second):
		t.Fatal("task creation did not finish")
		return "", nil
	}
}
