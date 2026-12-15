//nolint:testpackage // Exercise the actual starters and shutdown owner.
package app

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/allthingscode/gobot/internal/bot"
	"github.com/allthingscode/gobot/internal/config"
)

const (
	gracefulOutcome       = "graceful"
	gatewayShutdownBudget = 6 * time.Second
)

type boundaryListener struct{}

func (boundaryListener) Accept() (net.Conn, error) { return nil, errors.New("unused listener") }
func (boundaryListener) Close() error              { return nil }
func (boundaryListener) Addr() net.Addr            { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

func startBoundaryOwner(t *testing.T, ctx context.Context, name string, wg *sync.WaitGroup, failures chan error) {
	t.Helper()
	cfg := &config.Config{}
	cfg.Cron.Enabled = true
	cfg.Heartbeat.Enabled = true
	switch name {
	case "cron-dispatcher":
		StartCron(ctx, cfg, &AgentStack{Runner: &AgentRunner{}}, nil, nil, nil, wg)
	case "heartbeat-runner":
		startHeartbeat(ctx, cfg, "", nil, wg, nil)
	case "gateway":
		StartGateway(ctx, cfg, nil, nil, nil, nil, wg, failures, nil)
	case "dashboard":
		if _, err := StartDashboard(ctx, "127.0.0.1:0", "", nil, wg, failures); err != nil {
			t.Fatalf("start dashboard: %v", err)
		}
	case "reminders":
		(&reminderRuntime{}).start(ctx, failures, wg)
	case "telegram-bot":
		StartTelegramBot(ctx, &lifecycleAPI{}, nil, nil, wg)
	}
}

func TestCriticalOwnerBoundaries(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"cron-dispatcher", "heartbeat-runner", "gateway", "dashboard", "reminders", "telegram-bot"} {
		for _, outcome := range []string{"return", "error", "panic", gracefulOutcome} {
			t.Run(name+"/"+outcome, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) { checkOwnerBoundary(t, name, outcome) })
			})
		}
	}
}

func checkOwnerBoundary(t *testing.T, name, outcome string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	failures := make(chan error, 1)
	ctx = withCriticalWorkers(ctx, failures)
	workers := ctx.Value(criticalWorkerKey{}).(*criticalWorkers)
	workers.listenDashboard = func(context.Context) (net.Listener, error) { return boundaryListener{}, nil }
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	var calls atomic.Int32
	workers.run = func(ctx context.Context, actual string, _ func() error) error {
		calls.Add(1)
		if actual != name {
			t.Errorf("owner = %q, want %q", actual, name)
		}
		close(entered)
		<-release
		if outcome == gracefulOutcome {
			return ctx.Err()
		}
		return criticalWorkerOutcome(outcome)
	}
	var wg sync.WaitGroup
	startBoundaryOwner(t, ctx, name, &wg, failures)
	<-entered
	readiness := NewReadiness()
	readiness.SetReady()
	if outcome == gracefulOutcome {
		cancel()
	}
	unblock()
	err := waitForShutdownTrigger(ctx, cancel, &wg, failures, readiness, make(chan os.Signal), time.Hour)
	if outcome == gracefulOutcome {
		if err != nil {
			t.Errorf("cancellation reported %v", err)
		}
	} else if err == nil || !strings.Contains(err.Error(), name) {
		t.Errorf("shutdown result = %v, want failure naming %s", err, name)
	}
	if readiness.IsReady() || calls.Load() != 1 {
		t.Errorf("ready=%v, starts=%d", readiness.IsReady(), calls.Load())
	}
	select {
	case err := <-failures:
		t.Errorf("unexpected additional report: %v", err)
	default:
	}
}

