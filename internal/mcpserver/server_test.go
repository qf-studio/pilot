package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const testToken = "test-pilot-api-token"

// wantToolNames is the tool table of GH-6997, pilot_daemon_log of GH-6998,
// pilot_alerts of GH-7036 and pilot_budget of GH-7037.
var wantToolNames = []string{
	"pilot_status", "pilot_queue", "pilot_history", "pilot_run_logs", "pilot_metrics",
	"pilot_autopilot", "pilot_execution", "pilot_execution_events", "pilot_task",
	"pilot_task_events", "pilot_usage", "pilot_daily_cap", "pilot_approvals",
	"pilot_briefs", "pilot_docs_search", "pilot_daemon_log", "pilot_alerts",
	"pilot_budget",
}

// daemonCall is one request that the fake daemon got.
type daemonCall struct {
	path  string // escaped path
	query string
	auth  string
	hasAu bool
}

// fakeDaemon is a daemon API that answers every route with status and body
// and records each call.
type fakeDaemon struct {
	srv    *httptest.Server
	status int
	body   string

	mu    sync.Mutex
	calls []daemonCall
}

func newFakeDaemon(t *testing.T, status int, body string) *fakeDaemon {
	t.Helper()
	d := &fakeDaemon{status: status, body: body}
	d.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, hasAuth := r.Header["Authorization"]
		d.mu.Lock()
		d.calls = append(d.calls, daemonCall{path: r.URL.EscapedPath(), query: r.URL.RawQuery, auth: r.Header.Get("Authorization"), hasAu: hasAuth})
		d.mu.Unlock()
		w.WriteHeader(d.status)
		_, _ = w.Write([]byte(d.body))
	}))
	t.Cleanup(d.srv.Close)
	return d
}

func (d *fakeDaemon) recorded() []daemonCall {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]daemonCall(nil), d.calls...)
}

// connect runs the server against a real client session over the in-memory
// transports of the library.
func connect(t *testing.T, opts Options) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	clientT, serverT := mcp.NewInMemoryTransports()
	ss, err := New(opts).Connect(ctx, serverT, nil)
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

// callTool calls the tool and returns its text and its error mark.
func callTool(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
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

func TestMCPServerListsReadOnlyTools(t *testing.T) {
	d := newFakeDaemon(t, http.StatusOK, "{}")
	cs := connect(t, Options{BaseURL: d.srv.URL, Version: "v9.9.9-test"})

	if info := cs.InitializeResult().ServerInfo; info.Name != "pilot" || info.Version != "v9.9.9-test" {
		t.Errorf("server info = %q %q, want pilot v9.9.9-test", info.Name, info.Version)
	}

	res, err := cs.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var got []string
	for _, tool := range res.Tools {
		got = append(got, tool.Name)
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
			t.Errorf("tool %s has no read-only mark: %+v", tool.Name, tool.Annotations)
		}
		if tool.Description == "" {
			t.Errorf("tool %s has no description", tool.Name)
		}
	}
	if len(got) != 18 {
		t.Errorf("server lists %d tools, want 18", len(got))
	}
	want := append([]string(nil), wantToolNames...)
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("tools = %v\nwant    %v", got, want)
	}
	if n := len(d.recorded()); n != 0 {
		t.Errorf("listing the tools made %d daemon call(s), want none", n)
	}
}

