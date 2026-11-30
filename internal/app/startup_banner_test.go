//nolint:testpackage // Tests the unexported startup banner formatting seam.
package app

import (
	"bytes"
	"strings"
	"testing"

	"github.com/allthingscode/gobot/internal/config"
)

func TestPrintStartupBannerToDashboardAddress(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		gateway       config.GatewayConfig
		wantDashboard string
		sse           string
		wantSSE       string
	}{
		{
			name: "enabled dashboard uses gateway IPv4 address",
			gateway: config.GatewayConfig{
				Enabled: true, DashboardEnabled: true, Host: "127.0.0.1", Port: 18790, WebAddr: "127.0.0.1:7331",
			},
			wantDashboard: "http://127.0.0.1:18790/dash/",
			sse:           "127.0.0.1:7331", wantSSE: "http://127.0.0.1:7331/",
		},
		{
			name: "enabled dashboard brackets IPv6 gateway host",
			gateway: config.GatewayConfig{
				Enabled: true, DashboardEnabled: true, Host: "[::1]", Port: 18790,
			},
			wantDashboard: "http://[::1]:18790/dash/",
		},
		{
			name: "separate SSE listener does not enable management dashboard",
			gateway: config.GatewayConfig{
				Enabled: true, DashboardEnabled: false, Host: "127.0.0.1", Port: 18790, WebAddr: "127.0.0.1:7331",
			},
			wantDashboard: "disabled",
			sse:           "127.0.0.1:7331", wantSSE: "http://127.0.0.1:7331/",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := &config.Config{Gateway: tt.gateway}
			var output bytes.Buffer
			printStartupBannerTo(&output, cfg, nil, tt.sse)

			if got := output.String(); !strings.Contains(got, "  Dashboard: "+tt.wantDashboard+"\n") {
				t.Fatalf("banner missing dashboard address %q:\n%s", tt.wantDashboard, got)
			}
			wantSSE := tt.wantSSE
			if wantSSE == "" {
				wantSSE = "disabled"
			}
			if !strings.Contains(output.String(), "  SSE Dashboard: "+wantSSE+"\n") {
				t.Fatalf("missing SSE dashboard: %s", output.String())
			}

		})
	}
}
