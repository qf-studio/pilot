package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeTaskRetry answers each retry with result, changes and err and keeps
// the arguments of each call.
type fakeTaskRetry struct {
	result   TaskRetryResult
	changes  []string
	projects []string
	err      error

	mu    sync.Mutex
	calls [][2]string // task id, project path
}

func (f *fakeTaskRetry) RetryTask(_ context.Context, taskID, projectPath string) (TaskRetryOutcome, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, [2]string{taskID, projectPath})
	return TaskRetryOutcome{Result: f.result, Changes: f.changes, Projects: f.projects}, f.err
}

func (f *fakeTaskRetry) recorded() [][2]string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][2]string(nil), f.calls...)
}

// newControlRetryGateway serves a gateway with the control token, scope as
// the dashboard project and, when src is not nil, src as the retry source,
// as polling mode sets it.
func newControlRetryGateway(t *testing.T, src TaskRetrySource, scope string) *httptest.Server {
	t.Helper()
	s := NewServerWithAuth(&Config{Host: "127.0.0.1", Port: 0}, &AuthConfig{Type: AuthTypeAPIToken, Token: controlTestReadToken})
	s.SetControlToken(controlTestControlToken, "")
	s.dashboardProjectPath = scope
	if src != nil {
		s.SetTaskRetrySource(src)
	}
	srv := httptest.NewServer(s.newMux())
	t.Cleanup(srv.Close)
	return srv
}

// controlRetryCall posts body to the retry route of taskID with the control
// token.
func controlRetryCall(t *testing.T, srv *httptest.Server, taskID, body string) (int, string) {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	return controlDo(t, http.MethodPost, srv.URL+controlPrefix+"tasks/"+taskID+"/retry", r, map[string]string{
		"Authorization":    "Bearer " + controlTestControlToken,
		controlActorHeader: "alice",
	})
}

// TestControlTaskRetryResults: each result word gives its status, the answer
// has the fields result and changes, and the call writes one audit line with
// the action task_retry, the task id and the result.
//
// mutation pin: map "unknown task" to 409 -> the case "unknown task" fails.
func TestControlTaskRetryResults(t *testing.T) {
	readLog := captureControlLog(t)

	tests := []struct {
		name        string
		result      TaskRetryResult
		changes     []string
		wantStatus  int
		wantChanges []string
	}{
		{name: "gesture applied", result: TaskRetryApplied, changes: []string{"remove pilot", "add pilot"}, wantStatus: http.StatusAccepted, wantChanges: []string{"remove pilot", "add pilot"}},
		{name: "unknown task", result: TaskRetryUnknownTask, wantStatus: http.StatusNotFound, wantChanges: []string{}},
		{name: "in progress", result: TaskRetryInProgress, wantStatus: http.StatusConflict, wantChanges: []string{}},
		{name: "already done", result: TaskRetryAlreadyDone, wantStatus: http.StatusConflict, wantChanges: []string{}},
		{name: "not retriable", result: TaskRetryNotRetriable, wantStatus: http.StatusConflict, wantChanges: []string{}},
		{name: "not retriable with the status", result: TaskRetryNotRetriable + ": superseded", wantStatus: http.StatusConflict, wantChanges: []string{}},
		{name: "issue closed", result: TaskRetryIssueClosed, wantStatus: http.StatusConflict, wantChanges: []string{}},
		{name: "open pull request", result: TaskRetryOpenPullRequest, wantStatus: http.StatusConflict, wantChanges: []string{}},
		{name: "retry budget used up", result: TaskRetryBudgetUsedUp, wantStatus: http.StatusConflict, wantChanges: []string{}},
		{name: "unknown project", result: TaskRetryUnknownProject, wantStatus: http.StatusNotFound, wantChanges: []string{}},
		{name: "project needed", result: TaskRetryProjectNeeded, wantStatus: http.StatusConflict, wantChanges: []string{}},
		{name: "repository not clear", result: TaskRetryRepositoryNotClear, wantStatus: http.StatusConflict, wantChanges: []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := &fakeTaskRetry{result: tt.result, changes: tt.changes}
			srv := newControlRetryGateway(t, src, "")
			before := len(controlAuditLines(readLog()))

			code, body := controlRetryCall(t, srv, "GH-42", "")
			if code != tt.wantStatus {
				t.Fatalf("retry = %d (%q), want %d", code, body, tt.wantStatus)
			}
			var got controlTaskRetryResponse
			if err := json.Unmarshal([]byte(body), &got); err != nil {
				t.Fatalf("answer %q is not JSON: %v", body, err)
			}
			if got.Result != tt.result || strings.Join(got.Changes, "|") != strings.Join(tt.wantChanges, "|") {
				t.Errorf("answer = %+v, want result %q changes %v", got, tt.result, tt.wantChanges)
			}
			if !strings.Contains(body, `"changes":[`) {
				t.Errorf("answer %q has no changes list", body)
			}
			if calls := src.recorded(); len(calls) != 1 || calls[0] != [2]string{"GH-42", ""} {
				t.Errorf("source calls = %v, want one (GH-42, \"\")", calls)
			}

			lines := controlAuditLines(readLog())[before:]
			if len(lines) != 1 {
				t.Fatalf("call wrote %d audit lines, want 1:\n%s", len(lines), strings.Join(lines, "\n"))
			}
			for _, p := range []string{"action=task_retry", "target=GH-42", "by=alice", string(tt.result)} {
				if !strings.Contains(lines[0], p) {
					t.Errorf("audit line has no %q:\n%s", p, lines[0])
				}
			}
		})
	}
}

