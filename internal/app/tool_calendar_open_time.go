package app

import (
	"context"
	"encoding/json"
	"fmt"
	"math"

	"github.com/allthingscode/gobot/internal/agent"
	"github.com/allthingscode/gobot/internal/integrations/google"
	"github.com/allthingscode/gobot/internal/provider"
)

const findPrimaryOpenTimeToolName = "find_primary_calendar_open_time"

type findPrimaryOpenTimeTool struct {
	secretsRoot string
	find        func(context.Context, string, google.OpenTimeRequest) (google.OpenTimeResult, error)
}
type findPrimaryOpenTimeArgs struct {
	StartTime       string `json:"start_time" schema:"Required RFC3339 start with explicit offset."`
	EndTime         string `json:"end_time" schema:"Required RFC3339 end with explicit offset."`
	TimeZone        string `json:"time_zone" schema:"Required IANA time zone matching both endpoint offsets."`
	DurationMinutes int    `json:"duration_minutes" schema:"Required integer duration from 1 to 10080 minutes."`
}

func (t *findPrimaryOpenTimeTool) Name() string { return findPrimaryOpenTimeToolName }
func (t *findPrimaryOpenTimeTool) Declaration() provider.ToolDeclaration {
	return provider.ToolDeclaration{Name: t.Name(), Parameters: agent.DeriveSchema(findPrimaryOpenTimeArgs{}), Description: "Find earliest candidate slots in each free gap on the primary calendar only, as a snapshot, not a booking guarantee. Ask the user for missing times or time zone; never invent them. Window maximum is seven elapsed days."}
}

//nolint:cyclop // Validate the supported JSON numeric types before any provider call.
func (t *findPrimaryOpenTimeTool) Execute(ctx context.Context, _, _ string, args map[string]any) (string, error) {
	r := google.OpenTimeRequest{}
	r.StartTime, _ = args["start_time"].(string)
	r.EndTime, _ = args["end_time"].(string)
	r.TimeZone, _ = args["time_zone"].(string)
	switch v := args["duration_minutes"].(type) {
	case int:
		r.DurationMinutes = v
	case int64:
		if v >= 1 && v <= 10080 {
			r.DurationMinutes = int(v)
		}
	case float64:
		if v >= 1 && v <= 10080 && math.Trunc(v) == v {
			r.DurationMinutes = int(v)
		}
	}
	if _, _, _, err := google.ValidateOpenTimeRequest(r); err != nil {
		return "", fmt.Errorf("find primary calendar open time: %w", err)
	}
	result, err := t.find(ctx, t.secretsRoot, r)
	if err != nil {
		return "", fmt.Errorf("find primary calendar open time: %w", err)
	}
	data, err := json.Marshal(result)
	if err != nil {
		return "", fmt.Errorf("encode calendar availability: %w", err)
	}
	return string(data), nil
}
