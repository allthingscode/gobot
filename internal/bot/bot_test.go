//nolint:testpackage // requires unexported bot internals for testing
package bot

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/allthingscode/gobot/internal/observability"
	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
)

// ── Mock API ──────────────────────────────────────────────────────────────────

type mockAPI struct {
	updates   chan InboundMessage
	callbacks chan InboundCallback
	sent      []OutboundMessage
	sendErr   error
	stopped   bool
	mu        sync.Mutex
}

func newMockAPI(msgs ...InboundMessage) *mockAPI {
	m := &mockAPI{
		updates:   make(chan InboundMessage, len(msgs)+10),
		callbacks: make(chan InboundCallback, 10),
	}
	for _, msg := range msgs {
		m.updates <- msg
	}
	return m
}

func (m *mockAPI) Updates(_ context.Context, _ int) (<-chan InboundMessage, error) {
	return m.updates, nil
}

func (m *mockAPI) Callbacks(_ context.Context) (<-chan InboundCallback, error) {
	return m.callbacks, nil
}

func (m *mockAPI) Send(_ context.Context, msg OutboundMessage) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sendErr != nil {
		return m.sendErr
	}
	m.sent = append(m.sent, msg)
	return nil
}

func (m *mockAPI) SendWithButtons(_ context.Context, msg OutboundMessage, _ [][]Button) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sendErr != nil {
		return m.sendErr
	}
	m.sent = append(m.sent, msg)
	return nil
}

func (m *mockAPI) Typing(_ context.Context, _, _ int64) func() {
	return func() {}
}

func (m *mockAPI) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopped = true
}

func (m *mockAPI) getSent() []OutboundMessage {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]OutboundMessage, len(m.sent))
	copy(out, m.sent)
	return out
}

// mockAPIWithError returns an error on the first Updates call, then succeeds.
type mockAPIWithError struct {
	attempt  int
	fallback *mockAPI
	mu       sync.Mutex
}

func (m *mockAPIWithError) Updates(ctx context.Context, timeout int) (<-chan InboundMessage, error) {
	m.mu.Lock()
	attempt := m.attempt
	m.attempt++
	m.mu.Unlock()
	if attempt == 0 {
		return nil, errors.New("ReadError: connection timeout")
	}
	return m.fallback.Updates(ctx, timeout)
}

func (m *mockAPIWithError) Callbacks(ctx context.Context) (<-chan InboundCallback, error) {
	return m.fallback.Callbacks(ctx)
}

func (m *mockAPIWithError) Send(ctx context.Context, msg OutboundMessage) error {
	return m.fallback.Send(ctx, msg)
}

func (m *mockAPIWithError) SendWithButtons(ctx context.Context, msg OutboundMessage, buttons [][]Button) error {
	return m.fallback.SendWithButtons(ctx, msg, buttons)
}

func (m *mockAPIWithError) Typing(ctx context.Context, chatID, threadID int64) func() {
	return m.fallback.Typing(ctx, chatID, threadID)
}
func (m *mockAPIWithError) Stop() { m.fallback.Stop() }

// mockAPIWithCircuit returns ErrCircuitOpen on Updates/Callbacks.
type mockAPIWithCircuit struct {
	updates   int
	callbacks int
	mu        sync.Mutex
}

func (m *mockAPIWithCircuit) Updates(_ context.Context, _ int) (<-chan InboundMessage, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.updates++
	return nil, errors.New("circuit breaker: open")
}

func (m *mockAPIWithCircuit) Callbacks(_ context.Context) (<-chan InboundCallback, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.callbacks++
	return nil, errors.New("circuit breaker: open")
}
func (m *mockAPIWithCircuit) Send(_ context.Context, _ OutboundMessage) error { return nil }
func (m *mockAPIWithCircuit) SendWithButtons(_ context.Context, _ OutboundMessage, _ [][]Button) error {
	return nil
}

func (m *mockAPIWithCircuit) Typing(_ context.Context, _, _ int64) func() {
	return func() {}
}
func (m *mockAPIWithCircuit) Stop() {}

