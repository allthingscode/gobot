//nolint:testpackage // Exercises the injected transport and authentication boundary.
package google

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

const freeBusyTestToken = "token"

type freeBusyTransport func(*http.Request) (*http.Response, error)

func (f freeBusyTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

//nolint:gocognit // The request and response matrix asserts the full offline contract.
func TestFreeBusy(t *testing.T) {
	t.Parallel()
	request := OpenTimeRequest{"2026-01-01T00:00:00Z", "2026-01-01T04:00:00Z", "UTC", 60}
	response := func(busy string) string {
		return fmt.Sprintf(`{"timeMin":"2026-01-01T00:00:00Z","timeMax":"2026-01-01T04:00:00Z","calendars":{"primary":{"busy":%s}}}`, busy)
	}
	cases := []struct {
		name, body string
		want       int
		fail       bool
	}{
		{"empty", response(`[]`), 1, false}, {"full", response(`[{"start":"2025-12-31T23:00:00Z","end":"2026-01-01T05:00:00Z"}]`), 0, false},
		{"merge and exact fit", response(`[{"start":"2026-01-01T02:00:00Z","end":"2026-01-01T03:00:00Z"},{"start":"2026-01-01T00:30:00Z","end":"2026-01-01T01:00:00Z"},{"start":"2026-01-01T01:00:00Z","end":"2026-01-01T02:00:00Z"}]`), 1, false},
		{"null", response(`null`), 0, true}, {"missing", `{"timeMin":"2026-01-01T00:00:00Z","timeMax":"2026-01-01T04:00:00Z","calendars":{"primary":{}}}`, 0, true},
		{"bad interval", response(`[{"start":"2026-01-01T02:00:00Z","end":"2026-01-01T01:00:00Z"}]`), 0, true}, {"bad json", `{`, 0, true},
		{"valid then invalid interval", response(`[{"start":"2026-01-01T01:00:00Z","end":"2026-01-01T02:00:00Z"},{"start":"bad","end":"2026-01-01T03:00:00Z"}]`), 0, true},
		{"wrong window", strings.Replace(response(`[]`), "04:00:00Z", "03:00:00Z", 1), 0, true}, {"errors", `{"timeMin":"2026-01-01T00:00:00Z","timeMax":"2026-01-01T04:00:00Z","calendars":{"primary":{"busy":[],"errors":[{}]}}}`, 0, true},
		{"extra", `{"timeMin":"2026-01-01T00:00:00Z","timeMax":"2026-01-01T04:00:00Z","calendars":{"primary":{"busy":[]},"other":{"busy":[]}}}`, 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := &http.Client{Transport: freeBusyTransport(func(req *http.Request) (*http.Response, error) {
				if req.Method != "POST" || req.URL.String() != calendarBaseURL+"/freeBusy" || req.Header.Get("Authorization") != "Bearer "+freeBusyTestToken {
					t.Errorf("unexpected request: %v", req)
				}
				var body struct {
					Items []struct {
						ID string `json:"id"`
					} `json:"items"`
					TimeMin string `json:"timeMin"`
					TimeMax string `json:"timeMax"`
				}
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil || len(body.Items) != 1 || body.Items[0].ID != "primary" || body.TimeMin != request.StartTime || body.TimeMax != request.EndTime {
					t.Errorf("unexpected body: %+v %v", body, err)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(tc.body)), Header: make(http.Header)}, nil
			})}
			got, err := findPrimaryOpenTime(context.Background(), "", request, client, func(context.Context, string, *http.Client) (string, error) { return freeBusyTestToken, nil })
			if (err != nil) != tc.fail || (!tc.fail && len(got.Slots) != tc.want) || (tc.fail && got.Slots != nil) {
				t.Fatalf("result %+v error %v", got, err)
			}
		})
	}
}

