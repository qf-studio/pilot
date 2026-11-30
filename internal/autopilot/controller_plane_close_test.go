package autopilot

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/testutil"
	github "github.com/qf-studio/studio-sdk/sdk/integrations/github"
)

type fakePlaneCloseCall struct {
	ProjectID  string
	WorkItemID string
	PRURL      string
}

// fakePlaneCloseNotifier is a test double for PlaneCloseNotifier.
type fakePlaneCloseNotifier struct {
	calls []fakePlaneCloseCall
	err   error
}

func (f *fakePlaneCloseNotifier) NotifyClosedWithoutMerge(_ context.Context, projectID, workItemID, prURL string) error {
	f.calls = append(f.calls, fakePlaneCloseCall{ProjectID: projectID, WorkItemID: workItemID, PRURL: prURL})
	return f.err
}

// newPlaneCloseTestController returns a controller against a recording
// GitHub server and a tracked PR with the given Plane link, old enough that
// a single closed read is trusted (past externalCloseGraceWindow).
func newPlaneCloseTestController(t *testing.T, projectID, workItemID string, opts ...ControllerOption) (*Controller, *PRState) {
	t.Helper()
	_, srv := newRecordingGHServer()
	t.Cleanup(srv.Close)

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, srv.URL)
	c := NewController(DefaultConfig(), ghClient, nil, "owner", "repo", opts...)
	prState := &PRState{
		PRNumber:        42,
		PRURL:           "https://github.com/owner/repo/pull/42",
		BranchName:      "pilot/PLANE-7",
		Stage:           StageWaitingCI,
		CreatedAt:       time.Now().Add(-time.Hour),
		PlaneProjectID:  projectID,
		PlaneWorkItemID: workItemID,
	}
	c.mu.Lock()
	c.activePRs[42] = prState
	c.mu.Unlock()
	return c, prState
}

// TestNotifyPlaneClosed_ExternalClose: a PR with a Plane link that closes
// with no merge fires the close leg once with the project, the work item and
// the PR URL.
func TestNotifyPlaneClosed_ExternalClose(t *testing.T) {
	c, prState := newPlaneCloseTestController(t, "plane-proj", "plane-wi")
	closeNotifier := &fakePlaneCloseNotifier{}
	doneNotifier := &fakePlaneDoneNotifier{}
	c.SetPlaneCloseNotifier(closeNotifier)
	c.SetPlaneDoneNotifier(doneNotifier)

	ghPR := &github.PullRequest{Number: 42, State: "closed", Merged: false}
	if !c.checkExternalMergeOrClose(context.Background(), prState, ghPR) {
		t.Fatal("checkExternalMergeOrClose did not resolve a closed PR")
	}

	want := fakePlaneCloseCall{ProjectID: "plane-proj", WorkItemID: "plane-wi", PRURL: "https://github.com/owner/repo/pull/42"}
	if len(closeNotifier.calls) != 1 || closeNotifier.calls[0] != want {
		t.Fatalf("close notifier calls = %+v, want [%+v]", closeNotifier.calls, want)
	}
	if len(doneNotifier.calls) != 0 {
		t.Errorf("done notifier calls = %+v, want none for a PR closed with no merge", doneNotifier.calls)
	}
}

// TestNotifyPlaneClosed_NoLink: a PR with an empty project or work item ID
// makes no call.
func TestNotifyPlaneClosed_NoLink(t *testing.T) {
	tests := []struct {
		name       string
		projectID  string
		workItemID string
	}{
		{name: "both empty"},
		{name: "no project", workItemID: "plane-wi"},
		{name: "no work item", projectID: "plane-proj"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, prState := newPlaneCloseTestController(t, tt.projectID, tt.workItemID)
			notifier := &fakePlaneCloseNotifier{}
			c.SetPlaneCloseNotifier(notifier)

			ghPR := &github.PullRequest{Number: 42, State: "closed", Merged: false}
			c.checkExternalMergeOrClose(context.Background(), prState, ghPR)
			if len(notifier.calls) != 0 {
				t.Errorf("notifier calls = %+v, want none", notifier.calls)
			}
		})
	}
}

