package reminder

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"
)

// Series is an owner-bound finite weekly schedule and its retained outcomes.
type Series struct {
	ID       string     `json:"id"`
	Zone     string     `json:"zone"`
	TopicID  int64      `json:"topic_id"`
	State    string     `json:"state"`
	Next     *time.Time `json:"next,omitempty"`
	Outcomes []Reminder `json:"outcomes"`
	InFlight bool       `json:"in_flight"`
}

// migrateSeries rebuilds the old table because SQLite cannot extend its state CHECK.
func (s *Store) migrateSeries(ctx context.Context) error {
	var exists int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM pragma_table_info('reminders') WHERE name='series_id'`).Scan(&exists); err != nil {
		return fmt.Errorf("reminder inspect migration: %w", err)
	}
	if exists != 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("reminder migration transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, `
CREATE TABLE reminder_series (id TEXT PRIMARY KEY, chat_id INTEGER NOT NULL, sender_id INTEGER NOT NULL, topic_id INTEGER NOT NULL, text TEXT NOT NULL, zone TEXT NOT NULL, state TEXT NOT NULL);
ALTER TABLE reminders RENAME TO reminders_old;
CREATE TABLE reminders (id TEXT PRIMARY KEY, chat_id INTEGER NOT NULL, sender_id INTEGER NOT NULL, topic_id INTEGER NOT NULL, text TEXT NOT NULL, due TEXT NOT NULL, due_ms INTEGER NOT NULL, next_ms INTEGER NOT NULL, state TEXT NOT NULL CHECK(state IN ('pending','dispatching','delivered','cancelled','failed','skipped','uncertain')), attempts INTEGER NOT NULL DEFAULT 0 CHECK(attempts BETWEEN 0 AND 3), finished_ms INTEGER, failure TEXT NOT NULL DEFAULT '', series_id TEXT, ordinal INTEGER, UNIQUE(series_id,ordinal));
INSERT INTO reminders (id,chat_id,sender_id,topic_id,text,due,due_ms,next_ms,state,attempts,finished_ms,failure) SELECT id,chat_id,sender_id,topic_id,text,due,due_ms,next_ms,state,attempts,finished_ms,failure FROM reminders_old;
DROP TABLE reminders_old;
CREATE INDEX reminders_due ON reminders(state,next_ms);
CREATE INDEX reminders_owner ON reminders(chat_id,sender_id);
CREATE INDEX reminders_finished ON reminders(finished_ms);`)
	if err != nil {
		return fmt.Errorf("reminder migrate series: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("reminder commit migration: %w", err)
	}
	return nil
}

// weeklyTimes resolves every local occurrence before any database write.
func weeklyTimes(first, zone string, count int, end string, now time.Time) ([]time.Time, error) {
	loc, err := time.LoadLocation(zone)
	if err != nil || zone == "" || zone == "Local" {
		return nil, errors.New("reminder: valid available IANA time zone required")
	}
	wall, err := time.Parse("2006-01-02T15:04:05", first)
	if err != nil {
		return nil, fmt.Errorf("reminder: invalid local time (use YYYY-MM-DDTHH:MM:SS): %w", err)
	}
	endDate, err := validateSeriesBounds(count, end)
	if err != nil {
		return nil, err
	}
	return generateWeeklyTimes(wall, loc, count, end, endDate, now)
}

// CreateSeries commits all occurrences atomically.
func (s *Store) CreateSeries(ctx context.Context, owner Owner, topic int64, text, first, zone string, count int, end string, now time.Time) (Series, error) {
	times, err := weeklyTimes(first, zone, count, end, now)
	if err != nil {
		return Series{}, err
	}
	if err := validateCreate(owner, topic, text, times[0], now); err != nil {
		return Series{}, err
	}
	series := Series{ID: rand.Text(), Zone: zone, TopicID: topic, State: "active", Next: &times[0], Outcomes: []Reminder{}}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Series{}, fmt.Errorf("series create transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err = tx.ExecContext(ctx, `INSERT INTO reminder_series(id,chat_id,sender_id,topic_id,text,zone,state) VALUES(?,?,?,?,?,?,?)`, series.ID, owner.ChatID, owner.SenderID, topic, text, zone, series.State); err != nil {
		return Series{}, fmt.Errorf("series insert: %w", err)
	}
	for i, due := range times {
		ms := due.UnixMilli()
		_, err = tx.ExecContext(ctx, `INSERT INTO reminders(id,chat_id,sender_id,topic_id,text,due,due_ms,next_ms,state,series_id,ordinal) VALUES(?,?,?,?,?,?,?,?,?,?,?)`, rand.Text(), owner.ChatID, owner.SenderID, topic, text, due.Format(time.RFC3339Nano), ms, ms, Pending, series.ID, i+1)
		if err != nil {
			return Series{}, fmt.Errorf("series insert occurrence: %w", err)
		}
	}
	if err = tx.Commit(); err != nil {
		return Series{}, fmt.Errorf("series commit: %w", err)
	}
	return series, nil
}

// CancelSeries serializes with claim and returns whether a send is in flight.
func (s *Store) CancelSeries(ctx context.Context, owner Owner, id string, now time.Time) (bool, error) {
	if err := owner.Validate(); err != nil {
		return false, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("series cancel transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	result, err := tx.ExecContext(ctx, `UPDATE reminder_series SET state='cancelled' WHERE id=? AND chat_id=? AND sender_id=?`, id, owner.ChatID, owner.SenderID)
	if err != nil {
		return false, fmt.Errorf("series cancel: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("series cancel affected: %w", err)
	}
	if n == 0 {
		return false, ErrNotFound
	}
	if _, err = tx.ExecContext(ctx, `UPDATE reminders SET state='cancelled',finished_ms=? WHERE series_id=? AND state='pending'`, now.UnixMilli(), id); err != nil {
		return false, fmt.Errorf("series cancel occurrences: %w", err)
	}
	var inFlight bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM reminders WHERE series_id=? AND state='dispatching')`, id).Scan(&inFlight); err != nil {
		return false, fmt.Errorf("series cancel in-flight: %w", err)
	}
	if err = tx.Commit(); err != nil {
		return false, fmt.Errorf("series cancel commit: %w", err)
	}
	return inFlight, nil
}

