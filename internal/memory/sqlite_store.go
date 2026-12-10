package memory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/allthingscode/gobot/internal/logattr"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"modernc.org/sqlite"
)

const memoryDBFileName = "memory.db"
const maxRebuildFiles = 10_000

//nolint:gochecknoglobals // sync.Map for instance caching; thread-safe by design
var (
	msInstances sync.Map   // map[string]*MemoryStore; keyed by dbDir
	msMu        sync.Mutex // serializes new-instance creation
)

// GetMemoryStore returns a MemoryStore for the specified dbDir, creating it if
// necessary. Instances are cached so only one handle is open per directory.
// Mirrors the GetCheckpointManager pattern in internal/context.
func GetMemoryStore(dbDir string) (*MemoryStore, error) {
	if v, ok := msInstances.Load(dbDir); ok {
		return v.(*MemoryStore), nil
	}
	msMu.Lock()
	defer msMu.Unlock()
	// Double-check after acquiring the mutex.
	if v, ok := msInstances.Load(dbDir); ok {
		return v.(*MemoryStore), nil
	}
	store, err := NewMemoryStore(dbDir)
	if err != nil {
		return nil, err
	}
	msInstances.Store(dbDir, store)
	return store, nil
}

// MemoryStore is a SQLite FTS5-backed long-term memory index.
// It indexes agent responses by session key and supports full-text search.
//
// revive:disable:exported
type MemoryStore struct {
	db           *sql.DB
	rebuildLimit int
}

// NewMemoryStore opens (or creates) the memory database at
// dbDir/workspace/memory.db with WAL mode enabled.
// The caller is responsible for calling Close when done.
func NewMemoryStore(dbDir string) (*MemoryStore, error) {
	workspaceDir := filepath.Join(dbDir, "workspace")
	if err := os.MkdirAll(workspaceDir, 0o755); err != nil {
		return nil, fmt.Errorf("memory: mkdir: %w", err)
	}

	dbPath := filepath.Join(workspaceDir, memoryDBFileName)
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, fmt.Errorf("memory: open db: %w", err)
	}

	if _, err := db.ExecContext(context.Background(), "PRAGMA journal_mode=WAL"); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("memory: WAL mode: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := initMemorySchema(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("memory: schema: %w", err)
	}
	return &MemoryStore{db: db, rebuildLimit: maxRebuildFiles}, nil
}

func initMemorySchema(db *sql.DB) error {
	var version int
	if err := db.QueryRowContext(context.Background(), "PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("initMemorySchema: get version: %w", err)
	}
	if version == 0 {
		return migrateV0(db)
	}
	if version == 1 {
		return migrateV1toV2(db)
	}
	return nil
}

// migrateV0 handles a version-0 database: either a pre-namespace legacy schema (upgrades to V1
// and falls through to V2), or a truly fresh install (creates V2 directly).
func migrateV0(db *sql.DB) error {
	var name string
	err := db.QueryRowContext(context.Background(), "SELECT name FROM sqlite_master WHERE type='table' AND name='memory_fts'").Scan(&name)
	if err != nil {
		// No table exists — fresh install, create V2 schema directly.
		stmts := []string{
			`CREATE VIRTUAL TABLE IF NOT EXISTS memory_fts USING fts5(
				namespace UNINDEXED,
				content,
				timestamp UNINDEXED,
				importance UNINDEXED
			)`,
			`PRAGMA user_version = 2`,
		}
		for _, stmt := range stmts {
			if _, execErr := db.ExecContext(context.Background(), stmt); execErr != nil {
				return fmt.Errorf("initMemorySchema: create V2: %w", execErr)
			}
		}
		return nil
	}
	// Legacy table exists — migrate to V1 then fall through to V1→V2.
	migration := []string{
		`ALTER TABLE memory_fts RENAME TO memory_fts_old`,
		`CREATE VIRTUAL TABLE memory_fts USING fts5(
			namespace UNINDEXED,
			content,
			timestamp UNINDEXED
		)`,
		`INSERT INTO memory_fts(namespace, content, timestamp)
		 SELECT 'session:' || session_key, content, timestamp FROM memory_fts_old`,
		`DROP TABLE memory_fts_old`,
		`PRAGMA user_version = 1`,
	}
	for _, stmt := range migration {
		if _, execErr := db.ExecContext(context.Background(), stmt); execErr != nil {
			return fmt.Errorf("migration V0→V1: %s: %w", stmt, execErr)
		}
	}
	slog.Info("memory: schema migrated to V1 (namespaces)")
	return migrateV1toV2(db)
}

