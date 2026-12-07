package app

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/allthingscode/gobot/internal/agent"
	"github.com/allthingscode/gobot/internal/bot"
	"github.com/allthingscode/gobot/internal/config"
	"github.com/allthingscode/gobot/internal/integrations/google"
	"github.com/allthingscode/gobot/internal/observability"
)

type capturedEmailSender struct {
	destinations []string
	contents     []google.EmailContent
	err          error
}

func (s *capturedEmailSender) Send(_ context.Context, to string, content google.EmailContent) error {
	s.destinations = append(s.destinations, to)
	s.contents = append(s.contents, content)
	return s.err
}

func TestSendEmailOwnerDestination(t *testing.T) {
	t.Parallel()
	for _, traced := range []bool{false, true} {
		for _, recipient := range []struct {
			name, value string
			present     bool
		}{
			{name: "absent"}, {name: "malicious", value: "attacker@example.com", present: true}, {name: "different", value: "other@example.com", present: true},
		} {
			t.Run(recipient.name+map[bool]string{false: "/untraced", true: "/traced"}[traced], func(t *testing.T) {
				t.Parallel()
				checkOwnerDestination(t, traced, recipient.value, recipient.present)
			})
		}
	}
}

func checkOwnerDestination(t *testing.T, traced bool, value string, present bool) {
	t.Helper()
	var tracer *observability.DispatchTracer
	if traced {
		tracer = observability.NewDispatchTracer(nil)
	}
	sender := &capturedEmailSender{}
	tool := newSendEmailTool("secrets", t.TempDir(), "owner@example.com", nil, tracer, nil)
	tool.sendFactory = func(context.Context, string) (emailSender, error) { return sender, nil }
	args := map[string]any{"subject": "subject", "body": draftBodyArg}
	if present {
		args["to"] = value
	}
	result, err := tool.Execute(context.Background(), "telegram:123", "123", args)
	if err != nil {
		t.Fatal(err)
	}
	if len(sender.destinations) != 1 || sender.destinations[0] != "owner@example.com" {
		t.Fatalf("actual send destinations = %v, want exactly [owner@example.com]", sender.destinations)
	}
	if sender.contents[0].Subject != "subject" || sender.contents[0].Plain != draftBodyArg || !strings.Contains(result, "owner@example.com") {
		t.Fatalf("content or result changed: %+v, %q", sender.contents[0], result)
	}
}

func TestSendEmailFailureAndIdempotency(t *testing.T) {
	t.Parallel()
	authErr := errors.New("auth failed")
	sendErr := errors.New("send failed")
	for _, tc := range []struct {
		name       string
		auth, send error
		repeat     bool
	}{
		{name: "auth", auth: authErr}, {name: "send", send: sendErr, repeat: true}, {name: "success", repeat: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkEmailFailure(t, tc.auth, tc.send, tc.repeat)
		})
	}
}

