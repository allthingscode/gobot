package httpserve_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/allthingscode/gobot/internal/httpserve"
)

type listener struct {
	conn   chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *listener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conn:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *listener) Close() error { l.once.Do(func() { close(l.closed) }); return nil }
func (*listener) Addr() net.Addr { return &net.TCPAddr{} }

func TestServeReturnsShutdownError(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		entered, release, exited := make(chan struct{}), make(chan struct{}), make(chan struct{})
		var once sync.Once
		unblock := func() { once.Do(func() { close(release) }) }
		defer unblock()
		srv := &http.Server{Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			close(entered)
			<-release
			close(exited)
		}), ReadHeaderTimeout: 5 * time.Second}
		ln := &listener{conn: make(chan net.Conn), closed: make(chan struct{})}
		result := make(chan error, 1)
		go func() { result <- httpserve.Serve(ctx, srv, ln) }()
		client, server := net.Pipe()
		defer func() { _ = client.Close() }()
		ln.conn <- server
		go func() {
			_, _ = fmt.Fprint(client, "GET / HTTP/1.1\r\nHost: test\r\n\r\n")
			_, _ = io.Copy(io.Discard, client)
		}()
		<-entered
		cancel()
		if err := <-result; !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("shutdown error = %v, want deadline exceeded", err)
		}
		unblock()
		<-exited
	})
}