// ── Mock Handler ──────────────────────────────────────────────────────────────

type mockHandler struct {
	response string
	err      error
	calls    []string
	mu       sync.Mutex
}

func (h *mockHandler) Handle(_ context.Context, sessionKey string, _ InboundMessage) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls = append(h.calls, sessionKey)
	return h.response, h.err
}

func (h *mockHandler) HandleCallback(_ context.Context, _ InboundCallback) error {
	return nil
}

func (h *mockHandler) getCalls() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, len(h.calls))
	copy(out, h.calls)
	return out
}

// ── Tests ─────────────────────────────────────────────────────────────────────

func TestSessionKey(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		chatID   int64
		threadID int64
		senderID int64
		want     string
	}{
		{"DM no thread", 12345, 0, 12345, "telegram:12345"},
		{"DM no thread no sender", 12345, 0, 0, "telegram:12345"},
		{"DM topic thread", 12345, 99, 12345, "telegram:12345:99"},
		{"group with sender", -100123, 0, 456, "telegram:-100123:456"},
		{"group no sender", -100123, 0, 0, "telegram:-100123"},
		{"group two users isolated", -100123, 0, 100, "telegram:-100123:100"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := SessionKey(tt.chatID, tt.threadID, tt.senderID)
			assert.Equal(t, tt.want, got, "SessionKey(%d, %d, %d)", tt.chatID, tt.threadID, tt.senderID)
		})
	}
}

func TestSessionKey_GroupIsolation(t *testing.T) {
	t.Parallel()
	// Two different senders in the same group must get different session keys.
	key1 := SessionKey(-1001234567890, 0, 100)
	key2 := SessionKey(-1001234567890, 0, 200)
	if key1 == key2 {
		t.Errorf("users 100 and 200 in same group got identical session keys: %q", key1)
	}
}

func TestSessionKey_DMNotDoubled(t *testing.T) {
	t.Parallel()
	// DM: chatID == senderID — must not produce "telegram:12345:12345".
	key := SessionKey(12345, 0, 12345)
	if key != "telegram:12345" {
		t.Errorf("DM session key = %q, want %q", key, "telegram:12345")
	}
}

func TestIsTransientError(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"ReadError", errors.New("ReadError: connection failed"), true},
		{"timed out", errors.New("timed out waiting for response"), true},
		{"connection reset by peer", errors.New("connection reset by peer"), true},
		{"connection reset", errors.New("connection reset"), true},
		{"network error", errors.New("network unreachable"), true},
		{"RemoteProtocolError", errors.New("RemoteProtocolError"), true},
		{"io.EOF", io.EOF, true},
		{"DeadlineExceeded", context.DeadlineExceeded, true},
		{"no choices returned", errors.New("openrouter: no choices returned"), true},
		{"invalid token", errors.New("invalid token"), false},
		{"unauthorized", errors.New("unauthorized"), false},
		{"bad request", errors.New("bad request"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := IsTransientError(tt.err)
			assert.Equal(t, tt.want, got, "IsTransientError(%v)", tt.err)
		})
	}
}

