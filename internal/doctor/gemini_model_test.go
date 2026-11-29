//nolint:testpackage // Exercises unexported probe helpers and fixtures.
package doctor

import (
	"errors"
	"strings"
	"testing"

	"github.com/allthingscode/gobot/internal/config"
)

//nolint:gocognit,cyclop,paralleltest // The matrix checks aggregate results while isolating process environment.
func TestGetResultsGeminiModel(t *testing.T) {
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GEMINI_API_KEY", "")
	tests := []struct {
		name, key, model, wantModel string
		probeErr                    error
		wantOK, present             bool
	}{
		{"configured success", "test-key", "custom-model", "custom-model", nil, true, true},
		{"configured not found", "test-key", "missing-model", "missing-model", errors.New("404 model not found"), false, true},
		{"default model", "test-key", "", config.DefaultGeminiModel, nil, true, true},
		{"missing key", "", "custom-model", "", nil, false, false},
	}
	//nolint:paralleltest // The parent isolates process environment.
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := doctorTestCfg(t)
			cfg.Providers.Gemini.APIKey = tc.key
			cfg.Agents.Defaults.Model = tc.model
			var gotKey, gotModel string
			results := GetResults(cfg, &Probes{ProbeGemini: func(key, model string) error { gotKey, gotModel = key, model; return tc.probeErr }})
			found := false
			for _, result := range results {
				if result.Name == "gemini live" {
					found = true
					if gotKey != tc.key || gotModel != tc.wantModel || result.OK != tc.wantOK || result.Critical || !strings.Contains(result.Detail, tc.wantModel) {
						t.Errorf("probe key=%q model=%q result=%+v", gotKey, gotModel, result)
					}
					if tc.probeErr != nil && (!strings.Contains(result.Detail, "404") || !strings.Contains(result.Remediation, "agents.defaults.model") || !strings.Contains(result.Remediation, "key and quota")) {
						t.Errorf("missing failure guidance: %+v", result)
					}
				}
			}
			if found != tc.present {
				t.Errorf("found=%v, want %v", found, tc.present)
			}
		})
	}
}

func TestGeminiProbeRedactsKey(t *testing.T) {
	t.Parallel()
	result := checkGeminiLive("secret-key", "model", func(_, _ string) error { return errors.New("bad secret-key") })
	if strings.Contains(result.Detail, "secret-key") || !strings.Contains(result.Detail, "[redacted]") {
		t.Errorf("detail: %q", result.Detail)
	}
}
