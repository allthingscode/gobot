//nolint:testpackage // Tests the injected timeout and OS lock.
package state

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testLockTimeout = 40 * time.Millisecond

func TestFileLock(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "vault")
	a, err := lockFileWithin(path, true, testLockTimeout)
	if err != nil {
		t.Fatal(err)
	}
	b, err := lockFileWithin(path, true, testLockTimeout)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockFileWithin(path, false, testLockTimeout); err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("expected timeout naming path, got %v", err)
	}
	b()
	a()
	a, err = lockFileWithin(path, false, testLockTimeout)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockFileWithin(path, true, testLockTimeout); err == nil {
		t.Fatal("exclusive lock did not exclude reader")
	}
	a()
	if _, err := os.Stat(path + ".lock"); err != nil {
		t.Fatal(err)
	}
}

func TestFileLockHungPeer(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "vault")
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	busy, err := tryFileLock(f, false)
	if err != nil || busy {
		t.Fatalf("peer lock: busy=%v err=%v", busy, err)
	}
	defer func() { _ = unlockFile(f) }()
	if _, err := lockFileWithin(path, false, testLockTimeout); err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("expected timeout naming path, got %v", err)
	}
}
