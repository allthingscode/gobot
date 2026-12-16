//nolint:testpackage // Tests the offline task list transport and response boundary.
package google

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

func TestFetchTaskLists(t *testing.T) {
	t.Parallel()
	type page struct {
		queryToken string
		body       string
		status     int
	}
	const empty = `{"kind":"tasks#taskLists"}`
	const opaque = "next /+?&="
	cases := []struct {
		name  string
		pages []page
		want  []TaskList
		err   string
	}{
		{name: "empty", pages: []page{{body: empty}}, want: []TaskList{}},
		{
			name: "duplicate titles traverse opaque tokens and empty pages",
			pages: []page{
				{body: `{"kind":"tasks#taskLists","items":[{"title":"Work","id":"one"}],"nextPageToken":"next /+?&="}`},
				{queryToken: opaque, body: `{"kind":"tasks#taskLists","nextPageToken":"final"}`},
				{queryToken: "final", body: `{"kind":"tasks#taskLists","items":[{"title":"Work","id":"two"}]}`},
			},
			want: []TaskList{{ID: "one", Title: "Work"}, {ID: "two", Title: "Work"}},
		},
		{
			name: "continuation cycle",
			pages: []page{
				{body: `{"kind":"tasks#taskLists","nextPageToken":"a"}`},
				{queryToken: "a", body: `{"kind":"tasks#taskLists","nextPageToken":"b"}`},
				{queryToken: "b", body: `{"kind":"tasks#taskLists","nextPageToken":"a"}`},
			},
			err: "repeated pagination token",
		},
		{
			name: "provider error after receiving a list",
			pages: []page{
				{body: `{"kind":"tasks#taskLists","items":[{"title":"Work","id":"one"}],"nextPageToken":"private"}`},
				{queryToken: "private", body: `{"error":{"message":"private"}}`, status: http.StatusForbidden},
			},
			err: "HTTP 403",
		},
		{name: "auth rejected", pages: []page{{status: http.StatusUnauthorized, body: "private"}}, err: "HTTP 401"},
		{name: "invalid JSON", pages: []page{{body: `{"kind":`}}, err: "request failed"},
		{name: "null document", pages: []page{{body: "null"}}, err: "invalid resource kind"},
		{name: "null items", pages: []page{{body: `{"kind":"tasks#taskLists","items":null}`}}, err: "invalid items array"},
		{name: "null continuation", pages: []page{{body: `{"kind":"tasks#taskLists","nextPageToken":null}`}}, err: "invalid pagination token"},
		{name: "invalid continuation type", pages: []page{{body: `{"kind":"tasks#taskLists","nextPageToken":42}`}}, err: "invalid pagination token"},
		{name: "unusable ID", pages: []page{{body: `{"kind":"tasks#taskLists","items":[{"id":"..","title":"Work"}]}`}}, err: "invalid list identity"},
		{name: "missing title", pages: []page{{body: `{"kind":"tasks#taskLists","items":[{"id":"one"}]}`}}, err: "missing title"},
		{name: "repeated ID", pages: []page{{body: `{"kind":"tasks#taskLists","items":[{"id":"one","title":"First"},{"id":"one","title":"Second"}]}`}}, err: "repeated ID"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			client := &http.Client{Transport: rescheduleTransportFunc(func(r *http.Request) (*http.Response, error) {
				if calls == len(tc.pages) {
					t.Fatalf("unexpected directory request %d", calls+1)
				}
				page := tc.pages[calls]
				calls++
				assertTaskListRequest(t, r, page.queryToken)
				return taskListTestResponse(page.status, page.body), nil
			})}
			got, err := fetchTaskLists(context.Background(), "token", client)
			assertTaskDirectory(t, got, err, tc.want, tc.err)
			if calls != len(tc.pages) {
				t.Errorf("requests = %d, want %d", calls, len(tc.pages))
			}
		})
	}
}

func assertTaskListRequest(t *testing.T, r *http.Request, pageToken string) {
	t.Helper()
	if r.Method != http.MethodGet || r.URL.Path != "/tasks/v1/users/@me/lists" ||
		r.URL.Query().Get("pageToken") != pageToken || r.Header.Get("Authorization") != "Bearer token" {
		t.Errorf("directory request = %s %s", r.Method, r.URL)
	}
}

