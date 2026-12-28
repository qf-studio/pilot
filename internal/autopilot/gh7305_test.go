package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/testutil"
	github "github.com/qf-studio/studio-sdk/sdk/integrations/github"
)

// TestScanMergedFromOtherBranch (GH-7305): the merge scan records in the ledger
// each ticket that a merged pull request from a branch that is not of Pilot
// closed, and heals no row and starts no step of a Pilot merge for it.
func TestScanMergedFromOtherBranch(t *testing.T) {
	recent := time.Now().Add(-5 * time.Minute).UTC().Format(time.RFC3339)
	old := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	pr := func(number int, headRef, baseRef string, mergedAt any, body string) map[string]any {
		p := listedPR(number, headRef, baseRef, mergedAt)
		p["body"] = body
		return p
	}
	call := func(taskID string, number int) selfHealCall {
		return selfHealCall{TaskID: taskID, ProjectPath: "/proj/pilot", PRURL: listedPRURL(number)}
	}

	tests := []struct {
		name       string
		prs        []map[string]any
		errs       map[string]error
		wantCalls  []selfHealCall
		wantHealed []string
		wantHeld   []selfHealCall
	}{
		{
			name:      "each ticket that the body closes, one time each",
			prs:       []map[string]any{pr(1, "build/x", "main", recent, "Closes #582.\n\nfixes: #44\nAlso RESOLVED #582")},
			wantCalls: []selfHealCall{call("GH-582", 1), call("GH-44", 1)},
		},
		{
			name: "every keyword of GitHub",
			prs: []map[string]any{pr(2, "build/x", "main", recent,
				"close #1, closes #2, closed #3, fix #4, fixes #5, fixed #6, resolve #7, resolves #8, Resolved: #9")},
			wantCalls: []selfHealCall{
				call("GH-1", 2), call("GH-2", 2), call("GH-3", 2), call("GH-4", 2), call("GH-5", 2),
				call("GH-6", 2), call("GH-7", 2), call("GH-8", 2), call("GH-9", 2),
			},
		},
		{
			name: "no closing word",
			prs: []map[string]any{
				pr(3, "build/x", "main", recent, "Parent: GH-5"),
				pr(4, "build/x", "main", recent, "see #6, prefix #7, Closes GH-8"),
				pr(5, "build/x", "main", recent, ""),
			},
		},
		{
			name: "base is not the default branch",
			prs:  []map[string]any{pr(6, "build/x", "develop", recent, "Closes #582")},
		},
		{
			name: "closed with no merge",
			prs:  []map[string]any{pr(7, "build/x", "main", nil, "Closes #582")},
		},
		{
			name: "merged before the window",
			prs:  []map[string]any{pr(8, "build/x", "main", old, "Closes #582")},
		},
		{
			name:       "branch of Pilot",
			prs:        []map[string]any{pr(9, "pilot/GH-7", "main", recent, "Closes #7")},
			wantHealed: []string{listedPRURL(9)},
			wantHeld:   []selfHealCall{call("GH-7", 9)},
		},
		{
			name: "an error does not stop the step",
			prs: []map[string]any{
				pr(10, "build/x", "main", recent, "Closes #1, closes #2"),
				pr(11, "build/y", "main", recent, "Closes #3"),
			},
			errs:      map[string]error{"GH-1": errors.New("database is locked")},
			wantCalls: []selfHealCall{call("GH-1", 10), call("GH-2", 10), call("GH-3", 11)},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/pulls" {
					_ = json.NewEncoder(w).Encode(tt.prs)
					return
				}
				t.Errorf("request to GitHub besides the list: %s %s", r.Method, r.URL.Path)
				_, _ = w.Write([]byte("{}"))
			}))
			defer server.Close()

			ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
			c := NewController(DefaultConfig(), ghClient, nil, "owner", "repo", WithProjectPath("/proj/pilot"))
			evalMock := &mockEvalStore{mergedElsewhereErr: tt.errs}
			c.SetEvalStore(evalMock)

			if err := c.ScanRecentlyMergedPRsWithWindow(context.Background(), 30*time.Minute); err != nil {
				t.Fatalf("ScanRecentlyMergedPRsWithWindow: %v", err)
			}

			if !reflect.DeepEqual(evalMock.mergedElsewhere, tt.wantCalls) {
				t.Errorf("RecordMergeFromOtherBranch calls = %+v, want %+v", evalMock.mergedElsewhere, tt.wantCalls)
			}
			if !reflect.DeepEqual(evalMock.prURLHealed, tt.wantHealed) {
				t.Errorf("SelfHealExecutionByPRURL calls = %v, want %v", evalMock.prURLHealed, tt.wantHealed)
			}
			if !reflect.DeepEqual(evalMock.heldCompleted, tt.wantHeld) {
				t.Errorf("CompleteHeldExecutionAfterMerge calls = %+v, want %+v", evalMock.heldCompleted, tt.wantHeld)
			}
			if len(evalMock.selfHealed) != 0 || len(evalMock.reconciled) != 0 {
				t.Errorf("self-heal calls = %+v, reconcile calls = %+v, want none", evalMock.selfHealed, evalMock.reconciled)
			}
			if snap := c.Metrics().Snapshot(); snap.PRsMerged != 0 || snap.PRsMergedLifetime != 0 {
				t.Errorf("merge metrics changed: merged=%d lifetime=%d", snap.PRsMerged, snap.PRsMergedLifetime)
			}
		})
	}
}
