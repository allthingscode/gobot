//nolint:testpackage // Migration fault injection requires package-internal access.
package memory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInterruptedLegacyMigrationPreservesMemory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "workspace")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`CREATE VIRTUAL TABLE memory_fts USING fts5(session_key UNINDEXED, content, timestamp UNINDEXED)`,
		`INSERT INTO memory_fts VALUES('s', 'irreplaceable marker', '2026-01-01')`,
		`ALTER TABLE memory_fts RENAME TO memory_fts_old`,
	} {
		if _, err := db.ExecContext(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := NewMemoryStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	rows, err := store.Search(context.Background(), "irreplaceable", "s", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("interrupted migration returned %d results, want 1", len(rows))
	}
}

func TestMigrationRollsBackEveryStatement(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name  string
		setup []string
		steps int
	}{
		{"fresh", nil, 2},
		{"legacy", []string{
			`CREATE VIRTUAL TABLE memory_fts USING fts5(session_key UNINDEXED, content, timestamp UNINDEXED)`,
			`INSERT INTO memory_fts VALUES('s', 'durable marker', '2026-01-01')`,
		}, 5},
		{"version1", []string{
			`CREATE VIRTUAL TABLE memory_fts USING fts5(namespace UNINDEXED, content, timestamp UNINDEXED)`,
			`INSERT INTO memory_fts VALUES('session:s', 'durable marker', '2026-01-01')`,
			`PRAGMA user_version = 1`,
		}, 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for boundary := 0; boundary <= tc.steps; boundary++ {
				t.Run(fmt.Sprint(boundary), func(t *testing.T) {
					t.Parallel()
					checkMigrationRollback(t, tc.setup, boundary)
				})
			}
		})
	}
}

