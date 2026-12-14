package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/adapters/github"
	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/gateway"
	"github.com/qf-studio/pilot/internal/ghissue"
	"github.com/qf-studio/pilot/internal/memory"
)

// The tests of the review points of the ticket retry (GH-7072).

const (
	retryTestReadToken    = "test-pilot-read-token"
	retryTestControlToken = "test-pilot-control-token"
)

// retryHTTPAnswer is the JSON answer of the retry route.
type retryHTTPAnswer struct {
	Result   string   `json:"result"`
	Changes  []string `json:"changes"`
	Projects []string `json:"projects"`
	Error    string   `json:"error"`
}

// newRetryGateway serves the real gateway with the control token, scope as
// the dashboard project and reg as the retry source, as polling mode wires it.
func newRetryGateway(t *testing.T, reg *taskRetryRegistry, scope string) *httptest.Server {
	t.Helper()
	s := gateway.NewServerWithAuth(&gateway.Config{Host: "127.0.0.1", Port: 0}, &gateway.AuthConfig{Type: gateway.AuthTypeAPIToken, Token: retryTestReadToken})
	s.SetControlToken(retryTestControlToken, "")
	s.SetDashboardProjectPath(scope)
	s.SetTaskRetrySource(reg)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return srv
}

// retryOverHTTP posts body to the retry route of taskID.
func retryOverHTTP(t *testing.T, srv *httptest.Server, taskID, body string) (int, retryHTTPAnswer) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/control/tasks/"+taskID+"/retry", strings.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+retryTestControlToken)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("POST retry: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read answer: %v", err)
	}
	var ans retryHTTPAnswer
	if resp.StatusCode != http.StatusBadRequest {
		if err := json.Unmarshal(raw, &ans); err != nil {
			t.Fatalf("answer %q is not JSON: %v", raw, err)
		}
	}
	return resp.StatusCode, ans
}

// saveRetryRow seeds an ended row of taskID in projectPath.
func saveRetryRow(t *testing.T, store *memory.Store, id, taskID, projectPath, status string) {
	t.Helper()
	ended := time.Now().Add(-time.Hour)
	if err := store.SaveExecution(&memory.Execution{ID: id, TaskID: taskID, ProjectPath: projectPath, Status: status, Error: "test row", CompletedAt: &ended}); err != nil {
		t.Fatalf("SaveExecution: %v", err)
	}
	t.Cleanup(func() { repickBackoff.recordSuccess(repickBackoffKey(projectPath, taskID)) })
}

// addRetryRepo builds a fake repository owner/repo with an open issue of
// number and the checker of that repository on store.
func addRetryRepo(t *testing.T, store *memory.Store, number int, owner, repo string, labels []string) (terminalCompletionChecker, *retryFakeGitHub) {
	t.Helper()
	ended := time.Now().Add(-time.Hour)
	events := []*github.IssueEvent{{Event: "labeled", CreatedAt: ended.Add(-24 * time.Hour), Label: &github.Label{Name: "pilot"}}}
	fake, client := newRetryFakeGitHub(t, number, "open", labels, events, ended.Add(time.Second))
	fake.owner, fake.repo = owner, repo
	return terminalCompletionChecker{store: store, ghClient: client, repoOwner: owner, repoName: repo, triggerLabel: "pilot"}, fake
}

