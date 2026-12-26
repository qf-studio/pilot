package executor

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/acceptance"
	"github.com/qf-studio/pilot/internal/executor/secretpatterns"
	"github.com/qf-studio/pilot/internal/logging"
	"github.com/qf-studio/pilot/internal/memory"
)

// ErrTaskAlreadyActive wraps QueueTask's duplicate-task rejection so callers
// can distinguish expected dedup (task already queued or running) from a
// genuine queueing failure via errors.Is, instead of string-matching the
// error text (GH-4008).
var ErrTaskAlreadyActive = errors.New("task already queued or running")

// ErrDispatchGated marks a HandlerResult produced by one of handleIssueGeneric's
// pre-dispatch admission gates (already-active dedup, repick backoff window,
// terminal-completion re-check) rather than a genuine execution failure
// (GH-4469). Every adapter wrapper forwards HandlerResult.Error into its
// result struct unchanged, so anything that CAN inspect the error (in-tree
// pollers, tests, future adapters) can use errors.Is(err, ErrDispatchGated) to
// tell "the dispatcher intentionally declined this tick" apart from "the
// execution actually failed" instead of inferring it from Success/PRNumber
// alone. Note the vendored github SDK poller's own unmark decision does not
// consult this field at all (it only looks at Success/PRNumber) — for that
// path GH-4469's fix is gating earlier, at terminalCompletionChecker (see
// cmd/pilot/main.go), so the gated tick never reaches handleIssueGeneric.
var ErrDispatchGated = errors.New("dispatch gated: pre-dispatch admission check declined this tick")

// terminalExecutionStatuses is every execution status WaitForExecution and
// the GH-4372 retry decider both treat as "finished" — the execution is no
// longer in flight, regardless of whether it succeeded. Kept as the single
// definition both consult so they can't drift apart.
var terminalExecutionStatuses = map[string]bool{
	"completed": true, "failed": true, "cancelled": true, "declined": true,
	"no_op": true, "rate_limited": true, "skipped": true, "stalled": true, "infra": true,
	"superseded": true,
	// "canceled" (single-L, GH-4678): the live operator-cancel value written
	// by ExecutionLifecycle.Cancel. Distinct from the dead "cancelled"
	// (double-L) above — see ExecStatusCanceled's doc comment.
	"canceled": true,
	// "needs_human" (GH-5399): holdPushedBranch's hand-off status — salvaged
	// work was pushed and is awaiting manual review. No longer in flight.
	"needs_human": true,
}

// isTerminalExecutionStatus reports whether status is one of
// terminalExecutionStatuses.
func isTerminalExecutionStatus(status string) bool {
	return terminalExecutionStatuses[status]
}

// terminalByDesignExecutionStatuses is the subset of terminalExecutionStatuses
// that represent an execution deliberately not carried out — the work was
// correctly declined/abandoned, not botched — as opposed to a genuine
// failure. GH-4794: a superseded execution (issue closed before/during
// pickup, see the pickup-time and pre-PR revalidation guards below) or a
// canceled one (operator-initiated via `pilot task cancel`) is the success
// path for "this work is no longer wanted", not a failure. Post-execution
// classification (cmd/pilot/handler_common.go's handleIssueGeneric and the
// per-adapter translations in cmd/pilot/handlers.go) consults this so these
// statuses never produce a failure report/alert or trigger a vendored-SDK
// poller's "no PR, unmarking for retry" branch.
//
// GH-5399: needs_human joins this set for the same reason. holdPushedBranch
// already pushed the salvaged branch and posted its own hand-off comment —
// treating it as a genuine failure here would stack a duplicate
// "❌ Pilot execution failed" comment/TaskFailed alert on top of that, and
// would let the vendored SDK poller unmark the issue for a retry that
// HasTerminalCompletion/nextRetryGeneration have already decided not to grant.
var terminalByDesignExecutionStatuses = map[string]bool{
	string(ExecStatusSuperseded): true,
	string(ExecStatusCanceled):   true,
	string(ExecStatusNeedsHuman): true,
}

// IsTerminalByDesignStatus reports whether status is a terminal-by-design
// non-failure (superseded, canceled, or needs_human) rather than a genuine
// completion or failure.
func IsTerminalByDesignStatus(status string) bool {
	return terminalByDesignExecutionStatuses[status]
}

// IsNoArtifactExplainedOutcome reports whether outcome (an ExecutionResult's
// Outcome field, or a persisted execution's status) explains an absent
// commit/PR by design rather than by anomaly. GH-4817 (TASK-459 Phase 3):
// consumers that infer failure from "no commit, no PR" alone (GH-3053's
// GitLab demotion, the CLI's no-artifact check) must consult this first —
// a no_op row deliberately produced no deliverable, and superseded/canceled
// rows are covered by IsTerminalByDesignStatus. What a *completed* row with
// no artifact means beyond that is TASK-460; this helper does not expand
// into it.
func IsNoArtifactExplainedOutcome(outcome string) bool {
	return outcome == string(ExecStatusNoOp) || IsTerminalByDesignStatus(outcome)
}

// DispatcherConfig configures the task dispatcher behavior.
type DispatcherConfig struct {
	// StaleTaskDuration is a backwards-compat alias for StaleRunningThreshold.
	// Deprecated: use StaleRunningThreshold instead.
	StaleTaskDuration time.Duration

	// StaleRunningThreshold is how long a "running" task can remain before
	// it is considered orphaned and marked failed. Default: 30 minutes.
	StaleRunningThreshold time.Duration

	// StaleQueuedThreshold is how long a "queued" task can remain without
	// being picked up before it is considered stuck and marked failed.
	// Default: 5 minutes.
	StaleQueuedThreshold time.Duration

	// StaleRecoveryInterval is how often the periodic stale-recovery loop
	// runs. Default: 5 minutes.
	StaleRecoveryInterval time.Duration

	// OrphanedClaimGraceWindow is how long an execution_claims row may sit
	// with no matching executions row before it is reaped as orphaned
	// (GH-5273). Must comfortably exceed the ordinary claim-then-write
	// latency (ClaimExecution succeeding, then SaveExecution landing —
	// normally microseconds) so a claim that is merely mid-write is never
	// mistaken for one whose owner died before writing it. Default: 10
	// minutes.
	OrphanedClaimGraceWindow time.Duration

	// BasePresenceHoldMaxCycles bounds how many consecutive claim-path
	// held cycles (GH-5045/GH-5052: an explicit "Depends on: #N" ref still
	// an open PR — directly, or via an issue whose attached PR is still
	// open-unmerged — or a referenced file path missing from the default
	// branch) a task can accumulate before ProjectWorker.processQueue
	// escalates by applying the pilot-needs-human label and parking the
	// row (dequeued via ExecStatusSkipped) so the queue head advances.
	// Generous default (20) — a held task is retried only when the
	// project's worker is signalled again (a new poll tick, a new task
	// queued for the same project, or the periodic stale-recovery loop),
	// not on a tight timer, so this is meant to tolerate a genuinely slow
	// prerequisite landing rather than churn through cycles quickly.
	BasePresenceHoldMaxCycles int
}

// DefaultDispatcherConfig returns default dispatcher settings.
func DefaultDispatcherConfig() *DispatcherConfig {
	return &DispatcherConfig{
		StaleRunningThreshold:     30 * time.Minute,
		StaleQueuedThreshold:      5 * time.Minute,
		StaleRecoveryInterval:     5 * time.Minute,
		OrphanedClaimGraceWindow:  10 * time.Minute,
		BasePresenceHoldMaxCycles: 20,
	}
}

// resolveDefaults fills zero-valued fields with sensible defaults and
// applies the StaleTaskDuration backwards-compat alias.
func (c *DispatcherConfig) resolveDefaults() {
	// Backwards compat: if only the deprecated field is set, use it.
	if c.StaleRunningThreshold == 0 && c.StaleTaskDuration > 0 {
		c.StaleRunningThreshold = c.StaleTaskDuration
	}
	if c.StaleRecoveryInterval == 0 {
		c.StaleRecoveryInterval = 5 * time.Minute
	}
	if c.OrphanedClaimGraceWindow == 0 {
		c.OrphanedClaimGraceWindow = 10 * time.Minute
	}
	if c.BasePresenceHoldMaxCycles == 0 {
		c.BasePresenceHoldMaxCycles = 20
	}
}

// Dispatcher manages task queuing and per-project workers.
// It ensures that tasks for the same project are executed serially
// while allowing parallel execution across different projects.
// Progress updates are emitted via runner.EmitProgress() so they
// flow through the same callback path as execution progress.
type Dispatcher struct {
	config *DispatcherConfig
	store  *memory.Store
	runner *Runner
	// liveness answers "is this task executing in this process?" for the
	// stale-running reaper and claim reaper (GH-5878). Backed by the runner's
	// registry; nil (no runner) keeps the pre-GH-5878 behaviour.
	liveness   liveExecutionRegistry
	decomposer *TaskDecomposer           // Optional task decomposer
	workers    map[string]*ProjectWorker // key: project path
	mu         sync.RWMutex
	// maxRunsFn returns the run limit of a project (GH-6824, TASK-664):
	// config.EffectiveMaxConcurrentRuns in production. ensureWorker asks it
	// once per new worker. Guarded by mu; nil gives every worker 1.
	maxRunsFn func(projectPath string) int
	// bootRequeued holds the project paths of claimed queued/pending rows
	// reconcileOrphanedExecutions left in place at boot (GH-6177);
	// signalBootRequeued wakes their workers once the workers exist.
	bootRequeued []string
	log          *slog.Logger
	ctx          context.Context
	cancel       context.CancelFunc
	wg           sync.WaitGroup

	// dispatchMu serializes QueueTask's duplicate-task check + executions-row
	// insert (GH-4347). The two steps were separate, unlocked store calls
	// (IsTaskQueued SELECT, then queueSingleTask/queueDecomposedTask's INSERT
	// via ExecutionLifecycle.Begin) — two goroutines racing QueueTask for the
	// same task_id/project_path (e.g. the SDK poller's concurrent per-issue
	// goroutines, or a poll tick overlapping epic sub-issue creation) could
	// both observe "not queued" before either row landed, producing two
	// executions rows and two live dispatches for one task. Held for the
	// whole check-then-act region below; cheap (a couple of SQLite queries),
	// so serializing it dispatcher-wide does not bottleneck actual task
	// execution, which is unaffected by this lock.
	dispatchMu sync.Mutex

	// admissionPaused, when true, stops every ProjectWorker from picking up a
	// new queued task — GetQueuedTasksForProject is never called while paused
	// — but never touches a task that is already running; that task's own
	// processQueue iteration runs to completion normally. QueueTask (and
	// therefore pollers/retries) is unaffected, so queued rows keep arriving
	// and simply sit until admission resumes.
	//
	// GH-4683: a self-upgrade drain used to wait for "all active executions
	// (running + queued)" while nothing stopped the dispatcher from admitting
	// more work mid-drain — on a busy box the queue never emptied and every
	// drain attempt timed out (the v2.252.0 rollout incident). PauseAdmission
	// is now called before the drain wait starts, so the wait only has to
	// outlast whatever is already running.
	//
	// Shared by pointer with every ProjectWorker (see ensureWorker) so one
	// Dispatcher-level flag gates every project's queue.
	admissionPaused *atomic.Bool

	// admissionPauseMu guards admissionPauseOwners below. Separate from mu
	// (which guards workers) — pause/resume never needs to be atomic with
	// worker-map mutation, and keeping it separate avoids coupling this
	// GH-4792 addition to mu's existing lock-ordering rules.
	admissionPauseMu sync.Mutex
	// admissionPauseOwners tracks which callers currently hold admission
	// paused. GH-4792: PauseAdmission originally had exactly one caller (the
	// GH-4683 self-upgrade drain) sharing one bool; the platform-outage
	// breaker is a second, independent pauser. Reference-counting by owner
	// key (not by call count) means admission only truly resumes once every
	// owner that paused it has released — one owner's ResumeAdmissionFor can
	// never undo another owner's still-active pause. admissionPaused above
	// mirrors len(admissionPauseOwners) > 0 so ProjectWorker.processQueue's
	// hot-path check stays a lock-free atomic load.
	admissionPauseOwners map[string]bool

	// usageLimitMu guards the usage-limit pause state below (GH-5862). Held
	// across PauseAdmissionFor/ResumeAdmissionFor, never the reverse.
	usageLimitMu       sync.Mutex
	usageLimitResumeAt time.Time  // zero when the usage-limit owner is not set
	usageLimitGen      uint64     // bumped per (re)arm so a stale timer is a no-op
	usageLimitTimer    pauseTimer // pending resume
	// usageLimitFallbackMu makes "the subscription is in force" and the
	// fallback override install (or the pause the failed fallback arms) one
	// step, per daemon (GH-6073). Lock order: usageLimitFallbackMu, then
	// usageLimitMu.
	usageLimitFallbackMu sync.Mutex
	// clock is the usage-limit pause's time seam; nil means the real clock.
	clock pauseClock

	// Billing-key admission state (GH-6016); see billing_admission.go.
	billingMu       sync.Mutex
	billingHeld     bool
	billingGen      uint64
	billingTimer    pauseTimer
	billingLastErr  error
	billingCreds    map[string]*BillingCredential // execID -> credential awaiting its worker
	billingResolver *BillingResolver              // test seam; nil builds one from config

	// Runtime billing-mode override (GH-6052); see billing_override.go.
	billingOverrideMu    sync.Mutex
	billingOverrideState *billingOverrideState       // nil when the config decides
	billingOverrideGen   uint64                      // bumped per (re)arm and clear so a stale expiry is a no-op
	billingOverrideTimer pauseTimer                  // pending expiry
	billingObserver      func(BillingOverrideStatus) // GH-6053: told after every switch (dashboard chip)
}

// NewDispatcher creates a new task dispatcher.
func NewDispatcher(store *memory.Store, runner *Runner, config *DispatcherConfig) *Dispatcher {
	if config == nil {
		config = DefaultDispatcherConfig()
	}
	config.resolveDefaults()

	ctx, cancel := context.WithCancel(context.Background())

	d := &Dispatcher{
		config:          config,
		store:           store,
		runner:          runner,
		workers:         make(map[string]*ProjectWorker),
		log:             logging.WithComponent("dispatcher"),
		ctx:             ctx,
		cancel:          cancel,
		admissionPaused: &atomic.Bool{},
	}

	// GH-4536 (TASK-419): wire the self-owned-queued-child takeover mechanism
	// into the Runner so reconcileChildOutcome (epic.go) can break the
	// structural self-deadlock instead of polling forever. nil runner is only
	// used by tests exercising Dispatcher in isolation.
	if runner != nil {
		runner.setReclaimSelfOwnedQueuedChildFn(d.reclaimSelfOwnedQueuedChild)
		d.liveness = runner
	}

	return d
}

// liveExecutionRegistry reports whether a task is executing in this process.
// *Runner satisfies it via IsRunning; tests substitute a fake.
type liveExecutionRegistry interface {
	IsRunning(taskID string) bool
}

// isExecutionLive reports whether the runner holds taskID in this process.
// GH-5878: a row older than StaleRunningThreshold is not stale if its run is
// still going (quality gates alone can take 20–36 minutes).
func (d *Dispatcher) isExecutionLive(taskID string) bool {
	return d.liveness != nil && d.liveness.IsRunning(taskID)
}

// SetDecomposer sets the task decomposer for auto-splitting complex tasks.
// If set, complex tasks meeting the decomposition criteria will be split
// into subtasks before queuing.
func (d *Dispatcher) SetDecomposer(decomposer *TaskDecomposer) {
	d.decomposer = decomposer
}

// SetMaxConcurrentRunsFn sets the function that gives the run limit of a
// project (GH-6824). A worker created after the call asks it for its project
// path; the result is clamped to 1..maxWorkerRuns. A nil fn gives every new
// worker 1. A worker that exists keeps its limit.
func (d *Dispatcher) SetMaxConcurrentRunsFn(fn func(projectPath string) int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.maxRunsFn = fn
}

// Start initializes the dispatcher, recovers stale tasks, and launches the
// periodic stale-recovery loop. The provided context controls the loop lifetime.
func (d *Dispatcher) Start(ctx context.Context) error {
	d.log.Info("Starting dispatcher")

	// GH-6052: restore the persisted billing-mode override before any
	// admission can run.
	d.loadBillingOverride()

	// GH-4392: reconcile dead-owner claimed executions before any other
	// recovery/adoption step and before any worker exists for this process.
	// See reconcileOrphanedExecutions's doc comment for why this runs first
	// and why it is scoped to claimed rows only (leaves GH-3732 restart
	// adoption below untouched for genuinely-continuing queued work).
	d.reconcileOrphanedExecutions()

	// Recover stale RUNNING tasks first, before queue adoption below creates
	// any workers — hasLiveWorker must reflect "nothing alive yet" for this
	// pass, exactly as before GH-3732 (crashed-worker recovery is unchanged
	// and out of scope for this fix).
	d.recoverStaleRunningTasks()

	// GH-3732: re-adopt projects that still have queued rows in SQLite. Only
	// the in-memory workers map was lost on restart — recreating a worker per
	// project lets Signal() drain the existing FIFO queue instead of the
	// stale-queued reap below wrongly failing tasks that are simply waiting
	// their turn (GH-3714/3715/3716 incident).
	//
	// GH-3788: adoptQueuedProjects reports whether it could actually read the
	// queued project paths. adoptQueuedProjects calls ensureWorker()
	// synchronously per project, and ensureWorker inserts into the workers
	// map under the same lock it holds for the rest of the call — so on
	// success, every project with a queued row already has a live worker by
	// the time recoverStaleQueuedTasks runs, regardless of goroutine
	// scheduling. But if the SQLite query itself fails (e.g. the store isn't
	// ready yet at boot), adoption silently adopts zero projects and the
	// stale-queued reap below would then treat every queued row as an orphan
	// — reproducing the exact "no worker picked up" mass-reap this issue
	// tracks. Skip this boot's reap pass in that case; the periodic loop
	// still catches genuine orphans on the next tick.
	adopted := d.adoptQueuedProjects()

	// GH-6177: wake the lane of every claimed queued row the boot reconcile
	// left queued, so it drains on the first cycle.
	d.signalBootRequeued()

	// Recover queued tasks that still have no worker after adoption — genuine
	// orphans only (e.g. a duplicate of an already-completed task, or a
	// project removed from config). See
	// TestDispatcher_BootWithQueuedRows_FIFODrainNoStaleReap for regression
	// coverage of N queued rows across multiple projects at boot, and
	// TestDispatcher_AdoptQueuedProjects_ReportsFailureWithoutAdopting for the
	// failed-adoption guard above.
	if adopted {
		d.recoverStaleQueuedTasks()
	} else {
		d.log.Warn("Skipping boot-time stale-queued reap — queue adoption failed, cannot tell adopted projects from orphans; genuine orphans will still be caught by the periodic stale-recovery loop")
	}

	// GH-2428: warn when the last batch of completed runs has no token
	// telemetry. A persistent gap means the backend's usage events aren't
	// being parsed — cost reporting and per-task budgets silently degrade.
	d.checkTelemetryGap()

	// Launch periodic recovery loop.
	d.wg.Add(1)
	go d.runStaleRecoveryLoop(ctx)

	return nil
}

// reconcileOrphanedExecutions transitions every claimed, non-terminal
// ("queued" or "running") execution row found at boot to "stalled", freeing
// its execution_claims generation lock so nextRetryGeneration can hand out a
// generation+1 retry on the next dispatch attempt (GH-4392). Every row it
// stalls also has its repick_backoff state cleared (GH-4454) — a daemon
// restart is not evidence the task can't succeed, so the retry this stall
// enables must not inherit a consecutive-drop count inflated by restart
// churn rather than genuine failures.
//
// Incident context: nextRetryGeneration (GH-4372) only advances the
// generation when the claimed execution it finds is in a TERMINAL status —
// "queued" and "running" both read as a live owner forever. A daemon
// restart that leaves rows claimed-but-queued (e.g. TASK-409's AWS cutover,
// which killed the local process mid-flight) therefore wedges those tasks:
// every future dispatch attempt sees the same non-terminal claim and backs
// off, and the periodic stale sweep only ever looked at "running" rows, so
// it silently reset 0 tasks.
//
// Why this is safe: Dispatcher.Start calls this before adoptQueuedProjects
// creates any worker and before the periodic recovery loop starts — no
// worker exists yet, so no row returned by GetClaimedNonTerminalExecutions
// can have been created by THIS process. Under the single-daemon invariant
// (H7/#4311) every claimed non-terminal row at this point in Start was
// therefore left behind by a prior, now-dead daemon process.
//
// Scoped to CLAIMED rows only (GetClaimedNonTerminalExecutions inner-joins
// execution_claims) — a non-terminal row with no claims entry was never
// inserted through ExecutionLifecycle.Begin, so it cannot be blocking a
// future dispatch attempt via the claim mechanism; GH-3732's queued-project
// restart adoption (adoptQueuedProjects, below) still owns getting such a
// row a worker, unchanged. This is what keeps
// TestDispatcher_AdoptQueuedProjectsOnRestart and
// TestDispatcher_BootWithQueuedRows_FIFODrainNoStaleReap passing: their
// fixtures use bare store.SaveExecution, which never writes a claims row.
//
// Mirrors the decomposed-parent and HasCompletedExecution guards
// recoverStaleRunningTasks/recoverStaleQueuedTasks use below, so a row whose
// real work already shipped (via decomposed children, or a duplicate row for
// an already-completed task) is deleted instead of marked stalled. Also
// mirrors the GH-4092 merged-PR heal check for "running" rows, so a dead
// daemon's in-flight run that had, in fact, already shipped a merged PR
// heals to "completed" instead of being marked "stalled".
func (d *Dispatcher) reconcileOrphanedExecutions() int {
	orphans, err := d.store.GetClaimedNonTerminalExecutions()
	if err != nil {
		d.log.Warn("Failed to fetch claimed non-terminal executions for boot-time orphan reconciliation", slog.Any("error", err))
		return 0
	}

	var reconciled, requeued int
	d.bootRequeued = nil
	for _, exec := range orphans {
		if allComplete, childIDs, evidence, gErr := decomposedChildrenAllComplete(d.store, exec.TaskID, exec.ProjectPath, d.log); gErr != nil {
			d.log.Warn("Failed to check decomposed-parent guard during boot orphan reconciliation",
				slog.String("execution_id", exec.ID), slog.String("task_id", exec.TaskID), slog.Any("error", gErr))
		} else if allComplete {
			d.log.Warn("decomposed-parent guard fired during boot orphan reconciliation",
				slog.String("execution_id", exec.ID), slog.String("task_id", exec.TaskID),
				slog.Any("children", childIDs), slog.Any("evidence", evidence))
			d.deleteOrphanRunningRow(exec)
			continue
		}

		completed, hceErr := d.store.HasCompletedExecution(exec.TaskID, exec.ProjectPath)
		if hceErr != nil {
			d.log.Warn("HasCompletedExecution error during boot orphan reconciliation; treating as not completed",
				slog.String("execution_id", exec.ID), slog.String("task_id", exec.TaskID), slog.Any("error", hceErr))
		}
		if completed {
			d.log.Info("Deleting orphan row found at boot (task already completed)",
				slog.String("execution_id", exec.ID), slog.String("task_id", exec.TaskID))
			d.deleteOrphanRunningRow(exec)
			continue
		}

		if exec.Status == string(ExecStatusRunning) {
			branch := mergedPRCheckBranch(exec)
			if mergedURL, mergedErr := staleRunningMergedPRCheck(d.ctx, exec.ProjectPath, branch); mergedErr == nil && mergedURL != "" {
				durationMs := time.Since(exec.CreatedAt).Milliseconds()
				if err := d.store.MarkExecutionCompleted(exec.ID, mergedURL, "", durationMs); err != nil {
					d.log.Error("Failed to heal boot orphan to completed", slog.String("id", exec.ID), slog.Any("error", err))
				} else {
					d.log.Info("Boot orphan's branch already merged; healed to completed instead of stalled",
						slog.String("execution_id", exec.ID), slog.String("task_id", exec.TaskID), slog.String("pr_url", mergedURL))
					d.recordExecutionEvent(exec.ID, memory.StageCompleted,
						fmt.Sprintf("boot orphan healed to completed after restart (merged PR: %s, GH-4392)", mergedURL))
					// GH-4390: this heal is a confirmed GitHub merge that never
					// passed through the controller's own handleMerging/scan —
					// without this, pilot_prs_merged_total misses it entirely.
					d.runner.recordExternalMerge(exec.ProjectPath, mergedURL)
				}
				continue
			}

			// GH-5984: the sibling of the merged-PR heal above for a PR that is
			// still open. The runner records pr_created and then runs a tail
			// (pre-PR review label, webhook, Navigator sync) before ProjectWorker
			// persists the row's pr_url, so a restart in that window leaves a
			// running row whose deliverable is already in CI. Stalling it hands
			// nextRetryGeneration a generation+1 and the dispatcher re-runs a task
			// that has a PR. Adoption of the PR itself stays with the autopilot's
			// reconcileOrphanPRs sweep.
			if prURL := d.healOpenPRExecution(exec); prURL != "" {
				durationMs := time.Since(exec.CreatedAt).Milliseconds()
				if err := d.store.MarkExecutionCompleted(exec.ID, prURL, "", durationMs); err != nil {
					d.log.Error("Failed to heal boot orphan with open PR to completed", slog.String("id", exec.ID), slog.Any("error", err))
				} else {
					d.log.Info("Boot orphan has an open PR; healed to completed instead of stalled",
						slog.String("execution_id", exec.ID), slog.String("task_id", exec.TaskID),
						slog.String("branch", mergedPRCheckBranch(exec)), slog.String("pr_url", prURL))
					d.recordExecutionEvent(exec.ID, memory.StageCompleted,
						fmt.Sprintf("boot orphan healed to completed after restart (open PR: %s, GH-5984)", prURL))
					continue
				}
			}
		}

		// GH-6177: a queued/pending row has no process that can have died — it
		// is just waiting for its lane. Stalling it would strand a retry the
		// daemon itself queued (the re-arm sweep then escalated it to
		// pilot-needs-human with no human involved). Leave the row and its
		// claim intact; signalBootRequeued wakes the worker after adoption.
		if exec.Status != string(ExecStatusRunning) {
			d.log.Info("Queued execution found at boot — leaving it queued for its project worker",
				slog.String("execution_id", exec.ID), slog.String("task_id", exec.TaskID),
				slog.String("project", exec.ProjectPath), slog.String("prior_status", exec.Status))
			requeued++
			d.bootRequeued = append(d.bootRequeued, exec.ProjectPath)
			d.clearBootRepickBackoff(exec)
			continue
		}

		d.log.Warn("Reconciling dead-owner execution found at boot — transitioning to stalled to free its claim for retry",
			slog.String("execution_id", exec.ID), slog.String("task_id", exec.TaskID),
			slog.String("project", exec.ProjectPath), slog.String("prior_status", exec.Status),
			slog.Time("created_at", exec.CreatedAt))
		if err := d.store.UpdateExecutionStatus(exec.ID, string(ExecStatusStalled), "orphaned by daemon restart: non-terminal claimed row at boot before this process claimed any work (GH-4392)"); err != nil {
			d.log.Error("Failed to reconcile orphaned execution at boot", slog.String("id", exec.ID), slog.Any("error", err))
			continue
		}
		reconciled++
		d.recordExecutionEvent(exec.ID, memory.StageStalled, "orphaned queued/running execution reconciled at daemon boot (dead pre-restart owner, GH-4392)")

		// GH-4454: a daemon restart is not evidence the task can't succeed —
		// but the "stalled" status this loop just wrote is exactly the
		// terminal-but-not-done claim nextRetryGeneration looks for, so the
		// very next dispatch attempt repicks it and beginWithGenerationRetry
		// treats that repick as one more consecutive drop toward
		// dispatcherRepickHardCap. Left alone, repeated restarts (or one
		// restart on top of pre-existing real drops) push a perfectly healthy
		// task over the hard cap on restart churn alone, permanently stalling
		// it via stallTaskAfterRepickHardCap for a reason that has nothing to
		// do with the task itself. Clear any accumulated backoff state here so
		// the retry this stall enables starts a fresh consecutive-drop count
		// instead of inheriting one inflated by the restart.
		d.clearBootRepickBackoff(exec)
	}

	if reconciled > 0 || requeued > 0 {
		d.log.Info("boot-time orphan reconciliation complete", slog.Int("reconciled", reconciled), slog.Int("requeued", requeued), slog.Int("found", len(orphans)))
	}
	return reconciled
}

// clearBootRepickBackoff resets the repick_backoff state of a row the boot
// reconcile touched (GH-4454): a daemon restart is not evidence the task
// can't succeed, so the next dispatch must not inherit a drop count inflated
// by restart churn.
func (d *Dispatcher) clearBootRepickBackoff(exec *memory.Execution) {
	backoffKey := repickBackoffKey(exec.ProjectPath, exec.TaskID)
	if err := d.ClearRepickBackoffState(backoffKey); err != nil {
		d.log.Warn("failed to clear repick backoff state for boot-reconciled execution",
			slog.String("execution_id", exec.ID), slog.String("task_id", exec.TaskID),
			slog.String("project", exec.ProjectPath), slog.Any("error", err))
	}
}

// signalBootRequeued wakes the project worker of every queued row the boot
// reconcile left in place (GH-6177), creating the worker if adoption has not.
// ensureWorker signals an existing worker and starts-then-signals a new one.
func (d *Dispatcher) signalBootRequeued() {
	seen := make(map[string]bool, len(d.bootRequeued))
	for _, path := range d.bootRequeued {
		if seen[path] {
			continue
		}
		seen[path] = true
		d.ensureWorker(path)
	}
	d.bootRequeued = nil
}

// healOpenPRExecution returns the URL of the open PR a claimed running row has
// already shipped, or "" if there is none (GH-5984). Evidence, in order: an
// open PR on the row's task branch (staleRunningOpenPRCheck), then a
// pr_created execution event, whose PR URL is read from the event detail.
// A pr_created event without a parseable URL yields "" — MarkExecutionCompleted
// needs a pr_url for HasTerminalCompletion to count the row as done.
func (d *Dispatcher) healOpenPRExecution(exec *memory.Execution) string {
	if openURL, err := staleRunningOpenPRCheck(d.ctx, exec.ProjectPath, mergedPRCheckBranch(exec)); err == nil && openURL != "" {
		return openURL
	}
	events, err := d.store.ListExecutionEvents(exec.ID)
	if err != nil {
		d.log.Warn("Failed to read execution events for boot open-PR heal",
			slog.String("execution_id", exec.ID), slog.Any("error", err))
		return ""
	}
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Stage != memory.StagePRCreated {
			continue
		}
		u := prURLInEventDetail.FindString(events[i].Detail)
		if u == "" {
			continue
		}
		// GH-5991: the event outlives the PR — the pre-push merge check and
		// the timeout salvage write it too, and the PR may have been closed
		// unmerged since. Heal only on an open or merged PR.
		state, stateErr := staleRunningPRStateCheck(d.ctx, exec.ProjectPath, u)
		if stateErr != nil {
			d.log.Warn("Failed to read PR state for boot open-PR heal, not healing",
				slog.String("execution_id", exec.ID), slog.String("pr_url", u), slog.Any("error", stateErr))
			return ""
		}
		if state == "OPEN" || state == "MERGED" {
			return u
		}
		d.log.Info("pr_created event PR is closed unmerged, not healing",
			slog.String("execution_id", exec.ID), slog.String("pr_url", u), slog.String("state", state))
		return ""
	}
	return ""
}

