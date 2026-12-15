package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/adapters/github"
	"github.com/qf-studio/pilot/internal/gateway"
	"github.com/qf-studio/pilot/internal/memory"
	"github.com/qf-studio/pilot/internal/testutil"
)

// retryFakeGitHub is a GitHub API for one issue that keeps its labels and its
// events: each label change that GitHub would record adds a labeled or
// unlabeled event at the test clock, which moves one second per change.
type retryFakeGitHub struct {
	t      *testing.T
	number int

	mu         sync.Mutex
	state      string
	labels     []string
	events     []*github.IssueEvent
	clock      time.Time
	openPR     bool
	failAt     int // 1-based index of the label call that fails; 0 = none
	labelCalls int
	changes    []string // label calls that reached the server, in order
	calls      int      // each call that reached the server

	// owner and repo name the repository of the issue (GH-7072: two
	// repositories can share a project path); default owner/repo.
	owner, repo string
	// delay, when set, is the wait before the answer to r, outside the lock
	// of the fake (GH-7072: the time limit of the gesture).
	delay func(r *http.Request) time.Duration
	// vanishOnRead, when set, is a label that a second actor removes just
	// after each read of the issue (GH-7072: RemoveLabel and a 404).
	vanishOnRead string
}

func newRetryFakeGitHub(t *testing.T, number int, state string, labels []string, events []*github.IssueEvent, clock time.Time) (*retryFakeGitHub, *github.Client) {
	t.Helper()
	f := &retryFakeGitHub{t: t, number: number, state: state, labels: append([]string(nil), labels...), events: events, clock: clock, owner: "owner", repo: "repo"}
	srv := httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(srv.Close)
	return f, github.NewClientWithBaseURL(testutil.FakeGitHubToken, srv.URL)
}

func (f *retryFakeGitHub) issueLocked() *github.Issue {
	issue := &github.Issue{Number: f.number, State: f.state}
	for _, l := range f.labels {
		issue.Labels = append(issue.Labels, github.Label{Name: l})
	}
	return issue
}

func (f *retryFakeGitHub) hasLocked(label string) int {
	for i, l := range f.labels {
		if strings.EqualFold(l, label) {
			return i
		}
	}
	return -1
}

func (f *retryFakeGitHub) eventLocked(kind, label string) {
	f.clock = f.clock.Add(time.Second)
	f.events = append(f.events, &github.IssueEvent{Event: kind, CreatedAt: f.clock, Label: &github.Label{Name: label}})
}

// removeLabel removes label as an operator would, with its event.
func (f *retryFakeGitHub) removeLabel(label string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i := f.hasLocked(label); i >= 0 {
		f.labels = append(f.labels[:i], f.labels[i+1:]...)
		f.eventLocked("unlabeled", label)
	}
}

func (f *retryFakeGitHub) snapshot() (labels, changes []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.labels...), append([]string(nil), f.changes...)
}

// callCount is the count of each call that reached the server.
func (f *retryFakeGitHub) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// githubNotFoundBody is the JSON body of a 404 of the GitHub API (GH-7072):
// GitHub never answers a 404 with an empty body.
const githubNotFoundBody = `{"message":"Not Found","documentation_url":"https://docs.github.com/rest","status":"404"}`

