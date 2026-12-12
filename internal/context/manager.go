package context

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/allthingscode/gobot/internal/logattr"
)

// maxCheckpointsPerThread bounds checkpoints.db growth (C-335). Only the latest
// snapshot is ever read (see LoadLatest), so superseded iterations are pruned on
// save; the surplus over 1 is retained purely as recovery/debug headroom.
const maxCheckpointsPerThread = 10

// ThreadSnapshot is the return type for LoadLatest.
type ThreadSnapshot struct {
	Iteration int                // The sequential iteration number of this snapshot.
	Messages  []StrategicMessage // The full message history up to this point.
	Model     string             // The model used when the thread was created.
	Metadata  map[string]any     // Arbitrary key-value metadata.
}

// ResumableThread is one entry in the ListResumable result.
type ResumableThread struct {
	ThreadID        string // Unique identifier for the thread.
	Model           string // Model associated with the thread.
	UpdatedAt       string // Timestamp of the last update (RFC3339).
	LatestIteration int    // The highest iteration number recorded for this thread.
}

// CheckpointManager manages SQLite-based durability for gobot
// agent loop. It mirrors checkpoint_logic.py's CheckpointManager class.
// Obtain an instance via GetCheckpointManager — do not construct directly.
type CheckpointManager struct {
	db *sql.DB
}

//nolint:gochecknoglobals // Non-mutable: sync.Mutex protects map, used only for instance tracking
var (
	cmInstances = make(map[string]*CheckpointManager)
	cmMu        sync.Mutex
)

// resetCheckpointManagerInstances clears the cached instances. Used only for testing.
func resetCheckpointManagerInstances() {
	cmMu.Lock()
	defer cmMu.Unlock()
	for _, mgr := range cmInstances {
		_ = mgr.db.Close()
	}
	cmInstances = make(map[string]*CheckpointManager)
}

// ResetCheckpointManagerInstancesForTest is a public wrapper for resetCheckpointManagerInstances,
// intended for use in tests in other packages to ensure clean state and closed DB handles.
func ResetCheckpointManagerInstancesForTest() {
	resetCheckpointManagerInstances()
}

// EvictCheckpointManagerForTest closes and removes the single cached instance
// for dbDir, if present. Unlike resetCheckpointManagerInstances it touches only
// this one path, so tests that each use a unique temp StorageRoot can release
// their own handle without disturbing others' — safe under t.Parallel. Used only
// for testing.
func EvictCheckpointManagerForTest(dbDir string) error {
	cmMu.Lock()
	defer cmMu.Unlock()
	if mgr, ok := cmInstances[dbDir]; ok {
		err := mgr.db.Close()
		delete(cmInstances, dbDir)
		if err != nil {
			return fmt.Errorf("close checkpoint db %s: %w", dbDir, err)
		}
	}
	return nil
}

// CachedCheckpointManagerCountForTest reports how many checkpoint-manager handles
// are currently cached. Tests use it to assert none were leaked. Used only for
// testing.
func CachedCheckpointManagerCountForTest() int {
	cmMu.Lock()
	defer cmMu.Unlock()
	return len(cmInstances)
}

