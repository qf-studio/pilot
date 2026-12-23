package main

import (
	"fmt"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/executor"
)

// TestRepickBackoffTracker_AllowsFirstAttempt verifies a key with no prior
// drop is never throttled.
func TestRepickBackoffTracker_AllowsFirstAttempt(t *testing.T) {
	tr := newRepickBackoffTracker()
	if !tr.allow("proj|GH-1") {
		t.Error("expected a never-seen key to be allowed")
	}
}

// TestRepickBackoffTracker_DropBlocksUntilWindowElapses is the GH-4376
// regression test: a dropped pickup must not immediately re-allow another
// attempt — the whole point is to stop a same-key retry every ~30s poll tick.
func TestRepickBackoffTracker_DropBlocksUntilWindowElapses(t *testing.T) {
	tr := newRepickBackoffTracker()
	key := "proj|GH-91"

	got := tr.recordDrop(key)
	if got != 1 {
		t.Fatalf("expected consecutive drop count 1, got %d", got)
	}
	if tr.allow(key) {
		t.Error("expected key to be blocked immediately after a drop")
	}
}

// TestRepickBackoffTracker_GrowsExponentiallyAndCaps verifies the backoff
// window grows with each consecutive drop and is capped at
// repickBackoffBaseInterval * 2^repickBackoffMaxShift (base * 32). Wait
// durations are derived from each recordDrop call's own "before" timestamp
// (not compared wall-clock-to-wall-clock across iterations) so the
// assertions aren't sensitive to nanosecond-level scheduling jitter once the
// cap is reached.
func TestRepickBackoffTracker_GrowsExponentiallyAndCaps(t *testing.T) {
	tr := newRepickBackoffTracker()
	key := "proj|GH-4372"
	capDuration := repickBackoffBaseInterval * (1 << repickBackoffMaxShift)

	waitFor := func(dropNum int) time.Duration {
		before := time.Now()
		tr.recordDrop(key)
		tr.mu.Lock()
		defer tr.mu.Unlock()
		if got := tr.entries[key].consecutiveDrops; got != dropNum {
			t.Fatalf("drop %d: expected consecutiveDrops=%d, got %d", dropNum, dropNum, got)
		}
		return tr.entries[key].nextAllowedAt.Sub(before)
	}

	// Below the cap, each successive drop's backoff must be strictly longer
	// than the previous — derived from the same recordDrop's own reference
	// timestamp so there's no cross-call jitter to account for.
	prevWait := waitFor(1)
	for i := 2; i <= repickBackoffMaxShift+1; i++ {
		wait := waitFor(i)
		if wait <= prevWait {
			t.Fatalf("drop %d: backoff %v is not longer than drop %d's %v — expected exponential growth below the cap", i, wait, i-1, prevWait)
		}
		prevWait = wait
	}
	if prevWait < capDuration-time.Second || prevWait > capDuration+time.Second {
		t.Fatalf("drop %d: expected backoff at the cap (%v), got %v", repickBackoffMaxShift+1, capDuration, prevWait)
	}

	// Beyond the cap, further drops must not exceed it.
	for i := repickBackoffMaxShift + 2; i <= repickBackoffMaxShift+4; i++ {
		wait := waitFor(i)
		if wait > capDuration+time.Second {
			t.Fatalf("drop %d: backoff %v exceeds cap %v", i, wait, capDuration)
		}
	}
}

// TestRepickBackoffTracker_SuccessResetsState verifies a successful dispatch
// clears backoff state so the next drop starts a fresh sequence rather than
// continuing to escalate.
func TestRepickBackoffTracker_SuccessResetsState(t *testing.T) {
	tr := newRepickBackoffTracker()
	key := "proj|GH-4370"

	tr.recordDrop(key)
	tr.recordDrop(key)
	tr.recordSuccess(key)

	if !tr.allow(key) {
		t.Error("expected key to be allowed immediately after recordSuccess clears state")
	}

	got := tr.recordDrop(key)
	if got != 1 {
		t.Errorf("expected consecutive drop count to restart at 1 after reset, got %d", got)
	}
}

// TestRepickBackoffKey_NamespacesByProjectPath verifies task IDs are not
// unique across projects (GH-4276 precedent) so the key must include the
// project path.
func TestRepickBackoffKey_NamespacesByProjectPath(t *testing.T) {
	a := repickBackoffKey("/repo/a", "GH-1")
	b := repickBackoffKey("/repo/b", "GH-1")
	if a == b {
		t.Errorf("expected distinct keys for the same task_id under different project paths, got %q for both", a)
	}
}

