package state

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const defaultLockTimeout = 10 * time.Second

//nolint:gochecknoglobals // Process-wide per-path mutex registry; Windows byte-range locks are per-handle, so in-process callers must serialize here.
var pathLocks sync.Map

// LockFile acquires a cross-process lock for path. The returned function releases it.
func LockFile(path string, shared bool) (func(), error) {
	return lockFileWithin(path, shared, defaultLockTimeout)
}

func lockFileWithin(path string, shared bool, timeout time.Duration) (func(), error) {
	path, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("resolve lock path: %w", err)
	}
	value, _ := pathLocks.LoadOrStore(path, &sync.RWMutex{})
	mu := value.(*sync.RWMutex)
	deadline := time.Now().Add(timeout)
	if err := acquireLocal(mu, shared, deadline, path); err != nil {
		return nil, err
	}
	release := func() {
		if shared {
			mu.RUnlock()
		} else {
			mu.Unlock()
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		release()
		return nil, fmt.Errorf("create lock directory: %w", err)
	}
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		release()
		return nil, fmt.Errorf("open lock for %s: %w", path, err)
	}
	if err := acquireOS(f, shared, deadline, path); err != nil {
		_ = f.Close()
		release()
		return nil, err
	}
	return func() { _ = unlockFile(f); _ = f.Close(); release() }, nil
}

func acquireLocal(mu *sync.RWMutex, shared bool, deadline time.Time, path string) error {
	for {
		acquired := false
		if shared {
			acquired = mu.TryRLock()
		} else {
			acquired = mu.TryLock()
		}
		if acquired {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for lock on %s", path)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func acquireOS(f *os.File, shared bool, deadline time.Time, path string) error {
	for {
		busy, err := tryFileLock(f, shared)
		if err != nil {
			return fmt.Errorf("lock %s: %w", path, err)
		}
		if !busy {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("timed out waiting for lock on %s", path)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