func TestInboundMessage_Validate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		msg     InboundMessage
		wantErr bool
		errText string
	}{
		{
			name:    "valid DM",
			msg:     InboundMessage{ChatID: 123, SenderID: 123, Text: "hi"},
			wantErr: false,
		},
		{
			name:    "valid group",
			msg:     InboundMessage{ChatID: -100123, SenderID: 456, Text: "hi"},
			wantErr: false,
		},
		{
			name:    "missing ChatID",
			msg:     InboundMessage{ChatID: 0, SenderID: 123, Text: "hi"},
			wantErr: true,
			errText: "missing ChatID",
		},
		{
			name:    "missing SenderID",
			msg:     InboundMessage{ChatID: 123, SenderID: 0, Text: "hi"},
			wantErr: true,
			errText: "missing SenderID",
		},
		{
			name:    "negative ThreadID",
			msg:     InboundMessage{ChatID: 123, SenderID: 123, ThreadID: -1, Text: "hi"},
			wantErr: true,
			errText: "negative ThreadID",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.msg.Validate()
			if tt.wantErr {
				assert.Error(t, err)
				if tt.errText != "" {
					assert.Contains(t, err.Error(), tt.errText)
				}
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestBot_Run_DispatchesMessages(t *testing.T) {
	t.Parallel()
	api := newMockAPI(
		InboundMessage{ChatID: 1, MessageID: 10, SenderID: 100, Text: "hello"},
		InboundMessage{ChatID: 2, MessageID: 20, SenderID: 200, Text: "world"},
	)
	handler := &mockHandler{response: "reply"}
	bot := New(api, handler)

	ctx, cancel := context.WithCancel(context.Background())

	// Close the updates channel so Run exits the drain loop, then cancel ctx.
	go func() {
		// Wait for messages to be processed.
		assert.Eventually(t, func() bool {
			return len(handler.getCalls()) >= 2
		}, 10*time.Second, 10*time.Millisecond)
		close(api.updates)
		cancel()
	}()

	_ = bot.Run(ctx)

	calls := handler.getCalls()
	assert.Len(t, calls, 2, "handler calls")
	assert.Contains(t, calls, "telegram:1")
	assert.Contains(t, calls, "telegram:2")

	sent := api.getSent()
	assert.Len(t, sent, 2, "sent messages")
	// Extract chat IDs for easier comparison.
	chatIDs := make([]int64, 0, len(sent))
	for _, s := range sent {
		chatIDs = append(chatIDs, s.ChatID)
	}
	assert.Contains(t, chatIDs, int64(1))
	assert.Contains(t, chatIDs, int64(2))
}

func TestBot_Run_NoReplyForEmptyResponse(t *testing.T) {
	t.Parallel()
	api := newMockAPI(InboundMessage{ChatID: 1, SenderID: 100, Text: "hi"})
	handler := &mockHandler{response: ""} // empty = no reply
	bot := New(api, handler)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		assert.Eventually(t, func() bool {
			return len(handler.getCalls()) >= 1
		}, 10*time.Second, 10*time.Millisecond)
		close(api.updates)
		cancel()
	}()
	_ = bot.Run(ctx)

	if sent := api.getSent(); len(sent) != 0 {
		t.Errorf("expected no sends for empty response, got %d", len(sent))
	}
}

func TestBot_Run_HandlerErrorDoesNotStop(t *testing.T) {
	t.Parallel()
	api := newMockAPI(
		InboundMessage{ChatID: 1, SenderID: 100, Text: "first"},
		InboundMessage{ChatID: 2, SenderID: 200, Text: "second"},
	)
	// Override to return error on one, success on other.
	customHandler := &callCountHandler{
		responses: []string{"", "ok"},
		errs:      []error{errors.New("handler failed"), nil},
	}

	bot := New(api, customHandler)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		// Wait for goroutines to potentially complete.
		assert.Eventually(t, func() bool {
			return len(api.getSent()) >= 2
		}, 10*time.Second, 10*time.Millisecond)
		close(api.updates)
		cancel()
	}()
	_ = bot.Run(ctx)

	if customHandler.callCount() != 2 {
		t.Errorf("expected 2 handler calls, got %d", customHandler.callCount())
	}
	// The failed handler receives a notice and the successful handler a reply.
	sent := api.getSent()
	if len(sent) != 2 {
		t.Errorf("expected a failure notice and a successful reply, got %v", sent)
	}
}

func TestBot_Run_RetriesOnTransientError(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		fallback := newMockAPI(InboundMessage{ChatID: 99, SenderID: 999, Text: "retry-msg"})
		api := &mockAPIWithError{fallback: fallback}
		handler := &mockHandler{response: "ok"}
		bot := New(api, handler)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		done := make(chan error, 1)
		delays := make(chan time.Duration, 1)
		tick := make(chan time.Time)
		bot.retryTimer = func(d time.Duration) (<-chan time.Time, func()) {
			delays <- d
			return tick, func() {}
		}
		go func() { done <- bot.Run(ctx) }()
		if d := <-delays; d != 5*time.Second {
			t.Fatalf("initial backoff = %v", d)
		}
		tick <- time.Time{}
		synctest.Wait()
		assert.Equal(t, []string{"telegram:99"}, handler.getCalls())
		assert.Len(t, fallback.getSent(), 1)
		cancel()
		assert.ErrorIs(t, <-done, context.Canceled)
	})
}

