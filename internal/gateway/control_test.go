package gateway

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qf-studio/pilot/internal/executor/secretpatterns"
	"github.com/qf-studio/pilot/internal/logging"
)

const (
	controlTestReadToken    = "test-read-token-gh7052"
	controlTestControlToken = "test-control-token-gh7052"
)

// newControlGateway serves the main mux of a gateway with the read token and
// the given control token over httptest on a loopback listener.
func newControlGateway(t *testing.T, controlToken string) *httptest.Server {
	t.Helper()
	s := NewServerWithAuth(&Config{Host: "127.0.0.1", Port: 0}, &AuthConfig{Type: AuthTypeAPIToken, Token: controlTestReadToken})
	s.SetControlToken(controlToken, "")
	srv := httptest.NewServer(s.newMux())
	t.Cleanup(srv.Close)
	return srv
}

// controlDo sends a request and returns the status and the body.
func controlDo(t *testing.T, method, url string, body io.Reader, header map[string]string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

// captureControlLog sends the log of the test to a file and returns a
// function that reads it.
func captureControlLog(t *testing.T) func() string {
	t.Helper()
	for _, tok := range []string{controlTestReadToken, controlTestControlToken} {
		if got := string(secretpatterns.RedactBytes([]byte(tok))); got != tok {
			t.Fatalf("the log redacts the test token %q; a leak check with it proves nothing", tok)
		}
	}
	logPath := filepath.Join(t.TempDir(), "daemon.log")
	if err := logging.Init(&logging.Config{Level: "info", Format: "text", Output: logPath}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logging.Init(nil) })
	return func() string {
		raw, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
}

// controlAuditLines returns the audit lines of the log.
func controlAuditLines(log string) []string {
	var lines []string
	for _, l := range strings.Split(log, "\n") {
		if strings.Contains(l, "component="+controlAuditComponent) {
			lines = append(lines, l)
		}
	}
	return lines
}

func TestControlRoutesAuth(t *testing.T) {
	srv := newControlGateway(t, controlTestControlToken)
	ping := srv.URL + controlPrefix + "ping"

	cases := []struct {
		name   string
		method string
		body   io.Reader
		header map[string]string
		want   int
	}{
		{name: "no header", method: http.MethodPost, want: http.StatusUnauthorized},
		{name: "read token", method: http.MethodPost, header: map[string]string{"Authorization": "Bearer " + controlTestReadToken}, want: http.StatusUnauthorized},
		{name: "wrong token", method: http.MethodPost, header: map[string]string{"Authorization": "Bearer not-the-control-token"}, want: http.StatusUnauthorized},
		{name: "control token without Bearer", method: http.MethodPost, header: map[string]string{"Authorization": controlTestControlToken}, want: http.StatusUnauthorized},
		{name: "control token", method: http.MethodPost, header: map[string]string{"Authorization": "Bearer " + controlTestControlToken}, want: http.StatusOK},
		{name: "GET with control token", method: http.MethodGet, header: map[string]string{"Authorization": "Bearer " + controlTestControlToken}, want: http.StatusMethodNotAllowed},
		{name: "PUT with control token", method: http.MethodPut, header: map[string]string{"Authorization": "Bearer " + controlTestControlToken}, want: http.StatusMethodNotAllowed},
		{name: "body of 100 KB", method: http.MethodPost, body: bytes.NewReader(make([]byte, 100<<10)), header: map[string]string{"Authorization": "Bearer " + controlTestControlToken}, want: http.StatusRequestEntityTooLarge},
		// io.MultiReader hides the length: the client sends the body chunked
		// with no Content-Length, so only the read limit can refuse it.
		{name: "chunked body of 100 KB", method: http.MethodPost, body: io.MultiReader(bytes.NewReader(make([]byte, 100<<10))), header: map[string]string{"Authorization": "Bearer " + controlTestControlToken}, want: http.StatusRequestEntityTooLarge},
		{name: "body of 1 KB", method: http.MethodPost, body: bytes.NewReader(make([]byte, 1<<10)), header: map[string]string{"Authorization": "Bearer " + controlTestControlToken}, want: http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, body := controlDo(t, tc.method, ping, tc.body, tc.header)
			if got != tc.want {
				t.Fatalf("%s ping = %d (%q), want %d", tc.method, got, body, tc.want)
			}
			if got == http.StatusOK && strings.TrimSpace(body) != `{"ok":true}` {
				t.Fatalf("ping body = %q, want {\"ok\":true}", body)
			}
		})
	}
}