// TestControlTaskRetryRefusals: a task id without "GH-" gives 400 and no
// source call; no source gives 501; an error of the source gives 502 with
// the changes made and no token or error text in the answer.
func TestControlTaskRetryRefusals(t *testing.T) {
	readLog := captureControlLog(t)

	t.Run("task id without GH-", func(t *testing.T) {
		src := &fakeTaskRetry{result: TaskRetryApplied}
		srv := newControlRetryGateway(t, src, "")
		for _, id := range []string{"LIN-42", "42", "gh-42"} {
			code, body := controlRetryCall(t, srv, id, "")
			if code != http.StatusBadRequest || !strings.Contains(body, "retry covers GitHub tickets only") {
				t.Errorf("retry %s = %d (%q), want 400 retry covers GitHub tickets only", id, code, body)
			}
		}
		if calls := src.recorded(); len(calls) != 0 {
			t.Errorf("source got %d call(s), want none", len(calls))
		}
	})

	t.Run("no source", func(t *testing.T) {
		srv := newControlRetryGateway(t, nil, "")
		code, body := controlRetryCall(t, srv, "GH-42", "")
		if code != http.StatusNotImplemented {
			t.Fatalf("retry = %d (%q), want 501", code, body)
		}
	})

	t.Run("error of the source", func(t *testing.T) {
		src := &fakeTaskRetry{
			changes: []string{"remove pilot-needs-human"},
			err:     errors.New("API error (status 500): token " + controlTestControlToken + " " + controlTestReadToken),
		}
		srv := newControlRetryGateway(t, src, "")
		before := len(controlAuditLines(readLog()))
		code, body := controlRetryCall(t, srv, "GH-42", "")
		if code != http.StatusBadGateway {
			t.Fatalf("retry = %d (%q), want 502", code, body)
		}
		var got controlTaskRetryResponse
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatalf("answer %q is not JSON: %v", body, err)
		}
		if len(got.Changes) != 1 || got.Changes[0] != "remove pilot-needs-human" || got.Error == "" {
			t.Errorf("answer = %+v, want the one change made and a short error text", got)
		}
		for _, leak := range []string{controlTestControlToken, controlTestReadToken, "API error"} {
			if strings.Contains(body, leak) {
				t.Errorf("answer holds %q: %s", leak, body)
			}
		}
		lines := controlAuditLines(readLog())[before:]
		var audit string
		for _, l := range lines {
			if strings.Contains(l, "action=task_retry") {
				audit = l
			}
		}
		if !strings.Contains(audit, "target=GH-42") || !strings.Contains(audit, "502") {
			t.Errorf("audit line = %q, want target GH-42 and 502", audit)
		}
		if strings.Contains(audit, controlTestControlToken) {
			t.Errorf("audit line holds the control token: %s", audit)
		}
	})
}

