//nolint:testpackage // requires access to internal app types for integration testing
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/allthingscode/gobot/internal/agent"
	"github.com/allthingscode/gobot/internal/bot"
	"github.com/allthingscode/gobot/internal/config"
	agentctx "github.com/allthingscode/gobot/internal/context"
	"github.com/allthingscode/gobot/internal/integrations/google"
	"github.com/allthingscode/gobot/internal/provider"
	"github.com/allthingscode/gobot/internal/resilience"
	telego "github.com/mymmrac/telego"
	"github.com/mymmrac/telego/telegoapi"
)

const (
	calendarCancelAction  = "cancel"
	calendarRejectAction  = "reject"
	forgedCalendarValue   = "forged"
	calendarProposedStart = "2026-11-02T10:00:00-06:00"
)

type calendarApprovalRequest struct {
	message bot.OutboundMessage
	buttons [][]bot.Button
}

type calendarApprovalAPI struct {
	bot.API
	requests chan calendarApprovalRequest
}

func (a *calendarApprovalAPI) Send(context.Context, bot.OutboundMessage) error { return nil }
func (a *calendarApprovalAPI) SendWithButtons(ctx context.Context, message bot.OutboundMessage, buttons [][]bot.Button) error {
	capture := &approvalCapture{messages: make(chan telego.SendMessageParams, 1)}
	client, err := telego.NewBot("123456789:abcdefghijklmnopqrstuvwxyzABCDEFGHI", telego.WithDiscardLogger(), telego.WithAPICaller(capture))
	if err != nil {
		return fmt.Errorf("create test client: %w", err)
	}
	breaker := resilience.New("approval-integration", 1, time.Minute, time.Hour)
	defer breaker.Stop()
	api := &TgAPI{client: client, breaker: breaker}
	if err := api.SendWithButtons(ctx, message, buttons); err != nil {
		return fmt.Errorf("approval display: %w", err)
	}
	message.Text = (<-capture.messages).Text
	select {
	case a.requests <- calendarApprovalRequest{message, buttons}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// calendarDeadlineContext lets the test expire approval after observing delivery.
type calendarDeadlineContext struct {
	context.Context
	done chan struct{}
}

func (c *calendarDeadlineContext) Done() <-chan struct{} { return c.done }
func (c *calendarDeadlineContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func calendarRescheduleArgs() map[string]any {
	return map[string]any{"calendar_id": "primary", "event_id": "second-match",
		"start_time": calendarProposedStart, "end_time": "2026-11-02T11:00:00-06:00",
		"approved": true, "etag": forgedCalendarValue, "original_title": forgedCalendarValue}
}

func fetchedCalendarEvent(id string) google.PrimaryCalendarEvent {
	return google.PrimaryCalendarEvent{CalendarID: "primary", ID: id, ETag: `"fetched-v1"`, Summary: "Ambiguous planning title",
		Start: google.PrimaryEventTime{DateTime: "2026-11-01T10:00:00-06:00"},
		End:   google.PrimaryEventTime{DateTime: "2026-11-01T11:00:00-06:00"}}
}

func checkCalendarDisplayedPatch(t *testing.T, action string) {
	t.Helper()
	root := t.TempDir()
	token, err := json.Marshal(map[string]any{"token": "offline", "expiry": time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(google.GoogleTokenPath(root), token, 0o600); err != nil {
		t.Fatal(err)
	}
	event := fetchedCalendarEvent("second-match")
	event.Status = "confirmed"
	event.Summary = "Planning 世界\n`title`"
	event.Location = "Room 世界\n`place`"
	if action == approvalDisplayFailure {
		event.Summary += "\x1b"
	}
	var displayed map[string]string
	patches := setupCalendarPatchFixture(t, event, func() map[string]string { return displayed })
	runner, _, _, _ := newHITLLoop(t, hitlLoopCase{tool: rescheduleCalendarToolName, enabled: true})
	api := &calendarApprovalAPI{requests: make(chan calendarApprovalRequest, 1)}
	_, hitl, err := SetupHooks(runner.Cfg, runner, &agent.SessionManager{}, api, nil)
	if err != nil {
		t.Fatal(err)
	}
	runner.SetTools([]Tool{&rescheduleCalendarTool{secretsRoot: root, reschedule: google.ReschedulePrimaryEvent}})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := runner.executeSingleToolCall(ctx, "telegram:123", "", rescheduleCalendarToolName, calendarRescheduleArgs(), 0, 0)
		done <- err
	}()
	if action != approvalDisplayFailure {
		request := awaitCalendarApproval(t, api, done)
		displayed = assertDisplayedCalendarSnapshot(t, request.message.Text, event)
		if patches.Load() != 0 {
			t.Fatal("PATCH before approval")
		}
		finishCalendarApproval(t, hitl, ctx, request, action, cancel)
	}
	err = <-done
	if (err == nil) != (action == reminderApproveAction) || (patches.Load() == 1) != (action == reminderApproveAction) {
		t.Fatalf("action=%s err=%v patches=%d", action, err, patches.Load())
	}
}

func setupCalendarPatchFixture(t *testing.T, event google.PrimaryCalendarEvent, displayed func() map[string]string) *atomic.Int32 {
	t.Helper()
	patches := &atomic.Int32{}
	old := google.TimeoutClient
	google.TimeoutClient = &http.Client{Transport: calendarFixtureTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodPatch {
			patches.Add(1)
			assertDisplayedCalendarPatch(t, r, displayed())
			return taskFixtureResponse(http.StatusOK, `{}`), nil
		}
		body, err := json.Marshal(event)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(body))), Header: make(http.Header)}, nil
	})}
	t.Cleanup(func() { google.TimeoutClient = old })
	return patches
}