// TestRetryGestureBodyProjectDecides (point 2): with the dashboard scope of
// project A, a body project B that the daemon polls gets the gesture, not A;
// a project the daemon does not poll gives 404 "unknown project".
//
// mutation pin: the scope path wins over the body project in
// handleControlTaskRetry -> the case "body project B" fails.
func TestRetryGestureBodyProjectDecides(t *testing.T) {
	store := newTerminalCompletionCheckerTestStore(t)
	const number = 970711
	taskID := fmt.Sprintf("GH-%d", number)
	saveRetryRow(t, store, "exec-a", taskID, "/project-a", "failed")
	saveRetryRow(t, store, "exec-b", taskID, "/project-b", "failed")
	checkerA, fakeA := addRetryRepo(t, store, number, "owner", "repo-a", []string{"pilot", github.LabelFailed})
	checkerB, fakeB := addRetryRepo(t, store, number, "owner", "repo-b", []string{"pilot", github.LabelFailed})
	reg := newTaskRetryRegistry()
	reg.add("/project-a", checkerA)
	reg.add("/project-b", checkerB)
	srv := newRetryGateway(t, reg, "/project-a")

	t.Run("body project B", func(t *testing.T) {
		code, ans := retryOverHTTP(t, srv, taskID, `{"project":"/project-b"}`)
		if code != http.StatusAccepted || ans.Result != string(gateway.TaskRetryApplied) {
			t.Fatalf("retry = %d %+v, want 202 gesture applied", code, ans)
		}
		if _, served := fakeB.snapshot(); strings.Join(served, "|") != "remove "+github.LabelFailed {
			t.Errorf("project B got %v, want the gesture", served)
		}
		if _, served := fakeA.snapshot(); len(served) != 0 {
			t.Errorf("project A of the scope got %v, want nothing", served)
		}
	})
	t.Run("project the daemon does not poll", func(t *testing.T) {
		code, ans := retryOverHTTP(t, srv, taskID, `{"project":"/project-c"}`)
		if code != http.StatusNotFound || ans.Result != string(gateway.TaskRetryUnknownProject) {
			t.Fatalf("retry = %d %+v, want 404 unknown project", code, ans)
		}
		if fakeA.callCount() != 0 {
			t.Errorf("project A got %d GitHub call(s), want none", fakeA.callCount())
		}
	})
}

// TestRetryGestureProjectNeeded (point 3): rows of the task in two projects
// and no project: 409 "project needed" with both names, and no GitHub call.
//
// mutation pin: take the newest row over all projects again -> this test
// fails.
func TestRetryGestureProjectNeeded(t *testing.T) {
	store := newTerminalCompletionCheckerTestStore(t)
	const number = 970721
	taskID := fmt.Sprintf("GH-%d", number)
	saveRetryRow(t, store, "exec-a", taskID, "/project-a", "failed")
	saveRetryRow(t, store, "exec-b", taskID, "/project-b", "canceled")
	checkerA, fakeA := addRetryRepo(t, store, number, "owner", "repo-a", []string{"pilot", github.LabelFailed})
	checkerB, fakeB := addRetryRepo(t, store, number, "owner", "repo-b", []string{"pilot"})
	reg := newTaskRetryRegistry()
	reg.add("/project-a", checkerA)
	reg.add("/project-b", checkerB)

	out, err := reg.RetryTask(context.Background(), taskID, "")
	if err != nil || out.Result != gateway.TaskRetryProjectNeeded {
		t.Fatalf("RetryTask(no project) = %+v, %v; want project needed", out, err)
	}
	if strings.Join(out.Projects, "|") != "/project-a|/project-b" || len(out.Changes) != 0 {
		t.Errorf("outcome = %+v, want the projects /project-a and /project-b and no change", out)
	}

	code, ans := retryOverHTTP(t, newRetryGateway(t, reg, ""), taskID, "")
	if code != http.StatusConflict || ans.Result != string(gateway.TaskRetryProjectNeeded) || strings.Join(ans.Projects, "|") != "/project-a|/project-b" {
		t.Errorf("retry = %d %+v, want 409 project needed with both projects", code, ans)
	}
	if n := fakeA.callCount() + fakeB.callCount(); n != 0 {
		t.Errorf("GitHub got %d call(s), want none", n)
	}
}

