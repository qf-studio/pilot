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
	"time"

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

// TestControlRoutesAbsent: with no control token (or no api-token auth, or
// a token that breaks a rule) each request under the control path answers
// 404 with the body of absent routes, before the read token is checked, and
// writes no audit line (GH-7082).
func TestControlRoutesAbsent(t *testing.T) {
	readLog := captureControlLog(t)
	cases := []struct {
		name    string
		auth    *AuthConfig
		control string
	}{
		{name: "api-token, no control token", auth: &AuthConfig{Type: AuthTypeAPIToken, Token: controlTestReadToken}},
		{name: "claude-code with a control token", auth: &AuthConfig{Type: AuthTypeClaudeCode}, control: controlTestControlToken},
		{name: "no auth with a control token", auth: nil, control: controlTestControlToken},
		{name: "api-token with no read token", auth: &AuthConfig{Type: AuthTypeAPIToken}, control: controlTestControlToken},
		{name: "control token equal to the read token", auth: &AuthConfig{Type: AuthTypeAPIToken, Token: controlTestControlToken}, control: controlTestControlToken},
		{name: "control token with a space at its end", auth: &AuthConfig{Type: AuthTypeAPIToken, Token: controlTestReadToken}, control: controlTestControlToken + " "},
	}
	headers := []struct {
		name   string
		header map[string]string
	}{
		{name: "no header"},
		{name: "read token", header: map[string]string{"Authorization": "Bearer " + controlTestReadToken}},
		{name: "control token", header: map[string]string{"Authorization": "Bearer " + controlTestControlToken}},
	}
	paths := []struct {
		method string
		path   string
	}{
		{http.MethodPost, controlPrefix + "ping"},
		{http.MethodGet, controlPrefix + "ping"},
		{http.MethodPost, controlPrefix + "no-such-route"},
		{http.MethodPost, "/api/v1/control"},
		{http.MethodPost, "/api/v1//control/ping"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := NewServerWithAuth(&Config{Host: "127.0.0.1", Port: 0}, tc.auth)
			s.SetControlToken(tc.control, "")
			srv := httptest.NewServer(s.newMux())
			defer srv.Close()
			client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
			before := len(controlAuditLines(readLog()))
			for _, h := range headers {
				for _, p := range paths {
					req, err := http.NewRequest(p.method, srv.URL+p.path, nil)
					if err != nil {
						t.Fatal(err)
					}
					for k, v := range h.header {
						req.Header.Set(k, v)
					}
					resp, err := client.Do(req)
					if err != nil {
						t.Fatal(err)
					}
					raw, _ := io.ReadAll(resp.Body)
					_ = resp.Body.Close()
					if resp.StatusCode != http.StatusNotFound || strings.TrimSpace(string(raw)) != controlRoutesOffBody {
						t.Errorf("%s: %s %s = %d %q, want 404 %s", h.name, p.method, p.path, resp.StatusCode, raw, controlRoutesOffBody)
					}
					if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
						t.Errorf("%s: %s %s Content-Type = %q, want application/json", h.name, p.method, p.path, ct)
					}
				}
			}
			if lines := controlAuditLines(readLog())[before:]; len(lines) != 0 {
				t.Errorf("absent routes wrote %d audit lines, want none:\n%s", len(lines), strings.Join(lines, "\n"))
			}
		})
	}
}