// TestRepickBackoffKey_FormatMatchesDispatcherPackage is the GH-4394 subtask
// 4 regression test for the "one shared per-task backoff" invariant across
// packages. cmd/pilot and internal/executor each define their own
// repickBackoffKey (duplicated rather than imported, since internal/executor
// cannot import cmd/pilot — see dispatcher.go's repickBackoffKey doc comment)
// but both MUST read/write the exact same repick_backoff store row for a
// given (projectPath, taskID), or the poller's outer backoff gate
// (handleIssueGeneric) and the dispatcher's terminal-claim re-pick gate
// (beginWithGenerationRetry) would silently throttle two different keys —
// each seeing an empty/reset backoff the other has already grown, exactly
// the kind of gap GH-85 fell into. Pinning this package's key to the literal
// "projectPath|taskID" format means any future edit to the separator or
// field order here, without an identical edit on the internal/executor side
// (internal/executor/dispatcher_test.go has the matching pin), fails this
// test immediately instead of silently splitting the shared backoff in two.
func TestRepickBackoffKey_FormatMatchesDispatcherPackage(t *testing.T) {
	got := repickBackoffKey("/repo/a", "GH-85")
	want := "/repo/a|GH-85"
	if got != want {
		t.Errorf("repickBackoffKey format changed: got %q, want %q — internal/executor's repickBackoffKey must be updated identically or the shared backoff store silently splits into two divergent keys", got, want)
	}
}

// fakeRepickBackoffPersister is an in-memory stand-in for
// *executor.Dispatcher's store-backed RepickBackoffState/
// SetRepickBackoffState/ClearRepickBackoffState trio, used to verify the
// tracker's persistence wiring without standing up a real SQLite store.
type fakeRepickBackoffPersister struct {
	consecutiveDrops int
	nextAllowedAt    time.Time
	found            bool

	// claimLostDrops (GH-4540/TASK-421) backs ClaimLostDropCount/
	// SetClaimLostBackoff — deliberately a separate counter from
	// consecutiveDrops above, mirroring the real store's separate
	// claim_lost_drops column that must never perturb consecutive_drops.
	// nextAllowedAt/found above are shared, matching the real
	// repick_backoff row: both a genuine drop and a claim-lost drop grow the
	// same cooldown window.
	claimLostDrops int
	claimLostFound bool
}

func (f *fakeRepickBackoffPersister) RepickBackoffState(key string) (int, time.Time, bool, error) {
	return f.consecutiveDrops, f.nextAllowedAt, f.found, nil
}

func (f *fakeRepickBackoffPersister) SetRepickBackoffState(key string, consecutiveDrops int, nextAllowedAt time.Time) error {
	f.consecutiveDrops = consecutiveDrops
	f.nextAllowedAt = nextAllowedAt
	f.found = true
	return nil
}

func (f *fakeRepickBackoffPersister) ClearRepickBackoffState(key string) error {
	f.consecutiveDrops = 0
	f.nextAllowedAt = time.Time{}
	f.found = false
	f.claimLostDrops = 0
	f.claimLostFound = false
	return nil
}

func (f *fakeRepickBackoffPersister) ClaimLostDropCount(key string) (int, bool, error) {
	return f.claimLostDrops, f.claimLostFound, nil
}

func (f *fakeRepickBackoffPersister) SetClaimLostBackoff(key string, claimLostDrops int, nextAllowedAt time.Time) error {
	f.claimLostDrops = claimLostDrops
	f.claimLostFound = true
	f.nextAllowedAt = nextAllowedAt
	f.found = true
	return nil
}

// TestRepickBackoffTracker_RecordDropPersistsState is the GH-4394 regression
// test: recordDrop must mirror its computed cooldown to the wired persister,
// not just the in-process map — the whole point being that a second
// process/restart reading only the persister still sees the throttle.
func TestRepickBackoffTracker_RecordDropPersistsState(t *testing.T) {
	tr := newRepickBackoffTracker()
	persist := &fakeRepickBackoffPersister{}
	tr.setPersister(persist)

	key := "proj|GH-85"
	got := tr.recordDrop(key)
	if got != 1 {
		t.Fatalf("expected consecutive drop count 1, got %d", got)
	}
	if !persist.found {
		t.Fatal("expected recordDrop to persist state via the wired persister")
	}
	if persist.consecutiveDrops != 1 {
		t.Errorf("expected persisted consecutive_drops=1, got %d", persist.consecutiveDrops)
	}
	if persist.nextAllowedAt.IsZero() {
		t.Error("expected persisted next_allowed_at to be set")
	}
}

