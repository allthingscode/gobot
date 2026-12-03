//nolint:testpackage // Exercises transactional storage and deterministic worker steps.
package reminder

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWeeklyTimes(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name, first, zone, end string
		count                  int
		valid                  bool
	}{
		{"offset change", "2027-03-07T09:00:00", "America/Chicago", "", 2, true},
		{"later spring gap", "2027-03-07T02:30:00", "America/Chicago", "", 2, false},
		{"later autumn fold", "2027-10-31T01:30:00", "America/Chicago", "", 2, false},
		{"unknown zone", "2027-03-07T09:00:00", "Unknown/Zone", "", 2, false},
		{"end inclusive", "2027-01-08T09:00:00", "UTC", "2027-01-15", 0, true},
		{"end before", "2027-01-08T09:00:00", "UTC", "2027-01-07", 0, false},
		{"cap", "2027-01-08T09:00:00", "UTC", "", 53, false},
		{"end cap", "2027-01-08T09:00:00", "UTC", "2028-12-30", 0, false},
		{"past", "2026-12-31T09:00:00", "UTC", "", 1, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			times, err := weeklyTimes(tc.first, tc.zone, tc.count, tc.end, now)
			if (err == nil) != tc.valid {
				t.Fatalf("times=%v err=%v", times, err)
			}
			if tc.name == "offset change" {
				if times[0].Hour() != 9 || times[1].Hour() != 9 || times[1].Sub(times[0]) != 167*time.Hour {
					t.Fatalf("offset transition: %v", times)
				}
			}
		})
	}
}

func TestInvalidSeriesNeverPersists(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t, t.TempDir())
	owner := Owner{123, 17}
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name, first, zone, end string
		count                  int
	}{
		{"invalid date", "bad", "UTC", "", 1},
		{"ambiguous date", "2027-10-31T01:30:00", "America/Chicago", "", 2},
		{"two bounds", "2027-01-02T09:00:00", "UTC", "2027-02-01", 2},
		{"end before start", "2027-01-02T09:00:00", "UTC", "2027-01-01", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := s.CreateSeries(ctx, owner, 0, "text", tc.first, tc.zone, tc.count, tc.end, now); err == nil {
				t.Fatal("accepted invalid series")
			}
			items, err := s.ListSeries(ctx, owner)
			if err != nil || len(items) != 0 {
				t.Fatalf("invalid series persisted: %v, %v", items, err)
			}
		})
	}
}

func TestSeriesFinishRejectsInvalidAndStaleClaims(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t, t.TempDir())
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	owner := Owner{123, 17}
	if _, err := s.CreateSeries(ctx, owner, 0, "text", "2027-01-02T09:00:00", "UTC", 1, "", now); err != nil {
		t.Fatal(err)
	}
	now = now.Add(33 * time.Hour)
	claim, ok, err := s.Claim(ctx, now)
	if err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	for _, state := range []State{Pending, Cancelled, Skipped, State("invalid")} {
		if err := s.Finish(ctx, claim, state, "", now); err == nil {
			t.Errorf("accepted state %q", state)
		}
	}
	stale := claim
	stale.Attempts++
	if err := s.Finish(ctx, stale, Delivered, "", now); err == nil {
		t.Fatal("accepted stale claim")
	}
	items, err := s.ListSeries(ctx, owner)
	if err != nil || len(items) != 1 || !items[0].InFlight {
		t.Fatalf("claim changed: %v %v", items, err)
	}
	if err := s.Finish(ctx, claim, Delivered, "", now); err != nil {
		t.Fatal(err)
	}
}

func TestListSeriesFailsClosedOnOccurrenceScan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t, t.TempDir())
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	owner := Owner{123, 17}
	if _, err := s.CreateSeries(ctx, owner, 0, "text", "2027-01-02T09:00:00", "UTC", 1, "", now); err != nil {
		t.Fatal(err)
	}
	other, err := s.ListSeries(ctx, Owner{123, 18})
	if err != nil || len(other) != 0 {
		t.Fatalf("owner leak: %v %v", other, err)
	}
	execTestSQL(t, s, `UPDATE reminders SET due='invalid'`)
	items, err := s.ListSeries(ctx, owner)
	if err == nil || items != nil {
		t.Fatalf("returned partial list: %v %v", items, err)
	}
}

