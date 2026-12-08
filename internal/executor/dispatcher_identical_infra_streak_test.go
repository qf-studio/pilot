package executor

import (
	"fmt"
	"testing"
)

// The error texts of two runs of one ticket on 2026-12-08 (GH-6961): the same
// rule, other commit IDs, another workspace and another time.
const (
	gh6961AncestorErrA = "push failed after 3 attempt(s): hand-over: the base 3f2a9c1e5b7d4f60a1b2c3d4e5f60718293a4b5c is not an ancestor of the tip 9e8d7c6b5a4f3e2d1c0b9a8f7e6d5c4b3a2f1e0d: exit status 1: (workspace /var/lib/pilot/agent/workspaces/pilot-ws-a1b2c3d4-GH-6954-1796750000000000000, 2026-12-08T09:14:03Z)"
	gh6961AncestorErrB = "push failed after 3 attempt(s): hand-over: the base 7b1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c is not an ancestor of the tip 0a9b8c7d6e5f4a3b2c1d0e9f8a7b6c5d4e3f2a1b: exit status 1: (workspace /var/lib/pilot/agent/workspaces/pilot-ws-a1b2c3d4-GH-6954-1796759999999999999, 2026-12-08T10:52:41Z)"
	gh6961TipIsBaseErr = "push failed after 3 attempt(s): hand-over: the tip 3f2a9c1e5b7d4f60a1b2c3d4e5f60718293a4b5c is the base, the tip must be a commit above the base"
	gh6961TipTypeErr   = "push failed after 3 attempt(s): hand-over: read the type of the tip 9e8d7c6b5a4f3e2d1c0b9a8f7e6d5c4b3a2f1e0d: exit status 128"
)

// TestDispatcher_IdenticalInfraStreak_CompareKey pins failureCompareKey: the
// two real texts with different commit IDs give one key, two different rules
// give different keys.
func TestDispatcher_IdenticalInfraStreak_CompareKey(t *testing.T) {
	tests := []struct {
		name      string
		a, b      string
		wantEqual bool
	}{
		{name: "same rule, other commit IDs, workspace and time", a: gh6961AncestorErrA, b: gh6961AncestorErrB, wantEqual: true},
		{name: "two different rules", a: gh6961AncestorErrA, b: gh6961TipIsBaseErr, wantEqual: false},
		{name: "same rule, other paths below the temporary directory", a: "clone into /tmp/pilot-worktree-GH-1-123/repo failed", b: "clone into /tmp/pilot-worktree-GH-1-456/repo failed", wantEqual: true},
		{name: "a path outside temp and workspaces is kept", a: "exec /usr/bin/git: not found", b: "exec /usr/bin/gh: not found", wantEqual: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ka, kb := failureCompareKey(tt.a), failureCompareKey(tt.b)
			if (ka == kb) != tt.wantEqual {
				t.Errorf("keys equal = %v, want %v\n a: %q\n b: %q", ka == kb, tt.wantEqual, ka, kb)
			}
		})
	}

	want := "push failed after <n> attempt(s): hand-over: the base <hex> is not an ancestor of the tip <hex>: exit status <n>: (workspace <path>, <n>-<n>-<n>T<n>:<n>:<n>Z)"
	if got := failureCompareKey(gh6961AncestorErrA); got != want {
		t.Errorf("failureCompareKey = %q, want %q", got, want)
	}
}

