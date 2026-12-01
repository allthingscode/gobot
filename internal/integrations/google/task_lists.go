package google

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	// DefaultTaskListID is Google's alias for the authenticated user's default list.
	DefaultTaskListID = "@default"
	taskListPageLimit = 20
)

// TaskList is a Google Tasks list's display title and opaque identity.
type TaskList struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// TaskListSelection binds a named operation to an exact list ID. Explicit is
// required for duplicate titles and must come from the caller's trusted user input.
// An empty Name uses ID directly, with an empty ID selecting the default list.
type TaskListSelection struct {
	ID       string
	Name     string
	Explicit bool
}

// ValidTaskListID reports whether id can be used as an opaque path segment.
func ValidTaskListID(id string) bool {
	return id != "" && id != "." && id != ".." && id == strings.TrimSpace(id) &&
		utf8.ValidString(id) && strings.IndexFunc(id, unsafeTaskListCharacter) < 0
}

// ValidTaskListName reports whether name can be shown safely in a named selection.
func ValidTaskListName(name string) bool {
	return strings.TrimSpace(name) != "" && utf8.ValidString(name) &&
		strings.IndexFunc(name, unsafeTaskListCharacter) < 0
}

func unsafeTaskListCharacter(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)
}

// ListTaskLists returns the authenticated user's complete task-list directory.
func ListTaskLists(ctx context.Context, secretsRoot string) ([]TaskList, error) {
	client := taskListClient(TimeoutClient)
	token, err := taskRequestToken(ctx, secretsRoot, client)
	if err != nil {
		return nil, err
	}
	return fetchTaskLists(ctx, token, client)
}

// ResolveTaskListForCreate identifies the destination against a complete directory.
// It returns the provider's title, concrete ID, and number of lists with that title.
func ResolveTaskListForCreate(ctx context.Context, secretsRoot string, selection TaskListSelection) (TaskList, int, error) {
	client := taskListClient(TimeoutClient)
	token, err := taskRequestToken(ctx, secretsRoot, client)
	if err != nil {
		return TaskList{}, 0, err
	}
	lists, err := fetchTaskLists(ctx, token, client)
	if err != nil {
		return TaskList{}, 0, fmt.Errorf("resolve task list for creation: %w", err)
	}
	if selection.ID != "" && selection.ID != DefaultTaskListID {
		return selection.match(lists)
	}

	var defaultList struct {
		Kind string `json:"kind"`
		TaskList
	}
	if err := apiGet(ctx, token, tasksBaseURL+"/users/@me/lists/"+DefaultTaskListID, client, &defaultList); err != nil {
		return TaskList{}, 0, privateTaskError("default task list request", err)
	}
	selection.ID = defaultList.ID
	list, matches, err := selection.match(lists)
	if err != nil || defaultList.Kind != "tasks#taskList" || defaultList.Title != list.Title {
		return TaskList{}, 0, fmt.Errorf("default task list does not match the accessible directory")
	}
	return list, matches, nil
}

// A redirect must not substitute a different directory or destination.
func taskListClient(client *http.Client) *http.Client {
	direct := *client
	direct.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &direct
}

type taskListPage struct {
	Kind          string          `json:"kind"`
	NextPageToken json.RawMessage `json:"nextPageToken"`
	Items         json.RawMessage `json:"items"`
}

func fetchTaskLists(ctx context.Context, token string, client *http.Client) ([]TaskList, error) {
	lists := make([]TaskList, 0)
	query := url.Values{}
	seenTokens := make(map[string]bool)
	seenIDs := make(map[string]bool)
	for range taskListPageLimit {
		var page taskListPage
		if err := apiGet(ctx, token, tasksBaseURL+"/users/@me/lists?"+query.Encode(), client, &page); err != nil {
			return nil, privateTaskError("task lists request", err)
		}
		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("task lists request: %w", err)
		}
		next, err := page.continuation()
		if err != nil {
			return nil, err
		}
		lists, err = page.appendLists(lists, seenIDs)
		if err != nil {
			return nil, err
		}
		if next == "" {
			return lists, nil
		}
		if seenTokens[next] {
			return nil, fmt.Errorf("task lists directory incomplete: repeated pagination token")
		}
		seenTokens[next] = true
		query.Set("pageToken", next)
	}
	return nil, fmt.Errorf("task lists directory incomplete: exceeded %d pages", taskListPageLimit)
}

