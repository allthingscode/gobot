//nolint:testpackage // intentionally uses unexported helpers from main package
package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/allthingscode/gobot/internal/config"
	"github.com/allthingscode/gobot/internal/integrations/google"
)

func TestBuildAwarenessContent(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{}
	// StorageRoot defaults to ~/gobot_data or similar, but we can set it via Strategic.StorageRoot
	tmpDir := t.TempDir()
	cfg.Runtime.StorageRoot = tmpDir

	got := buildAwarenessContent(cfg)

	// Check for key elements in the generated content
	expectedElements := []string{
		"# STRATEGIC AWARENESS",
		"Workspace Root:** " + tmpDir,
		"Task Directory:** `" + filepath.Join(tmpDir, "workspace", "jobs") + "`",
		"journal",
		"checkpoints.db",
		"Zero Drive-Root Writes",
	}

	for _, element := range expectedElements {
		if !strings.Contains(got, element) {
			t.Errorf("buildAwarenessContent() missing element: %q", element)
		}
	}
}

func TestEnsureAwarenessFile(t *testing.T) {
	t.Parallel()
	tmpDir := t.TempDir()
	cfg := &config.Config{}
	cfg.Runtime.StorageRoot = tmpDir

	awarenessPath := cfg.WorkspacePath("", "AWARENESS.md")

	// Case 1: File does not exist, should be created
	EnsureAwarenessFile(cfg)
	if _, err := os.Stat(awarenessPath); os.IsNotExist(err) {
		t.Error("EnsureAwarenessFile() failed to create AWARENESS.md")
	}

	// Case 2: File exists, should not be overwritten (we'll check this by modifying it)
	originalContent := "already exists"
	if err := os.WriteFile(awarenessPath, []byte(originalContent), 0o600); err != nil {
		t.Fatal(err)
	}

	EnsureAwarenessFile(cfg)
	data, err := os.ReadFile(awarenessPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != originalContent {
		t.Errorf("EnsureAwarenessFile() overwrote existing file: got %q, want %q", string(data), originalContent)
	}
}

//nolint:paralleltest // uses global state // mocking package-level variable
func TestLoadPrivateFile(t *testing.T) {
	origHome := userHomeDir
	defer func() { userHomeDir = origHome }()

	tmpHome := t.TempDir()
	userHomeDir = func() (string, error) {
		return tmpHome, nil
	}

	cfg := &config.Config{}
	tmpStorage := t.TempDir()
	cfg.Runtime.StorageRoot = tmpStorage

	filename := "TEST_FILE.md"
	content := "test content"

	// Case 1: File in ~/.gobot/
	dotGobotDir := filepath.Join(tmpHome, ".gobot")
	if err := os.MkdirAll(dotGobotDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dotGobotDir, filename), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}

	got := loadPrivateFile(cfg, filename)
	if got != content {
		t.Errorf("loadPrivateFile() from ~/.gobot got %q, want %q", got, content)
	}

	// Case 2: File in workspace fallback
	os.RemoveAll(dotGobotDir)
	workspaceDir := filepath.Join(tmpStorage, "workspace")
	if err := os.MkdirAll(workspaceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workspaceDir, filename), []byte("workspace content"), 0o600); err != nil {
		t.Fatal(err)
	}

	got = loadPrivateFile(cfg, filename)
	if got != "workspace content" {
		t.Errorf("loadPrivateFile() from workspace got %q, want %q", got, "workspace content")
	}

	// Case 3: Not found
	got = loadPrivateFile(cfg, "NONEXISTENT.md")
	if got != "" {
		t.Errorf("loadPrivateFile() for nonexistent file got %q, want empty", got)
	}
}

//nolint:paralleltest // uses global state // mocking package-level variable
func TestLoadSystemPrompt(t *testing.T) {
	origHome := userHomeDir
	defer func() { userHomeDir = origHome }()
	tmpHome := t.TempDir()
	userHomeDir = func() (string, error) { return tmpHome, nil }

	tmpStorage := t.TempDir()
	cfg := &config.Config{}
	cfg.Runtime.StorageRoot = tmpStorage

	seedPromptFiles(t, tmpHome, tmpStorage)

	got := LoadSystemPrompt(cfg)
	assertContainsAll(t, got, []string{
		"soul content",
		"awareness content",
		"journal content",
		"Google AI Search MCP tool first",
		"prefer `browser_extract` first",
	})
}

