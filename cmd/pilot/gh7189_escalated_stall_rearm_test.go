package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/adapters/github"
	"github.com/qf-studio/pilot/internal/memory"
	"github.com/qf-studio/pilot/internal/testutil"
)

// gh7189NoProgressStall is a stall reason with the no-progress prefix, one of
// the four of an escalated stall.
const gh7189NoProgressStall = "no-progress repick cap reached (will not retry): 2 consecutive runs ended without a change"

// seedClaimedStalledRow writes a stalled row and the generation 0 claim that
// points at it: the state that the dispatcher leaves behind.
func seedClaimedStalledRow(t *testing.T, store *memory.Store, id, taskID, projectPath, reason string, completedAt time.Time) {
	t.Helper()
	if err := store.SaveExecution(&memory.Execution{
		ID: id, TaskID: taskID, ProjectPath: projectPath,
		Status: "stalled", Error: reason, CompletedAt: &completedAt,
	}); err != nil {
		t.Fatalf("SaveExecution: %v", err)
	}
	claimed, err := store.ClaimExecution(taskID, projectPath, 0, id)
	if err != nil || !claimed {
		t.Fatalf("ClaimExecution: claimed=%v err=%v", claimed, err)
	}
}

// gh7189RearmServer is a GitHub mock with one issue, its events and an empty
// GraphQL last edit. It records each request and each comment, and puts the
// labels that Pilot adds on the issue.
type gh7189RearmServer struct {
	mu       sync.Mutex
	issue    *github.Issue
	events   []*github.IssueEvent
	requests []string
	comments []string
}

// newGH7189RearmServer starts the mock. issueStatus other than 200 makes the
// read of the issue fail. A removal of pilot-blocked gets a 404: the label is
// not on the issue.
func newGH7189RearmServer(t *testing.T, issueStatus int, issue *github.Issue, events []*github.IssueEvent) (*github.Client, *gh7189RearmServer) {
	t.Helper()
	s := &gh7189RearmServer{issue: issue, events: events}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.requests = append(s.requests, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/issues/7189") && r.Method == http.MethodGet:
			w.WriteHeader(issueStatus)
			_ = json.NewEncoder(w).Encode(s.issue)
		case strings.HasSuffix(r.URL.Path, "/issues/7189/events") && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(s.events)
		case r.URL.Path == "/graphql" && r.Method == http.MethodPost:
			_, _ = w.Write([]byte(`{"data":{"repository":{"issue":{"lastEditedAt":null,"editor":null}}}}`))
		case strings.HasSuffix(r.URL.Path, "/labels/"+github.LabelBlocked) && r.Method == http.MethodDelete:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"Label does not exist"}`))
		case strings.HasSuffix(r.URL.Path, "/issues/7189/comments") && r.Method == http.MethodPost:
			var body struct {
				Body string `json:"body"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("comment body: %v", err)
			}
			s.comments = append(s.comments, body.Body)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"id":1}`))
		case strings.HasSuffix(r.URL.Path, "/issues/7189/labels") && r.Method == http.MethodPost:
			var body struct {
				Labels []string `json:"labels"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("labels body: %v", err)
			}
			for _, name := range body.Labels {
				s.issue.Labels = append(s.issue.Labels, github.Label{Name: name})
			}
			_ = json.NewEncoder(w).Encode(s.issue.Labels)
		default:
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return github.NewClientWithBaseURL(testutil.FakeGitHubToken, srv.URL), s
}

// requestLog returns the requests so far.
func (s *gh7189RearmServer) requestLog() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.requests...)
}

// count returns how many requests so far have method and pathSuffix.
func (s *gh7189RearmServer) count(method, pathSuffix string) int {
	n := 0
	for _, r := range s.requestLog() {
		if strings.HasPrefix(r, method+" ") && strings.HasSuffix(r, pathSuffix) {
			n++
		}
	}
	return n
}

// addEvent puts a newer event on the issue.
func (s *gh7189RearmServer) addEvent(e *github.IssueEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, e)
}