// prURLInEventDetail extracts the PR URL from a pr_created event detail such
// as "pr created: https://github.com/o/r/pull/7".
var prURLInEventDetail = regexp.MustCompile(`https?://\S+`)

// adoptQueuedProjects recreates a worker for every project that still has
// queued (or pending) executions in SQLite. Called once at Start, before the
// stale-queued reap runs, so tasks left behind by a daemon restart resume
// FIFO processing instead of being misclassified as orphans. GH-3732.
//
// Returns false if the queued-project-paths query itself failed, meaning the
// caller cannot trust that every queued project got a worker — the caller
// must not run the stale-queued reap in that case (GH-3788).
func (d *Dispatcher) adoptQueuedProjects() bool {
	projectPaths, err := d.store.GetQueuedProjectPaths()
	if err != nil {
		d.log.Warn("Failed to fetch queued project paths for restart adoption", slog.Any("error", err))
		return false
	}
	for _, path := range projectPaths {
		d.log.Info("Re-adopting queued tasks after restart", slog.String("project", path))
		d.ensureWorker(path)
	}
	return true
}

// checkTelemetryGap inspects recent completed executions and logs a warning
// when token telemetry is mostly missing. Threshold: ≥50% of the last 50
// completed runs (with a real commit) reporting tokens_total=0. GH-2428.
func (d *Dispatcher) checkTelemetryGap() {
	const sampleSize = 50
	const threshold = 0.5
	stats, err := d.store.RecentCompletedTelemetryStats(sampleSize)
	if err != nil {
		d.log.Debug("Skipping telemetry gap check", slog.Any("error", err))
		return
	}
	if stats.CompletedRuns < 10 {
		return // Not enough data
	}
	ratio := float64(stats.ZeroTokenRuns) / float64(stats.CompletedRuns)
	if ratio >= threshold {
		backend := "claude-code"
		if d.runner != nil {
			backend = d.runner.backendType()
		}
		d.log.Warn("Token telemetry gap detected — recent completed runs report 0 tokens",
			slog.String("backend", backend),
			slog.Int("completed_runs", stats.CompletedRuns),
			slog.Int("zero_token_runs", stats.ZeroTokenRuns),
			slog.Float64("zero_token_ratio", ratio),
			slog.String("hint", "verify backend usage events are being parsed (GH-2428)"),
		)
	}
}

// runStaleRecoveryLoop ticks every StaleRecoveryInterval and calls
// recoverStaleTasks, then wakes every live project worker (wakeHeldWorkers)
// so a held queue head gets re-evaluated even when nothing new is ever
// dispatched. It stops when ctx is cancelled or the dispatcher stops.
func (d *Dispatcher) runStaleRecoveryLoop(ctx context.Context) {
	defer d.wg.Done()

	interval := d.config.StaleRecoveryInterval
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	d.log.Info("Stale recovery loop started", slog.Duration("interval", interval))

	for {
		select {
		case <-ctx.Done():
			d.log.Debug("Stale recovery loop stopped (context cancelled)")
			return
		case <-d.ctx.Done():
			d.log.Debug("Stale recovery loop stopped (dispatcher stopped)")
			return
		case <-ticker.C:
			d.recoverStaleTasks()
			d.sweepBillingCredentials()
			d.wakeHeldWorkers()
		}
	}
}

// wakeHeldWorkers signals every currently-live project worker (GH-5133).
//
// Before this, ProjectWorker.processQueue only ever ran in response to a
// fresh QueueTask/ensureWorker call (see Signal's call sites) — a
// base-presence-held queue head (base_presence.go /
// DispatcherConfig.BasePresenceHoldMaxCycles) is only re-evaluated, and its
// hold_count only advances, on the next such wake. Once an executions row
// already exists for the held task, every subsequent poller re-pickup drops
// pre-dispatch as "dispatch claim lost" (cmd/pilot/handler_common.go)
// WITHOUT ever reaching QueueTask/ensureWorker — so in an otherwise quiet
// project queue, a held head could sit forever: the escalation path
// (pilot-needs-human + park, GH-5052 F2) was unreachable, and every
// genuinely innocent task queued behind it starved right along with it
// (the GH-5133 incident: a 3-hour wedge from a false hold that could never
// unstick itself).
//
// Reusing the existing StaleRecoveryInterval tick (rather than adding a
// second ticker) is deliberate: Signal is a cheap, idempotent, non-blocking
// buffered-channel send (a no-op if a signal is already pending), so waking
// every worker on every stale-recovery tick costs nothing extra for the
// overwhelming majority of ticks where nothing is held, and bounds a
// genuine hold to at most BasePresenceHoldMaxCycles * StaleRecoveryInterval
// before it escalates and parks — mirroring ResumeAdmissionFor's identical
// signal-every-worker pattern below.
func (d *Dispatcher) wakeHeldWorkers() {
	d.mu.RLock()
	workers := make([]*ProjectWorker, 0, len(d.workers))
	for _, w := range d.workers {
		workers = append(workers, w)
	}
	d.mu.RUnlock()

	for _, w := range workers {
		w.Signal()
	}
}

// Stop gracefully stops all workers and the dispatcher.
func (d *Dispatcher) Stop() {
	d.log.Info("Stopping dispatcher")
	d.cancel()
	d.stopUsageLimitPauseTimer()
	d.stopBillingState()
	d.stopBillingOverrideTimer()

	// Stop all workers
	d.mu.Lock()
	for _, worker := range d.workers {
		worker.Stop()
	}
	d.mu.Unlock()

	// Wait for all workers to finish
	d.wg.Wait()
	d.log.Info("Dispatcher stopped")
}

// recoverStaleTasks marks orphaned running and queued tasks as failed.
// Re-queuing without a worker just recreates the orphan, so we fail them.
// Used by the periodic recovery loop, where both halves can safely run
// back-to-back since queue adoption already happened at Start.
func (d *Dispatcher) recoverStaleTasks() int {
	resetCount := d.recoverStaleRunningTasks()
	resetCount += d.recoverStaleQueuedTasks()
	d.reapOrphanedClaims()
	d.log.Info("stale recovery complete, reset N tasks", slog.Int("count", resetCount))
	return resetCount
}

// reapOrphanedClaims deletes execution_claims rows whose owner died before
// ever writing the executions row Begin normally saves immediately after
// winning the claim (GH-5273). Riding the existing stale-recovery tick
// rather than a dedicated ticker mirrors wakeHeldWorkers' reasoning above: a
// row-less claim is exceedingly rare (a crash landing in the exact window
// between ClaimExecution and SaveExecution), so it does not need its own
// cadence, and the two sweeps sharing one tick means an orphaned claim is
// never wedged longer than one StaleRecoveryInterval past its grace window.
//
// A dispatch attempt for the same (task_id, project_path) that arrives
// before this reaps the row keeps dropping as "dispatch claim lost" exactly
// as it did during the incident this closes — the fix is the row's removal,
// not a change to the drop path itself, so the next admission attempt after
// this reaps it claims generation 0 fresh instead of colliding forever.
func (d *Dispatcher) reapOrphanedClaims() {
	// GH-5878: never reap a claim whose execution is live in this process.
	orphans, err := d.store.ReapOrphanedClaimsUnless(d.config.OrphanedClaimGraceWindow, func(taskID, _ string) bool {
		return d.isExecutionLive(taskID)
	})
	if err != nil {
		d.log.Warn("failed to reap orphaned execution claims", slog.Any("error", err))
		return
	}
	for _, o := range orphans {
		backoffKey := repickBackoffKey(o.ProjectPath, o.TaskID)
		claimLostDrops, _, err := d.store.GetClaimLostDropCount(backoffKey)
		if err != nil {
			d.log.Warn("failed to read claim-lost drop count while logging reaped claim",
				slog.String("task_id", o.TaskID), slog.Any("error", err))
		}
		d.log.Info("GH-5273: reaped orphaned execution claim — claim row had no execution row past the grace window, dispatch was permanently wedged colliding with it",
			slog.String("task_id", o.TaskID),
			slog.String("project", o.ProjectPath),
			slog.Int("generation", o.Generation),
			slog.String("execution_id", o.ExecutionID),
			slog.Duration("age", o.Age),
			slog.Int("claim_lost_drops", claimLostDrops),
		)
	}
}

// recoverStaleRunningTasks marks orphaned running tasks (crashed workers) as
// failed. Split out from recoverStaleTasks so Dispatcher.Start can run it
// before queue adoption creates any workers. GH-3732.
func (d *Dispatcher) recoverStaleRunningTasks() int {
	var resetCount int

	staleRunning, err := d.store.GetStaleRunningExecutions(d.config.StaleRunningThreshold)
	if err != nil {
		d.log.Warn("Failed to fetch stale running executions", slog.Any("error", err))
	}
	for _, exec := range staleRunning {
		// GH-5878: liveness check runs before every deletion shortcut below.
		// Age alone is not staleness — a run in the quality gates can outlast
		// StaleRunningThreshold, and a completed sibling row (e.g. an
		// agent-opened PR that merged) must not license deleting the row and
		// pruning the worktree of an execution this process is still running.
		if d.isExecutionLive(exec.TaskID) {
			d.log.Info("stale-running reap skipped: execution is live in this process, not stale",
				slog.String("execution_id", exec.ID),
				slog.String("task_id", exec.TaskID),
			)
			continue
		}

		// GH-4227: decomposed-parent guard runs BEFORE the own-row
		// HasCompletedExecution check below — an epic parent whose task_id
		// decomposed into children that ALL already shipped never gets its own
		// completed row (TASK-296, epic parents carry no direct deliverable),
		// so the check below would otherwise mark it stale_running->failed
		// even though the real work is done. Ledger-only, defense-in-depth
		// alongside the pickup-time guard in processQueue (GH-4216 fix 3).
		if allComplete, childIDs, evidence, gErr := decomposedChildrenAllComplete(d.store, exec.TaskID, exec.ProjectPath, d.log); gErr != nil {
			d.log.Warn("Failed to check decomposed-parent guard during stale-running reap",
				slog.String("execution_id", exec.ID),
				slog.String("task_id", exec.TaskID),
				slog.Any("error", gErr))
		} else if allComplete {
			d.log.Warn("decomposed-parent guard fired",
				slog.String("execution_id", exec.ID),
				slog.String("task_id", exec.TaskID),
				slog.Any("children", childIDs),
				slog.Any("evidence", evidence),
			)
			d.deleteOrphanRunningRow(exec)
			continue
		}

		// If this task already completed successfully, delete the orphan row
		// instead of marking it failed (avoids dashboard showing false failures).
		// GH-5878: compare against rows other than the one being reaped and
		// log which completed row satisfied the shortcut.
		completedID, completed, hceErr := d.store.CompletedExecutionID(exec.TaskID, exec.ProjectPath, exec.ID)
		if hceErr != nil {
			d.log.Warn("CompletedExecutionID error during stale-running reap; treating as not completed",
				slog.String("execution_id", exec.ID),
				slog.String("task_id", exec.TaskID),
				slog.Any("error", hceErr))
		}
		if completed {
			d.log.Info("Deleting orphan running row (task already completed)",
				slog.String("execution_id", exec.ID),
				slog.String("task_id", exec.TaskID),
				slog.String("completed_execution_id", completedID),
			)
			d.deleteOrphanRunningRow(exec)
			continue
		}
		if d.liveWorkerMayOwnRow(exec.ProjectPath, exec.ID) {
			d.log.Debug("Skipping stale running reap — live worker for project exists",
				slog.String("execution_id", exec.ID),
				slog.String("task_id", exec.TaskID),
				slog.String("project", exec.ProjectPath),
			)
			continue
		}

		// GH-4092: a stale "running" row does not mean the work was lost — the
		// worker may have shipped a PR (autopilot merged it) and only the row's
		// own status update raced the reap. HasCompletedExecution above only
		// catches a *separate* completed row for the same task; this row IS the
		// one being reaped, so it never satisfies that check. Consult the task
		// branch's PR state directly before failing it. GH-4409: prefer the
		// branch actually recorded on the row (mergedPRCheckBranch) over
		// reconstructing "pilot/{TaskID}" — a decomposed subtask's work lands
		// on its parent's branch, not a branch named after the subtask.
		branch := mergedPRCheckBranch(exec)
		if mergedURL, mergedErr := staleRunningMergedPRCheck(d.ctx, exec.ProjectPath, branch); mergedErr == nil && mergedURL != "" {
			d.log.Info("Stale running task's branch already merged; healing to completed instead of failed",
				slog.String("execution_id", exec.ID),
				slog.String("task_id", exec.TaskID),
				slog.String("pr_url", mergedURL),
			)
			durationMs := time.Since(exec.CreatedAt).Milliseconds()
			if err := d.store.MarkExecutionCompleted(exec.ID, mergedURL, "", durationMs); err != nil {
				d.log.Error("Failed to heal stale running task to completed", slog.String("id", exec.ID), slog.Any("error", err))
			} else {
				d.recordExecutionEvent(exec.ID, memory.StageCompleted,
					fmt.Sprintf("stale_running healed to completed after restart (merged PR: %s)", mergedURL))
				// GH-4390: confirmed GitHub merge that never passed through the
				// controller's own handleMerging/scan — record it so
				// pilot_prs_merged_total doesn't miss it.
				d.runner.recordExternalMerge(exec.ProjectPath, mergedURL)
			}
			continue
		}

		// GH-4423: a merged PR isn't the only liveness evidence a branch can
		// carry — an OPEN PR (the normal state for minutes-to-hours while CI
		// runs or a reviewer is pending) means the worker already shipped its
		// deliverable and is simply waiting, not orphaned. Without this check,
		// any task whose PR review outlasts StaleRunningThreshold got marked
		// failed on every 5-minute reap tick past that point.
		if openURL, openErr := staleRunningOpenPRCheck(d.ctx, exec.ProjectPath, branch); openErr == nil && openURL != "" {
			d.log.Info("Stale running task's branch has an open PR; treating as live, not orphaned",
				slog.String("execution_id", exec.ID),
				slog.String("task_id", exec.TaskID),
				slog.String("pr_url", openURL),
			)
			continue
		}

		// GH-4817 (TASK-459 Phase 3): a stale "running" row past every liveness
		// check above is evidence the worker died mid-flight, not evidence the
		// task's code is broken — the boot-time sibling reconcileOrphanedExecutions
		// already writes ExecStatusStalled for the exact same shape ("orphaned by
		// daemon restart", above). Writing "failed" here inferred failure purely
		// from artifact absence (no completed row, no live worker, no merged/open
		// PR) — liveness-loss, not a genuine failure — and fed the same
		// consecutiveDrops counter a real failure would. Downstream is already
		// status-driven: priorClaimWasStalled -> the stall carve-out ->
		// stallTaskAfterStallCap at cap 8, instead of the failure ladder.
		d.log.Warn("Marking stale running task as stalled",
			slog.String("execution_id", exec.ID),
			slog.String("task_id", exec.TaskID),
			slog.Time("created_at", exec.CreatedAt),
		)
		// GH-4423: CAS-guarded — if this row completed in the gap between the
		// evidence gathered above and this write (the reaper's own TOCTOU
		// window), the write is rejected instead of clobbering the completed
		// row. The store already logs the rejection at ERROR with both states.
		applied, err := d.store.UpdateExecutionStatusIfNotTerminal(exec.ID, string(ExecStatusStalled), "stale running task recovered (orphaned worker)")
		if err != nil {
			d.log.Error("Failed to mark stale running task", slog.String("id", exec.ID), slog.Any("error", err))
		} else if !applied {
			d.log.Warn("Skipped marking stale running task stalled — row reached a terminal status during reap (GH-4423 CAS guard)",
				slog.String("execution_id", exec.ID), slog.String("task_id", exec.TaskID))
		} else {
			resetCount++
			// GH-4101: without this, the terminal transition a restart forces on an
			// orphaned row is invisible in execution_events — the audit trail simply
			// stops, indistinguishable from a row still legitimately mid-flight.
			d.recordExecutionEvent(exec.ID, memory.StageStalled, "stale_running recovered after restart")
		}
	}

	return resetCount
}

// deleteOrphanRunningRow deletes a stale "running" row and prunes its
// worktree, once the reap loop has established the real work already
// shipped — either via HasCompletedExecution on the row's own task_id or via
// the decomposed-parent guard finding every decomposed child complete.
func (d *Dispatcher) deleteOrphanRunningRow(exec *memory.Execution) {
	// GH-5878: defense in depth — never delete a row or prune a worktree out
	// from under an execution this process is still running.
	if d.isExecutionLive(exec.TaskID) {
		d.log.Info("stale-running reap skipped: execution is live in this process, not stale",
			slog.String("execution_id", exec.ID),
			slog.String("task_id", exec.TaskID),
		)
		return
	}
	if err := d.store.DeleteExecution(exec.ID); err != nil {
		d.log.Error("Failed to delete orphan running row", slog.String("id", exec.ID), slog.Any("error", err))
	}
	// GH-4021: the orphaned run's worktree outlives the DB row it was
	// tracked under — prune it now instead of leaving it for the next
	// restart's full CleanupOrphanedWorktrees sweep.
	if pruned, pruneErr := PruneOrphanedWorktreeForTask(d.ctx, exec.ProjectPath, exec.TaskID); pruneErr != nil {
		d.log.Warn("Failed to prune orphaned task worktree",
			slog.String("task_id", exec.TaskID), slog.Any("error", pruneErr))
	} else if pruned > 0 {
		d.log.Info("Pruned orphaned task worktree", slog.String("task_id", exec.TaskID), slog.Int("count", pruned))
	}
}

// mergedPRCheckBranch reports the branch staleRunningMergedPRCheck should
// probe for exec: exec.TaskBranch when the row recorded one, falling back to
// reconstructing "pilot/{TaskID}" only for legacy rows saved before
// TaskBranch was persisted (or a row where it was never set).
//
// GH-4409: reconstructing "pilot/{TaskID}" unconditionally was wrong for a
// decomposed subtask — decompose.go stamps subtask.Branch = parent.Branch,
// so a child's real work lands on its PARENT's branch (e.g. GH-4393-5 ships
// on pilot/GH-4393, not pilot/GH-4393-5). Probing the reconstructed
// child-only branch found nothing to merge, so a claimed running child whose
// work already shipped via the parent missed this heal and was re-run at
// stalled->generation+1.
func mergedPRCheckBranch(exec *memory.Execution) string {
	if exec.TaskBranch != "" {
		return exec.TaskBranch
	}
	return fmt.Sprintf("pilot/%s", exec.TaskID)
}

// staleRunningMergedPRCheck reports the URL of a merged PR for branch in
// projectPath, or "" if none exists. Used by recoverStaleRunningTasks to
// distinguish a genuinely orphaned worker from one whose work already shipped
// (GH-4092). Production shells out via GitOperations.FindMergedPRByBranch
// (the same gh-CLI dependency CreatePR already relies on); tests override
// this var directly, mirroring isParentDoneLiveFallback in epic.go — real
// subprocess calls never run during `go test`.
var staleRunningMergedPRCheck = func(ctx context.Context, projectPath, branch string) (string, error) {
	if testing.Testing() {
		return "", nil
	}
	return NewGitOperations(projectPath).FindMergedPRByBranch(ctx, branch)
}

// staleRunningOpenPRCheck reports the URL of an OPEN PR for branch in
// projectPath, or "" if none exists. GH-4423: an open PR is liveness evidence
// just like a merged one — it's the normal state for minutes-to-hours while
// CI runs or a reviewer is pending, not evidence of an orphaned worker.
// staleRunningMergedPRCheck alone only recognized a MERGED PR, so a task
// legitimately waiting on an open PR past StaleRunningThreshold got no credit
// here and was marked failed on the very next reap tick. Mirrors
// staleRunningMergedPRCheck's test-mode short-circuit; tests override this
// var directly.
var staleRunningOpenPRCheck = func(ctx context.Context, projectPath, branch string) (string, error) {
	if testing.Testing() {
		return "", nil
	}
	return NewGitOperations(projectPath).FindOpenPRByBranch(ctx, branch)
}

// staleRunningPRStateCheck reports GitHub's state ("OPEN", "MERGED", "CLOSED")
// for the PR at prURL, resolved through the same GitOperations as
// staleRunningOpenPRCheck (GH-5991). Test mode reports OPEN; tests override
// this var directly.
var staleRunningPRStateCheck = func(ctx context.Context, projectPath, prURL string) (string, error) {
	if testing.Testing() {
		return "OPEN", nil
	}
	return NewGitOperations(projectPath).GetPRStateByURL(ctx, prURL)
}

// mergedPRPreflightCheck reports the URL of a merged PR for a queued task's
// branch, or "" if none exists. GH-4141 Phase 3 defense-in-depth: a queued
// duplicate (e.g. the sub-issue poller-retry duplicate that motivated
// TASK-394's ledger row) must not burn a full backend invocation just to
// rediscover "no new commit" as a no_op — the worker marks it completed with
// the existing PR URL instead and skips the backend call entirely. Mirrors
// staleRunningMergedPRCheck's test-mode short-circuit; tests override this
// var directly.
var mergedPRPreflightCheck = func(ctx context.Context, projectPath, branch string) (string, error) {
	if testing.Testing() {
		return "", nil
	}
	return NewGitOperations(projectPath).FindMergedPRByBranch(ctx, branch)
}

// recoverStaleQueuedTasks reaps orphaned queued tasks: either deleting a
// duplicate row for a task that already completed, or marking canceled a
// queued task whose project has no live worker even after Dispatcher.Start's
// adoption pass (e.g. the project was removed from config). GH-2331: a live
// worker means the task is simply waiting its turn — Pilot runs tasks
// serially per project, and a sibling taking 8+ minutes (common for
// epic/Navigator work) would otherwise exceed the 5-minute threshold and get
// killed mid-queue.
//
// GH-4817 (TASK-459 Phase 3): a queued task that never ran did not fail —
// the operator removing the project (or a restart racing adoption) is a
// designed termination, not a code defect. Marking it "canceled" mirrors
// reclaimSelfOwnedQueuedChild's use of a typed administrative marker for
// exactly this kind of non-outcome write, and keeps it out of failure-ladder
// consumers (retry budgets, alerting) that "failed" would otherwise feed.
func (d *Dispatcher) recoverStaleQueuedTasks() int {
	var resetCount int

	staleQueued, err := d.store.GetStaleQueuedExecutions(d.config.StaleQueuedThreshold)
	if err != nil {
		d.log.Warn("Failed to fetch stale queued executions", slog.Any("error", err))
	}
	for _, exec := range staleQueued {
		// GH-4227: decomposed-parent guard runs BEFORE the own-row
		// HasCompletedExecution check below, mirroring recoverStaleRunningTasks
		// — a re-queued decomposed epic parent whose children all shipped must
		// not be reaped as an orphan just because its own row carries no
		// deliverable (TASK-296).
		if allComplete, childIDs, evidence, gErr := decomposedChildrenAllComplete(d.store, exec.TaskID, exec.ProjectPath, d.log); gErr != nil {
			d.log.Warn("Failed to check decomposed-parent guard during stale-queued reap",
				slog.String("execution_id", exec.ID),
				slog.String("task_id", exec.TaskID),
				slog.Any("error", gErr))
		} else if allComplete {
			d.log.Warn("decomposed-parent guard fired",
				slog.String("execution_id", exec.ID),
				slog.String("task_id", exec.TaskID),
				slog.Any("children", childIDs),
				slog.Any("evidence", evidence),
			)
			// GH-6050: a failed delete leaves the row queued, so it keeps its
			// stashed key and the worker need not resolve again.
			if err := d.store.DeleteExecution(exec.ID); err != nil {
				d.log.Error("Failed to delete decomposed-parent-guarded orphan queued row; billing credential stash retained",
					slog.String("id", exec.ID), slog.Any("error", err))
			} else {
				d.discardBillingCredential(exec.ID)
			}
			continue
		}

		completed, hceErr := d.store.HasCompletedExecution(exec.TaskID, exec.ProjectPath)
		if hceErr != nil {
			d.log.Warn("HasCompletedExecution error during stale-queued reap; treating as not completed",
				slog.String("execution_id", exec.ID),
				slog.String("task_id", exec.TaskID),
				slog.Any("error", hceErr))
		}
		if completed {
			d.log.Info("Deleting orphan queued row (task already completed)",
				slog.String("execution_id", exec.ID),
				slog.String("task_id", exec.TaskID),
			)
			if err := d.store.DeleteExecution(exec.ID); err != nil {
				d.log.Error("Failed to delete orphan queued row", slog.String("id", exec.ID), slog.Any("error", err))
			}
			d.discardBillingCredential(exec.ID)
			continue
		}

		if d.hasLiveWorker(exec.ProjectPath) {
			d.log.Debug("Skipping stale queued reap — live worker for project exists",
				slog.String("execution_id", exec.ID),
				slog.String("task_id", exec.TaskID),
				slog.String("project", exec.ProjectPath),
			)
			continue
		}

		d.log.Warn("Marking orphaned queued task as canceled",
			slog.String("execution_id", exec.ID),
			slog.String("task_id", exec.TaskID),
			slog.Time("created_at", exec.CreatedAt),
		)
		// GH-3732: reworded from "recovered" — restart adoption already gives
		// every project with queued rows a worker, so reaching here means the
		// project genuinely has none (e.g. removed from config), not that a
		// normal restart failed to reconnect it.
		//
		// GH-4423: CAS-guarded — same TOCTOU window as the stale-running reap
		// above; if this row went terminal between the guards above and this
		// write, the write is rejected instead of clobbering it (the store
		// already logs both states at ERROR).
		applied, err := d.store.UpdateExecutionStatusIfNotTerminal(exec.ID, string(ExecStatusCanceled), "queued task orphaned by restart; project no longer configured")
		if err != nil {
			d.log.Error("Failed to mark stale queued task", slog.String("id", exec.ID), slog.Any("error", err))
		} else if !applied {
			d.log.Warn("Skipped marking stale queued task canceled — row reached a terminal status during reap (GH-4423 CAS guard)",
				slog.String("execution_id", exec.ID), slog.String("task_id", exec.TaskID))
		} else {
			resetCount++
			d.discardBillingCredential(exec.ID)
			// GH-4101: mirrors the stale-running event above — the audit trail must
			// show why this row went terminal, not just that it did.
			d.recordExecutionEvent(exec.ID, memory.StageCanceled, "stale_queued recovered after restart: project no longer configured")
		}
	}

	return resetCount
}

// recordExecutionEvent writes a best-effort stage-transition record to the
// execution_events audit trail for dispatcher-driven status changes (stale
// recovery, GH-4101). Mirrors ProjectWorker.recordExecutionEvent: a nil store,
// missing parent execution row (GH-4244 validate-first via
// memory.Store.RecordExecutionEvent), or insert failure is logged and
// swallowed, never blocks recovery — the audit trail is a diagnostic aid, not
// load-bearing.
func (d *Dispatcher) recordExecutionEvent(executionID string, stage memory.Stage, detail string) {
	if d.store == nil {
		return
	}
	if err := d.store.RecordExecutionEvent(executionID, stage, detail); err != nil {
		d.log.Warn("Failed to record execution event",
			slog.String("execution_id", executionID),
			slog.String("stage", string(stage)),
			slog.Any("error", err))
	}
}

// hasLiveWorker reports whether a worker goroutine exists for the given
// project path. Used by stale recovery to avoid killing queued tasks that
// are simply waiting their turn behind a long-running sibling. GH-2331.
func (d *Dispatcher) hasLiveWorker(projectPath string) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	_, ok := d.workers[projectPath]
	return ok
}

// liveWorkerMayOwnRow reports whether a live worker of projectPath may still
// write the running row execID, so the stale-running reap must leave it
// alone. A run that panicked in its own goroutine (GH-6841) leaves its row
// running while the worker lives on; nothing writes that row again, so the
// reap handles it as it handles the row of a worker that died.
func (d *Dispatcher) liveWorkerMayOwnRow(projectPath, execID string) bool {
	d.mu.RLock()
	w, ok := d.workers[projectPath]
	d.mu.RUnlock()
	return ok && !w.runPanicked(execID)
}

// projectWorkerIdentityKey is the context.Value key used to mark a context as
// being executed synchronously by a ProjectWorker (TASK-393's sole
// per-project serialization point). GH-4536 (TASK-419).
type projectWorkerIdentityKey struct{}

// withProjectWorkerIdentity marks ctx as executing synchronously on
// projectPath's ProjectWorker. Set once, at processQueue's call into
// Runner.Execute — the only place that call happens — so anything deep in
// the call stack (epic.go's reconcileChildOutcome) can explicitly detect
// "I am the project's own worker" instead of inferring it from timing or a
// package-level global. GH-4536 (TASK-419): this is what lets a queued child
// of an epic be recognized as unrunnable-by-anyone-else, rather than waited
// on forever as if it were just queued behind other work (GH-2331/GH-4413's
// legitimate case, which by construction never carries this identity for a
// DIFFERENT project).
func withProjectWorkerIdentity(ctx context.Context, projectPath string) context.Context {
	return context.WithValue(ctx, projectWorkerIdentityKey{}, projectPath)
}

// projectWorkerIdentity returns the project path of the ProjectWorker
// executing ctx synchronously, and whether that identity was set at all.
// false for contexts built outside the real Dispatcher->ProjectWorker path
// (e.g. tests calling epic/runner code directly with a bare context) —
// callers must treat "unknown" as "not self-owned", preserving existing
// behavior for those paths.
func projectWorkerIdentity(ctx context.Context) (string, bool) {
	v, ok := ctx.Value(projectWorkerIdentityKey{}).(string)
	return v, ok
}

// selfOwnedTakeoverForceStallReason is the exact Error text
// reclaimSelfOwnedQueuedChild stamps on a queued child's dead-end claim when
// force-stalling it purely to release the claim generation for a GH-4536
// takeover (below) — not a genuine execution failure. Exported as a package
// constant (rather than an inline literal) so epic.go's child-outcome
// lookups (GH-4619) can recognize this exact administrative marker and
// exclude it from being treated as a genuine terminal outcome, the same
// exact-reason-match idiom escalateStalledTask already uses to distinguish
// "already escalated" from "fresh stall" (GH-4502).
const selfOwnedTakeoverForceStallReason = "GH-4536 (TASK-419): force-stalled for takeover — this Runner's own ProjectWorker is the only goroutine that could ever run this queued child"