func assertDisplayedCalendarPatch(t *testing.T, r *http.Request, values map[string]string) {
	t.Helper()
	if r.URL.EscapedPath() != "/calendar/v3/calendars/"+values["calendar_id"]+"/events/"+values["event_id"] || r.Header.Get("If-Match") != values["etag"] || r.URL.Query().Get("sendUpdates") != "all" || values["notifications"] != "All guests will receive update notifications (sendUpdates=all)." {
		t.Errorf("conditional PATCH differs from approval: %s %v %v", r.URL, r.Header, values)
	}
	var body map[string]google.PrimaryEventTime
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 2 || body["start"].DateTime != values["proposed_start"] || body["end"].DateTime != values["proposed_end"] {
		t.Errorf("PATCH body: %+v, %v", body, err)
	}
}

func assertDisplayedCalendarSnapshot(t *testing.T, text string, event google.PrimaryCalendarEvent) map[string]string {
	t.Helper()
	tool, values := capturedApproval(t, text)
	expected := map[string]string{"calendar_id": event.CalendarID, "event_id": event.ID, "etag": event.ETag, "original_title": event.Summary, "original_location": event.Location, "original_start": event.Start.DateTime, "original_end": event.End.DateTime, "proposed_start": calendarProposedStart, "proposed_end": "2026-11-02T11:00:00-06:00", "notifications": "All guests will receive update notifications (sendUpdates=all).", "selection": "Approve explicitly selects ONLY this exact event, even if lookup found multiple matches. Reject if this is not the event you intended."}
	if tool != rescheduleCalendarToolName || values["operation_id"] == "" || len(values) != len(expected)+1 {
		t.Fatalf("unexpected approval: %q %v", tool, values)
	}
	for key, want := range expected {
		if values[key] != want {
			t.Errorf("approval %s = %q, want %q", key, values[key], want)
		}
	}
	return values
}

type calendarHITLCase struct {
	name, session, policy, action string
	disabled, unavailable         bool
	prompt, success               bool
}

func TestCalendarRescheduleHITL(t *testing.T) {
	t.Parallel()
	for _, tc := range []calendarHITLCase{
		{name: "human selects ambiguous second match", prompt: true, success: true},
		{name: "reject selection", prompt: true, action: calendarRejectAction},
		{name: calendarCancelAction, prompt: true, action: calendarCancelAction},
		{name: "timeout", prompt: true, action: "deadline"},
		{name: "policy deny", policy: "deny"},
		{name: "policy require HITL approves once", policy: "require_hitl", prompt: true, success: true},
		{name: "disabled", disabled: true},
		{name: "cron", session: "cron:job"},
		{name: "cron with require HITL", session: "cron:job", policy: "require_hitl"},
		{name: "unsupported", session: "cli:human"},
		{name: "missing API", unavailable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runCalendarHITLCase(t, tc)
		})
	}
}

//nolint:gocognit,cyclop // exercises the approval lifecycle across all failure modes
func runCalendarHITLCase(t *testing.T, tc calendarHITLCase) {
	t.Helper()
	if tc.session == "" {
		tc.session = "telegram:123"
	}
	runner, _, _, _ := newHITLLoop(t, hitlLoopCase{tool: rescheduleCalendarToolName, enabled: !tc.disabled, policy: tc.policy, highRisk: true})
	api := &calendarApprovalAPI{requests: make(chan calendarApprovalRequest, 4)}
	var botAPI bot.API = api
	if tc.unavailable {
		botAPI = nil
	}
	_, hitl, err := SetupHooks(runner.Cfg, runner, &agent.SessionManager{}, botAPI, nil)
	if err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int32
	tool := &rescheduleCalendarTool{reschedule: func(ctx context.Context, _, id, start, end string, approve func(context.Context, google.PrimaryCalendarEvent) error) error {
		if err := approve(ctx, fetchedCalendarEvent(id)); err != nil {
			return err
		}
		writes.Add(1)
		return nil
	}}
	runner.SetTools([]Tool{tool})
	ctx := &calendarDeadlineContext{Context: context.Background(), done: make(chan struct{})}
	cancelCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := runner.executeSingleToolCall(cancelCtx, tc.session, "", rescheduleCalendarToolName, calendarRescheduleArgs(), 0, 0)
		done <- err
	}()
	if tc.prompt {
		request := awaitCalendarApproval(t, api, done)
		assertFetchedCalendarApproval(t, request)
		if writes.Load() != 0 {
			t.Fatal("write before human selection/approval")
		}
		finishCalendarApproval(t, hitl, cancelCtx, request, tc.action, func() {
			if tc.action == "deadline" {
				close(ctx.done)
			} else {
				cancel()
			}
		})
	}
	select {
	case err := <-done:
		var rejection *bot.RejectedActionError
		if errors.As(err, &rejection) != (tc.action == calendarRejectAction) {
			t.Errorf("rejection classification: %v", err)
		}
		if tc.action == calendarRejectAction && (!errors.Is(err, agent.ErrToolDenied) || rejection.Action != rescheduleCalendarToolName) {
			t.Errorf("rejection lost identity: %v", err)
		}
		done <- err
	case <-time.After(5 * time.Second):
		t.Fatal("reschedule did not finish")
	}
	assertCalendarHITLResult(t, done, &writes, tc.success)
	select {
	case <-api.requests:
		t.Fatal("unexpected or duplicate approval")
	default:
	}
}

