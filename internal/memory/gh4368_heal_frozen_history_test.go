package memory

import (
	"reflect"
	"testing"
)

// TestHealFrozenHistoryLadders is the GH-4368 regression: rows healed by the
// pre-GH-4292 code path (or any other path that flips status to 'completed'
// without recording a terminal execution_events row) sit outside autopilot's
// bounded merged_pr_scan_window forever once they're old enough, so
// SelfHealExecutionAfterMerge/SelfHealExecutionByPRURL — which only run
// per-task_id/pr_url off a live merge signal — never reach them again.
// HealFrozenHistoryLadders is the one-shot, whole-table sweep that does.
func TestHealFrozenHistoryLadders(t *testing.T) {
	tests := []struct {
		name          string
		initialStatus string
		prURL         string
		seedEvent     *Stage // nil means seed no events at all
		wantHealed    bool
		wantStage     Stage
	}{
		{
			// GH-7304: the row does not tell if the pull request merged.
			name:          "frozen ladder with pr_url gets no event",
			initialStatus: "completed",
			prURL:         "https://github.com/qf-studio/pilot/pull/4278",
			seedEvent:     stagePtr(StageRunning),
			wantHealed:    false,
		},
		{
			name:          "frozen ladder without pr_url heals to completed",
			initialStatus: "completed",
			prURL:         "",
			seedEvent:     stagePtr(StageCIPassed),
			wantHealed:    true,
			wantStage:     StageCompleted,
		},
		{
			name:          "completed row with pr_url and zero events gets no event",
			initialStatus: "completed",
			prURL:         "https://github.com/qf-studio/pilot/pull/4284",
			seedEvent:     nil,
			wantHealed:    false,
		},
		{
			name:          "completed row without pr_url and zero events also heals",
			initialStatus: "completed",
			prURL:         "",
			seedEvent:     nil,
			wantHealed:    true,
			wantStage:     StageCompleted,
		},
		{
			name:          "already-terminal ledger is left alone",
			initialStatus: "completed",
			prURL:         "https://github.com/qf-studio/pilot/pull/4290",
			seedEvent:     stagePtr(StageMerged),
			wantHealed:    false,
		},
		{
			name:          "non-completed status (still running) is never touched",
			initialStatus: "running",
			prURL:         "",
			seedEvent:     stagePtr(StageRunning),
			wantHealed:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, err := NewStore(t.TempDir())
			if err != nil {
				t.Fatalf("NewStore: %v", err)
			}
			defer func() { _ = store.Close() }()

			exec := &Execution{ID: "exec-1", TaskID: "GH-4368", ProjectPath: "/proj", Status: tt.initialStatus, PRUrl: tt.prURL}
			if err := store.SaveExecution(exec); err != nil {
				t.Fatalf("SaveExecution: %v", err)
			}
			if tt.seedEvent != nil {
				if err := store.InsertExecutionEvent("exec-1", *tt.seedEvent, "seed"); err != nil {
					t.Fatalf("seed InsertExecutionEvent: %v", err)
				}
			}

			healed, err := store.HealFrozenHistoryLadders()
			if err != nil {
				t.Fatalf("HealFrozenHistoryLadders: %v", err)
			}
			if tt.wantHealed && healed != 1 {
				t.Errorf("healed = %d, want 1", healed)
			}
			if !tt.wantHealed && healed != 0 {
				t.Errorf("healed = %d, want 0", healed)
			}

			events, err := store.ListExecutionEvents("exec-1")
			if err != nil {
				t.Fatalf("ListExecutionEvents: %v", err)
			}

			if !tt.wantHealed {
				var seeded int
				if tt.seedEvent != nil {
					seeded = 1
				}
				if len(events) != seeded {
					t.Fatalf("expected only the %d seeded events, got %+v", seeded, events)
				}
			}
			if tt.wantHealed {
				var matches int
				for _, e := range events {
					if e.Stage == tt.wantStage {
						matches++
					}
				}
				if matches != 1 {
					t.Fatalf("expected exactly one %q backfill event, got %d of %d total: %+v", tt.wantStage, matches, len(events), events)
				}
			}

			// completed_at/status/pr_url must never move — same guarantee as GH-4277.
			got, err := store.GetExecution("exec-1")
			if err != nil {
				t.Fatalf("GetExecution: %v", err)
			}
			if got.Status != tt.initialStatus {
				t.Errorf("status = %q, want unchanged %q", got.Status, tt.initialStatus)
			}
			if got.PRUrl != tt.prURL {
				t.Errorf("pr_url = %q, want unchanged %q", got.PRUrl, tt.prURL)
			}

			// Idempotency: a second call must not append a duplicate event.
			if _, err := store.HealFrozenHistoryLadders(); err != nil {
				t.Fatalf("second HealFrozenHistoryLadders call failed: %v", err)
			}
			eventsAfter, err := store.ListExecutionEvents("exec-1")
			if err != nil {
				t.Fatalf("ListExecutionEvents (second call): %v", err)
			}
			if len(eventsAfter) != len(events) {
				t.Errorf("second call changed event count: got %d, want %d (not idempotent)", len(eventsAfter), len(events))
			}
		})
	}
}