// controlServe serves req on h with a loopback address and returns the
// recorder.
func controlServe(h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	req.RemoteAddr = "127.0.0.1:40000"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestControlRoutes_EachCallWithATokenHasAnAuditLine: a call with a good
// token writes exactly one audit line, also when no handler runs (GH-7082).
//
// mutation pin: drop the audit of the gate for a call that no handler
// audits -> the cases 405, 404, the exact path and the double slash fail.
func TestControlRoutes_EachCallWithATokenHasAnAuditLine(t *testing.T) {
	readLog := captureControlLog(t)
	s := NewServerWithAuth(&Config{Host: "127.0.0.1", Port: 0}, &AuthConfig{Type: AuthTypeAPIToken, Token: controlTestReadToken})
	s.SetControlToken(controlTestControlToken, "")
	h := s.newMux()

	cases := []struct {
		name     string
		method   string
		path     string
		want     int
		wantPart []string
	}{
		{name: "GET on a known path", method: http.MethodGet, path: controlPrefix + "ping", want: http.StatusMethodNotAllowed,
			wantPart: []string{"action=unknown", "target=" + controlPrefix + "ping", "by=alice", `outcome="405 method_not_allowed"`}},
		{name: "POST on an unknown path", method: http.MethodPost, path: controlPrefix + "no-such-route", want: http.StatusNotFound,
			wantPart: []string{"action=unknown", "target=" + controlPrefix + "no-such-route", `outcome="404 not_found"`}},
		{name: "POST on the exact path with no slash", method: http.MethodPost, path: "/api/v1/control", want: http.StatusNotFound,
			wantPart: []string{"action=unknown", "target=/api/v1/control ", `outcome="404 not_found"`}},
		{name: "POST on the prefix", method: http.MethodPost, path: controlPrefix, want: http.StatusNotFound,
			wantPart: []string{"action=unknown", `outcome="404 not_found"`}},
		{name: "POST on a path with a double slash", method: http.MethodPost, path: "/api/v1/control//ping", want: http.StatusNotFound,
			wantPart: []string{"action=unknown", "target=/api/v1/control//ping", `outcome="404 not_found"`}},
		{name: "POST on a path with a dot part", method: http.MethodPost, path: "/api/v1/control/x/../ping", want: http.StatusNotFound,
			wantPart: []string{"action=unknown", `outcome="404 not_found"`}},
		{name: "a known route", method: http.MethodPost, path: controlPrefix + "ping", want: http.StatusOK,
			wantPart: []string{"action=ping", `outcome="200 ok"`}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := len(controlAuditLines(readLog()))
			req := httptest.NewRequest(tc.method, "http://127.0.0.1"+tc.path, nil)
			req.Header.Set("Authorization", "Bearer "+controlTestControlToken)
			req.Header.Set(controlActorHeader, "alice")
			rec := controlServe(h, req)
			if rec.Code != tc.want {
				t.Fatalf("%s %s = %d (%q), want %d", tc.method, tc.path, rec.Code, rec.Body.String(), tc.want)
			}
			if loc := rec.Header().Get("Location"); loc != "" {
				t.Errorf("%s %s answered with a redirect to %q", tc.method, tc.path, loc)
			}
			lines := controlAuditLines(readLog())[before:]
			if len(lines) != 1 {
				t.Fatalf("call wrote %d audit lines, want exactly 1:\n%s", len(lines), strings.Join(lines, "\n"))
			}
			for _, p := range tc.wantPart {
				if !strings.Contains(lines[0], p) {
					t.Errorf("audit line has no %q:\n%s", p, lines[0])
				}
			}
			if !strings.Contains(lines[0], "level=INFO") {
				t.Errorf("the line of an accepted call is not an INFO line:\n%s", lines[0])
			}
		})
	}

	// With no token the exact path and an unclean path get the 401 of the
	// gate, not a redirect that shows that the routes are on.
	for _, p := range []string{"/api/v1/control", "/api/v1//control/ping", "/api/v1/control//ping"} {
		rec := controlServe(h, httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+p, nil))
		if rec.Code != http.StatusUnauthorized || rec.Header().Get("Location") != "" {
			t.Errorf("POST %s with no token = %d (Location %q), want 401", p, rec.Code, rec.Header().Get("Location"))
		}
	}
}