func assertCalendarHITLResult(t *testing.T, done <-chan error, writes *atomic.Int32, success bool) {
	t.Helper()
	select {
	case err := <-done:
		if (err == nil) != success || (writes.Load() == 1) != success {
			t.Fatalf("err=%v writes=%d success=%v", err, writes.Load(), success)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reschedule did not finish")
	}
}

func finishCalendarApproval(t *testing.T, hitl *agent.HITLManager, ctx context.Context, request calendarApprovalRequest, action string, expire func()) {
	t.Helper()
	if action == calendarCancelAction || action == "deadline" {
		expire()
		return
	}
	index := 0
	if action == calendarRejectAction {
		index = 1
	}
	if err := hitl.HandleCallback(ctx, bot.InboundCallback{ChatID: 123, Data: request.buttons[0][index].Data}); err != nil {
		t.Fatal(err)
	}
}

func awaitCalendarApproval(t *testing.T, api *calendarApprovalAPI, done <-chan error) calendarApprovalRequest {
	t.Helper()
	select {
	case request := <-api.requests:
		return request
	case err := <-done:
		t.Fatalf("operation ended before approval: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("no calendar approval")
	}
	return calendarApprovalRequest{}
}

func assertFetchedCalendarApproval(t *testing.T, request calendarApprovalRequest) {
	t.Helper()
	for _, want := range []string{"second-match", "fetched-v1", "Ambiguous planning title", "primary", "2026-11-01T10:00:00-06:00", "2026-11-01T11:00:00-06:00", "2026-11-02T10:00:00-06:00", "2026-11-02T11:00:00-06:00", "All guests", "selects ONLY this exact event"} {
		if !strings.Contains(request.message.Text, want) {
			t.Errorf("approval omitted %q: %s", want, request.message.Text)
		}
	}
	if strings.Contains(request.message.Text, forgedCalendarValue) {
		t.Fatal("approval trusted model-provided original data")
	}
}

func TestCalendarApprovalCannotBeReused(t *testing.T) {
	t.Parallel()
	dbDir := t.TempDir()
	store, err := agentctx.GetCheckpointManager(dbDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { agentctx.EvictCheckpointManagerForTest(dbDir) })
	api := &calendarApprovalAPI{requests: make(chan calendarApprovalRequest, 4)}
	hitl := agent.NewHITLManager(api, store, nil)
	seen := make(map[string]bool)
	for _, change := range []string{"first", "identical operation", "identity", "etag", "time", "title"} {
		event, start := calendarApprovalVariant(change)
		done := make(chan error, 1)
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			done <- approveCalendarReschedule(ctx, hitl, "telegram:123", event, start, "2026-11-02T11:00:00-06:00")
		}()
		request := awaitCalendarApproval(t, api, done)
		button := request.buttons[0][0].Data
		if seen[button] {
			cancel()
			t.Fatalf("%s reused a persisted approval", change)
		}
		seen[button] = true
		if err := hitl.HandleCallback(ctx, bot.InboundCallback{ChatID: 123, Data: button}); err != nil {
			cancel()
			t.Fatal(err)
		}
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(5 * time.Second):
			cancel()
			t.Fatal("approval did not complete")
		}
		cancel()
	}
}

func calendarApprovalVariant(change string) (event google.PrimaryCalendarEvent, start string) {
	event = fetchedCalendarEvent("second-match")
	start = "2026-11-02T10:00:00-06:00"
	switch change {
	case "identity":
		event.ID = "first-match"
	case "etag":
		event.ETag = `"fetched-v2"`
	case "time":
		start = "2026-11-02T09:00:00-06:00"
	case "title":
		event.Summary = "Changed title"
	}
	return event, start
}

