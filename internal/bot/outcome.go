package bot

import (
	"errors"
	"fmt"
	"strings"
)

// RejectedActionError records an explicit negative approval without disclosing arguments.
type RejectedActionError struct {
	Action string
	Cause  error
}

func (e *RejectedActionError) Error() string { return fmt.Sprintf("approval rejected: %v", e.Cause) }
func (e *RejectedActionError) Unwrap() error { return e.Cause }

// ErrCalendarConflict marks a conditional calendar update that did not apply.
var ErrCalendarConflict = errors.New("calendar event changed")

func expectedOutcome(err error) (string, bool) {
	var rejected *RejectedActionError
	if errors.As(err, &rejected) {
		action := rejected.Action
		if action == "" || len(action) > 80 || strings.Trim(action, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-") != "" {
			action = "requested action"
		}
		return fmt.Sprintf("The action %s was cancelled at the approval step.", action), true
	}
	if errors.Is(err, ErrCalendarConflict) {
		return "The calendar event changed. Please make a fresh request and approve it again.", true
	}
	return "", false
}
