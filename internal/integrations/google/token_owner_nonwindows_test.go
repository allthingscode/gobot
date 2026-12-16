//go:build !windows

//nolint:testpackage // Exercise owner inspection and the encrypted store together.
package google

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

//nolint:paralleltest // The encryption key override is process-wide.
func TestOwnerNonWindowsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	t.Setenv("GOBOT_ENCRYPTION_KEY_FILE", key)
	root := filepath.Join(dir, "secrets")
	tok := &Token{Token: "synthetic", Expiry: time.Now().Add(time.Hour)}
	if err := SaveToken(context.Background(), root, tok); err != nil {
		t.Fatal(err)
	}
	got, err := LoadToken(context.Background(), root)
	if err != nil || got.Token != tok.Token {
		t.Fatalf("round trip: %v", err)
	}
	if err := os.WriteFile(key, []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = InspectToken(root)
	if !errors.Is(err, ErrNeedsReauth) {
		t.Fatalf("corrupt key: %v", err)
	}
}