// migrateV1toV2 adds the importance column. FTS5 does not support ALTER TABLE ADD COLUMN,
// so we rename, recreate, copy existing rows with importance=3, and drop the old table.
func migrateV1toV2(db *sql.DB) error {
	migration := []string{
		`ALTER TABLE memory_fts RENAME TO memory_fts_v1`,
		`CREATE VIRTUAL TABLE memory_fts USING fts5(
			namespace UNINDEXED,
			content,
			timestamp UNINDEXED,
			importance UNINDEXED
		)`,
		`INSERT INTO memory_fts(namespace, content, timestamp, importance)
		 SELECT namespace, content, timestamp, 3 FROM memory_fts_v1`,
		`DROP TABLE memory_fts_v1`,
		`PRAGMA user_version = 2`,
	}
	for _, stmt := range migration {
		if _, err := db.ExecContext(context.Background(), stmt); err != nil {
			return fmt.Errorf("initMemorySchema: V1→V2: %s: %w", stmt, err)
		}
	}
	slog.Info("memory: schema migrated to V2 (importance scoring)")
	return nil
}

// IndexWithImportance adds content to the memory index with an importance score (1–5).
// Empty or whitespace-only content is silently ignored. importance is clamped to [1,5].
func (m *MemoryStore) IndexWithImportance(namespace, content string, importance int) error {
	if strings.TrimSpace(content) == "" {
		return nil
	}
	if importance < 1 || importance > 5 {
		importance = 3
	}
	ts := time.Now().UTC().Format(time.RFC3339)
	_, err := m.db.ExecContext(context.Background(),
		`INSERT INTO memory_fts(namespace, content, timestamp, importance) VALUES (?, ?, ?, ?)`,
		namespace, content, ts, importance,
	)
	if err != nil {
		return fmt.Errorf("memory: index: %w", err)
	}
	return nil
}

// Index adds content to the memory index with default importance (3).
// Empty or whitespace-only content is silently ignored.
func (m *MemoryStore) Index(namespace, content string) error {
	return m.IndexWithImportance(namespace, content, 3)
}

// Search performs a full-text search and returns up to limit results as
// []map[string]any with "namespace", "content", and "timestamp" keys.
// It searches both the provided session namespace and the "global" namespace.
// Compatible with FilterRAGResults and FormatRAGBlock.
//
// Returns empty success for empty queries, nonpositive limits, no matches, and known
// FTS5 parser errors. Operational and row errors return nil results with an error.
func (m *MemoryStore) Search(ctx context.Context, query, sessionKey string, limit int) ([]map[string]any, error) {
	ctx, span := otel.Tracer("gobot-memory").Start(ctx, "MemoryStore.Search",
		trace.WithAttributes(attribute.Int("memory.limit", limit)),
	)
	defer span.End()

	safe := sanitizeFTSQuery(query)
	if safe == "" || limit <= 0 {
		return nil, nil
	}

	sessionNamespace := "session:" + sessionKey
	rows, err := m.db.QueryContext(ctx,
		`SELECT namespace, content, timestamp
		 FROM memory_fts
		 WHERE memory_fts MATCH ? AND namespace IN (?, 'global')
		 ORDER BY rank
		 LIMIT ?`,
		safe, sessionNamespace, limit,
	)
	if err != nil {
		if isFTSQuerySyntaxError(err) {
			slog.Debug("memory: search query rejected (returning empty)", slog.String("reason", "fts_syntax"))
			return nil, nil
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, fmt.Errorf("memory: search query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var results []map[string]any
	seen := make(map[string]bool)
	for rows.Next() {
		var namespace, content, timestamp string
		if err := rows.Scan(&namespace, &content, &timestamp); err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			return nil, fmt.Errorf("memory: search scan: %w", err)
		}
		// Basic deduplication by content
		if seen[content] {
			continue
		}
		seen[content] = true

		results = append(results, map[string]any{
			"namespace": namespace,
			"content":   content,
			"timestamp": timestamp,
		})
	}
	if err := rows.Err(); err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, fmt.Errorf("memory: search scan: %w", err)
	}
	span.SetAttributes(attribute.Int("memory.results_count", len(results)))
	return results, nil
}

// Rebuild walks sessionDir and re-indexes every .md file it finds.
// Each file is indexed under a session namespace 'session:{filename}'.
// Does not clear existing entries — existing duplicates may accumulate; run a
// fresh database if a clean rebuild is required.
//
// Returns the count of files successfully indexed.
func (m *MemoryStore) Rebuild(sessionDir string) (int, error) {
	return m.rebuildWithReader(sessionDir, os.ReadFile)
}

func (m *MemoryStore) effectiveRebuildLimit() int {
	if m.rebuildLimit > 0 {
		return m.rebuildLimit
	}
	return maxRebuildFiles
}

func (m *MemoryStore) rebuildWithReader(sessionDir string, readFile func(string) ([]byte, error)) (int, error) {
	limit := m.effectiveRebuildLimit()
	count, skipped := 0, 0
	var failures []error
	recordFailure := func(err error) {
		skipped++
		if len(failures) < 10 {
			failures = append(failures, err)
		}
	}
	walkErr := filepath.WalkDir(sessionDir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("walk %s: %w", path, walkErr)
		}
		if d.IsDir() || !strings.HasSuffix(path, ".md") {
			return nil
		}
		if count >= limit {
			return fmt.Errorf("truncated at %d successfully indexed files: next source %s", limit, path)
		}
		data, err := readFile(path)
		if err != nil {
			recordFailure(fmt.Errorf("read %s: %w", path, err))
			return nil
		}
		namespace := "session:" + strings.TrimSuffix(filepath.Base(path), ".md")
		if err := m.Index(namespace, string(data)); err != nil {
			recordFailure(fmt.Errorf("index %s: %w", path, err))
			return nil
		}
		count++
		return nil
	})
	if walkErr != nil {
		failures = append(failures, walkErr)
	}
	if len(failures) > 0 {
		return count, fmt.Errorf("memory: Rebuild %s: indexed %d, skipped %d: %w", sessionDir, count, skipped, errors.Join(failures...))
	}
	return count, nil
}

