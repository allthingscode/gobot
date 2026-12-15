package dashboard_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/allthingscode/gobot/internal/dashboard"
)

type streamListener struct {
	conn   chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *streamListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conn:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *streamListener) Close() error { l.once.Do(func() { close(l.closed) }); return nil }
func (*streamListener) Addr() net.Addr { return &net.TCPAddr{} }

func TestServeClosesEventStreamOnCancellation(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		hub := dashboard.NewHub(1)
		defer hub.Close()
		hub.Emit(&dashboard.LogEntry{Message: "ready"})
		listener := &streamListener{conn: make(chan net.Conn), closed: make(chan struct{})}
		result := make(chan error, 1)
		go func() { result <- dashboard.NewServer(hub, "", "").Serve(ctx, listener) }()
		client, server := net.Pipe()
		defer func() { _ = client.Close() }()
		listener.conn <- server
		go func() { _, _ = fmt.Fprint(client, "GET /events HTTP/1.1\r\nHost: dashboard\r\n\r\n") }()
		response, err := http.ReadResponse(bufio.NewReader(client), nil)
		if err != nil {
			t.Fatalf("read response: %v", err)
		}
		defer func() { _ = response.Body.Close() }()
		streamEnd := make(chan error, 1)
		go func() { _, err := io.Copy(io.Discard, response.Body); streamEnd <- err }()
		cancel()
		if err := <-streamEnd; err != nil {
			t.Errorf("read stream: %v", err)
		}
		if err := <-result; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
}
