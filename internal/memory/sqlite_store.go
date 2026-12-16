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
const legacyMemoryTable = "memory_fts_old"
const versionOneMemoryTable = "memory_fts_v1"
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
	return migrateMemorySchema(db, executeMigrationStatement)
}

// executeMigrationStatement is passed explicitly so tests can inject failures at
// every statement boundary without affecting other stores or goroutines.
func executeMigrationStatement(tx *sql.Tx, stmt string) error {
	if _, err := tx.ExecContext(context.Background(), stmt); err != nil {
		return fmt.Errorf("execute migration statement: %w", err)
	}
	return nil
}

func migrateMemorySchema(db *sql.DB, execute func(*sql.Tx, string) error) error {
	for {
		version, err := migrateMemoryStep(db, execute)
		if err != nil {
			return fmt.Errorf("memory migration: %w", err)
		}
		if version != 0 {
			return nil
		}
	}
}

func migrateMemoryStep(db *sql.DB, execute func(*sql.Tx, string) error) (int, error) {
	ctx := context.Background()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var version int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return 0, fmt.Errorf("get version: %w", err)
	}
	version, recovered, err := recoverStrandedMemory(tx, version, execute)
	if err != nil {
		return 0, err
	}
	stmts, err := memoryMigrationStatements(tx, version)
	if err != nil {
		return 0, err
	}
	if err := executeMemoryMigration(tx, version, stmts, execute); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit version %d migration: %w", version, err)
	}
	if recovered >= 0 {
		slog.Warn("memory: recovered stranded facts", slog.Int("count", recovered))
	}
	if version == 0 && len(stmts) == 5 {
		return 0, nil // Legacy V0 has advanced to V1; run the next migration.
	}
	return 1, nil
}

func executeMemoryMigration(tx *sql.Tx, version int, stmts []string, execute func(*sql.Tx, string) error) error {
	for _, stmt := range stmts {
		if err := execute(tx, stmt); err != nil {
			return fmt.Errorf("version %d migration: %w", version, err)
		}
	}
	return nil
}

func recoverStrandedMemory(tx *sql.Tx, version int, execute func(*sql.Tx, string) error) (resultVersion, countRecovered int, resultErr error) {
	recovered := -1
	for _, old := range []string{legacyMemoryTable, versionOneMemoryTable} {
		nextVersion, count, err := recoverStrandedTable(tx, old, version, execute)
		if err != nil {
			return 0, 0, err
		}
		version = nextVersion
		if count >= 0 {
			if recovered < 0 {
				recovered = 0
			}
			recovered += count
		}
	}
	return version, recovered, nil
}

func recoverStrandedTable(tx *sql.Tx, old string, version int, execute func(*sql.Tx, string) error) (resultVersion, countRecovered int, resultErr error) {
	exists, err := memoryTableExists(tx, old)
	if err != nil || !exists {
		return version, -1, err
	}
	current, err := memoryTableExists(tx, "memory_fts")
	if err != nil {
		return 0, 0, err
	}
	if current {
		return mergeIntoCurrentMemory(tx, old, version, execute)
	}
	if !strandedVersionMatches(old, version) {
		return 0, 0, fmt.Errorf("stranded memory table %s at version %d; preserving existing tables", old, version)
	}
	if err := execute(tx, "ALTER TABLE "+old+" RENAME TO memory_fts"); err != nil {
		return 0, 0, fmt.Errorf("restore stranded table %s: %w", old, err)
	}
	return version, -1, nil
}

func mergeIntoCurrentMemory(tx *sql.Tx, old string, version int, execute func(*sql.Tx, string) error) (resultVersion, countRecovered int, resultErr error) {
	if old == legacyMemoryTable && version == 0 {
		v1, err := isVersionOneMemoryShape(tx)
		if err != nil {
			return 0, 0, err
		}
		if v1 {
			count, err := mergeLegacyIntoVersionOne(tx, execute)
			if err != nil {
				return 0, 0, err
			}
			return 1, count, nil
		}
	}
	count, err := mergeStrandedMemory(tx, old, execute)
	if err != nil {
		return 0, 0, err
	}
	return 2, count, nil
}

func isVersionOneMemoryShape(tx *sql.Tx) (bool, error) {
	var total, expected int
	err := tx.QueryRowContext(context.Background(), `SELECT count(*),
		count(*) FILTER (WHERE name IN ('namespace', 'content', 'timestamp'))
		FROM pragma_table_info('memory_fts')`).Scan(&total, &expected)
	if err != nil {
		return false, fmt.Errorf("inspect current memory schema: %w", err)
	}
	return total == 3 && expected == 3, nil
}

