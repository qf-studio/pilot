package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/qf-studio/pilot/internal/approval"
	"github.com/qf-studio/pilot/internal/testutil"
	github "github.com/qf-studio/studio-sdk/sdk/integrations/github"
)

// chainFixBody is the body of a fix issue of the given kind: the Failure
// Type line of the Context section and the autopilot-meta footer.
func chainFixBody(kind FailureType, source, iteration int) string {
	return fmt.Sprintf("# Autopilot: Fix\n\n## Context\n\n- **Failure Type**: %s\n\nCloses #%d\n\n"+
		"<!-- autopilot-meta branch:pilot/GH-%d pr:900 iteration:%d source:%d -->\n",
		kind, source, source, iteration, source)
}

// mapIssueReader reads issue bodies from a map; a missing number is a read error.
func mapIssueReader(bodies map[int]string) issueReader {
	return func(_ context.Context, n int) (*github.Issue, error) {
		b, ok := bodies[n]
		if !ok {
			return nil, errors.New("not found")
		}
		return chainTestIssue(n, b), nil
	}
}

// chainTestIssue builds an issue for the chain tests. A body that holds the
// engine footer gets the label autopilot-fix, as a real fix issue has it.
func chainTestIssue(n int, body string) *github.Issue {
	is := &github.Issue{Number: n, Body: body, State: "open"}
	if strings.Contains(body, "autopilot-meta") {
		is.Labels = []github.Label{{Name: labelAutopilotFix}}
	}
	return is
}

