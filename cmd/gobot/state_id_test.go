package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/allthingscode/gobot/internal/state"
)

//nolint:paralleltest // changes environment and captures process stdout
func TestCmdStateWorkflowIDs(t *testing.T) {
	root := setupTestHome(t)
	writeTestConfig(t, root)
	stateDir := filepath.Join(root, "state")
	cfg := state.DefaultManagerConfig()
	cfg.StateDir = stateDir
	manager := state.NewManager(cfg)
	if err := manager.Init(); err != nil {
		t.Fatalf("Init: %v", err)
	}
	const id = "wf-cli-1"
	if _, err := manager.CreateWorkflow(id, json.RawMessage(`{"task":"cli"}`)); err != nil {
		t.Fatalf("CreateWorkflow: %v", err)
	}

	before := snapshotOutsideState(t, root, stateDir)
	checkInvalidStateIDs(t)
	if after := snapshotOutsideState(t, root, stateDir); !reflect.DeepEqual(before, after) {
		t.Fatalf("files outside state root changed: before %v, after %v", before, after)
	}
	checkValidStateID(t, id)
	if _, err := os.Stat(filepath.Join(stateDir, "archived", id+".json")); err != nil {
		t.Fatalf("archived workflow: %v", err)
	}
}

func checkInvalidStateIDs(t *testing.T) {
	t.Helper()
	for _, command := range []struct{ name, prefix string }{
		{"inspect", "loading workflow: load with recovery: validate workflow ID"},
		{"recover", "recovering workflow: recovering workflow: load with recovery: validate workflow ID"},
		{"archive", "archiving workflow: archive workflow: validate workflow ID"},
	} {
		for _, invalid := range []string{"../escape", "telegram:111"} {
			t.Run(command.name+"/"+invalid, func(t *testing.T) {
				validationErr := state.WorkflowID(invalid).Validate()
				if validationErr == nil {
					t.Fatal("expected invalid workflow ID")
				}
				cmd := cmdState()
				cmd.SilenceErrors, cmd.SilenceUsage = true, true
				cmd.SetErr(&bytes.Buffer{})
				cmd.SetArgs([]string{command.name, invalid})
				err := cmd.Execute()
				want := fmt.Sprintf("%s: %s", command.prefix, validationErr)
				if err == nil || err.Error() != want {
					t.Fatalf("Execute error = %v, want %q", err, want)
				}
			})
		}
	}
}

func checkValidStateID(t *testing.T, id string) {
	t.Helper()
	for _, command := range []struct{ name, output string }{
		{"inspect", "Workflow ID:    " + id},
		{"recover", "Recovered workflow " + id},
		{"archive", "Archived workflow " + id},
	} {
		t.Run(command.name, func(t *testing.T) {
			out := captureStdout(t, func() {
				cmd := cmdState()
				cmd.SetArgs([]string{command.name, id})
				if err := cmd.Execute(); err != nil {
					t.Fatalf("Execute: %v", err)
				}
			})
			if !strings.Contains(out, command.output) {
				t.Fatalf("output = %q, want %q", out, command.output)
			}
		})
	}
}

func snapshotOutsideState(t *testing.T, root, stateDir string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	rootFS, err := os.OpenRoot(root)
	if err != nil {
		t.Fatalf("open root: %v", err)
	}
	defer func() { _ = rootFS.Close() }()
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path == stateDir {
			return filepath.SkipDir
		}
		if entry.IsDir() {
			files[path] = "directory"
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		data, err := rootFS.ReadFile(rel)
		if err != nil {
			return err
		}
		files[path] = string(data)
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot outside state: %v", err)
	}
	return files
}