// TestControlRoutesRefusedLine: the line of a refused call has a cut target
// and a Warn level, and the refused lines have a limit of the rate
// (GH-7082).
//
// mutation pin: log the full path of a refused call -> the case of the long
// path fails.
func TestControlRoutesRefusedLine(t *testing.T) {
	t.Run("long path", func(t *testing.T) {
		readLog := captureControlLog(t)
		gate := controlAuthGate(controlTestControlToken, http.NotFoundHandler())
		long := controlPrefix + strings.Repeat("a", 1<<20)
		rec := controlServe(gate, httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+long, nil))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("POST with no token = %d, want 401", rec.Code)
		}
		lines := controlAuditLines(readLog())
		if len(lines) != 1 {
			t.Fatalf("refused call wrote %d audit lines, want 1", len(lines))
		}
		if n := len(lines[0]); n > 400 {
			t.Fatalf("refused line has %d characters, want at most 400: %.300s", n, lines[0])
		}
		if want := "target=" + controlPrefix + strings.Repeat("a", controlTargetMaxRunes-len(controlPrefix)) + " "; !strings.Contains(lines[0], want) {
			t.Errorf("refused line has no target cut to %d runes:\n%s", controlTargetMaxRunes, lines[0])
		}
	})

	t.Run("long path of a known route is cut", func(t *testing.T) {
		readLog := captureControlLog(t)
		s := NewServerWithAuth(&Config{Host: "127.0.0.1", Port: 0}, &AuthConfig{Type: AuthTypeAPIToken, Token: controlTestReadToken})
		s.SetControlToken(controlTestControlToken, "")
		req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+controlPrefix+"tasks/"+strings.Repeat("é", 5000)+"/retry", nil)
		req.Header.Set("Authorization", "Bearer "+controlTestControlToken)
		_ = controlServe(s.newMux(), req)
		lines := controlAuditLines(readLog())
		if len(lines) != 1 || !strings.Contains(lines[0], "target="+strings.Repeat("é", controlTargetMaxRunes)+" ") {
			t.Fatalf("audit lines = %d, want 1 with the task id cut to %d runes:\n%.400s", len(lines), controlTargetMaxRunes, strings.Join(lines, "\n"))
		}
	})

	t.Run("rate limit", func(t *testing.T) {
		readLog := captureControlLog(t)
		now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
		gate := &controlGate{token: controlTestControlToken, next: http.NotFoundHandler(), refused: newControlRefusedLog(func() time.Time { return now })}
		refuse := func(n int) {
			for i := 0; i < n; i++ {
				_ = controlServe(gate, httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+controlPrefix+"ping", nil))
			}
		}
		refuse(100)
		lines := controlAuditLines(readLog())
		if len(lines) > 11 {
			t.Fatalf("100 refused calls in one second wrote %d lines, want at most 11", len(lines))
		}
		if len(lines) != controlRefusedPerSecond {
			t.Errorf("100 refused calls in one second wrote %d lines, want %d", len(lines), controlRefusedPerSecond)
		}

		// The next second: one line with the count of the dropped calls,
		// then the line of the call.
		now = now.Add(time.Second)
		refuse(1)
		lines = controlAuditLines(readLog())
		if len(lines) != controlRefusedPerSecond+2 {
			t.Fatalf("after the next second the log has %d lines, want %d:\n%s", len(lines), controlRefusedPerSecond+2, strings.Join(lines, "\n"))
		}
		if !strings.Contains(lines[controlRefusedPerSecond], `msg="refused calls dropped from the log"`) || !strings.Contains(lines[controlRefusedPerSecond], "count=90") {
			t.Errorf("line after the limit = %q, want the dropped line with count=90", lines[controlRefusedPerSecond])
		}
		if !strings.Contains(lines[controlRefusedPerSecond+1], "action=refused") {
			t.Errorf("last line = %q, want the refused line", lines[controlRefusedPerSecond+1])
		}

		// A second with no drop writes no dropped line.
		now = now.Add(time.Second)
		refuse(1)
		if got := strings.Count(readLog(), "refused calls dropped from the log"); got != 1 {
			t.Errorf("log has %d dropped lines, want 1", got)
		}
	})

	t.Run("log level warn", func(t *testing.T) {
		logPath := filepath.Join(t.TempDir(), "daemon.log")
		if err := logging.Init(&logging.Config{Level: "warn", Format: "text", Output: logPath}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = logging.Init(nil) })
		gate := controlAuthGate(controlTestControlToken, http.NotFoundHandler())
		_ = controlServe(gate, httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+controlPrefix+"ping", nil))
		raw, err := os.ReadFile(logPath)
		if err != nil {
			t.Fatal(err)
		}
		lines := controlAuditLines(string(raw))
		if len(lines) != 1 || !strings.Contains(lines[0], "level=WARN") || !strings.Contains(lines[0], "action=refused") {
			t.Fatalf("with the log level warn the log has %d audit lines, want 1 WARN refused line:\n%s", len(lines), raw)
		}
	})
}

