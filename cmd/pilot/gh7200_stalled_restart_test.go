package main

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/adapters/github"
	"github.com/qf-studio/pilot/internal/memory"
)

// newGH7200Checker returns a checker for issue 7189 of the mock GitHub server.
// The issue is open and has only the trigger label.
func newGH7200Checker(t *testing.T, store *memory.Store, events []*github.IssueEvent) (terminalCompletionChecker, *gh7189RearmServer) {
	t.Helper()
	client, server := newGH7189RearmServer(t, http.StatusOK,
		&github.Issue{Number: 7189, State: "open", Labels: []github.Label{{Name: "pilot"}}}, events)
	return terminalCompletionChecker{
		store: store, ghClient: client,
		repoOwner: "owner", repoName: "repo", triggerLabel: "pilot",
	}, server
}

// gh7200Labeled is the event of a person who adds the trigger label.
func gh7200Labeled(at time.Time) *github.IssueEvent {
	return &github.IssueEvent{Event: "labeled", CreatedAt: at, Label: &github.Label{Name: "pilot"}}
}

// checkGH7200 opens the wait of key and runs one check of the poller.
func checkGH7200(t *testing.T, checker terminalCompletionChecker, taskID, projectPath string) bool {
	t.Helper()
	forceRepickBackoffReady(repickBackoffKey(projectPath, taskID))
	done, _, err := checker.HasCompletedExecutionReason(taskID, projectPath)
	if err != nil {
		t.Fatalf("HasCompletedExecutionReason: %v", err)
	}
	return done
}

// TestEscalatedStall_NoEvidenceEndsInNeedsHuman covers GH-7200: three checks
// with no evidence give the issue one comment and pilot-needs-human, and the
// next check only parks it.
func TestEscalatedStall_NoEvidenceEndsInNeedsHuman(t *testing.T) {
	store := newTerminalCompletionCheckerTestStore(t)
	taskID, projectPath := "GH-7189", "/project-gh7200-a1"
	key := repickBackoffKey(projectPath, taskID)
	persistRepickBackoffIn(t, store, key)
	stallTime := time.Now().Add(-time.Hour)
	seedClaimedStalledRow(t, store, "exec-gh7200-a1", taskID, projectPath, gh7189NoProgressStall, stallTime)
	checker, server := newGH7200Checker(t, store, []*github.IssueEvent{gh7200Labeled(stallTime.Add(-time.Minute))})

	for i := 1; i <= terminalDropPilotStripThreshold; i++ {
		if !checkGH7200(t, checker, taskID, projectPath) {
			t.Fatalf("check %d: the task was offered, want a skip", i)
		}
		wantWrites := 0
		if i == terminalDropPilotStripThreshold {
			wantWrites = 1
		}
		if c, l := server.count(http.MethodPost, "/comments"), server.count(http.MethodPost, "/labels"); c != wantWrites || l != wantWrites {
			t.Errorf("after check %d: %d comments and %d label adds, want %d of each", i, c, l, wantWrites)
		}
	}
	if len(server.comments) != 1 || !strings.Contains(server.comments[0], "could not confirm this stalled task was re-armed") {
		t.Errorf("comments = %q, want the one of the sweep", server.comments)
	}
	if !github.HasLabel(server.issue, labelPilotNeedsHumanSDK) {
		t.Errorf("labels = %v, want pilot-needs-human", server.issue.Labels)
	}

	_, dropsBefore, claimLostBefore, _ := repickBackoff.gateDetail(key)
	if !checkGH7200(t, checker, taskID, projectPath) {
		t.Error("the check after the label: the task was offered, want a skip")
	}
	remaining, drops, claimLost, _ := repickBackoff.gateDetail(key)
	if drops != dropsBefore || claimLost != claimLostBefore {
		t.Errorf("counts after the label = %d and %d, want %d and %d", drops, claimLost, dropsBefore, claimLostBefore)
	}
	if remaining <= time.Minute || remaining > repickParkWait {
		t.Errorf("wait after the label = %v, want the park wait %v", remaining, repickParkWait)
	}
	if c := server.count(http.MethodPost, "/comments"); c != 1 {
		t.Errorf("%d comments after the label, want still 1", c)
	}
}

