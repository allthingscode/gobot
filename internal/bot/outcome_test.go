//nolint:testpackage // exercises dispatch and its error boundary
package bot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/allthingscode/gobot/internal/observability"
)

//nolint:paralleltest,gocognit,cyclop // table covers traced and untraced dispatch while capturing the global logger
func TestExpectedOutcomes(t *testing.T) {
	denied := errors.New("denied")
	delivery := errors.New("delivery failure")
	cases := []struct {
		name     string
		err      error
		text     string
		sendErr  error
		expected bool
	}{
		{"tool rejection", fmt.Errorf("wrapped: %w", &RejectedActionError{Action: "shell_exec", Cause: denied}), "The action shell_exec was cancelled at the approval step.", nil, true},
		{"calendar rejection", &RejectedActionError{Action: "reschedule_calendar_event", Cause: denied}, "The action reschedule_calendar_event was cancelled at the approval step.", nil, true},
		{"unsafe action", &RejectedActionError{Action: "secret private args", Cause: denied}, "The action requested action was cancelled at the approval step.", nil, true},
		{"conflict", fmt.Errorf("wrapped: %w", ErrCalendarConflict), "The calendar event changed. Please make a fresh request and approve it again.", nil, true},
		{"delivery fails", &RejectedActionError{Action: "shell_exec", Cause: denied}, "The action shell_exec was cancelled at the approval step.", delivery, true},
		{"policy denial", denied, "I couldn't finish processing your message. Some actions may already have completed. Please check before trying again.", nil, false},
		{"timeout", context.DeadlineExceeded, "I couldn't finish processing your message. Some actions may already have completed. Please check before trying again.", nil, false},
	}
	for _, traced := range []bool{false, true} {
		for _, tc := range cases {
			t.Run(fmt.Sprintf("%s/traced=%t", tc.name, traced), func(t *testing.T) {
				api := &recoveryAPI{mockAPI: newMockAPI()}
				api.sendErr = tc.sendErr
				handler := &recoveryHandler{mockHandler: &mockHandler{err: tc.err}}
				b := New(api, handler)
				if traced {
					p, err := observability.NewProvider(observability.Config{})
					if err != nil {
						t.Fatal(err)
					}
					defer func() { _ = p.Shutdown(context.Background()) }()
					b.SetTracer(observability.NewDispatchTracer(p))
				}
				msg := InboundMessage{ChatID: 123, SenderID: 456, ThreadID: 7, MessageID: 89, Text: "hello"}
				var logs bytes.Buffer
				previous := slog.Default()
				slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
				defer slog.SetDefault(previous)
				b.dispatch(context.Background(), msg)
				sent := api.attempts
				if len(sent) != 1 || sent[0].Text != tc.text || sent[0].ChatID != msg.ChatID || sent[0].ThreadID != msg.ThreadID || sent[0].ReplyToID != msg.MessageID {
					t.Fatalf("unexpected reply: %+v", sent)
				}
				failed := strings.Contains(logs.String(), `"level":"ERROR"`)
				if failed != (!tc.expected || tc.sendErr != nil) {
					t.Fatalf("unexpected logs: %s", logs.String())
				}
				if tc.sendErr != nil {
					err := b.handleAndSend(context.Background(), "telegram:123", msg)
					if !errors.Is(err, tc.err) || !errors.Is(err, tc.sendErr) {
						t.Fatalf("lost errors: %v", err)
					}
				}
			})
		}
	}
}
