package autopilot

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	ghadapter "github.com/qf-studio/pilot/internal/adapters/github"
	"github.com/qf-studio/pilot/internal/alerts"
	"github.com/qf-studio/pilot/internal/testutil"
	github "github.com/qf-studio/studio-sdk/sdk/integrations/github"
)

const (
	reviewWaitPR   = 73
	reviewWaitHead = "sha73"
)

// reviewWaitAnswers is what the fake GitHub of the GH-7328 tests says about
// PR 73. The zero value is an open PR with green CI whose merge works.
type reviewWaitAnswers struct {
	mergeStatus   int    // status of the merge PUT (0 = 200)
	decision      string // reviewDecision ("" = null)
	queryFails    bool   // GraphQL answers 500
	ciFails       bool   // check-runs answers 500
	conflict      bool   // the PR is dirty
	commentsFail  bool   // the comment list answers 500
	mergeableNull bool   // GitHub still computes the mergeability
	mergeFinds    bool   // the PR becomes dirty at the merge PUT, not before it
}

type reviewWaitServer struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	answers   reviewWaitAnswers
	mergeSHAs []string
	queries   int
	updates   int
	comments  []string
}

func newReviewWaitServer(t *testing.T, answers reviewWaitAnswers) *reviewWaitServer {
	t.Helper()
	s := &reviewWaitServer{t: t, answers: answers}
	s.srv = httptest.NewServer(http.HandlerFunc(s.handle))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *reviewWaitServer) handle(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fail := func(status int) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"message":"refused"}`))
	}
	switch {
	case r.URL.Path == "/graphql":
		s.queries++
		if s.answers.queryFails {
			fail(http.StatusInternalServerError)
			return
		}
		var decision any
		if s.answers.decision != "" {
			decision = s.answers.decision
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{
			"repository": map[string]any{"pullRequest": map[string]any{"reviewDecision": decision}},
		}})
	case r.URL.Path == "/repos/owner/repo/pulls/73" && r.Method == http.MethodGet:
		pr := github.PullRequest{
			Number: reviewWaitPR,
			State:  "open",
			Head:   github.PRRef{Ref: "pilot/GH-1", SHA: reviewWaitHead},
			Base:   github.PRRef{Ref: "main"},
		}
		if !s.answers.mergeableNull {
			mergeable := !s.answers.conflict
			pr.Mergeable = &mergeable
			pr.MergeableState = "blocked"
			if s.answers.conflict {
				pr.MergeableState = "dirty"
			}
		}
		_ = json.NewEncoder(w).Encode(pr)
	case r.URL.Path == "/repos/owner/repo/pulls/73/merge":
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			s.t.Errorf("decode merge body: %v", err)
		}
		s.mergeSHAs = append(s.mergeSHAs, body["sha"])
		if s.answers.mergeFinds {
			s.answers.conflict = true
		}
		if s.answers.mergeStatus != 0 {
			fail(s.answers.mergeStatus)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"merged": true})
	case r.URL.Path == "/repos/owner/repo/pulls/73/update-branch":
		s.updates++
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{}`))
	case r.URL.Path == "/repos/owner/repo/pulls/73/reviews":
		_, _ = w.Write([]byte(`[]`))
	case r.URL.Path == "/repos/owner/repo/issues/73/comments" && r.Method == http.MethodPost:
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			s.t.Errorf("decode comment body: %v", err)
		}
		s.comments = append(s.comments, body["body"])
		_, _ = w.Write([]byte(`{"id":1}`))
	case r.URL.Path == "/repos/owner/repo/issues/73/comments":
		if s.answers.commentsFail {
			fail(http.StatusInternalServerError)
			return
		}
		list := []map[string]any{}
		for i, body := range s.comments {
			list = append(list, map[string]any{"id": i + 1, "body": body})
		}
		_ = json.NewEncoder(w).Encode(list)
	case r.URL.Path == "/repos/owner/repo/issues/1073":
		_, _ = w.Write([]byte(`{"number":1073,"state":"open"}`))
	case strings.HasSuffix(r.URL.Path, "/check-runs"):
		if s.answers.ciFails {
			fail(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(github.CheckRunsResponse{
			TotalCount: 1,
			CheckRuns:  []github.CheckRun{{Name: "test", Status: "completed", Conclusion: "success"}},
		})
	default:
		w.WriteHeader(http.StatusOK)
	}
}

