package autopilot

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/qf-studio/pilot/internal/approval"
	"github.com/qf-studio/pilot/internal/memory"
	"github.com/qf-studio/pilot/internal/testutil"
	github "github.com/qf-studio/studio-sdk/sdk/integrations/github"
)

// changesGH is a fake GitHub for the "request changes" decision (GH-6926):
// it serves the source issue with a given autopilot-meta iteration and
// records the fix issues, PR comments, label adds, PR closes and branch
// deletes the controller sends.
type changesGH struct {
	mu             sync.Mutex
	sourceBody     string
	failCreate     bool
	issueBodies    []string
	prComments     []string
	labels         []string
	prClosed       bool
	branchDeleted  bool
	sourceIssueHit int
}

func (g *changesGH) snapshot() changesGH {
	g.mu.Lock()
	defer g.mu.Unlock()
	return changesGH{
		issueBodies:    append([]string(nil), g.issueBodies...),
		prComments:     append([]string(nil), g.prComments...),
		labels:         append([]string(nil), g.labels...),
		prClosed:       g.prClosed,
		branchDeleted:  g.branchDeleted,
		sourceIssueHit: g.sourceIssueHit,
	}
}

func newChangesController(t *testing.T, cfg *Config, sourceIteration int, failCreate bool) (*Controller, *changesGH) {
	t.Helper()
	g := &changesGH{
		sourceBody: fmt.Sprintf("source body\n<!-- autopilot-meta branch:pilot/GH-9 pr:41 iteration:%d -->", sourceIteration),
		failCreate: failCreate,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Body   string   `json:"body"`
			State  string   `json:"state"`
			Labels []string `json:"labels"`
		}
		_ = json.Unmarshal(raw, &body)
		g.mu.Lock()
		defer g.mu.Unlock()
		switch {
		case r.URL.Path == "/repos/owner/repo/issues/10" && r.Method == http.MethodGet:
			g.sourceIssueHit++
			_ = json.NewEncoder(w).Encode(github.Issue{Number: 10, Body: g.sourceBody})
		case r.URL.Path == "/repos/owner/repo/issues" && r.Method == http.MethodPost:
			if g.failCreate {
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"message":"validation failed"}`))
				return
			}
			g.issueBodies = append(g.issueBodies, body.Body)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(github.Issue{Number: 200})
		case r.URL.Path == "/repos/owner/repo/issues/42/comments" && r.Method == http.MethodPost:
			g.prComments = append(g.prComments, body.Body)
			_, _ = w.Write([]byte("{}"))
		case strings.HasSuffix(r.URL.Path, "/labels") && r.Method == http.MethodPost:
			g.labels = append(g.labels, body.Labels...)
			_, _ = w.Write([]byte("[]"))
		case r.URL.Path == "/repos/owner/repo/pulls/42" && r.Method == http.MethodPatch:
			if body.State == "closed" {
				g.prClosed = true
			}
			_ = json.NewEncoder(w).Encode(github.PullRequest{Number: 42, State: "closed"})
		case strings.HasPrefix(r.URL.Path, "/repos/owner/repo/git/refs/heads/") && r.Method == http.MethodDelete:
			g.branchDeleted = true
			w.WriteHeader(http.StatusNoContent)
		default:
			_, _ = w.Write([]byte("{}"))
		}
	}))
	t.Cleanup(srv.Close)

	c := NewController(cfg, github.NewClientWithBaseURL(testutil.FakeGitHubToken, srv.URL), approval.NewManager(nil), "owner", "repo")
	c.OnPRCreated(42, "https://github.com/owner/repo/pull/42", 10, "abc123", "pilot/GH-10", "")
	pr, _ := c.GetPRState(42)
	pr.Stage = StageAwaitApproval
	pr.ApprovalRequestID = "req-42"
	return c, g
}

func changesConfig(enabled bool, maxIterations int) *Config {
	cfg := DefaultConfig()
	cfg.ReviewFeedback = &ReviewFeedbackConfig{Enabled: enabled, MaxIterations: maxIterations}
	return cfg
}

// personText is a 6000-character instruction with a marker at each end, so a
// cut anywhere (formatReviewFeedback cuts at 4000) loses the tail marker.
func personText() string {
	head, tail := "START-OF-CHANGES ", " END-OF-CHANGES"
	return head + strings.Repeat("x", 6000-len(head)-len(tail)) + tail
}

func decideChanges(t *testing.T, c *Controller, text string) {
	t.Helper()
	if err := c.SetApprovalDecisionWithReason(context.Background(), "req-42", string(approval.DecisionChangesRequested), "alice", text); err != nil {
		t.Fatalf("SetApprovalDecisionWithReason: %v", err)
	}
	if err := c.ProcessPR(context.Background(), 42, nil); err != nil {
		t.Fatalf("ProcessPR: %v", err)
	}
}

func TestApprovalRequestChanges_StartsFixIssueOnSameBranch(t *testing.T) {
	c, g := newChangesController(t, changesConfig(true, 3), 1, false)
	text := personText()
	if len(text) != 6000 {
		t.Fatalf("test text is %d characters, want 6000", len(text))
	}

	decideChanges(t, c, text)

	pr, ok := c.GetPRState(42)
	if !ok {
		t.Fatal("PR 42 is no longer tracked")
	}
	if pr.ApprovalRequestID != "" || pr.ApprovalDecision != "" || pr.ApprovalDecisionBy != "" ||
		pr.ApprovalDecisionReason != "" || !pr.ApprovalRequestedAt.IsZero() {
		t.Errorf("approval state not cleared: id=%q decision=%q by=%q reason-len=%d requestedAt=%v",
			pr.ApprovalRequestID, pr.ApprovalDecision, pr.ApprovalDecisionBy, len(pr.ApprovalDecisionReason), pr.ApprovalRequestedAt)
	}

	got := g.snapshot()
	if len(got.issueBodies) != 1 {
		t.Fatalf("fix issues created = %d, want 1", len(got.issueBodies))
	}
	body := got.issueBodies[0]
	if !strings.Contains(body, text) {
		t.Error("fix issue body does not hold the whole 6000-character text of the person")
	}
	if !strings.Contains(body, "alice") {
		t.Error("fix issue body does not name the person")
	}
	if !strings.Contains(body, "<!-- autopilot-meta branch:pilot/GH-10 pr:42 iteration:2 ") {
		t.Errorf("fix issue footer lacks branch, PR and next iteration 2:\n%s", body[len(body)-300:])
	}
	if !got.prClosed {
		t.Error("PR was not closed after the hand-off")
	}
	if got.branchDeleted {
		t.Error("branch was deleted; the fix run continues on it")
	}
	for _, cm := range got.prComments {
		if strings.Contains(cm, "Merge rejected") {
			t.Errorf("reject comment posted: %q", cm)
		}
	}
	for _, l := range got.labels {
		if l == github.LabelFailed {
			t.Errorf("label %s added", github.LabelFailed)
		}
	}
	snap := c.metrics.Snapshot()
	if snap.PRsFailed != 0 || snap.IssuesProcessed["failed"] != 0 {
		t.Errorf("failure metrics PRsFailed=%d issues-failed=%d, want 0", snap.PRsFailed, snap.IssuesProcessed["failed"])
	}
	if pr.Stage != StageFailed || !strings.Contains(pr.Error, "fix issue #200") || strings.Contains(pr.Error, "merge rejected") {
		t.Errorf("stage=%s error=%q, want the hand-off end naming fix issue #200", pr.Stage, pr.Error)
	}
	if !c.consumeSelfClosedMarker(pr) {
		t.Error("self-close marker not stamped before the PR close")
	}
}

func TestApprovalRequestChanges_NotGatedByReviewFeedbackEnabled(t *testing.T) {
	c, g := newChangesController(t, changesConfig(false, 3), 0, false)

	decideChanges(t, c, "use the existing retry helper")

	got := g.snapshot()
	if len(got.issueBodies) != 1 {
		t.Fatalf("fix issues created = %d, want 1 with review_feedback.enabled false", len(got.issueBodies))
	}
	if !strings.Contains(got.issueBodies[0], "iteration:1 ") {
		t.Errorf("source issue with no iteration → footer iteration 1, body:\n%s", got.issueBodies[0])
	}
}

func TestApprovalRequestChanges_IterationLimit(t *testing.T) {
	t.Run("at the limit the decision is refused before it is stored", func(t *testing.T) {
		c, g := newChangesController(t, changesConfig(true, 3), 3, false)
		store, err := memory.NewStore(t.TempDir())
		if err != nil {
			t.Fatalf("memory.NewStore: %v", err)
		}
		t.Cleanup(func() { _ = store.Close() })
		if err := store.SaveExecution(&memory.Execution{ID: "exec-42", TaskID: "GH-10", Status: "running", ApprovalRequestID: "req-42"}); err != nil {
			t.Fatalf("SaveExecution: %v", err)
		}
		c.SetMemoryStore(store)

		err = c.SetApprovalDecisionWithReason(context.Background(), "req-42", string(approval.DecisionChangesRequested), "alice", "one more round")
		if !errors.Is(err, approval.ErrChangesLimitReached) {
			t.Fatalf("err = %v, want approval.ErrChangesLimitReached", err)
		}
		pr, _ := c.GetPRState(42)
		if pr.ApprovalDecision != "" || pr.ApprovalRequestID != "req-42" {
			t.Errorf("PR state decision=%q request=%q, want no decision and the request kept", pr.ApprovalDecision, pr.ApprovalRequestID)
		}
		exec, err := store.GetExecution("exec-42")
		if err != nil {
			t.Fatalf("GetExecution: %v", err)
		}
		if exec.ApprovalDecision != "" {
			t.Errorf("executions row decision = %q, want nothing stored", exec.ApprovalDecision)
		}

		if err := c.ProcessPR(context.Background(), 42, nil); err != nil {
			t.Fatalf("ProcessPR: %v", err)
		}
		if got := g.snapshot(); len(got.issueBodies) != 0 {
			t.Errorf("fix issues created = %d, want 0", len(got.issueBodies))
		}
	})

	t.Run("MaxIterations 0 means no limit", func(t *testing.T) {
		c, g := newChangesController(t, changesConfig(true, 0), 3, false)
		if err := c.SetApprovalDecisionWithReason(context.Background(), "req-42", string(approval.DecisionChangesRequested), "alice", "one more round"); err != nil {
			t.Fatalf("SetApprovalDecisionWithReason: %v", err)
		}
		pr, _ := c.GetPRState(42)
		if pr.ApprovalDecision != string(approval.DecisionChangesRequested) {
			t.Errorf("decision = %q, want changes_requested", pr.ApprovalDecision)
		}
		if err := c.ProcessPR(context.Background(), 42, nil); err != nil {
			t.Fatalf("ProcessPR: %v", err)
		}
		got := g.snapshot()
		if len(got.issueBodies) != 1 || !strings.Contains(got.issueBodies[0], "iteration:4 ") {
			t.Errorf("fix issues = %d, want 1 with iteration 4", len(got.issueBodies))
		}
	})
}

func TestApprovalRequestChanges_FixIssueNotCreatedKeepsPRHeld(t *testing.T) {
	tests := []struct {
		name       string
		failCreate bool
		branch     string
	}{
		{"issue create fails", true, "pilot/GH-10"},
		{"no branch name", false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, g := newChangesController(t, changesConfig(true, 3), 1, tt.failCreate)
			pr, _ := c.GetPRState(42)
			pr.BranchName = tt.branch
			text := "rename the flag to --dry-run"

			decideChanges(t, c, text)

			got := g.snapshot()
			if got.prClosed {
				t.Error("PR was closed although no fix run started")
			}
			if len(got.issueBodies) != 0 {
				t.Errorf("fix issues created = %d, want 0", len(got.issueBodies))
			}
			if pr.Stage != StageAwaitApproval {
				t.Errorf("stage = %s, want %s", pr.Stage, StageAwaitApproval)
			}
			if pr.ApprovalRequestID != "" || pr.ApprovalDecision != "" {
				t.Errorf("approval state request=%q decision=%q, want cleared for a new request", pr.ApprovalRequestID, pr.ApprovalDecision)
			}
			if len(got.prComments) != 1 {
				t.Fatalf("PR comments = %d, want 1: %q", len(got.prComments), got.prComments)
			}
			if !strings.Contains(got.prComments[0], "could not start the fix run") || !strings.Contains(got.prComments[0], text) {
				t.Errorf("comment = %q, want the not-started text with the text of the person", got.prComments[0])
			}
			for _, l := range got.labels {
				if l == github.LabelFailed {
					t.Errorf("label %s added", github.LabelFailed)
				}
			}
		})
	}
}

// Without a memory store the controller still reports a request it does not
// track as sql.ErrNoRows for request_changes, and nil for the other decisions.
func TestSetApprovalDecisionWithReason_UntrackedRequest(t *testing.T) {
	c, _ := newChangesController(t, changesConfig(true, 3), 0, false)
	if err := c.SetApprovalDecisionWithReason(context.Background(), "req-other", "rejected", "bob", "no"); err != nil {
		t.Errorf("reject on an untracked request: err = %v, want nil", err)
	}
	err := c.SetApprovalDecisionWithReason(context.Background(), "req-other", string(approval.DecisionChangesRequested), "bob", "x")
	if !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("request_changes on an untracked request: err = %v, want sql.ErrNoRows", err)
	}
	w := NewMultiControllerStateWriter(c)
	if err := w.SetApprovalDecisionWithReason(context.Background(), "req-other", string(approval.DecisionChangesRequested), "bob", "x"); !errors.Is(err, sql.ErrNoRows) {
		t.Error("multi writer: request_changes on an untracked request returned nil")
	}
}