func TestBot_Run_ContextCancellation(t *testing.T) {
	t.Parallel()
	api := newMockAPI() // no messages
	handler := &mockHandler{}
	bot := New(api, handler)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately

	err := bot.Run(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Run() = %v, want context.Canceled", err)
	}
}

func TestBot_Send(t *testing.T) {
	t.Parallel()
	api := newMockAPI()
	bot := New(api, &mockHandler{})

	msg := OutboundMessage{ChatID: 42, ThreadID: 7, Text: "hello"}
	if err := bot.Send(context.Background(), msg); err != nil {
		t.Fatalf("Send failed: %v", err)
	}
	sent := api.getSent()
	assert.Len(t, sent, 1, "sent messages")
	if diff := cmp.Diff(msg, sent[0]); diff != "" {
		t.Errorf("sent message mismatch (-want +got):\n%s", diff)
	}
}

func TestBot_Run_ThreadAwareSessionKey(t *testing.T) {
	t.Parallel()
	api := newMockAPI(InboundMessage{ChatID: 500, ThreadID: 12, SenderID: 100, Text: "topic msg"})
	handler := &mockHandler{response: ""}
	bot := New(api, handler)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		assert.Eventually(t, func() bool {
			return len(handler.getCalls()) >= 1
		}, 10*time.Second, 10*time.Millisecond)
		close(api.updates)
		cancel()
	}()
	_ = bot.Run(ctx)

	calls := handler.getCalls()
	if len(calls) != 1 || calls[0] != "telegram:500:12" {
		t.Errorf("session key = %v, want [telegram:500:12]", calls)
	}
}

// ── Helper types ──────────────────────────────────────────────────────────────

type callCountHandler struct {
	responses []string
	errs      []error
	n         int
	mu        sync.Mutex
}

func (h *callCountHandler) Handle(_ context.Context, _ string, _ InboundMessage) (string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	i := h.n
	h.n++
	if i < len(h.responses) {
		return h.responses[i], h.errs[i]
	}
	return "", nil
}

func (h *callCountHandler) HandleCallback(_ context.Context, _ InboundCallback) error {
	return nil
}

func (h *callCountHandler) callCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.n
}

func TestBot_Run_BackoffOnCircuitOpen(t *testing.T) {
	t.Parallel()
	for _, loop := range []string{"updates", "callbacks"} {
		t.Run(loop, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { checkBotBackoff(t, loop) })
		})
	}
}

type blockingHandler struct {
	started chan struct{}
	block   chan struct{}
}

func (h *blockingHandler) HandleCallback(ctx context.Context, cb InboundCallback) error {
	close(h.started)
	<-h.block // Block indefinitely until test allows
	return nil
}

func (h *blockingHandler) Handle(ctx context.Context, sessionKey string, msg InboundMessage) (string, error) {
	return "", nil
}

// long-lived parallel bot tests causes spurious goroutine count increases.
//
//nolint:paralleltest // relies on runtime.NumGoroutine() (process-wide); running alongside
func TestBot_CallbackLeakPrevention(t *testing.T) {
	// Custom API to feed exactly one callback and then block indefinitely
	api := &mockAPI{
		updates:   make(chan InboundMessage),
		callbacks: make(chan InboundCallback, 1),
	}

	api.callbacks <- InboundCallback{ChatID: 100, SessionKey: "sess_1", Data: "data"}

	handler := &blockingHandler{
		started: make(chan struct{}),
		block:   make(chan struct{}),
	}
	bot := New(api, handler)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Capture initial goroutines
	initialGoroutines := runtime.NumGoroutine()

	done := make(chan struct{})
	go func() {
		_ = bot.Run(ctx)
		close(done)
	}()

	// Wait for handler to actually start processing the callback
	select {
	case <-handler.started:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not start")
	}

	// At this point, the callback is blocking. Cancel the bot context.
	cancel()

	// Wait for Run to return
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("bot did not shut down after context cancellation")
	}

	// Wait a brief moment for goroutines to drain and verify no leaks
	assert.Eventually(t, func() bool {
		return runtime.NumGoroutine() <= initialGoroutines+2
	}, 10*time.Second, 10*time.Millisecond)

	// Unblock to avoid polluting other tests
	close(handler.block)
}

