//nolint:testpackage // Exercises the registered tools, dispatch and approval hooks offline.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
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
	taskFixtureUnique  = `{"kind":"tasks#taskLists","items":[{"id":"other","title":"Home"},{"id":"chosen/a?b%","title":"Work"}]}`
	taskFixtureDup     = `{"kind":"tasks#taskLists","items":[{"id":"chosen/a?b%","title":"Work"},{"id":"other","title":"Work"}]}`
	taskFixtureRenamed = `{"kind":"tasks#taskLists","items":[{"id":"chosen/a?b%","title":"Renamed"}]}`
	taskFixtureTitle   = "Follow up 世界\n`title`"
	taskFixtureNotes   = "Notes 世界\n`details`"
	taskFixtureDefault = `{"kind":"tasks#taskList","id":"chosen/a?b%","title":"Work"}`
)

type taskListFixture struct {
	displayed     map[string]string
	body          string
	status        int
	path          string
	defaultList   string
	nextDirectory string
	nextStatus    int
	lookups       atomic.Int32
	aliases       atomic.Int32
	reads         atomic.Int32
	writes        atomic.Int32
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
		return f.directoryResponse()
	}
	if r.URL.Path == "/tasks/v1/users/@me/lists/@default" {
		f.aliases.Add(1)
		return taskFixtureResponse(http.StatusOK, f.defaultList)
	}
	if r.URL.EscapedPath() != f.path {
		t.Errorf("request URL = %s, want path %s", r.URL, f.path)
	}
	if r.Method == http.MethodPost {
		return f.respondCreate(t, r)
	}
	f.reads.Add(1)
	if r.Method != http.MethodGet || r.URL.Query().Get("showCompleted") != "false" {
		t.Errorf("unexpected list request %s %s", r.Method, r.URL)
	}
	return taskFixtureResponse(http.StatusOK, `{"items":[{"title":"Open task","status":"needsAction"},{"title":"Finished task","status":"completed"}]}`)
}

func (f *taskListFixture) respondCreate(t *testing.T, r *http.Request) *http.Response {
	t.Helper()
	if f.lookups.Load() != 2 {
		t.Error("task creation must check the directory twice before POST")
	}
	f.writes.Add(1)
	assertTaskCreateRequest(t, r, f.displayed)
	if f.displayed != nil && r.URL.EscapedPath() != "/tasks/v1/lists/"+url.PathEscape(f.displayed["tasklist_id"])+"/tasks" {
		t.Errorf("destination differs from approval: %s", r.URL)
	}
	return taskFixtureResponse(http.StatusOK, `{"id":"new-task"}`)
}

func (f *taskListFixture) directoryResponse() *http.Response {
	lookup := f.lookups.Add(1)
	status, body := f.status, f.body
	if status == 0 {
		status = http.StatusOK
	}
	if lookup > 1 {
		if f.nextStatus != 0 {
			status = f.nextStatus
		}
		if f.nextDirectory != "" {
			body = f.nextDirectory
		}
	}
	return taskFixtureResponse(status, body)
}

