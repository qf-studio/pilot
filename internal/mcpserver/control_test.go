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
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const testControlToken = "test-pilot-control-token"

// wantControlToolNames is the control tool table of GH-7054, GH-7059,
// GH-7060 and GH-7061.
var wantControlToolNames = []string{"pilot_admission_pause", "pilot_admission_resume", "pilot_upgrade_start", "pilot_approval_decide", "pilot_task_retry"}

// wantDestructive lists the control tools with the destructive mark true
// (GH-7060); every other control tool has destructive false.
var wantDestructive = map[string]bool{"pilot_approval_decide": true}

// wantNotIdempotent lists the control tools with no idempotent mark (GH-7060,
// GH-7061, GH-7120); every other control tool has idempotent true.
var wantNotIdempotent = map[string]bool{"pilot_approval_decide": true, "pilot_task_retry": true, "pilot_upgrade_start": true}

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
				destructive := wantDestructive[tool.Name]
				if a.DestructiveHint == nil || *a.DestructiveHint != destructive {
					t.Errorf("control tool %s: destructive mark %v, want an explicit %v", tool.Name, a.DestructiveHint, destructive)
				}
				if idempotent := !wantNotIdempotent[tool.Name]; a.IdempotentHint != idempotent {
					t.Errorf("control tool %s: idempotent mark %v, want %v", tool.Name, a.IdempotentHint, idempotent)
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
		name:    "pilot_test_control",
		control: true,
		route:   "/api/v1/control/test",
		args:    []toolArg{{name: "reason", kind: argText, required: true, description: "why"}},
		body:    func(v map[string]string) any { return map[string]string{"reason": v["reason"]} },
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
	// GH-7120: a second start after an ended attempt starts a new one, so
	// the tool is not idempotent; the description names each answer and the
	// age of the version check that the decision uses.
	t.Run("marks and description", func(t *testing.T) {
		d := newControlDaemon(t, http.StatusOK, "{}")
		cs := connect(t, Options{BaseURL: d.srv.URL, Token: testToken, ControlToken: testControlToken})
		res, err := cs.ListTools(context.Background(), nil)
		if err != nil {
			t.Fatalf("ListTools: %v", err)
		}
		var found *mcp.Tool
		for _, tool := range res.Tools {
			if tool.Name == "pilot_upgrade_start" {
				found = tool
			}
		}
		if found == nil {
			t.Fatal("pilot_upgrade_start is absent with a control token")
		}
		a := found.Annotations
		if a == nil || a.ReadOnlyHint || a.DestructiveHint == nil || *a.DestructiveHint || a.IdempotentHint {
			t.Errorf("marks = %+v, want read-only false, destructive false, idempotent false", a)
		}
		for _, part := range []string{"accepted", "busy", "no_update", "no_version_check", "operator_pause", "not supported", "last version check", "at most 5 minutes old", "pilot_status"} {
			if !strings.Contains(found.Description, part) {
				t.Errorf("description has no %q:\n%s", part, found.Description)
			}
		}
	})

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
			name:    "409 operator pause",
			status:  http.StatusConflict,
			body:    `{"result":"operator_pause","current_version":"v2.339.0","latest_version":"v2.340.0"}` + "\n",
			wantErr: true,
			want:    `daemon answered 409: {"result":"operator_pause","current_version":"v2.339.0","latest_version":"v2.340.0"}`,
		},
		{
			// GH-7120: no result of a version check yet.
			name:    "503 no version check",
			status:  http.StatusServiceUnavailable,
			body:    `{"result":"no_version_check","current_version":"v2.339.0","latest_version":""}` + "\n",
			wantErr: true,
			want:    `daemon answered 503: {"result":"no_version_check","current_version":"v2.339.0","latest_version":""}`,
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

// TestMCPServerControlApprovalDecide covers pilot_approval_decide (GH-7060):
// it exists only with a control token, has the destructive mark, sends a POST
// with a JSON body of decision and reason to the control route of the
// request, refuses a bad request id, a bad decision word and a
// request_changes with no reason before any call, and gives a 409 as a tool
// error with the body.
func TestMCPServerControlApprovalDecide(t *testing.T) {
	t.Run("only with a control token and destructive", func(t *testing.T) {
		for _, token := range []string{"", testControlToken} {
			d := newControlDaemon(t, http.StatusOK, "{}")
			cs := connect(t, Options{BaseURL: d.srv.URL, Token: testToken, ControlToken: token})
			res, err := cs.ListTools(context.Background(), nil)
			if err != nil {
				t.Fatalf("ListTools: %v", err)
			}
			var found *mcp.Tool
			for _, tool := range res.Tools {
				if tool.Name == "pilot_approval_decide" {
					found = tool
				}
			}
			if token == "" {
				if found != nil {
					t.Errorf("pilot_approval_decide exists with no control token")
				}
				continue
			}
			if found == nil {
				t.Fatalf("pilot_approval_decide is absent with a control token")
			}
			a := found.Annotations
			if a == nil || a.ReadOnlyHint || a.DestructiveHint == nil || !*a.DestructiveHint || a.IdempotentHint {
				t.Errorf("marks = %+v, want read-only false, destructive true, idempotent false", a)
			}
			for _, part := range []string{"pilot_approvals", "can merge", "final", "Ask the person"} {
				if !strings.Contains(found.Description, part) {
					t.Errorf("description has no %q:\n%s", part, found.Description)
				}
			}
		}
	})

	tests := []struct {
		name     string
		status   int
		body     string
		args     map[string]any
		wantErr  bool
		want     string
		wantPath string // "" = the daemon gets no call
		wantBody string
	}{
		{
			name:     "approve",
			status:   http.StatusOK,
			body:     `{"requestId":"req-1","decision":"approve","by":"mcp:pilot-mcp"}`,
			args:     map[string]any{"request_id": "req-1", "decision": "approve"},
			want:     `{"requestId":"req-1","decision":"approve","by":"mcp:pilot-mcp"}`,
			wantPath: "/api/v1/control/approvals/req-1/decision",
			wantBody: `{"decision":"approve"}`,
		},
		{
			name:     "request_changes with a reason and an escaped id",
			status:   http.StatusOK,
			body:     `{}`,
			args:     map[string]any{"request_id": "req 2", "decision": "request_changes", "reason": "rename the flag"},
			want:     `{}`,
			wantPath: "/api/v1/control/approvals/req%202/decision",
			wantBody: `{"decision":"request_changes","reason":"rename the flag"}`,
		},
		{
			name:     "409 second decision",
			status:   http.StatusConflict,
			body:     "approval already decided\n",
			args:     map[string]any{"request_id": "req-1", "decision": "reject"},
			wantErr:  true,
			want:     "daemon answered 409: approval already decided",
			wantPath: "/api/v1/control/approvals/req-1/decision",
			wantBody: `{"decision":"reject"}`,
		},
		{
			// GH-7072: the 404 text of decideApproval for an unknown request
			// comes back with the body.
			name:     "404 unknown approval request",
			status:   http.StatusNotFound,
			body:     "unknown approval request\n",
			args:     map[string]any{"request_id": "req-9", "decision": "approve"},
			wantErr:  true,
			want:     "daemon answered 404: unknown approval request",
			wantPath: "/api/v1/control/approvals/req-9/decision",
			wantBody: `{"decision":"approve"}`,
		},
		{
			name:     "plain 404 no control routes",
			status:   http.StatusNotFound,
			body:     "404 page not found\n",
			args:     map[string]any{"request_id": "req-9", "decision": "approve"},
			wantErr:  true,
			want:     errNoControlRoutes.Error(),
			wantPath: "/api/v1/control/approvals/req-9/decision",
			wantBody: `{"decision":"approve"}`,
		},
		{
			name:    "request id with a slash",
			args:    map[string]any{"request_id": "req/../../upgrade", "decision": "approve"},
			wantErr: true,
			want:    "invalid id",
		},
		{
			name:    "empty request id",
			args:    map[string]any{"request_id": "", "decision": "approve"},
			wantErr: true,
			want:    "invalid id",
		},
		{
			name:    "unknown decision word",
			args:    map[string]any{"request_id": "req-1", "decision": "merge"},
			wantErr: true,
			want:    "argument decision must be one of approve, reject, request_changes",
		},
		{
			name:    "request_changes with no reason",
			args:    map[string]any{"request_id": "req-1", "decision": "request_changes", "reason": "  "},
			wantErr: true,
			want:    "request_changes needs a reason",
		},
		{
			name:    "missing decision",
			args:    map[string]any{"request_id": "req-1"},
			wantErr: true,
			want:    "missing argument decision",
		},
		{
			name:    "a field by",
			args:    map[string]any{"request_id": "req-1", "decision": "approve", "by": "the-founder"},
			wantErr: true,
			want:    "unknown argument by",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status := tt.status
			if status == 0 {
				status = http.StatusOK
			}
			d := newControlDaemon(t, status, tt.body)
			cs := connect(t, Options{BaseURL: d.srv.URL, Token: testToken, ControlToken: testControlToken})
			text, isErr := callTool(t, cs, "pilot_approval_decide", tt.args)
			if isErr != tt.wantErr || text != tt.want {
				t.Errorf("result = %q (error %v), want %q (error %v)", text, isErr, tt.want, tt.wantErr)
			}
			calls := d.recorded()
			if tt.wantPath == "" {
				if len(calls) != 0 {
					t.Errorf("daemon got %d call(s), want none", len(calls))
				}
				return
			}
			if len(calls) != 1 {
				t.Fatalf("daemon got %d call(s), want 1", len(calls))
			}
			c := calls[0]
			if c.method != http.MethodPost || c.path != tt.wantPath {
				t.Errorf("call = %s %s, want POST %s", c.method, c.path, tt.wantPath)
			}
			if c.body != tt.wantBody || c.header.Get("Content-Type") != "application/json" {
				t.Errorf("body = %q type %q, want %q application/json", c.body, c.header.Get("Content-Type"), tt.wantBody)
			}
			if got := c.header.Get("Authorization"); got != "Bearer "+testControlToken {
				t.Errorf("Authorization = %q, want the control token", got)
			}
		})
	}
}

