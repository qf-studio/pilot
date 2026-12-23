package main

import (
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/logging"
	"github.com/qf-studio/pilot/internal/memory"
)

// GH-4376: the poller's label-removed retry heuristic (external studio-sdk
// dependency) re-admits an open issue on every poll tick with no memory of
// prior drops — evidenced by GH-91 (COMPLETED terminal execution, no status
// labels) generating a "dispatch claim lost" drop 191x in one afternoon,
// ~30s apart forever. Since that admission loop lives outside this repo, the
// throttle has to live on our side of the shared handler chokepoint
// (handleIssueGeneric): a per-issue exponential backoff that suppresses
// repeated dispatch attempts after a dropped pickup, independent of whatever
// the poller decides to re-offer next tick.
const (
	repickBackoffBaseInterval = 30 * time.Second
	// repickBackoffMaxShift caps backoff growth at base * 2^5 = base * 32.
	repickBackoffMaxShift = 5
	// repickParkWait is the wait recordPark sets for a deliberate skip
	// (GH-7189), and the first wait of recordGrowingPark. It is short, because
	// the state behind such a skip (a label, an open pull request) can end at
	// any time, and it is longer than a poll tick, so a parked issue does not
	// cost API calls on each one.
	repickParkWait = 2 * time.Minute
	// repickParkMaxShift caps the wait of recordGrowingPark at
	// repickParkWait * 2^3 = 16 minutes (GH-7200).
	repickParkMaxShift = 3
	// repickParkResetAfter is the pause after the last wait of a key that
	// starts the wait of recordGrowingPark again at repickParkWait (GH-7200):
	// nothing offered the issue in that time, so the next park is a new one.
	repickParkResetAfter       = 30 * time.Minute
	repickBackoffWarnThreshold = 5 // consecutive drops before escalating to WARN

	// repickLoopBreakerThreshold is the consecutive-drop count (GH-4469) at
	// which handleIssueGeneric fires a single WARNING alert naming the task,
	// on top of the ordinary Warn-level log escalation at
	// repickBackoffWarnThreshold. By this point the exponential backoff has
	// already been capped (repickBackoffMaxShift) for several drops, so the
	// task is being silently re-offered every ~16 minutes rather than every
	// 30s — still worth paging an operator about, since GH-4391 accumulated
	// this pattern for two days before anyone noticed.
	repickLoopBreakerThreshold = 10
)

// repickBackoffEntry tracks one task_id/project_path pair's cooldown state.
type repickBackoffEntry struct {
	consecutiveDrops int
	// claimLostDrops (GH-4540/TASK-421) counts dispatch attempts refused
	// because the task was already active or already terminally done — a
	// non-failure, tracked separately from consecutiveDrops so it grows the
	// shared backoff cooldown window (nextAllowedAt) for throttling purposes
	// without ever feeding dispatcherRepickHardCap's gating counter.
	claimLostDrops int
	nextAllowedAt  time.Time
	// gateLogged records whether the current backoff window has already
	// emitted its once-per-window DEBUG "gated" log line (GH-4469 deliverable
	// 2) — set by gateStatus, cleared once nextAllowedAt passes so the next
	// window logs exactly once again.
	gateLogged bool
	// parks counts the skips that recordGrowingPark recorded in a row
	// (GH-7200). It is no drop count and is not persisted: after a daemon start
	// the wait begins again at repickParkWait.
	parks int
}

// repickBackoffPersister durably mirrors the tracker's in-memory entries
// (GH-4394). Implemented by *executor.Dispatcher, which proxies to the
// store's repick_backoff table. A nil persister (e.g. in the tracker's own
// unit tests, or before the dispatcher is wired) makes the tracker behave
// exactly as it did pre-GH-4394: pure in-memory, reset on restart.
type repickBackoffPersister interface {
	RepickBackoffState(key string) (consecutiveDrops int, nextAllowedAt time.Time, found bool, err error)
	SetRepickBackoffState(key string, consecutiveDrops int, nextAllowedAt time.Time) error
	ClearRepickBackoffState(key string) error
	// ClaimLostDropCount and SetClaimLostBackoff (GH-4540/TASK-421) persist
	// the claim-lost sibling counter recordClaimLostDrop grows — mirroring
	// the three methods above but never touching consecutive_drops, the
	// column beginWithGenerationRetry gates dispatcherRepickHardCap on.
	ClaimLostDropCount(key string) (count int, found bool, err error)
	SetClaimLostBackoff(key string, claimLostDrops int, nextAllowedAt time.Time) error
}

