//nolint:testpackage // tests listener lifecycle
package dashboard

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestServerListenerLifecycle(t *testing.T) {
	t.Parallel()
	hub := NewHub(10)
	defer hub.Close()
	server := NewServer(hub, "127.0.0.1:0", "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	listener, err := server.Listen(ctx)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(ctx, listener) }()
	client := &http.Client{Timeout: time.Second}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+listener.Addr().String()+"/", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status: %s", response.Status)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server did not stop")
	}
}

func TestListenAndServeBindFailure(t *testing.T) {
	t.Parallel()
	var config net.ListenConfig
	listener, err := config.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	server := NewServer(nil, listener.Addr().String(), "")
	if err := server.ListenAndServe(context.Background()); err == nil {
		t.Fatal("expected bind failure")
	}
}