func TestListSeriesFailsClosedOnOccurrenceQuery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t, t.TempDir())
	owner := Owner{123, 17}
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := s.CreateSeries(ctx, owner, 0, "text", "2027-01-02T09:00:00", "UTC", 1, "", now); err != nil {
		t.Fatal(err)
	}
	execTestSQL(t, s, `DROP TABLE reminders`)
	items, err := s.ListSeries(ctx, owner)
	if err == nil || items != nil {
		t.Fatalf("returned partial list: %v %v", items, err)
	}
}

func TestSeriesDispatchRecoveryAndCancellation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	s := openTestStore(t, root)
	owner := Owner{123, 17}
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	series, err := s.CreateSeries(ctx, owner, 42, "text", "2027-01-02T09:00:00", "UTC", 4, "", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.CancelSeries(ctx, Owner{123, 18}, series.ID, now); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unauthorized cancel: %v", err)
	}
	now = time.Date(2027, 1, 17, 9, 0, 0, 0, time.UTC)
	r, ok, err := s.Claim(ctx, now)
	if err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	if r.SeriesID != series.ID {
		t.Fatalf("wrong series: %+v", r)
	}
	inFlight, err := s.CancelSeries(ctx, owner, series.ID, now)
	if err != nil || !inFlight {
		t.Fatalf("cancel in flight: %v %v", inFlight, err)
	}
	if err = s.Recover(ctx, now); err != nil {
		t.Fatal(err)
	}
	if _, ok, err = s.Claim(ctx, now.Add(14*24*time.Hour)); err != nil || ok {
		t.Fatalf("claim after cancellation: %v %v", ok, err)
	}
	items, err := s.ListSeries(ctx, owner)
	if err != nil || len(items) != 1 {
		t.Fatalf("list: %v %v", items, err)
	}
	counts := map[State]int{}
	for _, out := range items[0].Outcomes {
		counts[out.State]++
	}
	if counts[Skipped] != 2 || counts[Uncertain] != 1 || items[0].Next != nil {
		t.Fatalf("outcomes: %+v", items[0])
	}
}

func TestSeriesFailureDoesNotRetryAndRollback(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t, t.TempDir())
	owner := Owner{123, 17}
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	execTestSQL(t, s, `CREATE TRIGGER reject_second BEFORE INSERT ON reminders WHEN NEW.ordinal=2 BEGIN SELECT RAISE(ABORT,'injected'); END`)
	if _, err := s.CreateSeries(ctx, owner, 0, "text", "2027-01-02T09:00:00", "UTC", 2, "", now); err == nil {
		t.Fatal("expected rollback")
	}
	items, err := s.ListSeries(ctx, owner)
	if err != nil || len(items) != 0 {
		t.Fatalf("partial transaction: %v %v", items, err)
	}
	execTestSQL(t, s, `DROP TRIGGER reject_second`)
	_, err = s.CreateSeries(ctx, owner, 0, "text", "2027-01-02T09:00:00", "UTC", 1, "", now)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(33 * time.Hour)
	w := testWorker(s, &now)
	sends := 0
	w.Send = func(context.Context, Reminder) error { sends++; return errors.New("transient") }
	stepWorker(t, w, now, true)
	stepWorker(t, w, now.Add(time.Minute), false)
	items, err = s.ListSeries(ctx, owner)
	if err != nil || sends != 1 || len(items[0].Outcomes) != 1 || items[0].Outcomes[0].State != Uncertain {
		t.Fatalf("failure: %v %v sends=%d", items, err, sends)
	}
}

