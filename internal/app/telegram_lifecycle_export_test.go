package app

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/allthingscode/gobot/internal/bot"
)

type lifecycleAPI struct {
	messages  chan bot.InboundMessage
	callbacks chan bot.InboundCallback
}

func (a *lifecycleAPI) Updates(context.Context, int) (<-chan bot.InboundMessage, error) {
	return a.messages, nil
}
func (a *lifecycleAPI) Callbacks(context.Context) (<-chan bot.InboundCallback, error) {
	return a.callbacks, nil
}
func (*lifecycleAPI) Send(context.Context, bot.OutboundMessage) error { return nil }
func (*lifecycleAPI) SendWithButtons(context.Context, bot.OutboundMessage, [][]bot.Button) error {
	return nil
}
func (*lifecycleAPI) Typing(context.Context, int64, int64) func() { return func() {} }
func (*lifecycleAPI) Stop()                                       {}

type lifecycleHandler struct{ entered, cancelled, release chan struct{} }

func (h *lifecycleHandler) wait(ctx context.Context) {
	close(h.entered)
	<-ctx.Done()
	close(h.cancelled)
	<-h.release
}
func (h *lifecycleHandler) Handle(ctx context.Context, _ string, _ bot.InboundMessage) (string, error) {
	h.wait(ctx)
	return "", nil
}
func (h *lifecycleHandler) HandleCallback(ctx context.Context, _ bot.InboundCallback) error {
	h.wait(ctx)
	return nil
}

//nolint:paralleltest // Captures the process-wide logger.
func TestTelegramDrainControlsStackCleanup(t *testing.T) {
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	for _, scenario := range []struct {
		name              string
		callback, timeout bool
	}{
		{"message_complete", false, false},
		{"message_timeout", false, true},
		{"callback_complete", true, false},
		{"callback_timeout", true, true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			logs.Reset()
			synctest.Test(t, func(t *testing.T) {
				checkTelegramDrainControlsStackCleanup(t, &logs, scenario.callback, scenario.timeout)
			})
		})
	}
}

func checkTelegramDrainControlsStackCleanup(t *testing.T, logs *bytes.Buffer, callback, timeout bool) {
	t.Helper()
	h := &lifecycleHandler{make(chan struct{}), make(chan struct{}), make(chan struct{})}
	var once sync.Once
	release := func() { once.Do(func() { close(h.release) }) }
	t.Cleanup(release)
	api := &lifecycleAPI{make(chan bot.InboundMessage, 1), make(chan bot.InboundCallback, 1)}
	if callback {
		api.callbacks <- bot.InboundCallback{ChatID: 1}
	} else {
		api.messages <- bot.InboundMessage{ChatID: 1, SenderID: 1}
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	var wg sync.WaitGroup
	StartTelegramBot(ctx, api, h, nil, &wg)
	<-h.entered
	result := make(chan error, 1)
	cleaned := false
	go func() {
		result <- runWithStackCleanup(func() { cleaned = true }, func() error {
			cancel()
			return waitForShutdownTrigger(ctx, cancel, &wg, nil, nil, nil, time.Second)
		})
	}()
	<-h.cancelled
	if !timeout {
		release()
	}
	err := <-result
	if timeout {
		if !errors.Is(err, ErrDrainTimeout) || cleaned {
			t.Fatalf("timeout: err=%v cleaned=%v", err, cleaned)
		}
		if !strings.Contains(logs.String(), "retaining shared resources") {
			t.Fatal("missing retention log")
		}
	} else if err != nil || !cleaned {
		t.Fatalf("complete: err=%v cleaned=%v", err, cleaned)
	}
	release()
	wg.Wait()
	synctest.Wait()
}