// reclaimSelfOwnedQueuedChild takes over a queued sub-issue execution that
// only the caller's own ProjectWorker could ever run (GH-4536/TASK-419): the
// blocked worker IS the sole goroutine serializing subTask.ProjectPath
// (TASK-393), so waiting for some other channel to progress a queued row it
// owns is a guaranteed, structural deadlock, not a legitimate queue-wait.
//
// Mechanics mirror reconcileOrphanedExecutions' boot-time precedent (dead
// claim -> "stalled" -> clear repick backoff -> eligible for a fresh
// generation) but scoped to one row and triggered in-flight rather than only
// at boot, with a CAS guard since other writers may be live:
//  1. Force the existing non-terminal claim to "stalled" via
//     UpdateExecutionStatusIfNotTerminal, freeing nextRetryGeneration to grant
//     a new generation for it (a plain "queued"/"running" claim reads as a
//     live owner forever, GH-4372).
//  2. Clear its repick_backoff state — this deadlock is not a genuine
//     execution failure and must not inherit or grow the orphan channel's
//     drop count toward dispatcherRepickHardCap (mirrors GH-4454).
//  3. Route the actual re-claim through beginWithGenerationRetry — the one
//     production caller of nextRetryGeneration+the shared repick_backoff
//     store — instead of re-implementing a second, driftable claim-retry path
//     (the exact warning at epic.go's sub-issue Begin() call site).
//
// Returns ok=false (no error) when beginWithGenerationRetry itself declines
// the retry (hard cap already tripped, still inside the backoff window, or a
// genuine race lost to another channel) — the caller must fail the sub-issue
// rather than hang, per GH-4536's acceptance criteria, not treat this as
// grounds to keep polling.
func (d *Dispatcher) reclaimSelfOwnedQueuedChild(subTask *Task) (execID string, ok bool, err error) {
	taskID, projectPath := subTask.ID, subTask.ProjectPath

	existing, lookupErr := d.store.GetLatestExecutionByTaskID(taskID, projectPath)
	if lookupErr != nil && !errors.Is(lookupErr, sql.ErrNoRows) {
		return "", false, fmt.Errorf("reclaimSelfOwnedQueuedChild: execution lookup failed: %w", lookupErr)
	}
	if existing != nil && !isTerminalExecutionStatus(existing.Status) {
		reason := selfOwnedTakeoverForceStallReason
		applied, casErr := d.store.UpdateExecutionStatusIfNotTerminal(existing.ID, string(ExecStatusStalled), reason)
		if casErr != nil {
			return "", false, fmt.Errorf("reclaimSelfOwnedQueuedChild: force-stall failed: %w", casErr)
		}
		if applied {
			d.log.Warn("reclaimSelfOwnedQueuedChild: force-stalled self-owned queued child for takeover",
				slog.String("task_id", taskID),
				slog.String("project", projectPath),
				slog.String("execution_id", existing.ID),
			)
			d.recordExecutionEvent(existing.ID, memory.StageStalled, reason)
		} else {
			// Lost a race with another writer (e.g. the sweep reaping the same
			// row concurrently) — it already reached a terminal status, which
			// is exactly what we needed; fall through to the claim attempt.
			d.log.Info("reclaimSelfOwnedQueuedChild: existing claim already reached a terminal status before force-stall landed",
				slog.String("task_id", taskID), slog.String("project", projectPath))
		}

		backoffKey := repickBackoffKey(projectPath, taskID)
		if clearErr := d.ClearRepickBackoffState(backoffKey); clearErr != nil {
			d.log.Warn("reclaimSelfOwnedQueuedChild: failed to clear repick backoff state",
				slog.String("task_id", taskID), slog.String("project", projectPath), slog.Any("error", clearErr))
		}
	}

	newExecID, beginErr := d.beginWithGenerationRetry(subTask, ExecStatusRunning)
	if beginErr != nil {
		return "", false, fmt.Errorf("reclaimSelfOwnedQueuedChild: beginWithGenerationRetry failed: %w", beginErr)
	}
	if newExecID == "" {
		return "", false, nil
	}
	return newExecID, true, nil
}

// IsActive reports whether taskID is already queued or running in
// projectPath, using the same source of truth QueueTask's duplicate-task
// check uses. Callers that dispatch on a poll loop can pre-check this
// before announcing/attempting a dispatch, so a task legitimately waiting
// behind other work doesn't generate a repeated dispatch-attempt +
// rejection on every tick (GH-4008).
// A store error fails open (returns false) — QueueTask's own check remains
// the authoritative guard.
//
// GH-4276: scoped by projectPath — task_id alone is not unique across
// projects (fresh repos start numbering at #1), so an unscoped check could
// see a same-numbered task active in a different project and wrongly skip
// dispatch here.
func (d *Dispatcher) IsActive(taskID, projectPath string) bool {
	active, err := d.store.IsTaskQueued(taskID, projectPath)
	if err != nil {
		d.log.Warn("Failed to check task active state", slog.String("task_id", taskID), slog.Any("error", err))
		return false
	}
	return active
}

// HasTerminalCompletion reports whether taskID already has terminal ledger
// evidence in projectPath (delegates to the package-level HasTerminalCompletion
// helper this package's own processQueue pickup guard uses).
//
// GH-4376: exported so admission gates outside this package — e.g. the shared
// dispatch chokepoint in cmd/pilot/handler_common.go — can consult the same
// "done" definition the SDK poller's ExecutionChecker uses, as a second,
// in-tree check independent of the poller's own per-tick admission logic
// (external studio-sdk dependency, not something this repo can patch).
func (d *Dispatcher) HasTerminalCompletion(taskID, projectPath string) (bool, error) {
	return HasTerminalCompletion(d.store, taskID, projectPath)
}

// HasLiveExecutionOwner reports whether taskID currently has a live
// (non-terminal) execution owner in projectPath (delegates to the
// package-level HasLiveExecutionOwner helper), exported for callers outside
// this package — mirrors the HasTerminalCompletion export pattern above.
func (d *Dispatcher) HasLiveExecutionOwner(taskID, projectPath string) (bool, error) {
	return HasLiveExecutionOwner(d.store, taskID, projectPath)
}

// HasLiveExecutionOwner reports whether taskID currently has a live
// (non-terminal) execution owner in projectPath — mirroring the
// nextRetryGeneration liveness check this package's own claim-loss retry
// path already uses. Exported at package level (not just via *Dispatcher) so
// callers that only hold a *memory.Store — e.g. internal/adapters/gitlab's
// legacy poller, which has no Dispatcher of its own — can consult it too,
// the same way cmd/pilot's terminalCompletionChecker calls the package-level
// HasTerminalCompletion directly.
//
// GH-4587: a poller/handler that just received a failed-looking IssueResult
// (Success=false, no PR/MR) must not treat that as a genuine failure and
// "unmark for retry" when the task is actually still being executed by
// someone else — the current execution_claims generation is held by a
// still-running execution, or the latest executions row for the task is
// itself non-terminal (queued/pending/running/decomposed, the same set
// IsTaskQueued and Dispatcher.IsActive use). Either condition means another
// dispatch is legitimately in flight; unmarking now would let a second
// channel re-offer the same task while the first is still working it.
func HasLiveExecutionOwner(store *memory.Store, taskID, projectPath string) (bool, error) {
	active, err := store.IsTaskQueued(taskID, projectPath)
	if err != nil {
		return false, err
	}
	if active {
		return true, nil
	}

	_, execID, found, err := store.LatestClaimGeneration(taskID, projectPath)
	if err != nil {
		return false, err
	}
	if !found {
		return false, nil
	}
	claimedExec, err := store.GetExecution(execID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			// Dangling claim, no executions row behind it — not a live
			// owner, same treatment nextRetryGeneration gives this case.
			return false, nil
		}
		return false, err
	}
	return !isTerminalExecutionStatus(claimedExec.Status), nil
}

// RepickBackoffState, SetRepickBackoffState, and ClearRepickBackoffState
// expose the store's repick_backoff table to callers outside this package —
// e.g. cmd/pilot's repickBackoffTracker (GH-4394). The tracker owns the
// exponential-growth policy and its own in-process cache for the hot path;
// these are thin store proxies so that cache is backed by the same durable
// ledger every other dispatch-admission state (execution_claims, etc.) uses,
// rather than resetting to empty on daemon restart or diverging across a
// shadow-DB split-brain (#4393).
func (d *Dispatcher) RepickBackoffState(key string) (consecutiveDrops int, nextAllowedAt time.Time, found bool, err error) {
	return d.store.GetRepickBackoff(key)
}

func (d *Dispatcher) SetRepickBackoffState(key string, consecutiveDrops int, nextAllowedAt time.Time) error {
	return d.store.SetRepickBackoff(key, consecutiveDrops, nextAllowedAt)
}

func (d *Dispatcher) ClearRepickBackoffState(key string) error {
	return d.store.ClearRepickBackoff(key)
}

// StallDropCount and SetStallDropCount expose the store's per-key stall-kill
// counter (GH-4502) — the carve-out for drops caused by the stall watchdog
// killing a healthy-but-slow session, tracked separately from the
// consecutive_drops genuine-failure counter above so 4 stall-kills can't
// wedge a task at dispatcherRepickHardCap the way pilot-console GH-24 did.
func (d *Dispatcher) StallDropCount(key string) (count int, found bool, err error) {
	return d.store.GetStallDropCount(key)
}

func (d *Dispatcher) SetStallDropCount(key string, count int) error {
	return d.store.SetStallDropCount(key, count)
}

// InfraDropCount and SetInfraDropCount expose the store's per-key
// infra-classified-repick counter (GH-4540/TASK-421) — the carve-out for
// drops caused by an environment/infra failure (e.g. a hosted git_clean
// preflight deadlock or a CI outage) rather than the task's own code,
// tracked separately from consecutive_drops the same way StallDropCount is.
func (d *Dispatcher) InfraDropCount(key string) (count int, found bool, err error) {
	return d.store.GetInfraDropCount(key)
}

func (d *Dispatcher) SetInfraDropCount(key string, count int) error {
	return d.store.SetInfraDropCount(key, count)
}

// ClaimLostDropCount and SetClaimLostBackoff expose the store's per-key
// claim-lost/already-done drop counter (GH-4540/TASK-421) to cmd/pilot's
// repickBackoffTracker — the sibling counter that grows the shared backoff
// cooldown window for a dispatch attempt refused because the task was
// already active or already terminally done, WITHOUT touching
// consecutive_drops (the counter beginWithGenerationRetry gates the hard cap
// on). See repickBackoffPersister in cmd/pilot/repick_backoff.go.
func (d *Dispatcher) ClaimLostDropCount(key string) (count int, found bool, err error) {
	return d.store.GetClaimLostDropCount(key)
}

func (d *Dispatcher) SetClaimLostBackoff(key string, claimLostDrops int, nextAllowedAt time.Time) error {
	return d.store.SetClaimLostBackoff(key, claimLostDrops, nextAllowedAt)
}

// ExecutionGeneration returns the execution_claims generation most recently
// claimed for (taskID, projectPath): 0 for an ordinary first attempt, >0 when
// beginWithGenerationRetry claimed a retry generation because the prior
// claim was terminal but the task was not yet done (GH-4394). Callers use
// this to distinguish a genuine fresh dispatch (safe to clear repick
// backoff) from a repick whose backoff was just extended directly against
// the store by beginWithGenerationRetry — clearing it unconditionally on any
// successful QueueTask return is what let GH-85 re-pick 5x in ~15 minutes
// with no backoff growth: every repick looked identical to a fresh dispatch
// from the poller-chokepoint's point of view.
func (d *Dispatcher) ExecutionGeneration(taskID, projectPath string) (int, error) {
	gen, _, found, err := d.store.LatestClaimGeneration(taskID, projectPath)
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, nil
	}
	return gen, nil
}

// QueueTask adds a task to the execution queue and returns the execution ID.
// The task will be executed by the project's worker in FIFO order.
// If a decomposer is configured and the task is complex, it will be split
// into subtasks that are queued instead of the parent task.
func (d *Dispatcher) QueueTask(ctx context.Context, task *Task) (string, error) {
	out, err := d.QueueTaskOutcome(ctx, task)
	return out.ExecutionID, err
}

// QueueOutcome is QueueTask's full result. ExecutionID is "" when the pickup
// was dropped as a duplicate (nil error); ClaimLostOwnerStatus then carries
// the status of the execution row that owns the blocking claim ("" when the
// lookup failed or the claim vanished), so the caller can tell a live owner
// (queued/pending/running/decomposed) from a terminal one (GH-6171).
type QueueOutcome struct {
	ExecutionID          string
	ClaimLostOwnerStatus string
}

// QueueTaskOutcome is QueueTask returning the claim-lost owner status as well.
func (d *Dispatcher) QueueTaskOutcome(ctx context.Context, task *Task) (QueueOutcome, error) {
	// GH-4347: serialize the duplicate check below with its own insert so two
	// concurrent QueueTask calls for the same task_id/project_path can't both
	// pass IsTaskQueued before either row lands. See dispatchMu's doc comment.
	d.dispatchMu.Lock()
	defer d.dispatchMu.Unlock()

	// Check for duplicate tasks (GH-4276: scoped to this task's project)
	exists, err := d.store.IsTaskQueued(task.ID, task.ProjectPath)
	if err != nil {
		d.log.Warn("Failed to check for duplicate task", slog.Any("error", err))
	} else if exists {
		return QueueOutcome{}, fmt.Errorf("task %s: %w", task.ID, ErrTaskAlreadyActive)
	}

	// GH-5808: hold a ticket the daily cap would refuse before spending a
	// decomposition pass on it. Begin enforces the same check authoritatively;
	// this is only the early exit. The task is left exactly as it is — nothing
	// written, no row, no label or comment (the dispatcher touches neither) —
	// and the poller re-offers it on its normal tick, which succeeds once the
	// org-local day rolls over (hold.ResumesAt).
	if hold := d.runner.DailyCapGate().Check(d.store, task); hold != nil {
		return QueueOutcome{}, hold
	}

	// Try decomposition if decomposer is configured
	if d.decomposer != nil {
		if TaskOptsOutOfDecomposition(task) {
			// GH-5350: short-circuit BEFORE calling Decompose() so the skip
			// is always logged, regardless of complexity tier — mirrors the
			// same explicit gate/log added to runner.go's Execute()-time
			// decomposer check. Decompose()'s internal label check only
			// surfaces via ReportableSkip below, which only fires when the
			// task's complexity tier would otherwise have triggered
			// decomposition.
			d.log.Info("decomposition skipped: no-decompose label",
				slog.String("task_id", task.ID),
			)
		} else {
			result := d.decomposer.Decompose(task)
			if result.Decomposed && len(result.Subtasks) > 1 {
				return d.queueDecomposedTask(ctx, task, result)
			}
			// GH-4271: an epic-classified (or otherwise at/above min_complexity)
			// task that does NOT enter decomposition previously left zero trace
			// at this queue-time decision point — see the matching runner.go
			// Execute() site for the direct-execution-time equivalent. execID
			// only exists once queueSingleTask creates the executions row below,
			// so the event write follows it rather than preceding it.
			if d.decomposer.ReportableSkip(result) {
				detail := d.decomposer.SkipLogDetail(result)
				d.log.Info(detail,
					slog.String("task_id", task.ID),
					slog.String("skip_reason", string(result.SkipReason)),
					slog.String("complexity", result.Complexity.String()),
				)
				out, err := d.queueSingleTaskOutcome(ctx, task)
				if err == nil && out.ExecutionID != "" {
					// execID == "" with a nil error means queueSingleTask dropped
					// an ErrClaimLost pickup silently — no executions row exists
					// here to attach this stage event to (GH-4359).
					d.recordExecutionEvent(out.ExecutionID, memory.StageDecompositionSkipped, detail)
				}
				return out, err
			}
		}
	}

	// Queue single task
	return d.queueSingleTaskOutcome(ctx, task)
}

// dispatcherRepickBackoffBaseInterval and dispatcherRepickBackoffMaxShift
// mirror the growth policy in cmd/pilot/repick_backoff.go (#4385) exactly.
// Duplicated rather than imported — cmd/pilot depends on this package, not
// the reverse, so importing it here would create a cycle — but both sides
// read/write the SAME repick_backoff store row (repickBackoffKey below
// matches cmd/pilot's), so as long as the formulas agree a repick from
// EITHER entry point grows the SAME cooldown (GH-4394 subtask 2).
const (
	dispatcherRepickBackoffBaseInterval = 30 * time.Second
	dispatcherRepickBackoffMaxShift     = 5
)

// dispatcherRepickHardCap is the hard ceiling on consecutive repicks for one
// task before beginWithGenerationRetry stops retrying altogether and marks
// the task's claimed execution "stalled" instead (GH-4394 subtask 5).
// Exponential backoff (capped at dispatcherRepickBackoffMaxShift, i.e.
// dispatcherRepickBackoffBaseInterval*32 ≈ 16 minutes) only slows repeats
// down — left unbounded, a task that can never succeed keeps burning a real
// backend execution every ~16 minutes forever. GH-85 hit 5 consecutive
// repicks in ~15 minutes with NO backoff growth at all before anyone
// noticed; matches cmd/pilot's repickBackoffWarnThreshold (the point at
// which that package's own log line escalates to WARN) so the WARN and the
// hard stop land on the same incident, not two different thresholds someone
// has to reconcile later.
const dispatcherRepickHardCap = 5

// DispatcherRepickHardCap is dispatcherRepickHardCap for cmd/pilot: the retry
// route refuses a failed task at this count of consecutive drops (GH-7072).
const DispatcherRepickHardCap = dispatcherRepickHardCap

// dispatcherStallRepickCap is the hard ceiling on consecutive stall-watchdog
// kills for one task before beginWithGenerationRetry stops granting
// stall-carved-out retries and stalls the task instead (GH-4502). Stall-kills
// are counted separately from dispatcherRepickHardCap's consecutiveDrops
// (see priorClaimWasStalled) because a stall-kill is not evidence the task's
// code is broken — it's a healthy session sitting in a long silent model
// turn that the watchdog killed defensively (incident: pilot-console GH-24,
// 4 identical stall-kills wedged a healthy task at the shared hard cap and
// required a manual re-arm). But this must not be an unlimited bypass
// either: until the silent-turn stall root cause ships (tracked separately),
// a complex-lane task can stall deterministically on every generation, and a
// pure bypass would retry forever, burning tokens on every attempt. Set
// higher than dispatcherRepickHardCap (8 vs 5) since stalls are a weaker
// signal of a doomed task than genuine failures are.
const dispatcherStallRepickCap = 8

// dispatcherInfraRepickCap is the hard ceiling on consecutive
// infra-classified repicks for one task before beginWithGenerationRetry
// stops granting infra-carved-out retries and stalls the task instead
// (GH-4540/TASK-421). Infra-classified failures (status "infra" — a hosted
// preflight deadlock, a CI outage) are counted separately from
// dispatcherRepickHardCap's consecutiveDrops (see priorClaimWasInfra)
// because they are not evidence the task's own code is broken (incident:
// GH-4526 accrued drops from environment failures alone). Set to the same
// value as dispatcherStallRepickCap: both are weaker signals of a doomed
// task than a genuine code failure, and reusing the established number
// avoids inventing a third arbitrary threshold.
const dispatcherInfraRepickCap = 8

// dispatcherNoProgressRepickCap is the lower ceiling on consecutive re-picks
// whose runs ended in a "no progress" outcome — a `declined` row, or a
// `no_op` row whose error carries the ghost-SHA guard's "no new commit
// produced" (GH-5800). Neither is terminal-done for HasTerminalCompletion
// (only an error-free no_op is), so the generic policy kept retrying them up
// to dispatcherRepickHardCap with a full executor session per attempt, each
// one re-reading the same issue body to find nothing to change (site#15: five
// runs in 40 minutes on an issue whose body did not match the page). A bare
// retry reproduces the outcome — only a rescoped body changes it — so the
// third pick stalls the task instead. Counted together (declined then a
// no-commit no_op is two) and from the claim history rather than
// consecutiveDrops, so unrelated earlier failures neither trip this early nor
// hide it. Not terminal-done outright: a label cycle after the body is fixed
// must still re-arm the task (GH-5139/GH-5212), and an empty-error no_op keeps
// its existing "nothing to change is done" behaviour. Set to 2 per the issue:
// one repeat distinguishes a flaky miss from a mis-specified body.
const dispatcherNoProgressRepickCap = 2

// noNewCommitErrorMarker is the ghost-SHA guard's error text (runner.go) that
// distinguishes a no-commit no_op row, which counts toward
// dispatcherNoProgressRepickCap, from a genuine error-free no_op, which does
// not.
const noNewCommitErrorMarker = "no new commit produced"

// repickBackoffKey namespaces backoff state by project path + task ID,
// matching cmd/pilot's repickBackoffKey — task_id alone is not unique across
// projects (GH-4276).
func repickBackoffKey(projectPath, taskID string) string {
	return projectPath + "|" + taskID
}

// priorClaimWasOperatorCancelled reports whether (taskID, projectPath)'s
// currently claimed execution — the one nextRetryGeneration just examined to
// grant this retry — has status "cancelled". There is no in-repo call site
// that writes "cancelled" (see store.go's UpdateExecutionStatus comment); it
// is a value an operator sets by hand (direct DB write) to unblock a wedged
// head-of-queue task. GH-4454 subtask 2: that manual intervention must not
// be treated as a failure by beginWithGenerationRetry's hard-cap accounting.
// Errors are treated as "not cancelled" — the caller falls through to the
// ordinary backoff/hard-cap path, which is the safe default.
func (d *Dispatcher) priorClaimWasOperatorCancelled(taskID, projectPath string) bool {
	_, execID, found, err := d.store.LatestClaimGeneration(taskID, projectPath)
	if err != nil || !found {
		return false
	}
	exec, err := d.store.GetExecution(execID)
	if err != nil {
		return false
	}
	return exec.Status == "cancelled"
}

// priorClaimWasStalled reports whether (taskID, projectPath)'s currently
// claimed execution — the one nextRetryGeneration just examined to grant
// this retry — was killed by the stall watchdog (status "stalled"). A
// stall-kill is not evidence the task's code is broken: it's a healthy
// session sitting in a long silent model turn that got killed defensively
// (the #4484 outcome taxonomy classifies stall as its own class in
// runner.go, but that classification was telemetry-only until GH-4502).
// Left uncarved-out, each stall-kill grew the SAME consecutiveDrops counter
// a real failure would, so 4 consecutive stall-kills wedged a healthy task
// at dispatcherRepickHardCap (incident: pilot-console GH-24). Errors are
// treated as "not stalled" — the caller falls through to the ordinary
// backoff/hard-cap path, which is the safe default.
func (d *Dispatcher) priorClaimWasStalled(taskID, projectPath string) bool {
	_, execID, found, err := d.store.LatestClaimGeneration(taskID, projectPath)
	if err != nil || !found {
		return false
	}
	exec, err := d.store.GetExecution(execID)
	if err != nil {
		return false
	}
	return exec.Status == string(ExecStatusStalled)
}

// priorClaimWasInfra reports whether (taskID, projectPath)'s currently
// claimed execution — the one nextRetryGeneration just examined to grant
// this retry — was classified as an infrastructure/environment failure
// (status "infra") rather than a genuine code failure. GH-4526 accrued
// consecutive_drops purely from environment failures (a hosted git_clean
// preflight deadlock and a CI infra outage) — the task's code was never at
// fault, but each drop counted identically to a real failure toward
// dispatcherRepickHardCap. Mirrors priorClaimWasStalled exactly, for the
// "infra" status instead of "stalled". Errors are treated as "not infra" —
// the caller falls through to the ordinary backoff/hard-cap path, which is
// the safe default.
func (d *Dispatcher) priorClaimWasInfra(taskID, projectPath string) bool {
	_, execID, found, err := d.store.LatestClaimGeneration(taskID, projectPath)
	if err != nil || !found {
		return false
	}
	exec, err := d.store.GetExecution(execID)
	if err != nil {
		return false
	}
	return exec.Status == string(ExecStatusInfra)
}

// priorClaimWasEnvClassFailure reports whether (taskID, projectPath)'s
// currently claimed execution — the one nextRetryGeneration just examined to
// grant this retry — failed (status "failed") with a credential/environment
// signature corroborated by the execution's own structural fields (zero
// tokens, no commit, no PR, sub-threshold duration — see
// executor.IsEnvClassFailure). GH-5211: a missing ANTHROPIC_API_KEY
// reproduces byte-identically on every retry — 0 tokens, no diff, ~4s —
// which otherwise trips priorClaimsHadIdenticalFailureStreak after just
// consecutiveIdenticalFailureThreshold attempts and escalates a pure
// infrastructure problem as if the task's own code were broken. Mirrors
// priorClaimWasStalled/priorClaimWasInfra: errors are treated as "not
// env-class" — the caller falls through to the ordinary backoff/hard-cap
// path, which is the safe default.
// Returns the claimed execution's error string alongside the bool (GH-5217)
// so the caller can derive the matched credential/env signature
// (MatchedEnvClassFailureSignature) for the failure-streak alert without a
// second store round-trip.
func (d *Dispatcher) priorClaimWasEnvClassFailure(taskID, projectPath string) (bool, string) {
	_, execID, found, err := d.store.LatestClaimGeneration(taskID, projectPath)
	if err != nil || !found {
		return false, ""
	}
	exec, err := d.store.GetExecution(execID)
	if err != nil || exec == nil {
		return false, ""
	}
	if exec.Status != string(ExecStatusFailed) {
		return false, ""
	}
	if !IsEnvClassFailure(exec.Error, exec.TokensTotal, exec.CommitSHA, exec.PRUrl, time.Duration(exec.DurationMs)*time.Millisecond) {
		return false, ""
	}
	return true, exec.Error
}

// envClassFailureStreakThreshold is N in "N consecutive env-class
// (credential/environment) failures in a row for the same (task_id,
// project_path)" (GH-5217). GH-5211 exempted env-class failures from the
// identical-failure streak escalation so they retry forever via ordinary
// backoff — correct (a broken credential is not evidence the task's own
// code is wrong), by founder decision, but it left a silent infinite retry
// loop announced only by an Info log line (PR#5214 review note 1). At this
// threshold, beginWithGenerationRetry emits a warning alert — purely
// additive; retries continue exactly as before — so a persistent
// credential break pages an operator instead of retrying invisibly
// forever.
const envClassFailureStreakThreshold = 5

// consecutiveEnvClassFailures counts how many of the most recent executions
// for (taskID, projectPath) — read newest-first via ListExecutionsForTask,
// the same recent-claims scan shape priorClaimsHadIdenticalFailureStreak
// uses below — are consecutive env-class (credential/environment) failures
// per IsEnvClassFailure. The scan stops at the first row that doesn't
// match (a success, a non-env-class failure, or any other status), so a
// successful or non-env-class generation resets the count to 0 on the very
// next call — no separate reset bookkeeping needed. GH-5217. Errors are
// treated as "no streak" (count 0), the safe default.
func (d *Dispatcher) consecutiveEnvClassFailures(taskID, projectPath string) int {
	execs, err := d.store.ListExecutionsForTask(taskID, projectPath)
	if err != nil {
		return 0
	}
	count := 0
	for _, exec := range execs {
		if exec.Status != string(ExecStatusFailed) {
			break
		}
		if !IsEnvClassFailure(exec.Error, exec.TokensTotal, exec.CommitSHA, exec.PRUrl, time.Duration(exec.DurationMs)*time.Millisecond) {
			break
		}
		count++
	}
	return count
}

// consecutiveIdenticalFailureThreshold is N in "the last N consecutive
// generations for the same (task_id, project_path) failed with the exact
// same error string" (GH-4586). A single failure could be any kind of
// one-off transient blip, but the SAME error string twice in a row means the
// retry changed nothing about the outcome — a third identical attempt is not
// going to behave differently either.
const consecutiveIdenticalFailureThreshold = 2

// identicalInfraStreakThreshold is N in "the last N consecutive generations
// for the same (task_id, project_path) ended with the status infra and the
// same errorCompareKey" (GH-6961). One more than
// consecutiveIdenticalFailureThreshold: a failure of the infrastructure is
// often gone at the next run, so a second identical one still earns a third
// run; a third means the cause is not transient (2026-12-08: five runs of
// 12 to 40 minutes each, all "push failed ... the base A is not an ancestor
// of the tip B", from a defect of the daemon).
const identicalInfraStreakThreshold = consecutiveIdenticalFailureThreshold + 1

// deterministicFailureReasonPrefix / identicalFailureStreakReasonPrefix tag
// the reason string escalateStalledTask persists to the claimed execution's
// Error column for the two GH-4586 operator-attention triggers below. They
// exist so priorClaimWasEscalatedForOperatorAttention (consulted on every
// later beginWithGenerationRetry call for the same claim) can recognize "this
// stalled status was OUR escalation" and stay sticky, instead of falling
// through to priorClaimWasStalled and minting free stall-carve-out retries
// forever — the exact bypass GH-4502's ordering comment (see the hard-cap
// check above priorClaimWasStalled) already had to guard against for the
// repick-hard-cap escalation.
const (
	deterministicFailureReasonPrefix   = "deterministic failure (will not retry): "
	identicalFailureStreakReasonPrefix = "consecutive identical failures (will not retry): "
	noProgressRepickReasonPrefix       = "no-progress repick cap reached (will not retry): "
	declinedStalledReasonPrefix        = "declined after one run (will not retry): "
)

// declinedErrorPrefix starts the error text of a declined row that carries
// Claude's DECLINED:<reason> reason (ExecutionLifecycle.Classify, GH-6033).
const declinedErrorPrefix = "declined: "

// declinedStallReason returns the quoted decline reason when exec is a
// declined row, not a refusal, whose error carries one (declinedErrorPrefix).
// A decline is a judgement on the issue body, so re-running the same body
// cannot change it. A decline without a parsed reason (or a refusal, which
// escalateRefusal handles) reports false and falls through to the generic
// no-progress cap. GH-6033.
func declinedStallReason(exec *memory.Execution) (string, bool) {
	if exec == nil || exec.Status != string(ExecStatusDeclined) || IsRefusalFailure(exec.Error) {
		return "", false
	}
	reason, ok := strings.CutPrefix(exec.Error, declinedErrorPrefix)
	reason = strings.TrimSpace(reason)
	if !ok || reason == "" {
		return "", false
	}
	return reason, true
}

// priorClaimWasDeclined reports whether (taskID, projectPath)'s currently
// claimed execution is a decline carrying a stall-worthy reason
// (declinedStallReason), returning that reason. GH-6042: reads the claimed row
// so the row judged is the row escalateStalledTask stalls. Errors are treated
// as "not declined" — the caller falls through to the ordinary cap path.
func (d *Dispatcher) priorClaimWasDeclined(taskID, projectPath string) (string, bool) {
	_, execID, found, err := d.store.LatestClaimGeneration(taskID, projectPath)
	if err != nil || !found {
		return "", false
	}
	exec, err := d.store.GetExecution(execID)
	if err != nil || exec == nil {
		return "", false
	}
	return declinedStallReason(exec)
}

// isNoProgressOutcome reports whether exec ended in an outcome that counts
// toward dispatcherNoProgressRepickCap: status "declined", or status "no_op"
// with the ghost-SHA guard's "no new commit produced" error (GH-5800). An
// error-free no_op is deliberately excluded — it is terminal-done.
func isNoProgressOutcome(exec *memory.Execution) bool {
	switch exec.Status {
	case string(ExecStatusDeclined):
		return true
	case string(ExecStatusNoOp):
		return strings.Contains(strings.ToLower(exec.Error), noNewCommitErrorMarker)
	}
	return false
}

// consecutiveNoProgressOutcomes counts the most recent executions for
// (taskID, projectPath) — newest-first via ListExecutionsForTask, the same
// scan shape consecutiveEnvClassFailures uses — that are consecutive
// isNoProgressOutcome rows. The scan stops at the first row that isn't one,
// so any other outcome (including the "failed" row a label-cycle re-arm
// demotes a stalled row to) resets the count with no separate bookkeeping.
// Returns the count and the newest row's outcome label for the operator
// comment. GH-5800. Errors are treated as "no streak" (0), the safe default.
func (d *Dispatcher) consecutiveNoProgressOutcomes(taskID, projectPath string) (int, string) {
	execs, err := d.store.ListExecutionsForTask(taskID, projectPath)
	if err != nil {
		return 0, ""
	}
	count := 0
	label := ""
	for _, exec := range execs {
		if !isNoProgressOutcome(exec) {
			break
		}
		if count == 0 {
			label = exec.Status
			if exec.Status == string(ExecStatusNoOp) {
				label = "no_op (" + noNewCommitErrorMarker + ")"
			}
		}
		count++
	}
	return count, label
}

