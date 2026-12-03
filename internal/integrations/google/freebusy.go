package google

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"time"
	_ "time/tzdata"
)

// OpenTimeRequest describes an explicit window on the primary calendar.
type OpenTimeRequest struct {
	StartTime       string `json:"start_time"`
	EndTime         string `json:"end_time"`
	TimeZone        string `json:"time_zone"`
	DurationMinutes int    `json:"duration_minutes"`
}

type OpenTimeSlot struct {
	StartTime string `json:"start_time"`
	EndTime   string `json:"end_time"`
}
type OpenTimeResult struct {
	OpenTimeRequest
	Slots     []OpenTimeSlot `json:"slots"`
	Truncated bool           `json:"truncated"`
}

// Require RFC3339 syntax and offset ranges that time.Parse accepts leniently.
var strictRFC3339 = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]+)?(Z|[+-]([01][0-9]|2[0-3]):[0-5][0-9])$`)

func parseStrictRFC3339(value string) (time.Time, error) {
	if !strictRFC3339.MatchString(value) {
		return time.Time{}, fmt.Errorf("invalid RFC3339 timestamp")
	}
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse RFC3339 timestamp: %w", err)
	}
	return parsed, nil
}

// ValidateOpenTimeRequest validates all inputs before authentication.
func ValidateOpenTimeRequest(r OpenTimeRequest) (startTime, endTime time.Time, location *time.Location, validationErr error) {
	if r.TimeZone == "" || r.TimeZone == "Local" {
		return time.Time{}, time.Time{}, nil, fmt.Errorf("time_zone must be an IANA location")
	}
	loc, err := time.LoadLocation(r.TimeZone)
	if err != nil {
		return time.Time{}, time.Time{}, nil, fmt.Errorf("invalid time_zone: %w", err)
	}
	start, err := parseStrictRFC3339(r.StartTime)
	if err != nil {
		return time.Time{}, time.Time{}, nil, fmt.Errorf("invalid start_time: %w", err)
	}
	end, err := parseStrictRFC3339(r.EndTime)
	if err != nil {
		return time.Time{}, time.Time{}, nil, fmt.Errorf("invalid end_time: %w", err)
	}
	if err := validateOpenTimeWindow(r, start, end, loc); err != nil {
		return time.Time{}, time.Time{}, nil, err
	}
	return start, end, loc, nil
}

func validateOpenTimeWindow(r OpenTimeRequest, start, end time.Time, loc *time.Location) error {
	_, so := start.Zone()
	_, sl := start.In(loc).Zone()
	_, eo := end.Zone()
	_, el := end.In(loc).Zone()
	if so != sl || eo != el {
		return fmt.Errorf("endpoint offset does not match time_zone")
	}
	window := end.Sub(start)
	if !end.After(start) || window > 7*24*time.Hour || r.DurationMinutes < 1 || r.DurationMinutes > 10080 || time.Duration(r.DurationMinutes)*time.Minute > window {
		return fmt.Errorf("invalid window or duration")
	}
	return nil
}

// FindPrimaryOpenTime queries a snapshot of primary-calendar availability.
func FindPrimaryOpenTime(ctx context.Context, root string, r OpenTimeRequest) (OpenTimeResult, error) {
	return findPrimaryOpenTime(ctx, root, r, TimeoutClient, bearerTokenWithClient)
}

type busyInterval struct {
	Start string `json:"start"`
	End   string `json:"end"`
}
type freeBusyResponse struct {
	TimeMin   string         `json:"timeMin"`
	TimeMax   string         `json:"timeMax"`
	Groups    map[string]any `json:"groups"`
	Calendars map[string]*struct {
		Busy   *[]busyInterval `json:"busy"`
		Errors []any           `json:"errors"`
	} `json:"calendars"`
}
type timeInterval struct{ start, end time.Time }

func findPrimaryOpenTime(ctx context.Context, root string, r OpenTimeRequest, client *http.Client, auth func(context.Context, string, *http.Client) (string, error)) (OpenTimeResult, error) {
	start, end, loc, err := ValidateOpenTimeRequest(r)
	if err != nil {
		return OpenTimeResult{}, fmt.Errorf("calendar availability: %w", err)
	}
	token, err := auth(ctx, root, client)
	if err != nil {
		return OpenTimeResult{}, fmt.Errorf("calendar availability auth: %w", err)
	}
	body := map[string]any{"timeMin": r.StartTime, "timeMax": r.EndTime, "items": []map[string]string{{"id": "primary"}}}
	var response freeBusyResponse
	if err := apiPost(ctx, token, calendarBaseURL+"/freeBusy", body, client, &response); err != nil {
		return OpenTimeResult{}, fmt.Errorf("calendar availability query (check granted Calendar scopes and reauthorize if needed; see docs/google-setup.md): %w", err)
	}
	if err := ctx.Err(); err != nil {
		return OpenTimeResult{}, fmt.Errorf("calendar availability: %w", err)
	}
	intervals, err := validateBusyResponse(response, start, end)
	if err != nil {
		return OpenTimeResult{}, err
	}
	sort.Slice(intervals, func(i, j int) bool { return intervals[i].start.Before(intervals[j].start) })
	return selectOpenSlots(r, intervals, start, end, loc), nil
}

func validateBusyResponse(response freeBusyResponse, start, end time.Time) ([]timeInterval, error) {
	responseMin, e1 := parseStrictRFC3339(response.TimeMin)
	responseMax, e2 := parseStrictRFC3339(response.TimeMax)
	primary := response.Calendars["primary"]
	if e1 != nil || e2 != nil || !responseMin.Equal(start) || !responseMax.Equal(end) || len(response.Groups) != 0 || len(response.Calendars) != 1 || primary == nil || primary.Busy == nil || len(primary.Errors) != 0 {
		return nil, fmt.Errorf("calendar availability: incomplete or invalid FreeBusy response")
	}
	return parseBusyIntervals(*primary.Busy, start, end)
}

func selectOpenSlots(r OpenTimeRequest, intervals []timeInterval, start, end time.Time, loc *time.Location) OpenTimeResult {
	result := OpenTimeResult{OpenTimeRequest: r, Slots: []OpenTimeSlot{}}
	duration := time.Duration(r.DurationMinutes) * time.Minute
	add := func(a, b time.Time) {
		if b.Sub(a) < duration {
			return
		}
		if len(result.Slots) == 10 {
			result.Truncated = true
			return
		}
		result.Slots = append(result.Slots, OpenTimeSlot{a.In(loc).Format(time.RFC3339Nano), a.Add(duration).In(loc).Format(time.RFC3339Nano)})
	}
	cursor := start
	for _, b := range intervals {
		if b.start.After(cursor) {
			add(cursor, b.start)
		}
		if b.end.After(cursor) {
			cursor = b.end
		}
	}
	add(cursor, end)
	return result
}

func parseBusyIntervals(busy []busyInterval, start, end time.Time) ([]timeInterval, error) {
	intervals := make([]timeInterval, 0, len(busy))
	for _, b := range busy {
		a, e1 := parseStrictRFC3339(b.Start)
		z, e2 := parseStrictRFC3339(b.End)
		if e1 != nil || e2 != nil || !z.After(a) {
			return nil, fmt.Errorf("calendar availability: invalid busy interval")
		}
		if !z.After(start) || !a.Before(end) {
			continue
		}
		if a.Before(start) {
			a = start
		}
		if z.After(end) {
			z = end
		}
		intervals = append(intervals, timeInterval{a, z})
	}
	return intervals, nil
}
