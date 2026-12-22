package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	githubSDK "github.com/qf-studio/studio-sdk/sdk/integrations/github"

	"github.com/qf-studio/pilot/internal/testutil"
)

// TestShouldStripPilotAfterTerminalDrops_Table is the GH-5300 table-driven
// acceptance test for the strip decision: a claim_lost/already-terminal drop
// that keeps recurring (claimLostDrops >= terminalDropPilotStripThreshold) on
// an open, still pilot-labeled issue must trigger the strip-and-comment path
// instead of the GH-4961 unwind-and-wait correction — which can never
// resolve a wedge the poller and dispatcher keep reproducing every tick (see
// #5276: 9 label cycles and 3 duplicate "started working" comments inside an
// hour). Below the threshold, or once the pilot label is already gone (a
// prior tick already stripped it, or the issue closed), the strip must not
// re-fire — it is a one-shot action even though claimLostDrops keeps
// climbing on every subsequent dropped tick.
func TestShouldStripPilotAfterTerminalDrops_Table(t *testing.T) {
	tests := []struct {
		name           string
		claimLostDrops int
		issueState     string
		labels         []string
		pilotLabel     string
		want           bool
	}{
		{
			name:           "below threshold — never strip",
			claimLostDrops: terminalDropPilotStripThreshold - 1,
			issueState:     "open",
			labels:         []string{"pilot"},
			pilotLabel:     "pilot",
			want:           false,
		},
		{
			name:           "at threshold, open, still labeled — strip",
			claimLostDrops: terminalDropPilotStripThreshold,
			issueState:     "open",
			labels:         []string{"pilot"},
			pilotLabel:     "pilot",
			want:           true,
		},
		{
			name:           "well past threshold, open, still labeled — strip",
			claimLostDrops: terminalDropPilotStripThreshold + 6,
			issueState:     "open",
			labels:         []string{"pilot"},
			pilotLabel:     "pilot",
			want:           true,
		},
		{
			name:           "past threshold but issue closed — must not strip",
			claimLostDrops: terminalDropPilotStripThreshold + 1,
			issueState:     githubSDK.StateClosed,
			labels:         []string{"pilot"},
			pilotLabel:     "pilot",
			want:           false,
		},
		{
			name:           "past threshold but pilot label already gone — one-shot, must not re-fire",
			claimLostDrops: terminalDropPilotStripThreshold + 3,
			issueState:     "open",
			labels:         []string{"pilot-in-progress"},
			pilotLabel:     "pilot",
			want:           false,
		},
		{
			name:           "pilotLabel unresolved — must not strip",
			claimLostDrops: terminalDropPilotStripThreshold + 1,
			issueState:     "open",
			labels:         []string{"pilot"},
			pilotLabel:     "",
			want:           false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldStripPilotAfterTerminalDrops(tt.claimLostDrops, tt.issueState, tt.labels, tt.pilotLabel); got != tt.want {
				t.Errorf("shouldStripPilotAfterTerminalDrops(%d, %q, %v, %q) = %v, want %v",
					tt.claimLostDrops, tt.issueState, tt.labels, tt.pilotLabel, got, tt.want)
			}
		})
	}
}

// stripCallRecorder is a mock GitHub server that records the writes of the
// stop in order: "add <label>", "remove <label>", "comment". A call listed in
// fail gets an error answer.
type stripCallRecorder struct {
	mu       sync.Mutex
	calls    []string
	comments []string
}

