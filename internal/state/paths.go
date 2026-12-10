package state

import (
	"crypto/sha256"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

func reservedDevice(s string) bool {
	stem := strings.ToUpper(strings.SplitN(s, ".", 2)[0])
	if stem == "CON" || stem == "PRN" || stem == "AUX" || stem == "NUL" {
		return true
	}
	return len(stem) == 4 && (strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT")) && stem[3] >= '1' && stem[3] <= '9'
}

// Validate checks an ID before it is used as an on-disk name. Case-only IDs
// can alias on Windows. StateHook.OnWorkflowStart accepts caller-supplied IDs;
// no workflow ID generator is wired there to prevent case-only collisions.
func (id WorkflowID) Validate() error {
	s := string(id)
	if s == "" || len(s) > 128 || s == "." || s == ".." || strings.HasSuffix(s, ".") || reservedDevice(s) {
		return fmt.Errorf("invalid workflow ID %q", id)
	}
	for i := range len(s) {
		c := s[i]
		if !validWorkflowByte(c) {
			return fmt.Errorf("invalid workflow ID %q", id)
		}
	}
	return nil
}

func validWorkflowByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-'
}

// SessionPathComponent encodes a key for case-insensitive filesystems. Keys over
// 120 bytes use a collision-resistant SHA-256 suffix rather than strict injection.
func SessionPathComponent(key string) string {
	if key == "" {
		return "_empty"
	}
	var b strings.Builder
	for i := range len(key) {
		c := key[i]
		if safeSessionByte(c) && (i != 0 || !reservedDevice(key)) {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "_%02x", c)
		}
	}
	if b.Len() > 120 {
		sum := sha256.Sum256([]byte(key))
		return b.String()[:64] + fmt.Sprintf("_%x", sum)
	}
	return b.String()
}

func safeSessionByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-'
}

// SessionPathMigrator tracks collision warnings for one owner.
type SessionPathMigrator struct {
	mu       sync.Mutex
	reported map[string]bool
	lstat    func(string) (os.FileInfo, error)
	rename   func(string, string) error
	readDir  func(string) ([]os.DirEntry, error)
}

func containedLegacyComponent(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.HasSuffix(name, ".") && !strings.HasSuffix(name, " ") && !reservedDevice(name) && !filepath.IsAbs(name) && filepath.Clean(name) == name && !strings.ContainsAny(name, `/\:`)
}

// Migrate moves a contained legacy component when the new one is absent.
// A key literally equal to another key's legacy form (such as telegram_111
// and telegram:111) cannot be distinguished from that other key.
func (m *SessionPathMigrator) Migrate(dir, legacy, current string) error {
	if legacy == current || !containedLegacyComponent(legacy) {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	found, err := m.legacyEntryExists(dir, legacy)
	if err != nil || !found {
		return err
	}
	return m.moveLegacy(filepath.Join(dir, legacy), filepath.Join(dir, current))
}

func (m *SessionPathMigrator) legacyEntryExists(dir, legacy string) (bool, error) {
	readDir := m.readDir
	if readDir == nil {
		readDir = os.ReadDir
	}
	entries, err := readDir(dir)
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read legacy session directory: %w", err)
	}
	return hasExactEntry(entries, legacy), nil
}

func (m *SessionPathMigrator) moveLegacy(oldPath, newPath string) error {
	lstat := m.lstat
	if lstat == nil {
		lstat = os.Lstat
	}
	_, oldErr := lstat(oldPath)
	if os.IsNotExist(oldErr) {
		return nil
	}
	if oldErr != nil {
		return fmt.Errorf("stat legacy session path: %w", oldErr)
	}
	_, newErr := lstat(newPath)
	if newErr == nil {
		m.reportCollision(oldPath, newPath)
		return nil
	}
	if !os.IsNotExist(newErr) {
		return fmt.Errorf("stat session path: %w", newErr)
	}
	rename := m.rename
	if rename == nil {
		rename = os.Rename
	}
	if err := rename(oldPath, newPath); err != nil {
		if _, statErr := lstat(newPath); statErr == nil {
			return nil
		}
		return fmt.Errorf("migrate session path: %w", err)
	}
	return nil
}

func (m *SessionPathMigrator) reportCollision(oldPath, newPath string) {
	if m.reported[newPath] {
		return
	}
	slog.Warn("legacy session path retained", "legacy", oldPath, "current", newPath)
	if m.reported == nil {
		m.reported = make(map[string]bool)
	}
	m.reported[newPath] = true
}

func hasExactEntry(entries []os.DirEntry, name string) bool {
	for _, entry := range entries {
		if entry.Name() == name {
			return true
		}
	}
	return false
}