func (f *retryFakeGitHub) serve(w http.ResponseWriter, r *http.Request) {
	if f.delay != nil {
		time.Sleep(f.delay(r))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	w.Header().Set("Content-Type", "application/json")
	repoPath := "/repos/" + f.owner + "/" + f.repo
	issuePath := fmt.Sprintf("%s/issues/%d", repoPath, f.number)
	labelsPath := issuePath + "/labels"
	switch {
	case r.Method == http.MethodGet && r.URL.Path == issuePath:
		_ = json.NewEncoder(w).Encode(f.issueLocked())
		if i := f.hasLocked(f.vanishOnRead); f.vanishOnRead != "" && i >= 0 {
			f.labels = append(f.labels[:i], f.labels[i+1:]...)
			f.eventLocked("unlabeled", f.vanishOnRead)
		}
	case r.Method == http.MethodGet && r.URL.Path == issuePath+"/events":
		_ = json.NewEncoder(w).Encode(f.events)
	case r.Method == http.MethodGet && r.URL.Path == repoPath+"/issues":
		list := []*github.Issue{}
		if f.state == "open" {
			list = append(list, f.issueLocked())
		}
		_ = json.NewEncoder(w).Encode(list)
	case r.Method == http.MethodGet && r.URL.Path == repoPath+"/pulls":
		prs := []map[string]any{}
		branch := fmt.Sprintf("pilot/GH-%d", f.number)
		if f.openPR && r.URL.Query().Get("head") == f.owner+":"+branch {
			prs = append(prs, map[string]any{"state": "open", "head": map[string]any{"ref": branch}})
		}
		_ = json.NewEncoder(w).Encode(prs)
	case r.Method == http.MethodPost && r.URL.Path == "/graphql":
		_, _ = w.Write([]byte(`{"data":{"repository":{"issue":{"lastEditedAt":null,"editor":null}}}}`))
	case r.Method == http.MethodPost && r.URL.Path == labelsPath:
		f.labelCalls++
		var body struct {
			Labels []string `json:"labels"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if f.failAt == f.labelCalls {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"message":"injected failure"}`))
			return
		}
		for _, l := range body.Labels {
			f.changes = append(f.changes, "add "+l)
			if f.hasLocked(l) < 0 {
				f.labels = append(f.labels, l)
				f.eventLocked("labeled", l)
			}
		}
		_ = json.NewEncoder(w).Encode(f.issueLocked().Labels)
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, labelsPath+"/"):
		f.labelCalls++
		label := strings.TrimPrefix(r.URL.Path, labelsPath+"/")
		if f.failAt == f.labelCalls {
			w.WriteHeader(http.StatusUnprocessableEntity)
			_, _ = w.Write([]byte(`{"message":"injected failure"}`))
			return
		}
		f.changes = append(f.changes, "remove "+label)
		i := f.hasLocked(label)
		if i < 0 {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(githubNotFoundBody))
			return
		}
		f.labels = append(f.labels[:i], f.labels[i+1:]...)
		f.eventLocked("unlabeled", label)
		_ = json.NewEncoder(w).Encode(f.issueLocked().Labels)
	default:
		f.t.Errorf("unexpected GitHub call: %s %s", r.Method, r.URL.String())
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(githubNotFoundBody))
	}
}

// retryCase is the start state of one retry test: the last row of the task
// and the issue.
type retryCase struct {
	status string
	labels []string
	state  string // "" = open
	openPR bool
}

// setupRetry seeds the row (ended an hour ago) and the fake issue for
// GH-number and returns the checker, the fake and the backoff key. The issue
// already had the trigger label before the row ended, so only an event of
// the gesture can be re-arm evidence.
func setupRetry(t *testing.T, number int, projectPath string, tc retryCase) (terminalCompletionChecker, *retryFakeGitHub, string) {
	t.Helper()
	store := newTerminalCompletionCheckerTestStore(t)
	taskID := fmt.Sprintf("GH-%d", number)
	ended := time.Now().Add(-time.Hour)
	if tc.status != "" {
		exec := &memory.Execution{ID: "exec-" + taskID, TaskID: taskID, ProjectPath: projectPath, Status: tc.status, Error: "test row"}
		if tc.status != "queued" && tc.status != "running" {
			exec.CompletedAt = &ended
		}
		if err := store.SaveExecution(exec); err != nil {
			t.Fatalf("SaveExecution: %v", err)
		}
	}
	state := tc.state
	if state == "" {
		state = "open"
	}
	events := []*github.IssueEvent{{Event: "labeled", CreatedAt: ended.Add(-24 * time.Hour), Label: &github.Label{Name: "pilot"}}}
	fake, client := newRetryFakeGitHub(t, number, state, tc.labels, events, ended.Add(time.Second))
	fake.openPR = tc.openPR
	checker := terminalCompletionChecker{store: store, ghClient: client, repoOwner: "owner", repoName: "repo", triggerLabel: "pilot"}
	key := repickBackoffKey(projectPath, taskID)
	t.Cleanup(func() {
		repickBackoff.recordSuccess(key)
		stalledRearmNoEvidenceStreaks.reset(key)
	})
	return checker, fake, key
}

func rowStatus(t *testing.T, store *memory.Store, taskID string) string {
	t.Helper()
	exec, err := store.GetExecution("exec-" + taskID)
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	return exec.Status
}

// pollerSkipLabels are the labels on which the candidate filter of the
// studio-sdk poller (checkForNewIssues) skips an issue or applies its own
// in-memory retry rule. The filter is a method of the vendored poller that
// a test of this repository cannot call, so the test checks the labels.
var pollerSkipLabels = []string{github.LabelInProgress, github.LabelBlocked, github.LabelNeedsClarification, github.LabelDone, github.LabelFailed}

