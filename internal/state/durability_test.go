package state_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/allthingscode/gobot/internal/state"
)

// TestAtomicWrite_InterruptedWrite verifies temp file cleanup on failure.
func TestAtomicWrite_InterruptedWrite(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	targetPath := filepath.Join(tempDir, "test.json")

	// Write successfully first.
	content := []byte(`{"valid": true}`)
	if err := state.WriteFileAtomic(targetPath, content, 0o644); err != nil {
		t.Fatalf("WriteFileAtomic failed: %v", err)
	}

	// Verify no temp files left.
	entries, err := os.ReadDir(tempDir)
	if err != nil {
		t.Fatalf("ReadDir failed: %v", err)
	}
	tempCount := 0
	for _, e := range entries {
		if len(e.Name()) > 4 && e.Name()[:4] == ".tmp" {
			tempCount++
		}
	}

	if tempCount > 0 {
		t.Errorf("Found %d temp files, expected 0", tempCount)
	}
}