func assertTaskCreateRequest(t *testing.T, r *http.Request, displayed map[string]string) {
	t.Helper()
	var req map[string]string
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req["title"] != taskFixtureTitle || req["notes"] != taskFixtureNotes {
		t.Errorf("create body = %v, error = %v", req, err)
	}
	if displayed != nil && (len(req) != 2 || req["title"] != displayed["title"] || req["notes"] != displayed["notes"]) {
		t.Errorf("request differs from approval: %v vs %v", req, displayed)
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
	tracer := observability.NewDispatchTracer(nil)
	gotList, listErr := newListTasksTool(root, tracer).Execute(ctx, taskFixtureSession, "123", tc.args)
	if tc.errorText != "" {
		assertFailedTaskOperation(t, gotList, listErr, tc.errorText)
		assertTaskRequests(t, fixture, tc.lookups, 0, 0)
		return
	}
	if listErr != nil || !strings.Contains(gotList, "Open task") || strings.Contains(gotList, "Finished task") {
		t.Errorf("list = %q, %v", gotList, listErr)
	}
	if tc.args[taskListNameArg] != nil && !strings.Contains(gotList, `"Work"`) {
		t.Errorf("named list missing from tool result: %q", gotList)
	}
	assertTaskRequests(t, fixture, tc.lookups, 1, 0)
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
	name, action, directory, afterApproval, policy, userReply string
	listName, listID, defaultList, warning, errorText         string
	nextDirectory, toolErrorText                              string
	channelHITL, highRisk                                     bool
	status, nextStatus                                        int
	lookups, aliases, writes                                  int32
	wantErr                                                   error
	session                                                   string
}

//nolint:paralleltest // The fixture installs a package-level HTTP client.
func TestTaskCreationAfterDestinationApproval(t *testing.T) {
	for _, tc := range []taskApprovalCase{
		{name: "approved named", action: "approve", listName: "Work", lookups: 2, writes: 1},
		{name: "rejected", action: "reject", listName: "Work", lookups: 1, wantErr: agent.ErrToolDenied},
		{name: "canceled", action: calendarCancelAction, lookups: 1, wantErr: context.Canceled},
		{name: "approval deadline", action: hitlDeadlineAction, lookups: 1, wantErr: context.DeadlineExceeded},
		{name: "policy denied", policy: "deny", wantErr: agent.ErrToolDenied},
		{name: "cron create with channel HITL enabled", session: "cron:briefing", channelHITL: true, lookups: 2, writes: 1},
		{name: "cron create with policy HITL", session: "cron:briefing", policy: "require_hitl", lookups: 2, writes: 1},
		{name: "non-Telegram create with channel HITL enabled", session: "slack:123", channelHITL: true, lookups: 2, writes: 1},
		{name: "named duplicate needs selection", listName: "Work", directory: taskFixtureDup, lookups: 1, errorText: "explicit user selection"},
		{name: "named duplicate with user selection", listName: "Work", directory: taskFixtureDup, userReply: taskListChoicePrefix + " " + taskFixtureID, action: "approve", warning: "one of 2 lists named 'Work'", lookups: 2, writes: 1},
		{name: "user selection cannot fall back to ID only", userReply: taskListChoicePrefix + " " + taskFixtureID, errorText: "exact ID selected"},
		{name: "named target becomes ambiguous", action: "approve", listName: "Work", afterApproval: taskFixtureDup, lookups: 2},
		{name: "named mismatch", listName: "Work", directory: taskFixtureRenamed, lookups: 1, errorText: "no longer match"},
		{name: "approved ID only", action: "approve", lookups: 2, writes: 1},
		{name: "ID only duplicate discloses ambiguity", action: "approve", directory: taskFixtureDup, warning: "one of 2 lists named 'Work'", lookups: 2, writes: 1},
		{name: "ID only duplicate with HITL disabled", directory: taskFixtureDup, lookups: 2, writes: 1},
		{name: "ID only renamed after approval request", action: "approve", afterApproval: taskFixtureRenamed, lookups: 2},
		{name: "ID only inaccessible after approval request", action: "approve", afterApproval: `{"kind":"tasks#taskLists"}`, lookups: 2},
		{name: "ID only failed lookup", status: http.StatusForbidden, lookups: 1, errorText: "HTTP 403"},
		{name: "ID only incomplete lookup", directory: `{"kind":"tasks#taskLists","nextPageToken":"again"}`, lookups: 2, errorText: "directory incomplete"},
		{name: "ID only missing list", listID: "missing", lookups: 1, errorText: "no longer match"},
		{name: "ID only invalid ID", listID: "..", errorText: "usable string ID"},
		{name: "rename between checks without approval", nextDirectory: taskFixtureRenamed, lookups: 2, toolErrorText: "no longer match"},
		{name: "failed recheck without approval", nextStatus: http.StatusForbidden, lookups: 2, toolErrorText: "HTTP 403"},
		{name: "incomplete recheck without approval", nextDirectory: `{"kind":"tasks#taskLists","nextPageToken":"again"}`, lookups: 3, toolErrorText: "directory incomplete"},
		{name: "default when omitted", action: "approve", defaultList: taskFixtureDefault, lookups: 2, aliases: 1, writes: 1},
		{name: "explicit default alias", action: "approve", listID: google.DefaultTaskListID, defaultList: taskFixtureDefault, lookups: 2, aliases: 1, writes: 1},
		{name: "default disagrees with directory", defaultList: `{"kind":"tasks#taskList","id":"chosen/a?b%","title":"Renamed"}`, lookups: 1, aliases: 1, errorText: "does not match the accessible directory"},
	} {
		t.Run(tc.name, func(t *testing.T) { runTaskApprovalCase(t, tc) })
	}
	t.Run("display failure", checkTaskCreationDisplayFailure)
	for _, action := range []string{reminderApproveAction, calendarRejectAction, approvalDisplayFailure} {
		t.Run("calendar binding/"+action, func(t *testing.T) { checkCalendarDisplayedPatch(t, action) })
	}
}

//nolint:paralleltest // The fixture installs a package-level HTTP client.
func TestTaskCreationApprovalFollowsSettings(t *testing.T) {
	for _, tc := range []taskApprovalCase{
		{name: "Telegram HITL enabled", action: "approve", lookups: 2, writes: 1},
		{name: "policy requires HITL with channel setting disabled", policy: "require_hitl", action: "approve", lookups: 2, writes: 1},
		{name: "high-risk tool with channel setting disabled", highRisk: true, action: "approve", lookups: 2, writes: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("configured approval shows title and ID", func(t *testing.T) { runTaskApprovalCase(t, tc) })
			t.Run("HITL disabled", func(t *testing.T) {
				runTaskApprovalCase(t, taskApprovalCase{policy: "allow", lookups: 2, writes: 1})
			})
		})
	}
}

