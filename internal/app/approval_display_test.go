//nolint:testpackage // exercises the Telegram approval boundary.
package app

import (
	"context"
	"fmt"
	"time"

	"encoding/json"
	"github.com/allthingscode/gobot/internal/bot"
	"github.com/allthingscode/gobot/internal/resilience"
	telego "github.com/mymmrac/telego"
	"github.com/mymmrac/telego/telegoapi"
	"strings"
	"testing"
)

//nolint:gocognit // Covers valid and rejected envelope variants.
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
		{"oversized", envelope("tool", map[string]any{"x": strings.Repeat("a", 4096)}), nil, "bytes"},
		{"malformed", approvalPrefix + `"tool"` + approvalMiddle + `{"x":1}` + approvalSuffix, nil, "noncanonical"},
		{"draft", envelope("save_gmail_reply_draft", map[string]any{}), nil, "draft"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := genericApprovalText(tc.text)
			if tc.fail != "" {
				if err == nil || !strings.Contains(err.Error(), tc.fail) {
					t.Fatalf("error: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, part := range tc.want {
				if !strings.Contains(got, part) {
					t.Errorf("missing %q in %q", part, got)
				}
			}
		})
	}
}

//nolint:paralleltest,cyclop // circuit breaker registry is shared across tests.
func TestApprovalTelegramBoundary(t *testing.T) {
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
	if err := api.SendWithButtons(context.Background(), bot.OutboundMessage{ChatID: 123, Text: "**regular**"}, [][]bot.Button{{{Text: "Go", Data: "other"}}}); err != nil {
		t.Fatal(err)
	}
	if got := <-caller.messages; got.ParseMode != telego.ModeHTML || got.Text != "<b>regular</b>" {
		t.Fatalf("regular message: %+v", got)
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