// TestRepickBackoffTracker_HydratesFromPersisterAfterRestart is the GH-4394
// core regression test: a FRESH tracker (simulating a daemon restart, where
// the in-memory map starts empty) wired to a persister that already holds a
// prior drop's cooldown must honor that cooldown immediately — not treat the
// key as never-seen just because this process's own map is empty.
func TestRepickBackoffTracker_HydratesFromPersisterAfterRestart(t *testing.T) {
	key := "proj|GH-85"
	persist := &fakeRepickBackoffPersister{
		consecutiveDrops: 4,
		nextAllowedAt:    time.Now().Add(5 * time.Minute),
		found:            true,
	}

	// Fresh tracker, as if the process just restarted.
	tr := newRepickBackoffTracker()
	tr.setPersister(persist)

	if tr.allow(key) {
		t.Fatal("expected a restarted tracker to honor the persisted cooldown instead of allowing immediately")
	}

	// A further drop must continue escalating from the persisted count (5th
	// drop), not restart at 1 — this is the "no growth across a restart"
	// symptom from the GH-4394 incident report (GH-85 retried 5x in ~15min
	// with no backoff growth).
	got := tr.recordDrop(key)
	if got != 5 {
		t.Errorf("expected consecutive drop count to continue from persisted state (5), got %d", got)
	}
}

// TestRepickBackoffTracker_GateStatus_LogsOncePerWindow is the GH-4469
// deliverable-2 regression test: gateStatus must report shouldLog=true only
// on the FIRST observation of a given backoff window, so
// terminalCompletionChecker.HasCompletedExecution logs its DEBUG "gated" line
// once per window instead of once per ~30s poll tick for the entire
// (potentially 16-minute) cooldown.
func TestRepickBackoffTracker_GateStatus_LogsOncePerWindow(t *testing.T) {
	tr := newRepickBackoffTracker()
	key := "proj|GH-4391"

	// No drop recorded yet — not gated.
	if gated, shouldLog := tr.gateStatus(key); gated || shouldLog {
		t.Fatalf("expected a never-seen key to be ungated with no log, got gated=%v shouldLog=%v", gated, shouldLog)
	}

	tr.recordDrop(key)

	gated, shouldLog := tr.gateStatus(key)
	if !gated || !shouldLog {
		t.Fatalf("expected first gateStatus check after a drop to be gated=true shouldLog=true, got gated=%v shouldLog=%v", gated, shouldLog)
	}

	// Subsequent checks within the same window must not re-log.
	for i := 0; i < 3; i++ {
		gated, shouldLog = tr.gateStatus(key)
		if !gated {
			t.Fatalf("check %d: expected key to remain gated within its backoff window", i)
		}
		if shouldLog {
			t.Fatalf("check %d: expected shouldLog=false for repeat checks within the same window", i)
		}
	}
}

// TestRepickBackoffTracker_GateStatus_ResetsLogFlagOnNewWindow verifies that
// once a backoff window expires, the next drop's new window logs once again
// rather than staying permanently silenced from the prior window.
func TestRepickBackoffTracker_GateStatus_ResetsLogFlagOnNewWindow(t *testing.T) {
	tr := newRepickBackoffTracker()
	key := "proj|GH-4391b"

	tr.recordDrop(key)
	if gated, shouldLog := tr.gateStatus(key); !gated || !shouldLog {
		t.Fatalf("expected first window to be gated+logged, got gated=%v shouldLog=%v", gated, shouldLog)
	}

	// Force the window to have already elapsed.
	tr.mu.Lock()
	tr.entries[key].nextAllowedAt = time.Now().Add(-time.Second)
	tr.mu.Unlock()

	if gated, shouldLog := tr.gateStatus(key); gated || shouldLog {
		t.Fatalf("expected an elapsed window to report ungated with no log, got gated=%v shouldLog=%v", gated, shouldLog)
	}

	// A fresh drop starts a new window that must log once again.
	tr.recordDrop(key)
	if gated, shouldLog := tr.gateStatus(key); !gated || !shouldLog {
		t.Fatalf("expected the new window to be gated+logged again, got gated=%v shouldLog=%v", gated, shouldLog)
	}
}