// controlBrokenBody is a request body whose read ends with a broken
// connection.
type controlBrokenBody struct{}

func (controlBrokenBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

// TestControlRoutesBodyReadError: only the size limit gives 413; each other
// read error gives 400 bad_body (GH-7082).
func TestControlRoutesBodyReadError(t *testing.T) {
	readLog := captureControlLog(t)
	s := NewServerWithAuth(&Config{Host: "127.0.0.1", Port: 0}, &AuthConfig{Type: AuthTypeAPIToken, Token: controlTestReadToken})
	s.SetControlToken(controlTestControlToken, "")
	h := s.newMux()

	routes := []string{"ping", "admission/pause", "upgrade", "approvals/req-1/decision", "tasks/GH-1/retry"}
	cases := []struct {
		name     string
		body     func() io.Reader
		want     int
		wantWord string
	}{
		{name: "broken connection", body: func() io.Reader { return controlBrokenBody{} }, want: http.StatusBadRequest, wantWord: `"400 bad_body"`},
		{name: "body over the limit", body: func() io.Reader { return bytes.NewReader(make([]byte, controlMaxBodyBytes+1)) }, want: http.StatusRequestEntityTooLarge, wantWord: `"413 too_large"`},
	}
	for _, tc := range cases {
		for _, route := range routes {
			t.Run(tc.name+" "+route, func(t *testing.T) {
				before := len(controlAuditLines(readLog()))
				req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1"+controlPrefix+route, tc.body())
				req.Header.Set("Authorization", "Bearer "+controlTestControlToken)
				rec := controlServe(h, req)
				if rec.Code != tc.want {
					t.Fatalf("POST %s = %d (%q), want %d", route, rec.Code, rec.Body.String(), tc.want)
				}
				lines := controlAuditLines(readLog())[before:]
				if len(lines) != 1 || !strings.Contains(lines[0], "outcome="+tc.wantWord) {
					t.Fatalf("audit lines = %q, want one with outcome=%s", lines, tc.wantWord)
				}
			})
		}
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
			wantPart: []string{"level=WARN", "action=refused", "target=" + controlPrefix + "ping", "remote_addr=127.0.0.1:", `outcome="401 unauthorized"`},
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
		{name: "off with api-token and no read token", auth: &AuthConfig{Type: AuthTypeAPIToken}, control: controlTestControlToken, want: `msg="control routes are off" component=gateway reason="no read token"`},
		{name: "off with a control token equal to the read token", auth: &AuthConfig{Type: AuthTypeAPIToken, Token: controlTestControlToken}, control: controlTestControlToken, want: `msg="control routes are off" component=gateway reason="control token equals the read token"`},
		{name: "off with a space at the end of the control token", auth: &AuthConfig{Type: AuthTypeAPIToken, Token: controlTestReadToken}, control: controlTestControlToken + " ", want: `msg="control routes are off" component=gateway reason="control token has a space at its start or end"`},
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