// TestRetryGestureRearmsThroughRealCode proves each gesture against the code
// that reads it: after the gesture the real probe (canceled, needs_human),
// the real sweep (stalled) or the label rule of the poller (failed) takes the
// task again.
//
// mutation pins: remove pilot-blocked in the stalled gesture -> the stalled
// cases fail; keep pilot-needs-human in the needs_human gesture -> the
// needs_human case fails.
func TestRetryGestureRearmsThroughRealCode(t *testing.T) {
	const projectPath = "/project-retry-rearm"
	tests := []struct {
		name        string
		number      int
		tc          retryCase
		wantChanges []string
		rearm       func(t *testing.T, c terminalCompletionChecker, taskID, key string) bool
	}{
		{
			name:        "canceled",
			number:      970611,
			tc:          retryCase{status: "canceled", labels: []string{"pilot"}},
			wantChanges: []string{"remove pilot", "add pilot"},
			rearm: func(t *testing.T, c terminalCompletionChecker, taskID, key string) bool {
				ok, err := c.tryRearmCanceled(taskID, projectPath, key)
				if err != nil {
					t.Fatalf("tryRearmCanceled: %v", err)
				}
				return ok && rowStatus(t, c.store, taskID) == "failed"
			},
		},
		{
			name:        "canceled without the trigger label",
			number:      970612,
			tc:          retryCase{status: "canceled", labels: nil},
			wantChanges: []string{"add pilot"},
			rearm: func(t *testing.T, c terminalCompletionChecker, taskID, key string) bool {
				ok, err := c.tryRearmCanceled(taskID, projectPath, key)
				if err != nil {
					t.Fatalf("tryRearmCanceled: %v", err)
				}
				return ok
			},
		},
		{
			name:        "needs_human",
			number:      970613,
			tc:          retryCase{status: "needs_human", labels: []string{"pilot", labelPilotNeedsHumanSDK}},
			wantChanges: []string{"remove " + labelPilotNeedsHumanSDK, "remove pilot", "add pilot"},
			rearm: func(t *testing.T, c terminalCompletionChecker, taskID, key string) bool {
				ok, err := c.tryRearmNeedsHuman(taskID, projectPath, key)
				if err != nil {
					t.Fatalf("tryRearmNeedsHuman: %v", err)
				}
				return ok && rowStatus(t, c.store, taskID) == "failed"
			},
		},
		{
			name:        "stalled with pilot-blocked",
			number:      970614,
			tc:          retryCase{status: "stalled", labels: []string{"pilot", github.LabelBlocked}},
			wantChanges: []string{"remove pilot", "add pilot"},
			rearm:       sweepRearms(projectPath),
		},
		{
			name:        "stalled with neither pilot-blocked nor a retry-ready label",
			number:      970615,
			tc:          retryCase{status: "stalled", labels: []string{"pilot"}},
			wantChanges: []string{"add " + github.LabelBlocked, "remove pilot", "add pilot"},
			rearm:       sweepRearms(projectPath),
		},
		{
			name:        "stalled escalated to pilot-needs-human",
			number:      970616,
			tc:          retryCase{status: "stalled", labels: []string{"pilot", github.LabelBlocked, labelPilotNeedsHumanSDK}},
			wantChanges: []string{"remove " + labelPilotNeedsHumanSDK, "remove pilot", "add pilot"},
			rearm:       sweepRearms(projectPath),
		},
		{
			name:        "failed",
			number:      970617,
			tc:          retryCase{status: "failed", labels: []string{"pilot", github.LabelFailed, github.LabelBlocked, github.LabelNeedsClarification}},
			wantChanges: []string{"remove " + github.LabelFailed, "remove " + github.LabelBlocked, "remove " + github.LabelNeedsClarification},
			rearm:       pollerTakesIt,
		},
		{
			name:        "failed without the trigger label",
			number:      970618,
			tc:          retryCase{status: "failed", labels: []string{github.LabelFailed}},
			wantChanges: []string{"remove " + github.LabelFailed, "add pilot"},
			rearm:       pollerTakesIt,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checker, fake, key := setupRetry(t, tt.number, projectPath, tt.tc)
			taskID := fmt.Sprintf("GH-%d", tt.number)
			// A drop before the retry: the repick wait is closed.
			repickBackoff.recordDrop(key)

			result, changes, err := checker.applyRetryGesture(context.Background(), taskID, projectPath)
			if err != nil || result != gateway.TaskRetryApplied {
				t.Fatalf("applyRetryGesture = %q, %v, %v; want gesture applied", result, changes, err)
			}
			if strings.Join(changes, "|") != strings.Join(tt.wantChanges, "|") {
				t.Errorf("changes = %v, want %v", changes, tt.wantChanges)
			}
			if _, served := fake.snapshot(); strings.Join(served, "|") != strings.Join(changes, "|") {
				t.Errorf("GitHub got %v, the function returned %v", served, changes)
			}
			// The same check as the tests of repick_backoff: the wait is open.
			if !repickBackoff.allow(key) {
				t.Error("repick wait still closed after the gesture; want openWait")
			}
			if !tt.rearm(t, checker, taskID, key) {
				labels, _ := fake.snapshot()
				t.Errorf("the real code did not take the task again; labels now %v", labels)
			}
		})
	}
}

