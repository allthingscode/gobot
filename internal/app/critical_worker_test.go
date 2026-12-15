//nolint:testpackage // Exercise the shutdown owner and its worker boundary.
package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/allthingscode/gobot/internal/config"
	"github.com/allthingscode/gobot/internal/gateway"
	"github.com/allthingscode/gobot/internal/gateway/dash"
)

func TestCriticalWorkerStopsShutdown(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"telegram-bot", "cron-dispatcher", "reminders", "gateway", "dashboard", "heartbeat-runner"} {
		for _, outcome := range []string{"return", "error", "panic"} {
			t.Run(name+"/"+outcome, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) { checkCriticalWorkerStop(t, name, outcome) })
			})
		}
	}
}

func TestCriticalFailureMakesGatewayUnreadyDuringDrain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		failures := make(chan error, 1)
		ctx = withCriticalWorkers(ctx, failures)
		readiness := NewReadiness()
		readiness.SetReady()
		server := gateway.NewServer(config.GatewayConfig{}, nil, dash.Resources{})
		server.SetReadiness(readiness.IsReady, readiness.SetReady)
		release := make(chan struct{})
		var once sync.Once
		unblock := func() { once.Do(func() { close(release) }) }
		defer unblock()
		var wg sync.WaitGroup
		wg.Add(1)
		go func() { defer wg.Done(); <-release }()
		runCriticalWorker(ctx, "gateway", func() error { return errors.New("failure") })
		result := make(chan error, 1)
		go func() {
			result <- waitForShutdownTrigger(ctx, cancel, &wg, failures, readiness, make(chan os.Signal), time.Hour)
		}()
		synctest.Wait()
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, httptest.NewRequestWithContext(ctx, http.MethodGet, "/ready", http.NoBody))
		if recorder.Code != http.StatusServiceUnavailable {
			t.Errorf("/ready during drain: got %d, want 503", recorder.Code)
		}
		unblock()
		if err := <-result; err == nil || !strings.Contains(err.Error(), "gateway") {
			t.Errorf("shutdown result: %v", err)
		}
	})
}

func checkCriticalWorkerStop(t *testing.T, name, outcome string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	failures := make(chan error, 1)
	ctx = withCriticalWorkers(ctx, failures)
	readiness := NewReadiness()
	readiness.SetReady()
	var wg sync.WaitGroup
	wg.Add(1)
	release := make(chan struct{})
	go func() {
		defer wg.Done()
		runCriticalWorker(ctx, name, func() error {
			<-release
			return criticalWorkerOutcome(outcome)
		})
	}()
	close(release)
	result := waitForShutdownTrigger(ctx, cancel, &wg, failures, readiness, make(chan os.Signal), time.Second)
	if result == nil || !strings.Contains(result.Error(), name) || readiness.IsReady() {
		t.Errorf("result=%v ready=%v", result, readiness.IsReady())
	}
}

func criticalWorkerOutcome(outcome string) error {
	switch outcome {
	case "error":
		return errors.New("injected failure")
	case "panic":
		panic("injected panic")
	default:
		return nil
	}
}

func TestCriticalWorkerCancellationIsGraceful(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	failures := make(chan error, 1)
	ctx = withCriticalWorkers(ctx, failures)
	cancel()
	runCriticalWorker(ctx, "heartbeat-runner", func() error { return context.Canceled })
	select {
	case err := <-failures:
		t.Fatalf("canceled worker reported failure: %v", err)
	default:
	}
}

func TestCriticalFailureSurvivesConcurrentCancellation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		failures := make(chan error, 1)
		ctx = withCriticalWorkers(ctx, failures)
		readiness := NewReadiness()
		readiness.SetReady()
		var wg sync.WaitGroup
		wg.Add(1)
		release := make(chan struct{})
		defer func() {
			if release != nil {
				close(release)
			}
		}()
		go func() { defer wg.Done(); <-release }()
		runCriticalWorker(ctx, "gateway", func() error { return errors.New("injected") })
		cancel()
		result := make(chan error, 1)
		go func() {
			result <- waitForShutdownTrigger(ctx, cancel, &wg, failures, readiness, make(chan os.Signal), time.Hour)
		}()
		synctest.Wait()
		if readiness.IsReady() {
			t.Error("readiness remained set while draining")
		}
		close(release)
		release = nil
		if err := <-result; err == nil || !strings.Contains(err.Error(), "gateway") {
			t.Fatalf("failure lost during cancellation: %v", err)
		}
	})
}
