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

// GH-6989: the scan of merged PRs completes a held needs_human row only when
// the merged PR's head branch is exactly the task branch pilot/GH-N.
func TestHeldRowAfterMerge_Scan(t *testing.T) {
	const prURL = "https://github.com/owner/repo/pull/600"

	// wantTask is the one task the call must name; "" means no call at all.
	tests := []struct {
		name     string
		headRef  string
		body     string
		wantTask string
	}{
		{name: "task branch pilot/GH-581 calls once", headRef: "pilot/GH-581", wantTask: "GH-581"},
		{name: "branch fix/other closing 581 does not call", headRef: "fix/other", body: "Closes #581"},
		{name: "pilot branch of another name closing 581 does not call", headRef: "pilot/other-581", body: "Closes #581"},
		// The branch resolves to its own issue 5810, never to 581.
		{name: "branch pilot/GH-5810 does not call for 581", headRef: "pilot/GH-5810", body: "Closes #581", wantTask: "GH-5810"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pr := github.PullRequest{
				Number:         600,
				Head:           github.PRRef{Ref: tt.headRef, SHA: "sha600"},
				Base:           github.PRRef{Ref: "main"},
				HTMLURL:        prURL,
				Body:           tt.body,
				Merged:         true,
				MergedAt:       time.Now().Add(-5 * time.Minute).UTC().Format(time.RFC3339),
				MergeCommitSHA: "merge-sha-600",
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/repos/owner/repo/pulls") {
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode([]*github.PullRequest{&pr})
					return
				}
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("{}"))
			}))
			defer server.Close()

			cfg := DefaultConfig()
			// tag_human_merges lets the fix/other PR into the scan loop at all.
			cfg.Release = &ReleaseConfig{Enabled: true, Trigger: "on_merge", TagPrefix: "v", TagHumanMerges: true}
			cfg.MergedPRScanWindow = 30 * time.Minute
			ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
			c := NewController(cfg, ghClient, nil, "owner", "repo", WithProjectPath("/proj/pilot"))
			evalMock := &mockEvalStore{}
			c.SetEvalStore(evalMock)

			if err := c.ScanRecentlyMergedPRs(context.Background()); err != nil {
				t.Fatalf("ScanRecentlyMergedPRs: %v", err)
			}

			if tt.wantTask == "" {
				if len(evalMock.heldCompleted) != 0 {
					t.Errorf("CompleteHeldExecutionAfterMerge calls = %+v, want none", evalMock.heldCompleted)
				}
				return
			}
			// GH-7304: recordMergesInLedger calls it once, and the loop of the
			// scan calls it once more, because this double sends `merged`
			// (the real list does not).
			if len(evalMock.heldCompleted) != 2 || evalMock.heldCompleted[0] != evalMock.heldCompleted[1] {
				t.Fatalf("CompleteHeldExecutionAfterMerge calls = %+v, want exactly two equal ones", evalMock.heldCompleted)
			}
			got := evalMock.heldCompleted[0]
			if got.TaskID != tt.wantTask || got.PRURL != prURL || got.ProjectPath != "/proj/pilot" {
				t.Errorf("call = %+v, want %s %s /proj/pilot", got, tt.wantTask, prURL)
			}
		})
	}
}

// GH-6989: the path of a tracked PR (handleMerging) completes a held row only
// when prState.BranchName is exactly the task branch of prState.IssueNumber.
func TestHeldRowAfterMerge_TrackedPR(t *testing.T) {
	const prURL = "https://github.com/owner/repo/pull/42"

	tests := []struct {
		name     string
		branch   string
		wantCall bool
	}{
		{name: "task branch pilot/GH-581 calls once", branch: "pilot/GH-581", wantCall: true},
		{name: "branch pilot/GH-5810 does not call for 581", branch: "pilot/GH-5810"},
		{name: "branch fix/other does not call", branch: "fix/other"},
		{name: "empty branch does not call", branch: ""},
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
			evalMock := &mockEvalStore{}
			c.SetEvalStore(evalMock)

			c.mu.Lock()
			c.activePRs[42] = &PRState{
				PRNumber:     42,
				PRURL:        prURL,
				HeadSHA:      "abc1234",
				IssueNumber:  581,
				BranchName:   tt.branch,
				Stage:        StageMerging,
				TargetBranch: "main",
			}
			c.mu.Unlock()

			if err := c.ProcessPR(context.Background(), 42, nil); err != nil {
				t.Fatalf("ProcessPR: %v", err)
			}

			if !tt.wantCall {
				if len(evalMock.heldCompleted) != 0 {
					t.Errorf("CompleteHeldExecutionAfterMerge calls = %+v, want none", evalMock.heldCompleted)
				}
				return
			}
			if len(evalMock.heldCompleted) != 1 {
				t.Fatalf("CompleteHeldExecutionAfterMerge calls = %+v, want exactly one", evalMock.heldCompleted)
			}
			got := evalMock.heldCompleted[0]
			if got.TaskID != "GH-581" || got.PRURL != prURL || got.ProjectPath != "/proj/pilot" {
				t.Errorf("call = %+v, want GH-581 %s /proj/pilot", got, prURL)
			}
		})
	}
}