// sweepRearms runs the real stalled sweep (its candidate list plus
// tryRearmStalled) and reports whether it re-armed the task: the row is no
// longer stalled and the probe removed pilot-blocked.
func sweepRearms(projectPath string) func(t *testing.T, c terminalCompletionChecker, taskID, key string) bool {
	return func(t *testing.T, c terminalCompletionChecker, taskID, key string) bool {
		c.sweepStalledRearm(context.Background(), projectPath)
		if _, found, err := c.store.LatestStalledExecution(taskID, projectPath); err != nil || found {
			return false
		}
		issue, err := c.ghClient.GetIssue(context.Background(), "owner", "repo", mustIssueNum(t, taskID))
		if err != nil {
			t.Fatalf("GetIssue: %v", err)
		}
		return !github.HasLabel(issue, github.LabelBlocked) && github.HasLabel(issue, "pilot")
	}
}

// pollerTakesIt reports whether the issue now passes the label rules of the
// candidate filter of the poller: it has the trigger label and none of
// pollerSkipLabels, and the row is not terminal by HasCompletedExecution.
func pollerTakesIt(t *testing.T, c terminalCompletionChecker, taskID, _ string) bool {
	issue, err := c.ghClient.GetIssue(context.Background(), "owner", "repo", mustIssueNum(t, taskID))
	if err != nil {
		t.Fatalf("GetIssue: %v", err)
	}
	for _, l := range pollerSkipLabels {
		if github.HasLabel(issue, l) {
			return false
		}
	}
	done, err := c.HasCompletedExecution(taskID, "/project-retry-rearm")
	if err != nil {
		t.Fatalf("HasCompletedExecution: %v", err)
	}
	return github.HasLabel(issue, "pilot") && !done
}

func mustIssueNum(t *testing.T, taskID string) int {
	t.Helper()
	var n int
	if _, err := fmt.Sscanf(taskID, "GH-%d", &n); err != nil {
		t.Fatalf("task id %q: %v", taskID, err)
	}
	return n
}

// TestRetryGestureStalledNeedsBlocked guards the rule of the stalled
// gesture: an issue that lost pilot-blocked (and has no retry-ready label) is
// not seen by the sweep, so a gesture that removed pilot-blocked would never
// re-arm the task.
func TestRetryGestureStalledNeedsBlocked(t *testing.T) {
	const projectPath = "/project-retry-blocked"
	checker, fake, _ := setupRetry(t, 970621, projectPath, retryCase{status: "stalled", labels: []string{"pilot", github.LabelBlocked}})
	result, _, err := checker.applyRetryGesture(context.Background(), "GH-970621", projectPath)
	if err != nil || result != gateway.TaskRetryApplied {
		t.Fatalf("applyRetryGesture = %q, %v", result, err)
	}
	fake.removeLabel(github.LabelBlocked)

	checker.sweepStalledRearm(context.Background(), projectPath)
	if _, found, err := checker.store.LatestStalledExecution("GH-970621", projectPath); err != nil || !found {
		t.Fatalf("the sweep re-armed an issue without pilot-blocked (found %v, err %v); the stalled gesture rule is wrong", found, err)
	}
}