func TestMCPServerCallsRoutes(t *testing.T) {
	tests := []struct {
		name      string
		tool      string
		args      map[string]any
		wantPath  string
		wantQuery string
	}{
		{"status", "pilot_status", nil, "/api/v1/status", ""},
		{"queue", "pilot_queue", nil, "/api/v1/queue", ""},
		{"history with limit", "pilot_history", map[string]any{"limit": 3}, "/api/v1/history", "limit=3"},
		{"history without limit", "pilot_history", nil, "/api/v1/history", ""},
		{"run logs", "pilot_run_logs", map[string]any{"limit": 7}, "/api/v1/logs", "limit=7"},
		{"metrics", "pilot_metrics", nil, "/api/v1/metrics", ""},
		{"autopilot", "pilot_autopilot", nil, "/api/v1/autopilot", ""},
		{"execution", "pilot_execution", map[string]any{"id": "abc"}, "/api/v1/executions/abc", ""},
		{"execution id escaped", "pilot_execution", map[string]any{"id": "a b?c"}, "/api/v1/executions/a%20b%3Fc", ""},
		{"execution events", "pilot_execution_events", map[string]any{"id": "abc"}, "/api/v1/executions/abc/events", ""},
		{"task", "pilot_task", map[string]any{"task_id": "GH-12"}, "/api/v1/tasks/GH-12", ""},
		{"task with project", "pilot_task", map[string]any{"task_id": "GH-12", "project": "/srv/app"}, "/api/v1/tasks/GH-12", "project=%2Fsrv%2Fapp"},
		{"task events", "pilot_task_events", map[string]any{"task_id": "GH-12"}, "/api/v1/tasks/GH-12/events", ""},
		{"usage", "pilot_usage", map[string]any{"since": "2026-12-01T00:00:00Z"}, "/api/v1/executions/usage", "since=2026-12-01T00%3A00%3A00Z"},
		{"daily cap", "pilot_daily_cap", nil, "/api/v1/executions/daily-cap", ""},
		{"approvals", "pilot_approvals", nil, "/api/v1/approvals", ""},
		{"briefs", "pilot_briefs", map[string]any{"kind": "daily", "limit": 2}, "/api/v1/briefs", "kind=daily&limit=2"},
		{"docs search", "pilot_docs_search", map[string]any{"q": "merge gate"}, "/api/v1/docs/search", "q=merge+gate"},
		{"daemon log", "pilot_daemon_log", nil, "/api/v1/daemon-log", ""},
		{"daemon log with every argument", "pilot_daemon_log", map[string]any{
			"since": "2026-12-10T09:00:00Z", "until": "2026-12-10T10:00:00Z", "level": "warn",
			"component": "autopilot", "task": "GH-12", "contains": "merge gate", "limit": 50,
		}, "/api/v1/daemon-log", "component=autopilot&contains=merge+gate&level=warn&limit=50&since=2026-12-10T09%3A00%3A00Z&task=GH-12&until=2026-12-10T10%3A00%3A00Z"},
		{"alerts", "pilot_alerts", nil, "/api/v1/alerts", ""},
		{"alerts with limit", "pilot_alerts", map[string]any{"limit": 5}, "/api/v1/alerts", "limit=5"},
		{"budget", "pilot_budget", nil, "/api/v1/budget", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := newFakeDaemon(t, http.StatusOK, `{"route":"answer"}`)
			cs := connect(t, Options{BaseURL: d.srv.URL})
			text, isErr := callTool(t, cs, tt.tool, tt.args)
			if isErr {
				t.Fatalf("tool error %q", text)
			}
			if text != `{"route":"answer"}` {
				t.Errorf("text = %q, want the body of the route", text)
			}
			calls := d.recorded()
			if len(calls) != 1 {
				t.Fatalf("daemon got %d call(s), want 1", len(calls))
			}
			if calls[0].path != tt.wantPath || calls[0].query != tt.wantQuery {
				t.Errorf("call = %s?%s, want %s?%s", calls[0].path, calls[0].query, tt.wantPath, tt.wantQuery)
			}
		})
	}
}

// TestMCPServerStatusRunsInProgress covers GH-7137: pilot_status gives the
// key runs_in_progress of the status answer to the caller, and its
// description names the count.
func TestMCPServerStatusRunsInProgress(t *testing.T) {
	tests := []struct {
		name string
		body string
		want float64
	}{
		{"no run", `{"starting":false,"runs_in_progress":0}`, 0},
		{"two runs", `{"starting":false,"runs_in_progress":2}`, 2},
		{"two runs while starting", `{"starting":true,"runs_in_progress":2}`, 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := newFakeDaemon(t, http.StatusOK, tt.body)
			cs := connect(t, Options{BaseURL: d.srv.URL})
			text, isErr := callTool(t, cs, "pilot_status", nil)
			if isErr {
				t.Fatalf("tool error %q", text)
			}
			var got map[string]any
			if err := json.Unmarshal([]byte(text), &got); err != nil {
				t.Fatalf("decode %q: %v", text, err)
			}
			if v, ok := got["runs_in_progress"]; !ok || v != tt.want {
				t.Fatalf("runs_in_progress = %v (present %v), want %v", v, ok, tt.want)
			}
		})
	}

	// GH-7142: the loop must find the tool; with no tool of that name it
	// would check nothing and pass. GH-7148: the description names the runs
	// in flight of this process, not the rows of the store.
	found := false
	for _, spec := range tools {
		if spec.name != "pilot_status" {
			continue
		}
		found = true
		for _, part := range []string{
			"runs_in_progress",
			"the runs that this daemon process has in flight",
			"one for a ticket with its nested sessions and its automatic bootstrap",
			"a chat task, question, research or plan run, a web chat turn, and a review of a merged pull request",
			"a run of a different process",
			"the short classifier and judge calls",
			"runs_in_progress values are not final",
		} {
			if !strings.Contains(spec.description, part) {
				t.Errorf("pilot_status description lacks %q", part)
			}
		}
		for _, gone := range []string{"stale sweep", "read error of the store", "rows with the status running"} {
			if strings.Contains(spec.description, gone) {
				t.Errorf("pilot_status description still has %q", gone)
			}
		}
	}
	if !found {
		t.Fatal("no tool pilot_status in the tool list")
	}
}

