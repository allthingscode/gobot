package app

import (
	"fmt"
	"os/exec"
	"unsafe"

	"golang.org/x/sys/windows"
)

type mcpProcessTree struct {
	job windows.Handle
}

func prepareMCPProcess(_ *exec.Cmd, _ bool) bool { return false }

func setupMCPProcessTree(cmd *exec.Cmd, _ bool) (*mcpProcessTree, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, fmt.Errorf("create job: %w", err)
	}
	if err := assignMCPJob(job, cmd.Process.Pid); err != nil {
		_ = windows.CloseHandle(job)
		return nil, err
	}
	return &mcpProcessTree{job: job}, nil
}

func assignMCPJob(job windows.Handle, pid int) error {
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	if err != nil {
		return fmt.Errorf("set job limits: %w", err)
	}
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(pid)) //nolint:gosec // PID comes from a started process
	if err != nil {
		return fmt.Errorf("open process for job: %w", err)
	}
	defer func() { _ = windows.CloseHandle(process) }()
	if err := windows.AssignProcessToJobObject(job, process); err != nil {
		return fmt.Errorf("assign process to job: %w", err)
	}
	return nil
}

func (tree *mcpProcessTree) stop(_ *exec.Cmd) error {
	if err := windows.CloseHandle(tree.job); err != nil {
		return fmt.Errorf("close job: %w", err)
	}
	return nil
}
