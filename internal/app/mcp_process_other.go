//go:build !unix && !windows

package app

import "os/exec"

type mcpProcessTree struct{}

func prepareMCPProcess(_ *exec.Cmd, _ bool) bool { return false }

func setupMCPProcessTree(_ *exec.Cmd, _ bool) (*mcpProcessTree, error) { return nil, nil }

func (*mcpProcessTree) stop(_ *exec.Cmd) error { return nil }
