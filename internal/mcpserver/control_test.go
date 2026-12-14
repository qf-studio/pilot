package mcpserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const testControlToken = "test-pilot-control-token"

// wantControlToolNames is the control tool table of GH-7054 and GH-7059.
var wantControlToolNames = []string{"pilot_admission_pause", "pilot_admission_resume", "pilot_upgrade_start"}

// controlCall is one request that the fake control daemon got.
type controlCall struct {
	method string
	path   string
	header http.Header
	body   string
}

// controlDaemon answers every route with status and body and keeps the
// method, the headers and the body of each call.
type controlDaemon struct {
	srv    *httptest.Server
	status int
	body   string

	mu    sync.Mutex
	calls []controlCall
}

func newControlDaemon(t *testing.T, status int, body string) *controlDaemon {
	t.Helper()
	d := &controlDaemon{status: status, body: body}
	d.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		d.mu.Lock()
		d.calls = append(d.calls, controlCall{method: r.Method, path: r.URL.RequestURI(), header: r.Header.Clone(), body: string(b)})
		d.mu.Unlock()
		w.WriteHeader(d.status)
		_, _ = w.Write([]byte(d.body))
	}))
	t.Cleanup(d.srv.Close)
	return d
}

func (d *controlDaemon) recorded() []controlCall {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]controlCall(nil), d.calls...)
}

// mutation pin: add the control tools with an empty control token -> the
// case "no control token" fails.
func TestMCPServerControlToolList(t *testing.T) {
	tests := []struct {
		name         string
		controlToken string
		wantNames    []string
		wantInstr    string
	}{
		{name: "no control token", controlToken: "", wantNames: wantToolNames, wantInstr: readInstructions},
		{name: "control token", controlToken: testControlToken, wantNames: append(append([]string(nil), wantToolNames...), wantControlToolNames...), wantInstr: controlInstructions},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := newControlDaemon(t, http.StatusOK, "{}")
			cs := connect(t, Options{BaseURL: d.srv.URL, Token: testToken, ControlToken: tt.controlToken})
			if got := cs.InitializeResult().Instructions; got != tt.wantInstr {
				t.Errorf("instructions = %q\nwant %q", got, tt.wantInstr)
			}
			res, err := cs.ListTools(context.Background(), nil)
			if err != nil {
				t.Fatalf("ListTools: %v", err)
			}
			control := map[string]bool{}
			for _, name := range wantControlToolNames {
				control[name] = true
			}
			var got []string
			for _, tool := range res.Tools {
				got = append(got, tool.Name)
				a := tool.Annotations
				if a == nil {
					t.Errorf("tool %s has no marks", tool.Name)
					continue
				}
				if a.OpenWorldHint == nil || *a.OpenWorldHint {
					t.Errorf("tool %s: open-world mark %v, want false", tool.Name, a.OpenWorldHint)
				}
				if !control[tool.Name] {
					if !a.ReadOnlyHint || !a.IdempotentHint || a.DestructiveHint != nil {
						t.Errorf("read tool %s marks = %+v, want read-only and idempotent as before", tool.Name, a)
					}
					continue
				}
				if a.ReadOnlyHint {
					t.Errorf("control tool %s has the read-only mark", tool.Name)
				}
				if a.DestructiveHint == nil || *a.DestructiveHint {
					t.Errorf("control tool %s: destructive mark %v, want an explicit false", tool.Name, a.DestructiveHint)
				}
				if !a.IdempotentHint {
					t.Errorf("control tool %s has no idempotent mark", tool.Name)
				}
				if tool.Description == "" {
					t.Errorf("control tool %s has no description", tool.Name)
				}
			}
			want := append([]string(nil), tt.wantNames...)
			sort.Strings(got)
			sort.Strings(want)
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("tools = %v\nwant    %v", got, want)
			}
			if n := len(d.recorded()); n != 0 {
				t.Errorf("listing the tools made %d daemon call(s), want none", n)
			}
		})
	}
}