func TestOpenTimeValidationAndFailures(t *testing.T) {
	t.Parallel()
	valid := OpenTimeRequest{"2026-01-01T00:00:00Z", "2026-01-01T04:00:00Z", "UTC", 60}
	cases := []OpenTimeRequest{{"", "2026-01-01T04:00:00Z", "UTC", 60}, {valid.StartTime, valid.EndTime, "Local", 60}, {valid.StartTime, valid.EndTime, "America/Chicago", 60}, {valid.EndTime, valid.StartTime, "UTC", 60}, {valid.StartTime, "2026-01-09T00:00:00Z", "UTC", 60}, {valid.StartTime, valid.EndTime, "UTC", 241}, {valid.StartTime, valid.EndTime, "UTC", 0}}
	for _, r := range cases {
		called := false
		_, err := findPrimaryOpenTime(context.Background(), "", r, nil, func(context.Context, string, *http.Client) (string, error) { called = true; return "", nil })
		if err == nil || called {
			t.Errorf("invalid request accepted: %+v", r)
		}
	}
	for _, failure := range []error{context.Canceled, context.DeadlineExceeded, errors.New("transport")} {
		client := &http.Client{Transport: freeBusyTransport(func(*http.Request) (*http.Response, error) { return nil, failure })}
		got, err := findPrimaryOpenTime(context.Background(), "", valid, client, func(context.Context, string, *http.Client) (string, error) { return freeBusyTestToken, nil })
		if !errors.Is(err, failure) || got.Slots != nil {
			t.Errorf("failure: %+v %v", got, err)
		}
	}
	for _, status := range []int{http.StatusForbidden, http.StatusInternalServerError} {
		client := &http.Client{Transport: freeBusyTransport(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(`{"error":"denied"}`)), Header: make(http.Header)}, nil
		})}
		got, err := findPrimaryOpenTime(context.Background(), "", valid, client, func(context.Context, string, *http.Client) (string, error) { return freeBusyTestToken, nil })
		if err == nil || got.Slots != nil || !strings.Contains(err.Error(), "reauthorize") {
			t.Errorf("HTTP %d: %+v %v", status, got, err)
		}
	}
}

func TestOpenTimeTransitionsAndCap(t *testing.T) {
	t.Parallel()
	cases := []struct {
		request OpenTimeRequest
		wantEnd string
	}{
		{OpenTimeRequest{"2026-03-08T01:30:00-06:00", "2026-03-08T04:00:00-05:00", "America/Chicago", 60}, "2026-03-08T03:30:00-05:00"},
		{OpenTimeRequest{"2026-11-01T01:30:00-05:00", "2026-11-01T02:30:00-06:00", "America/Chicago", 60}, "2026-11-01T01:30:00-06:00"},
	}
	for _, tc := range cases {
		t.Run(tc.request.StartTime, func(t *testing.T) {
			t.Parallel()
			body := fmt.Sprintf(`{"timeMin":%q,"timeMax":%q,"calendars":{"primary":{"busy":[]}}}`, tc.request.StartTime, tc.request.EndTime)
			client := &http.Client{Transport: freeBusyTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			result, err := findPrimaryOpenTime(context.Background(), "", tc.request, client, func(context.Context, string, *http.Client) (string, error) { return freeBusyTestToken, nil })
			if err != nil || len(result.Slots) != 1 || result.Slots[0].EndTime != tc.wantEnd {
				t.Fatalf("%+v %v", result, err)
			}
		})
	}
	busy := make([]string, 11)
	for i := range busy {
		busy[i] = fmt.Sprintf(`{"start":"2026-01-01T%02d:30:00Z","end":"2026-01-01T%02d:45:00Z"}`, i, i)
	}
	r := OpenTimeRequest{"2026-01-01T00:00:00Z", "2026-01-01T12:00:00Z", "UTC", 15}
	body := fmt.Sprintf(`{"timeMin":%q,"timeMax":%q,"calendars":{"primary":{"busy":[%s]}}}`, r.StartTime, r.EndTime, strings.Join(busy, ","))
	client := &http.Client{Transport: freeBusyTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	got, err := findPrimaryOpenTime(context.Background(), "", r, client, func(context.Context, string, *http.Client) (string, error) { return freeBusyTestToken, nil })
	if err != nil || len(got.Slots) != 10 || !got.Truncated {
		t.Fatalf("%+v %v", got, err)
	}
}
