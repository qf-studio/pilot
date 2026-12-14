package pilot

import (
	"os"
	"strings"
	"testing"
)

// TestControlRoutesStartSiteGatewayMode is a GH-7052 tripwire: gateway mode
// must build its gateway with cfg.NewGatewayServer, the one function that
// sets the read auth AND the control token before the routes are
// registered. config.TestControlRoutesNewGatewayServer covers what the
// function serves.
func TestControlRoutesStartSiteGatewayMode(t *testing.T) {
	content, err := os.ReadFile("pilot.go")
	if err != nil {
		t.Fatalf("read pilot.go: %v", err)
	}
	src := string(content)
	if n := strings.Count(src, "p.gateway = cfg.NewGatewayServer(gatewayCfg)"); n != 1 {
		t.Fatalf("pilot.go builds the gateway with cfg.NewGatewayServer %d times, want 1", n)
	}
	for _, bad := range []string{"gateway.NewServerWithAuth(", "gateway.NewServer("} {
		if strings.Contains(src, bad) {
			t.Fatalf("pilot.go calls %s — build the gateway with cfg.NewGatewayServer so the control token is set", bad)
		}
	}
}