// TestMCPServerControlTaskRetry covers pilot_task_retry (GH-7061): it exists
// only with a control token with read-only, destructive and idempotent false,
// sends a POST to the retry route of the escaped task id with the project in
// the body only when it is given, refuses an empty task id or one with a
// slash before any call, and gives a 409, a 404 and a 501 as tool errors.
//
// mutation pin: always send the project in the body -> the case "no
// project" fails on its body; map each 404 to the text of absent control
// routes -> the case "404 unknown task" fails (GH-7072).
func TestMCPServerControlTaskRetry(t *testing.T) {
	t.Run("only with a control token and its marks", func(t *testing.T) {
		for _, token := range []string{"", testControlToken} {
			d := newControlDaemon(t, http.StatusOK, "{}")
			cs := connect(t, Options{BaseURL: d.srv.URL, Token: testToken, ControlToken: token})
			res, err := cs.ListTools(context.Background(), nil)
			if err != nil {
				t.Fatalf("ListTools: %v", err)
			}
			var found *mcp.Tool
			for _, tool := range res.Tools {
				if tool.Name == "pilot_task_retry" {
					found = tool
				}
			}
			if token == "" {
				if found != nil {
					t.Errorf("pilot_task_retry exists with no control token")
				}
				continue
			}
			if found == nil {
				t.Fatalf("pilot_task_retry is absent with a control token")
			}
			a := found.Annotations
			if a == nil || a.ReadOnlyHint || a.DestructiveHint == nil || *a.DestructiveHint || a.IdempotentHint {
				t.Errorf("marks = %+v, want read-only false, destructive false, idempotent false", a)
			}
			for _, part := range []string{"GitHub ticket", "failed", "held for a person", "stalled", "canceled", "changes labels", "next polls", "lists the label changes", "pilot_task"} {
				if !strings.Contains(found.Description, part) {
					t.Errorf("description has no %q:\n%s", part, found.Description)
				}
			}
		}
	})

	tests := []struct {
		name     string
		status   int
		body     string
		args     map[string]any
		wantErr  bool
		want     string
		wantPath string // "" = the daemon gets no call
		wantBody string
	}{
		{
			name:     "no project",
			status:   http.StatusAccepted,
			body:     `{"result":"gesture applied","changes":["remove pilot","add pilot"]}`,
			args:     map[string]any{"task_id": "GH-12"},
			want:     `{"result":"gesture applied","changes":["remove pilot","add pilot"]}`,
			wantPath: "/api/v1/control/tasks/GH-12/retry",
			wantBody: `{}`,
		},
		{
			name:     "with a project",
			status:   http.StatusAccepted,
			body:     `{}`,
			args:     map[string]any{"task_id": "GH-12", "project": "/srv/app"},
			want:     `{}`,
			wantPath: "/api/v1/control/tasks/GH-12/retry",
			wantBody: `{"project":"/srv/app"}`,
		},
		{
			name:     "escaped task id",
			status:   http.StatusAccepted,
			body:     `{}`,
			args:     map[string]any{"task_id": "GH 12"},
			want:     `{}`,
			wantPath: "/api/v1/control/tasks/GH%2012/retry",
			wantBody: `{}`,
		},
		{
			name:     "409 refusal",
			status:   http.StatusConflict,
			body:     `{"result":"in progress","changes":[]}`,
			args:     map[string]any{"task_id": "GH-12"},
			wantErr:  true,
			want:     `daemon answered 409: {"result":"in progress","changes":[]}`,
			wantPath: "/api/v1/control/tasks/GH-12/retry",
			wantBody: `{}`,
		},
		{
			// GH-7072: the 404 of the route for an unknown task has a JSON
			// body with a field result; it is not the 404 of absent routes.
			name:     "404 unknown task",
			status:   http.StatusNotFound,
			body:     `{"result":"unknown task","changes":[]}`,
			args:     map[string]any{"task_id": "GH-12"},
			wantErr:  true,
			want:     `daemon answered 404: {"result":"unknown task","changes":[]}`,
			wantPath: "/api/v1/control/tasks/GH-12/retry",
			wantBody: `{}`,
		},
		{
			name:     "404 unknown project",
			status:   http.StatusNotFound,
			body:     `{"result":"unknown project","changes":[]}`,
			args:     map[string]any{"task_id": "GH-12", "project": "/srv/other"},
			wantErr:  true,
			want:     `daemon answered 404: {"result":"unknown project","changes":[]}`,
			wantPath: "/api/v1/control/tasks/GH-12/retry",
			wantBody: `{"project":"/srv/other"}`,
		},
		{
			name:     "plain 404 no control routes",
			status:   http.StatusNotFound,
			body:     "404 page not found\n",
			args:     map[string]any{"task_id": "GH-12"},
			wantErr:  true,
			want:     errNoControlRoutes.Error(),
			wantPath: "/api/v1/control/tasks/GH-12/retry",
			wantBody: `{}`,
		},
		{
			name:     "409 project needed",
			status:   http.StatusConflict,
			body:     `{"result":"project needed","changes":[],"projects":["/srv/a","/srv/b"]}`,
			args:     map[string]any{"task_id": "GH-12"},
			wantErr:  true,
			want:     `daemon answered 409: {"result":"project needed","changes":[],"projects":["/srv/a","/srv/b"]}`,
			wantPath: "/api/v1/control/tasks/GH-12/retry",
			wantBody: `{}`,
		},
		{
			name:     "501 no retry",
			status:   http.StatusNotImplemented,
			body:     `{"result":"not supported","changes":[]}`,
			args:     map[string]any{"task_id": "GH-12"},
			wantErr:  true,
			want:     errNoTaskRetry,
			wantPath: "/api/v1/control/tasks/GH-12/retry",
			wantBody: `{}`,
		},
		{
			name:    "task id with a slash",
			args:    map[string]any{"task_id": "GH-12/../../upgrade"},
			wantErr: true,
			want:    "invalid id",
		},
		{
			name:    "empty task id",
			args:    map[string]any{"task_id": ""},
			wantErr: true,
			want:    "invalid id",
		},
		{
			name:    "missing task id",
			args:    map[string]any{},
			wantErr: true,
			want:    "invalid id",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status := tt.status
			if status == 0 {
				status = http.StatusOK
			}
			d := newControlDaemon(t, status, tt.body)
			cs := connect(t, Options{BaseURL: d.srv.URL, Token: testToken, ControlToken: testControlToken})
			text, isErr := callTool(t, cs, "pilot_task_retry", tt.args)
			if isErr != tt.wantErr || text != tt.want {
				t.Errorf("result = %q (error %v), want %q (error %v)", text, isErr, tt.want, tt.wantErr)
			}
			calls := d.recorded()
			if tt.wantPath == "" {
				if len(calls) != 0 {
					t.Errorf("daemon got %d call(s), want none", len(calls))
				}
				return
			}
			if len(calls) != 1 {
				t.Fatalf("daemon got %d call(s), want 1", len(calls))
			}
			c := calls[0]
			if c.method != http.MethodPost || c.path != tt.wantPath {
				t.Errorf("call = %s %s, want POST %s", c.method, c.path, tt.wantPath)
			}
			if c.body != tt.wantBody {
				t.Errorf("body = %q, want %q", c.body, tt.wantBody)
			}
			if got := c.header.Get("Authorization"); got != "Bearer "+testControlToken {
				t.Errorf("Authorization = %q, want the control token", got)
			}
		})
	}
}

