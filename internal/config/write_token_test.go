package config

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/adapters/web"
	"github.com/qf-studio/pilot/internal/approval"
	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/gateway"
)

const writeTestWriteToken = "test-write-token-gh7083"

// writeTestConfig returns a valid config with the read token, the control
// token, run_as_user and the write token; a test case edits one key.
func writeTestConfig() *Config {
	cfg := controlTestConfig()
	cfg.Auth.WriteToken = writeTestWriteToken
	return cfg
}

func TestWriteTokenValidate(t *testing.T) {
	cases := []struct {
		name    string
		edit    func(c *Config)
		wantErr string
	}{
		{name: "valid", edit: func(c *Config) {}},
		{name: "valid with no control token", edit: func(c *Config) { c.Auth.ControlToken = "" }},
		{name: "empty means off", edit: func(c *Config) { c.Auth.WriteToken = "" }},
		{name: "spaces only means off", edit: func(c *Config) { c.Auth.WriteToken = "  \t " }},
		{name: "spaces only with claude-code", edit: func(c *Config) {
			c.Auth = &gateway.AuthConfig{Type: gateway.AuthTypeClaudeCode, WriteToken: "   "}
		}},
		{name: "type claude-code", edit: func(c *Config) {
			c.Auth = &gateway.AuthConfig{Type: gateway.AuthTypeClaudeCode, WriteToken: writeTestWriteToken}
		}, wantErr: "auth.write_token needs auth.type api-token"},
		{name: "empty token", edit: func(c *Config) { c.Auth.Token = ""; c.Auth.ControlToken = "" }, wantErr: "auth.write_token needs auth.token"},
		{name: "equal to token", edit: func(c *Config) { c.Auth.WriteToken = c.Auth.Token }, wantErr: "auth.write_token must differ from auth.token"},
		{name: "equal to control token", edit: func(c *Config) { c.Auth.WriteToken = c.Auth.ControlToken }, wantErr: "auth.write_token must differ from auth.control_token"},
		{name: "space at its end", edit: func(c *Config) { c.Auth.WriteToken += " " }, wantErr: "auth.write_token has a space at its start or end"},
		{name: "tab at its start", edit: func(c *Config) { c.Auth.WriteToken = "\t" + c.Auth.WriteToken }, wantErr: "auth.write_token has a space at its start or end"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := writeTestConfig()
			tc.edit(cfg)
			err := cfg.Validate()
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() = %v, want nil", err)
				}
				if got := cfg.GatewayWriteToken(); strings.TrimSpace(cfg.Auth.WriteToken) == "" && got != "" {
					t.Fatalf("GatewayWriteToken() = %q for an empty value, want off", got)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("Validate() = %v, want an error with %q", err, tc.wantErr)
			}
			for _, tok := range []string{writeTestWriteToken, controlTestControlToken, controlTestReadToken} {
				if strings.Contains(err.Error(), tok) {
					t.Fatalf("Validate() error %q holds a token value", err)
				}
			}
		})
	}
}

func TestWriteTokenGatewayWriteToken(t *testing.T) {
	cases := []struct {
		name string
		edit func(c *Config)
		want string
	}{
		{name: "set", edit: func(c *Config) {}, want: writeTestWriteToken},
		{name: "set with no control token", edit: func(c *Config) { c.Auth.ControlToken = "" }, want: writeTestWriteToken},
		{name: "empty", edit: func(c *Config) { c.Auth.WriteToken = "" }},
		{name: "spaces only", edit: func(c *Config) { c.Auth.WriteToken = "   " }},
		{name: "nil auth", edit: func(c *Config) { c.Auth = nil }},
		{name: "claude-code", edit: func(c *Config) { c.Auth.Type = gateway.AuthTypeClaudeCode }},
		{name: "no read token", edit: func(c *Config) { c.Auth.Token = "" }},
		{name: "equal to the read token", edit: func(c *Config) { c.Auth.WriteToken = c.Auth.Token }},
		{name: "equal to the control token", edit: func(c *Config) { c.Auth.WriteToken = c.Auth.ControlToken }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := writeTestConfig()
			tc.edit(cfg)
			if got := cfg.GatewayWriteToken(); got != tc.want {
				t.Fatalf("GatewayWriteToken() = %q, want %q", got, tc.want)
			}
		})
	}
}

// writeTestBilling is a BillingOverrideSource that counts the sets.
type writeTestBilling struct {
	mu   sync.Mutex
	sets int
}

func (b *writeTestBilling) BillingOverride() executor.BillingOverrideStatus {
	return executor.BillingOverrideStatus{Mode: "subscription", Source: "config", ConfigMode: "subscription"}
}