func (s *reviewWaitServer) set(change func(*reviewWaitAnswers)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change(&s.answers)
}

func (s *reviewWaitServer) counts() (merges, queries, updates, waitComments int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, body := range s.comments {
		if strings.Contains(body, reviewWaitCommentMarker) {
			waitComments++
		}
	}
	return len(s.mergeSHAs), s.queries, s.updates, waitComments
}

// reviewWaitRun is a controller, wired like production, with PR 73 in the
// merge stage and a clock that the test moves.
type reviewWaitRun struct {
	t   *testing.T
	c   *Controller
	now time.Time
}

func newReviewWaitRun(t *testing.T, s *reviewWaitServer) *reviewWaitRun {
	t.Helper()
	cfg := DefaultConfig()
	cfg.Environment = EnvDev
	sdk := github.NewClientWithBaseURL(testutil.FakeGitHubToken, s.srv.URL)
	inTree := ghadapter.NewClientWithBaseURL(testutil.FakeGitHubToken, s.srv.URL)
	run := &reviewWaitRun{t: t, now: time.Now()}
	run.c = NewController(cfg, sdk, nil, "owner", "repo", WithStepLogClient(inTree))
	run.c.ciPollClock = func() time.Time { return run.now }
	putPR(run.c, headMovedPR(reviewWaitPR, StageMerging, reviewWaitHead))
	return run
}

// tick runs one pass and returns the error of the handler and the state after it.
func (run *reviewWaitRun) tick() (*PRState, error) {
	run.t.Helper()
	err := run.c.ProcessPR(context.Background(), reviewWaitPR, nil)
	pr, ok := run.c.GetPRState(reviewWaitPR)
	if !ok {
		run.t.Fatal("PR state missing after ProcessPR")
	}
	return pr, err
}

// change edits the live state of the PR between two ticks.
func (run *reviewWaitRun) change(edit func(*PRState)) {
	run.c.mu.Lock()
	pr := run.c.activePRs[reviewWaitPR]
	run.c.mu.Unlock()
	pr.mu.Lock()
	defer pr.mu.Unlock()
	edit(pr)
}

// assertHeld checks that a tick held the PR: no error, no strike, no attempt.
func (run *reviewWaitRun) assertHeld(pr *PRState, err error, wantAttempts int) {
	run.t.Helper()
	if err != nil {
		run.t.Fatalf("ProcessPR = %v, want nil during the review wait", err)
	}
	if pr.Stage != StageMerging || !pr.ReviewWait {
		run.t.Fatalf("Stage = %s, ReviewWait = %v, want %s in the review wait", pr.Stage, pr.ReviewWait, StageMerging)
	}
	if pr.MergeAttempts != wantAttempts {
		run.t.Fatalf("MergeAttempts = %d, want %d", pr.MergeAttempts, wantAttempts)
	}
	if n := run.c.GetPRFailures(reviewWaitPR); n != 0 {
		run.t.Fatalf("circuit-breaker strikes = %d, want 0", n)
	}
}