// priorClaimWasDeterministicFailure reports whether (taskID, projectPath)'s
// currently claimed execution — the one nextRetryGeneration just examined to
// grant this retry — failed (status "failed") with a deterministic error
// class per IsDeterministicFailure (a "blocked:" hard-guard veto, or any
// pattern IsPermanentFailure already flags). Such a failure reproduces
// identically on a bare retry — the task's own spec or a hard guard rejected
// it, not a transient environment blip — so beginWithGenerationRetry must
// not spend a fresh generation reproducing it. GH-4586. Returns the prior
// error string alongside the bool so the caller can surface it verbatim in
// the operator-attention reason. Errors are treated as "not deterministic" —
// the caller falls through to the ordinary backoff/hard-cap path, which is
// the safe default.
func (d *Dispatcher) priorClaimWasDeterministicFailure(taskID, projectPath string) (bool, string) {
	_, execID, found, err := d.store.LatestClaimGeneration(taskID, projectPath)
	if err != nil || !found {
		return false, ""
	}
	exec, err := d.store.GetExecution(execID)
	if err != nil || exec == nil {
		return false, ""
	}
	if exec.Status != string(ExecStatusFailed) {
		return false, ""
	}
	// GH-6924: a quality gate that cannot run in this environment fails the
	// same way on every run; only a person who repairs the host can change it.
	if !IsDeterministicFailure(exec.Error) && !isGateEnvironmentFailure(exec.Error) {
		return false, ""
	}
	return true, exec.Error
}

// isGateTimeoutFailure reports whether a failure text names a quality gate
// that its time limit killed: a gate line of qualityGateFailureSummary
// ("- gate `test`: `make test-changed` timed out after 10m0s ...") holds
// "timed out". GH-6889: a loaded host repeats the same time-limit text on each
// run though no code failed, so such a failure must not form an
// identical-failure streak; the ordinary retry limit still applies.
func isGateTimeoutFailure(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "- gate `") && strings.Contains(line, "timed out") {
			return true
		}
	}
	return false
}

// isGateEnvironmentFailure reports whether a failure text names a quality
// gate that cannot run in this environment: a gate line of
// qualityGateFailureSummary ("- gate `build`: `make build` cannot run in this
// environment (make: bun: Permission denied): not a code failure") holds
// gateEnvironmentMarker. GH-6924: no code change repairs such a gate, so the
// ticket stops at its first failure instead of running again.
func isGateEnvironmentFailure(text string) bool {
	return len(gateEnvironmentLines(text)) > 0
}

// gateEnvironmentLines returns the gate lines of text that isGateEnvironmentFailure matches.
func gateEnvironmentLines(text string) []string {
	var lines []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "- gate") && strings.Contains(line, gateEnvironmentMarker) {
			lines = append(lines, line)
		}
	}
	return lines
}

// gateEnvironmentRepairHint is the sentence of the stop reason of a gate
// that cannot run in this environment (GH-6924).
const gateEnvironmentRepairHint = "A person must repair the host (install the tool in a system path, or give the gate a variant with no container) and re-arm the ticket."

// gateEnvironmentStopReason builds the stop reason of a failure that
// isGateEnvironmentFailure matches: each gate line (the gate command and the
// matched line) and gateEnvironmentRepairHint.
func gateEnvironmentStopReason(errStr string) string {
	return "a quality gate cannot run in this environment:\n" +
		strings.Join(gateEnvironmentLines(errStr), "\n") + "\n\n" + gateEnvironmentRepairHint
}

// priorClaimsHadIdenticalFailureStreak reports whether the most recent
// consecutiveIdenticalFailureThreshold executions recorded for (taskID,
// projectPath) all have status "failed" and share the exact same, non-empty
// Error string — independent of whether that error matches a known
// deterministic class (GH-4586). Executions are read newest-first via
// ListExecutionsForTask, which mirrors how beginWithGenerationRetry itself
// creates one fresh execution row per granted generation, so the newest rows
// line up with the newest generations. Two identical failures in a row means
// the retry changed nothing about the outcome, so granting a third
// generation is unlikely to behave differently either. Errors (or fewer than
// threshold rows) are treated as "no streak" — the caller falls through to
// the ordinary backoff/hard-cap path, which is the safe default. A quality
// gate time-limit failure (isGateTimeoutFailure) never counts (GH-6889).
func (d *Dispatcher) priorClaimsHadIdenticalFailureStreak(taskID, projectPath string) (bool, string) {
	execs, err := d.store.ListExecutionsForTask(taskID, projectPath)
	if err != nil || len(execs) < consecutiveIdenticalFailureThreshold {
		return false, ""
	}
	recent := execs[:consecutiveIdenticalFailureThreshold]
	firstErr := recent[0].Error
	if firstErr == "" || isGateTimeoutFailure(firstErr) {
		return false, ""
	}
	for _, exec := range recent {
		if exec.Status != string(ExecStatusFailed) || exec.Error != firstErr {
			return false, ""
		}
	}
	return true, firstErr
}

// identicalInfraStreak counts the executions recorded for (taskID,
// projectPath), newest first, that in a row have the status "infra" and the
// errorCompareKey of the newest one, up to identicalInfraStreakThreshold
// (GH-6961). The key, not the string: the texts of two runs that fail on one
// rule differ in commit IDs, paths and times. A row with another status ends
// the count. It returns the count and the Error of the newest row; a read
// error, or a newest row that is not infra or has no Error, counts 0.
func (d *Dispatcher) identicalInfraStreak(taskID, projectPath string) (int, string) {
	execs, err := d.store.ListExecutionsForTask(taskID, projectPath)
	if err != nil || len(execs) == 0 || execs[0].Status != string(ExecStatusInfra) || execs[0].Error == "" {
		return 0, ""
	}
	newest := execs[0].Error
	key := errorCompareKey(newest)
	count := 0
	for _, exec := range execs {
		if count == identicalInfraStreakThreshold || exec.Status != string(ExecStatusInfra) || errorCompareKey(exec.Error) != key {
			break
		}
		count++
	}
	return count, newest
}

// priorClaimWasEscalatedForOperatorAttention reports whether (taskID,
// projectPath)'s currently claimed execution was already routed to the
// GH-4586 operator-attention path (status "stalled" with a reason string
// carrying deterministicFailureReasonPrefix or
// identicalFailureStreakReasonPrefix) by a previous call to
// escalateDeterministicFailure / escalateIdenticalFailureStreak. Consulted
// BEFORE priorClaimWasStalled so a later poll tick — which would otherwise
// see status "stalled" on the same claimed execution and (wrongly) treat it
// as a genuine watchdog stall-kill eligible for the stall carve-out — stays
// pinned to the operator-attention path instead of minting free retries
// forever. Mirrors the ordering discipline the GH-4502 hard-cap check above
// priorClaimWasStalled already established for exactly this class of bypass.
func (d *Dispatcher) priorClaimWasEscalatedForOperatorAttention(taskID, projectPath string) (bool, string) {
	escalated, exec := ClaimedRowIsEscalatedStall(d.store, taskID, projectPath)
	if !escalated {
		return false, ""
	}
	return true, exec.Error
}

// ClaimedRowIsEscalatedStall reports whether the execution row that the claim
// ledger points at for (taskID, projectPath) is an escalated stall: status
// "stalled" and a reason with one of the prefixes that the operator-attention
// path writes (deterministic failure, identical failure streak, no-progress
// cap, decline). The second value is that row, nil when the first is false. A
// failed lookup reports false.
//
// GH-7200: the ProjectPath of the row can differ from projectPath. The claim
// ledger compares the path with its symlinks resolved, a query on the
// executions table compares it as it was stored. A caller that reads or writes
// the rows of the task must use the path of the returned row.
//
// Exported for the GitHub poller's admission check in cmd/pilot (GH-7189):
// the dispatcher refuses each dispatch of such a task, so the poller looks for
// re-arm evidence before it offers the task. A stall with any other reason is
// not one of these; the dispatcher may still grant it a new generation.
func ClaimedRowIsEscalatedStall(store *memory.Store, taskID, projectPath string) (bool, *memory.Execution) {
	_, execID, found, err := store.LatestClaimGeneration(taskID, projectPath)
	if err != nil || !found {
		return false, nil
	}
	exec, err := store.GetExecution(execID)
	if err != nil || exec == nil || exec.Status != string(ExecStatusStalled) {
		return false, nil
	}
	if strings.HasPrefix(exec.Error, deterministicFailureReasonPrefix) ||
		strings.HasPrefix(exec.Error, identicalFailureStreakReasonPrefix) ||
		strings.HasPrefix(exec.Error, noProgressRepickReasonPrefix) ||
		strings.HasPrefix(exec.Error, declinedStalledReasonPrefix) {
		return true, exec
	}
	return false, nil
}

// priorClaimWasRefusal reports whether (taskID, projectPath)'s currently
// claimed execution — the one nextRetryGeneration just examined to grant
// this retry — failed (status "failed") with a model refusal per
// IsRefusalFailure (an explicit stop_reason "refusal" observed during
// streaming, formatted by backend_claudecode.go as "refusal: <category>:
// <explanation>"). GH-5232: unlike an env-class or transient failure, a
// refusal reproduces identically on every retry — the model already made a
// deliberate policy decision, and no amount of retrying changes that; only
// revising the task's own text can. Mirrors priorClaimWasDeterministicFailure
// in shape, but the caller (beginWithGenerationRetry) routes matches to
// escalateRefusal instead of escalateStalledTask, since a refusal must
// terminate cleanly WITHOUT the stalled status or pilot-blocked label that
// escalateStalledTask always applies — see escalateRefusal's doc comment.
// Returns the prior error string alongside the bool so the caller can
// surface it verbatim in the issue comment. Errors are treated as "not a
// refusal" — the caller falls through to the ordinary backoff/hard-cap path,
// the safe default.
func (d *Dispatcher) priorClaimWasRefusal(taskID, projectPath string) (bool, string) {
	_, execID, found, err := d.store.LatestClaimGeneration(taskID, projectPath)
	if err != nil || !found {
		return false, ""
	}
	exec, err := d.store.GetExecution(execID)
	if err != nil || exec == nil {
		return false, ""
	}
	if exec.Status != string(ExecStatusFailed) || !IsRefusalFailure(exec.Error) {
		return false, ""
	}
	return true, exec.Error
}

// priorClaimWasEscalatedRefusal reports whether (taskID, projectPath)'s
// currently claimed execution was already routed to escalateRefusal by a
// previous call (status "declined", with the original "refusal: ..." error
// text left unchanged — escalateRefusal only flips the status, never
// rewrites the diagnostic text). GH-5232: consulted BEFORE priorClaimWasRefusal
// so a later poll tick — which would otherwise see status "declined" and no
// longer match priorClaimWasRefusal's "failed" status check, falling through
// to the ordinary backoff path and minting a fresh generation against a task
// that can never succeed on retry — instead stays pinned to "already
// escalated, do not retry, do not re-comment". Mirrors the ordering
// discipline priorClaimWasEscalatedForOperatorAttention established for the
// stalled/pilot-blocked escalation path.
func (d *Dispatcher) priorClaimWasEscalatedRefusal(taskID, projectPath string) (bool, string) {
	_, execID, found, err := d.store.LatestClaimGeneration(taskID, projectPath)
	if err != nil || !found {
		return false, ""
	}
	exec, err := d.store.GetExecution(execID)
	if err != nil || exec == nil {
		return false, ""
	}
	if exec.Status != string(ExecStatusDeclined) || !IsRefusalFailure(exec.Error) {
		return false, ""
	}
	return true, exec.Error
}

// nextRetryGeneration inspects the highest execution_claims generation
// currently held for (taskID, projectPath) and reports whether a fresh
// Begin(..., generation+1) is warranted (GH-4372). Three outcomes:
//   - no claim row at all, or the claimed execution is still LIVE
//     (queued/running): retry=false — this is the ordinary duplicate-pickup
//     race ErrClaimLost exists to catch; the caller must keep dropping it
//     silently.
//   - the claimed execution is terminal (dead — the owning run finished) AND
//     the task is already "done" per HasTerminalCompletion (a genuine
//     deliverable, a no_op with no error, or an operator cancel): retry=false
//     — preserves GH-4350's invariant that a no_op'd task must never be
//     re-armed, and its GH-4678 extension that a canceled task must never be
//     re-armed either. isTerminalExecutionStatus already counts "canceled" as
//     terminal (so this reaches the done-check at all instead of the live-
//     owner branch below), and HasTerminalCompletion counts any "canceled"
//     row as done regardless of its error text (a cancel reason is expected
//     there, unlike the no_op case) — together that's enough for a canceled
//     row to always land on this branch, with no separate carve-out needed:
//     no generation+1, no repick-hard-cap exemption, ever (AC2/GH-4678).
//   - the claimed execution is terminal but the task is NOT yet done (e.g.
//     failed, stalled): retry=true, generation = claimed generation + 1.
func (d *Dispatcher) nextRetryGeneration(taskID, projectPath string) (generation int, retry bool, err error) {
	gen, execID, found, err := d.store.LatestClaimGeneration(taskID, projectPath)
	if err != nil || !found {
		return 0, false, err
	}

	claimedExec, err := d.store.GetExecution(execID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, false, err
	}
	// GH-4409: sql.ErrNoRows means the claim row survives but the executions
	// row it names does not — either Begin's save-failure case (claim landed,
	// the executions INSERT never did) or a dangling claim left behind by
	// deleteOrphanRunningRow / boot reconciliation deleting an execution row
	// without pruning its claims (both current call sites only delete rows
	// they've already confirmed are done, but a future caller deleting a
	// claimed row for a NOT-done task must not wedge that task forever).
	// Neither case is a live owner, so fall through to the done-check below
	// instead of the old conservative "treat as still owned" — that
	// short-circuited before HasTerminalCompletion could ever run, so a
	// not-done task behind a dangling claim retried nothing, silently,
	// forever.
	if err == nil && !isTerminalExecutionStatus(claimedExec.Status) {
		return 0, false, nil // live owner — today's ErrClaimLost drop path
	}

	done, err := HasTerminalCompletion(d.store, taskID, projectPath)
	if err != nil {
		return 0, false, err
	}
	if done {
		return 0, false, nil // GH-4350: already "done" — must not re-arm
	}

	return gen + 1, true, nil
}

// stopAfterFinalOutcome runs the four checks that need nothing but the outcome
// of the runs so far to know that a further run cannot help: a refusal, a
// deterministic failure, a decline and the no-progress cap, in this order. On
// the first match it escalates the task and reports true: no generation may be
// claimed. gen is only named in the log of the escalation.
//
// GH-7272: the pickup (beginClaimWithGenerationRetry) and the end of a run
// (SettleFinishedRun) both call it, and can do so at the same time. The
// conditional write of the escalations lets one of them report; the two
// "already escalated" checks below are for the other one. Its caller looked for
// an escalation before the row was held, so without them it would take the hold
// marker for a decline that counts as no progress, or fall through to the
// stall carve-out and get a run.
//
// atRunEnd is true only for SettleFinishedRun; escalateDeterministicFailure
// has the one rule that depends on it (GH-7279).
func (d *Dispatcher) stopAfterFinalOutcome(task *Task, gen int, atRunEnd bool) bool {
	// GH-5232: a model refusal (explicit stop_reason "refusal", classified by
	// IsRefusalFailure) reproduces identically on every retry — the model
	// already made a deliberate policy decision about the task as written, and
	// only revising the task text can change that. Route straight to
	// escalateRefusal on the very first occurrence, same as a deterministic
	// failure, but WITHOUT ever touching escalateStalledTask — a refusal must
	// not be marked "stalled" or labeled "pilot-blocked" (see escalateRefusal).
	if wasRefusal, errStr := d.priorClaimWasRefusal(task.ID, task.ProjectPath); wasRefusal {
		d.escalateRefusal(task, errStr)
		return true
	}

	// GH-7272: the other caller held the refusal after our caller looked.
	if wasEscalated, _ := d.priorClaimWasEscalatedRefusal(task.ID, task.ProjectPath); wasEscalated {
		return true
	}

	// GH-4586: a deterministic failure (a "blocked:" hard-guard veto, or any
	// class IsPermanentFailure already flags — e.g. the GH-4496 memory-doc
	// deletion veto) reproduces identically on a bare retry: the task's own
	// spec or a hard guard rejected the diff, not a transient environment
	// blip. Spending a fresh generation reproducing it only delays the
	// eventual repick-hard-cap stall while still burning consecutiveDrops
	// toward it — route straight to the operator-attention path instead, on
	// the very first occurrence, rather than waiting for
	// dispatcherRepickHardCap.
	if isDeterministic, errStr := d.priorClaimWasDeterministicFailure(task.ID, task.ProjectPath); isDeterministic {
		d.escalateDeterministicFailure(task, gen, errStr, atRunEnd)
		return true
	}

	// GH-6033: a decline is a judgement on the issue body, which a re-run
	// cannot change — stall on the first one and quote its reason instead of
	// spending dispatcherNoProgressRepickCap runs.
	// Reads the claimed row, like the sibling checks above: escalateStalledTask
	// stalls the row the claim ledger points at, so that is the row whose
	// decline must be judged, not the newest row ListExecutionsForTask returns.
	if reason, ok := d.priorClaimWasDeclined(task.ID, task.ProjectPath); ok {
		d.stallTaskAfterDecline(task, gen, reason)
		return true
	}

	// GH-5800: a declined or no-commit no_op prior claim is not terminal-done,
	// so it would otherwise ride the generic backoff all the way to
	// dispatcherRepickHardCap, one full executor session per attempt. The
	// same issue body reproduces the same "nothing to change" outcome, so
	// stall at the lower dispatcherNoProgressRepickCap and ask for a rescope.
	if n, outcome := d.consecutiveNoProgressOutcomes(task.ID, task.ProjectPath); n >= dispatcherNoProgressRepickCap {
		d.stallTaskAfterNoProgressCap(task, gen, n, outcome)
		return true
	}

	// GH-7272: the other caller stalled the row after our caller looked.
	wasEscalated, _ := d.priorClaimWasEscalatedForOperatorAttention(task.ID, task.ProjectPath)
	return wasEscalated
}

// SettleFinishedRun reports a stop that is final when the run of execID ends
// (GH-7272): the status, comment, labels and alert that the next pickup would
// write, without the wait for that pickup. Call it after the finished row has
// been read, because it can change the status and error of that row.
//
// It claims no generation and does not grow the repick backoff. It does nothing
// when the task has a newer claim, is done, was cancelled by an operator or is
// already escalated, or when the dispatcher stops; the check at the pickup then
// decides as before.
//
// GH-7279: it also does nothing for a ticket of another tracker. No comment can
// be written there, and a tracker that never offers a failed ticket again would
// leave the row stalled, which the daily brief and the receipts do not read.
func (d *Dispatcher) SettleFinishedRun(task *Task, execID string) {
	if task == nil || execID == "" || d.ctx.Err() != nil || !hasGitHubIssue(task) {
		return
	}

	gen, claimedExecID, found, err := d.store.LatestClaimGeneration(task.ID, task.ProjectPath)
	if err != nil {
		d.log.Warn("finished run not settled: failed to read the latest claim",
			slog.String("task_id", task.ID),
			slog.String("project", task.ProjectPath),
			slog.Any("error", err))
		return
	}
	if !found || claimedExecID != execID {
		return
	}

	if d.priorClaimWasOperatorCancelled(task.ID, task.ProjectPath) {
		return
	}
	if wasEscalated, _ := d.priorClaimWasEscalatedForOperatorAttention(task.ID, task.ProjectPath); wasEscalated {
		return
	}
	if wasEscalated, _ := d.priorClaimWasEscalatedRefusal(task.ID, task.ProjectPath); wasEscalated {
		return
	}

	// nextRetryGeneration asks this for the pickup: an older row can have
	// become completed during the run, and a done task has nothing to stop.
	done, err := d.HasTerminalCompletion(task.ID, task.ProjectPath)
	if err != nil {
		d.log.Warn("finished run not settled: failed to check for a completed execution",
			slog.String("task_id", task.ID),
			slog.String("project", task.ProjectPath),
			slog.Any("error", err))
		return
	}
	if done {
		return
	}

	d.stopAfterFinalOutcome(task, gen+1, true)
}

// beginWithGenerationRetry wraps ExecutionLifecycle.Begin(task, initial) so a
// claim loss caused by a DEAD prior claim (the owning execution finished, but
// the task isn't done yet — e.g. it failed) automatically retries at
// generation+1 instead of retrying generation 0 forever. GH-4372: a task
// that failed once was permanently unable to re-pick, since its claim on
// generation 0 was already permanently occupied by the terminal failure and
// every re-pick attempt kept retrying that same occupied generation.
//
// Returns ("", nil) for the two "drop this pickup silently" outcomes callers
// already handle identically: a live owner (today's ErrClaimLost duplicate-
// pickup case) or a dead owner whose task is already done and must not be
// re-armed (GH-4350's no_op invariant). A genuine store error still
// surfaces.
func (d *Dispatcher) beginClaimWithGenerationRetry(task *Task, initial Status) (string, error) {
	lifecycle := NewExecutionLifecycle(d.store)
	lifecycle.SetDailyCapGate(d.runner.DailyCapGate())
	execID, err := lifecycle.Begin(task, initial)
	if err == nil {
		return execID, nil
	}
	if !errors.Is(err, ErrClaimLost) {
		// GH-5808: a daily-cap hold lands here too. Begin returns it before
		// claiming anything, so none of the retry accounting below (backoff,
		// consecutive drops, hard cap) runs for a held task.
		return "", err
	}

	gen, retry, decErr := d.nextRetryGeneration(task.ID, task.ProjectPath)
	if decErr != nil {
		d.log.Warn("failed to evaluate retry generation after claim loss — dropping pickup",
			slog.String("task_id", task.ID),
			slog.String("project", task.ProjectPath),
			slog.Any("error", decErr))
		return "", nil
	}
	if !retry {
		return "", nil
	}

	backoffKey := repickBackoffKey(task.ProjectPath, task.ID)

	// GH-4454 subtask 2: an operator manually cancelling a wedged
	// head-of-queue execution to unblock the lane is not evidence the task
	// can't succeed — unlike a genuine failure, it's deliberate human
	// intervention. Left uncounted-for, each cancel-and-repick cycle still
	// grew the SAME consecutiveDrops counter a real failure would, so an
	// operator trying to rescue a wedged task tripped
	// dispatcherRepickHardCap on their own unblock attempts and permanently
	// stalled the very task they were trying to save (GH-4454: 7h silent
	// idle after a wedged head issue starved its lane). Clear any
	// accumulated backoff state and grant the retry immediately, without
	// consulting or growing the hard-cap counter.
	if d.priorClaimWasOperatorCancelled(task.ID, task.ProjectPath) {
		if err := d.ClearRepickBackoffState(backoffKey); err != nil {
			d.log.Warn("failed to clear repick backoff state for operator-cancelled claim",
				slog.String("task_id", task.ID),
				slog.String("project", task.ProjectPath),
				slog.Any("error", err))
		}
		retryExecID, retryErr := lifecycle.Begin(task, initial, gen)
		if retryErr == nil {
			d.log.Info("dispatch re-pick: prior claim was operator-cancelled — claiming next generation without counting toward repick hard cap",
				slog.String("task_id", task.ID),
				slog.String("project", task.ProjectPath),
				slog.Int("generation", gen),
			)
			return retryExecID, nil
		}
		if errors.Is(retryErr, ErrClaimLost) {
			// Race: another channel claimed generation gen between our
			// decision and this Begin call — drop it, same as any other
			// duplicate pickup.
			return "", nil
		}
		return "", fmt.Errorf("failed to save retry execution: %w", retryErr)
	}

	// GH-4586: a prior poll tick already routed this claim to the
	// operator-attention path below (deterministic failure or an identical
	// failure streak) and marked it "stalled" as the hold marker — the exact
	// same status a genuine watchdog stall-kill uses. Recognizing "this is OUR
	// escalation" here, before priorClaimWasStalled ever runs, keeps the task
	// pinned to the operator-attention path instead of falling through to the
	// stall carve-out and minting a fresh, free generation on every later poll
	// tick (the same bypass class the GH-4502 hard-cap check above
	// priorClaimWasStalled already exists to prevent for that escalation).
	if wasEscalated, reason := d.priorClaimWasEscalatedForOperatorAttention(task.ID, task.ProjectPath); wasEscalated {
		d.escalateStalledTask(task, gen, 0, reason, nil, false)
		return "", nil
	}

	// GH-5232: a prior poll tick already escalated this claim as a model
	// refusal (escalateRefusal below marks it "declined") — recognized here,
	// before any other check runs, so the task stays pinned to "will not
	// retry" instead of falling through to the ordinary backoff path once its
	// status no longer matches priorClaimWasRefusal's "failed" check.
	if wasEscalated, _ := d.priorClaimWasEscalatedRefusal(task.ID, task.ProjectPath); wasEscalated {
		return "", nil
	}

	// GH-7272: the refusal, deterministic-failure, decline and no-progress
	// stops, shared with SettleFinishedRun, which reports them when the run
	// ends. This is the fallback for a run that nobody settled.
	if d.stopAfterFinalOutcome(task, gen, false) {
		return "", nil
	}

	// GH-5211: an env-class (credential/environment) failure is not evidence
	// the task's own code is broken — the process never got far enough to
	// even attempt the task. Left uncarved-out, a missing ANTHROPIC_API_KEY
	// reproduces byte-identically on every retry and trips the SAME
	// identical-failure-streak escalation a genuine deterministic code
	// failure does, below, escalating pure infrastructure to stalled +
	// pilot-blocked after just consecutiveIdenticalFailureThreshold
	// attempts. Checked immediately before the streak check so an env-class
	// streak never reaches escalateIdenticalFailureStreak; unlike the
	// stall/infra carve-outs, this does not mint free retries against a
	// separate drop counter — it simply falls through to the ordinary
	// backoff/hard-cap path below, retrying via nextRetryGeneration with the
	// existing repick backoff pacing.
	if wasEnvClass, envErrStr := d.priorClaimWasEnvClassFailure(task.ID, task.ProjectPath); wasEnvClass {
		streak := d.consecutiveEnvClassFailures(task.ID, task.ProjectPath)
		d.log.Info("dispatch re-pick: prior claim was an env-class (credential/environment) failure — exempt from identical-failure streak escalation",
			slog.String("task_id", task.ID),
			slog.String("project", task.ProjectPath),
			slog.Int("generation", gen),
			slog.Int("consecutive_env_class_failures", streak),
		)

		// GH-5217: retries continue exactly as above (this branch falls
		// through to the ordinary backoff path below, unchanged) — the
		// alert is purely additive. It closes the silence gap PR#5214's
		// review flagged: without it, a hosted tenant with a persistently
		// broken credential retries forever announced only by the Info
		// line above. Fires once the streak crosses
		// envClassFailureStreakThreshold and again on any later crossing
		// call that clears the rule's cooldown (alerts.Engine
		// handleEnvClassFailureStreak) while the streak persists; a
		// successful or non-env-class generation resets the count to 0 on
		// the very next call, so the alert stops on its own once the
		// credential is fixed.
		if streak >= envClassFailureStreakThreshold && d.runner != nil {
			signature := MatchedEnvClassFailureSignature(envErrStr)
			d.runner.EmitAlertEvent(AlertEvent{
				Type:      AlertEventTypeEnvClassFailureStreak,
				TaskID:    task.ID,
				TaskTitle: task.Title,
				Project:   task.ProjectPath,
				Error:     envErrStr,
				Metadata: map[string]string{
					"task_id":              task.ID,
					"project":              task.ProjectPath,
					"consecutive_failures": fmt.Sprintf("%d", streak),
					"credential_signature": signature,
				},
				Timestamp: time.Now(),
			})
		}
	} else if hadStreak, errStr := d.priorClaimsHadIdenticalFailureStreak(task.ID, task.ProjectPath); hadStreak {
		// GH-4586: independent of error class, the last
		// consecutiveIdenticalFailureThreshold consecutive generations
		// failing with the exact same error string means the retry changed
		// nothing about the outcome — the task is durably stuck, not
		// transiently unlucky. Route to the same operator-attention path
		// rather than burning another generation reproducing it a third
		// time.
		d.escalateIdenticalFailureStreak(task, gen, errStr)
		return "", nil
	}

	// GH-4394 subtask 2: cmd/pilot's per-issue backoff (#4385) only gates
	// whether handleIssueGeneric calls QueueTask at all — it has no
	// visibility into a repick decided *inside* this call, and QueueTask's
	// only production caller IS handleIssueGeneric. That let this path
	// bypass the throttle entirely: every poll tick that got past the outer
	// gate found a fresh terminal-but-not-done claim here and re-armed
	// unconditionally (GH-85: 5 repicks in ~15 min, no backoff growth).
	// Consult the same persisted repick_backoff row before claiming a fresh
	// generation, so consecutive repicks back off exponentially too. Read
	// here (rather than after the GH-4502 stall check below) so the hard-cap
	// check that follows immediately can run BEFORE priorClaimWasStalled is
	// ever consulted — see that check's comment for why the order matters.
	//
	// GH-4394 subtask 3: GH-85 happened to be dispatched against the
	// registered pilot-canary-sandbox project (GH-4240/TASK-379), raising the
	// hypothesis that task.IsCanary/ProjectConfig.Canary might short-circuit
	// this gate the same way it deliberately short-circuits metrics recording
	// elsewhere (runner.go's `!task.IsCanary` guards). Investigated and ruled
	// out: this gate is keyed only on ProjectPath+TaskID (both stable,
	// config-registered values, identical for a canary or a real project) and
	// never inspects IsCanary. See
	// TestDispatcher_BeginWithGenerationRetry_ThrottlesCanaryProjectSameAsRegular.
	consecutiveDrops, nextAllowedAt, found, boErr := d.RepickBackoffState(backoffKey)
	if boErr != nil {
		d.log.Warn("failed to read repick backoff state — dropping retry to be safe",
			slog.String("task_id", task.ID),
			slog.String("project", task.ProjectPath),
			slog.Any("error", boErr))
		return "", nil
	}
	// GH-4394 subtask 5: exponential backoff alone never stops retrying — it
	// only slows the interval down, capping at ~16 min forever. A task stuck
	// past dispatcherRepickHardCap consecutive repicks is treated as a
	// permanent failure: stop granting new generations and mark it stalled
	// instead, so it stops burning a real backend execution on every window
	// expiry and instead waits for a human to investigate/re-arm it. Checked
	// before the GH-4502 stall check below (not just the backoff-window gate)
	// because escalating marks the claimed execution's status "stalled" as
	// its hold marker (escalateStalledTask) — indistinguishable, by status
	// alone, from a genuine stall-watchdog kill. Without this ordering, the
	// NEXT poll tick after a hard-cap escalation would see status "stalled"
	// on the same claimed execution, priorClaimWasStalled would (wrongly)
	// return true, and the stall carve-out below would keep minting fresh
	// generations forever — completely defeating the hard cap it just
	// tripped. Consulting consecutiveDrops (which only a genuine failure
	// grows, and which persists untouched across escalation) first keeps a
	// hard-capped task sticky regardless of what its execution's status flips
	// to afterward.
	if found && consecutiveDrops >= dispatcherRepickHardCap {
		d.stallTaskAfterRepickHardCap(task, gen, consecutiveDrops)
		return "", nil
	}

	// GH-4502: a stall-watchdog kill is not evidence the task's code is
	// broken — it's a healthy session sitting in a long silent model turn
	// that got killed defensively — so it must not grow the same
	// consecutiveDrops counter a genuine failure does (incident:
	// pilot-console GH-24, 4 stall-kills wedged a healthy task at
	// dispatcherRepickHardCap). Tracked in its own persisted counter with its
	// own, higher cap instead of an unlimited bypass: until the silent-turn
	// stall root cause ships, a complex-lane task could stall on every
	// generation, and an uncapped carve-out would retry forever. Only
	// consulted once the hard-cap check above has cleared (see its comment).
	if d.priorClaimWasStalled(task.ID, task.ProjectPath) {
		stallDrops, _, stallErr := d.StallDropCount(backoffKey)
		if stallErr != nil {
			d.log.Warn("failed to read stall drop count — dropping retry to be safe",
				slog.String("task_id", task.ID),
				slog.String("project", task.ProjectPath),
				slog.Any("error", stallErr))
			return "", nil
		}
		if stallDrops >= dispatcherStallRepickCap {
			d.stallTaskAfterStallCap(task, gen, stallDrops)
			return "", nil
		}

		retryExecID, retryErr := lifecycle.Begin(task, initial, gen)
		if retryErr == nil {
			newStallDrops := stallDrops + 1
			if setErr := d.SetStallDropCount(backoffKey, newStallDrops); setErr != nil {
				d.log.Warn("failed to persist stall drop count after re-pick",
					slog.String("task_id", task.ID),
					slog.String("project", task.ProjectPath),
					slog.Any("error", setErr))
			}
			// GH-4609 subtask 2: a fresh generation was just granted for this
			// stalled claim — finalize the PRIOR attempt's active-registry
			// (Monitor) entry right here instead of leaving it to age into
			// ReconcileDeadOwners' drain-time backstop. Normally runner.go's
			// own Stall() call already did this when the watchdog fired; this
			// is a no-op in that case (ReleasePriorAttempt only touches a
			// still-non-terminal entry) and only matters when that call
			// hasn't landed (or never will — e.g. the worker process died
			// before reaching it), so the retried task is counted exactly
			// once, under the new generation, not still under the superseded
			// one.
			if d.runner != nil && d.runner.monitor != nil {
				d.runner.monitor.ReleasePriorAttempt(task.ID, fmt.Sprintf("stall-retry: superseded by generation %d", gen))
			}
			d.log.Info("dispatch re-pick: prior claim was stall-killed — claiming next generation without counting toward repick hard cap",
				slog.String("task_id", task.ID),
				slog.String("project", task.ProjectPath),
				slog.Int("generation", gen),
				slog.Int("consecutive_stall_drops", newStallDrops),
			)
			return retryExecID, nil
		}
		if errors.Is(retryErr, ErrClaimLost) {
			// Race: another channel claimed generation gen between our
			// decision and this Begin call — drop it, same as any other
			// duplicate pickup.
			return "", nil
		}
		return "", fmt.Errorf("failed to save retry execution: %w", retryErr)
	}

	// GH-4540/TASK-421: an infra-classified failure (status "infra" — e.g. a
	// hosted git_clean preflight deadlock or a CI outage) is not evidence the
	// task's own code is broken, exactly mirroring the stall carve-out above
	// (incident: GH-4526 wedged a healthy task at dispatcherRepickHardCap on
	// environment failures alone). Tracked in its own persisted counter with
	// its own cap rather than an unlimited bypass, for the same reason the
	// stall carve-out is capped: a task whose environment is durably broken
	// (not just transiently flaky) must still stop retrying eventually.
	if d.priorClaimWasInfra(task.ID, task.ProjectPath) {
		// GH-6961: the same infra failure identicalInfraStreakThreshold
		// times in a row is not a transient blip of the environment — stop
		// here rather than spend the rest of dispatcherInfraRepickCap on
		// runs that cannot pass.
		if runs, errStr := d.identicalInfraStreak(task.ID, task.ProjectPath); runs >= identicalInfraStreakThreshold {
			d.escalateIdenticalFailureStreak(task, gen, identicalInfraStreakText(runs, errStr))
			return "", nil
		}
		infraDrops, _, infraErr := d.InfraDropCount(backoffKey)
		if infraErr != nil {
			d.log.Warn("failed to read infra drop count — dropping retry to be safe",
				slog.String("task_id", task.ID),
				slog.String("project", task.ProjectPath),
				slog.Any("error", infraErr))
			return "", nil
		}
		if infraDrops >= dispatcherInfraRepickCap {
			d.stallTaskAfterInfraCap(task, gen, infraDrops)
			return "", nil
		}

		retryExecID, retryErr := lifecycle.Begin(task, initial, gen)
		if retryErr == nil {
			newInfraDrops := infraDrops + 1
			if setErr := d.SetInfraDropCount(backoffKey, newInfraDrops); setErr != nil {
				d.log.Warn("failed to persist infra drop count after re-pick",
					slog.String("task_id", task.ID),
					slog.String("project", task.ProjectPath),
					slog.Any("error", setErr))
			}
			d.log.Info("dispatch re-pick: prior claim was infra-classified — claiming next generation without counting toward repick hard cap",
				slog.String("task_id", task.ID),
				slog.String("project", task.ProjectPath),
				slog.Int("generation", gen),
				slog.Int("consecutive_infra_drops", newInfraDrops),
			)
			return retryExecID, nil
		}
		if errors.Is(retryErr, ErrClaimLost) {
			// Race: another channel claimed generation gen between our
			// decision and this Begin call — drop it, same as any other
			// duplicate pickup.
			return "", nil
		}
		return "", fmt.Errorf("failed to save retry execution: %w", retryErr)
	}

	if found && time.Now().Before(nextAllowedAt) {
		d.log.Info("dispatch re-pick throttled — task still within repick backoff window, dropping duplicate retry",
			slog.String("task_id", task.ID),
			slog.String("project", task.ProjectPath),
			slog.Int("consecutive_drops", consecutiveDrops),
			slog.Time("next_allowed_at", nextAllowedAt),
		)
		return "", nil
	}

	retryExecID, retryErr := lifecycle.Begin(task, initial, gen)
	if retryErr == nil {
		newConsecutive := consecutiveDrops + 1
		shift := newConsecutive - 1
		if shift > dispatcherRepickBackoffMaxShift {
			shift = dispatcherRepickBackoffMaxShift
		}
		newNextAllowedAt := time.Now().Add(dispatcherRepickBackoffBaseInterval * time.Duration(uint64(1)<<uint(shift)))
		if setErr := d.SetRepickBackoffState(backoffKey, newConsecutive, newNextAllowedAt); setErr != nil {
			d.log.Warn("failed to persist repick backoff growth after re-pick",
				slog.String("task_id", task.ID),
				slog.String("project", task.ProjectPath),
				slog.Any("error", setErr))
		}
		d.log.Info("dispatch re-pick: prior claim was terminal but task is not done — claiming next generation for retry",
			slog.String("task_id", task.ID),
			slog.String("project", task.ProjectPath),
			slog.Int("generation", gen),
			slog.Int("consecutive_repicks", newConsecutive),
		)
		return retryExecID, nil
	}
	if errors.Is(retryErr, ErrClaimLost) {
		// Race: another channel claimed generation gen between our decision
		// and this Begin call — drop it, same as any other duplicate pickup.
		return "", nil
	}
	return "", fmt.Errorf("failed to save retry execution: %w", retryErr)
}