// mutation pin: send the read token on a control call -> each case fails on
// its headers.
func TestMCPServerControlCallHeaders(t *testing.T) {
	tests := []struct {
		name     string
		tool     string
		wantPath string
	}{
		{"pause", "pilot_admission_pause", "/api/v1/control/admission/pause"},
		{"resume", "pilot_admission_resume", "/api/v1/control/admission/resume"},
		{"upgrade start", "pilot_upgrade_start", "/api/v1/control/upgrade"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			const answerBody = `{"paused":true,"owners":["operator"]}`
			d := newControlDaemon(t, http.StatusOK, answerBody)
			cs := connect(t, Options{BaseURL: d.srv.URL, Token: testToken, ControlToken: testControlToken})
			text, isErr := callTool(t, cs, tt.tool, nil)
			if isErr || text != answerBody {
				t.Fatalf("result = %q (error %v), want the body of the route", text, isErr)
			}
			calls := d.recorded()
			if len(calls) != 1 {
				t.Fatalf("daemon got %d call(s), want 1", len(calls))
			}
			c := calls[0]
			if c.method != http.MethodPost || c.path != tt.wantPath {
				t.Errorf("call = %s %s, want POST %s", c.method, c.path, tt.wantPath)
			}
			if got := c.header.Get("Authorization"); got != "Bearer "+testControlToken {
				t.Errorf("Authorization = %q, want the control token", got)
			}
			if got := c.header.Get("X-Pilot-Actor"); got != "pilot-mcp" {
				t.Errorf("X-Pilot-Actor = %q, want pilot-mcp", got)
			}
			for name, values := range c.header {
				for _, v := range values {
					if strings.Contains(v, testToken) {
						t.Errorf("header %s = %q holds the read token", name, v)
					}
				}
			}
			if c.body != "" {
				t.Errorf("body = %q, want none for a tool without arguments", c.body)
			}
		})
	}
}

func TestMCPServerControlErrorAnswers(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		wantErr bool
		want    string
	}{
		{name: "200", status: http.StatusOK, body: `{"paused":true}`, want: `{"paused":true}`},
		{name: "202", status: http.StatusAccepted, body: `{"queued":true}`, want: `{"queued":true}`},
		{name: "401", status: http.StatusUnauthorized, body: "unauthorized " + testControlToken, wantErr: true, want: "the daemon refused the control token"},
		{name: "403", status: http.StatusForbidden, body: "forbidden " + testToken, wantErr: true, want: "the daemon refused the control token"},
		{name: "404", status: http.StatusNotFound, body: "404 page not found", wantErr: true, want: "the daemon has no control routes (they need a control token and run_as_user in its config)"},
		{name: "409", status: http.StatusConflict, body: "admission is held by the self-upgrade\n", wantErr: true, want: "daemon answered 409: admission is held by the self-upgrade"},
		{name: "503", status: http.StatusServiceUnavailable, body: "admission control not available", wantErr: true, want: "daemon answered 503: admission control not available"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := newControlDaemon(t, tt.status, tt.body)
			cs := connect(t, Options{BaseURL: d.srv.URL, Token: testToken, ControlToken: testControlToken})
			text, isErr := callTool(t, cs, "pilot_admission_pause", nil)
			if isErr != tt.wantErr || text != tt.want {
				t.Errorf("result = %q (error %v), want %q (error %v)", text, isErr, tt.want, tt.wantErr)
			}
			if tt.wantErr {
				for _, tok := range []string{testToken, testControlToken} {
					if strings.Contains(text, tok) {
						t.Errorf("error text %q holds a token", text)
					}
				}
			}
			if n := len(d.recorded()); n != 1 {
				t.Errorf("daemon got %d call(s), want 1", n)
			}
		})
	}
}

// TestMCPServerControlBody pins the body of a control entry with arguments:
// they go as a JSON body with its content type, never as a query value; a
// tool without arguments refuses an unknown one before any call.
func TestMCPServerControlBody(t *testing.T) {
	spec := toolSpec{
		name:   "pilot_test_control",
		route:  "/api/v1/control/test",
		method: http.MethodPost,
		args:   []toolArg{{name: "reason", kind: argText, required: true, description: "why"}},
		body:   func(v map[string]string) any { return map[string]string{"reason": v["reason"]} },
	}
	tests := []struct {
		name     string
		spec     toolSpec
		args     string
		wantErr  string
		wantBody string
		wantType string
	}{
		{name: "arguments go into the body", spec: spec, args: `{"reason":"maintenance"}`, wantBody: `{"reason":"maintenance"}`, wantType: "application/json"},
		{name: "missing argument", spec: spec, args: `{}`, wantErr: "missing argument reason"},
		{name: "unknown argument of the pause", spec: controlTools[0], args: `{"owner":"self-upgrade"}`, wantErr: "unknown argument owner"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := newControlDaemon(t, http.StatusOK, "{}")
			c := newCaller(d.srv.URL, testToken, nil)
			c.controlToken = testControlToken
			res, err := tt.spec.handler(c)(context.Background(), &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{Arguments: json.RawMessage(tt.args)}})
			if err != nil {
				t.Fatalf("protocol error %v", err)
			}
			text := res.Content[0].(*mcp.TextContent).Text
			calls := d.recorded()
			if tt.wantErr != "" {
				if !res.IsError || text != tt.wantErr {
					t.Errorf("result = %q (error %v), want the tool error %q", text, res.IsError, tt.wantErr)
				}
				if len(calls) != 0 {
					t.Errorf("daemon got %d call(s), want none", len(calls))
				}
				return
			}
			if res.IsError {
				t.Fatalf("tool error %q", text)
			}
			if len(calls) != 1 {
				t.Fatalf("daemon got %d call(s), want 1", len(calls))
			}
			if calls[0].path != spec.route || calls[0].body != tt.wantBody || calls[0].header.Get("Content-Type") != tt.wantType {
				t.Errorf("call = %s body %q type %q, want %s body %q type %q", calls[0].path, calls[0].body, calls[0].header.Get("Content-Type"), spec.route, tt.wantBody, tt.wantType)
			}
		})
	}
}