//nolint:paralleltest // uses global state // mocking package-level variable and slog default
func TestLoadSystemPromptLogsJournalContinuityFailure(t *testing.T) {
	origHome := userHomeDir
	defer func() { userHomeDir = origHome }()
	tmpHome := t.TempDir()
	userHomeDir = func() (string, error) { return tmpHome, nil }

	var buf bytes.Buffer
	oldLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(oldLogger) })

	tmpStorage := t.TempDir()
	cfg := &config.Config{}
	cfg.Runtime.StorageRoot = tmpStorage
	journalPath := filepath.Join(tmpStorage, "workspace", "journal", time.Now().Format("2006-01-02")+".md")
	mustMkdirAll(t, filepath.Join(journalPath, "child"))

	got := LoadSystemPrompt(cfg)
	if !strings.Contains(got, "Google AI Search MCP tool first") {
		t.Fatalf("LoadSystemPrompt() should still return base guidance, got %q", got)
	}

	logs := buf.String()
	if !strings.Contains(logs, "awareness: journal continuity unavailable") {
		t.Fatalf("logs = %q, want journal warning", logs)
	}
	if !strings.Contains(logs, "read journal") {
		t.Fatalf("logs = %q, want wrapped read error", logs)
	}
}

func seedPromptFiles(t *testing.T, tmpHome, tmpStorage string) {
	t.Helper()
	dotGobotDir := filepath.Join(tmpHome, ".gobot")
	mustMkdirAll(t, dotGobotDir)
	mustWriteFile(t, filepath.Join(dotGobotDir, "SOUL.md"), "soul content")

	workspaceDir := filepath.Join(tmpStorage, "workspace")
	mustMkdirAll(t, workspaceDir)
	mustWriteFile(t, filepath.Join(workspaceDir, "AWARENESS.md"), "awareness content")

	journalDir := filepath.Join(workspaceDir, "journal")
	mustMkdirAll(t, journalDir)
	today := time.Now().Format("2006-01-02")
	mustWriteFile(t, filepath.Join(journalDir, today+".md"), "journal content")
}

func mustMkdirAll(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatal(err)
	}
}

func mustWriteFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func assertContainsAll(t *testing.T, got string, needles []string) {
	t.Helper()
	for _, needle := range needles {
		if !strings.Contains(got, needle) {
			t.Errorf("LoadSystemPrompt() missing content: %q", needle)
		}
	}
}

func TestLoadScheduleContext(t *testing.T) {
	t.Parallel()
	// Case: empty secrets root (will fail to load google services)
	got := loadScheduleContext("")
	if got != "" {
		t.Errorf("expected empty context for empty secrets root, got %q", got)
	}
}

//nolint:paralleltest // swaps google.TimeoutClient
func TestLoadScheduleContextCalendarCompleteness(t *testing.T) {
	cases := []struct {
		name      string
		behaviors []string
		want      []string
		reject    []string
	}{
		{name: "healthy", behaviors: []string{"ok"}, want: []string{"TODAY'S CONTEXT", "Event-ok0"}, reject: []string{"WARNING", "Calendar unavailable"}},
		{name: "mixed success keeps events with warning", behaviors: []string{"ok", "fail"}, want: []string{"Event-ok0", "WARNING: incomplete schedule", "fail1"}, reject: []string{"Calendar unavailable"}},
		{name: "all calendars failed", behaviors: []string{"fail", "fail"}, want: []string{"TODAY'S CONTEXT", "Calendar unavailable"}, reject: []string{"WARNING"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := installCalendarFixture(t, tc.behaviors, func() {})
			assertCalendarText(t, loadScheduleContextWithContext(context.Background(), dir), "", tc.want, tc.reject)
		})
	}

	t.Run("healthy empty injects nothing", func(t *testing.T) {
		if got := loadScheduleContextWithContext(context.Background(), installCalendarFixture(t, []string{"blank"}, func() {})); got != "" {
			t.Fatalf("schedule %q, want empty for a healthy empty calendar and no tasks", got)
		}
	})
}

//nolint:paralleltest // swaps google.TimeoutClient
func TestLoadScheduleContextCancellation(t *testing.T) {
	for _, expired := range []bool{false, true} {
		t.Run(fmt.Sprintf("expired=%v", expired), func(t *testing.T) {
			checkScheduleCancellation(t, expired)
		})
	}
}

