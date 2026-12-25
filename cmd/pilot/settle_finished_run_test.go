package main

import (
	"context"
	"strings"
	"testing"

	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/memory"
)

// TestHandleIssueGeneric_SettlesDeclinedRun (GH-7272) drives handleIssueGeneric
// against a real store row that ends as declined: the handler result is the one
// of the declined run, and the row is stopped when the handler returns, with no
// second pickup. Admission is paused so no worker touches the queued row; the
// post-claim hook writes the terminal status the executor would have.
func TestHandleIssueGeneric_SettlesDeclinedRun(t *testing.T) {
	const (
		taskID      = "LIN-7272"
		reason      = "the issue body names a file that does not exist"
		declinedErr = "declined: " + reason
	)
	store, err := memory.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	dispatcher := executor.NewDispatcher(store, executor.NewRunner(), nil)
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
	info := IssueInfo{TaskID: taskID, Title: "a declined ticket", Adapter: "linear", LogMark: "▸"}
	// A non-GitHub SourceAdapter keeps the stop from calling the gh CLI.
	task := &executor.Task{ID: taskID, Title: info.Title, ProjectPath: projectPath, SourceAdapter: "linear"}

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
}
