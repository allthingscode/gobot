//nolint:testpackage // requires injecting an export failure into the store
package vector

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/philippgille/chromem-go"
)

func snapshotStore(t *testing.T) (snapshot *Store, snapshotPath string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "vectors.gob")
	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	doc := chromem.Document{ID: "one", Content: "marker", Embedding: []float32{1, 0}}
	if err := s.AddDocument(context.Background(), "facts", doc, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(); err != nil {
		t.Fatal(err)
	}
	return s, path
}

func checkSnapshot(t *testing.T, path string) {
	t.Helper()
	s, err := NewStore(path)
	if err != nil {
		t.Fatalf("load snapshot: %v", err)
	}
	col := s.db.GetCollection("facts", nil)
	if col == nil || col.Count() != 1 {
		t.Fatal("snapshot lost the saved document")
	}
}

var errInterruptedExport = errors.New("interrupted export")

type interruptedWriter struct{ writer io.Writer }

func (w interruptedWriter) Write(p []byte) (int, error) {
	if len(p) > 1 {
		p = p[:1]
	}
	n, err := w.writer.Write(p)
	if err != nil {
		return n, err
	}
	return n, errInterruptedExport
}

func TestInterruptedExportPreservesPreviousSnapshot(t *testing.T) {
	t.Parallel()
	s, path := snapshotStore(t)
	export := s.export
	s.export = func(w io.Writer) error { return export(interruptedWriter{writer: w}) }
	if err := s.Save(); !errors.Is(err, errInterruptedExport) {
		t.Fatalf("save error = %v", err)
	}
	checkSnapshot(t, path)
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("temporary file left behind: %v", entries)
	}
}

func TestConcurrentSavesReplaceSnapshot(t *testing.T) {
	t.Parallel()
	s, path := snapshotStore(t)
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() { <-start; results <- s.Save() }()
	}
	close(start)
	for range 2 {
		if err := <-results; err != nil {
			t.Fatalf("save: %v", err)
		}
	}
	checkSnapshot(t, path)
}

func TestCorruptSnapshotRequiresRemovalBeforeRebuild(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "vectors.gob")
	corrupt := []byte("corrupt snapshot")
	if err := os.WriteFile(path, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(path); err == nil {
		t.Fatal("expected import error")
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(corrupt) {
		t.Fatalf("corrupt snapshot changed: %q, %v", got, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStore(path); err != nil {
		t.Fatalf("rebuild after removal: %v", err)
	}
}