func checkEmailFailure(t *testing.T, authErr, sendErr error, repeat bool) {
	t.Helper()
	sender := &capturedEmailSender{err: sendErr}
	tool := newSendEmailTool("secrets", t.TempDir(), "owner@example.com", NewToolRegistry(t.TempDir()), nil, nil)
	tool.sendFactory = func(context.Context, string) (emailSender, error) { return sender, authErr }
	args := map[string]any{"subject": "subject", "body": draftBodyArg, "execution_id": "id"}
	result, err := tool.Execute(context.Background(), "telegram:123", "123", args)
	if authErr != nil {
		if !errors.Is(err, authErr) || len(sender.destinations) != 0 {
			t.Fatalf("auth error = %v, sends = %v", err, sender.destinations)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if sendErr != nil && !strings.Contains(result, "Report saved to:") {
		t.Fatalf("missing fallback result: %q", result)
	}
	if repeat {
		_, err = tool.Execute(context.Background(), "telegram:123", "123", args)
		if err != nil {
			t.Fatal(err)
		}
	}
	want := 1
	if sendErr != nil {
		want = 2
	}
	if len(sender.destinations) != want {
		t.Fatalf("send count = %d, want %d", len(sender.destinations), want)
	}
}

type approvalRecordingTool struct {
	Tool
	calls atomic.Int32
}

func (t *approvalRecordingTool) Execute(context.Context, string, string, map[string]any) (string, error) {
	t.calls.Add(1)
	return "executed", nil
}

func TestRegisteredWriteToolsRequireChannelApproval(t *testing.T) {
	t.Parallel()
	for _, name := range []string{sendEmailToolName, shellExecToolName, "create_calendar_event", readTextFileToolName} {
		for _, action := range []string{"approve", calendarRejectAction} {
			if name == readTextFileToolName && action == calendarRejectAction {
				continue
			}
			t.Run(name+"/"+action, func(t *testing.T) {
				t.Parallel()
				checkRegisteredApproval(t, name, action)
			})
		}
	}
}

func checkRegisteredApproval(t *testing.T, name, action string) {
	t.Helper()
	cfg := &config.Config{}
	cfg.Runtime.StorageRoot = t.TempDir()
	cfg.Runtime.UserEmail = "owner@example.com"
	cfg.Channels.Telegram.HITL = true
	prov := &MockProvider{}
	runner := NewAgentRunner(prov, "test", "", cfg)
	runner.SetTools(RegisterTools(cfg, prov, "test", nil, nil, nil, nil, nil, nil, nil))
	registered := runner.ToolsByName[name]
	if registered == nil {
		t.Fatalf("registered tool %q missing", name)
	}
	write := name != readTextFileToolName
	if registered.Declaration().SideEffecting != write || runner.SideEffectingTools[name] != write {
		t.Fatalf("registered %s: declaration side effect = %v, runner side effect = %v, want %v", name, registered.Declaration().SideEffecting, runner.SideEffectingTools[name], write)
	}
	fake := &approvalRecordingTool{Tool: registered}
	runner.ToolsByName[name] = fake
	api := &hitlLoopAPI{requests: make(chan [][]bot.Button, 1)}
	_, hitl, err := SetupHooks(cfg, runner, &agent.SessionManager{}, api, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := runner.executeSingleToolCall(ctx, "telegram:123", "123", name, map[string]any{}, 0, 1)
		done <- err
	}()

	awaitRegisteredApproval(t, ctx, hitl, api, done, fake, write, action)
	assertRegisteredResult(t, ctx, api, done, fake, action)
}

func awaitRegisteredApproval(t *testing.T, ctx context.Context, hitl *agent.HITLManager, api *hitlLoopAPI, done <-chan error, fake *approvalRecordingTool, write bool, action string) {
	t.Helper()
	if write {
		select {
		case buttons := <-api.requests:
			if fake.calls.Load() != 0 {
				t.Fatal("execution occurred before approval")
			}
			index := 0
			if action == calendarRejectAction {
				index = 1
			}
			if err := hitl.HandleCallback(ctx, bot.InboundCallback{ChatID: 123, Data: buttons[0][index].Data}); err != nil {
				t.Fatal(err)
			}
		case err := <-done:
			t.Fatalf("execution finished before approval request: %v", err)
		case <-ctx.Done():
			t.Fatal("approval request missing")
		}
	}
}

func assertRegisteredResult(t *testing.T, ctx context.Context, api *hitlLoopAPI, done <-chan error, fake *approvalRecordingTool, action string) {
	t.Helper()

	select {
	case err := <-done:
		denied := action == calendarRejectAction
		if errors.Is(err, agent.ErrToolDenied) != denied {
			t.Fatalf("denied = %v, error = %v", denied, err)
		}
		if !denied && err != nil {
			t.Fatal(err)
		}
		want := int32(1)
		if denied {
			want = 0
		}
		if fake.calls.Load() != want {
			t.Fatalf("execution count = %d, want %d", fake.calls.Load(), want)
		}
	case <-ctx.Done():
		t.Fatal("execution did not finish")
	}
	select {
	case <-api.requests:
		t.Fatal("unexpected approval request")
	default:
	}
}