// repickBackoffTracker throttles repeated dispatch attempts for the same task
// after a dropped pickup (claim lost, or a completed-but-open issue the
// poller re-admitted despite terminal ledger evidence). Backoff grows
// exponentially per consecutive drop and is capped at
// repickBackoffBaseInterval * 2^repickBackoffMaxShift.
//
// GH-4394: state is mirrored to persist (when wired) so a daemon restart or
// a shadow-DB split-brain doesn't silently reset a task's cooldown to zero
// mid-storm — the in-memory map remains the hot-path cache, but the durable
// copy is what a fresh process (or a fresh check after the first process
// crashed) rehydrates from.
type repickBackoffTracker struct {
	mu      sync.Mutex
	entries map[string]*repickBackoffEntry
	persist repickBackoffPersister
}

func newRepickBackoffTracker() *repickBackoffTracker {
	return &repickBackoffTracker{entries: make(map[string]*repickBackoffEntry)}
}

// setPersister wires (or rewires) the durable backing store. Safe to call
// repeatedly — newPollerExecutionChecker calls it with the store before a
// GitHub poller starts (GH-7200), and handleIssueGeneric calls it on every
// invocation with the current deps.Dispatcher (the same table), which is
// idempotent for the common case (the same dispatcher instance for the process
// lifetime) and correctly picks up a new dispatcher in tests that construct a
// fresh one per test.
func (t *repickBackoffTracker) setPersister(p repickBackoffPersister) {
	t.mu.Lock()
	t.persist = p
	t.mu.Unlock()
}

// hydrate loads key's persisted state into the in-memory cache on first
// touch (e.g. right after a restart, before this process has recorded any
// drop of its own for key). Must be called with t.mu held.
func (t *repickBackoffTracker) hydrateLocked(key string) *repickBackoffEntry {
	if t.persist == nil {
		return nil
	}
	consecutiveDrops, nextAllowedAt, found, err := t.persist.RepickBackoffState(key)
	if err != nil {
		logging.WithComponent("dispatch").Warn("failed to load persisted repick backoff state",
			slog.String("key", key), slog.Any("error", err))
		return nil
	}
	if !found {
		return nil
	}
	// GH-4540/TASK-421: also rehydrate the claim-lost sibling counter so a
	// fresh process (or a fresh check after a restart) resumes the correct
	// escalation/loop-breaker count instead of starting back at zero — a
	// separate read since it lives in its own column, mirroring how
	// StallDropCount is read independently on the dispatcher side.
	claimLostDrops, _, clErr := t.persist.ClaimLostDropCount(key)
	if clErr != nil {
		logging.WithComponent("dispatch").Warn("failed to load persisted claim-lost drop count",
			slog.String("key", key), slog.Any("error", clErr))
	}
	e := &repickBackoffEntry{consecutiveDrops: consecutiveDrops, claimLostDrops: claimLostDrops, nextAllowedAt: nextAllowedAt}
	t.entries[key] = e
	return e
}

// allow reports whether a dispatch attempt for key may proceed now — false
// while key is still within its backoff window from a prior drop.
func (t *repickBackoffTracker) allow(key string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.entries[key]
	if !ok {
		e = t.hydrateLocked(key)
		if e == nil {
			return true
		}
	}
	return !time.Now().Before(e.nextAllowedAt)
}

// gateStatus reports whether key is currently within its backoff window
// (gated) and, if so, whether the caller should emit its once-per-window
// DEBUG log line (GH-4469 deliverable 2) — true only the first time
// gateStatus observes this window as gated, false on every subsequent poll
// tick until the window expires and a new one begins.
func (t *repickBackoffTracker) gateStatus(key string) (gated bool, shouldLog bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.entries[key]
	if !ok {
		e = t.hydrateLocked(key)
		if e == nil {
			return false, false
		}
	}
	if time.Now().Before(e.nextAllowedAt) {
		shouldLog = !e.gateLogged
		e.gateLogged = true
		return true, shouldLog
	}
	e.gateLogged = false
	return false, false
}