// noAnswerDaemon reads each request whole and then gives no answer: it
// waits until the client gives up (silent) or closes the connection
// (hijack). calls counts the requests it got.
func noAnswerDaemon(t *testing.T, hijack bool) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.ReadAll(r.Body)
		calls.Add(1)
		if hijack {
			hj, ok := w.(http.Hijacker)
			if !ok {
				t.Errorf("the test server cannot hijack")
				return
			}
			conn, _, err := hj.Hijack()
			if err != nil {
				t.Errorf("hijack: %v", err)
				return
			}
			_ = conn.Close()
			return
		}
		select {
		case <-r.Context().Done():
		case <-release:
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })
	return srv, &calls
}

// TestMCPServerControlNoAnswer: a control tool that is not idempotent and
// gets no answer after its request was sent says that the call may have
// been applied and names its read tool (GH-7078); a refused connection and
// an idempotent tool keep "daemon not reachable".
//
// mutation pin: drop the noAnswerError check from caller.post -> the cases
// "time-out" and "connection closed" fail.
func TestMCPServerControlNoAnswer(t *testing.T) {
	old := callTimeout
	callTimeout = 300 * time.Millisecond
	t.Cleanup(func() { callTimeout = old })

	closed := httptest.NewServer(http.NotFoundHandler())
	closedURL := closed.URL
	closed.Close()

	tests := []struct {
		name     string
		daemon   string // "silent", "hijack" or "closed"
		tool     string
		args     map[string]any
		want     []string
		wantNot  []string
		wantSent bool
	}{
		{name: "time-out of the approval decision", daemon: "silent", tool: "pilot_approval_decide",
			args:     map[string]any{"request_id": "req-1", "decision": "approve"},
			want:     []string{noAnswerText, "pilot_approvals"},
			wantNot:  []string{"daemon not reachable"},
			wantSent: true},
		{name: "time-out of the task retry", daemon: "silent", tool: "pilot_task_retry",
			args:     map[string]any{"task_id": "GH-1"},
			want:     []string{noAnswerText, "(pilot_task)"},
			wantNot:  []string{"daemon not reachable"},
			wantSent: true},
		{name: "time-out of the upgrade start", daemon: "silent", tool: "pilot_upgrade_start",
			want:     []string{noAnswerText, "(pilot_status)"},
			wantNot:  []string{"daemon not reachable"},
			wantSent: true},
		{name: "connection closed after the request", daemon: "hijack", tool: "pilot_approval_decide",
			args:     map[string]any{"request_id": "req-1", "decision": "reject"},
			want:     []string{noAnswerText, "pilot_approvals"},
			wantSent: true},
		{name: "daemon down", daemon: "closed", tool: "pilot_approval_decide",
			args:    map[string]any{"request_id": "req-1", "decision": "approve"},
			want:    []string{"daemon not reachable at " + closedURL},
			wantNot: []string{noAnswerText}},
		{name: "time-out of an idempotent tool", daemon: "silent", tool: "pilot_admission_pause",
			want:     []string{"daemon not reachable at "},
			wantNot:  []string{noAnswerText},
			wantSent: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := closedURL
			var calls *atomic.Int32
			if tt.daemon != "closed" {
				var srv *httptest.Server
				srv, calls = noAnswerDaemon(t, tt.daemon == "hijack")
				base = srv.URL
			}
			cs := connect(t, Options{BaseURL: base, Token: testToken, ControlToken: testControlToken})
			text, isErr := callTool(t, cs, tt.tool, tt.args)
			if !isErr {
				t.Fatalf("result = %q, want a tool error", text)
			}
			for _, w := range tt.want {
				if !strings.Contains(text, w) {
					t.Errorf("error %q has no %q", text, w)
				}
			}
			for _, w := range tt.wantNot {
				if strings.Contains(text, w) {
					t.Errorf("error %q holds %q", text, w)
				}
			}
			if tt.wantSent && calls.Load() != 1 {
				t.Errorf("daemon got %d request(s), want 1", calls.Load())
			}
		})
	}
}