// GetCheckpointManager returns a CheckpointManager for the specified dbDir.
// It caches instances to ensure only one handle is open per directory.
func GetCheckpointManager(dbDir string) (*CheckpointManager, error) {
	cmMu.Lock()
	defer cmMu.Unlock()

	if mgr, ok := cmInstances[dbDir]; ok {
		return mgr, nil
	}

	db, err := openDB(dbDir)
	if err != nil {
		return nil, err
	}
	if err := initSchema(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	// Reclaim space left behind by checkpoint pruning in databases created
	// before retention was bounded (C-335). Gated on freelist size, so a
	// freshly created or already-compact database skips the VACUUM entirely.
	if err := reclaimIfBloated(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	mgr := &CheckpointManager{db: db}
	cmInstances[dbDir] = mgr
	return mgr, nil
}

// CreateThread initialises a new durable thread, replacing any existing row
// with the same thread_id (mirrors Python's INSERT OR REPLACE).
func (m *CheckpointManager) CreateThread(ctx context.Context, threadID, model string, metadata map[string]any) error {
	if metadata == nil {
		metadata = map[string]any{}
	}
	metaJSON, err := json.Marshal(metadata)
	if err != nil {
		return fmt.Errorf("CreateThread: marshal metadata: %w", err)
	}
	_, err = m.db.ExecContext(
		ctx,
		`INSERT OR REPLACE INTO threads (thread_id, model, status, metadata, updated_at)
		 VALUES (?, ?, 'active', ?, CURRENT_TIMESTAMP)`,
		threadID, model, string(metaJSON),
	)
	if err != nil {
		return fmt.Errorf("CreateThread: exec: %w", err)
	}
	return nil
}

// SaveSnapshot atomically persists the agent state for a given iteration.
// Messages are validated by round-tripping through JSON before being stored.
// Returns (false, error) if validation fails.
func (m *CheckpointManager) SaveSnapshot(ctx context.Context, threadID string, iteration int, messages []StrategicMessage) (bool, error) {
	stateJSON, err := json.Marshal(messages)
	if err != nil {
		var preview string
		if len(messages) > 0 && messages[0].Content != nil {
			preview = truncate(messages[0].Content.String(), 200)
		}
		slog.Warn("context: SaveSnapshot skipped — message failed validation (marshal)",
			logattr.SessionKey(threadID),
			logattr.Err(err),
			slog.String("preview", preview))
		return false, fmt.Errorf("SaveSnapshot: marshal messages: %w", err)
	}
	// Validate round-trip.
	var check []StrategicMessage
	if err := json.Unmarshal(stateJSON, &check); err != nil {
		slog.Warn("context: SaveSnapshot skipped — message failed validation (unmarshal)",
			logattr.SessionKey(threadID),
			logattr.Err(err),
			slog.String("preview", truncate(string(stateJSON), 200)))
		return false, fmt.Errorf("SaveSnapshot: validate round-trip: %w", err)
	}

	sum := sha256.Sum256(stateJSON)
	checksum := hex.EncodeToString(sum[:])

	tx, err := m.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("SaveSnapshot: begin tx: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck // Rollback is a no-op if tx is committed

	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO checkpoints (thread_id, iteration, state, checksum) VALUES (?, ?, ?, ?)`,
		threadID, iteration, string(stateJSON), checksum,
	); err != nil {
		return false, fmt.Errorf("SaveSnapshot: insert checkpoint: %w", err)
	}
	// Bound retention (C-335): LoadLatest only ever reads the newest row, so
	// keep just the last maxCheckpointsPerThread iterations per thread. Pruning
	// in the same transaction as the insert caps the row count after every save
	// and rolls back with it on failure. The kept set uses the identical
	// ordering LoadLatest reads by, so the latest snapshot is never deleted.
	if _, err := tx.ExecContext(
		ctx,
		`DELETE FROM checkpoints
		 WHERE thread_id = ?
		   AND checkpoint_id NOT IN (
		     SELECT checkpoint_id FROM checkpoints
		     WHERE thread_id = ?
		     ORDER BY iteration DESC, checkpoint_id DESC
		     LIMIT ?
		   )`,
		threadID, threadID, maxCheckpointsPerThread,
	); err != nil {
		return false, fmt.Errorf("SaveSnapshot: prune checkpoints: %w", err)
	}
	if _, err := tx.ExecContext(
		ctx,
		`UPDATE threads SET updated_at = CURRENT_TIMESTAMP WHERE thread_id = ?`,
		threadID,
	); err != nil {
		return false, fmt.Errorf("SaveSnapshot: update thread: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("SaveSnapshot: commit: %w", err)
	}
	return true, nil
}

func (m *CheckpointManager) parseMetadata(metaJSON string) map[string]any {
	var metadata map[string]any
	if metaJSON != "" {
		if err := json.Unmarshal([]byte(metaJSON), &metadata); err != nil {
			return map[string]any{}
		}
	} else {
		metadata = map[string]any{}
	}
	return metadata
}

func (m *CheckpointManager) isCompleted(ctx context.Context, threadID string) bool {
	var status string
	err := m.db.QueryRowContext(ctx, `SELECT status FROM threads WHERE thread_id = ?`, threadID).Scan(&status)
	return err == nil && status == "completed"
}

func (m *CheckpointManager) LoadLatest(ctx context.Context, threadID string) (*ThreadSnapshot, error) {
	if m.isCompleted(ctx, threadID) {
		return nil, nil
	}

	row := m.db.QueryRowContext(
		ctx,
		`SELECT iteration, state, checksum FROM checkpoints
		 WHERE thread_id = ?
		 ORDER BY iteration DESC, checkpoint_id DESC
		 LIMIT 1`,
		threadID,
	)

	var iteration int
	var stateJSON string
	var checksumNS sql.NullString
	if err := row.Scan(&iteration, &stateJSON, &checksumNS); err != nil {
		if err == sql.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("LoadLatest: scan checkpoint: %w", err)
	}

	if checksumNS.Valid && checksumNS.String != "" {
		computedSum := sha256.Sum256([]byte(stateJSON))
		computed := hex.EncodeToString(computedSum[:])
		if computed != checksumNS.String {
			return nil, fmt.Errorf("LoadLatest: checksum mismatch for thread %s (stored %s, computed %s)", threadID, checksumNS.String, computed)
		}
	}

	var messages []StrategicMessage
	if err := json.Unmarshal([]byte(stateJSON), &messages); err != nil {
		return nil, fmt.Errorf("LoadLatest: unmarshal state: %w", err)
	}

	trow := m.db.QueryRowContext(
		ctx,
		`SELECT model, metadata FROM threads WHERE thread_id = ?`, threadID,
	)
	var model, metaJSON string
	if err := trow.Scan(&model, &metaJSON); err != nil && err != sql.ErrNoRows {
		return nil, fmt.Errorf("LoadLatest: scan thread: %w", err)
	}

	return &ThreadSnapshot{
		Iteration: iteration,
		Messages:  messages,
		Model:     model,
		Metadata:  m.parseMetadata(metaJSON),
	}, nil
}

// CompleteThread marks a thread as completed, preventing further resumes.
func (m *CheckpointManager) CompleteThread(ctx context.Context, threadID string) error {
	_, err := m.db.ExecContext(
		ctx,
		`UPDATE threads SET status = 'completed', updated_at = CURRENT_TIMESTAMP
                 WHERE thread_id = ?`,
		threadID,
	)
	if err != nil {
		return fmt.Errorf("CompleteThread: exec: %w", err)
	}
	return nil
}

// DB returns the underlying *sql.DB so callers can share the connection for
// additional tables (e.g. PairingStore) without opening a second handle.
func (m *CheckpointManager) DB() *sql.DB {
	return m.db
}

// UpdateSessionTokens updates the estimated_tokens and last_compacted_at for a
// thread. Called by the agent after each turn to maintain per-session budgets.
func (m *CheckpointManager) UpdateSessionTokens(ctx context.Context, threadID string, tokens int, compactedAt *time.Time) error {
	var compactArg interface{}
	if compactedAt != nil {
		compactArg = compactedAt.Format(time.RFC3339)
	}
	_, err := m.db.ExecContext(
		ctx,
		`UPDATE threads SET estimated_tokens = ?, last_compacted_at = ? WHERE thread_id = ?`,
		tokens, compactArg, threadID,
	)
	if err != nil {
		return fmt.Errorf("UpdateSessionTokens: exec: %w", err)
	}
	return nil
}

// GetSessionTokens reads estimated_tokens and last_compacted_at for a thread.
func (m *CheckpointManager) GetSessionTokens(ctx context.Context, threadID string) (tokens int, compactedAt *time.Time, err error) {
	row := m.db.QueryRowContext(
		ctx,
		`SELECT estimated_tokens, last_compacted_at FROM threads WHERE thread_id = ?`,
		threadID,
	)
	var tokensNull sql.NullInt64
	var compactNull sql.NullString
	if err := row.Scan(&tokensNull, &compactNull); err != nil {
		if err == sql.ErrNoRows {
			return 0, nil, nil
		}
		return 0, nil, fmt.Errorf("GetSessionTokens: scan: %w", err)
	}
	if tokensNull.Valid {
		tokens = int(tokensNull.Int64)
	}
	if compactNull.Valid && compactNull.String != "" {
		t, err := time.Parse(time.RFC3339, compactNull.String)
		if err != nil {
			// Fallback to old format if needed
			t, err = time.Parse("2006-01-02 15:04:05", compactNull.String)
		}
		if err == nil {
			compactedAt = &t
		}
	}
	return tokens, compactedAt, nil
}

// GetHITLApproval retrieves the status of a HITL request.
func (m *CheckpointManager) GetHITLApproval(ctx context.Context, reqID string) (string, error) {
	var status string
	err := m.db.QueryRowContext(ctx, `SELECT status FROM hitl_approvals WHERE request_id = ?`, reqID).Scan(&status)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("GetHITLApproval: %w", err)
	}
	return status, nil
}

// SaveHITLApproval inserts or updates a HITL request status.
func (m *CheckpointManager) SaveHITLApproval(ctx context.Context, reqID, sessionKey, toolName string, args map[string]any, status string) error {
	argBytes, err := json.Marshal(args)
	if err != nil {
		return fmt.Errorf("SaveHITLApproval: marshal args: %w", err)
	}

	var decidedAt interface{}
	if status == "approved" || status == "rejected" {
		decidedAt = time.Now().Format("2006-01-02 15:04:05")
	}

	_, err = m.db.ExecContext(ctx, `
		INSERT INTO hitl_approvals (request_id, session_key, tool_name, args, status, created_at, decided_at)
		VALUES (?, ?, ?, ?, ?, CURRENT_TIMESTAMP, ?)
		ON CONFLICT(request_id) DO UPDATE SET
			status = excluded.status,
			decided_at = COALESCE(excluded.decided_at, decided_at)
		WHERE excluded.status NOT IN ('sending', 'pending')
			OR hitl_approvals.status NOT IN ('approved', 'rejected')
	`, reqID, sessionKey, toolName, string(argBytes), status, decidedAt)
	if err != nil {
		return fmt.Errorf("SaveHITLApproval: %w", err)
	}
	return nil
}

// ListResumable returns all active threads that have at least one checkpoint,
// ordered by most-recently-updated first.
func (m *CheckpointManager) ListResumable(ctx context.Context) ([]ResumableThread, error) {
	rows, err := m.db.QueryContext(ctx, `
		SELECT t.thread_id, t.model, t.updated_at, MAX(c.iteration) AS latest_iteration
		FROM threads t
		JOIN checkpoints c ON t.thread_id = c.thread_id
		WHERE t.status != 'completed'
		GROUP BY t.thread_id
		ORDER BY t.updated_at DESC
	`)
	if err != nil {
		return nil, fmt.Errorf("ListResumable: query: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var result []ResumableThread
	for rows.Next() {
		var r ResumableThread
		if err := rows.Scan(&r.ThreadID, &r.Model, &r.UpdatedAt, &r.LatestIteration); err != nil {
			return nil, fmt.Errorf("ListResumable: scan: %w", err)
		}
		result = append(result, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("ListResumable: final iteration: %w", err)
	}
	return result, nil
}

func truncate(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n]) + "..."
}
