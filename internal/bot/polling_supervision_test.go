//nolint:testpackage // Exercise the polling goroutine and admitted-work drain.
package bot

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
)

type panicCallbackAPI struct {
	*mockAPI
	entered <-chan struct{}
}

func (a *panicCallbackAPI) Callbacks(context.Context) (<-chan InboundCallback, error) {
	<-a.entered
	panic("callback polling failure")
}

type blockedPollingHandler struct {
	entered chan struct{}
	release chan struct{}
}

func (h *blockedPollingHandler) Handle(context.Context, string, InboundMessage) (string, error) {
	close(h.entered)
	<-h.release
	return "", nil
}

func (h *blockedPollingHandler) HandleCallback(context.Context, InboundCallback) error { return nil }

func TestPollingPanicReportedBeforeHandlerDrain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := &blockedPollingHandler{entered: make(chan struct{}), release: make(chan struct{})}
		defer func() {
			if h.release != nil {
				close(h.release)
			}
		}()
		api := &panicCallbackAPI{mockAPI: newMockAPI(InboundMessage{ChatID: 1, SenderID: 1}), entered: h.entered}
		b := New(api, h)
		failures := make(chan error, 1)
		b.SetPollingFailureHandler(func(err error) { failures <- err })
		done := make(chan error, 1)
		go func() { done <- b.Run(context.Background()) }()
		synctest.Wait()
		select {
		case err := <-failures:
			if !strings.Contains(err.Error(), "callback polling failure") {
				t.Errorf("unexpected failure: %v", err)
			}
		default:
			t.Error("polling failure was not reported before drain")
		}
		close(h.release)
		h.release = nil
		if err := <-done; err == nil {
			t.Error("polling panic returned no error")
		}
	})
}