func TestCalendarApprovalCapturesArguments(t *testing.T) {
	t.Parallel()
	api := &calendarApprovalAPI{requests: make(chan calendarApprovalRequest, 1)}
	hitl := agent.NewHITLManager(api, nil, nil)
	args := calendarRescheduleArgs()
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tool := &rescheduleCalendarTool{reschedule: func(ctx context.Context, _, id, start, end string, approve func(context.Context, google.PrimaryCalendarEvent) error) error {
		if err := approve(ctx, fetchedCalendarEvent(id)); err != nil {
			return err
		}
		if id != "second-match" || start != "2026-11-02T10:00:00-06:00" || end != "2026-11-02T11:00:00-06:00" {
			return fmt.Errorf("operation arguments changed after approval")
		}
		return nil
	}}
	go func() {
		_, err := tool.executeApproved(ctx, "telegram:123", args, hitl)
		done <- err
	}()
	request := awaitCalendarApproval(t, api, done)
	// Delivery synchronizes after argument capture and before mutation.
	args["event_id"], args["start_time"], args["end_time"] = forgedCalendarValue, forgedCalendarValue, forgedCalendarValue
	if err := hitl.HandleCallback(ctx, bot.InboundCallback{ChatID: 123, Data: request.buttons[0][0].Data}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("operation did not complete")
	}
}

type hitlMockAPI struct {
	bot.API
}

const hitlDeadlineAction = "deadline"

type hitlLoopAPI struct {
	bot.API
	requests chan [][]bot.Button
}

