//nolint:testpackage // inspects provider clients
package provider

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func assertTestTransport(t *testing.T, client *http.Client) {
	t.Helper()
	if client == nil || client.Transport == nil || client.Transport == http.DefaultTransport {
		t.Fatal("provider test client must use a test-owned transport")
	}
}

func testServerClient(t *testing.T, server *httptest.Server) *http.Client {
	t.Helper()
	client := server.Client()
	assertTestTransport(t, client)
	return client
}

func TestProviderTestTransports(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer server.Close()
	client := testServerClient(t, server)
	openai := NewOpenAIProvider("key", server.URL)
	openai.client = client
	openrouter := NewOpenRouterProvider("key", server.URL)
	openrouter.client = client
	anthropic := NewAnthropicProvider("key", server.URL)
	anthropic.client = client
	tests := []struct {
		name   string
		client *http.Client
	}{
		{"openai", openai.client},
		{"openrouter", openrouter.client},
		{"anthropic", anthropic.client},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assertTestTransport(t, tt.client)
		})
	}
}

// This regression also passed with the original shared client; it checks behavior
// when server shutdown overlaps an active request, not the intermittent failure.
func TestProviderRequestSurvivesOtherServerClose(t *testing.T) {
	t.Parallel()
	arrived, release := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(arrived)
		<-release
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	p := NewOpenAIProvider("key", server.URL)
	p.client = testServerClient(t, server)
	assertTestTransport(t, p.client)
	done := make(chan error, 1)
	go func() {
		resp, err := p.sendRequest(context.Background(), server.URL, []byte(`{}`))
		if err == nil {
			err = resp.Body.Close()
		}
		done <- err
	}()
	<-arrived
	other.Close()
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("request after other server closed: %v", err)
	}
}
