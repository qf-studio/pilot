package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/memory"
)

// fakeOpenIssueChecker reports every issue as open.
type fakeOpenIssueChecker struct{}

func (fakeOpenIssueChecker) GetIssueState(_ context.Context, _, _ string, _ int) (executor.IssueState, error) {
	return executor.IssueState{}, nil
}

// TestHandleIssueGeneric_SettlesDeclinedRun (GH-7272) drives handleIssueGeneric
// against a real store row that ends as declined: the handler result is the one
// of the declined run, and the row is stopped and the issue has its comment and
// pilot-blocked when the handler returns, with no second pickup. Admission is
// paused so no worker touches the queued row; the post-claim hook writes the terminal status the executor would have.
func TestHandleIssueGeneric_SettlesDeclinedRun(t *testing.T) {
	const (
		taskID      = "GH-7272"
		reason      = "the issue body names a file that does not exist"
		declinedErr = "declined: " + reason
	)
	// The stop is reported on the issue: its state comes from the checker below,
	// the comment and the labels go to a gh program that only logs its arguments.
	fakeBin, ghLog := t.TempDir(), filepath.Join(t.TempDir(), "gh-calls.log")
	script := "#!/bin/sh\necho \"$@\" >> \"" + ghLog + "\"\n"
	if err := os.WriteFile(filepath.Join(fakeBin, "gh"), []byte(script), 0o755); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	t.Setenv("PATH", fakeBin+string(filepath.ListSeparator)+os.Getenv("PATH"))

	store, err := memory.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	runner := executor.NewRunner()
	runner.RegisterIssueStateChecker("github:owner/repo", fakeOpenIssueChecker{})
	dispatcher := executor.NewDispatcher(store, runner, nil)
	dispatcher.PauseAdmission() // no worker picks the queued row up
	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("dispatcher.Start: %v", err)
	}
	t.Cleanup(dispatcher.Stop)

	projectPath := t.TempDir()
	t.Cleanup(func() { repickBackoff.recordSuccess(repickBackoffKey(projectPath, taskID)) })

	var execID string
	deps := HandlerDeps{
		Dispatcher:  dispatcher,
		Monitor:     executor.NewMonitor(),
		ProjectPath: projectPath,
		OnClaimed: func() {
			row, gerr := store.GetLatestExecutionByTaskID(taskID, projectPath)
			if gerr != nil || row == nil {
				t.Errorf("queued row missing after claim: %v", gerr)
				return
			}
			execID = row.ID
			if uerr := store.UpdateExecutionStatus(row.ID, "declined", declinedErr); uerr != nil {
				t.Errorf("UpdateExecutionStatus: %v", uerr)
			}
		},
	}
	info := IssueInfo{TaskID: taskID, Title: "a declined ticket", Adapter: "github", LogMark: "▸"}
	task := &executor.Task{ID: taskID, Title: info.Title, ProjectPath: projectPath, SourceAdapter: "github", SourceRepo: "owner/repo"}

	hr, err := handleIssueGeneric(context.Background(), deps, info, task)
	if err != nil {
		t.Fatalf("handleIssueGeneric: %v", err)
	}
	if hr == nil || hr.Result == nil {
		t.Fatalf("want a result, got %+v", hr)
	}
	if hr.Success || hr.Error != nil || hr.TerminalByDesign || hr.IsDispatchGated() {
		t.Errorf("handler result = %+v, want no success, no error, not terminal by design", hr)
	}
	if hr.Result.Outcome != "declined" || hr.Result.Error != declinedErr {
		t.Errorf("outcome = %q %q, want declined %q", hr.Result.Outcome, hr.Result.Error, declinedErr)
	}

	exec, err := store.GetExecution(execID)
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	if exec.Status != "stalled" || !strings.HasSuffix(exec.Error, reason) {
		t.Errorf("row = %q %q when the handler returns, want stalled with the decline reason", exec.Status, exec.Error)
	}
	calls, err := os.ReadFile(ghLog)
	if err != nil {
		t.Fatalf("read gh log: %v", err)
	}
	if n := strings.Count(string(calls), "issue comment 7272 "); n != 1 || !strings.Contains(string(calls), "--add-label pilot-blocked") {
		t.Errorf("want one comment and pilot-blocked when the handler returns, got %d comments:\n%s", n, calls)
	}
}