// TestRetryGestureRepositoryNotClear (point 4): two repositories under one
// project path. Only the repository whose open issue has a label of Pilot
// gets the gesture; when both have one, 409 "repository not clear" and no
// label call.
func TestRetryGestureRepositoryNotClear(t *testing.T) {
	const projectPath = "/project-shared"
	tests := []struct {
		name       string
		number     int
		labelsOne  []string
		labelsTwo  []string
		want       gateway.TaskRetryResult
		wantOneGot []string
		wantTwoGot []string
	}{
		{
			name:       "only the second repository has the issue with a Pilot label",
			number:     970731,
			labelsOne:  nil,
			labelsTwo:  []string{"pilot", github.LabelFailed},
			want:       gateway.TaskRetryApplied,
			wantTwoGot: []string{"remove " + github.LabelFailed},
		},
		{
			name:      "a hold label without the trigger label counts",
			number:    970732,
			labelsOne: []string{labelPilotNeedsHumanSDK},
			labelsTwo: []string{"bug"},
			want:      gateway.TaskRetryApplied,
			// failed: the hold label goes and the trigger label is added.
			wantOneGot: []string{"remove " + labelPilotNeedsHumanSDK, "add pilot"},
		},
		{
			name:      "both repositories have it",
			number:    970733,
			labelsOne: []string{"pilot"},
			labelsTwo: []string{"pilot", github.LabelFailed},
			want:      gateway.TaskRetryRepositoryNotClear,
		},
		{
			name:      "neither repository has it",
			number:    970734,
			labelsOne: []string{"bug"},
			labelsTwo: nil,
			want:      gateway.TaskRetryRepositoryNotClear,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newTerminalCompletionCheckerTestStore(t)
			taskID := fmt.Sprintf("GH-%d", tt.number)
			saveRetryRow(t, store, "exec-"+taskID, taskID, projectPath, "failed")
			one, fakeOne := addRetryRepo(t, store, tt.number, "owner", "one", tt.labelsOne)
			two, fakeTwo := addRetryRepo(t, store, tt.number, "owner", "two", tt.labelsTwo)
			reg := newTaskRetryRegistry()
			reg.add(projectPath, one)
			reg.add(projectPath, two)
			// A second add of the same repository replaces it.
			reg.add(projectPath, two)
			if n := len(reg.checkers(projectPath)); n != 2 {
				t.Fatalf("registry holds %d checkers of the path, want 2", n)
			}

			out, err := reg.RetryTask(context.Background(), taskID, projectPath)
			if err != nil || out.Result != tt.want {
				t.Fatalf("RetryTask = %+v, %v; want %q", out, err, tt.want)
			}
			if _, served := fakeOne.snapshot(); strings.Join(served, "|") != strings.Join(tt.wantOneGot, "|") {
				t.Errorf("repository one got %v, want %v", served, tt.wantOneGot)
			}
			if _, served := fakeTwo.snapshot(); strings.Join(served, "|") != strings.Join(tt.wantTwoGot, "|") {
				t.Errorf("repository two got %v, want %v", served, tt.wantTwoGot)
			}
		})
	}
}

// TestRetryGestureTaskIDStrict (point 5): an id that is not "GH-" and digits
// is refused before any store read: the store is closed, so a read would
// give a store error.
func TestRetryGestureTaskIDStrict(t *testing.T) {
	const projectPath = "/project-retry-strict"
	checker, fake, _ := setupRetry(t, 150, projectPath, retryCase{status: "failed", labels: []string{"pilot", github.LabelFailed}})
	reg := newTaskRetryRegistry()
	reg.add(projectPath, checker)
	if err := checker.store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	for _, id := range []string{"GH-150-1", "GH-", "GH-0", "GH-12abc"} {
		for _, project := range []string{"", projectPath} {
			out, err := reg.RetryTask(context.Background(), id, project)
			if err != nil || !strings.HasPrefix(string(out.Result), string(gateway.TaskRetryNotRetriable)) {
				t.Errorf("RetryTask(%q, %q) = %+v, %v; want not retriable with no store read", id, project, out, err)
			}
		}
		result, _, err := checker.applyRetryGesture(context.Background(), id, projectPath)
		if err != nil || !strings.HasPrefix(string(result), string(gateway.TaskRetryNotRetriable)) {
			t.Errorf("applyRetryGesture(%q) = %q, %v; want not retriable with no store read", id, result, err)
		}
	}
	if fake.callCount() != 0 {
		t.Errorf("GitHub got %d call(s), want none", fake.callCount())
	}
}

// retryAdmissionHoldsLeft returns each label of the admission list of the
// host gate (ghissue.AdmissionGateLabels) that is on labels, except
// pilot-blocked for the stalled state: the sweep of a stalled row needs it.
func retryAdmissionHoldsLeft(labels []string, status string) []string {
	var left []string
	for _, l := range ghissue.AdmissionGateLabels {
		if status == "stalled" && l == github.LabelBlocked {
			continue
		}
		if slices.ContainsFunc(labels, func(have string) bool { return strings.EqualFold(have, l) }) {
			left = append(left, l)
		}
	}
	return left
}

