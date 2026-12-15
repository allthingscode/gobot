// Package httpserve owns the shutdown lifecycle of HTTP services.
package httpserve

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"
)

// Serve joins graceful shutdown before returning after cancellation.
func Serve(ctx context.Context, srv *http.Server, listener net.Listener) error {
	done := make(chan struct{})
	defer close(done)
	shutdown := make(chan error, 1)
	go func() {
		select {
		case <-ctx.Done():
			shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			shutdown <- srv.Shutdown(shutdownCtx)
		case <-done:
		}
	}()
	if err := srv.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("serve: %w", err)
	}
	if ctx.Err() == nil {
		return nil
	}
	if err := <-shutdown; err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	return nil
}