func TestFailureReportedAfterCancellation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		failures := make(chan error, 1)
		ctx = withCriticalWorkers(ctx, failures)
		ready := NewReadiness()
		ready.SetReady()
		failed, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		unblock := func() { once.Do(func() { close(release) }) }
		defer unblock()
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := errors.New("injected failure")
			close(failed)
			<-release
			reportCriticalWorker(ctx, "gateway", err)
		}()
		<-failed
		cancel()
		result := make(chan error, 1)
		go func() { result <- waitForShutdownTrigger(ctx, cancel, &wg, failures, ready, nil, time.Hour) }()
		synctest.Wait()
		unblock()
		if err := <-result; err == nil || !strings.Contains(err.Error(), "gateway") {
			t.Errorf("late failure lost: %v", err)
		}
	})
}

func TestCriticalReportAfterCancellation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		err     error
		failure bool
	}{
		{"nil", nil, false},
		{"canceled", context.Canceled, false},
		{"deadline", context.DeadlineExceeded, false},
		{"failure", errors.New("failure"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			failures := make(chan error, 1)
			ctx = withCriticalWorkers(ctx, failures)
			cancel()
			reportCriticalWorker(ctx, "gateway", tc.err)
			select {
			case err := <-failures:
				if !tc.failure {
					t.Errorf("unexpected report: %v", err)
				}
			default:
				if tc.failure {
					t.Error("failure was not reported")
				}
			}
		})
	}
}

func TestCriticalPanicAfterCancellationIsReported(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	failures := make(chan error, 1)
	ctx = withCriticalWorkers(ctx, failures)
	cancel()
	runCriticalWorker(ctx, "gateway", func() error { panic("injected panic") })
	select {
	case err := <-failures:
		if !strings.Contains(err.Error(), "gateway") || !strings.Contains(err.Error(), "injected panic") {
			t.Errorf("unexpected panic report: %v", err)
		}
	default:
		t.Error("panic was not reported")
	}
}

type boundaryHandler struct{ calls int }

func (h *boundaryHandler) Handle(context.Context, string, bot.InboundMessage) (string, error) {
	h.calls++
	if h.calls == 1 {
		return "", errors.New("upstream failed")
	}
	return "recovered", nil
}

func (*boundaryHandler) HandleCallback(context.Context, bot.InboundCallback) error { return nil }

type pipeListener struct {
	connections chan net.Conn
	closed      chan struct{}
	once        sync.Once
}

func (l *pipeListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.connections:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *pipeListener) Close() error { l.once.Do(func() { close(l.closed) }); return nil }
func (*pipeListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }

func TestGatewayRequestFailureDoesNotStopOwner(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		failures := make(chan error, 1)
		ctx = withCriticalWorkers(ctx, failures)
		workers := ctx.Value(criticalWorkerKey{}).(*criticalWorkers)
		listener := &pipeListener{connections: make(chan net.Conn), closed: make(chan struct{})}
		entered := make(chan struct{})
		workers.listenGateway = func() net.Listener {
			close(entered)
			return listener
		}
		transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			client, server := net.Pipe()
			select {
			case listener.connections <- server:
				return client, nil
			case <-ctx.Done():
				_ = client.Close()
				_ = server.Close()
				return nil, ctx.Err()
			}
		}}
		client := &http.Client{Transport: transport}
		var wg sync.WaitGroup
		// Serve returns before its Shutdown goroutine; outlast that goroutine's bounded
		// budget in the bubble's fake clock so no goroutine remains blocked at exit.
		defer func() { cancel(); wg.Wait(); time.Sleep(gatewayShutdownBudget) }()
		StartGateway(ctx, &config.Config{}, nil, nil, &boundaryHandler{}, nil, &wg, failures, nil)
		<-entered
		for _, expected := range []string{"upstream failed", "recovered"} {
			checkGatewayRoundTrip(ctx, t, client, expected, failures)
		}
	})
}

func checkGatewayRoundTrip(ctx context.Context, t *testing.T, client *http.Client, expected string, failures chan error) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://gateway/chat", bytes.NewBufferString(`{"text":"hello"}`))
	if err != nil {
		t.Fatalf("request: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("gateway request: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || !strings.Contains(string(body), expected) {
		t.Errorf("response: %d %s, error=%v, want %s", resp.StatusCode, body, err, expected)
	}
	select {
	case err := <-failures:
		t.Fatalf("gateway owner stopped: %v", err)
	default:
	}
}