// gateDetail returns the diagnostic detail behind a gated key — how long the
// cooldown has left and the drop counters that grew it — for callers that
// need to explain WHY a backoff-gated skip happened, not just that it did
// (GH-5230). It is a pure read: it does not touch gateLogged or persist
// state, so it is safe to call every time gateStatus reports gated, on every
// poll tick, without disturbing gateStatus's own once-per-window bookkeeping.
// ok is false if key has no in-memory entry (already expired/cleared, or
// never armed) — callers should treat that as "nothing to report".
func (t *repickBackoffTracker) gateDetail(key string) (remaining time.Duration, consecutiveDrops int, claimLostDrops int, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, found := t.entries[key]
	if !found {
		return 0, 0, 0, false
	}
	remaining = time.Until(e.nextAllowedAt)
	if remaining < 0 {
		remaining = 0
	}
	return remaining, e.consecutiveDrops, e.claimLostDrops, true
}

// recordDrop registers a dropped pickup for key, extending its backoff window
// exponentially (capped), and returns the new consecutive-drop count so the
// caller can decide whether to escalate its log level / fire a metric.
func (t *repickBackoffTracker) recordDrop(key string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.entries[key]
	if !ok {
		e = t.hydrateLocked(key)
		if e == nil {
			e = &repickBackoffEntry{}
			t.entries[key] = e
		}
	}
	e.consecutiveDrops++
	shift := e.consecutiveDrops - 1
	if shift > repickBackoffMaxShift {
		shift = repickBackoffMaxShift
	}
	e.nextAllowedAt = time.Now().Add(repickBackoffBaseInterval * time.Duration(uint64(1)<<uint(shift)))
	if t.persist != nil {
		if err := t.persist.SetRepickBackoffState(key, e.consecutiveDrops, e.nextAllowedAt); err != nil {
			logging.WithComponent("dispatch").Warn("failed to persist repick backoff state",
				slog.String("key", key), slog.Any("error", err))
		}
	}
	return e.consecutiveDrops
}

// recordClaimLostDrop registers a dispatch attempt for key that was refused
// because the task was already active (queued/running) or already
// terminally done — a non-failure (GH-4540/TASK-421). Unlike recordDrop,
// this does NOT grow consecutiveDrops (the counter beginWithGenerationRetry
// gates dispatcherRepickHardCap on), so a task refused for either of these
// reasons — however many times, however long it waits — can never be pushed
// toward the hard cap on that basis alone. It still grows the same
// exponential backoff window (nextAllowedAt) recordDrop does, so a task that
// keeps getting redundantly re-offered is still throttled the way TASK-413
// intends, just via an independent counter.
func (t *repickBackoffTracker) recordClaimLostDrop(key string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.entries[key]
	if !ok {
		e = t.hydrateLocked(key)
		if e == nil {
			e = &repickBackoffEntry{}
			t.entries[key] = e
		}
	}
	e.claimLostDrops++
	shift := e.claimLostDrops - 1
	if shift > repickBackoffMaxShift {
		shift = repickBackoffMaxShift
	}
	e.nextAllowedAt = time.Now().Add(repickBackoffBaseInterval * time.Duration(uint64(1)<<uint(shift)))
	if t.persist != nil {
		if err := t.persist.SetClaimLostBackoff(key, e.claimLostDrops, e.nextAllowedAt); err != nil {
			logging.WithComponent("dispatch").Warn("failed to persist claim-lost backoff state",
				slog.String("key", key), slog.Any("error", err))
		}
	}
	return e.claimLostDrops
}

// recordPark sets the next try for key to now plus wait and changes no count
// (GH-7188): neither claimLostDrops nor consecutiveDrops. It is for a
// deliberate skip before the dispatch (the issue is parked, no longer
// eligible, or has an open pull request). Such a skip is no lost claim: when
// it grew claimLostDrops, a ticket parked for days reached a count far above
// terminalDropPilotStripThreshold, and the first refused dispatch after a
// person started it again fired the stop.
func (t *repickBackoffTracker) recordPark(key string, wait time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.parkLocked(key, t.entryLocked(key), wait)
}

