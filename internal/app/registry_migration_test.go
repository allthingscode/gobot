package app_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/allthingscode/gobot/internal/app"
)

const preservedRegistryRecord = "preserved"

func TestToolRegistryLegacyMigration(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	old := filepath.Join(root, "telegram_111")
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "tool_registry.json"), []byte(`{"executions":{"id":"preserved"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r := app.NewToolRegistry(root)
	if got, ok := r.Check("telegram:111", "id"); !ok || got != preservedRegistryRecord {
		t.Fatalf("record = %q, %v", got, ok)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("legacy directory remains: %v", err)
	}
}

func TestToolRegistryOtherKeysLeaveLegacyRecords(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"Telegram:111", "telegram:111."} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			checkOtherKeyLeavesLegacyRecords(t, key)
		})
	}
}

func checkOtherKeyLeavesLegacyRecords(t *testing.T, key string) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "telegram_111")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "tool_registry.json")
	if err := os.WriteFile(path, []byte(`{"executions":{"id":"preserved"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r := app.NewToolRegistry(root)
	if _, ok := r.Check(key, "id"); ok {
		t.Fatal("other session read legacy records")
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if got, ok := r.Check("telegram:111", "id"); !ok || got != preservedRegistryRecord {
		t.Fatalf("owner record = %q, %v", got, ok)
	}
}

func TestToolRegistryStoreExistingAndCorrupt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, contents string
		preserved      bool
	}{
		{"existing", `{"executions":{"id":"preserved"}}`, true},
		{"corrupt", `{`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkRegistryStoreExistingAndCorrupt(t, tc.contents, tc.preserved)
		})
	}
}

func checkRegistryStoreExistingAndCorrupt(t *testing.T, contents string, preserved bool) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "telegram_3a111")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tool_registry.json"), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	r := app.NewToolRegistry(root)
	if err := r.Store("telegram:111", "new", "result"); err != nil {
		t.Fatal(err)
	}
	if got, ok := r.Check("telegram:111", "id"); ok != preserved || ok && got != preservedRegistryRecord {
		t.Fatalf("old record = %q, %v", got, ok)
	}
	if got, ok := r.Check("telegram:111", "new"); !ok || got != "result" {
		t.Fatalf("new record = %q, %v", got, ok)
	}
}

func TestToolRegistryBothPathsExist(t *testing.T) { //nolint:paralleltest // captures global slog output
	h := &registryMigrationLog{}
	previous := slog.Default()
	slog.SetDefault(slog.New(h))
	defer slog.SetDefault(previous)
	root := t.TempDir()
	for _, tc := range []struct{ dir, result string }{{"telegram_111", "old"}, {"telegram_3a111", "new"}} {
		dir := filepath.Join(root, tc.dir)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "tool_registry.json"), []byte(`{"executions":{"id":"`+tc.result+`"}}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		r := app.NewToolRegistry(root)
		for range 2 {
			if got, ok := r.Check("telegram:111", "id"); !ok || got != "new" {
				t.Fatalf("record = %q, %v", got, ok)
			}
		}
	}
	h.mu.Lock()
	count := h.count
	h.mu.Unlock()
	if count != 2 {
		t.Errorf("migration warnings = %d, want 2", count)
	}
	if _, err := os.Stat(filepath.Join(root, "telegram_111", "tool_registry.json")); err != nil {
		t.Fatal(err)
	}
}

type registryMigrationLog struct {
	mu    sync.Mutex
	count int
}

func (h *registryMigrationLog) Enabled(_ context.Context, _ slog.Level) bool { return true }
func (h *registryMigrationLog) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "legacy session path retained" {
		h.mu.Lock()
		h.count++
		h.mu.Unlock()
	}
	return nil
}
func (h *registryMigrationLog) WithAttrs(_ []slog.Attr) slog.Handler { return h }
func (h *registryMigrationLog) WithGroup(_ string) slog.Handler      { return h }