func (b *writeTestBilling) SetBillingOverride(string, time.Time, string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sets++
	return nil
}

func (b *writeTestBilling) ClearBillingOverride(string) error { return nil }

func (b *writeTestBilling) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sets
}

// writeTestChat is a ChatAPI with no behaviour: it makes the chat routes
// exist.
type writeTestChat struct{}

func (writeTestChat) Dispatch(context.Context, web.DispatchRequest) (int64, error) { return 0, nil }
func (writeTestChat) Events(string, int64) ([]web.Event, int64)                    { return nil, 0 }
func (writeTestChat) Projects() []web.ProjectSummary                               { return nil }
func (writeTestChat) ActiveProjectID(string) string                                { return "" }

// writeTestRecorder is a DecisionRecorder; with no dashboard store the
// decision route answers 503 before it is called.
type writeTestRecorder struct{}

func (writeTestRecorder) RecordDecision(context.Context, string, approval.Decision, string) error {
	return nil
}

// writeTestWire sets the sources of the four routes on s.
func writeTestWire(s *gateway.Server, billing *writeTestBilling) http.Handler {
	s.SetBillingOverrideSource(billing)
	s.SetChatAPI(writeTestChat{})
	s.SetDecisionRecorder(writeTestRecorder{})
	return s.Handler()
}

// writeTestBaseline is the server as NewGatewayServer built it before
// GH-7083: the read auth and the control token, no write token.
func writeTestBaseline(t *testing.T, cfg *Config) (http.Handler, *writeTestBilling) {
	t.Helper()
	s := gateway.NewServerWithAuth(cfg.Gateway, cfg.GatewayAuthConfig())
	s.SetControlToken(cfg.GatewayControlToken())
	billing := &writeTestBilling{}
	return writeTestWire(s, billing), billing
}

// writeTestStateRoutes are the four routes that change state, each with a
// valid body and its answer of today with the sources of writeTestWire:
// the billing source sets the mode (200); the decision route has no
// dashboard store, the learnings route no store and the chat route no
// daemon context (Start has not run), so each answers 503 from its handler.
var writeTestStateRoutes = []struct {
	name, path, body string
	today            int
}{
	{name: "approval decision", path: "/api/v1/approvals/req-gh7083/decision", body: `{"decision":"approve","by":"tester"}`, today: http.StatusServiceUnavailable},
	{name: "billing mode", path: "/api/v1/billing-mode", body: `{"mode":"api_key","set_by":"gateway"}`, today: http.StatusOK},
	{name: "learnings", path: "/api/v1/learnings", body: `{"kind":"console_review","reason":"keep tests small","project":"pilot","by":"tester"}`, today: http.StatusServiceUnavailable},
	{name: "chat messages", path: "/api/v1/chat/messages", body: `{"conversationId":"c1","text":"hi"}`, today: http.StatusServiceUnavailable},
}

// writeTestDo sends method to path of h from a loopback address.
func writeTestDo(h http.Handler, method, path, body, bearer string) (int, string) {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.RemoteAddr = "127.0.0.1:40000"
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// TestWriteTokenOffRoutesAsToday: through NewGatewayServer with no write
// token (absent, empty, spaces only), each of the four routes answers the
// read token as the server built before GH-7083.
func TestWriteTokenOffRoutesAsToday(t *testing.T) {
	for _, value := range []string{"", "   "} {
		cfg := writeTestConfig()
		cfg.Auth.WriteToken = value
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate() with write token %q = %v", value, err)
		}
		writeTestAssertAsToday(t, cfg)
	}
}

// writeTestAssertAsToday checks that each state route of NewGatewayServer
// answers the read token as the baseline server does.
func writeTestAssertAsToday(t *testing.T, cfg *Config) {
	t.Helper()
	billing := &writeTestBilling{}
	h := writeTestWire(cfg.NewGatewayServer(cfg.Gateway), billing)
	base, baseBilling := writeTestBaseline(t, cfg)
	for _, rt := range writeTestStateRoutes {
		got, gotBody := writeTestDo(h, http.MethodPost, rt.path, rt.body, controlTestReadToken)
		want, wantBody := writeTestDo(base, http.MethodPost, rt.path, rt.body, controlTestReadToken)
		if got != rt.today || want != rt.today {
			t.Errorf("%s with the read token = %d %q (baseline %d %q), want %d as today", rt.name, got, gotBody, want, wantBody, rt.today)
		}
	}
	if billing.count() != baseBilling.count() || billing.count() != 1 {
		t.Errorf("billing sets = %d, baseline %d, want 1", billing.count(), baseBilling.count())
	}
}

