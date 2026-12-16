//nolint:testpackage // Reproductions exercise the internal token refresh paths.
package google

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const reproFresh = "refreshed-access"

func reproEndpoint(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"access_token":"refreshed-access","expires_in":3600}`))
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
	if err := refreshAndSaveToken(context.Background(), tok, GoogleTokenPath(root), server.Client()); err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if tok.Token != reproFresh {
		t.Fatalf("refresh returned %q", tok.Token)
	}
	stored, err := tokenStore(root).Get("google_oauth_token")
	if err != nil {
		t.Fatalf("read store: %v", err)
	}
	var storeToken storedToken
	if err := json.Unmarshal([]byte(stored), &storeToken); err != nil {
		t.Fatalf("decode store: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(root, "gmail", "token.json"))
	if err != nil {
		t.Fatalf("read gmail copy: %v", err)
	}
	var gmailToken storedToken
	if err := json.Unmarshal(data, &gmailToken); err != nil {
		t.Fatalf("decode gmail copy: %v", err)
	}
	fileToken, _, err := loadTokenFromFile(root)
	if err != nil {
		t.Fatalf("read google copy: %v", err)
	}
	for name, value := range map[string]string{"store": storeToken.Token, "google file": fileToken.Token, "gmail file": gmailToken.Token} {
		if value != reproFresh {
			t.Errorf("%s owner has %q; want %q", name, value, reproFresh)
		}
	}
}

func TestReproRefreshPersistenceFailure(t *testing.T) {
	t.Parallel()
	server := reproEndpoint(t)
	tok := reproToken(server.URL)
	// An existing directory cannot be replaced by the atomic token file.
	path := filepath.Join(t.TempDir(), "token.json")
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	err := refreshAndSaveToken(context.Background(), tok, path, server.Client())
	if tok.Token != reproFresh {
		t.Fatalf("refresh did not succeed: %v", err)
	}
	if err == nil {
		t.Error("refresh silently dropped token file persistence failure")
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
