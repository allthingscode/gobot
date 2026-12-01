//nolint:testpackage // Exercises the injected authentication and HTTP boundaries.
package google

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

//nolint:gocognit // Each timestamp field and dependency boundary is covered offline.
func TestOpenTimeStrictTimestamps(t *testing.T) {
	t.Parallel()
	valid := OpenTimeRequest{"2026-01-01T01:00:00+01:00", "2026-01-01T05:00:00+01:00", "Europe/Paris", 60}
	for _, bad := range []string{"2026-01-01T00:00:00+00:60", "2026-01-01T00:00:00+24:00", "2026-01-01T0:00:00Z", "2026-01-01T00:00:00,1Z", "2026-02-30T00:00:00Z"} {
		for _, endpoint := range []string{"start", "end"} {
			t.Run(bad+endpoint, func(t *testing.T) {
				t.Parallel()
				r := valid
				if endpoint == "start" {
					r.StartTime = bad
				} else {
					r.EndTime = bad
				}
				called := false
				client := &http.Client{Transport: freeBusyTransport(func(*http.Request) (*http.Response, error) { called = true; return nil, fmt.Errorf("unexpected call") })}
				_, err := findPrimaryOpenTime(context.Background(), "", r, client, func(context.Context, string, *http.Client) (string, error) { called = true; return "", nil })
				if err == nil || called {
					t.Fatalf("invalid endpoint accepted or called dependency: %v, %v", err, called)
				}
			})
		}
	}
	for _, field := range []string{"timeMin", "timeMax", "start", "end"} {
		t.Run(field, func(t *testing.T) {
			t.Parallel()
			values := map[string]string{"timeMin": "2026-01-01T00:00:00Z", "timeMax": "2026-01-01T04:00:00Z", "start": "2026-01-01T02:00:00Z", "end": "2026-01-01T03:00:00Z"}
			values[field] = "2026-01-01T00:00:00+00:60"
			body := fmt.Sprintf(`{"timeMin":%q,"timeMax":%q,"calendars":{"primary":{"busy":[{"start":"2026-01-01T00:30:00Z","end":"2026-01-01T01:00:00Z"},{"start":%q,"end":%q}]}}}`, values["timeMin"], values["timeMax"], values["start"], values["end"])
			client := &http.Client{Transport: freeBusyTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			got, err := findPrimaryOpenTime(context.Background(), "", valid, client, func(context.Context, string, *http.Client) (string, error) { return freeBusyTestToken, nil })
			if err == nil || got.Slots != nil {
				t.Fatalf("malformed response returned partial availability: %+v, %v", got, err)
			}
		})
	}
}

//nolint:gocognit,cyclop // Table-driven fixtures verify each interval and cap boundary.
func TestOpenTimeExactBoundaries(t *testing.T) {
	t.Parallel()
	slot := func(start, end string) OpenTimeSlot {
		return OpenTimeSlot{"2026-01-01T" + start + ":00Z", "2026-01-01T" + end + ":00Z"}
	}
	cases := []struct {
		name, busy string
		want       []OpenTimeSlot
	}{
		{"empty", `[]`, []OpenTimeSlot{slot("00:00", "01:00")}},
		{"occupied", `[{"start":"2025-12-31T23:00:00Z","end":"2026-01-01T05:00:00Z"}]`, []OpenTimeSlot{}},
		{"exact fit", `[{"start":"2026-01-01T00:00:00Z","end":"2026-01-01T01:00:00Z"},{"start":"2026-01-01T02:00:00Z","end":"2026-01-01T04:00:00Z"}]`, []OpenTimeSlot{slot("01:00", "02:00")}},
		{"overlap", `[{"start":"2026-01-01T01:00:00Z","end":"2026-01-01T02:30:00Z"},{"start":"2026-01-01T02:00:00Z","end":"2026-01-01T03:00:00Z"}]`, []OpenTimeSlot{slot("00:00", "01:00"), slot("03:00", "04:00")}},
		{"adjacent unsorted", `[{"start":"2026-01-01T02:00:00Z","end":"2026-01-01T03:00:00Z"},{"start":"2026-01-01T01:00:00Z","end":"2026-01-01T02:00:00Z"}]`, []OpenTimeSlot{slot("00:00", "01:00"), slot("03:00", "04:00")}},
		{"clipped", `[{"start":"2025-12-31T23:00:00Z","end":"2026-01-01T00:30:00Z"},{"start":"2026-01-01T03:30:00Z","end":"2026-01-01T05:00:00Z"}]`, []OpenTimeSlot{slot("00:30", "01:30")}},
	}
	r := OpenTimeRequest{"2026-01-01T00:00:00Z", "2026-01-01T04:00:00Z", "UTC", 60}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body := fmt.Sprintf(`{"timeMin":%q,"timeMax":%q,"calendars":{"primary":{"busy":%s}}}`, r.StartTime, r.EndTime, tc.busy)
			client := &http.Client{Transport: freeBusyTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			got, err := findPrimaryOpenTime(context.Background(), "", r, client, func(context.Context, string, *http.Client) (string, error) { return freeBusyTestToken, nil })
			if err != nil || got.Truncated || !reflect.DeepEqual(got.Slots, tc.want) {
				t.Fatalf("slots %+v truncated %v error %v; want %+v", got.Slots, got.Truncated, err, tc.want)
			}
		})
	}
	for _, count := range []int{9, 10} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			t.Parallel()
			busy := make([]string, count)
			want := make([]OpenTimeSlot, 10)
			for i := range busy {
				busy[i] = fmt.Sprintf(`{"start":"2026-01-01T%02d:30:00Z","end":"2026-01-01T%02d:45:00Z"}`, i, i)
			}
			want[0] = slot("00:00", "00:15")
			for i := 1; i < 10; i++ {
				want[i] = slot(fmt.Sprintf("%02d:45", i-1), fmt.Sprintf("%02d:00", i))
			}
			r := OpenTimeRequest{"2026-01-01T00:00:00Z", "2026-01-01T12:00:00Z", "UTC", 15}
			body := fmt.Sprintf(`{"timeMin":%q,"timeMax":%q,"calendars":{"primary":{"busy":[%s]}}}`, r.StartTime, r.EndTime, strings.Join(busy, ","))
			client := &http.Client{Transport: freeBusyTransport(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			got, err := findPrimaryOpenTime(context.Background(), "", r, client, func(context.Context, string, *http.Client) (string, error) { return freeBusyTestToken, nil })
			if err != nil || got.Truncated != (count == 10) || !reflect.DeepEqual(got.Slots, want) {
				t.Fatalf("slots %+v truncated %v error %v; want %+v", got.Slots, got.Truncated, err, want)
			}
		})
	}
}