// TestControlTaskRetryProject: the body field project goes to the source,
// also on a daemon scoped to one project (GH-7072); with no body project a
// scoped daemon uses its own path.
//
// mutation pin: the scope path wins over the body project -> the case
// "scoped daemon takes the body project" fails.
func TestControlTaskRetryProject(t *testing.T) {
	tests := []struct {
		name        string
		scope       string
		body        string
		wantProject string
		wantStatus  int
	}{
		{name: "no body", wantStatus: http.StatusAccepted},
		{name: "project in the body", body: `{"project":"/srv/a"}`, wantProject: "/srv/a", wantStatus: http.StatusAccepted},
		// GH-7072: the body project decides on a scoped daemon too (it was
		// "scoped daemon ignores the body", want /srv/scope).
		{name: "scoped daemon takes the body project", scope: "/srv/scope", body: `{"project":"/srv/a"}`, wantProject: "/srv/a", wantStatus: http.StatusAccepted},
		{name: "scoped daemon with no body project", scope: "/srv/scope", body: `{}`, wantProject: "/srv/scope", wantStatus: http.StatusAccepted},
		{name: "bad JSON", body: `{"project":`, wantStatus: http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := &fakeTaskRetry{result: TaskRetryApplied}
			srv := newControlRetryGateway(t, src, tt.scope)
			code, body := controlRetryCall(t, srv, "GH-7", tt.body)
			if code != tt.wantStatus {
				t.Fatalf("retry = %d (%q), want %d", code, body, tt.wantStatus)
			}
			calls := src.recorded()
			if tt.wantStatus != http.StatusAccepted {
				if len(calls) != 0 {
					t.Errorf("source got %d call(s), want none", len(calls))
				}
				return
			}
			if len(calls) != 1 || calls[0] != [2]string{"GH-7", tt.wantProject} {
				t.Errorf("source calls = %v, want one (GH-7, %q)", calls, tt.wantProject)
			}
		})
	}
}

// mutation pin: a store read error answers 502 "a call to GitHub failed" -> this test fails
//
// TestControlTaskRetryStoreError (GH-7067): an error of the source that wraps
// ErrTaskRetryStore comes from the read of the last row, before any GitHub
// call, so the answer is 500 with the store text; any other error stays 502.
func TestControlTaskRetryStoreError(t *testing.T) {
	src := &fakeTaskRetry{err: fmt.Errorf("reading the last execution of GH-42: %w: %w", ErrTaskRetryStore, errors.New("sql: database is closed"))}
	srv := newControlRetryGateway(t, src, "")
	code, body := controlRetryCall(t, srv, "GH-42", "")
	if code != http.StatusInternalServerError {
		t.Fatalf("retry = %d (%q), want 500", code, body)
	}
	var got controlTaskRetryResponse
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("answer %q is not JSON: %v", body, err)
	}
	if got.Result != "error" || got.Error != "the execution store did not answer; no label was changed" || strings.Contains(got.Error, "GitHub") {
		t.Errorf("answer = %+v, want result error and the store text without GitHub", got)
	}
	if len(got.Changes) != 0 || strings.Contains(body, "sql:") {
		t.Errorf("answer %q: want no changes and no error text of the source", body)
	}

	src = &fakeTaskRetry{err: errors.New("fetching issue #42: API error")}
	srv = newControlRetryGateway(t, src, "")
	if code, body := controlRetryCall(t, srv, "GH-42", ""); code != http.StatusBadGateway || !strings.Contains(body, "a call to GitHub failed") {
		t.Errorf("GitHub error: retry = %d (%q), want 502 a call to GitHub failed", code, body)
	}
}

// TestControlTaskRetryTaskIDStrict (GH-7072): a task id is "GH-" and digits
// only, a number above 0. Each other id gives 400 and no call of the source
// (no store read); "GH-12" passes.
//
// mutation pin: read the issue number with Sscanf in ParseGitHubTaskID ->
// the case "GH-150-1" fails.
func TestControlTaskRetryTaskIDStrict(t *testing.T) {
	tests := []struct {
		id         string
		wantStatus int
	}{
		{id: "GH-150-1", wantStatus: http.StatusBadRequest},
		{id: "GH-", wantStatus: http.StatusBadRequest},
		{id: "GH-0", wantStatus: http.StatusBadRequest},
		{id: "GH-12abc", wantStatus: http.StatusBadRequest},
		{id: "GH-+12", wantStatus: http.StatusBadRequest},
		{id: "GH--12", wantStatus: http.StatusBadRequest},
		{id: "GH-12", wantStatus: http.StatusAccepted},
	}
	for _, tt := range tests {
		t.Run(tt.id, func(t *testing.T) {
			src := &fakeTaskRetry{result: TaskRetryApplied}
			srv := newControlRetryGateway(t, src, "")
			code, body := controlRetryCall(t, srv, tt.id, "")
			if code != tt.wantStatus {
				t.Fatalf("retry %s = %d (%q), want %d", tt.id, code, body, tt.wantStatus)
			}
			calls := src.recorded()
			if tt.wantStatus == http.StatusBadRequest {
				if !strings.Contains(body, "retry covers GitHub tickets only (GH- and a number)") {
					t.Errorf("body = %q, want the text of GitHub tickets only", body)
				}
				if len(calls) != 0 {
					t.Errorf("source got %d call(s), want none", len(calls))
				}
				return
			}
			if len(calls) != 1 || calls[0][0] != tt.id {
				t.Errorf("source calls = %v, want one for %s", calls, tt.id)
			}
		})
	}
}