// TestNotifyPlaneClosed_NilNotifier: an unwired controller handles the close
// as before and does not panic.
func TestNotifyPlaneClosed_NilNotifier(t *testing.T) {
	c, prState := newPlaneCloseTestController(t, "plane-proj", "plane-wi")

	ghPR := &github.PullRequest{Number: 42, State: "closed", Merged: false}
	if !c.checkExternalMergeOrClose(context.Background(), prState, ghPR) {
		t.Fatal("checkExternalMergeOrClose did not resolve a closed PR")
	}
	if _, ok := c.GetPRState(42); ok {
		t.Error("PR should be removed after external close detection")
	}
}

// newPlaneMergeTestController returns a controller with auto-merge on
// against a server that accepts the merge of PR 42, and that PR tracked at
// StageMerging with a Plane link, so ProcessPR runs handleMerging
// (autopilot's own merge).
func newPlaneMergeTestController(t *testing.T) (*Controller, *PRState) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/owner/repo/pulls/42/merge" && r.Method == http.MethodPost {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"sha":"mergedSHA","merged":true,"message":"merged"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(server.Close)

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cfg := DefaultConfig()
	cfg.Environment = EnvDev
	cfg.AutoMerge = true
	c := NewController(cfg, ghClient, nil, "owner", "repo")
	prState := &PRState{
		PRNumber:        42,
		PRURL:           "https://github.com/owner/repo/pull/42",
		BranchName:      "pilot/PLANE-7",
		HeadSHA:         "sha42",
		Stage:           StageMerging,
		TargetBranch:    "main",
		CreatedAt:       time.Now(),
		PlaneProjectID:  "plane-proj",
		PlaneWorkItemID: "plane-wi",
	}
	c.mu.Lock()
	c.activePRs[42] = prState
	c.mu.Unlock()
	return c, prState
}

// TestNotifyPlaneClosed_NotForMergedPR: a merged PR gets the done leg and no
// close leg — on the external merge path (checkExternalMergeOrClose) and on
// autopilot's own merge (handleMerging) — and the close leg never runs once
// the done leg ran for the PR. The "no done leg wired" subtests leave
// PlaneDoneNotified false, so the guard in notifyPlaneClosed cannot hide a
// close-leg call placed after notifyPlaneDone.
//
// mutation pin: a notifyPlaneClosed call on a merge path (handleMerging or the merged branch of checkExternalMergeOrClose, before or after notifyPlaneDone) -> this test fails
func TestNotifyPlaneClosed_NotForMergedPR(t *testing.T) {
	tests := []struct {
		name      string
		autoMerge bool
		wireDone  bool
		wantDone  int
	}{
		{name: "external merge", wireDone: true, wantDone: 1},
		{name: "external merge, no done leg wired"},
		{name: "autopilot merge", autoMerge: true, wireDone: true, wantDone: 1},
		{name: "autopilot merge, no done leg wired", autoMerge: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var c *Controller
			var prState *PRState
			if tt.autoMerge {
				c, prState = newPlaneMergeTestController(t)
			} else {
				c, prState = newPlaneCloseTestController(t, "plane-proj", "plane-wi")
			}
			closeNotifier := &fakePlaneCloseNotifier{}
			c.SetPlaneCloseNotifier(closeNotifier)
			doneNotifier := &fakePlaneDoneNotifier{}
			if tt.wireDone {
				c.SetPlaneDoneNotifier(doneNotifier)
			}

			if tt.autoMerge {
				if err := c.ProcessPR(context.Background(), 42, nil); err != nil {
					t.Fatalf("ProcessPR returned error: %v", err)
				}
				if pr, _ := c.GetPRState(42); pr == nil || pr.Stage != StageMerged {
					t.Fatalf("PR state = %+v, want stage %s", pr, StageMerged)
				}
			} else {
				ghPR := &github.PullRequest{Number: 42, State: "closed", Merged: true, HTMLURL: prState.PRURL}
				if !c.checkExternalMergeOrClose(context.Background(), prState, ghPR) {
					t.Fatal("checkExternalMergeOrClose did not resolve a merged PR")
				}
			}
			if len(doneNotifier.calls) != tt.wantDone {
				t.Errorf("done notifier calls = %d, want %d", len(doneNotifier.calls), tt.wantDone)
			}
			if len(closeNotifier.calls) != 0 {
				t.Errorf("close notifier calls = %+v, want none for a merged PR", closeNotifier.calls)
			}
		})
	}

	t.Run("done leg already ran", func(t *testing.T) {
		c, prState := newPlaneCloseTestController(t, "plane-proj", "plane-wi")
		closeNotifier := &fakePlaneCloseNotifier{}
		c.SetPlaneCloseNotifier(closeNotifier)
		prState.PlaneDoneNotified = true

		ghPR := &github.PullRequest{Number: 42, State: "closed", Merged: false}
		c.checkExternalMergeOrClose(context.Background(), prState, ghPR)
		if len(closeNotifier.calls) != 0 {
			t.Errorf("close notifier calls = %+v, want none after the done leg ran", closeNotifier.calls)
		}
	})
}

