package app_test

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/allthingscode/gobot/internal/app"
)

func TestToolRegistryCorruptEvidenceIsPreserved(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	r := app.NewToolRegistry(root)
	path := filepath.Join(root, "session", "tool_registry.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	original := []byte(`{"executions":{"already-sent":"ok"`)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.Store("session", "new-id", "ok"); err == nil {
		t.Fatal("corrupt registry was replaced with a new successful registry")
	}
	if _, _, err := r.Check("session", "new-id"); err == nil {
		t.Fatal("corrupt registry treated as a miss")
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, original) {
		t.Fatalf("evidence changed: %q", got)
	}
}

func TestToolRegistryReadFailureIsNotAMiss(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := filepath.Join(root, "session", "tool_registry.json")
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	registry := app.NewToolRegistry(root)
	if _, _, err := registry.Check("session", "id"); err == nil {
		t.Fatal("read failure treated as a miss")
	}
	if err := registry.Store("session", "id", "result"); err == nil {
		t.Fatal("read failure ignored by Store")
	}
}

func TestToolRegistryRejectsNullExecutions(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := filepath.Join(root, "session", "tool_registry.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"executions":null}`), 0o600); err != nil {
		t.Fatal(err)
	}
	registry := app.NewToolRegistry(root)
	if _, _, err := registry.Check("session", "id"); err == nil {
		t.Fatal("null executions treated as a miss")
	}
	if err := registry.Store("session", "id", "result"); err == nil {
		t.Fatal("null executions overwritten")
	}
}
