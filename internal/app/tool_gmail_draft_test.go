//nolint:testpackage,paralleltest // exercises unexported safety paths with isolated fakes.
package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/allthingscode/gobot/internal/agent"
	"github.com/allthingscode/gobot/internal/bot"
	"github.com/allthingscode/gobot/internal/config"
	"github.com/allthingscode/gobot/internal/integrations/google"
	"strings"
	"testing"
	"time"
)

func TestDraftApprovalText(t *testing.T) {
	args := map[string]any{"source_id": "abc", "thread_id": "thread", "recipient": "a@example.com", "subject": "こんにちは", "reply": "first\nsecond ` <&>"}
	data, _ := json.MarshalIndent(args, "", "  ")
	protected := strings.ReplaceAll(string(data), "`", `\u0060`)
	text := "**Approval Required**\nTool:\n```\n\"save_gmail_reply_draft\"\n```\nArgs:\n```\n" + protected + "\n```"
	got, ok := draftApprovalText(text)
	if !ok || !strings.Contains(got, "first\nsecond ` <&>") || !strings.Contains(got, "こんにちは") {
		t.Fatalf("display %q", got)
	}
	if _, ok := draftApprovalText("other"); ok {
		t.Fatal("matched unrelated approval")
	}
}

// The real hook is exercised with an in-memory Gmail service and HITL callbacks.
type draftFake struct {
	reads, writes int
	change        bool
}

func (f *draftFake) GetMessage(context.Context, string) (*google.Message, error) {
	f.reads++
	body := "source"
	if f.change && f.reads > 1 {
		body = "changed"
	}
	return &google.Message{ID: "abc", ThreadID: "thread", Payload: &google.Payload{MimeType: "text/plain", Body: &google.Body{Data: base64.URLEncoding.EncodeToString([]byte(body))}, Headers: []google.Header{{Name: "From", Value: "=?UTF-8?B?5pel5pys?= <a@example.com>"}, {Name: "Subject", Value: "subject"}, {Name: "Message-ID", Value: "<x@example.com>"}}}}, nil
}
func (f *draftFake) CreateReplyDraft(context.Context, google.ReplySource, string) (string, error) {
	f.writes++
	return "draft", nil
}

