//nolint:testpackage // Tests exercise migration helpers and the existing token store.
package google

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeOwnerFixture(t *testing.T, path string, tok Token) {
	t.Helper()
	data, err := json.Marshal(tok)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

type migrationCase struct {
	name                 string
	owner, google, gmail int
	want                 string
}

func TestTokenOwnerMigration(t *testing.T) {
	t.Parallel()
	for _, tc := range []migrationCase{
		{"owner wins", 3, 2, 1, "owner"}, {"google wins", 1, 3, 2, "google"},
		{"gmail wins", 1, 2, 3, "gmail"}, {"owner tie", 2, 2, 2, "owner"},
		{"google tie", 0, 2, 2, "google"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testTokenOwnerMigration(t, tc)
		})
	}
}

func testTokenOwnerMigration(t *testing.T, tc migrationCase) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "secrets")
	base := time.Now().Add(time.Hour)
	token := func(name string, n int) Token {
		return Token{Token: name, Expiry: base.Add(time.Duration(n) * time.Minute)}
	}
	if tc.owner > 0 {
		data, err := json.Marshal(token("owner", tc.owner))
		if err != nil {
			t.Fatal(err)
		}
		if err := tokenStore(root).Set(ownerKey, string(data)); err != nil {
			t.Fatal(err)
		}
	}
	if tc.google > 0 {
		writeOwnerFixture(t, GoogleTokenPath(root), token("google", tc.google))
	}
	if tc.gmail > 0 {
		writeOwnerFixture(t, filepath.Join(root, "gmail", "token.json"), token("gmail", tc.gmail))
	}
	got, err := LoadToken(context.Background(), root)
	if err != nil || got.Token != tc.want {
		t.Fatalf("got %v, %v; want %s", got, err, tc.want)
	}
	writeOwnerFixture(t, GoogleTokenPath(root), token("late", 99))
	got, err = LoadToken(context.Background(), root)
	if err != nil || got.Token != tc.want {
		t.Fatalf("second load: %v, %v", got, err)
	}
}

func TestTokenOwnerInvalidAndRename(t *testing.T) {
	t.Parallel()
	t.Run("no candidates", testOwnerNoCandidates)
	t.Run("unreadable owner", testOwnerUnreadableOwner)
	t.Run("undecryptable owner", testOwnerUndecryptableOwner)
	t.Run("corrupt legacy and existing destination", testOwnerCorruptLegacyAndExistingDestination)
	t.Run("source gone", func(t *testing.T) { t.Parallel(); renameMigratedToken(filepath.Join(t.TempDir(), "missing")) })
}

func testOwnerNoCandidates(t *testing.T) {
	t.Helper()
	t.Parallel()
	_, err := LoadToken(context.Background(), filepath.Join(t.TempDir(), "secrets"))
	if !errors.Is(err, ErrNeedsReauth) {
		t.Fatal(err)
	}
}

func testOwnerUnreadableOwner(t *testing.T) {
	t.Helper()
	t.Parallel()
	root := filepath.Join(t.TempDir(), "secrets")
	if err := tokenStore(root).Set(ownerKey, "bad json"); err != nil {
		t.Fatal(err)
	}
	writeOwnerFixture(t, GoogleTokenPath(root), Token{Token: "legacy"})
	_, err := LoadToken(context.Background(), root)
	if !errors.Is(err, ErrNeedsReauth) {
		t.Fatal(err)
	}
	raw, err := tokenStore(root).Get(ownerKey)
	if err != nil || raw != "bad json" {
		t.Fatalf("owner changed: %q %v", raw, err)
	}
}

func testOwnerUndecryptableOwner(t *testing.T) {
	t.Helper()
	t.Parallel()
	root := filepath.Join(t.TempDir(), "secrets")
	path := filepath.Join(filepath.Dir(root), "workspace", "dpapi_secrets.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"google_oauth_token":"!!!"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	writeOwnerFixture(t, GoogleTokenPath(root), Token{Token: "legacy"})
	_, err := LoadToken(context.Background(), root)
	if !errors.Is(err, ErrNeedsReauth) {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != `{"google_oauth_token":"!!!"}` {
		t.Fatalf("owner changed: %s %v", data, err)
	}
}

func testOwnerCorruptLegacyAndExistingDestination(t *testing.T) {
	t.Helper()
	t.Parallel()
	root := filepath.Join(t.TempDir(), "secrets")
	google := GoogleTokenPath(root)
	gmail := filepath.Join(root, "gmail", "token.json")
	writeOwnerFixture(t, google, Token{Token: "valid"})
	writeOwnerFixture(t, google+".migrated", Token{Token: "old"})
	if err := os.MkdirAll(filepath.Dir(gmail), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gmail, []byte("bad"), 0o600); err != nil {
		t.Fatal(err)
	}
	tok, err := LoadToken(context.Background(), root)
	if err != nil || tok.Token != "valid" {
		t.Fatalf("%v %v", tok, err)
	}
	for _, path := range []string{google, google + ".migrated", gmail} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
}

func TestTokenOwnerRefreshSaveFailure(t *testing.T) { //nolint:paralleltest // Captures the process-wide default logger to verify the warning.
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	root := filepath.Join(t.TempDir(), "secrets")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		path := filepath.Join(filepath.Dir(root), "workspace", "dpapi_secrets.json")
		if err := os.Remove(path); err != nil {
			t.Error(err)
		}
		if err := os.Mkdir(path, 0o700); err != nil {
			t.Error(err)
		}
		if _, err := w.Write([]byte(`{"access_token":"fresh","expires_in":3600}`)); err != nil {
			t.Errorf("write response: %v", err)
		}
	}))
	defer server.Close()
	tok := Token{Token: "old", RefreshToken: "refresh", TokenURI: server.URL, Expiry: time.Now().Add(-time.Hour)}
	if err := SaveToken(context.Background(), root, &tok); err != nil {
		t.Fatal(err)
	}
	got, err := LoadToken(context.Background(), root)
	if err != nil || got.Token != "fresh" {
		t.Fatalf("%v %v", got, err)
	}
	if !strings.Contains(logs.String(), "WARN") || !strings.Contains(logs.String(), "save refreshed Google token") {
		t.Fatalf("missing warning: %s", logs.String())
	}
}

func TestTokenOwnerHermeticStore(t *testing.T) {
	t.Setenv("GOBOT_ENCRYPTION_KEY_FILE", filepath.Join(t.TempDir(), "key"))
	root := filepath.Join(t.TempDir(), "secrets")
	tok := Token{Token: "roundtrip"}
	if err := SaveToken(context.Background(), root, &tok); err != nil {
		t.Fatal(err)
	}
	got, err := LoadToken(context.Background(), root)
	if err != nil || got.Token != tok.Token {
		t.Fatalf("round trip: %v %v", got, err)
	}
}