// TestRepickBackoffTracker_GateStatus_HydratesFromPersister verifies a fresh
// tracker (simulating a restart) whose map has never seen the key still
// correctly reports it as gated when the persister holds a live cooldown —
// mirroring TestRepickBackoffTracker_HydratesFromPersisterAfterRestart but
// for the gate-check path terminalCompletionChecker uses.
func TestRepickBackoffTracker_GateStatus_HydratesFromPersister(t *testing.T) {
	key := "proj|GH-4391c"
	persist := &fakeRepickBackoffPersister{
		consecutiveDrops: 2,
		nextAllowedAt:    time.Now().Add(5 * time.Minute),
		found:            true,
	}

	tr := newRepickBackoffTracker()
	tr.setPersister(persist)

	gated, shouldLog := tr.gateStatus(key)
	if !gated || !shouldLog {
		t.Fatalf("expected a restarted tracker to hydrate the persisted cooldown as gated+logged, got gated=%v shouldLog=%v", gated, shouldLog)
	}
}

// TestRepickBackoffTracker_RecordSuccessClearsPersister verifies
// recordSuccess clears the persister's state, not just the in-memory map —
// otherwise a restart right after a successful dispatch would rehydrate the
// stale pre-success cooldown.
func TestRepickBackoffTracker_RecordSuccessClearsPersister(t *testing.T) {
	tr := newRepickBackoffTracker()
	persist := &fakeRepickBackoffPersister{}
	tr.setPersister(persist)

	key := "proj|GH-4370"
	tr.recordDrop(key)
	tr.recordDrop(key)
	tr.recordSuccess(key)

	if persist.found {
		t.Error("expected recordSuccess to clear the persister's state")
	}
}

// TestRecordClaimLostDrop_LiveOwnerNotCounted covers GH-6171: a claim lost to a
// live owner (queued/pending/running/decomposed) is a task waiting its turn,
// not a terminal drop — it counts nothing, so the three-drop pilot-label strip
// never fires. Drops against a terminal owner count as before.
func TestRecordClaimLostDrop_LiveOwnerNotCounted(t *testing.T) {
	const pilotLabel = "pilot"
	labels := []string{pilotLabel}

	for _, owner := range []string{"queued", "pending", "running", "decomposed"} {
		t.Run("live owner "+owner, func(t *testing.T) {
			tr := newRepickBackoffTracker()
			for i := 0; i < terminalDropPilotStripThreshold; i++ {
				drops, counted := tr.recordClaimLostDropForOwner("k", owner)
				if counted || drops != 0 {
					t.Fatalf("drop %d against owner %q: drops=%d counted=%v, want 0/false", i+1, owner, drops, counted)
				}
			}
			_, _, claimLost, _ := tr.gateDetail("k")
			if claimLost != 0 {
				t.Errorf("claimLostDrops = %d, want 0", claimLost)
			}
			if shouldStripPilotAfterTerminalDrops(claimLost, "open", labels, pilotLabel) {
				t.Error("pilot label must be kept when every drop was against a live owner")
			}
			if !tr.allow("k") {
				t.Error("a live-owner drop must not arm the backoff window")
			}
		})
	}

	for _, owner := range []string{"failed", "stalled", "completed", "needs_human", "superseded", "canceled", ""} {
		t.Run("terminal or unknown owner "+owner, func(t *testing.T) {
			tr := newRepickBackoffTracker()
			var drops int
			for i := 0; i < terminalDropPilotStripThreshold; i++ {
				var counted bool
				drops, counted = tr.recordClaimLostDropForOwner("k", owner)
				if !counted {
					t.Fatalf("drop %d against owner %q was not counted", i+1, owner)
				}
			}
			if drops != terminalDropPilotStripThreshold {
				t.Errorf("drops = %d, want %d", drops, terminalDropPilotStripThreshold)
			}
			if !shouldStripPilotAfterTerminalDrops(drops, "open", labels, pilotLabel) {
				t.Error("pilot label must be stripped after repeated drops against a terminal owner")
			}
		})
	}
}