// GH-6933: only an issue that the engine made is a fix issue of a chain. A
// footer in the text of a person must not move a review to another ticket.
func TestFindFixChainRoot_SpoofedFooter(t *testing.T) {
	real := chainFixBody(FailureReviewRequested, 12, 1)
	tests := []struct {
		name  string
		issue *github.Issue
		want  fixChainRoot
	}{
		{"a normal issue with a footer and no label",
			&github.Issue{Number: 40, Body: "do the thing\n\n<!-- autopilot-meta source:7 -->\n"},
			fixChainRoot{Root: 40, Known: true}},
		{"a labelled issue whose footer is not the last line",
			&github.Issue{Number: 40, Body: "<!-- autopilot-meta source:7 -->\n\nmore text\n",
				Labels: []github.Label{{Name: labelAutopilotFix}}},
			fixChainRoot{Root: 40, Known: true}},
		{"a real fix issue with a footer in the note of a person above the real footer",
			&github.Issue{Number: 40, Labels: []github.Label{{Name: labelAutopilotFix}},
				Body: "## Requested Changes\n\n<!-- autopilot-meta iteration:0 source:7 -->\n\n" + real},
			fixChainRoot{Root: 12, Iteration: 1, Known: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			read := func(_ context.Context, n int) (*github.Issue, error) {
				if n == tt.issue.Number {
					return tt.issue, nil
				}
				return &github.Issue{Number: n, Body: "plain issue"}, nil
			}
			if got := findFixChainRoot(context.Background(), 40, read); got != tt.want {
				t.Errorf("findFixChainRoot = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestFindFixChainRoot(t *testing.T) {
	long := map[int]string{1: "plain issue"}
	for n := 2; n <= 12; n++ {
		long[n] = chainFixBody(FailureCIPreMerge, n-1, n-1)
	}
	tests := []struct {
		name   string
		start  int
		bodies map[int]string
		want   fixChainRoot
	}{
		{"no footer: no fix issue", 12, map[int]string{12: "plain issue"},
			fixChainRoot{Root: 12, Known: true}},
		{"one step: the source", 20, map[int]string{
			12: "plain issue",
			20: chainFixBody(FailureReviewRequested, 12, 1),
		}, fixChainRoot{Root: 12, Iteration: 1, Known: true}},
		{"two steps: the first issue", 30, map[int]string{
			12: "plain issue",
			20: chainFixBody(FailureReviewRequested, 12, 1),
			30: chainFixBody(FailureCIPreMerge, 20, 2),
		}, fixChainRoot{Root: 12, Iteration: 2, Known: true}},
		{"merge conflict and review mix", 30, map[int]string{
			12: "plain issue",
			20: chainFixBody(FailureMerge, 12, 1),
			30: chainFixBody(FailureReviewRequested, 20, 2),
		}, fixChainRoot{Root: 12, Iteration: 2, Known: true}},
		{"post-merge CI fix: its own chain", 20, map[int]string{
			12: "plain issue",
			20: chainFixBody(FailureCIPostMerge, 12, 1),
		}, fixChainRoot{Root: 20, Iteration: 1, Known: true}},
		{"deployment fix: its own chain", 20, map[int]string{
			12: "plain issue",
			20: chainFixBody(FailureDeployment, 12, 1),
		}, fixChainRoot{Root: 20, Iteration: 1, Known: true}},
		{"walk stops before it leaves a post-merge fix", 30, map[int]string{
			20: chainFixBody(FailureCIPostMerge, 12, 1),
			30: chainFixBody(FailureReviewRequested, 20, 2),
		}, fixChainRoot{Root: 20, Iteration: 2, Known: true}},
		{"loop of two issues ends", 20, map[int]string{
			20: chainFixBody(FailureReviewRequested, 21, 1),
			21: chainFixBody(FailureReviewRequested, 20, 1),
		}, fixChainRoot{}},
		{"chain of 11 issues: 10 steps reach the first", 11, long,
			fixChainRoot{Root: 1, Iteration: 10, Known: true}},
		{"chain of 12 issues: not known after 10 steps", 12, long, fixChainRoot{}},
		{"read error of the start", 20, map[int]string{}, fixChainRoot{}},
		{"read error of a source", 30, map[int]string{
			30: chainFixBody(FailureCIPreMerge, 20, 2),
		}, fixChainRoot{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := findFixChainRoot(context.Background(), tt.start, mapIssueReader(tt.bodies))
			if got != tt.want {
				t.Errorf("findFixChainRoot(%d) = %+v, want %+v", tt.start, got, tt.want)
			}
		})
	}
}

// chainIssueServer serves GET /repos/owner/repo/issues/{n} from bodies (404
// for a missing number) and records the body of a POST that creates an issue.
type chainIssueServer struct {
	*httptest.Server
	mu      sync.Mutex
	created []string
}

func newChainIssueServer(t *testing.T, bodies map[int]string) *chainIssueServer {
	t.Helper()
	s := &chainIssueServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/repos/owner/repo/issues" {
			var input github.IssueInput
			_ = json.NewDecoder(r.Body).Decode(&input)
			s.mu.Lock()
			s.created = append(s.created, input.Body)
			s.mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(github.Issue{Number: 500})
			return
		}
		if rest, ok := strings.CutPrefix(r.URL.Path, "/repos/owner/repo/issues/"); ok && r.Method == http.MethodGet {
			if n, err := strconv.Atoi(rest); err == nil {
				if b, found := bodies[n]; found {
					_ = json.NewEncoder(w).Encode(chainTestIssue(n, b))
					return
				}
			}
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *chainIssueServer) client() *github.Client {
	return github.NewClientWithBaseURL(testutil.FakeGitHubToken, s.URL)
}

func TestSubmitAsyncApprovalRequest_FixChainRoot(t *testing.T) {
	bodies := map[int]string{
		12: "plain issue",
		20: chainFixBody(FailureReviewRequested, 12, 1),
	}
	tests := []struct {
		name      string
		issue     int
		wantRoot  string
		wantIter  int
		wantNoKey bool
	}{
		{"fix issue of issue 12", 20, "GH-12", 1, false},
		{"normal issue", 12, "", 0, true},
		{"read error", 99, "", 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newChainIssueServer(t, bodies)
			mgr := asyncApprovalManager()
			handler := &mockCapturingApprovalHandler{}
			mgr.RegisterHandler(handler)
			c := NewController(DefaultConfig(), srv.client(), mgr, "owner", "repo")
			prState := &PRState{PRNumber: 700, IssueNumber: tt.issue, PRTitle: "fix(review): x", Stage: StageAwaitApproval}
			if err := c.handleAwaitApproval(context.Background(), prState); err != nil {
				t.Fatalf("handleAwaitApproval: %v", err)
			}
			if len(handler.sent) != 1 {
				t.Fatalf("sent %d requests, want 1", len(handler.sent))
			}
			req := handler.sent[0]
			if want := fmt.Sprintf("GH-%d", tt.issue); req.TaskID != want {
				t.Errorf("TaskID = %q, want %q (the fix issue's own)", req.TaskID, want)
			}
			md := req.Metadata
			if tt.wantNoKey {
				for _, k := range []string{approval.MetaRootTaskID, approval.MetaIteration} {
					if _, ok := md[k]; ok {
						t.Errorf("metadata has %q = %v, want no such key", k, md[k])
					}
				}
				return
			}
			if got := md[approval.MetaRootTaskID]; got != tt.wantRoot {
				t.Errorf("%s = %v, want %q", approval.MetaRootTaskID, got, tt.wantRoot)
			}
			if got := md[approval.MetaIteration]; got != tt.wantIter {
				t.Errorf("%s = %v, want %d", approval.MetaIteration, got, tt.wantIter)
			}
		})
	}
}

func TestFeedbackLoop_FixChainClosesFirstIssue(t *testing.T) {
	bodies := map[int]string{
		12: "plain issue",
		20: chainFixBody(FailureReviewRequested, 12, 1),
	}
	countCloses := func(body string) int {
		return strings.Count(body, "\nCloses #")
	}

	t.Run("generateBody: PR of a fix issue of 12", func(t *testing.T) {
		srv := newChainIssueServer(t, bodies)
		fl := NewFeedbackLoop(srv.client(), "owner", "repo", DefaultConfig())
		pr := &PRState{PRNumber: 42, IssueNumber: 20, HeadSHA: "abc1234567890", BranchName: "pilot/GH-20"}
		body := fl.generateBody(context.Background(), pr, FailureCIPreMerge, []string{"lint"}, "", 2, nil)
		if !strings.Contains(body, "\nCloses #20\nCloses #12\n") {
			t.Errorf("body must close #20 and the first issue #12:\n%s", body)
		}
	})

	t.Run("CreateReviewIssue: PR of a fix issue of 12", func(t *testing.T) {
		srv := newChainIssueServer(t, bodies)
		fl := NewFeedbackLoop(srv.client(), "owner", "repo", DefaultConfig())
		pr := &PRState{PRNumber: 42, IssueNumber: 20, HeadSHA: "abc1234567890", BranchName: "pilot/GH-20"}
		if _, err := fl.CreateReviewIssue(context.Background(), pr, nil, nil, 2, nil); err != nil {
			t.Fatalf("CreateReviewIssue: %v", err)
		}
		if len(srv.created) != 1 {
			t.Fatalf("created %d issues, want 1", len(srv.created))
		}
		if !strings.Contains(srv.created[0], "\nCloses #20\nCloses #12\n") {
			t.Errorf("body must close #20 and the first issue #12:\n%s", srv.created[0])
		}
	})

	t.Run("PR of a normal issue: one line", func(t *testing.T) {
		srv := newChainIssueServer(t, bodies)
		fl := NewFeedbackLoop(srv.client(), "owner", "repo", DefaultConfig())
		pr := &PRState{PRNumber: 42, IssueNumber: 12, HeadSHA: "abc1234567890", BranchName: "pilot/GH-12"}
		body := fl.generateBody(context.Background(), pr, FailureCIPreMerge, []string{"lint"}, "", 1, nil)
		if n := countCloses(body); n != 1 || !strings.Contains(body, "\nCloses #12\n") {
			t.Errorf("want exactly one 'Closes #12' line, got %d:\n%s", n, body)
		}
	})

	t.Run("read error: only the line of today", func(t *testing.T) {
		srv := newChainIssueServer(t, map[int]string{})
		fl := NewFeedbackLoop(srv.client(), "owner", "repo", DefaultConfig())
		pr := &PRState{PRNumber: 42, IssueNumber: 20, HeadSHA: "abc1234567890", BranchName: "pilot/GH-20"}
		body := fl.generateBody(context.Background(), pr, FailureMerge, nil, "", 2, nil)
		if n := countCloses(body); n != 1 || !strings.Contains(body, "\nCloses #20\n") {
			t.Errorf("want exactly one 'Closes #20' line, got %d:\n%s", n, body)
		}
	})

	t.Run("post-merge CI fix: no Closes line", func(t *testing.T) {
		srv := newChainIssueServer(t, bodies)
		fl := NewFeedbackLoop(srv.client(), "owner", "repo", DefaultConfig())
		pr := &PRState{PRNumber: 42, IssueNumber: 20, HeadSHA: "abc1234567890", BranchName: "pilot/GH-20"}
		body := fl.generateBody(context.Background(), pr, FailureCIPostMerge, []string{"lint"}, "", 1, nil)
		if n := countCloses(body); n != 0 {
			t.Errorf("post-merge fix issue must carry no Closes line, got %d:\n%s", n, body)
		}
	})
}
