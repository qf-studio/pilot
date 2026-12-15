package gateway

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

const (
	writeTestReadToken  = "test-read-token-gh7083"
	writeTestWriteToken = "test-write-token-gh7083"
)

// writeTestSend sends method to path of h from a loopback address with the
// bearer (none when empty) and returns the status and the body.
func writeTestSend(h http.Handler, method, path, bearer string) (int, string) {
	req := httptest.NewRequest(method, path, strings.NewReader("{}"))
	req.RemoteAddr = "127.0.0.1:40000"
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// writeTestServer is an api-token server with a chat API (so the chat
// routes exist) and the given write token.
func writeTestServer(writeToken string) *Server {
	s := NewServerWithAuth(&Config{Host: "127.0.0.1", Port: 0}, &AuthConfig{Type: AuthTypeAPIToken, Token: writeTestReadToken})
	s.SetChatAPI(&mockChatAPI{})
	s.SetWriteToken(writeToken)
	return s
}

// patternWildcard is a wildcard of a mux pattern, such as {requestId}.
var patternWildcard = regexp.MustCompile(`\{[^}]*\}`)

// TestWriteTokenGateCoversEachStateRoute walks each route that newMux
// registers on the API group (the list that apiRouteMux.handle fills) and
// fails for a route that can change state and is not behind the write
// token gate: a method filter that is not GET, or no method filter and a
// handler that takes a POST of the read token.
func TestWriteTokenGateCoversEachStateRoute(t *testing.T) {
	s := writeTestServer(writeTestWriteToken)
	h := s.Handler()

	s.mu.RLock()
	routes := append([]apiRoute(nil), s.apiRoutes...)
	s.mu.RUnlock()
	if len(routes) == 0 {
		t.Fatal("newMux recorded no API route")
	}

	seen := make(map[string]bool, len(routes))
	for _, rt := range routes {
		seen[rt.Pattern] = true
		method, path, ok := strings.Cut(rt.Pattern, " ")
		if !ok {
			method, path = "", rt.Pattern
		}
		concrete := patternWildcard.ReplaceAllString(path, "x")

		switch method {
		case http.MethodGet, http.MethodHead:
			// A read route: the mux answers 405 to each other method.
		case "":
			code, _ := writeTestSend(h, http.MethodPost, concrete, writeTestReadToken)
			if code != http.StatusForbidden && code != http.StatusMethodNotAllowed {
				t.Errorf("route %q has no method filter and a POST with the read token got %d: give it the method filter GET or the write token gate", rt.Pattern, code)
			}
		default:
			if rt.Access == accessRead {
				t.Errorf("route %q changes state and is registered with accessRead: it is not wrapped by the write token gate", rt.Pattern)
			}
			code, body := writeTestSend(h, method, concrete, writeTestReadToken)
			if code != http.StatusForbidden || !strings.Contains(body, `"code":"write_token_required"`) {
				t.Errorf("route %q with the read token = %d %q, want 403 write_token_required", rt.Pattern, code, body)
			}
		}
	}

	for _, p := range []string{
		"POST /api/v1/approvals/{requestId}/decision",
		"/api/v1/billing-mode",
		"POST /api/v1/learnings",
		"POST /api/v1/chat/messages",
	} {
		if !seen[p] {
			t.Errorf("route %q is not in the recorded API routes", p)
		}
	}
}

// TestWriteTokenGate covers the wrapper alone.
func TestWriteTokenGate(t *testing.T) {
	reached := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	cases := []struct {
		name      string
		token     string
		exceptGET bool
		method    string
		bearer    string
		want      int
	}{
		{name: "no write token, read token", token: "", method: http.MethodPost, bearer: writeTestReadToken, want: http.StatusTeapot},
		{name: "no write token, no header", token: "", method: http.MethodPost, want: http.StatusTeapot},
		{name: "write token passes", token: writeTestWriteToken, method: http.MethodPost, bearer: writeTestWriteToken, want: http.StatusTeapot},
		{name: "read token refused", token: writeTestWriteToken, method: http.MethodPost, bearer: writeTestReadToken, want: http.StatusForbidden},
		{name: "prefix of the write token refused", token: writeTestWriteToken, method: http.MethodPost, bearer: writeTestWriteToken[:5], want: http.StatusForbidden},
		{name: "GET with the read token, except GET", token: writeTestWriteToken, exceptGET: true, method: http.MethodGet, bearer: writeTestReadToken, want: http.StatusTeapot},
		{name: "POST with the read token, except GET", token: writeTestWriteToken, exceptGET: true, method: http.MethodPost, bearer: writeTestReadToken, want: http.StatusForbidden},
		{name: "DELETE with the read token, except GET", token: writeTestWriteToken, exceptGET: true, method: http.MethodDelete, bearer: writeTestReadToken, want: http.StatusForbidden},
		{name: "GET with the read token, no exception", token: writeTestWriteToken, method: http.MethodGet, bearer: writeTestReadToken, want: http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, body := writeTestSend(writeTokenGate(tc.token, reached, tc.exceptGET), tc.method, "/x", tc.bearer)
			if code != tc.want {
				t.Fatalf("status = %d, want %d", code, tc.want)
			}
			if code == http.StatusForbidden && strings.TrimSpace(body) != writeTokenRequiredBody {
				t.Fatalf("403 body = %q, want %q", body, writeTokenRequiredBody)
			}
			if strings.Contains(body, tc.token) && tc.token != "" {
				t.Fatalf("body %q holds the write token", body)
			}
		})
	}
}