func runTaskApprovalCase(t *testing.T, tc taskApprovalCase) {
	t.Helper()
	fixture := &taskListFixture{
		body: tc.directory, status: tc.status, path: taskFixturePath, defaultList: tc.defaultList,
		nextDirectory: tc.nextDirectory, nextStatus: tc.nextStatus,
	}
	if fixture.body == "" {
		fixture.body = taskFixtureUnique
	}
	if tc.action != "" && tc.policy == "" && !tc.highRisk {
		tc.channelHITL = true
	}
	root := fixture.install(t)
	result, err := executeTaskCreationThroughApproval(t, root, tc, func(values map[string]string) {
		fixture.displayed = values
		assertTaskRequests(t, fixture, 1, 0, 0)
		if tc.afterApproval != "" {
			fixture.body = tc.afterApproval
		}
	})
	assertTaskCreationResult(t, tc, result, err)
	if tc.toolErrorText != "" && !strings.Contains(result, tc.toolErrorText) {
		t.Errorf("tool result = %q, want %q", result, tc.toolErrorText)
	}
	assertTaskRequests(t, fixture, tc.lookups, 0, tc.writes)
	if got := fixture.aliases.Load(); got != tc.aliases {
		t.Errorf("default alias lookups = %d, want %d", got, tc.aliases)
	}
}

func assertTaskCreationResult(t *testing.T, tc taskApprovalCase, result string, err error) {
	t.Helper()
	switch {
	case tc.wantErr != nil:
		if !errors.Is(err, tc.wantErr) {
			t.Errorf("error = %v, want %v", err, tc.wantErr)
		}
	case tc.errorText != "":
		assertFailedTaskOperation(t, result, err, tc.errorText)
	case tc.writes == 1:
		if err != nil || !strings.Contains(result, `list "Work": `+taskFixtureTitle+" (id: new-task)") {
			t.Errorf("destination confirmation = %q, %v", result, err)
		}
	default:
		if err != nil || !strings.Contains(result, "TOOL_ERROR") {
			t.Errorf("stale or ambiguous tool result = %q, %v", result, err)
		}
	}
}