// persistRepickBackoffIn wires the process-wide tracker to store for one test,
// and clears the state of key, the miss count of the stalled re-arm included,
// after it.
func persistRepickBackoffIn(t *testing.T, store *memory.Store, key string) {
	t.Helper()
	repickBackoff.setPersister(storeRepickBackoffPersister{store: store})
	t.Cleanup(func() {
		repickBackoff.setPersister(nil)
		repickBackoff.recordSuccess(key)
		stalledRearmNoEvidenceStreaks.reset(key)
	})
}

// TestTerminalCompletionChecker_EscalatedStall covers GH-7189: the poller
// offers an issue with the trigger label and no pilot-blocked, and its claimed
// row is an escalated stall. The checker looks for re-arm evidence itself.
func TestTerminalCompletionChecker_EscalatedStall(t *testing.T) {
	stallTime := time.Now().Add(-time.Hour)
	labeledAt := func(d time.Duration) []*github.IssueEvent {
		return []*github.IssueEvent{{Event: "labeled", CreatedAt: stallTime.Add(d), Label: &github.Label{Name: "pilot"}}}
	}
	const awaiting = "stalled: awaiting re-arm evidence"

	tests := []struct {
		name        string
		state       string // "" is open
		labels      []github.Label
		events      []*github.IssueEvent
		issueStatus int
		wantDone    bool
		wantReason  string
		wantStatus  string
		noEvents    bool // the events must not be read
		wantMiss    bool // GH-7200: the check counts as a miss
	}{
		{
			name:       "rearm: trigger label only and a newer labeled event",
			labels:     []github.Label{{Name: "pilot"}},
			events:     labeledAt(30 * time.Minute),
			wantStatus: "failed",
		},
		{
			name:       "no newer event",
			labels:     []github.Label{{Name: "pilot"}},
			events:     labeledAt(-30 * time.Minute),
			wantDone:   true,
			wantReason: awaiting,
			wantStatus: "stalled",
			wantMiss:   true,
		},
		{
			name:       "newer event and pilot-needs-human",
			labels:     []github.Label{{Name: "pilot"}, {Name: labelPilotNeedsHumanSDK}},
			events:     labeledAt(30 * time.Minute),
			wantDone:   true,
			wantReason: awaiting,
			wantStatus: "stalled",
			noEvents:   true,
		},
		{
			name:       "newer event and the issue is closed",
			state:      "closed",
			labels:     []github.Label{{Name: "pilot"}},
			events:     labeledAt(30 * time.Minute),
			wantDone:   true,
			wantReason: awaiting,
			wantStatus: "stalled",
			noEvents:   true,
		},
		{
			name:       "newer event and no trigger label",
			events:     labeledAt(30 * time.Minute),
			wantDone:   true,
			wantReason: awaiting,
			wantStatus: "stalled",
			noEvents:   true,
		},
		{
			name:        "the probe fails",
			labels:      []github.Label{{Name: "pilot"}},
			events:      labeledAt(30 * time.Minute),
			issueStatus: http.StatusForbidden,
			wantDone:    true,
			wantReason:  awaiting,
			wantStatus:  "stalled",
			noEvents:    true,
			wantMiss:    true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newTerminalCompletionCheckerTestStore(t)
			taskID, projectPath := "GH-7189", "/project-gh7189"
			key := repickBackoffKey(projectPath, taskID)
			persistRepickBackoffIn(t, store, key)
			seedClaimedStalledRow(t, store, "exec-gh7189", taskID, projectPath, gh7189NoProgressStall, stallTime)

			issueStatus := tt.issueStatus
			if issueStatus == 0 {
				issueStatus = http.StatusOK
			}
			state := tt.state
			if state == "" {
				state = "open"
			}
			client, server := newGH7189RearmServer(t, issueStatus,
				&github.Issue{Number: 7189, State: state, Labels: tt.labels}, tt.events)
			checker := terminalCompletionChecker{
				store: store, ghClient: client,
				repoOwner: "owner", repoName: "repo", triggerLabel: "pilot",
			}

			// One lost claim and one drop before: the counts are not zero.
			repickBackoff.recordDrop(key)
			repickBackoff.recordClaimLostDrop(key)
			forceRepickBackoffReady(key)

			done, reason, err := checker.HasCompletedExecutionReason(taskID, projectPath)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if done != tt.wantDone || reason != tt.wantReason {
				t.Errorf("done=%v reason=%q, want %v and %q", done, reason, tt.wantDone, tt.wantReason)
			}
			exec, err := store.GetExecution("exec-gh7189")
			if err != nil {
				t.Fatalf("GetExecution: %v", err)
			}
			if exec.Status != tt.wantStatus {
				t.Errorf("row status = %q, want %q", exec.Status, tt.wantStatus)
			}
			for _, r := range server.requestLog() {
				if tt.noEvents && strings.HasSuffix(r, "/events") {
					t.Errorf("the probe read the events: %v", server.requestLog())
				}
			}

			remaining, drops, claimLost, ok := repickBackoff.gateDetail(key)
			if !tt.wantDone {
				if ok {
					t.Errorf("in-memory repick state is still there: drops=%d claimLostDrops=%d", drops, claimLost)
				}
				if _, _, found, err := store.GetRepickBackoff(key); err != nil || found {
					t.Errorf("persisted repick state: found=%v err=%v, want it cleared", found, err)
				}
				return
			}
			wantClaimLost := 1
			if tt.wantMiss {
				wantClaimLost = 2
			}
			if drops != 1 || claimLost != wantClaimLost {
				t.Errorf("consecutiveDrops=%d claimLostDrops=%d, want 1 and %d", drops, claimLost, wantClaimLost)
			}
			persisted, _, err := store.GetClaimLostDropCount(key)
			if err != nil || persisted != wantClaimLost {
				t.Errorf("persisted claim-lost count = %d (err=%v), want %d", persisted, err, wantClaimLost)
			}
			if remaining <= 0 || remaining > 2*time.Minute {
				t.Errorf("wait = %v, want more than 0 and 2 minutes at most", remaining)
			}

			// The next poll tick is in the wait and costs no GitHub call.
			before := len(server.requestLog())
			if done, _, err := checker.HasCompletedExecutionReason(taskID, projectPath); err != nil || !done {
				t.Errorf("next tick: done=%v err=%v, want a skip", done, err)
			}
			if after := len(server.requestLog()); after != before {
				t.Errorf("next tick made %d GitHub calls, want 0", after-before)
			}
		})
	}
}

