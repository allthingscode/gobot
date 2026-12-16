//go:build unix

package state

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func tryFileLock(f *os.File, shared bool) (bool, error) {
	mode := unix.LOCK_EX
	if shared {
		mode = unix.LOCK_SH
	}
	err := unix.Flock(int(f.Fd()), mode|unix.LOCK_NB) //nolint:gosec // G115: file descriptors fit in int on unix
	if errors.Is(err, unix.EWOULDBLOCK) {
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("lock file: %w", err)
	}
	return false, nil
}

func unlockFile(f *os.File) error {
	if err := unix.Flock(int(f.Fd()), unix.LOCK_UN); err != nil { //nolint:gosec // G115: file descriptors fit in int on unix
		return fmt.Errorf("unlock file: %w", err)
	}
	return nil
}