// TestControlToolStateTool: each control tool that is not idempotent names
// a read tool of the table for the error of a call with no answer.
func TestControlToolStateTool(t *testing.T) {
	read := map[string]bool{}
	for _, tool := range tools {
		read[tool.name] = true
	}
	for _, tool := range controlTools {
		if tool.idempotent {
			continue
		}
		if !read[tool.stateTool] {
			t.Errorf("control tool %s: stateTool %q is not a read tool", tool.name, tool.stateTool)
		}
	}
}

// toolSpecProblems returns the problems of one entry of a tool table;
// control tells whether the entry stands in controlTools (GH-7082).
func toolSpecProblems(t toolSpec, control bool) []string {
	var problems []string
	switch {
	case control && !t.control:
		problems = append(problems, t.name+": an entry of the control table without the mark control")
	case !control && t.control:
		problems = append(problems, t.name+": an entry of the read table with the mark control")
	}
	if !t.control {
		if t.body != nil {
			problems = append(problems, t.name+": a read tool with a body function")
		}
		return problems
	}
	if t.body == nil {
		for _, a := range t.args {
			if a.pathKey == "" {
				problems = append(problems, t.name+": the argument "+a.name+" is not a path value and the entry has no body function, so the call drops it")
			}
		}
	}
	return problems
}