// TestHealFrozenHistoryLadders_LeavesAPullRequestAlone is the GH-7304
// regression: a run is 'completed' while its pull request is still open, so
// the heal must not guess a merge — and must leave the row a candidate for the
// self-heal that autopilot calls when GitHub reports the real merge.
func TestHealFrozenHistoryLadders_LeavesAPullRequestAlone(t *testing.T) {
	const prURL = "https://github.com/qf-studio/pilot/pull/7301"

	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	if err := store.SaveExecution(&Execution{ID: "exec-1", TaskID: "LIN-QF-1", ProjectPath: "/proj", Status: "completed", PRUrl: prURL}); err != nil {
		t.Fatalf("SaveExecution: %v", err)
	}
	if err := store.InsertExecutionEvent("exec-1", StagePRCreated, prURL); err != nil {
		t.Fatalf("seed InsertExecutionEvent: %v", err)
	}

	heal := func() {
		t.Helper()
		if healed, err := store.HealFrozenHistoryLadders(); err != nil || healed != 0 {
			t.Fatalf("HealFrozenHistoryLadders = %d, %v, want 0, nil", healed, err)
		}
	}
	selfHeal := func() {
		t.Helper()
		if err := store.SelfHealExecutionByPRURL(prURL); err != nil {
			t.Fatalf("SelfHealExecutionByPRURL: %v", err)
		}
	}
	wantStages := func(when string, want ...Stage) {
		t.Helper()
		if got := eventStages(t, store, "exec-1"); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: stages = %v, want %v", when, got, want)
		}
	}

	heal()
	wantStages("after the heal", StagePRCreated)
	selfHeal()
	wantStages("after the real merge", StagePRCreated, StageMerged)
	heal()
	selfHeal()
	wantStages("after the second heal and self-heal", StagePRCreated, StageMerged)
}

// TestHealFrozenHistoryLadders_NullPRURL: a NULL pr_url is "no URL" like the
// empty text, and does not break the heal of the whole table. GH-7304.
func TestHealFrozenHistoryLadders_NullPRURL(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	if err := store.SaveExecution(&Execution{ID: "exec-1", TaskID: "GH-7304", ProjectPath: "/proj", Status: "completed"}); err != nil {
		t.Fatalf("SaveExecution: %v", err)
	}
	if _, err := store.db.Exec(`UPDATE executions SET pr_url = NULL WHERE id = 'exec-1'`); err != nil {
		t.Fatalf("set pr_url to NULL: %v", err)
	}

	if healed, err := store.HealFrozenHistoryLadders(); err != nil || healed != 1 {
		t.Fatalf("HealFrozenHistoryLadders = %d, %v, want 1, nil", healed, err)
	}
	if got, want := eventStages(t, store, "exec-1"), []Stage{StageCompleted}; !reflect.DeepEqual(got, want) {
		t.Errorf("stages = %v, want %v", got, want)
	}
}

func eventStages(t *testing.T, store *Store, executionID string) []Stage {
	t.Helper()
	events, err := store.ListExecutionEvents(executionID)
	if err != nil {
		t.Fatalf("ListExecutionEvents: %v", err)
	}
	var stages []Stage
	for _, e := range events {
		stages = append(stages, e.Stage)
	}
	return stages
}

func stagePtr(s Stage) *Stage { return &s }