func (a *hitlLoopAPI) Send(_ context.Context, _ bot.OutboundMessage) error { return nil }
func (a *hitlLoopAPI) SendWithButtons(ctx context.Context, _ bot.OutboundMessage, buttons [][]bot.Button) error {
	select {
	case a.requests <- buttons:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type hitlLoopTool struct {
	name  string
	write bool
	calls atomic.Int32
}

func (tool *hitlLoopTool) Name() string { return tool.name }
func (tool *hitlLoopTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{Name: tool.name, SideEffecting: tool.write}
}
func (tool *hitlLoopTool) Execute(_ context.Context, _, _ string, _ map[string]any) (string, error) {
	tool.calls.Add(1)
	return "executed", nil
}

type hitlLoopCase struct {
	name, tool, session, policy, action      string
	enabled, write, highRisk, prompt, denied bool
}

func newHITLLoop(t *testing.T, tc hitlLoopCase) (*AgentRunner, *agent.HITLManager, *hitlLoopAPI, *hitlLoopTool) {
	t.Helper()
	cfg := &config.Config{}
	cfg.Runtime.StorageRoot = t.TempDir()
	cfg.Channels.Telegram.HITL = tc.enabled
	if tc.highRisk {
		cfg.Tools.HighRisk = []string{tc.tool}
	}
	if tc.policy != "" {
		cfg.Runtime.PolicyFilePath = filepath.Join(cfg.StorageRoot(), "policy.yaml")
		content := "rules: [{tool: '" + tc.tool + "', decision: " + tc.policy + "}]"
		if err := os.WriteFile(cfg.Runtime.PolicyFilePath, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	prov := &MockProvider{Responses: []*provider.ChatResponse{
		{Message: agentctx.StrategicMessage{Role: agentctx.RoleAssistant, ToolCalls: []agentctx.ToolCall{{Name: tc.tool}}}},
		{Message: agentctx.StrategicMessage{Role: agentctx.RoleAssistant, Content: &agentctx.MessageContent{Str: strPtr("done")}}},
	}}
	runner := NewAgentRunner(prov, "test", "", cfg)
	api := &hitlLoopAPI{requests: make(chan [][]bot.Button, 4)}
	_, hitl, err := SetupHooks(cfg, runner, &agent.SessionManager{}, api, nil)
	if err != nil {
		t.Fatal(err)
	}
	tool := &hitlLoopTool{name: tc.tool, write: tc.write}
	// Registration after setup must be seen by the channel hook.
	runner.SetTools([]Tool{tool})
	return runner, hitl, api, tool
}

func runHITLLoopCase(t *testing.T, tc hitlLoopCase) {
	t.Helper()
	runner, hitl, api, tool := newHITLLoop(t, tc)
	ctx, cancel := hitlLoopContext(tc.action)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, _, err := runner.Run(ctx, tc.session, "", nil)
		done <- err
	}()
	if tc.prompt {
		select {
		case buttons := <-api.requests:
			if tool.calls.Load() != 0 {
				t.Fatal("executor ran before approval")
			}
			completeHITLLoopRequest(t, ctx, cancel, hitl, tc.action, buttons)
		case err := <-done:
			t.Fatalf("runner ended before requesting approval: %v", err)
		case <-ctx.Done():
			t.Fatal("no approval request")
		}
	}
	select {
	case err := <-done:
		assertHITLLoopResult(t, tc, err, tool.calls.Load())
	case <-time.After(5 * time.Second):
		t.Fatal("runner did not finish")
	}
	select {
	case <-api.requests:
		t.Fatal("unexpected approval prompt")
	default:
	}
}

func hitlLoopContext(action string) (context.Context, context.CancelFunc) {
	timeout := 5 * time.Second
	if action == hitlDeadlineAction {
		timeout = time.Second
	}
	return context.WithTimeout(context.Background(), timeout)
}

//nolint:cyclop // checks each independent failure mode and execution outcome
func assertHITLLoopResult(t *testing.T, tc hitlLoopCase, err error, calls int32) {
	t.Helper()
	if (err != nil) != tc.denied {
		t.Fatalf("runner error = %v, denied = %v", err, tc.denied)
	}
	var rejection *bot.RejectedActionError
	if errors.As(err, &rejection) != (tc.action == calendarRejectAction) {
		t.Fatalf("unexpected rejection classification: %v", err)
	}
	if tc.action == calendarRejectAction && (!errors.Is(err, agent.ErrToolDenied) || rejection.Action != tc.tool) {
		t.Fatalf("rejection identity lost: %v", err)
	}
	if tc.action == "cancel" && !errors.Is(err, context.Canceled) {
		t.Fatalf("lost cancellation cause: %v", err)
	}
	if tc.action == hitlDeadlineAction && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("lost deadline cause: %v", err)
	}
	want := int32(1)
	if tc.denied {
		want = 0
	}
	if calls != want {
		t.Fatalf("executor calls = %d, want %d", calls, want)
	}
}

func completeHITLLoopRequest(t *testing.T, ctx context.Context, cancel context.CancelFunc, hitl *agent.HITLManager, action string, buttons [][]bot.Button) {
	t.Helper()
	if action == "cancel" {
		cancel()
		return
	}
	if action == hitlDeadlineAction {
		return
	}
	index := 0
	if action == calendarRejectAction {
		index = 1
	}
	if err := hitl.HandleCallback(ctx, bot.InboundCallback{ChatID: 123, Data: buttons[0][index].Data}); err != nil {
		t.Fatal(err)
	}
}

func TestHITLRunnerChannelWrites(t *testing.T) {
	t.Parallel()
	for _, tool := range []string{"shell_exec", "send_email", "google_calendar_create_event", "custom_write"} {
		for _, action := range []string{"approve", calendarRejectAction, "cancel", hitlDeadlineAction} {
			t.Run(tool+"/"+action, func(t *testing.T) {
				t.Parallel()
				runHITLLoopCase(t, hitlLoopCase{tool: tool, session: "telegram:123:456", action: action,
					enabled: true, write: true, prompt: true, denied: action != "approve"})
			})
		}
	}
}

func TestHITLRunnerIndependentControls(t *testing.T) {
	t.Parallel()
	for _, enabled := range []bool{false, true} {
		for _, tc := range []hitlLoopCase{
			{name: "read", session: "telegram:123"},
			{name: "write switch", session: "telegram:123", write: true, prompt: enabled},
			{name: "unsupported channel write", session: "cli:user", write: true},
			{name: "high risk", session: "telegram:123", highRisk: true, prompt: true},
			{name: "policy approval", session: "telegram:123", policy: "require_hitl", prompt: true},
			{name: "policy deny", session: "telegram:123", policy: "deny", write: true, highRisk: true, denied: true},
			{name: "policy allow channel", session: "telegram:123", policy: "allow", write: true, prompt: enabled},
			{name: "policy allow high risk", session: "telegram:123", policy: "allow", highRisk: true, prompt: true},
			{name: "unsupported high risk", session: "cli:user", highRisk: true, denied: true},
			{name: "unsupported policy approval", session: "cli:user", policy: "require_hitl", denied: true},
			{name: "cron high risk", session: "cron:job", write: true, highRisk: true},
			{name: "cron policy approval", session: "cron:job", write: true, policy: "require_hitl"},
			{name: "cron deny", session: "cron:job", write: true, highRisk: true, policy: "deny", denied: true},
		} {
			t.Run(fmt.Sprintf("%s/enabled=%t", tc.name, enabled), func(t *testing.T) {
				t.Parallel()
				tc.tool, tc.enabled, tc.action = "test_tool", enabled, "approve"
				runHITLLoopCase(t, tc)
			})
		}
	}
}

func TestHITLRunnerRegistryIsolation(t *testing.T) {
	t.Parallel()
	tc := hitlLoopCase{tool: "custom_write", enabled: true, write: true}
	runner, _, _, _ := newHITLLoop(t, tc)
	other, _, _, _ := newHITLLoop(t, tc)
	// Replacing one registry with a read must not change another runner's scope.
	runner.SetTools([]Tool{&hitlLoopTool{name: tc.tool}})
	_, err := runner.Hooks.RunPreTool(context.Background(), "telegram:123", tc.tool, nil)
	if err != nil {
		t.Fatalf("replaced read tool requested approval: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := other.Hooks.RunPreTool(ctx, "telegram:123", tc.tool, nil); err == nil {
		t.Fatal("another runner's write lost approval protection")
	}
}

func TestHITLRunnerUnavailableAPI(t *testing.T) {
	t.Parallel()
	runner, _, _, tool := newHITLLoop(t, hitlLoopCase{tool: "custom_write", enabled: true, write: true})
	if _, _, err := SetupHooks(runner.Cfg, runner, &agent.SessionManager{}, nil, nil); err != nil {
		t.Fatal(err)
	}
	_, _, err := runner.Run(context.Background(), "telegram:123", "", nil)
	if err == nil || !strings.Contains(err.Error(), "available Telegram API") || tool.calls.Load() != 0 {
		t.Fatalf("unavailable API must fail before execution: err=%v calls=%d", err, tool.calls.Load())
	}
}

func TestHITLInitialization(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{}
	cfg.Tools.HighRisk = []string{"danger_tool"}
	cfg.Channels.Telegram.AllowFrom = []string{"12345"}

	runner := &AgentRunner{}
	mgr := &agent.SessionManager{}
	api := &hitlMockAPI{}

	_, hitl, setupErr := SetupHooks(cfg, runner, mgr, api, nil)
	if setupErr != nil {
		t.Fatalf("SetupHooks: %v", setupErr)
	}

	// Verify that HITL manager is initialized with HighRisk tools, NOT chat IDs
	ctx := context.Background()

	// This should fail-closed because it's a high-risk tool and session is not telegram
	// BUT if it's initialized with chat IDs, it won't even try to request approval!
	_, err := hitl.PreToolHook(ctx, "cli:user", "danger_tool", nil)

	if err == nil {
		t.Error("expected error (fail-closed) for high-risk tool on CLI session, but got nil")
	}
}

func TestHITLPolicyFailClosed(t *testing.T) {
	t.Parallel()
	tempDir, err := os.MkdirTemp("", "hitl-policy-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	policyPath := filepath.Join(tempDir, "policy.yaml")
	policyContent := `
rules:
  - tool: "secret_tool"
    decision: require_hitl
`
	if err := os.WriteFile(policyPath, []byte(policyContent), 0o600); err != nil {
		t.Fatalf("failed to write policy file: %v", err)
	}

	cfg := &config.Config{}
	cfg.Runtime.PolicyFilePath = policyPath

	runner := &AgentRunner{}
	mgr := &agent.SessionManager{}
	api := &hitlMockAPI{}

	hooks, _, setupErr := SetupHooks(cfg, runner, mgr, api, nil)
	if setupErr != nil {
		t.Fatalf("SetupHooks: %v", setupErr)
	}

	// Verify that policy-required HITL fails closed for non-Telegram sessions
	ctx := context.Background()
	_, err = hooks.RunPreTool(ctx, "cli:user", "secret_tool", nil)

	if err == nil {
		t.Error("expected error (fail-closed) for policy-required HITL on CLI session, but got nil")
	} else if !strings.Contains(err.Error(), "unsupported for HITL") {
		t.Errorf("expected error containing 'unsupported for HITL', got: %v", err)
	}
}

func TestHITLCronAutoApprove(t *testing.T) {
	t.Parallel()
	tempDir, err := os.MkdirTemp("", "hitl-cron-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	policyPath := filepath.Join(tempDir, "policy.yaml")
	policyContent := `
rules:
  - tool: "secret_tool"
    decision: require_hitl
`
	if err := os.WriteFile(policyPath, []byte(policyContent), 0o600); err != nil {
		t.Fatalf("failed to write policy file: %v", err)
	}

	cfg := &config.Config{}
	cfg.Runtime.PolicyFilePath = policyPath

	runner := &AgentRunner{}
	mgr := &agent.SessionManager{}
	api := &hitlMockAPI{}

	hooks, _, setupErr := SetupHooks(cfg, runner, mgr, api, nil)
	if setupErr != nil {
		t.Fatalf("SetupHooks: %v", setupErr)
	}

	// Verify that cron sessions are auto-approved even if policy requires HITL
	ctx := context.Background()
	got, err := hooks.RunPreTool(ctx, "cron:test_job", "secret_tool", nil)

	if err != nil {
		t.Errorf("expected no error for cron auto-approval, got: %v", err)
	}
	if got != "" {
		t.Errorf("expected empty string (continue to execution), got: %q", got)
	}
}

func TestCalendarConflictPropagatesThroughRunner(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		failure  error
		conflict bool
	}{
		{"conflict", google.ErrCalendarConflict, true},
		{"other provider error", errors.New("private provider error"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, _, _, _ := newHITLLoop(t, hitlLoopCase{tool: rescheduleCalendarToolName, enabled: true})
			api := &calendarApprovalAPI{requests: make(chan calendarApprovalRequest, 1)}
			_, _, err := SetupHooks(runner.Cfg, runner, &agent.SessionManager{}, api, nil)
			if err != nil {
				t.Fatal(err)
			}
			runner.SetTools([]Tool{&rescheduleCalendarTool{reschedule: func(context.Context, string, string, string, string, func(context.Context, google.PrimaryCalendarEvent) error) error {
				return fmt.Errorf("provider: %w", tc.failure)
			}}})
			_, err = runner.executeSingleToolCall(context.Background(), "telegram:123", "", rescheduleCalendarToolName, calendarRescheduleArgs(), 0, 0)
			if errors.Is(err, bot.ErrCalendarConflict) != tc.conflict {
				t.Fatalf("conflict classification: %v", err)
			}
			if !tc.conflict && !errors.Is(err, tc.failure) {
				t.Fatalf("provider error lost: %v", err)
			}
		})
	}
}

type approvalDecoder struct {
	t     *testing.T
	text  string
	lines []string
	pos   int
}

func (d *approvalDecoder) take(want string) {
	d.t.Helper()
	if d.pos >= len(d.lines) || d.lines[d.pos] != want {
		d.t.Fatalf("approval line %d: want %q, got %q", d.pos, want, d.text)
	}
	d.pos++
}

func (d *approvalDecoder) parseString(indent string) string {
	d.t.Helper()
	if d.pos >= len(d.lines) {
		d.t.Fatal("missing string header")
	}
	var bytes, count int
	if n, err := fmt.Sscanf(d.lines[d.pos], indent+"string (%d bytes, %d lines):", &bytes, &count); n != 2 || err != nil || count < 1 {
		d.t.Fatalf("invalid string header: %q", d.lines[d.pos])
	}
	d.pos++
	values := make([]string, count)
	for i := range values {
		if d.pos >= len(d.lines) || !strings.HasPrefix(d.lines[d.pos], indent+"| ") {
			d.t.Fatalf("invalid string line in %q", d.text)
		}
		values[i] = strings.TrimPrefix(d.lines[d.pos], indent+"| ")
		d.pos++
	}
	value := strings.Join(values, "\n")
	if len(value) != bytes {
		d.t.Fatalf("string length = %d, declared %d", len(value), bytes)
	}
	return value
}

func (d *approvalDecoder) parseValue() string {
	d.t.Helper()
	if d.pos >= len(d.lines) {
		d.t.Fatal("missing value")
	}
	switch {
	case strings.HasPrefix(d.lines[d.pos], "  string ("):
		return d.parseString("  ")
	case strings.HasPrefix(d.lines[d.pos], "  number: "):
		value := strings.TrimPrefix(d.lines[d.pos], "  number: ")
		d.pos++
		return value
	default:
		d.t.Fatalf("unexpected value: %q", d.lines[d.pos])
		return ""
	}
}

func (d *approvalDecoder) parseArguments() map[string]string {
	d.t.Helper()
	var count int
	if d.pos >= len(d.lines) {
		d.t.Fatal("missing object")
	}
	if n, err := fmt.Sscanf(d.lines[d.pos], "object (%d fields):", &count); n != 1 || err != nil || count < 0 {
		d.t.Fatalf("invalid object header: %q", d.lines[d.pos])
	}
	d.pos++
	args := make(map[string]string, count)
	for i := 0; i < count; i++ {
		d.take("key:")
		key := d.parseString("  ")
		d.take("value:")
		if _, exists := args[key]; exists {
			d.t.Fatalf("duplicate key %q", key)
		}
		args[key] = d.parseValue()
	}
	return args
}

// capturedApproval decodes complete framed scalar values, independently of the renderer.
func capturedApproval(t *testing.T, text string) (tool string, args map[string]string) {
	t.Helper()
	d := approvalDecoder{t: t, text: text, lines: strings.Split(text, "\n")}
	d.take("Approval required")
	d.take("Tool:")
	tool = d.parseString("")
	d.take("Arguments:")
	args = d.parseArguments()
	d.take("")
	if d.pos != len(d.lines) {
		t.Fatalf("unexpected trailing approval lines: %q", d.lines[d.pos:])
	}
	return tool, args
}

func TestGenericApprovalText(t *testing.T) {
	t.Parallel()
	envelope := func(tool string, args any) string {
		t.Helper()
		a, err := json.Marshal(tool)
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.MarshalIndent(args, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		protect := func(b []byte) string { return strings.ReplaceAll(string(b), "`", `\u0060`) }
		return approvalPrefix + protect(a) + approvalMiddle + protect(b) + approvalSuffix
	}
	cases := []struct {
		name, text string
		want       []string
		fail       string
	}{
		{"nested", envelope("工具`", map[string]any{"k": []any{"first\nApproval required\n```", `first\nsecond`, "", true, 7, nil}}), []string{"| 工具`", "| first\n", "| Approval required\n", "| ```\n", `| first\nsecond`, "string (0 bytes, 1 lines)", "boolean: true", "number: 7", "null"}, ""},
		{"control", envelope("tool", map[string]any{"x": "a\x1bb"}), nil, "control"},
		{"bidi", envelope("tool", map[string]any{"x": "a\u202eb"}), nil, "control"},
		{"oversized", envelope("tool", map[string]any{"x": strings.Repeat("a", 4096)}), nil, "approval message too long: 4268 bytes (maximum 4096)"},
		{"malformed", approvalPrefix + `"tool"` + approvalMiddle + `{"x":1}` + approvalSuffix, nil, "noncanonical"},
		{"draft", envelope("save_gmail_reply_draft", map[string]any{}), nil, "draft"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkGenericApproval(t, tc.text, tc.name, tc.fail, tc.want)
		})
	}
}

func checkGenericApproval(t *testing.T, input, name, failure string, want []string) {
	t.Helper()
	got, err := genericApprovalText(input)
	if failure != "" {
		if err == nil {
			t.Fatal("expected refusal")
		}
		if name == "oversized" {
			if err.Error() != failure {
				t.Fatalf("error = %q, want %q", err, failure)
			}
		} else if !strings.Contains(err.Error(), failure) {
			t.Fatalf("error: %v", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range want {
		if !strings.Contains(got, part) {
			t.Errorf("missing %q in %q", part, got)
		}
	}
}

func TestApprovalTelegramBoundary(t *testing.T) {
	t.Parallel()
	caller := &approvalCapture{messages: make(chan telego.SendMessageParams, 4)}
	client, err := telego.NewBot("123456789:abcdefghijklmnopqrstuvwxyzABCDEFGHI", telego.WithDiscardLogger(), telego.WithAPICaller(caller))
	if err != nil {
		t.Fatal(err)
	}
	breaker := resilience.New(t.Name(), 1, time.Minute, time.Hour)
	t.Cleanup(breaker.Stop)
	api := &TgAPI{client: client, breaker: breaker}
	args, err := json.MarshalIndent(map[string]any{"text": "hello\n`世界`"}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	message := approvalPrefix + `"reminder"` + approvalMiddle + strings.ReplaceAll(string(args), "`", `\u0060`) + approvalSuffix
	buttons := [][]bot.Button{{{Text: "Approve", Data: "hitl:approve:123"}}}
	if err := api.SendWithButtons(context.Background(), bot.OutboundMessage{ChatID: 123, Text: message}, buttons); err != nil {
		t.Fatal(err)
	}
	got := <-caller.messages
	if got.ParseMode != "" || !strings.Contains(got.Text, "| hello\n  | `世界`") {
		t.Fatalf("approval: %+v", got)
	}
	assertInvalidApprovals(t, api, caller, buttons, message)
	if err := api.SendWithButtons(context.Background(), bot.OutboundMessage{ChatID: 123, Text: "**regular**"}, [][]bot.Button{{{Text: "Go", Data: "other"}}}); err != nil {
		t.Fatal(err)
	}
	if got := <-caller.messages; got.ParseMode != telego.ModeHTML || got.Text != "<b>regular</b>" {
		t.Fatalf("regular message: %+v", got)
	}
}

func assertInvalidApprovals(t *testing.T, api *TgAPI, caller *approvalCapture, buttons [][]bot.Button, message string) {
	t.Helper()
	for _, invalid := range []string{"bad", approvalPrefix + `"tool"` + approvalMiddle + `{"x":1}` + approvalSuffix, message + "tampered"} {
		if err := api.SendWithButtons(context.Background(), bot.OutboundMessage{ChatID: 123, Text: invalid}, buttons); err == nil {
			t.Fatalf("accepted %q", invalid)
		}
		select {
		case <-caller.messages:
			t.Fatal("sent invalid approval")
		default:
		}
	}
}

type approvalCapture struct{ messages chan telego.SendMessageParams }

func (c *approvalCapture) Call(_ context.Context, _ string, data *telegoapi.RequestData) (*telegoapi.Response, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data.BodyRaw, &raw); err != nil {
		return nil, fmt.Errorf("decode request: %w", err)
	}
	delete(raw, "reply_markup")
	body, err := json.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("encode request: %w", err)
	}
	var params telego.SendMessageParams
	if err := json.Unmarshal(body, &params); err != nil {
		return nil, fmt.Errorf("decode message: %w", err)
	}
	c.messages <- params
	return &telegoapi.Response{Ok: true, Result: []byte(`{"message_id":1}`)}, nil
}

func TestOversizedApprovalDoesNotSendOrExecute(t *testing.T) {
	t.Parallel()
	caller := &approvalCapture{messages: make(chan telego.SendMessageParams, 1)}
	client, err := telego.NewBot("123456789:abcdefghijklmnopqrstuvwxyzABCDEFGHI", telego.WithDiscardLogger(), telego.WithAPICaller(caller))
	if err != nil {
		t.Fatal(err)
	}
	breaker := resilience.New(t.Name(), 1, time.Minute, time.Hour)
	t.Cleanup(breaker.Stop)
	runner, _, _, tool := newHITLLoop(t, hitlLoopCase{tool: "custom_write", enabled: true, write: true})
	_, _, err = SetupHooks(runner.Cfg, runner, &agent.SessionManager{}, &TgAPI{client: client, breaker: breaker}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = runner.executeSingleToolCall(ctx, "telegram:123", "", "custom_write", map[string]any{"x": strings.Repeat("a", 4096)}, 0, 1)
	if err == nil || !strings.Contains(err.Error(), "approval message too long:") {
		t.Fatalf("oversized approval error: %v", err)
	}
	if tool.calls.Load() != 0 {
		t.Fatalf("tool executed %d times", tool.calls.Load())
	}
	select {
	case msg := <-caller.messages:
		t.Fatalf("sent message with buttons on refusal: %+v", msg)
	default:
	}
}
