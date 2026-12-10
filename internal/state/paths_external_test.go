package state_test

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/allthingscode/gobot/internal/state"
)

const migrationRecords = "records"

func TestMigrationWindowsAliases(t *testing.T) {
	t.Parallel()
	for _, legacy := range []string{"Telegram_111", "telegram_111."} {
		t.Run(legacy, func(t *testing.T) {
			t.Parallel()
			checkMigrationWindowsAlias(t, legacy)
		})
	}
}

func checkMigrationWindowsAlias(t *testing.T, legacy string) {
	t.Helper()
	root := t.TempDir()
	old := filepath.Join(root, "telegram_111")
	if err := os.WriteFile(old, []byte(migrationRecords), 0o600); err != nil {
		t.Fatal(err)
	}
	migrator := windowsAliasMigrator(t, root, old, legacy)
	if err := migrator.Migrate(root, legacy, "other"); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(old); err != nil || string(b) != migrationRecords {
		t.Fatalf("original records = %q, %v", b, err)
	}
	if err := (&state.SessionPathMigrator{}).Migrate(root, "telegram_111", "owner"); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(root, "owner")); err != nil || string(b) != migrationRecords {
		t.Fatalf("owner records = %q, %v", b, err)
	}
}

func windowsAliasMigrator(t *testing.T, root, old, legacy string) *state.SessionPathMigrator {
	t.Helper()
	var migrator state.SessionPathMigrator
	state.MigrationHooksForTest(&migrator, func(path string) (os.FileInfo, error) {
		if path == filepath.Join(root, legacy) {
			return os.Lstat(old)
		}
		return os.Lstat(path)
	}, func(_, target string) error { return os.Rename(old, target) }, func(path string) ([]os.DirEntry, error) {
		entries, err := os.ReadDir(path)
		if err == nil && strings.HasSuffix(legacy, ".") {
			entries = append(entries, renamedEntry{DirEntry: entries[0], name: legacy})
		}
		return entries, err
	})
	return &migrator
}

type renamedEntry struct {
	os.DirEntry
	name string
}

func (e renamedEntry) Name() string { return e.name }

func TestMigrationReservedStem(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	// A reserved name cannot be created on Windows, so the rename hook detects
	// any attempt to migrate it without relying on filesystem behavior.
	var migrator state.SessionPathMigrator
	if err := os.WriteFile(filepath.Join(root, "placeholder"), []byte(migrationRecords), 0o600); err != nil {
		t.Fatal(err)
	}
	state.MigrationHooksForTest(&migrator, func(string) (os.FileInfo, error) {
		t.Error("reserved device name was inspected")
		return os.Lstat(filepath.Join(root, "placeholder"))
	}, func(_, _ string) error {
		t.Error("reserved device name was migrated")
		return nil
	}, func(path string) ([]os.DirEntry, error) {
		entries, err := os.ReadDir(path)
		if err == nil {
			entries = append(entries, renamedEntry{DirEntry: entries[0], name: "CON.txt"})
		}
		return entries, err
	})
	if err := migrator.Migrate(root, "CON.txt", "current"); err != nil {
		t.Fatal(err)
	}
}

func TestMigrationLostRace(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "old"), []byte("legacy"), 0o600); err != nil {
		t.Fatal(err)
	}
	var migrator state.SessionPathMigrator
	state.MigrationHooksForTest(&migrator, nil, func(_, target string) error {
		if err := os.WriteFile(target, []byte(migrationRecords), 0o600); err != nil {
			return err
		}
		return errors.New("another owner migrated")
	}, nil)
	if err := migrator.Migrate(root, "old", "current"); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(root, "current")); err != nil || string(b) != migrationRecords {
		t.Fatalf("records = %q, %v", b, err)
	}
}

func TestIdentifierComponents(t *testing.T) {
	t.Parallel()
	cases := []struct {
		key, encoded string
	}{
		{"../x", "_2e_2e_2fx"}, {`..\x`, "_2e_2e_5cx"},
		{`C:\x`, "_43_3a_5cx"}, {`\\?\C:\x`, "_5c_5c_3f_5c_43_3a_5cx"},
		{"a:stream", "a_3astream"}, {"CON", "_43_4f_4e"},
		{"con.txt", "_63on_2etxt"}, {"a.", "a_2e"}, {"a ", "a_20"},
		{"A", "_41"}, {"a", "a"}, {"", "_empty"},
		{"a_b", "a_5fb"}, {"a_5fb", "a_5f5fb"},
	}
	for _, tc := range cases {
		t.Run(tc.key, func(t *testing.T) {
			t.Parallel()
			if got := state.SessionPathComponent(tc.key); got != tc.encoded {
				t.Errorf("component = %q, want %q", got, tc.encoded)
			}
		})
	}
	long := strings.Repeat("z", 130)
	if got := state.SessionPathComponent(long); len(got) != 129 || !strings.HasPrefix(got, strings.Repeat("z", 64)+"_") {
		t.Errorf("long component = %q", got)
	}
}

func TestPageConstraintMigration(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "state", "page_constraints")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(dir, "telegram_111.json")
	if err := os.WriteFile(old, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (&state.PageConstraintStore{}).SavePageConstraintSignal(root, "telegram:111", "new", "signal"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("legacy path remains: %v", err)
	}
	var got state.PageConstraintSignal
	if err := state.ReadFileJSON(filepath.Join(dir, "telegram_3a111.json"), &got); err != nil || got.Classification != "new" {
		t.Fatalf("signal = %+v, %v", got, err)
	}
}

type migrationLog struct {
	mu       sync.Mutex
	messages []string
}

func (h *migrationLog) Enabled(_ context.Context, _ slog.Level) bool { return true }
func (h *migrationLog) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.messages = append(h.messages, r.Message)
	return nil
}
func (h *migrationLog) WithAttrs(_ []slog.Attr) slog.Handler { return h }
func (h *migrationLog) WithGroup(_ string) slog.Handler      { return h }

func TestMigrationBothExist(t *testing.T) { //nolint:paralleltest // captures global slog output
	root := t.TempDir()
	old, current := filepath.Join(root, "old"), filepath.Join(root, "new")
	for _, path := range []string{old, current} {
		if err := os.WriteFile(path, []byte(filepath.Base(path)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h := &migrationLog{}
	previous := slog.Default()
	slog.SetDefault(slog.New(h))
	defer slog.SetDefault(previous)
	for range 2 {
		var migrator state.SessionPathMigrator
		for range 2 {
			if err := migrator.Migrate(root, "old", "new"); err != nil {
				t.Fatal(err)
			}
		}
	}
	checkPageConstraintOwnerWarnings(t, root)
	for _, path := range []string{old, current} {
		b, err := os.ReadFile(path)
		if err != nil || string(b) != filepath.Base(path) {
			t.Errorf("file %s = %q, %v", path, b, err)
		}
	}
	checkMigrationWarnings(t, h)
}

func checkMigrationWarnings(t *testing.T, h *migrationLog) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	count := 0
	for _, msg := range h.messages {
		if msg == "legacy session path retained" {
			count++
		}
	}
	if count != 4 {
		t.Errorf("migration warnings = %d, want 4", count)
	}
}

func checkPageConstraintOwnerWarnings(t *testing.T, root string) {
	t.Helper()
	dir := filepath.Join(root, "state", "page_constraints")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a_b.json", "a_3ab.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		var owner state.PageConstraintStore
		for range 2 {
			if err := owner.SavePageConstraintSignal(root, "a:b", "new", "signal"); err != nil {
				t.Fatal(err)
			}
		}
	}
}
