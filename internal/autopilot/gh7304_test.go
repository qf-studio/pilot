package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/testutil"
	github "github.com/qf-studio/studio-sdk/sdk/integrations/github"
)

// listedPR is one entry of the GitHub list-PRs response as the real endpoint
// sends it: merged_at (null when the PR closed with no merge) and no `merged`
// field at all.
func listedPR(number int, headRef, baseRef string, mergedAt any) map[string]any {
	return map[string]any{
		"number":     number,
		"state":      "closed",
		"html_url":   listedPRURL(number),
		"head":       map[string]any{"ref": headRef, "sha": "head-sha"},
		"base":       map[string]any{"ref": baseRef},
		"created_at": time.Now().Add(-3 * time.Hour).UTC().Format(time.RFC3339),
		"merged_at":  mergedAt,
	}
}

func listedPRURL(number int) string {
	return "https://github.com/owner/repo/pull/" + itoa(number)
}

// TestRecordMergesInLedger is the GH-7304 regression: the merge scan writes a
// real merge to the ledger from merged_at, because the list endpoint never
// sends `merged` — and starts none of the steps behind the pr.Merged condition
// in the loop of the scan (metrics, comments, board, releases).
func TestRecordMergesInLedger(t *testing.T) {
	recent := time.Now().Add(-5 * time.Minute).UTC().Format(time.RFC3339)
	old := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	held := func(taskID string, number int) selfHealCall {
		return selfHealCall{TaskID: taskID, ProjectPath: "/proj/pilot", PRURL: listedPRURL(number)}
	}

	tests := []struct {
		name     string
		prs      []map[string]any
		healErr  map[string]error
		wantURLs []string
		wantHeld []selfHealCall
	}{
		{
			name:     "branch of a Linear ticket",
			prs:      []map[string]any{listedPR(1, "pilot/LIN-QF-1", "main", recent)},
			wantURLs: []string{listedPRURL(1)},
		},
		{
			name:     "branch of a GitHub ticket",
			prs:      []map[string]any{listedPR(7, "pilot/GH-7", "main", recent)},
			wantURLs: []string{listedPRURL(7)},
			wantHeld: []selfHealCall{held("GH-7", 7)},
		},
		{
			name:     "held row of its own branch is repaired",
			prs:      []map[string]any{listedPR(600, "pilot/GH-581", "main", recent)},
			wantURLs: []string{listedPRURL(600)},
			wantHeld: []selfHealCall{held("GH-581", 600)},
		},
		{
			name: "closed with no merge",
			prs:  []map[string]any{listedPR(2, "pilot/GH-2", "main", nil)},
		},
		{
			name: "merged before the cutoff",
			prs:  []map[string]any{listedPR(3, "pilot/GH-3", "main", old)},
		},
		{
			name: "merge time that does not parse",
			prs:  []map[string]any{listedPR(4, "pilot/GH-4", "main", "yesterday")},
		},
		{
			name: "base is not the default branch",
			prs:  []map[string]any{listedPR(5, "pilot/GH-5", "pilot/GH-4", recent)},
		},
		{
			name: "not a Pilot branch",
			prs:  []map[string]any{listedPR(6, "build/x", "main", recent)},
		},
		{
			name: "an error on the first one does not stop the second",
			prs: []map[string]any{
				listedPR(8, "pilot/GH-8", "main", recent),
				listedPR(9, "pilot/GH-9", "main", recent),
			},
			healErr:  map[string]error{listedPRURL(8): errors.New("database is locked")},
			wantURLs: []string{listedPRURL(8), listedPRURL(9)},
			wantHeld: []selfHealCall{held("GH-8", 8), held("GH-9", 9)},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var mu sync.Mutex
			var otherRequests []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/pulls" {
					_ = json.NewEncoder(w).Encode(tt.prs)
					return
				}
				mu.Lock()
				otherRequests = append(otherRequests, r.Method+" "+r.URL.Path)
				mu.Unlock()
				_, _ = w.Write([]byte("{}"))
			}))
			defer server.Close()

			cfg := DefaultConfig()
			// Release and tag_human_merges are on, so a release would start
			// if the scan let one of these PRs through its loop.
			cfg.Release = &ReleaseConfig{Enabled: true, Trigger: "on_merge", TagPrefix: "v", TagHumanMerges: true}
			ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
			c := NewController(cfg, ghClient, nil, "owner", "repo", WithProjectPath("/proj/pilot"))
			evalMock := &mockEvalStore{prURLHealErr: tt.healErr}
			c.SetEvalStore(evalMock)
			sink := &fakeAlertSink{}
			c.SetAlertsEngine(sink)

			if err := c.ScanRecentlyMergedPRsWithWindow(context.Background(), 30*time.Minute); err != nil {
				t.Fatalf("ScanRecentlyMergedPRsWithWindow: %v", err)
			}

			if !reflect.DeepEqual(evalMock.prURLHealed, tt.wantURLs) {
				t.Errorf("SelfHealExecutionByPRURL calls = %v, want %v", evalMock.prURLHealed, tt.wantURLs)
			}
			if !reflect.DeepEqual(evalMock.heldCompleted, tt.wantHeld) {
				t.Errorf("CompleteHeldExecutionAfterMerge calls = %+v, want %+v", evalMock.heldCompleted, tt.wantHeld)
			}

			mu.Lock()
			defer mu.Unlock()
			if len(otherRequests) != 0 {
				t.Errorf("requests to GitHub besides the list = %v, want none", otherRequests)
			}
			if prs := c.GetActivePRs(); len(prs) != 0 {
				t.Errorf("active PRs = %d, want none (no release starts)", len(prs))
			}
			if len(sink.events) != 0 {
				t.Errorf("alerts = %+v, want none", sink.events)
			}
			if snap := c.Metrics().Snapshot(); snap.PRsMerged != 0 || snap.PRsMergedLifetime != 0 || len(snap.IssuesProcessed) != 0 {
				t.Errorf("merge metrics changed: merged=%d lifetime=%d issues=%v", snap.PRsMerged, snap.PRsMergedLifetime, snap.IssuesProcessed)
			}
		})
	}
}

// With no eval store the step does nothing and the scan still ends well.
func TestRecordMergesInLedger_NoEvalStore(t *testing.T) {
	c := NewController(DefaultConfig(), nil, nil, "owner", "repo")
	c.recordMergesInLedger([]*github.PullRequest{{
		Number:   7,
		Head:     github.PRRef{Ref: "pilot/GH-7"},
		Base:     github.PRRef{Ref: "main"},
		HTMLURL:  listedPRURL(7),
		MergedAt: time.Now().UTC().Format(time.RFC3339),
	}}, time.Now().Add(-time.Hour)) // must not panic
}