// mutation pin: the pilot_status description calls each id of blocked_by the id of a run -> this test fails
func TestMCPServerStatusDescriptionBlockedBy(t *testing.T) {
	for _, spec := range tools {
		if spec.name != "pilot_status" {
			continue
		}
		if stale := "the ids of the runs that block the upgrade"; strings.Contains(spec.description, stale) {
			t.Errorf("pilot_status description still has %q", stale)
		}
		if want := "clone-merge, which is no run id"; !strings.Contains(spec.description, want) {
			t.Errorf("pilot_status description lacks %q", want)
		}
		return
	}
	t.Fatal("no tool pilot_status in the tool list")
}

// mutation pin: remove the id check of toolSpec.path -> the case of the id
// with a slash fails.
func TestMCPServerRejectsBadArguments(t *testing.T) {
	tests := []struct {
		name    string
		tool    string
		args    map[string]any
		wantErr string
	}{
		{"id with a slash", "pilot_execution", map[string]any{"id": "a/b"}, "invalid id"},
		{"empty id", "pilot_execution", map[string]any{"id": ""}, "invalid id"},
		{"missing id", "pilot_execution_events", nil, "invalid id"},
		{"dot dot id", "pilot_execution", map[string]any{"id": ".."}, "invalid id"},
		{"task id with a slash", "pilot_task", map[string]any{"task_id": "../status"}, "invalid id"},
		{"empty task id", "pilot_task_events", map[string]any{"task_id": ""}, "invalid id"},
		{"missing query", "pilot_docs_search", nil, "missing argument q"},
		{"limit as text", "pilot_history", map[string]any{"limit": "x"}, "argument limit must be a whole number above 0"},
		{"limit zero", "pilot_history", map[string]any{"limit": 0}, "argument limit must be a whole number above 0"},
		{"unknown argument", "pilot_status", map[string]any{"url": "http://elsewhere"}, "unknown argument url"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := newFakeDaemon(t, http.StatusOK, "{}")
			cs := connect(t, Options{BaseURL: d.srv.URL})
			text, isErr := callTool(t, cs, tt.tool, tt.args)
			if !isErr || text != tt.wantErr {
				t.Errorf("result = %q (error %v), want the tool error %q", text, isErr, tt.wantErr)
			}
			if n := len(d.recorded()); n != 0 {
				t.Errorf("daemon got %d call(s), want none", n)
			}
		})
	}
}

// mutation pin: put the token into the URL as a query value in place of the
// header -> the case with a token fails.
func TestMCPServerSendsToken(t *testing.T) {
	tests := []struct {
		name     string
		token    string
		wantAuth string
	}{
		{"token set", testToken, "Bearer " + testToken},
		{"no token", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := newFakeDaemon(t, http.StatusOK, "{}")
			cs := connect(t, Options{BaseURL: d.srv.URL, Token: tt.token})
			if text, isErr := callTool(t, cs, "pilot_history", map[string]any{"limit": 3}); isErr {
				t.Fatalf("tool error %q", text)
			}
			calls := d.recorded()
			if len(calls) != 1 {
				t.Fatalf("daemon got %d call(s), want 1", len(calls))
			}
			c := calls[0]
			if tt.wantAuth == "" && c.hasAu {
				t.Errorf("Authorization header %q sent, want none", c.auth)
			}
			if tt.wantAuth != "" && c.auth != tt.wantAuth {
				t.Errorf("Authorization = %q, want %q", c.auth, tt.wantAuth)
			}
			if c.query != "limit=3" || strings.Contains(c.path, testToken) {
				t.Errorf("call = %s?%s, want /api/v1/history?limit=3 and no token in the URL", c.path, c.query)
			}
		})
	}
}

// countingTransport counts the requests it sends with the default
// transport.
type countingTransport struct{ n atomic.Int32 }