// TestMCPServerControlUpgrade covers pilot_upgrade_start (GH-7059): a POST
// with the control token to the route upgrade; 202 gives the body, 409 a
// tool error with the body and 501 the fixed text of a daemon with no
// self-upgrade.
//
// mutation pin: drop statusErrors from the entry -> the case "501" fails.
func TestMCPServerControlUpgrade(t *testing.T) {
	tests := []struct {
		name    string
		status  int
		body    string
		wantErr bool
		want    string
	}{
		{
			name:   "202 accepted",
			status: http.StatusAccepted,
			body:   `{"result":"accepted","current_version":"v2.339.0","latest_version":"v2.340.0"}`,
			want:   `{"result":"accepted","current_version":"v2.339.0","latest_version":"v2.340.0"}`,
		},
		{
			name:    "409 busy",
			status:  http.StatusConflict,
			body:    `{"result":"busy","current_version":"v2.339.0","latest_version":"v2.340.0"}` + "\n",
			wantErr: true,
			want:    `daemon answered 409: {"result":"busy","current_version":"v2.339.0","latest_version":"v2.340.0"}`,
		},
		{
			name:    "409 no update",
			status:  http.StatusConflict,
			body:    `{"result":"no_update","current_version":"v2.340.0","latest_version":"v2.340.0"}`,
			wantErr: true,
			want:    `daemon answered 409: {"result":"no_update","current_version":"v2.340.0","latest_version":"v2.340.0"}`,
		},
		{
			name:    "501",
			status:  http.StatusNotImplemented,
			body:    `{"result":"not_supported","current_version":"v2.339.0","latest_version":""}`,
			wantErr: true,
			want:    "this daemon has no self-upgrade",
		},
		{
			name:    "404 no control routes",
			status:  http.StatusNotFound,
			body:    "404 page not found",
			wantErr: true,
			want:    "the daemon has no control routes (they need a control token and run_as_user in its config)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := newControlDaemon(t, tt.status, tt.body)
			cs := connect(t, Options{BaseURL: d.srv.URL, Token: testToken, ControlToken: testControlToken})
			text, isErr := callTool(t, cs, "pilot_upgrade_start", nil)
			if isErr != tt.wantErr || text != tt.want {
				t.Errorf("result = %q (error %v), want %q (error %v)", text, isErr, tt.want, tt.wantErr)
			}
			calls := d.recorded()
			if len(calls) != 1 {
				t.Fatalf("daemon got %d call(s), want 1", len(calls))
			}
			c := calls[0]
			if c.method != http.MethodPost || c.path != "/api/v1/control/upgrade" {
				t.Errorf("call = %s %s, want POST /api/v1/control/upgrade", c.method, c.path)
			}
			if got := c.header.Get("Authorization"); got != "Bearer "+testControlToken {
				t.Errorf("Authorization = %q, want the control token", got)
			}
			if c.body != "" {
				t.Errorf("body = %q, want none", c.body)
			}
		})
	}
}

// TestMCPServerControlInstructions: the instructions with a control token
// name each control tool as one that changes state.
func TestMCPServerControlInstructions(t *testing.T) {
	for _, tool := range controlTools {
		t.Run(tool.name, func(t *testing.T) {
			if !strings.Contains(controlInstructions, tool.name) {
				t.Errorf("control instructions do not name %s:\n%s", tool.name, controlInstructions)
			}
			if strings.Contains(readInstructions, tool.name) {
				t.Errorf("read instructions name the control tool %s", tool.name)
			}
		})
	}
}
