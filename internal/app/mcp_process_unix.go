//go:build unix

package app

import (
	"fmt"
	"os/exec"
	"syscall"
)

type mcpProcessTree struct{ pgid int }

func prepareMCPProcess(cmd *exec.Cmd, enabled bool) bool {
	if enabled {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	}
	return enabled
}

func setupMCPProcessTree(cmd *exec.Cmd, grouped bool) (*mcpProcessTree, error) {
	if !grouped {
		return nil, nil
	}
	return &mcpProcessTree{pgid: cmd.Process.Pid}, nil
}

func (tree *mcpProcessTree) stop(_ *exec.Cmd) error {
	if err := syscall.Kill(-tree.pgid, syscall.SIGKILL); err != nil {
		return fmt.Errorf("kill process group: %w", err)
	}
	return nil
}