// TestShouldUnwindGithubInProgressLabel_LiveOwnerKept covers GH-6171: a dropped
// pickup whose claim belongs to a live owner leaves the in-progress label alone.
func TestShouldUnwindGithubInProgressLabel_LiveOwnerKept(t *testing.T) {
	gated := &HandlerResult{Error: executor.ErrDispatchGated}
	if !shouldUnwindGithubInProgressLabel(true, gated, false) {
		t.Fatal("a gated drop with no live owner must still unwind")
	}
	liveOwner := &HandlerResult{Error: executor.ErrDispatchGated, ClaimLostLiveOwner: true}
	if shouldUnwindGithubInProgressLabel(true, liveOwner, false) {
		t.Error("a gated drop against a live owner must keep the label")
	}
}

// TestRepickBackoffTracker_RecordParkSetsWaitKeepsCounts covers GH-7188: a
// park sets the wait in memory and in the persisted row and changes neither
// count, for a new key, for a key with counts, and right after a restart.
func TestRepickBackoffTracker_RecordParkSetsWaitKeepsCounts(t *testing.T) {
	const key = "proj|GH-7188"
	const wait = 7 * time.Minute

	tests := []struct {
		name          string
		persist       *fakeRepickBackoffPersister
		setup         func(tr *repickBackoffTracker)
		wantDrops     int
		wantClaimLost int
	}{
		{name: "new key", persist: &fakeRepickBackoffPersister{}},
		{
			name:    "key with counts in memory",
			persist: &fakeRepickBackoffPersister{},
			setup: func(tr *repickBackoffTracker) {
				tr.recordDrop(key)
				tr.recordDrop(key)
				tr.recordClaimLostDrop(key)
			},
			wantDrops:     2,
			wantClaimLost: 1,
		},
		{
			name: "counts only in the persisted row",
			persist: &fakeRepickBackoffPersister{
				consecutiveDrops: 4, found: true, claimLostDrops: 2, claimLostFound: true,
			},
			wantDrops:     4,
			wantClaimLost: 2,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tr := newRepickBackoffTracker()
			tr.setPersister(tt.persist)
			if tt.setup != nil {
				tt.setup(tr)
			}

			before := time.Now()
			tr.recordPark(key, wait)
			after := time.Now()

			if tr.allow(key) {
				t.Error("expected key to be blocked after a park")
			}
			next := tr.entries[key].nextAllowedAt
			if next.Before(before.Add(wait)) || next.After(after.Add(wait)) {
				t.Errorf("nextAllowedAt = %v, want now + %v", next, wait)
			}
			if !tt.persist.found || !tt.persist.nextAllowedAt.Equal(next) {
				t.Errorf("persisted next_allowed_at = %v (found=%v), want %v", tt.persist.nextAllowedAt, tt.persist.found, next)
			}
			_, drops, claimLost, _ := tr.gateDetail(key)
			if drops != tt.wantDrops || claimLost != tt.wantClaimLost {
				t.Errorf("in memory: consecutiveDrops=%d claimLostDrops=%d, want %d and %d", drops, claimLost, tt.wantDrops, tt.wantClaimLost)
			}
			if tt.persist.consecutiveDrops != tt.wantDrops || tt.persist.claimLostDrops != tt.wantClaimLost {
				t.Errorf("persisted: consecutive_drops=%d claim_lost_drops=%d, want %d and %d", tt.persist.consecutiveDrops, tt.persist.claimLostDrops, tt.wantDrops, tt.wantClaimLost)
			}
		})
	}
}

// TestRepickBackoffTracker_FiveParksKeepClaimLostDrops covers GH-7188: parks
// in a row never move a task toward the stop.
func TestRepickBackoffTracker_FiveParksKeepClaimLostDrops(t *testing.T) {
	tr := newRepickBackoffTracker()
	persist := &fakeRepickBackoffPersister{}
	tr.setPersister(persist)
	key := "proj|GH-7188"

	start := tr.recordClaimLostDrop(key)
	for i := 0; i < 5; i++ {
		tr.recordPark(key, repickParkWait)
	}

	_, _, claimLost, _ := tr.gateDetail(key)
	if claimLost != start || persist.claimLostDrops != start {
		t.Errorf("claimLostDrops after five parks = %d in memory, %d persisted, want %d", claimLost, persist.claimLostDrops, start)
	}
}