func checkMigrationRollback(t *testing.T, setup []string, boundary int) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, stmt := range setup {
		if _, err := db.ExecContext(context.Background(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	before := memorySnapshot(t, db)
	injected := errors.New("injected migration failure")
	_, err = migrateMemoryStep(db, failAtMigrationBoundary(boundary, injected))
	if !errors.Is(err, injected) {
		t.Fatalf("migration error = %v, want injected failure", err)
	}
	if after := memorySnapshot(t, db); after != before {
		t.Fatalf("rollback changed schema or data: before %q, after %q", before, after)
	}
	if err := initMemorySchema(db); err != nil {
		t.Fatalf("retry migration: %v", err)
	}
	if len(setup) > 0 {
		var count int
		if err := db.QueryRowContext(context.Background(), `SELECT count(*) FROM memory_fts WHERE content = 'durable marker'`).Scan(&count); err != nil || count != 1 {
			t.Fatalf("retry lost marker: count=%d error=%v", count, err)
		}
	}
}

func failAtMigrationBoundary(boundary int, injected error) func(*sql.Tx, string) error {
	steps := 0
	return func(tx *sql.Tx, stmt string) error {
		if steps == boundary {
			return injected
		}
		steps++
		if err := executeMigrationStatement(tx, stmt); err != nil {
			return fmt.Errorf("execute: %w", err)
		}
		if steps == boundary {
			return injected
		}
		return nil
	}
}

func memorySnapshot(t *testing.T, db *sql.DB) string {
	t.Helper()
	var version int
	if err := db.QueryRowContext(context.Background(), "PRAGMA user_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(context.Background(), `SELECT name, sql FROM sqlite_master ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var schema strings.Builder
	for rows.Next() {
		var name, definition string
		if err := rows.Scan(&name, &definition); err != nil {
			t.Fatal(err)
		}
		_, _ = fmt.Fprintf(&schema, "%s:%s;", name, definition)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	var content string
	if strings.Contains(schema.String(), "memory_fts:") {
		if err := db.QueryRowContext(context.Background(), `SELECT coalesce(group_concat(content), '') FROM memory_fts`).Scan(&content); err != nil {
			t.Fatal(err)
		}
	}
	return fmt.Sprintf("%d:%s:%s", version, schema.String(), content)
}

func TestUnmergeableStrandedTablesArePreserved(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, old, create, insert, query string
		version                          int
	}{
		{"legacy", "memory_fts_old", `CREATE TABLE memory_fts_old(content TEXT)`, `INSERT INTO memory_fts_old VALUES('old evidence')`, `SELECT content FROM memory_fts_old`, 0},
		{"version1", "memory_fts_v1", `CREATE TABLE memory_fts_v1(content TEXT)`, `INSERT INTO memory_fts_v1 VALUES('old evidence')`, `SELECT content FROM memory_fts_v1`, 1},
		{"stamped", "memory_fts_old", `CREATE TABLE memory_fts_old(content TEXT)`, `INSERT INTO memory_fts_old VALUES('old evidence')`, `SELECT content FROM memory_fts_old`, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkUnmergeableStrandedTable(t, tc)
		})
	}
}

func checkUnmergeableStrandedTable(t *testing.T, tc struct {
	name, old, create, insert, query string
	version                          int
}) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, stmt := range []string{
		`CREATE TABLE memory_fts(content TEXT)`,
		`INSERT INTO memory_fts VALUES('current')`,
		tc.create,
		tc.insert,
		fmt.Sprintf("PRAGMA user_version = %d", tc.version),
	} {
		if _, err := db.ExecContext(context.Background(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := initMemorySchema(db); err == nil || !strings.Contains(err.Error(), tc.old) {
		t.Fatalf("expected error naming stranded table %s, got %v", tc.old, err)
	}
	var content string
	if err := db.QueryRowContext(context.Background(), tc.query).Scan(&content); err != nil || content != "old evidence" {
		t.Fatalf("stranded evidence: %q, %v", content, err)
	}
}

func TestInterruptedVersionOneMigrationRecoversMemory(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "workspace")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "memory.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE VIRTUAL TABLE memory_fts USING fts5(namespace UNINDEXED, content, timestamp UNINDEXED)`,
		`INSERT INTO memory_fts VALUES('session:s', 'irreplaceable marker', '2026-01-01')`,
		`PRAGMA user_version = 1`,
		`ALTER TABLE memory_fts RENAME TO memory_fts_v1`,
	} {
		if _, err := db.ExecContext(context.Background(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := NewMemoryStore(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	rows, err := store.Search(context.Background(), "irreplaceable", "s", 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("recovered results = %v, error = %v", rows, err)
	}
}

func strandedFixture(t *testing.T, old string) string {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "workspace")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, memoryDBFileName))
	if err != nil {
		t.Fatal(err)
	}
	statements := []string{
		`CREATE VIRTUAL TABLE memory_fts USING fts5(namespace UNINDEXED, content, timestamp UNINDEXED, importance UNINDEXED)`,
		`INSERT INTO memory_fts VALUES('session:s', 'newer fact', '2026-02-01', 4)`,
		`INSERT INTO memory_fts VALUES('session:s', 'shared fact', '2026-01-01', 5)`,
		`PRAGMA user_version = 2`,
	}
	if old == legacyMemoryTable {
		statements = append(statements,
			`CREATE VIRTUAL TABLE memory_fts_old USING fts5(session_key UNINDEXED, content, timestamp UNINDEXED)`,
			`INSERT INTO memory_fts_old VALUES('s', 'older fact', '2026-01-01'), ('s', 'shared fact', '2026-01-01')`)
	} else {
		statements = append(statements,
			`CREATE VIRTUAL TABLE memory_fts_v1 USING fts5(namespace UNINDEXED, content, timestamp UNINDEXED)`,
			`INSERT INTO memory_fts_v1 VALUES('session:s', 'older fact', '2026-01-01'), ('session:s', 'shared fact', '2026-01-01')`)
	}
	for _, stmt := range statements {
		if _, err := db.ExecContext(context.Background(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestStrandedMergeUsesFullTriple(t *testing.T) {
	t.Parallel()
	for _, old := range []string{legacyMemoryTable, versionOneMemoryTable} {
		t.Run(old, func(t *testing.T) {
			t.Parallel()
			root := strandedFixture(t, old)
			db, err := sql.Open("sqlite", filepath.Join(root, "workspace", memoryDBFileName))
			if err != nil {
				t.Fatal(err)
			}
			insert := map[string]string{
				legacyMemoryTable:     `INSERT INTO memory_fts_old VALUES (?, ?, ?)`,
				versionOneMemoryTable: `INSERT INTO memory_fts_v1 VALUES (?, ?, ?)`,
			}[old]
			if _, err := db.ExecContext(context.Background(), insert,
				map[string]string{legacyMemoryTable: "s", versionOneMemoryTable: "session:s"}[old], "shared fact", "2026-01-02"); err != nil {
				t.Fatal(err)
			}
			if err := initMemorySchema(db); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			checkSharedFactTimestamps(t, db)
		})
	}
}

func checkSharedFactTimestamps(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, timestamp := range []string{"2026-01-01", "2026-01-02"} {
		var count int
		err := db.QueryRowContext(context.Background(), `SELECT count(*) FROM memory_fts WHERE namespace = 'session:s' AND content = 'shared fact' AND timestamp = ?`, timestamp).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("shared fact at %s: count = %d, error = %v", timestamp, count, err)
		}
	}
}

func TestStampedStrandedMemoryRecovery(t *testing.T) {
	t.Parallel()
	for _, old := range []string{legacyMemoryTable, versionOneMemoryTable} {
		t.Run(old, func(t *testing.T) {
			t.Parallel()
			checkStampedStrandedMemoryRecovery(t, old)
		})
	}
}

func checkStampedStrandedMemoryRecovery(t *testing.T, old string) {
	t.Helper()
	root := strandedFixture(t, old)
	for attempt := 0; attempt < 2; attempt++ {
		store, err := NewMemoryStore(root)
		if err != nil {
			t.Fatal(err)
		}
		checkRecoveredSearches(t, store)
		count, err := store.Stats()
		if err != nil || count != 3 {
			t.Fatalf("fact count = %d, error = %v", count, err)
		}
		var importance int
		if err := store.db.QueryRowContext(context.Background(), `SELECT importance FROM memory_fts WHERE content = 'shared fact'`).Scan(&importance); err != nil || importance != 5 {
			t.Fatalf("shared importance = %d, error = %v", importance, err)
		}
		var exists int
		if err := store.db.QueryRowContext(context.Background(), `SELECT count(*) FROM sqlite_master WHERE name = ?`, old).Scan(&exists); err != nil || exists != 0 {
			t.Fatalf("leftover table count = %d, error = %v", exists, err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func checkRecoveredSearches(t *testing.T, store *MemoryStore) {
	t.Helper()
	for _, term := range []string{"older", "newer", "shared"} {
		rows, err := store.Search(context.Background(), term, "s", 10)
		if err != nil || len(rows) != 1 {
			t.Fatalf("search %s: %v, %v", term, rows, err)
		}
	}
}

func TestStrandedMergeRollsBack(t *testing.T) {
	t.Parallel()
	for _, old := range []string{legacyMemoryTable, versionOneMemoryTable} {
		t.Run(old, func(t *testing.T) {
			t.Parallel()
			checkStrandedMergeRollback(t, old)
		})
	}
}

func checkStrandedMergeRollback(t *testing.T, old string) {
	t.Helper()
	root := strandedFixture(t, old)
	db, err := sql.Open("sqlite", filepath.Join(root, "workspace", memoryDBFileName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	before := memorySnapshot(t, db)
	injected := errors.New("injected recovery failure")
	_, err = migrateMemoryStep(db, func(tx *sql.Tx, stmt string) error {
		if err := executeMigrationStatement(tx, stmt); err != nil {
			return fmt.Errorf("execute recovery: %w", err)
		}
		if strings.HasPrefix(stmt, "DROP TABLE") {
			return injected
		}
		return nil
	})
	if !errors.Is(err, injected) {
		t.Fatalf("recovery error = %v", err)
	}
	if after := memorySnapshot(t, db); after != before {
		t.Fatalf("recovery rollback changed database: before %q, after %q", before, after)
	}
	var count int
	if err := db.QueryRowContext(context.Background(), "SELECT count(*) FROM "+old).Scan(&count); err != nil || count != 2 {
		t.Fatalf("leftover count = %d, error = %v", count, err)
	}
}

func TestStrandedMemoryWithUnstampedV2Schema(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		old     string
		version int
	}{{legacyMemoryTable, 0}, {versionOneMemoryTable, 1}} {
		t.Run(tc.old, func(t *testing.T) {
			t.Parallel()
			checkStrandedMemoryWithUnstampedV2Schema(t, tc)
		})
	}
}

func checkStrandedMemoryWithUnstampedV2Schema(t *testing.T, tc struct {
	old     string
	version int
}) {
	t.Helper()
	root := strandedFixture(t, tc.old)
	db, err := sql.Open("sqlite", filepath.Join(root, "workspace", memoryDBFileName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(context.Background(), fmt.Sprintf("PRAGMA user_version = %d", tc.version)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := NewMemoryStore(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	var version int
	if err := store.db.QueryRowContext(context.Background(), "PRAGMA user_version").Scan(&version); err != nil || version != 2 {
		t.Fatalf("version = %d, error = %v", version, err)
	}
	count, err := store.Stats()
	if err != nil || count != 3 {
		t.Fatalf("fact count = %d, error = %v", count, err)
	}
}

func legacyBesideVersionOneFixture(t *testing.T, overlap bool) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), memoryDBFileName))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	stmts := []string{
		`CREATE VIRTUAL TABLE memory_fts USING fts5(session_key UNINDEXED, content, timestamp UNINDEXED)`,
		`INSERT INTO memory_fts VALUES('s', 'shared', '2026-01-01'), ('t', 'older', '2026-01-02')`,
		`ALTER TABLE memory_fts RENAME TO memory_fts_old`,
		`CREATE VIRTUAL TABLE memory_fts USING fts5(namespace UNINDEXED, content, timestamp UNINDEXED)`,
		`PRAGMA user_version = 0`,
	}
	if overlap {
		stmts = append(stmts, `INSERT INTO memory_fts VALUES('session:s', 'shared', '2026-01-01'), ('global', 'newer', '2026-01-03')`)
	}
	for _, stmt := range stmts {
		if _, err := db.ExecContext(context.Background(), stmt); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func TestLegacyStrandedBesideVersionOne(t *testing.T) {
	t.Parallel()
	for _, overlap := range []bool{false, true} {
		t.Run(fmt.Sprintf("overlap_%t", overlap), func(t *testing.T) {
			t.Parallel()
			db := legacyBesideVersionOneFixture(t, overlap)
			if err := initMemorySchema(db); err != nil {
				t.Fatal(err)
			}
			checkLegacyVersionOneRecovery(t, db, overlap)
		})
	}
}

func checkLegacyVersionOneRecovery(t *testing.T, db *sql.DB, overlap bool) {
	t.Helper()
	facts := [][3]string{{"session:s", "shared", "2026-01-01"}, {"session:t", "older", "2026-01-02"}}
	if overlap {
		facts = append(facts, [3]string{"global", "newer", "2026-01-03"})
	}
	for _, fact := range facts {
		var count int
		err := db.QueryRowContext(context.Background(), `SELECT count(*) FROM memory_fts WHERE namespace IS ? AND content IS ? AND timestamp IS ?`, fact[0], fact[1], fact[2]).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("fact %v: count = %d, error = %v", fact, count, err)
		}
	}
	var version, importance, old, total int
	for _, query := range []struct {
		sql string
		out *int
	}{
		{"PRAGMA user_version", &version},
		{`SELECT count(*) FROM pragma_table_info('memory_fts') WHERE name = 'importance'`, &importance},
		{`SELECT count(*) FROM sqlite_master WHERE name = 'memory_fts_old'`, &old},
		{`SELECT count(*) FROM memory_fts`, &total},
	} {
		if err := db.QueryRowContext(context.Background(), query.sql).Scan(query.out); err != nil {
			t.Fatal(err)
		}
	}
	if version != 2 || importance != 1 || old != 0 || total != len(facts) {
		t.Fatalf("version=%d importance=%d old=%d total=%d", version, importance, old, total)
	}
}

func TestLegacyBesideVersionOneRecoveryRollsBack(t *testing.T) {
	t.Parallel()
	for _, boundary := range []int{2, 3} {
		t.Run(fmt.Sprint(boundary), func(t *testing.T) {
			t.Parallel()
			db := legacyBesideVersionOneFixture(t, true)
			before := memorySnapshot(t, db)
			injected := errors.New("injected recovery failure")
			err := migrateMemorySchema(db, failAtMigrationBoundary(boundary, injected))
			if !errors.Is(err, injected) {
				t.Fatalf("recovery error = %v", err)
			}
			if after := memorySnapshot(t, db); after != before {
				t.Fatalf("rollback changed database: before %q, after %q", before, after)
			}
			var count int
			err = db.QueryRowContext(context.Background(), `SELECT count(*) FROM memory_fts_old WHERE (session_key = 's' AND content = 'shared' AND timestamp = '2026-01-01') OR (session_key = 't' AND content = 'older' AND timestamp = '2026-01-02')`).Scan(&count)
			if err != nil || count != 2 {
				t.Fatalf("old facts = %d, error = %v", count, err)
			}
			err = db.QueryRowContext(context.Background(), `SELECT count(*) FROM memory_fts WHERE (namespace = 'session:s' AND content = 'shared' AND timestamp = '2026-01-01') OR (namespace = 'global' AND content = 'newer' AND timestamp = '2026-01-03')`).Scan(&count)
			if err != nil || count != 2 {
				t.Fatalf("current facts = %d, error = %v", count, err)
			}
		})
	}
}