// recordGrowingPark is recordPark with a wait that grows (GH-7200):
// repickParkWait for the first park of key, twice the last wait for each next
// one, 16 minutes at most. It is for a skip in the handler, after the pre-flight
// judge ran: with a flat wait a parked issue cost a model call every two
// minutes for as long as it stayed parked. It returns the wait.
//
// The wait starts again at repickParkWait after recordSuccess, and when the last
// wait of key ended more than repickParkResetAfter ago. A wait that openWait
// ended has no end time and counts as one that ended long ago.
func (t *repickBackoffTracker) recordGrowingPark(key string) time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	e := t.entryLocked(key)
	if time.Since(e.nextAllowedAt) > repickParkResetAfter {
		e.parks = 0
	}
	wait := repickParkWait << min(e.parks, repickParkMaxShift)
	e.parks++
	t.parkLocked(key, e, wait)
	return wait
}

// entryLocked returns the entry of key: the one in memory, else the persisted
// one, else a new one. Must be called with t.mu held.
func (t *repickBackoffTracker) entryLocked(key string) *repickBackoffEntry {
	if e, ok := t.entries[key]; ok {
		return e
	}
	if e := t.hydrateLocked(key); e != nil {
		return e
	}
	e := &repickBackoffEntry{}
	t.entries[key] = e
	return e
}

// parkLocked sets the next try of e, the entry of key, to now plus wait and
// persists it with the counts unchanged. Must be called with t.mu held.
func (t *repickBackoffTracker) parkLocked(key string, e *repickBackoffEntry, wait time.Duration) {
	e.nextAllowedAt = time.Now().Add(wait)
	if t.persist != nil {
		if err := t.persist.SetClaimLostBackoff(key, e.claimLostDrops, e.nextAllowedAt); err != nil {
			logging.WithComponent("dispatch").Warn("failed to persist park backoff state",
				slog.String("key", key), slog.Any("error", err))
		}
	}
}

// resetClaimLostDrops sets the claim-lost count of key to 0, in memory and in
// the persisted row, and keeps the wait and consecutiveDrops (GH-7189). The
// stop after terminalDropPilotStripThreshold refused dispatches calls it once
// the issue is out of the queue: with the old count, the first refused
// dispatch after a person started the issue again fired the stop again.
func (t *repickBackoffTracker) resetClaimLostDrops(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.entries[key]
	if !ok {
		e = t.hydrateLocked(key)
		if e == nil {
			return
		}
	}
	e.claimLostDrops = 0
	if t.persist != nil {
		if err := t.persist.SetClaimLostBackoff(key, 0, e.nextAllowedAt); err != nil {
			logging.WithComponent("dispatch").Warn("failed to persist claim-lost count reset",
				slog.String("key", key), slog.Any("error", err))
		}
	}
}

// claimLostOwnerIsLive reports whether the execution row that won the claim is
// still in flight (queued, pending, running, decomposed — anything not
// terminal). An empty status means the owner lookup failed or the claim
// vanished: unknown is NOT live, so it keeps counting as before. GH-6171.
func claimLostOwnerIsLive(ownerStatus string) bool {
	return ownerStatus != "" && !executor.IsTerminalStatus(ownerStatus)
}

// recordClaimLostDropForOwner is recordClaimLostDrop for a pickup the
// dispatcher refused because another execution owns the claim, given that
// owner's status. Only a drop against a terminal (or unknown) owner counts:
// a task that is merely waiting its turn (queued behind a serial lane, or
// behind a paused admission) is not wedged, and counting those drops walked
// pilot#6152 into the three-drop pilot-label strip without one execution
// (GH-6171). A live-owner drop increments nothing and does not touch the
// backoff window; the returned count is the unchanged current value and
// counted is false.
func (t *repickBackoffTracker) recordClaimLostDropForOwner(key, ownerStatus string) (drops int, counted bool) {
	if claimLostOwnerIsLive(ownerStatus) {
		_, _, drops, _ = t.gateDetail(key)
		return drops, false
	}
	return t.recordClaimLostDrop(key), true
}

// recordSuccess clears any backoff state for key once a dispatch actually
// proceeds (a fresh execution was queued) — the next drop, if any, starts a
// fresh backoff sequence rather than continuing to escalate.
func (t *repickBackoffTracker) recordSuccess(key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.entries, key)
	if t.persist != nil {
		if err := t.persist.ClearRepickBackoffState(key); err != nil {
			logging.WithComponent("dispatch").Warn("failed to clear persisted repick backoff state",
				slog.String("key", key), slog.Any("error", err))
		}
	}
}