// TestRetryGestureRefusals: each refusal makes no label change and leaves
// the repick wait as it was.
//
// mutation pin: change labels for a ticket with a used-up retry budget -> the
// cases "retry budget used up" fail.
func TestRetryGestureRefusals(t *testing.T) {
	const projectPath = "/project-retry-refuse"
	tests := []struct {
		name   string
		number int
		tc     retryCase
		want   gateway.TaskRetryResult
	}{
		{name: "unknown task", number: 970631, tc: retryCase{labels: []string{"pilot"}}, want: gateway.TaskRetryUnknownTask},
		{name: "queued", number: 970632, tc: retryCase{status: "queued", labels: []string{"pilot"}}, want: gateway.TaskRetryInProgress},
		{name: "running", number: 970633, tc: retryCase{status: "running", labels: []string{"pilot"}}, want: gateway.TaskRetryInProgress},
		{name: "completed", number: 970634, tc: retryCase{status: "completed", labels: []string{"pilot"}}, want: gateway.TaskRetryAlreadyDone},
		{name: "superseded", number: 970635, tc: retryCase{status: "superseded", labels: []string{"pilot"}}, want: gateway.TaskRetryNotRetriable + ": superseded"},
		{name: "no_op", number: 970636, tc: retryCase{status: "no_op", labels: []string{"pilot"}}, want: gateway.TaskRetryNotRetriable + ": no_op"},
		{name: "issue closed", number: 970637, tc: retryCase{status: "failed", labels: []string{"pilot", github.LabelFailed}, state: "closed"}, want: gateway.TaskRetryIssueClosed},
		{name: "open pull request", number: 970638, tc: retryCase{status: "canceled", labels: []string{"pilot"}, openPR: true}, want: gateway.TaskRetryOpenPullRequest},
		{name: "retry budget used up", number: 970639, tc: retryCase{status: "stalled", labels: []string{"pilot", github.LabelBlocked, github.LabelRetryExhausted}}, want: gateway.TaskRetryBudgetUsedUp},
		{name: "retry budget used up after failures", number: 970640, tc: retryCase{status: "failed", labels: []string{"pilot", github.LabelFailed, github.LabelFailedRetryExhausted}}, want: gateway.TaskRetryBudgetUsedUp},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checker, fake, key := setupRetry(t, tt.number, projectPath, tt.tc)
			repickBackoff.recordDrop(key)

			result, changes, err := checker.applyRetryGesture(context.Background(), fmt.Sprintf("GH-%d", tt.number), projectPath)
			if err != nil || result != tt.want {
				t.Fatalf("applyRetryGesture = %q, %v; want %q", result, err, tt.want)
			}
			if len(changes) != 0 {
				t.Errorf("changes = %v, want none", changes)
			}
			if _, served := fake.snapshot(); len(served) != 0 {
				t.Errorf("GitHub got label changes %v, want none", served)
			}
			if repickBackoff.allow(key) {
				t.Error("a refusal opened the repick wait; want it unchanged")
			}
		})
	}
}

// TestRetryGestureNewerQueuedRow: a queued row newer than a failed row is
// the last row, so the retry answers "in progress".
func TestRetryGestureNewerQueuedRow(t *testing.T) {
	const projectPath = "/project-retry-newer"
	checker, fake, _ := setupRetry(t, 970641, projectPath, retryCase{status: "failed", labels: []string{"pilot", github.LabelFailed}})
	if err := checker.store.SaveExecution(&memory.Execution{ID: "exec-GH-970641-2", TaskID: "GH-970641", ProjectPath: projectPath, Status: "queued"}); err != nil {
		t.Fatalf("SaveExecution: %v", err)
	}
	result, changes, err := checker.applyRetryGesture(context.Background(), "GH-970641", projectPath)
	if err != nil || result != gateway.TaskRetryInProgress || len(changes) != 0 {
		t.Fatalf("applyRetryGesture = %q, %v, %v; want in progress with no change", result, changes, err)
	}
	if _, served := fake.snapshot(); len(served) != 0 {
		t.Errorf("GitHub got label changes %v, want none", served)
	}
}