func mergeLegacyIntoVersionOne(tx *sql.Tx, execute func(*sql.Tx, string) error) (int, error) {
	stmt := `INSERT INTO memory_fts(namespace, content, timestamp)
		SELECT DISTINCT source.ns, source.content, source.timestamp
		FROM (SELECT 'session:' || session_key AS ns, content, timestamp FROM memory_fts_old) AS source
		WHERE NOT EXISTS (SELECT 1 FROM memory_fts AS current
			WHERE current.namespace IS source.ns AND current.content IS source.content
			AND current.timestamp IS source.timestamp)`
	if err := execute(tx, stmt); err != nil {
		return 0, fmt.Errorf("merge stranded table %s: %w", legacyMemoryTable, err)
	}
	var count int
	if err := tx.QueryRowContext(context.Background(), `SELECT changes()`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count recovered rows from %s: %w", legacyMemoryTable, err)
	}
	for _, stmt := range []string{"DROP TABLE memory_fts_old", "PRAGMA user_version = 1"} {
		if err := execute(tx, stmt); err != nil {
			return 0, fmt.Errorf("finish recovery of %s: %w", legacyMemoryTable, err)
		}
	}
	return count, nil
}

func strandedVersionMatches(old string, version int) bool {
	return (old != legacyMemoryTable || version == 0) && (old != versionOneMemoryTable || version == 1)
}

// The pre-v2 schemas have no importance column. Identity is therefore the
// migrated namespace, content and timestamp; an existing importance is retained.
func mergeStrandedMemory(tx *sql.Tx, old string, execute func(*sql.Tx, string) error) (int, error) {
	var hasImportance int
	if err := tx.QueryRowContext(context.Background(),
		`SELECT count(*) FROM pragma_table_info('memory_fts') WHERE name = 'importance'`).Scan(&hasImportance); err != nil {
		return 0, fmt.Errorf("inspect current memory schema: %w", err)
	}
	if hasImportance != 1 {
		return 0, fmt.Errorf("stranded memory table %s beside non-v2 schema", old)
	}
	namespace := "namespace"
	if old == legacyMemoryTable {
		namespace = "'session:' || session_key"
	}
	copySQL := `INSERT INTO memory_fts(namespace, content, timestamp, importance)
		SELECT DISTINCT source.ns, source.content, source.timestamp, 3
		FROM (SELECT ` + namespace + ` AS ns, content, timestamp FROM ` + old + `) AS source
		WHERE NOT EXISTS (SELECT 1 FROM memory_fts AS current
			WHERE current.namespace IS source.ns AND current.content IS source.content
			AND current.timestamp IS source.timestamp)`
	if err := execute(tx, copySQL); err != nil {
		return 0, fmt.Errorf("merge stranded table %s: %w", old, err)
	}
	var count int
	if err := tx.QueryRowContext(context.Background(), `SELECT changes()`).Scan(&count); err != nil {
		return 0, fmt.Errorf("count recovered rows from %s: %w", old, err)
	}
	for _, stmt := range []string{"DROP TABLE " + old, "PRAGMA user_version = 2"} {
		if err := execute(tx, stmt); err != nil {
			return 0, fmt.Errorf("finish recovery of %s: %w", old, err)
		}
	}
	return count, nil
}

func memoryTableExists(tx *sql.Tx, name string) (bool, error) {
	var count int
	if err := tx.QueryRowContext(context.Background(),
		"SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", name).Scan(&count); err != nil {
		return false, fmt.Errorf("check memory table %s: %w", name, err)
	}
	return count != 0, nil
}

func memoryMigrationStatements(tx *sql.Tx, version int) ([]string, error) {
	if version == 1 {
		return []string{
			`ALTER TABLE memory_fts RENAME TO memory_fts_v1`,
			`CREATE VIRTUAL TABLE memory_fts USING fts5(namespace UNINDEXED, content, timestamp UNINDEXED, importance UNINDEXED)`,
			`INSERT INTO memory_fts(namespace, content, timestamp, importance) SELECT namespace, content, timestamp, 3 FROM memory_fts_v1`,
			`DROP TABLE memory_fts_v1`,
			`PRAGMA user_version = 2`,
		}, nil
	}
	if version != 0 {
		return nil, nil
	}
	exists, err := memoryTableExists(tx, "memory_fts")
	if err != nil {
		return nil, err
	}
	if !exists {
		return []string{
			`CREATE VIRTUAL TABLE memory_fts USING fts5(namespace UNINDEXED, content, timestamp UNINDEXED, importance UNINDEXED)`,
			`PRAGMA user_version = 2`,
		}, nil
	}
	return []string{
		`ALTER TABLE memory_fts RENAME TO memory_fts_old`,
		`CREATE VIRTUAL TABLE memory_fts USING fts5(namespace UNINDEXED, content, timestamp UNINDEXED)`,
		`INSERT INTO memory_fts(namespace, content, timestamp) SELECT 'session:' || session_key, content, timestamp FROM memory_fts_old`,
		`DROP TABLE memory_fts_old`,
		`PRAGMA user_version = 1`,
	}, nil
}

// IndexWithImportance adds content to the memory index with an importance score (1-5).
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
// Does not clear existing entries; existing duplicates may accumulate; run a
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