// stallTaskAfterRepickHardCap marks (taskID, projectPath)'s currently claimed
// execution "stalled" and raises an alert once dispatcherRepickHardCap
// consecutive repicks have been exhausted (GH-4394 subtask 5) — the hard
// stop that replaces "retry forever, just slower" once exponential backoff
// alone has proven the task can't succeed on its own.
//
// Idempotent by design: if the claimed execution is already "stalled" (a
// prior poll tick already tripped this same cap), the ledger write and alert
// are skipped so a task sitting past the cap doesn't re-alert on every
// backoff-window expiry — it stays quiet until a human re-arms it (e.g. via
// SetRepickBackoffState/ClearRepickBackoffState) or the underlying issue is
// closed.
func (d *Dispatcher) stallTaskAfterRepickHardCap(task *Task, gen, consecutiveDrops int) {
	reason := fmt.Sprintf(
		"repick backoff hard cap reached: %d consecutive failed re-picks (cap=%d) — stopping automatic retries, manual re-arm required",
		consecutiveDrops, dispatcherRepickHardCap,
	)
	d.escalateStalledTask(task, gen, consecutiveDrops, reason, map[string]string{
		"reason":            "repick_hard_cap_stalled",
		"consecutive_drops": fmt.Sprintf("%d", consecutiveDrops),
		"hard_cap":          fmt.Sprintf("%d", dispatcherRepickHardCap),
	}, false)
}

// stallTaskAfterStallCap marks the task's claimed execution "stalled" and
// raises an alert once dispatcherStallRepickCap consecutive stall-watchdog
// kills have been exhausted (GH-4502) — the same escalate-and-hold path
// stallTaskAfterRepickHardCap takes for genuine failures, but with a
// distinct, truthful reason string: a run of stall-kills means the session
// keeps getting killed mid-turn, not that the code itself is failing, and an
// operator investigating must be able to tell those two classes apart at a
// glance instead of reading the generic hard-cap message and assuming the
// task's code is broken.
func (d *Dispatcher) stallTaskAfterStallCap(task *Task, gen, stallDrops int) {
	reason := fmt.Sprintf(
		"stall repick cap reached: %d consecutive stall-watchdog kills (cap=%d) — the session keeps stalling mid-turn, not failing; stopping automatic retries, manual re-arm required",
		stallDrops, dispatcherStallRepickCap,
	)
	d.escalateStalledTask(task, gen, stallDrops, reason, map[string]string{
		"reason":      "stall_repick_cap_stalled",
		"stall_drops": fmt.Sprintf("%d", stallDrops),
		"stall_cap":   fmt.Sprintf("%d", dispatcherStallRepickCap),
	}, false)
}

// stallTaskAfterInfraCap marks the task's claimed execution "stalled" and
// raises an alert once dispatcherInfraRepickCap consecutive
// infra-classified repicks have been exhausted (GH-4540/TASK-421) — the same
// escalate-and-hold path stallTaskAfterRepickHardCap/stallTaskAfterStallCap
// take, but with a distinct, truthful reason string: a run of
// infra-classified drops means the environment kept failing the task, not
// that the task's own code is broken.
func (d *Dispatcher) stallTaskAfterInfraCap(task *Task, gen, infraDrops int) {
	reason := fmt.Sprintf(
		"infra repick cap reached: %d consecutive infra-classified failures (cap=%d) — the environment keeps failing this task, not the task's code; stopping automatic retries, manual re-arm required",
		infraDrops, dispatcherInfraRepickCap,
	)
	d.escalateStalledTask(task, gen, infraDrops, reason, map[string]string{
		"reason":      "infra_repick_cap_stalled",
		"infra_drops": fmt.Sprintf("%d", infraDrops),
		"infra_cap":   fmt.Sprintf("%d", dispatcherInfraRepickCap),
	}, false)
}

// stallTaskAfterDecline stalls the task on the first declined run (GH-6033),
// through the same escalate-and-hold path as the other caps. The reason
// carries declinedStalledReasonPrefix so priorClaimWasEscalatedForOperatorAttention
// keeps the task pinned on later ticks, and stalledIssueComment quotes the
// decline reason verbatim.
func (d *Dispatcher) stallTaskAfterDecline(task *Task, gen int, declineReason string) {
	d.escalateStalledTask(task, gen, 1, declinedStalledReasonPrefix+declineReason, map[string]string{
		"reason":         "declined_stalled",
		"decline_reason": declineReason,
	}, false)
}

// stallTaskAfterNoProgressCap marks the task's claimed execution "stalled" and
// raises an alert once dispatcherNoProgressRepickCap consecutive declined /
// no-commit no_op runs have been exhausted (GH-5800) — the same
// escalate-and-hold path (and pilot-blocked label) the other repick caps take.
// The reason names the outcome and says the issue body needs a rescope, which
// surfaceStalledIssue posts verbatim; it carries noProgressRepickReasonPrefix
// so priorClaimWasEscalatedForOperatorAttention keeps the task pinned here on
// later poll ticks instead of letting the "stalled" hold marker fall into the
// stall carve-out.
func (d *Dispatcher) stallTaskAfterNoProgressCap(task *Task, gen, runs int, outcome string) {
	reason := fmt.Sprintf(
		"%s%d consecutive runs ended without a change (latest outcome: %s, cap=%d) — re-running the same issue body will not produce one; the issue body needs a rescope before it is re-armed",
		noProgressRepickReasonPrefix, runs, outcome, dispatcherNoProgressRepickCap,
	)
	d.escalateStalledTask(task, gen, runs, reason, map[string]string{
		"reason":             "no_progress_repick_cap_stalled",
		"no_progress_runs":   fmt.Sprintf("%d", runs),
		"no_progress_cap":    fmt.Sprintf("%d", dispatcherNoProgressRepickCap),
		"latest_run_outcome": outcome,
	}, false)
}

// parseAutoPreservedSHABranch extracts the preserved commit sha and branch
// name embedded in a GH-4517 auto-preserve error string of the form
// "...auto-preserved as <sha> on branch <branch>; needs manual review...".
// Both auto-preserve producers (git_freshness.go's no-op-classification path
// and runner.go's preserveDirtyOrFail dirty-worktree path) share this exact
// shape. GH-5445: escalateDeterministicFailure's operator-attention comment
// uses this to name the preserved sha/branch explicitly rather than making
// an operator dig the daemon log for them. Returns ok=false if the marker
// isn't present or the text after it doesn't match the expected shape.
func parseAutoPreservedSHABranch(errStr string) (sha, branch string, ok bool) {
	idx := strings.Index(errStr, autoPreservedFailureMarker)
	if idx == -1 {
		return "", "", false
	}
	rest := errStr[idx+len(autoPreservedFailureMarker):]
	const onBranch = " on branch "
	sepIdx := strings.Index(rest, onBranch)
	if sepIdx == -1 {
		return "", "", false
	}
	sha = rest[:sepIdx]
	rest = rest[sepIdx+len(onBranch):]
	semiIdx := strings.Index(rest, ";")
	if semiIdx == -1 {
		return "", "", false
	}
	branch = rest[:semiIdx]
	if sha == "" || branch == "" {
		return "", "", false
	}
	return sha, branch, true
}

// escalateDeterministicFailure routes a task whose prior claim failed with a
// deterministic error class (priorClaimWasDeterministicFailure) straight to
// the operator-attention path via escalateStalledTask, without granting a
// fresh generation — GH-4586. Fires on the first occurrence rather than
// waiting for dispatcherRepickHardCap, since a deterministic failure is
// already known to reproduce identically on retry. The reason string is
// tagged with deterministicFailureReasonPrefix so
// priorClaimWasEscalatedForOperatorAttention can recognize this escalation
// on later poll ticks and stay pinned to this path instead of falling
// through to the stall carve-out.
//
// GH-6924: for a quality gate that cannot run in this environment the reason
// names the gate command, the matched line and what a person must repair
// (gateEnvironmentStopReason) instead of the full gate output.
//
// GH-6929: also when the text is a deterministic failure too (the GH-5709
// adoption text: an auto-preserved commit whose gates cannot run). Its first
// paragraph stays in front, so the reason keeps the preserved sha and branch
// that parseAutoPreservedSHABranch reads.
//
// GH-7279: at the end of a run (atRunEnd) a rejected title can have its comment
// and labels already, from the runner (postTitleRejectionEscalation); then the
// stop writes none. The pickup always writes them.
func (d *Dispatcher) escalateDeterministicFailure(task *Task, gen int, errStr string, atRunEnd bool) {
	reason := deterministicFailureReasonPrefix + errStr
	if isGateEnvironmentFailure(errStr) {
		envReason := gateEnvironmentStopReason(errStr)
		if IsDeterministicFailure(errStr) {
			head, _, _ := strings.Cut(strings.TrimSpace(errStr), "\n\n")
			envReason = head + "\n\n" + envReason
		}
		reason = deterministicFailureReasonPrefix + envReason
	}
	d.escalateStalledTask(task, gen, 0, reason, map[string]string{
		"reason":      "deterministic_failure_stalled",
		"prior_error": errStr,
	}, atRunEnd && isTitleRejectedFailure(errStr))
}

// escalateIdenticalFailureStreak routes a task to the operator-attention
// path via escalateStalledTask when the last consecutiveIdenticalFailureThreshold
// generations failed with the exact same error string, independent of
// whether that error matches a known deterministic class — GH-4586. The
// reason string is tagged with identicalFailureStreakReasonPrefix so
// priorClaimWasEscalatedForOperatorAttention can recognize this escalation
// on later poll ticks and stay pinned to this path instead of falling
// through to the stall carve-out.
//
// The GH-6961 infra streak comes here too, with errStr built by
// identicalInfraStreakText.
func (d *Dispatcher) escalateIdenticalFailureStreak(task *Task, gen int, errStr string) {
	reason := identicalFailureStreakReasonPrefix + errStr
	d.escalateStalledTask(task, gen, 0, reason, map[string]string{
		"reason":            "identical_failure_streak_stalled",
		"consecutive_count": fmt.Sprintf("%d", consecutiveIdenticalFailureThreshold),
		"prior_error":       errStr,
	}, false)
}

// identicalInfraStreakText is the text of the stop of the GH-6961 infra
// streak that a person reads: how many runs failed the same way, and the
// newest error text.
func identicalInfraStreakText(runs int, newestErr string) string {
	return fmt.Sprintf("the same infrastructure failure %d times; the newest error: %s", runs, newestErr)
}

// escalateRefusal marks (taskID, projectPath)'s currently claimed execution
// "declined" and posts an explanatory comment to the originating issue —
// GH-5232. Deliberately does NOT go through escalateStalledTask: a refusal is
// not evidence of a stalled/broken environment (which is why the task should
// stop winning scope-overlap dispatch priority via pilot-blocked), it's the
// model declining the task as written. Marking it "stalled" and applying
// pilot-blocked would misdescribe why Pilot stopped and route the operator
// toward the wrong fix (environment/credential triage instead of rewriting
// the issue).
//
// "declined" is otherwise used for Claude's own DECLINED:<reason> marker
// (finishDeclined) but fits identically here: both mean "the model would not
// proceed", and declined is not on isTerminalExecutionStatus's live-owner
// path, so nextRetryGeneration still offers gen+1 on the very next poll
// tick — priorClaimWasEscalatedRefusal (checked earlier in
// beginWithGenerationRetry, before this function is ever reached again) is
// what actually stops that gen+1 from being granted, exactly the ordering
// discipline priorClaimWasEscalatedForOperatorAttention already established
// for the stalled/pilot-blocked path.
//
// The original "refusal: <category>: <explanation>" error text (written by
// backend_claudecode.go at execution time) is left completely unchanged —
// only the status flips — so the ledger alone still names the refusal and
// carries its category/explanation for as long as the row exists.
func (d *Dispatcher) escalateRefusal(task *Task, errStr string) {
	_, execID, found, err := d.store.LatestClaimGeneration(task.ID, task.ProjectPath)
	if err != nil || !found || execID == "" {
		d.log.Warn("model refusal detected but no claimed execution found to mark declined",
			slog.String("task_id", task.ID),
			slog.String("project", task.ProjectPath),
			slog.Any("error", err))
		return
	}

	// GH-7272: conditional on the row priorClaimWasRefusal judged, not on a
	// fresh read: the hold keeps the error text, so a caller that read the
	// already declined row would write it again and report a second time.
	applied, uerr := d.store.UpdateExecutionStatusIfUnchanged(execID, string(ExecStatusFailed), errStr, string(ExecStatusDeclined), errStr)
	if uerr != nil {
		d.log.Warn("failed to mark execution declined after model refusal",
			slog.String("task_id", task.ID), slog.String("execution_id", execID), slog.Any("error", uerr))
	} else if !applied {
		return // another caller changed the row and reports it
	}

	d.recordExecutionEvent(execID, memory.StageFailed, errStr)
	d.log.Warn("model refused the task — marked declined, no further automatic retries",
		slog.String("task_id", task.ID),
		slog.String("project", task.ProjectPath),
		slog.String("error", errStr),
	)
	d.surfaceRefusalIssue(task, errStr)
	if d.runner != nil {
		d.runner.ForgetBorrowedBranch(task.ID) // GH-5927
		d.runner.EmitAlertEvent(AlertEvent{
			Type:      AlertEventTypeTaskFailed,
			TaskID:    task.ID,
			TaskTitle: task.Title,
			Project:   task.ProjectPath,
			Error:     errStr,
			Metadata: map[string]string{
				"reason": "model_refusal",
			},
			Timestamp: time.Now(),
		})
	}
}

// surfaceRefusalIssue posts a comment to a refused task's GitHub issue
// explaining that the model declined the request and the issue text needs
// revision — GH-5232. Unlike surfaceStalledIssue, this never touches labels
// (no pilot-blocked): a refusal isn't infrastructure contention the operator
// needs to deprioritize against sibling issues, it's a request the model
// itself won't act on until the text changes.
//
// Best-effort and GitHub-only: a comment failure is logged, not fatal — the
// store-side "declined" status escalateRefusal already wrote is the durable
// source of truth regardless of whether this side channel succeeds.
func (d *Dispatcher) surfaceRefusalIssue(task *Task, errStr string) {
	if task.SourceAdapter != "" && task.SourceAdapter != "github" {
		return
	}
	issueNum := strings.TrimPrefix(task.ID, "GH-")
	if task.SourceIssueID != "" {
		issueNum = task.SourceIssueID
	}
	if issueNum == "" {
		return
	}
	var parsed int
	if _, err := fmt.Sscanf(issueNum, "%d", &parsed); err != nil || parsed <= 0 {
		return
	}

	ctx, cancel := context.WithTimeout(d.ctx, 30*time.Second)
	defer cancel()

	// GH-4817-style fail-open: a closed issue has already left the poller's
	// candidate set, so commenting on it reaches no one who can act — skip on
	// positive evidence of closed; a lookup error fails open (proceed).
	if state, err := fetchIssueState(ctx, d.runner, task, task.ProjectPath); err != nil {
		d.log.Warn("refusal surfacing: failed to check issue state before commenting; proceeding (fail-open)",
			slog.String("task_id", task.ID), slog.Any("error", err))
	} else if state.Closed {
		d.log.Info("refusal surfacing: issue already closed, skipping comment",
			slog.String("task_id", task.ID))
		return
	}

	comment := fmt.Sprintf(
		"Pilot's model declined this task rather than erroring out: %s\n\n"+
			"Retrying will not help — the model already made a deliberate decision "+
			"about the request as written. Please revise the issue text (e.g. add "+
			"authorization/defensive context if the request is security-related) "+
			"and re-open or re-queue it.",
		errStr,
	)
	if err := ghIssueComment(ctx, task.ProjectPath, issueNum, comment); err != nil {
		d.log.Warn("refusal surfacing: failed to post comment",
			slog.String("task_id", task.ID), slog.Any("error", err))
	}
}

// escalateStalledTask marks (taskID, projectPath)'s currently claimed
// execution "stalled" and raises an alert with reason/alertMetadata, shared
// by stallTaskAfterRepickHardCap (genuine-failure hard cap) and
// stallTaskAfterStallCap (stall-kill cap, GH-4502) so both drop classes take
// the identical escalate-and-hold path and differ only in the reason string
// and alert metadata surfaced to the operator.
//
// Idempotent by design: if the claimed execution is already "stalled" (a
// prior poll tick already tripped this same cap), the ledger write and alert
// are skipped so a task sitting past the cap doesn't re-alert on every
// backoff-window expiry — it stays quiet until a human re-arms it (e.g. via
// SetRepickBackoffState/ClearRepickBackoffState) or the underlying issue is
// closed.
//
// GH-7279: reason and the alert metadata are redacted here, before the first
// use. The store redacts the text it writes, so with the raw text the check
// for a repeat would not find its own stop. titleRejected is handed to
// surfaceStalledIssue.
func (d *Dispatcher) escalateStalledTask(task *Task, gen, dropCount int, reason string, alertMetadata map[string]string, titleRejected bool) {
	reason = secretpatterns.Redact(reason)
	for k, v := range alertMetadata {
		alertMetadata[k] = secretpatterns.Redact(v)
	}

	_, execID, found, err := d.store.LatestClaimGeneration(task.ID, task.ProjectPath)
	if err != nil || !found || execID == "" {
		d.log.Warn("repick cap reached but no claimed execution found to stall",
			slog.String("task_id", task.ID),
			slog.String("project", task.ProjectPath),
			slog.Int("drop_count", dropCount),
			slog.Any("error", err))
		return
	}

	// GH-4502: matching on the exact prior reason text (not just
	// Status=="stalled") matters because the stall-cap class is ITSELF
	// triggered by a claimed execution whose status is already "stalled" (a
	// genuine, fresh watchdog kill) — Status alone can't tell that apart from
	// "already escalated by a prior call to this same function". A prior
	// call always leaves the exact reason string (dropCount/cap baked in) as
	// Error, so an unchanged dropCount on a repeat tick reproduces the
	// identical string and is correctly recognized as a repeat; a genuine
	// fresh stall-kill carries the runner's own message instead and never
	// matches.
	claimedExec, getErr := d.store.GetExecution(execID)
	alreadyStalled := getErr == nil && claimedExec != nil &&
		claimedExec.Status == string(ExecStatusStalled) && claimedExec.Error == reason

	// GH-5353: skip the write entirely on the repeat (alreadyStalled) path.
	// UpdateExecutionStatus unconditionally re-stamps completed_at =
	// CURRENT_TIMESTAMP (store.go) even though status/error are unchanged, and
	// the GH-5212/GH-5272 re-arm sweep (cmd/pilot/rearm_stalled.go) compares
	// GitHub label events against exactly that timestamp to decide whether a
	// re-arm gesture postdates the stall. The SDK poller runs on the same
	// unsynchronized ~30s cadence as the sweep: if it re-observes this
	// already-stalled claim and re-enters this function before the sweep's
	// next pass, the old code's unconditional write kept re-stamping
	// completed_at to "now" on every such pickup, permanently outrunning any
	// re-arm label event an operator had already applied — the evidence could
	// never become "after the stall". Only a genuinely new escalation (status
	// or reason changed) needs the write; a byte-identical repeat has nothing
	// to persist.
	if alreadyStalled {
		return
	}

	// GH-7272: conditional on the row read above, so that of two callers that
	// stop the same task at the same time only one reports it. A row that could
	// not be read has nothing to compare with and is written as before.
	applied := true
	var uerr error
	if getErr == nil && claimedExec != nil {
		applied, uerr = d.store.UpdateExecutionStatusIfUnchanged(execID, claimedExec.Status, claimedExec.Error, string(ExecStatusStalled), reason)
	} else {
		uerr = d.store.UpdateExecutionStatus(execID, string(ExecStatusStalled), reason)
	}
	if uerr != nil {
		d.log.Warn("failed to mark execution stalled after repick cap",
			slog.String("task_id", task.ID), slog.String("execution_id", execID), slog.Any("error", uerr))
	} else if !applied {
		return // another caller changed the row and reports it
	}

	d.recordExecutionEvent(execID, memory.StageStalled, reason)
	d.log.Warn("repick cap reached — task marked stalled, no further automatic retries",
		slog.String("task_id", task.ID),
		slog.String("project", task.ProjectPath),
		slog.Int("drop_count", dropCount),
		slog.Int("generation", gen),
		slog.String("reason", reason),
	)
	d.surfaceStalledIssue(task, reason, titleRejected)
	if d.runner != nil {
		d.runner.EmitAlertEvent(AlertEvent{
			Type:      AlertEventTypeTaskFailed,
			TaskID:    task.ID,
			TaskTitle: task.Title,
			Project:   task.ProjectPath,
			Error:     reason,
			Metadata:  alertMetadata,
			Timestamp: time.Now(),
		})
	}
}

// hasGitHubIssue reports whether the ticket of task is a GitHub issue. An empty
// SourceAdapter is GitHub.
func hasGitHubIssue(task *Task) bool {
	return task.SourceAdapter == "" || task.SourceAdapter == "github"
}

// surfaceStalledIssue labels a repick-hard-cap-stalled task's GitHub issue
// pilot-blocked (removing pilot-failed/pilot-in-progress) and posts an
// explanatory comment — GH-4454 subtask 3.
//
// Why this matters: studio-sdk's GitHub poller groups open "pilot"-labeled
// issues by shared directory reference (scope overlap) and, within each
// group, dispatches only the OLDEST issue every poll tick, deferring every
// other issue in that group. That grouping/ordering has no visibility into
// this dispatcher's independent repick_backoff hard cap — it re-admits a
// pilot-failed issue as a candidate via its own separate retry counter,
// unaware the store-side execution behind it was already stalled above.
// Being the oldest issue in its scope cluster, the stalled head keeps
// winning the dispatch slot on every tick, silently starving every issue
// that shares its scope forever (GH-4454: 7h idle after exactly this). The
// poller DOES unconditionally exclude any issue carrying pilot-blocked from
// its candidate list before scope grouping ever runs, so applying that label
// here removes the stalled issue from contention entirely and lets the
// next-oldest overlapping issue through instead of silently starving.
//
// Best-effort and GitHub-only: a labeling/comment failure is logged, not
// fatal — the store-side "stalled" status the caller already wrote is the
// durable source of truth regardless of whether this side channel succeeds.
//
// titleRejected says that the stop is the end of a run with a rejected title
// (GH-7279). Then an issue with pilot-title-rejected and pilot-failed gets
// nothing: the second rejection of the title in this process set both labels
// and wrote the comment with the repair. A restart takes pilot-failed off, so
// pilot-title-rejected alone can be from an earlier run.
func (d *Dispatcher) surfaceStalledIssue(task *Task, reason string, titleRejected bool) {
	if !hasGitHubIssue(task) {
		return
	}
	issueNum := strings.TrimPrefix(task.ID, "GH-")
	if task.SourceIssueID != "" {
		issueNum = task.SourceIssueID
	}
	if issueNum == "" {
		return
	}
	var parsed int
	if _, err := fmt.Sscanf(issueNum, "%d", &parsed); err != nil || parsed <= 0 {
		return
	}

	ctx, cancel := context.WithTimeout(d.ctx, 30*time.Second)
	defer cancel()

	// GH-4817 (TASK-459 Phase 3): a closed issue has already left the
	// poller's candidate set — labeling/commenting on it strands
	// pilot-blocked (and the removed pilot-failed/pilot-in-progress) on an
	// issue no human will revisit, with no poller pass left to ever clean it
	// up. Positive evidence of closed suppresses the write; a lookup error
	// fails open (today's behavior — proceed with the write).
	if state, err := fetchIssueState(ctx, d.runner, task, task.ProjectPath); err != nil {
		d.log.Warn("stalled-issue surfacing: failed to check issue state before labeling; proceeding (fail-open)",
			slog.String("task_id", task.ID), slog.Any("error", err))
	} else if state.Closed {
		d.log.Info("stalled-issue surfacing: issue already closed, skipping pilot-blocked label and comment",
			slog.String("task_id", task.ID))
		return
	} else if titleRejected && state.HasLabel(labelPilotTitleRejected) && state.HasLabel(labelPilotFailed) {
		d.log.Info("stalled-issue surfacing: the title rejection is already reported, skipping pilot-blocked label and comment",
			slog.String("task_id", task.ID))
		return
	}

	comment := stalledIssueComment(reason, parsed)
	if err := ghIssueComment(ctx, task.ProjectPath, issueNum, comment); err != nil {
		d.log.Warn("stalled-issue surfacing: failed to post comment",
			slog.String("task_id", task.ID), slog.Any("error", err))
	}
	if err := ghEditLabels(ctx, task.ProjectPath, issueNum, []string{"pilot-blocked"}, []string{"pilot-failed", "pilot-in-progress"}); err != nil {
		d.log.Warn("stalled-issue surfacing: failed to update labels",
			slog.String("task_id", task.ID), slog.Any("error", err))
	}
}

