//nolint:testpackage // exercises the registry probe without opening other storage
package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/allthingscode/gobot/internal/config"
)

func TestToolRegistryProbe(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	path := filepath.Join(root, "sessions", "session", "tool_registry.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{}
	cfg.Runtime.StorageRoot = root
	result := checkToolRegistries(cfg)
	if result.OK || !strings.Contains(result.Detail, path) {
		t.Fatalf("corrupt registry result = %+v", result)
	}
}