// TestRetryGestureErrorMidway: an error of GitHub at the second label call
// stops the gesture, returns the first change and the error, undoes nothing
// and leaves the repick wait closed.
func TestRetryGestureErrorMidway(t *testing.T) {
	const projectPath = "/project-retry-error"
	checker, fake, key := setupRetry(t, 970651, projectPath, retryCase{status: "needs_human", labels: []string{"pilot", labelPilotNeedsHumanSDK}})
	fake.failAt = 2
	repickBackoff.recordDrop(key)

	result, changes, err := checker.applyRetryGesture(context.Background(), "GH-970651", projectPath)
	if err == nil {
		t.Fatalf("applyRetryGesture = %q, %v, nil; want an error", result, changes)
	}
	want := []string{"remove " + labelPilotNeedsHumanSDK}
	if strings.Join(changes, "|") != strings.Join(want, "|") {
		t.Errorf("changes = %v, want %v", changes, want)
	}
	labels, served := fake.snapshot()
	if strings.Join(served, "|") != strings.Join(want, "|") {
		t.Errorf("GitHub got %v, want only %v (no undo)", served, want)
	}
	if strings.Join(labels, "|") != "pilot" {
		t.Errorf("labels = %v, want [pilot]", labels)
	}
	if repickBackoff.allow(key) {
		t.Error("an error opened the repick wait; want it unchanged")
	}
	if strings.Contains(err.Error(), testutil.FakeGitHubToken) {
		t.Errorf("error holds the token: %v", err)
	}
}

// TestRetryGestureRegistry: the polling-mode source resolves an empty
// project to the one project of the rows of the task, refuses a named
// project with no GitHub poller as "unknown project" (GH-7072; it was "not
// retriable") and an empty project whose only rows are in a project with no
// GitHub poller as "not retriable".
func TestRetryGestureRegistry(t *testing.T) {
	const projectPath = "/project-retry-registry"
	checker, _, _ := setupRetry(t, 970661, projectPath, retryCase{status: "canceled", labels: []string{"pilot"}})
	reg := newTaskRetryRegistry()
	reg.add(projectPath, checker)

	out, err := reg.RetryTask(context.Background(), "GH-970661", "")
	if err != nil || out.Result != gateway.TaskRetryApplied || len(out.Changes) != 2 {
		t.Fatalf("RetryTask(no project) = %+v, %v; want gesture applied", out, err)
	}
	if out, err := reg.RetryTask(context.Background(), "GH-999999", ""); err != nil || out.Result != gateway.TaskRetryUnknownTask {
		t.Errorf("RetryTask(unknown) = %+v, %v; want unknown task", out, err)
	}
	if err := checker.store.SaveExecution(&memory.Execution{ID: "exec-other", TaskID: "GH-970662", ProjectPath: "/project-other", Status: "failed"}); err != nil {
		t.Fatalf("SaveExecution: %v", err)
	}
	if out, err := reg.RetryTask(context.Background(), "GH-970662", "/project-other"); err != nil || out.Result != gateway.TaskRetryUnknownProject {
		t.Errorf("RetryTask(no poller) = %+v, %v; want unknown project", out, err)
	}
	if out, err := reg.RetryTask(context.Background(), "GH-970662", ""); err != nil || !strings.HasPrefix(string(out.Result), string(gateway.TaskRetryNotRetriable)) {
		t.Errorf("RetryTask(rows only in a project with no poller) = %+v, %v; want not retriable", out, err)
	}
	if out, _ := newTaskRetryRegistry().RetryTask(context.Background(), "GH-1", ""); !strings.HasPrefix(string(out.Result), string(gateway.TaskRetryNotRetriable)) {
		t.Errorf("empty registry = %q, want not retriable", out.Result)
	}
}

// TestRetryGestureWritesNoStoreRow reads task_retry.go and fails when it
// calls a store method that writes: a retry writes no execution row and no
// claim, it only reads the last row.
func TestRetryGestureWritesNoStoreRow(t *testing.T) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "task_retry.go", nil, 0)
	if err != nil {
		t.Fatalf("parse task_retry.go: %v", err)
	}
	forbidden := []string{"Reclassify", "Claim", "Update", "Set", "Insert", "Delete"}
	var storeCalls []string
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || !onStore(sel.X) {
			return true
		}
		storeCalls = append(storeCalls, sel.Sel.Name)
		for _, p := range forbidden {
			if strings.HasPrefix(sel.Sel.Name, p) {
				t.Errorf("%s: task_retry.go calls the store method %s", fset.Position(call.Pos()), sel.Sel.Name)
			}
		}
		return true
	})
	if strings.Join(storeCalls, ",") != "GetLatestExecutionByExactTaskID" {
		t.Errorf("store calls = %v, want only GetLatestExecutionByExactTaskID", storeCalls)
	}
}

// onStore reports whether expr is a value named store or a field store.
func onStore(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name == "store"
	case *ast.SelectorExpr:
		return e.Sel.Name == "store"
	}
	return false
}

