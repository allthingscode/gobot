//go:build windows || linux

//nolint:testpackage // exercises the private MCP lifecycle
package app

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/allthingscode/gobot/internal/testutil"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/allthingscode/gobot/internal/config"
)

const (
	probeHelperEnv = "GOBOT_R053_HELPER"
	probePIDEnv    = "GOBOT_R053_PID_FILE"
	probeTestArg   = "-test.run=^TestMCPDescendantProbe$"
)

func TestMCPDescendantProbe(t *testing.T) {
	if mode := os.Getenv(probeHelperEnv); mode != "" {
		runMCPProbeHelper(mode)
		return
	}
	t.Parallel()

	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	// Also clean up if startup or a later assertion fails after PID publication.
	t.Cleanup(func() { cleanupMCPProbe(t, pidFile) })
	s := &MCPServer{name: "descendant-probe", cfg: config.MCPServerConfig{
		Command: os.Args[0], Args: []string{probeTestArg},
	}, env: map[string]string{testutil.HelperProcessEnv: "1", probeHelperEnv: "server", probePIDEnv: pidFile}}
	t.Cleanup(func() { _ = s.stop() })
	if err := s.start(context.Background()); err != nil {
		t.Fatalf("start MCP helper: %v", err)
	}
	if s.tree == nil {
		t.Fatal("process tree setup did not succeed")
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		t.Fatalf("read grandchild PID: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid grandchild PID %q", data)
	}
	alive, err := probeProcessAlive(pid)
	if err != nil || !alive {
		t.Fatalf("grandchild PID %d not alive before teardown: alive=%v err=%v", pid, alive, err)
	}
	wait, closeWait, err := probeExitWaiter(pid)
	if err != nil {
		t.Fatalf("open grandchild PID %d for waiting: %v", pid, err)
	}
	defer closeWait()
	if err := s.stop(); err != nil {
		t.Fatalf("stop MCP helper: %v", err)
	}
	if err := wait(); err != nil {
		t.Fatalf("grandchild PID %d did not exit after MCP teardown: %v", pid, err)
	}
}

//nolint:paralleltest // replaces the setup seam and the default logger
func TestMCPProcessTreeSetupFailure(t *testing.T) {
	oldSetup, oldLogger := setupMCPProcessTreeHook, slog.Default()
	t.Cleanup(func() { setupMCPProcessTreeHook = oldSetup; slog.SetDefault(oldLogger) })
	setupMCPProcessTreeHook = func(*exec.Cmd, bool) (*mcpProcessTree, error) {
		return nil, errors.New("forced setup failure")
	}
	var logs bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	t.Cleanup(func() { cleanupMCPProbe(t, pidFile) })
	s := &MCPServer{name: "fallback-probe", cfg: config.MCPServerConfig{
		Command: os.Args[0], Args: []string{probeTestArg},
	}, env: map[string]string{testutil.HelperProcessEnv: "1", probeHelperEnv: "server", probePIDEnv: pidFile}}
	t.Cleanup(func() { _ = s.stop() })
	if err := s.start(context.Background()); err != nil {
		t.Fatalf("start: %v", err)
	}
	if s.tree != nil {
		t.Fatal("expected direct-child fallback")
	}
	if !strings.Contains(logs.String(), "process tree setup failed") || !strings.Contains(logs.String(), "forced setup failure") {
		t.Fatalf("missing setup warning: %s", logs.String())
	}
	cmd := s.cmd
	if err := s.stop(); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if cmd.ProcessState == nil || cmd.ProcessState.Success() {
		t.Fatal("direct child was not killed and reaped")
	}
}

//nolint:paralleltest // replaces the process tree stop seam
func TestMCPProcessTreeRestart(t *testing.T) {
	oldStop := stopMCPProcessTreeHook
	t.Cleanup(func() { stopMCPProcessTreeHook = oldStop })
	stops := make(map[*mcpProcessTree]int)
	stopMCPProcessTreeHook = func(tree *mcpProcessTree, cmd *exec.Cmd) error {
		stops[tree]++
		return oldStop(tree, cmd)
	}
	pidFile := filepath.Join(t.TempDir(), "grandchild.pid")
	t.Cleanup(func() { cleanupMCPProbe(t, pidFile) })
	s := &MCPServer{name: "restart-probe", cfg: config.MCPServerConfig{
		Command: os.Args[0], Args: []string{probeTestArg},
	}, env: map[string]string{testutil.HelperProcessEnv: "1", probeHelperEnv: "server", probePIDEnv: pidFile}}
	t.Cleanup(func() { _ = s.stop() })
	if err := s.start(context.Background()); err != nil {
		t.Fatalf("first start: %v", err)
	}
	first := s.tree
	if first == nil {
		t.Fatal("first tree missing")
	}
	if err := s.stop(); err != nil {
		t.Fatalf("first stop: %v", err)
	}
	if err := s.stop(); err != nil {
		t.Fatalf("repeated stop: %v", err)
	}
	if err := s.start(context.Background()); err != nil {
		t.Fatalf("restart: %v", err)
	}
	second := s.tree
	if second == nil || second == first {
		t.Fatal("restart did not create a new tree")
	}
	if stops[first] != 1 {
		t.Fatalf("first tree stopped %d times", stops[first])
	}
	if err := s.stop(); err != nil {
		t.Fatalf("second stop: %v", err)
	}
	if stops[first] != 1 || stops[second] != 1 {
		t.Fatalf("tree stop counts: first=%d second=%d", stops[first], stops[second])
	}
}

func runMCPProbeHelper(mode string) {
	if mode == "grandchild" {
		blockMCPProbe()
	}
	// The test process is the controlled helper and has no request context.
	cmd := exec.CommandContext(context.Background(), os.Args[0], probeTestArg) //nolint:gosec // re-executes this test binary
	cmd.Env = append(os.Environ(), probeHelperEnv+"=grandchild")
	testutil.MarkHelperProcess(cmd)
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if err := os.WriteFile(os.Getenv(probePIDEnv), []byte(strconv.Itoa(cmd.Process.Pid)), 0o600); err != nil { //nolint:gosec // test-owned temp path
		_ = cmd.Process.Kill()
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if bufio.NewScanner(os.Stdin).Scan() {
		fmt.Fprintln(os.Stdout, `{"jsonrpc":"2.0","id":1,"result":{}}`)
	}
	blockMCPProbe()
}

func blockMCPProbe() {
	for {
		time.Sleep(time.Hour)
	}
}

func cleanupMCPProbe(t *testing.T, pidFile string) {
	t.Helper()
	data, err := os.ReadFile(pidFile)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		t.Errorf("invalid cleanup PID %q", data)
		return
	}
	alive, err := probeProcessAlive(pid)
	if err != nil {
		t.Errorf("check cleanup PID %d: %v", pid, err)
		return
	}
	if !alive {
		return
	}
	p, err := os.FindProcess(pid)
	if err == nil {
		err = p.Kill()
		_ = p.Release()
	}
	if err != nil {
		t.Errorf("kill cleanup PID %d: %v", pid, err)
	}
}
