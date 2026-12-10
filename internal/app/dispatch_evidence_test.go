//nolint:testpackage // exercises the complete runner and Telegram dispatch boundary
package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/allthingscode/gobot/internal/agent"
	"github.com/allthingscode/gobot/internal/bot"
	agentctx "github.com/allthingscode/gobot/internal/context"
	"github.com/allthingscode/gobot/internal/integrations/google"
	"github.com/allthingscode/gobot/internal/observability"
	"github.com/allthingscode/gobot/internal/provider"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

type evidenceLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *evidenceLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}
func (l *evidenceLog) String() string { l.mu.Lock(); defer l.mu.Unlock(); return l.buf.String() }

const evidenceGenericRejection = "generic rejection"
const evidenceCalendarConflict = "calendar conflict"

type dispatchEvidenceAPI struct {
	bot.API
	updates   chan bot.InboundMessage
	callbacks chan bot.InboundCallback
	approvals chan calendarApprovalRequest
	replies   chan bot.OutboundMessage
}

func (a *dispatchEvidenceAPI) Updates(context.Context, int) (<-chan bot.InboundMessage, error) {
	return a.updates, nil
}
func (a *dispatchEvidenceAPI) Callbacks(context.Context) (<-chan bot.InboundCallback, error) {
	return a.callbacks, nil
}
func (a *dispatchEvidenceAPI) Send(_ context.Context, m bot.OutboundMessage) error {
	if m.Text != "Request Rejected." && m.Text != "Request Approved." {
		a.replies <- m
	}
	return nil
}
func (a *dispatchEvidenceAPI) SendWithButtons(_ context.Context, m bot.OutboundMessage, b [][]bot.Button) error {
	a.approvals <- calendarApprovalRequest{m, b}
	return nil
}
func (a *dispatchEvidenceAPI) Typing(context.Context, int64, int64) func() { return func() {} }
func (a *dispatchEvidenceAPI) Stop()                                       {}

type evidenceTransport func(*http.Request) (*http.Response, error)

