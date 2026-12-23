package executor

import "testing"

// TestClaimedRowIsEscalatedStall covers GH-7189: only a claimed row with
// status stalled and one of the four operator-attention prefixes counts, and
// the dispatcher's own check gives the same answer.
func TestClaimedRowIsEscalatedStall(t *testing.T) {
	tests := []struct {
		name   string
		status Status
		reason string
		want   bool
	}{
		{"deterministic failure", ExecStatusStalled, deterministicFailureReasonPrefix + "blocked: guard", true},
		{"identical failure streak", ExecStatusStalled, identicalFailureStreakReasonPrefix + "boom", true},
		{"no-progress cap", ExecStatusStalled, noProgressRepickReasonPrefix + "2 runs", true},
		{"declined", ExecStatusStalled, declinedStalledReasonPrefix + "nothing to do", true},
		{"stalled with a different text", ExecStatusStalled, "stall watchdog: no output", false},
		{"stalled by the repick hard cap", ExecStatusStalled, "repick backoff hard cap reached: 5 consecutive failed re-picks", false},
		{"prefix not at the start", ExecStatusStalled, "note: " + noProgressRepickReasonPrefix, false},
		{"failed with a prefix", ExecStatusFailed, noProgressRepickReasonPrefix + "2 runs", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()
			task := &Task{ID: "GH-7189", ProjectPath: "/project-gh-7189"}
			seedNoProgressRow(t, store, task, 0, tt.status, tt.reason)

			wantReason := ""
			if tt.want {
				wantReason = tt.reason
			}
			got, exec := ClaimedRowIsEscalatedStall(store, task.ID, task.ProjectPath)
			if got != tt.want || (exec != nil) != tt.want {
				t.Fatalf("ClaimedRowIsEscalatedStall = %v, row %v, want %v and a row only with true", got, exec, tt.want)
			}
			if exec != nil && (exec.Error != wantReason || exec.ProjectPath != task.ProjectPath) {
				t.Errorf("claimed row: Error=%q ProjectPath=%q, want %q and %q", exec.Error, exec.ProjectPath, wantReason, task.ProjectPath)
			}
			dispatcher := NewDispatcher(store, NewRunner(), nil)
			if d, r := dispatcher.priorClaimWasEscalatedForOperatorAttention(task.ID, task.ProjectPath); d != tt.want || r != wantReason {
				t.Errorf("priorClaimWasEscalatedForOperatorAttention = %v, %q, want %v, %q", d, r, tt.want, wantReason)
			}
		})
	}

	t.Run("no claim", func(t *testing.T) {
		store, cleanup := setupTestStore(t)
		defer cleanup()
		if got, exec := ClaimedRowIsEscalatedStall(store, "GH-7189", "/project-gh-7189"); got || exec != nil {
			t.Errorf("ClaimedRowIsEscalatedStall with no claim = %v, row %v, want false and no row", got, exec)
		}
	})
}