func TestBot_Run_DropsInvalidMessages(t *testing.T) {
	t.Parallel()
	api := newMockAPI(
		InboundMessage{ChatID: 0, SenderID: 123, Text: "missing chat"},
		InboundMessage{ChatID: 123, SenderID: 0, Text: "missing sender"},
		InboundMessage{ChatID: 123, SenderID: 123, ThreadID: -1, Text: "bad thread"},
		InboundMessage{ChatID: 123, SenderID: 123, Text: "valid"},
	)
	handler := &mockHandler{response: "ok"}
	bot := New(api, handler)

	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		assert.Eventually(t, func() bool {
			return len(handler.getCalls()) >= 1
		}, 10*time.Second, 10*time.Millisecond)
		close(api.updates)
		cancel()
	}()
	_ = bot.Run(ctx)

	calls := handler.getCalls()
	assert.Len(t, calls, 1, "only valid message should reach handler")
	if len(calls) > 0 {
		assert.Equal(t, "telegram:123", calls[0])
	}
}

// recoveryAPI records attempts, including failed sends, and typing lifecycle.
type recoveryAPI struct {
	*mockAPI
	attempts     []OutboundMessage
	typingStarts int
	typingStops  int
}

func (a *recoveryAPI) Send(_ context.Context, msg OutboundMessage) error {
	a.attempts = append(a.attempts, msg)
	return a.sendErr
}

func (a *recoveryAPI) Typing(_ context.Context, _, _ int64) func() {
	a.typingStarts++
	return func() { a.typingStops++ }
}

type recoveryHandler struct {
	*mockHandler
	beforeReturn func()
}

func (h *recoveryHandler) Handle(ctx context.Context, key string, msg InboundMessage) (string, error) {
	if h.beforeReturn != nil {
		h.beforeReturn()
	}
	return h.mockHandler.Handle(ctx, key, msg)
}

type recoveryCase struct {
	name     string
	reply    string
	err      error
	sendErr  error
	cancel   bool
	expired  bool
	invalid  bool
	noTarget bool
	wantText string
}

//nolint:paralleltest // captures the process-wide logger and restores it
func TestBot_HandlerFailureRecovery(t *testing.T) {
	const notice = "I couldn't finish processing your message. Some actions may already have completed. Please check before trying again."
	handlerErr := errors.New("secret-token C:/private/credentials session-internal-42")
	deliveryErr := errors.New("delivery unavailable")
	cases := []recoveryCase{{name: "generic failure", err: handlerErr, wantText: notice},
		{name: "reply plus error", reply: "secret response", err: handlerErr, wantText: notice},
		{name: "inner lock timeout", err: fmt.Errorf("session lock: %w", context.DeadlineExceeded), wantText: notice},
		{name: "inner cancellation", err: fmt.Errorf("inner operation: %w", context.Canceled), wantText: notice},
		{name: "notice delivery failure", err: handlerErr, sendErr: deliveryErr, wantText: notice},
		{name: "shutdown during handler", err: handlerErr, cancel: true},
		{name: "delivery deadline expired", err: handlerErr, expired: true},
		{name: "generated reply delivery failure", reply: "normal reply", sendErr: deliveryErr, wantText: "normal reply"},
		{name: "successful reply", reply: "normal reply", wantText: "normal reply"},
		{name: "empty success"},
		{name: "invalid ingress", err: handlerErr, invalid: true},
		{name: "zero topic and message", err: handlerErr, noTarget: true, wantText: notice}}
	for _, traced := range []bool{false, true} {
		t.Run(fmt.Sprintf("traced=%t", traced), func(t *testing.T) {
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					testRecoveryModes(t, tc, traced)
				})
			}
		})
	}
}