// stalledIssueComment builds surfaceStalledIssue's operator-attention
// comment body. GH-5445: when reason carries a GH-4517 auto-preserve error
// (parseAutoPreservedSHABranch succeeds), it appends explicit next-step
// guidance naming the preserved sha and branch — without this, the only
// record of what got preserved and where is the daemon log, and a re-pick
// would have silently reset past it (CreateWorktreeWithBranch always
// rebases -B onto origin/main) or failed to push over it (non-fast-forward
// against the already-pushed preserved sha).
func stalledIssueComment(reason string, issueNum int) string {
	if declineReason, ok := strings.CutPrefix(reason, declinedStalledReasonPrefix); ok {
		return fmt.Sprintf("Pilot declined this issue after one run: %s. Rescope the issue body or close it; re-add the `pilot` label to re-arm.", declineReason)
	}
	headline := "Pilot stopped retrying (repick hard cap): " + reason
	// GH-6924: a gate that cannot run in this environment stops at its first
	// failure; the reason names the gate command, the matched line and the repair.
	if envReason, ok := strings.CutPrefix(reason, deterministicFailureReasonPrefix); ok && isGateEnvironmentFailure(envReason) {
		headline = "Pilot stopped this ticket at its first failure: " + envReason
	}
	comment := fmt.Sprintf(
		"%s\n\n"+
			"Labeled `pilot-blocked` so this issue stops winning scope-overlap "+
			"dispatch priority over sibling issues that touch the same files. "+
			"To re-arm after fixing the underlying blocker:\n```\ngh issue edit %d --remove-label pilot-blocked --remove-label pilot-failed --add-label pilot-retry-ready\n```",
		headline, issueNum,
	)
	if sha, branch, ok := parseAutoPreservedSHABranch(reason); ok {
		comment += fmt.Sprintf(
			"\n\n**Preserved work found**: the worktree had uncommitted changes that were "+
				"auto-committed and pushed as `%s` on branch `%s` instead of being discarded. "+
				"This may be complete, real work — fetch the branch, review the commit, and "+
				"either open a PR from it or file a continuation issue that cherry-picks it.",
			sha, branch,
		)
	}
	return comment
}

// blockingClaim returns slog attributes describing the claim that
// caused a "dispatch claim lost" drop — the blocking claim's generation and
// the status of the execution it is bound to — so an incident shaped like
// GH-493's (stale claims bound to terminal executions winning every claim
// race, with the log giving no clue why) is diagnosable from the log alone
// instead of requiring a direct execution_claims/executions query (GH-5272
// acceptance criterion 3). Best-effort: a lookup failure or a since-vanished
// claim yields no extra attributes rather than failing the drop log itself.
//
// The second return is the blocking execution's status ("" when unknown):
// GH-6171 hands it to the caller so a drop against a live owner is not
// counted as a terminal drop.
func (d *Dispatcher) blockingClaim(taskID, projectPath string) ([]any, string) {
	gen, execID, found, err := d.store.LatestClaimGeneration(taskID, projectPath)
	if err != nil || !found {
		return nil, ""
	}
	attrs := []any{slog.Int("blocking_claim_generation", gen)}
	exec, err := d.store.GetExecution(execID)
	if err != nil {
		return attrs, ""
	}
	return append(attrs, slog.String("blocking_execution_status", exec.Status)), exec.Status
}

// queueDecomposedTask handles queuing a decomposed task and its subtasks.
// The parent task is marked as "decomposed" and subtasks are queued in order.
func (d *Dispatcher) queueDecomposedTask(ctx context.Context, parent *Task, result *DecomposeResult) (QueueOutcome, error) {
	// GH-4243: single chokepoint for the row create + ExecutionID threading
	// that used to be hand-rolled here. GH-4372: beginWithGenerationRetry
	// additionally claims generation+1 when the prior claim belongs to a
	// dead (terminal, not-yet-done) execution instead of retrying generation
	// 0 forever.
	parentExecID, err := d.beginWithGenerationRetry(parent, ExecStatusDecomposed)
	if err != nil {
		if errors.Is(err, ErrDispatchGated) {
			return QueueOutcome{}, err // GH-5808, GH-6016: held, not a failed save
		}
		return QueueOutcome{}, fmt.Errorf("failed to save decomposed parent: %w", err)
	}
	if parentExecID == "" {
		// TASK-407/GH-4359, GH-4372: dropped duplicate pickup — either
		// another dispatch channel (e.g. the epic sub-issue loop or a
		// racing poller pass) already owns a LIVE execution for
		// (parent.ID, parent.ProjectPath), or the parent task is already
		// terminal-done (GH-4350: must not re-arm a no_op). Unlike epic.go's
		// sub-issue loop, this call site has no wrapping execution row of
		// its own to poll or attach a ledger event to — the parent task IS
		// the top-level dispatch. Drop the duplicate pickup silently: the
		// execution is already owned elsewhere, so re-queuing here would
		// either FK-787 (no executions row to reference) or start a
		// genuine duplicate run.
		attrs, ownerStatus := d.blockingClaim(parent.ID, parent.ProjectPath)
		d.log.Warn("dispatch claim lost — decomposed parent already owned by another dispatch channel or already terminal, dropping duplicate pickup",
			append([]any{
				slog.String("task_id", parent.ID),
				slog.String("project", parent.ProjectPath),
			}, attrs...)...,
		)
		return QueueOutcome{ClaimLostOwnerStatus: ownerStatus}, nil
	}

	d.log.Info("Task decomposed",
		slog.String("parent_id", parent.ID),
		slog.Int("subtask_count", len(result.Subtasks)),
		slog.String("reason", result.Reason),
	)

	// Emit progress for parent
	d.runner.EmitProgress(parent.ID, "Decomposed", 0,
		fmt.Sprintf("Split into %d subtasks", len(result.Subtasks)))

	// Queue each subtask
	var lastExecID string
	for i, subtask := range result.Subtasks {
		execID, err := d.queueSingleTask(ctx, subtask)
		if err != nil {
			d.log.Error("Failed to queue subtask",
				slog.String("subtask_id", subtask.ID),
				slog.Int("index", i),
				slog.Any("error", err),
			)
			continue
		}
		lastExecID = execID
	}

	// Return parent execution ID
	if lastExecID == "" {
		return QueueOutcome{ExecutionID: parentExecID}, nil
	}
	return QueueOutcome{ExecutionID: parentExecID}, nil
}

// queueSingleTask queues a single task (no decomposition).
func (d *Dispatcher) queueSingleTask(ctx context.Context, task *Task) (string, error) {
	out, err := d.queueSingleTaskOutcome(ctx, task)
	return out.ExecutionID, err
}

// queueSingleTaskOutcome is queueSingleTask returning the claim-lost owner
// status alongside the execution ID (GH-6171).
func (d *Dispatcher) queueSingleTaskOutcome(ctx context.Context, task *Task) (QueueOutcome, error) {
	// GH-4243: single chokepoint for the row create + ExecutionID threading
	// that used to be hand-rolled here. GH-4372: beginWithGenerationRetry
	// additionally claims generation+1 when the prior claim belongs to a
	// dead (terminal, not-yet-done) execution instead of retrying generation
	// 0 forever — this is the poller's primary re-pick path.
	execID, err := d.beginWithGenerationRetry(task, ExecStatusQueued)
	if err != nil {
		if errors.Is(err, ErrDispatchGated) {
			return QueueOutcome{}, err // GH-5808, GH-6016: held, not a failed save
		}
		return QueueOutcome{}, fmt.Errorf("failed to save execution: %w", err)
	}
	if execID == "" {
		// TASK-407/GH-4359, GH-4372: dropped duplicate pickup — either
		// another dispatch channel already claimed a LIVE execution for
		// (task.ID, task.ProjectPath) — most likely a concurrently-racing
		// epic sub-issue loop or CLI stub picking up the same task_id
		// outside this dispatcher's dispatchMu-serialized path — or the
		// task is already terminal-done (GH-4350: must not re-arm a
		// no_op). Drop this pickup silently (idempotent pickup): the
		// execution is already owned elsewhere, and proceeding here would
		// either FK-787 (no executions row for this call to reference) or
		// start a genuine duplicate run. Returning a nil error — rather
		// than wrapping ErrClaimLost like ErrTaskAlreadyActive — means
		// callers (including the decomposed-subtask loop below) treat this
		// exactly like an already-handled task, not a failure to log or
		// retry.
		attrs, ownerStatus := d.blockingClaim(task.ID, task.ProjectPath)
		d.log.Warn("dispatch claim lost — task already owned by another dispatch channel or already terminal, dropping duplicate pickup",
			append([]any{
				slog.String("task_id", task.ID),
				slog.String("project", task.ProjectPath),
			}, attrs...)...,
		)
		return QueueOutcome{ClaimLostOwnerStatus: ownerStatus}, nil
	}

	d.recordInheritedHead(ctx, task, execID)

	// GH-3732: surface per-project serialization instead of leaving a queued
	// task invisible until its turn comes up — log what it's waiting behind.
	if blockedBy, position, busy := d.queueBlockInfo(task.ProjectPath); busy {
		d.log.Info(fmt.Sprintf("task queued behind %s (position %d in %s queue)",
			blockedBy, position, filepath.Base(task.ProjectPath)),
			slog.String("execution_id", execID),
			slog.String("task_id", task.ID),
			slog.String("blocked_by", blockedBy),
			slog.Int("position", position),
			slog.String("project", task.ProjectPath),
		)
	} else {
		d.log.Info("Task queued",
			slog.String("execution_id", execID),
			slog.String("task_id", task.ID),
			slog.String("project", task.ProjectPath),
		)
	}

	// Emit progress callback for task queued
	d.runner.EmitProgress(task.ID, "Queued", 0, fmt.Sprintf("Task queued (exec: %s)", execID[:8]))

	// Ensure worker exists and signal it
	d.ensureWorker(task.ProjectPath)

	return QueueOutcome{ExecutionID: execID}, nil
}

// staleBranchHeadProbe returns the SHA origin's task branch points at when no
// open PR has it as head, or "" otherwise (branch absent, PR open, origin or gh
// unreachable). GH-5864. Tests override this var directly; under `go test` it
// short-circuits like the other gh probes in this file.
var staleBranchHeadProbe = func(ctx context.Context, projectPath, branch string) string {
	if testing.Testing() {
		return ""
	}
	git := NewGitOperations(projectPath)
	sha, ok := git.RemoteBranchHead(ctx, branch)
	if !ok {
		return ""
	}
	if url, err := git.FindOpenPRByBranch(ctx, branch); err != nil || url != "" {
		return "" // open PR: the autopilot continuation path owns the branch
	}
	return sha
}

// recordInheritedHead stamps the stale head a previous run of task left on
// origin's task branch with no PR onto the execution row, so the re-pick's
// final push may lease on exactly that SHA (GH-5864). It only acts on a re-pick
// (claimed generation > 0) of a non-continuation task, and runs before the
// worktree exists. A pre-PR hold continuation (ContinueBranchSHA, GH-6233) is
// skipped too: the held head is the work the retry builds on, and a lease push
// must never replace it. Best-effort: any failure leaves the row untouched and the
// push escalates as before.
func (d *Dispatcher) recordInheritedHead(ctx context.Context, task *Task, execID string) {
	if task.Branch == "" || task.FromPR > 0 || task.FixFromSHA != "" || task.ContinueBranchSHA != "" {
		return
	}
	if gen, err := d.ExecutionGeneration(task.ID, task.ProjectPath); err != nil || gen == 0 {
		return
	}
	probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	sha := staleBranchHeadProbe(probeCtx, task.ProjectPath, task.Branch)
	if sha == "" {
		return
	}
	if err := d.store.SetExecutionInheritedHead(execID, sha); err != nil {
		d.log.Warn("failed to record inherited task-branch head",
			slog.String("task_id", task.ID), slog.String("execution_id", execID), slog.Any("error", err))
		return
	}
	d.log.Info("re-pick inherits a stale task-branch head with no open PR — final push may lease on it",
		slog.String("task_id", task.ID),
		slog.String("branch", task.Branch),
		slog.String("inherited_head", sha),
	)
}

// queueBlockInfo reports whether the project's worker is currently busy
// processing another task and, if so, which tasks are blocking and what
// position (1-indexed, tail of the FIFO queue) the newly-saved row holds.
// GH-3732.
func (d *Dispatcher) queueBlockInfo(projectPath string) (blockedBy string, position int, busy bool) {
	d.mu.RLock()
	worker, exists := d.workers[projectPath]
	d.mu.RUnlock()
	if !exists {
		return "", 0, false
	}

	status := worker.Status()
	if !status.IsProcessing {
		return "", 0, false
	}
	// GH-6807: name every running task, oldest first.
	return strings.Join(status.RunningTaskIDs, ", "), status.QueuedCount, true
}

// ensureWorker creates a worker for the project if it doesn't exist and starts it.
func (d *Dispatcher) ensureWorker(projectPath string) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if _, exists := d.workers[projectPath]; exists {
		// Worker exists, signal it to check queue
		d.workers[projectPath].Signal()
		return
	}

	// Create new worker
	worker := NewProjectWorker(projectPath, d.store, d.runner, d.log)
	worker.setAdmissionPaused(d.admissionPaused)
	worker.onRateLimited = d.armUsageLimitPause
	worker.billingCredentialFor = d.billingCredentialForRun
	worker.discardBillingCredential = d.discardBillingCredential
	worker.setBasePresenceHoldMaxCycles(d.config.BasePresenceHoldMaxCycles)
	if d.maxRunsFn != nil {
		worker.maxRuns = clampRunLimit(d.maxRunsFn(projectPath))
	}
	// GH-6835: the config finds a project by an exact match of its path, so a
	// different spelling silently leaves the limit at 1; this line shows the
	// limit arrived.
	if worker.maxRuns > 1 {
		d.log.Info("Project worker runs tickets in parallel",
			slog.String("project", projectPath),
			slog.Int("max_concurrent_runs", worker.maxRuns))
	}
	d.workers[projectPath] = worker

	// Start worker in background
	d.wg.Add(1)
	logging.SafeGo("executor-dispatcher", func() {
		defer d.wg.Done()
		// GH-4536 (TASK-419): remove this worker from d.workers once its
		// goroutine actually exits. This defer runs during panic unwind
		// before SafeGo's own recover (defers inside the wrapped fn fire
		// first), so it covers normal return (ctx cancellation, Stop()) AND
		// the SafeGo panic-recover path (dispatcher.go's own comment on that
		// mechanism) alike. Before this, hasLiveWorker was pure map presence
		// and never reflected reality: a worker that panicked mid-task left
		// its project permanently "live"-but-dead until a daemon restart, and
		// recoverStaleQueuedTasks/recoverStaleRunningTasks — which both skip
		// any project where hasLiveWorker is true — could never reap behind
		// it.
		defer d.removeWorker(projectPath, worker)
		worker.Run(d.ctx)
	})

	d.log.Info("Started project worker", slog.String("project", projectPath))

	// Signal to process any queued tasks
	worker.Signal()
}

// removeWorker deletes worker from d.workers, but only if it is still the
// CURRENT entry registered for projectPath (GH-4536/TASK-419). The identity
// check guards a narrow race: if a brand-new worker was already registered
// for the same project (e.g. ensureWorker ran again right as this one's
// Run() was returning) before this cleanup runs, a bare
// delete(d.workers, projectPath) would remove the NEW live worker's entry
// instead of this exiting one's — comparing pointer identity first ensures
// only the actual exiting worker's own map entry is ever removed.
func (d *Dispatcher) removeWorker(projectPath string, worker *ProjectWorker) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.workers[projectPath] == worker {
		delete(d.workers, projectPath)
	}
}

// GetWorkerStatus returns the status of all active workers.
func (d *Dispatcher) GetWorkerStatus() map[string]WorkerStatus {
	d.mu.RLock()
	defer d.mu.RUnlock()

	status := make(map[string]WorkerStatus)
	for path, worker := range d.workers {
		status[path] = worker.Status()
	}
	return status
}

// GetRunningTaskIDs returns the task IDs every ProjectWorker is currently
// processing. Unlike executor.Monitor.GetRunningTaskIDs (only populated in
// --dashboard mode, see cmd/pilot/main.go's SetMonitor wiring), the
// Dispatcher and its workers are always constructed, so this is the
// authoritative "is a live worker actually holding this task right now"
// signal regardless of dashboard/headless mode. GH-4412: the autopilot
// orphan-running sweep previously relied solely on the optional Monitor for
// this exclusion set, which is empty in headless (--telegram/--github only)
// deployments — silently disabling the "live worker" guard and leaving only
// the 10-minute execution_events heartbeat window to protect a genuinely
// running task, which a single long-running tool call can easily exceed.
func (d *Dispatcher) GetRunningTaskIDs() []string {
	d.mu.RLock()
	defer d.mu.RUnlock()

	var ids []string
	for _, worker := range d.workers {
		// Read the running set/processing directly instead of worker.Status(),
		// which also queries the store for QueuedCount — unneeded here and
		// this can be called on every sweep tick.
		if !worker.processing.Load() {
			continue
		}
		ids = append(ids, worker.running.snapshot()...)
	}
	return ids
}

// queuedTaskIDsLimit bounds GetQueuedTaskIDs' store read.
const queuedTaskIDsLimit = 1000

// GetQueuedTaskIDs returns the task IDs of the queued or pending executions of
// projectPath, read from the same store rows the workers drain
// (GetQueuedTasksForProject) — so it also covers a project whose worker has not
// been re-created yet after a restart. Scoped because task IDs (GH-N) are not
// unique across the repos one dispatcher serves. GH-6181: the autopilot stale-branch sweep
// keeps the branch of a task that has not started running. A store error is
// returned, not collapsed to an empty list: the caller must tell "queue
// unreadable" from "nothing queued" (GH-6185).
func (d *Dispatcher) GetQueuedTaskIDs(projectPath string) ([]string, error) {
	if d.store == nil {
		return nil, nil
	}
	tasks, err := d.store.GetQueuedTasksForProject(projectPath, queuedTaskIDsLimit)
	if err != nil {
		return nil, fmt.Errorf("read queued tasks for %s: %w", projectPath, err)
	}
	ids := make([]string, 0, len(tasks))
	for _, t := range tasks {
		ids = append(ids, t.TaskID)
	}
	return ids, nil
}

// QueuedOrRunningCount returns the number of tasks currently queued or being
// processed for projectPath — the same live/store-backed signals
// GetWorkerStatus exposes, collapsed to one int for a single project. A
// project with no live worker at all (nothing ever dispatched, or the worker
// drained its queue and exited) returns 0, which is itself the "nothing in
// flight" signal the lane-starvation detector needs (GH-4454): a project
// lane can have open pilot-labeled issues on GitHub while never having had a
// worker created for it here, e.g. every candidate issue is stuck behind a
// scope-overlap defer or a repick-hard-cap-stalled head issue.
func (d *Dispatcher) QueuedOrRunningCount(projectPath string) int {
	d.mu.RLock()
	worker, ok := d.workers[projectPath]
	d.mu.RUnlock()
	if !ok {
		return 0
	}

	status := worker.Status()
	count := status.QueuedCount
	if status.IsProcessing {
		// GH-6807: each running task counts. A worker that is processing
		// but has not picked its task yet still counts one, as before.
		count += max(1, len(status.RunningTaskIDs))
	}
	return count
}

// admissionPauseDefaultOwner is the owner key used by the zero-arg
// PauseAdmission/ResumeAdmission convenience wrappers, preserving their
// pre-GH-4792 single-owner behavior for callers (and tests) that don't need
// owner tracking.
const admissionPauseDefaultOwner = "default"

// AdmissionPauseOwnerOperator is the Dispatcher.PauseAdmissionFor /
// ResumeAdmissionFor owner key for a pause by an operator through the
// control routes of the gateway (GH-7053). Distinct from the self-upgrade,
// usage-limit, billing-key and platform-breaker owners, so an operator
// resume never ends a pause of one of them.
const AdmissionPauseOwnerOperator = "operator"

// PauseAdmission stops every project worker (existing and future — the flag
// is read by ensureWorker's freshly-created workers too) from picking up a
// new queued task. Tasks already running when this is called are unaffected
// and run to completion; QueueTask/pollers can keep enqueueing new rows,
// they simply sit queued until ResumeAdmission. GH-4683: intended for a
// self-upgrade drain to call before waiting for in-flight work, so the wait
// only has to outlast tasks already running instead of racing a queue the
// dispatcher keeps refilling.
//
// Convenience wrapper around PauseAdmissionFor(admissionPauseDefaultOwner)
// — prefer PauseAdmissionFor directly when another owner may also pause
// admission concurrently (see admissionPauseOwners).
func (d *Dispatcher) PauseAdmission() {
	d.PauseAdmissionFor(admissionPauseDefaultOwner)
}

// ResumeAdmission re-enables queue pickup and signals every currently
// registered worker so any task queued during the pause is picked up right
// away rather than waiting for the next unrelated Signal() call. GH-4683.
//
// Convenience wrapper around ResumeAdmissionFor(admissionPauseDefaultOwner).
func (d *Dispatcher) ResumeAdmission() {
	d.ResumeAdmissionFor(admissionPauseDefaultOwner)
}

// PauseAdmissionFor pauses admission on behalf of owner. GH-4792: reference-
// counted by owner key so two independent pausers (the GH-4683 self-upgrade
// drain and the platform-outage breaker) can each hold admission paused
// without fighting over one bool — admission stays paused until every owner
// that called PauseAdmissionFor has called ResumeAdmissionFor. Calling this
// again for an owner that's already paused is a harmless no-op re-assertion.
//
// GH-7112: the result is true when owner was not in the owner set before this
// call. The check and the insert are under one lock, so of two calls for the
// same owner at the same moment exactly one gets true.
//
// GH-7125: a new owner beside a pause already in force gets an Info line with
// the owners, so each owner that later logs a release has a pause line too.
func (d *Dispatcher) PauseAdmissionFor(owner string) bool {
	d.admissionPauseMu.Lock()
	if d.admissionPauseOwners == nil {
		d.admissionPauseOwners = make(map[string]bool)
	}
	alreadyPaused := len(d.admissionPauseOwners) > 0
	newOwner := !d.admissionPauseOwners[owner]
	d.admissionPauseOwners[owner] = true
	d.admissionPaused.Store(true)
	var owners []string
	if alreadyPaused && newOwner {
		owners = make([]string, 0, len(d.admissionPauseOwners))
		for o := range d.admissionPauseOwners {
			owners = append(owners, o)
		}
	}
	d.admissionPauseMu.Unlock()

	if alreadyPaused && newOwner {
		sort.Strings(owners)
		d.log.Info("dispatcher admission pause: owner added", "owner", owner, "owners", owners)
		return newOwner
	}
	if alreadyPaused {
		d.log.Debug("dispatcher admission pause re-asserted", "owner", owner)
		return newOwner
	}
	d.log.Info("dispatcher admission paused", "owner", owner)
	return newOwner
}

// ResumeAdmissionFor releases owner's admission pause. Admission only
// actually resumes (and workers are signaled) once no owner has an active
// pause — see admissionPauseOwners.
//
// GH-7112: the result is true when owner was in the owner set. A call for an
// owner that held no pause changes nothing: no log line and no worker signal.
func (d *Dispatcher) ResumeAdmissionFor(owner string) bool {
	d.admissionPauseMu.Lock()
	if !d.admissionPauseOwners[owner] {
		d.admissionPauseMu.Unlock()
		return false
	}
	delete(d.admissionPauseOwners, owner)
	stillPaused := len(d.admissionPauseOwners) > 0
	if !stillPaused {
		d.admissionPaused.Store(false)
	}
	d.admissionPauseMu.Unlock()

	if stillPaused {
		d.log.Info("dispatcher admission pause released by owner, still paused by another owner", "owner", owner)
		return true
	}
	d.log.Info("dispatcher admission resumed")

	d.mu.RLock()
	workers := make([]*ProjectWorker, 0, len(d.workers))
	for _, w := range d.workers {
		workers = append(workers, w)
	}
	d.mu.RUnlock()

	for _, w := range workers {
		w.Signal()
	}
	return true
}

// IsAdmissionPaused reports whether new task admission is currently paused
// (by any owner).
func (d *Dispatcher) IsAdmissionPaused() bool {
	return d.admissionPaused.Load()
}

// GetExecutionStatus returns the current status of an execution.
func (d *Dispatcher) GetExecutionStatus(execID string) (*memory.Execution, error) {
	return d.store.GetExecution(execID)
}

// WaitForExecution waits for an execution to complete and returns the result.
// Returns error if context is cancelled or execution not found.
func (d *Dispatcher) WaitForExecution(ctx context.Context, execID string, pollInterval time.Duration) (*memory.Execution, error) {
	if pollInterval == 0 {
		pollInterval = 500 * time.Millisecond
	}

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	// GH-4021: remembers the row's identity from the last successful poll so
	// a later sql.ErrNoRows (the row vanished between ticks) can be resolved
	// against HasCompletedExecution instead of surfacing as a waiter error.
	var lastTaskID, lastProjectPath string

	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-ticker.C:
			exec, err := d.store.GetExecution(execID)
			if err != nil {
				// GH-4021: recoverStaleRunningTasks deletes this exact "running"
				// row out from under us once it observes a genuine completed
				// execution for the same task (orphan-row cleanup after a
				// redundant re-dispatch) — the row disappearing is that success,
				// not a failure. Resolve it as such instead of returning
				// "sql: no rows", which the caller reports as a false
				// task_failed alert for work that actually shipped.
				if errors.Is(err, sql.ErrNoRows) && lastTaskID != "" {
					// GH-4227: decomposed-parent guard runs BEFORE the
					// HasCompletedExecution check below — a decomposed epic
					// parent whose children all shipped never gets its own
					// completed row (TASK-296), so a row-vanished orphan
					// cleanup (e.g. the decomposed-parent guard branch in
					// recoverStaleRunningTasks above) would otherwise surface
					// here as a false "failed to get execution" waiter error.
					if allComplete, childIDs, evidence, gErr := decomposedChildrenAllComplete(d.store, lastTaskID, lastProjectPath, d.log); gErr != nil {
						d.log.Warn("Failed to check decomposed-parent guard while resolving vanished execution row",
							slog.String("execution_id", execID),
							slog.String("task_id", lastTaskID),
							slog.Any("error", gErr))
					} else if allComplete {
						prURL := ""
						if len(childIDs) > 0 {
							if latest, lErr := d.store.GetLatestExecutionByTaskID(childIDs[len(childIDs)-1], lastProjectPath); lErr == nil && latest != nil {
								prURL = latest.PRUrl
							}
						}
						d.log.Warn("decomposed-parent guard fired",
							slog.String("execution_id", execID),
							slog.String("task_id", lastTaskID),
							slog.Any("children", childIDs),
							slog.Any("evidence", evidence),
						)
						return &memory.Execution{
							ID:          execID,
							TaskID:      lastTaskID,
							ProjectPath: lastProjectPath,
							Status:      "completed",
							PRUrl:       prURL,
						}, nil
					}

					if completed, hcErr := d.store.HasCompletedExecution(lastTaskID, lastProjectPath); hcErr == nil && completed {
						if completedExec, gErr := d.store.GetLatestExecutionByTaskID(lastTaskID, lastProjectPath); gErr == nil {
							d.log.Info("Execution row vanished after orphan recovery — task already completed, resolving wait as success",
								slog.String("execution_id", execID),
								slog.String("task_id", lastTaskID),
							)
							return completedExec, nil
						}
					}
				}
				return nil, fmt.Errorf("failed to get execution: %w", err)
			}

			lastTaskID = exec.TaskID
			lastProjectPath = exec.ProjectPath

			// Check if terminal state. The TASK-358 classified worker outcomes
			// (no_op, declined, skipped, stalled, rate_limited, infra) are terminal
			// too: treating them as in-flight left this loop hanging until something
			// else mutated the row — in the GH-3513/GH-3530 incidents a child PR
			// merge self-healed the PARENT's row to completed with the child's PR
			// URL, and the woken handler reported a false "✅ Pilot completed!".
			if isTerminalExecutionStatus(exec.Status) {
				return exec, nil
			}
		}
	}
}

// WorkerStatus represents the current state of a project worker.
type WorkerStatus struct {
	ProjectPath  string
	IsProcessing bool
	// CurrentTaskID is the oldest entry of RunningTaskIDs, or "" (GH-6807).
	CurrentTaskID string
	// RunningTaskIDs holds the tasks the worker runs now, oldest first.
	RunningTaskIDs []string
	QueuedCount    int
	// MaxRuns is the run limit of the worker, 1 to 3 (GH-6824, GH-6941).
	MaxRuns int
}

// maxWorkerRuns is the upper bound of the run limit of a ProjectWorker; it
// matches the bound config validation puts on projects[].max_concurrent_runs
// (GH-6806, GH-6824, GH-6941).
const maxWorkerRuns = 3

// clampRunLimit bounds n to 1..maxWorkerRuns, whatever the source returned.
func clampRunLimit(n int) int {
	return max(1, min(n, maxWorkerRuns))
}

// runningSet holds the task IDs a ProjectWorker runs now, in the order they
// were added (GH-6807, TASK-664). It holds at most as many IDs as the run
// limit of the worker (GH-6835).
type runningSet struct {
	mu  sync.Mutex
	ids []string
}

// add appends id; an empty id or one already present is ignored.
func (s *runningSet) add(id string) {
	if id == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Contains(s.ids, id) {
		s.ids = append(s.ids, id)
	}
}

// remove drops id; an absent id is ignored.
func (s *runningSet) remove(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.Index(s.ids, id); i >= 0 {
		s.ids = slices.Delete(s.ids, i, i+1)
	}
}

// snapshot returns a copy of the IDs, oldest first, or nil when empty.
func (s *runningSet) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.ids) == 0 {
		return nil
	}
	return slices.Clone(s.ids)
}

// first returns the oldest ID, or "".
func (s *runningSet) first() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.ids) == 0 {
		return ""
	}
	return s.ids[0]
}

func (s *runningSet) len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.ids)
}

// ProjectWorker processes tasks for a single project. With the run limit 1
// (the default) one task runs at a time; with 2 or 3 more tasks run beside
// the first when conflictsWithRunning allows it (GH-6835, GH-6941).
type ProjectWorker struct {
	projectPath string
	store       *memory.Store
	lifecycle   *ExecutionLifecycle
	runner      *Runner
	log         *slog.Logger
	signal      chan struct{}
	processing  atomic.Bool
	running     runningSet
	stopCh      chan struct{}
	mu          sync.Mutex

	// admissionPaused is shared with the owning Dispatcher (see
	// Dispatcher.admissionPaused / ensureWorker). nil for a ProjectWorker
	// constructed directly (e.g. tests) — processQueue treats nil the same
	// as "never paused", preserving prior behavior for any caller that
	// doesn't wire it. GH-4683.
	admissionPaused *atomic.Bool

	// onRateLimited, when set, is called with the task id, project path and
	// error of a run that finalized rate_limited, before its terminal status
	// is persisted (GH-5862). Wired by Dispatcher.ensureWorker; nil for a
	// directly constructed worker.
	onRateLimited func(taskID, projectPath, errMsg string)

	// billingCredentialFor, when set, returns the billing credential of the
	// queued execution about to run, or the fail-closed error (GH-6016).
	// Wired by Dispatcher.ensureWorker; nil for a directly constructed worker,
	// whose runs then carry no credential.
	billingCredentialFor func(execID, taskID, projectPath string) (*BillingCredential, error)

	// discardBillingCredential, when set, zeroes the stashed credential of an
	// execution the worker finishes without running it (GH-6021).
	discardBillingCredential func(execID string)

	// basePresenceHoldMaxCycles mirrors DispatcherConfig.BasePresenceHoldMaxCycles
	// (GH-5045/GH-5052), threaded in post-construction the same way
	// admissionPaused is (see setBasePresenceHoldMaxCycles/ensureWorker)
	// since the many existing NewProjectWorker(...) call sites — production
	// and test alike — shouldn't need a signature change. Zero for a
	// ProjectWorker built directly (e.g. tests) — processQueue falls back
	// to DefaultDispatcherConfig()'s value in that case rather than
	// treating 0 as "escalate immediately."
	basePresenceHoldMaxCycles int

	// maxRuns is the number of runs of this project at the same time, 1 to 3
	// (GH-6824, TASK-664, GH-6941). NewProjectWorker sets 1; ensureWorker sets
	// the value of Dispatcher.maxRunsFn. Read through runLimit; processQueue
	// starts runs beside the first only with a limit above 1 (GH-6835).
	maxRuns int

	// panickedRuns holds the execution IDs of runs startRun recovered from a
	// panic (GH-6841). Their rows stay running with no writer while the
	// worker lives on; liveWorkerMayOwnRow lets the stale-running reap take
	// them. One entry per panic, never removed: a reaped row is no longer
	// running, so its entry is not read again.
	panickedRuns sync.Map
}