// TestControlRoutesLoopbackNeedsToken serves the handler with a loopback
// RemoteAddr: the loopback rule of claude-code must not open the group.
func TestControlRoutesLoopbackNeedsToken(t *testing.T) {
	s := NewServerWithAuth(&Config{Host: "127.0.0.1", Port: 0}, &AuthConfig{Type: AuthTypeAPIToken, Token: controlTestReadToken})
	s.SetControlToken(controlTestControlToken, "")
	h := s.newMux()

	for _, addr := range []string{"127.0.0.1:40000", "[::1]:40000"} {
		t.Run(addr, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, controlPrefix+"ping", nil)
			req.RemoteAddr = addr
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("loopback POST ping with no header = %d, want 401", rec.Code)
			}
		})
	}
}

// TestControlRoutesAbsent: with no control token (or no api-token auth) the
// control prefix answers as each unknown path of the API.
func TestControlRoutesAbsent(t *testing.T) {
	cases := []struct {
		name    string
		auth    *AuthConfig
		control string
	}{
		{name: "api-token, no control token", auth: &AuthConfig{Type: AuthTypeAPIToken, Token: controlTestReadToken}},
		{name: "claude-code with a control token", auth: &AuthConfig{Type: AuthTypeClaudeCode}, control: controlTestControlToken},
		{name: "no auth with a control token", auth: nil, control: controlTestControlToken},
	}
	headers := []struct {
		name   string
		header map[string]string
	}{
		{name: "no header"},
		{name: "read token", header: map[string]string{"Authorization": "Bearer " + controlTestReadToken}},
		{name: "control token", header: map[string]string{"Authorization": "Bearer " + controlTestControlToken}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := NewServerWithAuth(&Config{Host: "127.0.0.1", Port: 0}, tc.auth)
			s.SetControlToken(tc.control, "")
			srv := httptest.NewServer(s.newMux())
			defer srv.Close()
			for _, h := range headers {
				ping, _ := controlDo(t, http.MethodPost, srv.URL+controlPrefix+"ping", nil, h.header)
				unknown, _ := controlDo(t, http.MethodPost, srv.URL+"/api/v1/no-such-path", nil, h.header)
				if ping != unknown {
					t.Errorf("%s: POST ping = %d, POST /api/v1/no-such-path = %d, want the same", h.name, ping, unknown)
				}
				if ping == http.StatusOK {
					t.Errorf("%s: POST ping = 200 with no control routes", h.name)
				}
			}
		})
	}
}