// openWait ends the backoff window of key and keeps each count (GH-7072):
// the next try may run now, and consecutiveDrops, claimLostDrops and the
// other persisted counts stay as they are, so the next drop goes on from
// them and dispatcherRepickHardCap still counts every drop. The retry route
// calls it; recordSuccess would reset the counts, and an agent that retries
// after each failure would keep a task below the hard cap for ever.
//
// The persisted row is read again before the write: the dispatcher writes
// consecutive_drops to the store itself (beginWithGenerationRetry), so the
// in-memory count can be older than the row. source, when not nil, is the
// store of the row, used in place of the wired persister (GH-7087): the
// persister is set by the first handled issue, and a retry right after a
// daemon start must still clear the stored next_allowed_at.
func (t *repickBackoffTracker) openWait(key string, source repickBackoffPersister) {
	t.mu.Lock()
	defer t.mu.Unlock()
	e, ok := t.entries[key]
	if !ok {
		e = t.hydrateLocked(key)
	}
	if e != nil {
		e.nextAllowedAt = time.Time{}
		e.gateLogged = false
	}
	persist := t.persisterLocked(source)
	if persist == nil {
		return
	}
	drops, _, found, err := persist.RepickBackoffState(key)
	if err != nil {
		logging.WithComponent("dispatch").Warn("failed to read persisted repick backoff state",
			slog.String("key", key), slog.Any("error", err))
		return
	}
	if !found {
		return
	}
	if e != nil {
		e.consecutiveDrops = drops
	}
	if err := persist.SetRepickBackoffState(key, drops, time.Time{}); err != nil {
		logging.WithComponent("dispatch").Warn("failed to open persisted repick backoff state",
			slog.String("key", key), slog.Any("error", err))
	}
}

// consecutiveDropCount returns the count of consecutive drops of key, the
// counter that dispatcherRepickHardCap gates on: the larger of the
// in-memory count and the persisted one (the dispatcher writes it too).
// The persisted count is read through source when it is not nil, else
// through the wired persister (GH-7087: the persister is set by the first
// handled issue, so right after a daemon start only source sees the stored
// count). A failed read is returned, not ignored: the retry route must not
// change labels on a count that it could not read.
func (t *repickBackoffTracker) consecutiveDropCount(key string, source repickBackoffPersister) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	count := 0
	if e, ok := t.entries[key]; ok {
		count = e.consecutiveDrops
	}
	persist := t.persisterLocked(source)
	if persist == nil {
		return count, nil
	}
	drops, _, found, err := persist.RepickBackoffState(key)
	if err != nil {
		return count, fmt.Errorf("reading the repick backoff state of %s: %w", key, err)
	}
	if found && drops > count {
		count = drops
	}
	return count, nil
}

// persisterLocked returns source when it is not nil, else the wired
// persister. Must be called with t.mu held.
func (t *repickBackoffTracker) persisterLocked(source repickBackoffPersister) repickBackoffPersister {
	if source != nil {
		return source
	}
	return t.persist
}

// storeRepickBackoffPersister is the repickBackoffPersister of a store
// (GH-7087): the same repick_backoff table that *executor.Dispatcher proxies
// to, for a caller that has the store but no dispatcher.
type storeRepickBackoffPersister struct{ store *memory.Store }

func (p storeRepickBackoffPersister) RepickBackoffState(key string) (int, time.Time, bool, error) {
	return p.store.GetRepickBackoff(key)
}

func (p storeRepickBackoffPersister) SetRepickBackoffState(key string, drops int, next time.Time) error {
	return p.store.SetRepickBackoff(key, drops, next)
}

func (p storeRepickBackoffPersister) ClearRepickBackoffState(key string) error {
	return p.store.ClearRepickBackoff(key)
}

func (p storeRepickBackoffPersister) ClaimLostDropCount(key string) (int, bool, error) {
	return p.store.GetClaimLostDropCount(key)
}

func (p storeRepickBackoffPersister) SetClaimLostBackoff(key string, drops int, next time.Time) error {
	return p.store.SetClaimLostBackoff(key, drops, next)
}

// repickBackoff is the process-wide tracker consulted by handleIssueGeneric.
// A single shared instance is safe: keys are namespaced by project path, so
// tasks from different adapters/projects never collide.
var repickBackoff = newRepickBackoffTracker()

// repickBackoffKey namespaces backoff state by project path + task ID —
// task_id alone is not unique across projects (GH-4276).
func repickBackoffKey(projectPath, taskID string) string {
	return projectPath + "|" + taskID
}