func testRecoveryModes(t *testing.T, tc recoveryCase, traced bool) {
	t.Helper()
	for _, direct := range []bool{false, true} {
		t.Run(fmt.Sprintf("direct=%t", direct), func(t *testing.T) {
			if direct && tc.invalid {
				return
			}
			testRecoveryCase(t, tc, traced, direct)
		})
	}
}

func testRecoveryCase(t *testing.T, tc recoveryCase, traced, direct bool) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if tc.expired {
		var deadlineCancel context.CancelFunc
		ctx, deadlineCancel = context.WithDeadline(ctx, time.Time{})
		defer deadlineCancel()
	}
	api := &recoveryAPI{mockAPI: newMockAPI()}
	api.sendErr = tc.sendErr
	handler := &recoveryHandler{mockHandler: &mockHandler{response: tc.reply, err: tc.err}}
	if tc.cancel {
		handler.beforeReturn = cancel
	}
	b := New(api, handler)
	if traced {
		b.SetTracer(observability.NewDispatchTracer(nil))
	}
	msg := InboundMessage{ChatID: 123, SenderID: 456, ThreadID: 7, MessageID: 89, Text: "secret-token C:/private/credentials session-internal-42"}
	if tc.invalid {
		msg.ChatID = 0
	}
	if tc.noTarget {
		msg.ThreadID, msg.MessageID = 0, 0
	}
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	func() {
		defer slog.SetDefault(previous)
		if direct {
			err := b.handleAndSend(ctx, SessionKey(msg.ChatID, msg.ThreadID, msg.SenderID), msg)
			assertRecoveryError(t, tc, err)
		} else {
			b.dispatch(ctx, msg)
		}
	}()
	assertRecoveryLifecycle(t, tc, direct, api, handler, logs.String())
	assertRecoverySend(t, tc, api, msg)
}

func assertRecoveryError(t *testing.T, tc recoveryCase, err error) {
	t.Helper()
	if tc.err != nil {
		assert.ErrorIs(t, err, tc.err)
	}
	if tc.sendErr != nil {
		assert.ErrorIs(t, err, tc.sendErr)
	}
	if tc.err == nil && tc.sendErr == nil {
		assert.NoError(t, err)
	}
}

func assertRecoveryLifecycle(t *testing.T, tc recoveryCase, direct bool, api *recoveryAPI, handler *recoveryHandler, logs string) {
	t.Helper()
	wantCalls := 1
	if tc.invalid {
		wantCalls = 0
	}
	assert.Len(t, handler.getCalls(), wantCalls)
	if direct {
		assert.Zero(t, api.typingStarts)
		assert.Zero(t, api.typingStops)
	} else {
		assert.Equal(t, wantCalls, api.typingStarts)
		assert.Equal(t, wantCalls, api.typingStops)
		if (tc.err != nil || tc.sendErr != nil) && !tc.invalid {
			assert.Contains(t, logs, `"level":"ERROR"`)
			assert.Contains(t, logs, `"msg":"bot: handleAndSend failed"`)
			assert.Contains(t, logs, `"err":`)
			if tc.err != nil && tc.sendErr != nil {
				assert.Contains(t, logs, "send failure notice")
			}
		}
	}
}

func assertRecoverySend(t *testing.T, tc recoveryCase, api *recoveryAPI, msg InboundMessage) {
	t.Helper()
	if tc.wantText == "" {
		assert.Empty(t, api.attempts)
		return
	}
	if !assert.Len(t, api.attempts, 1) {
		return
	}
	want := OutboundMessage{ChatID: msg.ChatID, ThreadID: msg.ThreadID, Text: tc.wantText}
	if tc.err != nil {
		want.ReplyToID = msg.MessageID
		for _, sentinel := range strings.Fields(msg.Text) {
			assert.NotContains(t, api.attempts[0].Text, sentinel)
		}
	}
	assert.Equal(t, want, api.attempts[0])
}