func TestHandleMerging_ReviewWait(t *testing.T) {
	const before = 2 // merge attempts used before the first tick
	refused := http.StatusMethodNotAllowed
	tests := []struct {
		name        string
		answers     reviewWaitAnswers
		wantHeld    bool
		wantQueries int // after the first tick
	}{
		{"review required holds", reviewWaitAnswers{mergeStatus: refused, decision: "REVIEW_REQUIRED"}, true, 1},
		{"changes requested holds", reviewWaitAnswers{mergeStatus: refused, decision: "CHANGES_REQUESTED"}, true, 1},
		{"no decision counts", reviewWaitAnswers{mergeStatus: refused}, false, 1},
		{"approved counts", reviewWaitAnswers{mergeStatus: refused, decision: "APPROVED"}, false, 1},
		{"failed query counts", reviewWaitAnswers{mergeStatus: refused, queryFails: true}, false, 1},
		{"502 counts", reviewWaitAnswers{mergeStatus: http.StatusBadGateway, decision: "REVIEW_REQUIRED"}, false, 0},
		{"403 counts", reviewWaitAnswers{mergeStatus: http.StatusForbidden, decision: "REVIEW_REQUIRED"}, false, 0},
		{"failed CI read counts", reviewWaitAnswers{ciFails: true, decision: "REVIEW_REQUIRED"}, false, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newReviewWaitServer(t, tt.answers)
			run := newReviewWaitRun(t, s)
			run.change(func(pr *PRState) { pr.MergeAttempts = before })

			pr, err := run.tick()
			if _, queries, _, _ := s.counts(); queries != tt.wantQueries {
				t.Errorf("reviewDecision queries = %d, want %d", queries, tt.wantQueries)
			}
			if tt.wantHeld {
				run.assertHeld(pr, err, before)
				for range 2 {
					pr, err = run.tick()
					run.assertHeld(pr, err, before)
				}
				if merges, _, _, comments := s.counts(); merges != 1 || comments != 1 {
					t.Errorf("after three ticks: %d merge requests and %d comments, want 1 and 1", merges, comments)
				}
				return
			}
			if err == nil {
				t.Error("ProcessPR = nil, want the merge error")
			}
			if pr.Stage != StageMerging || pr.ReviewWait || pr.MergeAttempts != before+1 {
				t.Errorf("Stage = %s, ReviewWait = %v, MergeAttempts = %d, want %s, false, %d",
					pr.Stage, pr.ReviewWait, pr.MergeAttempts, StageMerging, before+1)
			}
			if n := run.c.GetPRFailures(reviewWaitPR); n != 1 {
				t.Errorf("circuit-breaker strikes = %d, want 1", n)
			}
			if _, _, _, comments := s.counts(); comments != 0 {
				t.Errorf("review-wait comments = %d, want 0", comments)
			}
		})
	}

	t.Run("no review reason at the cap fails", func(t *testing.T) {
		s := newReviewWaitServer(t, reviewWaitAnswers{mergeStatus: refused, decision: "APPROVED"})
		run := newReviewWaitRun(t, s)
		run.change(func(pr *PRState) { pr.MergeAttempts = run.c.config.MaxMergeAttempts - 1 })
		if pr, _ := run.tick(); pr.Stage != StageFailed {
			t.Errorf("Stage = %s, want %s", pr.Stage, StageFailed)
		}
	})
}

// A failed query during the wait holds the merge, and the comment is posted
// once: not while the list cannot be read, and not again after a restart.
func TestHandleMerging_ReviewWait_CommentAndFailedQuery(t *testing.T) {
	s := newReviewWaitServer(t, reviewWaitAnswers{
		mergeStatus: http.StatusMethodNotAllowed, decision: "REVIEW_REQUIRED", commentsFail: true,
	})
	run := newReviewWaitRun(t, s)
	pr, err := run.tick()
	run.assertHeld(pr, err, 0)
	if _, _, _, comments := s.counts(); comments != 0 {
		t.Fatalf("comments = %d while the list cannot be read, want 0", comments)
	}

	s.set(func(a *reviewWaitAnswers) { a.commentsFail = false; a.queryFails = true })
	pr, err = run.tick()
	run.assertHeld(pr, err, 0)

	s.set(func(a *reviewWaitAnswers) { a.queryFails = false })
	restarted := newReviewWaitRun(t, s)
	pr, err = restarted.tick()
	restarted.assertHeld(pr, err, 0)
	if merges, _, _, comments := s.counts(); merges != 2 || comments != 1 {
		t.Errorf("%d merge requests and %d comments, want 2 (one per process) and 1", merges, comments)
	}
}

func TestHandleMerging_ReviewWait_MergesAfterApproval(t *testing.T) {
	s := newReviewWaitServer(t, reviewWaitAnswers{mergeStatus: http.StatusMethodNotAllowed, decision: "REVIEW_REQUIRED"})
	run := newReviewWaitRun(t, s)
	for range run.c.config.MaxMergeAttempts + 3 {
		pr, err := run.tick()
		run.assertHeld(pr, err, 0)
	}

	s.set(func(a *reviewWaitAnswers) { a.mergeStatus = 0; a.decision = "APPROVED" })
	pr, err := run.tick()
	if err != nil {
		t.Fatalf("ProcessPR after the approval = %v", err)
	}
	if pr.Stage != StageMerged || pr.ReviewWait {
		t.Errorf("Stage = %s, ReviewWait = %v, want %s, false", pr.Stage, pr.ReviewWait, StageMerged)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.mergeSHAs) != 2 || s.mergeSHAs[1] != reviewWaitHead {
		t.Errorf("merge requests with sha %v, want the refused one and one for %s", s.mergeSHAs, reviewWaitHead)
	}
}

