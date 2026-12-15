//nolint:testpackage // Exercise the real Telegram generation and owner together.
package app

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/allthingscode/gobot/internal/bot"
)

type panicPollingAPI struct {
	*lifecycleAPI
	loop    string
	release <-chan struct{}
	calls   atomic.Int32
}

func (a *panicPollingAPI) Updates(ctx context.Context, timeout int) (<-chan bot.InboundMessage, error) {
	if a.loop == "updates" {
		a.calls.Add(1)
		<-a.release
		panic("updates failed")
	}
	return a.lifecycleAPI.Updates(ctx, timeout)
}

func (a *panicPollingAPI) Callbacks(ctx context.Context) (<-chan bot.InboundCallback, error) {
	if a.loop == "callbacks" {
		a.calls.Add(1)
		<-a.release
		panic("callbacks failed")
	}
	return a.lifecycleAPI.Callbacks(ctx)
}

func TestTelegramPollingPanicsStopApplication(t *testing.T) {
	t.Parallel()
	for _, loop := range []string{"callbacks", "updates"} {
		t.Run(loop, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { checkTelegramPollingPanic(t, loop) })
		})
	}
}

func checkTelegramPollingPanic(t *testing.T, loop string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	failures := make(chan error, 1)
	ctx = withCriticalWorkers(ctx, failures)
	release := make(chan struct{})
	api := &panicPollingAPI{lifecycleAPI: &lifecycleAPI{messages: make(chan bot.InboundMessage), callbacks: make(chan bot.InboundCallback)}, loop: loop, release: release}
	var wg sync.WaitGroup
	StartTelegramBot(ctx, api, nil, nil, &wg)
	synctest.Wait()
	readiness := NewReadiness()
	readiness.SetReady()
	close(release)
	err := waitForShutdownTrigger(ctx, cancel, &wg, failures, readiness, make(chan os.Signal), time.Hour)
	if err == nil || !strings.Contains(err.Error(), "telegram-bot") || !strings.Contains(err.Error(), loop) || readiness.IsReady() {
		t.Errorf("result=%v ready=%v", err, readiness.IsReady())
	}
	if calls := api.calls.Load(); calls != 1 {
		t.Errorf("polling started %d times, want 1", calls)
	}
}

func TestTelegramOwnerCancellationReportsNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		failures := make(chan error, 1)
		ctx = withCriticalWorkers(ctx, failures)
		api := &lifecycleAPI{messages: make(chan bot.InboundMessage), callbacks: make(chan bot.InboundCallback)}
		var wg sync.WaitGroup
		StartTelegramBot(ctx, api, nil, nil, &wg)
		synctest.Wait()
		cancel()
		wg.Wait()
		select {
		case err := <-failures:
			t.Errorf("cancellation reported a failure: %v", err)
		default:
		}
	})
}

func TestTelegramFetchOutageKeepsOwnerRunning(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		api, caller := newPollingAPI(t)
		ctx, cancel := context.WithCancel(context.Background())
		failures := make(chan error, 1)
		ctx = withCriticalWorkers(ctx, failures)
		var wg sync.WaitGroup
		defer func() { cancel(); wg.Wait() }()
		StartTelegramBot(ctx, api, nil, nil, &wg)
		for range 5 {
			synctest.Wait()
			select {
			case request := <-caller.requests:
				request.reply <- pollReply{err: errors.New("network unavailable")}
			case err := <-failures:
				t.Fatalf("owner stopped during outage: %v", err)
			default:
				t.Fatal("polling did not resume after fetch failure")
			}
		}
		synctest.Wait()
		select {
		case err := <-failures:
			t.Fatalf("owner stopped during outage: %v", err)
		default:
		}
	})
}