// enclosingIfConds parses fileName and returns, for the first call of
// funcName, the source text of the condition of each if statement that
// encloses it, outermost first. found is false when there is no such call.
func enclosingIfConds(t *testing.T, fileName string, match func(n ast.Node) bool) (conds []string, found bool) {
	t.Helper()
	fset := token.NewFileSet()
	src, err := os.ReadFile(fileName)
	if err != nil {
		t.Fatalf("read %s: %v", fileName, err)
	}
	file, err := parser.ParseFile(fset, fileName, src, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", fileName, err)
	}
	var stack []ast.Node
	ast.Inspect(file, func(n ast.Node) bool {
		if found {
			return false
		}
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		if match(n) {
			found = true
			for i, p := range stack {
				ifs, ok := p.(*ast.IfStmt)
				// Only the body of the if encloses the node, not its init or
				// its condition.
				if !ok || i+1 >= len(stack) || stack[i+1] != ifs.Body {
					continue
				}
				conds = append(conds, string(src[fset.Position(ifs.Cond.Pos()).Offset:fset.Position(ifs.Cond.End()).Offset]))
			}
			return false
		}
		stack = append(stack, n)
		return true
	})
	return conds, found
}

// isCallOf reports whether n is a call of a function or method named name.
func isCallOf(name string) func(n ast.Node) bool {
	return func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return false
		}
		switch fn := call.Fun.(type) {
		case *ast.SelectorExpr:
			return fn.Sel.Name == name
		case *ast.Ident:
			return fn.Name == name
		}
		return false
	}
}

// mutation pin: main.go sets the retry source with GitHub polling off -> this test fails
//
// TestTaskRetrySourceOnlyWithGitHubPolling (GH-7067): main.go hands the
// registry to the gateway only inside the GitHub polling branch. With polling
// off no poller adds a checker, and an empty registry answers 409 "not
// retriable: no GitHub poller" where the route must answer 501 for no source.
func TestTaskRetrySourceOnlyWithGitHubPolling(t *testing.T) {
	conds, found := enclosingIfConds(t, "main.go", isCallOf("SetTaskRetrySource"))
	if !found {
		t.Fatal("main.go never calls SetTaskRetrySource")
	}
	joined := strings.Join(conds, " && ")
	if !strings.Contains(joined, "Polling.Enabled") || !strings.Contains(joined, "gwServer != nil") {
		t.Errorf("SetTaskRetrySource runs under %q; want it inside the GitHub polling branch (Polling.Enabled) and gwServer != nil", joined)
	}
	if out, _ := newTaskRetryRegistry().RetryTask(context.Background(), "GH-1", ""); !strings.HasPrefix(string(out.Result), string(gateway.TaskRetryNotRetriable)) {
		t.Errorf("empty registry = %q; the reason for the rule changed", out.Result)
	}
}

// mutation pin: the TaskRetry doc says "Nil when the gateway is off" -> this test fails
//
// TestTaskRetryDepsDocMatchesMain (GH-7067): main.go builds the registry and
// passes it in pollingDeps whether or not a gateway runs, so the doc of
// PollerDeps.TaskRetry must not tie it to the gateway.
func TestTaskRetryDepsDocMatchesMain(t *testing.T) {
	conds, found := enclosingIfConds(t, "main.go", isCallOf("newTaskRetryRegistry"))
	if !found {
		t.Fatal("main.go never calls newTaskRetryRegistry")
	}
	for _, c := range conds {
		if strings.Contains(c, "gwServer") {
			t.Errorf("main.go builds the registry under %q; the doc of PollerDeps.TaskRetry says it does not depend on the gateway", c)
		}
	}
	main, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	if !strings.Contains(string(main), "TaskRetry:            taskRetryReg,") {
		t.Error("pollingDeps no longer gets taskRetryReg")
	}

	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "poller_registry.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatalf("parse poller_registry.go: %v", err)
	}
	var doc string
	ast.Inspect(file, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok || ts.Name.Name != "PollerDeps" {
			return true
		}
		for _, f := range ts.Type.(*ast.StructType).Fields.List {
			if len(f.Names) == 1 && f.Names[0].Name == "TaskRetry" {
				doc = f.Doc.Text()
			}
		}
		return false
	})
	if doc == "" {
		t.Fatal("PollerDeps.TaskRetry has no doc comment")
	}
	flat := strings.Join(strings.Fields(doc), " ")
	if strings.Contains(flat, "Nil when the gateway is off") || !strings.Contains(flat, "whether or not a gateway runs") {
		t.Errorf("doc of PollerDeps.TaskRetry = %q; want it to say main.go builds it whether or not a gateway runs", flat)
	}
}