// TestRepickBackoffTracker_GrowingPark covers GH-7200: the wait of a parked
// issue doubles up to 16 minutes, starts again after recordSuccess and after a
// pause of more than 30 minutes, and changes no drop count.
func TestRepickBackoffTracker_GrowingPark(t *testing.T) {
	const key = "proj|GH-7200"
	tr := newRepickBackoffTracker()
	persist := &fakeRepickBackoffPersister{}
	tr.setPersister(persist)
	tr.recordDrop(key)
	tr.recordClaimLostDrop(key)

	// park records one park and checks its wait, in memory and persisted.
	park := func(step string, wantMinutes int) {
		t.Helper()
		want := time.Duration(wantMinutes) * time.Minute
		before := time.Now()
		got := tr.recordGrowingPark(key)
		after := time.Now()
		if got != want {
			t.Errorf("%s: wait = %v, want %v", step, got, want)
		}
		next := tr.entries[key].nextAllowedAt
		if next.Before(before.Add(want)) || next.After(after.Add(want)) {
			t.Errorf("%s: nextAllowedAt = %v, want now + %v", step, next, want)
		}
		if !persist.nextAllowedAt.Equal(next) {
			t.Errorf("%s: persisted next_allowed_at = %v, want %v", step, persist.nextAllowedAt, next)
		}
	}
	// endedAgo moves the end of the last wait into the past.
	endedAgo := func(d time.Duration) { tr.entries[key].nextAllowedAt = time.Now().Add(-d) }

	for i, want := range []int{2, 4, 8, 16, 16} {
		park(fmt.Sprintf("park %d", i+1), want)
		endedAgo(time.Minute) // the next offer comes soon after the wait
	}
	if _, drops, claimLost, _ := tr.gateDetail(key); drops != 1 || claimLost != 1 {
		t.Errorf("consecutiveDrops=%d claimLostDrops=%d after five parks, want both still 1", drops, claimLost)
	}
	if persist.consecutiveDrops != 1 || persist.claimLostDrops != 1 {
		t.Errorf("persisted: consecutive_drops=%d claim_lost_drops=%d, want both still 1", persist.consecutiveDrops, persist.claimLostDrops)
	}

	endedAgo(29 * time.Minute)
	park("a pause of 29 minutes", 16)
	endedAgo(31 * time.Minute)
	park("a pause of 31 minutes", 2)
	park("the park after it", 4)

	tr.recordSuccess(key)
	park("after recordSuccess", 2)
}

// TestRepickBackoffTracker_ResetClaimLostDrops covers GH-7189: the reset after
// a stop sets the claim-lost count to 0 in memory and in the persisted row,
// and keeps the consecutive drop count and the wait.
func TestRepickBackoffTracker_ResetClaimLostDrops(t *testing.T) {
	const key = "proj|GH-7189"
	next := time.Now().Add(time.Hour)

	for _, inMemory := range []bool{true, false} {
		t.Run(fmt.Sprintf("inMemory=%v", inMemory), func(t *testing.T) {
			persist := &fakeRepickBackoffPersister{
				consecutiveDrops: 4, nextAllowedAt: next, found: true,
				claimLostDrops: 3, claimLostFound: true,
			}
			tr := newRepickBackoffTracker()
			tr.setPersister(persist)
			if inMemory {
				tr.allow(key) // loads the row
			}

			tr.resetClaimLostDrops(key)

			_, drops, claimLost, ok := tr.gateDetail(key)
			if !ok || claimLost != 0 || drops != 4 {
				t.Errorf("in memory: claimLostDrops=%d consecutiveDrops=%d (ok=%v), want 0 and 4", claimLost, drops, ok)
			}
			if persist.claimLostDrops != 0 || persist.consecutiveDrops != 4 {
				t.Errorf("persisted: claim_lost_drops=%d consecutive_drops=%d, want 0 and 4", persist.claimLostDrops, persist.consecutiveDrops)
			}
			if !tr.entries[key].nextAllowedAt.Equal(next) || !persist.nextAllowedAt.Equal(next) {
				t.Errorf("wait changed: %v in memory, %v persisted, want %v", tr.entries[key].nextAllowedAt, persist.nextAllowedAt, next)
			}
		})
	}

	t.Run("unknown key", func(t *testing.T) {
		persist := &fakeRepickBackoffPersister{}
		tr := newRepickBackoffTracker()
		tr.setPersister(persist)
		tr.resetClaimLostDrops(key)
		if persist.found || len(tr.entries) != 0 {
			t.Error("a reset of an unknown key must write no state")
		}
	})
}
