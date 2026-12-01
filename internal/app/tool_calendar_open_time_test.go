//nolint:testpackage // Exercises the injected tool dependency.
package app

import (
	"context"
	"testing"

	"github.com/allthingscode/gobot/internal/integrations/google"
)

func TestOpenTimeToolValidation(t *testing.T) {
	t.Parallel()
	called := false
	tool := findPrimaryOpenTimeTool{find: func(context.Context, string, google.OpenTimeRequest) (google.OpenTimeResult, error) {
		called = true
		return google.OpenTimeResult{}, nil
	}}
	for _, duration := range []any{nil, 0, 1.5, "60", 10081} {
		called = false
		_, err := tool.Execute(context.Background(), "", "", map[string]any{"start_time": "2026-01-01T00:00:00Z", "end_time": "2026-01-01T04:00:00Z", "time_zone": "UTC", "duration_minutes": duration})
		if err == nil || called {
			t.Errorf("accepted %v", duration)
		}
	}
	_, err := tool.Execute(context.Background(), "", "", map[string]any{"start_time": "2026-01-01T00:00:00Z", "end_time": "2026-01-01T04:00:00Z", "time_zone": "UTC", "duration_minutes": float64(60)})
	if err != nil || !called {
		t.Fatalf("valid request: %v", err)
	}
}