func TestHandleMerging_ReviewWait_Conflict(t *testing.T) {
	waiting := reviewWaitAnswers{mergeStatus: http.StatusMethodNotAllowed, decision: "REVIEW_REQUIRED"}
	// backToMerging is the green CI run after a repair.
	backToMerging := func(pr *PRState) {
		pr.Stage = StageMerging
		pr.HeadSHA = reviewWaitHead
	}

	t.Run("good repairs do not use up the cap", func(t *testing.T) {
		s := newReviewWaitServer(t, waiting)
		run := newReviewWaitRun(t, s)
		repairs := run.c.config.MaxRebaseAttempts + 2
		for i := range repairs {
			pr, err := run.tick()
			run.assertHeld(pr, err, 0)
			if pr.RebaseAttempts != 0 {
				t.Fatalf("RebaseAttempts = %d in the wait with no conflict, want 0", pr.RebaseAttempts)
			}

			s.set(func(a *reviewWaitAnswers) { a.conflict = true })
			pr, err = run.tick()
			if err != nil {
				t.Fatalf("ProcessPR with a conflict = %v", err)
			}
			if pr.Stage != StageWaitingCI || pr.ReviewWait {
				t.Fatalf("repair %d: Stage = %s, ReviewWait = %v, want %s, false", i+1, pr.Stage, pr.ReviewWait, StageWaitingCI)
			}
			if merges, _, updates, _ := s.counts(); updates != i+1 || merges != i+1 {
				t.Fatalf("repair %d: %d branch updates and %d merge requests, want %d and %d", i+1, updates, merges, i+1, i+1)
			}
			s.set(func(a *reviewWaitAnswers) { a.conflict = false })
			run.change(backToMerging)
		}
	})

	t.Run("mergeability not known does not reset the cap", func(t *testing.T) {
		answers := waiting
		answers.mergeableNull = true
		s := newReviewWaitServer(t, answers)
		run := newReviewWaitRun(t, s)
		run.change(func(pr *PRState) { pr.RebaseAttempts = 1 })
		pr, err := run.tick()
		run.assertHeld(pr, err, 0)
		if pr.RebaseAttempts != 1 {
			t.Errorf("RebaseAttempts = %d, want 1 while GitHub computes the mergeability", pr.RebaseAttempts)
		}
		s.set(func(a *reviewWaitAnswers) { a.mergeableNull = false })
		if pr, _ = run.tick(); pr.RebaseAttempts != 0 {
			t.Errorf("RebaseAttempts = %d, want 0 after GitHub found no conflict", pr.RebaseAttempts)
		}
	})

	t.Run("repairs that fail one after the other end at the cap", func(t *testing.T) {
		s := newReviewWaitServer(t, waiting)
		run := newReviewWaitRun(t, s)
		pr, err := run.tick()
		run.assertHeld(pr, err, 0)

		s.set(func(a *reviewWaitAnswers) { a.conflict = true })
		for range run.c.config.MaxRebaseAttempts {
			if pr.Stage == StageFailed {
				t.Fatal("PR failed before the cap")
			}
			run.change(backToMerging)
			if pr, err = run.tick(); err != nil {
				t.Fatalf("ProcessPR with a conflict = %v", err)
			}
		}
		if pr.Stage != StageFailed {
			t.Errorf("Stage = %s after %d repairs that did not help, want %s", pr.Stage, pr.RebaseAttempts, StageFailed)
		}
	})
}

func TestHandleMerging_ReviewWait_TriesAgain(t *testing.T) {
	s := newReviewWaitServer(t, reviewWaitAnswers{mergeStatus: http.StatusMethodNotAllowed, decision: "REVIEW_REQUIRED"})
	run := newReviewWaitRun(t, s)
	pr, err := run.tick()
	run.assertHeld(pr, err, 0)

	// A refused try costs no attempt, posts no second comment and starts the
	// next 30 minutes.
	run.now = run.now.Add(30 * time.Minute)
	for range 2 {
		pr, err = run.tick()
		run.assertHeld(pr, err, 0)
	}
	if merges, _, _, comments := s.counts(); merges != 2 || comments != 1 {
		t.Fatalf("%d merge requests and %d comments after a refused try, want 2 and 1", merges, comments)
	}

	s.set(func(a *reviewWaitAnswers) { a.mergeStatus = 0 })
	run.now = run.now.Add(29 * time.Minute)
	pr, err = run.tick()
	run.assertHeld(pr, err, 0)

	run.now = run.now.Add(time.Minute)
	if pr, err = run.tick(); err != nil || pr.Stage != StageMerged {
		t.Errorf("after 30 minutes: Stage = %s, err = %v, want %s", pr.Stage, err, StageMerged)
	}
}