// TestDispatcher_IdenticalInfraStreak pins GH-6961: three infra rows of one
// ticket with the same rule (other commit IDs) stop the ticket through
// escalateIdenticalFailureStreak; two such rows, three different rules, or a
// failed row between them do not; three failed rows with one text still stop
// through the GH-4586 rule.
func TestDispatcher_IdenticalInfraStreak(t *testing.T) {
	type row struct{ status, errText string }
	tests := []struct {
		name       string
		rows       []row // oldest first
		wantStop   bool
		wantReason string
	}{
		{
			name:       "three infra rows, same rule, other commit IDs",
			rows:       []row{{"infra", gh6961AncestorErrA}, {"infra", gh6961AncestorErrB}, {"infra", gh6961AncestorErrA}},
			wantStop:   true,
			wantReason: identicalFailureStreakReasonPrefix + "the same infrastructure failure 3 times; the newest error: " + gh6961AncestorErrA,
		},
		{
			name: "two infra rows, same rule",
			rows: []row{{"infra", gh6961AncestorErrA}, {"infra", gh6961AncestorErrB}},
		},
		{
			name: "three infra rows, three different rules",
			rows: []row{{"infra", gh6961AncestorErrA}, {"infra", gh6961TipIsBaseErr}, {"infra", gh6961TipTypeErr}},
		},
		{
			name: "infra, failed, infra",
			rows: []row{{"infra", gh6961AncestorErrA}, {"failed", gh6961AncestorErrB}, {"infra", gh6961AncestorErrA}},
		},
		{
			name:       "three failed rows, same text",
			rows:       []row{{"failed", "flaky compile error: undefined symbol xyz"}, {"failed", "flaky compile error: undefined symbol xyz"}, {"failed", "flaky compile error: undefined symbol xyz"}},
			wantStop:   true,
			wantReason: identicalFailureStreakReasonPrefix + "flaky compile error: undefined symbol xyz",
		},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()
			runner := NewRunner()
			processor := &fakeAlertProcessor{}
			runner.SetAlertProcessor(processor)
			dispatcher := NewDispatcher(store, runner, nil)
			task := &Task{ID: fmt.Sprintf("GH-6961-%d", i), ProjectPath: "/project-6961", Title: "identical infra streak"}

			lifecycle := NewExecutionLifecycle(store)
			var newestExecID string
			for gen, r := range tt.rows {
				execID, err := lifecycle.Begin(task, ExecStatusRunning, gen)
				if err != nil {
					t.Fatalf("Begin gen%d: %v", gen, err)
				}
				if err := store.UpdateExecutionStatus(execID, r.status, r.errText); err != nil {
					t.Fatalf("mark gen%d %s: %v", gen, r.status, err)
				}
				newestExecID = execID
			}
			lastGen := len(tt.rows) - 1

			fresh := &Task{ID: task.ID, ProjectPath: task.ProjectPath, Title: task.Title}
			retryExecID, err := dispatcher.beginWithGenerationRetry(fresh, ExecStatusQueued)
			if err != nil {
				t.Fatalf("beginWithGenerationRetry: %v", err)
			}
			gen, _, _, err := store.LatestClaimGeneration(task.ID, task.ProjectPath)
			if err != nil {
				t.Fatalf("LatestClaimGeneration: %v", err)
			}

			if !tt.wantStop {
				if retryExecID == "" || gen != lastGen+1 {
					t.Fatalf("want a new run, got execID %q generation %d", retryExecID, gen)
				}
				if len(processor.events) != 0 {
					t.Fatalf("want no escalation, got %d alert(s): %+v", len(processor.events), processor.events)
				}
				return
			}

			if retryExecID != "" || gen != lastGen {
				t.Fatalf("want no new run, got execID %q generation %d", retryExecID, gen)
			}
			if len(processor.events) != 1 {
				t.Fatalf("want the escalation one time, got %d alert(s): %+v", len(processor.events), processor.events)
			}
			if got := processor.events[0].Metadata["reason"]; got != "identical_failure_streak_stalled" {
				t.Errorf("alert reason = %q, want identical_failure_streak_stalled", got)
			}
			exec, err := store.GetExecution(newestExecID)
			if err != nil {
				t.Fatalf("GetExecution: %v", err)
			}
			if exec.Status != string(ExecStatusStalled) || exec.Error != tt.wantReason {
				t.Errorf("newest row = %q %q, want stalled %q", exec.Status, exec.Error, tt.wantReason)
			}

			// The next poll tick stays stopped and does not escalate again.
			if again, err := dispatcher.beginWithGenerationRetry(fresh, ExecStatusQueued); err != nil || again != "" {
				t.Fatalf("second tick: execID %q err %v, want no new run", again, err)
			}
			if len(processor.events) != 1 {
				t.Fatalf("second tick escalated again: %d alert(s)", len(processor.events))
			}
		})
	}
}
