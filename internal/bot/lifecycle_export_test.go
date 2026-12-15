package bot

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
)

type lifecycleHandler struct{ entered, release, finished, cancelled chan struct{} }

func (h *lifecycleHandler) Handle(ctx context.Context, _ string, _ InboundMessage) (string, error) {
	h.wait(ctx)
	return "", nil
}
func (h *lifecycleHandler) wait(ctx context.Context) {
	close(h.entered)
	<-ctx.Done()
	close(h.cancelled)
	<-h.release
	close(h.finished)
}
func (h *lifecycleHandler) HandleCallback(ctx context.Context, _ InboundCallback) error {
	h.wait(ctx)
	return nil
}

func TestRunWaitsForAcceptedMessage(t *testing.T) {
	t.Parallel()
	checkRunWaitsForAcceptedWork(t, false)
}

func TestRunWaitsForAcceptedCallback(t *testing.T) {
	t.Parallel()
	checkRunWaitsForAcceptedWork(t, true)
}

func checkRunWaitsForAcceptedWork(t *testing.T, callback bool) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		h := &lifecycleHandler{make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})}
		var once sync.Once
		release := func() { once.Do(func() { close(h.release) }) }
		t.Cleanup(release)
		api := newMockAPI()
		if callback {
			api.callbacks <- InboundCallback{ChatID: 1}
		} else {
			api.updates <- InboundMessage{ChatID: 1, SenderID: 1, Text: "test"}
		}
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		returned := make(chan struct{})
		go func() { _ = New(api, h).Run(ctx); close(returned) }()
		<-h.entered
		cancel()
		<-h.cancelled
		// Both channels stay ready after cancellation; neither may admit new work.
		api.updates <- InboundMessage{ChatID: 2, SenderID: 2}
		api.callbacks <- InboundCallback{ChatID: 2}
		synctest.Wait()
		select {
		case <-returned:
			t.Error("Run returned while accepted handler still owned work")
		default:
		}
		release()
		<-h.finished
		<-returned
	})
}

func TestDrainsRejectWorkAfterCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	api := newMockAPI(InboundMessage{ChatID: 1, SenderID: 1})
	api.callbacks <- InboundCallback{ChatID: 1}
	b := New(api, nil)
	var work sync.WaitGroup
	if err := b.drainUpdates(ctx, api.updates, &work); !errors.Is(err, context.Canceled) {
		t.Fatalf("message drain: %v", err)
	}
	if err := b.drainCallbacks(ctx, api.callbacks, &work); !errors.Is(err, context.Canceled) {
		t.Fatalf("callback drain: %v", err)
	}
	work.Wait()
}