// TestRetryGestureRemovesEveryHoldLabel (point 6): the gesture of each state
// removes each hold label of the admission set on the issue and pilot-failed;
// the stalled gesture keeps pilot-blocked. After the gesture the admission
// list finds no label on the issue.
//
// mutation pin: drop pilot-needs-human from the failed gesture -> the case
// "failed with pilot-needs-human" fails.
func TestRetryGestureRemovesEveryHoldLabel(t *testing.T) {
	const projectPath = "/project-retry-holds"
	tests := []struct {
		name        string
		number      int
		tc          retryCase
		wantChanges []string
		wantKeep    []string
	}{
		{
			name:        "failed with pilot-needs-human",
			number:      970761,
			tc:          retryCase{status: "failed", labels: []string{"pilot", labelPilotNeedsHumanSDK}},
			wantChanges: []string{"remove " + labelPilotNeedsHumanSDK},
		},
		{
			name:        "canceled with pilot-blocked",
			number:      970762,
			tc:          retryCase{status: "canceled", labels: []string{"pilot", github.LabelBlocked}},
			wantChanges: []string{"remove " + github.LabelBlocked, "remove pilot", "add pilot"},
		},
		{
			name:        "canceled with pilot-needs-clarification and pilot-failed",
			number:      970763,
			tc:          retryCase{status: "canceled", labels: []string{"pilot", github.LabelNeedsClarification, github.LabelFailed}},
			wantChanges: []string{"remove " + github.LabelFailed, "remove " + github.LabelNeedsClarification, "remove pilot", "add pilot"},
		},
		{
			name:        "needs_human with every hold label",
			number:      970764,
			tc:          retryCase{status: "needs_human", labels: []string{"pilot", labelPilotNeedsHumanSDK, github.LabelBlocked, github.LabelNeedsClarification}},
			wantChanges: []string{"remove " + labelPilotNeedsHumanSDK, "remove " + github.LabelBlocked, "remove " + github.LabelNeedsClarification, "remove pilot", "add pilot"},
		},
		{
			name:        "stalled keeps pilot-blocked",
			number:      970765,
			tc:          retryCase{status: "stalled", labels: []string{"pilot", github.LabelBlocked, github.LabelNeedsClarification, github.LabelFailed}},
			wantChanges: []string{"remove " + github.LabelFailed, "remove " + github.LabelNeedsClarification, "remove pilot", "add pilot"},
			wantKeep:    []string{github.LabelBlocked},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checker, fake, _ := setupRetry(t, tt.number, projectPath, tt.tc)
			result, changes, err := checker.applyRetryGesture(context.Background(), fmt.Sprintf("GH-%d", tt.number), projectPath)
			if err != nil || result != gateway.TaskRetryApplied {
				t.Fatalf("applyRetryGesture = %q, %v, %v; want gesture applied", result, changes, err)
			}
			if strings.Join(changes, "|") != strings.Join(tt.wantChanges, "|") {
				t.Errorf("changes = %v, want %v", changes, tt.wantChanges)
			}
			labels, _ := fake.snapshot()
			if left := retryAdmissionHoldsLeft(labels, tt.tc.status); len(left) != 0 {
				t.Errorf("admission labels %v still on the issue after the gesture (labels %v)", left, labels)
			}
			if slices.Contains(labels, github.LabelFailed) {
				t.Errorf("pilot-failed still on the issue: %v", labels)
			}
			for _, keep := range tt.wantKeep {
				if !slices.Contains(labels, keep) {
					t.Errorf("%s was removed; labels now %v", keep, labels)
				}
			}
		})
	}
}

// storeRepickPersister is the repickBackoffPersister of the dispatcher on a
// real store, for a test that reads the stored row.
type storeRepickPersister struct{ store *memory.Store }

func (p storeRepickPersister) RepickBackoffState(key string) (int, time.Time, bool, error) {
	return p.store.GetRepickBackoff(key)
}

func (p storeRepickPersister) SetRepickBackoffState(key string, drops int, next time.Time) error {
	return p.store.SetRepickBackoff(key, drops, next)
}

func (p storeRepickPersister) ClearRepickBackoffState(key string) error {
	return p.store.ClearRepickBackoff(key)
}

func (p storeRepickPersister) ClaimLostDropCount(key string) (int, bool, error) {
	return p.store.GetClaimLostDropCount(key)
}

func (p storeRepickPersister) SetClaimLostBackoff(key string, drops int, next time.Time) error {
	return p.store.SetClaimLostBackoff(key, drops, next)
}

// useStoreRepickPersister wires store as the persister of the process-wide
// repick wait for the test.
func useStoreRepickPersister(t *testing.T, store *memory.Store) {
	t.Helper()
	repickBackoff.mu.Lock()
	prev := repickBackoff.persist
	repickBackoff.mu.Unlock()
	repickBackoff.setPersister(storeRepickPersister{store: store})
	t.Cleanup(func() { repickBackoff.setPersister(prev) })
}