// The base moves between the read of the PR and the due try: the check before
// the try sees no conflict, only the read after the refusal does.
//
// mutation pin: a due try refused with 405 whose re-read PR has a conflict keeps the counted merge attempt -> this test fails
func TestHandleMerging_ReviewWait_DueTryFindsConflict(t *testing.T) {
	const before = 2 // merge attempts used before the first tick
	s := newReviewWaitServer(t, reviewWaitAnswers{mergeStatus: http.StatusMethodNotAllowed, decision: "REVIEW_REQUIRED"})
	run := newReviewWaitRun(t, s)
	run.change(func(pr *PRState) { pr.MergeAttempts = before })
	pr, err := run.tick()
	run.assertHeld(pr, err, before)

	s.set(func(a *reviewWaitAnswers) { a.mergeFinds = true })
	run.now = run.now.Add(reviewWaitRetryInterval)
	pr, err = run.tick()
	if err != nil {
		t.Fatalf("ProcessPR with a conflict found by the try = %v", err)
	}
	if merges, _, updates, _ := s.counts(); merges != 2 || updates != 1 {
		t.Fatalf("%d merge requests and %d branch updates, want 2 (the due try ran) and 1", merges, updates)
	}
	if pr.MergeAttempts != before {
		t.Errorf("MergeAttempts = %d, want %d: a refused try costs no attempt", pr.MergeAttempts, before)
	}
	if pr.Stage != StageWaitingCI || pr.ReviewWait {
		t.Errorf("Stage = %s, ReviewWait = %v, want %s, false", pr.Stage, pr.ReviewWait, StageWaitingCI)
	}
}

// A failed query holds the merge also when a try is due: with GraphQL and the
// merge both down, the wait costs no attempt and no strike. The due try runs at
// the next tick whose query works.
func TestHandleMerging_ReviewWait_FailedQueryHoldsDueTry(t *testing.T) {
	s := newReviewWaitServer(t, reviewWaitAnswers{mergeStatus: http.StatusMethodNotAllowed, decision: "REVIEW_REQUIRED"})
	run := newReviewWaitRun(t, s)
	pr, err := run.tick()
	run.assertHeld(pr, err, 0)

	s.set(func(a *reviewWaitAnswers) { a.queryFails = true; a.mergeStatus = http.StatusBadGateway })
	for range 3 {
		run.now = run.now.Add(31 * time.Minute)
		pr, err = run.tick()
		run.assertHeld(pr, err, 0)
	}
	if merges, _, _, _ := s.counts(); merges != 1 {
		t.Fatalf("merge requests = %d while the query fails, want only the first one", merges)
	}

	s.set(func(a *reviewWaitAnswers) { a.queryFails = false; a.mergeStatus = 0 })
	if pr, err = run.tick(); err != nil || pr.Stage != StageMerged {
		t.Errorf("after the outage: Stage = %s, err = %v, want %s", pr.Stage, err, StageMerged)
	}
}

func TestHandleMerging_ReviewWait_NoQueryBeforeFirstMerge(t *testing.T) {
	s := newReviewWaitServer(t, reviewWaitAnswers{decision: "REVIEW_REQUIRED"})
	run := newReviewWaitRun(t, s)
	pr, err := run.tick()
	if err != nil || pr.Stage != StageMerged {
		t.Errorf("Stage = %s, err = %v, want %s", pr.Stage, err, StageMerged)
	}
	if _, queries, _, _ := s.counts(); queries != 0 {
		t.Errorf("reviewDecision queries = %d before the first merge, want 0", queries)
	}
}

