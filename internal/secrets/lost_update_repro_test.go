//nolint:testpackage // Reproduces concurrent updates through the real store.
package secrets

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/allthingscode/gobot/internal/testutil"
)

const lostHelper = "GOBOT_SECRETS_LOST_UPDATE_HELPER"
const lostValue = "fixture"

func lostFixture(t *testing.T) string {
	t.Helper()
	root := testutil.IsolateEnvironment(t)
	// Initialize the encryption key before concurrent writers start.
	if err := NewSecretsStore(root).Set("seed", lostValue); err != nil {
		t.Fatal(err)
	}
	return root
}

func lostReset(t *testing.T, root string) {
	t.Helper()
	if err := os.Remove(NewSecretsStore(root).path); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func lostCheck(t *testing.T, root string) bool {
	t.Helper()
	s := NewSecretsStore(root)
	for _, key := range []string{"alpha", "beta"} {
		value, err := s.Get(key)
		if err != nil {
			t.Fatal(err)
		}
		if value != lostValue {
			return true
		}
	}
	return false
}

//nolint:paralleltest // The hermetic fixture changes process environment.
func TestLostUpdateInProcess(t *testing.T) {
	root := lostFixture(t)
	for _, shared := range []bool{true, false} {
		name := "TwoStores"
		if shared {
			name = "OneStore"
		}
		t.Run(name, func(t *testing.T) {
			lostInProcessRounds(t, root, shared)
		})
	}
}

func lostInProcessRounds(t *testing.T, root string, shared bool) {
	t.Helper()
	const rounds = 200
	losses, writeFailures := 0, 0
	for i := 0; i < rounds; i++ {
		lostReset(t, root)
		if lostInProcessWrites(root, shared) {
			writeFailures++
			continue
		}
		if lostCheck(t, root) {
			losses++
		}
	}
	if losses != 0 || writeFailures != 0 {
		t.Errorf("lost updates: %d/%d successful rounds; write failure rounds: %d/%d", losses, rounds-writeFailures, writeFailures, rounds)
	} else {
		t.Logf("lost updates: %d/%d successful rounds; write failure rounds: %d/%d", losses, rounds-writeFailures, writeFailures, rounds)
	}
}

func lostInProcessWrites(root string, shared bool) bool {
	first, second := NewSecretsStore(root), NewSecretsStore(root)
	if shared {
		second = first
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	for index, store := range []*SecretsStore{first, second} {
		key := []string{"alpha", "beta"}[index]
		go func() { <-start; results <- store.Set(key, lostValue) }()
	}
	close(start)
	failed := false
	for j := 0; j < 2; j++ {
		if err := <-results; err != nil {
			failed = true
		}
	}
	return failed
}

func lostWait(path string) error {
	deadline := time.Now().Add(30 * time.Second)
	for {
		_, err := os.Stat(path) //nolint:gosec // G703: gate is under the isolated fixture inherited by the helper.
		if err == nil {
			return nil
		}
		if !os.IsNotExist(err) {
			return fmt.Errorf("stat gate: %w", err)
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for %s", path)
		}
		runtime.Gosched()
	}
}

//nolint:paralleltest // This subprocess inherits its parent's isolated environment.
func TestLostUpdateHelper(t *testing.T) {
	key := os.Getenv(lostHelper)
	if key == "" {
		return
	}
	root := os.Getenv("GOBOT_LOST_ROOT")
	gate := os.Getenv("GOBOT_LOST_GATE")
	if err := os.WriteFile(gate+"."+key, nil, 0o600); err != nil { //nolint:gosec // G703: gate and key come from the parent test's isolated fixture.
		t.Fatal(err)
	}
	if err := lostWait(gate); err != nil {
		t.Fatal(err)
	}
	if err := NewSecretsStore(root).Set(key, lostValue); err != nil {
		t.Fatal(err)
	}
}

func lostChildren(t *testing.T, root, gate string) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	commands := make([]*exec.Cmd, 0, 2)
	outputs := make([]*bytes.Buffer, 0, 2)
	for _, key := range []string{"alpha", "beta"} {
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLostUpdateHelper$") //nolint:gosec // Re-executes the current test binary only.
		output := new(bytes.Buffer)
		outputs = append(outputs, output)
		cmd.Stdout = output
		cmd.Stderr = output
		cmd.Env = append(os.Environ(), lostHelper+"="+key, "GOBOT_LOST_ROOT="+root, "GOBOT_LOST_GATE="+gate)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		commands = append(commands, cmd)
	}
	for _, key := range []string{"alpha", "beta"} {
		if err := lostWait(gate + "." + key); err != nil {
			t.Error(err)
			cancel()
			break
		}
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Error(err)
		cancel()
	}
	failed := false
	for i, cmd := range commands {
		if err := cmd.Wait(); err != nil {
			failed = true
			t.Logf("child failure: %s", outputs[i].String())
		}
	}
	return failed
}

//nolint:paralleltest // The hermetic fixture changes process environment.
func TestLostUpdateCrossProcess(t *testing.T) {
	root := lostFixture(t)
	const rounds = 50
	losses, writeFailures := 0, 0
	for i := 0; i < rounds; i++ {
		lostReset(t, root)
		gate := filepath.Join(root, fmt.Sprintf("gate-%d", i))
		if lostChildren(t, root, gate) {
			writeFailures++
			continue
		}
		if t.Failed() {
			t.FailNow()
		}
		if lostCheck(t, root) {
			losses++
		}
	}
	if losses != 0 || writeFailures != 0 {
		t.Errorf("lost updates: %d/%d successful rounds; write failure rounds: %d/%d", losses, rounds-writeFailures, writeFailures, rounds)
	} else {
		t.Logf("lost updates: %d/%d successful rounds; write failure rounds: %d/%d", losses, rounds-writeFailures, writeFailures, rounds)
	}
}