func checkScheduleCancellation(t *testing.T, expired bool) {
	t.Helper()
	dir := installCalendarFixture(t, []string{"blank"}, func() {})
	ctx, cancel := context.WithCancel(context.Background())
	if expired {
		cancel()
		ctx, cancel = context.WithDeadline(context.Background(), time.Now().Add(-time.Second)) //timing:ok test already expired calendar request deadline
	}
	defer cancel()
	entered := make(chan context.Context, 2)
	google.TimeoutClient = &http.Client{Transport: calendarFixtureTransport(func(r *http.Request) (*http.Response, error) {
		entered <- r.Context()
		<-r.Context().Done()
		return nil, r.Context().Err()
	})}
	done := make(chan string, 1)
	go func() { done <- loadScheduleContextWithContext(ctx, dir) }()
	if !expired {
		// Both fetches must enter before cancellation, also proving they run concurrently.
		for range 2 {
			select {
			case <-entered:
			case <-time.After(30 * time.Second):
				t.Fatal("schedule requests did not enter transport")
			}
		}
		cancel()
	}
	select {
	case got := <-done:
		assertCalendarText(t, got, "## TODAY'S CONTEXT (live)\n"+calendarUnavailableNotice, nil, nil)
	case <-time.After(30 * time.Second):
		t.Fatal("schedule did not return after context cancellation")
	}
	wantErr := context.Canceled
	if expired {
		wantErr = context.DeadlineExceeded
	}
	if !errors.Is(ctx.Err(), wantErr) {
		t.Fatalf("context error = %v, want %v", ctx.Err(), wantErr)
	}
}

//nolint:paralleltest // swaps google.TimeoutClient
func TestLoadScheduleContextDeadline(t *testing.T) {
	dir := installCalendarFixture(t, []string{"blank"}, func() {})
	requests := make(chan context.Context, 2)
	google.TimeoutClient = &http.Client{Transport: calendarFixtureTransport(func(r *http.Request) (*http.Response, error) {
		requests <- r.Context()
		return nil, errors.New("offline failure")
	})}
	started := time.Now()
	assertCalendarText(t, loadScheduleContext(dir), "## TODAY'S CONTEXT (live)\n"+calendarUnavailableNotice, nil, nil)
	finished := time.Now()
	for range 2 {
		select {
		case ctx := <-requests:
			deadline, ok := ctx.Deadline()
			if !ok || deadline.Before(started.Add(5*time.Second)) || deadline.After(finished.Add(5*time.Second)) {
				t.Errorf("request deadline = %v (present=%v), want five-second wrapper bound", deadline, ok)
			}
			if !errors.Is(ctx.Err(), context.Canceled) && !errors.Is(ctx.Err(), context.DeadlineExceeded) {
				t.Errorf("request context after return = %v, want canceled or deadline exceeded", ctx.Err())
			}
		default:
			t.Fatal("missing Calendar or Tasks initial request")
		}
	}
}

func TestCalendarScheduleSection(t *testing.T) {
	t.Parallel()
	events := []google.CalendarEvent{{Summary: "Standup", Start: "2026-04-01T10:00:00Z"}}
	partial := &google.CalendarIncompleteError{Failed: []string{"Family"}, Err: errors.New("google API 500")}
	cases := []struct {
		name   string
		events []google.CalendarEvent
		err    error
		want   []string
		empty  bool
	}{
		{name: "complete", events: events, want: []string{"Standup"}},
		{name: "complete empty", empty: true},
		{name: "partial", events: events, err: fmt.Errorf("wrapped: %w", partial), want: []string{"Standup", "WARNING: incomplete schedule", "Family"}},
		{name: "partial empty", err: partial, want: []string{"calendars that loaded", "Family"}},
		{name: "failed", err: errors.New("calendar events: all 2 calendars failed"), want: []string{"Calendar unavailable"}},
		{name: "canceled", err: fmt.Errorf("calendar events: %w", context.Canceled), want: []string{"Calendar unavailable"}},
		{name: "deadline", err: fmt.Errorf("calendar events: %w", context.DeadlineExceeded), want: []string{"Calendar unavailable"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := calendarScheduleSection(tc.events, tc.err)
			if tc.empty != (got == "") {
				t.Fatalf("section %q, want empty=%v", got, tc.empty)
			}
			assertCalendarText(t, got, "", tc.want, nil)
		})
	}
}
