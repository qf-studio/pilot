package main

import (
	"os"
	"strings"
	"testing"
)

// TestControlRoutesStartSitePollingMode is a GH-7052 tripwire: polling mode
// must build its gateway with cfg.NewGatewayServer, the one function that
// sets the read auth AND the control token before the routes are
// registered. A start site that goes back to gateway.NewServerWithAuth
// silently drops the control token (the GH-4784 mistake of a config field
// wired to nothing). config.TestControlRoutesNewGatewayServer covers what
// the function serves.
func TestControlRoutesStartSitePollingMode(t *testing.T) {
	content, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	src := string(content)
	if n := strings.Count(src, "gwServer = cfg.NewGatewayServer(cfg.Gateway)"); n != 1 {
		t.Fatalf("main.go builds the polling-mode gateway with cfg.NewGatewayServer %d times, want 1", n)
	}
	for _, bad := range []string{"gateway.NewServerWithAuth(", "gateway.NewServer("} {
		if strings.Contains(src, bad) {
			t.Fatalf("main.go calls %s — build the gateway with cfg.NewGatewayServer so the control token is set", bad)
		}
	}
}