func taskListTestResponse(status int, body string) *http.Response {
	if status == 0 {
		status = http.StatusOK
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func assertTaskDirectory(t *testing.T, got []TaskList, err error, want []TaskList, wantErr string) {
	t.Helper()
	if wantErr != "" {
		if got != nil || err == nil || !strings.Contains(err.Error(), wantErr) || strings.Contains(err.Error(), "private") {
			t.Errorf("expected no partial data and error %q, got %v, %v", wantErr, got, err)
		}
		return
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("directory = %v, %v, want %v", got, err, want)
	}
}

func TestFetchTaskListsPageBound(t *testing.T) {
	t.Parallel()
	for _, more := range []bool{false, true} {
		t.Run(fmt.Sprint(more), func(t *testing.T) {
			t.Parallel()
			checkTaskListsPageBound(t, more)
		})
	}
}

func checkTaskListsPageBound(t *testing.T, more bool) {
	t.Helper()
	count := 0
	client := &http.Client{Transport: rescheduleTransportFunc(func(r *http.Request) (*http.Response, error) {
		previous := ""
		if count > 0 {
			previous = fmt.Sprint(count)
		}
		assertTaskListRequest(t, r, previous)
		count++
		body := `{"kind":"tasks#taskLists"}`
		if count < taskListPageLimit || more {
			body = fmt.Sprintf(`{"kind":"tasks#taskLists","nextPageToken":"%d"}`, count)
		}
		return taskListTestResponse(http.StatusOK, body), nil
	})}
	got, err := fetchTaskLists(context.Background(), "token", client)
	if more {
		assertTaskDirectory(t, got, err, nil, "directory incomplete")
	} else {
		assertTaskDirectory(t, got, err, []TaskList{}, "")
	}
	if count != taskListPageLimit {
		t.Errorf("requests = %d, want %d", count, taskListPageLimit)
	}
}

func TestFetchTaskListsCancellation(t *testing.T) {
	t.Parallel()
	for _, returnResponse := range []bool{false, true} {
		t.Run(fmt.Sprint(returnResponse), func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			client := &http.Client{Transport: rescheduleTransportFunc(func(r *http.Request) (*http.Response, error) {
				cancel()
				if returnResponse {
					return taskListTestResponse(http.StatusOK, `{"kind":"tasks#taskLists"}`), nil
				}
				return nil, r.Context().Err()
			})}
			got, err := fetchTaskLists(ctx, "token", client)
			if got != nil || !errors.Is(err, context.Canceled) {
				t.Errorf("directory = %v, %v, want cancellation and no results", got, err)
			}
		})
	}
}

//nolint:paralleltest // This test installs a package-level HTTP client.
func TestResolveTaskListForCreate(t *testing.T) {
	const (
		directory = `{"kind":"tasks#taskLists","items":[{"id":"one","title":"Work"},{"id":"two","title":"Work"}]}`
		alias     = `{"kind":"tasks#taskList","id":"two","title":"Work"}`
	)
	for _, tc := range []struct {
		name, defaultBody, wantID, wantErr string
		selection                          TaskListSelection
		directoryStatus, defaultStatus     int
		noToken                            bool
	}{
		{name: "default omitted", defaultBody: alias, wantID: "two"},
		{name: "default alias", selection: TaskListSelection{ID: DefaultTaskListID}, defaultBody: alias, wantID: "two"},
		{name: "direct ID with shared title", selection: TaskListSelection{ID: "one"}, wantID: "one"},
		{name: "named choice", selection: TaskListSelection{ID: "two", Name: "Work", Explicit: true}, wantID: "two"},
		{name: "duplicate name needs choice", selection: TaskListSelection{ID: "two", Name: "Work"}, wantErr: "explicit user selection"},
		{name: "directory lookup failure", directoryStatus: http.StatusForbidden, wantErr: "HTTP 403"},
		{name: "default lookup failure", defaultStatus: http.StatusNotFound, wantErr: "HTTP 404"},
		{name: "unlisted default", defaultBody: `{"kind":"tasks#taskList","id":"missing","title":"Work"}`, wantErr: "does not match"},
		{name: "missing credentials", noToken: true, wantErr: "Google OAuth credentials unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := TimeoutClient
			TimeoutClient = &http.Client{Transport: rescheduleTransportFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/tasks/v1/users/@me/lists":
					return taskListTestResponse(tc.directoryStatus, directory), nil
				case "/tasks/v1/users/@me/lists/@default":
					return taskListTestResponse(tc.defaultStatus, tc.defaultBody), nil
				default:
					t.Fatalf("unexpected provider request %s", r.URL)
					return nil, nil
				}
			})}
			t.Cleanup(func() { TimeoutClient = old })
			root := t.TempDir()
			if !tc.noToken {
				root = setupTestToken(t)
			}
			got, matches, err := ResolveTaskListForCreate(context.Background(), root, tc.selection)
			assertTaskListResolution(t, got, matches, err, tc.wantID, tc.wantErr)
		})
	}
}

func assertTaskListResolution(t *testing.T, got TaskList, matches int, err error, wantID, wantErr string) {
	t.Helper()
	if wantErr != "" {
		if got != (TaskList{}) || matches != 0 || err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Errorf("resolved %v with %d matches and error %v, want error %q", got, matches, err, wantErr)
		}
		return
	}
	if want := (TaskList{ID: wantID, Title: "Work"}); got != want || matches != 2 || err != nil {
		t.Errorf("resolved %v with %d matches and error %v, want %v with two matches", got, matches, err, want)
	}
}
