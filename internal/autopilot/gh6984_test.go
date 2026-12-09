package autopilot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/testutil"
	github "github.com/qf-studio/studio-sdk/sdk/integrations/github"
)

// GH-6984: the merged-PR scan completes a held needs_human row only for a PR
// whose head branch is exactly the task branch pilot/GH-<issue> — also one a
// person opened from that branch. A PR of another branch that closes the
// issue must not end the hold.
func TestHeldRowAfterMerge_Scan(t *testing.T) {
	tests := []struct {
		name     string
		head     string
		body     string
		wantCall []selfHealCall
	}{
		{
			name:     "task branch of the issue",
			head:     "pilot/GH-581",
			body:     "work",
			wantCall: []selfHealCall{{TaskID: "GH-581", ProjectPath: "/proj/pilot", PRURL: "https://github.com/owner/repo/pull/590"}},
		},
		{
			name: "other branch whose body closes the issue",
			head: "fix/other",
			body: "Closes #581",
		},
		{
			name:     "longer issue number is a different task",
			head:     "pilot/GH-5810",
			body:     "work",
			wantCall: []selfHealCall{{TaskID: "GH-5810", ProjectPath: "/proj/pilot", PRURL: "https://github.com/owner/repo/pull/590"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pr := github.PullRequest{
				Number:         590,
				Head:           github.PRRef{Ref: tt.head, SHA: "sha590"},
				Base:           github.PRRef{Ref: "main"},
				HTMLURL:        "https://github.com/owner/repo/pull/590",
				Title:          "fix(x): held work",
				Body:           tt.body,
				Merged:         true,
				MergedAt:       time.Now().Add(-5 * time.Minute).UTC().Format(time.RFC3339),
				MergeCommitSHA: "merge-sha-590",
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasPrefix(r.URL.Path, "/repos/owner/repo/pulls"):
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode([]*github.PullRequest{&pr})
				case strings.HasPrefix(r.URL.Path, "/repos/owner/repo/issues/"):
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte("{}"))
				default:
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte("[]"))
				}
			}))
			defer server.Close()

			cfg := DefaultConfig()
			// TagHumanMerges lets the fix/other PR through the scan's branch filter.
			cfg.Release = &ReleaseConfig{Enabled: true, Trigger: "on_merge", TagPrefix: "v", TagHumanMerges: true}
			cfg.MergedPRScanWindow = 30 * time.Minute
			ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
			c := NewController(cfg, ghClient, nil, "owner", "repo", WithProjectPath("/proj/pilot"))
			c.SetAlertsEngine(&fakeAlertSink{})
			evalMock := &mockEvalStore{}
			c.SetEvalStore(evalMock)

			if err := c.ScanRecentlyMergedPRs(context.Background()); err != nil {
				t.Fatalf("ScanRecentlyMergedPRs: %v", err)
			}

			if len(evalMock.heldCompleted) != len(tt.wantCall) {
				t.Fatalf("CompleteHeldExecutionAfterMerge calls = %+v, want %+v", evalMock.heldCompleted, tt.wantCall)
			}
			for i, want := range tt.wantCall {
				if evalMock.heldCompleted[i] != want {
					t.Errorf("call %d = %+v, want %+v", i, evalMock.heldCompleted[i], want)
				}
			}
			for _, call := range evalMock.heldCompleted {
				if call.TaskID == "GH-581" && tt.head != "pilot/GH-581" {
					t.Errorf("GH-581 completed by a PR of branch %q", tt.head)
				}
			}
		})
	}
}

// GH-6984: both tracked-PR merge paths (handleMerging and the external merge
// of a tracked PR) complete the held row only when prState.BranchName is the
// task branch of prState.IssueNumber.
func TestHeldRowAfterMerge_TrackedPR(t *testing.T) {
	const prURL = "https://github.com/owner/repo/pull/42"
	tests := []struct {
		name     string
		branch   string
		external bool
		wantCall bool
	}{
		{name: "handleMerging, task branch", branch: "pilot/GH-581", wantCall: true},
		{name: "handleMerging, branch of a longer issue number", branch: "pilot/GH-5810"},
		{name: "handleMerging, other branch", branch: "fix/other"},
		{name: "external merge, task branch", branch: "pilot/GH-581", external: true, wantCall: true},
		{name: "external merge, branch of a longer issue number", branch: "pilot/GH-5810", external: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/owner/repo/commits/abc1234/check-runs":
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(github.CheckRunsResponse{
						TotalCount: 1,
						CheckRuns: []github.CheckRun{
							{Name: "build", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
						},
					})
				case "/repos/owner/repo/pulls/42/merge":
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(`{"sha":"merged123","merged":true,"message":"merged"}`))
				case "/repos/owner/repo/issues/581/comments":
					w.WriteHeader(http.StatusCreated)
					_, _ = w.Write([]byte(`{"id":1,"body":"posted"}`))
				default:
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte("{}"))
				}
			}))
			defer server.Close()

			cfg := DefaultConfig()
			cfg.Environment = EnvDev
			cfg.RequiredChecks = []string{"build"}
			ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
			c := NewController(cfg, ghClient, nil, "owner", "repo", WithProjectPath("/proj/pilot"))
			c.SetAlertsEngine(&fakeAlertSink{})
			evalMock := &mockEvalStore{}
			c.SetEvalStore(evalMock)

			prState := &PRState{
				PRNumber:     42,
				PRURL:        prURL,
				HeadSHA:      "abc1234",
				IssueNumber:  581,
				BranchName:   tt.branch,
				Stage:        StageMerging,
				TargetBranch: "main",
			}
			c.mu.Lock()
			c.activePRs[42] = prState
			c.mu.Unlock()

			if tt.external {
				prState.Stage = StageWaitingCI
				ghPR := &github.PullRequest{Number: 42, State: "closed", Merged: true, Base: github.PRRef{Ref: "main"}}
				prState.mu.Lock()
				c.checkExternalMergeOrClose(context.Background(), prState, ghPR)
				prState.mu.Unlock()
			} else if err := c.ProcessPR(context.Background(), 42, nil); err != nil {
				t.Fatalf("ProcessPR: %v", err)
			}

			if !tt.wantCall {
				if len(evalMock.heldCompleted) != 0 {
					t.Errorf("CompleteHeldExecutionAfterMerge calls = %+v, want none for branch %q", evalMock.heldCompleted, tt.branch)
				}
				return
			}
			want := selfHealCall{TaskID: "GH-581", ProjectPath: "/proj/pilot", PRURL: prURL}
			if len(evalMock.heldCompleted) != 1 || evalMock.heldCompleted[0] != want {
				t.Errorf("CompleteHeldExecutionAfterMerge calls = %+v, want one %+v", evalMock.heldCompleted, want)
			}
		})
	}
}

// TestHeldRowAfterMerge_NoStoreOrIssue covers the no-op guards.
func TestHeldRowAfterMerge_NoStoreOrIssue(t *testing.T) {
	c := NewController(DefaultConfig(), nil, nil, "owner", "repo")
	c.completeHeldExecutionAfterMerge(581, "pilot/GH-581", "https://github.com/owner/repo/pull/1") // nil store: no panic

	mock := &mockEvalStore{}
	c.SetEvalStore(mock)
	c.completeHeldExecutionAfterMerge(0, "pilot/GH-0", "https://github.com/owner/repo/pull/1")
	if len(mock.heldCompleted) != 0 {
		t.Errorf("issue 0 completed %d rows, want 0", len(mock.heldCompleted))
	}
}