type reconnectAPI struct {
	*mockAPI
	muReconnect   sync.Mutex
	messageCalls  int
	callbackCalls int
	joined        chan string
}

func (a *reconnectAPI) Updates(ctx context.Context, timeout int) (<-chan InboundMessage, error) {
	a.muReconnect.Lock()
	a.messageCalls++
	first := a.messageCalls == 1
	a.muReconnect.Unlock()
	if first {
		c := make(chan InboundMessage)
		close(c)
		return c, nil
	}
	select {
	case a.joined <- "messages":
	case <-ctx.Done():
		return nil, fmt.Errorf("reconnect: %w", ctx.Err())
	}
	return a.mockAPI.Updates(ctx, timeout)
}
func (a *reconnectAPI) Callbacks(ctx context.Context) (<-chan InboundCallback, error) {
	a.muReconnect.Lock()
	a.callbackCalls++
	first := a.callbackCalls == 1
	a.muReconnect.Unlock()
	if first {
		c := make(chan InboundCallback)
		close(c)
		return c, nil
	}
	select {
	case a.joined <- "callbacks":
	case <-ctx.Done():
		return nil, fmt.Errorf("reconnect: %w", ctx.Err())
	}
	return a.mockAPI.Callbacks(ctx)
}

type reconnectHandler struct{ handled chan string }

func (h *reconnectHandler) Handle(_ context.Context, _ string, _ InboundMessage) (string, error) {
	h.handled <- "message"
	return "", nil
}
func (h *reconnectHandler) HandleCallback(_ context.Context, _ InboundCallback) error {
	h.handled <- "callback"
	return nil
}
func TestBot_BothStreamsReconnect(t *testing.T) {
	t.Parallel()
	api := &reconnectAPI{mockAPI: newMockAPI(), joined: make(chan string, 2)}
	handler := &reconnectHandler{handled: make(chan string, 2)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	joined := make(chan struct{})
	go func() { defer close(joined); done <- New(api, handler).Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-joined:
		case <-time.After(time.Second):
			t.Error("Run cleanup timed out")
		}
	})
	for range 2 {
		awaitReconnectSignal(t, api.joined)
	}
	api.updates <- InboundMessage{ChatID: 123, MessageID: 42, SenderID: 789, Text: "after reconnect"}
	api.callbacks <- InboundCallback{ChatID: 123, Data: "after reconnect"}
	seen := map[string]bool{}
	for range 2 {
		seen[awaitReconnectSignal(t, handler.handled)] = true
	}
	if !seen["message"] || !seen["callback"] {
		t.Fatalf("deliveries=%v", seen)
	}
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("Run did not terminate")
	}
}

func awaitReconnectSignal(t *testing.T, signals <-chan string) string {
	t.Helper()
	select {
	case signal := <-signals:
		return signal
	case <-time.After(time.Second):
		t.Fatal("reconnect signal timed out")
		return ""
	}
}

func checkBotBackoff(t *testing.T, loop string) {
	t.Helper()
	api := &mockAPIWithCircuit{}
	bot := New(api, &mockHandler{})
	delays := make(chan time.Duration, 1)
	tick := make(chan time.Time)
	stopped := 0
	bot.retryTimer = func(d time.Duration) (<-chan time.Time, func()) {
		delays <- d
		return tick, func() { stopped++ }
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		if loop == "updates" {
			done <- bot.runUpdateLoop(ctx)
		} else {
			done <- bot.runCallbackLoop(ctx)
		}
	}()
	for _, want := range []time.Duration{5 * time.Second, 10 * time.Second} {
		assert.Equal(t, want, <-delays)
		synctest.Wait()
		api.mu.Lock()
		calls := api.updates + api.callbacks
		api.mu.Unlock()
		if want == 5*time.Second {
			assert.Equal(t, 1, calls)
			tick <- time.Time{}
		} else {
			assert.Equal(t, 2, calls)
		}
	}
	cancel()
	assert.ErrorIs(t, <-done, context.Canceled)
	assert.Equal(t, 2, stopped)
	api.mu.Lock()
	assert.Equal(t, 2, api.updates+api.callbacks)
	api.mu.Unlock()
}
