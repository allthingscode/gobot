package app_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/allthingscode/gobot/internal/app"
)

func TestToolRegistryRejectsUntrustedSessionPaths(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"forward", "backslash", "absolute", "extended", "device", "ads"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkUntrustedSessionPath(t, name)
		})
	}
}

func checkUntrustedSessionPath(t *testing.T, name string) {
	t.Helper()
	root := t.TempDir()
	sessions := filepath.Join(root, "sessions")
	keys := map[string]string{
		"forward": "../escaped", "backslash": `..\escaped`,
		"absolute": filepath.Join(root, "absolute"),
		"extended": `\\?\` + filepath.Join(root, "extended"),
		"device":   "CON", "ads": "a:b",
	}
	err := app.NewToolRegistry(sessions).Store(keys[name], "id", "result")
	walkErr := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		rel, relErr := filepath.Rel(sessions, path)
		if relErr != nil {
			return relErr
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			t.Errorf("file outside sessions: %s (Store error: %v)", path, err)
		}
		return nil
	})
	if walkErr != nil {
		t.Fatal(walkErr)
	}
}