func TestSeriesMigrationPreservesOneTime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	dir := filepath.Join(root, "reminders")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "reminders.db"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.ExecContext(ctx, `CREATE TABLE reminders (id TEXT PRIMARY KEY,chat_id INTEGER NOT NULL,sender_id INTEGER NOT NULL,topic_id INTEGER NOT NULL,text TEXT NOT NULL,due TEXT NOT NULL,due_ms INTEGER NOT NULL,next_ms INTEGER NOT NULL,state TEXT NOT NULL CHECK(state IN ('pending','dispatching','delivered','cancelled','failed')),attempts INTEGER NOT NULL DEFAULT 0 CHECK(attempts BETWEEN 0 AND 3),finished_ms INTEGER,failure TEXT NOT NULL DEFAULT ''); INSERT INTO reminders(id,chat_id,sender_id,topic_id,text,due,due_ms,next_ms,state) VALUES ('old',123,17,42,'old','2027-01-02T09:00:00Z',1798880400000,1798880400000,'pending')`)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	s := openTestStore(t, root)
	rows, err := s.List(ctx, Owner{123, 17})
	if err != nil || len(rows) != 1 || rows[0].ID != "old" || rows[0].TopicID != 42 {
		t.Fatalf("migrated rows: %+v %v", rows, err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTestStore(t, root)
	rows, err = s.List(ctx, Owner{123, 17})
	if err != nil || len(rows) != 1 {
		t.Fatalf("reopen rows: %+v %v", rows, err)
	}
}

//nolint:gocognit // Exercises cancellation ordering and retention over one database lifetime.
func TestSeriesCancellationBeforeClaimAndRetention(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t, t.TempDir())
	owner := Owner{123, 17}
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	v, err := s.CreateSeries(ctx, owner, 0, "text", "2027-01-02T09:00:00", "UTC", 2, "", now)
	if err != nil {
		t.Fatal(err)
	}
	inFlight, err := s.CancelSeries(ctx, owner, v.ID, now)
	if err != nil || inFlight {
		t.Fatalf("cancel: %v %v", inFlight, err)
	}
	if _, ok, err := s.Claim(ctx, now.Add(14*24*time.Hour)); err != nil || ok {
		t.Fatalf("cancelled claim: %v %v", ok, err)
	}
	// An old terminal occurrence can expire without losing a later pending one.
	v, err = s.CreateSeries(ctx, owner, 0, "text", "2027-01-02T09:00:00", "UTC", 10, "", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.Claim(ctx, now.Add(58*time.Hour)); err != nil || ok {
		t.Fatalf("skip: %v %v", ok, err)
	}
	if err = s.Prune(ctx, now.Add(33*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	list, err := s.ListSeries(ctx, owner)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range list {
		if item.ID == v.ID {
			found = true
			if item.Next == nil || len(item.Outcomes) != 0 {
				t.Fatalf("live series retention: %+v", item)
			}
		}
	}
	if !found {
		t.Fatal("live series pruned")
	}
}

//nolint:gocognit // Models a crash after Telegram acceptance and before the outcome commit.
func TestSeriesAcceptedSendCrashRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	s := openTestStore(t, root)
	owner := Owner{123, 17}
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	series, err := s.CreateSeries(ctx, owner, 42, "text", "2027-01-02T09:00:00", "UTC", 3, "", now)
	if err != nil {
		t.Fatal(err)
	}
	now = time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
	r, ok, err := s.Claim(ctx, now)
	if err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	sends := 0
	w := testWorker(s, &now)
	w.Send = func(context.Context, Reminder) error { sends++; return nil }
	state, failure := w.deliver(ctx, r)
	if state != Delivered || failure != "" || sends != 1 {
		t.Fatalf("acceptance: %s %s sends=%d", state, failure, sends)
	}
	// Simulate process death before Finish, then reopen the same database.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = openTestStore(t, root)
	if err := s.Recover(ctx, now); err != nil {
		t.Fatal(err)
	}
	items, err := s.ListSeries(ctx, owner)
	if err != nil || len(items) != 1 || items[0].ID != series.ID || items[0].Next == nil || !items[0].Next.Equal(now.AddDate(0, 0, 7)) || len(items[0].Outcomes) != 1 || items[0].Outcomes[0].State != Uncertain {
		t.Fatalf("recovery lost future occurrence or outcome: %+v %v", items, err)
	}
	w = testWorker(s, &now)
	w.Send = func(context.Context, Reminder) error { sends++; return nil }
	stepWorker(t, w, now.Add(time.Minute), false)
	if sends != 1 {
		t.Fatalf("interrupted occurrence resent: %d", sends)
	}
	// The next two rows both survived reopening and remain claimable in order.
	for i := 1; i <= 2; i++ {
		due := now.AddDate(0, 0, 7*i)
		got, found, claimErr := s.Claim(ctx, due)
		if claimErr != nil || !found || got.SeriesID != series.ID || !got.Due.Equal(due) {
			t.Fatalf("future %d: %+v %v %v", i, got, found, claimErr)
		}
		if err := s.Finish(ctx, got, Delivered, "", due); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSeriesPermanentSendFailureVisible(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t, t.TempDir())
	owner := Owner{123, 17}
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	if _, err := s.CreateSeries(ctx, owner, 0, "text", "2027-01-02T09:00:00", "UTC", 1, "", now); err != nil {
		t.Fatal(err)
	}
	now = now.Add(33 * time.Hour)
	w := testWorker(s, &now)
	sends := 0
	w.Send = func(context.Context, Reminder) error { sends++; return errors.New("permanent") }
	w.Transient = func(error) bool { return false }
	stepWorker(t, w, now, true)
	stepWorker(t, w, now.Add(time.Minute), false)
	items, err := s.ListSeries(ctx, owner)
	if err != nil || sends != 1 || len(items) != 1 || len(items[0].Outcomes) != 1 || items[0].Outcomes[0].State != Failed {
		t.Fatalf("failed outcome: %+v %v sends=%d", items, err, sends)
	}
}

var errInjectedRows = errors.New("injected rows failure")

type seriesRowsConnector struct{ sets [2]*seriesTestRows }

func (c *seriesRowsConnector) Connect(context.Context) (driver.Conn, error) {
	return &seriesRowsConn{c: c}, nil
}
func (c *seriesRowsConnector) Driver() driver.Driver { return seriesRowsDriver{} }

type seriesRowsDriver struct{}

func (seriesRowsDriver) Open(string) (driver.Conn, error) { return nil, errors.New("unused") }

type seriesRowsConn struct{ c *seriesRowsConnector }

func (*seriesRowsConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (*seriesRowsConn) Close() error                        { return nil }
func (*seriesRowsConn) Begin() (driver.Tx, error)           { return nil, errors.New("unused") }
func (c *seriesRowsConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, "FROM reminder_series") {
		return c.c.sets[0], nil
	}
	return c.c.sets[1], nil
}

type seriesTestRows struct {
	values []driver.Value
	mode   string
	next   int
	closed bool
}

func (r *seriesTestRows) Columns() []string { return make([]string, len(r.values)) }
func (r *seriesTestRows) Close() error {
	r.closed = true
	if r.mode == "close" {
		return errInjectedRows
	}
	return nil
}
func (r *seriesTestRows) Next(dest []driver.Value) error {
	if r.next == 0 {
		r.next++
		copy(dest, r.values)
		return nil
	}
	if r.mode == "iteration" {
		return errInjectedRows
	}
	return io.EOF
}

func TestListSeriesResultSetFailures(t *testing.T) {
	t.Parallel()
	for _, target := range []int{0, 1} {
		for _, mode := range []string{"scan", "iteration", "close"} {
			t.Run([]string{"series", "occurrence"}[target]+"/"+mode, func(t *testing.T) {
				t.Parallel()
				checkSeriesResultFailure(t, target, mode)
			})
		}
	}
}

func checkSeriesResultFailure(t *testing.T, target int, mode string) {
	t.Helper()
	sets := [2]*seriesTestRows{
		{values: []driver.Value{"series", "UTC", int64(0), "active"}},
		{values: []driver.Value{"id", int64(123), int64(17), int64(0), "text", "2027-01-02T09:00:00Z", "pending", int64(0), int64(0), "", "series"}},
	}
	sets[target].mode = mode
	if mode == "scan" {
		sets[target].values[2] = "invalid integer"
	}
	db := sql.OpenDB(&seriesRowsConnector{sets: sets})
	t.Cleanup(func() { _ = db.Close() })
	items, err := (&Store{db: db}).ListSeries(context.Background(), Owner{123, 17})
	if err == nil || items != nil {
		t.Fatalf("items=%v err=%v", items, err)
	}
	if mode != "scan" && !errors.Is(err, errInjectedRows) {
		t.Fatalf("wrong error: %v", err)
	}
	if !sets[target].closed || (target == 1 && !sets[0].closed) {
		t.Fatalf("rows not closed: %+v", sets)
	}
}
