//nolint:testpackage // Reproductions exercise the internal token refresh paths.
package google

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const reproFresh = "refreshed-access"

func reproEndpoint(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := w.Write([]byte(`{"access_token":"refreshed-access","refresh_token":"rotated-refresh","expires_in":3600}`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func reproToken(endpoint string) *storedToken {
	return &storedToken{Token: "expired-access", RefreshToken: "dummy-refresh", TokenURI: endpoint, Expiry: time.Now().Add(-time.Hour)}
}

func TestTokenOwnerReproDivergence(t *testing.T) {
	t.Parallel()
	server := reproEndpoint(t)
	root := filepath.Join(t.TempDir(), "secrets")
	tok := reproToken(server.URL)
	if err := persistToken(root, tok); err != nil {
		t.Fatalf("seed token copies: %v", err)
	}
	got, err := bearerTokenWithClient(context.Background(), root, server.Client())
	if err != nil || got != reproFresh {
		t.Fatalf("refresh: %q, %v", got, err)
	}
	service, err := NewService(context.Background(), root)
	if err != nil || service.accessToken != reproFresh {
		t.Fatalf("gmail token: %v, %v", service, err)
	}
	owned, err := LoadToken(context.Background(), root)
	if err != nil || owned.Token != reproFresh || owned.RefreshToken != "rotated-refresh" {
		t.Fatalf("owner token: %v, %v", owned, err)
	}
}

func TestReproRefreshPersistenceFailure(t *testing.T) { //nolint:paralleltest // Captures the process-wide logger.
	var logs bytes.Buffer
	oldLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(oldLogger) })
	server := reproEndpoint(t)
	root := filepath.Join(t.TempDir(), "secrets")
	tok := reproToken(server.URL)
	if err := SaveToken(context.Background(), root, tok); err != nil {
		t.Fatal(err)
	}
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := os.WriteFile(filepath.Join(filepath.Dir(root), "workspace", "dpapi_secrets.json"), []byte("invalid"), 0o600); err != nil {
			t.Error(err)
		}
		if _, err := w.Write([]byte(`{"access_token":"refreshed-access","expires_in":3600}`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	})
	got, err := loadTokenWithClient(context.Background(), root, server.Client())
	if err != nil || got.Token != reproFresh {
		t.Fatalf("refresh: %v, %v", got, err)
	}
	if !strings.Contains(logs.String(), "save refreshed Google token") {
		t.Fatal("missing refresh persistence warning")
	}
}

func TestReproPersistTokenStoreFailure(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	root := filepath.Join(dir, "secrets")
	workspace := filepath.Join(dir, "workspace")
	if err := os.MkdirAll(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspace, "dpapi_secrets.json"), []byte("invalid json"), 0o600); err != nil {
		t.Fatal(err)
	}
	tok := reproToken("http://127.0.0.1")
	if err := tokenStore(root).Set("google_oauth_token", "dummy"); err == nil {
		t.Fatal("expected store Set to fail")
	}
	if err := persistToken(root, tok); err == nil {
		t.Error("persistToken silently dropped store.Set failure")
	}
}