func newStripCallRecorder(t *testing.T, fail ...string) (*stripCallRecorder, *githubSDK.Client) {
	t.Helper()
	rec := &stripCallRecorder{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var calls []string
		var comment string
		switch {
		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "/labels/"):
			calls = []string{"remove " + strings.SplitN(r.URL.Path, "/labels/", 2)[1]}
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/labels"):
			var body struct {
				Labels []string `json:"labels"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode labels: %v", err)
			}
			for _, l := range body.Labels {
				calls = append(calls, "add "+l)
			}
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
			var body struct {
				Body string `json:"body"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode comment: %v", err)
			}
			calls = []string{"comment"}
			comment = body.Body
		}
		rec.mu.Lock()
		rec.calls = append(rec.calls, calls...)
		if comment != "" {
			rec.comments = append(rec.comments, comment)
		}
		rec.mu.Unlock()
		for _, c := range calls {
			if slices.Contains(fail, c) {
				// 422, not 5xx: the client retries a 5xx.
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"message":"injected label failure"}`))
				return
			}
		}
		_, _ = w.Write([]byte(`{"id":1}`))
	}))
	t.Cleanup(server.Close)
	return rec, githubSDK.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
}

func (r *stripCallRecorder) snapshot() (calls, comments []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.calls), slices.Clone(r.comments)
}

// stripCallOrder is the order of the writes of the stop (GH-7188).
var stripCallOrder = []string{"add pilot-needs-human", "remove pilot", "remove pilot-in-progress", "comment"}

// TestTerminalDropStop_StripPilotLabelAndCommentSDK_GH5300 is the behavioral counterpart: the
// stop must add pilot-needs-human, remove the pilot trigger label and
// pilot-in-progress (GH-7188: without that the poller never takes the issue
// again), and post exactly one comment that tells a person how to go on.
func TestTerminalDropStop_StripPilotLabelAndCommentSDK_GH5300(t *testing.T) {
	rec, client := newStripCallRecorder(t)

	if err := stripPilotLabelAndCommentSDK(context.Background(), client, "owner", "repo", 5300, "pilot", 5); err != nil {
		t.Fatalf("stripPilotLabelAndCommentSDK returned unexpected error: %v", err)
	}

	calls, comments := rec.snapshot()
	if !slices.Equal(calls, stripCallOrder) {
		t.Errorf("calls = %v, want %v", calls, stripCallOrder)
	}
	if len(comments) != 1 {
		t.Fatalf("expected exactly one comment posted, got %d", len(comments))
	}
	want := "⚠️ **Pilot stopped retrying this issue**\n\n" +
		"Pilot did not start a run for this issue 5 times: each time the claim was lost or the task was already in a terminal state.\n\n" +
		"Pilot changed these labels: added `pilot-needs-human`, removed `pilot`, removed `pilot-in-progress`.\n\n" +
		"To start this issue again:\n1. Remove the label `pilot-needs-human`.\n2. Add the label `pilot` again."
	if comments[0] != want {
		t.Errorf("comment = %q, want %q", comments[0], want)
	}
}

// TestTerminalDropStop_StripPilotLabelAndCommentSDK_LabelFailureSurfaces confirms a failed
// label call is surfaced as an error (not swallowed), the next steps still
// run (GH-7188), and the comment does not claim the change that failed.
func TestTerminalDropStop_StripPilotLabelAndCommentSDK_LabelFailureSurfaces(t *testing.T) {
	tests := []struct {
		fail       string
		notClaimed string
		wantFailed string
	}{
		{fail: "add pilot-needs-human", notClaimed: "added `pilot-needs-human`", wantFailed: "add `pilot-needs-human`"},
		{fail: "remove pilot", notClaimed: "removed `pilot`", wantFailed: "remove `pilot`"},
		{fail: "remove pilot-in-progress", notClaimed: "removed `pilot-in-progress`", wantFailed: "remove `pilot-in-progress`"},
	}
	for _, tt := range tests {
		t.Run(tt.fail, func(t *testing.T) {
			rec, client := newStripCallRecorder(t, tt.fail)

			err := stripPilotLabelAndCommentSDK(context.Background(), client, "owner", "repo", 5300, "pilot", 5)
			if err == nil {
				t.Fatal("expected an error when a label call fails")
			}
			calls, comments := rec.snapshot()
			if !slices.Equal(calls, stripCallOrder) {
				t.Errorf("calls = %v, want every step %v", calls, stripCallOrder)
			}
			if len(comments) != 1 {
				t.Fatalf("expected exactly one comment posted, got %d", len(comments))
			}
			if strings.Contains(comments[0], tt.notClaimed) {
				t.Errorf("comment claims the failed change %q: %q", tt.notClaimed, comments[0])
			}
			if want := "These label changes failed, check the labels by hand: " + tt.wantFailed + "."; !strings.Contains(comments[0], want) {
				t.Errorf("comment = %q, want it to contain %q", comments[0], want)
			}
		})
	}
}

// TestGithubHandlerSDK_TerminalDropStripWired is a source-level guard (mirrors
// the established pattern for this otherwise-unexercisable function): once
// handleGithubIssueEventSDK decides to unwind (shouldUnwindGithubInProgressLabel
// is true), it must consult shouldStripPilotAfterTerminalDrops using the
// current claimLostDrops read from repickBackoff.gateDetail, and dispatch to
// stripPilotLabelAndCommentSDK when true, falling back to the existing
// unwindGithubStartedLabel path otherwise — so a task that's been dropped
// past the threshold gets the pilot label stripped instead of being endlessly
// re-offered and re-unwound.
func TestGithubHandlerSDK_TerminalDropStripWired(t *testing.T) {
	body := githubFuncBody(t, "handlers.go", "func handleGithubIssueEventSDK(")

	unwindGateIdx := strings.Index(body, "shouldUnwindGithubInProgressLabel(")
	stripDecisionIdx := strings.Index(body, "shouldStripPilotAfterTerminalDrops(")
	stripCallIdx := strings.Index(body, "stripPilotLabelAndCommentSDK(")
	unwindCallIdx := strings.LastIndex(body, "unwindGithubStartedLabel(ctx, specClient, repoOwner, repoName, issueNum)")

	if unwindGateIdx < 0 || stripDecisionIdx < 0 || stripCallIdx < 0 || unwindCallIdx < 0 {
		t.Fatal("expected shouldUnwindGithubInProgressLabel, shouldStripPilotAfterTerminalDrops, stripPilotLabelAndCommentSDK, and unwindGithubStartedLabel all present")
	}

	if unwindGateIdx >= stripDecisionIdx || stripDecisionIdx >= stripCallIdx || stripCallIdx >= unwindCallIdx {
		t.Error("expected shouldUnwindGithubInProgressLabel, then shouldStripPilotAfterTerminalDrops, then stripPilotLabelAndCommentSDK, then the unwindGithubStartedLabel fallback, in that order")
	}

	if !strings.Contains(body, "repickBackoff.gateDetail(backoffKey)") {
		t.Error("expected the strip decision to read the current claimLostDrops via repickBackoff.gateDetail(backoffKey)")
	}

	// GH-7188: the stop does its own label calls in this order, the comment last.
	stopBody := githubFuncBody(t, "handlers.go", "func stripPilotLabelAndCommentSDK(")
	prev := -1
	for _, call := range []string{
		"client.AddLabels(ctx, owner, repo, issueNum, []string{labelPilotNeedsHumanSDK})",
		"client.RemoveLabel(ctx, owner, repo, issueNum, pilotLabel)",
		"unwindGithubStartedLabel(ctx, client, owner, repo, issueNum)",
		"client.AddComment(ctx, owner, repo, issueNum,",
	} {
		idx := strings.Index(stopBody, call)
		if idx < 0 {
			t.Fatalf("expected %q in stripPilotLabelAndCommentSDK", call)
		}
		if idx <= prev {
			t.Errorf("%q is out of order in stripPilotLabelAndCommentSDK", call)
		}
		prev = idx
	}

	// GH-7188: the skips before the dispatch are parks, not lost claims.
	if got := strings.Count(body, "repickBackoff.recordPark(backoffKey, repickBackoffTopWait)"); got != 3 {
		t.Errorf("recordPark calls = %d, want 3 (live admission, needs-human, open PR)", got)
	}
	if strings.Contains(body, "repickBackoff.recordClaimLostDrop(") {
		t.Error("a skip before the dispatch must not grow claimLostDrops")
	}
}