func taskCreationModelArgs(tc taskApprovalCase) map[string]any {
	args := map[string]any{"title": taskFixtureTitle, "notes": taskFixtureNotes, "destination_warning": "model-supplied warning"}
	if tc.action == approvalDisplayFailure {
		args["notes"] = "unsafe\x1b"
	}
	if tc.listName != "" {
		args[taskListNameArg] = tc.listName
	}
	if tc.listID != "" {
		args[taskListIDArg] = tc.listID
	} else if tc.defaultList == "" {
		args[taskListIDArg] = taskFixtureID
	}
	return args
}

func executeTaskCreationThroughApproval(t *testing.T, root string, tc taskApprovalCase, beforeApproval func(map[string]string)) (string, error) {
	t.Helper()
	runner, _, _, _ := newHITLLoop(t, hitlLoopCase{
		tool: createTaskToolName, policy: tc.policy, highRisk: tc.highRisk,
		enabled: tc.channelHITL,
	})
	api := &calendarApprovalAPI{requests: make(chan calendarApprovalRequest, 1)}
	_, hitl, err := SetupHooks(runner.Cfg, runner, &agent.SessionManager{}, api, nil)
	if err != nil {
		t.Fatal(err)
	}
	runner.SetTools([]Tool{newCreateTaskTool(root, nil)})
	session := tc.session
	if session == "" {
		session = taskFixtureSession
	}
	args := taskCreationModelArgs(tc)
	deadline := &calendarDeadlineContext{Context: context.Background(), done: make(chan struct{})}
	ctx, cancel := context.WithTimeout(withTaskListChoice(deadline, session, "123", tc.userReply), 5*time.Second)
	defer cancel()
	dispatch := func() (string, error) {
		var sequence []string
		messages, err := runner.processToolCalls(ctx, "test-invocation", session, "123",
			[]agentctx.ToolCall{{Name: createTaskToolName, Args: args}}, 0, &sequence)
		if err != nil {
			return "", err
		}
		return *messages[0].Content.Str, nil
	}
	if immediateTaskDispatch(tc.action) {
		result, err := dispatch()
		select {
		case <-api.requests:
			t.Error("unexpected approval request")
		default:
		}
		return result, err
	}
	result := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		got, err := dispatch()
		result <- got
		done <- err
	}()
	request := awaitCalendarApproval(t, api, done)
	values := assertTaskCreationApproval(t, request.message.Text, tc.warning)
	beforeApproval(values)
	finishCalendarApproval(t, hitl, ctx, request, tc.action, func() {
		if tc.action == hitlDeadlineAction {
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

func immediateTaskDispatch(action string) bool {
	return action == "" || action == approvalDisplayFailure
}

func checkTaskCreationDisplayFailure(t *testing.T) {
	fixture := &taskListFixture{body: taskFixtureUnique, path: taskFixturePath}
	root := fixture.install(t)
	_, err := executeTaskCreationThroughApproval(t, root, taskApprovalCase{action: approvalDisplayFailure, channelHITL: true, listName: "Work"}, func(map[string]string) {})
	if err == nil {
		t.Fatal("display failure must prevent task creation")
	}
	assertTaskRequests(t, fixture, 1, 0, 0)
}

func assertTaskCreationApproval(t *testing.T, text, warning string) map[string]string {
	t.Helper()
	tool, values := capturedApproval(t, text)
	if tool != createTaskToolName {
		t.Fatalf("tool = %q", tool)
	}
	if values["title"] != taskFixtureTitle || values["notes"] != taskFixtureNotes || values["tasklist_name"] != "Work" || values["tasklist_id"] != taskFixtureID || values["destination_warning"] != warning {
		t.Fatalf("approval values = %v", values)
	}
	return values
}

//nolint:paralleltest // The fixture installs a package-level HTTP client.
func TestTaskCreationWithoutDispatchHooks(t *testing.T) {
	tc := taskApprovalCase{writes: 1}
	fixture := &taskListFixture{body: taskFixtureUnique, path: taskFixturePath}
	tool := newCreateTaskTool(fixture.install(t), nil)
	result, err := tool.Execute(context.Background(), taskFixtureSession, "123", taskCreationModelArgs(tc))
	assertTaskCreationResult(t, tc, result, err)
	assertTaskRequests(t, fixture, 2, 0, 1)
}
