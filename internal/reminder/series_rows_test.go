//nolint:testpackage // Exercises database/sql result-set failures.
package reminder

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
)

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
