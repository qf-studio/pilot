package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/qf-studio/pilot/internal/logging"
	"github.com/qf-studio/pilot/internal/mcpserver"
	"github.com/qf-studio/pilot/internal/testutil"
)

const mcpTestToken = testutil.FakeBearerToken

// mcpInitializeBody is a valid initialize message of MCP: a request to /mcp
// that passes every check answers 200 with it.
const mcpInitializeBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"test","version":"v0"}}}`

// newMCPGateway serves the main mux of a gateway with auth over httptest on
// a loopback listener.
func newMCPGateway(t *testing.T, auth *AuthConfig) (*Server, *httptest.Server) {
	t.Helper()
	s := NewServerWithAuth(&Config{Host: "127.0.0.1", Port: 0}, auth)
	s.SetVersion("v9.9.9-test")
	srv := httptest.NewServer(s.newMux())
	t.Cleanup(srv.Close)
	return s, srv
}

// bearerTransport adds a bearer header to each request.
type bearerTransport struct{ token string }

func (b bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(req)
}

// connectMCPHTTP runs a real client session of the library over the HTTP
// client transport against endpoint.
func connectMCPHTTP(t *testing.T, endpoint, token string) *mcp.ClientSession {
	t.Helper()
	transport := &mcp.StreamableClientTransport{
		Endpoint:             endpoint,
		HTTPClient:           &http.Client{Transport: bearerTransport{token: token}},
		MaxRetries:           -1,
		DisableStandaloneSSE: true,
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0"}, nil).Connect(context.Background(), transport, nil)
	if err != nil {
		t.Fatalf("client connect over HTTP: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// connectMCPInMemory runs a real client session against server over the
// in-memory transports of the library.
func connectMCPInMemory(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	clientT, serverT := mcp.NewInMemoryTransports()
	ss, err := server.Connect(ctx, serverT, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "v0"}, nil).Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() {
		_ = cs.Close()
		_ = ss.Wait()
	})
	return cs
}

func mcpToolNames(t *testing.T, cs *mcp.ClientSession) []string {
	t.Helper()
	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

// mcpCallTool calls the tool and returns its text and its error mark.
func mcpCallTool(t *testing.T, cs *mcp.ClientSession, name string) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{}})
	if err != nil {
		t.Fatalf("CallTool(%s): protocol error %v, want a tool result", name, err)
	}
	var parts []string
	for _, c := range res.Content {
		tc, ok := c.(*mcp.TextContent)
		if !ok {
			t.Fatalf("CallTool(%s): content %T, want text", name, c)
		}
		parts = append(parts, tc.Text)
	}
	return strings.Join(parts, ""), res.IsError
}

// mcpPost sends a POST to url with body and the header of the table case.
func mcpPost(t *testing.T, url, body string, header map[string]string, host string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	if host != "" {
		req.Host = host
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

func TestMCPHTTPServesSameToolsAndStatus(t *testing.T) {
	_, srv := newMCPGateway(t, &AuthConfig{Type: AuthTypeAPIToken, Token: mcpTestToken})
	cs := connectMCPHTTP(t, srv.URL+mcpPath, mcpTestToken)

	want := mcpToolNames(t, connectMCPInMemory(t, mcpserver.New(mcpserver.Options{BaseURL: "http://127.0.0.1:1"})))
	got := mcpToolNames(t, cs)
	if len(want) == 0 || !slices.Equal(got, want) {
		t.Fatalf("tools over HTTP = %v, want the tools of New over the in-memory transport %v", got, want)
	}

	req, err := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/status", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+mcpTestToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	statusBody, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/v1/status = %d, want 200", resp.StatusCode)
	}

	text, isErr := mcpCallTool(t, cs, "pilot_status")
	if isErr {
		t.Fatalf("pilot_status error answer: %s", text)
	}
	if text != string(statusBody) {
		t.Fatalf("pilot_status = %q, want the body of /api/v1/status %q", text, statusBody)
	}
	if !strings.Contains(text, "v9.9.9-test") {
		t.Fatalf("pilot_status = %q, want the daemon version", text)
	}
}

func TestMCPHTTPRefusesMissingOrWrongToken(t *testing.T) {
	cases := []struct {
		name       string
		header     map[string]string
		wantStatus int
		wantCalls  int32
	}{
		{name: "no header", header: nil, wantStatus: http.StatusUnauthorized},
		{name: "wrong token", header: map[string]string{"Authorization": "Bearer wrong-" + mcpTestToken}, wantStatus: http.StatusUnauthorized},
		{name: "token without the Bearer scheme", header: map[string]string{"Authorization": mcpTestToken}, wantStatus: http.StatusUnauthorized},
		{name: "empty bearer", header: map[string]string{"Authorization": "Bearer "}, wantStatus: http.StatusUnauthorized},
		{name: "right token", header: map[string]string{"Authorization": "Bearer " + mcpTestToken}, wantStatus: http.StatusOK, wantCalls: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// The gate in front of a fake library handler: a refused request
			// never reaches it.
			var calls atomic.Int32
			gate := httptest.NewServer(mcpAuthGate(mcpTestToken, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(http.StatusOK)
			})))
			defer gate.Close()
			status, header, _ := mcpPost(t, gate.URL+mcpPath, mcpInitializeBody, tc.header, "")
			if status != tc.wantStatus {
				t.Fatalf("status = %d, want %d", status, tc.wantStatus)
			}
			if got := calls.Load(); got != tc.wantCalls {
				t.Fatalf("library handler calls = %d, want %d", got, tc.wantCalls)
			}
			if tc.wantStatus == http.StatusUnauthorized && header.Get("WWW-Authenticate") != "Bearer" {
				t.Fatalf("WWW-Authenticate = %q, want Bearer", header.Get("WWW-Authenticate"))
			}

			// The same rule on the route of the gateway, from a loopback
			// caller: the loopback rule does not apply on /mcp.
			_, srv := newMCPGateway(t, &AuthConfig{Type: AuthTypeAPIToken, Token: mcpTestToken})
			status, header, body := mcpPost(t, srv.URL+mcpPath, mcpInitializeBody, tc.header, "")
			if status != tc.wantStatus {
				t.Fatalf("gateway status = %d, want %d (body %q)", status, tc.wantStatus, body)
			}
			if tc.wantStatus == http.StatusUnauthorized {
				if header.Get("WWW-Authenticate") != "Bearer" {
					t.Fatalf("gateway WWW-Authenticate = %q, want Bearer", header.Get("WWW-Authenticate"))
				}
				if strings.Contains(body, mcpTestToken) {
					t.Fatalf("401 body %q holds the token", body)
				}
			}
		})
	}
}

func TestMCPHTTPAbsentWithoutAPIToken(t *testing.T) {
	cases := []struct {
		name string
		auth *AuthConfig
	}{
		{name: "claude-code", auth: &AuthConfig{Type: AuthTypeClaudeCode}},
		{name: "claude-code with a token", auth: &AuthConfig{Type: AuthTypeClaudeCode, Token: mcpTestToken}},
		{name: "no auth", auth: nil},
		{name: "api-token with an empty token", auth: &AuthConfig{Type: AuthTypeAPIToken}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, srv := newMCPGateway(t, tc.auth)
			unknown, _, _ := mcpPost(t, srv.URL+"/no-such-path", mcpInitializeBody, nil, "")
			for _, header := range []map[string]string{nil, {"Authorization": "Bearer " + mcpTestToken}} {
				status, _, body := mcpPost(t, srv.URL+mcpPath, mcpInitializeBody, header, "")
				if status != unknown || status != http.StatusNotFound {
					t.Fatalf("POST /mcp from a loopback caller = %d (body %q), want the status of an unknown path %d (404)", status, body, unknown)
				}
			}
		})
	}
}

func TestMCPHTTPRefusesNonLoopbackHost(t *testing.T) {
	_, srv := newMCPGateway(t, &AuthConfig{Type: AuthTypeAPIToken, Token: mcpTestToken})
	auth := map[string]string{"Authorization": "Bearer " + mcpTestToken}
	cases := []struct {
		name       string
		host       string
		wantStatus int
	}{
		{name: "loopback host", host: "", wantStatus: http.StatusOK},
		{name: "localhost name", host: "localhost", wantStatus: http.StatusOK},
		{name: "rebound name", host: "evil.example", wantStatus: http.StatusForbidden},
		{name: "rebound name with port", host: "evil.example:9090", wantStatus: http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, _, body := mcpPost(t, srv.URL+mcpPath, mcpInitializeBody, auth, tc.host)
			if status != tc.wantStatus {
				t.Fatalf("status = %d (body %q), want %d", status, body, tc.wantStatus)
			}
			if tc.wantStatus == http.StatusForbidden && !strings.Contains(body, "invalid Host header") {
				t.Fatalf("body %q, want the refusal of the DNS rebinding protection of the library", body)
			}
		})
	}
}

func TestMCPHTTPRefusesCrossOrigin(t *testing.T) {
	_, srv := newMCPGateway(t, &AuthConfig{Type: AuthTypeAPIToken, Token: mcpTestToken})
	cases := []struct {
		name       string
		header     map[string]string
		wantStatus int
	}{
		{name: "no origin", header: map[string]string{}, wantStatus: http.StatusOK},
		{name: "origin of another site", header: map[string]string{"Origin": "https://evil.example"}, wantStatus: http.StatusForbidden},
		{name: "fetch from another site", header: map[string]string{"Sec-Fetch-Site": "cross-site"}, wantStatus: http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tc.header["Authorization"] = "Bearer " + mcpTestToken
			status, _, body := mcpPost(t, srv.URL+mcpPath, mcpInitializeBody, tc.header, "")
			if status != tc.wantStatus {
				t.Fatalf("status = %d (body %q), want %d", status, body, tc.wantStatus)
			}
		})
	}
}

func TestMCPHTTPRefusesLargeBody(t *testing.T) {
	_, srv := newMCPGateway(t, &AuthConfig{Type: AuthTypeAPIToken, Token: mcpTestToken})
	auth := map[string]string{"Authorization": "Bearer " + mcpTestToken}
	pad := func(n int) string { return mcpInitializeBody + strings.Repeat(" ", n-len(mcpInitializeBody)) }
	cases := []struct {
		name       string
		body       string
		wantStatus int
	}{
		{name: "body of exactly 1 MB", body: pad(mcpMaxBodyBytes), wantStatus: http.StatusOK},
		{name: "body one byte above 1 MB", body: pad(mcpMaxBodyBytes + 1), wantStatus: http.StatusRequestEntityTooLarge},
		{name: "body of 2 MB", body: pad(2 * mcpMaxBodyBytes), wantStatus: http.StatusRequestEntityTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			status, _, body := mcpPost(t, srv.URL+mcpPath, tc.body, auth, "")
			if status != tc.wantStatus {
				t.Fatalf("status = %d (body %.200q), want %d", status, body, tc.wantStatus)
			}
		})
	}
}

func TestMCPHTTPInProcessTransportRequest(t *testing.T) {
	var gotRemote, gotAuth, gotURI string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRemote = r.RemoteAddr
		gotAuth = r.Header.Get("Authorization")
		gotURI = r.RequestURI
		if isLocalRequest(r) {
			t.Errorf("inner request %q passes the loopback rule", r.RemoteAddr)
		}
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte("inner body"))
	})
	rt := &inProcessTransport{handler: handler, token: mcpTestToken}
	req, err := http.NewRequest(http.MethodGet, mcpInProcessBaseURL+"/api/v1/queue?limit=3", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if gotRemote != mcpInProcessRemoteAddr {
		t.Errorf("inner RemoteAddr = %q, want %q", gotRemote, mcpInProcessRemoteAddr)
	}
	if gotAuth != "Bearer "+mcpTestToken {
		t.Errorf("inner Authorization = %q, want the bearer token of the transport", gotAuth)
	}
	if gotURI != "/api/v1/queue?limit=3" {
		t.Errorf("inner RequestURI = %q, want /api/v1/queue?limit=3", gotURI)
	}
	if req.Header.Get("Authorization") != "" {
		t.Errorf("the outer request was changed: Authorization %q", req.Header.Get("Authorization"))
	}
	if resp.StatusCode != http.StatusTeapot || string(body) != "inner body" {
		t.Errorf("answer = %d %q, want the recorded answer 418 %q", resp.StatusCode, body, "inner body")
	}
}

func TestMCPHTTPInProcessTransportPassesAuth(t *testing.T) {
	cases := []struct {
		name     string
		token    string
		wantErr  bool
		wantText string
	}{
		{name: "gateway token", token: mcpTestToken, wantText: `"version":"v9.9.9-test"`},
		{name: "wrong token", token: "wrong-" + mcpTestToken, wantErr: true, wantText: "the daemon refused the token"},
		{name: "empty token", token: "", wantErr: true, wantText: "the daemon refused the token"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := NewServerWithAuth(&Config{Host: "127.0.0.1", Port: 0}, &AuthConfig{Type: AuthTypeAPIToken, Token: mcpTestToken})
			s.SetVersion("v9.9.9-test")
			apiMux := http.NewServeMux()
			apiMux.HandleFunc("/api/v1/status", s.handleStatus)
			server := mcpserver.New(mcpserver.Options{
				BaseURL:   mcpInProcessBaseURL,
				Transport: s.mcpTransport(apiMux, tc.token),
			})
			text, isErr := mcpCallTool(t, connectMCPInMemory(t, server), "pilot_status")
			if isErr != tc.wantErr || !strings.Contains(text, tc.wantText) {
				t.Fatalf("pilot_status = %q (error %v), want %q (error %v)", text, isErr, tc.wantText, tc.wantErr)
			}
		})
	}
}

func TestMCPHTTPCutsLargeAnswer(t *testing.T) {
	const cutLine = "[answer cut at 256 KB]"
	const capBytes = 256 * 1024
	cases := []struct {
		name    string
		size    int
		wantCut bool
	}{
		{name: "300 KB body", size: 300 * 1024, wantCut: true},
		{name: "body below the cap", size: 10 * 1024, wantCut: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			big := strings.Repeat("a", tc.size)
			apiMux := http.NewServeMux()
			apiMux.HandleFunc("/api/v1/status", func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(big))
			})
			s := NewServerWithAuth(&Config{Host: "127.0.0.1", Port: 0}, &AuthConfig{Type: AuthTypeAPIToken, Token: mcpTestToken})
			srv := httptest.NewServer(s.mcpHTTPHandler(apiMux, mcpTestToken))
			defer srv.Close()

			text, isErr := mcpCallTool(t, connectMCPHTTP(t, srv.URL, mcpTestToken), "pilot_status")
			if isErr {
				t.Fatalf("pilot_status error answer: %.200s", text)
			}
			if tc.wantCut {
				if text != big[:capBytes]+"\n"+cutLine {
					t.Fatalf("answer of %d bytes ends %q, want %d bytes and the cut line", len(text), text[max(0, len(text)-40):], capBytes)
				}
				return
			}
			if text != big {
				t.Fatalf("answer of %d bytes, want the whole body of %d bytes", len(text), len(big))
			}
		})
	}
}

func TestMCPHTTPStartLog(t *testing.T) {
	cases := []struct {
		name      string
		auth      *AuthConfig
		wantLevel string
		wantMsg   string
	}{
		{name: "api-token", auth: &AuthConfig{Type: AuthTypeAPIToken, Token: mcpTestToken}, wantLevel: "level=INFO", wantMsg: `msg="MCP over HTTP is on at /mcp"`},
		{name: "claude-code", auth: &AuthConfig{Type: AuthTypeClaudeCode, Token: mcpTestToken}, wantLevel: "level=DEBUG", wantMsg: `msg="MCP over HTTP is off" component=gateway reason="the gateway auth type is not api-token"`},
		{name: "no auth", auth: nil, wantLevel: "level=DEBUG", wantMsg: `msg="MCP over HTTP is off" component=gateway reason="the gateway has no auth"`},
		{name: "empty token", auth: &AuthConfig{Type: AuthTypeAPIToken}, wantLevel: "level=DEBUG", wantMsg: `msg="MCP over HTTP is off" component=gateway reason="the gateway token is empty"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logPath := filepath.Join(t.TempDir(), "daemon.log")
			if err := logging.Init(&logging.Config{Level: "debug", Format: "text", Output: logPath}); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = logging.Init(nil) }()

			NewServerWithAuth(&Config{Host: "127.0.0.1", Port: 0}, tc.auth).newMux()

			raw, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			log := string(raw)
			var line string
			for _, l := range strings.Split(log, "\n") {
				if strings.Contains(l, tc.wantMsg) {
					line = l
				}
			}
			if line == "" || !strings.Contains(line, tc.wantLevel) {
				t.Fatalf("log has no %s line %q:\n%s", tc.wantLevel, tc.wantMsg, log)
			}
			if strings.Count(log, "MCP over HTTP") != 1 {
				t.Fatalf("log has %d MCP lines, want 1:\n%s", strings.Count(log, "MCP over HTTP"), log)
			}
			if strings.Contains(log, mcpTestToken) {
				t.Fatalf("log holds the token:\n%s", log)
			}
		})
	}
}
