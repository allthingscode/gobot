package gateway_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/allthingscode/gobot/internal/bot"
	"github.com/allthingscode/gobot/internal/config"
	"github.com/allthingscode/gobot/internal/gateway"
	"github.com/allthingscode/gobot/internal/gateway/dash"
)

type shutdownListener struct {
	conn   chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (l *shutdownListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conn:
		return c, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}
func (l *shutdownListener) Close() error { l.once.Do(func() { close(l.closed) }); return nil }
func (*shutdownListener) Addr() net.Addr { return &net.TCPAddr{} }

type shutdownHandler struct{ entered, canceled, release chan struct{} }

func (h *shutdownHandler) Handle(ctx context.Context, _ string, _ bot.InboundMessage) (string, error) {
	close(h.entered)
	select {
	case <-ctx.Done():
		close(h.canceled)
		<-h.release
	case <-h.release:
	}
	return "done", nil
}
func (*shutdownHandler) HandleCallback(context.Context, bot.InboundCallback) error { return nil }

func TestServeJoinsHandler(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		listener := &shutdownListener{conn: make(chan net.Conn), closed: make(chan struct{})}
		h := &shutdownHandler{entered: make(chan struct{}), canceled: make(chan struct{}), release: make(chan struct{})}
		var once sync.Once
		release := func() { once.Do(func() { close(h.release) }) }
		defer release()
		server := gateway.NewServer(config.GatewayConfig{}, h, dash.Resources{})
		result := make(chan error, 1)
		go func() { result <- server.Serve(ctx, listener) }()
		client, serverConn := net.Pipe()
		defer func() { _ = client.Close() }()
		listener.conn <- serverConn
		go func() {
			_, _ = fmt.Fprint(client, "POST /chat HTTP/1.1\r\nHost: gateway\r\nContent-Length: 2\r\n\r\n{}")
			_, _ = io.Copy(io.Discard, client)
		}()
		<-h.entered
		cancel()
		<-listener.closed
		synctest.Wait()
		returned := false
		select {
		case err := <-result:
			returned = true
			t.Errorf("Serve returned while handler was blocked: %v", err)
		default:
		}
		select {
		case <-h.canceled:
		default:
			t.Error("handler did not observe cancellation")
		}
		release()
		if !returned {
			if err := <-result; err != nil {
				t.Errorf("Serve after release: %v", err)
			}
		}
	})
}