// TestTerminalCompletionChecker_StallPassesThrough covers GH-7189: a stall
// that is not escalated, or a checker with no GitHub client, goes to the
// dispatcher as before, with no GitHub call and no wait.
func TestTerminalCompletionChecker_StallPassesThrough(t *testing.T) {
	tests := []struct {
		name       string
		reason     string
		withClient bool
	}{
		{name: "no escalation prefix", reason: "stall watchdog: no output for 10m", withClient: true},
		{name: "repick hard cap", reason: "repick backoff hard cap reached: 5 consecutive failed re-picks (cap=5)", withClient: true},
		{name: "escalated stall and no GitHub client", reason: gh7189NoProgressStall},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newTerminalCompletionCheckerTestStore(t)
			taskID, projectPath := "GH-7189", "/project-gh7189-pass"
			key := repickBackoffKey(projectPath, taskID)
			persistRepickBackoffIn(t, store, key)
			seedClaimedStalledRow(t, store, "exec-gh7189-pass", taskID, projectPath, tt.reason, time.Now().Add(-time.Hour))

			checker := terminalCompletionChecker{store: store}
			if tt.withClient {
				srv := failIfCalledServer(t)
				checker.ghClient = github.NewClientWithBaseURL(testutil.FakeGitHubToken, srv.URL)
				checker.repoOwner, checker.repoName, checker.triggerLabel = "owner", "repo", "pilot"
			}

			done, reason, err := checker.HasCompletedExecutionReason(taskID, projectPath)
			if err != nil || done || reason != "" {
				t.Errorf("done=%v reason=%q err=%v, want not done with no reason", done, reason, err)
			}
			if !repickBackoff.allow(key) {
				t.Error("a stall that passes through must set no wait")
			}
			exec, err := store.GetExecution("exec-gh7189-pass")
			if err != nil {
				t.Fatalf("GetExecution: %v", err)
			}
			if exec.Status != "stalled" {
				t.Errorf("row status = %q, want stalled", exec.Status)
			}
		})
	}
}