// TestWriteTokenMiddleware: with a write token the middleware takes it next
// to the read token; with none it takes the read token only.
func TestWriteTokenMiddleware(t *testing.T) {
	cases := []struct {
		name       string
		writeToken string
		bearer     string
		want       int
	}{
		{name: "off, read token", bearer: writeTestReadToken, want: http.StatusOK},
		{name: "off, write token value", bearer: writeTestWriteToken, want: http.StatusUnauthorized},
		{name: "spaces only is off", writeToken: "   ", bearer: writeTestReadToken, want: http.StatusOK},
		{name: "on, read token", writeToken: writeTestWriteToken, bearer: writeTestReadToken, want: http.StatusOK},
		{name: "on, write token", writeToken: writeTestWriteToken, bearer: writeTestWriteToken, want: http.StatusOK},
		{name: "on, other token", writeToken: writeTestWriteToken, bearer: "test-other-token", want: http.StatusUnauthorized},
		{name: "on, no header", writeToken: writeTestWriteToken, want: http.StatusUnauthorized},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := writeTestServer(tc.writeToken).Handler()
			if code, _ := writeTestSend(h, http.MethodGet, "/api/v1/status", tc.bearer); code != tc.want {
				t.Fatalf("GET /api/v1/status = %d, want %d", code, tc.want)
			}
		})
	}
}

// TestWriteTokenClaudeCodeNoEffect: with the type claude-code the write
// token is never in force and the loopback rule stays as it is.
func TestWriteTokenClaudeCodeNoEffect(t *testing.T) {
	s := NewServerWithAuth(&Config{Host: "127.0.0.1", Port: 0}, &AuthConfig{Type: AuthTypeClaudeCode})
	s.SetBillingOverrideSource(newMockBillingOverrideSource())
	s.SetWriteToken(writeTestWriteToken)
	if got := s.writeTokenInForce(); got != "" {
		t.Fatalf("writeTokenInForce() = %q with claude-code, want off", got)
	}
	h := s.Handler()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/billing-mode", strings.NewReader(`{"mode":"api_key"}`))
	req.RemoteAddr = "127.0.0.1:40000"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST billing-mode from loopback with claude-code = %d %q, want 200", rec.Code, rec.Body.String())
	}
}

// TestWriteTokenGETFilter: status, tasks, autopilot and budget change
// nothing, so a POST gets 405 and a GET still answers.
func TestWriteTokenGETFilter(t *testing.T) {
	h := writeTestServer(writeTestWriteToken).Handler()
	for _, p := range []string{"/api/v1/status", "/api/v1/tasks", "/api/v1/autopilot", "/api/v1/budget"} {
		if code, _ := writeTestSend(h, http.MethodPost, p, writeTestWriteToken); code != http.StatusMethodNotAllowed {
			t.Errorf("POST %s = %d, want 405", p, code)
		}
		if code, _ := writeTestSend(h, http.MethodGet, p, writeTestReadToken); code != http.StatusOK {
			t.Errorf("GET %s with the read token = %d, want 200", p, code)
		}
	}
}
