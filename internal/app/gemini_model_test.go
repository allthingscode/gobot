//nolint:testpackage // Exercises unexported HTTP injection and heartbeat helpers.
package app

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/allthingscode/gobot/internal/config"
	"github.com/allthingscode/gobot/internal/doctor"
)

type geminiRoundTrip func(*http.Request) (*http.Response, error)

func (f geminiRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLiveGeminiProbeUsesModel(t *testing.T) {
	t.Parallel()
	var path string
	client := &http.Client{Transport: geminiRoundTrip(func(r *http.Request) (*http.Response, error) {
		path = r.URL.Path
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"candidates":[]}`)), Request: r}, nil
	})}
	if err := liveProbesList(client).ProbeGemini("test-key", "custom-model"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(path, "/models/custom-model:generateContent") {
		t.Errorf("request path = %q", path)
	}
}

func TestHeartbeatGeminiUsesDefaultModel(t *testing.T) {
	t.Parallel()
	var key, model string
	hb := &HeartbeatRunner{apiKey: "test-key", probes: &doctor.Probes{ProbeGemini: func(k, m string) error { key, model = k, m; return nil }}}
	if failures := hb.probeGemini(); len(failures) != 0 {
		t.Fatalf("failures: %v", failures)
	}
	if key != "test-key" || model != config.DefaultGeminiModel {
		t.Errorf("key=%q model=%q", key, model)
	}
}
