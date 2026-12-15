package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"runtime/debug"
	"sync"
)

type criticalWorkerKey struct{}

type criticalWorkers struct {
	once            sync.Once
	errors          chan<- error
	run             func(context.Context, string, func() error) error
	listenDashboard func(context.Context) (net.Listener, error)
	listenGateway   func() net.Listener
}

func withCriticalWorkers(ctx context.Context, failures chan<- error) context.Context {
	return context.WithValue(ctx, criticalWorkerKey{}, &criticalWorkers{errors: failures})
}

func ensureCriticalWorkers(ctx context.Context, failures chan<- error) context.Context {
	if _, ok := ctx.Value(criticalWorkerKey{}).(*criticalWorkers); ok {
		return ctx
	}
	return withCriticalWorkers(ctx, failures)
}

func runCriticalWorker(ctx context.Context, name string, run func() error) {
	var err error
	defer func() {
		if value := recover(); value != nil {
			err = fmt.Errorf("panic: %v\n%s", value, debug.Stack())
		}
		reportCriticalWorker(ctx, name, err)
	}()
	workers, ok := ctx.Value(criticalWorkerKey{}).(*criticalWorkers)
	if ok && workers.run != nil {
		err = workers.run(ctx, name, run)
		return
	}
	err = run()
}

func reportCriticalWorker(ctx context.Context, name string, err error) {
	if ctx.Err() != nil && (err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return
	}
	if err == nil {
		err = errors.New("returned unexpectedly")
	}
	workers, ok := ctx.Value(criticalWorkerKey{}).(*criticalWorkers)
	if !ok {
		return
	}
	workers.once.Do(func() {
		slog.Error("critical worker stopped: "+name, "err", err)
		select {
		case workers.errors <- fmt.Errorf("critical worker stopped: %s: %w", name, err):
		default:
		}
	})
}