func TestMetricsAlerter_ReviewWait(t *testing.T) {
	config := &alerts.AlertConfig{
		Enabled:  true,
		Channels: []alerts.ChannelConfig{{Name: "capture", Type: "webhook", Enabled: true}},
		Rules: []alerts.AlertRule{
			{Name: "autopilot_deadlock", Type: alerts.AlertTypeDeadlock, Enabled: true, Severity: alerts.SeverityCritical},
		},
	}
	capture := alertCapture{alerts: make(chan *alerts.Alert, 4)}
	dispatcher := alerts.NewDispatcher(config)
	dispatcher.RegisterChannel(capture)
	engine := alerts.NewEngine(config, alerts.WithDispatcher(dispatcher))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := engine.Start(ctx); err != nil {
		t.Fatal(err)
	}

	controller := &Controller{
		owner:  "test",
		repo:   "repo",
		config: &Config{},
		log:    slog.Default(),
		activePRs: map[int]*PRState{
			7: {PRNumber: 7, Stage: StageMerging, ReviewWait: true},
			8: {PRNumber: 8, Stage: StageMerging, ReviewWait: true},
		},
		lastProgressAt: time.Now().Add(-2 * time.Hour),
	}
	ma := NewMetricsAlerter(controller, engine)
	ma.SetMetricsSource(fleetSnapshot{activePRs: 3})

	ma.evaluate() // only waiting PRs for two hours: must not fire
	if controller.IsDeadlockAlertSent() {
		t.Error("deadlock alert marked sent with only PRs in the review wait")
	}
	if idle := time.Since(controller.GetLastProgressAt()); idle > time.Minute {
		t.Errorf("progress clock is %s old, want it restarted", idle)
	}

	// PR 9 stalls beside them. Events and dispatches are handled in order, so
	// an alert of the first tick would arrive before this one.
	controller.mu.Lock()
	controller.activePRs[9] = &PRState{PRNumber: 9, Stage: StageMerging}
	controller.lastProgressAt = time.Now().Add(-3 * time.Hour)
	controller.mu.Unlock()
	ma.evaluate()

	select {
	case a := <-capture.alerts:
		if !strings.Contains(a.Message, "PR #9") || !strings.Contains(a.Message, "180 minutes") {
			t.Errorf("first deadlock alert is not the stall of PR #9: %q", a.Message)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no deadlock alert for the stuck PR beside the waiting ones")
	}
}

// assertTextNames finds the text that pattern matches in a file and checks that
// it has every wanted phrase, whatever the line breaks.
func assertTextNames(t *testing.T, file, pattern string, want ...string) {
	t.Helper()
	src, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("read %s: %v", file, err)
	}
	m := regexp.MustCompile(pattern).Find(src)
	if m == nil {
		t.Fatalf("no text matches %q in %s", pattern, file)
	}
	text := strings.Join(strings.Fields(strings.ReplaceAll(string(m), "//", " ")), " ")
	for _, phrase := range want {
		if !strings.Contains(text, phrase) {
			t.Errorf("%s: text does not say %q:\n%s", file, phrase, m)
		}
	}
}

// mutation pin: the MaxRebaseAttempts comment gives a cap for the whole life of the PR, with no word of the reset in the review wait -> this test fails
func TestMaxRebaseAttemptsComment_NamesTheReviewWaitReset(t *testing.T) {
	assertTextNames(t, "types.go", `(?s)// MaxRebaseAttempts is the hard cap.*?MaxRebaseAttempts int`,
		"restarts at 0 while the PR waits for a review with no conflict", "Default: 3.")
}

// mutation pin: the user documentation of max_rebase_attempts (the knob or the table row) has no word of the reset in the review wait -> this test fails
func TestMaxRebaseAttemptsDocs_NameTheReviewWaitReset(t *testing.T) {
	const page = "../../docs/content/concepts/execution-pipeline.mdx"
	for name, pattern := range map[string]string{
		"knob":      `(?s)\*\*Knobs\*\*: .orchestrator\.autopilot\.max_rebase_attempts.*?\n\n`,
		"table row": `(?m)^\| .orchestrator\.autopilot\.max_rebase_attempts.*$`,
	} {
		t.Run(name, func(t *testing.T) {
			assertTextNames(t, page, pattern,
				"count restarts", "while the PR waits for a required review with no conflict", "default 3")
		})
	}
}

// mutation pin: the ResetProgressClock comment names only the case of no active PRs -> this test fails
func TestResetProgressClockComment_NamesTheReviewWait(t *testing.T) {
	assertTextNames(t, "controller.go", `(?s)// ResetProgressClock restarts.*?func \(c \*Controller\) ResetProgressClock`,
		"no PRs are active (GH-5448)", "every active PR waits for a review (GH-7328)")
}
