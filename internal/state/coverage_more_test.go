//nolint:testpackage // covers package-private state helpers
package state

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestSavePageConstraintSignalValidationAndSanitizing(t *testing.T) {
	t.Parallel()

	if err := (&PageConstraintStore{}).SavePageConstraintSignal("", "session", "auth", "login"); err == nil || !strings.Contains(err.Error(), "storage root is required") {
		t.Fatalf("expected storage root validation error, got %v", err)
	}
	if err := (&PageConstraintStore{}).SavePageConstraintSignal(t.TempDir(), "", "auth", "login"); err == nil || !strings.Contains(err.Error(), "session key is required") {
		t.Fatalf("expected session key validation error, got %v", err)
	}

	root := t.TempDir()
	if err := (&PageConstraintStore{}).SavePageConstraintSignal(root, "cron:email/user one", " auth_required ", " login form "); err != nil {
		t.Fatalf("SavePageConstraintSignal: %v", err)
	}
	var signal PageConstraintSignal
	path := filepath.Join(root, "state", "page_constraints", "cron_3aemail_2fuser_20one.json")
	if err := ReadFileJSON(path, &signal); err != nil {
		t.Fatalf("ReadFileJSON: %v", err)
	}
	if signal.SessionKey != "cron:email/user one" || signal.Classification != "auth_required" || signal.LastBlockingSignal != "login form" {
		t.Fatalf("unexpected signal: %#v", signal)
	}
}

func TestWriteFileJSONMarshalError(t *testing.T) {
	t.Parallel()

	err := WriteFileJSON(filepath.Join(t.TempDir(), "bad.json"), map[string]any{"bad": make(chan int)}, 0o600)
	if err == nil || !strings.Contains(err.Error(), "marshaling JSON") {
		t.Fatalf("expected marshal error, got %v", err)
	}
}
