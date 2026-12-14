package config

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/gateway"
)

const (
	controlTestReadToken    = "test-read-token-gh7052"
	controlTestControlToken = "test-control-token-gh7052"
)

// controlTestConfig returns a config with the read token, the control token
// and run_as_user; a test case removes one condition.
func controlTestConfig() *Config {
	cfg := DefaultConfig()
	cfg.Gateway = &gateway.Config{Host: "127.0.0.1", Port: 9090}
	cfg.Auth = &gateway.AuthConfig{Type: gateway.AuthTypeAPIToken, Token: controlTestReadToken, ControlToken: controlTestControlToken}
	cfg.Executor = &executor.BackendConfig{ClaudeCode: &executor.ClaudeCodeConfig{RunAsUser: "pilot-agent"}}
	return cfg
}

func TestGatewayControlToken(t *testing.T) {
	cases := []struct {
		name       string
		edit       func(c *Config)
		wantToken  string
		wantReason string
	}{
		{name: "all conditions", edit: func(c *Config) {}, wantToken: controlTestControlToken},
		{name: "nil auth", edit: func(c *Config) { c.Auth = nil }, wantReason: "no control token"},
		{name: "no control token", edit: func(c *Config) { c.Auth.ControlToken = "" }, wantReason: "no control token"},
		{name: "auth type claude-code", edit: func(c *Config) { c.Auth.Type = gateway.AuthTypeClaudeCode }, wantReason: "auth type is not api-token"},
		{name: "empty read token", edit: func(c *Config) { c.Auth.Token = "" }, wantReason: "auth type is not api-token"},
		{name: "no run_as_user", edit: func(c *Config) { c.Executor.ClaudeCode.RunAsUser = "" }, wantReason: "no run_as_user"},
		{name: "blank run_as_user", edit: func(c *Config) { c.Executor.ClaudeCode.RunAsUser = "  " }, wantReason: "no run_as_user"},
		{name: "no claude_code block", edit: func(c *Config) { c.Executor.ClaudeCode = nil }, wantReason: "no run_as_user"},
		{name: "no executor block", edit: func(c *Config) { c.Executor = nil }, wantReason: "no run_as_user"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := controlTestConfig()
			tc.edit(cfg)
			token, reason := cfg.GatewayControlToken()
			if token != tc.wantToken || reason != tc.wantReason {
				t.Fatalf("GatewayControlToken() = (%q, %q), want (%q, %q)", token, reason, tc.wantToken, tc.wantReason)
			}
			for _, tok := range []string{controlTestControlToken, controlTestReadToken} {
				if strings.Contains(reason, tok) {
					t.Fatalf("reason %q holds a token", reason)
				}
			}
		})
	}
}

func TestGatewayControlTokenValidate(t *testing.T) {
	cases := []struct {
		name    string
		edit    func(c *Config)
		wantErr string
	}{
		{name: "valid", edit: func(c *Config) {}},
		{name: "no control token", edit: func(c *Config) { c.Auth.ControlToken = "" }},
		{name: "type claude-code", edit: func(c *Config) { c.Auth.Type = gateway.AuthTypeClaudeCode }, wantErr: "auth.control_token needs auth.type api-token"},
		{name: "type claude-code and no token", edit: func(c *Config) { c.Auth.Type = gateway.AuthTypeClaudeCode; c.Auth.Token = "" }, wantErr: "auth.control_token needs auth.type api-token"},
		{name: "empty token", edit: func(c *Config) { c.Auth.Token = "" }, wantErr: "auth.control_token needs auth.token"},
		{name: "equal to token", edit: func(c *Config) { c.Auth.ControlToken = c.Auth.Token }, wantErr: "auth.control_token must differ from auth.token"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := controlTestConfig()
			tc.edit(cfg)
			err := cfg.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Validate() = %v, want an error with %q", err, tc.wantErr)
			}
			for _, tok := range []string{controlTestControlToken, controlTestReadToken} {
				if strings.Contains(err.Error(), tok) {
					t.Fatalf("Validate() error %q holds a token value", err)
				}
			}
		})
	}
}

// controlPost sends a POST to path of h from a loopback address.
func controlPost(h http.Handler, path, bearer string) int {
	req := httptest.NewRequest(http.MethodPost, path, nil)
	req.RemoteAddr = "127.0.0.1:40000"
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

// TestControlRoutesNewGatewayServer goes through NewGatewayServer, the one
// function both start sites build the gateway with (gateway mode in
// internal/pilot/pilot.go, polling mode in cmd/pilot/main.go).
func TestControlRoutesNewGatewayServer(t *testing.T) {
	cases := []struct {
		name         string
		edit         func(c *Config)
		skipValidate bool
		wantOn       bool
	}{
		{name: "all conditions", edit: func(c *Config) {}, wantOn: true},
		{name: "no control token", edit: func(c *Config) { c.Auth.ControlToken = "" }},
		{name: "no run_as_user", edit: func(c *Config) { c.Executor.ClaudeCode.RunAsUser = "" }},
		{name: "claude-code with a control token, Validate skipped", edit: func(c *Config) { c.Auth.Type = gateway.AuthTypeClaudeCode }, skipValidate: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := controlTestConfig()
			tc.edit(cfg)
			if !tc.skipValidate {
				if err := cfg.Validate(); err != nil {
					t.Fatalf("Validate() = %v", err)
				}
			}
			h := cfg.NewGatewayServer(cfg.Gateway).Handler()

			for _, bearer := range []string{"", controlTestReadToken, controlTestControlToken} {
				ping := controlPost(h, "/api/v1/control/ping", bearer)
				unknown := controlPost(h, "/api/v1/no-such-path", bearer)
				switch {
				case tc.wantOn && bearer == controlTestControlToken:
					if ping != http.StatusOK {
						t.Errorf("POST ping with the control token = %d, want 200", ping)
					}
				case tc.wantOn:
					if ping != http.StatusUnauthorized {
						t.Errorf("POST ping with bearer %q = %d, want 401", bearer, ping)
					}
				default:
					if ping != unknown {
						t.Errorf("bearer %q: POST ping = %d, POST /api/v1/no-such-path = %d, want the same", bearer, ping, unknown)
					}
				}
			}
		})
	}
}

// TestControlRoutesValidateClaudeCode: a control token with the type
// claude-code fails Validate, and with Validate skipped the routes are still
// absent (covered in TestControlRoutesNewGatewayServer).
func TestControlRoutesValidateClaudeCode(t *testing.T) {
	cfg := controlTestConfig()
	cfg.Auth = &gateway.AuthConfig{Type: gateway.AuthTypeClaudeCode, ControlToken: controlTestControlToken}
	if err := cfg.Validate(); err == nil {
		t.Fatal("Validate() = nil for claude-code with a control token, want an error")
	}
	if token, reason := cfg.GatewayControlToken(); token != "" {
		t.Fatalf("GatewayControlToken() = (%q, %q), want no token", token, reason)
	}
}