func TestControlRoutesAuditLine(t *testing.T) {
	readLog := captureControlLog(t)
	srv := newControlGateway(t, controlTestControlToken)
	ping := srv.URL + controlPrefix + "ping"
	long := strings.Repeat("é", 100)

	cases := []struct {
		name     string
		header   map[string]string
		want     int
		wantPart []string
		notPart  []string
	}{
		{
			name:     "good call with actor",
			header:   map[string]string{"Authorization": "Bearer " + controlTestControlToken, controlActorHeader: "alice"},
			want:     http.StatusOK,
			wantPart: []string{"level=INFO", "action=ping", "target=daemon", "by=alice", "remote_addr=127.0.0.1:", `outcome="200 ok"`},
		},
		{
			name:     "good call with no actor",
			header:   map[string]string{"Authorization": "Bearer " + controlTestControlToken},
			want:     http.StatusOK,
			wantPart: []string{"action=ping", "by=unknown", `outcome="200 ok"`},
		},
		{
			name:     "long actor is cut to 80",
			header:   map[string]string{"Authorization": "Bearer " + controlTestControlToken, controlActorHeader: long},
			want:     http.StatusOK,
			wantPart: []string{"action=ping", "by=" + strings.Repeat("é", 80) + " "},
		},
		{
			name:     "refused with no header",
			header:   map[string]string{controlActorHeader: "mallory"},
			want:     http.StatusUnauthorized,
			wantPart: []string{"action=refused", "target=" + controlPrefix + "ping", "remote_addr=127.0.0.1:", `outcome="401 unauthorized"`},
			notPart:  []string{"by=", "mallory"},
		},
		{
			name:     "refused with the read token",
			header:   map[string]string{"Authorization": "Bearer " + controlTestReadToken},
			want:     http.StatusUnauthorized,
			wantPart: []string{"action=refused", `outcome="401 unauthorized"`},
			notPart:  []string{"by="},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := len(controlAuditLines(readLog()))
			if got, body := controlDo(t, http.MethodPost, ping, nil, tc.header); got != tc.want {
				t.Fatalf("POST ping = %d (%q), want %d", got, body, tc.want)
			}
			lines := controlAuditLines(readLog())[before:]
			if len(lines) != 1 {
				t.Fatalf("call wrote %d audit lines, want 1:\n%s", len(lines), strings.Join(lines, "\n"))
			}
			for _, p := range tc.wantPart {
				if !strings.Contains(lines[0], p) {
					t.Errorf("audit line has no %q:\n%s", p, lines[0])
				}
			}
			for _, p := range tc.notPart {
				if strings.Contains(lines[0], p) {
					t.Errorf("audit line holds %q:\n%s", p, lines[0])
				}
			}
		})
	}

	log := readLog()
	for _, tok := range []string{controlTestControlToken, controlTestReadToken} {
		if strings.Contains(log, tok) {
			t.Fatalf("log holds the token %q:\n%s", tok, log)
		}
	}
}

func TestControlRoutesStartLine(t *testing.T) {
	cases := []struct {
		name    string
		auth    *AuthConfig
		control string
		reason  string
		want    string
	}{
		{name: "on", auth: &AuthConfig{Type: AuthTypeAPIToken, Token: controlTestReadToken}, control: controlTestControlToken, want: `msg="control routes are on" component=gateway`},
		{name: "off with the reason of the config", auth: &AuthConfig{Type: AuthTypeAPIToken, Token: controlTestReadToken}, reason: "no run_as_user", want: `msg="control routes are off" component=gateway reason="no run_as_user"`},
		{name: "off with no reason", auth: &AuthConfig{Type: AuthTypeAPIToken, Token: controlTestReadToken}, want: `msg="control routes are off" component=gateway reason="no control token"`},
		{name: "off with claude-code", auth: &AuthConfig{Type: AuthTypeClaudeCode}, control: controlTestControlToken, want: `msg="control routes are off" component=gateway reason="auth type is not api-token"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			readLog := captureControlLog(t)
			s := NewServerWithAuth(&Config{Host: "127.0.0.1", Port: 0}, tc.auth)
			s.SetControlToken(tc.control, tc.reason)
			s.newMux()

			log := readLog()
			if strings.Count(log, "control routes are") != 1 {
				t.Fatalf("log has %d control start lines, want 1:\n%s", strings.Count(log, "control routes are"), log)
			}
			if !strings.Contains(log, tc.want) || !strings.Contains(log, "level=INFO") {
				t.Fatalf("log has no INFO line %q:\n%s", tc.want, log)
			}
			if strings.Contains(log, controlTestControlToken) || strings.Contains(log, controlTestReadToken) {
				t.Fatalf("log holds a token:\n%s", log)
			}
		})
	}
}
