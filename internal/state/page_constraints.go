package state

import (
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// PageConstraintSignal captures the latest extraction constraint classification for a session.
type PageConstraintSignal struct {
	SessionKey         string    `json:"session_key"`
	Classification     string    `json:"classification"`
	LastBlockingSignal string    `json:"last_blocking_signal"`
	ObservedAt         time.Time `json:"observed_at"`
}

// PageConstraintStore owns page-constraint migration state.
type PageConstraintStore struct {
	migrator SessionPathMigrator
}

// SavePageConstraintSignal persists the latest page-constraint classification for a session.
func (s *PageConstraintStore) SavePageConstraintSignal(storageRoot, sessionKey, classification, lastSignal string) error {
	if strings.TrimSpace(storageRoot) == "" {
		return fmt.Errorf("save page constraint: storage root is required")
	}
	if strings.TrimSpace(sessionKey) == "" {
		return fmt.Errorf("save page constraint: session key is required")
	}

	payload := PageConstraintSignal{
		SessionKey:         sessionKey,
		Classification:     strings.TrimSpace(classification),
		LastBlockingSignal: strings.TrimSpace(lastSignal),
		ObservedAt:         time.Now().UTC(),
	}

	dir := filepath.Join(storageRoot, "state", "page_constraints")
	// Legacy slash and backslash collisions cannot be disambiguated.
	legacy := strings.NewReplacer("/", "_", "\\", "_", ":", "_", " ", "_").Replace(sessionKey) + ".json"
	current := SessionPathComponent(sessionKey) + ".json"
	if err := s.migrator.Migrate(dir, legacy, current); err != nil {
		return fmt.Errorf("migrate page constraint: %w", err)
	}
	path := filepath.Join(dir, current)
	if err := WriteFileJSON(path, payload, 0o600); err != nil {
		return fmt.Errorf("save page constraint: %w", err)
	}
	return nil
}
