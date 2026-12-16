//nolint:testpackage // exercises unexported injected write path.
package memory

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

func TestJournalInitializationPreservesEarlierAppend(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	path := DailyJournalPath(root, now)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("expected missing: %v", err)
	}
	if err := writeJournalEntry(root, "durable marker", now, os.MkdirAll, openJournalFile); err != nil {
		t.Fatal(err)
	}
	if err := initializeJournal(path, now); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "durable marker") {
		t.Fatalf("concurrent append erased: %q", data)
	}
}

var errJournalClose = errors.New("injected close failure")

type closeFailureJournalFile struct{}

func (closeFailureJournalFile) WriteString(s string) (int, error) { return len(s), nil }
func (closeFailureJournalFile) Close() error                      { return errJournalClose }

func TestJournalAppendReportsCloseFailure(t *testing.T) {
	t.Parallel()
	err := writeJournalEntry(t.TempDir(), "marker", time.Now(), os.MkdirAll, func(string, int, os.FileMode) (journalFile, error) { return closeFailureJournalFile{}, nil })
	if !errors.Is(err, errJournalClose) {
		t.Fatalf("close failure not reported: %v", err)
	}
}

var errJournalWrite = errors.New("injected write failure")

type faultyJournalFile struct {
	writeErr error
	closeErr error
}

func (f faultyJournalFile) WriteString(string) (int, error) { return 0, f.writeErr }
func (f faultyJournalFile) Close() error                    { return f.closeErr }

func TestJournalWriteAndCloseFailuresAreReported(t *testing.T) {
	t.Parallel()
	err := writeAndCloseJournal(faultyJournalFile{errJournalWrite, errJournalClose}, "journal", "entry")
	if !errors.Is(err, errJournalWrite) || !errors.Is(err, errJournalClose) {
		t.Fatalf("write and close errors not both reported: %v", err)
	}
}

func TestJournalShortWriteIsReported(t *testing.T) {
	t.Parallel()
	err := writeAndCloseJournal(faultyJournalFile{}, "journal", "entry")
	if !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("short write not reported: %v", err)
	}
}
