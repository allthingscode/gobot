package state_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/allthingscode/gobot/internal/state"
)

func TestWorkflowIDPathContainment(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"forward", "escape", "backslash", "windows escape", "device", "ads"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkWorkflowIDPathContainment(t, name)
		})
	}
}

func checkWorkflowIDPathContainment(t *testing.T, name string) {
	t.Helper()
	root := t.TempDir()
	stateRoot := filepath.Join(root, "state")
	m := state.NewManager(state.ManagerConfig{StateDir: stateRoot, LockTimeout: 150 * time.Millisecond})
	if err := m.Init(); err != nil {
		t.Fatal(err)
	}
	ids := map[string]state.WorkflowID{"forward": "../outside", "escape": "../../outside", "backslash": `..\outside`, "windows escape": `..\..\outside`, "device": "CON", "ads": "a:b"}
	id := ids[name]
	_, createErr := m.CreateWorkflow(id, json.RawMessage(`{}`))
	updateErr := m.UpdateStatus(id, state.StatusCompleted)
	walkErr := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(stateRoot, path)
		if err != nil {
			return err
		}
		if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			t.Errorf("file outside state root: %s (create: %v, update: %v)", path, createErr, updateErr)
		}
		return nil
	})
	if walkErr != nil {
		t.Fatal(walkErr)
	}
}

func TestPageConstraintSessionPathIsolation(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, tc := range []struct{ key, classification string }{{"a/b", "first"}, {`a\b`, "second"}} {
		if err := (&state.PageConstraintStore{}).SavePageConstraintSignal(root, tc.key, tc.classification, "signal"); err != nil {
			t.Fatal(err)
		}
	}
	dir := filepath.Join(root, "state", "page_constraints")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]string)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		var signal state.PageConstraintSignal
		if err := state.ReadFileJSON(filepath.Join(dir, entry.Name()), &signal); err != nil {
			t.Fatal(err)
		}
		got[signal.SessionKey] = signal.Classification
	}
	if got["a/b"] != "first" || got[`a\b`] != "second" {
		t.Errorf("signals are not isolated: %v", got)
	}
}

type r051FaultFile struct {
	*os.File
	branch string
	fault  error
}

func (f *r051FaultFile) Write(p []byte) (n int, err error) {
	if f.branch == "write" {
		return 0, f.fault
	}
	return f.File.Write(p)
}
func (f *r051FaultFile) Chmod(mode os.FileMode) error {
	if f.branch == "chmod" {
		return f.fault
	}
	return f.File.Chmod(mode)
}
func (f *r051FaultFile) Close() error {
	err := f.File.Close()
	if f.branch == "close" {
		return f.fault
	}
	return err
}

// TestWriteFileAtomic_FaultBranches is a coverage test, not a defect repro.
func TestWriteFileAtomic_FaultBranches(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"write", "chmod", "close"} {
		t.Run(branch, func(t *testing.T) {
			t.Parallel()
			checkAtomicFaultBranch(t, branch)
		})
	}
}

func checkAtomicFaultBranch(t *testing.T, branch string) {
	t.Helper()
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	fault := errors.New(branch + " failure")
	var tempPath string
	create := func(dir, pattern string) (result state.AtomicTempFileForTest, err error) {
		file, err := os.CreateTemp(dir, pattern)
		if err != nil {
			return nil, err
		}
		tempPath = file.Name()
		return &r051FaultFile{File: file, branch: branch, fault: fault}, nil
	}
	err := state.WriteFileAtomicForTest(target, []byte("new"), 0o600, create)
	if !errors.Is(err, fault) {
		t.Errorf("error = %v, want fault", err)
	}
	if tempPath == "" {
		t.Fatal("temp file was not created")
	}
	if _, err := os.Stat(tempPath); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("temp file remains: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || string(got) != "old" {
		t.Errorf("target = %q, %v; want old", got, err)
	}
}