// CleanupNamespace removes entries in the specified namespace older than the TTL.
// ttl should be a duration string like "2160h" (90 days).
// If namespace is empty, it cleans up ALL namespaces (legacy behavior).
// If ttl is empty or invalid, this is a no-op (returns nil).
// Returns the number of rows deleted.
func (m *MemoryStore) CleanupNamespace(namespace, ttl string) (int64, error) {
	if ttl == "" {
		return 0, nil
	}
	duration, err := time.ParseDuration(ttl)
	if err != nil {
		slog.Warn("memory: invalid TTL duration", slog.String("ttl", ttl), logattr.Err(err))
		return 0, nil
	}
	if duration <= 0 {
		return 0, nil
	}
	cutoff := time.Now().UTC().Add(-duration)

	var result sql.Result
	if namespace == "" {
		result, err = m.db.ExecContext(context.Background(),
			`DELETE FROM memory_fts WHERE timestamp < ?`,
			cutoff.Format(time.RFC3339),
		)
	} else {
		result, err = m.db.ExecContext(context.Background(),
			`DELETE FROM memory_fts WHERE namespace = ? AND timestamp < ?`,
			namespace, cutoff.Format(time.RFC3339),
		)
	}

	if err != nil {
		return 0, fmt.Errorf("memory: cleanup %s: %w", namespace, err)
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("memory: rows affected: %w", err)
	}
	if deleted > 0 {
		slog.Info("memory: cleanup removed expired entries", "namespace", namespace, "count", deleted, "ttl", ttl)
	}
	return deleted, nil
}

// CleanupExpired is a legacy wrapper for CleanupNamespace("") to maintain backward compatibility.
func (m *MemoryStore) CleanupExpired(ttl string) (int64, error) {
	return m.CleanupNamespace("", ttl)
}

// Close releases the database connection.
func (m *MemoryStore) Close() error {
	if err := m.db.Close(); err != nil {
		return fmt.Errorf("close db: %w", err)
	}
	return nil
}

// Stats returns the total count of memory entries.
func (m *MemoryStore) Stats() (int, error) {
	var count int
	err := m.db.QueryRowContext(context.Background(), "SELECT count(*) FROM memory_fts").Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("query memory count: %w", err)
	}
	return count, nil
}

// sanitizeFTSQuery removes FTS5 operator characters that could cause parse
// errors when a raw user message is passed as a search query.
func sanitizeFTSQuery(q string) string {
	r := strings.NewReplacer(
		`"`, ` `, `(`, ` `, `)`, ` `, `*`, ` `,
		`^`, ` `, `-`, ` `, `+`, ` `, `{`, ` `, `}`, ` `,
		`:`, ` `, `[`, ` `, `]`, ` `, `,`, ` `,
	)
	cleaned := strings.Join(strings.Fields(r.Replace(q)), " ")
	return cleaned
}

// isFTSQuerySyntaxError deliberately excludes schema and other SQL errors.
func isFTSQuerySyntaxError(err error) bool {
	var sqliteErr *sqlite.Error
	if !errors.As(err, &sqliteErr) || sqliteErr.Code() != 1 {
		return false
	}
	message := sqliteErr.Error()
	return strings.Contains(message, "fts5: syntax error near") ||
		strings.Contains(message, "unterminated string")
}
