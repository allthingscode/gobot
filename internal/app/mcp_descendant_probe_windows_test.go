//nolint:testpackage // supports the private MCP lifecycle test
package app

import (
	"errors"
	"fmt"

	"golang.org/x/sys/windows"
)

func probeProcessAlive(pid int) (bool, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid)) //nolint:gosec // test PID from a started process
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("open process: %w", err)
	}
	defer func() { _ = windows.CloseHandle(h) }()
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false, fmt.Errorf("get process exit code: %w", err)
	}
	return code == 259, nil // STILL_ACTIVE
}

func probeExitWaiter(pid int) (wait func() error, closeHandle func(), err error) {
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid)) //nolint:gosec // test PID from a started process
	if err != nil {
		return nil, nil, fmt.Errorf("open process: %w", err)
	}
	wait = func() error {
		result, err := windows.WaitForSingleObject(h, 10000)
		if err != nil {
			return fmt.Errorf("wait for process: %w", err)
		}
		if result != windows.WAIT_OBJECT_0 {
			return fmt.Errorf("wait returned %d", result)
		}
		return nil
	}
	return wait, func() { _ = windows.CloseHandle(h) }, nil
}