// TestRetryGesture_KeepsTheRepickCounts (point 7): the retry opens only the
// wait of the task. After it the next try may run now and the count of drops
// in a row (and the claim-lost count) is unchanged, in memory and in the
// stored row. A failed row at the hard cap of the dispatcher is refused as
// "retry budget used up" with no GitHub call.
//
// mutation pin: call recordSuccess again in the retry -> this test fails.
func TestRetryGesture_KeepsTheRepickCounts(t *testing.T) {
	t.Run("the wait opens and the counts stay", func(t *testing.T) {
		const projectPath = "/project-retry-counts"
		checker, _, key := setupRetry(t, 970741, projectPath, retryCase{status: "canceled", labels: []string{"pilot"}})
		useStoreRepickPersister(t, checker.store)
		for range 3 {
			repickBackoff.recordDrop(key)
		}
		repickBackoff.recordClaimLostDrop(key)
		if repickBackoff.allow(key) {
			t.Fatal("the wait is not closed before the retry")
		}

		result, changes, err := checker.applyRetryGesture(context.Background(), "GH-970741", projectPath)
		if err != nil || result != gateway.TaskRetryApplied {
			t.Fatalf("applyRetryGesture = %q, %v, %v; want gesture applied", result, changes, err)
		}
		if !repickBackoff.allow(key) {
			t.Error("the wait is still closed after the retry")
		}
		if _, drops, claimLost, ok := repickBackoff.gateDetail(key); !ok || drops != 3 || claimLost != 1 {
			t.Errorf("in memory: drops %d claim-lost %d (entry %v), want 3 and 1", drops, claimLost, ok)
		}
		drops, next, found, err := checker.store.GetRepickBackoff(key)
		if err != nil || !found || drops != 3 || next.After(time.Now()) {
			t.Errorf("stored row: drops %d next %v found %v err %v; want 3 drops and no wait", drops, next, found, err)
		}
		if claimLost, _, err := checker.store.GetClaimLostDropCount(key); err != nil || claimLost != 1 {
			t.Errorf("stored claim-lost count = %d, %v; want 1", claimLost, err)
		}
	})

	t.Run("a failed row at the hard cap", func(t *testing.T) {
		const projectPath = "/project-retry-cap"
		checker, fake, key := setupRetry(t, 970742, projectPath, retryCase{status: "failed", labels: []string{"pilot", github.LabelFailed}})
		useStoreRepickPersister(t, checker.store)
		for range executor.DispatcherRepickHardCap {
			repickBackoff.recordDrop(key)
		}
		result, changes, err := checker.applyRetryGesture(context.Background(), "GH-970742", projectPath)
		if err != nil || result != gateway.TaskRetryBudgetUsedUp || len(changes) != 0 {
			t.Fatalf("applyRetryGesture = %q, %v, %v; want retry budget used up with no change", result, changes, err)
		}
		if fake.callCount() != 0 {
			t.Errorf("GitHub got %d call(s), want none", fake.callCount())
		}
		if repickBackoff.allow(key) {
			t.Error("the refusal opened the wait")
		}
	})
}