func (c *countingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return http.DefaultTransport.RoundTrip(req)
}

// TestMCPServerUsesTransport pins Options.Transport (GH-7045): a set round
// tripper carries each call, with the call timeout and the rule of no
// redirect; nil keeps the default transport.
func TestMCPServerUsesTransport(t *testing.T) {
	tests := []struct {
		name      string
		transport *countingTransport
		status    int
		wantError string
	}{
		{name: "no transport", status: http.StatusOK},
		{name: "a transport carries the call", transport: &countingTransport{}, status: http.StatusOK},
		{name: "a redirect stays an answer", transport: &countingTransport{}, status: http.StatusFound, wantError: "daemon answered 302"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := newFakeDaemon(t, tt.status, "{}")
			opts := Options{BaseURL: d.srv.URL}
			var rt http.RoundTripper
			if tt.transport != nil {
				opts.Transport = tt.transport
				rt = tt.transport
			}
			c := newCaller(opts.BaseURL, opts.Token, opts.Transport)
			if c.client.Transport != rt || c.client.Timeout != callTimeout || c.client.CheckRedirect == nil {
				t.Errorf("client = %+v, want the transport, the call timeout and the redirect rule", c.client)
			}
			cs := connect(t, opts)
			text, isErr := callTool(t, cs, "pilot_status", nil)
			if tt.wantError != "" {
				if !isErr || !strings.Contains(text, tt.wantError) {
					t.Errorf("result = %q (error %v), want %q", text, isErr, tt.wantError)
				}
			} else if isErr || text != "{}" {
				t.Errorf("result = %q (error %v), want the body", text, isErr)
			}
			if tt.transport != nil {
				if n := tt.transport.n.Load(); n != 1 {
					t.Errorf("the transport sent %d requests, want 1", n)
				}
			}
			if n := len(d.recorded()); n != 1 {
				t.Errorf("daemon got %d call(s), want 1", n)
			}
		})
	}
}

// recordingTransport keeps the context of the request and the context of
// the tool call that CallContext gives, and sends with the default transport.
type recordingTransport struct {
	reqCtx, callCtx context.Context
}

func (r *recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.reqCtx, r.callCtx = req.Context(), CallContext(req)
	return http.DefaultTransport.RoundTrip(req)
}

// TestCallerMarksCallContext pins GH-7047: the request of a call gives the
// context of the tool call through CallContext, free of the time limit of
// the HTTP client, so a transport sees a cancel of the call after that time
// limit; a request that no tool sent gives its own context.
func TestCallerMarksCallContext(t *testing.T) {
	tests := []struct {
		name     string
		viaTool  bool
		wantCall bool
	}{
		{name: "a call of the caller", viaTool: true, wantCall: true},
		{name: "a request that no tool sent", viaTool: false, wantCall: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := newFakeDaemon(t, http.StatusOK, "{}")
			rt := &recordingTransport{}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.viaTool {
				c := newCaller(d.srv.URL, "", rt)
				if body, err := c.get(ctx, "/api/v1/status"); err != nil || body != "{}" {
					t.Fatalf("get = %q, %v; want the body", body, err)
				}
			} else {
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.srv.URL, nil)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := (&http.Client{Transport: rt, Timeout: callTimeout}).Do(req)
				if err != nil {
					t.Fatal(err)
				}
				_ = resp.Body.Close()
			}
			if _, ok := rt.reqCtx.Deadline(); !ok {
				t.Fatalf("the request context has no deadline, want the time limit of the client")
			}
			_, callHasDeadline := rt.callCtx.Deadline()
			if tt.wantCall {
				if callHasDeadline {
					t.Errorf("CallContext has a deadline, want the context of the tool call without the time limit of the client")
				}
				cancel()
				select {
				case <-rt.callCtx.Done():
				case <-time.After(time.Second):
					t.Fatal("CallContext did not end on a cancel of the tool call")
				}
				if !errors.Is(rt.callCtx.Err(), context.Canceled) {
					t.Errorf("CallContext error = %v, want context.Canceled", rt.callCtx.Err())
				}
			} else if rt.callCtx != rt.reqCtx {
				t.Errorf("CallContext = %v, want the context of the request", rt.callCtx)
			}
		})
	}
}

