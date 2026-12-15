//nolint:testpackage // Exercise the runtime's existing worker hook and shutdown owner.
package app

import (
	"context"
	"os"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/allthingscode/gobot/internal/config"
)

func TestHeartbeatPanicTriggersShutdown(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var wg sync.WaitGroup
		failures := make(chan error, 2)
		ctx = withCriticalWorkers(ctx, failures)
		signals := make(chan os.Signal)
		readiness := NewReadiness()
		entered := make(chan struct{})
		release := make(chan struct{})
		stopped := make(chan error, 1)
		cfg := &config.Config{}
		cfg.Heartbeat.Enabled = true
		startHeartbeat(ctx, cfg, "", nil, &wg, func() {
			close(entered)
			<-release
			panic("injected heartbeat worker failure")
		})
		<-entered
		readiness.SetReady() // equivalent to the gateway's bound callback
		go func() {
			stopped <- waitForShutdownTrigger(ctx, cancel, &wg, failures, readiness, signals, 5*time.Second)
		}()
		close(release)
		synctest.Wait()
		didStop := false
		select {
		case err := <-stopped:
			didStop = true
			if err == nil {
				t.Error("unexpected graceful result after critical worker panic")
			}
		default:
			t.Errorf("worker exited after panic, but shutdown remained blocked and readiness=%v", readiness.IsReady())
		}
		if readiness.IsReady() {
			t.Error("readiness remained true after critical worker panic")
		}
		cancel()
		if !didStop {
			<-stopped
		}
	})
}