// NewProjectWorker creates a new project worker.
func NewProjectWorker(projectPath string, store *memory.Store, runner *Runner, log *slog.Logger) *ProjectWorker {
	lifecycle := NewExecutionLifecycle(store)
	if runner != nil {
		// TASK-441 L5 (GH-4716): propagate the runner's alert processor into
		// this worker's own ExecutionLifecycle so the finish-tripwire
		// sweep's dead-man relay (Persist -> runFinishTripwireSweep) reaches
		// the same alerts engine runSelfReview/decompose alerts already do.
		// Safe to snapshot here rather than at each Persist/Finish call:
		// every production caller wires Runner.SetAlertProcessor at daemon
		// startup (cmd/pilot/main.go's runPollingMode,
		// internal/pilot/pilot.go's initAlerts) before any ProjectWorker is
		// ever constructed — workers are created lazily, on-demand, once
		// tasks start flowing.
		lifecycle.SetAlertProcessor(runner.AlertProcessor())
	}
	return &ProjectWorker{
		projectPath: projectPath,
		store:       store,
		lifecycle:   lifecycle,
		runner:      runner,
		log:         log.With(slog.String("project", projectPath)),
		signal:      make(chan struct{}, 1), // Buffered to avoid blocking
		stopCh:      make(chan struct{}),
		maxRuns:     1,
	}
}

// Run starts the worker loop. Blocks until context is cancelled.
func (w *ProjectWorker) Run(ctx context.Context) {
	w.log.Debug("Worker started")

	for {
		select {
		case <-ctx.Done():
			w.log.Debug("Worker stopped (context cancelled)")
			return
		case <-w.stopCh:
			w.log.Debug("Worker stopped (stop signal)")
			return
		case <-w.signal:
			w.processQueue(ctx)
		}
	}
}

// Stop signals the worker to stop.
func (w *ProjectWorker) Stop() {
	w.mu.Lock()
	defer w.mu.Unlock()

	select {
	case <-w.stopCh:
		// Already stopped
	default:
		close(w.stopCh)
	}
}

// Signal notifies the worker to check the queue.
func (w *ProjectWorker) Signal() {
	select {
	case w.signal <- struct{}{}:
	default:
		// Signal already pending
	}
}

// setAdmissionPaused wires the shared admission-pause flag from the owning
// Dispatcher. Kept as a post-construction setter (rather than a
// NewProjectWorker parameter) so the many existing direct
// NewProjectWorker(...) call sites — production and test alike — don't need
// updating; only Dispatcher.ensureWorker calls this. GH-4683.
func (w *ProjectWorker) setAdmissionPaused(p *atomic.Bool) {
	w.admissionPaused = p
}

// setBasePresenceHoldMaxCycles wires DispatcherConfig.BasePresenceHoldMaxCycles
// (GH-5045/GH-5052) from the owning Dispatcher. Kept as a post-construction
// setter for the same reason as setAdmissionPaused: only
// Dispatcher.ensureWorker calls this, so the many existing direct
// NewProjectWorker(...) call sites don't need updating.
func (w *ProjectWorker) setBasePresenceHoldMaxCycles(n int) {
	w.basePresenceHoldMaxCycles = n
}

// resolvedBasePresenceHoldMaxCycles returns basePresenceHoldMaxCycles when
// set, else DefaultDispatcherConfig()'s value — covers a ProjectWorker
// built directly (e.g. tests) without going through ensureWorker.
func (w *ProjectWorker) resolvedBasePresenceHoldMaxCycles() int {
	if w.basePresenceHoldMaxCycles > 0 {
		return w.basePresenceHoldMaxCycles
	}
	return DefaultDispatcherConfig().BasePresenceHoldMaxCycles
}

// runLimit returns the number of runs of this project at the same time, 1 to
// 3 (GH-6824, GH-6941).
func (w *ProjectWorker) runLimit() int {
	return w.maxRuns
}

// dropBillingCredential discards the stashed billing credential of an
// execution this worker finished without running (GH-6021).
func (w *ProjectWorker) dropBillingCredential(execID string) {
	if w.discardBillingCredential != nil {
		w.discardBillingCredential(execID)
	}
}

// Status returns the current worker status.
func (w *ProjectWorker) Status() WorkerStatus {
	taskID := ""
	running := w.running.snapshot()
	if len(running) > 0 {
		taskID = running[0]
	}

	// Get queue count
	queuedCount := 0
	if tasks, err := w.store.GetQueuedTasksForProject(w.projectPath, 100); err == nil {
		queuedCount = len(tasks)
	}

	return WorkerStatus{
		ProjectPath:    w.projectPath,
		IsProcessing:   w.processing.Load(),
		CurrentTaskID:  taskID,
		RunningTaskIDs: running,
		QueuedCount:    queuedCount,
		MaxRuns:        w.runLimit(),
	}
}

// processQueue processes all queued tasks for this project.
func (w *ProjectWorker) processQueue(ctx context.Context) {
	// Only one goroutine can process at a time
	if !w.processing.CompareAndSwap(false, true) {
		return // Already processing
	}
	defer w.processing.Store(false)

	// heldThisCycle maps execution ID -> task ID for rows the base-presence
	// gate held since the last completed run of this processQueue call
	// (GH-5572). GH-6326: emptied after each completed run, so a held row is
	// checked again once between two task runs, not only when the queue is empty.
	heldThisCycle := make(map[string]string)
	// GH-6028: execution IDs whose move to running failed during this call.
	// The row is still queued, so without this the next iteration would
	// re-pick it at once with no backoff; the next poll retries it instead.
	transitionFailed := make(map[string]struct{})

	// GH-6835 (TASK-664): with a run limit above 1, each run goes to its own
	// goroutine and reports its end over runEnds. inFlight (execution ID ->
	// row) holds those runs; conflicted holds the rows left queued in this
	// pass because they conflict with a run in flight. Only this goroutine
	// reads or writes inFlight, conflicted and the two maps above. With the
	// limit 1 both stay empty and runOne runs in this goroutine, as before.
	runLimit := w.runLimit()
	inFlight := make(map[string]*memory.Execution)
	conflicted := make(map[string]struct{})
	runEnds := make(chan runEnd, maxWorkerRuns)
	endRun := func(e runEnd) {
		delete(inFlight, e.execID)
		clear(conflicted)
		if e.normal {
			// GH-6326: same as after a run in this goroutine, below.
			clear(heldThisCycle)
			clear(transitionFailed)
		}
	}
	// waitAllRuns blocks until no run is in flight; processQueue returns only then.
	waitAllRuns := func() {
		for len(inFlight) > 0 {
			endRun(<-runEnds)
		}
	}
	// waitForChange blocks until a run ends, a new signal arrives, the stop
	// signal or the end of ctx; the loop then looks at the queue again (or
	// stops at its top). A pass ends here, so conflicted is emptied.
	waitForChange := func() {
		select {
		case e := <-runEnds:
			endRun(e)
		case <-w.signal:
		case <-w.stopCh:
		case <-ctx.Done():
		}
		clear(conflicted)
	}

	for {
		// Check if we should stop
		select {
		case <-ctx.Done():
			waitAllRuns()
			return
		case <-w.stopCh:
			waitAllRuns()
			return
		default:
		}

		// GH-4683: admission paused (e.g. a self-upgrade drain in progress) —
		// stop picking up new queued tasks. A task already running when the
		// pause was set is unaffected: it was dequeued in an earlier loop
		// iteration and runs to completion below; only the NEXT pickup is
		// gated here. Queued rows are left exactly as-is — pollers/retries
		// may keep inserting them — so nothing is lost, it just waits.
		// GH-6835: each start passes this check, the second one too; the
		// runs in flight end before processQueue returns.
		if w.admissionPaused != nil && w.admissionPaused.Load() {
			waitAllRuns()
			return
		}

		// GH-6835: every slot is taken; wait for a run to end.
		if len(inFlight) >= runLimit {
			waitForChange()
			continue
		}

		// Get next queued task for THIS project, skipping rows already held
		// earlier in this cycle (GH-5572): a held task is a wait, not work, so
		// it must not re-occupy the head and starve runnable tasks behind it.
		// Held rows stay queued/pending in the store, so the next processQueue
		// cycle (every poll / wakeHeldWorkers tick) re-checks them first —
		// hold semantics (re-check per poll, escalation count) are unchanged.
		// GH-6835: the rows in flight and the rows left for a conflict count
		// too, so a row behind them is in the window.
		limit := len(heldThisCycle) + len(transitionFailed) + len(inFlight) + len(conflicted) + 1
		tasks, err := w.store.GetQueuedTasksForProject(w.projectPath, limit)
		if err != nil {
			w.log.Error("Failed to get queued tasks", slog.Any("error", err))
			waitAllRuns()
			return
		}

		// GH-6326: forget held rows that are no longer queued (replaced,
		// superseded, finished elsewhere). A short result is the whole queue, so
		// an ID missing from it is gone; a full window may not hold every held
		// row, so nothing is pruned there. The window still has at least one
		// row that is not held or failed, because the limit counts both maps.
		queuedIDs := make(map[string]struct{}, len(tasks))
		for _, cand := range tasks {
			queuedIDs[cand.ID] = struct{}{}
		}
		if len(tasks) < limit {
			for id := range heldThisCycle {
				if _, queued := queuedIDs[id]; !queued {
					delete(heldThisCycle, id)
				}
			}
			for id := range transitionFailed {
				if _, queued := queuedIDs[id]; !queued {
					delete(transitionFailed, id)
				}
			}
			for id := range conflicted {
				if _, queued := queuedIDs[id]; !queued {
					delete(conflicted, id)
				}
			}
		}

		var exec *memory.Execution
		newConflict := false
		for _, cand := range tasks {
			if _, held := heldThisCycle[cand.ID]; held {
				continue
			}
			if _, failed := transitionFailed[cand.ID]; failed {
				continue
			}
			if _, running := inFlight[cand.ID]; running {
				continue
			}
			if _, left := conflicted[cand.ID]; left {
				continue
			}
			// GH-6835: a row that must not run beside the runs in flight
			// stays queued, untouched, for this pass.
			if len(inFlight) > 0 {
				if conflict, reason := conflictsWithRunning(cand, inFlightRows(inFlight)); conflict {
					w.log.Debug("Queued task left queued: it conflicts with a run in flight",
						slog.String("execution_id", cand.ID),
						slog.String("task_id", cand.TaskID),
						slog.String("reason", reason))
					conflicted[cand.ID] = struct{}{}
					newConflict = true
					continue
				}
			}
			exec = cand
			break
		}
		if exec == nil {
			if newConflict {
				continue // read again: the window now reaches past the conflicted rows
			}
			if len(inFlight) == 0 {
				return // Queue empty, or only held tasks remain
			}
			waitForChange()
			continue
		}
		w.running.add(exec.TaskID)

		// GH-6326: name only held tasks whose rows are still queued.
		heldTaskIDs := make([]string, 0, len(heldThisCycle))
		for execID, taskID := range heldThisCycle {
			if _, queued := queuedIDs[execID]; queued {
				heldTaskIDs = append(heldTaskIDs, taskID)
			}
		}
		if len(heldTaskIDs) > 0 {
			sort.Strings(heldTaskIDs)
			w.log.Info("Held task skipped in favour of runnable task",
				slog.String("runnable_task_id", exec.TaskID),
				slog.Any("held_task_ids", heldTaskIDs),
			)
		}

		// GH-4184: consult the TASK-394 execution ledger at pickup time, not
		// just at poll time. The 17:48->18:12 incident: the poller's re-arm
		// guard (ExecutionChecker.HasCompletedExecution) saw no completion and
		// queued a retry; the genuine completion landed in the ledger before
		// the dispatcher got to this row, with no GitHub-side signal (labels,
		// merged PR) yet visible to catch it. Re-checking the same ledger here
		// closes that window regardless of what the poller observed earlier.
		if done, err := w.hasTerminalSuccessLedger(exec.TaskID); err != nil {
			w.log.Warn("Failed to check terminal-success ledger before pickup",
				slog.String("execution_id", exec.ID),
				slog.String("task_id", exec.TaskID),
				slog.Any("error", err))
		} else if done {
			prURL := ""
			if latest, gErr := w.store.GetLatestExecutionByTaskIDExcluding(exec.TaskID, w.projectPath, exec.ID); gErr == nil && latest != nil {
				prURL = latest.PRUrl
			}
			w.log.Info("Terminal-success ledger already has a completed row for task; refusing duplicate dispatch",
				slog.String("execution_id", exec.ID),
				slog.String("task_id", exec.TaskID),
				slog.String("pr_url", prURL),
			)
			if err := w.store.MarkExecutionCompleted(exec.ID, prURL, "", 0); err != nil {
				w.log.Error("Failed to mark ledger-guarded duplicate completed", slog.Any("error", err))
			}
			w.recordExecutionEvent(exec.ID, memory.StageCompleted, "terminal-success ledger guard: task already completed")
			w.runner.EmitProgress(exec.TaskID, "Completed", 100, "already completed per execution ledger")
			w.dropBillingCredential(exec.ID)
			w.running.remove(exec.TaskID)
			continue
		} else if allShipped, childIDs, evidence, cErr := decomposedChildrenAllComplete(w.store, exec.TaskID, w.projectPath, w.log); cErr != nil {
			w.log.Warn("Failed to check cross-task-id dispatch guard before pickup",
				slog.String("execution_id", exec.ID),
				slog.String("task_id", exec.TaskID),
				slog.Any("error", cErr))
		} else if allShipped {
			// GH-4216 (Defect A, fix 3) / GH-4227: the ledger shows this task_id
			// decomposed into children that ALL already shipped completed
			// executions — the GH-4211 repro re-dispatched the parent as a fresh
			// top-level task and re-implemented the same fix its child (#4212)
			// had already landed in PR #4213. hasTerminalSuccessLedger above
			// never catches this because an epic parent's own row typically
			// carries no deliverable (TASK-296); this check follows the
			// decomposed-children trail instead. Fail-loud: this is a
			// defense-in-depth skip, not a normal completion, so it always logs
			// at Warn with the full child list and per-child evidence.
			prURL := ""
			if latest, gErr := w.store.GetLatestExecutionByTaskID(childIDs[len(childIDs)-1], w.projectPath); gErr == nil && latest != nil {
				prURL = latest.PRUrl
			}
			w.log.Warn("decomposed-parent guard fired",
				slog.String("execution_id", exec.ID),
				slog.String("task_id", exec.TaskID),
				slog.Any("children", childIDs),
				slog.Any("evidence", evidence),
				slog.String("evidence_pr_url", prURL),
			)
			if err := w.store.MarkExecutionCompleted(exec.ID, prURL, "", 0); err != nil {
				w.log.Error("Failed to mark cross-task-id-guarded duplicate completed", slog.Any("error", err))
			}
			w.recordExecutionEvent(exec.ID, memory.StageCompleted, fmt.Sprintf("cross-task-id dispatch guard: children already completed (%s)", strings.Join(childIDs, ", ")))
			w.runner.EmitProgress(exec.TaskID, "Completed", 100, "already completed via decomposed children (cross-task-id guard)")
			w.dropBillingCredential(exec.ID)
			w.running.remove(exec.TaskID)
			continue
		}

		w.log.Info("Processing task",
			slog.String("execution_id", exec.ID),
			slog.String("task_id", exec.TaskID),
			slog.String("title", exec.TaskTitle),
		)

		// Build task from execution record (full details stored when queued)
		// GH-2326: restore Labels so runner-side no-decompose / autopilot-fix
		// gates see the same labels the dispatch-time Decompose() saw.
		//
		// GH-5045/GH-5052: built here, before the GH-4656 revalidation and
		// the base-presence hold check below (both of which read task
		// fields), and before the running-status transition further down —
		// a held task must stay picklable by the next
		// GetQueuedTasksForProject call (queued/pending only), not get
		// stranded in "running" forever.
		task := buildTaskFromExecution(exec)

		// GH-4656: revalidate the issue's live GitHub state at pickup time.
		// Closes the 2026-07-31 GH-4649 incident window: a retry's claim was
		// admitted legitimately at 18:57, sat queued behind this serial
		// worker, and physically reached this line at ~19:33 — by which time
		// its scope had merged via a sibling's PR and its issue had been
		// closed as superseded at 19:43. Every pickup-time guard above this
		// point is task_id-local (this task's own ledger rows); this is the
		// first one that asks GitHub itself. Fails open on any lookup error
		// (adapter mismatch, unparseable issue number, unresolved repo,
		// transient GitHub error) — pipeline availability outranks the guard
		// (acceptance #4).
		//
		// GH-5052: runs BEFORE the base-presence hold check below (and on
		// EVERY tick, regardless of whether the row is currently held) so
		// that closing the held issue out from under a base-presence hold
		// always releases it on the very next tick — a hold must never make
		// this revalidation unreachable.
		//
		// GH-5193: presenceCheckBody defaults to the execution row's
		// queue-time TaskDescription snapshot, then is overridden below with
		// the live issue body fetched by this SAME revalidation call — no
		// extra GitHub round trip. Before this, ExtractDependencyRefs/
		// ExtractReferencedPaths (below) always re-parsed the frozen
		// snapshot, so an operator editing the live issue body to remove a
		// phantom prerequisite (a cross-repo path, a deleted file) could
		// never clear an active hold — verified live on GH-5189: the body
		// was fixed at 14:46Z, but the tick at 14:48Z still held on the
		// removed path because task.Description never changes for a given
		// execution row. Falls back to task.Description when Body is ""
		// (non-github source adapters, or a probe that fails/doesn't
		// populate it) — identical to the pre-GH-5193 behavior in that case.
		presenceCheckBody := task.Description
		if task.SourceAdapter == "" || task.SourceAdapter == "github" {
			// GH-5469: fetch+fallback resolution factored into
			// resolveLiveIssueBody (issue_state.go) so this revalidation and
			// the GH-5466 diff-coverage check can't drift apart on what
			// "live body" means. state is still returned here (rather than
			// just the body) since the Closed check below needs it too —
			// this stays a single fetchIssueState call, no extra round trip.
			body, state, source, ghErr := resolveLiveIssueBody(ctx, w.runner, task, exec.ProjectPath, task.Description)
			if ghErr != nil {
				w.log.Warn("Failed to revalidate issue state before pickup; proceeding (fail-open)",
					slog.String("execution_id", exec.ID),
					slog.String("task_id", exec.TaskID),
					slog.Any("error", ghErr))
			} else if state.Closed {
				detail := fmt.Sprintf("issue closed before pickup (superseded_label=%t, labels=%v)", state.HasLabel(labelPilotSuperseded), state.Labels)
				w.log.Info("Task's issue closed before pickup; superseding without execution",
					slog.String("execution_id", exec.ID),
					slog.String("task_id", exec.TaskID),
					slog.Any("labels", state.Labels),
				)
				// GH-4259: record the event before Finish persists the terminal
				// status, so a poller can never observe the terminal row before
				// the matching event exists.
				w.recordExecutionEvent(exec.ID, memory.StageSuperseded, detail)
				if _, finErr := w.lifecycle.Finish(exec.ID, nil, nil, 0, ExecStatusSuperseded); finErr != nil {
					w.log.Error("Failed to finalize superseded execution", slog.String("execution_id", exec.ID), slog.Any("error", finErr))
				}
				w.runner.EmitProgress(exec.TaskID, "Superseded", 100, detail)
				// GH-5052: the issue that superseded this row also clears any
				// accumulated base-presence hold count — a fresh execution
				// row for the same task_id (if one is ever created) starts
				// counting from zero rather than inheriting a stale count.
				if clrErr := w.store.SetBasePresenceHoldCount(repickBackoffKey(exec.ProjectPath, exec.TaskID), 0); clrErr != nil {
					w.log.Warn("base-presence hold: failed to clear hold count on supersede",
						slog.String("execution_id", exec.ID), slog.Any("error", clrErr))
				}
				w.dropBillingCredential(exec.ID)
				w.running.remove(exec.TaskID)
				continue
			} else {
				// GH-5193: prefer the live body just fetched above over the
				// queue-time snapshot for this tick's ref/path extraction.
				presenceCheckBody = body
				w.log.Debug("resolved issue body for base-presence revalidation",
					slog.String("execution_id", exec.ID),
					slog.String("task_id", exec.TaskID),
					slog.String("source", string(source)))
			}
		}

		// GH-5045/GH-5052: base-presence hold. Before committing to execute
		// (and before the running-status transition below), check whether
		// the issue body's own stated prerequisites — an explicit "Depends
		// on: #N"/"Blocked by: #N" ref still an open PR (directly, or via
		// an issue whose attached PR is still open-unmerged), or a
		// backtick-quoted file path missing from the target repo's default
		// branch — have actually landed on main yet. When neither refs nor
		// paths are extracted, checkBasePresence is never called — zero
		// probe calls, byte-identical to the pre-GH-5045 pickup path (GH-5193
		// only adds the cheap hold-count reset below on this branch, never a
		// probe/checkBasePresence call).
		//
		// GH-5193: extracted from presenceCheckBody (the live issue body
		// when available, set above), not the raw task.Description, so a
		// body edit that removes the offending ref/path is honored on this
		// very tick instead of the queue-time snapshot forever re-matching.
		//
		// TASK-506/GH-5543: the optional Jev classifier sits between extraction
		// and Check. In shadow mode (default) it returns paths unchanged; in
		// live mode it drops spans Jev is confident are not existing
		// prerequisites. Any classifier failure keeps every path.
		refs, paths := ExtractDependencyRefs(presenceCheckBody), ExtractReferencedPaths(presenceCheckBody)
		paths = w.runner.classifyBasePresencePaths(ctx, exec.TaskID, presenceCheckBody, paths)
		if len(refs) > 0 || len(paths) > 0 {
			key := repickBackoffKey(exec.ProjectPath, exec.TaskID)
			hold, checkErr := checkBasePresence(ctx, w.runner, task, exec.ProjectPath, refs, paths)
			if checkErr != nil {
				w.log.Warn("base-presence check: failed to resolve repo; proceeding (fail-open)",
					slog.String("execution_id", exec.ID),
					slog.String("task_id", exec.TaskID),
					slog.Any("error", checkErr))
			} else if hold.Held {
				detail := fmt.Sprintf("held: prerequisite not on main (%s)", hold.Reason)
				count, _, cErr := w.store.GetBasePresenceHoldCount(key)
				if cErr != nil {
					w.log.Warn("base-presence hold: failed to read hold count",
						slog.String("execution_id", exec.ID), slog.Any("error", cErr))
				}
				count++
				if sErr := w.store.SetBasePresenceHoldCount(key, count); sErr != nil {
					w.log.Error("base-presence hold: failed to persist hold count",
						slog.String("execution_id", exec.ID), slog.Any("error", sErr))
				}

				w.log.Info("Task held: prerequisite not on main",
					slog.String("execution_id", exec.ID),
					slog.String("task_id", exec.TaskID),
					slog.String("reason", hold.Reason),
					slog.Int("hold_count", count),
				)
				w.recordExecutionEvent(exec.ID, memory.StageBasePresenceHeld, detail)
				w.runner.EmitProgress(exec.TaskID, "Held", 0, detail)

				if count >= w.resolvedBasePresenceHoldMaxCycles() {
					// GH-5052 gap F2: escalating must not just reset the
					// counter and let the row keep being re-picked
					// (reset-and-loop) — that re-fires the escalation every
					// resolvedBasePresenceHoldMaxCycles() cycles forever and
					// never lets other project tasks past the head of the
					// queue. Instead: apply the label, then actually park the
					// row (ExecStatusSkipped, a terminal status excluded from
					// GetQueuedTasksForProject's WHERE clause) so the queue
					// head genuinely advances. The row only resumes via the
					// existing pilot-needs-human resolution path — nothing
					// here re-queues it.
					w.escalateBasePresenceHold(ctx, task, hold.Reason)
					escDetail := fmt.Sprintf("escalated after %d held cycles: pilot-needs-human applied; task parked (%s)", count, hold.Reason)
					w.recordExecutionEvent(exec.ID, memory.StageBasePresenceHeld, escDetail)
					if _, finErr := w.lifecycle.Finish(exec.ID, nil, nil, 0, ExecStatusSkipped); finErr != nil {
						w.log.Error("base-presence hold: failed to park execution after escalation",
							slog.String("execution_id", exec.ID), slog.Any("error", finErr))
					}
					if clrErr := w.store.SetBasePresenceHoldCount(key, 0); clrErr != nil {
						w.log.Error("base-presence hold: failed to clear hold count after escalation",
							slog.String("execution_id", exec.ID), slog.Any("error", clrErr))
					}
					w.runner.EmitProgress(exec.TaskID, "NeedsHuman", 100, escDetail)
					w.dropBillingCredential(exec.ID)
					w.running.remove(exec.TaskID)
					// Unlike the not-yet-escalated case below, the row is now
					// parked (no longer queued/pending) — continue so THIS
					// tick's loop advances to the next queued row (for this
					// same project) instead of ending the tick, satisfying
					// "queue head advances and other project tasks proceed"
					// without waiting for a fresh external signal.
					continue
				}

				w.running.remove(exec.TaskID)
				// Not yet escalated: the row stays queued/pending unchanged,
				// so GetQueuedTasksForProject would hand back this exact same
				// row again immediately. GH-5572: remember it for the rest of
				// this cycle and move on to the next queued row instead of
				// returning — returning made the held row the queue head on
				// every cycle and starved runnable tasks behind it for hours.
				// Once only held rows remain the selection above ends the
				// cycle, so there is still no busy-loop.
				heldThisCycle[exec.ID] = exec.TaskID
				continue
			} else {
				// GH-5052: natural release. The task was previously held
				// (count > 0) but is not held this tick — reset the counter
				// so a later hold (e.g. after this task completes and a
				// fresh retry execution is created) starts counting from
				// zero rather than carrying over a stale count.
				if count, found, cErr := w.store.GetBasePresenceHoldCount(key); cErr != nil {
					w.log.Warn("base-presence hold: failed to read hold count for natural-release reset",
						slog.String("execution_id", exec.ID), slog.Any("error", cErr))
				} else if found && count != 0 {
					if clrErr := w.store.SetBasePresenceHoldCount(key, 0); clrErr != nil {
						w.log.Warn("base-presence hold: failed to reset hold count on natural release",
							slog.String("execution_id", exec.ID), slog.Any("error", clrErr))
					}
				}
			}
		} else {
			// GH-5193: nothing extracted this tick — most commonly a task
			// that never had a ref/path (the common case, matching the
			// pre-GH-5045 path above), but also the self-heal case: a body
			// edit removed the last extracted ref/path that had this row
			// held on a prior tick. Reset any stale hold count so a later,
			// unrelated hold starts counting from zero instead of inheriting
			// a count run up against a since-resolved prerequisite — the
			// same gap the "if" branch's natural-release reset closes for
			// held-then-released tasks, just reached via the fast path
			// instead. One cheap local read (+ conditional write only when a
			// nonzero count is actually found) — no probe/checkBasePresence
			// call, so the zero-probe-calls guarantee above is unaffected.
			key := repickBackoffKey(exec.ProjectPath, exec.TaskID)
			if count, found, cErr := w.store.GetBasePresenceHoldCount(key); cErr != nil {
				w.log.Warn("base-presence hold: failed to read hold count for fast-path reset",
					slog.String("execution_id", exec.ID), slog.Any("error", cErr))
			} else if found && count != 0 {
				if clrErr := w.store.SetBasePresenceHoldCount(key, 0); clrErr != nil {
					w.log.Warn("base-presence hold: failed to reset hold count on fast-path release",
						slog.String("execution_id", exec.ID), slog.Any("error", clrErr))
				}
			}
		}

		// Update status to running. GH-6823: the claim is the move to running,
		// conditional on the row still being queued or pending, so of two
		// takers of one row only one runs it.
		claimed, err := w.lifecycle.Claim(exec.ID)
		if err != nil {
			w.log.Error("Failed to update status to running", slog.Any("error", err))
			// GH-6026: the row stays queued, so the sweep would keep its key.
			w.dropBillingCredential(exec.ID)
			transitionFailed[exec.ID] = struct{}{}
			// GH-6807: the old single value was overwritten by the next pick;
			// a set must drop the ID or it stays listed as running.
			w.running.remove(exec.TaskID)
			continue
		}
		if !claimed {
			w.log.Info("Queued row no longer claimable; skipping",
				slog.String("execution_id", exec.ID),
				slog.String("task_id", exec.TaskID))
			// Decision: the key is kept. A row lost to another taker is
			// running, and that taker takes the key in its runOne; dropping
			// it here would fail that run closed. A row that went terminal or
			// is gone is no longer live, so the billing sweep zeroes its key.
			transitionFailed[exec.ID] = struct{}{}
			w.running.remove(exec.TaskID)
			continue
		}

		// GH-3846: record queued->running transition to the execution-events audit trail.
		w.recordExecutionEvent(exec.ID, memory.StageRunning, fmt.Sprintf("worker started task %s", exec.TaskID))

		// Emit progress callback for task started
		w.runner.EmitProgress(exec.TaskID, "Running", 2, fmt.Sprintf("Worker started: %s", truncateForLog(exec.TaskTitle, 40)))

		// GH-6835: with a limit above 1 the run goes to its own goroutine and
		// this loop goes on to the next pick.
		if runLimit > 1 {
			switch n := len(inFlight); {
			case n == 1:
				w.log.Info("Starting a second run beside a run in flight",
					slog.String("task_id", exec.TaskID),
					slog.Any("running_task_ids", inFlightTaskIDs(inFlight)))
			case n > 1:
				// GH-6941: the third run (limit 3).
				w.log.Info("Starting a run beside runs in flight",
					slog.String("task_id", exec.TaskID),
					slog.Int("runs_in_flight", n),
					slog.Any("running_task_ids", inFlightTaskIDs(inFlight)))
			}
			inFlight[exec.ID] = exec
			w.startRun(ctx, exec, task, runEnds)
			continue
		}

		if !w.runOne(ctx, exec, task) {
			continue
		}

		// GH-6326: a run has completed and its result is stored. Forget the
		// held rows and failed transitions so the next pick checks them once
		// again; the continue paths above keep them (GH-5572 starvation,
		// GH-6028 busy loop).
		clear(heldThisCycle)
		clear(transitionFailed)
	}
}

