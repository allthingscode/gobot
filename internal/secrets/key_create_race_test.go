//go:build !windows

//nolint:testpackage // Exercises the unexported key loader directly.
package secrets

import (
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/allthingscode/gobot/internal/testutil"
)

const keyRaceHelper = "GOBOT_SECRETS_KEY_RACE_HELPER"

//nolint:paralleltest // This subprocess inherits its parent's isolated environment.
func TestKeyRaceHelper(t *testing.T) {
	gate := os.Getenv(keyRaceHelper)
	if gate == "" {
		return
	}
	if err := os.WriteFile(gate+".ready."+fmt.Sprint(os.Getpid()), nil, 0o600); err != nil { //nolint:gosec // G703: gate comes from the parent test's isolated fixture.
		t.Fatal(err)
	}
	if err := lostWait(gate); err != nil {
		t.Fatal(err)
	}
	key, err := loadOrCreateKey()
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("KEY=%s\n", hex.EncodeToString(key))
}

func startKeyChildren(ctx context.Context, t *testing.T, gate string, n int) ([]*exec.Cmd, []*bytes.Buffer) {
	t.Helper()
	cmds := make([]*exec.Cmd, 0, n)
	outs := make([]*bytes.Buffer, 0, n)
	for i := 0; i < n; i++ {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestKeyRaceHelper$", "-test.v") //nolint:gosec // Re-executes the current test binary only.
		out := new(bytes.Buffer)
		cmd.Stdout, cmd.Stderr = out, out
		cmd.Env = append(os.Environ(), keyRaceHelper+"="+gate)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		cmds, outs = append(cmds, cmd), append(outs, out)
	}
	return cmds, outs
}

func waitKeyChildrenReady(t *testing.T, gate string, cmds []*exec.Cmd) {
	t.Helper()
	for _, cmd := range cmds {
		if err := lostWait(fmt.Sprintf("%s.ready.%d", gate, cmd.Process.Pid)); err != nil {
			t.Fatal(err)
		}
	}
}

func childKeys(t *testing.T, cmds []*exec.Cmd, outs []*bytes.Buffer) []string {
	t.Helper()
	keys := make([]string, 0, len(cmds))
	for i, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("child failed: %v\n%s", err, outs[i].String())
		}
		for _, line := range strings.Split(outs[i].String(), "\n") {
			if strings.HasPrefix(line, "KEY=") {
				keys = append(keys, strings.TrimPrefix(line, "KEY="))
			}
		}
	}
	return keys
}

func goroutineKeys(t *testing.T, n int) []string {
	t.Helper()
	var wg sync.WaitGroup
	keys := make([]string, n)
	errs := make([]error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			key, err := loadOrCreateKey()
			keys[i], errs[i] = hex.EncodeToString(key), err
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	return keys
}

func keyRaceRound(t *testing.T, dir string, round int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	gate := filepath.Join(dir, fmt.Sprintf("gate-%d", round))
	cmds, outs := startKeyChildren(ctx, t, gate, 2)
	waitKeyChildrenReady(t, gate, cmds)
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	keys := append(goroutineKeys(t, 16), childKeys(t, cmds, outs)...)
	if len(keys) != 18 {
		t.Fatalf("round %d: got %d keys, want 18", round, len(keys))
	}
	onDisk, err := os.ReadFile(KeyFilePath())
	if err != nil {
		t.Fatal(err)
	}
	want := hex.EncodeToString(onDisk)
	for i, key := range keys {
		if key != want {
			t.Fatalf("round %d: caller %d got key %s, disk has %s", round, i, key, want)
		}
	}
}

// TestLoadOrCreateKeyConcurrentFirstUse checks that racing first-time callers,
// in-process and cross-process, all end up with the one key that is on disk.
//
//nolint:paralleltest // The hermetic fixture and key path change process environment.
func TestLoadOrCreateKeyConcurrentFirstUse(t *testing.T) {
	root := testutil.IsolateEnvironment(t)
	dir := filepath.Join(root, "keyrace")
	keyPath := filepath.Join(dir, "encryption.key")
	t.Setenv("GOBOT_ENCRYPTION_KEY_FILE", keyPath)
	const rounds = 20
	for round := 0; round < rounds; round++ {
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		keyRaceRound(t, dir, round)
	}
}