// TestRetryGestureTimeLimit (point 8): the gesture ends inside its time
// limit with 502 on a slow GitHub, the add of the trigger label runs past
// the limit once the removal is done, and a failed add says that the
// trigger label is off the issue.
func TestRetryGestureTimeLimit(t *testing.T) {
	t.Run("each call after 4 seconds", func(t *testing.T) {
		const projectPath = "/project-retry-slow"
		checker, fake, _ := setupRetry(t, 970751, projectPath, retryCase{status: "canceled", labels: []string{"pilot"}})
		fake.delay = func(*http.Request) time.Duration { return 4 * time.Second }
		reg := newTaskRetryRegistry()
		reg.add(projectPath, checker)
		srv := newRetryGateway(t, reg, "")

		start := time.Now()
		code, ans := retryOverHTTP(t, srv, "GH-970751", "")
		if elapsed := time.Since(start); elapsed > 11*time.Second {
			t.Errorf("the gesture took %s, want at most 11s", elapsed)
		}
		if code != http.StatusBadGateway {
			t.Errorf("retry = %d %+v, want 502", code, ans)
		}
		// Wait for the calls that the server still holds. With this delay the
		// pair of the trigger label does not start (the reads use the limit),
		// so the check below is the invariant "never removed and not added";
		// the late add itself is proved by the next subtest.
		time.Sleep(5 * time.Second)
		if _, served := fake.snapshot(); slices.Contains(served, "remove pilot") && !slices.Contains(served, "add pilot") {
			t.Errorf("GitHub got %v: the trigger label was removed and not added", served)
		}
	})

	t.Run("the add runs past the limit of the gesture", func(t *testing.T) {
		const projectPath = "/project-retry-late-add"
		checker, fake, _ := setupRetry(t, 970752, projectPath, retryCase{status: "canceled", labels: []string{"pilot"}})
		fake.delay = func(r *http.Request) time.Duration {
			switch r.Method {
			case http.MethodDelete:
				return 3 * time.Second
			case http.MethodPost:
				return time.Second
			}
			return 0
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3500*time.Millisecond)
		defer cancel()
		start := time.Now()
		result, changes, err := checker.applyRetryGesture(ctx, "GH-970752", projectPath)
		if err != nil || result != gateway.TaskRetryApplied {
			t.Fatalf("applyRetryGesture = %q, %v, %v; want gesture applied", result, changes, err)
		}
		if strings.Join(changes, "|") != "remove pilot|add pilot" {
			t.Errorf("changes = %v, want the removal and the add", changes)
		}
		if elapsed := time.Since(start); elapsed < 3500*time.Millisecond {
			t.Errorf("the gesture took %s; the test wants the add to end after the limit", elapsed)
		}
		if labels, _ := fake.snapshot(); !slices.Contains(labels, "pilot") {
			t.Errorf("labels = %v, want the trigger label on the issue", labels)
		}
	})

	t.Run("the add fails", func(t *testing.T) {
		const projectPath = "/project-retry-add-fails"
		checker, fake, _ := setupRetry(t, 970753, projectPath, retryCase{status: "canceled", labels: []string{"pilot"}})
		fake.failAt = 2
		result, changes, err := checker.applyRetryGesture(context.Background(), "GH-970753", projectPath)
		var off *gateway.TaskRetryTriggerOffError
		if !errors.As(err, &off) || off.Label != "pilot" {
			t.Fatalf("applyRetryGesture = %q, %v, %v; want a TaskRetryTriggerOffError for pilot", result, changes, err)
		}
		if strings.Join(changes, "|") != "remove pilot" {
			t.Errorf("changes = %v, want the removal", changes)
		}

		checker2, fake2, _ := setupRetry(t, 970754, projectPath, retryCase{status: "canceled", labels: []string{"pilot"}})
		fake2.failAt = 2
		reg := newTaskRetryRegistry()
		reg.add(projectPath, checker2)
		code, ans := retryOverHTTP(t, newRetryGateway(t, reg, ""), "GH-970754", "")
		if code != http.StatusBadGateway || ans.Result != "trigger label off" || strings.Join(ans.Changes, "|") != "remove pilot" {
			t.Errorf("retry = %d %+v, want 502 trigger label off with the removal", code, ans)
		}
		if !strings.Contains(ans.Error, "the trigger label is OFF the issue; add it by hand") || !strings.Contains(ans.Error, "pilot") {
			t.Errorf("error = %q, want the text of the trigger label with its name", ans.Error)
		}
	})
}

// TestRetryGestureLabelGoneMeanwhile (point 9): a hold label that a second
// actor removed after the read of the issue gives a 404 with a JSON body on
// its removal; the gesture goes on.
func TestRetryGestureLabelGoneMeanwhile(t *testing.T) {
	const projectPath = "/project-retry-gone"
	checker, fake, _ := setupRetry(t, 970781, projectPath, retryCase{status: "needs_human", labels: []string{"pilot", labelPilotNeedsHumanSDK}})
	fake.vanishOnRead = labelPilotNeedsHumanSDK
	result, changes, err := checker.applyRetryGesture(context.Background(), "GH-970781", projectPath)
	if err != nil || result != gateway.TaskRetryApplied {
		t.Fatalf("applyRetryGesture = %q, %v, %v; want gesture applied", result, changes, err)
	}
	want := []string{"remove " + labelPilotNeedsHumanSDK, "remove pilot", "add pilot"}
	if strings.Join(changes, "|") != strings.Join(want, "|") {
		t.Errorf("changes = %v, want %v", changes, want)
	}
}
