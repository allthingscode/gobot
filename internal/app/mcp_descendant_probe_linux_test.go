//nolint:testpackage // supports the private MCP lifecycle test
package app

import (
	"errors"
	"fmt"
	"syscall"
	"time"
)

func probeProcessAlive(pid int) (bool, error) {
	err := syscall.Kill(pid, 0)
	if errors.Is(err, syscall.ESRCH) {
		return false, nil
	}
	if errors.Is(err, syscall.EPERM) {
		return true, nil
	}
	return err == nil, err
}

func probeExitWaiter(pid int) (wait func() error, closeHandle func(), err error) {
	return func() error {
		deadline := time.Now().Add(10 * time.Second)
		for {
			alive, err := probeProcessAlive(pid)
			if err != nil {
				return err
			}
			if !alive {
				return nil
			}
			if time.Now().After(deadline) {
				return fmt.Errorf("process still exists after wait")
			}
			time.Sleep(25 * time.Millisecond) //timing:ok poll interval inside a 10s bounded wait for process exit; signal 0 has no blocking wait
		}
	}, func() {}, nil
}
