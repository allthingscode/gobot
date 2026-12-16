package testutil_test

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/allthingscode/gobot/internal/testutil"
)

func TestMain(m *testing.M) { os.Exit(testutil.RunHermeticTests(m)) }

func TestKilledHelperLeavesNoTempRoot(t *testing.T) {
	if os.Getenv("GOBOT_TEST_LEAK_PROBE") == "1" {
		fmt.Println("ready")
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		return
	}
	t.Parallel()
	tmp := t.TempDir()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestKilledHelperLeavesNoTempRoot$") //nolint:gosec // re-executes this test binary
	cmd.Env = append(os.Environ(), "GOBOT_TEST_LEAK_PROBE=1", "TMP="+tmp, "TEMP="+tmp, "TMPDIR="+tmp)
	testutil.MarkHelperProcess(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close() }()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "ready" {
		t.Fatalf("helper readiness: %q: %v", line, err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "gobot-tests-") {
			t.Errorf("helper leaked temp root: %s", entry.Name())
		}
	}
}
