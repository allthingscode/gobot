//nolint:testpackage // exercises startup coordination
package app

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/allthingscode/gobot/internal/config"
	agentctx "github.com/allthingscode/gobot/internal/context"
	"github.com/allthingscode/gobot/internal/dashboard"
)

//nolint:paralleltest,gocognit // captures logger and exercises listener variants
func TestSSEStartupResult(t *testing.T) {
	cases := []struct {
		name, address, token, host string
		gateway, management        bool
	}{
		{"gateway off", "127.0.0.1:0", "secret", coverageLoopback, false, false},
		{"both on", "127.0.0.1:0", "secret", coverageLoopback, true, true},
		{"management off", "127.0.0.1:0", "secret", coverageLoopback, true, false},
		{"rewritten", "0.0.0.0:0", "", coverageLoopback, false, false},
		{"ipv6", "[::1]:0", "secret", "::1", false, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "ipv6" {
				l, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "[::1]:0")
				if err != nil {
					t.Skip("IPv6 unavailable")
				}
				_ = l.Close()
			}
			ctx, cancel := context.WithCancel(context.Background())
			var wg sync.WaitGroup
			hub := dashboard.NewHub(10)
			defer hub.Close()
			defer func() { cancel(); wg.Wait() }()
			errs := make(chan error, 2)
			addr, err := StartDashboard(ctx, tc.address, tc.token, hub, &wg, errs)
			if err != nil {
				t.Fatal(err)
			}
			host, port, err := net.SplitHostPort(addr)
			if err != nil || host != tc.host || port == "0" || port == "" {
				t.Fatalf("actual address %q: %v", addr, err)
			}
			client := &http.Client{Timeout: 2 * time.Second}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/", http.NoBody)
			if err != nil {
				t.Fatal(err)
			}
			if tc.token != "" {
				req.Header.Set("Authorization", "Bearer "+tc.token)
			}
			response, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			if response.StatusCode != http.StatusOK {
				t.Fatalf("status %v", response.Status)
			}
			cfg := &config.Config{Runtime: config.RuntimeConfig{StorageRoot: t.TempDir()}}
			cfg.Gateway.Enabled = tc.gateway
			cfg.Gateway.DashboardEnabled = tc.management
			cfg.Gateway.Host = coverageLoopback
			cfg.Gateway.Port = 1234
			ready := NewReadiness()
			if tc.gateway {
				ready.SetReady()
			}
			var logs, banner bytes.Buffer
			old := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			defer slog.SetDefault(old)
			publishStartupReady(ctx, cfg, ready, time.Now(), nil, &banner, time.Second, addr)
			if !strings.Contains(banner.String(), "SSE Dashboard: http://"+addr+"/") || strings.Contains(banner.String(), tc.token) && tc.token != "" || !strings.Contains(logs.String(), "dashboard_enabled=true") {
				t.Fatalf("banner/log mismatch: %s %s", banner.String(), logs.String())
			}
		})
	}
}

//nolint:paralleltest // captures the default logger
func TestSSEBindFailureDoesNotPublish(t *testing.T) {
	occupied, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", coverageLoopback+":0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = occupied.Close() }()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	hub := dashboard.NewHub(10)
	defer hub.Close()
	errs := make(chan error, 2)
	addr, err := StartDashboard(ctx, occupied.Addr().String(), "secret", hub, &wg, errs)
	if err == nil || addr != "" {
		t.Fatalf("bind result %q %v", addr, err)
	}
	var banner, logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	result := waitForShutdownTrigger(ctx, cancel, &wg, errs, nil, make(chan os.Signal), time.Second)
	if result == nil || !strings.Contains(result.Error(), "dashboard") || banner.Len() != 0 || strings.Contains(logs.String(), "startup ready") {
		t.Fatalf("failure was not propagated: %v %s", result, logs.String())
	}
}

//nolint:paralleltest // captures process stdout and the default logger
func TestSSEOccupiedPortStopsStartup(t *testing.T) {
	occupied, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", coverageLoopback+":0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = occupied.Close() }()
	cfg := &config.Config{Runtime: config.RuntimeConfig{StorageRoot: t.TempDir()}}
	t.Cleanup(func() {
		if err := agentctx.EvictCheckpointManagerForTest(cfg.StorageRoot()); err != nil {
			t.Errorf("evict checkpoint manager: %v", err)
		}
	})
	cfg.Gateway.WebAddr = occupied.Addr().String()
	hub := dashboard.NewHub(10)
	defer hub.Close()
	stack := &AgentStack{Runner: &AgentRunner{}}
	var logs bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	defer slog.SetDefault(old)
	output := captureTelegramStartupOutput(t)
	err = runInitializedAgentLoop(context.Background(), cfg, stack, nil, hub, nil, nil, time.Now(), nil)
	stdout := output()
	if err == nil || !strings.Contains(err.Error(), "dashboard") || stdout != "" || strings.Contains(logs.String(), "gobot: startup ready") {
		t.Fatalf("unexpected startup result: %v, stdout=%q logs=%s", err, stdout, logs.String())
	}
	if _, err := os.Stat(startupMarkerPath(cfg.StorageRoot())); !os.IsNotExist(err) {
		t.Fatalf("startup marker exists: %v", err)
	}
}