// ListSeries lists schedules with their next pending occurrence and retained outcomes.
func (s *Store) ListSeries(ctx context.Context, owner Owner) ([]Series, error) {
	if err := owner.Validate(); err != nil {
		return nil, err
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,zone,topic_id,state FROM reminder_series WHERE chat_id=? AND sender_id=? ORDER BY id`, owner.ChatID, owner.SenderID)
	if err != nil {
		return nil, fmt.Errorf("series list: %w", err)
	}
	list := []Series{}
	for rows.Next() {
		var v Series
		if err = rows.Scan(&v.ID, &v.Zone, &v.TopicID, &v.State); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("series scan: %w", err)
		}
		v.Outcomes = []Reminder{}
		list = append(list, v)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return nil, fmt.Errorf("series rows: %w", err)
	}
	for i := range list {
		if err := s.enrichSeries(ctx, &list[i]); err != nil {
			return nil, err
		}
	}
	return list, nil
}

func resolveWeeklyTime(w time.Time, loc *time.Location) (time.Time, error) {
	// Collect the offsets surrounding the local date, then independently verify each candidate.
	offsets := map[int]bool{}
	for d := -72; d <= 72; d++ {
		_, off := w.Add(time.Duration(d) * time.Hour).In(loc).Zone()
		offsets[off] = true
	}
	var resolved time.Time
	matches := 0
	for off := range offsets {
		candidate := w.Add(-time.Duration(off) * time.Second).In(loc)
		if candidate.Format("2006-01-02T15:04:05") == w.Format("2006-01-02T15:04:05") {
			resolved = candidate
			matches++
		}
	}
	if matches != 1 {
		return time.Time{}, errors.New("reminder: a weekly local time is ambiguous or nonexistent")
	}
	return resolved, nil
}

func (s *Store) enrichSeries(ctx context.Context, item *Series) error {
	rows, err := s.db.QueryContext(ctx, `SELECT `+reminderColumns+` FROM reminders WHERE series_id=? ORDER BY due_ms,id`, item.ID)
	if err != nil {
		return fmt.Errorf("series occurrences: %w", err)
	}
	for rows.Next() {
		r, e := scanReminder(rows)
		if e != nil {
			_ = rows.Close()
			return e
		}
		addSeriesOccurrence(item, r)
	}
	err = rows.Err()
	_ = rows.Close()
	if err != nil {
		return fmt.Errorf("series occurrence rows: %w", err)
	}
	if item.State == "active" && item.Next == nil && !item.InFlight {
		item.State = "completed"
	}
	return nil
}

func validateSeriesBounds(count int, end string) (time.Time, error) {
	if (count == 0) == (end == "") || count < 0 || count > 52 {
		return time.Time{}, errors.New("reminder: specify count 1..52 or an inclusive end date")
	}
	var endDate time.Time
	var err error
	if end != "" {
		endDate, err = time.Parse("2006-01-02", end)
		if err != nil {
			return time.Time{}, fmt.Errorf("reminder: invalid end date: %w", err)
		}
	}
	return endDate, nil
}

func addSeriesOccurrence(item *Series, r Reminder) {
	if r.State == Pending && item.Next == nil {
		d := r.Due
		item.Next = &d
	}
	if r.State == Dispatching {
		item.InFlight = true
	}
	if r.State == Skipped || r.State == Failed || r.State == Uncertain {
		item.Outcomes = append(item.Outcomes, r)
	}
}

func generateWeeklyTimes(wall time.Time, loc *time.Location, count int, end string, endDate, now time.Time) ([]time.Time, error) {
	times := make([]time.Time, 0, 52)
	for i := 0; i < 53; i++ {
		w := wall.AddDate(0, 0, 7*i)
		if pastSeriesBounds(w, i, count, end, endDate) {
			break
		}
		if i == 52 {
			return nil, errors.New("reminder: series exceeds 52 occurrences")
		}
		resolved, err := resolveWeeklyTime(w, loc)
		if err != nil {
			return nil, err
		}
		if i == 0 && !resolved.After(now) {
			return nil, errors.New("reminder: first occurrence must be in the future")
		}
		times = append(times, resolved)
	}
	if len(times) == 0 {
		return nil, errors.New("reminder: end date precedes first occurrence")
	}
	return times, nil
}

func pastSeriesBounds(w time.Time, i, count int, end string, endDate time.Time) bool {
	return (end != "" && w.Format("2006-01-02") > endDate.Format("2006-01-02")) || (count > 0 && i >= count)
}
