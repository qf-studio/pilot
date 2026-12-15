package main

import (
	"net"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/qf-studio/pilot/internal/config"
)

// TestWriteTokenBillingModeCLI: the POST of pilot billing-mode set carries
// the write token when the config has one, else the read token; the GET of
// pilot billing-mode status always carries the read token (GH-7083).
func TestWriteTokenBillingModeCLI(t *testing.T) {
	const (
		readToken  = "test-gateway-token"
		writeToken = "test-write-token-gh7083"
	)
	cases := []struct {
		name       string
		writeToken string
		wantPost   string
	}{
		{name: "write token set", writeToken: writeToken, wantPost: "Bearer " + writeToken},
		{name: "no write token", writeToken: "", wantPost: "Bearer " + readToken},
		{name: "write token of spaces only", writeToken: "   ", wantPost: "Bearer " + readToken},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := newBillingTestGateway(t)
			host, portStr, err := net.SplitHostPort(g.srv.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			port, err := strconv.Atoi(portStr)
			if err != nil {
				t.Fatal(err)
			}
			cfg := config.DefaultConfig()
			cfg.Gateway.Host = host
			cfg.Gateway.Port = port
			cfg.Auth.Type = "api-token"
			cfg.Auth.Token = readToken
			cfg.Auth.WriteToken = tc.writeToken
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := config.Save(cfg, path); err != nil {
				t.Fatalf("save config: %v", err)
			}
			old := cfgFile
			cfgFile = path
			t.Cleanup(func() { cfgFile = old })

			if out, exit := runBillingModeCmd(t, "set", "api_key"); exit != 0 {
				t.Fatalf("set exit %d: %s", exit, out)
			}
			if out, exit := runBillingModeCmd(t, "status"); exit != 0 {
				t.Fatalf("status exit %d: %s", exit, out)
			}

			g.mu.Lock()
			defer g.mu.Unlock()
			if len(g.auth) != 2 {
				t.Fatalf("gateway got %d requests, want 2", len(g.auth))
			}
			if g.auth[0] != tc.wantPost {
				t.Errorf("POST Authorization = %q, want %q", g.auth[0], tc.wantPost)
			}
			if g.auth[1] != "Bearer "+readToken {
				t.Errorf("GET Authorization = %q, want the read token", g.auth[1])
			}
		})
	}
}