func (f evidenceTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

//nolint:paralleltest,gocognit // uses global telemetry, HTTP client and logger, covering the full boundary
func TestApprovalAndConflictDispatchEvidence(t *testing.T) {
	for _, scenario := range []string{evidenceGenericRejection, "calendar rejection", evidenceCalendarConflict} {
		for _, traced := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/traced=%t", scenario, traced), func(t *testing.T) {
				var logs evidenceLog
				oldLog := slog.Default()
				slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
				defer slog.SetDefault(oldLog)
				oldTracer := otel.GetTracerProvider()
				recorder := tracetest.NewSpanRecorder()
				tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))
				otel.SetTracerProvider(tp)
				defer otel.SetTracerProvider(oldTracer)
				defer func() { _ = tp.Shutdown(context.Background()) }()
				oldClient := google.TimeoutClient
				defer func() { google.TimeoutClient = oldClient }()
				root := t.TempDir()
				token, err := json.Marshal(map[string]any{"token": "fake", "expiry": time.Now().Add(time.Hour)})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(google.GoogleTokenPath(root), token, 0o600); err != nil {
					t.Fatal(err)
				}
				var patches atomic.Int32
				google.TimeoutClient = &http.Client{Transport: evidenceTransport(func(r *http.Request) (*http.Response, error) {
					if r.Method == http.MethodPatch {
						patches.Add(1)
						if r.Header.Get("If-Match") != `"fetched-v1"` {
							t.Errorf("If-Match = %q", r.Header.Get("If-Match"))
						}
						return &http.Response{StatusCode: 412, Body: io.NopCloser(strings.NewReader("private conflict")), Header: make(http.Header)}, nil
					}
					event := fetchedCalendarEvent("second-match")
					event.Status = "confirmed"
					body, _ := json.Marshal(event)
					return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body)), Header: make(http.Header)}, nil
				})}
				toolName := "shell_exec"
				args := map[string]any{}
				if scenario != evidenceGenericRejection {
					toolName = rescheduleCalendarToolName
					args = calendarRescheduleArgs()
				}
				runner, _, _, generic := newHITLLoop(t, hitlLoopCase{tool: toolName, enabled: true, write: true})
				runner.Prov = &MockProvider{Responses: []*provider.ChatResponse{
					{Message: agentctx.StrategicMessage{Role: agentctx.RoleAssistant, ToolCalls: []agentctx.ToolCall{{Name: toolName, Args: args}}}},
					{Message: agentctx.StrategicMessage{Role: agentctx.RoleAssistant, Content: &agentctx.MessageContent{Str: strPtr("recovered")}}},
				}}
				api := &dispatchEvidenceAPI{updates: make(chan bot.InboundMessage, 2), callbacks: make(chan bot.InboundCallback), approvals: make(chan calendarApprovalRequest, 1), replies: make(chan bot.OutboundMessage, 2)}
				mgr := agent.NewSessionManager(runner, nil, "test")
				_, hitl, err := SetupHooks(runner.Cfg, runner, mgr, api, nil)
				if err != nil {
					t.Fatal(err)
				}
				if scenario != evidenceGenericRejection {
					runner.SetTools([]Tool{&rescheduleCalendarTool{secretsRoot: root, reschedule: google.ReschedulePrimaryEvent}})
				}
				b := bot.New(api, &DispatchHandler{Mgr: mgr, Hitl: hitl})
				if traced {
					p, err := observability.NewProvider(observability.Config{})
					if err != nil {
						t.Fatal(err)
					}
					b.SetTracer(observability.NewDispatchTracer(p))
				}
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan error, 1)
				go func() { done <- b.Run(ctx) }()
				defer func() { cancel(); <-done }()
				msg := bot.InboundMessage{ChatID: 123, SenderID: 456, ThreadID: 7, MessageID: 89, Text: "please"}
				api.updates <- msg
				var req calendarApprovalRequest
				select {
				case req = <-api.approvals:
				case <-time.After(5 * time.Second):
					t.Fatal("missing approval")
				}
				index := 1
				if scenario == evidenceCalendarConflict {
					index = 0
				}
				if err := hitl.HandleCallback(ctx, bot.InboundCallback{ChatID: 123, Data: req.buttons[0][index].Data}); err != nil {
					t.Fatal(err)
				}
				var reply bot.OutboundMessage
				select {
				case reply = <-api.replies:
				case <-time.After(5 * time.Second):
					t.Fatal("missing reply")
				}
				want := "The action " + toolName + " was cancelled at the approval step."
				if scenario == evidenceCalendarConflict {
					want = "The calendar event changed. Please make a fresh request and approve it again."
				}
				if reply.Text != want || reply.ChatID != msg.ChatID || reply.ThreadID != msg.ThreadID || reply.ReplyToID != msg.MessageID {
					t.Fatalf("reply: %+v", reply)
				}
				if scenario == evidenceGenericRejection && generic.calls.Load() != 0 {
					t.Fatal("rejected tool executed")
				}
				expectedPatches := int32(0)
				if scenario == evidenceCalendarConflict {
					expectedPatches = 1
				}
				if patches.Load() != expectedPatches {
					t.Fatalf("patches=%d", patches.Load())
				}
				if scenario != evidenceCalendarConflict {
					msg.MessageID++
					msg.Text = "next"
					api.updates <- msg
					select {
					case next := <-api.replies:
						if next.Text != "recovered" {
							t.Fatalf("next reply: %+v", next)
						}
					case <-time.After(5 * time.Second):
						t.Fatal("same session did not recover")
					}
				}
				deadline := time.Now().Add(5 * time.Second)
				for traced && len(recorder.Ended()) == 0 && time.Now().Before(deadline) {
					time.Sleep(time.Millisecond) //timing:ok poll ended dispatch span, deadline 5s
				}
				if traced {
					spans := recorder.Ended()
					if len(spans) == 0 {
						t.Fatal("no recorded dispatch span")
					}
					for _, span := range spans {
						if span.Name() == "telegram.dispatch" && span.Status().Code == codes.Error {
							t.Fatalf("failed span: %+v", span.Status())
						}
					}
				}
				if traced {
					found := false
					for _, span := range recorder.Ended() {
						if span.Name() == "telegram.dispatch" {
							found = true
						}
					}
					if !found {
						t.Fatal("missing dispatch span")
					}
				}
				if strings.Contains(logs.String(), `"level":"ERROR"`) || strings.Contains(reply.Text, "private") || strings.Contains(reply.Text, "couldn't finish") {
					t.Fatalf("unexpected logs/reply: %s %+v", logs.String(), reply)
				}
			})
		}
	}
}