//nolint:gocognit // covers the approval lifecycle.
func TestDraftApprovalLifecycle(t *testing.T) {
	for _, tc := range []struct {
		name, action, policy string
		change, disabled     bool
		want                 bool
	}{{"approve", "approve", "", false, false, true}, {"reject", "reject", "", false, false, false}, {"changed", "approve", "", true, false, false}, {"disabled", "", "", false, true, false}, {"deny", "", "deny", false, false, false}, {"require", "approve", "require_hitl", false, false, true}, {"cancel", "cancel", "", false, false, false}} {
		t.Run(tc.name, func(t *testing.T) {
			runner, _, _, _ := newHITLLoop(t, hitlLoopCase{tool: draftReplyToolName, enabled: !tc.disabled, policy: tc.policy})
			api := &calendarApprovalAPI{requests: make(chan calendarApprovalRequest, 1)}
			hooks, hitl, err := SetupHooks(runner.Cfg, runner, &agent.SessionManager{}, api, nil)
			if err != nil {
				t.Fatal(err)
			}
			pre, post := 0, 0
			hooks.RegisterPreTool(func(context.Context, string, string, map[string]any) (string, error) { pre++; return "", nil })
			hooks.RegisterPostTool(func(_ context.Context, _ string, result any) any { post++; return result })
			fake := &draftFake{change: tc.change}
			tool := &draftReplyTool{factory: func(context.Context, string) (draftReplyService, error) { return fake, nil }}
			runner.SetTools([]Tool{tool})
			done := make(chan error, 1)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() {
				_, err := runner.executeSingleToolCall(ctx, "telegram:123", "", draftReplyToolName, map[string]any{"message_id": "abc", "body": "line one\nline two"}, 0, 0)
				done <- err
			}()
			if tc.action != "" {
				req := awaitCalendarApproval(t, api, done)
				if !strings.Contains(req.message.Text, "line one") || !strings.Contains(req.message.Text, "abc") || !strings.Contains(req.message.Text, "日本") {
					t.Fatal("missing approval details")
				}
				finishCalendarApproval(t, hitl, ctx, req, tc.action, cancel)
			}
			select {
			case err := <-done:
				if tc.want && (pre != 1 || post != 1) {
					t.Fatalf("hooks pre=%d post=%d", pre, post)
				}
				if (fake.writes == 1) != tc.want || (!tc.change && (err == nil) != tc.want) {
					t.Fatalf("error %v, writes %d", err, fake.writes)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("timeout")
			}
		})
	}
}

func TestDraftFailClosed(t *testing.T) {
	fake := &draftFake{}
	tool := &draftReplyTool{factory: func(context.Context, string) (draftReplyService, error) { return fake, nil }}
	if _, err := tool.Execute(context.Background(), "telegram:123", "", map[string]any{}); err == nil {
		t.Fatal("direct execution accepted")
	}
	hitl := agent.NewHITLManager(nil, nil, nil)
	cases := []struct {
		session string
		args    map[string]any
	}{{"cron:job", map[string]any{"message_id": "abc", "body": "x"}}, {"cli:1", map[string]any{"message_id": "abc", "body": "x"}}, {"telegram:123", map[string]any{"message_id": "../bad", "body": "x"}}, {"telegram:123", map[string]any{"message_id": "abc", "body": "x", "bcc": "x@example.com"}}, {"telegram:123", map[string]any{"message_id": "abc", "body": ""}}, {"telegram:123", map[string]any{"message_id": "abc", "body": strings.Repeat("a", 3001)}}, {"telegram:123", map[string]any{"message_id": "abc", "body": "x"}}}
	for _, c := range cases {
		if _, err := tool.executeApproved(context.WithValue(context.Background(), draftAuthorizationKey{}, &draftAuthorization{}), c.session, c.args, hitl); err == nil {
			t.Fatalf("accepted %v", c.args)
		}
	}
	if fake.writes != 0 {
		t.Fatal("unexpected write")
	}
}
func TestDraftRegistration(t *testing.T) {
	for _, tc := range []struct{ read, draft, want bool }{{false, false, false}, {false, true, false}, {true, false, false}, {true, true, true}} {
		cfg := &config.Config{}
		cfg.Runtime.UserEmail = "a@example.com"
		cfg.Runtime.GmailReadonly = tc.read
		cfg.Runtime.GmailReplyDrafts = tc.draft
		tools := appendGmailTools(cfg, "", nil, nil, nil, nil)
		found := false
		for _, tool := range tools {
			if tool.Name() == draftReplyToolName {
				found = true
				if !tool.Declaration().SideEffecting {
					t.Fatal("not side effecting")
				}
			}
		}
		if found != tc.want {
			t.Fatalf("read=%v draft=%v found=%v", tc.read, tc.draft, found)
		}
	}
}

type failingDraftApprovalAPI struct{ bot.API }

func (failingDraftApprovalAPI) SendWithButtons(context.Context, bot.OutboundMessage, [][]bot.Button) error {
	return fmt.Errorf("delivery failure")
}
func TestDraftDeliveryFailure(t *testing.T) {
	fake := &draftFake{}
	tool := &draftReplyTool{factory: func(context.Context, string) (draftReplyService, error) { return fake, nil }}
	hitl := agent.NewHITLManager(failingDraftApprovalAPI{}, nil, nil)
	ctx := context.WithValue(context.Background(), draftAuthorizationKey{}, &draftAuthorization{})
	if _, err := tool.executeApproved(ctx, "telegram:123", map[string]any{"message_id": "abc", "body": "reply"}, hitl); err == nil || fake.writes != 0 {
		t.Fatalf("err=%v writes=%d", err, fake.writes)
	}
}
func TestDraftFreshApproval(t *testing.T) {
	runner, _, _, _ := newHITLLoop(t, hitlLoopCase{tool: draftReplyToolName, enabled: true})
	api := &calendarApprovalAPI{requests: make(chan calendarApprovalRequest, 2)}
	_, hitl, err := SetupHooks(runner.Cfg, runner, &agent.SessionManager{}, api, nil)
	if err != nil {
		t.Fatal(err)
	}
	fake := &draftFake{}
	runner.SetTools([]Tool{&draftReplyTool{factory: func(context.Context, string) (draftReplyService, error) { return fake, nil }}})
	last := ""
	for range 2 {
		done := make(chan error, 1)
		go func() {
			_, err := runner.executeSingleToolCall(context.Background(), "telegram:123", "", draftReplyToolName, map[string]any{"message_id": "abc", "body": "reply"}, 0, 0)
			done <- err
		}()
		req := awaitCalendarApproval(t, api, done)
		data := req.buttons[0][0].Data
		if data == last {
			t.Fatal("reused approval")
		}
		last = data
		finishCalendarApproval(t, hitl, context.Background(), req, "approve", func() {})
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if fake.writes != 2 {
		t.Fatalf("writes=%d", fake.writes)
	}
}

func TestDraftAuthorizationConsumed(t *testing.T) {
	for _, changed := range []bool{false, true} {
		t.Run(fmt.Sprintf("changed=%v", changed), func(t *testing.T) {
			fake := &draftFake{change: changed}
			msg, err := fake.GetMessage(context.Background(), "abc")
			if err != nil {
				t.Fatal(err)
			}
			source, err := google.ValidateReplySource(msg, "abc")
			if err != nil {
				t.Fatal(err)
			}
			auth := &draftAuthorization{service: fake, source: source, body: "reply", session: "telegram:123", approved: true}
			ctx := context.WithValue(context.Background(), draftAuthorizationKey{}, auth)
			tool := &draftReplyTool{}
			_, err = tool.Execute(ctx, auth.session, "", nil)
			if (err != nil) != changed {
				t.Fatalf("first execution: %v", err)
			}
			reads, writes := fake.reads, fake.writes
			_, err = tool.Execute(ctx, auth.session, "", nil)
			if !errors.Is(err, agent.ErrToolDenied) || fake.reads != reads || fake.writes != writes || writes != 1-btoi(changed) {
				t.Fatalf("second execution: err=%v reads=%d writes=%d", err, fake.reads, fake.writes)
			}
		})
	}
}

func btoi(v bool) int {
	if v {
		return 1
	}
	return 0
}

func TestDraftDeadline(t *testing.T) {
	fake := &draftFake{}
	tool := &draftReplyTool{factory: func(context.Context, string) (draftReplyService, error) { return fake, nil }}
	api := &calendarApprovalAPI{requests: make(chan calendarApprovalRequest, 1)}
	hitl := agent.NewHITLManager(api, nil, nil)
	base, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond) //timing:ok test approval deadline expiry without writing draft
	defer cancel()
	ctx := context.WithValue(base, draftAuthorizationKey{}, &draftAuthorization{})
	_, err := tool.executeApproved(ctx, "telegram:123", map[string]any{"message_id": "abc", "body": "reply"}, hitl)
	if err == nil || fake.writes != 0 {
		t.Fatalf("err=%v writes=%d", err, fake.writes)
	}
}