// TestMCPServerToolTableControlEntries checks each entry of the tool tables: a
// control entry has the mark control and a body function for each argument
// that is not a path value; a read entry has neither (GH-7082).
//
// mutation pin: drop the body function of pilot_task_retry -> the case of
// the real tables fails.
func TestMCPServerToolTableControlEntries(t *testing.T) {
	t.Run("the real tables", func(t *testing.T) {
		for _, tool := range tools {
			for _, p := range toolSpecProblems(tool, false) {
				t.Error(p)
			}
		}
		for _, tool := range controlTools {
			for _, p := range toolSpecProblems(tool, true) {
				t.Error(p)
			}
		}
	})

	body := func(map[string]string) any { return nil }
	pathArg := toolArg{name: "id", kind: argText, required: true, pathKey: "id"}
	bodyArg := toolArg{name: "reason", kind: argText}
	tests := []struct {
		name    string
		spec    toolSpec
		control bool
		want    string // "" = no problem
	}{
		{name: "control entry with a path value only", spec: toolSpec{name: "c1", control: true, args: []toolArg{pathArg}}, control: true},
		{name: "control entry with a body argument and a body function", spec: toolSpec{name: "c2", control: true, args: []toolArg{pathArg, bodyArg}, body: body}, control: true},
		{name: "control entry with a body argument and no body function", spec: toolSpec{name: "c3", control: true, args: []toolArg{pathArg, bodyArg}}, control: true, want: "c3: the argument reason is not a path value and the entry has no body function"},
		{name: "control table entry without the mark", spec: toolSpec{name: "c4"}, control: true, want: "c4: an entry of the control table without the mark control"},
		{name: "read table entry with the mark", spec: toolSpec{name: "r1", control: true}, want: "r1: an entry of the read table with the mark control"},
		{name: "read entry with query arguments", spec: toolSpec{name: "r2", args: []toolArg{bodyArg}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := strings.Join(toolSpecProblems(tt.spec, tt.control), "\n")
			if tt.want == "" && got != "" {
				t.Errorf("problems = %q, want none", got)
			}
			if tt.want != "" && !strings.Contains(got, tt.want) {
				t.Errorf("problems = %q, want one holding %q", got, tt.want)
			}
		})
	}
}

// TestMCPServerControlRoutesOff: the 404 that a daemon with the control
// routes off writes for each request under the control path (GH-7082)
// gives the text of absent control routes for each control tool, never the
// text of a refused control token.
func TestMCPServerControlRoutesOff(t *testing.T) {
	args := map[string]map[string]any{
		"pilot_approval_decide": {"request_id": "req-1", "decision": "approve"},
		"pilot_task_retry":      {"task_id": "GH-1"},
	}
	for _, tool := range controlTools {
		t.Run(tool.name, func(t *testing.T) {
			d := newControlDaemon(t, http.StatusNotFound, `{"error":"control routes are off"}`+"\n")
			cs := connect(t, Options{BaseURL: d.srv.URL, Token: testToken, ControlToken: testControlToken})
			text, isErr := callTool(t, cs, tool.name, args[tool.name])
			if !isErr || text != errNoControlRoutes.Error() {
				t.Errorf("result = %q (error %v), want %q", text, isErr, errNoControlRoutes)
			}
		})
	}
}