func TestParseGitHubTaskID(t *testing.T) {
	tests := []struct {
		id     string
		want   int
		wantOK bool
	}{
		{id: "GH-12", want: 12, wantOK: true},
		{id: "GH-7072", want: 7072, wantOK: true},
		{id: "GH-150-1"},
		{id: "GH-"},
		{id: "GH-0"},
		{id: "GH-12abc"},
		{id: "GH-+12"},
		{id: "GH--12"},
		{id: "GH- 12"},
		{id: "gh-12"},
		{id: "LIN-12"},
		{id: "GH-99999999999999999999999"},
	}
	for _, tt := range tests {
		got, ok := ParseGitHubTaskID(tt.id)
		if got != tt.want || ok != tt.wantOK {
			t.Errorf("ParseGitHubTaskID(%q) = %d, %v; want %d, %v", tt.id, got, ok, tt.want, tt.wantOK)
		}
	}
}

// TestControlTaskRetryProjectNeeded (GH-7072): the result "project needed"
// gives 409 with the list of the projects in the answer.
func TestControlTaskRetryProjectNeeded(t *testing.T) {
	src := &fakeTaskRetry{result: TaskRetryProjectNeeded, projects: []string{"/srv/a", "/srv/b"}}
	srv := newControlRetryGateway(t, src, "")
	code, body := controlRetryCall(t, srv, "GH-12", "")
	if code != http.StatusConflict {
		t.Fatalf("retry = %d (%q), want 409", code, body)
	}
	var got controlTaskRetryResponse
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("answer %q is not JSON: %v", body, err)
	}
	if got.Result != TaskRetryProjectNeeded || strings.Join(got.Projects, "|") != "/srv/a|/srv/b" || len(got.Changes) != 0 {
		t.Errorf("answer = %+v, want project needed with /srv/a and /srv/b and no change", got)
	}
}

// TestControlTaskRetryTriggerOff (GH-7072): an add of the trigger label that
// failed after its removal gives 502, the removal in the changes, an error
// text that says the trigger label is off and names it, and the same outcome
// word in the audit line.
func TestControlTaskRetryTriggerOff(t *testing.T) {
	readLog := captureControlLog(t)
	src := &fakeTaskRetry{
		changes: []string{"remove pilot"},
		err:     fmt.Errorf("issue #42: add pilot after its removal: %w", &TaskRetryTriggerOffError{Label: "pilot", Err: errors.New("API error (status 500): boom")}),
	}
	srv := newControlRetryGateway(t, src, "")
	before := len(controlAuditLines(readLog()))
	code, body := controlRetryCall(t, srv, "GH-42", "")
	if code != http.StatusBadGateway {
		t.Fatalf("retry = %d (%q), want 502", code, body)
	}
	var got controlTaskRetryResponse
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("answer %q is not JSON: %v", body, err)
	}
	if got.Result != taskRetryTriggerOffResult || strings.Join(got.Changes, "|") != "remove pilot" {
		t.Errorf("answer = %+v, want result %q and the removal", got, taskRetryTriggerOffResult)
	}
	if !strings.Contains(got.Error, "the trigger label is OFF the issue; add it by hand") || !strings.Contains(got.Error, "(pilot)") {
		t.Errorf("error = %q, want the trigger label text with the label", got.Error)
	}
	if strings.Contains(body, "API error") {
		t.Errorf("answer holds the error text of the source: %s", body)
	}
	var audit []string
	for _, l := range controlAuditLines(readLog())[before:] {
		if strings.Contains(l, "action=task_retry") {
			audit = append(audit, l)
		}
	}
	if len(audit) != 1 || !strings.Contains(audit[0], "502 "+string(taskRetryTriggerOffResult)) {
		t.Errorf("audit lines = %v, want one with 502 %s", audit, taskRetryTriggerOffResult)
	}
}