// runOne runs one queued row after its move to running (GH-6816): the
// merged-PR short-circuit, the billing key, runner.Execute, the classification
// of the result, its events and Persist, then the removal of the task from the
// running set. Every path removes the task from the running set before it
// returns. It returns true only at the normal end, after the result is
// stored; processQueue then forgets its held rows and failed transitions.
func (w *ProjectWorker) runOne(ctx context.Context, exec *memory.Execution, task *Task) bool {
	// GH-4141 Phase 3: pre-execute merged-PR short-circuit. A queued task
	// whose branch already has a merged PR (e.g. a poller-retry duplicate of
	// a sub-issue the epic already shipped) must not re-invoke the backend
	// just to rediscover "no new commit" as a no_op — mark it completed with
	// the existing PR URL and skip execution entirely.
	if task.Branch != "" {
		if mergedURL, mergedErr := mergedPRPreflightCheck(ctx, exec.ProjectPath, task.Branch); mergedErr == nil && mergedURL != "" {
			w.log.Info("Queued task's branch already merged; skipping backend invocation",
				slog.String("execution_id", exec.ID),
				slog.String("task_id", exec.TaskID),
				slog.String("pr_url", mergedURL),
			)
			// GH-5564: a fix task that BORROWED the branch of its origin PR
			// (RecordBorrowedBranch) and finds that very PR already merged
			// did no work and delivered nothing — the origin PR's merge is
			// not this task's delivery. Supersede it (and close the issue)
			// instead of completing it with the origin PR's URL, which
			// bypassed the lifecycle and either left the issue polled
			// forever or let checkExternalMergeOrClose close it as
			// delivered. A DIFFERENT merged PR on the same branch (GH-5400)
			// keeps today's completed path below.
			//
			// Known limit: BorrowedBranch is in-memory with a TTL, so after
			// a daemon restart this guard is silent and the completed path
			// runs. Acceptable: the emitter no longer writes branch: into
			// post-merge footers, so the borrow is never recorded for them.
			if _, fromPR, ok := w.runner.BorrowedBranch(exec.TaskID); ok && fromPR > 0 {
				if mergedNum, numOK := extractPRNumberFromURL(mergedURL); numOK && mergedNum == fromPR {
					w.supersedeMergedOriginBorrow(ctx, exec, task, fromPR, mergedURL)
					w.dropBillingCredential(exec.ID)
					w.running.remove(exec.TaskID)
					return false
				}
			}
			if err := w.store.MarkExecutionCompleted(exec.ID, mergedURL, "", 0); err != nil {
				w.log.Error("Failed to mark pre-execute merged-PR short-circuit completed", slog.Any("error", err))
			}
			w.recordExecutionEvent(exec.ID, memory.StageCompleted, "pre-execute merged-PR short-circuit: "+mergedURL)
			// GH-4390: confirmed GitHub merge that never passed through the
			// controller's own handleMerging/scan — record it so
			// pilot_prs_merged_total doesn't miss it.
			w.runner.recordExternalMerge(exec.ProjectPath, mergedURL)
			w.runner.EmitProgress(exec.TaskID, "Completed", 100, "work already merged: "+mergedURL)
			w.dropBillingCredential(exec.ID)
			w.running.remove(exec.TaskID)
			return false
		}
	}

	// GH-6016: the credential of this run, from admission or resolved now.
	// A key that cannot be resolved fails the run closed, before any
	// backend starts; it never falls back to the subscription.
	execCtx := withProjectWorkerIdentity(ctx, w.projectPath)
	var billingCred *BillingCredential
	if w.billingCredentialFor != nil {
		cred, credErr := w.billingCredentialFor(exec.ID, exec.TaskID, exec.ProjectPath)
		if credErr != nil {
			w.log.Warn("Billing key unavailable, failing execution without starting the backend",
				slog.String("task_id", exec.TaskID),
				slog.String("execution_id", exec.ID),
				slog.Any("error", credErr))
			w.recordExecutionEvent(exec.ID, memory.StageFailed, credErr.Error())
			// GH-6021: infra-class, like the admission path — the task never
			// ran, so the next pickup owes no repick backoff or failure streak.
			if _, finErr := w.lifecycle.Finish(exec.ID, nil, credErr, 0, ExecStatusInfra); finErr != nil {
				w.log.Error("Failed to persist billing-key failure", slog.Any("error", finErr))
			}
			// The card left Running on the progress event above; close it the
			// way the normal failure branch does.
			w.runner.EmitProgress(exec.TaskID, "Failed", 100, fmt.Sprintf("Execution error: %s", truncateForLog(credErr.Error(), 60)))
			if w.runner.monitor != nil {
				w.runner.monitor.Fail(exec.TaskID, credErr.Error())
			}
			w.running.remove(exec.TaskID)
			return false
		}
		billingCred = cred
		execCtx = WithBillingCredential(execCtx, cred)
	}

	// Execute (blocking)
	start := time.Now()
	// GH-4536 (TASK-419): mark ctx as executing on THIS project's
	// ProjectWorker — the only place Runner.Execute is invoked
	// synchronously by the dispatcher — so a queued epic sub-issue owned
	// by this same project (reconcileChildOutcome, epic.go) can be
	// recognized as self-owned rather than waited on forever.
	result, execErr := w.runner.Execute(execCtx, task)
	billingCred.Zero()
	duration := time.Since(start)

	// GH-4243: single chokepoint classifies the outcome (TerminalStatus).
	// The branches below drive event-recording/progress side effects off
	// the classification, then GH-4259 requires persisting the terminal
	// status (below, after the switch) only once those events are
	// written — otherwise a poller can observe the terminal status via
	// GetExecution and read the execution_events ledger before the
	// matching event row exists, intermittently losing the race (this is
	// exactly what made the synthetic dispatch event-sequence tests flake
	// once RecordExecutionEvent's GH-4244 validate-first GetExecution
	// round trip made the event write slow enough to lose more often).
	outcome := w.lifecycle.Classify(result, execErr)

	switch {
	case execErr != nil:
		w.log.Error("Task execution failed",
			slog.String("task_id", exec.TaskID),
			slog.Any("error", execErr),
			slog.Duration("duration", duration),
		)
		// GH-3846: record terminal-failure transition to the execution-events audit trail.
		w.recordExecutionEvent(exec.ID, memory.StageFailed, truncateForLog(execErr.Error(), 200))
		// Emit progress callback for task failed
		w.runner.EmitProgress(exec.TaskID, "Failed", 100, fmt.Sprintf("Execution error: %s", truncateForLog(execErr.Error(), 60)))
	case outcome.Status != ExecStatusCompleted:
		// TASK-358: classify the terminal outcome instead of collapsing every
		// non-success into "failed". declined / no-op / stalled get their own
		// status so the dashboard's "failed" count reflects genuine failures.
		w.log.Warn("Task ended without success",
			slog.String("task_id", exec.TaskID),
			slog.String("status", string(outcome.Status)),
			slog.String("error", outcome.Error),
			slog.Duration("duration", duration),
		)
		// GH-3846: record no_op/skipped transitions to the execution-events audit
		// trail. Stalled is instrumented at its detection site in runner.go instead;
		// declined/rate_limited/infra have no execution_events Stage equivalent yet.
		if stage, ok := dispatchTerminalStage(string(outcome.Status)); ok {
			w.recordExecutionEvent(exec.ID, stage, terminalOutcomeText(outcome, 200))
		}
		// Emit progress callback with a phase that matches the classified outcome.
		w.runner.EmitProgress(exec.TaskID, terminalPhaseLabel(string(outcome.Status)), 100,
			terminalOutcomeText(outcome, 60))
		// GH-4490 subtask 2: EmitProgress alone only drives phase/progress —
		// it never moves the in-memory card's Status off "running" (see
		// Monitor.UpdateProgress), so a no-commit run (outcome.Status ==
		// no_op) previously left the dashboard card stuck at running/100%
		// until the periodic reconciler's next tick (subtask 1's backstop).
		// Drive the terminal transition here instead, on the same
		// event-driven path that already knows the classified outcome, so
		// the card matches the executions-table status immediately: no_op
		// is a non-failure terminal outcome and must not be reported as
		// Failed. Other non-completed subtypes (stalled, rate_limited,
		// infra, skipped, declined) are left to their own detection sites
		// (e.g. runner.go's Stall) or the periodic reconciler.
		if w.runner.monitor != nil {
			switch outcome.Status {
			case ExecStatusNoOp:
				w.runner.monitor.NoOp(exec.TaskID, outcome.Error)
			case ExecStatusFailed:
				w.runner.monitor.Fail(exec.TaskID, outcome.Error)
			}
		}
	default:
		w.log.Info("Task completed successfully",
			slog.String("task_id", exec.TaskID),
			slog.Duration("duration", duration),
			slog.String("pr_url", result.PRUrl),
		)
		// GH-3846: record terminal-success transition to the execution-events audit trail.
		if stage, ok := dispatchSuccessStage(result.PRUrl); ok {
			w.recordExecutionEvent(exec.ID, stage, fmt.Sprintf("completed with PR: %s", result.PRUrl))
		}
		// Emit progress callback for task completed
		msg := fmt.Sprintf("Completed in %s", duration.Round(time.Second))
		if result.PRUrl != "" {
			msg = fmt.Sprintf("Completed with PR: %s", result.PRUrl)
		}
		w.runner.EmitProgress(exec.TaskID, "Completed", 100, msg)
	}

	// GH-5862: a usage-limit failure is a wall every queued task would hit
	// too — hold admission before this loop picks up the next one.
	if outcome.Status == ExecStatusRateLimited && w.onRateLimited != nil {
		w.onRateLimited(exec.TaskID, exec.ProjectPath, outcome.Error)
	}

	// GH-4259: persist the terminal status/metrics after the events above
	// are written, not before — see the Classify comment.
	if finErr := w.lifecycle.Persist(exec.ID, outcome, result, duration); finErr != nil {
		w.log.Error("Failed to persist execution outcome", slog.String("execution_id", exec.ID), slog.Any("error", finErr))
	}

	// Effort tier and usage-event telemetry stay dispatcher-owned: they're
	// observability writes, not part of the row-lifecycle contract Finish
	// covers (status + metrics). Needed for GetLifetimeTokens() (GH-533).
	if result != nil {
		// GH-2807: persist effort/complexity tier for cost-by-tier observability.
		if result.EffortLevel != "" || result.ComplexityLevel != "" {
			if err := w.store.UpdateExecutionEffort(exec.ID, result.EffortLevel, result.ComplexityLevel); err != nil {
				w.log.Error("Failed to update execution effort", slog.Any("error", err))
			}
		}

		// GH-2429: emit per-execution usage events (task + token + compute) so the
		// `usage_events` table reflects real activity. UserID is single-tenant for
		// now (empty); when multi-user lands, plumb the real ID through Execution.
		if err := w.store.RecordTaskUsage(
			exec.ID,
			exec.UserID,
			exec.ProjectPath,
			duration.Milliseconds(),
			result.TokensInput,
			result.TokensOutput,
		); err != nil {
			w.log.Error("Failed to record usage event", slog.Any("error", err))
		}
	}

	w.running.remove(exec.TaskID)
	return true
}

// runEnd is the end of a run processQueue started in its own goroutine
// (GH-6835): normal is the result of runOne, false after a panic.
type runEnd struct {
	execID string
	normal bool
}

// startRun runs runOne in a new goroutine and sends its end to ends, which
// must have room for every run in flight. A panic of runOne is logged with
// the task ID and drops the task from the running set; the deferred cleanup
// inside the run has run by then. The row stays running for the stale-row
// recovery, as after a panic of the serial loop (GH-6835); the run is marked
// panicked so the reap does not skip the row for the live worker (GH-6841).
func (w *ProjectWorker) startRun(ctx context.Context, exec *memory.Execution, task *Task, ends chan<- runEnd) {
	go func() {
		normal := false
		defer func() {
			if r := recover(); r != nil {
				w.log.Error("Run panicked; its slot is free again",
					slog.String("execution_id", exec.ID),
					slog.String("task_id", exec.TaskID),
					slog.Any("panic", r),
					slog.String("stack", string(debug.Stack())))
				w.panickedRuns.Store(exec.ID, struct{}{})
				w.running.remove(exec.TaskID)
			}
			ends <- runEnd{execID: exec.ID, normal: normal}
		}()
		normal = w.runOne(ctx, exec, task)
	}()
}

// runPanicked reports whether the run of execID panicked in startRun.
func (w *ProjectWorker) runPanicked(execID string) bool {
	_, ok := w.panickedRuns.Load(execID)
	return ok
}

// inFlightRows returns the rows of inFlight, oldest first.
func inFlightRows(inFlight map[string]*memory.Execution) []*memory.Execution {
	rows := make([]*memory.Execution, 0, len(inFlight))
	for _, e := range inFlight {
		rows = append(rows, e)
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].CreatedAt.Before(rows[j].CreatedAt) })
	return rows
}

// inFlightTaskIDs returns the task IDs of inFlight, oldest first.
func inFlightTaskIDs(inFlight map[string]*memory.Execution) []string {
	rows := inFlightRows(inFlight)
	ids := make([]string, len(rows))
	for i, e := range rows {
		ids[i] = e.TaskID
	}
	return ids
}

// recordExecutionEvent writes a best-effort stage-transition record to the
// execution_events audit trail (GH-3846). Mirrors the worker's other store
// writes here: a nil store, missing parent execution row (GH-4244
// validate-first via memory.Store.RecordExecutionEvent), or insert failure is
// logged and swallowed, never fails the worker loop — the audit trail is a
// diagnostic aid, not load-bearing.
func (w *ProjectWorker) recordExecutionEvent(executionID string, stage memory.Stage, detail string) {
	if w.store == nil {
		return
	}
	if err := w.store.RecordExecutionEvent(executionID, stage, detail); err != nil {
		w.log.Warn("Failed to record execution event",
			slog.String("execution_id", executionID),
			slog.String("stage", string(stage)),
			slog.Any("error", err))
	}
}

// supersedeMergedOriginBorrow finalizes a queued fix task whose borrowed origin
// PR (fromPR) is already merged — GH-5564. The execution is finished as
// superseded with an empty pr_url (the origin PR is not this task's delivery),
// and, for github-sourced tasks, the issue is labeled pilot-superseded (shedding
// pilot-in-progress/pilot-failed) and closed with an explanatory comment so the
// poller never re-admits it. Deliberately does NOT call recordExternalMerge:
// the origin PR's merge was already counted when it merged. Label/close
// failures are logged, not fatal — the superseded row is the durable truth.
func (w *ProjectWorker) supersedeMergedOriginBorrow(ctx context.Context, exec *memory.Execution, task *Task, fromPR int, mergedURL string) {
	detail := fmt.Sprintf("pre-execute short-circuit: borrowed origin PR #%d already merged (%s); no work performed", fromPR, mergedURL)
	// GH-4259: record the event before Finish persists the terminal status.
	w.recordExecutionEvent(exec.ID, memory.StageSuperseded, detail)
	if _, finErr := w.lifecycle.Finish(exec.ID, nil, nil, 0, ExecStatusSuperseded); finErr != nil {
		w.log.Error("Failed to finalize superseded merged-origin-borrow execution",
			slog.String("execution_id", exec.ID), slog.Any("error", finErr))
	}

	if task.SourceAdapter == "" || task.SourceAdapter == "github" {
		issueNum := strings.TrimPrefix(task.ID, "GH-")
		if task.SourceIssueID != "" {
			issueNum = task.SourceIssueID
		}
		var parsed int
		if _, err := fmt.Sscanf(issueNum, "%d", &parsed); err == nil && parsed > 0 {
			ghCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()
			if err := ghEditLabels(ghCtx, exec.ProjectPath, issueNum, []string{labelPilotSuperseded}, []string{"pilot-in-progress", labelPilotFailed}); err != nil {
				w.log.Warn("merged-origin-borrow supersede: failed to update labels",
					slog.String("task_id", exec.TaskID), slog.Any("error", err))
			}
			comment := fmt.Sprintf("No work performed: this fix issue inherited the branch of PR #%d, which was already merged. Closing as superseded.", fromPR)
			if err := w.runner.CloseIssueWithComment(ghCtx, exec.ProjectPath, issueNum, comment); err != nil {
				w.log.Warn("merged-origin-borrow supersede: failed to comment/close issue",
					slog.String("task_id", exec.TaskID), slog.Any("error", err))
			}
		}
	}

	w.runner.EmitProgress(exec.TaskID, "Superseded", 100, detail)
}

// escalateBasePresenceHold applies the pilot-needs-human label once a held
// task (GH-5045/GH-5052) has exhausted BasePresenceHoldMaxCycles held
// cycles without its extracted refs/paths landing on main. Best-effort and
// GitHub-only, mirroring Dispatcher.surfaceStalledIssue's stance: a
// labeling failure is logged, not fatal — the caller parks the row
// (ExecStatusSkipped) and clears the hold counter regardless, so a stuck
// GitHub call here never wedges the hold accounting itself.
//
// GH-5056: two residuals from the PR#5054 review closed here. (1) sheds
// pilot-retry-ready in the same `gh issue edit` mutation that applies
// pilot-needs-human — mirrors autopilot's escalateAndHold (controller.go),
// which enforces the GH-5042/PR#5048 never-coexist invariant identically;
// without this, a retry-ready re-arm that landed before this escalation
// fired would sit alongside the needs-human hold unpollable (the GH-5032
// incident class this site had not been hardened against). (2) fires the
// alerts-engine equivalent of escalateAndHold's alert — before this,
// operator visibility into a base-presence escalation rested entirely on
// label-watching (EmitProgress's "NeedsHuman" phase is dashboard-only, not
// alerts-engine-routed).
//
// GH-5133 (Defect 3) NO-OP RATIONALE: the incident's dispatch-loop breaker
// (cmd/pilot/handler_common.go fireLoopBreakerAlert, driven by
// repickBackoff.recordClaimLostDrop) fired a content-free critical alert
// every ~30min for 3+ hours because the held row kept getting re-picked and
// dropped as "dispatch claim lost" with no terminal state ever reached. That
// loop needs no additional plumbing here: once this function's label lands
// and the caller parks the row (ExecStatusSkipped, below), the next GitHub
// poll admits the issue through cmd/pilot/handlers.go's
// githubEventHasNeedsHumanLabel backstop, which skips pilot-needs-human-
// labeled issues before they ever reach the claim-lost/breaker path again —
// so fixing Defect 2 (wakeHeldWorkers, this file) already ends the breaker
// loop at exactly one content-bearing alert (this escalation's own
// AlertEventTypeTaskFailed, reason-populated) with no separate Defect 3 code
// change required.
func (w *ProjectWorker) escalateBasePresenceHold(ctx context.Context, task *Task, reason string) {
	if task.SourceAdapter != "" && task.SourceAdapter != "github" {
		return
	}
	issueNum := strings.TrimPrefix(task.ID, "GH-")
	if task.SourceIssueID != "" {
		issueNum = task.SourceIssueID
	}
	if issueNum == "" {
		return
	}

	labelCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	// GH-5301: every pilot-needs-human application must post a comment
	// naming the cause — without one, an operator sees a task silently
	// parked with no explanation of why (the GH-257 incident evidence: a
	// needs-human label with no accompanying comment). Best-effort like the
	// label mutation below: a comment failure is logged, not fatal, and does
	// not block the label or alert.
	commentBody := fmt.Sprintf(
		"Pilot parked this task under `pilot-needs-human`: %s\n\nThis escalation fired after the base-presence hold exceeded its max held cycles waiting on an unmet prerequisite. No further automatic retries will run until the label is cleared.",
		reason,
	)
	if err := ghIssueComment(labelCtx, task.ProjectPath, issueNum, commentBody); err != nil {
		w.log.Warn("base-presence hold escalation: failed to post explanatory comment",
			slog.String("task_id", task.ID), slog.Any("error", err))
	}

	if err := ghEditLabels(labelCtx, task.ProjectPath, issueNum, []string{labelPilotNeedsHuman}, []string{labelPilotRetryReady}); err != nil {
		w.log.Warn("base-presence hold escalation: failed to apply label",
			slog.String("task_id", task.ID), slog.Any("error", err))
	} else {
		w.log.Info("base-presence hold escalation: applied pilot-needs-human label",
			slog.String("task_id", task.ID),
			slog.String("reason", reason),
		)
	}

	if w.runner != nil {
		w.runner.EmitAlertEvent(AlertEvent{
			Type:      AlertEventTypeTaskFailed,
			TaskID:    task.ID,
			TaskTitle: task.Title,
			Project:   task.ProjectPath,
			Error:     reason,
			Timestamp: time.Now(),
			Metadata: map[string]string{
				"task_id": task.ID,
				"project": task.ProjectPath,
				"reason":  reason,
				"label":   labelPilotNeedsHuman,
			},
		})
	}
}

// hasTerminalSuccessLedger reports whether the TASK-394 execution ledger
// already holds terminal-completion evidence for taskID in this worker's
// project. It is the single guard shared by both re-arm points: the poller's
// re-arm path consults the identical ledger via ExecutionChecker (M7 4d.6:
// the SDK poller's ExecutionChecker.HasCompletedExecution, wired in
// cmd/pilot/poller_github.go) at poll time, and processQueue calls this
// method again immediately before pickup (GH-4184) — closing the window
// where a completion lands between the poller's decision and the dispatcher
// actually starting the backend.
//
// GH-4347: delegates to HasTerminalCompletion rather than the stricter
// Store.HasCompletedExecution directly — a no_op outcome ("nothing to
// change") never satisfies HasCompletedExecution (no commit/PR), so a task
// whose correct terminal state is no_op was invisible to both re-arm points
// forever, and got re-dispatched on every poll tick.
func (w *ProjectWorker) hasTerminalSuccessLedger(taskID string) (bool, error) {
	return HasTerminalCompletion(w.store, taskID, w.projectPath)
}

// HasTerminalCompletion reports whether taskID has ledger evidence in
// projectPath that no further dispatch is warranted: either a genuine
// Store.HasCompletedExecution row (completed with a commit/PR deliverable),
// or ANY row that terminated no_op with no error (Store.HasTerminalCompletion's
// "nothing to change is itself a legitimate completion" definition, matching
// childCompletionEvidence's no_op reason).
//
// GH-4347: exported so every re-arm/admission gate shares one definition of
// "done" instead of drifting. Before this, Store.HasCompletedExecution's
// stricter deliverable-only definition was consulted directly in two places
// that both needed the broader one — the SDK poller's pre-dispatch
// ExecutionChecker check (poll time) and this package's processQueue pickup
// guard (hasTerminalSuccessLedger) — so a no_op task_id (a legitimate,
// common epic sub-issue outcome: "already covered by a sibling", "nothing
// to change") was re-dispatched on every poll tick indefinitely. Confirmed
// via ledger (GH-82 on pilot-canary-sandbox: six no_op rows, ~minutes
// apart, matching the poll interval plus per-run subprocess time — not a
// tight race).
//
// Delegates to Store.HasTerminalCompletion rather than childCompletionEvidence:
// the latter's no_op fallback only inspects GetLatestExecutionByTaskID's most
// recent row, which is correct for its own call site (a decomposed child's
// one prior attempt) but wrong here, where the caller is re-checking
// admission for a task_id that may already have a fresh "queued" duplicate
// row racing alongside the earlier no_op row — the fresh row would sort as
// "latest" and hide the terminal no_op. Store.HasTerminalCompletion scans
// every row for the task_id instead.
//
// Store.HasCompletedExecution itself is intentionally left untouched: TASK-359
// established its strict "has a deliverable" contract is load-bearing
// elsewhere (TestTaskCompletionInvariant); this wraps it rather than
// broadening it.
func HasTerminalCompletion(store *memory.Store, taskID, projectPath string) (bool, error) {
	return store.HasTerminalCompletion(taskID, projectPath)
}

// decomposedChildrenAllComplete reports whether taskID has a recorded
// StageDecomposed ledger event AND every child task_id parsed from it has
// ledger evidence of completion (see childCompletionEvidence). It returns the
// child task IDs found (possibly empty) and a matching per-child evidence tag
// ("<childID>:<reason>"), regardless of outcome, for logging.
//
// GH-4216 (Defect A, fix 3) / GH-4227: the decomposed-parent / cross-task-id
// dispatch guard, defense-in-depth alongside hasTerminalSuccessLedger.
// hasTerminalSuccessLedger only ever checks taskID's own rows, which never
// catches an epic parent whose finalize keeps failing (or whose task_id got
// re-queued, orphan-reaped, or polled for status for any other reason) once
// every child it decomposed into already shipped — an epic parent's own row
// typically carries no deliverable (TASK-296), so
// HasCompletedExecution(taskID, ...) stays false forever even though the real
// work is done. Shared by every dispatcher.go call site that consults
// HasCompletedExecution(taskID) for a task_id that might itself be a
// decomposed epic parent: processQueue's pickup guard, stale-running/queued
// recovery, and WaitForExecution's row-vanished resolution.
//
// Returns false with no children if taskID never decomposed, or if any child
// is still incomplete (existing epic-resume behavior is left unchanged in
// that case). A StageDecomposed event whose detail string didn't parse into
// any child refs (malformed/legacy format) is logged at Warn and treated the
// same as "never decomposed" — fail safe, falling through rather than
// guessing.
func decomposedChildrenAllComplete(store *memory.Store, taskID, projectPath string, log *slog.Logger) (allComplete bool, childIDs []string, evidence []string, err error) {
	childIDs, found, err := store.GetDecomposedChildTaskIDs(taskID, projectPath)
	if err != nil {
		return false, nil, nil, err
	}
	if !found {
		return false, nil, nil, nil
	}
	if len(childIDs) == 0 {
		log.Warn("decomposed-parent guard: StageDecomposed event found but no child refs parsed from detail; treating as not decomposed",
			slog.String("task_id", taskID))
		return false, nil, nil, nil
	}

	evidence = make([]string, 0, len(childIDs))
	for _, childID := range childIDs {
		reason, complete, cErr := childCompletionEvidence(store, childID, projectPath)
		if cErr != nil {
			return false, childIDs, evidence, cErr
		}
		if !complete {
			return false, childIDs, evidence, nil
		}
		evidence = append(evidence, childID+":"+reason)
	}
	return true, childIDs, evidence, nil
}

// childCompletionEvidence reports whether childID has ledger evidence of
// completion in projectPath, and a short tag describing which signal
// matched: "completed" (Store.HasCompletedExecution — a genuine completed
// row with a deliverable), "no_op" (latest row terminated no_op with no
// error — nothing to change is itself a legitimate completion), or
// "merged_pr" (latest row carries a non-empty pr_url even though its own
// status/error fields wouldn't satisfy HasCompletedExecution, e.g. a row
// healed after the fact). Ledger-only: reads local store data alone, no live
// GitHub calls — matching the "ledger-only guard" framing of every other
// dispatch guard in this file (contrast staleRunningMergedPRCheck /
// mergedPRPreflightCheck, which do shell out).
func childCompletionEvidence(store *memory.Store, childID, projectPath string) (reason string, complete bool, err error) {
	completed, err := store.HasCompletedExecution(childID, projectPath)
	if err != nil {
		return "", false, err
	}
	if completed {
		return "completed", true, nil
	}

	latest, err := store.GetLatestExecutionByTaskID(childID, projectPath)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, nil
		}
		return "", false, err
	}
	if latest == nil || latest.ProjectPath != projectPath {
		return "", false, nil
	}
	if latest.Status == "no_op" && latest.Error == "" {
		return "no_op", true, nil
	}
	if latest.PRUrl != "" {
		return "merged_pr", true, nil
	}
	return "", false, nil
}

// dispatchSuccessStage reports the execution_events Stage (and whether to
// write one) for the dispatcher's terminal-success site. The Stage enum
// (GH-3840) has no generic "completed" value, so a PR is the only durable
// milestone this site can map to today — runner.go already emits pr_created
// at creation time; this dispatcher-level entry marks the run as a whole
// finishing. Direct-commit tasks with no PR have no matching Stage yet, so
// they're intentionally left uninstrumented here (GH-3846).
func dispatchSuccessStage(prURL string) (memory.Stage, bool) {
	if prURL == "" {
		return "", false
	}
	return memory.StagePRCreated, true
}

// dispatchTerminalStage maps a dispatcher-classified terminal status (see
// TerminalStatus) to its execution_events Stage, for the subset that mark a
// durable milestone. Stalled is instrumented at its detection site in
// runner.go instead (GH-3846). infra reuses StageFailed (GH-4101) — it has no
// dedicated Stage enum value, but StageFailed already carries no ladder rung
// of its own (stageLadderPosition returns 0), and the dashboard's
// mutedOutcomes set already overrides the rendered label/color for "infra"
// regardless of the underlying stage (internal/dashboard/stage_strip.go), so
// reusing it produces no behavior change there. declined/rate_limited still
// have no Stage enum equivalent, so they're skipped rather than mismapped.
// needs_human (GH-5399) is deliberately left unmapped here too, for the same
// reason as stalled: holdPushedBranch already writes its own StageFailed
// ledger event directly at its detection site in runner.go, so adding a case
// here would double-write the event.
func dispatchTerminalStage(status string) (memory.Stage, bool) {
	switch status {
	case "no_op":
		return memory.StageNoOp, true
	case "skipped":
		return memory.StageSkipped, true
	case "infra":
		return memory.StageFailed, true
	case "superseded":
		return memory.StageSuperseded, true
	default:
		return "", false
	}
}

// buildTaskFromExecution reconstructs a Task from its persisted memory.Execution
// row before handing it to the runner. GH-3764: ExecutionID carries the exec's
// UUID (exec.ID) through Execute() so log/diagnostic/learning writes can join
// against executions.id — task.ID (the human-readable "GH-123" label) is kept
// as a separate field rather than replaced, since WS live-tail filters key on it.
//
// GH-5491: AcceptanceCriteria is re-extracted from exec.TaskDescription (the
// "GitHub Issue GH-N: title" header plus the full issue body). It is set once
// at dispatch in cmd/pilot/handlers.go but never persisted on the executions
// row, so without this the runner always saw an empty list and the
// acceptance-evidence gate and GH-920 prompt section never ran. No schema
// change: the headings survive inside the stored description.
func buildTaskFromExecution(exec *memory.Execution) *Task {
	return &Task{
		ID:            exec.TaskID,
		ExecutionID:   exec.ID,
		Title:         exec.TaskTitle,
		Description:   exec.TaskDescription,
		ProjectPath:   exec.ProjectPath,
		Branch:        exec.TaskBranch,
		BaseBranch:    exec.TaskBaseBranch,
		CreatePR:      exec.TaskCreatePR,
		Verbose:       exec.TaskVerbose,
		SourceAdapter: exec.TaskSourceAdapter,
		SourceIssueID: exec.TaskSourceIssueID,
		Labels:        exec.TaskLabels,
		IsCanary:      exec.IsCanary,

		inheritedHeadSHA:  exec.InheritedHead,
		ContinueBranchSHA: exec.ContinueBranchSHA, // GH-6233
		FromPR:            exec.FromPR,            // GH-6960
		FixFromSHA:        exec.FixFromSHA,        // GH-6960
		billingMode:       exec.BillingMode,       // GH-6016

		AcceptanceCriteria: acceptance.Extract(exec.TaskDescription),
	}
}

// truncateForLog truncates a string for log messages, removing newlines and adding ellipsis
func truncateForLog(s string, maxLen int) string {
	// Replace newlines with spaces
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.TrimSpace(s)
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen-3] + "..."
}

// terminalOutcomeText renders "<status>: <error>" for progress and audit text.
// GH-6042: a decline's persisted error already starts with declinedErrorPrefix
// (GH-6033), so the prefix is dropped to keep the text "declined: <reason>"
// rather than "declined: declined: <reason>".
func terminalOutcomeText(outcome FinishOutcome, limit int) string {
	errText := outcome.Error
	if outcome.Status == ExecStatusDeclined {
		errText = strings.TrimPrefix(errText, declinedErrorPrefix)
	}
	return fmt.Sprintf("%s: %s", outcome.Status, truncateForLog(errText, limit))
}

// terminalPhaseLabel maps a classified execution status to the human-readable
// progress phase shown in the dashboard. TASK-358.
func terminalPhaseLabel(status string) string {
	switch status {
	case "no_op":
		return "No-op"
	case "stalled":
		return "Stalled"
	case "declined":
		return "Declined"
	case "superseded":
		return "Superseded"
	case "needs_human":
		return "Needs Human"
	default:
		return "Failed"
	}
}