// mutation pin: drop the check of pilot-in-progress in applyRetryGesture ->
// this test fails
//
// TestRetryGestureInProgressLabelRefused (GH-7072; it was
// TestRetryGestureFailedRemovesInProgress of GH-7067, which wanted the
// failed gesture to remove the label): pilot-in-progress on the issue stops
// the candidate filter of the poller and a run may own it, so each state
// with it gets the refusal "in progress" and no label change.
func TestRetryGestureInProgressLabelRefused(t *testing.T) {
	const projectPath = "/project-retry-inprogress"
	for i, status := range []string{"failed", "canceled", "needs_human", "stalled"} {
		t.Run(status, func(t *testing.T) {
			number := 970671 + i
			checker, fake, key := setupRetry(t, number, projectPath, retryCase{status: status, labels: []string{"pilot", github.LabelFailed, github.LabelBlocked, github.LabelInProgress}})
			repickBackoff.recordDrop(key)
			result, changes, err := checker.applyRetryGesture(context.Background(), fmt.Sprintf("GH-%d", number), projectPath)
			if err != nil || !strings.HasPrefix(string(result), string(gateway.TaskRetryInProgress)+":") || len(changes) != 0 {
				t.Fatalf("applyRetryGesture = %q, %v, %v; want in progress with no change", result, changes, err)
			}
			if _, served := fake.snapshot(); len(served) != 0 {
				t.Errorf("GitHub got label changes %v, want none", served)
			}
			if repickBackoff.allow(key) {
				t.Error("a refusal opened the repick wait; want it unchanged")
			}
		})
	}
}

// mutation pin: a store read error is not marked gateway.ErrTaskRetryStore -> this test fails
//
// TestRetryGestureStoreErrorMarked (GH-7067): a read error of the store,
// before any GitHub call, wraps gateway.ErrTaskRetryStore on both paths (the
// checker and the registry that looks up the project), so the route does
// not answer 502 "a call to GitHub failed" for it.
func TestRetryGestureStoreErrorMarked(t *testing.T) {
	const projectPath = "/project-retry-store"
	checker, fake, _ := setupRetry(t, 970681, projectPath, retryCase{status: "failed", labels: []string{"pilot", github.LabelFailed}})
	reg := newTaskRetryRegistry()
	reg.add(projectPath, checker)
	if err := checker.store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	if _, _, err := checker.applyRetryGesture(context.Background(), "GH-970681", projectPath); !errors.Is(err, gateway.ErrTaskRetryStore) {
		t.Errorf("applyRetryGesture error = %v, want it to wrap gateway.ErrTaskRetryStore", err)
	}
	// GH-7072: the project lookup runs for an empty project; a named project
	// with no poller is "unknown project" with no store read (it was
	// "/project-unknown").
	if _, err := reg.RetryTask(context.Background(), "GH-970681", ""); !errors.Is(err, gateway.ErrTaskRetryStore) {
		t.Errorf("RetryTask(project lookup) error = %v, want it to wrap gateway.ErrTaskRetryStore", err)
	}
	if _, served := fake.snapshot(); len(served) != 0 {
		t.Errorf("GitHub got label changes %v, want none", served)
	}
}

// mutation pin: the registry runs the gesture under context.Background() -> this test fails
//
// TestRetryGestureUsesRequestContext (GH-7067): the registry runs the gesture
// under the context it gets (the context of the request), so a client that
// has gone away stops the GitHub calls and no label changes.
func TestRetryGestureUsesRequestContext(t *testing.T) {
	const projectPath = "/project-retry-ctx"
	checker, fake, _ := setupRetry(t, 970691, projectPath, retryCase{status: "canceled", labels: []string{"pilot"}})
	reg := newTaskRetryRegistry()
	reg.add(projectPath, checker)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	out, err := reg.RetryTask(ctx, "GH-970691", projectPath)
	if err == nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("RetryTask(canceled) = %+v, %v; want a context.Canceled error", out, err)
	}
	if len(out.Changes) != 0 {
		t.Errorf("changes = %v, want none", out.Changes)
	}
	if _, served := fake.snapshot(); len(served) != 0 {
		t.Errorf("GitHub got label changes %v after the client went away, want none", served)
	}
}