func TestMCPServerErrorAnswers(t *testing.T) {
	longBody := "start-of-body " + strings.Repeat("x", 486) + "TAIL-AFTER-500"
	closed := newFakeDaemon(t, http.StatusOK, "{}")
	closedURL := closed.srv.URL
	closed.srv.Close()

	tests := []struct {
		name     string
		status   int
		body     string
		baseURL  string // set: call this address in place of the fake daemon
		want     []string
		wantNot  []string
		wantCall bool
	}{
		{name: "401", status: http.StatusUnauthorized, body: "unauthorized " + testToken, want: []string{"the daemon refused the token"}, wantCall: true},
		{name: "403", status: http.StatusForbidden, body: "forbidden", want: []string{"the daemon refused the token"}, wantCall: true},
		{name: "500", status: http.StatusInternalServerError, body: longBody, want: []string{"daemon answered 500", "start-of-body"}, wantNot: []string{"TAIL-AFTER-500"}, wantCall: true},
		{name: "404", status: http.StatusNotFound, body: "unknown execution\n", want: []string{"daemon answered 404: unknown execution"}, wantCall: true},
		{name: "daemon down", baseURL: closedURL, want: []string{"daemon not reachable at " + closedURL}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := newFakeDaemon(t, tt.status, tt.body)
			base := d.srv.URL
			if tt.baseURL != "" {
				base = tt.baseURL
			}
			cs := connect(t, Options{BaseURL: base, Token: testToken})
			text, isErr := callTool(t, cs, "pilot_status", nil)
			if !isErr {
				t.Fatalf("result %q has no error mark", text)
			}
			for _, w := range tt.want {
				if !strings.Contains(text, w) {
					t.Errorf("text %q does not hold %q", text, w)
				}
			}
			for _, w := range append(tt.wantNot, testToken) {
				if strings.Contains(text, w) {
					t.Errorf("text %q holds %q", text, w)
				}
			}
			if got := len(d.recorded()) > 0; got != tt.wantCall {
				t.Errorf("daemon called = %v, want %v", got, tt.wantCall)
			}
		})
	}
}

func TestMCPServerCutsLargeAnswer(t *testing.T) {
	tests := []struct {
		name     string
		size     int
		wantText func(body string) string
	}{
		{"300 KB is cut", 300 * 1024, func(body string) string { return body[:maxAnswerBytes] + "\n[answer cut at 256 KB]" }},
		{"256 KB is whole", maxAnswerBytes, func(body string) string { return body }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var b strings.Builder
			for i := 0; b.Len() < tt.size; i++ {
				b.WriteString(strconv.Itoa(i % 10))
			}
			body := b.String()
			d := newFakeDaemon(t, http.StatusOK, body)
			cs := connect(t, Options{BaseURL: d.srv.URL})
			text, isErr := callTool(t, cs, "pilot_queue", nil)
			if isErr {
				t.Fatalf("tool error %q", text[:min(len(text), 200)])
			}
			if want := tt.wantText(body); text != want {
				t.Errorf("text has %d bytes and ends %q, want %d bytes ending %q", len(text), text[max(0, len(text)-40):], len(want), want[max(0, len(want)-40):])
			}
		})
	}
}

// TestMCPServerImportsNoStore pins the rule that the package is a client of
// the daemon API: it imports no store and no package of this repository.
func TestMCPServerImportsNoStore(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), f, src, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", f, err)
		}
		checked++
		for _, imp := range parsed.Imports {
			path, _ := strconv.Unquote(imp.Path.Value)
			switch {
			case path == "database/sql", strings.HasSuffix(path, "/internal/memory"):
				t.Errorf("%s imports %s: the package must not open a store", f, path)
			case strings.HasPrefix(path, "github.com/qf-studio/pilot/"):
				t.Errorf("%s imports %s: the package imports no package of this repository", f, path)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no source file checked")
	}
}

// mutation pin: argLimit puts the bounds of the limit between "The number of" and "to read" -> this test fails
func TestToolLimitDescriptionWordOrder(t *testing.T) {
	const wantAlerts = "The number of last fired alerts to read (default 50, at most 200; a whole number above 0). Without it the daemon uses its default."
	found := false
	for _, tool := range tools {
		for _, arg := range tool.args {
			if arg.name != "limit" {
				continue
			}
			if strings.Contains(arg.description, ") to read") {
				t.Errorf("tool %s: limit description has the bounds before \"to read\": %q", tool.name, arg.description)
			}
			if tool.name == "pilot_alerts" {
				found = true
				if arg.description != wantAlerts {
					t.Errorf("pilot_alerts limit description = %q\nwant %q", arg.description, wantAlerts)
				}
			}
		}
	}
	if !found {
		t.Error("pilot_alerts has no limit argument")
	}
}