// TestNotifyPlaneClosed_NotForSelfClose: a PR that autopilot closed itself
// to hand it to a fix issue (self-close marker, markSelfClosed) gets no
// Plane close leg — the work item keeps pilot-done and its mark, as
// docs/content/integrations/plane.mdx says.
//
// mutation pin: the Plane close leg runs for a close by autopilot that carries a self-close marker -> this test fails
func TestNotifyPlaneClosed_NotForSelfClose(t *testing.T) {
	c, prState := newPlaneCloseTestController(t, "plane-proj", "plane-wi")
	closeNotifier := &fakePlaneCloseNotifier{}
	c.SetPlaneCloseNotifier(closeNotifier)
	c.markSelfClosed(prState, 4321)

	ghPR := &github.PullRequest{Number: 42, State: "closed", Merged: false}
	if !c.checkExternalMergeOrClose(context.Background(), prState, ghPR) {
		t.Fatal("checkExternalMergeOrClose did not resolve a self-closed PR")
	}
	if len(closeNotifier.calls) != 0 {
		t.Errorf("close notifier calls = %+v, want none for a self-closed PR", closeNotifier.calls)
	}
	if _, ok := c.GetPRState(42); ok {
		t.Error("PR should leave tracking after a self-close")
	}
}

// TestNotifyPlaneClosed_ErrorIsWarning: a notifier error is logged as a
// warning and the close handling still completes.
func TestNotifyPlaneClosed_ErrorIsWarning(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))
	c, prState := newPlaneCloseTestController(t, "plane-proj", "plane-wi", WithLogger(logger))
	notifier := &fakePlaneCloseNotifier{err: context.DeadlineExceeded}
	c.SetPlaneCloseNotifier(notifier)

	ghPR := &github.PullRequest{Number: 42, State: "closed", Merged: false}
	if !c.checkExternalMergeOrClose(context.Background(), prState, ghPR) {
		t.Fatal("checkExternalMergeOrClose did not resolve a closed PR after a notifier error")
	}
	if len(notifier.calls) != 1 {
		t.Fatalf("notifier calls = %d, want 1", len(notifier.calls))
	}
	if _, ok := c.GetPRState(42); ok {
		t.Error("PR should be removed after external close detection despite the notifier error")
	}
	if !strings.Contains(logBuf.String(), "failed to open Plane work item for a second run") || !strings.Contains(logBuf.String(), "level=WARN") {
		t.Errorf("log missing the warning; got: %s", logBuf.String())
	}
}