// TestEscalatedStall_EvidenceOnSecondCheckRearms covers GH-7200: a person who
// adds the trigger label after the first miss gets a restart and no comment.
func TestEscalatedStall_EvidenceOnSecondCheckRearms(t *testing.T) {
	store := newTerminalCompletionCheckerTestStore(t)
	taskID, projectPath := "GH-7189", "/project-gh7200-a2"
	key := repickBackoffKey(projectPath, taskID)
	persistRepickBackoffIn(t, store, key)
	stallTime := time.Now().Add(-time.Hour)
	seedClaimedStalledRow(t, store, "exec-gh7200-a2", taskID, projectPath, gh7189NoProgressStall, stallTime)
	checker, server := newGH7200Checker(t, store, nil)

	if !checkGH7200(t, checker, taskID, projectPath) {
		t.Fatal("first check: the task was offered, want a skip")
	}
	server.addEvent(gh7200Labeled(stallTime.Add(30 * time.Minute)))
	if checkGH7200(t, checker, taskID, projectPath) {
		t.Error("second check: the task was skipped, want it re-armed")
	}

	exec, err := store.GetExecution("exec-gh7200-a2")
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	if exec.Status != "failed" {
		t.Errorf("row status = %q, want failed", exec.Status)
	}
	if n := server.count(http.MethodPost, "/comments"); n != 0 {
		t.Errorf("%d comments, want 0", n)
	}
	if next := stalledRearmNoEvidenceStreaks.increment(key); next != 1 {
		t.Errorf("the next miss is number %d, want 1: a re-arm ends the count", next)
	}
}

// TestEscalatedStall_RearmAfterDaemonStartClearsStoredCounts covers GH-7200: a
// re-arm before the first handled issue of a daemon clears the stored repick
// row. With the row left, its 5 drops stopped the restarted task at the hard
// cap.
func TestEscalatedStall_RearmAfterDaemonStartClearsStoredCounts(t *testing.T) {
	store := newTerminalCompletionCheckerTestStore(t)
	taskID, projectPath := "GH-7189", "/project-gh7200-b"
	key := repickBackoffKey(projectPath, taskID)
	stallTime := time.Now().Add(-time.Hour)
	seedClaimedStalledRow(t, store, "exec-gh7200-b", taskID, projectPath, gh7189NoProgressStall, stallTime)
	if err := store.SetRepickBackoff(key, 5, time.Now().Add(-time.Minute)); err != nil {
		t.Fatalf("SetRepickBackoff: %v", err)
	}

	// The tracker of a new daemon: no persister and no entry.
	persistRepickBackoffIn(t, store, key) // for its cleanup
	repickBackoff.setPersister(nil)
	repickBackoff.recordSuccess(key)

	checker, _ := newGH7200Checker(t, store, []*github.IssueEvent{gh7200Labeled(stallTime.Add(30 * time.Minute))})
	checker = newPollerExecutionChecker(checker)

	done, reason, err := checker.HasCompletedExecutionReason(taskID, projectPath)
	if err != nil || done {
		t.Fatalf("done=%v reason=%q err=%v, want the task re-armed", done, reason, err)
	}
	drops, _, found, err := store.GetRepickBackoff(key)
	if err != nil {
		t.Fatalf("GetRepickBackoff: %v", err)
	}
	if found {
		t.Errorf("the stored repick row is still there with %d consecutive drops, want it gone", drops)
	}
}

// TestTerminalCompletionChecker_WiredBeforePollerStart pins GH-7200 at the
// poller start: the wiring runs before the sweep and the poller do.
func TestTerminalCompletionChecker_WiredBeforePollerStart(t *testing.T) {
	body := githubFuncBody(t, "poller_github.go", "func startGithubSDKPollerForRepo(")
	wired := strings.Index(body, "newPollerExecutionChecker(")
	if wired < 0 {
		t.Fatal("startGithubSDKPollerForRepo must build its checker with newPollerExecutionChecker")
	}
	for _, start := range []string{"runStalledRearmSweepLoop(", "NewPoller("} {
		if idx := strings.Index(body, start); idx < 0 || idx < wired {
			t.Errorf("%s at %d, want it after newPollerExecutionChecker at %d", start, idx, wired)
		}
	}
}

// TestEscalatedStall_RearmWithSymlinkedRowPath covers GH-7200: the claim ledger
// finds the row of a project path with its symlinks resolved, but the queries
// on the rows compare the path as it was stored. The re-arm uses the stored one.
func TestEscalatedStall_RearmWithSymlinkedRowPath(t *testing.T) {
	store := newTerminalCompletionCheckerTestStore(t)
	dir := t.TempDir()
	projectPath, rowPath := filepath.Join(dir, "project"), filepath.Join(dir, "link")
	if err := os.Mkdir(projectPath, 0o755); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	if err := os.Symlink(projectPath, rowPath); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	taskID := "GH-7189"
	key := repickBackoffKey(projectPath, taskID)
	persistRepickBackoffIn(t, store, key)
	stallTime := time.Now().Add(-time.Hour)
	seedClaimedStalledRow(t, store, "exec-gh7200-d", taskID, rowPath, gh7189NoProgressStall, stallTime)
	checker, _ := newGH7200Checker(t, store, []*github.IssueEvent{gh7200Labeled(stallTime.Add(30 * time.Minute))})

	done, reason, err := checker.HasCompletedExecutionReason(taskID, projectPath)
	if err != nil || done {
		t.Errorf("done=%v reason=%q err=%v, want the task re-armed", done, reason, err)
	}
	exec, err := store.GetExecution("exec-gh7200-d")
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	if exec.Status != "failed" {
		t.Errorf("row status = %q, want failed", exec.Status)
	}
}
