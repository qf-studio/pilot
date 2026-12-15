package config

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
		{name: "empty read token", edit: func(c *Config) { c.Auth.Token = "" }, wantReason: "no read token"},
		{name: "control token equals the read token", edit: func(c *Config) { c.Auth.ControlToken = c.Auth.Token }, wantReason: "control token equals the read token"},
		{name: "control token with a space at its end", edit: func(c *Config) { c.Auth.ControlToken += " " }, wantReason: "control token has a space at its start or end"},
		{name: "control token with a tab at its start", edit: func(c *Config) { c.Auth.ControlToken = "\t" + c.Auth.ControlToken }, wantReason: "control token has a space at its start or end"},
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
		{name: "space at its end", edit: func(c *Config) { c.Auth.ControlToken += " " }, wantErr: "auth.control_token has a space at its start or end"},
		{name: "space at its start", edit: func(c *Config) { c.Auth.ControlToken = " " + c.Auth.ControlToken }, wantErr: "auth.control_token has a space at its start or end"},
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
		{name: "control token equal to the read token, Validate skipped", edit: func(c *Config) { c.Auth.ControlToken = c.Auth.Token }, skipValidate: true},
		{name: "control token with a space at its end, Validate skipped", edit: func(c *Config) { c.Auth.ControlToken += " " }, skipValidate: true},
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
					// GH-7082: with the routes off each control path answers
					// 404 before the read token is checked.
					if ping != http.StatusNotFound {
						t.Errorf("bearer %q: POST ping = %d with the routes off, want 404", bearer, ping)
					}
				}
			}
			// A client trims its token value: with a token that has a space
			// the trimmed value must not open a route either.
			if trimmed := strings.TrimSpace(cfg.Auth.ControlToken); !tc.wantOn && trimmed != "" {
				if got := controlPost(h, "/api/v1/control/ping", trimmed); got != http.StatusNotFound {
					t.Errorf("POST ping with the trimmed control token = %d, want 404", got)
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

// TestCheckEnvVarReferencesSkipsComments: a comment line is no env
// reference (GH-7082), so the commented token keys of the example config
// load with no environment value.
func TestCheckEnvVarReferencesSkipsComments(t *testing.T) {
	const unset = "PILOT_TEST_GH7082_UNSET"
	cases := []struct {
		name    string
		line    string
		wantErr bool
	}{
		{name: "comment line", line: "# token: \"${" + unset + "}\""},
		{name: "indented comment line", line: "  # control_token: \"${" + unset + "}\""},
		{name: "comment after a tab", line: "\t#token: $" + unset},
		{name: "key line", line: "  token: \"${" + unset + "}\"", wantErr: true},
		{name: "key line with a comment after the value", line: "  token: \"${" + unset + "}\" # not a comment line", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.Unsetenv(unset); err != nil {
				t.Fatal(err)
			}
			err := checkEnvVarReferences("auth:\n" + tc.line + "\n")
			if (err != nil) != tc.wantErr {
				t.Fatalf("checkEnvVarReferences(%q) = %v, want error %v", tc.line, err, tc.wantErr)
			}
		})
	}

	t.Run("comment lines of the example config", func(t *testing.T) {
		raw, err := os.ReadFile(filepath.Join("..", "..", "configs", "pilot.example.yaml"))
		if err != nil {
			t.Fatalf("read the example config: %v", err)
		}
		var lines []string
		for _, l := range strings.Split(string(raw), "\n") {
			if strings.Contains(l, "${PILOT_GATEWAY_TOKEN}") || strings.Contains(l, "${PILOT_CONTROL_TOKEN}") {
				if !strings.HasPrefix(strings.TrimSpace(l), "#") {
					t.Fatalf("example line %q is no comment line: the case proves nothing", l)
				}
				lines = append(lines, l)
			}
		}
		if len(lines) != 2 {
			t.Fatalf("example config has %d comment lines of token and control_token, want 2", len(lines))
		}
		for _, name := range []string{"PILOT_GATEWAY_TOKEN", "PILOT_CONTROL_TOKEN"} {
			t.Setenv(name, "")
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
		path := filepath.Join(t.TempDir(), "config.yaml")
		content := "auth:\n  type: \"claude-code\"\n" + strings.Join(lines, "\n") + "\n"
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(path); err != nil {
			t.Fatalf("Load of the comment lines of the example config: %v", err)
		}
	})
}
