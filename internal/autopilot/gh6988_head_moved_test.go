package autopilot

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	ghadapter "github.com/qf-studio/pilot/internal/adapters/github"
	"github.com/qf-studio/pilot/internal/approval"
	"github.com/qf-studio/pilot/internal/testutil"
	github "github.com/qf-studio/studio-sdk/sdk/integrations/github"
)

// headMovedServer is a GitHub test server for the GH-6988 head checks. It
// reports the PR head from heads (one entry per GET of the PR, the last one
// repeated), green CI for any commit, and records the merge requests and the
// gate calls of handleCIPassed.
type headMovedServer struct {
	t        *testing.T
	pr       int
	draft    bool
	prStatus int // non-zero: GET of the PR answers this status
	mergeRes int // status of the merge PUT (0 = 200)

	mu         sync.Mutex
	heads      []string
	prGets     int
	mergeBody  []map[string]string
	gateCalls  []string
	srv        *httptest.Server
	mergeCalls int
}

func newHeadMovedServer(t *testing.T, pr int, heads ...string) *headMovedServer {
	t.Helper()
	s := &headMovedServer{t: t, pr: pr, heads: heads}
	s.srv = httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *headMovedServer) handle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prPath := fmt.Sprintf("/repos/owner/repo/pulls/%d", s.pr)
	switch {
	case r.URL.Path == prPath && r.Method == http.MethodGet:
		if s.prStatus != 0 {
			w.WriteHeader(s.prStatus)
			_, _ = w.Write([]byte(`{"message":"Not Found"}`))
			return
		}
		head := s.heads[len(s.heads)-1]
		if s.prGets < len(s.heads) {
			head = s.heads[s.prGets]
		}
		s.prGets++
		_ = json.NewEncoder(w).Encode(github.PullRequest{
			Number: s.pr,
			State:  "open",
			Draft:  s.draft,
			Head:   github.PRRef{Ref: "pilot/GH-1", SHA: head},
			Base:   github.PRRef{Ref: "main"},
		})
	case r.URL.Path == prPath+"/merge" && r.Method == http.MethodPut:
		s.mergeCalls++
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			s.t.Errorf("decode merge body: %v", err)
		}
		s.mergeBody = append(s.mergeBody, body)
		if s.mergeRes != 0 {
			w.WriteHeader(s.mergeRes)
			_, _ = w.Write([]byte(`{"message":"Head branch was modified. Review and try the merge again."}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"merged": true})
	case r.URL.Path == prPath+"/files" && r.Method == http.MethodGet:
		s.gateCalls = append(s.gateCalls, r.URL.Path)
		_, _ = w.Write([]byte(`[]`))
	case len(r.URL.Path) > len("/check-runs") && r.URL.Path[len(r.URL.Path)-len("/check-runs"):] == "/check-runs":
		_ = json.NewEncoder(w).Encode(github.CheckRunsResponse{
			TotalCount: 1,
			CheckRuns:  []github.CheckRun{{Name: "test", Status: "completed", Conclusion: "success"}},
		})
	default:
		w.WriteHeader(http.StatusOK)
	}
}

func (s *headMovedServer) snapshot() (mergeCalls int, bodies []map[string]string, gateCalls []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mergeCalls, append([]map[string]string(nil), s.mergeBody...), append([]string(nil), s.gateCalls...)
}

// newHeadMovedController builds a controller wired like production: the
// studio-sdk client plus the in-tree client as StepLogClient (which carries
// the head-pinned merge).
func newHeadMovedController(t *testing.T, s *headMovedServer, env Environment, mgr *approval.Manager) *Controller {
	t.Helper()
	cfg := DefaultConfig()
	cfg.Environment = env
	sdk := github.NewClientWithBaseURL(testutil.FakeGitHubToken, s.srv.URL)
	inTree := ghadapter.NewClientWithBaseURL(testutil.FakeGitHubToken, s.srv.URL)
	return NewController(cfg, sdk, mgr, "owner", "repo", WithStepLogClient(inTree))
}

func putPR(c *Controller, pr *PRState) {
	c.mu.Lock()
	c.activePRs[pr.PRNumber] = pr
	c.mu.Unlock()
}

func headMovedPR(number int, stage PRStage, head string) *PRState {
	return &PRState{
		PRNumber:     number,
		PRURL:        fmt.Sprintf("https://github.com/owner/repo/pull/%d", number),
		IssueNumber:  number + 1000,
		BranchName:   "pilot/GH-1",
		HeadSHA:      head,
		Stage:        stage,
		CIStatus:     CISuccess,
		CreatedAt:    time.Now(),
		TargetBranch: "main",
	}
}

func withApproval(pr *PRState) *PRState {
	pr.ApprovalRequestID = "req-old"
	pr.ApprovalDecision = string(approval.DecisionApproved)
	pr.ApprovalDecisionBy = "founder"
	pr.ApprovalRequestedAt = time.Now().Add(-5 * time.Minute)
	return pr
}

func assertBackToWaitingCI(t *testing.T, c *Controller, number int, wantHead string) *PRState {
	t.Helper()
	pr, ok := c.GetPRState(number)
	if !ok {
		t.Fatal("PR state missing after ProcessPR")
	}
	if pr.Stage != StageWaitingCI {
		t.Errorf("Stage = %s, want %s", pr.Stage, StageWaitingCI)
	}
	if pr.HeadSHA != wantHead {
		t.Errorf("HeadSHA = %q, want %q", pr.HeadSHA, wantHead)
	}
	if pr.CIStatus != CIPending {
		t.Errorf("CIStatus = %s, want %s (the green CI was for the old head)", pr.CIStatus, CIPending)
	}
	if time.Since(pr.CIWaitStartedAt) > time.Minute {
		t.Errorf("CIWaitStartedAt = %v, want reset to now", pr.CIWaitStartedAt)
	}
	return pr
}

func assertApprovalReset(t *testing.T, pr *PRState) {
	t.Helper()
	if pr.ApprovalRequestID != "" || pr.ApprovalDecision != "" || pr.ApprovalDecisionBy != "" || !pr.ApprovalRequestedAt.IsZero() {
		t.Errorf("approval state not reset: request=%q decision=%q by=%q requested_at=%v",
			pr.ApprovalRequestID, pr.ApprovalDecision, pr.ApprovalDecisionBy, pr.ApprovalRequestedAt)
	}
}

// Merging, the head moved after the CI pass: no merge, back to waiting_ci
// with the new head, and the approval of the old head is gone.
func TestHeadMoved_Merging_HeadDiffers_BackToWaitingCI(t *testing.T) {
	s := newHeadMovedServer(t, 101, "new101")
	c := newHeadMovedController(t, s, EnvDev, nil)
	putPR(c, withApproval(headMovedPR(101, StageMerging, "old101")))

	if err := c.ProcessPR(context.Background(), 101, nil); err != nil {
		t.Fatalf("ProcessPR: %v", err)
	}

	if n, _, _ := s.snapshot(); n != 0 {
		t.Errorf("merge PUT sent %d times, want 0 — the new head has no CI pass", n)
	}
	pr := assertBackToWaitingCI(t, c, 101, "new101")
	assertApprovalReset(t, pr)
	if pr.MergeAttempts != 0 {
		t.Errorf("MergeAttempts = %d, want 0", pr.MergeAttempts)
	}
}

// Merging, a draft PR whose head moved: the head check runs before the draft
// hold, so the PR still leaves the merge stage.
func TestHeadMoved_Merging_DraftAndHeadDiffers_BackToWaitingCI(t *testing.T) {
	s := newHeadMovedServer(t, 102, "new102")
	s.draft = true
	c := newHeadMovedController(t, s, EnvDev, nil)
	putPR(c, headMovedPR(102, StageMerging, "old102"))

	if err := c.ProcessPR(context.Background(), 102, nil); err != nil {
		t.Fatalf("ProcessPR: %v", err)
	}

	if n, _, _ := s.snapshot(); n != 0 {
		t.Errorf("merge PUT sent %d times, want 0", n)
	}
	assertBackToWaitingCI(t, c, 102, "new102")
}

// ci_passed, the head moved: back to waiting_ci before any gate runs.
func TestHeadMoved_CIPassed_HeadDiffers_NoGateRuns(t *testing.T) {
	s := newHeadMovedServer(t, 103, "new103")
	c := newHeadMovedController(t, s, EnvDev, nil)
	putPR(c, headMovedPR(103, StageCIPassed, "old103"))

	if err := c.ProcessPR(context.Background(), 103, nil); err != nil {
		t.Fatalf("ProcessPR: %v", err)
	}

	n, _, gates := s.snapshot()
	if n != 0 {
		t.Errorf("merge PUT sent %d times, want 0", n)
	}
	if len(gates) != 0 {
		t.Errorf("gate calls = %v, want none — the gates must not run for a stale head", gates)
	}
	assertBackToWaitingCI(t, c, 103, "new103")
}

// awaiting_approval with a recorded approval, the head moved: the approval
// does not release the new head.
func TestHeadMoved_AwaitApproval_ApprovedHeadDiffers_NoMerge(t *testing.T) {
	s := newHeadMovedServer(t, 104, "new104")
	c := newHeadMovedController(t, s, EnvProd, approval.NewManager(nil))
	putPR(c, withApproval(headMovedPR(104, StageAwaitApproval, "old104")))

	if err := c.ProcessPR(context.Background(), 104, nil); err != nil {
		t.Fatalf("ProcessPR: %v", err)
	}

	if n, _, _ := s.snapshot(); n != 0 {
		t.Errorf("merge PUT sent %d times, want 0", n)
	}
	pr := assertBackToWaitingCI(t, c, 104, "new104")
	assertApprovalReset(t, pr)
}

// Merging, the head did not move: the merge runs as before and names the
// stored commit as sha, so GitHub merges exactly the commit whose CI passed.
func TestHeadMoved_Merging_HeadSame_MergesWithSHA(t *testing.T) {
	s := newHeadMovedServer(t, 105, "sha105")
	c := newHeadMovedController(t, s, EnvDev, nil)
	putPR(c, headMovedPR(105, StageMerging, "sha105"))

	if err := c.ProcessPR(context.Background(), 105, nil); err != nil {
		t.Fatalf("ProcessPR: %v", err)
	}

	n, bodies, _ := s.snapshot()
	if n != 1 {
		t.Fatalf("merge PUT sent %d times, want 1", n)
	}
	if got := bodies[0]["sha"]; got != "sha105" {
		t.Errorf("merge body sha = %q, want %q (body %v)", got, "sha105", bodies[0])
	}
	pr, _ := c.GetPRState(105)
	if pr.Stage != StageMerged {
		t.Errorf("Stage = %s, want %s", pr.Stage, StageMerged)
	}
}

// Merging, the fetch of the PR fails: today's fail-open behaviour stays — the
// merge runs with the stored commit.
func TestHeadMoved_Merging_FetchFails_MergesAsToday(t *testing.T) {
	s := newHeadMovedServer(t, 106, "unused")
	s.prStatus = http.StatusNotFound
	c := newHeadMovedController(t, s, EnvDev, nil)
	putPR(c, headMovedPR(106, StageMerging, "sha106"))

	if err := c.ProcessPR(context.Background(), 106, nil); err != nil {
		t.Fatalf("ProcessPR: %v", err)
	}

	n, bodies, _ := s.snapshot()
	if n != 1 {
		t.Fatalf("merge PUT sent %d times, want 1 (fail-open)", n)
	}
	if got := bodies[0]["sha"]; got != "sha106" {
		t.Errorf("merge body sha = %q, want %q", got, "sha106")
	}
	pr, _ := c.GetPRState(106)
	if pr.Stage != StageMerged {
		t.Errorf("Stage = %s, want %s", pr.Stage, StageMerged)
	}
	if pr.HeadSHA != "sha106" {
		t.Errorf("HeadSHA = %q, want %q", pr.HeadSHA, "sha106")
	}
}

// Merging, GitHub answers 409 (the head moved between the check and the
// merge) and then reports a new head: back to waiting_ci with the new head,
// no merge attempt counted, no failure.
func TestHeadMoved_Merging_409ThenNewHead_BackToWaitingCI(t *testing.T) {
	s := newHeadMovedServer(t, 107, "sha107", "new107")
	s.mergeRes = http.StatusConflict
	c := newHeadMovedController(t, s, EnvDev, nil)
	putPR(c, withApproval(headMovedPR(107, StageMerging, "sha107")))

	if err := c.ProcessPR(context.Background(), 107, nil); err != nil {
		t.Fatalf("ProcessPR: %v", err)
	}

	if n, _, _ := s.snapshot(); n != 1 {
		t.Errorf("merge PUT sent %d times, want 1", n)
	}
	pr := assertBackToWaitingCI(t, c, 107, "new107")
	assertApprovalReset(t, pr)
	if pr.MergeAttempts != 0 {
		t.Errorf("MergeAttempts = %d, want 0 — a refused merge for a moved head is not an attempt", pr.MergeAttempts)
	}
	if pr.Error != "" {
		t.Errorf("Error = %q, want empty", pr.Error)
	}
}

// Merging, GitHub answers 409 but the fetch after it still reports the stored
// commit: back to waiting_ci with the stored commit, not a failure.
func TestHeadMoved_Merging_409SameHead_BackToWaitingCIWithStoredHead(t *testing.T) {
	s := newHeadMovedServer(t, 108, "sha108")
	s.mergeRes = http.StatusConflict
	c := newHeadMovedController(t, s, EnvDev, nil)
	putPR(c, headMovedPR(108, StageMerging, "sha108"))

	if err := c.ProcessPR(context.Background(), 108, nil); err != nil {
		t.Fatalf("ProcessPR: %v", err)
	}

	pr := assertBackToWaitingCI(t, c, 108, "sha108")
	if pr.MergeAttempts != 0 {
		t.Errorf("MergeAttempts = %d, want 0", pr.MergeAttempts)
	}
}
