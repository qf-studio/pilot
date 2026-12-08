package executor

import (
	"strings"
	"testing"
)

// Error texts of two runs of one ticket on 2026-12-08 (GH-6961): one rule,
// other commit IDs, another workspace and another time.
const (
	infraAncestorErrA = "push failed after 3 attempt(s): hand-over: the base 3f2a9c1e5b7d4f60a1b2c3d4e5f60718293a4b5c is not an ancestor of the tip 9e8d7c6b5a4f3e2d1c0b9a8f7e6d5c4b3a2f1e0d (workspace /var/lib/pilot/agent/workspaces/pilot-ws-a1b2c3d4-GH-6954-1796750000000000000, at 2026-12-08T09:14:03Z)"
	infraAncestorErrB = "push failed after 3 attempt(s): hand-over: the base 7b1c2d3 is not an ancestor of the tip 0a9b8c7d6e5f4a3b2c1d0e9f8a7b6c5d4e3f2a1b (workspace /tmp/pilot-worktree-GH-6954-1796759999999999999, at 2026-12-08T10:52:41Z)"
	infraTipIsBaseErr = "push failed after 3 attempt(s): hand-over: the tip 3f2a9c1e5b7d4f60a1b2c3d4e5f60718293a4b5c is the base"
	infraTipTypeErr   = "push failed after 3 attempt(s): hand-over: read the type of the tip 9e8d7c6b5a4f3e2d1c0b9a8f7e6d5c4b3a2f1e0d: exit status 128"
)

func TestDispatcher_IdenticalInfraStreak_CompareKey(t *testing.T) {
	tests := []struct {
		name string
		a, b string
		same bool
	}{
		{"same rule, other commit IDs, paths and times", infraAncestorErrA, infraAncestorErrB, true},
		{"two different rules", infraAncestorErrA, infraTipIsBaseErr, false},
		{"another rule with the same commit ID", infraTipIsBaseErr, infraTipTypeErr, false},
		{"a path outside temp and workspaces stays", "exec /usr/bin/git: not found", "exec /usr/bin/gh: not found", false},
		{"short hex words stay", "bad face", "bad fade", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ka, kb := errorCompareKey(tt.a), errorCompareKey(tt.b)
			if (ka == kb) != tt.same {
				t.Errorf("same key = %v, want %v\n a: %q\n b: %q", ka == kb, tt.same, ka, kb)
			}
		})
	}

	want := "push failed after <n> attempt(s): hand-over: the base <hex> is not an ancestor of the tip <hex> (workspace <path>, at <n>-<n>-<n>T<n>:<n>:<n>Z)"
	if got := errorCompareKey(infraAncestorErrA); got != want {
		t.Errorf("errorCompareKey = %q\nwant %q", got, want)
	}
}

func TestDispatcher_IdenticalInfraStreak(t *testing.T) {
	type row struct {
		status Status
		err    string
	}
	const failedErr = "compile error: undefined: xyz"
	tests := []struct {
		name       string
		rows       []row // oldest first
		wantStop   bool
		wantReason string
	}{
		{
			name:       "three infra rows, one rule, other commit IDs stop",
			rows:       []row{{ExecStatusInfra, infraAncestorErrA}, {ExecStatusInfra, infraAncestorErrB}, {ExecStatusInfra, infraAncestorErrB}},
			wantStop:   true,
			wantReason: identicalFailureStreakReasonPrefix + "the same infrastructure failure 3 times; the newest error: " + infraAncestorErrB,
		},
		{
			name: "two infra rows, one rule, do not stop",
			rows: []row{{ExecStatusInfra, infraAncestorErrA}, {ExecStatusInfra, infraAncestorErrB}},
		},
		{
			name: "three infra rows, three rules, do not stop",
			rows: []row{{ExecStatusInfra, infraAncestorErrA}, {ExecStatusInfra, infraTipIsBaseErr}, {ExecStatusInfra, infraTipTypeErr}},
		},
		{
			name: "infra, failed, infra does not stop",
			rows: []row{{ExecStatusInfra, infraAncestorErrA}, {ExecStatusFailed, infraAncestorErrB}, {ExecStatusInfra, infraAncestorErrA}},
		},
		{
			name:       "three failed rows, one text, stop through the old rule",
			rows:       []row{{ExecStatusFailed, failedErr}, {ExecStatusFailed, failedErr}, {ExecStatusFailed, failedErr}},
			wantStop:   true,
			wantReason: identicalFailureStreakReasonPrefix + failedErr,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()
			runner := NewRunner()
			alerts := &fakeAlertProcessor{}
			runner.SetAlertProcessor(alerts)
			dispatcher := NewDispatcher(store, runner, nil)

			// SourceAdapter left empty so surfaceStalledIssue skips the gh CLI.
			task := &Task{ID: "GH-6961", ProjectPath: "/project-gh-6961"}
			for gen, r := range tt.rows {
				seedNoProgressRow(t, store, task, gen, r.status, r.err)
			}
			lastGen := len(tt.rows) - 1

			execID, err := dispatcher.beginWithGenerationRetry(task, ExecStatusQueued)
			if err != nil {
				t.Fatalf("beginWithGenerationRetry: %v", err)
			}
			gen, claimed := latestClaimStatus(t, store, task)

			if !tt.wantStop {
				if execID == "" || gen != lastGen+1 {
					t.Fatalf("want a new run at generation %d, got execID=%q generation %d", lastGen+1, execID, gen)
				}
				if len(alerts.events) != 0 {
					t.Fatalf("want no escalation, got %d alert(s)", len(alerts.events))
				}
				return
			}

			if execID != "" || gen != lastGen {
				t.Fatalf("want no new run, got execID=%q generation %d", execID, gen)
			}
			if len(alerts.events) != 1 || alerts.events[0].Metadata["reason"] != "identical_failure_streak_stalled" {
				t.Fatalf("want one identical_failure_streak_stalled escalation, got %+v", alerts.events)
			}
			if claimed.Status != string(ExecStatusStalled) || claimed.Error != tt.wantReason {
				t.Errorf("claimed row = %q %q\nwant stalled %q", claimed.Status, claimed.Error, tt.wantReason)
			}

			// Later poll ticks stay stopped and do not escalate again.
			if execID, err := dispatcher.beginWithGenerationRetry(task, ExecStatusQueued); err != nil || execID != "" {
				t.Fatalf("next tick: want no new run, got execID=%q err=%v", execID, err)
			}
			if len(alerts.events) != 1 {
				t.Errorf("next tick escalated again: %d alert(s)", len(alerts.events))
			}
			if _, again := latestClaimStatus(t, store, task); !strings.HasPrefix(again.Error, identicalFailureStreakReasonPrefix) {
				t.Errorf("hold changed on the next tick: %q", again.Error)
			}
		})
	}
}