// TestWriteTokenOnRoutes: through NewGatewayServer with a write token, each
// of the four routes takes the write token, refuses the read token with
// 403 write_token_required, and leaves no header and the control token at
// the 401 of the middleware (it accepts the read and the write token only).
func TestWriteTokenOnRoutes(t *testing.T) {
	cfg := writeTestConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() = %v", err)
	}
	billing := &writeTestBilling{}
	h := writeTestWire(cfg.NewGatewayServer(cfg.Gateway), billing)

	for _, rt := range writeTestStateRoutes {
		t.Run(rt.name, func(t *testing.T) {
			if got, body := writeTestDo(h, http.MethodPost, rt.path, rt.body, writeTestWriteToken); got != rt.today {
				t.Errorf("write token = %d %q, want %d (the answer of the handler)", got, body, rt.today)
			}
			got, body := writeTestDo(h, http.MethodPost, rt.path, rt.body, controlTestReadToken)
			if got != http.StatusForbidden || strings.TrimSpace(body) != `{"error":"this route needs the write token","code":"write_token_required"}` {
				t.Errorf("read token = %d %q, want 403 write_token_required", got, body)
			}
			if got, _ := writeTestDo(h, http.MethodPost, rt.path, rt.body, ""); got != http.StatusUnauthorized {
				t.Errorf("no header = %d, want 401", got)
			}
			// Decision: the control token is no token of the API group (the
			// middleware takes the read and the write token only), so it is
			// refused with the 401 of the middleware and never reaches the
			// handler.
			if got, _ := writeTestDo(h, http.MethodPost, rt.path, rt.body, controlTestControlToken); got != http.StatusUnauthorized {
				t.Errorf("control token = %d, want the 401 of the middleware", got)
			}
		})
	}
	if billing.count() != 1 {
		t.Errorf("billing sets = %d, want 1 (the write token only)", billing.count())
	}

	if got, body := writeTestDo(h, http.MethodGet, "/api/v1/billing-mode", "", controlTestReadToken); got != http.StatusOK {
		t.Errorf("GET billing-mode with the read token = %d %q, want 200", got, body)
	}
	if got, body := writeTestDo(h, http.MethodGet, "/api/v1/status", "", writeTestWriteToken); got != http.StatusOK {
		t.Errorf("GET status with the write token = %d %q, want 200", got, body)
	}
	if got, _ := writeTestDo(h, http.MethodGet, "/api/v1/status", "", controlTestReadToken); got != http.StatusOK {
		t.Errorf("GET status with the read token = %d, want 200", got)
	}
}

// TestWriteTokenUnsetEnvLoads: a config whose write token is "${NAME}" with
// NAME unset loads (a warning, not the error of a sensitive key), the write
// token is off, and the routes work as today.
func TestWriteTokenUnsetEnvLoads(t *testing.T) {
	const unset = "PILOT_TEST_GH7083_WRITE_UNSET"
	t.Setenv(unset, "")
	if err := os.Unsetenv(unset); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.yaml")
	content := "gateway:\n  host: 127.0.0.1\n  port: 9090\n" +
		"auth:\n  type: api-token\n  token: " + controlTestReadToken + "\n  write_token: \"${" + unset + "}\"\n"
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() = %v, want the config to load with an unset write token", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate() = %v", err)
	}
	if cfg.Auth.WriteToken != "" {
		t.Fatalf("auth.write_token = %q, want empty", cfg.Auth.WriteToken)
	}
	if got := cfg.GatewayWriteToken(); got != "" {
		t.Fatalf("GatewayWriteToken() = %q, want off", got)
	}
	writeTestAssertAsToday(t, cfg)

	// A sensitive key that is no optional one still fails on an unset value.
	if err := checkEnvVarReferences("auth:\n  token: \"${" + unset + "}\"\n"); err == nil {
		t.Fatal("checkEnvVarReferences of token with an unset value = nil, want an error")
	}
}

// TestWriteTokenExampleConfig: the example config has the key as a comment
// line below the key token, with no env reference.
func TestWriteTokenExampleConfig(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "configs", "pilot.example.yaml"))
	if err != nil {
		t.Fatalf("read the example config: %v", err)
	}
	var found bool
	for _, l := range strings.Split(string(raw), "\n") {
		trimmed := strings.TrimSpace(l)
		if !strings.Contains(trimmed, "write_token:") {
			continue
		}
		found = true
		if !strings.HasPrefix(trimmed, "#") {
			t.Fatalf("example line %q is no comment line", l)
		}
		if strings.Contains(l, "${") {
			t.Fatalf("example line %q holds an env reference", l)
		}
	}
	if !found {
		t.Fatal("example config has no write_token line")
	}
}