func (p taskListPage) appendLists(lists []TaskList, seenIDs map[string]bool) ([]TaskList, error) {
	if p.Items == nil {
		return lists, nil
	}
	var items *[]struct {
		ID    string  `json:"id"`
		Title *string `json:"title"`
	}
	if err := json.Unmarshal(p.Items, &items); err != nil || items == nil {
		return nil, fmt.Errorf("task lists response has an invalid items array")
	}
	for _, item := range *items {
		if !ValidTaskListID(item.ID) || item.ID == DefaultTaskListID || item.Title == nil || seenIDs[item.ID] {
			return nil, fmt.Errorf("task lists response contains a missing or invalid list identity, missing title, or repeated ID")
		}
		seenIDs[item.ID] = true
		lists = append(lists, TaskList{ID: item.ID, Title: *item.Title})
	}
	return lists, nil
}

func (p taskListPage) continuation() (string, error) {
	if p.Kind != "tasks#taskLists" {
		return "", fmt.Errorf("task lists response has an invalid resource kind")
	}
	if p.NextPageToken == nil {
		return "", nil
	}
	var next *string
	if err := json.Unmarshal(p.NextPageToken, &next); err != nil || next == nil {
		return "", fmt.Errorf("task lists response has an invalid pagination token")
	}
	return *next, nil
}

func (s TaskListSelection) resolve(ctx context.Context, token string, client *http.Client) (string, error) {
	if s.Name == "" {
		if s.ID == "" {
			return DefaultTaskListID, nil
		}
		if !ValidTaskListID(s.ID) {
			return "", fmt.Errorf("unusable task list ID")
		}
		return s.ID, nil
	}
	if !ValidTaskListName(s.Name) || !ValidTaskListID(s.ID) || s.ID == DefaultTaskListID {
		return "", fmt.Errorf("named task list requires a usable exact name and list ID")
	}
	lists, err := fetchTaskLists(ctx, token, client)
	if err != nil {
		return "", fmt.Errorf("verify named task list: %w", err)
	}
	list, _, err := s.match(lists)
	return list.ID, err
}

func (s TaskListSelection) match(lists []TaskList) (TaskList, int, error) {
	index := slices.IndexFunc(lists, func(list TaskList) bool { return list.ID == s.ID })
	if index < 0 || !ValidTaskListName(lists[index].Title) || (s.Name != "" && lists[index].Title != s.Name) {
		return TaskList{}, 0, fmt.Errorf("task list name and ID no longer match an accessible list")
	}
	selected := lists[index]
	matches := 0
	for _, list := range lists {
		if list.Title == selected.Title {
			matches++
		}
	}
	if s.Name != "" && matches > 1 && !s.Explicit {
		return TaskList{}, 0, fmt.Errorf("multiple task lists have that name; explicit user selection of the exact ID is required")
	}
	return selected, matches, nil
}

func taskRequestToken(ctx context.Context, secretsRoot string, client *http.Client) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("tasks auth: %w", err)
	}
	token, err := bearerTokenWithClient(ctx, secretsRoot, client)
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return "", &taskRequestError{message: "tasks auth: google_token.json not found", cause: err}
		case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
			return "", privateTaskError("tasks auth", err)
		default:
			return "", &taskRequestError{message: "tasks auth: Google OAuth credentials unavailable", cause: err}
		}
	}
	return token, nil
}

// Keep provider bodies, request URLs and credential values out of log and trace
// messages while preserving the underlying error for inspection with errors.Is/As.
type taskRequestError struct {
	message string
	cause   error
}

func (e *taskRequestError) Error() string { return e.message }
func (e *taskRequestError) Unwrap() error { return e.cause }

func privateTaskError(operation string, err error) error {
	message := operation + ": Google Tasks request failed"
	var status *googleAPIStatusError
	switch {
	case errors.As(err, &status):
		message = fmt.Sprintf("%s: Google Tasks HTTP %d", operation, status.code)
	case errors.Is(err, context.Canceled):
		message = operation + ": context canceled"
	case errors.Is(err, context.DeadlineExceeded):
		message = operation + ": deadline exceeded"
	}
	return &taskRequestError{message: message, cause: err}
}
