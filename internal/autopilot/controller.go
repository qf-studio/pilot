package autopilot

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/qf-studio/pilot/internal/alerts"
	"github.com/qf-studio/pilot/internal/approval"
	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/executor/secretpatterns"
	"github.com/qf-studio/pilot/internal/ghbudget"
	"github.com/qf-studio/pilot/internal/logging"
	"github.com/qf-studio/pilot/internal/memory"
	"github.com/qf-studio/pilot/internal/retryladder"
	github "github.com/qf-studio/studio-sdk/sdk/integrations/github"
)

// alertSink is the minimal interface the controller needs to fire alerts.
// Satisfied by *alerts.Engine; kept as an interface so tests can inject a
// fake sink instead of standing up a real engine. GH-3927.
type alertSink interface {
	ProcessEvent(alerts.Event)
}

// adapterDegrader marks an adapter unhealthy with a reason in the daemon's
// adapter health registry (GH-6304). Satisfied by *adapterhealth.Registry.
type adapterDegrader interface {
	SetDegraded(name, message string)
	ClearDegraded(name string)
}

// githubAdapterName is the adapter health entry the autopilot degrades when the
// configured GitHub token cannot read CI.
const githubAdapterName = "github"

// IssueLabeler is the minimal GitHub client surface the controller needs for
// the pilot-* label lifecycle (TASK-441 Leg 6): applying and removing labels
// on issues/PRs. The pilot-* label vocabulary is a frozen cross-repo
// contract (internal/adapters/github/types.go:99-122 — console board sync
// depends on it) and the 08-03 incident class was label wiring breaking
// silently, so narrowing "what can touch labels" to these two methods turns
// that dependency into a compile-time fact instead of a grep across the
// full ~61-method client. Satisfied implicitly by *github.Client; no
// adapter changes required.
type IssueLabeler interface {
	AddLabels(ctx context.Context, owner, repo string, number int, labels []string) error
	RemoveLabel(ctx context.Context, owner, repo string, number int, label string) error
}

// approvalPersister is the subset of memory.Store used for approval persistence
// and execution-event audit-trail writes in the executions / execution_events
// tables. GH-3847: PR stage transitions are recorded here so the audit trail
// survives autopilot's own PR-state-row cleanup after merge (state_store.go
// deletes the row; execution_events is keyed off executions.id, not the PR
// state row, so it is unaffected).
type approvalPersister interface {
	SetApprovalRequestID(ctx context.Context, taskID, requestID string) error
	SetApprovalDecision(ctx context.Context, requestID, decision, by string) error
	GetLatestExecutionByTaskID(taskID, projectPath string) (*memory.Execution, error)
	// RecordExecutionEvent is the GH-4244 validate-first chokepoint
	// (memory.Store.RecordExecutionEvent): it confirms the executions row
	// exists before inserting, so a stale/unknown execution ID can never
	// surface as an execution_events foreign-key error.
	RecordExecutionEvent(executionID string, stage memory.Stage, detail string) error
	// HasExecutionEventStage backs the GH-4370 release-backfill sweep's
	// idempotency check: whether executionID already carries a given stage
	// (e.g. StageReleased), so a repeat pass never double-stamps the ladder.
	HasExecutionEventStage(executionID string, stage memory.Stage) (bool, error)
	// UpdateExecutionStatusIfNotTerminal is the CAS-guarded finalize
	// (memory.Store.UpdateExecutionStatusIfNotTerminal) used by the
	// StageFailed transition (GH-4620) to close out a non-terminal source
	// execution row without racing/overwriting a writer that already moved
	// it to a terminal status.
	UpdateExecutionStatusIfNotTerminal(id, status string, errorMsg ...string) (applied bool, err error)
	// ReclassifyCompletionAsFailed demotes a genuine "completed" execution
	// row (status='completed', no error, commit/PR deliverable present) to
	// "failed". GH-5067: unlike UpdateExecutionStatusIfNotTerminal above,
	// "completed" IS itself a terminal status, so the CAS-guarded finalize
	// never touches a row that reached "completed" merely by opening a PR
	// (HasCompletedExecution's definition doesn't require a merge). Without
	// this, a PR that later dies in autopilot (StageFailed) leaves that row
	// vouching for delivered work forever, and a label-clear retry silently
	// no-ops at the dispatch guard (HasCompletedExecution/HasTerminalCompletion
	// keep returning true). Used by recordExecutionEvent's StageFailed branch,
	// the single chokepoint every StageFailed transition passes through.
	ReclassifyCompletionAsFailed(taskID, projectPath, reason string) error
}

// projectBoardSyncer abstracts GitHub Projects V2 board status updates.
// *github.ProjectBoardSync implements this interface; tests substitute a mock.
type projectBoardSyncer interface {
	UpdateProjectItemStatus(ctx context.Context, issueNodeID string, statusName string) error
}

// iterationRe matches the iteration field in autopilot-meta comments.
var iterationRe = regexp.MustCompile(`<!-- autopilot-meta.*?iteration:(\d+).*?-->`)

// buildMergeCompletionComment creates a success comment to post on an issue
// after its associated PR is merged. This ensures the last comment on the issue
// is a success message rather than a stale failure comment from a prior attempt.
func buildMergeCompletionComment(prState *PRState) string {
	var sb strings.Builder
	sb.WriteString("✅ PR merged successfully!\n\n")
	sb.WriteString("| Metric | Value |\n")
	sb.WriteString("|--------|-------|\n")
	fmt.Fprintf(&sb, "| PR | #%d |\n", prState.PRNumber)
	fmt.Fprintf(&sb, "| Branch | `%s` |\n", prState.BranchName)
	if !prState.CreatedAt.IsZero() {
		duration := time.Since(prState.CreatedAt).Round(time.Second)
		fmt.Fprintf(&sb, "| Time to merge | %s |\n", duration)
	}
	return sb.String()
}

// parseAutopilotIteration extracts the CI fix iteration counter from an issue body.
// Returns 0 if no iteration metadata is found (i.e., the issue is not a fix issue).
//
// The last match wins (GH-6926): Pilot writes its footer at the end of the
// body, below text that a person or a reviewer wrote. An autopilot-meta
// comment inside that text must not reset the counter, else the iteration
// limit never fires.
func parseAutopilotIteration(body string) int {
	all := iterationRe.FindAllStringSubmatch(body, -1)
	if len(all) == 0 {
		return 0
	}
	n, _ := strconv.Atoi(all[len(all)-1][1])
	return n
}

// prFailureState tracks per-PR circuit breaker state.
// Each PR has independent failure tracking so one bad PR doesn't block others.
type prFailureState struct {
	FailureCount    int       // Number of consecutive failures for this PR
	LastFailureTime time.Time // When the last failure occurred (for timeout reset)
}

// Notifier sends autopilot notifications for PR lifecycle events.
type Notifier interface {
	// NotifyMerged sends notification when a PR is successfully merged.
	NotifyMerged(ctx context.Context, prState *PRState) error
	// NotifyCIFailed sends notification when CI checks fail.
	NotifyCIFailed(ctx context.Context, prState *PRState, failedChecks []string) error
	// NotifyApprovalRequired sends notification when a PR requires human approval.
	NotifyApprovalRequired(ctx context.Context, prState *PRState) error
	// NotifyFixIssueCreated sends notification when a fix issue is auto-created.
	NotifyFixIssueCreated(ctx context.Context, prState *PRState, issueNumber int) error
	// NotifyReleased sends notification when a release is created.
	NotifyReleased(ctx context.Context, prState *PRState, releaseURL string) error
}

// ReleaseNotifier extends Notifier with release notifications.
type ReleaseNotifier interface {
	Notifier
	// NotifyReleased sends notification when a release is created.
	NotifyReleased(ctx context.Context, prState *PRState, releaseURL string) error
}

// JiraDoneNotifier fires the merge-side "done" leg for a Jira-originated
// task: a completion comment carrying the PR URL, plus a request to
// transition the card to a done-category status. GH-4987: the start leg
// (GH-4718) already notifies Jira when a task begins; this is its
// counterpart at merge time. Implemented by the SDK's
// sdk/integrations/jira.Notifier (constructed in cmd/pilot/poller_jira.go
// and wired in via SetJiraDoneNotifier) — this narrow interface keeps
// studio-sdk out of internal/autopilot's import graph, mirroring
// executor/alerts.go's AlertEventProcessor seam.
type JiraDoneNotifier interface {
	// NotifyTaskCompleted posts a completion comment (with prURL) and
	// requests the done-category transition for issueKey.
	NotifyTaskCompleted(ctx context.Context, issueKey, prURL, summary string) error
}

// LinearDoneNotifier fires the merge-side "done" leg for a Linear-originated
// task (GH-5701): the issue moves to its completed-type workflow state.
// Implemented by cmd/pilot's linearDoneNotifier and wired in via
// SetLinearDoneNotifier; the narrow interface keeps studio-sdk out of
// internal/autopilot's import graph, like JiraDoneNotifier above.
type LinearDoneNotifier interface {
	// NotifyMerged moves the issue identified by issueIdentifier (e.g.
	// "QF-295", parsed from the pilot/LIN-QF-295 branch) to its done state.
	NotifyMerged(ctx context.Context, issueIdentifier, prURL string) error
}

// PlaneDoneNotifier fires the merge-side "done" leg for a Plane-originated
// task (GH-6751): the work item moves to its completed-group state when its
// PR merges. Implemented by cmd/pilot's planeDoneNotifier and wired in via
// SetPlaneDoneNotifier; the narrow interface keeps studio-sdk out of
// internal/autopilot's import graph, like LinearDoneNotifier above.
type PlaneDoneNotifier interface {
	// NotifyMerged moves the work item workItemID of the Plane project
	// projectID (both from SetPlaneLink) to its completed state and posts one
	// comment with prURL.
	NotifyMerged(ctx context.Context, projectID, workItemID, prURL string) error
}

// PlaneCloseNotifier fires the close-side leg for a Plane-originated task
// (GH-6779): when its PR closes with no merge, the work item is opened for a
// second run that a person starts. Implemented by cmd/pilot's
// planeCloseNotifier and wired in via SetPlaneCloseNotifier; like
// PlaneDoneNotifier, the narrow interface keeps studio-sdk out of
// internal/autopilot's import graph.
type PlaneCloseNotifier interface {
	// NotifyClosedWithoutMerge opens the work item workItemID of the Plane
	// project projectID (both from SetPlaneLink) for a second run and posts
	// one comment with prURL.
	NotifyClosedWithoutMerge(ctx context.Context, projectID, workItemID, prURL string) error
}

// TaskMonitor allows autopilot to update task display state.
// GH-1336: Sync monitor state when autopilot merges PR so dashboard shows correct status.
type TaskMonitor interface {
	Complete(taskID, prURL string)
	// Fail marks a task's dashboard card as a terminal failure. GH-4490
	// subtask 3: notifyExternalClose calls this the moment it observes a PR
	// closed without merging — by then the card is usually already
	// StatusCompleted (the execution that opened the PR ran Complete() when
	// it finished), which sits outside Monitor.ReconcileWithStore's
	// candidate set (Running/Queued/Pending only), so the periodic backstop
	// alone would never flip a "done" card to reflect discarded work.
	Fail(taskID, errorMsg string)
	// GetRunningTaskIDs returns the IDs of tasks the in-process Monitor currently
	// considers running or queued. TASK-399/GH-4209: the orphan-running sweep
	// excludes these before flipping any persisted 'running' row, so a
	// genuinely in-flight execution (the GH-4206 regression gate) is never
	// healed out from under itself.
	GetRunningTaskIDs() []string
}

// DispatcherLiveness reports which task IDs a live executor.Dispatcher's
// project workers are currently processing. GH-4412: TaskMonitor above is
// only wired when the daemon runs with --dashboard (see cmd/pilot/main.go's
// SetMonitor call sites), so in the common headless deployment
// (`pilot start --telegram --github`) the orphan-running sweep's monitor-based
// exclusion set was silently empty, leaving only the 10-minute
// execution_events heartbeat window to protect a genuinely running task — not
// reliably enough for a single long-running tool call/build. The Dispatcher
// (and its workers) is always constructed regardless of dashboard mode, so
// this interface gives the sweep an always-available "is a worker actually
// holding this task right now" signal to union with the monitor's set.
type DispatcherLiveness interface {
	GetRunningTaskIDs() []string
}

// LaneQueueStatus reports how many tasks are queued or actively running for
// a single project lane right now. GH-4454: DispatcherLiveness above only
// exposes task IDs across every project a Dispatcher drives, which cannot
// tell "this repo's lane is empty" from "this repo's lane's tasks just don't
// happen to be running this instant" — the lane-starvation reconciler needs
// a project-scoped count instead. Satisfied by *executor.Dispatcher.
type LaneQueueStatus interface {
	// QueuedOrRunningCount returns the number of tasks queued or being
	// processed for projectPath. Zero means the lane is currently idle.
	QueuedOrRunningCount(projectPath string) int
}

// EvalStore persists eval tasks extracted from merged PRs.
type EvalStore interface {
	SaveEvalTask(task *memory.EvalTask) error
	// UpdateExecutionStatusByTaskID is superseded by SelfHealExecutionAfterMerge
	// below (GH-2402) and has zero production callers as of the GH-4243
	// dead-API audit. Kept for interface/mock compatibility only — see
	// memory.Store.UpdateExecutionStatusByTaskID's doc comment.
	UpdateExecutionStatusByTaskID(taskID, projectPath, status string) error
	// SelfHealExecutionAfterMerge promotes failed rows to completed and
	// stamps the PR URL after a successful merge. projectPath scopes the update
	// to prevent cross-repo clobbering. GH-2402.
	SelfHealExecutionAfterMerge(taskID, projectPath, prURL string) error
	// GetExecutionStatusByTaskID returns the status of the most recent execution
	// row exactly matching taskID and projectPath (no substring fallback) — used
	// to verify a child sub-issue's ledger status before treating it as complete
	// for parent-close purposes. GH-3780.
	GetExecutionStatusByTaskID(taskID, projectPath string) (string, error)
	// ReclassifyCompletionAsFailed demotes a genuine completed execution row to
	// "failed" with reason, so a PR closed without merging can never leave a
	// "completed" row behind that HasCompletedExecution keeps trusting. GH-3818.
	ReclassifyCompletionAsFailed(taskID, projectPath, reason string) error
	// TerminateNonTerminalExecution flips the latest execution row to "failed"
	// with reason when it is still queued/pending/running, so a PR closed
	// externally can never leave a non-terminal row behind that resurrects as
	// a stuck running dashboard card on the next restart. GH-4499.
	TerminateNonTerminalExecution(taskID, projectPath, reason string) error
	// ReclassifyCompletionAsSuperseded is ReclassifyCompletionAsFailed's
	// sibling for a close notifyExternalClose can prove was deliberate
	// operator cleanup (issue closed not-planned, or already tagged
	// pilot-superseded) rather than a genuine failure. GH-4701.
	ReclassifyCompletionAsSuperseded(taskID, projectPath, reason string) error
	// TerminateNonTerminalExecutionAsSuperseded is TerminateNonTerminalExecution's
	// sibling for the same GH-4701 deliberate-close case.
	TerminateNonTerminalExecutionAsSuperseded(taskID, projectPath, reason string) error
	// SelfHealExecutionByPRURL is the pr_url-keyed fallback self-heal used when
	// a merged PR's issue number can't be resolved from branch or body markers
	// at all. TASK-399/GH-4209.
	SelfHealExecutionByPRURL(prURL string) error
	// FindOrphanedRunningExecutions returns status='running' rows whose task_id
	// is NOT in excludeTaskIDs (the live Monitor's running/queued set) —
	// candidates for the orphan-running sweep. TASK-399/GH-4209. Each row must
	// carry StartedAt and CreatedAt: the sweep takes the later of the row's
	// StartReference() and its newest event time, and leaves the row alone
	// while that time is younger than the heartbeat window. GH-7103.
	FindOrphanedRunningExecutions(excludeTaskIDs []string) ([]*memory.Execution, error)
	// ResolveOrphanedRunningExecution flips one orphan-running candidate to a
	// terminal status: 'completed' when prURL is non-empty (a merged PR was
	// found for this row), else 'failed'. Internally guarded by
	// status='running', so it is a no-op once the row has already
	// transitioned. TASK-399/GH-4209.
	ResolveOrphanedRunningExecution(id, prURL string) error
	// ListExecutionEvents returns executionID's execution_events timeline in
	// chronological order — used as the recent-heartbeat guard for the
	// orphan-running sweep (a fresh event means the execution is still
	// actively progressing even if the Monitor set missed it). TASK-399/GH-4209.
	ListExecutionEvents(executionID string) ([]*memory.Event, error)
	// ReclassifySupersededForRearm demotes a status='superseded' row to
	// 'failed' so HasTerminalCompletion stops treating it as terminal and the
	// ordinary retry-generation grant resumes. GH-5249 introduced this for
	// the poller re-arm probe (cmd/pilot/rearm_superseded.go); GH-5252 adds a
	// second caller — rearmDeadOwnerSource — since the durable-claim
	// fallback in reactToDeadFixIssue can re-arm a source whose latest
	// terminal evidence is a superseded row, not a pilot-failed label. The
	// underlying UPDATE is filtered on status='superseded', so calling this
	// when no such row exists is a safe no-op.
	ReclassifySupersededForRearm(taskID, projectPath, reason string) error
	// ReconcileFailedExecutionAfterMerge promotes the latest 'failed' row of
	// taskID/projectPath to 'completed' with prURL and reports whether a row
	// changed. GH-6276: only rows of that task, only the latest generation.
	ReconcileFailedExecutionAfterMerge(taskID, projectPath, prURL string) (bool, error)
	// CompleteHeldExecutionAfterMerge promotes the latest row of
	// taskID/projectPath from 'needs_human' to 'completed' with prURL and
	// reports whether a row changed. GH-6989: called only when the merged PR's
	// head branch is the task branch itself.
	CompleteHeldExecutionAfterMerge(taskID, projectPath, prURL string) (bool, error)
	// RecordMergeFromOtherBranch writes one merged_elsewhere event on the
	// latest row of taskID/projectPath and reports whether it wrote one. It
	// changes no row. GH-7305: called for a merged PR that is not of a Pilot
	// branch and closes the ticket.
	RecordMergeFromOtherBranch(taskID, projectPath, prURL string) (bool, error)
}

// ControllerOption is a functional option for Controller configuration.
type ControllerOption func(*Controller)

// WithLogger overrides the controller's logger, which otherwise defaults to
// slog.Default() captured at construction time. GH-4946: tests asserting on
// NewController's startup log output (e.g. "resolved release policy") used
// to mutate the process-global slog.SetDefault() around the constructor
// call — safe in isolation, but other autopilot components (metrics
// persister/alerter, feedback loop, deployer, ci-monitor) independently
// capture slog.Default() too and can log through it from background
// goroutines left running by earlier tests in the same package binary,
// racing on the test's private bytes.Buffer under CI's heavier scheduling
// load and producing an intermittent, code-unrelated failure (killed the
// unrelated PR#4943). Passing a logger via this option lets a test assert
// against a buffer no other goroutine can write to, without touching global
// state. Nil is a no-op (falls back to the slog.Default() capture).
func WithLogger(log *slog.Logger) ControllerOption {
	return func(c *Controller) {
		if log != nil {
			c.log = log.With("component", "autopilot")
		}
	}
}

// WithProjectBoardSync wires a GitHub Projects V2 board sync into the controller.
// doneStatus: merged PRs; failStatus: CI/exec failures; reviewStatus: PR created (In Progress → Review);
// inProgressStatus: reserved for future use (wired for symmetry, not yet emitted).
func WithProjectBoardSync(bs *github.ProjectBoardSync, doneStatus, failStatus, reviewStatus, inProgressStatus string) ControllerOption {
	return func(c *Controller) {
		c.boardSync = bs
		c.doneStatus = doneStatus
		c.failStatus = failStatus
		c.reviewStatus = reviewStatus
		c.inProgressStatus = inProgressStatus
	}
}

// WithProjectBoardSource wires a GitHub Projects V2 board as the poll-cycle
// audit source for reconcileUnsourcedBoardIssues (GH-4488). It does NOT
// affect dispatch — the studio-sdk poller already replaces label discovery
// with board sourcing internally when project_board.source_enabled is true
// (that logic lives in the vendored studio-sdk module, out of reach from
// this repo). What was missing is visibility: an open pilot-labeled issue
// that isn't sourced by the board (absent, or in the wrong status) was
// silently dropped with zero log lines, indistinguishable from a dead
// poller (GH-4488 evidence: pointer#136 sat undispatched 09:10Z-10:13Z).
// sourceStatus is the board column dispatch reads from (config's
// project_board.source_status, default "Todo") — an issue whose card is in
// any other column counts as unsourced for this audit, same as one with no
// card at all.
func WithProjectBoardSource(src *github.ProjectBoardSource, sourceStatus string) ControllerOption {
	return func(c *Controller) {
		c.boardSource = src
		c.boardSourceStatus = sourceStatus
	}
}

// WithMemoryStore wires an execution-level approval persister so that
// approval_request_id and approval_decision are written to the executions table.
func WithMemoryStore(s *memory.Store) ControllerOption {
	return func(c *Controller) {
		c.memoryStore = s
	}
}

// WithPilotLabel overrides the trigger label reconcileLaneStarvation searches
// open issues for (GH-4454). Empty (the zero value / unset) falls back to
// github.LabelPilot ("pilot") in NewController — pass this only when
// adapters.github.pilot_label deviates from the default, mirroring
// poller_github.go's own ghCfg.PilotLabel resolution.
func WithPilotLabel(label string) ControllerOption {
	return func(c *Controller) {
		c.pilotLabel = label
	}
}

// WithProjectPath sets the filesystem project path used to scope execution
// self-heal (SelfHealExecutionAfterMerge) to this project's rows. It MUST match
// the value the executor stored in executions.project_path — an absolute fs path
// (e.g. /Users/me/proj), NOT owner/repo. Empty falls back to task_id-only match.
// TASK-352.
func WithProjectPath(path string) ControllerOption {
	return func(c *Controller) {
		c.projectPath = path
	}
}

// WithProjectBaseBranch sets the project's configured base branch
// (ProjectConfig.ResolveBaseBranch: branch_from, else default_branch). Post-merge
// CI and base-branch guards consult it after environments.<env>.branch and before
// the literal "main" fallback (GH-5695). Empty is a no-op.
func WithProjectBaseBranch(branch string) ControllerOption {
	return func(c *Controller) {
		c.projectBaseBranch = branch
	}
}

// WithStepLogClient wires the in-tree GitHub client (internal/adapters/github)
// CIMonitor uses to resolve a failed check run down to its actual failing
// step via the jobs API + check-run annotations (GH-4460). The studio-sdk
// client passed as ghClient does not yet expose those APIs, so this is a
// second, narrower client sharing the same token. Optional: without it,
// CI-failure excerpts fall back to whole-job-log tails instead of the
// specific failing step.
func WithStepLogClient(c2 StepLogClient) ControllerOption {
	return func(c *Controller) {
		c.stepLogClient = c2
	}
}

// WithReleaseOverride wires a per-project release config overlay (GH-3930)
// for this controller's repo. Nil is a no-op. NewController applies the
// overlay (ProjectReleaseConfig.Apply) against the resolved global/env
// ReleaseConfig before constructing the releaser, so options must be applied
// before that point — see the options loop at the top of NewController. GH-3926.
func WithReleaseOverride(o *ProjectReleaseConfig) ControllerOption {
	return func(c *Controller) {
		c.projectRelease = o
	}
}

// WithReleaseNotOptedIn marks this controller's repo as NOT opted into
// release automation via a project-level `release:` block (GH-4001).
// Release automation for projects-loop controllers is per-project opt-in: a
// repo with no `release:` block must never inherit the global/env cascade
// (a forgotten repo silently tagging releases has caused two incidents —
// studio-sdk 2026-07-06, Navigator 2026-07-07 near-miss). This forces the
// resolved release config to disabled regardless of global/env settings,
// and tags the "resolved release policy" startup log with
// source=project-not-opted-in so the posture is loud and greppable rather
// than silently inherited. Do not combine with WithReleaseOverride on the
// same controller — whichever option runs last wins.
func WithReleaseNotOptedIn() ControllerOption {
	return func(c *Controller) {
		disabled := false
		c.projectRelease = &ProjectReleaseConfig{Enabled: &disabled}
		c.releaseNotOptedIn = true
	}
}

// WithCIChecksOverride wires a per-project CI-checks / required-checks
// overlay (GH-4478) for this controller's repo. Nil is a no-op. Without
// this, every controller's CIMonitor is built from the single global
// Config.RequiredChecks / Config.CIChecks — fine for the default repo
// (adapters.github.repo), which that config is tuned for, but silently
// wrong for any other project whose check-run names differ (see
// ProjectCIChecksOverride doc for the qf-studio/pointer#108 repro). Must be
// applied before NewController constructs c.ciMonitor — see the options
// loop at the top of NewController.
func WithCIChecksOverride(o *ProjectCIChecksOverride) ControllerOption {
	return func(c *Controller) {
		c.projectCIChecks = o
	}
}

// WithApprovalOverride wires a per-project require_approval / approval_source
// overlay (GH-4774) for this controller's repo. Nil is a no-op. Unlike
// WithReleaseOverride/WithCIChecksOverride, the resolved values this overlay
// feeds are consulted on EVERY tick (handleCIPassed's RequireApproval check,
// submitAsyncApprovalRequest's PreferredChannel), not just once at
// construction — NewController resolves the overlay once into
// c.resolvedRequireApproval/c.resolvedApprovalSource so every later read is a
// cheap field access rather than re-resolving cfg on the hot path. Must be
// applied before NewController computes those fields — see the options loop
// at the top of NewController.
func WithApprovalOverride(o *ProjectApprovalOverride) ControllerOption {
	return func(c *Controller) {
		c.projectApproval = o
	}
}

// WithRateBudget wires the shared, process-wide GitHub rate-limit budget
// tracker (GH-4391). All controllers in a multi-repo daemon share ONE
// tracker — GitHub's primary rate limit is pooled per authenticated user
// across every repo/client, not per-controller — so callers should
// construct a single *ghbudget.Tracker in main.go and pass it to every
// NewController call. Nil (the default) disables floor gating entirely:
// ScanRecentlyMergedPRsWithWindow and reconcileOrphanPRs always proceed,
// matching pre-GH-4391 behavior.
func WithRateBudget(b *ghbudget.Tracker) ControllerOption {
	return func(c *Controller) {
		c.rateBudget = b
	}
}

// WithPlatformBreaker wires the shared, process-wide platform-outage
// correlation breaker (GH-4791, TASK-458 part 1). All controllers in a
// multi-repo daemon share ONE breaker — an outage correlated across
// unrelated PRs is not scoped to a single repo, so callers should construct
// a single *PlatformBreaker in main.go (only when
// autopilot.Config.PlatformBreaker.Enabled) and pass it to every
// NewController call, mirroring WithRateBudget. Nil (the default) disables
// the breaker entirely: handleCIFailed's suppression check is a no-op via
// PlatformBreaker.Observe's nil-safe receiver, matching pre-GH-4791
// behavior byte-for-byte.
func WithPlatformBreaker(b *PlatformBreaker) ControllerOption {
	return func(c *Controller) {
		c.platformBreaker = b
	}
}

// Controller orchestrates the autopilot loop for PR processing.
// It manages the state machine: PR created → CI check → merge → post-merge CI → feedback loop.
type Controller struct {
	config              *Config
	ghClient            *github.Client
	branchSweepClient   BranchSweepClient // GH-5770: optional, see WithBranchSweepClient
	branchSweepRunning  atomic.Bool       // GH-5770: drops an overlapping stale-branch sweep
	labeler             IssueLabeler      // TASK-441 L6: narrow label-lifecycle seam over ghClient (AddLabels/RemoveLabel only)
	approvalMgr         *approval.Manager
	ciMonitor           *CIMonitor
	ciFailureClassifier *ciFailureClassifier // TASK-507: nil = regex only (default)
	autoMerger          *AutoMerger
	feedbackLoop        *FeedbackLoop
	releaser            *Releaser
	deployer            *Deployer
	notifier            Notifier
	jiraDoneNotifier    JiraDoneNotifier   // GH-4987: merge-side done leg for JIRA-* tasks (optional, nil = no Jira notify)
	linearDoneNotifier  LinearDoneNotifier // GH-5701: merge-side done leg for LIN-* tasks (optional, nil = no Linear notify)
	planeDoneNotifier   PlaneDoneNotifier  // GH-6751: merge-side done leg for Plane work items (optional, nil = no Plane notify)
	planeCloseNotifier  PlaneCloseNotifier // GH-6779: close-side leg for Plane work items (optional, nil = no Plane notify)
	monitor             TaskMonitor        // GH-1336: sync dashboard state on merge
	dispatcherLive      DispatcherLiveness // GH-4412: always-on live-worker signal (unlike monitor, dashboard-only)
	laneQueueStatus     LaneQueueStatus    // GH-4454: project-scoped queued/running count for lane-starvation detection
	boardSync           projectBoardSyncer
	doneStatus          string
	failStatus          string
	reviewStatus        string // GH-3260: board column for PR-created (In Progress → Review)
	inProgressStatus    string // GH-3260: reserved for symmetry; not yet emitted

	// GH-5861: post-merge reviewer (nil = off), its own daily budget, an
	// optional merged-diff override for tests, and the WaitGroup tracking
	// in-flight review goroutines.
	postMergeReviewer     PostMergeReviewer
	postMergeReviewBudget *postMergeReviewBudget
	postMergeMinors       *postMergeReviewBudget // GH-6007: minors-issue budget, one per controller
	postMergeDiff         func(ctx context.Context, mergeSHA string) (string, error)
	postMergeReviewWG     sync.WaitGroup
	postMergeMemoriesOff  bool // true when executor.memory_injection is off

	// boardSource is the GH-4488 poll-cycle audit source: when non-nil (wired
	// via WithProjectBoardSource, only when project_board.source_enabled is
	// true), reconcileUnsourcedBoardIssues cross-checks open pilot-labeled
	// issues against FindIssuesFromProject(boardSourceStatus) to catch
	// labeled work the board-sourced poller is silently ignoring. Nil =
	// board sourcing disabled for this repo, audit is a no-op.
	boardSource       *github.ProjectBoardSource
	boardSourceStatus string
	log               *slog.Logger

	// State tracking
	activePRs map[int]*PRState
	mu        sync.RWMutex

	// Merge-metric idempotency: tracks PR numbers we've already recorded
	// merge-success metrics for, so handleMerging + ScanRecentlyMergedPRs
	// can both call recordMergeSuccess without double-counting.
	recordedMerges map[int]bool

	// Persistent state store (optional, nil = in-memory only)
	stateStore *StateStore

	// Learning loop for capturing review feedback (optional, nil = learning disabled)
	learningLoop *memory.LearningLoop

	// Eval store for capturing eval tasks from merged PRs (optional, nil = eval disabled)
	evalStore EvalStore

	// Execution-level approval persistence (optional, nil = audit trail disabled)
	memoryStore approvalPersister

	// GH-5494: PR review-verdict collection state (see review_ledger.go).
	reviews reviewCollectorState

	// Per-PR circuit breaker: each PR has independent failure tracking.
	// A failure on one PR does not block other PRs.
	prFailures map[int]*prFailureState

	// Deadlock detection (GH-849): track last time any PR made progress.
	// If no state transitions occur for 1h, fire a deadlock alert.
	lastProgressAt    time.Time
	deadlockAlertSent bool

	// GH-5541: per-PR stage handlers currently running inside the tick. An
	// entry marked abandoned outlived the per-stage deadline: the loop skips
	// that PR until the handler returns (ProcessPR holds pr.mu for its whole
	// body, so a second pass would block the loop on that mutex — the exact
	// stall the deadline exists to prevent), and GetActivePRs serves the
	// entry's pre-handler snapshot instead of locking pr.mu. Guarded by c.mu.
	stageInflight map[int]*stageRun

	// processPRFn overrides ProcessPR inside the active-PR loop. Test seam
	// only (GH-5541): lets a test inject a stage handler that blocks.
	processPRFn func(ctx context.Context, prNumber int, ghPR *github.PullRequest) error

	// Release summary generator (optional, nil = no LLM enrichment)
	releaseSummary *ReleaseSummaryGenerator

	// Metrics
	metrics *Metrics

	// Owner and repo for GitHub operations
	owner string
	repo  string

	// borrowedBranchLookup is the optional in-process registry
	// (*executor.Runner, wired via SetBorrowedBranchLookup) reconcileOrphanPRs
	// consults to find a fix issue driving a borrowed origin branch when the
	// durable-but-differently-keyed HasSpawnedFixForPR claim doesn't match —
	// GH-5421. Nil means the reconciler falls back to pre-GH-5421 behavior.
	borrowedBranchLookup BorrowedBranchLookup

	// projectPath is the absolute filesystem path the executor stored in
	// executions.project_path. Used to scope self-heal to this project's rows.
	// Empty = match by task_id only (single-repo / tests). TASK-352.
	projectPath string

	// projectBaseBranch is the project's branch_from / default_branch (GH-5695);
	// branchOnce makes resolveMainBranchName log which source won only once.
	projectBaseBranch string
	branchOnce        sync.Once

	// projectRelease is the per-project release config overlay (GH-3930),
	// wired via WithReleaseOverride. Nil = no project-level override. Applied
	// once during NewController — see resolvedReleaseCfg. GH-3926.
	projectRelease *ProjectReleaseConfig

	// releaseNotOptedIn is true when projectRelease was synthesized by
	// WithReleaseNotOptedIn rather than a real per-project `release:` block
	// (GH-4001). Only affects the "resolved release policy" log source tag —
	// resolvedReleaseCfg is already forced disabled either way.
	releaseNotOptedIn bool

	// projectCIChecks is the per-project CI-checks / required-checks overlay
	// (GH-4478), wired via WithCIChecksOverride. Nil = no project-level
	// override — this controller's CIMonitor is built from the global
	// Config.RequiredChecks / Config.CIChecks, same as before this option
	// existed. Applied once during NewController, before c.ciMonitor is built.
	projectCIChecks *ProjectCIChecksOverride

	// projectApproval is the per-project require_approval / approval_source
	// overlay (GH-4774), wired via WithApprovalOverride. Nil = no
	// project-level override. Applied once during NewController into
	// resolvedRequireApproval/resolvedApprovalSource below — kept only for
	// escalation-reason attribution (requireApprovalReason).
	projectApproval *ProjectApprovalOverride

	// resolvedRequireApproval and resolvedApprovalSource are the effective
	// require_approval / approval_source values for this controller's repo:
	// projectApproval (if set) overlaid on top of the resolved env/global
	// Config values (GH-4774). Computed once in NewController and read on
	// every tick by handleCIPassed and submitAsyncApprovalRequest, mirroring
	// the resolvedReleaseCfg idiom — unlike CIChecks (consumed once at
	// CIMonitor construction), approval gating is read per-tick, so these
	// must be cached fields rather than re-derived from c.config each time.
	resolvedRequireApproval bool
	resolvedApprovalSource  ApprovalSource
	// resolvedApprovers is the per-project approver override (GH-5753); nil
	// inherits the stage config's list in Manager.SubmitApprovalRequest.
	resolvedApprovers []string

	// resolvedReleaseCfg is the effective release config computed once in
	// NewController: env-scoped config wins over global, then projectRelease
	// (if any) is overlaid on top. resolvedRelease() returns this directly —
	// it is NOT recomputed per call, so it reflects exactly what c.releaser
	// was constructed with. Nil = releasing is not configured at any level. GH-3926.
	resolvedReleaseCfg *ReleaseConfig

	// GH-3271: called after a PR merges and pilot-done is applied so pollers
	// can immediately re-mark the issue as processed, closing the merge→done
	// race window before label propagation catches up.
	onIssueDone func(issueNumber int)

	// alertsEngine is the alert sink wired via SetAlertsEngine (optional, nil =
	// alerting disabled for this controller). Consumed by post-tag release
	// verification (GH-3927). GH-3954: every controller must receive this via
	// main.go, not just the default one.
	alertsEngine alertSink

	// adapterHealth receives the github adapter's degraded mark while the token
	// cannot read CI (GH-6304). Optional; nil = not reported. ciUnreadable is
	// true while this controller holds that mark, so a successful read clears
	// only a mark it set.
	adapterHealth adapterDegrader
	ciUnreadable  atomic.Bool

	// alertedMissingReleases deduplicates release_missing alerts per
	// "owner/repo@tag", guarded by mu. Needed because the alerts engine keeps
	// the release_missing cooldown under the rule name alone (shouldFire ->
	// cooldownKey; only lane_starvation adds the project, GH-6391), not by
	// source — without this map a second repo/tag breaking inside the same
	// cooldown window would be silently swallowed. Both afterTagCreated
	// (goroutine path) and the ScanRecentlyMergedPRs backstop share it, since a
	// hot-upgrade restart can kill the former mid-flight and let the scanner
	// catch the same tag. GH-3927.
	alertedMissingReleases map[string]bool

	// alertedStaleScopes deduplicates scope_stale alerts per scope key
	// ("epic:<N>" / "label:<name>"), guarded by mu — same rationale as
	// alertedMissingReleases (GH-3991).
	alertedStaleScopes map[string]bool

	// scopeDeferLogAt records, per scope key, the last time
	// tryStartScopeRelease logged one of its "deferring scope release" INFO
	// lines, guarded by mu. A scope stuck deferring (member PR mid-pipeline,
	// anchor PR already tracked, fresh persisted releasing row) logs on every
	// epicParentTicker tick — for a scope parked mid-flight for an extended
	// period that floods the log with an identical line every ~30s. Throttled
	// to at most once per scopeDeferLogThrottle per scope (GH-4643).
	scopeDeferLogAt map[string]time.Time

	// pilotLabel is the trigger label reconcileLaneStarvation searches open
	// issues for (default github.LabelPilot = "pilot", overridable via
	// WithPilotLabel to match a non-default adapters.github.pilot_label).
	// GH-4454.
	pilotLabel string

	// stepLogClient is the optional in-tree GitHub client CIMonitor uses to
	// resolve a failed check run down to its actual failing step via the
	// jobs API + check-run annotations (GH-4460). Wired into c.ciMonitor
	// after construction (see WithStepLogClient); nil means
	// GetFailedCheckExcerpts falls back to whole-job-log tails.
	stepLogClient StepLogClient

	// laneStarvationStreak counts consecutive reconcileLaneStarvation poll
	// cycles this lane has had open (non-blocked) pilot-labeled issues with
	// zero queued/running executions, guarded by mu. Reset to 0 the moment
	// either condition clears. GH-4454.
	laneStarvationStreak int

	// alertedPersistFailures deduplicates pr_persist_failed alerts per PR
	// number, guarded by mu — same rationale as alertedMissingReleases: a
	// wedged PR retries every tick, and without this map the alerts engine's
	// per-rule cooldown would still let through a repeat every cooldown
	// window instead of firing exactly once per PR (GH-4053).
	alertedPersistFailures map[int]bool

	// persistFailedPRs records, per PR number, when persistPRState evicted the
	// PR after persistFailureEvictThreshold consecutive SavePRState failures.
	// Guarded by mu. reconcileOrphanPRs and restorePilotPRs consult this to
	// skip re-adopting a PR whose state store row cannot be saved, within
	// persistFailureReadoptCooldown — otherwise the 60s reconciler sweep would
	// immediately re-adopt the still-open PR and repeat the identical
	// adopt-fail-evict cycle forever (GH-4053).
	persistFailedPRs map[int]time.Time

	// closedOriginSkip memoizes reconcileOrphanPRs's decision to skip
	// registering an orphan PR under a closed origin issue, keyed by PR
	// number. Guarded by mu. Without this, a stale untracked PR (branch
	// origin issue closed, no fix-issue record found) triggers a fresh
	// GetIssue call and a Warn log on every 60s reconciler tick until the PR
	// itself closes — roughly 1,440 API calls and log lines per day for one
	// wedged PR (GH-5425, PR #5423 follow-up). Entries are removed the
	// instant the PR leaves the untracked set — becomes tracked (a later
	// borrowed-branch registration succeeds) or closes (no longer present in
	// the open-PR list reconcileOrphanPRs fetches each tick) — so a later
	// legitimate registration is never blocked by a stale memo, and the map
	// never grows past the current count of open pilot/ PRs.
	closedOriginSkip map[int]closedOriginSkipRecord
	// reconcileTick counts reconcileOrphanPRs invocations, guarded by mu.
	// GH-5430: gates closedOriginRecheckCadence — see that constant's doc for
	// why closedOriginSkip memos need periodic revalidation against GitHub's
	// current issue state, not just pruning against the open-PR list.
	reconcileTick uint64

	// alertedApprovalFailures deduplicates approval-submit-failure alerts and
	// PR-comment fallbacks per PR number, guarded by mu — same rationale as
	// alertedPersistFailures: handleAwaitApproval retries submitAsyncApprovalRequest
	// every tick while a PR sits in StageAwaitApproval, and without this map a
	// misrouted/unreachable approval channel would either alert every tick or,
	// once the per-PR circuit breaker opens, never alert at all (GH-4380).
	alertedApprovalFailures map[int]bool

	// alertedApprovalMisconfigs deduplicates approval_misconfig config_error
	// alerts per "PRNumber:reason", guarded by mu. The Parked flag (GH-4596)
	// cuts off steady-state ticks, but a fresh PRState (re-registration after
	// manual intervention) starts a new cycle with Parked=false — without this
	// map every such cycle would re-fire the same misconfig alert. Keyed on
	// reason (not just PR) so a different gate firing on a later cycle for the
	// same PR still alerts on its own (GH-4597).
	alertedApprovalMisconfigs map[string]bool

	// alertedBaseMismatches deduplicates the base-branch-mismatch escalation
	// alert (GH-4872) per "PRNumber:targetBranch", guarded by mu. Covers both
	// parkForBaseMismatch (held pre-merge) and the post-merge discovery sites
	// (isPilotPR scanner path, checkExternalMergeOrClose) so a PR stuck on the
	// wrong base doesn't re-alert every poll tick while it stays unresolved.
	alertedBaseMismatches map[string]bool

	// alertedStackedSupersets deduplicates the stacked-superset escalation
	// alert (GH-5027/GH-5031) per "PRNumber:stackedOnPRNumber", guarded by
	// mu. parkForStackedSuperset fires this the first time a PR is held for
	// being built stacked on another still-open PR's unmerged head, mirroring
	// alertedBaseMismatches so a parked PR doesn't re-alert every poll tick.
	alertedStackedSupersets map[string]bool

	// alertedBranchDeleteHolds deduplicates the branch-delete-held escalation
	// alert (GH-4872) per branch name, guarded by mu — safeDeleteBranch is
	// called from four independent cleanup sites and a long-lived stacked
	// branch could be re-offered for deletion by more than one of them before
	// the stack is resolved.
	alertedBranchDeleteHolds map[string]bool

	// alertedUnresolvableBase deduplicates the base-unresolvable escalation
	// alert (GH-4909, GH-4872 fast-follow item 3) per PR number, guarded by
	// mu. handleMerging holds a PR with an empty TargetBranch whose re-read
	// GetPullRequest call fails (or returns an empty Base.Ref) with only a
	// per-tick Warn log — this map makes that soft-wedge visible to a human
	// exactly once instead of requiring someone to notice it in daemon logs.
	alertedUnresolvableBase map[int]bool

	// warnedUnsourcedIssues deduplicates the "labeled issue not board-sourced"
	// WARN reconcileUnsourcedBoardIssues emits, per issue number, guarded by
	// mu — logged once per poll-session (not every tick) while the issue
	// stays unsourced, and cleared the moment the issue is no longer open,
	// no longer labeled, or becomes sourced, so a later recurrence (or a
	// different issue) warns again instead of going permanently silent
	// (GH-4488).
	warnedUnsourcedIssues map[int]bool

	// alertedBoardSyncScope dedupes the board_sync_scope_error alert
	// (GH-4488) so a persistent INSUFFICIENT_SCOPES / auth-class failure on
	// UpdateProjectItemStatus fires exactly once per controller boot instead
	// of once per stale-card WARN — every board sync call site retries every
	// tick a PR sits in that stage, and without this guard the alerts
	// engine's per-rule cooldown would still let a repeat through every
	// cooldown window. Guarded by mu.
	alertedBoardSyncScope bool

	// alertedBillingRefusal dedupes the ci_billing_refusal alert (GH-4591) so
	// a GitHub Actions org-billing outage fires exactly one alert per outage
	// window instead of once per PR whose CI failed during it — an outage
	// can span many PRs' failed CI runs in the same poll tick. Guarded by mu.
	// Reset to false by resetBillingRefusalAlert the next time CI passes for
	// this repo (the signal Actions is running jobs again), so a later,
	// distinct outage still alerts.
	alertedBillingRefusal bool

	// epicVeto tracks, per epic parent issue number, how many consecutive
	// reconcile passes have failed the SAME close-veto (same blocking child +
	// same reason), guarded by mu. Lets reconcileEpicParent tell "still
	// converging" (veto changes or clears) apart from "permanently stuck"
	// (identical veto, epicCloseVetoBreakerThreshold times running) and break
	// the re-dispatch loop instead of burning tokens forever (GH-4006).
	// In-memory only: a daemon restart resets the streak, which only delays
	// (never skips) the eventual escalation.
	epicVeto map[int]*epicCloseVetoTracking

	// epicResolvedParents marks epic parent issue numbers reconcileEpicParent
	// has already driven to a terminal state (closed, veto cleared, stale
	// pilot-needs-clarification label confirmed removed or already absent),
	// guarded by mu. reconcileEpicParents consults this to drop such parents
	// from the candidate set on every later tick (GH-4179): without it, a
	// closed parent whose label was already gone kept re-hitting RemoveLabel
	// every poll tick forever, each call 404ing since there was nothing left
	// to remove. In-memory only: a daemon restart re-derives it on the next
	// pass at the cost of one redundant GetIssue+RemoveLabel per parent.
	epicResolvedParents map[int]bool

	// cachedBotLogin holds the authenticated GitHub login for the Pilot token.
	// Set by SetBotLogin from the config, or populated lazily by getBotLogin;
	// protected by mu. GH-3417.
	cachedBotLogin string

	// rateLimitedUntil holds off processAllPRs/reconcileOrphanPRs/ScanRecentlyMergedPRs
	// after a GitHub primary-rate-limit response, instead of re-hitting the API on every
	// PR on every tick until quota resets. Protected by mu. GH-3784: a sustained rate-limit
	// window with no backoff left green, approved PRs unmerged for over an hour because
	// every tick burned through the exhausted quota re-fetching every tracked PR.
	rateLimitedUntil time.Time

	// rateBudget is the shared, process-wide GitHub rate-limit budget
	// tracker wired via WithRateBudget (GH-4391). Nil = floor gating
	// disabled (background scans always proceed, matching pre-GH-4391
	// behavior). ScanRecentlyMergedPRsWithWindow and reconcileOrphanPRs
	// consult rateBudget.Allow(ghbudget.PriorityBackground) before doing any
	// work; ghbudget.Tracker.Allow is nil-safe so no separate nil check is
	// needed at call sites.
	rateBudget *ghbudget.Tracker

	// budgetFloorSkipped dedupes the "skipping background scan, budget floor
	// engaged" WARN and RecordRateLimitFloorEngaged metric per controller,
	// guarded by mu — same rationale as alertedBoardSyncScope: both
	// ScanRecentlyMergedPRsWithWindow and reconcileOrphanPRs re-check the
	// floor every tick while it stays engaged, and without this latch the
	// metric would increment (and, absent ghbudget.Tracker's own dedup, the
	// log would spam) once per skipped call instead of once per episode.
	// Cleared the moment a gated call observes the floor has cleared.
	budgetFloorSkipped bool

	// platformBreaker is the shared, process-wide cross-PR platform-outage
	// correlation breaker wired via WithPlatformBreaker (GH-4791). Nil =
	// disabled (handleCIFailed's suppression check is a no-op, matching
	// pre-GH-4791 behavior); PlatformBreaker.Observe is nil-safe so no
	// separate nil check is needed at call sites.
	platformBreaker *PlatformBreaker

	// admissionPauser is the shared executor.Dispatcher wired via
	// SetAdmissionPauser (GH-4792, TASK-458 part 2), narrowed to the
	// AdmissionPauser interface to avoid internal/autopilot importing
	// internal/executor. Nil (the default, and every existing test that
	// doesn't call SetAdmissionPauser) skips admission pause/resume entirely
	// — alertPlatformBreakerTransition's nil check makes this byte-identical
	// to part-1 behavior when unset.
	admissionPauser AdmissionPauser

	// releaseBackfillMu guards releaseBackfillRows below.
	releaseBackfillMu sync.Mutex
	// releaseBackfillRows is reconcileReleaseBackfill's (GH-4919) per-row
	// backoff and consecutive-failure bookkeeping, keyed by
	// "owner/repo#pr". Deliberately in-memory only, not persisted: the fix
	// shape only requires the permanent-failure classification (see
	// PRState.ReleaseBackfillAbandoned) to survive a restart — losing an
	// in-progress backoff on restart just means one immediate retry, not a
	// budget blowout.
	releaseBackfillRows map[string]*releaseBackfillRowState
	// releaseBackfillClock overrides time.Now() for reconcileReleaseBackfill
	// when set — nil in production, used by tests to simulate backoff and
	// the abandon threshold's wall-clock window without real sleeps.
	releaseBackfillClock func() time.Time
	// ciPollClock overrides time.Now() for the waiting-CI check and the
	// CI-poll API outage hold (GH-6056) when set — nil in production, used by
	// tests to walk the backoff, the budget and the CI-timeout correction
	// without real sleeps.
	ciPollClock func() time.Time
	// releaseBackfillCursor is where the next reconcileReleaseBackfill pass
	// resumes in its due-row list, so the per-pass row cap rotates through all
	// rows instead of re-touching the first few forever (GH-5657). Guarded by
	// releaseBackfillMu.
	releaseBackfillCursor int
	// releaseBackfillTagLists keeps each repo's last successful tag listing
	// ("owner/repo") across passes for releaseBackfillTagTTL (GH-5665). Guarded
	// by releaseBackfillMu.
	releaseBackfillTagLists map[string]releaseBackfillCachedTags

	// epicParentMu guards the epic-parent pass state below (GH-5657).
	epicParentMu sync.Mutex
	// epicParentInflight is true while a runEpicParentPass is executing; a new
	// tick skips its pass instead of piling a second one up behind it.
	epicParentInflight bool
	// epicParentStepsFn overrides the reconciler list. Test seam only (GH-5657):
	// nil in production.
	epicParentStepsFn func() []epicParentStep
}

// epicParentStep is one named reconciler of the epic-parent pass (GH-5657).
type epicParentStep struct {
	name string
	run  func(ctx context.Context)
}

// AdmissionPauser is the narrow seam Controller uses to pause/resume new-work
// admission the moment the platform-outage breaker opens/closes (GH-4792).
// Implemented by *executor.Dispatcher's PauseAdmissionFor/ResumeAdmissionFor;
// declared here (not imported from internal/executor) since executor already
// depends on autopilot for PR staging — importing back would cycle.
//
// The results (GH-7112) report a new owner and a held owner; the controller
// does not use them.
type AdmissionPauser interface {
	PauseAdmissionFor(owner string) bool
	ResumeAdmissionFor(owner string) bool
}

// PlatformBreakerAdmissionPauseOwner is the Dispatcher.PauseAdmissionFor /
// ResumeAdmissionFor owner key used for the platform-outage breaker (GH-4792)
// — distinct from the GH-4683 self-upgrade drain's own owner key so one
// owner's resume never undoes the other's still-active pause. See
// Dispatcher.admissionPauseOwners in internal/executor/dispatcher.go.
const PlatformBreakerAdmissionPauseOwner = "platform-breaker"

// SetAdmissionPauser wires the shared Dispatcher into the controller so the
// platform-outage breaker can pause/resume new-work admission the instant it
// opens/closes (GH-4792), rather than waiting for the periodic breaker
// monitor's next tick. Mirrors SetAlertsEngine's post-construction wiring
// shape — main.go constructs the Dispatcher and every autopilot.Controller
// independently, so this can't be a constructor argument.
func (c *Controller) SetAdmissionPauser(p AdmissionPauser) {
	c.admissionPauser = p
}

// NewController creates an autopilot controller with all required components.
func NewController(cfg *Config, ghClient *github.Client, approvalMgr *approval.Manager, owner, repo string, opts ...ControllerOption) *Controller {
	c := &Controller{
		config:                  cfg,
		ghClient:                ghClient,
		labeler:                 ghClient,
		approvalMgr:             approvalMgr,
		owner:                   owner,
		repo:                    repo,
		activePRs:               make(map[int]*PRState),
		recordedMerges:          make(map[int]bool),
		prFailures:              make(map[int]*prFailureState),
		lastProgressAt:          time.Now(), // Initialize to now to avoid false alarm on startup
		metrics:                 NewMetrics(),
		log:                     slog.Default().With("component", "autopilot"),
		alertedMissingReleases:  make(map[string]bool),
		alertedStaleScopes:      make(map[string]bool),
		scopeDeferLogAt:         make(map[string]time.Time),
		alertedPersistFailures:  make(map[int]bool),
		persistFailedPRs:        make(map[int]time.Time),
		closedOriginSkip:        make(map[int]closedOriginSkipRecord),
		alertedApprovalFailures: make(map[int]bool),
		epicVeto:                make(map[int]*epicCloseVetoTracking),
		epicResolvedParents:     make(map[int]bool),
		warnedUnsourcedIssues:   make(map[int]bool),
	}
	c.reviews.pollInterval = defaultReviewPollInterval

	// Options must apply before the releaser is constructed below: the
	// per-project release overlay (WithReleaseOverride) needs c.projectRelease
	// set so the resolved+overlaid config below reflects it, rather than the
	// options loop overwriting c.projectRelease after the releaser already
	// picked up the un-overlaid config (GH-3926). Every other option (board
	// sync, project path, memory store, ...) only sets plain fields, so
	// running them first is safe.
	for _, opt := range opts {
		opt(c)
	}

	// GH-4454: default the lane-starvation trigger label to the SDK's own
	// "pilot" constant when WithPilotLabel was never applied, matching
	// poller_github.go's ghCfg.PilotLabel fallback.
	if c.pilotLabel == "" {
		c.pilotLabel = github.LabelPilot
	}

	// GH-4774: resolve the effective require_approval / approval_source once
	// here — env/global wins by default, then the per-project overlay (if
	// any) is applied on top. Read on every tick via c.resolvedRequireApproval
	// / c.resolvedApprovalSource rather than re-deriving from cfg, so a
	// restart-time config swap on the shared *Config object (cfg is the same
	// pointer every controller in cmd/pilot/main.go is constructed with)
	// cannot retroactively change what an already-running controller resolved.
	c.resolvedRequireApproval = cfg.ResolvedEnvOrDefault().RequireApproval
	c.resolvedApprovalSource = cfg.EffectiveApprovalSource()
	if c.projectApproval != nil {
		if c.projectApproval.RequireApproval != nil {
			c.resolvedRequireApproval = *c.projectApproval.RequireApproval
		}
		// TASK-459 Phase 4 task 3: an explicit approval_source: "" overlay
		// must inherit the resolved env/global source, not blank it — config
		// validation documents empty as "inherits" (approval.ApprovalSourceValues
		// accepts "" for exactly that reason), but a bare non-nil check let a
		// pointer to an empty string overwrite c.resolvedApprovalSource with
		// "", which then flows to PreferredChannel: "" (controller.go:3169)
		// and routes the ask to the default channel (telegram) instead of the
		// project's actually-resolved source. Found in PR#4795 post-merge
		// review, 2026-08-07.
		if c.projectApproval.ApprovalSource != nil && *c.projectApproval.ApprovalSource != "" {
			c.resolvedApprovalSource = *c.projectApproval.ApprovalSource
		}
		// GH-5753: copy so later mutation of the shared config slice cannot
		// change what this controller resolved.
		if len(c.projectApproval.Approvers) > 0 {
			c.resolvedApprovers = append([]string(nil), c.projectApproval.Approvers...)
		}
	}

	// GH-4478: apply the per-project CI-checks overlay (if any) on a shallow
	// copy of cfg before constructing CIMonitor, rather than mutating cfg
	// itself — cfg is the single shared Config.Orchestrator.Autopilot object
	// every controller in cmd/pilot/main.go is constructed with, so mutating
	// it in place would leak this project's overlay onto every other
	// controller's CIMonitor too (the exact class of bug this overlay fixes).
	ciMonitorCfg := cfg
	if c.projectCIChecks != nil {
		overlay := *cfg
		if c.projectCIChecks.RequiredChecks != nil {
			overlay.RequiredChecks = c.projectCIChecks.RequiredChecks
		}
		if c.projectCIChecks.CIChecks != nil {
			overlay.CIChecks = c.projectCIChecks.CIChecks
		}
		ciMonitorCfg = &overlay
	} else if inherited := effectiveRequiredChecksForLint(cfg); len(inherited) > 0 {
		// GH-5468: a project with no ci_checks/WithCIChecksOverride block
		// silently inherits the shared global Config's required-checks
		// allowlist (the exact class of bug GH-4478 fixed per-project but
		// left open here) — that allowlist is very likely tuned for a
		// different repo's check-run names. This is not itself an error (the
		// unlisted-failure gate in checkRequiredChecks now blocks on any
		// unlisted check that fails regardless), but it's worth surfacing
		// loudly at startup so an operator can add an explicit override
		// instead of relying on inheritance.
		c.log.Warn("project has no ci_checks override; inheriting the global required-checks allowlist tuned for a possibly different repo (GH-5468)",
			"owner", owner,
			"repo", repo,
			"inherited_required_checks", inherited,
		)
	}
	c.ciMonitor = NewCIMonitor(ghClient, owner, repo, ciMonitorCfg)
	c.ciFailureClassifier = newCIFailureClassifier(cfg, c.log)
	if c.stepLogClient != nil {
		c.ciMonitor.SetStepLogClient(c.stepLogClient)
	}
	c.autoMerger = NewAutoMerger(ghClient, approvalMgr, c.ciMonitor, owner, repo, cfg)
	c.autoMerger.projectBaseBranch = c.projectBaseBranch
	// GH-6988: the in-tree client merges with sha = the checked head.
	if pm, ok := c.stepLogClient.(HeadPinnedMerger); ok {
		c.autoMerger.headPinnedMerger = pm
	}
	c.feedbackLoop = NewFeedbackLoop(ghClient, owner, repo, cfg)

	// Resolve the effective release config: env-scoped wins over global, then
	// the per-project overlay (if any) is applied on top (GH-3926/GH-3930).
	// Stored once on the controller — resolvedRelease() returns this value
	// directly rather than recomputing it, so it always matches what the
	// releaser below was constructed with.
	baseRelCfg := resolveRelease(cfg)
	relSource := "none"
	if env := cfg.ResolvedEnvOrDefault(); env != nil && env.Release != nil {
		relSource = "env:" + cfg.EnvironmentName()
	} else if cfg.Release != nil {
		relSource = "global"
	}
	relCfg := baseRelCfg
	if c.projectRelease != nil {
		relCfg = c.projectRelease.Apply(baseRelCfg)
		switch {
		case c.releaseNotOptedIn:
			// GH-4001: no per-project `release:` block — never inherit the
			// global/env cascade, regardless of relSource above.
			relSource = "project-not-opted-in"
		case relSource == "none":
			relSource = "project-only"
		default:
			relSource += "+project-overlay"
		}
	}
	c.resolvedReleaseCfg = relCfg

	publishMode := ""
	if relCfg != nil {
		publishMode = relCfg.PublishMode()
	}
	c.log.Info("resolved release policy",
		"enabled", relCfg != nil && relCfg.Enabled,
		"source", relSource,
		"publish", publishMode,
	)
	if relCfg != nil && relCfg.Enabled {
		c.releaser = NewReleaser(ghClient, owner, repo, relCfg)
	}

	// Initialize deployer if post-merge config exists
	if env := cfg.ResolvedEnvOrDefault(); env.PostMerge != nil && env.PostMerge.Action != "" && env.PostMerge.Action != "none" {
		c.deployer = NewDeployer(ghClient, owner, repo, env.PostMerge)
	}

	return c
}

// parentIssueRe extracts a parent issue number from a sub-issue body line like
// "Parent: GH-3344" — the convention epic.go writes when decomposing an issue
// into sub-issues. TASK-352.
var parentIssueRe = regexp.MustCompile(`(?i)Parent:\s*GH-(\d+)`)

// closesIssueRe extracts an issue number from a PR body's standard GitHub
// auto-close marker ("Closes #123", "closes #123", etc.). TASK-399/GH-4209:
// widens issueNum resolution beyond the literal "pilot/GH-%d" branch prefix
// for PRs merged on a non-standard branch name.
var closesIssueRe = regexp.MustCompile(`(?i)\bCloses\s+#(\d+)\b`)

// closingKeywordRe matches each closing keyword GitHub knows before "#N" in a
// PR body, in any case and with an optional colon ("Closes #1", "fixes: #2").
// GH-7305: only for PRs that are not of a Pilot branch.
var closingKeywordRe = regexp.MustCompile(`(?i)\b(?:close[sd]?|fix(?:e[sd])?|resolve[sd]?):?\s+#(\d+)\b`)

// closedIssueNumbers returns each issue number that body closes with a closing
// keyword, in the order of the text and each number one time. GH-7305.
func closedIssueNumbers(body string) []int {
	var nums []int
	seen := make(map[int]bool)
	for _, m := range closingKeywordRe.FindAllStringSubmatch(body, -1) {
		n, err := strconv.Atoi(m[1])
		if err != nil || n == 0 || seen[n] {
			continue
		}
		seen[n] = true
		nums = append(nums, n)
	}
	return nums
}

// resolveIssueNumFromPR resolves the GitHub issue number a merged PR ships,
// trying (in order): the "pilot/GH-N" branch-name convention, the PR body's
// "Closes #N" auto-close marker, and the PR body's "Parent: GH-N" epic marker.
// Returns 0 if none match. TASK-399/GH-4209: the branch-prefix-only check
// missed PRs merged on non-standard branches, leaving their execution rows
// permanently un-healed.
func resolveIssueNumFromPR(pr *github.PullRequest) int {
	var issueNum int
	if strings.HasPrefix(pr.Head.Ref, "pilot/GH-") {
		_, _ = fmt.Sscanf(pr.Head.Ref, "pilot/GH-%d", &issueNum)
	}
	if issueNum == 0 {
		if m := closesIssueRe.FindStringSubmatch(pr.Body); len(m) == 2 {
			issueNum, _ = strconv.Atoi(m[1])
		}
	}
	if issueNum == 0 {
		if m := parentIssueRe.FindStringSubmatch(pr.Body); len(m) == 2 {
			issueNum, _ = strconv.Atoi(m[1])
		}
	}
	return issueNum
}

// parsePilotGHBranch extracts the issue number encoded in a Pilot-owned
// branch name of the form "pilot/GH-<n>". Returns (0, false) if branchName
// does not follow this convention at all — that is NOT treated as evidence
// of anything wrong (many legitimate branch names don't follow it, e.g.
// non-GitHub adapters), only the absence of a verifiable signal.
//
// GH-5409: used by OnPRCreated as a network-free proxy for the PR's own
// "GH-<n>: " title prefix (title.go's prTitle and the branch name are both
// derived from the same task.ID in lockstep — see runner.go/dispatcher.go),
// so a branch/issueNumber mismatch is just as strong a signal as a
// title/issueNumber mismatch would be, without requiring OnPRCreated to
// fetch the PR over the network (which would make every existing unit test
// that constructs a real, non-mocked github.Client issue live API calls).
func parsePilotGHBranch(branchName string) (int, bool) {
	if !strings.HasPrefix(branchName, "pilot/GH-") {
		return 0, false
	}
	var n int
	if _, err := fmt.Sscanf(branchName, "pilot/GH-%d", &n); err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// selfHealForPR promotes any prior "failed" execution rows for the merged PR's
// issue — and its parent epic, if it is a sub-issue — to "completed", stamping the
// PR URL so the dashboard reflects the merged outcome. Safe to call from any merge
// path (controller-driven handleMerging or the externally-merged scan). No-op when
// the eval store is unset or issueNum is zero. TASK-352.
func (c *Controller) selfHealForPR(ctx context.Context, issueNum int, prURL string) {
	if c.evalStore == nil || issueNum == 0 {
		return
	}
	c.selfHealTask(fmt.Sprintf("GH-%d", issueNum), prURL)
	// Pilot decomposes a parent issue into sub-issues; only the sub-issue's PR
	// merges, so the parent's no-op "failed" row would never heal otherwise.
	// GH-3513/GH-3530: heal the parent ONLY once all its children are closed —
	// healing on the first child's merge stamped that child's PR URL on the
	// parent's row and marked it "completed", which woke a hung WaitForExecution
	// with a false success and fed HasCompletedExecution dispatch-skips while
	// sibling slices were still unshipped.
	if parent := c.resolveParentIssue(ctx, issueNum); parent != 0 && parent != issueNum {
		open, err := c.openSubIssueCount(ctx, parent)
		if err != nil {
			c.log.Warn("selfHealForPR: sub-issue count failed — not healing parent row",
				"parent", parent, "child", issueNum, "error", err)
			return
		}
		if open > 0 {
			c.log.Info("selfHealForPR: parent has open children — not healing parent row",
				"parent", parent, "child", issueNum, "open", open)
			return
		}
		c.selfHealTask(fmt.Sprintf("GH-%d", parent), prURL)
	}
}

// reconcileExecutionAfterMerge flips the latest 'failed' execution row of the
// merged PR's issue to 'completed' and stamps the PR URL. GH-6276: a failed
// auto-rebase leaves the row 'failed'; when a human then pushes the merge
// commit and the PR merges, the row must not keep showing a failure for work
// that landed. No-op when the eval store is unset or issueNum is zero.
func (c *Controller) reconcileExecutionAfterMerge(issueNum int, prURL string) {
	if c.evalStore == nil || issueNum == 0 {
		return
	}
	taskID := fmt.Sprintf("GH-%d", issueNum)
	changed, err := c.evalStore.ReconcileFailedExecutionAfterMerge(taskID, c.projectPath, prURL)
	if err != nil {
		c.log.Warn("failed to reconcile execution after merge", "task_id", taskID, "error", err)
		return
	}
	if changed {
		c.log.Info("execution reconciled after merge", "task_id", taskID, "pr_url", prURL)
	}
}

// completeHeldExecutionAfterMerge flips the latest 'needs_human' execution row
// of the merged PR's issue to 'completed' and stamps the PR URL. GH-6989: a
// pre-PR review hold pushes pilot/GH-N without a PR; a person may open the PR
// from that branch (SOP resolve-pre-pr-review-hold), and its merge finishes the
// ticket. Only a merge of the task branch itself counts — headBranch must be
// exactly "pilot/GH-<issueNum>"; a PR from another branch that closes the
// issue leaves the hold as it is. No-op when the eval store is unset or
// issueNum is zero. Never called for a parent issue.
func (c *Controller) completeHeldExecutionAfterMerge(issueNum int, headBranch, prURL string) {
	if c.evalStore == nil || issueNum == 0 {
		return
	}
	if headBranch != fmt.Sprintf("pilot/GH-%d", issueNum) {
		return
	}
	taskID := fmt.Sprintf("GH-%d", issueNum)
	changed, err := c.evalStore.CompleteHeldExecutionAfterMerge(taskID, c.projectPath, prURL)
	if err != nil {
		c.log.Warn("failed to complete held execution after merge", "task_id", taskID, "error", err)
		return
	}
	if changed {
		c.log.Info("held execution completed after merge of its task branch", "task_id", taskID, "branch", headBranch, "pr_url", prURL)
	}
}

// selfHealTask runs SelfHealExecutionAfterMerge for one task ID, scoped to this
// controller's project path (empty = task_id-only match). TASK-352.
func (c *Controller) selfHealTask(taskID, prURL string) {
	if err := c.evalStore.SelfHealExecutionAfterMerge(taskID, c.projectPath, prURL); err != nil {
		c.log.Warn("failed to self-heal execution on merge", "task_id", taskID, "error", err)
	}
}

// orphanRunningHeartbeatWindow bounds how recently an execution_events row
// must have landed for a status='running' row with no live Monitor entry to
// still be treated as in-flight. Guards a narrow race: a worker can register
// with Monitor slightly after its row flips to 'running' in the DB, or (after
// a hot-upgrade handoff) the new process's Monitor hasn't been repopulated yet
// even though the execution itself is still progressing. This is the hard
// regression gate for a genuinely running task (the GH-4206 case) — it must
// never be flipped mid-execution. TASK-399/GH-4209.
//
// GH-4412: 10 minutes sits far below every legitimate runner ceiling (30-60m
// per-complexity task timeouts, doubled to a 120m watchdog kill floor —
// runner.go watchdogTimeout = 2 * timeout). A live execution mid-way through
// one long tool call/build with no other heartbeat easily exceeds 10 minutes
// while its worker is still legitimately running. minOrphanRunningThreshold
// floors this window at that 120m runner ceiling, mirroring GH-4092's
// minOrphanEvictionThreshold fix for the alert engine's stuck-task eviction.
const orphanRunningHeartbeatWindow = 10 * time.Minute

// minOrphanRunningThreshold floors orphanRunningHeartbeatWindow at the
// runner's own worst-case single-attempt budget: a Complex task's 60m default
// timeout doubled by the runner's watchdog (runner.go watchdogTimeout = 2 *
// timeout) = 120m. GH-4412: mirrors GH-4092 (internal/alerts/engine.go's
// minOrphanEvictionThreshold) — no heartbeat-based orphan window should ever
// be shorter than the time the runner itself is willing to let a task run
// before giving up on it.
const minOrphanRunningThreshold = 120 * time.Minute

// effectiveOrphanRunningWindow returns orphanRunningHeartbeatWindow floored at
// minOrphanRunningThreshold (GH-4412).
func effectiveOrphanRunningWindow() time.Duration {
	if orphanRunningHeartbeatWindow < minOrphanRunningThreshold {
		return minOrphanRunningThreshold
	}
	return orphanRunningHeartbeatWindow
}

// sweepOrphanedRunningExecutions resolves status='running' execution rows
// that are not actually in flight: absent from both the live Monitor's
// running/queued set (dashboard mode only) and the Dispatcher's live-worker
// set (GH-4412, always available), and with a reference time older than
// effectiveOrphanRunningWindow(). The reference time of a candidate is the
// later of its StartReference() (started_at, else created_at — so the store
// must return StartedAt and CreatedAt of each row) and the newest
// execution_events time of the row, taken as the maximum over all its events
// rather than the last entry of the list. A row whose reference time is
// younger than the window is left alone: a run that has just begun, a run with
// a recent heartbeat, and a run with only old events but a fresh start
// (GH-7103) all count as in flight. Each surviving candidate resolves to
// 'completed' when its pr_url or branch matches a merged PR in closedPRs, else
// 'failed'. closedPRs is the same already-fetched PR list
// ScanRecentlyMergedPRsWithWindow built for this tick — this sweep makes no
// GitHub calls of its own (mem-048). TASK-399/GH-4209.
func (c *Controller) sweepOrphanedRunningExecutions(closedPRs []*github.PullRequest) {
	if c.evalStore == nil {
		return
	}

	// GH-4412: union the optional dashboard Monitor's set with the always-on
	// Dispatcher liveness signal. Relying on c.monitor alone left this
	// exclusion set silently empty in headless (--dashboard not passed)
	// deployments, so a live 14+ minute execution with no execution_events
	// heartbeat in the last window (formerly a fixed 10 minutes, now floored
	// at minOrphanRunningThreshold — see effectiveOrphanRunningWindow) had no
	// other guard against being swept out from under its still-running worker.
	var liveTaskIDs []string
	if c.monitor != nil {
		liveTaskIDs = append(liveTaskIDs, c.monitor.GetRunningTaskIDs()...)
	}
	if c.dispatcherLive != nil {
		liveTaskIDs = append(liveTaskIDs, c.dispatcherLive.GetRunningTaskIDs()...)
	}

	orphans, err := c.evalStore.FindOrphanedRunningExecutions(liveTaskIDs)
	if err != nil {
		c.log.Warn("orphan-running sweep: failed to query candidates", "error", err)
		return
	}

	heartbeatWindow := effectiveOrphanRunningWindow()
	for _, exec := range orphans {
		events, evErr := c.evalStore.ListExecutionEvents(exec.ID)
		if evErr != nil {
			c.log.Warn("orphan-running sweep: failed to check heartbeat, skipping row",
				"execution_id", exec.ID, "task_id", exec.TaskID, "error", evErr)
			continue
		}
		// GH-7097/GH-7103: one reference time per row — the later of the row
		// start and its newest event. A row with no event yet (a run that has
		// just begun, or a bootstrap row of `pilot navigator bootstrap` whose
		// task id this daemon's dispatcher never holds) and a row whose events
		// are all old but whose start is fresh are both measured by their own
		// start; the newest event is the maximum over all events, not the last
		// entry of the list.
		reference := exec.StartReference()
		for _, ev := range events {
			if ev.OccurredAt.After(reference) {
				reference = ev.OccurredAt
			}
		}
		if time.Since(reference) < heartbeatWindow {
			c.log.Debug("orphan-running sweep: recent start or heartbeat, treating as in-flight",
				"execution_id", exec.ID, "task_id", exec.TaskID, "reference", reference)
			continue
		}

		prURL := matchMergedPR(exec, closedPRs)
		if err := c.evalStore.ResolveOrphanedRunningExecution(exec.ID, prURL); err != nil {
			c.log.Warn("orphan-running sweep: failed to resolve row",
				"execution_id", exec.ID, "task_id", exec.TaskID, "error", err)
			continue
		}
		if prURL != "" {
			c.log.Info("orphan-running sweep: healed to completed (merged PR found)",
				"execution_id", exec.ID, "task_id", exec.TaskID, "pr_url", prURL)
		} else {
			c.log.Warn("orphan-running sweep: no merge evidence found, marked failed",
				"execution_id", exec.ID, "task_id", exec.TaskID)
		}
	}
}

// matchMergedPR reports the merged PR URL matching exec's own pr_url column or
// its task branch, or "" if no merged PR in closedPRs matches either.
// TASK-399/GH-4209. GH-7304: closedPRs also holds PRs that closed with no
// merge; only MergedAt tells them apart, because the GitHub list-PRs endpoint
// doesn't send the `merged` boolean.
func matchMergedPR(exec *memory.Execution, closedPRs []*github.PullRequest) string {
	branch := exec.TaskBranch
	if branch == "" {
		branch = fmt.Sprintf("pilot/%s", exec.TaskID)
	}
	for _, pr := range closedPRs {
		if pr.MergedAt == "" {
			continue
		}
		if exec.PRUrl != "" && pr.HTMLURL == exec.PRUrl {
			return pr.HTMLURL
		}
		if pr.Head.Ref == branch {
			return pr.HTMLURL
		}
	}
	return ""
}

// recordMergesInLedger writes the merge of each PR in closedPRs that merged
// into the default branch at or after cutoff to the execution ledger. For a PR
// of a Pilot branch: SelfHealExecutionByPRURL for the row that carries the PR
// URL, and completeHeldExecutionAfterMerge for a held row of the task branch.
// For a PR of any other branch (GH-7305): recordMergeFromOtherBranch for each
// ticket that its body closes, which completes no row. GH-7304:
// it tests MergedAt and never pr.Merged, because the GitHub list-PRs endpoint
// doesn't send the `merged` boolean. It makes no GitHub call, and a second
// scan of the same merge finds no candidate row and writes nothing. No-op when
// the eval store is unset.
func (c *Controller) recordMergesInLedger(closedPRs []*github.PullRequest, cutoff time.Time) {
	if c.evalStore == nil {
		return
	}
	for _, pr := range closedPRs {
		if pr.MergedAt == "" {
			continue
		}
		mergedAt, err := time.Parse(time.RFC3339, pr.MergedAt)
		if err != nil {
			c.log.Warn("merge ledger: failed to parse MergedAt", "pr", pr.Number, "merged_at", pr.MergedAt, "error", err)
			continue
		}
		if mergedAt.Before(cutoff) || pr.Base.Ref != c.resolveMainBranchName() {
			continue
		}
		if !strings.HasPrefix(pr.Head.Ref, "pilot/") {
			for _, issueNum := range closedIssueNumbers(pr.Body) {
				c.recordMergeFromOtherBranch(issueNum, pr)
			}
			continue
		}
		if err := c.evalStore.SelfHealExecutionByPRURL(pr.HTMLURL); err != nil {
			c.log.Warn("merge ledger: failed to record merge by PR URL", "pr", pr.Number, "pr_url", pr.HTMLURL, "error", err)
		}
		issueNum, _ := parsePilotGHBranch(pr.Head.Ref)
		c.completeHeldExecutionAfterMerge(issueNum, pr.Head.Ref, pr.HTMLURL)
	}
}

// recordMergeFromOtherBranch records in the ledger that pr, which is not of a
// Pilot branch, merged and closed issueNum. GH-7305: the delivery rate then
// counts the ticket; the row, the merge metrics and the board stay as they are
// (GH-3928, GH-6989).
func (c *Controller) recordMergeFromOtherBranch(issueNum int, pr *github.PullRequest) {
	taskID := fmt.Sprintf("GH-%d", issueNum)
	written, err := c.evalStore.RecordMergeFromOtherBranch(taskID, c.projectPath, pr.HTMLURL)
	if err != nil {
		c.log.Warn("merge ledger: failed to record merge from another branch", "task_id", taskID, "pr", pr.Number, "pr_url", pr.HTMLURL, "error", err)
		return
	}
	if written {
		c.log.Info("merge ledger: ticket delivered by a pull request from another branch", "task_id", taskID, "branch", pr.Head.Ref, "pr_url", pr.HTMLURL)
	}
}

// resolveParentIssue returns the parent issue number for a sub-issue by parsing
// the "Parent: GH-N" line epic.go writes into sub-issue bodies, or 0 if the issue
// has no parent or cannot be fetched (best-effort, fail-open). TASK-352.
func (c *Controller) resolveParentIssue(ctx context.Context, issueNum int) int {
	issue, err := c.ghClient.GetIssue(ctx, c.owner, c.repo, issueNum)
	if err != nil || issue == nil {
		return 0
	}
	if m := parentIssueRe.FindStringSubmatch(issue.Body); len(m) == 2 {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return 0
}

// SetNotifier sets the notifier for autopilot events.
// This is optional; if not set, no notifications will be sent.
func (c *Controller) SetNotifier(n Notifier) {
	c.notifier = n
}

// HasNotifier reports whether a lifecycle notifier is installed (GH-5759).
func (c *Controller) HasNotifier() bool {
	return c.notifier != nil
}

// SetJiraDoneNotifier wires the merge-side Jira done leg (GH-4987).
// This is optional; if not set, JIRA-* tasks get no merge-side Jira
// notification (matching today's behavior for every task source).
func (c *Controller) SetJiraDoneNotifier(n JiraDoneNotifier) {
	c.jiraDoneNotifier = n
}

// SetLinearDoneNotifier wires the merge-side Linear done leg (GH-5701).
// This is optional; if not set, LIN-* tasks get no merge-side Linear
// state transition.
func (c *Controller) SetLinearDoneNotifier(n LinearDoneNotifier) {
	c.linearDoneNotifier = n
}

// SetPlaneDoneNotifier wires the merge-side Plane done leg (GH-6751).
// This is optional; if not set, a PR with a Plane link gets no merge-side
// Plane state transition.
func (c *Controller) SetPlaneDoneNotifier(n PlaneDoneNotifier) {
	c.planeDoneNotifier = n
}

// SetPlaneCloseNotifier wires the close-side Plane leg (GH-6779).
// This is optional; if not set, a PR with a Plane link that closes with no
// merge leaves its work item as it is.
func (c *Controller) SetPlaneCloseNotifier(n PlaneCloseNotifier) {
	c.planeCloseNotifier = n
}

// SetMonitor sets the task monitor for dashboard state sync.
// GH-1336: When autopilot merges a PR, it updates monitor state so dashboard
// shows correct "done" status instead of stale "failed" from earlier execution attempts.
func (c *Controller) SetMonitor(m TaskMonitor) {
	c.monitor = m
}

// SetDispatcherLiveness wires the always-on live-worker signal the
// orphan-running sweep needs regardless of --dashboard mode. GH-4412: unlike
// SetMonitor (dashboard-only), callers should wire this unconditionally
// whenever an executor.Dispatcher exists.
func (c *Controller) SetDispatcherLiveness(d DispatcherLiveness) {
	c.dispatcherLive = d
}

// SetLaneQueueStatus wires the project-scoped queued/running count the
// lane-starvation reconciler needs. GH-4454: like SetDispatcherLiveness,
// callers should wire this unconditionally whenever an executor.Dispatcher
// exists — reconcileLaneStarvation is a no-op (skips silently) while nil.
func (c *Controller) SetLaneQueueStatus(s LaneQueueStatus) {
	c.laneQueueStatus = s
}

// BorrowedBranchLookup is the narrow seam reconcileOrphanPRs uses to find out
// whether an untracked PR's branch is actually driven by a fix issue running
// on a borrowed origin branch (GH-5421) — satisfied by *executor.Runner's
// FixIssueForBranch. A local interface (rather than importing
// internal/executor's concrete type here) keeps this package's dependency
// surface narrow and matches the pattern of DispatcherLiveness/LaneQueueStatus
// above.
type BorrowedBranchLookup interface {
	FixIssueForBranch(branch string) (fixIssue int, ok bool)
	// ConsumeBorrowedBranch is FixIssueForBranch that also returns the origin
	// PR number the entry was recorded with, so restoreBorrowedBranch can put
	// the entry back unchanged — GH-5937. Destructive like FixIssueForBranch.
	ConsumeBorrowedBranch(branch string) (fixIssue, fromPR int, ok bool)
	// RecordBorrowedBranch (re-)records that taskID's branch/fix-issue
	// pairing should be reported by a later FixIssueForBranch(branch) call —
	// satisfied by *executor.Runner's RecordBorrowedBranch. GH-5430:
	// evictPersistFailedPR calls this to restore an entry that
	// FixIssueForBranch already consumed destructively at match time, when
	// the registration that consume enabled later fails to persist and the
	// PR is evicted — without restoring it, no later reconciler tick could
	// ever rediscover the fix issue for this branch again.
	RecordBorrowedBranch(taskID, branch string, fromPR int)
	// ForgetBorrowedBranch drops taskID's entry without consuming it as a
	// match — GH-5927: called when the fix issue is closed, unlabeled,
	// declined or cancelled, so a PR that later appears on the branch is not
	// adopted under that dead fix issue.
	ForgetBorrowedBranch(taskID string)
}

// forgetBorrowedBranchForIssue drops the borrowed-branch entry of the fix
// issue issueNum, if the registry is wired — GH-5927.
func (c *Controller) forgetBorrowedBranchForIssue(issueNum int) {
	if c.borrowedBranchLookup == nil || issueNum <= 0 {
		return
	}
	c.borrowedBranchLookup.ForgetBorrowedBranch(fmt.Sprintf("GH-%d", issueNum))
}

// SetBorrowedBranchLookup wires the in-process borrowed-branch registry
// (normally *executor.Runner) so reconcileOrphanPRs can find a live fix issue
// for an untracked PR's branch instead of relying solely on the
// durable-but-differently-keyed HasSpawnedFixForPR claim — GH-5421. Optional:
// nil (the default) keeps pre-GH-5421 behavior.
func (c *Controller) SetBorrowedBranchLookup(lookup BorrowedBranchLookup) {
	c.borrowedBranchLookup = lookup
	if c.feedbackLoop != nil {
		c.feedbackLoop.SetBorrowedBranchLookup(lookup) // GH-5927
	}
}

// SetStateStore sets the persistent state store for crash recovery.
// If set, all state transitions are persisted to SQLite.
func (c *Controller) SetStateStore(store *StateStore) {
	c.stateStore = store
	// GH-4307: forward to feedback loop so fix-issue creation can dedup
	// against a re-tick, a release-scan re-discovery, or a second daemon
	// racing the same failure signal.
	if c.feedbackLoop != nil {
		c.feedbackLoop.SetStateStore(store)
	}
}

// repoKey returns this controller's "owner/repo" identity, used to scope
// every StateStore read/write so a pr_number collision with another repo
// sharing the same SQLite DB can never be restored or acted on by this
// controller (GH-3903).
func (c *Controller) repoKey() string {
	return c.owner + "/" + c.repo
}

// requireApprovalReason names the source of a require_approval=true decision
// for the EscalationReason field (GH-3569/GH-4774): this project's approval
// override when it explicitly set RequireApproval, otherwise the resolved
// env. Distinguishing the two matters because an operator debugging a parked
// PR needs to know whether to look at the project's `approval:` block or the
// shared `environments.*.require_approval` config.
func (c *Controller) requireApprovalReason() string {
	if c.projectApproval != nil && c.projectApproval.RequireApproval != nil {
		return fmt.Sprintf("projects[%s].approval.require_approval=true", c.repoKey())
	}
	return fmt.Sprintf("environments.%s.require_approval=true", c.config.EnvironmentName())
}

// SetLearningLoop sets the learning loop for capturing PR review feedback.
// When set, handleMerged will fetch reviews after merge and extract patterns.
func (c *Controller) SetLearningLoop(loop *memory.LearningLoop) {
	c.learningLoop = loop
	// GH-1979: Forward to feedback loop so fix issues can be annotated with known patterns.
	if c.feedbackLoop != nil {
		c.feedbackLoop.SetLearningLoop(loop)
	}
}

// SetEvalStore sets the eval store for capturing eval tasks from merged PRs.
func (c *Controller) SetEvalStore(store EvalStore) {
	c.evalStore = store
}

// SetMemoryStore wires an execution-level approval persister so that
// approval_request_id and approval_decision are written to the executions table.
func (c *Controller) SetMemoryStore(s *memory.Store) {
	c.memoryStore = s
}

// SetBotLogin sets the login that owns the Pilot token, from
// adapters.github.bot_login (GH-7330), so getBotLogin does not ask GitHub: the
// token of an app installation gets a 403 there. An empty login does nothing.
// Call it before the controller's loop starts.
func (c *Controller) SetBotLogin(login string) {
	login = strings.TrimSpace(login)
	if login == "" {
		return
	}
	c.mu.Lock()
	c.cachedBotLogin = login
	c.mu.Unlock()
}

// SetReleaseSummaryGenerator sets the LLM release summary generator.
// When set, handleReleasing will enrich GitHub releases with a human-friendly summary.
func (c *Controller) SetReleaseSummaryGenerator(gen *ReleaseSummaryGenerator) {
	c.releaseSummary = gen
}

// persistFailureEvictThreshold bounds how many consecutive SavePRState
// failures are tolerated for one PR before persistPRState evicts it from
// tracking. Mirrors notFoundEvictionThreshold's rationale: a row this
// controller cannot persist (e.g. a schema/ON CONFLICT mismatch surfaced by a
// reconciler-adopted or otherwise irregular row) can never advance stage —
// every handler ends in a persist call — so without an eviction it retries
// silently forever instead of escalating (GH-4053).
const persistFailureEvictThreshold = 5

// persistFailureReadoptCooldown bounds how long reconcileOrphanPRs and
// restorePilotPRs skip re-adopting a PR evicted by evictPersistFailedPR. A
// short cooldown (rather than a permanent skip) lets the same PR be retried
// once whatever caused the persist failure might have cleared (e.g. a state
// store hot-swap or migration on daemon restart, which also resets this
// in-memory map) — but stops the 60s reconciler sweep from re-adopting an
// unpersistable PR every single tick (GH-4053).
const persistFailureReadoptCooldown = 1 * time.Hour

// persistPRState saves a PR state to the store if available.
//
// TASK-324 concurrency contract: this method is LOCK-FREE with respect to the
// per-PR mutex. The CALLER MUST hold prState.mu (so the fields read by
// stateStore.SavePRState are stable) — OR the prState must not yet be published in
// c.activePRs (e.g. freshly constructed). It must NOT take prState.mu itself: every
// caller that holds the live pointer already owns prState.mu, and re-locking would
// deadlock (Go's sync.Mutex is non-reentrant). It MAY take c.mu (via
// evictPersistFailedPR below): every call site releases c.mu before taking
// prState.mu, so prState.mu -> c.mu is the only order ever exercised here.
func (c *Controller) persistPRState(prState *PRState) {
	if c.stateStore == nil {
		return
	}
	if err := c.stateStore.SavePRState(c.repoKey(), prState); err != nil {
		prState.PersistFailureCount++
		failures := prState.PersistFailureCount
		c.log.Warn("failed to persist PR state", "pr", prState.PRNumber, "error", err, "consecutive_failures", failures)
		c.alertPersistFailureOnce(prState.PRNumber, err)
		if failures >= persistFailureEvictThreshold {
			c.evictPersistFailedPR(prState.PRNumber)
		}
		return
	}
	prState.PersistFailureCount = 0
}

// alertPersistFailureOnce fires a pr_persist_failed alert the first time a PR
// fails to persist, deduplicated per PR number via alertedPersistFailures — a
// wedged PR retries every processAllPRs tick, so without this dedup the
// same underlying error would otherwise only surface via repeated WARN log
// lines (GH-4053: reconciler-adopted PR #4047 looped silently on an
// "ON CONFLICT clause does not match" persist error for 22+ ticks with no
// alert ever firing).
func (c *Controller) alertPersistFailureOnce(prNumber int, persistErr error) {
	c.mu.Lock()
	if c.alertedPersistFailures == nil {
		c.alertedPersistFailures = make(map[int]bool)
	}
	if c.alertedPersistFailures[prNumber] {
		c.mu.Unlock()
		return
	}
	c.alertedPersistFailures[prNumber] = true
	c.mu.Unlock()

	msg := fmt.Sprintf(
		"PR #%d (%s) cannot be persisted to the state store: %s — it will be evicted from tracking after %d consecutive failures and cannot advance stage until then",
		prNumber, c.repoKey(), persistErr, persistFailureEvictThreshold,
	)
	if c.alertsEngine == nil {
		c.log.Error("pr_persist_failed alert not delivered: SetAlertsEngine was never called", "pr", prNumber, "error", persistErr)
		return
	}
	c.alertsEngine.ProcessEvent(alerts.Event{
		Type:      alerts.EventType("pr_persist_failed"),
		Error:     msg,
		Timestamp: time.Now(),
		Metadata: map[string]string{
			"repo": c.repoKey(),
			"pr":   strconv.Itoa(prNumber),
		},
	})
}

// insufficientScopeMarker is the GraphQL error text GitHub returns when the
// token driving board sync lacks the projectV2 scope. studio-sdk has no
// typed error for this (only RateLimitError/AuthError, both 401-class) —
// see sdk/integrations/github/errors.go — so classification is a string
// match against the wrapped error text, same as the WARN log this
// supersedes ("board sync: failed to update project item status ...
// INSUFFICIENT_SCOPES: 'projectV2' requires read:project, token has
// [gist, read:org, repo, workflow]", GH-4488 evidence).
const insufficientScopeMarker = "INSUFFICIENT_SCOPES"

// isInsufficientScopeError reports whether err is a GitHub GraphQL
// INSUFFICIENT_SCOPES failure, as opposed to a transient board-sync error
// (network blip, rate limit, item briefly missing from the board) that
// should stay a WARN rather than page anyone.
func isInsufficientScopeError(err error) bool {
	return err != nil && strings.Contains(err.Error(), insufficientScopeMarker)
}

// alertBoardSyncScopeFailureOnce fires a config_error alert the first time a
// board sync call fails with INSUFFICIENT_SCOPES, deduplicated per
// controller boot via alertedBoardSyncScope (GH-4488). Every
// UpdateProjectItemStatus call site already retries on its own poll tick
// (PR created, exec failure, CI failure, merge, external merge/close) and
// logs a WARN on every failure — without this guard, a token missing
// read:project would either alert once per stage transition across every
// active PR (spam) or, since the WARN is silent to everyone not tailing
// daemon.log, alert no one at all: cards go stale (In Progress after ship)
// and read as a second stuck task to whoever's watching (GH-4488 evidence:
// pointer#129 shipped 08:38Z, card never left In Progress). Non-scope
// errors (rate limits, transient network failures, item not yet on the
// board) are left to the existing per-call-site WARN — they're expected to
// self-resolve and don't indicate a broken credential.
func (c *Controller) alertBoardSyncScopeFailureOnce(err error) {
	if !isInsufficientScopeError(err) {
		return
	}

	c.mu.Lock()
	if c.alertedBoardSyncScope {
		c.mu.Unlock()
		return
	}
	c.alertedBoardSyncScope = true
	c.mu.Unlock()

	msg := fmt.Sprintf(
		"board sync for %s cannot update project item status: %s — the GitHub token is missing a required scope (read:project); board cards will go stale until it's reissued",
		c.repoKey(), err,
	)
	if c.alertsEngine == nil {
		c.log.Error("board_sync_scope_error alert not delivered: SetAlertsEngine was never called", "repo", c.repoKey(), "error", err)
		return
	}
	c.alertsEngine.ProcessEvent(alerts.Event{
		Type:      alerts.EventTypeConfigError,
		Error:     msg,
		Timestamp: time.Now(),
		Metadata: map[string]string{
			"repo": c.repoKey(),
		},
	})
}

// alertBillingRefusalOnce fires a ci_billing_refusal alert the first time a
// PR's CI failure classifies FailureClassInfraBilling (GH-4591: GitHub
// Actions refused to start the job at all because of an org billing
// problem — payment failure or spending limit reached), deduplicated per
// repo per outage window via alertedBillingRefusal — an outage can span many
// PRs' failed CI runs in the same poll tick, and without this guard each one
// would fire its own alert. The window resets the next time CI passes for
// this repo (resetBillingRefusalAlert), so a later, distinct outage still
// alerts instead of staying permanently suppressed after the first incident.
func (c *Controller) alertBillingRefusalOnce(checks []FailedCheckLog) {
	c.mu.Lock()
	if c.alertedBillingRefusal {
		c.mu.Unlock()
		return
	}
	c.alertedBillingRefusal = true
	c.mu.Unlock()

	names := make([]string, 0, len(checks))
	for _, chk := range checks {
		names = append(names, chk.CheckName)
	}
	msg := fmt.Sprintf(
		"CI checks for %s failed because GitHub Actions refused to start the job(s) at all — suspected cause: org billing (payment failure or spending limit reached), not a code problem. Affected checks: %s. PRs are NOT being closed and no fix issues are being spawned; failed jobs will be retried automatically once billing is resolved.",
		c.repoKey(), strings.Join(names, ", "),
	)
	if c.alertsEngine == nil {
		c.log.Error("ci_billing_refusal alert not delivered: SetAlertsEngine was never called", "repo", c.repoKey())
		return
	}
	c.alertsEngine.ProcessEvent(alerts.Event{
		Type:      alerts.EventType("ci_billing_refusal"),
		Error:     msg,
		Timestamp: time.Now(),
		Metadata: map[string]string{
			"repo": c.repoKey(),
		},
	})
}

// resetBillingRefusalAlert clears the ci_billing_refusal dedup guard
// (GH-4591) once CI passes again for this repo — the signal that GitHub
// Actions is running jobs again and the billing outage window has ended.
func (c *Controller) resetBillingRefusalAlert() {
	c.mu.Lock()
	c.alertedBillingRefusal = false
	c.mu.Unlock()
}

// alertPlatformBreakerTransition fires the GH-4791 platform-outage-breaker
// open/close alerts. Unlike alertBillingRefusalOnce and the other
// alert-once helpers above, no separate per-controller dedup guard is
// needed here: r comes from PlatformBreaker.Observe, whose own mutex
// guarantees at most one caller across every controller sharing the
// (process-wide) breaker ever sees JustOpened/JustClosed true for a given
// episode — so it is always safe for that one caller to alert
// unconditionally. A no-op when r reports neither transition.
func (c *Controller) alertPlatformBreakerTransition(r PlatformBreakerResult) {
	if !r.JustOpened && !r.JustClosed {
		return
	}

	// GH-4792: pause/resume Dispatcher admission the instant the breaker
	// transitions, instead of waiting for the periodic monitor's next tick.
	// Independent of alerting below (runs even if SetAlertsEngine was never
	// called) and independent of the periodic monitor's own EvaluateClose
	// path, which only needs to catch a close during a quiet spell with no
	// CI activity to drive this Observe-fed path at all.
	if c.admissionPauser != nil && c.config.PlatformBreaker.PauseAdmissionEnabled() {
		switch {
		case r.JustOpened:
			c.admissionPauser.PauseAdmissionFor(PlatformBreakerAdmissionPauseOwner)
		case r.JustClosed:
			c.admissionPauser.ResumeAdmissionFor(PlatformBreakerAdmissionPauseOwner)
		}
	}

	eventType := alerts.EventType("platform_breaker_open")
	msg := fmt.Sprintf(
		"Platform-outage breaker OPENED: %d correlated infra/unknown-class CI failures across distinct PRs within the correlation window — suspected GitHub platform outage, not independent regressions. Destructive CI-failure actions (close PR, spawn fix issue, escalate-and-hold) are suppressed for every PR until the breaker closes. Correlated PRs: %s",
		len(r.CorrelatedPRs), strings.Join(r.CorrelatedPRs, ", "),
	)
	probeVerdict := PlatformProbeVerdict("")
	if r.JustOpened {
		// GH-4792 (TASK-458 part 2): advisory corroboration — never gates the
		// breaker's own open decision (already made above), only enriches
		// this one-shot alert. Synchronous here is acceptable: JustOpened is
		// a rare, at-most-once-per-episode event (guarded by
		// PlatformBreaker's own mutex), and ProbeGitHubStatus is bounded by
		// its own 5s-per-request timeouts.
		probeVerdict = ProbeGitHubStatus(c.log)
		msg += fmt.Sprintf(" githubstatus.com corroboration: %s.", probeVerdict)
	}
	if r.JustClosed {
		eventType = alerts.EventType("platform_breaker_close")
		msg = fmt.Sprintf(
			"Platform-outage breaker CLOSED: quiet period elapsed with no new infra/unknown-class CI failure. Normal CI-failure handling has resumed. PRs held during the outage: %s",
			strings.Join(r.CorrelatedPRs, ", "),
		)
	}

	if c.alertsEngine == nil {
		c.log.Error("platform breaker transition alert not delivered: SetAlertsEngine was never called",
			"just_opened", r.JustOpened, "just_closed", r.JustClosed, "correlated_prs", r.CorrelatedPRs)
		return
	}
	metadata := map[string]string{
		"repo": c.repoKey(),
		"prs":  strings.Join(r.CorrelatedPRs, ","),
	}
	if probeVerdict != "" {
		metadata["probe_verdict"] = string(probeVerdict)
	}
	c.alertsEngine.ProcessEvent(alerts.Event{
		Type:      eventType,
		Error:     msg,
		Timestamp: time.Now(),
		Metadata:  metadata,
	})
}

// approvalFailedCommentMarker is embedded in the PR comment so
// alertApprovalSubmitFailureOnce's fallback comment is only ever posted once
// per PR, mirroring misconfigCommentMarker's idempotency check.
const approvalFailedCommentMarker = "<!-- pilot-approval-submit-failed -->"

// alertApprovalSubmitFailureOnce fires the first time submitAsyncApprovalRequest
// fails for a PR, deduplicated per PR number via alertedApprovalFailures — the
// controller retries the submit every tick while StageAwaitApproval holds, and
// once enough consecutive failures trip the per-PR circuit breaker (isPRCircuitOpen)
// ProcessPR stops calling this handler at all, so without a one-time alert here the
// PR goes fully silent: no more log lines, no notification, parked until a human
// happens to notice (GH-4380 — PRs #4373/#4374 sat undeliverable for hours behind
// nothing but a repeating WARN in daemon.log).
//
// Does three things, all best-effort: increments the ApprovalSubmitFailures
// counter, routes the failure through the same alerts.EventTypeTaskFailed
// dispatch used for execution failures (so configured Slack/Telegram/PagerDuty
// channels still receive it even though the approval channel itself is the
// thing that's broken), and posts a PR comment mentioning the repo owner as a
// last-resort channel that doesn't depend on any approval adapter at all.
func (c *Controller) alertApprovalSubmitFailureOnce(ctx context.Context, prState *PRState, submitErr error) {
	c.metrics.RecordApprovalSubmitFailure()

	c.mu.Lock()
	if c.alertedApprovalFailures == nil {
		c.alertedApprovalFailures = make(map[int]bool)
	}
	if c.alertedApprovalFailures[prState.PRNumber] {
		c.mu.Unlock()
		return
	}
	c.alertedApprovalFailures[prState.PRNumber] = true
	c.mu.Unlock()

	msg := fmt.Sprintf(
		"PR #%d (%s) approval request could not be delivered via the configured channel (%s): %s — it will not merge until a human intervenes",
		prState.PRNumber, c.repoKey(), c.resolvedApprovalSource, submitErr,
	)
	c.log.Error("approval submit failed", "pr", prState.PRNumber, "error", submitErr)

	if c.alertsEngine == nil {
		c.log.Error("approval_submit_failed alert not delivered: SetAlertsEngine was never called", "pr", prState.PRNumber, "error", submitErr)
	} else {
		c.alertsEngine.ProcessEvent(alerts.Event{
			Type:      alerts.EventTypeTaskFailed,
			TaskID:    fmt.Sprintf("pr-%d-approval", prState.PRNumber),
			TaskTitle: fmt.Sprintf("Approval request undeliverable for PR #%d", prState.PRNumber),
			Project:   c.repoKey(),
			Error:     msg,
			Timestamp: time.Now(),
			Metadata: map[string]string{
				"repo":            c.repoKey(),
				"pr":              strconv.Itoa(prState.PRNumber),
				"approval_source": string(c.resolvedApprovalSource),
			},
		})
	}

	comment := fmt.Sprintf("%s\n🚨 **Approval request undeliverable**\n\n@%s %s\n\nCheck the approval channel config (`approval_source: %s`) — the adapter/handler for it may not be registered or reachable. This PR is stuck in `awaiting_approval` until it's fixed.",
		approvalFailedCommentMarker, c.owner, msg, c.resolvedApprovalSource)
	if _, cerr := c.ghClient.AddPRComment(ctx, c.owner, c.repo, prState.PRNumber, comment); cerr != nil {
		c.log.Warn("failed to post approval-submit-failed PR comment", "pr", prState.PRNumber, "error", cerr)
	}
}

// approvalMisconfigKey names the specific approval.* YAML key that is unset
// on the submitAsyncApprovalRequest misconfig path, so the PR comment/alert
// can tell an operator exactly which flag to flip instead of listing both
// approval.enabled and approval.pre_merge.enabled as candidates (GH-4597).
// c.approvalMgr == nil only happens via direct test/caller construction (see
// approval.NewManager, which never returns/stores a nil *Manager) — treated
// the same as the top-level gate being off since nothing downstream of it can
// be enabled either.
func (c *Controller) approvalMisconfigKey() string {
	if c.approvalMgr == nil || !c.approvalMgr.IsEnabled() {
		return "approval.enabled"
	}
	return "approval.pre_merge.enabled"
}

// alertApprovalMisconfigOnce fires a config_error alert the first time
// submitAsyncApprovalRequest's approvalMgr-nil/pre_merge-disabled branch
// hits a given {PR, reason} pair, deduplicated via alertedApprovalMisconfigs.
// The Parked guard (GH-4596) covers steady-state ticks; this map covers
// fresh cycles that pass the guard again with Parked=false (PR re-registered
// after manual intervention) — without it each cycle would re-alert, or the
// alerts engine's per-rule cooldown would absorb the noise and go silent,
// leaving a parked PR just as invisible as the WARN-only logging GH-4380
// already fixed for approval-submit failures. GH-4597.
func (c *Controller) alertApprovalMisconfigOnce(prState *PRState, reason, missingKey string) {
	key := fmt.Sprintf("%d:%s", prState.PRNumber, reason)

	c.mu.Lock()
	if c.alertedApprovalMisconfigs == nil {
		c.alertedApprovalMisconfigs = make(map[string]bool)
	}
	if c.alertedApprovalMisconfigs[key] {
		c.mu.Unlock()
		return
	}
	c.alertedApprovalMisconfigs[key] = true
	c.mu.Unlock()

	msg := fmt.Sprintf(
		"PR #%d (%s) requires approval (%s) but %s is not set — merge is blocked until an operator fixes config or merges manually",
		prState.PRNumber, c.repoKey(), reason, missingKey,
	)
	if c.alertsEngine == nil {
		c.log.Error("approval_misconfig alert not delivered: SetAlertsEngine was never called",
			"pr", prState.PRNumber, "reason", reason, "missing_config_key", missingKey)
		return
	}
	c.alertsEngine.ProcessEvent(alerts.Event{
		Type:      alerts.EventTypeConfigError,
		TaskID:    fmt.Sprintf("pr-%d-approval-misconfig", prState.PRNumber),
		TaskTitle: fmt.Sprintf("Approval misconfig blocking PR #%d", prState.PRNumber),
		Project:   c.repoKey(),
		Error:     msg,
		Timestamp: time.Now(),
		Metadata: map[string]string{
			"repo":               c.repoKey(),
			"pr":                 strconv.Itoa(prState.PRNumber),
			"issue":              strconv.Itoa(prState.IssueNumber),
			"reason":             reason,
			"missing_config_key": missingKey,
		},
	})
}

// baseMismatchCommentMarker identifies the GH-4872 auto-merge-blocked PR
// comment posted by postBaseMismatchComment, so a re-parked tick doesn't
// scan comment bodies for anything but the marker (mirrors
// misconfigCommentMarker in auto_merger.go).
const baseMismatchCommentMarker = "<!-- pilot-base-mismatch -->"

// baseMismatchReasonPrefix identifies an EscalationReason set by
// parkForBaseMismatch, as opposed to any other cause that shares the same
// Parked flag (e.g. submitAsyncApprovalRequest's misconfig park, GH-4596).
// GH-4911: handleMerging's guard-pass un-park check uses this prefix to
// confirm a residual Parked=true belongs to a now-resolved base mismatch
// before clearing it, so it never clobbers an unrelated, still-active park.
const baseMismatchReasonPrefix = "base branch mismatch:"

// basePivotCommentMarker identifies the GH-4872 "merged sideways" comment
// posted by postBasePivotComment to an issue whose linked PR merged into a
// non-default base outside autopilot's own guarded merge path (external
// merge, or discovered by the recently-merged-PR scanner).
const basePivotCommentMarker = "<!-- pilot-base-pivot -->"

// stackedSupersetCommentMarker identifies the GH-5027/GH-5031 stacked-superset
// PR comment posted by postStackedSupersetComment, mirroring
// baseMismatchCommentMarker so a re-parked tick doesn't re-post it.
const stackedSupersetCommentMarker = "<!-- pilot-stacked-superset -->"

// stackedSupersetReasonPrefix identifies an EscalationReason set by
// parkForStackedSuperset, as opposed to any other cause that shares the same
// Parked flag (e.g. parkForBaseMismatch, or submitAsyncApprovalRequest's
// misconfig park) — mirrors baseMismatchReasonPrefix.
const stackedSupersetReasonPrefix = "stacked on open PR:"

// parkForStackedSuperset holds a PR at StageMerging without merging when
// detectStackedSuperset (GH-5029) finds its head is a strict descendant of
// another still-open PR's head — i.e. this PR was built stacked on top of
// stackedOn's unmerged branch rather than off the default branch directly
// (GH-5027, the #5016/#5017 2026-08-20 incident shape). Reuses the
// parkForBaseMismatch pattern verbatim (GH-5031): hold + label + alert + PR
// comment naming the base PR, with no new state-machine states — Parked and
// EscalationReason are the same fields parkForBaseMismatch uses, just with a
// distinct reason prefix so the two causes never clobber each other's
// one-time side effects (mirrors GH-4909's reason-prefix disambiguation).
// Idempotent via prState.Parked plus prState.EscalationReason, same as
// parkForBaseMismatch.
func (c *Controller) parkForStackedSuperset(ctx context.Context, prState *PRState, stackedOn *PRState) {
	reason := fmt.Sprintf(
		stackedSupersetReasonPrefix+" PR #%d is stacked on open PR #%d — merge that first",
		prState.PRNumber, stackedOn.PRNumber,
	)
	alreadyParkedForThisStack := prState.Parked && prState.EscalationReason == reason
	prState.EscalationReason = reason
	if alreadyParkedForThisStack {
		// Already logged/commented/alerted on a prior tick — stay parked quietly.
		return
	}
	prState.Parked = true
	c.log.Warn("handleMerging: PR is stacked on another open PR's unmerged head — holding instead of auto-merging",
		"pr", prState.PRNumber, "stacked_on_pr", stackedOn.PRNumber)

	if prState.IssueNumber > 0 {
		if err := c.labeler.AddLabels(ctx, c.owner, c.repo, prState.IssueNumber, []string{labelParkedAwaitingApproval}); err != nil {
			c.log.Warn("failed to apply parked-awaiting-approval label for stacked superset",
				"issue", prState.IssueNumber, "pr", prState.PRNumber, "error", err)
		}
	}
	c.alertStackedSupersetOnce(prState.PRNumber, prState.IssueNumber, stackedOn.PRNumber)
	c.postStackedSupersetComment(ctx, prState, stackedOn.PRNumber)
}

// alertStackedSupersetOnce fires an escalation alert the first time autopilot
// holds a pilot/GH-* PR because it is stacked on another still-open PR's
// unmerged head (GH-5027/GH-5031). Deduplicated per "PRNumber:stackedOnPR"
// via alertedStackedSupersets (same pattern as alertBaseMismatchOnce).
func (c *Controller) alertStackedSupersetOnce(prNumber, issueNumber, stackedOnPR int) {
	key := fmt.Sprintf("%d:%d", prNumber, stackedOnPR)

	c.mu.Lock()
	if c.alertedStackedSupersets == nil {
		c.alertedStackedSupersets = make(map[string]bool)
	}
	if c.alertedStackedSupersets[key] {
		c.mu.Unlock()
		return
	}
	c.alertedStackedSupersets[key] = true
	c.mu.Unlock()

	msg := fmt.Sprintf(
		"PR #%d (%s) is stacked on open PR #%d — merge that first; auto-merge is held to avoid squash-absorbing #%d's unmerged content",
		prNumber, c.repoKey(), stackedOnPR, stackedOnPR,
	)
	if c.alertsEngine == nil {
		c.log.Error("stacked_superset alert not delivered: SetAlertsEngine was never called",
			"pr", prNumber, "stacked_on_pr", stackedOnPR)
		return
	}
	c.alertsEngine.ProcessEvent(alerts.Event{
		Type:      alerts.EventTypeEscalation,
		TaskID:    fmt.Sprintf("pr-%d-stacked-superset", prNumber),
		TaskTitle: fmt.Sprintf("PR #%d stacked on open PR #%d", prNumber, stackedOnPR),
		Project:   c.repoKey(),
		Error:     msg,
		Timestamp: time.Now(),
		Metadata: map[string]string{
			"repo":          c.repoKey(),
			"pr":            strconv.Itoa(prNumber),
			"issue":         strconv.Itoa(issueNumber),
			"stacked_on_pr": strconv.Itoa(stackedOnPR),
		},
	})
}

// postStackedSupersetComment posts a single explanatory comment on the PR
// naming the base PR it is stacked on (GH-5027/GH-5031), idempotent via
// stackedSupersetCommentMarker so a PR re-checked every poll tick while
// parked only gets the one-time side effect once (mirrors
// postBaseMismatchComment).
func (c *Controller) postStackedSupersetComment(ctx context.Context, prState *PRState, stackedOnPR int) {
	existing, err := c.ghClient.ListIssueComments(ctx, c.owner, c.repo, prState.PRNumber)
	if err != nil {
		c.log.Warn("postStackedSupersetComment: failed to list PR comments, will post anyway",
			"pr", prState.PRNumber, "error", err)
	} else {
		for _, cmt := range existing {
			if strings.Contains(cmt.Body, stackedSupersetCommentMarker) {
				c.log.Debug("postStackedSupersetComment: already posted, skipping", "pr", prState.PRNumber)
				return
			}
		}
	}

	body := fmt.Sprintf(`%s
🚧 **Merge blocked: stacked on open PR #%d — merge that first**

This PR's branch was built on top of PR #%d's still-open, unmerged branch, rather than off the default branch directly. Auto-merge refuses to land it out of order — merging this PR first would squash-absorb #%d's entire content under this PR's history, exactly the shape that orphaned commit history in a prior incident.

Merge PR #%d first; this PR will resume automatically once that lands.`,
		stackedSupersetCommentMarker, stackedOnPR, stackedOnPR, stackedOnPR, stackedOnPR)

	if _, postErr := c.ghClient.AddPRComment(ctx, c.owner, c.repo, prState.PRNumber, body); postErr != nil {
		c.log.Warn("postStackedSupersetComment: failed to post PR comment",
			"pr", prState.PRNumber, "error", postErr)
	}
}

// parkForBaseMismatch holds a PR at StageMerging without merging when its
// base branch is not the repo's default (GH-4872). Root incident,
// 2026-08-15: ui PR#76 was stacked on pilot/GH-70 (base != main); autopilot
// squash-merged it into that branch, closed the linked issue as delivered,
// and later deleted the stack branch during unrelated cleanup — orphaning
// the merged content with no trace on main. A stacked/mis-based PR under
// autopilot needs a human to decide whether to retarget it at the default
// branch or merge the stack in order; auto-merge must never guess.
// Idempotent via prState.Parked plus prState.EscalationReason — the
// one-time label/alert/comment side effects only fire once per distinct
// park reason, mirroring the submitAsyncApprovalRequest misconfig idiom
// (GH-4596/GH-4597).
//
// GH-4909 (GH-4872 fast-follow, defect 4): Parked is a single flag shared
// with submitAsyncApprovalRequest's unrelated misconfig park (GH-4596). A PR
// parked earlier for a misconfig (Parked=true, EscalationReason naming the
// gate) that later reaches StageMerging and hits a base mismatch must still
// get its own alert/comment — comparing the recorded EscalationReason
// against this call's reason (not just the Parked bool) tells "already
// parked for this exact base mismatch" apart from "parked for something
// else", so each cause alerts once instead of the second cause silently
// inheriting the first park.
func (c *Controller) parkForBaseMismatch(ctx context.Context, prState *PRState, target, defaultBranch string) {
	reason := fmt.Sprintf(
		baseMismatchReasonPrefix+" PR targets %q, not the default branch %q — this looks like a stacked or mis-based PR; a human must retarget it or merge the stack in order",
		target, defaultBranch,
	)
	alreadyParkedForThisMismatch := prState.Parked && prState.EscalationReason == reason
	prState.EscalationReason = reason
	if alreadyParkedForThisMismatch {
		// Already logged/commented/alerted on a prior tick — stay parked quietly.
		return
	}
	prState.Parked = true
	c.log.Warn("handleMerging: PR base is not the default branch — holding instead of auto-merging",
		"pr", prState.PRNumber, "target_branch", target, "default_branch", defaultBranch)

	if prState.IssueNumber > 0 {
		if err := c.labeler.AddLabels(ctx, c.owner, c.repo, prState.IssueNumber, []string{labelParkedAwaitingApproval}); err != nil {
			c.log.Warn("failed to apply parked-awaiting-approval label for base mismatch",
				"issue", prState.IssueNumber, "pr", prState.PRNumber, "error", err)
		}
	}
	c.alertBaseMismatchOnce(prState.PRNumber, prState.IssueNumber, target, defaultBranch, false)
	c.postBaseMismatchComment(ctx, prState, target, defaultBranch)
}

// alertBaseMismatchOnce fires an escalation alert the first time autopilot
// discovers a pilot/GH-* PR whose base is not the repo's default branch —
// either held pre-merge (parkForBaseMismatch) or discovered already merged
// (the isPilotPR scanner path / checkExternalMergeOrClose). Deduplicated per
// "PRNumber:targetBranch" via alertedBaseMismatches (same pattern as
// alertApprovalMisconfigOnce).
func (c *Controller) alertBaseMismatchOnce(prNumber, issueNumber int, target, defaultBranch string, merged bool) {
	key := fmt.Sprintf("%d:%s", prNumber, target)

	c.mu.Lock()
	if c.alertedBaseMismatches == nil {
		c.alertedBaseMismatches = make(map[string]bool)
	}
	if c.alertedBaseMismatches[key] {
		c.mu.Unlock()
		return
	}
	c.alertedBaseMismatches[key] = true
	c.mu.Unlock()

	var msg string
	if merged {
		msg = fmt.Sprintf(
			"PR #%d (%s) merged into %q, not the default branch %q — the linked issue is NOT being marked delivered; a human must check whether the content still needs to land on %q",
			prNumber, c.repoKey(), target, defaultBranch, defaultBranch,
		)
	} else {
		msg = fmt.Sprintf(
			"PR #%d (%s) targets %q, not the default branch %q — auto-merge is held; a human must retarget the PR or merge the stack in order",
			prNumber, c.repoKey(), target, defaultBranch,
		)
	}
	if c.alertsEngine == nil {
		c.log.Error("base_mismatch alert not delivered: SetAlertsEngine was never called",
			"pr", prNumber, "target_branch", target, "merged", merged)
		return
	}
	c.alertsEngine.ProcessEvent(alerts.Event{
		Type:      alerts.EventTypeEscalation,
		TaskID:    fmt.Sprintf("pr-%d-base-mismatch", prNumber),
		TaskTitle: fmt.Sprintf("Base branch mismatch on PR #%d", prNumber),
		Project:   c.repoKey(),
		Error:     msg,
		Timestamp: time.Now(),
		Metadata: map[string]string{
			"repo":           c.repoKey(),
			"pr":             strconv.Itoa(prNumber),
			"issue":          strconv.Itoa(issueNumber),
			"target_branch":  target,
			"default_branch": defaultBranch,
			"merged":         strconv.FormatBool(merged),
		},
	})
}

// postBaseMismatchComment posts a single explanatory comment on the PR
// naming the base mismatch (GH-4872), idempotent via baseMismatchCommentMarker
// so a PR re-checked every poll tick while parked only gets the one-time
// side effect once (mirrors AutoMerger.postMisconfigComment).
func (c *Controller) postBaseMismatchComment(ctx context.Context, prState *PRState, target, defaultBranch string) {
	existing, err := c.ghClient.ListIssueComments(ctx, c.owner, c.repo, prState.PRNumber)
	if err != nil {
		c.log.Warn("postBaseMismatchComment: failed to list PR comments, will post anyway",
			"pr", prState.PRNumber, "error", err)
	} else {
		for _, cmt := range existing {
			if strings.Contains(cmt.Body, baseMismatchCommentMarker) {
				c.log.Debug("postBaseMismatchComment: already posted, skipping", "pr", prState.PRNumber)
				return
			}
		}
	}

	body := fmt.Sprintf(`%s
🚧 **Merge blocked: base branch mismatch**

This PR targets `+"`%s`"+`, not this repo's default branch (`+"`%s`"+`). Auto-merge refuses to land it — merging into a non-default base under autopilot is how a stacked PR's content silently disappears (merged into a branch that later gets deleted, with no trace on `+"`%s`"+`).

A human needs to decide: retarget this PR at `+"`%s`"+`, or merge the stack in order (base first, then this PR) with `+"`gh pr merge %d`"+`.`,
		baseMismatchCommentMarker, target, defaultBranch, defaultBranch, defaultBranch, prState.PRNumber)

	if _, postErr := c.ghClient.AddPRComment(ctx, c.owner, c.repo, prState.PRNumber, body); postErr != nil {
		c.log.Warn("postBaseMismatchComment: failed to post PR comment",
			"pr", prState.PRNumber, "error", postErr)
	}
}

// postBasePivotComment posts a single comment on the linked issue when a
// pilot/GH-* PR is discovered already merged into a non-default base
// (GH-4872) — the content landed, but not where "delivered" implies, so the
// issue is being left open/retryable instead of closed. Idempotent via
// basePivotCommentMarker, same pattern as postBaseMismatchComment.
func (c *Controller) postBasePivotComment(ctx context.Context, issueNumber, prNumber int, target, defaultBranch string) {
	if issueNumber <= 0 {
		return
	}
	existing, err := c.ghClient.ListIssueComments(ctx, c.owner, c.repo, issueNumber)
	if err != nil {
		c.log.Warn("postBasePivotComment: failed to list issue comments, will post anyway",
			"issue", issueNumber, "pr", prNumber, "error", err)
	} else {
		for _, cmt := range existing {
			if strings.Contains(cmt.Body, basePivotCommentMarker) {
				c.log.Debug("postBasePivotComment: already posted, skipping", "issue", issueNumber)
				return
			}
		}
	}

	body := fmt.Sprintf(`%s
⚠️ **Merged sideways — not marked delivered**

PR #%d for this issue merged into `+"`%s`"+`, not this repo's default branch (`+"`%s`"+`). The content did NOT land on `+"`%s`"+`, so this issue is being left open/retryable instead of closed as delivered.

A human needs to check whether `+"`%s`"+` still needs to be merged into `+"`%s`"+`, or the content re-applied.`,
		basePivotCommentMarker, prNumber, target, defaultBranch, defaultBranch, target, defaultBranch)

	if _, postErr := c.ghClient.AddComment(ctx, c.owner, c.repo, issueNumber, body); postErr != nil {
		c.log.Warn("postBasePivotComment: failed to post issue comment", "issue", issueNumber, "pr", prNumber, "error", postErr)
	}
}

// branchIsBaseOfOpenPR reports whether branchName is currently the base
// ("Base.Ref") of any open PR in this repo (GH-4872), and if so, that PR's
// number (GH-5065: callers need to name the blocking PR in their alert, not
// just report "held"). ListPullRequests has no base= filter, so this is a
// client-side scan over all open PRs — cheap at Pilot's PR volumes.
func (c *Controller) branchIsBaseOfOpenPR(ctx context.Context, branchName string) (bool, int, error) {
	openPRs, err := c.ghClient.ListPullRequests(ctx, c.owner, c.repo, "open")
	if err != nil {
		return false, 0, err
	}
	for _, pr := range openPRs {
		if pr.Base.Ref == branchName {
			return true, pr.Number, nil
		}
	}
	return false, 0, nil
}

// safeDeleteBranch deletes branchName unless it is currently the base of
// another open PR (GH-4872) — deleting a stack's base branch out from under
// an open child PR is exactly how the 2026-08-15 incident's merged content
// was orphaned: pilot/GH-70 (already holding ui#76's squashed commit) was
// deleted during unrelated PR#74 cleanup while ui#76 was the only pointer to
// that content. Fail-closed: a failure to even check (transient API error)
// skips the delete this cycle rather than deleting blind, matching the
// non-retry posture the four call sites already had for a failed
// DeleteBranch call. Returns deleted=true only on an actual successful
// delete, so callers can tell "held" apart from "API error" apart from
// "deleted" without duplicating the check.
func (c *Controller) safeDeleteBranch(ctx context.Context, branchName string, prNumber int) (deleted bool, err error) {
	if branchName == "" {
		return false, nil
	}
	isBase, blockingPR, checkErr := c.branchIsBaseOfOpenPR(ctx, branchName)
	if checkErr != nil {
		c.log.Warn("safeDeleteBranch: failed to check whether branch is the base of an open PR — skipping delete this cycle (fail-closed)",
			"branch", branchName, "pr", prNumber, "error", checkErr)
		return false, nil
	}
	if isBase {
		c.log.Warn("safeDeleteBranch: refusing to delete branch — it is the base of another open PR",
			"branch", branchName, "pr", prNumber, "blocking_pr", blockingPR)
		c.alertBranchDeleteHeldOnce(branchName, prNumber, blockingPR)
		return false, nil
	}
	if err := c.ghClient.DeleteBranch(ctx, c.owner, c.repo, branchName); err != nil {
		return false, err
	}
	return true, nil
}

// retargetDescendants closes the stacked-PR resume loop (GH-5071 — PR#5068
// residual): GitHub only auto-retargets a child PR onto the repo's default
// branch when its current base branch is DELETED, but safeDeleteBranch
// (GH-4872, just above) refuses that delete while any open PR still targets
// the branch. In a fully autopilot-managed stack that's a deadlock: base
// merges -> branch delete refused (descendant still targets it) -> no
// GitHub-side retarget ever fires -> the descendant's WaitingCI un-park
// guard (which watches TargetBranch) never sees a change and the PR parks
// forever, waiting for a human to intervene. The 2026-08-21 incident only
// recovered because an operator merged the base by hand and GitHub happened
// to retarget on the branch delete that followed.
//
// Call this BEFORE safeDeleteBranch on any branch that has just genuinely
// merged: it retargets every open PR based on branchName onto
// defaultBranch, so safeDeleteBranch's own branchIsBaseOfOpenPR check finds
// no dependents left and the delete proceeds normally.
//
// Scoped to any open PR with this base, not just activePRs-tracked ones —
// an untracked descendant would otherwise permanently block the branch
// delete the same way, which defeats the point of this fix.
//
// Best-effort / fail-open: a retarget failure is logged as a WARN and
// otherwise ignored here — the caller's subsequent safeDeleteBranch call
// re-checks independently and will refuse the delete + fire the existing
// blocking_pr alert (PR#5069) exactly as it did before this fix, so a
// flaky retarget degrades to today's behavior rather than forcing a delete
// that would orphan the still-blocked descendant's content.
func (c *Controller) retargetDescendants(ctx context.Context, branchName, defaultBranch string) {
	if branchName == "" || defaultBranch == "" || branchName == defaultBranch {
		return
	}
	openPRs, err := c.ghClient.ListPullRequests(ctx, c.owner, c.repo, "open")
	if err != nil {
		c.log.Warn("retargetDescendants: failed to list open PRs — skipping retarget this cycle, safeDeleteBranch will fail-closed as before",
			"branch", branchName, "error", err)
		return
	}
	for _, pr := range openPRs {
		if pr.Base.Ref != branchName {
			continue
		}
		if err := c.retargetPR(ctx, pr.Number, defaultBranch); err != nil {
			c.log.Warn("retargetDescendants: failed to retarget descendant PR off merged base branch — safeDeleteBranch will refuse the delete and alert as before",
				"branch", branchName, "descendant_pr", pr.Number, "default_branch", defaultBranch, "error", err)
			continue
		}
		c.log.Info("retargetDescendants: retargeted descendant PR off merged base branch",
			"branch", branchName, "descendant_pr", pr.Number, "default_branch", defaultBranch)
	}
}

// retargetPR moves an open PR onto newBase via GitHub's updatePullRequest
// GraphQL mutation. The studio-sdk client this controller is built against
// (ghClient) has no REST helper for changing a PR's base branch, so this
// goes directly through the already-exported ExecuteGraphQL path the same
// client uses elsewhere (epic_reconcile.go's sub-issue linking, the project
// board sync). It first resolves the PR's own GraphQL node ID with a plain
// query by number — deliberately not reusing GetIssueNodeID's REST
// issues-endpoint lookup (built for actual issues, not PRs) — then issues
// the mutation. Both round trips share ctx's deadline/cancellation.
func (c *Controller) retargetPR(ctx context.Context, prNumber int, newBase string) error {
	const idQuery = `query($owner: String!, $repo: String!, $number: Int!) {
		repository(owner: $owner, name: $repo) {
			pullRequest(number: $number) { id }
		}
	}`
	var idResult struct {
		Repository struct {
			PullRequest struct {
				ID string `json:"id"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	if err := c.ghClient.ExecuteGraphQL(ctx, idQuery, map[string]interface{}{
		"owner":  c.owner,
		"repo":   c.repo,
		"number": prNumber,
	}, &idResult); err != nil {
		return fmt.Errorf("resolve node id for PR #%d: %w", prNumber, err)
	}
	nodeID := idResult.Repository.PullRequest.ID
	if nodeID == "" {
		return fmt.Errorf("PR #%d returned empty node id", prNumber)
	}

	const mutation = `mutation($id: ID!, $base: String!) {
		updatePullRequest(input: {pullRequestId: $id, baseRefName: $base}) {
			pullRequest { number }
		}
	}`
	if err := c.ghClient.ExecuteGraphQL(ctx, mutation, map[string]interface{}{
		"id":   nodeID,
		"base": newBase,
	}, nil); err != nil {
		return fmt.Errorf("retarget PR #%d to %q: %w", prNumber, newBase, err)
	}
	return nil
}

// alertBranchDeleteHeldOnce fires an escalation alert the first time
// safeDeleteBranch refuses to delete a given branch because it is the base
// of another open PR (GH-4872), deduplicated per branch name via
// alertedBranchDeleteHolds — safeDeleteBranch is called from four
// independent cleanup sites, any of which could re-offer the same branch
// for deletion before the underlying stack is resolved. blockingPR is the
// open PR currently based on branchName (from branchIsBaseOfOpenPR) — named
// explicitly (GH-5065) so the alert tells a human which PR to look at
// instead of just naming the cleanup PR that got held.
func (c *Controller) alertBranchDeleteHeldOnce(branchName string, prNumber, blockingPR int) {
	c.mu.Lock()
	if c.alertedBranchDeleteHolds == nil {
		c.alertedBranchDeleteHolds = make(map[string]bool)
	}
	if c.alertedBranchDeleteHolds[branchName] {
		c.mu.Unlock()
		return
	}
	c.alertedBranchDeleteHolds[branchName] = true
	c.mu.Unlock()

	msg := fmt.Sprintf(
		"refused to delete branch %q (from PR #%d cleanup) because it is the base of open PR #%d in %s — deleting it would orphan that PR's content the same way GH-4872 did",
		branchName, prNumber, blockingPR, c.repoKey(),
	)
	if c.alertsEngine == nil {
		c.log.Error("branch_delete_held alert not delivered: SetAlertsEngine was never called", "branch", branchName, "pr", prNumber, "blocking_pr", blockingPR)
		return
	}
	c.alertsEngine.ProcessEvent(alerts.Event{
		Type:      alerts.EventTypeEscalation,
		TaskID:    fmt.Sprintf("branch-%s-delete-held", branchName),
		TaskTitle: fmt.Sprintf("Branch delete held: %s is the base of an open PR", branchName),
		Project:   c.repoKey(),
		Error:     msg,
		Timestamp: time.Now(),
		Metadata: map[string]string{
			"repo":        c.repoKey(),
			"branch":      branchName,
			"pr":          strconv.Itoa(prNumber),
			"blocking_pr": strconv.Itoa(blockingPR),
		},
	})
}

// alertUnresolvableBaseOnce fires an escalation alert the first time
// handleMerging cannot resolve a PR's base branch at all — TargetBranch is
// empty and the re-read GetPullRequest call either failed or came back with
// an empty Base.Ref (GH-4909, GH-4872 fast-follow item 3). Before this,
// that condition only produced a per-tick Warn log, so a PR wedged this way
// held silently forever with nothing but daemon logs to notice it.
// Deduplicated per PR number via alertedUnresolvableBase (same pattern as
// alertBranchDeleteHeldOnce).
func (c *Controller) alertUnresolvableBaseOnce(prNumber, issueNumber int, readErr error) {
	c.mu.Lock()
	if c.alertedUnresolvableBase == nil {
		c.alertedUnresolvableBase = make(map[int]bool)
	}
	if c.alertedUnresolvableBase[prNumber] {
		c.mu.Unlock()
		return
	}
	c.alertedUnresolvableBase[prNumber] = true
	c.mu.Unlock()

	msg := fmt.Sprintf(
		"PR #%d (%s) has no known base branch and re-reading it from GitHub failed — auto-merge is held with nothing to verify the base-branch guard against; a human must check the PR",
		prNumber, c.repoKey(),
	)
	if readErr != nil {
		msg = fmt.Sprintf("%s (error: %v)", msg, readErr)
	}
	if c.alertsEngine == nil {
		c.log.Error("unresolvable_base alert not delivered: SetAlertsEngine was never called", "pr", prNumber)
		return
	}
	c.alertsEngine.ProcessEvent(alerts.Event{
		Type:      alerts.EventTypeEscalation,
		TaskID:    fmt.Sprintf("pr-%d-unresolvable-base", prNumber),
		TaskTitle: fmt.Sprintf("Unresolvable base branch on PR #%d", prNumber),
		Project:   c.repoKey(),
		Error:     msg,
		Timestamp: time.Now(),
		Metadata: map[string]string{
			"repo":  c.repoKey(),
			"pr":    strconv.Itoa(prNumber),
			"issue": strconv.Itoa(issueNumber),
		},
	})
}

// evictPersistFailedPR drops a PR that has failed to persist
// persistFailureEvictThreshold times in a row from in-memory tracking, and
// records it in persistFailedPRs so reconcileOrphanPRs/restorePilotPRs won't
// immediately re-adopt it (GH-4053). Unlike a normal removePR, it does not
// attempt any GitHub-side cleanup — the row is unpersistable, not resolved,
// and a stuck PR should escalate for human attention (the alert already
// fired), not have its branch/labels touched based on incomplete state.
//
// persistRemovePR issues a plain DELETE (no ON CONFLICT clause), so it is
// expected to succeed even when the upsert path that got the PR into this
// state cannot — clearing the stuck row is the same one-time reconciliation
// a human would otherwise run by hand.
//
// GH-5430: a PR registered via OnPRCreatedForFixIssue already consumed its
// runner-side borrowed-branch registry entry destructively the moment
// FixIssueForBranch matched it (see that method's doc) — well before this
// eviction, and well before persistence ever had a chance to succeed. If
// eviction is the only outcome, that entry is gone for good and no later
// reconciler tick could ever rediscover the fix issue for this branch again,
// orphaning the PR permanently (PR #5427 follow-up gap #1). Re-recording it
// here — keyed the same way RecordBorrowedBranch's original caller keyed it,
// "GH-<fix issue>" -> BranchName — restores exactly what a later
// FixIssueForBranch(BranchName) needs to re-adopt this PR once
// persistFailureReadoptCooldown lets reconcileOrphanPRs try again.
func (c *Controller) evictPersistFailedPR(prNumber int) {
	c.mu.Lock()
	prState := c.activePRs[prNumber]
	delete(c.activePRs, prNumber)
	delete(c.prFailures, prNumber)
	delete(c.recordedMerges, prNumber)
	if c.persistFailedPRs == nil {
		c.persistFailedPRs = make(map[int]time.Time)
	}
	c.persistFailedPRs[prNumber] = time.Now()
	c.mu.Unlock()

	c.persistRemovePR(prNumber)
	c.removePRFailures(prNumber)

	if prState != nil && prState.RegisteredViaFixIssue && c.borrowedBranchLookup != nil {
		taskID := fmt.Sprintf("GH-%d", prState.IssueNumber)
		// GH-5432: fromPR is passed as 0 here, not the real origin PR number
		// — PRState doesn't carry it (OnPRCreatedForFixIssue's originIssue
		// param is an *issue* number, kept for logging only, and is never
		// stored on PRState). That's safe for this call specifically: the
		// re-recorded entry's only intended consumer is
		// reconcileOrphanPRs -> FixIssueForBranch(BranchName) (see the
		// doc comment above), whose destructive-read implementation
		// (runner.go) never inspects fromPR — only RecordBorrowedBranch's
		// *other* caller (handlers.go, at original dispatch time) needs
		// fromPR > 0, to satisfy githubOnPRCreatedHandler's BorrowedBranch
		// gate for a brand-new PR-created webhook event. This PR's
		// PR-created event already fired once before eviction, so that gate
		// will not see this entry again.
		c.borrowedBranchLookup.RecordBorrowedBranch(taskID, prState.BranchName, 0)
		c.log.Info("evictPersistFailedPR: re-recorded borrowed-branch registry entry so a later reconciler tick can re-adopt this fix-issue PR",
			"pr", prNumber, "fix_issue", prState.IssueNumber, "branch", prState.BranchName)
	}

	c.log.Error("evicted PR after repeated persist failures — state store cannot save this PR's row",
		"pr", prNumber, "repo", c.repoKey(), "threshold", persistFailureEvictThreshold)
}

// recentlyEvictedForPersistFailure reports whether prNumber was evicted by
// evictPersistFailedPR within persistFailureReadoptCooldown, so orphan-PR
// adoption (reconciler sweep and startup scan) can skip it instead of
// re-registering a PR whose row the state store just proved it cannot save
// (GH-4053).
func (c *Controller) recentlyEvictedForPersistFailure(prNumber int) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	evictedAt, ok := c.persistFailedPRs[prNumber]
	if !ok {
		return false
	}
	return time.Since(evictedAt) < persistFailureReadoptCooldown
}

// closedOriginSkipRecord is the memoized value for Controller.closedOriginSkip
// — see that field's doc for the GetIssue/Warn cost it exists to avoid
// (GH-5425).
type closedOriginSkipRecord struct {
	originIssue int
	decidedAt   time.Time
}

// closedOriginSkipDecision reports whether prNumber's closed-origin skip was
// already memoized by a prior reconcileOrphanPRs tick, so the caller can log
// at Debug and skip the GetIssue call instead of repeating the Warn every
// tick (GH-5425).
func (c *Controller) closedOriginSkipDecision(prNumber int) (rec closedOriginSkipRecord, ok bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	rec, ok = c.closedOriginSkip[prNumber]
	return rec, ok
}

// recordClosedOriginSkip memoizes prNumber's closed-origin skip decision so
// later reconcileOrphanPRs ticks don't re-issue the GetIssue call or the Warn
// log for the same PR (GH-5425).
func (c *Controller) recordClosedOriginSkip(prNumber, originIssue int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closedOriginSkip == nil {
		c.closedOriginSkip = make(map[int]closedOriginSkipRecord)
	}
	c.closedOriginSkip[prNumber] = closedOriginSkipRecord{originIssue: originIssue, decidedAt: time.Now()}
}

// clearClosedOriginSkip drops prNumber's memoized skip decision, if any. It
// is called the moment a PR leaves the untracked set the memo applies to —
// either a later tick registers it (e.g. under a fix issue found via the
// borrowed-branch registry) or the PR itself closes — so a stale memo can
// never block a legitimate registration (GH-5425).
func (c *Controller) clearClosedOriginSkip(prNumber int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.closedOriginSkip, prNumber)
}

// pruneClosedOriginSkip drops every memoized skip decision whose PR is not
// in openPRs, the set of currently open pilot/ PR numbers reconcileOrphanPRs
// just fetched. A PR absent from that set has closed since it was memoized,
// so the entry is stale — bounds closedOriginSkip to open PRs only (GH-5425).
func (c *Controller) pruneClosedOriginSkip(openPRs map[int]struct{}) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for prNumber := range c.closedOriginSkip {
		if _, ok := openPRs[prNumber]; !ok {
			delete(c.closedOriginSkip, prNumber)
		}
	}
}

// closedOriginRecheckCadence bounds how often reconcileOrphanPRs revalidates
// each closedOriginSkip memo entry against GitHub's current issue state —
// GH-5430 (PR #5427 follow-up gap #3). The memo (GH-5425) intentionally never
// expires on its own — pruneClosedOriginSkip only drops it once the PR itself
// closes — so a PR memoized while its origin issue was closed stays skipped
// forever even if a human later reopens that issue to continue the work by
// hand. Revalidating every tick would defeat the whole point of the memo (the
// GetIssue call + Warn log it exists to avoid), so instead every 30th tick —
// about 30 minutes at the reconciler's 60s sweep interval — pays that cost
// once per memoized PR to check whether it should be dropped.
const closedOriginRecheckCadence = 30

// revalidateClosedOriginSkip re-fetches the origin issue for every memoized
// closedOriginSkip entry and drops the memo if that issue is open again —
// GH-5430. Called by reconcileOrphanPRs every closedOriginRecheckCadence
// ticks, before it iterates the current open-PR list, so a dropped memo is
// re-evaluated for registration in the very same tick that revalidated it.
func (c *Controller) revalidateClosedOriginSkip(ctx context.Context) {
	c.mu.RLock()
	origins := make(map[int]int, len(c.closedOriginSkip))
	for prNumber, rec := range c.closedOriginSkip {
		origins[prNumber] = rec.originIssue
	}
	c.mu.RUnlock()

	for prNumber, originIssue := range origins {
		issue, err := c.ghClient.GetIssue(ctx, c.owner, c.repo, originIssue)
		if err != nil {
			c.log.Warn("reconciler: closed-origin memo revalidation failed to fetch origin issue, leaving memo in place",
				"pr", prNumber, "origin_issue", originIssue, "error", err)
			continue
		}
		if issue != nil && issue.State == github.StateOpen {
			c.log.Info("reconciler: origin issue was reopened — dropping closed-origin skip memo so this PR is re-checked for registration",
				"pr", prNumber, "origin_issue", originIssue,
			)
			c.clearClosedOriginSkip(prNumber)
		}
	}
}

// persistRemovePR removes a PR state from the store if available.
func (c *Controller) persistRemovePR(prNumber int) {
	if c.stateStore == nil {
		return
	}
	if err := c.stateStore.RemovePRState(c.repoKey(), prNumber); err != nil {
		c.log.Warn("failed to remove persisted PR state", "pr", prNumber, "error", err)
	}
}

// executionEventStageFor maps a PRStage to the memory.Stage recorded in the
// execution-events audit trail. ok is false for stages with no audit-trail
// equivalent, so callers skip the write instead of logging noise for those
// transitions.
func executionEventStageFor(prStage PRStage) (memory.Stage, bool) {
	switch prStage {
	case StageWaitingCI:
		// GH-4130: persist CI-wait entry so it survives restarts — previously
		// only the in-memory PRState.CIWaitStartedAt (types.go:728) tracked this,
		// which reset to zero on every daemon restart.
		return memory.StageWaitingCI, true
	case StageCIPassed:
		return memory.StageCIPassed, true
	case StageCIFailed:
		return memory.StageCIFailed, true
	case StageAwaitApproval:
		return memory.StageAwaitingApproval, true
	case StageMerged:
		return memory.StageMerged, true
	case StageFailed:
		return memory.StageFailed, true
	default:
		return "", false
	}
}

// recordExecutionEvent writes a best-effort audit-trail entry for prState's
// current stage to the execution_events table (GH-3847). It resolves the
// execution row via the same "GH-<issue>" task ID used for approval
// persistence, so it survives autopilot's own PR-state-row cleanup — the
// event is keyed off executions.id, not the PR state row that gets deleted
// after a successful merge. The insert itself delegates to
// memory.Store.RecordExecutionEvent (GH-4244), the same validate-first
// chokepoint the executor-package wrappers use, so this is the last of the
// four recordExecutionEvent implementations to share it.
//
// Failures (no memory store wired, no matching execution row, insert error)
// are logged and swallowed: the audit trail is a diagnostic aid, not load-
// bearing for the state machine, so a lookup miss must never fail the PR's
// processing cycle.
//
// previousStage is the PR's stage immediately before this transition, as
// captured by the caller's own transition detector (ProcessPR's
// previousStage local, see the switch above) — never re-derived from
// prState.Stage here, since by call time prState.Stage has already been
// mutated to the new stage. GH-5073: it gates the StageFailed reclassify
// below to pre-merge transitions only.
func (c *Controller) recordExecutionEvent(prState *PRState, previousStage PRStage, stage memory.Stage, detail string) {
	if c.memoryStore == nil {
		return
	}

	taskID := fmt.Sprintf("GH-%d", prState.IssueNumber)
	if prState.IssueNumber == 0 {
		taskID = fmt.Sprintf("PR-%d", prState.PRNumber)
	}

	exec, err := c.memoryStore.GetLatestExecutionByTaskID(taskID, c.projectPath)
	if err != nil {
		c.log.Warn("execution audit trail: no execution row for task, skipping event",
			"pr", prState.PRNumber, "task_id", taskID, "stage", stage, "error", err)
		return
	}

	if err := c.memoryStore.RecordExecutionEvent(exec.ID, stage, detail); err != nil {
		c.log.Warn("execution audit trail: failed to insert execution event",
			"pr", prState.PRNumber, "execution_id", exec.ID, "stage", stage, "error", err)
	}

	// GH-4620: StageFailed is a terminal PR outcome, but the audit-trail
	// insert above never finalizes executions.status — that left the source
	// execution row orphaned as "running" until the 2h stale-running sweep
	// evicted it (companion incident to #4619's takeover-path finalize).
	// Merge already self-heals via SelfHealExecutionAfterMerge (selfHealTask);
	// this is the failed-side counterpart. CAS-guarded so a row that already
	// reached a terminal status (e.g. "completed" via a race with another
	// writer) is left untouched.
	if stage == memory.StageFailed {
		if _, err := c.memoryStore.UpdateExecutionStatusIfNotTerminal(exec.ID, "failed", detail); err != nil {
			c.log.Warn("execution audit trail: failed to finalize execution row on StageFailed",
				"pr", prState.PRNumber, "execution_id", exec.ID, "error", err)
		}

		// GH-5067: a row that already reached "completed" (opening a PR is
		// enough per HasCompletedExecution's definition — merging is not
		// required) survives the CAS-guarded finalize above untouched, since
		// "completed" is itself a terminal status. Left alone, that row keeps
		// vouching for delivered work forever: confirmed live 2026-08-21 when
		// GH-5053's label-clear retry silently no-op'd at the dispatch guard
		// because HasCompletedExecution/HasTerminalCompletion still trusted
		// the stale "completed" row from the PR that later died in autopilot.
		// ReclassifyCompletionAsFailed only touches genuine completed rows
		// (status='completed', no error, commit/PR deliverable) — a no-op
		// when the row was already reclassified or never reached "completed"
		// in the first place. A later merge (human recovery PR, retried
		// issue) heals it back via SelfHealExecutionAfterMerge, same as the
		// GH-3818/D10 notifyExternalClose reclassify this mirrors for PRs
		// that die without ever being closed on GitHub.
		//
		// GH-5073: PR#5070 fired this unconditionally on every StageFailed
		// entry, including the post-merge ones — StagePostMergeCI CI
		// failures/timeouts/config mismatches and a failed release
		// (escalateReleasingFailed). Those demote the ledger row of a PR
		// that already merged: the work shipped, and a post-merge pipeline
		// failure is a different fact than delivery failure (already
		// alerted on its own paths). Self-healing exists
		// (ScanRecentlyMergedPRs' 30-min ticker, the startup 72h sweep) but
		// leaves a transient reverse-direction honesty gap outside that
		// window — HasCompletedExecution/history would report undelivered
		// for work that is, in fact, merged. Skip the reclassify (not the
		// CAS finalize above, which keeps its GH-4620 behavior unchanged)
		// whenever the PR was already past merge before this StageFailed
		// transition.
		if previousStage == StageMerged || previousStage == StagePostMergeCI || previousStage == StageReleasing {
			c.log.Info("execution audit trail: skipping ledger reclassify on StageFailed — PR already shipped (post-merge stage)",
				"pr", prState.PRNumber, "task_id", taskID, "previous_stage", previousStage)
		} else if err := c.memoryStore.ReclassifyCompletionAsFailed(taskID, c.projectPath, detail); err != nil {
			c.log.Warn("execution audit trail: failed to reclassify completed ledger row on StageFailed",
				"pr", prState.PRNumber, "task_id", taskID, "error", err)
		}
	}
}

// persistPRFailures saves per-PR failure state to the store if available.
func (c *Controller) persistPRFailures(prNumber int, state *prFailureState) {
	if c.stateStore == nil {
		return
	}
	if err := c.stateStore.SavePRFailures(c.repoKey(), prNumber, state.FailureCount, state.LastFailureTime); err != nil {
		c.log.Warn("failed to persist PR failure state", "pr", prNumber, "error", err)
	}
}

// removePRFailures removes per-PR failure state from the store if available.
func (c *Controller) removePRFailures(prNumber int) {
	if c.stateStore == nil {
		return
	}
	if err := c.stateStore.RemovePRFailures(c.repoKey(), prNumber); err != nil {
		c.log.Warn("failed to remove PR failure state", "pr", prNumber, "error", err)
	}
}

// RestoreState loads PR states and per-PR failures from the persistent store.
// If state is found in the store, ScanExistingPRs is unnecessary.
// Returns the number of restored PRs.
func (c *Controller) RestoreState() (int, error) {
	if c.stateStore == nil {
		return 0, nil
	}

	// Restore PR states
	states, err := c.stateStore.LoadAllPRStates(c.repoKey())
	if err != nil {
		return 0, fmt.Errorf("failed to load PR states: %w", err)
	}

	c.mu.Lock()
	for _, pr := range states {
		// Skip terminal states — they shouldn't be active. Exception
		// (GH-4807): a PR parked via a platform-outage breaker hold
		// (BreakerHoldActive, see handleCIFailed / ReDriveBreakerHeldPRs) is
		// not truly terminal — it's waiting for the breaker to close so it
		// can be re-driven back into StageWaitingCI. Without this exception,
		// a daemon restart mid-outage (the 2026-08-06 GitHub Actions outage
		// restarted the daemon while PRs were held) permanently strands
		// every held PR: breaker_hold_active survives in SQLite, but the row
		// never re-enters c.activePRs, and ReDriveBreakerHeldPRs only scans
		// c.activePRs — so the hold can never be released. Every other
		// StageFailed row keeps the unconditional skip.
		//
		// GH-5644: the same applies to HoldActive (escalateAndHold, redriven
		// by redriveHeldPR on a new head) and RebaseHoldActive
		// (reAdoptHeldRebasePR): both only run on tracked PRs, so a held PR
		// fixed after a daemon restart (every daily train) was stranded.
		if pr.Stage == StageFailed {
			var heldBy string
			switch {
			case pr.BreakerHoldActive:
				heldBy = "BreakerHoldActive"
			case pr.HoldActive:
				heldBy = "HoldActive"
			case pr.RebaseHoldActive:
				heldBy = "RebaseHoldActive"
			case pr.CITimeoutHoldActive:
				// GH-6327: held after a CI timeout with no check reported;
				// redriveCITimeoutHeldPR only runs on tracked PRs.
				heldBy = "CITimeoutHoldActive"
			case pr.ApprovalRejectNotified:
				// GH-6316: a PR failed by a rejected/expired merge approval
				// told its readers "close it to let Pilot retry"; that only
				// happens on a tracked PR (processOnePR → notifyExternalClose),
				// so a close after a restart left the issue pilot-failed.
				heldBy = "ApprovalRejectNotified"
			default:
				continue
			}
			c.log.Info("RestoreState: rehydrating held PR",
				"pr", pr.PRNumber, "stage", pr.Stage, "hold", heldBy)
		}
		// GH-4331: a scope carrier whose scope-release row already resolved
		// terminal (failed/done) between its last persist and this restart
		// must not be rehydrated — re-ticking it would re-run
		// handleScopeReleaseFailure against a row MarkScopeReleasePending's
		// terminal guard now refuses to touch, bouncing forever without ever
		// re-registering through startPendingScopeReleases (the zombie-carrier
		// class identified in GH-4331's RCA).
		if pr.ScopeKey != "" && c.stateStore != nil {
			if row, err := c.stateStore.GetScopeRelease(c.repoKey(), pr.ScopeKey); err != nil {
				c.log.Warn("RestoreState: failed to check scope release state, rehydrating carrier anyway",
					"pr", pr.PRNumber, "scope", pr.ScopeKey, "error", err)
			} else if row != nil && (row.State == "failed" || row.State == "done") {
				c.log.Info("RestoreState: skipping rehydration of carrier for terminal scope release",
					"pr", pr.PRNumber, "scope", pr.ScopeKey, "scope_state", row.State)
				// GH-4646 (cosmetic follow-through): a skipped-rehydration row
				// would otherwise never leave autopilot_pr_state — it's not
				// re-added to activePRs here, so nothing will ever call
				// removePR's DELETE for it, and it lingers in the dashboard's
				// non-released panel indefinitely (observed: 439/443/446/476/
				// 103/104). Its scope already resolved terminal, so the row
				// carries no further information; reconcile it away now.
				if err := c.stateStore.RemovePRState(c.repoKey(), pr.PRNumber); err != nil {
					c.log.Warn("RestoreState: failed to reconcile stale terminal-scope PR state row",
						"pr", pr.PRNumber, "scope", pr.ScopeKey, "error", err)
				}
				continue
			}
		}
		c.activePRs[pr.PRNumber] = pr
	}
	c.mu.Unlock()

	// Restore per-PR failures
	prFailures, err := c.stateStore.LoadAllPRFailures(c.repoKey())
	if err != nil {
		c.log.Warn("failed to load per-PR failure states", "error", err)
	} else {
		c.mu.Lock()
		for prNum, state := range prFailures {
			c.prFailures[prNum] = state
		}
		c.mu.Unlock()
	}

	restored := len(states)
	if restored > 0 {
		c.log.Info("restored autopilot state from SQLite",
			"pr_states", restored,
			"pr_failures", len(prFailures),
		)
	}

	return restored, nil
}

// SetOnIssueDone registers a callback invoked after a PR merges and pilot-done
// is applied. The callback receives the issue number and should mark it as
// processed in every active poller so the merge→done window cannot trigger
// phantom re-dispatch. GH-3271.
func (c *Controller) SetOnIssueDone(fn func(issueNumber int)) {
	c.onIssueDone = fn
}

// SetAdapterHealth wires the adapter health registry so a token that cannot
// read CI shows on the status route as an unhealthy github adapter (GH-6304).
func (c *Controller) SetAdapterHealth(h adapterDegrader) {
	c.adapterHealth = h
}

// markCIReadable clears the degraded github adapter mark this controller set
// for ErrCIUnreadable, after a successful CI read (GH-6304).
func (c *Controller) markCIReadable() {
	if c.adapterHealth != nil && c.ciUnreadable.CompareAndSwap(true, false) {
		c.adapterHealth.ClearDegraded(githubAdapterName)
	}
}

// SetAlertsEngine wires an alert sink into the controller so future work
// (post-tag release verification, GH-3927) can call c.alertsEngine.ProcessEvent
// instead of silently dropping alert-worthy events. Nil disables alerting for
// this controller. Must be called once at startup, before Run(), same as
// SetOnIssueDone above. GH-3954.
func (c *Controller) SetAlertsEngine(engine alertSink) {
	c.alertsEngine = engine
	if c.feedbackLoop != nil {
		c.feedbackLoop.SetAlertsEngine(engine)
	}
}

// OnPRCreated registers a new PR for autopilot processing.
//
// GH-3828: the orphan-reconciler (60s sweep) and the normal poller callback
// path both race to register the same PR — the reconciler's tracked-check and
// its OnPRCreated call are two separate lock acquisitions, so a callback can
// land in between and register the PR first. Without a check here, the
// second caller would silently overwrite the first's *PRState (discarding any
// progress already made — CI wait state, escalation reason, a submitted
// approval request) and restart the whole pipeline, producing duplicate
// approval requests and duplicate "PR merged" comments. Registration must
// therefore be idempotent at the source of truth (the activePRs map, under
// c.mu), not just at each caller's pre-check.
func (c *Controller) OnPRCreated(prNumber int, prURL string, issueNumber int, headSHA string, branchName string, issueNodeID string) {
	// GH-5409: defence in depth against a caller trusting a foreign/wrong
	// issueNumber for this PR (e.g. a race elsewhere mis-pairs a PR event
	// with the wrong issue). Every issue this PR could legitimately close or
	// comment on downstream (handleMerging, closeParentNow, etc.) hangs off
	// prState.IssueNumber, which is set from this parameter — refuse to
	// register a confirmed mismatch rather than let autopilot act on the
	// wrong issue when this PR later merges.
	//
	// GH-5413: this guard assumes the branch always encodes the SAME issue as
	// the caller's issueNumber. Fix/revision issues break that assumption by
	// design — resolveAutopilotFixBranch (cmd/pilot/handlers.go) makes a fix
	// issue F run on its origin PR's branch, which is named after the ORIGIN
	// issue O. A caller that has independently verified this is a legitimate
	// borrowed-branch dispatch (not a mis-paired event) must call
	// OnPRCreatedForFixIssue instead, which bypasses this check on purpose.
	if issueNumber != 0 {
		if branchIssue, ok := parsePilotGHBranch(branchName); ok && branchIssue != issueNumber {
			c.log.Warn("OnPRCreated: branch encodes a different issue than the caller claims — skipping registration",
				"pr", prNumber,
				"claimed_issue", issueNumber,
				"branch", branchName,
				"branch_issue", branchIssue,
			)
			return
		}
	}

	c.registerPR(prNumber, prURL, issueNumber, headSHA, branchName, issueNodeID, false)
}

// OnPRCreatedForFixIssue registers prNumber under fixIssue even though
// branchName encodes originIssue's number, not fixIssue's — GH-5413 (PR
// #5412 follow-up). resolveAutopilotFixBranch (cmd/pilot/handlers.go) makes a
// fix/revision issue continue its origin PR's branch on purpose (the
// autopilot-meta footer flow, decision memory "Pilot never reads GH
// comments", precedent #5261), so a branch/issue mismatch here is expected,
// not evidence of a mis-paired event the way it is for OnPRCreated's guard
// (GH-5409). Callers must only use this entry point when they have
// independently verified the borrowed-branch dispatch (e.g. the dispatched
// task carried FromPR > 0) — it intentionally skips OnPRCreated's mismatch
// check. originIssue is accepted purely for logging/traceability; the PR is
// always tracked under fixIssue, with branchName recorded unchanged.
func (c *Controller) OnPRCreatedForFixIssue(prNumber int, prURL string, fixIssue int, originIssue int, headSHA string, branchName string, issueNodeID string) {
	c.log.Info("OnPRCreatedForFixIssue: registering PR under fix issue on a borrowed origin branch",
		"pr", prNumber,
		"fix_issue", fixIssue,
		"origin_issue", originIssue,
		"branch", branchName,
	)
	c.registerPR(prNumber, prURL, fixIssue, headSHA, branchName, issueNodeID, true)
}

// SetPlaneLink records the Plane project and work item of a tracked PR's
// task (GH-6739) and persists it, so the merge step can find the work item
// after a daemon restart — a Plane branch name holds only the sequence
// number. Returns false (and changes nothing) when the PR is not tracked or
// either ID is empty; true once the link is stored.
func (c *Controller) SetPlaneLink(prNumber int, projectID, workItemID string) bool {
	if projectID == "" || workItemID == "" {
		return false
	}
	c.mu.Lock()
	prState, ok := c.activePRs[prNumber]
	c.mu.Unlock()
	if !ok {
		return false
	}

	// TASK-324: persistPRState requires prState.mu; c.mu is released first so
	// the prState.mu -> c.mu ordering holds.
	prState.mu.Lock()
	prState.PlaneProjectID = projectID
	prState.PlaneWorkItemID = workItemID
	c.persistPRState(prState)
	prState.mu.Unlock()

	c.log.Info("Plane work item linked to PR",
		"pr", prNumber,
		"plane_project_id", projectID,
		"plane_work_item_id", workItemID,
	)
	return true
}

// registerPR holds the shared registration body for OnPRCreated and
// OnPRCreatedForFixIssue (GH-5413) — every check below applies identically
// regardless of which caller verified issueNumber is correct for this PR.
// viaFixIssue records whether the caller is OnPRCreatedForFixIssue, so a
// later persist failure knows whether to re-record the borrowed-branch
// registry entry on eviction (see PRState.RegisteredViaFixIssue, GH-5430).
func (c *Controller) registerPR(prNumber int, prURL string, issueNumber int, headSHA string, branchName string, issueNodeID string, viaFixIssue bool) {
	// GH-6791: a fix issue's PR inherits the Plane link of the PR it
	// replaces (recordFixIssuePlaneLink), so its merge completes the work
	// item. Only a fix-issue registration reads the link — a plain PR never
	// picks one up from this store. Read before c.mu (no DB read under the
	// controller lock) and set on the state before it is published and
	// first persisted.
	var planeProjectID, planeWorkItemID string
	if viaFixIssue && c.stateStore != nil {
		projectID, workItemID, found, err := c.stateStore.GetFixIssuePlaneLink(c.repoKey(), issueNumber)
		switch {
		case err != nil:
			c.log.Warn("failed to read Plane link for fix issue PR, registering without it",
				"pr", prNumber, "fix_issue", issueNumber, "error", err)
		case found:
			planeProjectID, planeWorkItemID = projectID, workItemID
		}
	}

	c.mu.Lock()
	if existing, exists := c.activePRs[prNumber]; exists {
		stage := existing.Stage
		c.mu.Unlock()
		c.log.Info("PR already registered, skipping duplicate registration",
			"pr", prNumber,
			"issue", issueNumber,
			"stage", stage,
		)
		c.metrics.RecordDuplicateRegistrationSkipped()
		return
	}
	prState := &PRState{
		PRNumber:              prNumber,
		PRURL:                 prURL,
		IssueNumber:           issueNumber,
		BranchName:            branchName,
		HeadSHA:               headSHA,
		Stage:                 StagePRCreated,
		CIStatus:              CIPending,
		CreatedAt:             time.Now(),
		EnvironmentName:       c.config.EnvironmentName(),
		IssueNodeID:           issueNodeID,
		RegisteredViaFixIssue: viaFixIssue,
		PlaneProjectID:        planeProjectID,
		PlaneWorkItemID:       planeWorkItemID,
	}
	c.activePRs[prNumber] = prState
	c.mu.Unlock()

	// GH-4130/GH-4211: observe pilot_time_to_pr_seconds / pilot_queue_wait_seconds
	// now that the PR exists — this is the first point autopilot sees the issue's
	// execution, so it's the natural place to read started_at/created_at off
	// the execution row (taskID resolution mirrors recordExecutionEvent). Every
	// skip path logs a warning (fail-loud, TASK-379) instead of silently eating
	// the sample — this guard previously swallowed every observation because
	// GetLatestExecutionByTaskID never populated exec.StartedAt (GH-4211 D1).
	if c.memoryStore != nil {
		taskID := fmt.Sprintf("GH-%d", issueNumber)
		if issueNumber == 0 {
			taskID = fmt.Sprintf("PR-%d", prNumber)
			c.log.Warn("GH-4211: PR-created event carried no issue number — time-to-PR/queue-wait taskID falls back to PR-N, which will not match any GH-N execution row",
				"pr", prNumber, "task_id", taskID)
		}
		exec, err := c.memoryStore.GetLatestExecutionByTaskID(taskID, c.projectPath)
		switch {
		case err != nil:
			if !errors.Is(err, sql.ErrNoRows) {
				c.log.Warn("GH-4211: time-to-PR/queue-wait observation skipped — execution lookup failed",
					"pr", prNumber, "task_id", taskID, "error", err)
			} else {
				c.log.Warn("GH-4211: time-to-PR/queue-wait observation skipped — no execution row for task",
					"pr", prNumber, "task_id", taskID)
			}
		case exec.StartedAt == nil:
			c.log.Warn("GH-4211: time-to-PR/queue-wait observation skipped — execution row has no started_at",
				"pr", prNumber, "task_id", taskID, "execution_id", exec.ID)
		default:
			c.metrics.RecordTimeToPR(time.Since(*exec.StartedAt))
			c.metrics.RecordQueueWaitDuration(exec.StartedAt.Sub(exec.CreatedAt))
		}
	}

	// Persist to SQLite (idempotent, safe outside lock).
	// TASK-324: prState is now published in activePRs, so a concurrent ProcessPR or
	// webhook could already hold a reference. Take prState.mu for the persist to honor
	// the persistPRState contract (caller holds prState.mu). c.mu is already released,
	// so the prState.mu→c.mu ordering invariant holds.
	prState.mu.Lock()
	c.persistPRState(prState)
	prState.mu.Unlock()

	c.log.Info("PR registered for autopilot",
		"pr", prNumber,
		"url", prURL,
		"issue", issueNumber,
		"branch", branchName,
		"sha", ShortSHA(headSHA),
		"stage", StagePRCreated,
		"env", c.config.EnvironmentName(),
	)
	if planeWorkItemID != "" {
		c.log.Info("fix issue PR inherits Plane link of the PR it replaces",
			"pr", prNumber,
			"fix_issue", issueNumber,
			"plane_project_id", planeProjectID,
			"plane_work_item_id", planeWorkItemID,
		)
	}

	// GH-3260: Sync board card to "In Review" column when PR is created (In Progress → Review).
	// Board sync is a non-critical side-effect; failure is logged but does not block registration.
	if c.boardSync != nil && issueNodeID != "" && c.reviewStatus != "" {
		if err := c.boardSync.UpdateProjectItemStatus(context.Background(), issueNodeID, c.reviewStatus); err != nil {
			c.log.Warn("board sync on PR created failed", "pr", prNumber, "error", err)
			c.alertBoardSyncScopeFailureOnce(err)
		}
	}
}

// seedAdoptedCIWaitClock seeds CIWaitStartedAt for a just-adopted PR (see
// reconcileOrphanPRs / ScanExistingPRs) from GitHub's own last-activity
// timestamp instead of letting handlePRCreated default it to time.Now() once
// the pipeline reaches StageWaitingCI.
//
// GH-4851: an adopted PR can have every check long completed by the time
// OnPRCreated fires — starting the clock at "now" instead of the PR's own
// last-known-activity time means a suppressed processing window (rate-limit
// cooldown, circuit breaker, restart) that delays the first handleWaitingCI
// tick makes the CIWaitTimeout deadline look freshly exceeded, when CI in
// reality finished the moment the PR stopped changing (PR#4846: adopted
// 14:35Z, checks green by 14:43Z). This is a lower-bound approximation, not
// a CI timestamp itself — the deadline-confirmation logic added to
// handleWaitingCI in the same fix is what actually prevents a false timeout;
// this just makes the clock (and CIWaitDuration metrics) reflect reality
// more closely. Only applied while the PR is still sitting in StagePRCreated
// with a zero CIWaitStartedAt, so it never clobbers a wait already in
// progress (e.g. a concurrent registration that raced ahead of this call).
func (c *Controller) seedAdoptedCIWaitClock(prNumber int, updatedAt time.Time) {
	if updatedAt.IsZero() {
		return
	}
	c.mu.RLock()
	prState, ok := c.activePRs[prNumber]
	c.mu.RUnlock()
	if !ok {
		return
	}
	prState.mu.Lock()
	if prState.Stage == StagePRCreated && prState.CIWaitStartedAt.IsZero() {
		prState.CIWaitStartedAt = updatedAt
	}
	prState.mu.Unlock()
}

// OnReviewRequested handles PR review events from GitHub webhooks.
// For changes_requested reviews on tracked PRs, it transitions the PR to StageReviewRequested
// so the next processAllPRs tick will create a revision issue.
func (c *Controller) OnReviewRequested(prNumber int, action, state, reviewer string) {
	c.mu.RLock()
	prState, tracked := c.activePRs[prNumber]
	c.mu.RUnlock()

	c.log.Info("PR review received",
		"pr", prNumber,
		"action", action,
		"state", state,
		"reviewer", reviewer,
		"tracked", tracked,
	)

	if !tracked {
		return
	}

	// Only act on changes_requested reviews
	if state != "changes_requested" {
		return
	}

	// GH-5326: ignore changes_requested from bot/self reviewers — only a
	// trusted human reviewer's request should be able to drive the pipeline
	// into StageReviewRequested.
	if !c.isTrustedReviewer(reviewer) {
		c.log.Info("ignoring changes_requested from untrusted reviewer",
			"pr", prNumber,
			"reviewer", reviewer,
		)
		return
	}

	// Check if review feedback handling is enabled
	if c.config.ReviewFeedback == nil || !c.config.ReviewFeedback.Enabled {
		c.log.Info("review feedback handling disabled, ignoring changes_requested",
			"pr", prNumber,
			"reviewer", reviewer,
		)
		return
	}

	// TASK-324: guard the read of prState.Stage (for the log), the Stage write, and
	// the persist under the per-PR mutex. The pointer was fetched under c.mu above and
	// c.mu has since been released, so taking prState.mu here keeps the no-deadlock
	// invariant (prState.mu before c.mu, never the reverse).
	prState.mu.Lock()
	if !reviewTriggerEligible(prState.Stage) {
		c.log.Debug("review trigger rejected: stage not eligible",
			"pr", prNumber,
			"stage", prState.Stage,
			"reviewer", reviewer,
		)
		prState.mu.Unlock()
		return
	}
	c.log.Warn("Changes requested on PR, transitioning to review_requested stage",
		"pr", prNumber,
		"reviewer", reviewer,
		"current_stage", prState.Stage,
	)
	prState.Stage = StageReviewRequested
	c.persistPRState(prState)
	prState.mu.Unlock()
}

// reviewTriggerEligible reports whether a PR at the given stage may be
// transitioned to StageReviewRequested in response to a changes_requested
// review — via either the webhook path (OnReviewRequested) or the
// polling-mode hasChangesRequested check below. GH-5327: this is an
// include-list, not an exclude-list, so a stage this switch doesn't
// recognize (e.g. a new PRStage added later without updating this
// function) fails closed and is rejected rather than silently treated as
// eligible.
//
// Verified against every PRStage defined in types.go:
//   - StagePRCreated, StageWaitingCI, StageCIPassed, StageCIFailed: eligible.
//     The PR is still mid-pipeline, before any approval/merge/release
//     decision has been made, so routing it to StageReviewRequested is safe.
//   - StageAwaitApproval: excluded. A human approval decision is already
//     in flight; rerouting here would race SetApprovalDecision.
//   - StageMerging: excluded. handleMerging already holds merges on
//     hasChangesRequested itself (#5264/#5269) — that is a hold check, not
//     a transition, and is untouched by this guard.
//   - StageReleasing, StageMerged, StagePostMergeCI: excluded (terminal —
//     the PR has already landed on the default branch; review feedback can
//     no longer change its content).
//   - StageReviewRequested: excluded. Already there; re-triggering is a
//     no-op at best.
//   - StageFailed: excluded (terminal failure; ProcessPR treats it as a
//     dead end).
func reviewTriggerEligible(stage PRStage) bool {
	switch stage {
	case StagePRCreated, StageWaitingCI, StageCIPassed, StageCIFailed:
		return true
	default:
		return false
	}
}

// ProcessPR processes a single PR through the state machine.
// Returns error if processing fails; caller should retry based on error type.
// Accepts optional cached ghPR to avoid redundant API calls.
func (c *Controller) ProcessPR(ctx context.Context, prNumber int, ghPR *github.PullRequest) error {
	c.mu.RLock()
	prState, ok := c.activePRs[prNumber]
	c.mu.RUnlock()

	if !ok {
		return fmt.Errorf("PR %d not tracked", prNumber)
	}

	// TASK-324: hold the per-PR mutex for the entire processing body. This single
	// lock covers all 11 handleX(prState) handlers, the inline PRTitle/TargetBranch/
	// Error writes, and the persistPRState call, serialising the main loop against
	// webhook writers (OnReviewRequested, SetApprovalDecision) on the same PR.
	// Lock ordering: we hold prState.mu and may take c.mu below (isPRCircuitOpen,
	// recordPRFailure/resetPRFailures, the lastProgressAt update, removePR via
	// handlers). Never the reverse — see the no-deadlock invariant on PRState.
	prState.mu.Lock()
	defer prState.mu.Unlock()

	// Per-PR circuit breaker check
	if c.isPRCircuitOpen(prNumber) {
		c.log.Warn("per-PR circuit breaker open", "pr", prNumber)
		c.metrics.RecordCircuitBreakerTrip()
		return fmt.Errorf("circuit breaker: PR %d has too many consecutive failures", prNumber)
	}

	// Populate PR metadata from GitHub response when available
	if ghPR != nil {
		if prState.PRTitle == "" && ghPR.Title != "" {
			prState.PRTitle = ghPR.Title
		}
		// GH-4909 (GH-4872 fast-follow, defect 1): refresh TargetBranch
		// unconditionally every tick — ghPR is already fetched on every
		// ProcessPR call, so this is zero extra API cost. The old
		// only-when-empty guard let the cached value go stale in both
		// directions: a PR parked on a stacked base that a human retargets
		// to main stayed parked forever (the resume check re-read only when
		// empty, so it kept seeing the old non-default value); a PR adopted
		// with base=main that was later retargeted to a feature branch sailed
		// through handleMerging's base guard on the stale "main" and merged
		// into the new, wrong base — reopening the exact GH-4872 incident
		// through the very path meant to guard against it.
		if ghPR.Base.Ref != "" {
			prState.TargetBranch = ghPR.Base.Ref
		}
	}

	previousStage := prState.Stage
	// GH-5547: attempt counters the stage handlers bump up front. A handler cut
	// short by the per-stage deadline made no real attempt, so these are rolled
	// back below when the error is just the stage context expiring.
	mergeAttemptsBefore := prState.MergeAttempts
	rebaseAttemptsBefore := prState.RebaseAttempts
	releasingAttemptsBefore := prState.ReleasingAttempts
	releasingFirstAtBefore := prState.ReleasingFirstAt
	var err error

	switch prState.Stage {
	case StagePRCreated:
		err = c.handlePRCreated(ctx, prState, ghPR)
	case StageWaitingCI:
		err = c.handleWaitingCI(ctx, prState, ghPR)
	case StageCIPassed:
		err = c.handleCIPassed(ctx, prState)
	case StageCIFailed:
		err = c.handleCIFailed(ctx, prState)
	case StageAwaitApproval:
		err = c.handleAwaitApproval(ctx, prState)
	case StageMerging:
		err = c.handleMerging(ctx, prState)
	case StageMerged:
		err = c.handleMerged(ctx, prState)
	case StagePostMergeCI:
		err = c.handlePostMergeCI(ctx, prState)
	case StageReviewRequested:
		err = c.handleReviewRequested(ctx, prState, ghPR)
	case StageReleasing:
		err = c.handleReleasing(ctx, prState)
	case StageFailed:
		// Terminal state - no processing
		return nil
	}

	// Log stage transitions and update progress timestamp for deadlock detection
	if prState.Stage != previousStage {
		c.log.Info("PR stage transition",
			"pr", prNumber,
			"from", previousStage,
			"to", prState.Stage,
			"env", c.config.EnvironmentName(),
		)

		// GH-849: Update lastProgressAt and reset deadlock alert flag
		c.mu.Lock()
		c.lastProgressAt = time.Now()
		c.deadlockAlertSent = false
		c.mu.Unlock()

		// GH-3847: record durable-milestone transitions to the execution-events
		// audit trail. Best-effort — see recordExecutionEvent.
		if eventStage, ok := executionEventStageFor(prState.Stage); ok {
			detail := fmt.Sprintf("pr #%d: %s -> %s", prNumber, previousStage, prState.Stage)
			c.recordExecutionEvent(prState, previousStage, eventStage, detail)
		}
	}

	if isStageCtxError(ctx, err) {
		// GH-5547: the per-stage deadline (or a daemon stop) cancelled ctx and
		// the handler surfaced that. It is a timeout, not a PR failure: no
		// circuit-breaker strike, no error recorded on the PR, no attempt
		// counted toward a retry cap. processPRWithDeadline already WARNs and
		// bumps autopilot_stage_timeouts_total; the PR retries next tick.
		prState.MergeAttempts = mergeAttemptsBefore
		prState.RebaseAttempts = rebaseAttemptsBefore
		prState.ReleasingAttempts = releasingAttemptsBefore
		prState.ReleasingFirstAt = releasingFirstAtBefore
		c.log.Debug("autopilot stage interrupted by context, not counted as failure",
			"pr", prNumber, "stage", prState.Stage, "error", err)
	} else if err != nil {
		c.recordPRFailure(prNumber)
		prState.Error = err.Error()
		c.log.Error("autopilot stage failed", "pr", prNumber, "stage", prState.Stage, "error", err)
	} else {
		c.resetPRFailures(prNumber)
	}

	// GH-4915: a handler above (e.g. handleMerging's sideways-merge dead-end at
	// StageMerged, or handleMerged's SkipPostMergeCI paths) may have called
	// removePR mid-handle, which already deleted this row from both activePRs
	// and the state store (persistRemovePR). persistPRState below is an
	// unconditional UPSERT — without this membership check it would
	// re-insert the exact row removePR just deleted, and a later restart's
	// RestoreState would rehydrate it (still at the just-assigned Stage,
	// e.g. StageMerged) and re-drive deploy/release off content that never
	// landed on the default branch, silently defeating the dead-end across
	// restarts. One check under c.mu covers every in-handler removePR site.
	c.mu.RLock()
	_, stillActive := c.activePRs[prNumber]
	c.mu.RUnlock()
	if !stillActive {
		c.log.Debug("ProcessPR: skipping tail persist — PR removed mid-handle", "pr", prNumber)
		return err
	}

	// Persist state after every processing cycle (covers transitions and updated fields)
	c.persistPRState(prState)

	return err
}

// isStageCtxError reports whether err is the stage context's own expiry or
// cancellation surfacing through a handler. Requires ctx itself to be done so a
// DeadlineExceeded from an inner, shorter-lived timeout (a real failure of that
// call) is still treated as a failure.
func isStageCtxError(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() == nil {
		return false
	}
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)
}

// handlePRCreated starts CI monitoring for all environments.
// Also checks for merge conflicts immediately (race condition with concurrent merges).
// Accepts optional cached ghPR to avoid redundant API calls.
func (c *Controller) handlePRCreated(ctx context.Context, prState *PRState, ghPR *github.PullRequest) error {
	c.log.Debug("handlePRCreated: starting CI monitoring",
		"pr", prState.PRNumber,
		"sha", ShortSHA(prState.HeadSHA),
	)

	// GH-724: Check for merge conflicts immediately after PR creation.
	// Concurrent merges can make a PR conflicting before CI even starts.
	// Use cached ghPR if provided to avoid redundant API call.
	if ghPR != nil {
		if c.isMergeConflict(ghPR) {
			return c.handleMergeConflict(ctx, prState)
		}
	} else {
		// Fallback: fetch PR if not provided (for backward compatibility)
		fetchedPR, err := c.ghClient.GetPullRequest(ctx, c.owner, c.repo, prState.PRNumber)
		if err != nil {
			c.log.Warn("failed to check PR mergeable state on creation", "pr", prState.PRNumber, "error", err)
			// Non-fatal: proceed to CI wait, conflict will be caught there
		} else if c.isMergeConflict(fetchedPR) {
			return c.handleMergeConflict(ctx, prState)
		}
	}

	// All environments wait for CI - no skipping.
	// GH-4851: an adopted PR (reconciler/startup-scan, see
	// seedAdoptedCIWaitClock) may already have CIWaitStartedAt seeded from
	// GitHub's own last-activity evidence rather than "now" — preserve that
	// seed instead of clobbering it, so the wait clock reflects when CI
	// activity plausibly started, not when Pilot happened to notice the PR.
	prState.Stage = StageWaitingCI
	if prState.CIWaitStartedAt.IsZero() {
		prState.CIWaitStartedAt = time.Now()
	}
	return nil
}

// handleWaitingCI checks CI status once (non-blocking) and updates state.
// Uses CheckCI instead of WaitForCI to prevent blocking the processing loop.
// Accepts optional cached ghPR to avoid redundant API calls.
//
// GH-4851: the CI-wait deadline is a lower bound on "how long has this PR
// waited", not a promise that a poll ever actually ran during that window —
// a suppressed processing tick (rate-limit cooldown, circuit breaker, a
// restart) can leave the wall clock running with zero CI reads while CI
// itself genuinely finished (even green) minutes or hours earlier. The
// deadline is therefore only ever honored AFTER a same-tick CheckCI read
// comes back — and only if that read is CIPending/CIRunning ("still
// genuinely unresolved"); a read that resolves CISuccess/CIFailure/
// CIConfigMismatch always takes priority over an expired clock, via
// applyCIOutcome below. Incident: PR#4846 was adopted 14:35Z, all checks
// went green by 14:43Z, the wait clock started (blind) at 14:57Z, and the
// first-ever evaluation of this function — at 15:27Z, after a suppressed
// window — declared "CI timeout" without ever having consulted CI, leaving
// the persisted ci_status at its adoption-time CIPending default.
func (c *Controller) handleWaitingCI(ctx context.Context, prState *PRState, ghPR *github.PullRequest) error {
	// Initialize CIWaitStartedAt if not set (backwards compatibility)
	if prState.CIWaitStartedAt.IsZero() {
		prState.CIWaitStartedAt = c.ciNow()
	}

	// GH-6056: a PR under a CI-poll API outage hold is not polled here. The
	// backed-off poll belongs to redriveAPIOutageHeldPR (processOnePR), which
	// clears the hold on the first good poll and fails the PR once the outage
	// budget elapses; until then there is nothing to evaluate, and no CI
	// verdict (least of all a timeout) can be trusted.
	if prState.APIOutageHoldActive {
		return nil
	}

	// Check for CI timeout: use the minimum of CIWaitTimeout and the environment's CITimeout.
	// This respects explicit user overrides (e.g. short timeouts in tests) while defaulting
	// to the environment-specific timeout when no override is set.
	ciTimeout := c.config.CIWaitTimeout
	envCITimeout := c.config.ResolvedEnvOrDefault().CITimeout
	if envCITimeout > 0 && (ciTimeout == 0 || envCITimeout < ciTimeout) {
		ciTimeout = envCITimeout
	}
	deadlineExceeded := c.ciNow().Sub(prState.CIWaitStartedAt) > ciTimeout

	// GH-5066 (parent title clause 2, "no re-arm on base retarget"): a PR
	// parked below via parkForBaseMismatch stays in StageWaitingCI, so it
	// never reaches handleMerging's own un-park guard (GH-4911,
	// controller.go ~line 4422) — that only runs once Stage reaches
	// StageMerging. ProcessPR already refreshes TargetBranch from
	// ghPR.Base.Ref unconditionally every tick (GH-4909 defect 1) before
	// this handler runs, so a GitHub-side retarget (e.g. the base branch
	// merged and was deleted) is visible here. Without this guard, a
	// retargeted-but-still-Parked PR fell straight into the stale
	// deadlineExceeded branch below on the very next tick — the CI-wait
	// clock was never reset — reproducing the exact terminal StageFailed
	// dead end this park exists to avoid. Mirror the handleMerging pattern:
	// once TargetBranch resolves back to the default branch, clear the
	// park and re-arm the wait clock so the PR gets a fresh CI-wait window
	// against its corrected base instead of an instant re-fail.
	if prState.Parked && strings.HasPrefix(prState.EscalationReason, baseMismatchReasonPrefix) {
		if defaultBranch := c.resolveMainBranchName(); prState.TargetBranch == defaultBranch {
			c.log.Info("handleWaitingCI: un-parking PR — base mismatch resolved, retargeted to default branch",
				"pr", prState.PRNumber, "issue", prState.IssueNumber, "prior_reason", prState.EscalationReason)
			prState.Parked = false
			prState.EscalationReason = ""
			prState.CIWaitStartedAt = c.ciNow()
			deadlineExceeded = false
			if prState.IssueNumber > 0 {
				if err := c.labeler.RemoveLabel(ctx, c.owner, c.repo, prState.IssueNumber, labelParkedAwaitingApproval); err != nil {
					c.log.Debug("parked-awaiting-approval label cleanup on un-park", "issue", prState.IssueNumber, "error", err)
				}
			}
		}
	}

	// GH-419, GH-457: Always refresh HeadSHA from GitHub before checking CI.
	// Self-review or other post-creation commits can change the HEAD,
	// and OnPRCreated may have been called with an empty or stale CommitSHA.
	// The previous fix (GH-419) only handled empty SHA; stale non-empty SHAs
	// caused autopilot to query CI for the wrong commit indefinitely.
	sha := prState.HeadSHA

	// Use cached ghPR if provided, otherwise fetch it
	if ghPR == nil {
		var err error
		ghPR, err = c.ghClient.GetPullRequest(ctx, c.owner, c.repo, prState.PRNumber)
		if err != nil {
			c.log.Warn("failed to fetch PR head SHA", "pr", prState.PRNumber, "error", err)
			if sha == "" {
				return nil // Can't check CI without SHA, retry next cycle
			}
			// Fall through with existing SHA if we have one
		}
	}

	if ghPR != nil && ghPR.Head.SHA != "" {
		if sha != "" && sha != ghPR.Head.SHA {
			c.log.Info("refreshed stale HeadSHA from GitHub",
				"pr", prState.PRNumber,
				"old", ShortSHA(sha),
				"new", ShortSHA(ghPR.Head.SHA),
			)
			// GH-4859: a changed HeadSHA means a new CI run — reset the wait
			// clock so the deadline measures the new run, not the original
			// StageWaitingCI entry. PR#4857 reset CIWaitStartedAt at the three
			// Stage=StageWaitingCI assignment sites, but this refresh happens
			// on every tick without a stage transition, so it was the fourth
			// re-entry vector PR#4857's post-merge review flagged: a PR could
			// sit past deadline, pick up a post-creation commit (self-review
			// or human push), and get an instant CONFIRMED timeout against a
			// brand-new, still-pending CI run purely because deadlineExceeded
			// (line ~2208) was computed against the stale CIWaitStartedAt
			// before this refresh ran. Clearing deadlineExceeded here keeps
			// the GH-4851 same-tick-success-wins ordering intact: applyCIOutcome
			// below still short-circuits on CISuccess regardless of this flag.
			c.restartCIWaitForNewHead(prState)
			deadlineExceeded = false
		} else if sha == "" {
			c.log.Info("refreshed empty HeadSHA from GitHub",
				"pr", prState.PRNumber,
				"sha", ShortSHA(ghPR.Head.SHA),
			)
		}
		prState.HeadSHA = ghPR.Head.SHA
		sha = ghPR.Head.SHA
	} else if sha == "" {
		c.log.Warn("GitHub returned empty SHA for PR", "pr", prState.PRNumber)
		return nil // Retry next cycle
	}

	// GH-724: Check for merge conflicts before waiting for CI.
	// Conflicting PRs will never have CI run, so waiting is pointless.
	if ghPR != nil && c.isMergeConflict(ghPR) {
		return c.handleMergeConflict(ctx, prState)
	}

	// Non-blocking CI status check
	status, err := c.ciMonitor.CheckCI(ctx, sha)
	if err != nil {
		c.handleCIPollError(ctx, prState, sha, err)
		return nil
	}

	// Reset failure counter on successful API call
	prState.ConsecutiveAPIFailures = 0
	c.markCIReadable()

	// GH-862: Capture discovered checks for PR state (only once, when first seen)
	if discovered := c.ciMonitor.GetDiscoveredChecks(sha); len(discovered) > 0 && len(prState.DiscoveredChecks) == 0 {
		prState.DiscoveredChecks = discovered
		c.log.Info("CI checks discovered", "pr", prState.PRNumber, "checks", discovered)
	}

	prState.CIStatus = status
	prState.LastChecked = time.Now()

	c.log.Debug("CI status check result",
		"pr", prState.PRNumber,
		"sha", ShortSHA(sha),
		"status", status,
	)

	// GH-4851: a same-tick read that resolves CISuccess/CIFailure/
	// CIConfigMismatch always wins over an expired deadline — only a read
	// that comes back CIPending/CIRunning ("still genuinely unresolved")
	// falls through to the confirmed-timeout check below.
	if c.applyCIOutcome(prState, sha, status) {
		return nil
	}

	if deadlineExceeded {
		waited := c.ciNow().Sub(prState.CIWaitStartedAt)
		// GH-5066: a PR stacked on a non-default base (sibling pilot/GH-*
		// branch) never reaches handleMerging's parkForBaseMismatch guard
		// when the repo's CI workflow is scoped to the default branch only
		// (this repo's own ci.yml:6-7, `pull_request: branches: [main]`) —
		// zero checks ever run for it, so CI-wait always exhausts this
		// deadline. Before this fix that fell straight through to the
		// terminal branch below (StageFailed, a dead end per
		// `case StageFailed: return nil` in ProcessPR) even though the PR
		// might merge cleanly once its base lands. Incident 2026-08-21:
		// PR#5055 (base pilot/GH-5052) died this way; the founder's merge of
		// the base PR retargeted #5055 to main on GitHub, but a StageFailed
		// PR never re-enters ProcessPR's body, so recovery was fully manual.
		// Park exactly as handleMerging's stacked path does instead, so the
		// existing resume-on-merge path (GH-5049/PR#5051: base reaches
		// StageMerged → descendant un-parks) handles the rest for free.
		if defaultBranch := c.resolveMainBranchName(); prState.TargetBranch != "" && prState.TargetBranch != defaultBranch {
			c.log.Warn("handleWaitingCI: CI-wait deadline exceeded on a non-default base — parking instead of failing",
				"pr", prState.PRNumber, "target_branch", prState.TargetBranch, "default_branch", defaultBranch, "waited", waited, "last_status", status)
			c.parkForBaseMismatch(ctx, prState, prState.TargetBranch, defaultBranch)
			return nil
		}

		// GH-5236: a CI wait that expires with checks still pending, or a
		// SHA that never produced a single check-run despite this repo
		// having produced them before (ci_monitor.go's
		// checkAutoDiscoveredRuns holds THAT shape at CIPending forever
		// rather than resolving CISuccess — GH-5233 — so it also reaches
		// this same deadline-expired branch, distinguishable here by
		// prState.DiscoveredChecks staying empty for the whole wait), is
		// evidence about the platform, not the code: nothing failed, the
		// run simply never completed or never started. Record it for the
		// same cross-PR correlation handleCIFailed already feeds
		// (platform_breaker.go) BEFORE the stage transition below, so a
		// burst of these across distinct PRs opens the breaker exactly like
		// a burst of infra/unknown-class CI failures does. 2026-08-26
		// GitHub Actions outage: PR#5231 sat with all eight jobs `queued`
		// and never started, exhausted this exact 30-minute wait with
		// last_status pending, and hit StageFailed directly — this path
		// never called Observe, so the breaker never saw it.
		missingChecks := len(prState.DiscoveredChecks) == 0
		corroborated := false
		if c.platformBreaker != nil && !c.platformBreaker.IsOpen() {
			// Only pay the githubstatus.com round-trip when the breaker is
			// actually wired up (feature enabled) and not already open —
			// a nil breaker means this PR's ObserveTimeout call below is a
			// pure no-op anyway, and once already open there's nothing left
			// to accelerate. Never gates the correlation-only path —
			// ObserveTimeout still opens on minDistinctPRs distinct PRs with
			// corroborated=false.
			corroborated = ProbeGitHubStatus(c.log) == PlatformProbeCorroborating
		}
		platformBreakerResult := c.platformBreaker.ObserveTimeout(prState.PRNumber, c.repoKey(), corroborated)
		c.metrics.SetPlatformBreakerOpen(platformBreakerResult.Open)
		c.alertPlatformBreakerTransition(platformBreakerResult)

		if platformBreakerResult.Open {
			// GH-5236: mirrors handleCIFailed's own breaker-open suppression
			// (controller.go ~3471) — hold via BreakerHoldActive instead of
			// confirming a terminal timeout, spawning a fix issue, or
			// closing anything. ReDriveBreakerHeldPRs re-enters this PR into
			// StageWaitingCI with a fresh wait clock once the breaker
			// closes.
			c.metrics.RecordPlatformBreakerTrip()
			c.log.Warn("platform-outage breaker open — holding PR instead of confirming CI timeout",
				"pr", prState.PRNumber, "waited", waited, "last_status", status, "missing_checks", missingChecks)
			prState.BreakerHoldActive = true
			prState.Stage = StageFailed
			return nil
		}

		// GH-6327: a timeout with no check run ever discovered is a dead run on
		// the GitHub side, not a verdict on the code. Hold the PR with the
		// purpose-built flag (stage, error text as before; no terminal label) so
		// redriveCITimeoutHeldPR can take it back on a new head or green checks.
		// Past the redrive cap the usual terminal branch below applies.
		holdNoChecks := missingChecks && prState.CITimeoutRedriveCount < maxCITimeoutRedrives
		if holdNoChecks && !prState.ciTimeoutMissingLogged {
			prState.ciTimeoutMissingLogged = true
			c.log.Warn("CI timeout confirmed by same-tick poll",
				"pr", prState.PRNumber, "waited", waited, "last_status", status, "missing_checks", missingChecks)
		} else if holdNoChecks {
			c.log.Info("CI timeout confirmed again with no check reported",
				"pr", prState.PRNumber, "waited", waited, "last_status", status)
		} else {
			c.log.Warn("CI timeout confirmed by same-tick poll",
				"pr", prState.PRNumber, "waited", waited, "last_status", status, "missing_checks", missingChecks)
		}
		prState.Stage = StageFailed
		prState.Error = fmt.Sprintf("CI timeout after %v (last confirmed status: %s)", ciTimeout, status)
		if holdNoChecks {
			prState.CITimeoutHoldActive = true
			prState.CITimeoutHoldHeadSHA = sha
			c.postCITimeoutComment(ctx, prState, ciTimeoutHoldComment, "hold")
			return nil
		}
		// GH-4851: without a TerminalLabel here, a later external close of
		// this stranded PR (notifyExternalClose, GH-3806) would default to
		// pilot-retry-ready and silently re-dispatch the issue's already-
		// shipped work. Mirrors the iteration-limit idiom at handleCIFailed
		// (controller.go:2619) — this branch is just as terminal.
		prState.TerminalLabel = github.LabelFailed
	}

	return nil
}

// CI-poll API outage hold (GH-6056). CheckCI erroring five times in a row is
// evidence about the GitHub API, not about the PR: on 2026-11-04 five HTTP 500s
// in 45 s failed PR#6055 while its CI run was green, and no redrive applies to
// that stage. The PR now stays at waiting_ci under APIOutageHoldActive, polled
// on a doubling backoff, until a poll succeeds or ci_checks.api_outage_budget
// elapses.
const (
	// apiOutageFailureThreshold is the consecutive CheckCI error count that
	// starts the hold (and, before GH-6056, failed the PR).
	apiOutageFailureThreshold = 5
	// apiOutageBackoffFloor is the wait before the first poll of a hold.
	apiOutageBackoffFloor = 30 * time.Second
	// apiOutageBackoffCap bounds the doubling backoff.
	apiOutageBackoffCap = 5 * time.Minute
	// DefaultAPIOutageBudget is how long a hold may last before the PR is
	// failed when ci_checks.api_outage_budget is unset.
	DefaultAPIOutageBudget = 30 * time.Minute
)

// ciNow returns the waiting-CI clock: time.Now() unless a test installed
// ciPollClock.
func (c *Controller) ciNow() time.Time {
	if c.ciPollClock != nil {
		return c.ciPollClock()
	}
	return time.Now()
}

// apiOutageBudget resolves ci_checks.api_outage_budget for this controller
// (project overlay wins over the global block); non-positive means default.
func (c *Controller) apiOutageBudget() time.Duration {
	var cc *CIChecksConfig
	if c.projectCIChecks != nil && c.projectCIChecks.CIChecks != nil {
		cc = c.projectCIChecks.CIChecks
	} else if c.config != nil {
		cc = c.config.CIChecks
	}
	if cc == nil || cc.APIOutageBudget <= 0 {
		return DefaultAPIOutageBudget
	}
	return cc.APIOutageBudget
}

// nextAPIOutageBackoff doubles the current backoff from the floor up to the cap.
func nextAPIOutageBackoff(cur time.Duration) time.Duration {
	if cur < apiOutageBackoffFloor {
		return apiOutageBackoffFloor
	}
	if next := cur * 2; next < apiOutageBackoffCap {
		return next
	}
	return apiOutageBackoffCap
}

// handleCIPollError records a failed CheckCI for prState. Below
// apiOutageFailureThreshold it just counts and the next normal poll retries.
// The threshold error starts the hold (stays at waiting_ci, no label, one
// warning alert). Errors seen while already held back the poll off and, once
// the outage budget has elapsed, fail the PR exactly as the pre-GH-6056 fifth
// error did.
//
// ErrCIUnreadable (GH-6304) skips the threshold and the budget: the token, not
// the API, is the cause, so the PR is held at once, told about once, and never
// failed for it (handleCIUnreadable).
func (c *Controller) handleCIPollError(ctx context.Context, prState *PRState, sha string, err error) {
	var unreadable *ErrCIUnreadable
	if errors.As(err, &unreadable) {
		// The token problem is not an API outage: it does not feed the
		// ordinary failure counter, so a later 5xx starts a fresh count.
		prState.ConsecutiveAPIFailures = 0
		c.log.Warn("CI status check failed", "pr", prState.PRNumber, "sha", ShortSHA(sha), "error", err)
		c.handleCIUnreadable(ctx, prState, sha, unreadable)
		return
	}

	prState.ConsecutiveAPIFailures++
	c.log.Warn("CI status check failed",
		"pr", prState.PRNumber,
		"sha", ShortSHA(sha),
		"consecutive_failures", prState.ConsecutiveAPIFailures,
		"error", err)

	if prState.ConsecutiveAPIFailures < apiOutageFailureThreshold {
		// Don't fail the PR on transient errors, will retry next poll cycle
		return
	}

	now := c.ciNow()
	if !prState.APIOutageHoldActive {
		prState.APIOutageHoldActive = true
		prState.APIOutageSince = now
		prState.apiOutageBackoff = apiOutageBackoffFloor
		prState.APIOutageNextPoll = now.Add(prState.apiOutageBackoff)
		c.log.Warn("CI poll API outage: holding PR",
			"pr", prState.PRNumber,
			"sha", ShortSHA(sha),
			"consecutive_failures", prState.ConsecutiveAPIFailures,
			"budget", c.apiOutageBudget(),
			"next_poll", prState.APIOutageNextPoll,
			"error", err)
		c.emitCIPollAPIOutageAlert(prState, "hold", 0, err)
		return
	}

	elapsed := now.Sub(prState.APIOutageSince)
	if elapsed > c.apiOutageBudget() {
		prState.APIOutageHoldActive = false
		prState.Stage = StageFailed
		prState.Error = fmt.Sprintf("CI check API failed %d consecutive times over %s: %v",
			prState.ConsecutiveAPIFailures, elapsed.Round(time.Second), err)
		// GH-4855: this branch produces the exact GH-4851 incident
		// fingerprint — zero successful polls, ci_status still at its
		// adoption default, and (without this) no TerminalLabel. Without
		// a TerminalLabel, a later external close of this stranded PR
		// (notifyExternalClose, GH-3806) would default to
		// pilot-retry-ready and silently re-dispatch the issue, even
		// though autopilot never got a single successful read on this
		// PR's CI. Mirrors the confirmed-CI-timeout branch in
		// handleWaitingCI (GH-4851/#4853) — this is just as terminal.
		prState.TerminalLabel = github.LabelFailed
		c.log.Error("PR transitioned to failed due to consecutive API failures",
			"pr", prState.PRNumber,
			"consecutive_failures", prState.ConsecutiveAPIFailures,
			"outage", elapsed,
			"budget", c.apiOutageBudget())
		c.emitCIPollAPIOutageAlert(prState, "budget_exhausted", elapsed, err)
		return
	}

	prState.apiOutageBackoff = nextAPIOutageBackoff(prState.apiOutageBackoff)
	prState.APIOutageNextPoll = now.Add(prState.apiOutageBackoff)
}

// ciUnreadableComment is the one PR comment posted when the configured token
// cannot read CI at all (GH-6304); %s is the list of unreadable sources.
const ciUnreadableComment = "Pilot cannot read the CI result for this pull request with the configured GitHub token (missing: %s). " +
	"Add Actions (Read) and Commit statuses (Read) to the fine-grained token, or use a classic token with the repo scope. " +
	"Pilot checks again when the token changes."

// handleCIUnreadable is handleCIPollError for ErrCIUnreadable: no outage
// budget and no pilot-failed label, since the PR is not at fault. It marks the
// github adapter degraded, holds the PR at waiting_ci on the usual doubling
// backoff, emits the outage alert once with reason=token_cannot_read_ci and
// posts one PR comment (CIUnreadableNotified dedups it across polls and
// restarts; a failed post is retried on the next poll).
func (c *Controller) handleCIUnreadable(ctx context.Context, prState *PRState, sha string, unreadable *ErrCIUnreadable) {
	if c.adapterHealth != nil {
		c.adapterHealth.SetDegraded(githubAdapterName, unreadable.Error())
		c.ciUnreadable.Store(true)
	}

	now := c.ciNow()
	// APIOutageSince rolls forward on every unreadable poll so the outage
	// budget never counts token time against a later ordinary error. That
	// would also shrink the span redriveAPIOutageHeldPR adds to
	// CIWaitStartedAt on recovery to the last backoff interval, so each
	// interval is banked here instead: the whole hold stays out of the CI
	// timeout and a good read after a long hold cannot fail the PR for it.
	if prState.APIOutageHoldActive && !prState.APIOutageSince.IsZero() && !prState.CIWaitStartedAt.IsZero() {
		if interval := now.Sub(prState.APIOutageSince); interval > 0 {
			prState.CIWaitStartedAt = prState.CIWaitStartedAt.Add(interval)
		}
	}
	prState.APIOutageSince = now
	if !prState.APIOutageHoldActive {
		prState.APIOutageHoldActive = true
		prState.apiOutageBackoff = apiOutageBackoffFloor
		c.log.Warn("CI unreadable with the configured token: holding PR",
			"pr", prState.PRNumber,
			"sha", ShortSHA(sha),
			"sources", unreadable.Sources,
			"error", unreadable)
		c.emitCIPollAPIOutageAlertReason(prState, "hold", 0, unreadable, ciUnreadableReason)
	} else {
		prState.apiOutageBackoff = nextAPIOutageBackoff(prState.apiOutageBackoff)
	}
	prState.APIOutageNextPoll = now.Add(prState.apiOutageBackoff)

	if prState.CIUnreadableNotified || c.ghClient == nil {
		return
	}
	body := fmt.Sprintf(ciUnreadableComment, strings.Join(unreadable.Sources, ", "))
	if _, postErr := c.ghClient.AddPRComment(ctx, c.owner, c.repo, prState.PRNumber, body); postErr != nil {
		c.log.Warn("failed to post token-cannot-read-CI comment", "pr", prState.PRNumber, "error", postErr)
		return
	}
	prState.CIUnreadableNotified = true
}

// ciUnreadableReason is the alert metadata reason for ErrCIUnreadable.
const ciUnreadableReason = "token_cannot_read_ci"

// emitCIPollAPIOutageAlert sends the ci_poll_api_outage event: once when the
// hold starts and once more if the budget elapses and the PR is failed.
func (c *Controller) emitCIPollAPIOutageAlert(prState *PRState, outcome string, elapsed time.Duration, cause error) {
	c.emitCIPollAPIOutageAlertReason(prState, outcome, elapsed, cause, "")
}

// emitCIPollAPIOutageAlertReason is emitCIPollAPIOutageAlert with an optional
// metadata "reason" naming a cause that is not the API itself.
func (c *Controller) emitCIPollAPIOutageAlertReason(prState *PRState, outcome string, elapsed time.Duration, cause error, reason string) {
	if c.alertsEngine == nil {
		return
	}
	meta := map[string]string{
		"repo":     c.repoKey(),
		"pr":       strconv.Itoa(prState.PRNumber),
		"outcome":  outcome,
		"failures": strconv.Itoa(prState.ConsecutiveAPIFailures),
		"since":    prState.APIOutageSince.Format(time.RFC3339),
		"elapsed":  elapsed.Round(time.Second).String(),
		"budget":   c.apiOutageBudget().String(),
	}
	if reason != "" {
		meta["reason"] = reason
	}
	c.alertsEngine.ProcessEvent(alerts.Event{
		Type:      alerts.EventTypeCIPollAPIOutage,
		Error:     cause.Error(),
		Timestamp: c.ciNow(),
		Metadata:  meta,
	})
}

// redriveAPIOutageHeldPR is GH-6056's third redrive (after reAdoptHeldRebasePR
// and redriveFailedPRForBaseRetarget). It owns the polling of a PR held under
// APIOutageHoldActive: when the backoff has elapsed it asks CheckCI for the
// live head. A successful read — not a head-SHA change — clears the hold, resets
// the failure counter and backoff, and moves CIWaitStartedAt forward by the
// outage length so the outage never counts toward the CI timeout; the normal
// waiting-CI check then continues in ProcessPR. A failed read backs the poll off
// further or, past the budget, fails the PR (handleCIPollError). Attempt
// counters are untouched. A no-op for every PR not currently held.
func (c *Controller) redriveAPIOutageHeldPR(ctx context.Context, prState *PRState, ghPR *github.PullRequest) {
	if !prState.APIOutageHoldActive {
		return
	}
	if prState.Stage != StageWaitingCI {
		// The PR left waiting_ci some other way; don't leave a stale hold behind.
		prState.APIOutageHoldActive = false
		prState.APIOutageNextPoll = time.Time{}
		prState.apiOutageBackoff = 0
		return
	}
	now := c.ciNow()
	if now.Before(prState.APIOutageNextPoll) {
		return
	}
	sha := prState.HeadSHA
	if ghPR != nil && ghPR.Head.SHA != "" {
		sha = ghPR.Head.SHA
	}
	if sha == "" {
		return
	}
	if _, err := c.ciMonitor.CheckCI(ctx, sha); err != nil {
		c.handleCIPollError(ctx, prState, sha, err)
		if prState.Stage == StageFailed {
			// Decision: the budget failure happens here, before ProcessPR, which
			// returns early on StageFailed and so never reaches its tail persist,
			// transition log or audit event. Do all three here or a restart brings
			// the PR back held at waiting_ci without TerminalLabel/Error.
			c.finishAPIOutageBudgetFailure(prState)
		}
		return
	}

	c.markCIReadable()
	outage := now.Sub(prState.APIOutageSince)
	if !prState.CIWaitStartedAt.IsZero() && outage > 0 {
		prState.CIWaitStartedAt = prState.CIWaitStartedAt.Add(outage)
	}
	prState.APIOutageHoldActive = false
	prState.APIOutageSince = time.Time{}
	prState.APIOutageNextPoll = time.Time{}
	prState.apiOutageBackoff = 0
	prState.ConsecutiveAPIFailures = 0
	c.log.Info("CI poll API outage over",
		"pr", prState.PRNumber,
		"sha", ShortSHA(sha),
		"outage", outage.Round(time.Second))
}

// finishAPIOutageBudgetFailure does for an outage-budget failure what
// ProcessPR does for any other stage transition: log it, reset the deadlock
// progress clock, write the failed audit event and persist the row. The caller
// holds prState.mu (persistPRState contract).
func (c *Controller) finishAPIOutageBudgetFailure(prState *PRState) {
	c.log.Info("PR stage transition",
		"pr", prState.PRNumber,
		"from", StageWaitingCI,
		"to", prState.Stage,
		"env", c.config.EnvironmentName(),
	)
	c.mu.Lock()
	c.lastProgressAt = time.Now()
	c.deadlockAlertSent = false
	c.mu.Unlock()

	if eventStage, ok := executionEventStageFor(prState.Stage); ok {
		detail := fmt.Sprintf("pr #%d: %s -> %s", prState.PRNumber, StageWaitingCI, prState.Stage)
		c.recordExecutionEvent(prState, StageWaitingCI, eventStage, detail)
	}
	c.persistPRState(prState)
}

// applyCIOutcome transitions prState based on a freshly-read, same-tick CI
// status. Returns true if the PR left StageWaitingCI for a terminal or
// passed stage (CISuccess/CIFailure/CIConfigMismatch); false if status is
// still CIPending/CIRunning, in which case the caller decides whether to
// keep waiting or — GH-4851 — declare a deadline-confirmed timeout.
func (c *Controller) applyCIOutcome(prState *PRState, sha string, status CIStatus) bool {
	switch status {
	case CISuccess:
		c.log.Info("CI passed", "pr", prState.PRNumber, "sha", ShortSHA(sha))
		prState.Stage = StageCIPassed
		c.metrics.RecordCIRun("pass")
		if !prState.CIWaitStartedAt.IsZero() {
			c.metrics.RecordCIWaitDuration(time.Since(prState.CIWaitStartedAt))
		}
		return true
	case CIFailure:
		c.log.Warn("CI failed", "pr", prState.PRNumber, "sha", ShortSHA(sha))
		prState.Stage = StageCIFailed
		if !prState.CIWaitStartedAt.IsZero() {
			c.metrics.RecordCIWaitDuration(time.Since(prState.CIWaitStartedAt))
		}
		return true
	case CIConfigMismatch:
		// GH-4646: required_checks/ci_checks.required names a check this repo's
		// CI will never post — a config error, not a code failure. Fail the PR
		// directly (StageFailed) rather than StageCIFailed, which would spawn a
		// CI-fix issue chasing a phantom failure with no real logs to act on
		// (exactly the misdiagnosis class this fix targets).
		missing, discovered := c.requiredCheckMismatchDetail(sha)
		c.log.Warn("CI required-checks config mismatch, failing PR without CI-fix cascade",
			"pr", prState.PRNumber, "sha", ShortSHA(sha),
			"missing_required_checks", missing, "discovered_checks", discovered,
			"hint", CIChecksInheritHint)
		prState.Stage = StageFailed
		prState.Error = fmt.Sprintf("CI required-checks config mismatch: required check(s) %v never posted on this SHA (discovered checks: %v) — fix required_checks/ci_checks.required, then retry; hint: %s (GH-4646)", missing, discovered, CIChecksInheritHint)
		return true
	case CIPending, CIRunning:
		// Stay in StageWaitingCI, will be checked next poll cycle
		c.log.Debug("CI still running", "pr", prState.PRNumber, "status", status)
		return false
	}
	return false
}

// requiredCheckMismatchDetail computes, from sha's already-discovered check
// names, which of the configured required checks never appeared. Used to
// build a specific, honest message when checkStatus/checkRequiredChecks
// reports CIConfigMismatch (GH-4646) — reuses CIMonitor.GetDiscoveredChecks
// (already populated by the CheckCI call that produced the mismatch verdict)
// rather than re-fetching check-runs.
func (c *Controller) requiredCheckMismatchDetail(sha string) (missing, discovered []string) {
	if c.ciMonitor == nil {
		return nil, nil
	}
	discovered = c.ciMonitor.GetDiscoveredChecks(sha)
	seen := make(map[string]bool, len(discovered))
	for _, d := range discovered {
		seen[d] = true
	}
	for _, r := range c.ciMonitor.RequiredChecks() {
		if !seen[r] {
			missing = append(missing, r)
		}
	}
	return missing, discovered
}

// handleCIPassed proceeds to merge (with approval if required by environment config
// or by the scope-drift / size-floor defense-in-depth rails).
func (c *Controller) handleCIPassed(ctx context.Context, prState *PRState) error {
	// GH-4591: CI passing is the signal that GitHub Actions is running jobs
	// again — end the current billing-outage alert window so a later,
	// distinct outage still alerts instead of staying permanently suppressed
	// after the first incident.
	c.resetBillingRefusalAlert()

	sizeFloorThreshold := c.config.EffectiveSizeFloorThreshold()
	c.log.Info("handleCIPassed: CI passed, determining next stage",
		"pr", prState.PRNumber,
		"env", c.config.EnvironmentName(),
		"auto_merge", c.config.AutoMerge,
		"size_floor_threshold", sizeFloorThreshold,
	)

	// GH-6988: the PR is fetched once, before the gates: its head must still be
	// the commit whose CI passed, and its body feeds the live-smoke and
	// pre-review holds below. A fetch error keeps today's fail-open behaviour.
	ghPR, prErr := c.ghClient.GetPullRequest(ctx, c.owner, c.repo, prState.PRNumber)
	if prErr == nil && ghPR != nil && c.headMovedBackToWaitingCI(ctx, prState, ghPR.Head.SHA) {
		return nil
	}

	// Defense-in-depth: scope-drift and size-floor gates escalate to human approval
	// regardless of env RequireApproval config. Born from OAuth cascade #2
	// (#2572/#2584/#2585): a runaway executor must not land oversized or scope-drifting
	// code unsupervised even when env config drops require_approval.
	var escalateReason string
	files, listErr := c.ghClient.ListPullRequestFiles(ctx, c.owner, c.repo, prState.PRNumber)
	if listErr != nil {
		c.log.Warn("handleCIPassed: ListPullRequestFiles failed, skipping size-floor gate (fail-open)",
			"pr", prState.PRNumber, "error", listErr)
	} else if reason := SizeFloorReason(files, sizeFloorThreshold); reason != "" {
		escalateReason = reason
	}

	if escalateReason == "" && prState.IssueNumber > 0 {
		// GH-4599: derive the issue to compare from the PR's own "pilot/GH-N"
		// branch rather than prState.IssueNumber directly — for scope-release
		// carrier PRs that field is the epic parent (see scopeDriftIssueNumber).
		driftIssueNum := scopeDriftIssueNumber(c.log, prState.BranchName, prState.IssueNumber)
		issue, issueErr := c.ghClient.GetIssue(ctx, c.owner, c.repo, driftIssueNum)
		if issueErr != nil {
			c.log.Warn("handleCIPassed: GetIssue failed, skipping scope-drift gate (fail-open)",
				"pr", prState.PRNumber, "issue", driftIssueNum, "error", issueErr)
		} else if reason := ScopeDriftReason(c.log, prState.PRTitle, issue.Title); reason != "" {
			escalateReason = reason
		}
	}

	// GH-4329: test-evidence gate. Default off (c.config.TestEvidence == nil or
	// Enabled == false) — enable per-project once canaried. Fetches the CI job
	// logs for the head SHA and escalates when they show CI passed without
	// meaningfully exercising tests (see TestEvidenceReason).
	testEvidenceHeld := false
	if escalateReason == "" && c.config.TestEvidence != nil && c.config.TestEvidence.Enabled {
		logs := c.ciMonitor.GetCheckLogs(ctx, prState.HeadSHA, testEvidenceLogMaxLen)
		if reason := TestEvidenceReason(c.log, c.config.TestEvidence, files, logs); reason != "" {
			escalateReason = reason
			testEvidenceHeld = true
		}
	}

	// GH-5568/GH-5597: a PR whose "## Not verified" list names a key-gated /
	// live-service check (live smoke, real API key, "against the box") must not
	// auto-merge on green — the acceptance-evidence gate cannot run those, and
	// merging with the bullet silently unverified is how PR #5561 merged without
	// #5555's live smoke. Route to StageAwaitApproval like the other gates:
	// approving the PR means "I ran the key-gated check". Runs regardless of
	// earlier escalations (their approval does not cover this check) and fails
	// open on a GetPullRequest error, like the gates above.
	var liveSmokeBullets []string
	var preReviewReason string
	if prErr != nil {
		c.log.Warn("handleCIPassed: GetPullRequest failed, skipping live-smoke hold (fail-open)",
			"pr", prState.PRNumber, "error", prErr)
	} else if ghPR != nil {
		liveSmokeBullets = executor.LiveSmokeNotVerifiedBullets(ghPR.Body)
		preReviewReason = PreReviewReason(c.log, ghPR.Body)
	}
	// TASK-620 L5: a pre-PR review that ended REQUEST-CHANGES (and was not
	// fixed) needs a human decision before the merge. Escalate-only and
	// fail-open, from the PR body already fetched above. Appended BEFORE the
	// live-smoke segment: liveSmokeBulletsFromReason treats everything after
	// liveSmokeReasonPrefix as bullets, so the live-smoke segment must stay last.
	if preReviewReason != "" {
		if escalateReason != "" {
			escalateReason += "; " + preReviewReason
		} else {
			escalateReason = preReviewReason
		}
	}

	if len(liveSmokeBullets) > 0 {
		reason := liveSmokeReasonPrefix + strings.Join(liveSmokeBullets, "; ")
		if escalateReason != "" {
			escalateReason += "; " + reason
		} else {
			escalateReason = reason
		}
	}

	if escalateReason != "" {
		c.log.Warn("merge gate escalated: requiring human approval",
			"pr", prState.PRNumber, "reason", escalateReason)
		// GH-5599/GH-5602: the hold comment is posted once per PR — a re-entry
		// (fix push, rebase, infra retry) must not repeat it, even when the
		// combined reason differs by a dropped non-live-smoke segment. Keyed on
		// the live-smoke prefix, read BEFORE EscalationReason is overwritten below.
		liveSmokeAlreadyAnnounced := isLiveSmokeHold(prState) || prState.LiveSmokeHoldAnnounced
		// GH-5599: every (re)escalation waits for a fresh decision — a decision
		// recorded for an earlier hold (before a rebase / retry re-drove the PR)
		// must not release this one on the next tick.
		c.resetApprovalForReescalation(ctx, prState)
		prState.Stage = StageAwaitApproval
		// GH-3569: record WHY this PR awaits approval so downstream reporting
		// (misconfig error, PR comment) names the actual trigger instead of
		// blaming env require_approval.
		prState.EscalationReason = escalateReason
		if c.notifier != nil {
			if err := c.notifier.NotifyApprovalRequired(ctx, prState); err != nil {
				c.log.Warn("failed to send approval notification", "error", err)
			}
		}
		if len(liveSmokeBullets) > 0 && !liveSmokeAlreadyAnnounced {
			c.postLiveSmokeHoldComment(ctx, prState, liveSmokeBullets)
			prState.LiveSmokeHoldAnnounced = true
		}
		if preReviewReason != "" {
			c.recordExecutionEvent(prState, StageCIPassed, memory.StageAwaitingApproval,
				fmt.Sprintf("pre_pr_review_hold: %s", preReviewReason))
		}
		if testEvidenceHeld {
			c.postTestEvidenceHoldComment(ctx, prState, escalateReason)
			c.recordExecutionEvent(prState, StageCIPassed, memory.StageAwaitingApproval,
				fmt.Sprintf("test_evidence_hold: %s", escalateReason))
		}
		return nil
	}

	if c.resolvedRequireApproval {
		c.log.Info("awaiting approval before merge", "pr", prState.PRNumber)
		c.resetApprovalForReescalation(ctx, prState)
		prState.Stage = StageAwaitApproval
		prState.EscalationReason = c.requireApprovalReason()

		// Notify approval required
		if c.notifier != nil {
			if err := c.notifier.NotifyApprovalRequired(ctx, prState); err != nil {
				c.log.Warn("failed to send approval notification", "error", err)
			}
		}
	} else {
		c.log.Info("proceeding to merge",
			"pr", prState.PRNumber,
			"env", c.config.EnvironmentName(),
		)
		prState.Stage = StageMerging
	}
	return nil
}

// liveSmokeReasonPrefix starts the EscalationReason segment that names a
// live-smoke Not-verified hold (GH-5568/GH-5597). Approval handling keys off it
// (isLiveSmokeHold): such a hold must fail closed on timeout (GH-5599).
const liveSmokeReasonPrefix = "Not verified list names a key-gated / live-service check: "

// liveSmokeApprovalNote is shown to the approver in the chat approval request:
// approving a live-smoke hold is a statement that the check was run by a human.
const liveSmokeApprovalNote = "Approving means YOU ran the key-gated / live-service check(s) listed above — Pilot could not run them. If the approval times out the PR is rejected, never merged."

// isLiveSmokeHold reports whether the PR's current escalation includes the
// live-smoke Not-verified hold.
func isLiveSmokeHold(prState *PRState) bool {
	return strings.Contains(prState.EscalationReason, liveSmokeReasonPrefix)
}

// liveSmokeBulletsFromReason recovers the bullet list from an EscalationReason
// built by handleCIPassed (the live-smoke segment is appended last). As a
// guard against a later segment leaking in as a fake bullet, the remainder is
// also cut at a following Pre-PR review segment. Returns nil when the reason
// carries no live-smoke segment.
func liveSmokeBulletsFromReason(reason string) []string {
	_, after, found := strings.Cut(reason, liveSmokeReasonPrefix)
	if !found {
		return nil
	}
	if before, _, ok := strings.Cut(after, "; "+preReviewReasonPrefix); ok {
		after = before
	}
	return strings.Split(after, "; ")
}

// resetApprovalForReescalation clears all approval state so a PR (re)entering
// StageAwaitApproval waits for a fresh decision (GH-5599). Only
// rescindApprovalOnCIRegression used to do this; every other re-escalation
// (rebase / infra retry / base retarget → CI re-pass → hold again) inherited
// the previous hold's DecisionApproved and merged a head nobody approved.
// The pending request is cancelled AFTER the ID is cleared so the manager's
// cancel-triggered timeout write cannot match this PR. It is cancelled by its
// ID, not by its task: that also reaches a request restored after a restart,
// and a later decision on it is refused (GH-7295).
func (c *Controller) resetApprovalForReescalation(ctx context.Context, prState *PRState) {
	staleRequestID := prState.ApprovalRequestID
	if staleRequestID == "" && prState.ApprovalDecision == "" && prState.ApprovalRequestedAt.IsZero() {
		return
	}
	c.log.Info("re-escalation: resetting stale approval state so a fresh decision is required",
		"pr", prState.PRNumber, "stale_request_id", staleRequestID, "stale_decision", prState.ApprovalDecision)
	prState.ApprovalRequestID = ""
	prState.ApprovalDecision = ""
	prState.ApprovalDecisionBy = ""
	prState.ApprovalDecisionReason = ""
	prState.ApprovalRejectNotified = false
	prState.ApprovalRequestedAt = time.Time{}
	prState.ApprovalTimeout = 0
	if c.approvalMgr != nil {
		c.approvalMgr.Cancel(ctx, staleRequestID)
	}
}

// restartCIWaitForNewHead restarts the CI wait for a head commit that just
// replaced the stored one: the wait clock measures the new run (GH-4859) and
// the stored CI status no longer describes the head (GH-6988).
func (c *Controller) restartCIWaitForNewHead(prState *PRState) {
	prState.CIWaitStartedAt = c.ciNow()
	prState.CIStatus = CIPending
}

// headMovedBackToWaitingCI sends a PR back to StageWaitingCI when the head
// GitHub reports is not the commit whose CI passed (GH-6988). A push after the
// CI pass used to ride the old commit's green CI (and approval) into the
// merge. An empty head is "not known" and changes nothing. Returns true when
// the PR was sent back; the caller then stops processing it this tick.
func (c *Controller) headMovedBackToWaitingCI(ctx context.Context, prState *PRState, head string) bool {
	if head == "" || head == prState.HeadSHA {
		return false
	}
	from := prState.Stage
	old := prState.HeadSHA
	c.log.Info("head moved after CI pass — back to waiting_ci",
		"pr", prState.PRNumber,
		"old", ShortSHA(old),
		"new", ShortSHA(head),
		"from", from,
	)
	prState.HeadSHA = head
	prState.Stage = StageWaitingCI
	c.restartCIWaitForNewHead(prState)
	c.resetApprovalForReescalation(ctx, prState)
	c.recordExecutionEvent(prState, from, memory.StageWaitingCI,
		fmt.Sprintf("pr #%d: head moved after CI pass — back to waiting_ci (%s -> %s, from %s)",
			prState.PRNumber, ShortSHA(old), ShortSHA(head), from))
	return true
}

// testEvidenceLogMaxLen bounds how much combined CI job log text the
// test-evidence gate (GH-4329) reads per PR — generous enough to see a full
// `go test`/vitest summary without risking unbounded memory on a pathological
// log.
const testEvidenceLogMaxLen = 50_000

// postTestEvidenceHoldComment posts a PR comment explaining why the
// test-evidence gate (GH-4329) held auto-merge. Best-effort: a comment failure
// is logged and swallowed, matching the fail-open posture of the gate itself —
// the PR is already safely parked in StageAwaitApproval regardless.
func (c *Controller) postTestEvidenceHoldComment(ctx context.Context, prState *PRState, reason string) {
	body := fmt.Sprintf("🛑 **Auto-merge held: test-evidence gate**\n\n%s\n\n"+
		"CI reported success, but the test-evidence heuristic (GH-4329) could not "+
		"confirm this PR was actually exercised by tests. Merge requires human "+
		"approval via the usual approve/reject flow.", reason)
	if _, err := c.ghClient.AddComment(ctx, c.owner, c.repo, prState.PRNumber, body); err != nil {
		c.log.Warn("test-evidence gate: failed to post PR comment", "pr", prState.PRNumber, "error", err)
	}
}

// postLiveSmokeHoldComment explains why the live-smoke Not-verified hold
// (GH-5568) parked the PR in StageAwaitApproval and how to release it.
// Best-effort: the PR is already safely parked regardless.
func (c *Controller) postLiveSmokeHoldComment(ctx context.Context, prState *PRState, bullets []string) {
	body := fmt.Sprintf("Holding PR #%d for human approval: its **Not verified** section lists a check the acceptance-evidence gate cannot run (live smoke / real API key / external service):\n\n- %s\n\nRun it, then approve the PR through the usual approval flow — approving means the check was run.",
		prState.PRNumber, strings.Join(bullets, "\n- "))
	if _, err := c.ghClient.AddComment(ctx, c.owner, c.repo, prState.PRNumber, body); err != nil {
		c.log.Warn("live-smoke hold: failed to post PR comment", "pr", prState.PRNumber, "error", err)
	}
}

// handleCIFailed creates fix issue via feedback loop.
// GH-1566: Tracks CI fix iteration depth to prevent infinite cascade.
// Each fix issue embeds an iteration counter in autopilot-meta; when the
// counter reaches MaxCIFixIterations the PR transitions to StageFailed
// instead of spawning another fix issue.
// ciFailedChecksSummary formats a stable one-line description of a CI
// failure, reused for PR/issue comments and escalateAndHold reasons across
// handleCIFailed's rungs: "CI checks failed" when GetFailedChecks returned
// nothing more specific, or "CI checks failed (check1, check2)" otherwise.
func ciFailedChecksSummary(failedChecks []string) string {
	if len(failedChecks) == 0 {
		return "CI checks failed"
	}
	return fmt.Sprintf("CI checks failed (%s)", strings.Join(failedChecks, ", "))
}

// spawnFailureIssue is the single seam through which every CI-failure rung
// (pre-merge handleCIFailed and post-merge handlePostMergeCI today; any
// future rung tomorrow) must create a continuation fix issue via
// c.feedbackLoop.CreateFailureIssue. GH-4826: the incident behind this
// function was PR#4818's CI-failure close arming BOTH recovery paths at
// once — the spawned fix issue (#4820) AND the source issue's own
// pilot-retry-ready re-queue (#4817 → PR#4821) — because the branch that
// spawned the fix issue was trusted to also remember to mark the source
// terminal, and a sibling branch (the post-merge rung) did not. Centralizing
// the create call here, at the one place CreateFailureIssue is ever called,
// means every rung shares the same spawn behavior instead of having to
// reimplement it.
//
// GH-5351: this used to also set prState.TerminalLabel = github.LabelSuperseded
// the instant CreateFailureIssue succeeded, which notifyExternalClose read on
// the very next poll to mark the source issue pilot-superseded — before the
// fix issue's own PR existed, let alone before its diff was known. That
// eager label write is gone: the PR this fix issue was spawned to replace is
// now closed via markSelfClosed (GH-5351; see handleCIFailed), which makes
// checkExternalMergeOrClose skip notifyExternalClose for this close
// entirely, so pilot-superseded is never written here. Instead,
// verifyFixPRDeliversSourceScope (owner_death.go) applies it later, once the
// fix PR actually merges and its diff confirms it genuinely continues the
// origin PR's scope — the changed-file set recorded below
// (RecordOriginScope) is what that gate compares against.
func (c *Controller) spawnFailureIssue(ctx context.Context, prState *PRState, failureType FailureType, failedChecks []string, logs string, iteration int) (int, error) {
	issueNum, err := c.feedbackLoop.CreateFailureIssue(ctx, prState, failureType, failedChecks, logs, iteration)
	if err == nil && issueNum > 0 {
		c.recordFixIssuePlaneLink(prState, issueNum)
	}
	if err == nil && issueNum > 0 && c.stateStore != nil {
		// GH-5351: record the origin PR's changed-file set now, while it's
		// still cheap to fetch — the origin PR is normally closed and
		// untracked within one poll tick of this call (removePRTracking),
		// well before the fix PR eventually merges and
		// verifyFixPRDeliversSourceScope needs this data. Fail open: a
		// ListPullRequestFiles hiccup here must not block the fix-issue
		// hand-off itself, only leave the later gate to fall back to a live
		// re-fetch.
		files, ferr := c.ghClient.ListPullRequestFiles(ctx, c.owner, c.repo, prState.PRNumber)
		if ferr != nil {
			c.log.Warn("spawnFailureIssue: failed to list origin PR files for scope recording, continuing without it",
				"pr", prState.PRNumber, "fix_issue", issueNum, "error", ferr)
		} else {
			names := make([]string, 0, len(files))
			for _, f := range files {
				if f != nil {
					names = append(names, f.Filename)
				}
			}
			if rerr := c.stateStore.RecordOriginScope(c.repoKey(), issueNum, prState.PRNumber, names); rerr != nil {
				c.log.Warn("spawnFailureIssue: failed to record origin scope, continuing without it",
					"pr", prState.PRNumber, "fix_issue", issueNum, "error", rerr)
			}
		}
	}
	return issueNum, err
}

// gh4997CIFixSpawnGate re-reads the origin PR (and, for a pre-merge
// continuation, the origin issue) from GitHub immediately before
// handleCIFailed mints a fix issue, rather than trusting the possibly-stale
// failure event that reached this rung. #4995 (08-19) was created 45s after
// #4988 had already been delivered by a superseding retry: PR#4994 (gen 1)
// failed CI and was closed without merging, PR#4996 merged and closed #4988
// — the fix-issue spawn ran anyway and burned a generation "fixing" a PR
// nothing depended on any more.
//
// Two gates, checked in order:
//
//   - origin_pr_closed: the failing PR itself was closed without merging —
//     retry/supersede flows close first-generation PRs as a matter of
//     course, so a closed-not-merged PR's CI failure is moot by definition.
//   - origin_issue_closed: the origin ticket issue closed (delivered, or
//     otherwise) before this continuation could be minted — same PR, but a
//     sibling/retry PR delivered the ticket first.
//
// This gate is wired into handleCIFailed (the pre-merge rung) only, not the
// post-merge rung's spawnFailureIssue call: a post-merge PR is, by
// construction, always State=closed+Merged=true (never closed-without-
// merging, so origin_pr_closed is a no-op there anyway), and its origin
// issue is *normally* already closed by handleMerging before StagePostMergeCI
// is even reached (see the comment at that call site) — applying
// origin_issue_closed there would silently stop every legitimate post-merge
// fix spawn.
//
// Both GitHub reads fail open (log + proceed) on a transient error — an API
// hiccup must not block a legitimate spawn.
func (c *Controller) gh4997CIFixSpawnGate(ctx context.Context, prState *PRState) (skip bool, gate string) {
	pr, err := c.ghClient.GetPullRequest(ctx, c.owner, c.repo, prState.PRNumber)
	if err != nil {
		c.log.Warn("CI-fix spawn gate: failed to re-read PR state, proceeding (fail-open)",
			"pr", prState.PRNumber, "error", err)
		return false, ""
	}
	if pr.State == github.StateClosed && !pr.Merged {
		return true, "origin_pr_closed"
	}

	if prState.IssueNumber > 0 {
		issue, err := c.ghClient.GetIssue(ctx, c.owner, c.repo, prState.IssueNumber)
		if err != nil {
			c.log.Warn("CI-fix spawn gate: failed to re-read origin issue state, proceeding (fail-open)",
				"issue", prState.IssueNumber, "pr", prState.PRNumber, "error", err)
			return false, ""
		}
		if issue.State == github.StateClosed {
			return true, "origin_issue_closed"
		}
	}

	return false, ""
}

func (c *Controller) handleCIFailed(ctx context.Context, prState *PRState) error {
	// GH-4533: classify the failure as code vs. CI infrastructure outage
	// before doing anything else. An infra-classified failure with retry
	// budget remaining short-circuits straight into a rerun, skipping the
	// iteration/size guards and fix-issue machinery below entirely — there is
	// nothing in the PR's own code for those to act on. infraNote carries an
	// optional human-readable reason (currently only set on budget
	// exhaustion) folded into prState.Error if this falls through anyway.
	perCheckLogs := c.ciMonitor.GetFailedCheckLogsByCheck(ctx, prState.HeadSHA)
	// TASK-507: classify through the shared seam so the optional Jev
	// classifier (shadow by default) sits behind the regex floor.
	classification := c.classifyCIFailure(ctx, perCheckLogs)
	failureClass := classification.Class
	c.logCIFailureClassification(prState, perCheckLogs, classification.PerCheck, failureClass)

	// TASK-459 Phase 2: construct the evidence-carrying Verdict once, right
	// at the classification boundary. Every destructive rung below (close on
	// MaxCIFixIterations, fix-issue spawn) is now gated on
	// verdict.AuthorizesDestructive() rather than comparing failureClass
	// directly — failureClass itself stays in scope for metrics/logging and
	// the platform-breaker correlation gate below, which are observational,
	// not decision points this task migrates.
	verdict := classification.Verdict

	// GH-4791: record this observation for cross-PR platform-outage
	// correlation before anything else — even PRs that end up auto-retried
	// below (maybeRetryInfraFailure) or otherwise short-circuited still feed
	// the correlation signal.
	platformBreakerResult := c.platformBreaker.Observe(prState.PRNumber, c.repoKey(), failureClass)
	c.metrics.SetPlatformBreakerOpen(platformBreakerResult.Open)
	c.alertPlatformBreakerTransition(platformBreakerResult)

	if failureClass == FailureClassInfraBilling {
		c.alertBillingRefusalOnce(perCheckLogs)
	}
	infraNote, retried := c.maybeRetryInfraFailure(ctx, prState, perCheckLogs, verdict)
	if retried {
		return nil
	}

	// GH-4791/GH-4792: while the platform-outage breaker is open, every
	// irreversible action below (escalateAndHold, fix-issue creation,
	// ClosePullRequest) is suppressed — a correlated burst of infra/unknown-
	// class failures across distinct PRs means CI signal is not trustworthy
	// right now, regardless of what this specific PR's own classification
	// says. GH-4792 (TASK-458 part 2): park at StageFailed with
	// BreakerHoldActive instead of leaving the PR at StageCIFailed for
	// continual per-tick reprocessing — re-observing this same still-failing
	// PR every tick would keep refreshing PlatformBreaker's quiet-period
	// clock and the breaker could never time-close on its own. Held PRs are
	// re-driven back to StageWaitingCI by ReDriveBreakerHeldPRs once the
	// breaker's periodic monitor observes it close (see EvaluateClose —
	// close is evaluated on a timer, not just as an Observe side effect, so
	// a held PR's own silence doesn't prevent the breaker from noticing the
	// outage ended).
	if platformBreakerResult.Open {
		c.metrics.RecordPlatformBreakerTrip()
		c.log.Warn("platform-outage breaker open — holding PR instead of taking destructive CI-failure action",
			"pr", prState.PRNumber, "class", failureClass)
		prState.BreakerHoldActive = true
		prState.Stage = StageFailed
		return nil
	}

	// GH-4779 THE INVARIANT: a CIFailure aggregate with zero gathered
	// evidence must never fall through to the destructive fix-issue/close
	// path below. TASK-459 Phase 2 now enforces this via
	// verdict.AuthorizesDestructive() rather than a hand-written
	// FailureClassUnknown comparison — verdict is Unknown/evidence-free
	// exactly when perCheckLogs came back empty despite CI's own aggregate
	// status already being CIFailure to reach handleCIFailed at all (the
	// check-runs list API call itself failed, or no in-scope check run
	// actually carried a CIFailure-mapped conclusion). maybeRetryInfraFailure
	// above already gave this the same infra-rerun chance as a classified
	// infra failure (its gate now also admits FailureClassUnknown); reaching
	// here means that path found nothing to rerun (there is no job ID to
	// resolve when there is no evidence), so hold for a human instead of
	// closing a PR autopilot never actually looked at.
	if !verdict.AuthorizesDestructive() {
		failedChecks, err := c.ciMonitor.GetFailedChecks(ctx, prState.HeadSHA)
		if err != nil {
			c.log.Warn("failed to get failed checks for zero-evidence escalation", "pr", prState.PRNumber, "error", err)
		}
		comment := fmt.Sprintf("CI reported failure, but no evidence could be gathered from any check run to classify it — holding this PR for manual review instead of closing it blind.%s %s",
			infraNote, ciFailedChecksSummary(failedChecks))
		c.escalateAndHold(ctx, prState, "CI failure with zero gathered evidence", []string{labelNeedsHuman}, comment, true)
		c.metrics.RecordPRFailed()
		c.metrics.RecordPRFailedClass(failureClass)
		c.recordCIFailVerdict(failureClass)
		return nil
	}

	failedChecks, err := c.ciMonitor.GetFailedChecks(ctx, prState.HeadSHA)
	if err != nil {
		c.log.Warn("failed to get failed checks", "error", err)
		// Continue with empty list
	}

	// Notify CI failure
	if c.notifier != nil {
		if err := c.notifier.NotifyCIFailed(ctx, prState, failedChecks); err != nil {
			c.log.Warn("failed to send CI failure notification", "error", err)
		}
	}

	// GH-1566: Check CI fix iteration depth from the originating issue.
	// If this PR was created from an autopilot-fix issue, that issue's body
	// contains an iteration counter. Stop the cascade when limit is reached.
	iteration := 0
	if prState.IssueNumber > 0 && c.config.MaxCIFixIterations > 0 {
		issue, err := c.ghClient.GetIssue(ctx, c.owner, c.repo, prState.IssueNumber)
		if err != nil {
			c.log.Warn("failed to fetch issue for iteration check", "issue", prState.IssueNumber, "error", err)
			// Continue with iteration=0 (safe: won't block on transient error)
		} else {
			iteration = parseAutopilotIteration(issue.Body)
		}

		if iteration >= c.config.MaxCIFixIterations {
			c.log.Warn("CI fix iteration limit reached, stopping cascade",
				"pr", prState.PRNumber,
				"issue", prState.IssueNumber,
				"iteration", iteration,
				"max", c.config.MaxCIFixIterations,
				"execution_mode", c.config.ExecutionMode,
			)

			reason := fmt.Sprintf("CI fix iteration limit reached (%d/%d): stopping cascade to prevent infinite loop", iteration, c.config.MaxCIFixIterations)
			if len(failedChecks) > 0 {
				reason = fmt.Sprintf("%s (failing checks: %s)", reason, strings.Join(failedChecks, ", "))
			}

			if c.config.ExecutionMode == executionModeSequential {
				// Close the failed PR so the sequential poller can unblock
				if err := c.ghClient.ClosePullRequest(ctx, c.owner, c.repo, prState.PRNumber); err != nil {
					c.log.Warn("failed to close failed PR", "pr", prState.PRNumber, "error", err)
				}

				// GH-3260: Sync board card to "Blocked/Failed" column on execution failure (iteration limit).
				if c.boardSync != nil && prState.IssueNodeID != "" && c.failStatus != "" {
					if err := c.boardSync.UpdateProjectItemStatus(ctx, prState.IssueNodeID, c.failStatus); err != nil {
						c.log.Warn("board sync on exec failure (iteration limit) failed", "pr", prState.PRNumber, "error", err)
						c.alertBoardSyncScopeFailureOnce(err)
					}
				}

				// GH-3806: name the reason and terminal outcome so notifyExternalClose
				// (which fires on the next poll once it sees this PR closed) can post a
				// PR/issue comment and correct the issue's labels instead of silently
				// leaving a stale pilot-in-progress/pilot-done on discarded work.
				prState.Stage = StageFailed
				prState.Error = reason
				prState.TerminalLabel = github.LabelFailed
				c.metrics.RecordIssueProcessed("failed")
			} else {
				// GH-5227/TASK-486: under any non-sequential mode (including
				// empty/unset, which defaults to auto) nothing is blocked
				// waiting on this PR to close — the SDK poller dispatches
				// independently — so closing here would discard the branch
				// and any salvageable work for no benefit. Hold for a human
				// instead, mirroring the other escalateAndHold branches in
				// this function; notifyExternalClose only fires on an
				// actual close, so the comment is posted inline here.
				comment := fmt.Sprintf("%s No further automated CI-fix attempts will be made.", reason)
				c.escalateAndHold(ctx, prState, reason, []string{labelNeedsHuman}, comment, false)
			}
			c.metrics.RecordPRFailed()
			c.metrics.RecordPRFailedClass(failureClass)
			c.recordCIFailVerdict(failureClass)
			return nil
		}
	}

	// GH-2588: Cascade-2 size-guard — if the failing PR already exceeds the size floor,
	// it is a likely contamination cascade. Refuse to spawn another fix(ci) issue.
	if c.config.MaxCIFixPRSize > 0 {
		files, err := c.ghClient.ListPullRequestFiles(ctx, c.owner, c.repo, prState.PRNumber)
		if err != nil {
			c.log.Warn("CI fix size guard: ListPullRequestFiles failed, skipping guard (fail-open)",
				"pr", prState.PRNumber, "error", err)
			// Fall through — belt-and-suspenders: merge-time SizeFloor gate in handleCIPassed catches it.
		} else {
			// GH-4284: exclude test (`_test.go`) and bookkeeping (`.agent/**`)
			// additions the same way SizeFloorReason does, via the shared
			// productionAdditions helper — a well-tested PR (#4279: ~90
			// production / ~290 test / 28 bookkeeping of 421 total) must not
			// be mistaken for cascade contamination just because it has tests.
			production, bookkeeping, test := productionAdditions(files)
			if production > c.config.MaxCIFixPRSize {
				// GH-5360: a large PR failing CI on a small number of
				// lint/vet/fmt annotations (PR #5356's incident: 387
				// production additions, one golangci-lint `unused` finding)
				// is exactly the case where an automated fix issue is
				// cheapest and a human hold is most expensive — the size
				// guard's purpose is to stop fix-loop churn on PRs whose
				// failure itself is evidence of contamination, not to block
				// a one-line lint fix on an otherwise-healthy large PR.
				// sizeGuardAnnotationExemption only exempts when every
				// gathered failed check is a real compiler/lint annotation
				// on a lint/vet/fmt-named check and the total annotation
				// count stays small — a failing `test` job or a multi-
				// annotation failure still falls through to the guard below.
				if exempt, annotationCount := sizeGuardAnnotationExemption(perCheckLogs); exempt {
					c.log.Info("CI fix size guard exempted — small lint/vet/fmt annotation count overrides size floor",
						"pr", prState.PRNumber, "production_additions", production, "limit", c.config.MaxCIFixPRSize,
						"annotation_count", annotationCount, "max_annotations", ciFixSizeGuardAnnotationExemptionMax)
				} else {
					c.log.Warn("CI fix size guard fired — failing PR exceeds size floor, refusing to spawn fix issue",
						"pr", prState.PRNumber, "production_additions", production, "test_additions", test,
						"bookkeeping_additions", bookkeeping, "limit", c.config.MaxCIFixPRSize)
					// GH-3260: Sync board card to "Blocked/Failed" column on execution failure (size guard).
					if c.boardSync != nil && prState.IssueNodeID != "" && c.failStatus != "" {
						if err := c.boardSync.UpdateProjectItemStatus(ctx, prState.IssueNodeID, c.failStatus); err != nil {
							c.log.Warn("board sync on exec failure (size guard) failed", "pr", prState.PRNumber, "error", err)
							c.alertBoardSyncScopeFailureOnce(err)
						}
					}
					// GH-4459: never self-close here — a closed PR with no fix
					// issue to continue the work is the exact dead end that lost
					// the GH-4415 fix twice. Hold for a human instead, PR and
					// branch intact.
					comment := fmt.Sprintf("CI fix size guard fired: PR has %d production additions, over limit %d%s (likely cascade contamination). No fix issue will be created. %s",
						production, c.config.MaxCIFixPRSize, excludedAdditionsSuffix(bookkeeping, test), ciFailedChecksSummary(failedChecks))
					c.escalateAndHold(ctx, prState, sizeGuardHoldReason, []string{labelNeedsHuman}, comment, true)
					c.metrics.RecordPRFailed()
					c.metrics.RecordPRFailedClass(failureClass)
					c.recordCIFailVerdict(failureClass)
					return nil
				}
			}
		}
	}

	// GH-4997: race-tolerant gate, checked as late as possible (right before
	// the fix issue is minted, not from the cached failure event that
	// triggered this call) — #4995 was created 45s *after* #4988 had already
	// been delivered by a superseding retry (#4994 failed CI and closed
	// without merging; #4996 merged and closed #4988). By the time this rung
	// got here, the failure it was about to spawn a fix for no longer had a
	// live origin. See gh4997CIFixSpawnGate's doc comment for why this only
	// applies to the pre-merge rung.
	if skip, gate := c.gh4997CIFixSpawnGate(ctx, prState); skip {
		c.log.Info("CI-fix spawn skipped: origin already resolved via another path",
			"pr", prState.PRNumber, "issue", prState.IssueNumber, "gate", gate)
		if gate == "origin_issue_closed" {
			// The origin issue was delivered through another path (e.g. a
			// superseding retry) while this PR's own CI failure was still in
			// flight, so this PR is now orphaned — close it so the
			// sequential poller's merge waiter doesn't block forever on a PR
			// that will never merge (mirrors the successful-spawn close
			// below). gate == origin_pr_closed needs no such close: the PR
			// is already closed by definition.
			if cerr := c.ghClient.ClosePullRequest(ctx, c.owner, c.repo, prState.PRNumber); cerr != nil {
				c.log.Warn("CI-fix spawn gate: failed to close orphaned PR", "pr", prState.PRNumber, "error", cerr)
			}
		}
		prState.Stage = StageFailed
		prState.Error = fmt.Sprintf("CI-fix spawn skipped: %s (GH-4997)", gate)
		c.metrics.RecordPRFailed()
		c.metrics.RecordPRFailedClass(failureClass)
		c.recordCIFailVerdict(failureClass)
		return nil
	}

	// GH-1567: Fetch actual CI error logs to include in fix issues.
	// This prevents Pilot from having to rediscover errors by running linter/tests itself.
	// GH-4460: failing-step-tail excerpts (not whole-job/head-of-log) so the
	// continuation issue body is self-contained enough to pass preflight.
	ciLogs := c.ciMonitor.GetFailedCheckExcerpts(ctx, prState.HeadSHA)

	issueNum, err := c.spawnFailureIssue(ctx, prState, FailureCIPreMerge, failedChecks, ciLogs, iteration+1)
	// GH-4459: the PR must never be closed unless the continuation fix issue
	// actually cleared preflight admission — CreateFailureIssue's dedup guard
	// can legitimately return (0, nil) when a claim is in flight but not yet
	// recorded (GH-4307), and a transient error from the create call itself
	// leaves nothing to continue the work either way. Closing the PR in
	// either case is the exact dead end that lost the GH-4415 fix twice:
	// hold for a human instead, PR and branch intact, rather than looping
	// silently (a retry after a real create error will keep re-hitting the
	// already-claimed dedup key and observe the same decline).
	if err != nil || issueNum <= 0 {
		if err != nil {
			c.log.Warn("CI-fix continuation declined at preflight: failed to create fix issue",
				"pr", prState.PRNumber, "error", err)
		} else {
			c.log.Warn("CI-fix continuation declined at preflight: no fix issue number returned",
				"pr", prState.PRNumber)
		}
		comment := fmt.Sprintf("Could not create a continuation fix issue for this CI failure — holding this PR for manual review instead of closing it with no follow-up. %s",
			ciFailedChecksSummary(failedChecks))
		c.escalateAndHold(ctx, prState, "CI-fix continuation declined at preflight", []string{labelNeedsHuman}, comment, true)
		c.metrics.RecordPRFailed()
		c.metrics.RecordPRFailedClass(failureClass)
		c.recordCIFailVerdict(failureClass)
		return nil
	}

	// GH-1964/GH-1979: Learn from CI failure patterns (self-improvement).
	// Guard: skip learning when CI logs are empty/whitespace (nothing to extract).
	if c.learningLoop != nil && strings.TrimSpace(ciLogs) != "" {
		projectPath := c.repoKey()
		if learnErr := c.learningLoop.LearnFromCIFailure(ctx, projectPath, ciLogs, failedChecks); learnErr != nil {
			c.log.Warn("Failed to learn from CI failure", slog.Any("error", learnErr))
		}
	}

	// Notify fix issue created
	if c.notifier != nil {
		if err := c.notifier.NotifyFixIssueCreated(ctx, prState, issueNum); err != nil {
			c.log.Warn("failed to send fix issue notification", "error", err)
		}
	}

	c.log.Info("created fix issue for CI failure", "pr", prState.PRNumber, "issue", issueNum)

	// GH-5351: stamp the self-close marker before the close call itself —
	// the #275 incident was exactly this close going unmarked, so the next
	// poll's checkExternalMergeOrClose read it back as an external close and
	// ran the destructive relabel/branch-delete path. Stamping first (rather
	// than only on ClosePullRequest success) means the marker is in place
	// even if this call errors and GitHub's close still lands moments later.
	c.markSelfClosed(prState, issueNum)
	c.markOriginalSuperseded(prState, issueNum)

	// GH-5361: persist the marker immediately rather than relying solely on
	// ProcessPR's tail persistPRState call. A daemon death between the
	// markSelfClosed above and that tail persist would otherwise lose the
	// in-memory-only marker entirely — the next restart's
	// checkExternalMergeOrClose would then read the close GitHub already
	// performed as external and run the destructive relabel/branch-delete
	// path this marker exists to prevent.
	c.persistPRState(prState)

	// Close the failed PR on GitHub so the sequential poller's merge waiter
	// can unblock and pick up the fix issue. Without this, the poller stays
	// blocked in WaitWithCallback() waiting for a PR that will never merge.
	if err := c.ghClient.ClosePullRequest(ctx, c.owner, c.repo, prState.PRNumber); err != nil {
		c.log.Warn("failed to close failed PR", "pr", prState.PRNumber, "error", err)
		// Non-fatal: merge waiter will eventually timeout
	} else {
		c.log.Info("closed failed PR", "pr", prState.PRNumber, "fix_issue", issueNum)
	}

	// GH-3806/GH-4826: name the reason and the follow-up issue that now owns
	// this work. GH-5351: this close is now marked via markSelfClosed above,
	// so checkExternalMergeOrClose skips notifyExternalClose for it entirely
	// — pilot-superseded is no longer applied here (or by spawnFailureIssue
	// at spawn time). verifyFixPRDeliversSourceScope (owner_death.go) applies
	// it later instead, once the fix PR this issue owns actually merges and
	// its diff confirms it delivers this PR's origin scope. GH-5247: this is
	// a healthy hand-off, not a pipeline failure —
	// c.metrics.RecordPRFailed()/RecordPRFailedClass() are deliberately NOT
	// called here (they overcounted every routine revision cycle as a
	// defect). c.recordCIFailVerdict is kept: the CI run genuinely failed,
	// which is an orthogonal, still-true fact tracked independently of
	// whether the resulting PR close is classified as a failure or a
	// hand-off.
	prState.Stage = StageFailed
	prState.Error = fmt.Sprintf("%s; fix issue #%d created to continue this work%s", ciFailedChecksSummary(failedChecks), issueNum, infraNote)
	c.recordCIFailVerdict(failureClass)
	return nil
}

// maxInfraRerunBudget caps how many times handleCIFailed will auto-retry a
// single PR's failed jobs after classifying the failure as a CI
// infrastructure outage (GH-4533), scoped per HeadSHA via
// PRState.InfraRerunSHA/InfraRerunCount. Once exhausted on a given SHA, the
// failure falls through to the normal fix-issue path even though it is still
// classified infra — a genuinely flaky runner deserves a couple of retries,
// not an unbounded loop.
const maxInfraRerunBudget = 2

// maxPostMergeCodeRerunBudget is the one-shot re-run a code-class post-merge
// failure gets per PostMergeSHA before a fix issue is filed (GH-6125).
const maxPostMergeCodeRerunBudget = 1

// maybeRetryInfraFailure auto-retries prState's failed jobs when every
// scoped failed check classifies as a CI infrastructure outage and the
// per-SHA retry budget is not yet exhausted (GH-4533). Returns retried=true
// when a rerun was actually issued and prState was mutated into
// StageWaitingCI — the caller must return nil immediately without falling
// through to the fix-issue path. When retried is false, note carries an
// optional human-readable reason (currently only set on budget exhaustion)
// to fold into the eventual prState.Error.
//
// GH-4779: the gate also admits FailureClassUnknown (zero gathered
// evidence), giving it the same infra-rerun chance an actual infra
// classification gets, on the same budget (scope fence: no change to the
// budget or its semantics). In practice this is a no-op for Unknown —
// classifyPRFailure only returns it when checks is empty, so
// rerunInfraFailures below has no job IDs to resolve and falls through with
// retried=false — but it costs nothing to try, and it means a future signal
// that lets Unknown carry partial evidence doesn't need this gate revisited.
//
// TASK-459 Phase 2: takes verdict rather than a raw FailureClass — the gate
// below reads verdict.Class(), which is hardened to read a zero-value
// Verdict as Unknown (never a bare "" that could slip past the IsInfra()
// check). This retry gate deliberately does not also require
// verdict.AuthorizesDestructive(): retrying is the non-destructive rung, and
// Unknown must still get the same rerun chance an evidenced infra
// classification gets, per the GH-4779 note above.
func (c *Controller) maybeRetryInfraFailure(ctx context.Context, prState *PRState, checks []FailedCheckLog, verdict Verdict) (note string, retried bool) {
	class := verdict.Class()
	if (!class.IsInfra() && class != FailureClassUnknown) || c.stepLogClient == nil {
		return "", false
	}

	// A new HeadSHA resets the effective budget to 0 even though
	// InfraRerunCount itself is not zeroed until the next successful retry —
	// see PRState.InfraRerunSHA doc comment.
	effectiveCount := prState.InfraRerunCount
	if prState.HeadSHA != prState.InfraRerunSHA {
		effectiveCount = 0
	}
	if effectiveCount >= maxInfraRerunBudget {
		c.log.Warn("CI infra-failure retry budget exhausted, falling through to fix-issue path",
			"pr", prState.PRNumber, "sha", ShortSHA(prState.HeadSHA), "attempts", effectiveCount)
		return fmt.Sprintf(" (infra retries exhausted (%d/%d))", effectiveCount, maxInfraRerunBudget), false
	}

	rerunCount := c.rerunInfraFailures(ctx, prState, checks)
	if rerunCount == 0 {
		// Fail-safe: couldn't resolve/rerun anything (e.g. job/run lookup
		// errors across the board) — fall through without charging the
		// budget, since nothing was actually retried.
		c.log.Warn("CI classified as infra outage but no jobs could be rerun, falling through to fix-issue path",
			"pr", prState.PRNumber, "sha", ShortSHA(prState.HeadSHA))
		return "", false
	}

	prState.InfraRerunCount = effectiveCount + 1
	prState.InfraRerunSHA = prState.HeadSHA
	prState.Stage = StageWaitingCI
	// GH-4855: this re-entry explicitly triggers a brand-new CI run, so the
	// wait deadline must be measured from now, not from whenever the PR
	// originally entered StageWaitingCI. Without this, a PR that already
	// waited most of its budget before the original failure can have its
	// freshly-triggered rerun timed out instantly on the very next tick
	// (post-#4853, that instant timeout also stamps a terminal label — see
	// the confirmed-timeout branch in checkPRWaitingCI — permanently
	// stranding a PR whose rerun never got a fair chance to complete).
	// GH-6137 only moved this reset (GH-4855 already did it) onto the
	// waiting-CI clock (ciNow) the pre-merge deadline check reads, so a test
	// clock moves both together, and added the INFO log below. Production is
	// unchanged: ciNow is time.Now() when no ciPollClock is installed.
	prState.CIWaitStartedAt = c.ciNow()
	c.log.Info("CI wait timer restarted after infra re-run",
		"pr", prState.PRNumber, "sha", ShortSHA(prState.HeadSHA), "ci_timer", "restarted")
	c.metrics.RecordCIRun("infra_retry")
	c.log.Warn("CI failure classified as infra outage, auto-retried failed jobs",
		"pr", prState.PRNumber, "sha", ShortSHA(prState.HeadSHA),
		"attempt", prState.InfraRerunCount, "budget", maxInfraRerunBudget, "runs_rerun", rerunCount)
	return "", true
}

// rerunInfraFailures resolves each failed check's job ID to its owning
// workflow run and calls RerunFailedJobs once per unique run (GH-4533): a
// check run's ID doubles as its job ID, but RerunFailedJobs operates on the
// owning run, so several failed checks from the same run must not each
// trigger their own rerun call. Returns the number of unique runs
// successfully rerun; individual resolve/rerun errors are logged and skipped
// rather than aborting the whole batch.
func (c *Controller) rerunInfraFailures(ctx context.Context, prState *PRState, checks []FailedCheckLog) int {
	runIDs := make(map[int64]struct{})
	for _, chk := range checks {
		runID, err := c.stepLogClient.GetWorkflowRunIDForJob(ctx, c.owner, c.repo, chk.JobID)
		if err != nil {
			c.log.Warn("infra retry: failed to resolve workflow run for job",
				"pr", prState.PRNumber, "check", chk.CheckName, "job", chk.JobID, "error", err)
			continue
		}
		runIDs[runID] = struct{}{}
	}

	rerun := 0
	for runID := range runIDs {
		if err := c.stepLogClient.RerunFailedJobs(ctx, c.owner, c.repo, runID); err != nil {
			c.log.Warn("infra retry: RerunFailedJobs failed",
				"pr", prState.PRNumber, "run", runID, "error", err)
			continue
		}
		rerun++
	}
	return rerun
}

// maybeRetryPostMergeInfraFailure is the post-merge analog of
// maybeRetryInfraFailure (GH-4813): before this, handlePostMergeCI had no
// infra-retry leg at all, so an evidenced infra-class post-merge failure
// (e.g. a runner 503 in the post-merge check logs) flowed straight to
// CreateFailureIssue — a junk code-fix issue for a failure that is GitHub's,
// not the repo's (the #4766/#4769/#4775 incident shape, surviving on the
// post-merge rung only). Pre-merge, maybeRetryInfraFailure intercepts infra
// classes upstream of every destructive rung; this gives the post-merge
// rung the same interception.
//
// Budget is tracked separately from the pre-merge InfraRerunCount/
// InfraRerunSHA pair — PostMergeInfraRerunCount/PostMergeInfraRerunSHA,
// scoped to mainSHA rather than HeadSHA, since post-merge monitoring polls
// the main-branch commit, not the PR's head, and the two budgets must not
// share state.
//
// Unlike the pre-merge gate, callers here must NOT fall through to
// CreateFailureIssue when this returns false (budget exhausted, or nothing
// could be rerun) — the caller's contract (and GH-4813's acceptance
// criteria) is that an evidenced infra-class post-merge failure never
// reaches the fix-issue rung; the caller instead falls back to
// escalateAndHold.
func (c *Controller) maybeRetryPostMergeInfraFailure(ctx context.Context, prState *PRState, checks []FailedCheckLog, mainSHA string) bool {
	if c.stepLogClient == nil {
		return false
	}

	// A new mainSHA resets the effective budget to 0, mirroring
	// maybeRetryInfraFailure's HeadSHA handling above.
	effectiveCount := prState.PostMergeInfraRerunCount
	if mainSHA != prState.PostMergeInfraRerunSHA {
		effectiveCount = 0
	}
	if effectiveCount >= maxInfraRerunBudget {
		c.log.Warn("post-merge CI infra-failure retry budget exhausted, holding instead of spawning fix issue",
			"pr", prState.PRNumber, "sha", ShortSHA(mainSHA), "attempts", effectiveCount)
		return false
	}

	rerunCount := c.rerunInfraFailures(ctx, prState, checks)
	if rerunCount == 0 {
		// Fail-safe: couldn't resolve/rerun anything — fall through to the
		// escalateAndHold fallback without charging the budget, since nothing
		// was actually retried.
		c.log.Warn("post-merge CI classified as infra outage but no jobs could be rerun, holding instead of spawning fix issue",
			"pr", prState.PRNumber, "sha", ShortSHA(mainSHA))
		return false
	}

	prState.PostMergeInfraRerunCount = effectiveCount + 1
	prState.PostMergeInfraRerunSHA = mainSHA
	c.restartPostMergeCITimer(prState, mainSHA)
	c.metrics.RecordCIRun("infra_retry")
	c.log.Warn("post-merge CI failure classified as infra outage, auto-retried failed jobs",
		"pr", prState.PRNumber, "sha", ShortSHA(mainSHA),
		"attempt", prState.PostMergeInfraRerunCount, "budget", maxInfraRerunBudget, "runs_rerun", rerunCount)
	return true
}

// restartPostMergeCITimer restarts the post-merge CI wait after a re-run that
// re-ran at least one job (GH-6137): the re-run starts a fresh CI run, so the
// timeout must be measured from now. Without it a slow re-run that outlasts
// what is left of the budget ends in StageFailed with no fix issue and no
// verdict. The no-workflow grace check reads the same timer. It may not have
// run yet: a red check that lands within postMergeCINoWorkflowGrace of the
// timer start triggers a re-run while PostMergeCINoWorkflowChecked is still
// false, and the restart then defers the probe to a full grace after the
// re-run. That is harmless — a SHA with a failed check has CI configured, so
// the probe could only report "configured".
func (c *Controller) restartPostMergeCITimer(prState *PRState, mainSHA string) {
	prState.PostMergeCIStartedAt = time.Now()
	c.log.Info("post-merge CI wait timer restarted after re-run",
		"pr", prState.PRNumber, "sha", ShortSHA(mainSHA), "ci_timer", "restarted")
}

// maybeRetryPostMergeCodeFailure re-runs the failed jobs of a code-class
// post-merge failure once per PostMergeSHA before a fix issue is filed
// (GH-6125). Returns true when a re-run was issued and the caller should wait
// for the next tick; false when the budget for this SHA is spent or nothing
// could be re-run, in which case the caller files the fix issue as before.
// The budget is PostMergeCodeRerunCount/PostMergeCodeRerunSHA, separate from
// the infra pair; a new SHA resets the effective count to 0.
func (c *Controller) maybeRetryPostMergeCodeFailure(ctx context.Context, prState *PRState, checks []FailedCheckLog, mainSHA string) bool {
	if c.stepLogClient == nil {
		return false
	}

	effectiveCount := prState.PostMergeCodeRerunCount
	if mainSHA != prState.PostMergeCodeRerunSHA {
		effectiveCount = 0
	}
	if effectiveCount >= maxPostMergeCodeRerunBudget {
		return false
	}

	rerunCount := c.rerunInfraFailures(ctx, prState, checks)
	if rerunCount == 0 {
		c.log.Warn("post-merge CI code-class failure but no jobs could be rerun, filing fix issue",
			"pr", prState.PRNumber, "sha", ShortSHA(mainSHA))
		return false
	}

	prState.PostMergeCodeRerunCount = effectiveCount + 1
	prState.PostMergeCodeRerunSHA = mainSHA
	c.restartPostMergeCITimer(prState, mainSHA)
	c.metrics.RecordCIRun("code_retry")
	c.log.Warn("post-merge CI code-class failure, re-ran failed jobs once before filing a fix issue",
		"pr", prState.PRNumber, "sha", ShortSHA(mainSHA),
		"attempt", prState.PostMergeCodeRerunCount, "budget", maxPostMergeCodeRerunBudget, "runs_rerun", rerunCount)
	return true
}

// recordCIFailVerdict records the terminal CI-run verdict metric for a
// non-retried failure (GH-4533, extended GH-4779): "fail" preserves the
// pre-GH-4533 meaning for genuine code failures and any other non-infra
// fallthrough (e.g. a mixed infra+code signal across checks), "infra_fail" is
// reserved for the budget-exhausted infra path so dashboards can distinguish
// "gave up retrying a flaky runner" from "an actual code failure" without
// CIRuns["fail"] silently absorbing both, and "unknown_evidence" is reserved
// for the zero-evidence escalate-and-hold path so it never gets folded into
// "fail" either — a CI failure autopilot never actually looked at is a
// different diagnosable condition than a genuine code failure.
func (c *Controller) recordCIFailVerdict(class FailureClass) {
	switch {
	case class == FailureClassUnknown:
		c.metrics.RecordCIRun("unknown_evidence")
	case class.IsInfra():
		c.metrics.RecordCIRun("infra_fail")
	default:
		c.metrics.RecordCIRun("fail")
	}
}

// logCIFailureClassification logs, per gathered failed check, which
// classification signal fired and the resulting class (GH-4779) — in
// addition to the single aggregate verdict already folded into
// prState.Error/metrics elsewhere, so a future incident whose log prose
// doesn't match any known signature is still diagnosable from logs alone,
// without re-deriving classifyCheckFailureFull's decision by hand.
func (c *Controller) logCIFailureClassification(prState *PRState, checks []FailedCheckLog, per []checkVerdict, aggregate FailureClass) {
	if len(checks) == 0 {
		c.log.Warn("CI failure classification: zero evidence gathered",
			"pr", prState.PRNumber, "sha", ShortSHA(prState.HeadSHA), "class", aggregate)
		return
	}
	for i, chk := range checks {
		class, signal := per[i].class, per[i].signal
		c.log.Info("CI failure classification",
			"pr", prState.PRNumber, "sha", ShortSHA(prState.HeadSHA),
			"check", chk.CheckName, "conclusion", chk.Conclusion,
			"failing_step", chk.FailingStepName, "class", class, "signal", signal,
			"aggregate", aggregate,
		)
	}
}

// spawnReviewIssue is spawnFailureIssue's counterpart for the review-feedback
// close path (GH-4841). Before this seam existed, handleReviewRequested
// closed the PR (controller.go ClosePullRequest call below) and only set
// prState.TerminalLabel afterward — the same designate-after-close ordering
// GH-4826 fixed for CI failures, reintroduced on this sibling path. Routing
// through this seam instead means the designation happens the moment
// CreateReviewIssue actually returns a live issue, strictly before the PR is
// ever closed, matching spawnFailureIssue's ordering exactly.
//
// GH-5362: this used to also set prState.TerminalLabel = github.LabelSuperseded
// the instant CreateReviewIssue succeeded, which notifyExternalClose would
// have read on the very next poll to mark the source issue pilot-superseded
// — before the revision issue's own PR existed, let alone before its diff
// was known (the same pilot-console #275 false-success shape GH-5348/GH-5351
// fixed on the CI-fix path). That eager label write is gone: the PR this
// revision issue was spawned to replace is now closed via markSelfClosed
// (see handleReviewRequested below), which makes checkExternalMergeOrClose
// skip notifyExternalClose for this close entirely, so pilot-superseded is
// never written here. Instead, verifyFixPRDeliversSourceScope
// (owner_death.go) applies it later, once the revision issue's PR actually
// merges and its diff confirms it genuinely continues the origin PR's scope
// — no separate origin-scope recording is needed here because the origin
// PR (closed, not deleted) stays fetchable via ListPullRequestFiles for as
// long as verifyFixPRDeliversSourceScope needs it.
//
// GH-6926: changes is non-nil for a console "request changes" decision on a
// held PR (applyChangesRequested); the review path passes nil.
func (c *Controller) spawnReviewIssue(ctx context.Context, prState *PRState, reviews []*github.PullRequestReview, comments []*github.PRReviewComment, iteration int, changes *ApprovalChangeRequest) (int, error) {
	issueNum, err := c.feedbackLoop.CreateReviewIssue(ctx, prState, reviews, comments, iteration, changes)
	if err == nil && issueNum > 0 {
		c.recordFixIssuePlaneLink(prState, issueNum)
	}
	return issueNum, err
}

// recordFixIssuePlaneLink stores the Plane link of prState (GH-6791) under
// the number of the fix issue just spawned to replace it, so the fix issue's
// PR inherits the link in registerPR and its merge completes the work item.
// No-op without a state store or without a Plane link on prState; a store
// error is WARN-only and never blocks the fix-issue hand-off. A chain needs
// nothing more: the fix PR carries the link, so its own fix issue records it
// again here.
func (c *Controller) recordFixIssuePlaneLink(prState *PRState, fixIssueNumber int) {
	if c.stateStore == nil || prState.PlaneProjectID == "" || prState.PlaneWorkItemID == "" {
		return
	}
	if err := c.stateStore.RecordFixIssuePlaneLink(c.repoKey(), fixIssueNumber, prState.PlaneProjectID, prState.PlaneWorkItemID); err != nil {
		c.log.Warn("failed to record Plane link for fix issue, its PR will not complete the work item",
			"pr", prState.PRNumber,
			"fix_issue", fixIssueNumber,
			"plane_project_id", prState.PlaneProjectID,
			"plane_work_item_id", prState.PlaneWorkItemID,
			"error", err,
		)
	}
}

// reviewFilterEmptyEscalateThreshold bounds how many consecutive
// empty-after-filter passes handleReviewRequested tolerates before
// escalating (GH-5337). A single empty pass can be a legitimate transient —
// e.g. a bot-only CHANGES_REQUESTED review that isTrustedReviewer correctly
// excludes, with no human feedback (yet) alongside it — so escalating on the
// very first occurrence would fire on that ordinary case too. Repeated empty
// passes across ticks, though, mean the same review state is being
// re-evaluated every poll with nothing ever going to unblock it: no revision
// issue is ever created, the stage never advances, and (before this
// existed) nothing ever surfaced that to a human.
const reviewFilterEmptyEscalateThreshold = 3

// handleReviewRequested processes a PR that received "changes requested" review feedback.
// It fetches reviews and comments, checks iteration limits, creates a revision issue,
// learns from the review, then closes the PR and deletes the branch.
//
// ghPR is the caller's already-fetched live PR object (may be nil — see
// reviewCutoff) and is threaded through from ProcessPR (GH-5337) so the
// review-hold cutoff used here matches the one hasChangesRequested used to
// decide this PR belongs in StageReviewRequested in the first place. Before
// this, handleReviewRequested anchored solely on prState.CreatedAt, which
// the reconciler's orphan-PR re-adoption (and OnPRCreated) always stamps to
// time.Now() — so a PR re-adopted after a restart with a standing
// CHANGES_REQUESTED review predating it could have hasChangesRequested (which
// already preferred ghPR.CreatedAt) correctly flip the stage, only for this
// handler to filter that very review out on its own, later cutoff, land on
// the empty-after-filter branch below, and leave the PR stuck in
// StageReviewRequested indefinitely — refetching every tick, no revision
// issue, no escalation, the GH-5266 blind spot reopened one hop downstream.
func (c *Controller) handleReviewRequested(ctx context.Context, prState *PRState, ghPR *github.PullRequest) error {
	c.log.Info("handleReviewRequested: processing review feedback",
		"pr", prState.PRNumber,
	)

	// GH-5337: warm cachedBotLogin here too, in case this stage is entered
	// via the webhook path (OnReviewRequested) or resumed cold after a
	// restart before hasChangesRequested's polling gate ever ran in this
	// process.
	c.getBotLogin(ctx)

	// Fetch reviews and comments
	reviews, err := c.ghClient.ListPullRequestReviews(ctx, c.owner, c.repo, prState.PRNumber)
	if err != nil {
		return fmt.Errorf("failed to fetch reviews: %w", err)
	}

	comments, err := c.ghClient.GetPullRequestComments(ctx, c.owner, c.repo, prState.PRNumber)
	if err != nil {
		c.log.Warn("failed to fetch review comments", "pr", prState.PRNumber, "error", err)
		// Non-fatal: proceed with reviews only
	}

	// GH-5328: scope the revision-issue body to the reviewer(s) who actually
	// drove this PR into StageReviewRequested, not every review/comment ever
	// left on the PR. Without this, formatReviewFeedback (a pure grouper —
	// all filtering now happens here, at the caller) mixed in stale
	// CHANGES_REQUESTED reviews the reviewer later superseded with an
	// APPROVED, bot/self-review noise, and unrelated commenters' line notes.
	// triggeringReviewers mirrors hasChangesRequested's latest-state-per-
	// trusted-reviewer logic (GH-5266 cutoff + COMMENTED-does-not-supersede
	// rule) so the two paths agree on who is actually blocking. GH-5337: the
	// cutoff itself is now derived identically to hasChangesRequested's (via
	// reviewCutoff), not prState.CreatedAt directly — see the doc comment
	// above.
	cutoff := reviewCutoff(prState, ghPR)
	triggers := c.triggeringReviewers(reviews, cutoff)

	triggeringReviews := make([]*github.PullRequestReview, 0, len(reviews))
	for _, r := range reviews {
		if triggers[r.User.Login] && r.State == "CHANGES_REQUESTED" {
			triggeringReviews = append(triggeringReviews, r)
		}
	}

	triggeringComments := make([]*github.PRReviewComment, 0, len(comments))
	for _, cm := range comments {
		if triggers[cm.User.Login] {
			triggeringComments = append(triggeringComments, cm)
		}
	}

	if len(triggeringReviews) == 0 && len(triggeringComments) == 0 {
		prState.ReviewFilterEmptyPasses++
		c.log.Info("no triggering reviewer feedback survived filtering — skipping empty review issue",
			"pr", prState.PRNumber,
			"reviews_fetched", len(reviews),
			"comments_fetched", len(comments),
			"empty_passes", prState.ReviewFilterEmptyPasses,
		)
		// GH-5337: unconditionally returning nil here left a PR silently
		// stuck in StageReviewRequested forever whenever every pass came up
		// empty (e.g. a cutoff/filtering disagreement, or every review being
		// bot/self-authored) — refetched every tick with no revision issue
		// and no visibility. Escalate once this has happened
		// reviewFilterEmptyEscalateThreshold times in a row so a genuinely
		// stuck PR surfaces to a human instead of parking invisibly.
		if prState.ReviewFilterEmptyPasses >= reviewFilterEmptyEscalateThreshold {
			reason := fmt.Sprintf("review feedback empty after reviewer-trust filtering %d consecutive times", prState.ReviewFilterEmptyPasses)
			comment := "Automated review processing repeatedly found no triggering reviewer feedback survives filtering on this PR — holding for manual review instead of leaving it stuck in review-requested."
			c.escalateAndHold(ctx, prState, reason, []string{labelNeedsHuman}, comment, false)
			c.metrics.RecordPRFailed()
		}
		return nil
	}
	prState.ReviewFilterEmptyPasses = 0

	// Check iteration limit
	iteration := 0
	if prState.IssueNumber > 0 && c.config.ReviewFeedback != nil && c.config.ReviewFeedback.MaxIterations > 0 {
		iteration = c.sourceIssueIteration(ctx, prState.IssueNumber)

		if iteration >= c.config.ReviewFeedback.MaxIterations {
			c.log.Warn("review feedback iteration limit reached",
				"pr", prState.PRNumber,
				"iteration", iteration,
				"max", c.config.ReviewFeedback.MaxIterations,
				"execution_mode", c.config.ExecutionMode,
			)

			reason := fmt.Sprintf("review feedback iteration limit reached (%d/%d)", iteration, c.config.ReviewFeedback.MaxIterations)

			// GH-3806: see the matching comment on handleCIFailed's iteration-limit branch.
			if c.config.ExecutionMode == executionModeSequential {
				if err := c.ghClient.ClosePullRequest(ctx, c.owner, c.repo, prState.PRNumber); err != nil {
					c.log.Warn("failed to close PR", "pr", prState.PRNumber, "error", err)
				}

				prState.Stage = StageFailed
				prState.Error = reason
				prState.TerminalLabel = github.LabelFailed
				c.metrics.RecordIssueProcessed("failed")
			} else {
				// GH-5227/TASK-486: see the matching comment on handleCIFailed's
				// iteration-limit branch — nothing is blocked waiting on this PR
				// to close under non-sequential dispatch, so hold for a human
				// instead of discarding the branch.
				comment := fmt.Sprintf("%s No further automated revision attempts will be made.", reason)
				c.escalateAndHold(ctx, prState, reason, []string{labelNeedsHuman}, comment, false)
			}
			c.metrics.RecordPRFailed()
			return nil
		}
	}

	// Create revision issue with review feedback. GH-4841 originally routed
	// this through spawnReviewIssue so prState.TerminalLabel was designated
	// the moment the issue existed, strictly before the ClosePullRequest call
	// below. GH-5362: that eager labeling reproduced the #275 false-success
	// shape (the source issue could be marked pilot-superseded before the
	// revision issue's own PR existed, let alone merged) — spawnReviewIssue no
	// longer sets TerminalLabel at all. verifyFixPRDeliversSourceScope
	// (owner_death.go) now applies pilot-superseded to the source once the
	// revision PR actually merges with confirmed file overlap. The wrapper
	// itself stays, as the seam CreateReviewIssue is invoked through.
	issueNum, err := c.spawnReviewIssue(ctx, prState, triggeringReviews, triggeringComments, iteration+1, nil)
	// GH-4856/GH-4459: the PR must never be closed unless the revision issue
	// actually cleared preflight admission — CreateReviewIssue's dedup guard
	// can legitimately return (0, nil) when a claim is in flight but not yet
	// recorded (GH-4852's claim-before-create ordering), and a create error
	// leaves nothing to continue the work either way. Closing the PR (and
	// deleting the branch) on either shape discards the review round: the
	// external-close fallback finds no live claim to fall back to and
	// re-arms retry-ready, so the source re-runs from scratch instead of
	// addressing the feedback. Mirror the CI path's guard (controller.go
	// handleCIFailed, GH-4459) — escalate and hold instead, PR and branch
	// intact, rather than looping silently.
	if err != nil || issueNum <= 0 {
		if err != nil {
			c.log.Warn("review-fix continuation declined at preflight: failed to create review issue",
				"pr", prState.PRNumber, "error", err)
		} else {
			c.log.Warn("review-fix continuation declined at preflight: no review issue number returned",
				"pr", prState.PRNumber)
		}
		comment := "Could not create a continuation review issue for this feedback round — holding this PR for manual review instead of closing it with no follow-up."
		c.escalateAndHold(ctx, prState, "review-fix continuation declined at preflight", []string{labelNeedsHuman}, comment, true)
		c.metrics.RecordPRFailed()
		return nil
	}

	// Learn from review (self-improvement)
	if c.learningLoop != nil && len(reviews) > 0 {
		var reviewData []*memory.ReviewData
		for _, r := range reviews {
			if r.Body == "" {
				continue
			}
			reviewData = append(reviewData, &memory.ReviewData{
				Body:     r.Body,
				State:    r.State,
				Reviewer: r.User.Login,
			})
		}
		for _, comment := range comments {
			reviewData = append(reviewData, &memory.ReviewData{
				Body:     comment.Body,
				State:    "COMMENTED",
				Reviewer: comment.User.Login,
			})
		}
		if len(reviewData) > 0 {
			projectPath := c.repoKey()
			if learnErr := c.learningLoop.LearnFromReview(ctx, projectPath, reviewData, prState.PRURL); learnErr != nil {
				c.log.Warn("Failed to learn from review feedback", slog.Any("error", learnErr))
			}
		}
	}

	c.handOffToFixIssue(ctx, prState, issueNum,
		fmt.Sprintf("changes requested by reviewer; revision issue #%d created to continue this work", issueNum))
	return nil
}

// sourceIssueIteration reads the review-fix iteration of a PR's source issue
// from its autopilot-meta footer (parseAutopilotIteration). A read failure is
// WARN-only and counts as iteration 0, so the limit check lets the round pass
// — the rule handleReviewRequested has always applied.
func (c *Controller) sourceIssueIteration(ctx context.Context, issueNumber int) int {
	issue, err := c.ghClient.GetIssue(ctx, c.owner, c.repo, issueNumber)
	if err != nil {
		c.log.Warn("failed to fetch issue for iteration check", "issue", issueNumber, "error", err)
		return 0
	}
	return parseAutopilotIteration(issue.Body)
}

// handOffToFixIssue is the shared end of a successful hand-off of prState to
// fix issue issueNum, which continues the work on the same branch: the
// review-feedback path (handleReviewRequested) and the console "request
// changes" decision (applyChangesRequested, GH-6926). errText becomes
// prState.Error.
func (c *Controller) handOffToFixIssue(ctx context.Context, prState *PRState, issueNum int, errText string) {
	// Notify fix issue created
	if c.notifier != nil {
		if err := c.notifier.NotifyFixIssueCreated(ctx, prState, issueNum); err != nil {
			c.log.Warn("failed to send fix issue notification", "pr", prState.PRNumber, "issue", issueNum, "error", err)
		}
	}

	c.log.Info("created fix issue to continue this PR", "pr", prState.PRNumber, "issue", issueNum)

	// GH-5362: stamp the self-close marker BEFORE closing the PR, mirroring
	// the pilot-console #275 fix GH-5348/GH-5351 applied to the CI-fix path.
	// Without this, the very next poll's checkExternalMergeOrClose reads this
	// close as an external (human) rejection: it runs notifyExternalClose
	// (which — since spawnReviewIssue no longer eagerly labels the source —
	// would re-arm it pilot-retry-ready alongside the revision issue that
	// already continues the work, a double-arm) and finalizeExternalClose
	// (which deletes prState.BranchName). Deleting the branch here is exactly
	// the #275 shape: if the revision issue's own run ever needs to continue
	// from this PR's commits, those commits are gone and the "fix" silently
	// rebuilds from main. Stamping first means checkExternalMergeOrClose's
	// consumeSelfClosedMarker short-circuits into
	// removePRTracking(pr, false) instead — tracking stops, but the branch
	// and its commits survive.
	c.markSelfClosed(prState, issueNum)
	c.markOriginalSuperseded(prState, issueNum)

	// GH-5377: persist the marker immediately rather than relying solely on
	// ProcessPR's tail persistPRState call, mirroring the same fix
	// handleCIFailed already applies (GH-5361, ~L3869). A daemon death
	// between the markSelfClosed above and that tail persist would
	// otherwise lose the in-memory-only marker entirely — the next
	// restart's checkExternalMergeOrClose would then read the close GitHub
	// already performed as external and run the destructive
	// relabel/branch-delete path this marker exists to prevent.
	c.persistPRState(prState)

	// Close the PR. The branch is deliberately left alone (see above) — it
	// is no longer deleted here, and checkExternalMergeOrClose's self-close
	// path never deletes it either.
	if err := c.ghClient.ClosePullRequest(ctx, c.owner, c.repo, prState.PRNumber); err != nil {
		c.log.Warn("failed to close PR after fix-issue hand-off", "pr", prState.PRNumber, "error", err)
	}

	// GH-5362: prState.TerminalLabel is intentionally left unset here (unlike
	// the pre-fix version of this rung). notifyExternalClose — the only code
	// that ever read TerminalLabel to label the source issue — is now skipped
	// entirely for this close by the self-close marker stamped above.
	// verifyFixPRDeliversSourceScope (owner_death.go) applies pilot-superseded
	// to the source issue later instead, once the revision issue's PR
	// actually merges and its diff confirms it delivers this PR's scope.
	// GH-5247: this is a healthy hand-off, not a pipeline failure —
	// c.metrics.RecordPRFailed() is deliberately NOT called here (see
	// spawnFailureIssue's doc comment for the full rationale).
	prState.Stage = StageFailed
	prState.Error = errText
}

// isTrustedReviewer reports whether login belongs to a human reviewer whose
// review state should be able to gate the pipeline (via hasChangesRequested)
// or trigger the OnReviewRequested changes_requested transition. It returns
// false for the authenticated Pilot bot itself — matched case-insensitively
// against the cached login from getBotLogin, since GitHub login comparisons
// are case-insensitive — and for any other automation account following
// GitHub's "[bot]" suffix convention or the "-bot" naming convention. All
// other logins are treated as trusted. GH-5326: this replaces the ad hoc
// "[bot]"/"-bot" check that was previously duplicated at both call sites and
// extends it to also exclude self-reviews from the Pilot bot's own login.
//
// Only the already-cached bot login is consulted (no network fetch): this
// predicate is called from OnReviewRequested, a synchronous webhook handler
// with no context.Context to thread through for an on-demand
// getBotLogin(ctx) call. If the cache hasn't been populated yet, the bot-self
// check is simply skipped for that call — the "[bot]"/"-bot" suffix check
// still applies. GH-5337: the suffix check is matched case-insensitively
// (e.g. "Foo-Bot", "x[BOT]") since GitHub logins are case-insensitive and the
// naming convention is not guaranteed to be lowercase.
func (c *Controller) isTrustedReviewer(login string) bool {
	lower := strings.ToLower(login)
	if strings.Contains(lower, "[bot]") || strings.HasSuffix(lower, "-bot") {
		return false
	}
	c.mu.RLock()
	botLogin := c.cachedBotLogin
	c.mu.RUnlock()
	if botLogin != "" && strings.EqualFold(login, botLogin) {
		return false
	}
	return true
}

// reviewCutoff resolves the review-hold cutoff timestamp for a PR: it prefers
// the GitHub PR's own, durable CreatedAt (GH-5266) and falls back to
// prState.CreatedAt only when ghPR is nil or its CreatedAt fails to parse.
// prState.CreatedAt is stamped to time.Now() by both OnPRCreated (fresh
// registration) and the reconciler's orphan-PR re-adoption sweep, so on its
// own it is never a safe cutoff once a restart is possible — a standing
// review submitted before the restart would look "older than tracking" the
// instant the PR is re-adopted. GH-5337: shared by hasChangesRequested (the
// entry gate that flips a PR into StageReviewRequested) and
// handleReviewRequested (the handler that acts on that same stage) so the
// two can never derive different cutoffs from the same PR — the original
// bug had handleReviewRequested anchor on prState.CreatedAt alone, so it
// could filter out the very review that had just made the polling gate flip
// the stage, land on the empty-after-filter branch, and leave the PR stuck
// in StageReviewRequested indefinitely.
func reviewCutoff(prState *PRState, ghPR *github.PullRequest) time.Time {
	cutoff := prState.CreatedAt
	if ghPR != nil && ghPR.CreatedAt != "" {
		if parsed, err := time.Parse(time.RFC3339, ghPR.CreatedAt); err == nil {
			cutoff = parsed
		}
	}
	return cutoff
}

// latestTrustedReviewStates returns, per trusted reviewer login
// (isTrustedReviewer), that reviewer's latest review state among reviews
// submitted at or after cutoff. Applies the GH-5266 rule that a
// CHANGES_REQUESTED state is only superseded by a fresh APPROVED or an
// explicit DISMISSED — never by a COMMENTED, which GitHub's own review model
// does not treat as clearing a standing change request. GH-5337: extracted
// out of triggeringReviewers and hasChangesRequested, which previously
// duplicated this exact loop, so the two callers cannot desync.
func (c *Controller) latestTrustedReviewStates(reviews []*github.PullRequestReview, cutoff time.Time) map[string]string {
	latestState := make(map[string]string)
	for _, r := range reviews {
		if !c.isTrustedReviewer(r.User.Login) {
			continue
		}

		if r.SubmittedAt != "" && !cutoff.IsZero() {
			submittedAt, err := time.Parse(time.RFC3339, r.SubmittedAt)
			if err == nil && submittedAt.Before(cutoff) {
				continue
			}
		}

		if latestState[r.User.Login] == "CHANGES_REQUESTED" && r.State != "APPROVED" && r.State != "DISMISSED" {
			continue
		}
		latestState[r.User.Login] = r.State
	}
	return latestState
}

// triggeringReviewers returns the set of trusted reviewer logins whose latest
// review since cutoff is CHANGES_REQUESTED — the identities actually
// responsible for the state that drove (or is keeping) this PR in
// StageReviewRequested. GH-5328: handleReviewRequested uses this to scope the
// revision-issue body to only the feedback that triggered this run, instead
// of every review/comment ever left on the PR.
//
// This mirrors hasChangesRequested's latest-state-per-trusted-reviewer logic
// exactly (same GH-5266 cutoff semantics, same COMMENTED-does-not-supersede-
// CHANGES_REQUESTED rule) via the shared latestTrustedReviewStates helper
// (GH-5337) so the two paths always agree on who is blocking.
func (c *Controller) triggeringReviewers(reviews []*github.PullRequestReview, cutoff time.Time) map[string]bool {
	latestState := c.latestTrustedReviewStates(reviews, cutoff)

	triggers := make(map[string]bool)
	for login, state := range latestState {
		if state == "CHANGES_REQUESTED" {
			triggers[login] = true
		}
	}
	return triggers
}

// hasChangesRequested checks if a PR has unresolved "changes requested" reviews.
// It filters out bot reviews and only considers reviews submitted after the PR
// was created.
//
// ghPR is the caller's already-fetched live PR object (may be nil if the
// caller's own GetPullRequest fetch failed and it is proceeding fail-open) —
// GH-5266: it supplies the review-hold cutoff via ghPR.CreatedAt (the PR's
// real, durable GitHub creation time) in preference to prState.CreatedAt.
// prState.CreatedAt is set to time.Now() both by OnPRCreated (fresh
// registration) and by the reconciler's orphan-PR sweep (re-adoption after a
// daemon restart or an executor callback miss) — so using it as the cutoff
// blinded the hold exactly when it mattered most: a standing
// CHANGES_REQUESTED review submitted before a restart became invisible the
// moment the PR was re-adopted, because every review now looked "older than
// tracking" (#5263's race/revision-spawn-failure scenario, N1 from the
// PR#5264 review). Falls back to prState.CreatedAt only when ghPR is nil or
// its CreatedAt fails to parse, preserving the original no-permanent-park
// intent (never hold on a review that predates the PR itself) in that
// degraded case.
//
// GH-5337: also warms c.cachedBotLogin (via getBotLogin) on every call. This
// is the entry gate evaluated on every polling tick for every
// review-trigger-eligible PR, so it is the earliest, most reliable point to
// populate the cache — previously the only warm-up was an unrelated side
// path (getBotLogin inside notifyExternalClose, only reached on an external
// PR close), so isTrustedReviewer's own-login half of the predicate could
// stay dormant for a process's entire lifetime.
func (c *Controller) hasChangesRequested(ctx context.Context, prState *PRState, ghPR *github.PullRequest) bool {
	c.getBotLogin(ctx)

	reviews, err := c.ghClient.ListPullRequestReviews(ctx, c.owner, c.repo, prState.PRNumber)
	if err != nil {
		c.log.Warn("failed to fetch reviews for changes_requested check", "pr", prState.PRNumber, "error", err)
		return false
	}

	cutoff := reviewCutoff(prState, ghPR)

	// Track latest review state per trusted reviewer. GH-5266 (N2 from the
	// PR#5264 review): a plain "last review wins" map let a later COMMENTED
	// review from the same reviewer silently clear a standing
	// CHANGES_REQUESTED — GitHub's own review model does not treat a
	// comment-only review as superseding a change request, only a fresh
	// APPROVED or an explicit DISMISSED does. GH-5337: extracted into
	// latestTrustedReviewStates, shared with triggeringReviewers.
	latestState := c.latestTrustedReviewStates(reviews, cutoff)

	for _, state := range latestState {
		if state == "CHANGES_REQUESTED" {
			return true
		}
	}

	return false
}

// approvalDecisionSourceWallClockExpiryDefault is the ApprovalDecisionBy value
// recorded when handleAwaitApproval's Path 3 "post-restart guard" synthesizes
// a decision from wall-clock expiry — the one decision path that never calls
// SetApprovalDecision (and so never carries a real "by" identity or a ledger
// write) at all. TASK-459 Phase 4 task 4b.
const approvalDecisionSourceWallClockExpiryDefault = "wall-clock-expiry-default"

// handleAwaitApproval is a non-blocking tick handler for StageAwaitApproval.
//
// Tick 1 (no ApprovalRequestID): submits the request via SubmitApprovalRequest,
// persists the returned ID + ApprovalRequestedAt, stays in StageAwaitApproval.
//
// Tick N with decision recorded: advances to StageMerging (approved) or
// StageFailed (rejected/timeout), or hands the PR off to a fix issue
// (changes_requested, GH-6926).
//
// Tick N with no decision: checks wall-clock expiry against the stage timeout and
// applies default_action when expired (belt-and-suspenders for post-restart cases).
func (c *Controller) handleAwaitApproval(ctx context.Context, prState *PRState) error {
	// Path 1: submit request on first tick.
	if prState.ApprovalRequestID == "" {
		return c.submitAsyncApprovalRequest(ctx, prState)
	}

	// Path 2: decision already recorded — advance the state machine.
	if prState.ApprovalDecision != "" {
		if c.headMovedBeforeDecision(ctx, prState) {
			return nil
		}
		return c.applyApprovalDecision(ctx, prState)
	}

	// Path 3: still waiting — check wall-clock expiry as a guard for post-restart
	// cases where the background goroutine in SubmitApprovalRequest is gone.
	timeout := c.approvalMgr.PreMergeTimeout()
	if !prState.ApprovalRequestedAt.IsZero() && time.Since(prState.ApprovalRequestedAt) > timeout {
		defaultAction := c.approvalMgr.PreMergeDefaultAction()
		if defaultAction != approval.DecisionRejected && isLiveSmokeHold(prState) {
			// GH-5599: a live-smoke hold exists to force a human to run the
			// check — the clock must never release it, whatever default_action says.
			c.log.Warn("approval timeout fails closed for live-smoke hold — overriding default_action",
				"pr", prState.PRNumber,
				"configured_default_action", defaultAction,
				"effective_default_action", approval.DecisionRejected)
			defaultAction = approval.DecisionRejected
		}
		c.log.Warn("approval request expired in controller (post-restart guard)",
			"pr", prState.PRNumber,
			"request_id", prState.ApprovalRequestID,
			"elapsed", time.Since(prState.ApprovalRequestedAt).Round(time.Second),
			"default_action", defaultAction)
		if c.headMovedBeforeDecision(ctx, prState) {
			return nil
		}
		prState.ApprovalDecision = string(defaultAction)
		prState.ApprovalDecisionBy = approvalDecisionSourceWallClockExpiryDefault
		return c.applyApprovalDecision(ctx, prState)
	}

	// Still waiting for user input — stay in StageAwaitApproval.
	return nil
}

// headMovedBeforeDecision fetches the PR and sends it back to StageWaitingCI
// when its head moved since the CI pass (GH-6988): a decision taken on the old
// head must not release the new one. A fetch error keeps today's behaviour
// (the decision is applied).
func (c *Controller) headMovedBeforeDecision(ctx context.Context, prState *PRState) bool {
	ghPR, err := c.ghClient.GetPullRequest(ctx, c.owner, c.repo, prState.PRNumber)
	if err != nil {
		c.log.Warn("handleAwaitApproval: could not fetch PR to verify its head, applying the decision (fail-open)",
			"pr", prState.PRNumber, "error", err)
		return false
	}
	return ghPR != nil && c.headMovedBackToWaitingCI(ctx, prState, ghPR.Head.SHA)
}

// submitAsyncApprovalRequest submits the first async approval request for a PR.
func (c *Controller) submitAsyncApprovalRequest(ctx context.Context, prState *PRState) error {
	// Fail closed: if approval stage is not enabled, do NOT auto-approve when approval is required.
	if c.approvalMgr == nil || !c.approvalMgr.IsStageEnabled(approval.StagePreMerge) {
		// GH-3569: PRs reach StageAwaitApproval via three paths (size-floor gate,
		// scope-drift gate, env require_approval). The old hardcoded message
		// blamed require_approval=true even when the env had it false and a
		// defense-in-depth gate did the escalating — observed on PR #3559.
		reason := prState.EscalationReason
		if reason == "" {
			reason = c.requireApprovalReason()
		}
		// GH-4596: a gate demanding approval with no approval channel wired is a
		// config gap, not a PR failure — nothing about the PR's code is wrong.
		// The old behavior transitioned straight to StageFailed, which is a
		// terminal, un-recoverable state: once a human fixed the config (or
		// merged manually), there was no live PR left in StageAwaitApproval for
		// auto-merge/board write-back to resume driving. Stay parked in
		// StageAwaitApproval instead — EscalationReason (recorded below) names
		// the gate that fired, and Parked dedupes the one-time log/PR
		// comment/alert across every subsequent tick while the misconfig
		// persists.
		//
		// GH-4911 (GH-4909 defect-4 pattern applied here too): Parked is a
		// single flag shared with every other park cause, including
		// parkForBaseMismatch's — and unlike that call site, this one used to
		// compare the bare flag only. A PR still carrying Parked=true from an
		// unrelated, already-resolved park (e.g. state-store residue that
		// predates handleMerging's GH-4911 un-park fix, or any future park
		// cause) would silently inherit the old park and skip this cause's own
		// one-time alert/label/comment. Snapshot the OLD reason before
		// overwriting EscalationReason below so the comparison is meaningful.
		alreadyParkedForThisMisconfig := prState.Parked && prState.EscalationReason == reason
		prState.EscalationReason = reason
		if alreadyParkedForThisMisconfig {
			// Already logged/commented on a prior tick — stay parked quietly.
			return nil
		}
		missingKey := c.approvalMisconfigKey()
		c.log.Warn("approval required but no approval channel is wired — parking PR in awaiting_approval",
			"pr", prState.PRNumber, "env", c.config.EnvironmentName(), "escalation_reason", reason, "missing_config_key", missingKey)
		prState.Parked = true
		// GH-4595/GH-4600/GH-4597: make the park visible to a human without
		// them having to read daemon logs — a label on the linked issue (same
		// convention as escalateAndHold's labelNeedsHuman), the misconfig PR
		// comment below (naming the exact unset config key), and a single
		// deduped operator alert. The alreadyParkedForThisMisconfig early-return
		// above guards every later tick for this reason; alertApprovalMisconfigOnce's
		// {PR, reason} map additionally dedupes across fresh cycles where Parked resets.
		if prState.IssueNumber > 0 {
			if err := c.labeler.AddLabels(ctx, c.owner, c.repo, prState.IssueNumber, []string{labelParkedAwaitingApproval}); err != nil {
				c.log.Warn("failed to apply parked-awaiting-approval label", "issue", prState.IssueNumber, "pr", prState.PRNumber, "error", err)
			}
		}
		c.alertApprovalMisconfigOnce(prState, reason, missingKey)
		c.autoMerger.postMisconfigComment(ctx, prState, missingKey)
		return nil
	}

	taskID := fmt.Sprintf("GH-%d", prState.IssueNumber)
	if prState.IssueNumber == 0 {
		taskID = fmt.Sprintf("PR-%d", prState.PRNumber)
	}
	metadata := map[string]interface{}{
		"pr_url":    prState.PRURL,
		"pr_title":  prState.PRTitle,
		"pr_number": prState.PRNumber,
		// GH-5858: the console's Review-needed list reads these off
		// GET /api/v1/approvals.
		approval.MetaKind:      approval.KindPRApproval,
		approval.MetaMode:      c.config.EnvironmentName(),
		approval.MetaTaskTitle: prState.PRTitle,
	}
	// GH-6933: a PR of a fix issue names the first ticket of its chain, so
	// the console shows every review of one piece of work on one ticket. The
	// task id stays the fix issue's own. A lookup that fails leaves a normal
	// request; it never blocks the submit.
	if prState.IssueNumber > 0 {
		chain := lookupFixChainRoot(ctx, prState.IssueNumber, ghIssueReader(c.ghClient, c.owner, c.repo))
		switch {
		case !chain.Known:
			c.log.Warn("first issue of the fix chain not known — approval request goes without it",
				"pr", prState.PRNumber, "issue", prState.IssueNumber)
		case chain.Root != prState.IssueNumber:
			metadata[approval.MetaRootTaskID] = fmt.Sprintf("GH-%d", chain.Root)
			metadata[approval.MetaIteration] = chain.Iteration
		}
	}
	// GH-5599: tell the approver WHY this PR is gated and, for a live-smoke
	// hold, what approving now means — the routine pre-merge wording alone
	// reads like the require_approval gate.
	if prState.EscalationReason != "" {
		metadata[approval.MetaEscalationReason] = prState.EscalationReason
	}
	if isLiveSmokeHold(prState) {
		metadata["live_smoke_bullets"] = liveSmokeBulletsFromReason(prState.EscalationReason)
		metadata[approval.MetaApprovalNote] = liveSmokeApprovalNote
		metadata[approval.MetaFailClosedOnTimeout] = true
	}
	req := &approval.Request{
		ID:          fmt.Sprintf("pr-%d-%d", prState.PRNumber, time.Now().UnixNano()),
		TaskID:      taskID,
		Stage:       approval.StagePreMerge,
		Title:       fmt.Sprintf("Merge approval for PR #%d", prState.PRNumber),
		ReleasePlan: releasePlanMessage(c.resolvedRelease(), time.Now()),
		Metadata:    metadata,
		// GH-4380: route to the channel the operator actually configured.
		// Before this, PreferredChannel was never set on this path, so
		// Manager.SubmitApprovalRequest always fell through to whichever
		// handler happened to win Go's map iteration order.
		PreferredChannel: string(c.resolvedApprovalSource),
		// GH-5753: a per-project approvers override wins; nil lets the
		// manager resolve per-channel / flat stage approvers.
		Approvers: c.resolvedApprovers,
		// GH-4773: canonicalize c.projectPath the same way the store keys its
		// own scoping (the #4297 cross-project collision lesson) so the
		// persisted row and any later scoped lookup agree on the same string.
		Project: memory.CanonicalizeProjectPath(c.projectPath),
	}

	requestID, err := c.approvalMgr.SubmitApprovalRequest(ctx, req)
	if err != nil {
		c.alertApprovalSubmitFailureOnce(ctx, prState, err)
		return fmt.Errorf("submit approval request for PR %d: %w", prState.PRNumber, err)
	}

	prState.ApprovalRequestID = requestID
	prState.ApprovalRequestedAt = time.Now()
	// GH-6316: keep the timeout the Manager actually armed for this request
	// (it set req.ExpiresAt from the stage config), so an expiry comment
	// never quotes a different duration than the one that expired.
	if !req.ExpiresAt.IsZero() {
		prState.ApprovalTimeout = req.ExpiresAt.Sub(prState.ApprovalRequestedAt).Round(time.Second)
	}
	// Stage intentionally stays at StageAwaitApproval.

	if c.stateStore != nil {
		if serr := c.stateStore.SavePRState(c.repoKey(), prState); serr != nil {
			c.log.Warn("failed to persist approval request state", "pr", prState.PRNumber, "error", serr)
		}
	}

	if c.memoryStore != nil {
		if merr := c.memoryStore.SetApprovalRequestID(ctx, taskID, requestID); merr != nil {
			c.log.Warn("failed to persist approval_request_id to executions",
				"pr", prState.PRNumber, "task_id", taskID, "request_id", requestID,
				"op", "SetApprovalRequestID", "error", merr)
			if errors.Is(merr, sql.ErrNoRows) {
				c.metrics.RecordApprovalPersistMiss("request_id")
			}
		}
	}

	c.log.Info("async approval request submitted",
		"pr", prState.PRNumber, "request_id", requestID)
	return nil
}

// applyApprovalDecision advances the state machine based on the recorded decision.
func (c *Controller) applyApprovalDecision(ctx context.Context, prState *PRState) error {
	// GH-4130: observe pilot_approval_wait_seconds from when the async approval
	// request was submitted (functionally the awaiting_approval entry point) to
	// this merge decision being applied — covers both the SetApprovalDecision
	// webhook path and the wall-clock-expiry default-action path (Path 3 above).
	//
	// GH-4211: unlike time-to-PR/queue-wait (OnPRCreated above), this trigger
	// does NOT go through GetLatestExecutionByTaskID/exec.StartedAt at all — it
	// reads prState.ApprovalRequestedAt, an in-memory field set directly by
	// submitAsyncApprovalRequest/the timeout branch — so it was never subject to
	// D1's missing-column bug and needs no live-path fix. It IS still subject to
	// D2 (reset to zero on restart, since activePRs is in-memory and not
	// reloaded), which GetLifetimeApprovalWait/HydrateFromStore now covers.
	if !prState.ApprovalRequestedAt.IsZero() {
		c.metrics.RecordApprovalWaitDuration(time.Since(prState.ApprovalRequestedAt))
	}

	// TASK-459 Phase 4 task 4b: decidedBy is evidence of who/what produced
	// ApprovalDecision — a real webhook/channel-tap identity, "system" for
	// approval.Manager's own in-process timeout, or
	// approvalDecisionSourceWallClockExpiryDefault for the controller's
	// separate post-restart wall-clock guard (handleAwaitApproval Path 3).
	// Logged on every branch below so a decision this consequential (it
	// gates StageMerging) is never applied with zero visibility into its
	// source.
	decidedBy := prState.ApprovalDecisionBy

	switch approval.Decision(prState.ApprovalDecision) {
	case approval.DecisionApproved:
		c.log.Info("approval granted — advancing to merging stage",
			"pr", prState.PRNumber, "decided_by", decidedBy)
		prState.Stage = StageMerging
	case approval.DecisionRejected, approval.DecisionTimeout:
		c.log.Info("approval not granted — failing PR",
			"pr", prState.PRNumber, "decision", prState.ApprovalDecision, "decided_by", decidedBy)
		prState.Stage = StageFailed
		prState.Error = fmt.Sprintf("merge rejected: approval %s", prState.ApprovalDecision)
		c.metrics.RecordPRFailed()
		c.metrics.RecordIssueProcessed("failed")
		c.notifyApprovalNotGranted(ctx, prState)
	case approval.DecisionChangesRequested:
		// GH-6926: a person asked for changes instead of a merge. The text is
		// the instruction of a fix run on the same branch. Not gated by
		// ReviewFeedback.Enabled: that flag controls the automatic reaction to
		// GitHub reviews, and a console decision is a direct instruction of a
		// person. None of the reject side effects run here.
		c.log.Info("approval answered with requested changes — handing off to a fix issue",
			"pr", prState.PRNumber, "decided_by", decidedBy)
		c.applyChangesRequested(ctx, prState)
	default:
		c.log.Warn("unknown approval decision — failing PR",
			"pr", prState.PRNumber, "decision", prState.ApprovalDecision, "decided_by", decidedBy)
		prState.Stage = StageFailed
		prState.Error = fmt.Sprintf("unknown approval decision: %q", prState.ApprovalDecision)
		c.metrics.RecordPRFailed()
		c.metrics.RecordIssueProcessed("failed")
	}
	return nil
}

// applyChangesRequested starts the fix run for a DecisionChangesRequested
// (GH-6926) through the review hand-off: it clears the approval state, creates
// the fix issue with the person's text as the instruction and the next
// iteration in its autopilot-meta footer, and on success ends as
// handleReviewRequested ends (handOffToFixIssue: the PR is closed, the branch
// stays). The iteration limit was already checked before the decision was
// stored (SetApprovalDecisionWithReason).
//
// When no fix issue can be created, the PR stays open in StageAwaitApproval
// with the approval state cleared, so the next tick submits a new approval
// request; one PR comment says the fix run did not start and quotes the text.
func (c *Controller) applyChangesRequested(ctx context.Context, prState *PRState) {
	changes := &ApprovalChangeRequest{By: prState.ApprovalDecisionBy, Text: prState.ApprovalDecisionReason}
	c.resetApprovalForReescalation(ctx, prState)

	iteration := 0
	if prState.IssueNumber > 0 {
		iteration = c.sourceIssueIteration(ctx, prState.IssueNumber)
	}

	var issueNum int
	var err error
	if prState.BranchName == "" {
		err = errors.New("pull request state has no branch name")
	} else {
		issueNum, err = c.spawnReviewIssue(ctx, prState, nil, nil, iteration+1, changes)
	}
	if err != nil || issueNum <= 0 {
		reason := "no fix issue number returned"
		if err != nil {
			reason = err.Error()
		}
		c.log.Warn("requested changes not started: fix issue not created — PR stays held for a new approval",
			"pr", prState.PRNumber, "by", changes.By, "reason", reason)
		comment := fmt.Sprintf("Pilot could not start the fix run for the changes that %s requested (%s). "+
			"This pull request stays open and waits for a new approval decision.\n\nRequested changes:\n\n%s",
			changes.By, reason, changes.Text)
		if _, cerr := c.ghClient.AddPRComment(ctx, c.owner, c.repo, prState.PRNumber, comment); cerr != nil {
			c.log.Warn("failed to post requested-changes failure comment", "pr", prState.PRNumber, "error", cerr)
		}
		return
	}

	c.handOffToFixIssue(ctx, prState, issueNum,
		fmt.Sprintf("changes requested by %s in the merge approval; fix issue #%d created to continue this work", changes.By, issueNum))
}

// approvalReasonMaxRunes caps the reject reason quoted in the PR comment; the
// gateway accepts up to 2 KB and a PR comment should stay readable.
const approvalReasonMaxRunes = 500

// notifyApprovalNotGranted tells the people watching the pull request that the
// merge approval was rejected or expired (GH-6305). Before it, applyApprovalDecision
// failed the PR silently: an open green PR with no explanation, and the daemon
// never looks at it again. It posts one PR comment (ApprovalRejectNotified is the
// persisted dedup flag) and labels the issue pilot-failed through
// mutateIssueLabels, the helper the other terminal-failure paths use. TerminalLabel
// is deliberately left unset: the comment tells the reader that closing the PR
// lets Pilot retry, and notifyExternalClose only does that (retry-ready, stale
// pilot-failed removed) when no TerminalLabel is designated.
func (c *Controller) notifyApprovalNotGranted(ctx context.Context, prState *PRState) {
	if prState.ApprovalRejectNotified {
		return
	}
	prState.ApprovalRejectNotified = true

	var head string
	if approval.Decision(prState.ApprovalDecision) == approval.DecisionTimeout ||
		prState.ApprovalDecisionBy == approvalDecisionSourceWallClockExpiryDefault ||
		prState.ApprovalDecisionBy == "system" {
		head = "No decision in " + c.approvalTimeoutText(prState) + "; the request expired."
	} else {
		head = fmt.Sprintf("Merge rejected by %s.", prState.ApprovalDecisionBy)
		if reason := approvalReasonText(prState.ApprovalDecisionReason); reason != "" {
			head += " Reason: " + reason + "."
		}
	}
	comment := head + "\n\nPilot stops work on this pull request. Close it to let Pilot retry the issue, or merge it by hand."

	if c.ghClient != nil {
		if _, err := c.ghClient.AddPRComment(ctx, c.owner, c.repo, prState.PRNumber, comment); err != nil {
			c.log.Warn("failed to post approval-not-granted comment", "pr", prState.PRNumber, "error", err)
		}
	}
	if c.labeler != nil {
		c.mutateIssueLabels(ctx, prState.IssueNumber, []string{github.LabelFailed}, nil)
	}
}

// approvalTimeoutText renders the timeout that expired for the expiry comment:
// the one the Manager armed for this request when known (ApprovalTimeout, held
// in memory), else the pre-merge stage default — the only source left after a
// daemon restart, and the one the wall-clock guard itself measures against.
func (c *Controller) approvalTimeoutText(prState *PRState) string {
	if prState.ApprovalTimeout > 0 {
		return prState.ApprovalTimeout.Round(time.Second).String()
	}
	if c.approvalMgr == nil {
		return "the configured time"
	}
	return c.approvalMgr.PreMergeTimeout().Round(time.Second).String()
}

// approvalReasonText flattens a reject reason to one trimmed line of at most
// approvalReasonMaxRunes runes, with a trailing period removed so the comment's
// own period does not double.
func approvalReasonText(reason string) string {
	reason = strings.Join(strings.Fields(reason), " ")
	if r := []rune(reason); len(r) > approvalReasonMaxRunes {
		reason = string(r[:approvalReasonMaxRunes]) + "…"
	}
	return strings.TrimRight(reason, ".")
}

// SetApprovalDecision implements approval.PRStateWriter. It finds the in-memory
// PRState whose ApprovalRequestID matches and records the decision, then persists
// via stateStore. Called by the approval.Manager's background goroutine when a
// handler fires (e.g. Telegram button tap).
//
// GH-4777 (PR#4767 review): two callers can race for the same requestID — a
// concurrent HTTP POST and a Telegram/Slack tap, or two concurrent POSTs.
// memoryStore.SetApprovalDecision's atomic `AND approval_decision = ”` guard
// is the arbiter: exactly one caller's write can ever return nil. The
// actionable layer (pr.ApprovalDecision, what autopilot's ProcessPR loop
// reads) is applied ONLY after that arbitration succeeds, so a race loser can
// never flip PRState after the winner already advanced the stage — and the
// loser's typed error (memory.ErrApprovalAlreadyDecided or sql.ErrNoRows) is
// now returned instead of swallowed, so it survives errors.Is() all the way
// up through Manager.RecordDecision to the gateway's 409 and the channel
// handlers' race-loss branch.
func (c *Controller) SetApprovalDecision(ctx context.Context, requestID string, decision string, by string) error {
	return c.SetApprovalDecisionWithReason(ctx, requestID, decision, by, "")
}

// SetApprovalDecisionWithReason implements approval.ReasonedPRStateWriter:
// SetApprovalDecision plus the free-text reason given with a reject (GH-6305),
// kept on the PRState so applyApprovalDecision can say it in the PR comment.
//
// GH-6926: for a DecisionChangesRequested the review-fix iteration limit is
// checked before anything is stored (approval.ErrChangesLimitReached), and a
// request this controller does not track returns sql.ErrNoRows instead of
// nil: no fix run can start without a tracked PR, so the decision must not
// look recorded.
func (c *Controller) SetApprovalDecisionWithReason(ctx context.Context, requestID string, decision string, by string, reason string) error {
	found, err := c.recordApprovalDecision(ctx, requestID, decision, by, reason)
	if err == nil && !found {
		return changesRequestUntracked(requestID, decision)
	}
	return err
}

// changesRequestUntracked is the result for a decision whose request no
// controller tracks: nil (normal in multi-repo deployments), except for a
// DecisionChangesRequested, which gets sql.ErrNoRows (GH-6926).
func changesRequestUntracked(requestID, decision string) error {
	if requestID == "" || approval.Decision(decision) != approval.DecisionChangesRequested {
		return nil
	}
	return fmt.Errorf("no tracked pull request has approval request %s: %w", requestID, sql.ErrNoRows)
}

// recordApprovalDecision is the body of SetApprovalDecisionWithReason; found
// reports whether this controller tracks the PR of requestID.
func (c *Controller) recordApprovalDecision(ctx context.Context, requestID string, decision string, by string, reason string) (found bool, err error) {
	if requestID == "" {
		return false, nil
	}

	// TASK-324: collect the live pointers under c.mu, then RELEASE c.mu before taking
	// any prState.mu (no-deadlock invariant: prState.mu before c.mu, never reverse).
	// ApprovalRequestID is written under prState.mu (submitAsyncApprovalRequest), so we
	// also read it under prState.mu to find the match.
	c.mu.RLock()
	live := make([]*PRState, 0, len(c.activePRs))
	for _, pr := range c.activePRs {
		live = append(live, pr)
	}
	c.mu.RUnlock()

	for _, pr := range live {
		pr.mu.Lock()
		if pr.ApprovalRequestID != requestID {
			pr.mu.Unlock()
			continue
		}
		if pr.ApprovalDecision != "" {
			// In-memory fast path for a no-store controller (see below): the
			// pr.mu hold serializes concurrent callers for this PR, so a
			// decision already applied means an earlier caller already won.
			pr.mu.Unlock()
			return true, memory.ErrApprovalAlreadyDecided
		}
		prNumber := pr.PRNumber
		issueNumber := pr.IssueNumber

		if approval.Decision(decision) == approval.DecisionChangesRequested {
			// GH-6926: the iteration limit is checked before anything is
			// stored, so a refused decision leaves the request pending. The
			// source-issue read is a network call: run it outside pr.mu and
			// re-check the request afterwards.
			pr.mu.Unlock()
			if err := c.checkChangesLimit(ctx, prNumber, issueNumber); err != nil {
				return true, err
			}
			pr.mu.Lock()
			if pr.ApprovalRequestID != requestID {
				pr.mu.Unlock()
				return false, nil
			}
			if pr.ApprovalDecision != "" {
				pr.mu.Unlock()
				return true, memory.ErrApprovalAlreadyDecided
			}
		}

		if c.memoryStore == nil {
			// No backing store to arbitrate a race (e.g. some test wiring) —
			// the pr.mu hold across this branch is the only guard, sufficient
			// since it's the same in-process PRState object.
			pr.ApprovalDecision = decision
			pr.ApprovalDecisionBy = by
			pr.ApprovalDecisionReason = reason
			if c.stateStore != nil {
				_ = c.stateStore.SavePRState(c.repoKey(), pr)
			}
			pr.mu.Unlock()
			c.log.Info("approval decision applied to PR state (no memory store)",
				"pr", prNumber, "request_id", requestID,
				"decision", decision, "by", by)
			return true, nil
		}
		pr.mu.Unlock()

		// memoryStore persistence is keyed by requestID, not by the live PRState
		// fields, so it is safe (and required, for the atomic guard) to run it
		// outside prState.mu.
		merr := c.memoryStore.SetApprovalDecision(ctx, requestID, decision, by)
		if merr != nil {
			taskIDStr := fmt.Sprintf("GH-%d", issueNumber)
			switch {
			case errors.Is(merr, memory.ErrApprovalAlreadyDecided):
				c.log.Warn("approval decision race lost — another decider already recorded",
					"pr", prNumber, "task_id", taskIDStr, "request_id", requestID,
					"op", "SetApprovalDecision", "decision", decision)
			case errors.Is(merr, sql.ErrNoRows):
				c.log.Warn("failed to persist approval decision to executions (no matching row)",
					"pr", prNumber, "task_id", taskIDStr, "request_id", requestID,
					"op", "SetApprovalDecision", "decision", decision, "error", merr)
				c.metrics.RecordApprovalPersistMiss("decision")
			default:
				c.log.Warn("failed to persist approval decision to executions",
					"pr", prNumber, "task_id", taskIDStr, "request_id", requestID,
					"op", "SetApprovalDecision", "decision", decision, "error", merr)
			}
			return true, merr
		}

		pr.mu.Lock()
		pr.ApprovalDecision = decision
		pr.ApprovalDecisionBy = by
		pr.ApprovalDecisionReason = reason
		if c.stateStore != nil {
			_ = c.stateStore.SavePRState(c.repoKey(), pr)
		}
		pr.mu.Unlock()

		c.log.Info("approval decision applied to PR state",
			"pr", prNumber, "request_id", requestID,
			"decision", decision, "by", by)
		return true, nil
	}
	// requestID not found in this controller — normal in multi-repo deployments.
	return false, nil
}

// checkChangesLimit refuses a DecisionChangesRequested (GH-6926) when the
// fix run it would start passes ReviewFeedback.MaxIterations, with the
// iteration that handleReviewRequested reads from the source issue. No limit
// when MaxIterations is 0 or ReviewFeedback is unset, and none for a PR with
// no source issue; a failed read lets the decision pass.
func (c *Controller) checkChangesLimit(ctx context.Context, prNumber, issueNumber int) error {
	if issueNumber <= 0 || c.config.ReviewFeedback == nil || c.config.ReviewFeedback.MaxIterations <= 0 {
		return nil
	}
	iteration := c.sourceIssueIteration(ctx, issueNumber)
	if iteration < c.config.ReviewFeedback.MaxIterations {
		return nil
	}
	c.log.Warn("requested changes refused: review-fix iteration limit reached",
		"pr", prNumber, "issue", issueNumber,
		"iteration", iteration, "max", c.config.ReviewFeedback.MaxIterations)
	return fmt.Errorf("%w (%d/%d)", approval.ErrChangesLimitReached, iteration, c.config.ReviewFeedback.MaxIterations)
}

// handleMerging merges the PR.
// shouldDeferIssueClose reports whether the merged PR's issue is a decomposed
// parent that still has open children. GH-3513/GH-3530 incidents: a child's PR
// mis-registered under the parent's issue number made handleMerging close the
// parent + pilot-done while siblings were open and unshipped. Decomposed
// parents must only be closed by the count-verified path (maybeCloseParentIssue
// / recoverStaleParentIssues). Fail-open on count errors so leaf issues keep
// closing on transient API failures.
func (c *Controller) shouldDeferIssueClose(ctx context.Context, issueNum, prNum int) bool {
	open, err := c.openSubIssueCount(ctx, issueNum)
	if err != nil {
		c.log.Warn("shouldDeferIssueClose: sub-issue count failed — proceeding with close",
			"issue", issueNum, "pr", prNum, "error", err)
		return false
	}
	if open > 0 {
		c.log.Info("handleMerging: issue is a decomposed parent with open children — deferring close to count-verified path",
			"issue", issueNum, "open", open, "pr", prNum)
		return true
	}
	return false
}

// jiraTaskIDPrefix is the SDK adapter's prefix for Jira-originated task IDs
// (sdk/integrations/jira/adapter.go: SequenceID = "JIRA-" + issue.Key).
// Branch names follow the "pilot/<task-id>" convention set in
// cmd/pilot/handlers.go (handleJiraSDKIssueWithResult), so a Jira-originated
// PR's branch is "pilot/JIRA-<KEY>".
const jiraTaskIDPrefix = "JIRA-"

// jiraIssueKeyFromBranch extracts the native Jira issue key (e.g. "KAN-6")
// from a Pilot branch name (e.g. "pilot/JIRA-KAN-6"). Returns "" for any
// branch that isn't a JIRA-* task — including GH-*/Linear-originated
// branches — so callers can gate the Jira-only merge leg without touching
// behavior for other task sources (GH-4987 acceptance criteria).
func jiraIssueKeyFromBranch(branchName string) string {
	taskID := strings.TrimPrefix(branchName, "pilot/")
	if !strings.HasPrefix(taskID, jiraTaskIDPrefix) {
		return ""
	}
	return strings.TrimPrefix(taskID, jiraTaskIDPrefix)
}

// notifyJiraDone fires the Jira merge-side done leg (GH-4987): a completion
// comment carrying the PR URL, plus the done-category transition, for a
// JIRA-* task's merged PR. No-op when jiraDoneNotifier isn't wired
// (SetJiraDoneNotifier never called — e.g. Jira adapter disabled) or when
// prState's branch doesn't match the "pilot/JIRA-<KEY>" convention — GH-/
// Linear-originated tasks fall through here untouched. Failure is WARN-only:
// this must never fail or block the merge path, mirroring every other
// merge-time notify call in handleMerging (labels, comments, c.notifier).
//
// GH-4999: called from two sites — handleMerging (autopilot's own merge) and
// checkExternalMergeOrClose's merged branch (a human/externally merged
// pilot/JIRA-* PR, e.g. KAN-6/PR#4955). The latter has no persistPRState call
// between detecting the merge and its terminal removePR, so JiraDoneNotified
// is checked-and-set here, with an immediate persist, rather than left to the
// caller's own end-of-tick persist — a crash between the merge and the
// notify must not leave a restart free to re-enter the merged branch and
// double-post the Jira comment.
func (c *Controller) notifyJiraDone(ctx context.Context, prState *PRState) {
	if c.jiraDoneNotifier == nil {
		return
	}
	issueKey := jiraIssueKeyFromBranch(prState.BranchName)
	if issueKey == "" {
		return
	}
	if prState.JiraDoneNotified {
		return
	}
	if err := c.jiraDoneNotifier.NotifyTaskCompleted(ctx, issueKey, prState.PRURL, ""); err != nil {
		c.log.Warn("failed to notify Jira task completed",
			"issue_key", issueKey,
			"pr", prState.PRNumber,
			"error", err,
		)
	}
	// Set unconditionally (mirrors MergeFollowupPosted's attempt-once
	// semantics): this leg is WARN-only and must never retry indefinitely
	// against a permanently failing Jira call.
	prState.JiraDoneNotified = true
	c.persistPRState(prState)
}

// linearTaskIDPrefix is the SDK adapter's prefix for Linear-originated task
// IDs (SequenceID = "LIN-" + issue identifier, e.g. "LIN-QF-295"), so a
// Linear-originated PR's branch is "pilot/LIN-QF-295".
const linearTaskIDPrefix = "LIN-"

// linearIssueIdentifierFromBranch extracts the Linear issue identifier (e.g.
// "QF-295") from a Pilot branch name (e.g. "pilot/LIN-QF-295"). Returns ""
// for any branch that isn't a LIN-* task, mirroring jiraIssueKeyFromBranch.
func linearIssueIdentifierFromBranch(branchName string) string {
	taskID := strings.TrimPrefix(branchName, "pilot/")
	if !strings.HasPrefix(taskID, linearTaskIDPrefix) {
		return ""
	}
	return strings.TrimPrefix(taskID, linearTaskIDPrefix)
}

// notifyLinearDone fires the Linear merge-side done leg (GH-5701): the
// issue moves to its completed-type state for a LIN-* task's merged PR.
// No-op when linearDoneNotifier isn't wired or when prState's branch isn't
// "pilot/LIN-<IDENTIFIER>". Failure is WARN-only and never blocks the merge.
//
// Like notifyJiraDone it is called from handleMerging and from
// checkExternalMergeOrClose's merged branch; the latter has no persist
// between detecting the merge and its terminal removePR, so
// LinearDoneNotified is set unconditionally after the first attempt and
// persisted immediately. PRs autopilot never observes (today: all GitLab
// MRs) do not reach this leg.
func (c *Controller) notifyLinearDone(ctx context.Context, prState *PRState) {
	if c.linearDoneNotifier == nil {
		return
	}
	identifier := linearIssueIdentifierFromBranch(prState.BranchName)
	if identifier == "" {
		return
	}
	if prState.LinearDoneNotified {
		return
	}
	if err := c.linearDoneNotifier.NotifyMerged(ctx, identifier, prState.PRURL); err != nil {
		c.log.Warn("failed to move Linear issue to done",
			"issue", identifier,
			"pr", prState.PRNumber,
			"error", err,
		)
	}
	prState.LinearDoneNotified = true
	c.persistPRState(prState)
}

// notifyPlaneDone fires the Plane merge-side done leg (GH-6751): the work
// item moves to its completed-group state for a merged PR that carries a
// Plane link (SetPlaneLink, GH-6739). A Plane branch name holds only the
// sequence number, so the leg is gated on the stored link, not on the branch.
// No-op when planeDoneNotifier isn't wired or the PR has no Plane link.
// Failure is WARN-only and never blocks the merge.
//
// Called from the same two sites as notifyLinearDone, with the same
// attempt-once semantics: PlaneDoneNotified is set after the first attempt
// (also a failed one) and persisted immediately.
func (c *Controller) notifyPlaneDone(ctx context.Context, prState *PRState) {
	if c.planeDoneNotifier == nil {
		return
	}
	if prState.PlaneProjectID == "" || prState.PlaneWorkItemID == "" {
		return
	}
	if prState.PlaneDoneNotified {
		return
	}
	if err := c.planeDoneNotifier.NotifyMerged(ctx, prState.PlaneProjectID, prState.PlaneWorkItemID, prState.PRURL); err != nil {
		c.log.Warn("failed to move Plane work item to completed",
			"plane_project_id", prState.PlaneProjectID,
			"plane_work_item_id", prState.PlaneWorkItemID,
			"pr", prState.PRNumber,
			"error", err,
		)
	}
	prState.PlaneDoneNotified = true
	c.persistPRState(prState)
}

// notifyPlaneClosed fires the Plane close-side leg (GH-6779): a PR with a
// Plane link (SetPlaneLink, GH-6739) that closed with no merge opens its work
// item for a second run. No-op when planeCloseNotifier isn't wired, the PR
// has no Plane link, or the merge-side leg already ran for this PR
// (PlaneDoneNotified) — a merged PR never reaches this leg. Failure is
// WARN-only and never stops the close handling.
//
// Called only from notifyExternalClose, which runs once per close: the PR
// leaves tracking before it is called.
func (c *Controller) notifyPlaneClosed(ctx context.Context, prState *PRState) {
	if c.planeCloseNotifier == nil {
		return
	}
	if prState.PlaneProjectID == "" || prState.PlaneWorkItemID == "" {
		return
	}
	if prState.PlaneDoneNotified {
		return
	}
	if err := c.planeCloseNotifier.NotifyClosedWithoutMerge(ctx, prState.PlaneProjectID, prState.PlaneWorkItemID, prState.PRURL); err != nil {
		c.log.Warn("failed to open Plane work item for a second run after PR close",
			"plane_project_id", prState.PlaneProjectID,
			"plane_work_item_id", prState.PlaneWorkItemID,
			"pr", prState.PRNumber,
			"error", err,
		)
	}
}

func (c *Controller) handleMerging(ctx context.Context, prState *PRState) error {
	// GH-4792 (TASK-458 part 2): suppress merges while the platform-outage
	// breaker is open — CI signal itself is untrustworthy during a platform
	// incident, so an already-green PR's success status cannot be trusted
	// enough to merge on. Distinct from handleCIFailed's suppression (which
	// parks the PR via BreakerHoldActive/StageFailed): a PR already at
	// StageMerging simply stays there and is retried automatically on a
	// later tick once the breaker closes — StageMerging isn't terminal, so
	// no separate hold flag or re-drive step is needed here. Does not count
	// against MergeAttempts/MaxMergeAttempts.
	if c.platformBreaker.IsOpen() {
		c.log.Warn("platform-outage breaker open — holding merge instead of trusting CI signal",
			"pr", prState.PRNumber)
		return nil
	}

	// GH-5263: never attempt to merge a draft PR or one with an outstanding
	// changes-requested review. Root incident, PR#5258 (2026-08-30): CI went
	// green, then a REQUEST-CHANGES review landed and the founder-review-flow
	// drafted the PR + spawned a revision issue (#5261) — but nothing in this
	// stage checked either signal, so the very next tick called MergePR blind.
	// verifyCIBeforeMerge only verifies CI; it has no opinion on draft/review
	// state, so every attempt was a guaranteed GitHub 405 ("still a draft")
	// that burned the MergeAttempts budget and fed the per-PR circuit breaker
	// for what was a deliberate, healthy hold — not a failure. On this repo
	// (no branch protection) the draft flag was ALSO the only thing stopping a
	// PR carrying an outstanding CHANGES_REQUESTED review from auto-merging
	// over the reviewer's objection; a race, a manual review without the
	// revision trigger phrase, or a revision-spawn failure would leave a
	// non-draft PR with unaddressed feedback exposed to the next green tick.
	// Both checks below are a plain `return nil` — like the platformBreaker
	// guard above — not a park via prState.Parked: no label, no alert, no
	// escalation comment. This is routine review-cycle state, not an incident
	// requiring human attention, and it self-resolves the moment the PR is
	// marked ready or re-reviewed/dismissed — both poll-visible fields
	// re-checked fresh every tick, so no new event plumbing is needed.
	// MergeAttempts is not incremented and recordPRFailure is never reached
	// (ProcessPR only calls it when this handler returns a non-nil error), so
	// neither check can trip the breaker. Fails open on a GetPullRequest
	// error (mirrors the CI re-validation fail-open just below): a transient
	// API error must not wedge a legitimate merge forever — the existing
	// 405-on-draft failure path remains as a backstop, now unreachable in the
	// common case.
	ghPRForHold, err := c.ghClient.GetPullRequest(ctx, c.owner, c.repo, prState.PRNumber)
	if err != nil {
		c.log.Warn("handleMerging: could not fetch PR to check draft/review hold, proceeding (fail-open)",
			"pr", prState.PRNumber, "error", err)
	} else if c.headMovedBackToWaitingCI(ctx, prState, ghPRForHold.Head.SHA) {
		// GH-6988: the CI check below and the merge (which names
		// prState.HeadSHA as sha) must be about the head GitHub would merge.
		// Checked before the draft hold so a drafted PR with a new head
		// still leaves the merge stage.
		return nil
	} else if ghPRForHold.Draft {
		c.log.Info("handleMerging: PR is a draft — holding merge until marked ready for review",
			"pr", prState.PRNumber)
		return nil
	}
	// GH-5266: pass the freshly-fetched ghPRForHold (nil on a fail-open fetch
	// error) through so hasChangesRequested can anchor its review-hold cutoff
	// on the PR's own GitHub creation time rather than prState.CreatedAt.
	if c.hasChangesRequested(ctx, prState, ghPRForHold) {
		c.log.Info("handleMerging: PR has an outstanding changes-requested review — holding merge until re-reviewed or dismissed",
			"pr", prState.PRNumber)
		return nil
	}

	// GH-5597: the GH-5568 live-smoke Not-verified hold lives in handleCIPassed
	// (routes to StageAwaitApproval) so a human approval releases it. It must
	// not be re-checked here: DecisionApproved lands in this handler, and a
	// second hold would discard the approval and fail the PR.

	// GH-4477: re-validate CI live at the merge chokepoint instead of trusting
	// the ci_status frozen by handleCIPassed/handleWaitingCI. Once a PR
	// reaches StageAwaitApproval, ci_status is never touched again — a
	// re-run or a late-reporting check that flips to failure during the
	// (human, potentially long) approval wait left the stale "success" value
	// in place with nothing to rescind it, and nearly merged a red PR
	// (#4466, 2026-07-19). Fail-open on a transient API error here (mirrors
	// the size-floor/scope-drift gates in handleCIPassed) — only a definitive
	// CIFailure regresses the PR; we must not block a legitimate merge on a
	// flaky status-check call.
	if c.ciMonitor != nil {
		status, err := c.ciMonitor.CheckCI(ctx, prState.HeadSHA)
		if err != nil {
			c.log.Warn("handleMerging: CI re-validation failed, proceeding with frozen ci_status (fail-open)",
				"pr", prState.PRNumber, "sha", ShortSHA(prState.HeadSHA), "error", err)
		} else if status == CIFailure {
			return c.rescindApprovalOnCIRegression(ctx, prState, status)
		}
	}

	// GH-4872: never auto-merge a PR whose base is not this repo's default
	// branch. Root incident, 2026-08-15: ui PR#76 was stacked on pilot/GH-70
	// (base != main); the old code merged it anyway — squashed into that
	// stack branch, closed the linked issue as delivered, and later deleted
	// the stack branch during unrelated cleanup, orphaning the content with
	// no trace on main. TargetBranch is normally populated by ProcessPR from
	// ghPR.Base.Ref (GH-2065); if it's still empty here (e.g. a row restored
	// pre-GH-2065), re-read the PR rather than fail open on an unknown base.
	target := prState.TargetBranch
	if target == "" {
		ghPR, err := c.ghClient.GetPullRequest(ctx, c.owner, c.repo, prState.PRNumber)
		if err != nil || ghPR.Base.Ref == "" {
			c.log.Warn("handleMerging: could not resolve PR base branch to verify it targets the default branch — holding rather than failing open",
				"pr", prState.PRNumber, "error", err)
			c.alertUnresolvableBaseOnce(prState.PRNumber, prState.IssueNumber, err)
			return nil
		}
		target = ghPR.Base.Ref
		prState.TargetBranch = target
	}
	if defaultBranch := c.resolveMainBranchName(); target != defaultBranch {
		c.parkForBaseMismatch(ctx, prState, target, defaultBranch)
		return nil
	}

	// GH-4911: the guard above just passed, so any residual park from an
	// earlier tick's base mismatch (parkForBaseMismatch) is now resolved — a
	// human retargeted the PR back to the default branch. Parked,
	// EscalationReason, and the parked-awaiting-approval label all persist
	// across ticks via the state store (GH-4598); left in place, they wedge
	// here as dead state once the PR merges below, and a bare `if
	// prState.Parked` check elsewhere (submitAsyncApprovalRequest) would
	// wrongly treat this PR as still parked for a later, unrelated cause.
	// Guarded by the reason prefix so an unrelated, still-active park (e.g.
	// an approval misconfig) is never clobbered by this base-mismatch-only
	// cleanup.
	if prState.Parked && strings.HasPrefix(prState.EscalationReason, baseMismatchReasonPrefix) {
		c.log.Info("handleMerging: un-parking PR — base mismatch resolved, guard now passes",
			"pr", prState.PRNumber, "issue", prState.IssueNumber, "prior_reason", prState.EscalationReason)
		prState.Parked = false
		prState.EscalationReason = ""
		if prState.IssueNumber > 0 {
			if err := c.labeler.RemoveLabel(ctx, c.owner, c.repo, prState.IssueNumber, labelParkedAwaitingApproval); err != nil {
				c.log.Debug("parked-awaiting-approval label cleanup on un-park", "issue", prState.IssueNumber, "error", err)
			}
		}
	}

	// GH-5027/GH-5031: guard against merging a PR that is stacked on another
	// still-open PR's unmerged head (the #5016/#5017 2026-08-20 incident
	// shape — a PR with base==defaultBranch whose head was nonetheless built
	// on top of a sibling open PR's branch). The base guard above already
	// confirmed target == defaultBranch, so this only needs to gate on the
	// second, cheaper precondition: skip the probe entirely when no other
	// open autopilot PR is tracked for this repo (GH-5027 requirement 4 —
	// zero added cost in the common case). detectStackedSuperset (GH-5029)
	// is itself the source of truth for the symmetric case: when prState is
	// the ANCESTOR/base of another open PR's stack, it returns nil, so that
	// direction is never held here — only a PR that is a strict DESCENDANT
	// of another open PR's head is. On a positive detection, park via
	// parkForStackedSuperset (GH-5031) — the parkForBaseMismatch pattern
	// reused verbatim (hold + label + alert + PR comment naming the base
	// PR), not a bare hold.
	c.mu.RLock()
	hasOtherOpenPRs := len(c.activePRs) > 1
	c.mu.RUnlock()
	var stackedOn *PRState
	detectionFailed := false
	if hasOtherOpenPRs {
		var err error
		stackedOn, err = c.detectStackedSuperset(ctx, prState)
		if err != nil {
			// GH-5027 requirement 5: detection failure fails OPEN. This is a
			// toil-reducing guard, not a correctness gate — handleMergeConflict
			// already recovers a stacked PR that slips through, at the cost of
			// one operator recovery cycle — so a broken ancestry probe must
			// never wedge merging.
			c.log.Warn("handleMerging: stacked-superset ancestry check failed, proceeding with merge (fail-open)",
				"pr", prState.PRNumber, "error", err)
			detectionFailed = true
		}
	}
	if stackedOn != nil {
		c.parkForStackedSuperset(ctx, prState, stackedOn)
		return nil
	}

	// GH-5032: mirror the GH-4911 base-mismatch un-park pattern for the
	// stacked-superset park (GH-5031/GH-5029) — the mechanism that resumes a
	// PR held for base mismatch (line ~4401 above) clears Parked/
	// EscalationReason/label once its guard passes again on a later tick;
	// this PR's guard is detectStackedSuperset, which stops returning
	// stackedOn once the blocking PR merges (removed from c.activePRs) or is
	// otherwise no longer an ancestor. Without this, a PR parked for
	// stacked-superset would merge successfully below (the check above
	// already let it through) but keep Parked=true and a stale
	// EscalationReason/label — the exact "residual park wedges as dead
	// state" failure GH-4911 fixed for base mismatch, just for the sibling
	// cause. Skipped when detection errored this tick (fail-open above is
	// about the merge, not a verdict that the park is resolved) so a flaky
	// probe can never masquerade as resolution and clobber a still-active
	// hold.
	if !detectionFailed && prState.Parked && strings.HasPrefix(prState.EscalationReason, stackedSupersetReasonPrefix) {
		c.log.Info("handleMerging: un-parking PR — stacked-superset resolved, blocking PR no longer open",
			"pr", prState.PRNumber, "issue", prState.IssueNumber, "prior_reason", prState.EscalationReason)
		prState.Parked = false
		prState.EscalationReason = ""
		if prState.IssueNumber > 0 {
			if err := c.labeler.RemoveLabel(ctx, c.owner, c.repo, prState.IssueNumber, labelParkedAwaitingApproval); err != nil {
				c.log.Debug("parked-awaiting-approval label cleanup on un-park", "issue", prState.IssueNumber, "error", err)
			}
		}
	}

	// GH-7328: a PR whose merge GitHub refused for a missing review waits for
	// the person. Not asked before the first merge: a token that may pass the
	// protection merges with no review. No merge is tried during the wait, so
	// a conflict is looked for here.
	reviewWaitTry := false
	if prState.ReviewWait {
		if ghPRForHold != nil && c.isMergeConflict(ghPRForHold) {
			prState.ReviewWait = false
			return c.handleMergeConflict(ctx, prState)
		}
		missing, err := c.reviewMissing(ctx, prState.PRNumber)
		if err != nil {
			// Also when a try is due: the try waits for a tick whose query works.
			c.log.Warn("handleMerging: could not read the review decision, holding merge for this tick",
				"pr", prState.PRNumber, "error", err)
			c.holdForReview(ctx, prState, ghPRForHold)
			return nil
		}
		if missing {
			if c.ciNow().Sub(prState.ReviewWaitTriedAt) < reviewWaitRetryInterval {
				c.holdForReview(ctx, prState, ghPRForHold)
				return nil
			}
			prState.ReviewWaitTriedAt = c.ciNow()
			reviewWaitTry = true
		} else {
			c.log.Info("handleMerging: no review is missing any more — merging", "pr", prState.PRNumber)
			prState.ReviewWait = false
		}
	}

	prState.MergeAttempts++

	c.log.Info("handleMerging: attempting merge",
		"pr", prState.PRNumber,
		"attempt", prState.MergeAttempts,
		"method", c.config.MergeMethod,
	)

	err = c.autoMerger.MergePR(ctx, prState)
	if errors.Is(err, ErrMergeHeadMoved) {
		// GH-6988: GitHub refused the merge because the head is no longer the
		// commit named as sha — a head change, not a failed merge attempt, so
		// the attempt counted above is taken back.
		prState.MergeAttempts--
		c.handleMergeRefusedForMovedHead(ctx, prState)
		return nil
	}
	if err != nil {
		ghPR, ghErr := c.ghClient.GetPullRequest(ctx, c.owner, c.repo, prState.PRNumber)
		conflict := ghErr == nil && c.isMergeConflict(ghPR)

		// GH-7328: a refusal for a missing review is a wait, not a failed merge,
		// so the attempt counted above is taken back. A refused try during the
		// wait needs no second query.
		if !conflict && ((reviewWaitTry && isMergeRefused(err)) || c.refusedForReview(ctx, prState, err)) {
			prState.MergeAttempts--
			c.holdForReview(ctx, prState, ghPR)
			return nil
		}

		c.log.Error("handleMerging: merge failed",
			"pr", prState.PRNumber,
			"attempt", prState.MergeAttempts,
			"error", err,
		)

		// GH-880: Check if merge failed due to conflict.
		// If so, close PR and clear pilot-in-progress so issue can be retried.
		if conflict {
			if reviewWaitTry && isMergeRefused(err) {
				prState.MergeAttempts-- // GH-7328: a refused try costs no attempt
			}
			prState.ReviewWait = false
			return c.handleMergeConflict(ctx, prState)
		}

		// B5 (TASK-336): Hard cap on non-conflict merge retries. The circuit breaker
		// (MaxFailures) auto-resets after FailureResetTimeout, so without this cap a
		// PR blocked by branch-protection or a stuck status check retries indefinitely.
		// Once MergeAttempts reaches MaxMergeAttempts the failure is terminal and a
		// human must intervene.
		if prState.MergeAttempts >= c.config.MaxMergeAttempts {
			errMsg := fmt.Sprintf("merge failed after %d/%d attempts: %v — manual intervention required",
				prState.MergeAttempts, c.config.MaxMergeAttempts, err)
			c.log.Error("handleMerging: merge attempt cap reached — escalating to StageFailed",
				"pr", prState.PRNumber,
				"attempts", prState.MergeAttempts,
				"max", c.config.MaxMergeAttempts,
				"error", err,
			)
			if prState.IssueNumber > 0 {
				comment := fmt.Sprintf(
					"⚠️ **Merge escalation**: PR #%d failed to merge after %d attempts.\n\nLast error: `%v`\n\nManual intervention is required — no further automatic retries will be made.",
					prState.PRNumber, prState.MergeAttempts, err)
				if _, cerr := c.ghClient.AddComment(ctx, c.owner, c.repo, prState.IssueNumber, comment); cerr != nil {
					c.log.Warn("failed to post merge escalation comment", "issue", prState.IssueNumber, "error", cerr)
				}
			}
			prState.Stage = StageFailed
			prState.Error = errMsg
			c.flagNeedsHuman(ctx, prState)
			c.metrics.RecordPRFailed()
			c.metrics.RecordIssueProcessed("failed")
			return nil
		}

		return fmt.Errorf("merge attempt %d failed: %w", prState.MergeAttempts, err)
	}

	c.log.Info("PR merged successfully", "pr", prState.PRNumber)
	prState.Stage = StageMerged
	prState.RebaseAttempts = 0 // GH-3715: reset rebase-oscillation counter on a clean merge
	prState.ReviewWait = false
	c.recordMergeSuccess(prState)

	// GH-4909 (GH-4872 fast-follow, defect 2): belt-and-braces re-verification
	// of the base branch right before the "delivered" finalize block. The
	// guard above (line ~3921) already refuses to call MergePR at all on a
	// known non-default target — but that check runs against the TargetBranch
	// value read moments earlier, and MergePullRequest merges into whatever
	// base is current on GitHub at the instant it executes, not whatever we
	// last cached. A retarget landing in that narrow gap would otherwise sail
	// straight through to "delivered" with no second look. Re-read the PR now
	// that GitHub confirms it merged and verify against the ACTUAL landed
	// base, applying the identical predicate as the isPilotPR scanner and
	// checkExternalMergeOrClose below. Fail-open on a re-read error (mirrors
	// the CI re-validation fail-open above) — trust the pre-merge value
	// rather than holding every successful merge hostage to a flaky
	// follow-up API call.
	//
	// GH-4911: a positive result here used to skip only the delivered
	// bookkeeping (issue close, pilot-done label, monitor.Complete,
	// self-heal, board->Done) while leaving Stage=StageMerged — the next
	// tick's handleMerged then ran deployer.Deploy against the stack branch
	// and could route to StageReleasing off content that never reached the
	// default branch. The sibling external-merge mismatch site below
	// (checkExternalMergeOrClose, "PR merged into non-default base") already
	// calls removePR to prevent exactly that; the block right after this one
	// now does the same here so both sites dead-end a sideways merge
	// identically instead of leaving one of them to keep ticking forward.
	baseMismatchAfterMerge := false
	if mergedPR, gerr := c.ghClient.GetPullRequest(ctx, c.owner, c.repo, prState.PRNumber); gerr != nil {
		c.log.Warn("handleMerging: failed to re-verify merged PR's base branch post-merge — trusting pre-merge value",
			"pr", prState.PRNumber, "error", gerr)
	} else if mergedPR.Base.Ref != "" {
		target = mergedPR.Base.Ref
		prState.TargetBranch = target
	}
	if defaultBranch := c.resolveMainBranchName(); target != defaultBranch {
		baseMismatchAfterMerge = true
		c.log.Warn("handleMerging: merged PR's base is not the default branch — not marking issue delivered",
			"pr", prState.PRNumber, "issue", prState.IssueNumber, "target_branch", target, "default_branch", defaultBranch)
		c.alertBaseMismatchOnce(prState.PRNumber, prState.IssueNumber, target, defaultBranch, true)
		c.postBasePivotComment(ctx, prState.IssueNumber, prState.PRNumber, target, defaultBranch)
	}

	// GH-4911: dead-end a sideways merge here instead of leaving Stage=
	// StageMerged for handleMerged to pick up next tick (deployer.Deploy /
	// StageReleasing off content that landed on the wrong branch). Mirrors
	// checkExternalMergeOrClose's "PR merged into non-default base" site,
	// which calls plain removePR for the identical reason. removePR's own
	// safeDeleteBranch call still refuses to delete BranchName if it happens
	// to be the base of another open (stacked) PR — the same protection the
	// sibling site relies on — so this branch is not force-deleted out from
	// under a dependent PR merely because this one merged sideways.
	if baseMismatchAfterMerge {
		c.removePR(prState.PRNumber)
		return nil
	}

	// GH-5348 subtask 3: this PR has just landed on the default branch — if
	// it's a CI-fix continuation, verify its diff actually overlaps the
	// origin PR it was spawned to replace before leaving that origin's
	// source issue parked under pilot-superseded. See
	// verifyFixPRDeliversSourceScope's doc comment (owner_death.go).
	c.verifyFixPRDeliversSourceScope(ctx, prState)

	// GH-1015: Add pilot-done label after successful merge (not at PR creation)
	// This prevents false positives where PRs are closed without merging
	if prState.IssueNumber > 0 && !c.shouldDeferIssueClose(ctx, prState.IssueNumber, prState.PRNumber) {
		// GH-3271: mark issue processed in all pollers before any label updates so
		// a poll tick that fires during the merge→pilot-done propagation window
		// cannot re-dispatch the issue (phantom pilot-blocked).
		if c.onIssueDone != nil {
			c.onIssueDone(prState.IssueNumber)
		}
		// GH-1302: pilot-failed is cleaned up as stale residue from a prior
		// failed attempt. GH-5042: a terminal completion also sheds any
		// escalation hold (pilot-needs-human, needs-manual-rebase) — those
		// describe a hold on work that just shipped, not a finished issue
		// (GH-5030/#5022: closed-completed issues were observed retaining
		// pilot-needs-human with no PR left to hold it against).
		// GH-5409: a spec-guard decline that lands after this PR was already
		// created is promoted to completed here (the PRUrl rule in
		// lifecycle.go), so pilot-done and pilot-needs-clarification could
		// otherwise coexist forever — the work shipped, so the clarification
		// hold is moot; strip it alongside the other stale escalation labels.
		c.mutateIssueLabels(ctx, prState.IssueNumber, []string{github.LabelDone}, []string{
			github.LabelInProgress,
			github.LabelFailed,
			labelNeedsHuman,
			labelNeedsManualRebase,
			github.LabelNeedsClarification,
		})
		// GH-4021: A pilot-retry-* label from an earlier PR-closed-without-merge
		// cycle must not survive a later successful merge — left in place it
		// arms a redundant auto-retry against already-shipped work.
		c.clearRetryLabels(ctx, prState.IssueNumber)
		// Close the issue after successful merge
		if err := c.ghClient.UpdateIssueState(ctx, c.owner, c.repo, prState.IssueNumber, "closed"); err != nil {
			c.log.Warn("failed to close issue after merge", "issue", prState.IssueNumber, "error", err)
		}
		c.log.Info("closed issue after merge", "issue", prState.IssueNumber, "pr", prState.PRNumber)
		c.forgetBorrowedBranchForIssue(prState.IssueNumber) // GH-5927

		// GH-2297: Post success comment so last comment isn't stale failure.
		// GH-2345: Guard against re-entry producing duplicate comments.
		if !prState.MergeNotificationPosted {
			comment := buildMergeCompletionComment(prState)
			if _, err := c.ghClient.AddComment(ctx, c.owner, c.repo, prState.IssueNumber, comment); err != nil {
				c.log.Warn("failed to post merge completion comment", "issue", prState.IssueNumber, "error", err)
			} else {
				prState.MergeNotificationPosted = true
			}
		}

		// GH-1336: Sync monitor state so dashboard shows "done" instead of stale "failed"
		if c.monitor != nil {
			taskID := fmt.Sprintf("GH-%d", prState.IssueNumber)
			c.monitor.Complete(taskID, prState.PRURL)
			c.log.Debug("updated monitor state to completed", "task", taskID, "pr", prState.PRNumber)
		}

		// GH-2279/GH-2402 + TASK-352: Self-heal execution records on merge.
		// Promotes prior "failed" rows (for the issue AND its parent epic) to
		// "completed" and stamps the PR URL so the dashboard reflects the merged
		// outcome (handles user-pushed commits, sub-issues merged via parent, etc.).
		c.reconcileExecutionAfterMerge(prState.IssueNumber, prState.PRURL)
		c.completeHeldExecutionAfterMerge(prState.IssueNumber, prState.BranchName, prState.PRURL)
		c.selfHealForPR(ctx, prState.IssueNumber, prState.PRURL)

		// GH-1870: Sync board card to "Done" column on merge
		if c.boardSync != nil && prState.IssueNodeID != "" {
			if err := c.boardSync.UpdateProjectItemStatus(ctx, prState.IssueNodeID, c.doneStatus); err != nil {
				c.log.Warn("board sync on merge failed", "pr", prState.PRNumber, "error", err)
				c.alertBoardSyncScopeFailureOnce(err)
			}
		}
	}

	// GH-1383: Delete remote branch after successful merge
	// Branch is safe to delete — it's fully merged. If GitHub already deleted it
	// (delete_branch_on_merge setting), the API returns 404/422 which we ignore.
	if prState.BranchName != "" {
		// GH-5071: retarget any stacked descendant off this branch BEFORE
		// attempting the delete — see retargetDescendants for why this can't
		// be left to GitHub's own delete-triggered auto-retarget here.
		c.retargetDescendants(ctx, prState.BranchName, c.resolveMainBranchName())
		if deleted, err := c.safeDeleteBranch(ctx, prState.BranchName, prState.PRNumber); err != nil {
			c.log.Warn("failed to delete branch after merge", "branch", prState.BranchName, "pr", prState.PRNumber, "error", err)
		} else if deleted {
			c.log.Info("deleted branch after merge", "branch", prState.BranchName, "pr", prState.PRNumber)
		}
	}

	// Notify merge success
	if c.notifier != nil {
		if err := c.notifier.NotifyMerged(ctx, prState); err != nil {
			c.log.Warn("failed to send merge notification", "error", err)
		}
	}

	// GH-4987: merge-side Jira done leg. Independent of the prState.IssueNumber
	// > 0 GitHub-issue-close block above — Jira-originated PRs carry
	// IssueNumber == 0 (OnPRCreated's non-GitHub adapters always pass 0) — and
	// gated purely on the branch-derived task ID, so GH-/Linear-originated
	// PRs are untouched (jiraIssueKeyFromBranch returns "" for them).
	c.notifyJiraDone(ctx, prState)

	// GH-5701: merge-side Linear done leg, gated on the pilot/LIN-* branch
	// prefix (linearIssueIdentifierFromBranch returns "" for everything else).
	c.notifyLinearDone(ctx, prState)

	// GH-6751: merge-side Plane done leg, gated on the stored Plane link.
	c.notifyPlaneDone(ctx, prState)

	// GH-4164: PRs gated by human approval (Telegram/Slack) get a short
	// "🔀 Merged <sha>" follow-up in the same chat the approval decision was
	// made in, distinct from the general notifier above and from the
	// on-release notify_on_release payload (which fires later, from
	// handleReleasing, and is skipped here entirely). MergeFollowupPosted
	// guards against a duplicate follow-up if this handler is re-entered
	// after a crash between the merge succeeding and the stage transition
	// persisting.
	if c.approvalMgr != nil && prState.ApprovalRequestID != "" && !prState.MergeFollowupPosted {
		c.approvalMgr.NotifyMerged(ctx, prState.ApprovalRequestID, ShortSHA(prState.HeadSHA))
		prState.MergeFollowupPosted = true
		if c.stateStore != nil {
			if serr := c.stateStore.SavePRState(c.repoKey(), prState); serr != nil {
				c.log.Warn("failed to persist merge-followup-posted flag", "pr", prState.PRNumber, "error", serr)
			}
		}
	}

	return nil
}

// handleMergeRefusedForMovedHead handles a merge GitHub refused with 409
// because the head moved after the merge named prState.HeadSHA (GH-6988). The
// PR goes back to StageWaitingCI: with the fetched head when GitHub reports a
// new one, else (fetch error, or the stored commit) with the stored commit —
// the next handleWaitingCI tick refreshes it.
func (c *Controller) handleMergeRefusedForMovedHead(ctx context.Context, prState *PRState) {
	ghPR, err := c.ghClient.GetPullRequest(ctx, c.owner, c.repo, prState.PRNumber)
	if err == nil && ghPR != nil && c.headMovedBackToWaitingCI(ctx, prState, ghPR.Head.SHA) {
		return
	}
	c.log.Info("merge refused: head moved after CI pass — back to waiting_ci",
		"pr", prState.PRNumber, "sha", ShortSHA(prState.HeadSHA), "fetch_error", err)
	from := prState.Stage
	prState.Stage = StageWaitingCI
	c.restartCIWaitForNewHead(prState)
	c.resetApprovalForReescalation(ctx, prState)
	c.recordExecutionEvent(prState, from, memory.StageWaitingCI,
		fmt.Sprintf("pr #%d: merge refused, head moved after CI pass — back to waiting_ci (from %s)",
			prState.PRNumber, from))
}

// rescindApprovalOnCIRegression handles a CI regression discovered at the
// handleMerging chokepoint (GH-4477): the PR was escalated to
// StageAwaitApproval on a since-stale ci_status=success and CI has now
// failed. This refuses the merge, un-freezes ci_status, cancels/clears the
// approval so a re-escalation can't fast-track past a fresh gate on the old
// decision, and routes back to StageCIFailed to reuse the existing
// CI-failure pipeline (continuation-issue creation, notification, iteration
// limits) rather than duplicating it here.
func (c *Controller) rescindApprovalOnCIRegression(ctx context.Context, prState *PRState, status CIStatus) error {
	c.log.Warn("handleMerging: CI regressed since approval — refusing to merge a red PR",
		"pr", prState.PRNumber,
		"stale_ci_status", prState.CIStatus,
		"revalidated_status", status,
	)

	// Cancel any outstanding approval request (e.g. a pending Slack/Telegram
	// approval message) and clear the recorded decision. Without clearing
	// ApprovalDecision, a future re-escalation of this same PR would hit
	// handleAwaitApproval's "decision already recorded" path and skip
	// straight back to StageMerging on the stale "approved" decision instead
	// of waiting for a fresh one.
	if c.approvalMgr != nil && prState.ApprovalRequestID != "" {
		taskID := fmt.Sprintf("GH-%d", prState.IssueNumber)
		if prState.IssueNumber == 0 {
			taskID = fmt.Sprintf("PR-%d", prState.PRNumber)
		}
		c.approvalMgr.CancelPending(ctx, taskID)
	}
	prState.ApprovalRequestID = ""
	prState.ApprovalDecision = ""
	prState.ApprovalRequestedAt = time.Time{}
	prState.EscalationReason = ""

	prState.CIStatus = status
	prState.Stage = StageCIFailed
	c.metrics.RecordCIRun("fail")

	return nil
}

// handleMerged runs post-merge deployer and checks post-merge CI based on environment config.
func (c *Controller) handleMerged(ctx context.Context, prState *PRState) error {
	c.log.Info("handleMerged: PR merged, checking next steps",
		"pr", prState.PRNumber,
		"env", c.config.EnvironmentName(),
		"should_release", c.shouldTriggerRelease(),
	)

	// GH-4915 (belt-and-braces): refuse deploy/release for a PR whose target
	// isn't the default branch. handleMerging's sideways-merge dead-end
	// (~line 4168) already calls removePR before Stage ever advances to
	// StageMerged for a base mismatch, so this should be unreachable in the
	// normal flow — but it's a cheap second fence, behind the same
	// resolveMainBranchName predicate family as that guard, in case any
	// future path ever lands a non-default TargetBranch here some other way.
	// Empty TargetBranch (pre-GH-2065 restored rows) fails open rather than
	// blocking every legitimate merged PR on an unpopulated field.
	if prState.TargetBranch != "" {
		if defaultBranch := c.resolveMainBranchName(); prState.TargetBranch != defaultBranch {
			c.log.Warn("handleMerged: refusing deploy/release — TargetBranch is not the default branch",
				"pr", prState.PRNumber, "target_branch", prState.TargetBranch, "default_branch", defaultBranch)
			c.removePR(prState.PRNumber)
			return nil
		}
	}

	// Run deployer if configured (webhook, branch-push).
	// Tag action is a no-op here — handled by the releaser stage.
	if c.deployer != nil {
		if err := c.deployer.Deploy(ctx, prState); err != nil {
			c.log.Error("post-merge deploy failed", "pr", prState.PRNumber, "error", err)
			return fmt.Errorf("deploy failed: %w", err)
		}
	}

	// GH-1823: Learn from PR reviews (self-improvement).
	// Fetch reviews and line-level comments after merge, when the review cycle is complete.
	if c.learningLoop != nil {
		reviews, err := c.ghClient.ListPullRequestReviews(ctx, c.owner, c.repo, prState.PRNumber)
		if err != nil {
			c.log.Warn("Failed to fetch reviews for learning", slog.Any("error", err))
		} else if len(reviews) > 0 {
			var reviewData []*memory.ReviewData
			for _, r := range reviews {
				if r.Body == "" {
					continue // Skip click-only approvals
				}
				reviewData = append(reviewData, &memory.ReviewData{
					Body:     r.Body,
					State:    r.State,
					Reviewer: r.User.Login,
				})
			}

			// Also fetch line-level comments for richer signal
			comments, err := c.ghClient.GetPullRequestComments(ctx, c.owner, c.repo, prState.PRNumber)
			if err == nil {
				for _, comment := range comments {
					reviewData = append(reviewData, &memory.ReviewData{
						Body:     comment.Body,
						State:    "COMMENTED",
						Reviewer: comment.User.Login,
					})
				}
			}

			if len(reviewData) > 0 {
				projectPath := "" // resolved from prState if project path is available
				if learnErr := c.learningLoop.LearnFromReview(ctx, projectPath, reviewData, prState.PRURL); learnErr != nil {
					c.log.Warn("Failed to learn from reviews", slog.Any("error", learnErr))
				} else {
					c.log.Info("Learned from PR reviews",
						slog.Int("pr", prState.PRNumber),
						slog.Int("reviews", len(reviewData)),
					)
				}
			}
		}
	}

	// GH-2059: Extract eval task from merged PR for benchmarking.
	if c.evalStore != nil && prState.IssueNumber > 0 {
		issue, err := c.ghClient.GetIssue(ctx, c.owner, c.repo, prState.IssueNumber)
		if err != nil {
			c.log.Warn("Failed to fetch issue for eval task", slog.Any("error", err))
		} else {
			prFiles, err := c.ghClient.ListPullRequestFiles(ctx, c.owner, c.repo, prState.PRNumber)
			if err != nil {
				c.log.Warn("Failed to fetch PR files for eval task", slog.Any("error", err))
			} else {
				var filenames []string
				for _, f := range prFiles {
					filenames = append(filenames, f.Filename)
				}
				evalTask := memory.ExtractEvalTask(memory.EvalInput{
					TaskID:       fmt.Sprintf("pr-%d", prState.PRNumber),
					Success:      true, // merged = successful
					IssueNumber:  prState.IssueNumber,
					IssueTitle:   issue.Title,
					Repo:         fmt.Sprintf("%s/%s", c.owner, c.repo),
					FilesChanged: filenames,
					ProjectPath:  c.projectPath,
				})
				if saveErr := c.evalStore.SaveEvalTask(evalTask); saveErr != nil {
					c.log.Warn("Failed to save eval task", slog.Any("error", saveErr))
				} else {
					c.log.Info("Saved eval task from merged PR",
						slog.Int("pr", prState.PRNumber),
						slog.Int("issue", prState.IssueNumber),
					)
				}
			}
		}
	}

	// GH-2086: Close parent issue when all sub-issues are done.
	c.maybeCloseParentIssue(ctx, prState)

	// GH-5861: post-merge review of the merged diff against the issue. The
	// sample decision fetches the PR synchronously (bounded by
	// postMergeReviewGatherTimeout); only the review itself runs in a
	// goroutine. Guarded by the persisted PostMergeReviewPosted flag, and
	// must stay ahead of the SkipPostMergeCI branch, whose paths removePR.
	c.maybeStartPostMergeReview(ctx, prState)

	if c.config.ResolvedEnvOrDefault().SkipPostMergeCI {
		// Fast path: skip post-merge CI, check if we should release immediately
		if c.releaseConfigured() && !c.resolvedRelease().RequireCI {
			action, scopeKey, scopeTitle := c.releaseActionFor(ctx, prState.IssueNumber)
			if action == releaseActionRelease {
				c.log.Info("skipping post-merge CI: proceeding to release",
					"pr", prState.PRNumber,
				)
				prState.Stage = StageReleasing
				return nil
			}
			c.log.Info("skipping post-merge CI: holding PR for scope release",
				"pr", prState.PRNumber, "scope", scopeKey, "scope_title", scopeTitle,
			)
			c.removePR(prState.PRNumber)
			return nil
		}
		c.log.Info("skipping post-merge CI: PR complete", "pr", prState.PRNumber)
		c.removePR(prState.PRNumber)
		return nil
	}

	// Wait for post-merge CI
	c.log.Info("waiting for post-merge CI",
		"pr", prState.PRNumber,
		"env", c.config.EnvironmentName(),
	)
	// GH-6125: pin the post-merge SHA to this PR's own merge commit now, so
	// the first handlePostMergeCI tick never has to resolve it (and never
	// falls back to the head of main after a later merge).
	if prState.PostMergeSHA == "" {
		if sha := c.prMergeCommitSHA(ctx, prState.PRNumber); sha != "" {
			prState.PostMergeSHA = sha
			c.log.Info("post-merge CI tracking PR merge commit",
				"pr", prState.PRNumber, "sha", ShortSHA(sha), "post_merge_sha_source", "merge_commit")
		}
	}
	prState.Stage = StagePostMergeCI
	return nil
}

// prMergeCommitSHA returns the merge commit SHA of a merged PR, or "" when the
// PR cannot be fetched or carries no merge commit (GH-6125).
func (c *Controller) prMergeCommitSHA(ctx context.Context, prNumber int) string {
	pr, err := c.ghClient.GetPullRequest(ctx, c.owner, c.repo, prNumber)
	if err != nil || pr == nil {
		if err != nil {
			c.log.Warn("failed to fetch PR merge commit", "pr", prNumber, "error", err)
		}
		return ""
	}
	return pr.MergeCommitSHA
}

// maybeCloseParentIssue checks whether the merged PR's issue is a sub-issue
// and, if all sibling sub-issues are also closed, closes the parent issue.
// All errors are logged as warnings without blocking the merge flow.
func (c *Controller) maybeCloseParentIssue(ctx context.Context, prState *PRState) {
	if prState.IssueNumber == 0 {
		return
	}

	// Fetch the sub-issue body to find parent reference.
	issue, err := c.ghClient.GetIssue(ctx, c.owner, c.repo, prState.IssueNumber)
	if err != nil {
		c.log.Warn("maybeCloseParentIssue: failed to fetch issue", slog.Int("issue", prState.IssueNumber), slog.Any("error", err))
		return
	}

	parentNum := github.ParseParentIssueNumber(issue.Body)
	if parentNum == 0 {
		return
	}

	openCount, err := c.openSubIssueCount(ctx, parentNum)
	if err != nil {
		c.log.Warn("maybeCloseParentIssue: failed to count open sub-issues", slog.Int("parent", parentNum), slog.Any("error", err))
		return
	}

	if openCount > 0 {
		c.log.Info("maybeCloseParentIssue: siblings still open", slog.Int("parent", parentNum), slog.Int("open", openCount))
		return
	}

	c.closeParentNow(ctx, parentNum, nil)
}

// openSubIssueCount returns the number of open sub-issues for a parent,
// combining both lookup tiers:
//   - Tier 1: native GitHub sub-issues GraphQL API (works even without text patterns).
//   - Tier 2: text search for body "Parent: GH-N" references.
//
// GH-3513 incident: LinkSubIssue is non-fatal at creation time, so the native
// link set can cover only a SUBSET of children. A native count of 0 then looks
// like "all done" while unlinked siblings are still open — the parent gets
// closed prematurely and the poller later supersedes the live children.
// Therefore a native count of 0 is never trusted alone: it must be confirmed
// by the text search before the caller may close the parent. The max of both
// tiers is returned.
func (c *Controller) openSubIssueCount(ctx context.Context, parentNum int) (int, error) {
	numbers, hasNativeLinks, err := c.ghClient.GetOpenSubIssueNumbers(ctx, c.owner, c.repo, parentNum)
	if err != nil || !hasNativeLinks {
		if err != nil {
			c.log.Warn("openSubIssueCount: native sub-issue count failed, falling back to search", slog.Int("parent", parentNum), slog.Any("error", err))
		} else {
			c.log.Debug("openSubIssueCount: no native sub-issue links, falling back to search", slog.Int("parent", parentNum))
		}
		return c.ghClient.SearchOpenSubIssues(ctx, c.owner, c.repo, parentNum)
	}

	nativeCount := c.blockingChildCount(numbers)
	if nativeCount > 0 {
		return nativeCount, nil
	}

	// Native says 0 blocking — cross-check text search to catch unlinked open siblings.
	textCount, err := c.ghClient.SearchOpenSubIssues(ctx, c.owner, c.repo, parentNum)
	if err != nil {
		return 0, fmt.Errorf("native count is 0 but confirmation search failed: %w", err)
	}
	if textCount > 0 {
		c.log.Info("openSubIssueCount: native links report 0 open but text search found unlinked open siblings, deferring close",
			slog.Int("parent", parentNum), slog.Int("text_open", textCount))
	}
	return textCount, nil
}

// blockingChildCount returns how many of the given open native sub-issue numbers
// still block the parent from closing. GH-3780: an open GitHub sub-issue normally
// blocks, but a decomposed child whose execution ledger classifies it "no_op" (no
// commits, no PR — so it never produced a merge to close its own issue) has
// genuinely finished its work. Any other status (queued, running, failed, or no
// ledger row at all) still blocks, matching the pre-GH-3780 behavior.
func (c *Controller) blockingChildCount(numbers []int) int {
	blocking := 0
	for _, num := range numbers {
		if !c.isChildNoOp(num) {
			blocking++
		}
	}
	return blocking
}

// isChildNoOp reports whether the sub-issue's most recent ledger execution is a
// verified no_op, via the exact task_id+project_path join (GetExecutionStatusByTaskID)
// rather than the fuzzy substring match GetLatestExecutionByTaskID uses — a wrong-repo
// or wrong-issue match could otherwise let an unrelated no_op row wrongly close this
// parent. Fails closed (false) when the eval store isn't wired or the lookup errors.
func (c *Controller) isChildNoOp(issueNum int) bool {
	if c.evalStore == nil {
		return false
	}
	status, err := c.evalStore.GetExecutionStatusByTaskID(fmt.Sprintf("GH-%d", issueNum), c.projectPath)
	if err != nil {
		return false
	}
	return status == "no_op"
}

// closeParentNow adds pilot-done, removes stale labels, posts a summary comment,
// and closes the parent issue. All errors are logged as warnings without propagating.
//
// mergedPRs optionally names the child PRs that shipped this epic's work (GH-3939,
// populated by reconcileEpicParent's merged-PR verification); nil/empty falls back
// to the plain "sub-issues are complete" comment used by the older count-only
// callers (maybeCloseParentIssue, recoverStaleParentIssues).
// closeParentNow returns closed=true only when this call actually transitioned
// the parent to closed — false for an already-closed no-op or a failed
// UpdateIssueState call. GH-3990: reconcileEpicParent gates enqueueScopeRelease
// on this so a scope release is never enqueued for a close that didn't happen.
// parentTitle is best-effort (empty if the pre-close GetIssue failed).
func (c *Controller) closeParentNow(ctx context.Context, parentNum int, mergedPRs []int) (closed bool, parentTitle string) {
	// GH-3939: guard against re-closing an already-closed parent — two close
	// paths (reactive maybeCloseParentIssue and the periodic reconcileEpicParents
	// sweep) can both observe "no open children" for the same parent before either
	// has closed it, which would otherwise double-post the summary comment and
	// re-run label churn. Fail-open on lookup error so a transient API failure
	// never blocks a legitimate close.
	issue, err := c.ghClient.GetIssue(ctx, c.owner, c.repo, parentNum)
	if err == nil {
		parentTitle = issue.Title
		if strings.EqualFold(issue.State, "closed") {
			c.log.Debug("closeParentNow: parent already closed, no-op", slog.Int("parent", parentNum))
			return false, parentTitle
		}
	}

	c.log.Info("closeParentNow: all sub-issues done, closing parent", slog.Int("parent", parentNum))

	// Label cleanup: add pilot-done, remove stale labels.
	if err := c.labeler.AddLabels(ctx, c.owner, c.repo, parentNum, []string{"pilot-done"}); err != nil {
		c.log.Warn("closeParentNow: failed to add pilot-done label", slog.Int("parent", parentNum), slog.Any("error", err))
	}
	// GH-4006: also clear a needs-clarification label left by an earlier
	// escalateEpicCloseVeto pass whose veto later resolved — harmless if it
	// was never applied (RemoveLabel on an absent label is a no-op).
	for _, stale := range []string{"pilot-failed", "pilot-in-progress", "pilot-blocked", github.LabelNeedsClarification} {
		if err := c.labeler.RemoveLabel(ctx, c.owner, c.repo, parentNum, stale); err != nil {
			c.log.Warn("closeParentNow: failed to remove label", slog.String("label", stale), slog.Int("parent", parentNum), slog.Any("error", err))
		}
	}

	// Post summary comment, naming the merged child PRs when known.
	comment := fmt.Sprintf("All sub-issues for GH-%d are complete. Closing parent issue automatically.", parentNum)
	if len(mergedPRs) > 0 {
		comment += fmt.Sprintf("\n\nMerged PRs: %s", formatMergedPRRefs(mergedPRs))
	}
	if _, err := c.ghClient.AddComment(ctx, c.owner, c.repo, parentNum, comment); err != nil {
		c.log.Warn("closeParentNow: failed to post comment", slog.Int("parent", parentNum), slog.Any("error", err))
	}

	// Close the parent issue.
	if err := c.ghClient.UpdateIssueState(ctx, c.owner, c.repo, parentNum, "closed"); err != nil {
		c.log.Warn("closeParentNow: failed to close parent issue", slog.Int("parent", parentNum), slog.Any("error", err))
		return false, parentTitle
	}
	return true, parentTitle
}

// formatMergedPRRefs renders merged PR numbers as a comma-separated "#N" list
// for the parent-close summary comment (GH-3939).
func formatMergedPRRefs(nums []int) string {
	parts := make([]string, len(nums))
	for i, n := range nums {
		parts[i] = fmt.Sprintf("#%d", n)
	}
	return strings.Join(parts, ", ")
}

// recoverStaleParentIssues scans open pilot parent issues at startup and closes any
// whose sub-issues are all done. Catches parents orphaned when the daemon was down.
//
// GH-4099: candidates come from epicParentCandidates, not a bare native-link search
// — a parent whose "pilot" label was stripped out-of-band, or whose children were
// only ever linked via the "Parent: GH-N" body-marker convention (LinkSubIssue is
// non-fatal at creation time, GH-3513), used to be silently invisible here forever.
func (c *Controller) recoverStaleParentIssues(ctx context.Context) {
	candidates := c.epicParentCandidates(ctx)

	closed := 0
	for _, parentNum := range candidates {
		openCount, err := c.openSubIssueCount(ctx, parentNum)
		if err != nil {
			c.log.Warn("recoverStaleParentIssues: failed to count sub-issues", slog.Int("parent", parentNum), slog.Any("error", err))
			continue
		}
		if openCount > 0 {
			c.log.Debug("recoverStaleParentIssues: siblings still open, skipping", slog.Int("parent", parentNum), slog.Int("open", openCount))
			continue
		}
		c.closeParentNow(ctx, parentNum, nil)
		closed++
	}

	c.log.Info("recoverStaleParentIssues: done", slog.Int("closed", closed), slog.Int("candidates", len(candidates)))
}

// Start runs one-time startup recovery sweeps. Call before the main Run loop.
func (c *Controller) Start(ctx context.Context) {
	// GH-5337: warm cachedBotLogin at startup so isTrustedReviewer's
	// own-login half is live from the controller's very first review-gate
	// evaluation, rather than staying dormant (string-pattern-only) until
	// notifyExternalClose's unrelated external-PR-close path happens to
	// populate it first. Best-effort: getBotLogin already logs and returns
	// "" on failure, which isTrustedReviewer treats as "skip the self-check"
	// (fail open) exactly as before this warm-up existed.
	c.getBotLogin(ctx)

	c.recoverStaleParentIssues(ctx)
	// GH-3990: claim any scope releases left pending (or re-drive any left
	// 'releasing' with no live carrier) by a daemon restart.
	c.startPendingScopeReleases(ctx)
	// GH-3993: start the on_schedule release-train cron (no-op unless
	// resolvedRelease().ScheduleReleaseEnabled()).
	c.startScheduleRelease(ctx)
	// GH-4646: cheap, best-effort probe for a required_checks/ci_checks.required
	// allowlist naming a check this repo's CI never posts — surfaces the same
	// config-drift class checkRequiredChecks now detects mid-flight, but at
	// startup instead of after a carrier burns its post-merge CI timeout budget.
	c.lintRequiredChecksMismatch(ctx)
}

// lintRequiredChecksMismatch (GH-4646) warns loudly at controller start when
// this project's effective required-checks allowlist names a check that
// never appears among the latest main-branch SHA's discovered check-runs —
// the misconfiguration class that left auth-service/studio-sdk's
// release-train scopes stuck or parked (one repo 11 days without a release)
// while checkRequiredChecks silently returned CIPending forever. Best-effort:
// any failure to resolve the branch SHA or list its check-runs is logged at
// Debug and swallowed rather than blocking startup — this is a diagnostic
// aid, not a startup precondition.
func (c *Controller) lintRequiredChecksMismatch(ctx context.Context) {
	if c.ciMonitor == nil || len(c.ciMonitor.RequiredChecks()) == 0 {
		return
	}
	sha, err := c.getMainBranchSHA(ctx)
	if err != nil || sha == "" {
		c.log.Debug("startup required-checks lint: failed to resolve main branch SHA, skipping", "owner", c.owner, "repo", c.repo, "error", err)
		return
	}
	missing, discovered, mismatched, err := c.ciMonitor.ProbeRequiredCheckCoverage(ctx, sha)
	if err != nil {
		c.log.Debug("startup required-checks lint: probe failed, skipping", "owner", c.owner, "repo", c.repo, "sha", ShortSHA(sha), "error", err)
		return
	}
	if !mismatched {
		return
	}
	c.log.Warn("startup required-checks lint: required check(s) never appear among this repo's discovered CI checks — this required_checks/ci_checks.required allowlist can never be satisfied here (GH-4646)",
		"owner", c.owner,
		"repo", c.repo,
		"sha", ShortSHA(sha),
		"missing_required_checks", missing,
		"discovered_checks", discovered,
	)
}

// postMergeCINoWorkflowGrace bounds how long handlePostMergeCI waits before
// probing (via CIMonitor.HasAnyCIConfigured) whether a carrier's SHA carries
// any CI signal at all (GH-4643). Long enough for GitHub's check-runs/
// commit-status APIs to settle for a commit that just landed (mirrors the 60s
// default CIChecksConfig.DiscoveryGracePeriod auto mode already uses for the
// same purpose); short enough that a genuinely workflow-less repo's carrier
// is never meaningfully held up waiting for a check that will never appear.
const postMergeCINoWorkflowGrace = 90 * time.Second

// handlePostMergeCI monitors deployment/post-merge checks (non-blocking).
// Each tick calls CheckCI once and either advances the stage or returns to wait
// for the next tick, mirroring the pattern used by handleWaitingCI.
func (c *Controller) handlePostMergeCI(ctx context.Context, prState *PRState) error {
	// Capture main branch SHA on first entry; persisted so daemon restarts resume
	// monitoring the same commit rather than picking up a newer one.
	//
	// GH-6125: the SHA to watch is the PR's own merge commit, not the current
	// head of main — a PR whose first tick runs after a later merge would
	// otherwise watch (and file fix issues for) the later merge's CI. The
	// main-head read stays only as the fallback when the merge commit is
	// unavailable.
	if prState.PostMergeSHA == "" {
		if sha := c.prMergeCommitSHA(ctx, prState.PRNumber); sha != "" {
			prState.PostMergeSHA = sha
			c.log.Info("post-merge CI tracking PR merge commit",
				"pr", prState.PRNumber, "sha", ShortSHA(sha), "post_merge_sha_source", "merge_commit")
		} else {
			sha, err := c.getMainBranchSHA(ctx)
			if err != nil {
				c.log.Warn("failed to get main branch SHA, using head SHA", "error", err)
				sha = prState.HeadSHA
			}
			prState.PostMergeSHA = sha
			c.log.Warn("post-merge CI merge commit unavailable, falling back to main branch head",
				"pr", prState.PRNumber, "sha", ShortSHA(sha), "post_merge_sha_source", "main_head")
		}
	}

	// Start the CI timer on first tick.
	if prState.PostMergeCIStartedAt.IsZero() {
		prState.PostMergeCIStartedAt = time.Now()
	}

	mainSHA := prState.PostMergeSHA

	// GH-4643: before ever risking the 30m timeout below, probe once (after a
	// short grace period) whether this SHA has any CI signal at all. A repo
	// with no push-main workflow — and a required-checks allowlist naming a
	// check it will never post — otherwise polls CIPending until the timeout
	// fires, every single carrier attempt, forever. Detecting the absence up
	// front and treating post-merge CI as satisfied (status = CISuccess, same
	// as a real green check) sidesteps the timeout entirely.
	var status CIStatus
	if !prState.PostMergeCINoWorkflowChecked && time.Since(prState.PostMergeCIStartedAt) >= postMergeCINoWorkflowGrace {
		prState.PostMergeCINoWorkflowChecked = true
		hasCI, probeErr := c.ciMonitor.HasAnyCIConfigured(ctx, mainSHA)
		if probeErr != nil {
			c.log.Warn("post-merge CI no-workflow probe failed, falling back to normal polling",
				"pr", prState.PRNumber, "sha", ShortSHA(mainSHA), "error", probeErr)
		} else if !hasCI {
			c.log.Info("no post-merge CI configured for repo, treating post-merge CI as satisfied",
				"pr", prState.PRNumber, "sha", ShortSHA(mainSHA))
			status = CISuccess
		}
	}

	if status == "" {
		// Enforce timeout using same logic as handleWaitingCI.
		ciTimeout := c.config.CIWaitTimeout
		envCITimeout := c.config.ResolvedEnvOrDefault().CITimeout
		if envCITimeout > 0 && (ciTimeout == 0 || envCITimeout < ciTimeout) {
			ciTimeout = envCITimeout
		}
		if time.Since(prState.PostMergeCIStartedAt) > ciTimeout {
			waited := time.Since(prState.PostMergeCIStartedAt)
			c.log.Warn("post-merge CI timeout", "pr", prState.PRNumber, "waited", waited)

			// GH-5238: mirror handleWaitingCI's GH-5236 breaker feed — a
			// post-merge CI wait that times out (checks stuck pending, or a
			// SHA that never produced one despite this repo's history — the
			// same shape checkAutoDiscoveredRuns/HasAnyCIConfigured now hold
			// rather than resolve, per the GH-5238 fix above) is platform
			// evidence exactly like its pre-merge counterpart. Before this,
			// the post-merge rung never called Observe/ObserveTimeout at
			// all, despite gating tagging/releasing/deploy rather than mere
			// merging — and there is no revert path anywhere in this
			// package, so a false confirmation here is strictly worse than
			// one before merge.
			corroborated := false
			if c.platformBreaker != nil && !c.platformBreaker.IsOpen() {
				// Same gating as handleWaitingCI: only pay the
				// githubstatus.com round-trip when the breaker is wired up
				// and not already open.
				corroborated = ProbeGitHubStatus(c.log) == PlatformProbeCorroborating
			}
			platformBreakerResult := c.platformBreaker.ObserveTimeout(prState.PRNumber, c.repoKey(), corroborated)
			c.metrics.SetPlatformBreakerOpen(platformBreakerResult.Open)
			c.alertPlatformBreakerTransition(platformBreakerResult)

			if platformBreakerResult.Open {
				// Hold rather than confirm: while the breaker is open, a
				// post-merge timeout must not re-queue the scope release,
				// mark it failed/parked, or spawn a fix issue — none of
				// that machinery has any evidence to act on during a
				// platform outage. redriveBreakerHeldPRLocked re-enters this
				// PR at StagePostMergeCI with a fresh timer once the breaker
				// closes (mirrors ReDriveBreakerHeldPRs' pre-merge revival).
				c.metrics.RecordPlatformBreakerTrip()
				c.log.Warn("platform-outage breaker open — holding post-merge PR instead of confirming CI timeout",
					"pr", prState.PRNumber, "waited", waited)
				prState.BreakerHoldActive = true
				prState.Stage = StageFailed
				return nil
			}

			if prState.ScopeKey != "" {
				// GH-3990: re-queue the scope for a fresh carrier attempt instead of
				// leaving this one wedged at StageFailed forever — drain it now so the
				// anchor PR slot frees for the retry.
				c.handleScopeReleaseFailure(ctx, prState, fmt.Sprintf("post-merge CI timeout after %v", ciTimeout), true)
				c.removePR(prState.PRNumber)
				return nil
			}
			prState.Stage = StageFailed
			prState.Error = fmt.Sprintf("post-merge CI timeout after %v", ciTimeout)
			return nil
		}

		var err error
		status, err = c.ciMonitor.CheckCI(ctx, mainSHA)
		if err != nil {
			// Transient API error — log and retry next tick without failing the PR.
			c.log.Warn("post-merge CI status check failed", "pr", prState.PRNumber, "sha", ShortSHA(mainSHA), "error", err)
			return nil
		}
	}

	prState.CIStatus = status
	prState.LastChecked = time.Now()

	switch status {
	case CISuccess:
		c.log.Info("post-merge CI passed", "pr", prState.PRNumber, "sha", ShortSHA(mainSHA))
		if prState.ScopeKey != "" {
			// GH-3990: this is the scope carrier itself — the hold decision
			// already happened when the scope was enqueued; proceed straight to
			// releasing rather than re-consulting releaseActionFor/heldByScope.
			prState.Stage = StageReleasing
			return nil
		}
		if c.releaseConfigured() {
			action, scopeKey, scopeTitle := c.releaseActionFor(ctx, prState.IssueNumber)
			if action == releaseActionRelease {
				prState.Stage = StageReleasing
				return nil
			}
			c.log.Info("holding merged PR for scope release",
				"pr", prState.PRNumber, "scope", scopeKey, "scope_title", scopeTitle,
			)
		}
		c.removePR(prState.PRNumber)

	case CIFailure:
		c.log.Warn("post-merge CI failed", "pr", prState.PRNumber, "sha", ShortSHA(mainSHA))
		failedChecks, _ := c.ciMonitor.GetFailedChecks(ctx, mainSHA)
		// GH-1567: Fetch CI error logs for post-merge failures too.
		// GH-4460: failing-step-tail excerpts, see the matching comment above.
		ciLogs := c.ciMonitor.GetFailedCheckExcerpts(ctx, mainSHA)

		// TASK-459 Phase 2: classify per-check evidence and construct a
		// Verdict the same way handleCIFailed's pre-merge path does. Before
		// this, the post-merge rung spawned a fix issue for ANY post-merge
		// CIFailure with no classification at all — the same evidence-blind
		// shape GH-4779 fixed pre-merge (family 3 of the irreversible-action
		// inventory).
		postMergePerCheckLogs := c.ciMonitor.GetFailedCheckLogsByCheck(ctx, mainSHA)
		postMergeClassification := c.classifyCIFailure(ctx, postMergePerCheckLogs)
		postMergeClass := postMergeClassification.Class
		postMergeVerdict := postMergeClassification.Verdict

		iteration := 0
		skipSpawn := false

		// GH-4813: intercept an evidenced infra-class post-merge failure
		// before any destructive rung below — the post-merge path had no
		// analog of maybeRetryInfraFailure, so an infra-classified failure
		// on the post-merge SHA (e.g. a runner 503 in the check logs) fell
		// straight through to CreateFailureIssue further down: a junk
		// code-fix issue for a failure that is GitHub's, not the repo's
		// (the #4766/#4769/#4775 incident shape, surviving on this rung
		// only). Unlike the pre-merge rung, a post-merge infra failure must
		// NEVER reach CreateFailureIssue even once its own retry budget is
		// exhausted — escalateAndHold instead (skipSpawn=true, falling
		// through to the same ScopeKey/StageFailed handling the zero-
		// evidence hold below uses), so a human sees it without burning an
		// executor dispatch on a failure with nothing to fix.
		if postMergeClass.IsInfra() {
			if postMergeClass == FailureClassInfraBilling {
				c.alertBillingRefusalOnce(postMergePerCheckLogs)
			}
			if c.maybeRetryPostMergeInfraFailure(ctx, prState, postMergePerCheckLogs, mainSHA) {
				// A rerun was issued — stay at StagePostMergeCI and re-poll
				// CheckCI next tick, mirroring maybeRetryInfraFailure's
				// pre-merge return-nil-immediately contract.
				return nil
			}
			comment := fmt.Sprintf("Post-merge CI reported failure classified as a CI infrastructure outage (not a code failure), but it could not be auto-retried — holding this PR for manual review instead of spawning a fix issue. %s",
				ciFailedChecksSummary(failedChecks))
			c.escalateAndHold(ctx, prState, "post-merge CI failure classified infra", []string{labelNeedsHuman}, comment, false)
			skipSpawn = true
		}

		// GH-4312: port the pre-merge cascade/size guards (~:1502-1593) to the
		// post-merge path. Post-merge failures normally start a new lineage
		// (iteration 1), but when prState.IssueNumber is itself a spawned fix
		// issue carrying a higher counter in its body, the depth cap must still
		// apply; an oversized merged PR must not spawn yet another fix either way.
		if !skipSpawn && prState.IssueNumber > 0 && c.config.MaxCIFixIterations > 0 {
			issue, err := c.ghClient.GetIssue(ctx, c.owner, c.repo, prState.IssueNumber)
			if err != nil {
				c.log.Warn("failed to fetch issue for post-merge iteration check", "issue", prState.IssueNumber, "error", err)
				// Continue with iteration=0 (safe: won't block on transient error)
			} else {
				iteration = parseAutopilotIteration(issue.Body)
			}
			if iteration >= c.config.MaxCIFixIterations {
				c.log.Warn("CI fix iteration limit reached, stopping post-merge cascade",
					"pr", prState.PRNumber,
					"issue", prState.IssueNumber,
					"iteration", iteration,
					"max", c.config.MaxCIFixIterations,
				)
				skipSpawn = true
			}
		}
		if !skipSpawn && c.config.MaxCIFixPRSize > 0 {
			files, err := c.ghClient.ListPullRequestFiles(ctx, c.owner, c.repo, prState.PRNumber)
			if err != nil {
				c.log.Warn("post-merge CI fix size guard: ListPullRequestFiles failed, skipping guard (fail-open)",
					"pr", prState.PRNumber, "error", err)
			} else {
				production, bookkeeping, test := productionAdditions(files)
				if production > c.config.MaxCIFixPRSize {
					c.log.Warn("post-merge CI fix size guard fired — refusing to spawn fix issue",
						"pr", prState.PRNumber, "production_additions", production, "test_additions", test,
						"bookkeeping_additions", bookkeeping, "limit", c.config.MaxCIFixPRSize)
					skipSpawn = true
				}
			}
		}

		// TASK-459 Phase 2 (GH-4779 parity for the post-merge rung): zero
		// gathered evidence must never authorize CreateFailureIssue here
		// either — route to escalateAndHold instead, same as the pre-merge
		// invariant, rather than spawning a fix issue nothing was actually
		// classified against.
		if !skipSpawn && !postMergeVerdict.AuthorizesDestructive() {
			c.log.Warn("post-merge CI failure with zero gathered evidence, holding instead of spawning fix issue",
				"pr", prState.PRNumber, "sha", ShortSHA(mainSHA))
			comment := fmt.Sprintf("Post-merge CI reported failure, but no evidence could be gathered from any check run to classify it — holding this PR for manual review instead of spawning a fix issue blind. %s",
				ciFailedChecksSummary(failedChecks))
			c.escalateAndHold(ctx, prState, "post-merge CI failure with zero gathered evidence", []string{labelNeedsHuman}, comment, false)
			skipSpawn = true
		}

		// GH-6125: a code-class red on a freshly merged commit is re-run once
		// before a fix issue is filed — a GitHub-side rejection (e.g. a
		// commit_refs failure) classifies as code but clears on a re-run. The
		// issue is filed only when the run is red again on the same SHA.
		if !skipSpawn && c.maybeRetryPostMergeCodeFailure(ctx, prState, postMergePerCheckLogs, mainSHA) {
			return nil
		}

		if !skipSpawn {
			// GH-4826/GH-5351: route through the shared spawnFailureIssue seam
			// rather than calling feedbackLoop.CreateFailureIssue directly —
			// this keeps origin-scope recording (RecordOriginScope, consumed
			// later by verifyFixPRDeliversSourceScope) consistent across both
			// rungs instead of only the pre-merge one remembering to do it.
			issueNum, issueErr := c.spawnFailureIssue(ctx, prState, FailureCIPostMerge, failedChecks, ciLogs, iteration+1)
			if issueErr != nil {
				c.log.Error("failed to create post-merge fix issue", "error", issueErr)
			} else {
				c.log.Info("created fix issue for post-merge CI failure", "pr", prState.PRNumber, "issue", issueNum)
			}
			// GH-1964/GH-1979: Learn from post-merge CI failure patterns (self-improvement).
			// Guard: skip learning when CI logs are empty/whitespace (nothing to extract).
			if c.learningLoop != nil && strings.TrimSpace(ciLogs) != "" {
				projectPath := c.repoKey()
				if learnErr := c.learningLoop.LearnFromCIFailure(ctx, projectPath, ciLogs, failedChecks); learnErr != nil {
					c.log.Warn("Failed to learn from post-merge CI failure", slog.Any("error", learnErr))
				}
			}
		}

		if prState.ScopeKey != "" {
			// GH-3990: re-queue the scope for a fresh carrier attempt instead of
			// leaving this one wedged at StageFailed forever — drain it now so the
			// anchor PR slot frees for the retry. Re-discovery of the drained PR is
			// guarded separately by ScopeMemberPending (controller.go ScanRecentlyMergedPRs).
			c.handleScopeReleaseFailure(ctx, prState, fmt.Sprintf("post-merge CI failed at %s", ShortSHA(mainSHA)), false)
			c.removePR(prState.PRNumber)
			return nil
		}
		// GH-4312: mark StageFailed (mirrors the timeout branch above at :2587)
		// instead of removePR. removePR issues a DELETE against the state store,
		// so this merged-but-CI-failed PR — which has no release tag, since CI
		// never passed — would otherwise vanish from persisted state entirely and
		// get re-registered at StagePostMergeCI by the merged-PR release scan on
		// its very next tick, re-entering this branch and respawning a fix issue
		// forever.
		prState.Stage = StageFailed
		prState.Error = fmt.Sprintf("post-merge CI failed at %s", ShortSHA(mainSHA))

	case CIConfigMismatch:
		// GH-4646: required_checks/ci_checks.required names a check this repo's
		// CI will never post — the auth-service/studio-sdk RCA (18 release-train
		// scopes stuck or parked, one 11 days without a release). This is a
		// config error, not a code failure, so it must not spawn a CI-fix issue
		// (there is nothing in the diff to fix) or burn the full post-merge CI
		// timeout before anyone finds out — fail the carrier now with a reason
		// that names the actual mismatch.
		missing, discovered := c.requiredCheckMismatchDetail(mainSHA)
		reason := fmt.Sprintf("post-merge CI required-checks config mismatch at %s: required check(s) %v never appear among this SHA's discovered checks %v; hint: %s (GH-4646)",
			ShortSHA(mainSHA), missing, discovered, CIChecksInheritHint)
		c.log.Warn("post-merge CI required-checks config mismatch",
			"pr", prState.PRNumber, "sha", ShortSHA(mainSHA),
			"missing_required_checks", missing, "discovered_checks", discovered,
			"hint", CIChecksInheritHint)
		if prState.ScopeKey != "" {
			c.handleScopeReleaseFailure(ctx, prState, reason, false)
			c.removePR(prState.PRNumber)
			return nil
		}
		prState.Stage = StageFailed
		prState.Error = reason

	default:
		// CIPending or CIRunning — stay in StagePostMergeCI and wait for next tick.
		c.log.Debug("post-merge CI still running", "pr", prState.PRNumber, "sha", ShortSHA(mainSHA), "status", status)
	}

	return nil
}

// getMainBranchSHA returns the current SHA of the main branch.
//
// TASK-291: previously hardcoded "main" — this silently broke post-merge CI
// monitoring on repos defaulting to develop/master/trunk (releases could fire
// before main-branch CI completed). Now reads ResolvedEnv().Branch and falls
// back to literal "main" with a WARN log when no environment branch is set.
func (c *Controller) getMainBranchSHA(ctx context.Context) (string, error) {
	branchName := c.resolveMainBranchName()
	branch, err := c.ghClient.GetBranch(ctx, c.owner, c.repo, branchName)
	if err != nil {
		return "", err
	}
	return branch.SHA(), nil
}

// resolveMainBranchName returns the branch name post-merge CI should track.
// Preference order:
//  1. c.config.ResolvedEnvOrDefault().Branch — an explicitly configured per-environment branch (prod=main, stage=develop, etc.)
//  2. The project's branch_from / default_branch (WithProjectBaseBranch, GH-5695)
//  3. The environment's built-in default ("main"), then
//  4. Literal "main" with a WARN log — last-resort fallback so we never block a release on an empty branch name.
//
// The winning source is logged once at Info (GH-5695).
func (c *Controller) resolveMainBranchName() string {
	return resolveMainBranch(c.config, c.projectBaseBranch, c.log, &c.branchOnce, c.owner, c.repo)
}

// resolveMainBranch implements the shared env → project → "main" cascade for
// Controller and AutoMerger. once gates the Info log so the hot-path callers
// don't spam it.
func resolveMainBranch(cfg *Config, projectBranch string, log *slog.Logger, once *sync.Once, owner, repo string) string {
	branch, source := "main", "fallback"
	env := cfg.ResolvedEnvOrDefault()
	switch {
	case env != nil && env.Branch != "" && !env.branchIsDefault:
		branch, source = env.Branch, "environment"
	case projectBranch != "":
		branch, source = projectBranch, "project"
	case env != nil && env.Branch != "":
		branch, source = env.Branch, "environment-default"
	}
	once.Do(func() {
		if source == "fallback" {
			log.Warn("resolveMainBranchName: no environment or project branch configured, falling back to literal \"main\" — set environments.<env>.branch or the project's default_branch/branch_from to silence this warning",
				"owner", owner,
				"repo", repo,
			)
			return
		}
		log.Info("resolveMainBranchName: resolved branch",
			"branch", branch,
			"source", source,
			"owner", owner,
			"repo", repo,
		)
	})
	return branch
}

// resolveRelease is a package-level helper used during construction (before Controller
// exists) and by the resolvedRelease method below. Env-scoped config wins over global.
func resolveRelease(cfg *Config) *ReleaseConfig {
	if env := cfg.ResolvedEnvOrDefault(); env != nil && env.Release != nil {
		return env.Release
	}
	return cfg.Release
}

// GlobalReleaseEnabled reports whether the resolved env/global release
// config is enabled, ignoring any per-project overlay. main.go's
// projects-loop wiring (GH-4001) uses this to decide whether a project with
// no `release:` block needs a migration WARN — that project used to inherit
// this cascade and, as of GH-4001, no longer does.
func GlobalReleaseEnabled(cfg *Config) bool {
	rel := resolveRelease(cfg)
	return rel != nil && rel.Enabled
}

// resolvedRelease returns the effective release config: per-environment config
// wins over global, then the per-project overlay (if any) is applied on top.
// Computed once in NewController and cached — see resolvedReleaseCfg. Returns
// nil if releasing is not configured at any level.
func (c *Controller) resolvedRelease() *ReleaseConfig {
	return c.resolvedReleaseCfg
}

// shouldTriggerRelease returns true if auto-release is configured for the
// per-merge cadence specifically (Trigger "on_merge"). Use releaseConfigured
// for gates that must also cover the on_scope_close/on_schedule cadences
// (which release too, just not on every merge — see releaseActionFor).
func (c *Controller) shouldTriggerRelease() bool {
	rel := c.resolvedRelease()
	return rel != nil && rel.Enabled && rel.Trigger == "on_merge"
}

// releaseConfigured returns true if auto-release is enabled at ANY trigger
// cadence (on_merge, on_scope_close, on_schedule). This gates the four
// release-decision sites (handleMerged fast path, handlePostMergeCI,
// checkExternalMergeOrClose, ScanRecentlyMergedPRs) so on_scope_close/
// on_schedule merges are still routed through releaseActionFor — and
// possibly held — instead of being silently drained like Trigger "manual"
// (GH-3989).
func (c *Controller) releaseConfigured() bool {
	rel := c.resolvedRelease()
	return rel != nil && rel.Enabled
}

// releaseAction is the outcome of releaseActionFor: whether a merged PR
// should proceed to StageReleasing now or be held for a later scope/schedule
// release.
type releaseAction int

const (
	// releaseActionRelease proceeds to StageReleasing immediately.
	releaseActionRelease releaseAction = iota
	// releaseActionHold drains the PR without releasing; the merge is fully
	// reconstructable from GitHub once the scope/schedule fires (GH-3989 Issue B/F).
	releaseActionHold
)

// releaseActionFor decides, for a merged PR linked to issueNumber (0 if
// none/standalone), whether to release now or hold — based on the effective
// release Trigger. Callers must have already confirmed releaseConfigured().
//
//   - Trigger "on_schedule" holds every merge unconditionally (no scheduler
//     ships in this issue — the hold is inert-but-safe until Issue F lands).
//   - Trigger "on_scope_close" holds only merges whose issue is a scope
//     member per heldByScope; standalone merges release per-merge as today.
//   - Any other trigger ("on_merge") releases immediately.
func (c *Controller) releaseActionFor(ctx context.Context, issueNumber int) (action releaseAction, scopeKey, scopeTitle string) {
	rel := c.resolvedRelease()
	switch {
	case rel.ScheduleReleaseEnabled():
		return releaseActionHold, "schedule", ""
	case rel.ScopeReleaseEnabled():
		if key, title, held := c.heldByScope(ctx, issueNumber); held {
			return releaseActionHold, key, title
		}
		return releaseActionRelease, "", ""
	default:
		return releaseActionRelease, "", ""
	}
}

// tagCoveringCommit returns the name of an existing release tag that already
// covers sha, or "" if none does. A tag "covers" sha when sha is the tag's
// commit (exact match) OR sha is an ancestor of the tag's commit — i.e. the
// commit was already shipped inside a later release. This is a superset of
// GetTagForSHA's exact-match dedup and guards handleReleasing against cutting a
// redundant, lower-content release for already-released work.
//
// The ancestor probe uses the compare API (base=sha, head=tag): "ahead" means
// the tag contains sha plus more commits, "identical" means same commit —
// either way sha is covered. Any lookup error is propagated so the caller
// retries on the next poll rather than tagging on uncertain state (TASK-316).
func (c *Controller) tagCoveringCommit(ctx context.Context, owner, repo, sha string) (string, error) {
	// 10 most recent tags: a redundant release only happens when sha is an
	// ancestor of a recent tag (the current release line), so a bounded list
	// keeps the compare-call fan-out small.
	tags, err := c.ghClient.ListTags(ctx, owner, repo, 10)
	if err != nil {
		return "", err
	}
	for _, tag := range tags {
		if tag.Commit.SHA == sha {
			return tag.Name, nil
		}
		status, err := c.ghClient.CompareStatus(ctx, owner, repo, sha, tag.Commit.SHA)
		if err != nil {
			return "", err
		}
		if status == "ahead" || status == "identical" {
			return tag.Name, nil
		}
	}
	return "", nil
}

// handleReleasing creates a release after successful merge and CI.
func (c *Controller) handleReleasing(ctx context.Context, prState *PRState) error {
	if c.releaser == nil {
		c.log.Warn("releaser not configured, skipping release", "pr", prState.PRNumber)
		c.removePR(prState.PRNumber)
		return nil
	}

	// Track attempt count for retry cap. Drain paths (tag already exists) never
	// reach the cap — only persistent error loops do.
	prState.ReleasingAttempts++
	if prState.ReleasingFirstAt.IsZero() {
		prState.ReleasingFirstAt = time.Now()
	}

	rel := c.resolvedRelease()

	// GH-4146: HeadSHA is the pre-merge branch head; once handlePostMergeCI
	// (or the require_ci external-merge path) has validated the post-squash-
	// merge main commit, PostMergeSHA is authoritative and must replace the
	// stale branch head before any of the logic below (or the reachability
	// guard) reads prState.HeadSHA. Guarded on non-empty because the
	// SkipPostMergeCI fast path never sets PostMergeSHA, and there the
	// branch-head HeadSHA is still the correct value to check. This used to
	// be scope-carrier-only (GH-3990); a plain squash-merged PR's branch head
	// is structurally never an ancestor of main, so without this the
	// reachability guard always sees "diverged" and every release loops
	// releasing -> failed forever.
	isScope := prState.ScopeKey != ""
	if prState.PostMergeSHA != "" {
		prState.HeadSHA = prState.PostMergeSHA
	}
	if isScope && len(prState.ScopeMemberPRs) == 0 {
		// Restart path: autopilot_pr_state persists ScopeKey but not the
		// in-memory-only ScopeMemberPRs/ScopeTitle fields.
		c.hydrateScopeMembers(prState)
	}

	// Resolve the actual repo owner/name from the PR URL.
	// Cross-repo PRs (e.g. auth-service) have a PRURL pointing to a different repo
	// than c.owner/c.repo (the pilot repo). All release API calls must target the
	// correct repo to avoid stuck-forever releasing state.
	owner, repo := prState.RepoOwnerAndName(c.owner, c.repo)

	if !isScope {
		// Race condition guard: Check if this commit is already covered by a tag.
		// When multiple PRs merge rapidly, each triggers handleReleasing but only
		// the first should create a tag. Subsequent PRs see their commit is already
		// covered (by an earlier release) and skip. "Covered" means either the
		// commit is tagged exactly, OR it is an ANCESTOR of an existing release
		// tag's commit — e.g. it was already shipped inside a later squash-merge or
		// a manual tag on a descendant commit. Without the ancestor check we cut a
		// redundant, lower-content release for already-shipped work (the spurious
		// v2.178.0 incident: #3494's commit was an ancestor of v2.177.0).
		//
		// GH-3990: skipped for a scope carrier — an interleaved standalone release
		// landing on the same commit range would otherwise falsely drain the scope
		// before its own tag is cut. The autopilot_scope_release row is the dedup
		// for scope releases (ClaimScopeRelease's single-winner claim).
		existingTag, err := c.tagCoveringCommit(ctx, owner, repo, prState.HeadSHA)
		if err != nil {
			// Transient lookup failure: do NOT fall through to CreateTagForRepo. If a
			// tag already exists but we couldn't see it, the create call fails with
			// "Reference already exists", returns an error, and the PR stays in
			// StageReleasing forever (re-tried every poll). Return the error so this
			// PR is retried cleanly on the next poll once the lookup recovers. (TASK-316)
			return c.checkReleasingRetryOrEscalate(ctx, prState,
				fmt.Errorf("failed to check existing tags for PR #%d: %w", prState.PRNumber, err))
		}
		if existingTag != "" {
			// GH-3926: publish mode "api" idempotence — if a prior pass created
			// this tag (or the tag it's an ancestor of) but a transient failure
			// meant the GitHub Release was never published, publish it now instead
			// of silently draining the PR with no release ever created.
			c.ensureReleasePublished(ctx, rel, owner, repo, existingTag, prState)
			c.log.Info("commit already covered by existing tag, skipping release",
				"pr", prState.PRNumber,
				"sha", ShortSHA(prState.HeadSHA),
				"tag", existingTag,
			)
			c.removePR(prState.PRNumber)
			return nil
		}

		// Published-release guard: tagCoveringCommit uses a bounded window of 10 tags.
		// This exhaustive lookup (paginates all tags) catches the case where the SHA
		// was tagged more than 10 releases ago and treats it as already released.
		exactTag, err := c.ghClient.GetTagForSHA(ctx, owner, repo, prState.HeadSHA)
		if err != nil {
			return c.checkReleasingRetryOrEscalate(ctx, prState,
				fmt.Errorf("failed to check published release for PR #%d: %w", prState.PRNumber, err))
		}
		if exactTag != "" {
			// GH-3926: same idempotence as the existingTag drain above.
			c.ensureReleasePublished(ctx, rel, owner, repo, exactTag, prState)
			c.log.Info("commit already tagged (exact match in full tag history) — treating as released",
				"pr", prState.PRNumber,
				"sha", ShortSHA(prState.HeadSHA),
				"tag", exactTag,
			)
			c.removePR(prState.PRNumber)
			return nil
		}
	}

	// Reachability guard: refuse to tag a commit that is not reachable from the
	// default branch. A diverged SHA (e.g. from a force-push or a PR merged to a
	// non-main branch) can never be released from main; failing immediately avoids
	// unbounded retries on a permanently unreleasable commit. Kept for scope
	// carriers too.
	if reachErr := c.guardReleaseSHAReachable(ctx, owner, repo, prState); reachErr != nil {
		c.escalateReleasingFailed(ctx, prState, reachErr.Error())
		return nil
	}

	// Get current version from the target repo. GH-4953: baseline is the max
	// semver across ALL git tags, compared against the latest GitHub Release —
	// not the Release alone, which can be stale relative to a tag pushed
	// without a covering Release (sdk PR#120: v0.34.2 shipped over an existing
	// v0.35.0 tag). versionSource records which one won, for the release
	// decision log below.
	currentVersion, versionSource, err := c.releaser.GetCurrentVersionWithSource(ctx, owner, repo)
	if err != nil {
		c.log.Warn("failed to get current version, defaulting to 0.0.0", "error", err)
		currentVersion = SemVer{}
		versionSource = "error, defaulted to 0.0.0"
	}

	// Get commits for bump detection: a "train:" scope carrier is defined as
	// "everything since the last tag" (CompareCommits, not a member-PR union
	// — GH-3993); any other scope carrier (epic:/label:) unions every member
	// PR's own commits; a regular release reads just its own PR's commits.
	var commits []*github.Commit
	switch {
	case isScope && strings.HasPrefix(prState.ScopeKey, "train:"):
		commits, err = c.trainReleaseCommits(ctx, owner, repo, prState, currentVersion, rel)
		if err != nil {
			return c.checkReleasingRetryOrEscalate(ctx, prState,
				fmt.Errorf("failed to get train release commits for %s: %w", prState.ScopeKey, err))
		}
	case isScope:
		commits, err = c.scopeReleaseCommits(ctx, owner, repo, prState, currentVersion, rel)
		if err != nil {
			return c.checkReleasingRetryOrEscalate(ctx, prState,
				fmt.Errorf("failed to get scope release commits for %s: %w", prState.ScopeKey, err))
		}
	default:
		commits, err = c.ghClient.GetPRCommits(ctx, owner, repo, prState.PRNumber)
		if err != nil {
			return c.checkReleasingRetryOrEscalate(ctx, prState,
				fmt.Errorf("failed to get PR commits: %w", err))
		}
	}

	// Detect bump type from commits
	bumpType := DetectBumpType(commits)
	prState.ReleaseBumpType = bumpType

	if !c.releaser.ShouldRelease(bumpType) {
		c.log.Info("no release needed", "pr", prState.PRNumber, "bump", bumpType)
		if isScope {
			// GH-3990: a no-op scope (no releasable commits across any member)
			// must never retry — record it done with an empty tag.
			c.markScopeReleaseDone(prState, "")
		}
		c.removePR(prState.PRNumber)
		return nil
	}

	// Calculate new version
	newVersion := currentVersion.Bump(bumpType)
	prState.ReleaseVersion = newVersion.String(rel.TagPrefix)

	c.log.Info("creating release",
		"pr", prState.PRNumber,
		"current", currentVersion.String(rel.TagPrefix),
		"baseline_source", versionSource,
		"new", prState.ReleaseVersion,
		"bump", bumpType,
	)

	// Create git tag in the correct repo
	tagName, err := c.releaser.CreateTagForRepo(ctx, owner, repo, prState, newVersion)
	if err != nil {
		// A duplicate-tag error means the commit is already released (e.g. a
		// racing PR tagged it, or our GetTagForSHA check raced the create).
		// Treat it as success so the PR drains from activePRs instead of
		// looping forever on a tag it can never re-create. (TASK-316)
		if isDuplicateTagError(err) {
			// GH-3926: the tag we attempted to create is prState.ReleaseVersion —
			// same idempotence as the existingTag/exactTag drains above, so a
			// prior CreateReleaseForRepo failure on this exact tag still gets
			// the release published before draining.
			c.ensureReleasePublished(ctx, rel, owner, repo, prState.ReleaseVersion, prState)
			c.log.Info("tag already exists at HEAD SHA — treating as released",
				"pr", prState.PRNumber,
				"sha", ShortSHA(prState.HeadSHA),
			)
			if isScope {
				c.markScopeReleaseDone(prState, prState.ReleaseVersion)
			}
			c.removePR(prState.PRNumber)
			return nil
		}
		return c.checkReleasingRetryOrEscalate(ctx, prState,
			fmt.Errorf("failed to create tag: %w", err))
	}

	releaseURL := fmt.Sprintf("https://github.com/%s/%s/releases/tag/%s", owner, repo, tagName)

	// GH-3992: a scope carrier's deterministic notes (headline, grouped
	// Features/Fixes/Other with exact per-member "(#PR, GH-Issue)"
	// attribution, breaking changes, compare footer) are computed once here
	// and reused both as the "api"-mode release body below and as the
	// "workflow"-mode enrichment addition in afterTagCreated — one GitHub
	// round trip per member PR regardless of publish mode.
	var scopeNotesBody string
	if isScope {
		// GH-5541: buildScopeMembers costs two serial GitHub calls per member
		// PR, and this runs synchronously inside the tick — a large train with
		// the client's retry/backoff could hold the whole PR loop for an hour.
		// The notes are best-effort (see buildScopeMembers), so cap the time
		// spent on them and ship with whatever attribution was gathered.
		notesCtx, cancelNotes := context.WithTimeout(ctx, scopeNotesBudget)
		defer cancelNotes()
		scopeNotesBody = BuildScopeReleaseNotes(ScopeNotesInput{
			Owner:      owner,
			Repo:       repo,
			ScopeKey:   prState.ScopeKey,
			ScopeTitle: prState.ScopeTitle,
			Members:    c.buildScopeMembers(notesCtx, owner, repo, prState.ScopeMemberPRs),
			LastTag:    currentVersion.String(rel.TagPrefix),
			NewTag:     tagName,
		})
	}

	// GH-3926: branch on the resolved publish mode. "workflow" (default)
	// preserves the original behavior byte-for-byte — Pilot only tags, the
	// repo's own tag-triggered CI (e.g. GoReleaser) publishes the release.
	switch rel.PublishMode() {
	case ReleasePublishAPI:
		body := ""
		switch {
		case isScope:
			// GH-3992: the scope notes ARE the body — no separate
			// GenerateChangelog call, since it only ever attributes every
			// entry to the single anchor PR (prState.PRNumber), not each
			// member. The async enrichReleaseNotes below still prepends the
			// LLM "What's New" on top when generate_summary is on.
			body = scopeNotesBody
		case rel.GenerateChangelog:
			body = GenerateChangelog(commits, prState.PRNumber)
		}
		release, relErr := c.releaser.CreateReleaseForRepo(ctx, owner, repo, tagName, body)
		switch {
		case relErr == nil:
			releaseURL = release.HTMLURL
			c.log.Info("tag created — published GitHub Release via API",
				"pr", prState.PRNumber,
				"version", prState.ReleaseVersion,
				"tag", tagName,
				"release_url", releaseURL,
			)
		case isDuplicateReleaseError(relErr):
			c.log.Info("tag created — GitHub Release already exists for tag, treating as published",
				"pr", prState.PRNumber,
				"tag", tagName,
			)
		default:
			// The tag already landed — only the release publish failed. Retry
			// (or escalate at the cap) WITHOUT re-creating the tag: the next
			// pass hits the existingTag/exactTag drain above, which retries
			// CreateReleaseForRepo via ensureReleasePublished.
			return c.checkReleasingRetryOrEscalate(ctx, prState,
				fmt.Errorf("failed to publish GitHub Release for tag %s: %w", tagName, relErr))
		}
	case ReleasePublishTagOnly:
		c.log.Info("tag created (tag_only mode — no GitHub Release will be published)",
			"pr", prState.PRNumber,
			"version", prState.ReleaseVersion,
			"tag", tagName,
		)
	default:
		c.log.Info("tag created — waiting for release workflow to publish GitHub Release",
			"pr", prState.PRNumber,
			"version", prState.ReleaseVersion,
			"tag", tagName,
		)
	}

	// Enrichment + post-tag release verification (GH-3927), unified into a
	// single goroutine so "workflow" mode polls for the release exactly once
	// (afterTagCreated does not launch anything for "tag_only"). scopeNotesBody
	// is "" for a non-scope release — afterTagCreated's "api" branch ignores
	// it (already folded into the body above); its "workflow" branch uses it
	// to compose the scope-aware enrichment (GH-3992).
	c.afterTagCreated(owner, repo, tagName, prState.PRNumber, prState.IssueNumber, commits, rel, scopeNotesBody)

	// Send notification
	if rel.NotifyOnRelease && c.notifier != nil {
		if n, ok := c.notifier.(ReleaseNotifier); ok {
			if err := n.NotifyReleased(ctx, prState, releaseURL); err != nil {
				c.log.Warn("failed to send release notification", "error", err)
			}
		}
	}

	// GH-3847: unlike ci_passed/ci_failed/awaiting_approval/merged/failed, a
	// successful release never changes prState.Stage (it stays StageReleasing
	// until removePR below), so it can't be caught by ProcessPR's stage-diff
	// hook — record it explicitly here instead.
	c.recordExecutionEvent(prState, StageReleasing, memory.StageReleased,
		fmt.Sprintf("pr #%d: released %s (tag %s)", prState.PRNumber, prState.ReleaseVersion, tagName))

	if isScope {
		c.markScopeReleaseDone(prState, tagName)
	}
	c.removePR(prState.PRNumber)
	return nil
}

// isDuplicateTagError reports whether err indicates the git tag already exists.
// GitHub returns HTTP 422 with body {"message":"Reference already exists"} when
// POSTing /git/refs for a ref that is already present. The predicate is kept
// deliberately narrow — it matches the "already exists" signal, not generic 422s
// (e.g. validation failures), so we never swallow a real release failure. (TASK-316)
func isDuplicateTagError(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "already exists")
}

// ensureReleasePublished makes handleReleasing's "commit already tagged"
// drain paths idempotent under publish mode "api": if a prior pass tagged this
// commit but then failed to publish the GitHub Release (transient API error,
// process restart, ...), the retry poll finds the tag via
// tagCoveringCommit/GetTagForSHA/isDuplicateTagError and would otherwise drain
// the PR having never published a release. No-op for "workflow"/"tag_only" —
// neither mode expects Pilot to have created a release. Best-effort: logs and
// returns on failure rather than blocking the drain, since the tag is the
// source of truth for "released" and a human can always publish manually.
// GH-3926.
func (c *Controller) ensureReleasePublished(ctx context.Context, rel *ReleaseConfig, owner, repo, tagName string, prState *PRState) {
	if rel == nil || rel.PublishMode() != ReleasePublishAPI {
		return
	}
	existing, err := c.ghClient.GetReleaseByTag(ctx, owner, repo, tagName)
	if err != nil {
		c.log.Warn("ensureReleasePublished: failed to check for existing release, skipping",
			"tag", tagName, "error", err)
		return
	}
	if existing != nil {
		return
	}

	body := ""
	if rel.GenerateChangelog {
		if commits, cErr := c.ghClient.GetPRCommits(ctx, owner, repo, prState.PRNumber); cErr == nil {
			body = GenerateChangelog(commits, prState.PRNumber)
		}
	}
	release, err := c.releaser.CreateReleaseForRepo(ctx, owner, repo, tagName, body)
	if err != nil {
		if isDuplicateReleaseError(err) {
			c.log.Info("ensureReleasePublished: release already exists for tag (idempotent retry)", "tag", tagName)
			return
		}
		c.log.Warn("ensureReleasePublished: failed to publish release for already-tagged commit",
			"tag", tagName, "error", err)
		return
	}
	c.log.Info("ensureReleasePublished: published GitHub Release for already-tagged commit",
		"tag", tagName, "release_url", release.HTMLURL)
}

// checkReleasingRetryOrEscalate returns nil (transitioning prState to StageFailed) when
// ReleasingAttempts has reached MaxReleasingAttempts; otherwise returns err so the caller
// retries on the next poll.
func (c *Controller) checkReleasingRetryOrEscalate(ctx context.Context, prState *PRState, err error) error {
	// GH-5547: a stage-deadline expiry must never escalate — the escalation
	// comment would be posted on the already-dead ctx and fail, leaving the PR
	// in StageFailed with no explanation. ProcessPR rolls the attempt back.
	if isStageCtxError(ctx, err) {
		return err
	}
	if prState.ReleasingAttempts >= c.config.MaxReleasingAttempts {
		msg := fmt.Sprintf("release failed after %d/%d attempts: %v — manual intervention required",
			prState.ReleasingAttempts, c.config.MaxReleasingAttempts, err)
		c.escalateReleasingFailed(ctx, prState, msg)
		return nil
	}
	return err
}

// escalateReleasingFailed transitions a PR to StageFailed, posts a GitHub comment on the
// linked issue, and records metrics. Used for both the retry cap and the reachability guard.
func (c *Controller) escalateReleasingFailed(ctx context.Context, prState *PRState, reason string) {
	c.log.Error("handleReleasing: escalating to StageFailed",
		"pr", prState.PRNumber,
		"sha", ShortSHA(prState.HeadSHA),
		"attempts", prState.ReleasingAttempts,
		"reason", reason,
	)
	if prState.IssueNumber > 0 {
		comment := fmt.Sprintf(
			"⚠️ **Release escalation**: PR #%d failed to release.\n\nReason: `%v`\n\nManual intervention is required — no further automatic retries will be made.",
			prState.PRNumber, reason)
		if _, cerr := c.ghClient.AddComment(ctx, c.owner, c.repo, prState.IssueNumber, comment); cerr != nil {
			c.log.Warn("failed to post release escalation comment", "issue", prState.IssueNumber, "error", cerr)
		}
	}
	prState.Stage = StageFailed
	prState.Error = reason
	c.metrics.RecordPRFailed()
	c.metrics.RecordIssueProcessed("failed")

	// GH-3990: a scope-release carrier must not stay wedged at StageFailed —
	// flip the scope back to pending (or terminal-failed past the retry cap)
	// and drain the carrier so the anchor PR slot frees for the next attempt.
	if prState.ScopeKey != "" {
		c.handleScopeReleaseFailure(ctx, prState, reason, false)
		c.removePR(prState.PRNumber)
	}
}

// afterTagCreated runs once a release tag has been created, unifying release-note
// enrichment with post-tag release verification (GH-3927) into a single per-mode
// goroutine so "workflow" mode polls for the release exactly once:
//   - "tag_only": no release will ever appear — nothing is launched.
//   - "api": the GitHub Release already exists (Pilot just created it above) —
//     enrichment-only, no polling needed.
//   - "workflow": polls waitForReleaseByTag for up to rel.VerifyTimeout. On
//     success, enriches like "api". On timeout, fires a release_missing alert
//     (unless VerifyRelease was explicitly disabled) via fireReleaseMissingAlert.
//
// Uses context.Background()+timeout inside the goroutine (not the ctx
// handleReleasing was called with) so a poll-tick cancellation cannot kill
// verification or enrichment mid-flight — mirrors the pre-existing enrichment
// goroutine this replaces.
func (c *Controller) afterTagCreated(owner, repo, tagName string, prNumber, issueNumber int, commits []*github.Commit, rel *ReleaseConfig, scopeNotes string) {
	if rel.PublishMode() == ReleasePublishTagOnly {
		return
	}

	if rel.PublishMode() == ReleasePublishAPI {
		// GH-3992: for a scope carrier, scopeNotes is already the release
		// body handleReleasing created above — enrichReleaseNotes's plain
		// prepend-only EnrichRelease is unchanged and correct here too.
		logging.SafeGo("autopilot-controller", func() {
			c.enrichReleaseNotes(owner, repo, tagName, commits, rel)
		})
		return
	}

	// "workflow": verify the release appears within VerifyTimeout before enriching.
	timeout := rel.VerifyTimeout
	if timeout <= 0 {
		timeout = releasePollTimeout
	}
	logging.SafeGo("autopilot-controller", func() {
		c.verifyReleaseAfterTag(context.Background(), owner, repo, tagName, prNumber, issueNumber, commits, rel, releasePollInterval, timeout, scopeNotes)
	})
}

// enrichReleaseNotes generates and attaches an LLM release summary. Best-effort:
// logs and returns on failure rather than propagating an error, since a missing
// summary should never affect release state.
func (c *Controller) enrichReleaseNotes(owner, repo, tagName string, commits []*github.Commit, rel *ReleaseConfig) {
	if c.releaseSummary == nil || !rel.GenerateSummary {
		return
	}
	enrichCtx, cancel := context.WithTimeout(context.Background(), releasePollTimeout+releaseSummaryTimeout)
	defer cancel()
	if err := c.releaseSummary.EnrichRelease(enrichCtx, owner, repo, tagName, commits); err != nil {
		c.log.Warn("failed to enrich release notes", "tag", tagName, "error", err)
	}
}

// enrichScopeReleaseNotes is enrichReleaseNotes' scope-carrier counterpart for
// "workflow" publish mode: GoReleaser owns the release GitHub just published,
// so the final body must compose LLM "## What's New" + the deterministic
// scopeNotes + GoReleaser's original body, instead of enrichReleaseNotes'
// prepend-only composition. Unlike enrichReleaseNotes, this does NOT
// early-return when GenerateSummary is off or c.releaseSummary is nil — the
// deterministic scope notes must ship regardless of whether the LLM step ran
// (GH-3992 edge cases: `generate_summary: false` and no ANTHROPIC_API_KEY
// both still get scope notes, just without the "What's New" section).
// Best-effort like enrichReleaseNotes: logs and returns on failure.
func (c *Controller) enrichScopeReleaseNotes(owner, repo, tagName string, commits []*github.Commit, rel *ReleaseConfig, scopeNotes string) {
	enrichCtx, cancel := context.WithTimeout(context.Background(), releasePollTimeout+releaseSummaryTimeout)
	defer cancel()

	release, err := waitForReleaseByTag(enrichCtx, c.ghClient, c.log, owner, repo, tagName, releasePollInterval, releasePollTimeout)
	if err != nil {
		c.log.Warn("failed to enrich scope release notes: release never appeared", "tag", tagName, "error", err)
		return
	}

	var summary string
	if rel.GenerateSummary && c.releaseSummary != nil {
		if s, sErr := c.releaseSummary.generateSummary(enrichCtx, tagName, commits); sErr != nil {
			c.log.Warn("scope release: LLM summary generation failed, shipping without What's New", "tag", tagName, "error", sErr)
		} else {
			summary = s
		}
	}

	body := scopeNotes
	if summary != "" {
		body = summary + "\n\n" + scopeNotes
	}
	body += "\n\n" + release.Body

	if _, err := c.ghClient.UpdateRelease(enrichCtx, owner, repo, release.ID, &github.ReleaseInput{Body: body}); err != nil {
		c.log.Warn("failed to update scope release body", "tag", tagName, "error", err)
		return
	}
	c.log.Info("scope release enriched with notes", "tag", tagName)
}

// verifyReleaseAfterTag is the synchronous body of afterTagCreated's "workflow"
// verification goroutine, factored out (interval/timeout as params) so tests can
// call it directly with short values instead of racing a background goroutine
// against the real releasePollInterval/VerifyTimeout. On success it enriches like
// "api" mode; on timeout it fires a release_missing alert unless VerifyRelease
// was explicitly disabled. GH-3927.
func (c *Controller) verifyReleaseAfterTag(ctx context.Context, owner, repo, tagName string, prNumber, issueNumber int, commits []*github.Commit, rel *ReleaseConfig, interval, timeout time.Duration, scopeNotes string) {
	verifyCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if _, err := waitForReleaseByTag(verifyCtx, c.ghClient, c.log, owner, repo, tagName, interval, timeout); err != nil {
		if rel.VerifyReleaseEnabled() {
			c.fireReleaseMissingAlert(owner, repo, tagName, prNumber, issueNumber, timeout)
		}
		return
	}
	if scopeNotes != "" {
		c.enrichScopeReleaseNotes(owner, repo, tagName, commits, rel, scopeNotes)
		return
	}
	c.enrichReleaseNotes(owner, repo, tagName, commits, rel)
}

// fireReleaseMissingAlert fires a release_missing alert (GH-3927) for a tag whose
// GitHub Release never appeared within the verification window, and comments on
// the source issue (in c.owner/c.repo, mirroring escalateReleasingFailed) when
// known. Deduplicated per "owner/repo@tag" via alertedMissingReleases: the alerts
// engine's cooldown is keyed by rule name, not by source, so without
// controller-side dedup a second break inside the same cooldown window would be
// silently swallowed. Shared by afterTagCreated and the ScanRecentlyMergedPRs
// backstop, since a hot-upgrade restart can kill the former mid-flight.
func (c *Controller) fireReleaseMissingAlert(owner, repo, tag string, prNumber, issueNumber int, timeout time.Duration) {
	key := owner + "/" + repo + "@" + tag
	c.mu.Lock()
	if c.alertedMissingReleases == nil {
		c.alertedMissingReleases = make(map[string]bool)
	}
	if c.alertedMissingReleases[key] {
		c.mu.Unlock()
		return
	}
	c.alertedMissingReleases[key] = true
	c.mu.Unlock()

	msg := fmt.Sprintf(
		"tag %s exists in %s/%s but no GitHub Release was published within %s — check the repo's release workflow (or the release is a draft)",
		tag, owner, repo, timeout,
	)
	c.log.Warn("release verification: no GitHub Release published within window",
		"owner", owner, "repo", repo, "tag", tag, "pr", prNumber, "timeout", timeout,
	)

	if c.alertsEngine == nil {
		c.log.Error("release_missing alert not delivered: SetAlertsEngine was never called", "tag", tag)
	} else {
		c.alertsEngine.ProcessEvent(alerts.Event{
			Type:      alerts.EventType("release_missing"),
			Error:     msg,
			Timestamp: time.Now(),
			Metadata: map[string]string{
				"repo": owner + "/" + repo,
				"tag":  tag,
				"pr":   strconv.Itoa(prNumber),
			},
		})
	}

	if issueNumber > 0 {
		comment := fmt.Sprintf("⚠️ **Release verification failed**: %s", msg)
		if _, cerr := c.ghClient.AddComment(context.Background(), c.owner, c.repo, issueNumber, comment); cerr != nil {
			c.log.Warn("failed to post release-missing comment", "issue", issueNumber, "error", cerr)
		}
	}
}

// guardReleaseSHAReachable verifies that prState.HeadSHA is reachable from the default
// branch of the target repo before creating a release tag. A diverged SHA (from a
// force-push or a PR merged to a non-main branch) cannot be released from main and would
// loop forever without this guard. Fails open (returns nil) on transient API errors so
// a temporary outage doesn't block a valid release.
func (c *Controller) guardReleaseSHAReachable(ctx context.Context, owner, repo string, prState *PRState) error {
	branchName := c.resolveMainBranchName()
	branch, err := c.ghClient.GetBranch(ctx, owner, repo, branchName)
	if err != nil {
		// Transient — skip the guard rather than blocking a valid release.
		c.log.Warn("reachability guard: could not fetch default branch, skipping check",
			"pr", prState.PRNumber,
			"branch", branchName,
			"error", err,
		)
		return nil
	}
	mainSHA := branch.SHA()

	// Compare base=HeadSHA, head=mainSHA:
	//   "ahead"     → mainSHA contains HeadSHA as ancestor → reachable ✓
	//   "identical" → same commit → reachable ✓
	//   "behind"    → HeadSHA has commits main doesn't → not reachable from main ✗
	//   "diverged"  → both have exclusive commits → not reachable ✗
	status, err := c.ghClient.CompareStatus(ctx, owner, repo, prState.HeadSHA, mainSHA)
	if err != nil {
		// Transient — skip the guard.
		c.log.Warn("reachability guard: CompareStatus failed, skipping check",
			"pr", prState.PRNumber,
			"sha", ShortSHA(prState.HeadSHA),
			"error", err,
		)
		return nil
	}
	if status == "ahead" || status == "identical" {
		return nil
	}
	return fmt.Errorf("SHA %s is not reachable from %s (compare status: %q) — SHA may be from a diverged or force-pushed branch",
		ShortSHA(prState.HeadSHA), branchName, status)
}

// isMergeConflict returns true if the PR has merge conflicts.
// GitHub's mergeable field is computed asynchronously, so:
//   - nil means GitHub hasn't computed it yet (not a conflict)
//   - false means conflicts exist
//   - true means no conflicts
//
// We also check mergeable_state for "dirty" which explicitly means conflicts.
func (c *Controller) isMergeConflict(pr *github.PullRequest) bool {
	// Check mergeable_state first (more specific)
	if pr.MergeableState == "dirty" {
		return true
	}
	// Fallback to mergeable bool
	if pr.Mergeable != nil && !*pr.Mergeable {
		return true
	}
	return false
}

// handleMergeConflict tries to auto-rebase the PR branch first. If that fails,
// falls back to closing the PR and returning the issue to the queue.
// GH-1796: Saves ~$8-15 per run by avoiding full re-execution for trivial conflicts.
func (c *Controller) handleMergeConflict(ctx context.Context, prState *PRState) error {
	c.log.Warn("merge conflict detected",
		"pr", prState.PRNumber,
		"issue", prState.IssueNumber,
		"branch", prState.BranchName,
	)

	// GH-4069: record exactly once per PR-conflict event. handleMergeConflict
	// is re-entered on every poll tick while the conflict persists (and from
	// multiple call sites), so guard on ConflictRecorded rather than
	// incrementing unconditionally.
	if !prState.ConflictRecorded {
		c.metrics.RecordPRConflicting()
		prState.ConflictRecorded = true
	}

	// GH-4657/TASK-437: a conflicting PR whose source issue is already closed
	// means a sibling/parent run delivered the same scope first (the
	// PR#4653/#4649 duplicate-execution race is the motivating incident) —
	// rebasing would just re-resolve a conflict against work already on
	// main. Check this BEFORE any rebase attempt so the closed-issue case
	// never reaches escalateAndHold's needs-manual-rebase/pilot-needs-human
	// ask for a rebase nobody should perform.
	if prState.IssueNumber > 0 {
		issue, err := c.ghClient.GetIssue(ctx, c.owner, c.repo, prState.IssueNumber)
		if err != nil {
			// Fail-open: an unknown issue state must never block the existing
			// rebase/escalate ladder — escalation is the safe default when
			// GitHub state can't be confirmed.
			c.log.Warn("handleMergeConflict: failed to fetch issue state, falling through to rebase ladder",
				"pr", prState.PRNumber, "issue", prState.IssueNumber, "error", err)
		} else if strings.EqualFold(issue.State, github.StateClosed) {
			c.forgetBorrowedBranchForIssue(issue.Number) // GH-5937
			return c.closeConflictSourceIssueClosed(ctx, prState, issue)
		}
	}

	// Try GitHub auto-update first (merge-from-base, not true rebase)
	err := c.ghClient.UpdatePullRequestBranch(ctx, c.owner, c.repo, prState.PRNumber)
	if err == nil {
		prState.RebaseAttempts++

		// GH-3715: A successful rebase returns the PR to StageWaitingCI without
		// consuming MergeAttempts or any other retry budget, so a PR can cycle
		// conflict -> rebase-success -> CI -> conflict indefinitely. Cap the
		// number of successful auto-rebases per PR and escalate instead of
		// rebasing again once the cap is reached.
		if prState.RebaseAttempts >= c.config.MaxRebaseAttempts {
			errMsg := fmt.Sprintf("auto-rebase oscillation: %d successful rebases without a clean merge — manual intervention required",
				prState.RebaseAttempts)
			c.log.Error("handleMergeConflict: rebase attempt cap reached — escalating to StageFailed",
				"pr", prState.PRNumber,
				"attempts", prState.RebaseAttempts,
				"max", c.config.MaxRebaseAttempts,
			)
			if prState.IssueNumber > 0 {
				comment := fmt.Sprintf(
					"⚠️ **Rebase escalation**: PR #%d has been auto-rebased %d times but keeps hitting merge conflicts.\n\nManual intervention is required — no further automatic rebases will be made.",
					prState.PRNumber, prState.RebaseAttempts)
				if _, cerr := c.ghClient.AddPRComment(ctx, c.owner, c.repo, prState.PRNumber, comment); cerr != nil {
					c.log.Warn("failed to post rebase escalation comment", "pr", prState.PRNumber, "error", cerr)
				}
			}
			prState.Stage = StageFailed
			prState.Error = errMsg
			c.flagNeedsHuman(ctx, prState)
			c.metrics.RecordPRFailed()
			c.metrics.RecordIssueProcessed("failed")
			return nil
		}

		c.log.Info("auto-rebased conflicting PR", "pr", prState.PRNumber, "attempt", prState.RebaseAttempts, "max", c.config.MaxRebaseAttempts)
		prState.Stage = StageWaitingCI // rebase triggers new CI
		prState.HeadSHA = ""           // force refresh on next tick
		// GH-4855: the rebase triggers a fresh CI run — reset the wait clock
		// so the deadline is measured from this re-entry, mirroring the
		// infra-outage rerun above (maybeRetryInfraFailure).
		prState.CIWaitStartedAt = time.Now()
		return nil
	}
	c.log.Warn("auto-rebase failed, checking for stacked-branch inherited commits", "pr", prState.PRNumber, "error", err)

	if c.attemptStackedRebase(ctx, prState) {
		return nil
	}

	c.log.Warn("attempting mechanical go.mod/go.sum resolution", "pr", prState.PRNumber)

	resolved, conflictedFiles := c.attemptMechanicalConflictResolution(ctx, prState)
	if resolved {
		return nil
	}

	// GH-4459: a conflict surface we actually determined (via the local merge
	// replay above) is NOT go.mod/go.sum-only is not something auto-rebase or
	// mechanical resolution will ever fix — closeAndReexecute would throw away
	// the in-flight PR and re-dispatch from scratch for a conflict a human
	// needs to look at. Hold it instead. Every other failure mode here (local
	// merge replay error, clean-merge-despite-API-failure, or a go.mod/go.sum
	// conflict whose mechanical resolution itself failed) still falls through
	// to closeAndReexecute unchanged — conflictedFiles is only populated for
	// the "not go.mod/go.sum-only" case.
	if len(conflictedFiles) > 0 {
		comment := fmt.Sprintf(
			"Merge conflict detected. Auto-rebase failed and the conflict surface is not limited to go.mod/go.sum — holding for manual resolution instead of closing.\n\nConflicted files:\n- %s",
			strings.Join(conflictedFiles, "\n- "),
		)
		c.escalateAndHold(ctx, prState, "auto-rebase failed", []string{labelNeedsManualRebase}, comment, false)
		return nil
	}

	comment := "Merge conflict detected. Auto-rebase failed — closing PR so the issue can be re-executed from updated main."
	return c.closeAndReexecute(ctx, prState, comment, "merge conflict with base branch")
}

// issueHasMergedPilotPR reports whether issue n was delivered by a merged PR.
// It uses the strongly-consistent head-branch lookup on the conventional
// pilot/GH-N branch (the same evidence verifyChildrenShippedForClose trusts),
// not the lagging Search API. GH-5538.
func (c *Controller) issueHasMergedPilotPR(ctx context.Context, n int) (bool, error) {
	prs, err := c.findPRsByBranch(ctx, fmt.Sprintf("pilot/GH-%d", n))
	if err != nil {
		return false, err
	}
	for _, pr := range prs {
		if pr.Merged {
			return true, nil
		}
	}
	return false, nil
}

// attemptStackedRebase is the GH-5527 rung of handleMergeConflict, tried after
// GitHub's server-side update fails and before mechanical go.mod/go.sum
// resolution. When the PR branch is a stacked epic sub-issue branch that still
// carries predecessor commits main has already squash-merged, it replays only
// the branch's own commits onto the base and force-pushes. Returns true when
// the branch was rebased and prState advanced; false in every other case
// (not stacked, replay conflicted, git error) so the existing ladder proceeds.
func (c *Controller) attemptStackedRebase(ctx context.Context, prState *PRState) bool {
	if c.projectPath == "" || prState.BranchName == "" {
		return false
	}

	res, err := rebaseStackedBranch(ctx, c.projectPath, prState.BranchName, c.resolveMainBranchName(), prState.IssueNumber, c.issueHasMergedPilotPR)
	if err != nil {
		c.log.Warn("stacked rebase failed, falling through", "pr", prState.PRNumber, "error", err)
		return false
	}
	if res == nil {
		return false
	}

	c.log.Info("stacked rebase: dropped inherited predecessor commits",
		"pr", prState.PRNumber, "inherited", res.Inherited, "replayed", res.Replayed)

	// GH-3715: share the rebase oscillation counter and cap with the other
	// conflict rungs.
	prState.RebaseAttempts++
	if prState.RebaseAttempts >= c.config.MaxRebaseAttempts {
		errMsg := fmt.Sprintf("stacked-rebase oscillation: %d successful rebases without a clean merge — manual intervention required",
			prState.RebaseAttempts)
		if prState.IssueNumber > 0 {
			comment := fmt.Sprintf(
				"⚠️ **Rebase escalation**: PR #%d has been auto-rebased %d times but keeps hitting merge conflicts.\n\nManual intervention is required — no further automatic rebases will be made.",
				prState.PRNumber, prState.RebaseAttempts)
			if _, cerr := c.ghClient.AddPRComment(ctx, c.owner, c.repo, prState.PRNumber, comment); cerr != nil {
				c.log.Warn("failed to post rebase escalation comment", "pr", prState.PRNumber, "error", cerr)
			}
		}
		prState.Stage = StageFailed
		prState.Error = errMsg
		c.flagNeedsHuman(ctx, prState)
		c.metrics.RecordPRFailed()
		c.metrics.RecordIssueProcessed("failed")
		return true
	}

	prState.Stage = StageWaitingCI // force-push triggers new CI
	prState.HeadSHA = ""           // force refresh on next tick
	prState.CIWaitStartedAt = time.Now()
	return true
}

// attemptMechanicalConflictResolution is the middle rung of handleMergeConflict
// (GH-4328), tried after GitHub's server-side auto-rebase fails and before
// falling through to closeAndReexecute. It replays the merge in a scratch
// worktree to see which files actually conflict — UpdatePullRequestBranch's
// error carries no detail — and, only when the conflict is confined to
// go.mod/go.sum, resolves it mechanically and pushes the fix to the PR
// branch.
//
// Returns (true, nil) when the conflict was resolved and prState was advanced
// (either to StageWaitingCI, or to StageFailed if this pushed RebaseAttempts
// past the same oscillation cap the auto-rebase rung uses, GH-3715).
//
// Returns (false, conflictedFiles) — a non-empty file list — only when the
// local replay determined the conflict surface and it is NOT confined to
// go.mod/go.sum: the caller (GH-4459) escalates and holds instead of falling
// through to closeAndReexecute, since this is a conflict a human needs to
// resolve, not one that will ever clear on retry.
//
// Returns (false, nil) for every other outcome — local merge replay error,
// a conflict surface we couldn't determine (clean merge despite the GitHub
// API failure), or resolveGoModSumConflict failing on a genuine go.mod/go.sum
// conflict (unresolvable hunk, `go mod tidy` failure, or post-tidy build
// failure) — leaving current behavior (fall through to closeAndReexecute)
// unchanged.
func (c *Controller) attemptMechanicalConflictResolution(ctx context.Context, prState *PRState) (bool, []string) {
	if c.projectPath == "" || prState.BranchName == "" {
		return false, nil
	}

	baseBranch := c.resolveMainBranchName()
	result, cleanup, err := attemptLocalMerge(ctx, c.projectPath, prState.BranchName, baseBranch)
	defer cleanup()
	if err != nil {
		c.log.Warn("mechanical conflict resolution: local merge replay failed", "pr", prState.PRNumber, "error", err)
		return false, nil
	}
	if !result.Conflicted() {
		// UpdatePullRequestBranch failed for a reason other than a textual
		// conflict (e.g. permissions) — don't guess at a fix, fall through.
		c.log.Warn("mechanical conflict resolution: local merge replay succeeded cleanly despite GitHub API failure", "pr", prState.PRNumber)
		return false, nil
	}
	if !isGoModSumOnlyConflict(result.ConflictedFiles) {
		c.log.Info("mechanical conflict resolution: conflict surface is not go.mod/go.sum-only, escalating for manual resolution",
			"pr", prState.PRNumber, "files", result.ConflictedFiles)
		return false, result.ConflictedFiles
	}

	if err := resolveGoModSumConflict(ctx, result.WorktreePath, prState.BranchName, result.ConflictedFiles); err != nil {
		c.log.Warn("mechanical conflict resolution: resolution failed, falling through to close-and-reexecute",
			"pr", prState.PRNumber, "error", err)
		return false, nil
	}

	// GH-3715: a mechanical resolution returns the PR to StageWaitingCI without
	// consuming MergeAttempts, same as a successful auto-rebase — share its
	// oscillation counter and cap so the two rungs can't combine to cycle
	// conflict -> resolved -> CI -> conflict indefinitely.
	prState.RebaseAttempts++
	if prState.RebaseAttempts >= c.config.MaxRebaseAttempts {
		errMsg := fmt.Sprintf("conflict-resolution oscillation: %d successful conflict resolutions without a clean merge — manual intervention required",
			prState.RebaseAttempts)
		c.log.Error("mechanical conflict resolution: rebase attempt cap reached — escalating to StageFailed",
			"pr", prState.PRNumber,
			"attempts", prState.RebaseAttempts,
			"max", c.config.MaxRebaseAttempts,
		)
		if prState.IssueNumber > 0 {
			comment := fmt.Sprintf(
				"⚠️ **Rebase escalation**: PR #%d has been auto-rebased or mechanically conflict-resolved %d times but keeps hitting merge conflicts.\n\nManual intervention is required — no further automatic resolution will be attempted.",
				prState.PRNumber, prState.RebaseAttempts)
			if _, cerr := c.ghClient.AddPRComment(ctx, c.owner, c.repo, prState.PRNumber, comment); cerr != nil {
				c.log.Warn("failed to post rebase escalation comment", "pr", prState.PRNumber, "error", cerr)
			}
		}
		prState.Stage = StageFailed
		prState.Error = errMsg
		c.flagNeedsHuman(ctx, prState)
		c.metrics.RecordPRFailed()
		c.metrics.RecordIssueProcessed("failed")
		return true, nil
	}

	c.log.Info("mechanically resolved go.mod/go.sum conflict", "pr", prState.PRNumber, "attempt", prState.RebaseAttempts, "max", c.config.MaxRebaseAttempts)
	prState.Stage = StageWaitingCI // mechanical resolution triggers new CI
	prState.HeadSHA = ""           // force refresh on next tick
	// GH-4855: the mechanical resolution triggers a fresh CI run — reset the
	// wait clock so the deadline is measured from this re-entry, mirroring
	// the auto-rebase and infra-outage-rerun re-entry sites above.
	prState.CIWaitStartedAt = time.Now()
	return true, nil
}

// detectStackedSuperset is the GH-5027 stacked-superset ancestry probe: for
// prState — a PR whose own base is already the repo's default branch (a PR
// with an explicit non-default Base.Ref is instead caught by the separate,
// cheaper GH-4872 check at handleMerging:4254, and is not re-checked here)
// — it walks every OTHER currently-open autopilot PR tracked by this
// controller and asks whether prState's head commit is a STRICT descendant
// of that PR's head: i.e. prState's branch was built on top of that PR's
// still-unmerged content rather than off the default branch directly.
//
// This is the detection primitive behind the 2026-08-20 incident GH-5027
// traces to: PR#5017 was built stacked on PR#5016's branch (same working
// tree, sequential execution, no `Depends on:` marker so no
// wait_for_merge). Autopilot merged #5017 first purely on CI/approval
// timing and squash-absorbed #5016's entire content under #5017's history;
// #5016 then went CONFLICTING against content already on main.
//
// GH-5049 (GH-5032 residual, items 1-2): candidates are additionally
// filtered by Stage via isStackBaseCandidateStage — a PR that has already
// reached StageMerged (and the post-merge bookkeeping stages that follow it,
// StagePostMergeCI/StageReleasing, while still tracked in activePRs) no
// longer holds "still-unmerged content" in the sense this function's own
// doc above describes, so it must stop counting as a stack base the instant
// it merges rather than only once handleMerged/handleReleasing finishes and
// evicts it from activePRs — the old behavior added resume latency in the
// normal case and risked a PERMANENT park if the base ever wedged tracked
// in one of those terminal-ish stages post-merge. A PR at StageFailed will
// never merge at all, so it can never legitimately be "merge that first"
// either (PR#5035 review). Filtering the candidate set here — rather than,
// say, only checking activePRs membership at resume time — is the single
// mechanism behind both the detection (park) and resume (un-park) sides of
// this check, since both read through detectStackedSuperset.
//
// Returns the other PRState prState is stacked on (nil if prState is not a
// descendant of any other open PR's head — including the normal case of no
// relationship, and the symmetric case where prState is itself the BASE of
// a stack, i.e. an ANCESTOR of another open PR's head: merging the base is
// correct and must never be blocked by this check), or a non-nil error if
// ancestry could not be determined for at least one candidate.
//
// This function is detection ONLY: it never mutates prState or any other
// PRState. Wiring the result into handleMerging's merge gate (park + label
// + comment, mirroring parkForBaseMismatch) is the parent issue's remaining
// scope (GH-5027) and is deliberately NOT done here — see that issue's
// scope fence. Per GH-5027's acceptance criteria, any future caller that
// DOES wire this in must fail OPEN on a non-nil error: this is a
// toil-reducing guard, not a correctness gate, and handleMergeConflict
// downstream already recovers a stacked PR that slips through, at the cost
// of one operator recovery cycle.
func (c *Controller) detectStackedSuperset(ctx context.Context, prState *PRState) (*PRState, error) {
	if prState == nil || prState.HeadSHA == "" {
		return nil, nil
	}
	if defaultBranch := c.resolveMainBranchName(); prState.TargetBranch != "" && prState.TargetBranch != defaultBranch {
		return nil, nil
	}

	// Collect live pointers under c.mu, then release it before touching any
	// individual prState.mu — mirrors GetActivePRs/SetApprovalDecision above
	// (TASK-324 no-deadlock invariant: never hold c.mu while taking a
	// prState.mu). The caller of detectStackedSuperset (ProcessPR) already
	// holds prState.mu for the PR being evaluated; the per-candidate
	// other.mu lock below is taken and released one at a time, exactly as
	// GetActivePRs does, and is safe to nest under the caller's prState.mu
	// because ProcessPR only ever runs one PR at a time on this controller
	// (processAllPRs's per-PR loop is sequential, not concurrent) — so no
	// second goroutine can ever hold a candidate's mu while waiting on
	// prState's.
	c.mu.RLock()
	candidates := make([]*PRState, 0, len(c.activePRs))
	for _, other := range c.activePRs {
		candidates = append(candidates, other)
	}
	c.mu.RUnlock()

	for _, other := range candidates {
		if other.PRNumber == prState.PRNumber {
			continue
		}
		other.mu.Lock()
		otherHead := other.HeadSHA
		otherBranch := other.BranchName
		otherNumber := other.PRNumber
		otherStage := other.Stage
		other.mu.Unlock()
		if otherHead == "" {
			continue
		}
		if !isStackBaseCandidateStage(otherStage) {
			continue
		}

		isDescendant, err := c.headIsStrictDescendant(ctx, prState.BranchName, prState.HeadSHA, otherBranch, otherHead)
		if err != nil {
			return nil, fmt.Errorf("ancestry check: pr #%d against pr #%d: %w", prState.PRNumber, otherNumber, err)
		}
		if isDescendant {
			return other, nil
		}
	}
	return nil, nil
}

// isStackBaseCandidateStage reports whether a PR at the given stage can
// still legitimately hold a descendant parked as its "stacked on" base
// (GH-5049, GH-5032 residual items 1-2). Excluded:
//   - StageMerged, StagePostMergeCI, StageReleasing: the PR has already
//     landed on the default branch — it may still be tracked in activePRs
//     while post-merge CI/release bookkeeping runs, but its content is no
//     longer "still-unmerged" in the sense a descendant needs to wait on.
//     Requirement 1: this is what makes resume happen the instant the base
//     reaches StageMerged, not only once it's fully finalized and evicted.
//   - StageFailed: a terminal failure that will never merge. Holding a
//     descendant hostage to a base that is never landing (PR#5035 review)
//     is worse than the resume-latency case above — it's a permanent park.
//
// Every other stage (including StageMerging itself — the base may be
// mid-merge-attempt on this very tick) still represents genuinely open,
// unmerged content and remains a valid stack base.
func isStackBaseCandidateStage(stage PRStage) bool {
	switch stage {
	case StageMerged, StagePostMergeCI, StageReleasing, StageFailed:
		return false
	default:
		return true
	}
}

// headIsStrictDescendant reports whether descendantSHA (on descendantBranch)
// is a strict descendant of ancestorSHA (on ancestorBranch) — i.e. ancestorSHA
// is reachable from descendantSHA but they are not the same commit.
//
// Local-git-first: gitIsStrictAncestor (`git merge-base --is-ancestor` in a
// scratch worktree of c.projectPath, reusing attemptLocalMerge's
// fetch/worktree primitives from conflict_worktree.go) is tried before the
// GitHub compare API for two reasons, both about the caller's shape
// (detectStackedSuperset calls this once per OTHER open PR):
//  1. Cost: for a repo with N open PRs this is N local `merge-base` calls
//     behind two `git fetch`es total, versus N GitHub REST round-trips (the
//     compare API has no batch form) — git's local object-graph walk is far
//     cheaper than N HTTP calls, and this controller already pays an
//     equivalent fetch+worktree cost on the same merging-time path
//     (attemptMechanicalConflictResolution, just above).
//  2. Consistency: attemptMechanicalConflictResolution already trusts local
//     git for the adjacent "does this PR's content conflict with base"
//     ancestry-shaped question on this exact code path, so operators only
//     need to understand one ancestry-detection failure mode here, not two.
//
// The GitHub compare API (CompareStatus — used elsewhere in this file,
// checkPRWorkOnMain, for the identical "is X an ancestor of Y" question) is
// kept as the FALLBACK for the one case local git cannot serve:
// c.projectPath unset (no local clone available on this daemon/test
// environment), or a local git error (network, corrupt fetch, missing
// object). It is a fallback, not a substitute — a transient local-git
// failure alone never silently resolves to "not stacked"; it falls through
// to the API instead, and only a failure of BOTH is surfaced as an error.
func (c *Controller) headIsStrictDescendant(ctx context.Context, descendantBranch, descendantSHA, ancestorBranch, ancestorSHA string) (bool, error) {
	if descendantSHA == ancestorSHA {
		return false, nil
	}

	if c.projectPath != "" && descendantBranch != "" && ancestorBranch != "" {
		isAncestor, err := gitIsStrictAncestor(ctx, c.projectPath, ancestorBranch, ancestorSHA, descendantBranch, descendantSHA)
		if err == nil {
			return isAncestor, nil
		}
		c.log.Warn("headIsStrictDescendant: local ancestry check failed, falling back to GitHub compare API",
			"descendant_branch", descendantBranch, "ancestor_branch", ancestorBranch, "error", err)
	}

	status, err := c.ghClient.CompareStatus(ctx, c.owner, c.repo, ancestorSHA, descendantSHA)
	if err != nil {
		return false, fmt.Errorf("compare status fallback %s...%s: %w", ShortSHA(ancestorSHA), ShortSHA(descendantSHA), err)
	}
	return status == "ahead", nil
}

// checkPRWorkOnMain reports whether prState.HeadSHA's changes are already
// present on the repo's base branch. GH-4696: the GH-4657 closed-issue
// short-circuit below assumed "source issue closed" always means "a sibling
// delivered this scope and it's already on main" — but a closed issue can
// also mean the issue was closed for an unrelated reason (e.g. manually, or
// mis-labeled pilot-superseded) while this PR's own commits never landed.
// Closing in that case would silently discard real work.
//
// Uses the same base...head reachability convention as guardReleaseSHAReachable
// (GH-4519 above): compare(base=HeadSHA, head=mainSHA) is "ahead" when
// mainSHA contains HeadSHA as an ancestor, and "identical" when they're the
// same commit — either means HeadSHA's changes are already on main. This is
// the single cheap way to distinguish "already merged" from "still only on
// the PR branch" without walking full commit lists.
func (c *Controller) checkPRWorkOnMain(ctx context.Context, prState *PRState) (bool, error) {
	mainBranchName := c.resolveMainBranchName()
	branch, err := c.ghClient.GetBranch(ctx, c.owner, c.repo, mainBranchName)
	if err != nil {
		return false, fmt.Errorf("failed to fetch %s branch: %w", mainBranchName, err)
	}
	mainSHA := branch.SHA()

	status, err := c.ghClient.CompareStatus(ctx, c.owner, c.repo, prState.HeadSHA, mainSHA)
	if err != nil {
		return false, fmt.Errorf("compare status failed: %w", err)
	}
	return status == "ahead" || status == "identical", nil
}

// closeConflictSourceIssueClosed handles the GH-4657 case where
// handleMergeConflict discovers the PR's source issue is already closed —
// almost always because a sibling/parent execution delivered the same scope
// first (TASK-437's PR#4653/#4649 duplicate-execution race is the
// motivating incident: #4649 was closed pilot-superseded while a sibling
// run's PR#4652 for the same scope had already merged, so #4653 (this PR's
// own predecessor) was born conflicting against work already on main).
// Resolving that conflict would just recreate merged work, so the honest
// action is closing the PR with a terminal stage — not escalateAndHold's
// needs-manual-rebase/pilot-needs-human ask for a rebase nobody should
// perform. Unlike closeAndReexecute, this never re-adds the pilot label or
// removes pilot-in-progress: the issue is already closed, so there is
// nothing to re-dispatch.
//
// GH-4696: "source issue is closed" alone is not proof the PR's own changes
// are on main — verify reachability (checkPRWorkOnMain) before closing.
// If the changes are NOT confirmed on main (either because the compare says
// so, or because the check itself failed), fail safe by NOT closing: hold
// the PR via escalateAndHold instead, so a human decides whether to land it
// or close it. Closing is the irrecoverable side of this decision, so any
// uncertainty must resolve toward not closing.
func (c *Controller) closeConflictSourceIssueClosed(ctx context.Context, prState *PRState, issue *github.Issue) error {
	onMain, err := c.checkPRWorkOnMain(ctx, prState)
	if err != nil {
		c.log.Warn("handleMergeConflict: reachability check failed, failing safe by not closing",
			"pr", prState.PRNumber, "issue", prState.IssueNumber, "error", err)
		return c.holdClosedIssueWorkNotOnMain(ctx, prState, fmt.Sprintf("this PR's changes could not be verified as already on the base branch (%v)", err))
	}
	if !onMain {
		c.log.Warn("handleMergeConflict: source issue closed but PR's changes are not on main — escalating instead of closing",
			"pr", prState.PRNumber, "issue", prState.IssueNumber)
		return c.holdClosedIssueWorkNotOnMain(ctx, prState, "this PR's changes are not confirmed on the base branch")
	}

	reason := fmt.Sprintf("source issue #%d is closed", prState.IssueNumber)
	comment := fmt.Sprintf(
		"Source issue #%d is closed — closing this PR instead of attempting a rebase. Resolving this merge conflict would duplicate work already merged to main.",
		prState.IssueNumber,
	)
	if github.HasLabel(issue, github.LabelSuperseded) {
		comment += fmt.Sprintf("\n\nThe issue carries `%s`: it was closed because another run already delivered this scope.", github.LabelSuperseded)
	}

	c.log.Info("handleMergeConflict: source issue closed, closing PR instead of escalating",
		"pr", prState.PRNumber, "issue", prState.IssueNumber, "issue_state", issue.State)

	if _, err := c.ghClient.AddPRComment(ctx, c.owner, c.repo, prState.PRNumber, comment); err != nil {
		c.log.Warn("failed to comment on conflicting PR before close", "pr", prState.PRNumber, "error", err)
	}
	if err := c.ghClient.ClosePullRequest(ctx, c.owner, c.repo, prState.PRNumber); err != nil {
		c.log.Warn("failed to close conflicting PR", "pr", prState.PRNumber, "error", err)
	}

	prState.Stage = StageFailed
	prState.Error = reason
	// GH-3806: tell notifyExternalClose (which runs once this close is
	// observed on GitHub) not to mark the already-closed issue
	// pilot-retry-ready — there is nothing to retry.
	prState.TerminalLabel = github.LabelSuperseded
	return nil
}

// holdClosedIssueWorkNotOnMain is the GH-4696 fail-safe rung of
// closeConflictSourceIssueClosed: the source issue is closed, but this PR's
// changes are not confirmed to already be on main (either the reachability
// check said so, or the check itself errored). Closing here would risk
// discarding unmerged work, so hold the PR with the same escalation labels
// the other handleMergeConflict rungs use (GH-4459) and post a comment
// naming the exact situation (the situation argument) for a human to
// resolve.
func (c *Controller) holdClosedIssueWorkNotOnMain(ctx context.Context, prState *PRState, situation string) error {
	comment := fmt.Sprintf(
		"Source issue #%d is closed, but %s — closing it here would risk discarding unmerged work. This needs a human decision: land it or close it.",
		prState.IssueNumber, situation,
	)
	reason := fmt.Sprintf("source issue #%d is closed but %s", prState.IssueNumber, situation)
	c.escalateAndHold(ctx, prState, reason, []string{labelNeedsManualRebase}, comment, false)
	return nil
}

// closeAndReexecute is the fallback rung of handleMergeConflict: comment on
// the PR, close it, and restore the issue to dispatch-ready so the poller
// re-executes it from updated main.
//
// GH-4328: this is the dead end every earlier rung (auto-rebase, and the
// forthcoming local mechanical go.mod/go.sum resolution) falls through to
// once it decides the conflict isn't something it can resolve — kept as a
// single reusable path so both rungs land on identical fallback behavior.
func (c *Controller) closeAndReexecute(ctx context.Context, prState *PRState, closeComment, failureReason string) error {
	// Add comment explaining the closure
	if _, err := c.ghClient.AddPRComment(ctx, c.owner, c.repo, prState.PRNumber, closeComment); err != nil {
		c.log.Warn("failed to comment on conflicting PR", "pr", prState.PRNumber, "error", err)
	}

	// Close the PR
	if err := c.ghClient.ClosePullRequest(ctx, c.owner, c.repo, prState.PRNumber); err != nil {
		c.log.Warn("failed to close conflicting PR", "pr", prState.PRNumber, "error", err)
	}

	// Restore issue to dispatch-ready state after conflict.
	// GH-3139/TASK-301: issue must remain OPEN with pilot label so the poller
	// can re-dispatch. Do NOT close the issue or add pilot-done here.
	if prState.IssueNumber > 0 {
		if err := c.labeler.RemoveLabel(ctx, c.owner, c.repo, prState.IssueNumber, github.LabelInProgress); err != nil {
			c.log.Warn("failed to remove in-progress label", "issue", prState.IssueNumber, "error", err)
		}
		// Re-add pilot label so poller can pick up the issue on the next cycle.
		if err := c.labeler.AddLabels(ctx, c.owner, c.repo, prState.IssueNumber, []string{github.LabelPilot}); err != nil {
			c.log.Warn("failed to re-add pilot label on conflict", "issue", prState.IssueNumber, "error", err)
		}
		// Guard: remove pilot-done if somehow present — prevents ghost-close.
		if err := c.labeler.RemoveLabel(ctx, c.owner, c.repo, prState.IssueNumber, github.LabelDone); err != nil {
			c.log.Debug("pilot-done cleanup on conflict (may not exist)", "issue", prState.IssueNumber, "error", err)
		}
	}

	prState.Stage = StageFailed
	prState.Error = failureReason
	return nil
}

// labelNeedsHuman flags an issue whose PR has been held by escalateAndHold:
// automated recovery gave up, but the PR/branch were deliberately left
// intact for a human to finish. This mirrors github.Label* naming but lives
// in this package rather than the vendored studio-sdk github client (which
// controller.go's ghClient is built against) since it isn't a stable,
// versioned part of that SDK. GH-4458.
const labelNeedsHuman = "pilot-needs-human"

// labelNeedsManualRebase flags an issue whose PR was held by escalateAndHold
// for an unresolved merge conflict a human must rebase by hand (see
// handleMergeConflict's auto-rebase-failed and closed-source-issue rungs).
// Named as a constant (it used to be the raw "needs-manual-rebase" string
// literal repeated at every call site) so the mutual-exclusion and
// terminal-state hygiene cleanup added by GH-5042 can reference the exact
// same value from other functions instead of retyping the literal.
const labelNeedsManualRebase = "needs-manual-rebase"

// labelParkedAwaitingApproval flags an issue whose PR is parked in
// StageAwaitApproval because an escalation gate demanded approval but no
// approval channel is wired (approvalMgr nil, or approval.pre_merge.enabled
// false). GH-4595/GH-4596/GH-4600: this is an operator config gap, not a PR
// failure, so it gets its own label distinct from labelNeedsHuman (which
// implies automated recovery gave up on the PR's code).
const labelParkedAwaitingApproval = "autopilot/parked-awaiting-approval"

// mutateIssueLabels applies an add/remove label delta to issueNumber and
// always logs the delta — "issue #N: +[added] -[removed]" — even when one
// side is empty. GH-5042/GH-5028: a label removal with no accompanying log
// line is exactly how a queued issue's pilot label disappeared for hours
// with nothing to diagnose from (poller-labels-removed-log-means-never-
// applied pitfall). Individual Add/Remove API failures are still logged at
// Warn/Debug as before; this adds the aggregate delta record every label-
// lifecycle site in the escalation/retry/finalization chain must emit.
func (c *Controller) mutateIssueLabels(ctx context.Context, issueNumber int, add []string, remove []string) {
	if issueNumber <= 0 || (len(add) == 0 && len(remove) == 0) {
		return
	}
	if len(add) > 0 {
		if err := c.labeler.AddLabels(ctx, c.owner, c.repo, issueNumber, add); err != nil {
			c.log.Warn("mutateIssueLabels: failed to add labels", "issue", issueNumber, "labels", add, "error", err)
		}
	}
	for _, label := range remove {
		if err := c.labeler.RemoveLabel(ctx, c.owner, c.repo, issueNumber, label); err != nil {
			// 404 is expected when the label was never set on the issue -
			// silently ignore at Debug; the aggregate Info line below still
			// records that removal was attempted.
			c.log.Debug("mutateIssueLabels: label removal (may not exist)", "issue", issueNumber, "label", label, "error", err)
		}
	}
	c.log.Info(fmt.Sprintf("issue #%d: +%v -%v", issueNumber, add, remove), "issue", issueNumber, "added", add, "removed", remove)
}

// escalateAndHold is the give-up rung for automated recovery paths that must
// not throw away in-flight work: unlike closeAndReexecute, it never closes
// the PR, never deletes the branch, and never re-triggers execution. It
// sets StageFailed (so the poll loop stops re-driving this PR through
// CI/merge), applies labelNeedsHuman plus any caller-supplied labels to the
// linked issue (e.g. labelNeedsManualRebase), posts a diagnostic PR comment
// naming the reason, and fires an alert through the existing engine so
// configured channels (Slack/Telegram/PagerDuty) notify a human. The PR
// itself is left open with its branch intact for manual recovery.
//
// GH-4458 foundation for the rung escalation ladder — no rung calls this
// yet; it is unit-tested standalone here so the attribution/labels/alert
// behavior is verified independently of any specific rung wiring it up.
//
// GH-5042: pilot-needs-human and pilot-retry-ready must never coexist on an
// issue (GH-5032: an escalation hold that predated a retry-ready re-arm sat
// alongside it for 2+ hours, unpollable, until an operator intervened) — an
// escalation applied here always supersedes any retry-ready arming still
// standing, so the retry-ready label is removed in the same mutation. The
// reverse direction (retry-ready superseding an escalation hold) is
// enforced at both retry-arming sites: notifyExternalClose and
// rearmDeadOwnerSource (GH-6172).
//
// GH-5643: redrivable marks a hold a new branch head can legitimately fix (the
// four CI-side holds). When true the hold triple (HoldActive/HoldHeadSHA/
// HoldLabels) is recorded so redriveHeldPR can revive the PR on a new head;
// when false the triple is cleared, so a stale triple from an earlier hold can
// never revive a later terminal one (GH-5391).
func (c *Controller) escalateAndHold(ctx context.Context, prState *PRState, reason string, labels []string, comment string, redrivable bool) {
	prState.Stage = StageFailed
	prState.Error = reason
	// GH-4610: narrow re-adoption's re-entry scan to holds it can actually
	// resolve (a rebase an operator fixed by pushing to the branch) rather
	// than every StageFailed PR — other holds (CI-fix size guard, rebase-
	// oscillation cap, CI timeout) stay parked through a branch push alone;
	// only a fresh escalateAndHold call (this one) or the size guard's own
	// redrive can clear them.
	prState.RebaseHoldActive = slices.Contains(labels, labelNeedsManualRebase)
	// GH-5391/GH-5643: a fresh escalateAndHold call always supersedes any
	// prior hold triple, exactly like RebaseHoldActive above.
	prState.HoldActive = redrivable
	prState.HoldHeadSHA = ""
	prState.HoldLabels = ""
	if redrivable {
		prState.HoldHeadSHA = prState.HeadSHA
		prState.HoldLabels = strings.Join(labels, ",")
	}

	if prState.IssueNumber > 0 {
		allLabels := append([]string{labelNeedsHuman}, labels...)
		c.mutateIssueLabels(ctx, prState.IssueNumber, allLabels, []string{github.LabelRetryReady})
	}

	if comment != "" {
		if _, err := c.ghClient.AddPRComment(ctx, c.owner, c.repo, prState.PRNumber, comment); err != nil {
			c.log.Warn("escalateAndHold: failed to post PR comment", "pr", prState.PRNumber, "error", err)
		}
	}

	if c.alertsEngine == nil {
		c.log.Error("escalateAndHold: alert not delivered, SetAlertsEngine was never called", "pr", prState.PRNumber, "reason", reason)
	} else {
		c.alertsEngine.ProcessEvent(alerts.Event{
			Type:      alerts.EventTypeTaskFailed,
			TaskID:    fmt.Sprintf("pr-%d-escalated", prState.PRNumber),
			TaskTitle: fmt.Sprintf("PR #%d needs human attention", prState.PRNumber),
			Project:   c.repoKey(),
			Error:     reason,
			Timestamp: time.Now(),
			Metadata: map[string]string{
				"repo":   c.repoKey(),
				"pr":     strconv.Itoa(prState.PRNumber),
				"issue":  strconv.Itoa(prState.IssueNumber),
				"labels": strings.Join(labels, ","),
			},
		})
	}

	c.log.Warn("escalateAndHold: PR held for human review, branch intact", "pr", prState.PRNumber, "issue", prState.IssueNumber, "reason", reason, "labels", labels)
}

// flagNeedsHuman labels the linked issue of a PR that stopped at its merge or
// rebase attempt cap, with the same label delta as escalateAndHold.
//
// GH-7313: these stops never go through escalateAndHold, and since
// reAdoptHeldRebasePR sheds the hold labels, a cap hit after a re-adoption
// would leave a parked PR with no label at all. Decision: no
// needs-manual-rebase here — a new head does not revive a PR parked at a cap,
// so the label would ask for a push that changes nothing.
func (c *Controller) flagNeedsHuman(ctx context.Context, prState *PRState) {
	if prState.IssueNumber > 0 {
		c.mutateIssueLabels(ctx, prState.IssueNumber, []string{labelNeedsHuman}, []string{github.LabelRetryReady})
	}
}

// maxReadoptAttempts caps how many times reAdoptHeldRebasePR (GH-4610) may
// revive a single PR from a needs-manual-rebase hold. Without a cap, a
// branch that keeps re-conflicting after every push would ping-pong
// autopilot between StageFailed and StageWaitingCI forever instead of
// eventually staying parked for a human — mirrors the reasoning behind
// MaxRebaseAttempts (GH-3715) for the auto-rebase oscillation cap.
const maxReadoptAttempts = 2

// reAdoptHeldRebasePR is GH-4610: escalateAndHold's needs-manual-rebase hold
// sets StageFailed, which ProcessPR treats as terminal (case StageFailed:
// "no processing"). Before this, the only way off that hold was a fully
// manual `gh pr merge` after an operator rebased the branch by hand —
// autopilot never looked at the PR again even though the branch had been
// updated to resolve the conflict. This recurred 5x in one wave on
// 2026-07-29 (pilot-console PRs #67/#68/#70/#74/#75, all parked after
// sibling-PR merges), every one requiring an operator rebase plus a manual
// merge.
//
// Detection rides the existing PR poll in processAllPRs: compare the stored
// HeadSHA against the freshly-fetched ghPR head. A changed SHA on a PR held
// specifically via RebaseHoldActive (not any other StageFailed reason — CI-
// fix size guard, rebase-oscillation cap, CI timeout, etc. all stay parked
// through a branch push alone, though a fresh escalateAndHold call clears a
// stale HoldActive flag regardless — GH-5391) means someone pushed
// a fix, so re-enter the pipeline at StageWaitingCI for fresh CI on the new
// head. MergeAttempts/RebaseAttempts are preserved (not reset) so their own
// caps still apply if the PR conflicts again; the external-merge scan
// (checkExternalMergeOrClose) remains the fallback for PRs an operator
// merges by hand instead of pushing a fix. GH-7313: the hold labels leave the
// linked issue here, not only at the merge, when the PR is on the issue's own
// branch.
func (c *Controller) reAdoptHeldRebasePR(ctx context.Context, prState *PRState, ghPR *github.PullRequest) {
	if ghPR == nil || prState.Stage != StageFailed || !prState.RebaseHoldActive {
		return
	}
	newHead := ghPR.Head.SHA
	if newHead == "" || newHead == prState.HeadSHA {
		return
	}
	if prState.ReadoptCount >= maxReadoptAttempts {
		c.log.Warn("reAdoptHeldRebasePR: re-adoption cap reached, leaving PR parked for manual merge",
			"pr", prState.PRNumber, "issue", prState.IssueNumber,
			"readopt_count", prState.ReadoptCount, "max", maxReadoptAttempts,
		)
		return
	}

	prevHold := prState.Error
	prState.ReadoptCount++
	prState.RebaseHoldActive = false
	prState.HeadSHA = newHead
	prState.Stage = StageWaitingCI
	prState.CIWaitStartedAt = time.Now()
	prState.Error = ""

	// GH-7313: a repair issue's PR can sit on another issue's branch. The #6020
	// open-PR gate (cmd/pilot/handlers.go) looks only for pilot/GH-<issue>, so
	// without pilot-needs-human nothing would stop a second run of that issue —
	// there the labels stay until the merge.
	if branchIssue, ok := parsePilotGHBranch(prState.BranchName); ok && branchIssue == prState.IssueNumber {
		c.releaseHoldLabels(ctx, prState, labelNeedsManualRebase, "reAdoptHeldRebasePR")
	}

	c.log.Info("reAdoptHeldRebasePR: branch updated on held PR, re-entering pipeline",
		"pr", prState.PRNumber, "issue", prState.IssueNumber,
		"new_head", ShortSHA(newHead), "readopt_count", prState.ReadoptCount,
		"max", maxReadoptAttempts, "prior_hold_reason", prevHold,
	)

	if prState.IssueNumber > 0 {
		comment := fmt.Sprintf(
			"🔄 **Re-adopted**: branch updated (new head `%s`) while held for manual rebase — autopilot is re-entering the pipeline for fresh CI (re-adoption %d/%d).",
			ShortSHA(newHead), prState.ReadoptCount, maxReadoptAttempts,
		)
		if _, err := c.ghClient.AddPRComment(ctx, c.owner, c.repo, prState.PRNumber, comment); err != nil {
			c.log.Warn("reAdoptHeldRebasePR: failed to post PR comment", "pr", prState.PRNumber, "error", err)
		}
	}
}

// redriveFailedPRForBaseRetarget is GH-5066's second leg for a PR that
// already reached the terminal StageFailed: mirrors reAdoptHeldRebasePR's
// revival shape (GH-4610) immediately above, but the resolving signal is a
// base retarget rather than a new push, and there is no explicit hold flag
// to narrow on (RebaseHoldActive/BreakerHoldActive have no equivalent here).
//
// A PR that reached StageFailed while its TargetBranch was NOT the repo's
// default branch implicates a base mismatch rather than a genuine,
// unrecoverable failure. handleMerging's own base guard (controller.go
// ~4437) already refuses to let a non-default-base PR reach ANY of its
// terminal branches (merge-attempt cap, etc.) — it parks via
// parkForBaseMismatch instead, which is not terminal. So the only ways a
// StageFailed PR ends up with a stale non-default TargetBranch are paths
// that fail without checking the base at all: a pre-fix straggler (a row
// already sitting in StageFailed before subtask 1/2 of GH-5066 landed:
// commits 802366ef/f837ed14 only guard handleWaitingCI's confirmed-timeout
// branch and handleWaitingCI's own re-park, not every StageFailed exit),
// plus two still-unguarded base-agnostic exits: the consecutive-CI-API-
// failure branch (controller.go ~2881) and applyCIOutcome's CIConfigMismatch
// branch (~3000). If GitHub has since retargeted the PR back to the default
// branch — typically because its base PR merged and GitHub auto-retargets
// orphaned PRs — give it one more shot at CI rather than leaving it dead
// forever requiring a fully manual rebase+push+merge (the GH-5066 root
// incident, PR#5055, 2026-08-21 07:54Z-08:11Z).
//
// Decision — "no checks after retarget" (GH-5066 acceptance criterion 3):
// a bare retarget does not guarantee GitHub runs a fresh check. This repo's
// own ci.yml (and any repo scoped `pull_request: branches: [<default>]`
// without an explicit `types:` list) triggers only on the default
// pull_request action types (opened, synchronize, reopened) — NOT "edited",
// which is the action GitHub fires for a base-branch change with no new
// commit. So this function does not attempt to force a fresh check run (no
// synthetic synchronize, no pre-redrive CI-existence probe) — it simply
// re-enters StageWaitingCI with a fresh CIWaitStartedAt, identically to
// parkForBaseMismatch's own un-park path (handleWaitingCI, GH-5066 leg 2a,
// commit f837ed14). Two outcomes follow, both already handled correctly by
// the existing state machine with no further change needed:
//   - A later push (or a check that fires for an unrelated reason) resolves
//     CI normally, and the PR proceeds like any other.
//   - CI never posts, and the wait times out again — but by then
//     TargetBranch already equals the default branch, so the timeout falls
//     through to the pre-existing GENUINE-timeout branch (handleWaitingCI's
//     deadlineExceeded block, TargetBranch == default — controller.go
//     ~2953), not back into this function, whose precondition (a stale
//     non-default TargetBranch) no longer holds once this function itself
//     has updated it. That is a normal, once-only re-fail, not an infinite
//     loop: the narrowing signal is consumed by the very update that fires
//     it, so — unlike ReadoptCount/BreakerReadoptCount above — no readopt-
//     attempt cap is needed here.
func (c *Controller) redriveFailedPRForBaseRetarget(ctx context.Context, prState *PRState, ghPR *github.PullRequest) {
	if ghPR == nil || prState.Stage != StageFailed {
		return
	}
	defaultBranch := c.resolveMainBranchName()
	if prState.TargetBranch == "" || prState.TargetBranch == defaultBranch {
		// This failure doesn't implicate a base mismatch — a genuine
		// terminal failure (real CI failure, merge-attempt cap, rebase cap,
		// config mismatch against the correct base, etc.) must stay parked
		// for a human regardless of what GitHub's base field says now.
		return
	}
	newBase := ghPR.Base.Ref
	if newBase == "" || newBase != defaultBranch {
		// Not yet retargeted to the default branch — nothing to do.
		return
	}

	prevTarget := prState.TargetBranch
	prevError := prState.Error
	prState.TargetBranch = newBase
	prState.Stage = StageWaitingCI
	prState.CIWaitStartedAt = time.Now()
	prState.TerminalLabel = ""
	prState.Error = ""

	c.log.Info("redriveFailedPRForBaseRetarget: StageFailed PR retargeted to default branch, re-entering pipeline",
		"pr", prState.PRNumber, "issue", prState.IssueNumber,
		"prior_target", prevTarget, "new_target", newBase, "prior_error", prevError,
	)

	if prState.IssueNumber > 0 {
		comment := fmt.Sprintf(
			"🔄 **Re-driven**: this PR failed while targeting `%s`; GitHub has since retargeted it to the default branch `%s` — autopilot is re-entering the pipeline for a fresh CI wait.",
			prevTarget, newBase,
		)
		if _, err := c.ghClient.AddPRComment(ctx, c.owner, c.repo, prState.PRNumber, comment); err != nil {
			c.log.Warn("redriveFailedPRForBaseRetarget: failed to post PR comment", "pr", prState.PRNumber, "error", err)
		}
	}
}

// maxHoldRedrives caps how many times redriveHeldPR may revive a single PR
// from a redrivable hold, mirroring maxReadoptAttempts: a branch that keeps
// failing after every push stays parked for a human instead of ping-ponging.
const maxHoldRedrives = 2

// redriveHeldPR is GH-5378 (size-guard hold) generalized by GH-5643 to every
// redrivable CI-side hold (escalateAndHold with redrivable=true: zero gathered
// evidence, CI-fix size guard, CI-fix and review-fix continuation declined at
// preflight). Before GH-5643 only the size-guard hold was revived; PR #388
// (pilot-console, 2026-10-12) was held for "zero gathered evidence", a
// continuation pushed a fixed head and CI went green, and nothing re-entered
// the pipeline until a human merged it.
//
// Detection mirrors reAdoptHeldRebasePR: compare the HeadSHA recorded at hold
// time (HoldHeadSHA) with the freshly-fetched ghPR head on every poll tick.
// A different head on an open, unmerged PR parked via HoldActive means a new
// commit landed since the hold, so re-enter the pipeline at StageWaitingCI for
// fresh CI. Iteration-cap, post-merge and rebase holds never set HoldActive
// and stay parked. RebaseAttempts/MergeAttempts/ReadoptCount/CIFixIterations
// are preserved so their own caps still apply downstream.
//
// A row carrying HoldActive with no HoldHeadSHA baseline (should not happen)
// adopts the live head as its baseline and does not redrive.
//
// GH-5042: the hold labels are removed from the linked issue through
// mutateIssueLabels (never a bare RemoveLabel) so the aggregate delta log line
// GH-5028 depends on is emitted.
func (c *Controller) redriveHeldPR(ctx context.Context, prState *PRState, ghPR *github.PullRequest) {
	if ghPR == nil || prState.Stage != StageFailed || !prState.HoldActive {
		return
	}
	if ghPR.State == "closed" || ghPR.Merged || prState.PostMergeSHA != "" {
		return
	}
	newHead := ghPR.Head.SHA
	if newHead == "" {
		return
	}
	if prState.HoldHeadSHA == "" {
		prState.HoldHeadSHA = newHead
		return
	}
	if newHead == prState.HoldHeadSHA {
		return
	}
	if prState.HoldRedriveCount >= maxHoldRedrives {
		c.log.Warn("redriveHeldPR: redrive cap reached, leaving PR parked for a human",
			"pr", prState.PRNumber, "issue", prState.IssueNumber,
			"hold_redrive_count", prState.HoldRedriveCount, "max", maxHoldRedrives,
		)
		return
	}

	prevHold := prState.Error
	holdLabels := prState.HoldLabels
	prState.HoldRedriveCount++
	prState.HoldActive = false
	prState.HoldHeadSHA = ""
	prState.HoldLabels = ""
	prState.HeadSHA = newHead
	prState.Stage = StageWaitingCI
	prState.CIWaitStartedAt = time.Now()
	prState.Error = ""
	prState.TerminalLabel = ""

	c.releaseHoldLabels(ctx, prState, holdLabels, "redriveHeldPR")

	c.log.Info("redriveHeldPR: branch updated on held PR, re-entering pipeline",
		"pr", prState.PRNumber, "issue", prState.IssueNumber,
		"new_head", ShortSHA(newHead), "prior_hold_reason", prevHold,
		"hold_redrive_count", prState.HoldRedriveCount, "max", maxHoldRedrives,
	)

	if prState.IssueNumber > 0 {
		comment := fmt.Sprintf(
			"🔄 **Re-adopted**: branch updated (new head `%s`) while held (%s) — autopilot is re-entering the pipeline for fresh CI (redrive %d/%d).",
			ShortSHA(newHead), prevHold, prState.HoldRedriveCount, maxHoldRedrives,
		)
		if _, err := c.ghClient.AddPRComment(ctx, c.owner, c.repo, prState.PRNumber, comment); err != nil {
			c.log.Warn("redriveHeldPR: failed to post PR comment", "pr", prState.PRNumber, "error", err)
		}
	}
}

// releaseHoldLabels removes pilot-needs-human plus the hold's own labels from
// the linked issue on behalf of a hold redrive (caller names the log lines).
//
// GH-5391/GH-5099: mirrors the exhaustion-outranks-close-supersedes-hold
// guard used at the external-close label site — an issue already parked at
// pilot-failed-retry-exhausted has a spent retry budget, a stronger signal
// than the hold, so a redrive must not silently strip its labels.
func (c *Controller) releaseHoldLabels(ctx context.Context, prState *PRState, holdLabels, caller string) {
	removeLabels := []string{labelNeedsHuman}
	for _, l := range strings.Split(holdLabels, ",") {
		if l = strings.TrimSpace(l); l != "" && !slices.Contains(removeLabels, l) {
			removeLabels = append(removeLabels, l)
		}
	}
	if prState.IssueNumber > 0 {
		if issue, err := c.ghClient.GetIssue(ctx, c.owner, c.repo, prState.IssueNumber); err != nil {
			c.log.Warn(caller+": failed to fetch issue, leaving hold labels unchanged", "pr", prState.PRNumber, "issue", prState.IssueNumber, "error", err)
			removeLabels = nil
		} else if github.HasLabel(issue, github.LabelFailedRetryExhausted) {
			c.log.Info(caller+": pilot-failed-retry ladder already exhausted, leaving hold labels standing", "pr", prState.PRNumber, "issue", prState.IssueNumber)
			removeLabels = nil
		}
	}
	c.mutateIssueLabels(ctx, prState.IssueNumber, nil, removeLabels)
}

// sizeGuardHoldReason is the escalateAndHold reason recorded when the CI-fix
// size guard parks a PR; redriveSizeGuardHoldOnGreen keys on it (GH-5801).
const sizeGuardHoldReason = "CI fix size guard fired"

// redriveSizeGuardHoldOnGreen is GH-5801: a PR parked by the CI-fix size guard
// whose CI has since gone green on the SAME head SHA (a flaky test rerun —
// console PR#426, 2026-10-22) is revived to StageWaitingCI; the next tick
// re-reads the now-green status and carries it down the CI-passed path.
// redriveHeldPR only fires on a new head, so this is the same-SHA leg.
//
// Holds with any other reason are untouched. One-shot per head SHA:
// GreenRedriveSHA records the SHA revived, so a second red on it re-parks via
// the size guard and stays parked; a new head is redriveHeldPR's business and
// re-arms this. Attempt counters (CIFixIterations, HoldRedriveCount, ...) are
// preserved. Decision: GreenRedriveSHA is in-memory — a daemon restart can
// grant one extra revive, and only after a rerun went green again.
func (c *Controller) redriveSizeGuardHoldOnGreen(ctx context.Context, prState *PRState, ghPR *github.PullRequest) {
	if ghPR == nil || prState.Stage != StageFailed || !prState.HoldActive || prState.Error != sizeGuardHoldReason {
		return
	}
	if ghPR.State == "closed" || ghPR.Merged || prState.PostMergeSHA != "" || c.ciMonitor == nil {
		return
	}
	sha := ghPR.Head.SHA
	if sha == "" || sha != prState.HoldHeadSHA || sha == prState.GreenRedriveSHA {
		return
	}
	status, err := c.ciMonitor.CheckCI(ctx, sha)
	if err != nil || status != CISuccess {
		return
	}

	reason := prState.Error
	holdLabels := prState.HoldLabels
	prState.GreenRedriveSHA = sha
	prState.HoldActive = false
	prState.HoldHeadSHA = ""
	prState.HoldLabels = ""
	prState.HeadSHA = sha
	prState.Stage = StageWaitingCI
	prState.CIWaitStartedAt = time.Now()
	prState.Error = ""
	prState.TerminalLabel = ""

	c.releaseHoldLabels(ctx, prState, holdLabels, "redriveSizeGuardHoldOnGreen")

	c.log.Info("redriveSizeGuardHoldOnGreen: CI green on held head, resuming",
		"pr", prState.PRNumber, "sha", ShortSHA(sha), "reason", reason)

	comment := fmt.Sprintf("CI green on %s after rerun; resuming", ShortSHA(sha))
	if _, err := c.ghClient.AddPRComment(ctx, c.owner, c.repo, prState.PRNumber, comment); err != nil {
		c.log.Warn("redriveSizeGuardHoldOnGreen: failed to post PR comment", "pr", prState.PRNumber, "error", err)
	}
}

// maxCITimeoutRedrives caps how many times redriveCITimeoutHeldPR (GH-6327)
// may take a PR back from a CI timeout with no check reported. Mirrors
// maxBreakerReadoptAttempts: a PR whose runs keep dying stays failed, with the
// terminal label, once the cap is hit.
const maxCITimeoutRedrives = 2

const (
	ciTimeoutHoldComment = "The CI run reported no check within the wait time. " +
		"A push or \"Update branch\" starts a new run, and Pilot continues from there."
	ciTimeoutRedriveComment = "Pilot is taking this pull request back: %s (redrive %d/%d). Waiting for CI again."
)

// postCITimeoutComment posts one GH-6327 PR comment through the secret mask.
func (c *Controller) postCITimeoutComment(ctx context.Context, prState *PRState, body, what string) {
	if c.ghClient == nil {
		return
	}
	if _, err := c.ghClient.AddPRComment(ctx, c.owner, c.repo, prState.PRNumber, secretpatterns.Redact(body)); err != nil {
		c.log.Warn("failed to post CI-timeout "+what+" comment", "pr", prState.PRNumber, "error", err)
	}
}

// redriveCITimeoutHeldPR (GH-6327) takes back a PR parked by the confirmed CI
// timeout of handleWaitingCI when no check run was ever discovered. Keyed only
// on CITimeoutHoldActive, never on the error text. It re-enters StageWaitingCI
// when the head SHA differs from the one recorded at the hold, or — on the same
// head — when at least one check run is discovered for that SHA and every
// check passed: an empty result (a fresh CI monitor after a restart has seen no
// check run, and CheckCI maps an empty combined status to success) or a
// CheckCI error is never green. Capped at maxCITimeoutRedrives; at the cap the
// PR stays failed with the terminal label.
func (c *Controller) redriveCITimeoutHeldPR(ctx context.Context, prState *PRState, ghPR *github.PullRequest) {
	if ghPR == nil || prState.Stage != StageFailed || !prState.CITimeoutHoldActive {
		return
	}
	if ghPR.State == "closed" || ghPR.Merged || prState.PostMergeSHA != "" {
		return
	}
	sha := ghPR.Head.SHA
	if sha == "" {
		return
	}
	if prState.CITimeoutRedriveCount >= maxCITimeoutRedrives {
		c.log.Warn("redriveCITimeoutHeldPR: redrive cap reached, leaving PR failed",
			"pr", prState.PRNumber, "redrive_count", prState.CITimeoutRedriveCount, "max", maxCITimeoutRedrives)
		prState.CITimeoutHoldActive = false
		prState.CITimeoutHoldHeadSHA = ""
		prState.TerminalLabel = github.LabelFailed
		return
	}

	var why string
	switch {
	case prState.CITimeoutHoldHeadSHA == "":
		// No baseline (should not happen): adopt the live head, no redrive.
		prState.CITimeoutHoldHeadSHA = sha
		return
	case sha != prState.CITimeoutHoldHeadSHA:
		why = fmt.Sprintf("new head `%s`", ShortSHA(sha))
	default:
		if c.ciMonitor == nil {
			return
		}
		status, err := c.ciMonitor.CheckCI(ctx, sha)
		if err != nil || status != CISuccess || len(c.ciMonitor.GetDiscoveredChecks(sha)) == 0 {
			return
		}
		why = fmt.Sprintf("checks of `%s` passed", ShortSHA(sha))
	}

	prState.CITimeoutRedriveCount++
	prState.CITimeoutHoldActive = false
	prState.CITimeoutHoldHeadSHA = ""
	prState.ciTimeoutMissingLogged = false
	prState.HeadSHA = sha
	prState.DiscoveredChecks = nil
	prState.Stage = StageWaitingCI
	prState.CIWaitStartedAt = c.ciNow()
	prState.Error = ""
	prState.TerminalLabel = ""

	c.log.Info("redriveCITimeoutHeldPR: re-entering the pipeline after a CI timeout with no check",
		"pr", prState.PRNumber, "sha", ShortSHA(sha), "why", why,
		"redrive_count", prState.CITimeoutRedriveCount, "max", maxCITimeoutRedrives)
	c.postCITimeoutComment(ctx, prState,
		fmt.Sprintf(ciTimeoutRedriveComment, why, prState.CITimeoutRedriveCount, maxCITimeoutRedrives), "redrive")
}

// maxBreakerReadoptAttempts caps how many times ReDriveBreakerHeldPRs
// (GH-4792) may revive a single PR from a platform-outage breaker hold.
// Mirrors maxReadoptAttempts's reasoning above: a PR whose own failure
// happens to be what keeps re-opening the breaker shouldn't ping-pong
// between held and waiting_ci forever — it eventually stays parked for a
// human once the cap is hit.
const maxBreakerReadoptAttempts = 2

// ReDriveBreakerHeldPRs re-enters every PR this controller currently has
// parked via a platform-outage breaker hold (BreakerHoldActive, see
// handleCIFailed) back into StageWaitingCI for fresh CI. GH-4792 (TASK-458
// part 2): mirrors reAdoptHeldRebasePR's revival shape (GH-4610), but the
// trigger is different — a rebase hold is revived by polling for a per-PR
// HeadSHA change inside processAllPRs's per-PR loop; a breaker hold has
// nothing PR-specific to poll for (the PR itself hasn't changed, the
// PLATFORM recovered), so this is instead called once, directly, by the
// periodic breaker monitor whenever EvaluateClose reports JustClosed —
// never from the per-PR poll loop, since a held PR sits at StageFailed
// (terminal) and is not individually re-examined there.
func (c *Controller) ReDriveBreakerHeldPRs(ctx context.Context) {
	c.mu.RLock()
	live := make([]*PRState, 0, len(c.activePRs))
	for _, pr := range c.activePRs {
		live = append(live, pr)
	}
	c.mu.RUnlock()

	for _, prState := range live {
		prState.mu.Lock()
		c.redriveBreakerHeldPRLocked(ctx, prState)
		prState.mu.Unlock()
	}
}

// redriveBreakerHeldPRLocked does the actual re-drive for one PR. Must be
// called with prState.mu held; a no-op for any PR not currently parked via
// BreakerHoldActive.
func (c *Controller) redriveBreakerHeldPRLocked(ctx context.Context, prState *PRState) {
	if prState.Stage != StageFailed || !prState.BreakerHoldActive {
		return
	}
	if prState.BreakerReadoptCount >= maxBreakerReadoptAttempts {
		c.log.Warn("ReDriveBreakerHeldPRs: re-adoption cap reached, leaving PR parked for manual review",
			"pr", prState.PRNumber, "issue", prState.IssueNumber,
			"breaker_readopt_count", prState.BreakerReadoptCount, "max", maxBreakerReadoptAttempts,
		)
		return
	}

	prState.BreakerReadoptCount++
	prState.BreakerHoldActive = false

	// GH-5238: a PR held from a POST-merge CI timeout must re-enter
	// StagePostMergeCI, not StageWaitingCI — it is already merged, so a
	// pre-merge CI wait has nothing to poll (its head branch is typically
	// gone) and would never resolve. PostMergeSHA is only ever set once, on
	// first entry to handlePostMergeCI (controller.go's mainSHA capture),
	// so its presence reliably distinguishes a post-merge hold from a
	// pre-merge one at this point in the PR's lifecycle: a PR held from a
	// pre-merge timeout can never have reached post-merge yet.
	if prState.PostMergeSHA != "" {
		prState.Stage = StagePostMergeCI
		prState.PostMergeCIStartedAt = time.Now()
	} else {
		prState.Stage = StageWaitingCI
		prState.CIWaitStartedAt = time.Now()
	}
	prState.Error = ""

	c.log.Info("ReDriveBreakerHeldPRs: platform-outage breaker closed, re-entering pipeline",
		"pr", prState.PRNumber, "issue", prState.IssueNumber,
		"breaker_readopt_count", prState.BreakerReadoptCount, "max", maxBreakerReadoptAttempts,
	)

	if prState.IssueNumber > 0 {
		comment := fmt.Sprintf(
			"🔄 **Re-adopted**: the platform-outage breaker closed — autopilot is re-entering this PR into the pipeline for fresh CI (re-adoption %d/%d).",
			prState.BreakerReadoptCount, maxBreakerReadoptAttempts,
		)
		if _, err := c.ghClient.AddPRComment(ctx, c.owner, c.repo, prState.PRNumber, comment); err != nil {
			c.log.Warn("ReDriveBreakerHeldPRs: failed to post PR comment", "pr", prState.PRNumber, "error", err)
		}
	}

	// Unlike reAdoptHeldRebasePR (whose caller always runs ProcessPR for the
	// same PR immediately afterward in the same poll iteration, which
	// persists on its way out), this is called from an independent periodic
	// monitor with no guaranteed follow-up ProcessPR call before the next
	// scheduled poll tick — persist explicitly so a crash right after close
	// can't silently strand the PR at a stage its stored row disagrees with.
	c.persistPRState(prState)
}

// removePR removes PR from tracking and cleans up the remote branch.
func (c *Controller) removePR(prNumber int) {
	c.removePRTracking(prNumber, true)
}

// removePRTracking removes a PR from in-memory/persisted tracking and,
// when deleteBranch is true, also deletes its remote branch. removePR is
// the normal entry point (deleteBranch always true); GH-4458's self-close
// path calls this directly with deleteBranch=false, since a stamped
// self-close is autopilot's own internal state transition and whatever
// flow closed the PR may still need the branch — deleting it out from under
// that flow would be an unrecoverable, one-way action.
func (c *Controller) removePRTracking(prNumber int, deleteBranch bool) {
	c.mu.Lock()
	prState, ok := c.activePRs[prNumber]
	var branchName string
	if ok {
		branchName = prState.BranchName
		// GH-862: Clean up discovery state for this PR's SHA
		if prState.HeadSHA != "" {
			c.ciMonitor.ClearDiscovery(prState.HeadSHA)
		}
		delete(c.activePRs, prNumber)
	}
	delete(c.prFailures, prNumber)
	// TASK-357 (B6a): evict the merge-idempotency record alongside activePRs/prFailures.
	// recordMergeSuccess sets recordedMerges[pr]=true and nothing else ever deleted it,
	// so over a long-lived daemon it grew without bound. Idempotency is only needed
	// while the PR is in flight; once removed it cannot be re-recorded by the live loop.
	delete(c.recordedMerges, prNumber)
	c.mu.Unlock()

	// Clean up remote branch for closed/failed PRs (merged PRs already handled in handleMerging)
	// GH-4570: branchDeleted reflects the actual DeleteBranch outcome, not merely
	// whether deletion was requested — logging deleteBranch unconditionally here
	// claimed a successful delete even when the API call itself failed (observed
	// in the 2026-07-27 incident: branch_deleted=true was logged regardless).
	branchDeleted := false
	if deleteBranch && branchName != "" && c.ghClient != nil {
		if deleted, err := c.safeDeleteBranch(context.Background(), branchName, prNumber); err != nil {
			c.log.Debug("branch cleanup on PR removal", "branch", branchName, "pr", prNumber, "error", err)
		} else if deleted {
			branchDeleted = true
			c.log.Info("deleted branch on PR removal", "branch", branchName, "pr", prNumber)
		}
	}

	c.persistRemovePR(prNumber)
	c.removePRFailures(prNumber)
	c.log.Info("PR removed from tracking", "pr", prNumber, "branch_deleted", branchDeleted)
}

// GetActivePRs returns detached snapshots of all tracked PRs.
//
// TASK-324: each returned *PRState is a field-by-field copy taken under that PR's
// own mu (via snapshot()), so every read-only consumer (metrics.UpdateActivePRs,
// metrics_alerter, dashboard/tui, gateway/server, cmd/pilot/adapters) is race-free
// for free and can never observe a torn write. The returned pointers are NOT the
// live map entries; callers that must mutate state (e.g. processAllPRs) re-fetch the
// live pointer by PRNumber under c.mu and take that pr.mu themselves.
//
// Lock ordering: we collect the live pointers under c.mu.RLock, RELEASE c.mu, then
// take each pr.mu to snapshot. This preserves the no-deadlock invariant (never hold
// c.mu while acquiring a prState.mu).
func (c *Controller) GetActivePRs() []*PRState {
	c.mu.RLock()
	live := make([]*PRState, 0, len(c.activePRs))
	var abandoned map[int]*PRState
	for n, pr := range c.activePRs {
		// GH-5541: an abandoned stage handler still holds pr.mu, so locking it
		// here would re-stall the caller (the tick itself) behind that handler.
		// Serve the snapshot taken when the handler started instead.
		if run := c.stageInflight[n]; run != nil && run.abandoned {
			if abandoned == nil {
				abandoned = make(map[int]*PRState)
			}
			abandoned[n] = run.snap
			continue
		}
		live = append(live, pr)
	}
	c.mu.RUnlock()

	prs := make([]*PRState, 0, len(live)+len(abandoned))
	for _, pr := range live {
		pr.mu.Lock()
		prs = append(prs, pr.snapshot())
		pr.mu.Unlock()
	}
	for _, snap := range abandoned {
		prs = append(prs, snap)
	}
	return prs
}

// GetPRState returns the state of a specific PR.
func (c *Controller) GetPRState(prNumber int) (*PRState, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()

	pr, ok := c.activePRs[prNumber]
	return pr, ok
}

// HasActivePRForTask reports whether an autopilot-tracked PR already exists
// for the GitHub issue task taskID names (e.g. "GH-5409"). GH-5409: used to
// decide whether a late spec-guard decline should cancel the in-flight
// execution — once a PR exists the work is real and must not be canceled
// out from under it; only the stale pilot-needs-clarification label should
// be cleared instead (handled by handleMerging's label-strip on merge).
// Returns false for a taskID that doesn't follow the "GH-<n>" convention
// (nothing to check against) and false if no active PR is tracked for that
// issue.
func (c *Controller) HasActivePRForTask(taskID string) bool {
	var issueNum int
	if _, err := fmt.Sscanf(taskID, "GH-%d", &issueNum); err != nil || issueNum <= 0 {
		return false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, pr := range c.activePRs {
		if pr.IssueNumber == issueNum {
			return true
		}
	}
	return false
}

// isPRCircuitOpen checks if the per-PR circuit breaker is open.
// A PR's circuit breaker opens when it has >= MaxFailures consecutive failures.
// The counter auto-resets after FailureResetTimeout since the last failure.
func (c *Controller) isPRCircuitOpen(prNumber int) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()

	state, ok := c.prFailures[prNumber]
	if !ok {
		return false
	}

	// Auto-reset after timeout
	resetTimeout := c.config.FailureResetTimeout
	if resetTimeout == 0 {
		resetTimeout = 30 * time.Minute // Default fallback
	}
	if time.Since(state.LastFailureTime) > resetTimeout {
		return false
	}

	return state.FailureCount >= c.config.MaxFailures
}

// recordPRFailure increments the failure counter for a specific PR.
func (c *Controller) recordPRFailure(prNumber int) {
	c.mu.Lock()
	defer c.mu.Unlock()

	state, ok := c.prFailures[prNumber]
	if !ok {
		state = &prFailureState{}
		c.prFailures[prNumber] = state
	}

	// Check if we should reset due to timeout before incrementing
	resetTimeout := c.config.FailureResetTimeout
	if resetTimeout == 0 {
		resetTimeout = 30 * time.Minute
	}
	if !state.LastFailureTime.IsZero() && time.Since(state.LastFailureTime) > resetTimeout {
		state.FailureCount = 0
	}

	state.FailureCount++
	state.LastFailureTime = time.Now()

	c.log.Debug("recorded PR failure",
		"pr", prNumber,
		"failures", state.FailureCount,
		"max", c.config.MaxFailures,
	)

	// Persist outside lock
	go c.persistPRFailures(prNumber, state)
}

// resetPRFailures clears the failure counter for a specific PR after success.
func (c *Controller) resetPRFailures(prNumber int) {
	c.mu.Lock()
	state, hadFailures := c.prFailures[prNumber]
	if hadFailures && state.FailureCount > 0 {
		delete(c.prFailures, prNumber)
	}
	c.mu.Unlock()

	if hadFailures && state.FailureCount > 0 {
		c.log.Debug("reset PR failure counter after success", "pr", prNumber)
		c.removePRFailures(prNumber)
	}
}

// ResetCircuitBreaker resets the failure counter for all PRs.
// Call this after manual intervention or system recovery.
func (c *Controller) ResetCircuitBreaker() {
	c.mu.Lock()
	prNumbers := make([]int, 0, len(c.prFailures))
	for prNum := range c.prFailures {
		prNumbers = append(prNumbers, prNum)
	}
	c.prFailures = make(map[int]*prFailureState)
	c.mu.Unlock()

	// Persist removal of all failures
	for _, prNum := range prNumbers {
		c.removePRFailures(prNum)
	}
	c.log.Info("circuit breaker reset for all PRs", "count", len(prNumbers))
}

// ResetPRCircuitBreaker resets the failure counter for a specific PR.
// Use this when manually recovering a single PR.
func (c *Controller) ResetPRCircuitBreaker(prNumber int) {
	c.mu.Lock()
	_, hadFailures := c.prFailures[prNumber]
	delete(c.prFailures, prNumber)
	c.mu.Unlock()

	if hadFailures {
		c.removePRFailures(prNumber)
		c.log.Info("circuit breaker reset for PR", "pr", prNumber)
	}
}

// IsCircuitOpen returns true if any PR has an open circuit breaker.
// For per-PR tracking, this checks if any PR is blocked.
func (c *Controller) IsCircuitOpen() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()

	resetTimeout := c.config.FailureResetTimeout
	if resetTimeout == 0 {
		resetTimeout = 30 * time.Minute
	}

	for _, state := range c.prFailures {
		// Skip if timeout has passed
		if time.Since(state.LastFailureTime) > resetTimeout {
			continue
		}
		if state.FailureCount >= c.config.MaxFailures {
			return true
		}
	}
	return false
}

// IsPRCircuitOpen returns true if a specific PR's circuit breaker is open.
func (c *Controller) IsPRCircuitOpen(prNumber int) bool {
	return c.isPRCircuitOpen(prNumber)
}

// Config returns the autopilot configuration.
func (c *Controller) Config() *Config {
	return c.config
}

// GetPRFailures returns the current failure count for a specific PR.
func (c *Controller) GetPRFailures(prNumber int) int {
	c.mu.RLock()
	defer c.mu.RUnlock()

	state, ok := c.prFailures[prNumber]
	if !ok {
		return 0
	}
	return state.FailureCount
}

// TotalFailures returns the sum of all active per-PR failure counts.
// Used for dashboard display. Only counts failures within the reset timeout.
func (c *Controller) TotalFailures() int {
	c.mu.RLock()
	defer c.mu.RUnlock()

	resetTimeout := c.config.FailureResetTimeout
	if resetTimeout == 0 {
		resetTimeout = 30 * time.Minute
	}

	total := 0
	for _, state := range c.prFailures {
		// Skip expired failures
		if time.Since(state.LastFailureTime) > resetTimeout {
			continue
		}
		total += state.FailureCount
	}
	return total
}

// Metrics returns the autopilot metrics collector.
func (c *Controller) Metrics() *Metrics {
	return c.metrics
}

// recordMergeSuccess fires the three merge-success metrics counters exactly
// once per PR number per daemon lifetime. Safe to call from any path that
// observes a Pilot PR transitioning to merged (handleMerging for
// autopilot-driven merges, ScanRecentlyMergedPRs for externally-merged PRs).
// Skips the time-to-merge histogram if prState.CreatedAt is zero (defensive).
func (c *Controller) recordMergeSuccess(prState *PRState) {
	c.mu.Lock()
	if c.recordedMerges[prState.PRNumber] {
		c.mu.Unlock()
		return
	}
	c.recordedMerges[prState.PRNumber] = true
	c.mu.Unlock()

	c.metrics.RecordPRMerged()
	c.metrics.RecordIssueProcessed("success")
	if !prState.CreatedAt.IsZero() {
		c.metrics.RecordPRTimeToMerge(time.Since(prState.CreatedAt))
	}
}

// RecordExternalMerge implements executor.MergeMetricsRecorder — it lets the
// executor package (self-heal / pre-execute short-circuit paths that detect
// a task's branch was already merged on GitHub, outside handleMerging/
// ScanRecentlyMergedPRsWithWindow) record the merge on this controller
// without importing autopilot directly (GH-4390). Routes through the same
// recordMergeSuccess dedup guard as every other merge-marking path, so a PR
// already recorded via the controller's own scan/handleMerging is never
// double-counted.
//
// No-ops when this controller doesn't own projectPath (multi-repo
// deployments route through MultiControllerMergeRecorder, which calls this
// on every controller and relies on this scoping check to land on exactly
// one). An unscoped controller (projectPath == "", e.g. single-controller
// test/dev setups without WithProjectPath) always accepts, matching the
// single-controller-implies-single-owner assumption elsewhere in this file.
func (c *Controller) RecordExternalMerge(projectPath string, prNumber int) {
	if c == nil || prNumber <= 0 {
		return
	}
	if c.projectPath != "" && c.projectPath != projectPath {
		return
	}
	c.recordMergeSuccess(&PRState{PRNumber: prNumber})
}

// GetLastProgressAt returns the timestamp of the last PR state transition.
// Used by MetricsAlerter for deadlock detection (GH-849).
func (c *Controller) GetLastProgressAt() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.lastProgressAt
}

// ResetProgressClock restarts the deadlock stall clock and clears the sent
// flag. The metrics alerter calls it while no PRs are active (GH-5448) or every
// active PR waits for a review (GH-7328).
func (c *Controller) ResetProgressClock() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.lastProgressAt = time.Now()
	c.deadlockAlertSent = false
}

// IsDeadlockAlertSent returns whether a deadlock alert has been sent since the last progress.
// Used by MetricsAlerter to avoid alert spam (GH-849).
func (c *Controller) IsDeadlockAlertSent() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.deadlockAlertSent
}

// MarkDeadlockAlertSent marks that a deadlock alert has been sent.
// Called by MetricsAlerter after firing a deadlock alert (GH-849).
func (c *Controller) MarkDeadlockAlertSent() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.deadlockAlertSent = true
}

// ScanExistingPRs scans for open PRs created by Pilot and restores their state.
// This should be called on startup to track PRs that were created before the current session.
func (c *Controller) ScanExistingPRs(ctx context.Context) error {
	c.log.Info("scanning for existing Pilot PRs",
		"owner", c.owner,
		"repo", c.repo,
	)

	prs, err := c.ghClient.ListPullRequests(ctx, c.owner, c.repo, "open")
	if err != nil {
		return fmt.Errorf("failed to list PRs: %w", err)
	}

	c.log.Debug("found open PRs", "total", len(prs))

	restored := 0
	for _, pr := range prs {
		// Filter for Pilot branches (pilot/GH-*)
		if !strings.HasPrefix(pr.Head.Ref, "pilot/GH-") {
			c.log.Debug("skipping non-Pilot PR",
				"pr", pr.Number,
				"branch", pr.Head.Ref,
			)
			continue
		}

		// Extract issue number from branch name
		var issueNum int
		if _, err := fmt.Sscanf(pr.Head.Ref, "pilot/GH-%d", &issueNum); err != nil {
			c.log.Warn("failed to parse branch name", "branch", pr.Head.Ref, "error", err)
			continue
		}

		// Skip PRs already tracked via RestoreState — OnPRCreated would clobber
		// their persisted stage (e.g. StageWaitingCI) back to StagePRCreated and
		// reset CIWaitStartedAt, making CI timers restart from zero after every
		// Pilot restart. RestoreState is authoritative for PRs in SQLite; this
		// scan only registers genuine orphans (PRs created while Pilot was down).
		c.mu.RLock()
		_, alreadyTracked := c.activePRs[pr.Number]
		c.mu.RUnlock()
		if alreadyTracked {
			c.log.Debug("skipping already-tracked PR in scan", "pr", pr.Number, "branch", pr.Head.Ref)
			continue
		}
		if c.recentlyEvictedForPersistFailure(pr.Number) {
			c.log.Debug("skipping PR recently evicted for persist failure", "pr", pr.Number, "branch", pr.Head.Ref)
			continue
		}

		c.log.Info("restoring Pilot PR for tracking",
			"pr", pr.Number,
			"branch", pr.Head.Ref,
			"sha", ShortSHA(pr.Head.SHA),
			"issue", issueNum,
		)

		// Register PR via existing mechanism
		c.OnPRCreated(pr.Number, pr.HTMLURL, issueNum, pr.Head.SHA, pr.Head.Ref, "")
		if updatedAt, err := time.Parse(time.RFC3339, pr.UpdatedAt); err == nil {
			c.seedAdoptedCIWaitClock(pr.Number, updatedAt)
		}
		c.metrics.RecordOrphanPRRegistered("startup_scan")
		restored++
	}

	c.log.Info("completed PR scan", "restored", restored, "env", c.config.EnvironmentName())
	return nil
}

// startReconciler runs a periodic loop that calls reconcileOrphanPRs once per
// minute. It is launched as a goroutine by Run and exits when ctx is cancelled.
func (c *Controller) startReconciler(ctx context.Context) {
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			c.reconcileOrphanPRs(ctx)
		}
	}
}

// reconcileOrphanPRs lists all open pilot/ PRs and registers any that are not
// currently tracked in activePRs. A PR is orphaned when OnPRCreated was never
// fired — e.g. the executor returned pr_url="" or the poller gate filtered it.
// The function is idempotent and safe to call concurrently with processAllPRs.
func (c *Controller) reconcileOrphanPRs(ctx context.Context) {
	if c.rateLimitCooldownActive() {
		return
	}
	// GH-4391: PriorityBackground consumer — see ScanRecentlyMergedPRsWithWindow.
	if !c.backgroundScanAllowed("orphan_pr_sweep") {
		return
	}

	prs, err := c.ghClient.ListPullRequests(ctx, c.owner, c.repo, "open")
	if err != nil {
		var rlErr *github.RateLimitError
		if errors.As(err, &rlErr) {
			wait := c.enterRateLimitCooldown(rlErr.RetryAfter)
			c.log.Warn("reconciler: GitHub rate limit hit, pausing orphan-PR sweep until cooldown elapses",
				"cooldown", wait, "error", err)
			return
		}
		c.log.Warn("reconciler: failed to list open PRs", "error", err)
		return
	}

	// GH-5425: openPRs is the set of currently open PR numbers, used below to
	// prune closedOriginSkip entries for PRs that have since closed — without
	// this the memo map would grow forever instead of staying bounded to
	// open PRs.
	openPRs := make(map[int]struct{}, len(prs))
	for _, pr := range prs {
		openPRs[pr.Number] = struct{}{}
	}

	// GH-5430: revalidate closedOriginSkip memos every closedOriginRecheckCadence
	// ticks, before the main loop below, so a memo dropped here (origin issue
	// reopened) is re-evaluated for registration in this same tick rather than
	// waiting for the next one.
	c.mu.Lock()
	c.reconcileTick++
	tick := c.reconcileTick
	c.mu.Unlock()
	if tick%closedOriginRecheckCadence == 0 {
		c.revalidateClosedOriginSkip(ctx)
	}

	for _, pr := range prs {
		if !strings.HasPrefix(pr.Head.Ref, "pilot/GH-") {
			continue
		}

		c.mu.RLock()
		_, tracked := c.activePRs[pr.Number]
		c.mu.RUnlock()
		if tracked {
			// GH-5425: the PR left the untracked set this memo applies to —
			// drop it so a future untracked PR reusing this number is never
			// blocked by a stale skip decision.
			c.clearClosedOriginSkip(pr.Number)
			continue
		}
		if c.recentlyEvictedForPersistFailure(pr.Number) {
			c.log.Debug("reconciler: skipping PR recently evicted for persist failure", "pr", pr.Number, "branch", pr.Head.Ref)
			continue
		}

		// GH-5927: one resolver decides the issue — closing reference first,
		// then a live fix issue (registry/claim), then the branch number —
		// and drops a dead fix issue's registry entry.
		adopted := c.resolveAdoptedIssueNumber(ctx, pr)
		issueNum := adopted.BranchIssue
		if adopted.Number <= 0 {
			continue
		}

		// GH-3784: adopting an orphan PR within the 60s sweep interval is the
		// self-heal working as designed, not an anomaly — log at Info.
		c.log.Info("reconciler: adopting untracked open PR",
			"pr", pr.Number,
			"branch", pr.Head.Ref,
			"issue", adopted.Number,
			"source", adopted.Source,
		)

		if adopted.Source != adoptSourceBranch {
			if adopted.ViaFixIssue {
				c.log.Info("reconciler: orphan PR belongs to a fix issue on a borrowed origin branch — registering under the fix issue",
					"pr", pr.Number, "branch", pr.Head.Ref, "origin_issue", issueNum, "fix_issue", adopted.Number,
				)
				c.OnPRCreatedForFixIssue(pr.Number, pr.HTMLURL, adopted.Number, issueNum, pr.Head.SHA, pr.Head.Ref, "")
			} else {
				c.OnPRCreated(pr.Number, pr.HTMLURL, adopted.Number, pr.Head.SHA, pr.Head.Ref, "")
			}
			if updatedAt, err := time.Parse(time.RFC3339, pr.UpdatedAt); err == nil {
				c.seedAdoptedCIWaitClock(pr.Number, updatedAt)
			}
			c.metrics.RecordOrphanPRRegistered("reconciler")
			// GH-5425: this PR just became tracked — drop any stale skip
			// memo from an earlier tick so a future untracked reuse of this
			// PR number isn't blocked by it.
			c.clearClosedOriginSkip(pr.Number)
			continue
		}

		// GH-5425: a prior tick already confirmed the branch-derived origin
		// issue is closed and no fix-issue record exists for this PR — skip
		// the GetIssue call and the Warn log this tick, logging at Debug
		// instead, so a wedged PR costs one GetIssue call and one Warn for
		// its entire lifetime rather than one of each every 60s.
		if rec, ok := c.closedOriginSkipDecision(pr.Number); ok {
			c.log.Debug("reconciler: origin issue is closed and no fix-issue record exists — skip decision already memoized, not re-querying GitHub",
				"pr", pr.Number, "branch", pr.Head.Ref, "origin_issue", rec.originIssue, "decided_at", rec.decidedAt,
			)
			continue
		}

		// GH-5421: neither lookup found a fix issue for this branch. Before
		// registering under the branch-derived origin issue O, confirm O is
		// still open — a closed O with no fix record is exactly the second
		// gap this issue closes (a daemon restart can lose the in-process
		// registry between spawn and this sweep, and HasSpawnedFixForPR never
		// matches this PR's own number). Registering here would attach the
		// eventual merge comment to a closed, unrelated issue while the real
		// fix issue (if one exists) stays stuck in-progress — better to skip
		// and let a human investigate than silently mis-attribute the PR.
		if issue, err := c.ghClient.GetIssue(ctx, c.owner, c.repo, issueNum); err != nil {
			c.log.Warn("reconciler: failed to verify origin issue state, registering under branch-derived issue",
				"pr", pr.Number, "branch", pr.Head.Ref, "origin_issue", issueNum, "error", err)
		} else if issue != nil && issue.State == github.StateClosed {
			c.log.Warn("reconciler: origin issue is closed and no fix-issue record exists — skipping registration rather than attaching this PR to a closed issue",
				"pr", pr.Number, "branch", pr.Head.Ref, "origin_issue", issueNum,
			)
			// GH-5425: memoize the decision so later ticks skip straight to
			// the Debug log above instead of repeating this GetIssue+Warn.
			c.recordClosedOriginSkip(pr.Number, issueNum)
			continue
		}

		c.OnPRCreated(pr.Number, pr.HTMLURL, issueNum, pr.Head.SHA, pr.Head.Ref, "")
		if updatedAt, err := time.Parse(time.RFC3339, pr.UpdatedAt); err == nil {
			c.seedAdoptedCIWaitClock(pr.Number, updatedAt)
		}
		c.metrics.RecordOrphanPRRegistered("reconciler")
		c.clearClosedOriginSkip(pr.Number)
	}

	// GH-5425: bound closedOriginSkip to currently open PRs — a memoized PR
	// that has since closed is no longer in openPRs, so its entry would
	// otherwise linger forever.
	c.pruneClosedOriginSkip(openPRs)
}

// backstopCheckReleaseMissing is the scanner-side counterpart to afterTagCreated's
// verification (GH-3927). A hot-upgrade restart kills afterTagCreated's in-flight
// goroutine, and autopilot_pr_state rows are deleted on completion by design, so
// there is no persistence to resume verification from — this backstop re-derives
// it from GitHub state alone during ScanRecentlyMergedPRs's already-tagged branch.
// Fires (through the shared alertedMissingReleases dedup) when: publish mode is
// "workflow" or "api" (both expect a GitHub Release to exist — "tag_only" never
// does), verification is enabled, the merge is older than VerifyTimeout, and no
// GitHub Release exists for tag. Known limitation: only covers gaps up to
// MergedPRScanWindow (default 30m) after the goroutine would have fired, since
// that is how far back this scan looks.
func (c *Controller) backstopCheckReleaseMissing(ctx context.Context, rel *ReleaseConfig, prNumber, issueNumber int, tag string, mergedAt time.Time) {
	if rel == nil || !rel.VerifyReleaseEnabled() {
		return
	}
	mode := rel.PublishMode()
	if mode != ReleasePublishWorkflow && mode != ReleasePublishAPI {
		return
	}
	timeout := rel.VerifyTimeout
	if timeout <= 0 {
		timeout = releasePollTimeout
	}
	if time.Since(mergedAt) <= timeout {
		return
	}
	release, err := c.ghClient.GetReleaseByTag(ctx, c.owner, c.repo, tag)
	if err != nil {
		c.log.Warn("backstop: failed to check release for already-tagged PR, skipping",
			"pr", prNumber, "tag", tag, "error", err)
		return
	}
	if release != nil {
		return
	}
	c.fireReleaseMissingAlert(c.owner, c.repo, tag, prNumber, issueNumber, timeout)
}

// StartupMergedPRLookback is the lookback window ScanRecentlyMergedPRsWithWindow
// uses for the one-time startup catch-up sweep (TASK-399/GH-4209), instead of
// the periodic loop's config.MergedPRScanWindow (default 30m). ListPullRequests
// already fetches the full closed-PR list regardless of window (up to 5 000 PRs
// across pages) — widening this only changes the in-memory cutoff filter below,
// not the GitHub call volume (mem-048).
const StartupMergedPRLookback = 30 * 24 * time.Hour

// startupScanCursorBuffer pads the "time since last startup scan" window
// computed by ScanRecentlyMergedPRsAtStartup, to tolerate scheduler jitter
// and clock skew between restarts — a merge that landed in the few minutes
// before the previous startup scan must not be silently dropped by an
// overly tight shrink.
const startupScanCursorBuffer = 10 * time.Minute

// ScanRecentlyMergedPRsAtStartup is the startup catch-up entry point
// (TASK-399/GH-4209, cheapened by GH-4391). A hardcoded StartupMergedPRLookback
// forces every restart to re-walk a wide catch-up window even when the
// daemon was down for only a few minutes; instead this shrinks the effective
// window to "time since this repo's last successful startup scan" (persisted
// via stateStore metadata) whenever that's narrower than configuredWindow.
// ListPullRequests always fetches the full closed-PR list regardless of
// window (mem-048), so this doesn't change GitHub call volume by itself —
// what it does is keep the in-memory scan (and everything it triggers:
// self-heal, board write-back, release checks) proportional to actual
// downtime instead of always re-processing configuredWindow worth of merges,
// and it keeps ScanRecentlyMergedPRsWithWindow's PriorityBackground gate
// (GH-4391) cheap to skip when the rate budget is already tight right after
// boot.
//
// The cursor only advances when the scan actually ran. If the rate-budget
// floor gate skipped it (see backgroundScanAllowed), the next attempt must
// keep computing from the old cursor — advancing it here would wrongly
// assume this restart's scan happened and shrink the next attempt's window
// past merges that were never actually scanned.
func (c *Controller) ScanRecentlyMergedPRsAtStartup(ctx context.Context, configuredWindow time.Duration) error {
	cursorKey := "startup_merged_pr_scan_cursor:" + c.repoKey()
	effectiveWindow := configuredWindow
	if c.stateStore != nil {
		if raw, err := c.stateStore.GetMetadata(cursorKey); err == nil && raw != "" {
			if lastScan, perr := time.Parse(time.RFC3339, raw); perr == nil {
				if since := time.Since(lastScan) + startupScanCursorBuffer; since < effectiveWindow {
					effectiveWindow = since
				}
			}
		}
	}

	// Snapshot the gate decision before scanning: ScanRecentlyMergedPRsWithWindow
	// re-checks it internally (that's the single source of truth for the
	// skip WARN/metric), but we need to know here whether to advance the
	// cursor once it returns.
	willScan := c.rateBudget.Allow(ghbudget.PriorityBackground)

	if err := c.ScanRecentlyMergedPRsWithWindow(ctx, effectiveWindow); err != nil {
		return err
	}

	if willScan && c.stateStore != nil {
		if err := c.stateStore.SaveMetadata(cursorKey, time.Now().UTC().Format(time.RFC3339)); err != nil {
			c.log.Warn("failed to persist startup merged-PR scan cursor", "error", err)
		}
	}
	return nil
}

// ScanRecentlyMergedPRs scans for Pilot PRs that were merged externally, using
// the configured MergedPRScanWindow. This catches PRs that need release
// triggering but were merged outside of autopilot (e.g. via `gh pr merge` or
// the GitHub UI). Called periodically from the Run loop; see
// ScanRecentlyMergedPRsWithWindow for the startup catch-up sweep.
func (c *Controller) ScanRecentlyMergedPRs(ctx context.Context) error {
	scanWindow := c.config.MergedPRScanWindow
	if scanWindow == 0 {
		scanWindow = 30 * time.Minute // Default fallback
	}
	return c.ScanRecentlyMergedPRsWithWindow(ctx, scanWindow)
}

// ScanRecentlyMergedPRsWithWindow is ScanRecentlyMergedPRs with an explicit
// lookback window. TASK-399/GH-4209: startup wiring calls this directly with
// StartupMergedPRLookback (a wide catch-up sweep, not the periodic 30-min
// scanWindow) so a merge that happened while the daemon was down — or before
// the last restart — still self-heals its execution row instead of leaving it
// permanently red in HISTORY.
func (c *Controller) ScanRecentlyMergedPRsWithWindow(ctx context.Context, scanWindow time.Duration) error {
	// GH-4391: this is a PriorityBackground consumer — skip when the shared
	// rate-budget floor is engaged so the little headroom that's left goes
	// to pollers and active-PR CI watches instead. Returning nil (not an
	// error) matches rateLimitCooldownActive's early-return below and avoids
	// a spurious "failed to scan merged PRs" WARN at the call site.
	if !c.backgroundScanAllowed("merged_pr_scan") {
		return nil
	}

	// Run the scan unconditionally — it covers self-heal + merge metrics even when
	// neither auto-release nor board sync is enabled (e.g. a plain GH-issue-source
	// deployment). Internal gates below handle release-trigger and board-writeback
	// per-mode; both are idempotent so duplicate calls are safe.
	// releaseEnabled means "release configured at any trigger cadence" — a
	// PR under on_scope_close/on_schedule still needs the self-heal/board
	// bookkeeping above and the hold check below, not just on_merge (GH-3989).
	releaseEnabled := c.releaseConfigured()
	boardEnabled := c.boardSync != nil && c.doneStatus != ""
	rel := c.resolvedRelease()

	if scanWindow == 0 {
		scanWindow = 30 * time.Minute // Default fallback
	}

	c.log.Info("scanning for recently merged Pilot PRs",
		"owner", c.owner,
		"repo", c.repo,
		"window", scanWindow,
	)

	// List closed PRs
	prs, err := c.ghClient.ListPullRequests(ctx, c.owner, c.repo, "closed")
	if err != nil {
		return fmt.Errorf("failed to list closed PRs: %w", err)
	}

	c.log.Debug("found closed PRs", "total", len(prs))

	// TASK-399/GH-4209: orphan-running reconcile piggybacks on this scan's
	// already-fetched PR list — no extra GitHub call (mem-048). Considers the
	// full unfiltered list (not scanWindow-cut) since an orphaned running row
	// can predate this scan's window; runs every tick regardless of
	// releaseEnabled/boardEnabled since it only touches self-heal bookkeeping.
	c.sweepOrphanedRunningExecutions(prs)

	cutoff := time.Now().Add(-scanWindow)
	c.recordMergesInLedger(prs, cutoff)
	triggered := 0

	for _, pr := range prs {
		// Filter for Pilot branches (pilot/GH-* or pilot/*), or human-authored
		// PRs when release.tag_human_merges is enabled (GH-3928). rel.TagHumanMerges
		// is only read when releaseEnabled is true, which guarantees rel != nil
		// (releaseConfigured short-circuits on a nil rel).
		isPilotPR := strings.HasPrefix(pr.Head.Ref, "pilot/")
		tagHuman := releaseEnabled && rel.TagHumanMerges
		if !isPilotPR && !tagHuman {
			continue
		}

		// Human PRs only count toward releases when merged into the default
		// branch — merges into feature/integration branches are silently
		// skipped here rather than escalated later by guardReleaseSHAReachable.
		if !isPilotPR && pr.Base.Ref != c.resolveMainBranchName() {
			continue
		}

		// Must be merged (not just closed). GH-7304: the GitHub list-PRs
		// endpoint doesn't send `merged`, so in production this skips every PR
		// and the steps below (merge metrics, board, alerts, releases) never
		// run; recordMergesInLedger above writes the ledger. Do not change this
		// to MergedAt on its own: that would start all of those steps at once.
		if !pr.Merged {
			continue
		}

		// Check if merged within scan window
		// MergedAt is RFC3339 format string
		if pr.MergedAt == "" {
			continue
		}
		mergedAt, err := time.Parse(time.RFC3339, pr.MergedAt)
		if err != nil {
			c.log.Warn("failed to parse MergedAt", "pr", pr.Number, "merged_at", pr.MergedAt, "error", err)
			continue
		}
		if mergedAt.Before(cutoff) {
			continue
		}

		// Extract issue number from the branch name, falling back to the PR
		// body's "Closes #N" / "Parent: GH-N" markers (TASK-399/GH-4209) when
		// the PR wasn't opened on a literal "pilot/GH-N" branch.
		issueNum := resolveIssueNumFromPR(pr)

		// GH-4872: a pilot/GH-* PR merged into a base other than the default
		// branch is a stacked/mis-based PR — the content did not land on the
		// branch "delivered" implies. Skip the delivered bookkeeping
		// (self-heal, monitor, board, release-triggering) entirely and alert
		// instead; mirrors the human-PR check above (isPilotPR guard, this
		// loop) now applied to Pilot's own PRs too.
		if isPilotPR {
			if defaultBranch := c.resolveMainBranchName(); pr.Base.Ref != defaultBranch {
				c.log.Warn("scanner: pilot PR merged into non-default base — not marking issue delivered",
					"pr", pr.Number, "issue", issueNum, "target_branch", pr.Base.Ref, "default_branch", defaultBranch)
				c.alertBaseMismatchOnce(pr.Number, issueNum, pr.Base.Ref, defaultBranch, true)
				c.postBasePivotComment(ctx, issueNum, pr.Number, pr.Base.Ref, defaultBranch)
				continue
			}
		}

		// Record merge metrics BEFORE the activePRs/release-exists skip gates
		// below — those gates exist to avoid duplicate release triggering, but
		// the metric must fire on every discovered merged Pilot PR regardless
		// of whether a release tag already exists or whether autopilot tracked
		// the PR through creation. recordMergeSuccess is idempotent via
		// recordedMerges so handleMerging + scanner can both call it.
		// Use pr.CreatedAt for a meaningful time-to-merge sample; fall back to
		// mergedAt so the histogram still records on PRs missing CreatedAt.
		// GH-3928: gated on isPilotPR — human merges must not pollute merge
		// metrics, execution self-heal, or the board.
		if isPilotPR {
			createdAt, _ := time.Parse(time.RFC3339, pr.CreatedAt)
			if createdAt.IsZero() {
				createdAt = mergedAt
			}
			c.recordMergeSuccess(&PRState{PRNumber: pr.Number, CreatedAt: createdAt})

			// TASK-352: Self-heal execution records for externally-merged PRs (gh pr
			// merge / GitHub UI). These never pass through handleMerging, so their
			// "failed" rows would otherwise never flip to "completed". Like
			// recordMergeSuccess above, this fires before the release-tag/activePRs skip
			// gates because the heal must happen on every discovered merged Pilot PR.
			c.completeHeldExecutionAfterMerge(issueNum, pr.Head.Ref, pr.HTMLURL) // GH-6989
			c.selfHealForPR(ctx, issueNum, pr.HTMLURL)

			// TASK-399/GH-4209, GH-4511: defensive fallback heal, matching
			// directly on the row's own already-stamped pr_url instead of
			// going through task_id/project_path. Originally gated on
			// issueNum == 0 (only ran as a last resort when branch-prefix/body
			// marker resolution failed entirely), but selfHealForPR's
			// task_id+project_path-scoped heal can also silently miss when
			// issueNum resolves fine yet the matching executions row belongs
			// to a different project_path (multi-project shared DB) or
			// otherwise isn't found by the scoped query — recordMergeSuccess
			// above has already counted the merge live regardless, so a row
			// left un-healed here permanently disappears from
			// GetLifetimePRCountersFromExecutions and desyncs the lifetime
			// gauge from the session counter across a restart (GH-4511 "1236
			// vs 3" miss). Now always attempted: idempotent (only touches
			// non-completed/backfill-eligible rows) and cheap (single
			// pr_url-keyed query), so running it unconditionally alongside
			// selfHealForPR is safe.
			if c.evalStore != nil {
				if err := c.evalStore.SelfHealExecutionByPRURL(pr.HTMLURL); err != nil {
					c.log.Warn("selfHealForPR: pr_url fallback heal failed", "pr", pr.Number, "error", err)
				}
			}

			// TASK-399/GH-4209: mirror handleMerging's monitor sync
			// (controller.go:1962, GH-1336) so an externally-merged PR also
			// retires its QUEUE card instead of leaving a stale in-memory
			// Monitor entry behind.
			if c.monitor != nil && issueNum > 0 {
				c.monitor.Complete(fmt.Sprintf("GH-%d", issueNum), pr.HTMLURL)
			}

			// TASK-356 #2: board write-back for externally-merged PRs. Large PRs that
			// hit the stage approval-misconfig (require_approval=true + approval disabled)
			// are merged manually (`gh pr merge` / GitHub UI) and never pass through
			// handleMerging, so their board card stays stuck "In Review". Move it to Done
			// here, mirroring the on-merge write-back in handleMerging. Like
			// recordMergeSuccess/selfHealForPR above, this fires on every discovered merged
			// Pilot PR (before the release-tag/activePRs skip gates) and is independent of
			// whether release is enabled. UpdateProjectItemStatus is idempotent and silently
			// skips issues that aren't on the board.
			if boardEnabled && issueNum > 0 {
				if nodeID, nodeErr := c.ghClient.GetIssueNodeID(ctx, c.owner, c.repo, issueNum); nodeErr != nil {
					c.log.Warn("board sync on external merge: failed to resolve issue node id",
						"pr", pr.Number, "issue", issueNum, "error", nodeErr)
				} else if err := c.boardSync.UpdateProjectItemStatus(ctx, nodeID, c.doneStatus); err != nil {
					c.log.Warn("board sync on external merge failed",
						"pr", pr.Number, "issue", issueNum, "error", err)
					c.alertBoardSyncScopeFailureOnce(err)
				}
			}
		}

		// Everything below is release-triggering machinery — skip it entirely when
		// release is disabled (the scan may be running for board sync alone).
		if !releaseEnabled {
			continue
		}

		// GH-3990: skip a merged PR that is a pending/in-flight scope-release
		// member — the carrier will tag it. This closes the window where the
		// scope has already completed (issue+parent closed, so heldByScope
		// would fail open) and the scanner would otherwise cut a redundant
		// per-merge tag for it ahead of the carrier.
		if c.stateStore != nil {
			if pending, err := c.stateStore.ScopeMemberPending(c.repoKey(), pr.Number); err != nil {
				c.log.Warn("failed to check scope-member pending state, will track to be safe",
					"pr", pr.Number, "error", err)
			} else if pending {
				c.log.Debug("skipping PR: member of a pending/in-flight scope release", "pr", pr.Number)
				continue
			}
		}

		// Skip if already tracked in activePRs (avoid duplicate processing)
		c.mu.RLock()
		_, alreadyTracked := c.activePRs[pr.Number]
		c.mu.RUnlock()
		if alreadyTracked {
			continue
		}

		// GH-4312: skip a PR whose persisted row is already terminal 'failed' —
		// e.g. a post-merge CI failure (handlePostMergeCI's CIFailure branch
		// marks StageFailed before draining). RestoreState intentionally does
		// NOT reload 'failed' rows into activePRs, so the in-memory gate above
		// cannot catch this after a daemon restart. Without this check the scan
		// would re-register the PR at StagePostMergeCI (no release tag exists —
		// CI never passed) and re-enter CIFailure on the very next tick,
		// respawning a fix issue forever.
		if c.stateStore != nil {
			if persisted, err := c.stateStore.GetPRState(c.repoKey(), pr.Number); err != nil {
				c.log.Warn("failed to check persisted PR state for terminal-failed guard, will track to be safe",
					"pr", pr.Number,
					"error", err,
				)
			} else if persisted != nil && persisted.Stage == StageFailed {
				c.log.Debug("skipping PR: persisted state is terminal failed", "pr", pr.Number)
				continue
			}
		}

		// B3 (TASK-309): activePRs is in-memory only. After a daemon restart a PR
		// can be persisted at stage='releasing' yet be absent from activePRs, so the
		// in-memory gate above would re-register and re-trigger the release on every
		// scan. Consult the persistent state: if a recent 'releasing' row exists, the
		// release is already in flight — skip it. Stale rows (age past
		// releasingStaleThreshold) are intentionally NOT skipped so a genuinely
		// wedged release can be re-driven.
		if c.stateStore != nil {
			if age, found, err := c.stateStore.PersistedReleasingAge(c.repoKey(), pr.Number); err != nil {
				c.log.Warn("failed to check persisted releasing state, will track to be safe",
					"pr", pr.Number,
					"error", err,
				)
			} else if found && age < releasingStaleThreshold {
				c.log.Debug("skipping PR: release already in flight (persisted at releasing)",
					"pr", pr.Number,
					"age", age,
				)
				continue
			}
		}

		// Skip if this merge commit already has a release tag.
		// GitHub releases set target_commitish to the branch ref ("main"), not the merge
		// SHA, so the former map-based check was unreliable. GetTagForSHA (same primitive
		// handleReleasing uses) is the reliable check.
		if pr.MergeCommitSHA != "" {
			existingTag, tagErr := c.ghClient.GetTagForSHA(ctx, c.owner, c.repo, pr.MergeCommitSHA)
			if tagErr != nil {
				c.log.Warn("failed to check existing tag for PR, will track to be safe",
					"pr", pr.Number,
					"merge_sha", ShortSHA(pr.MergeCommitSHA),
					"error", tagErr,
				)
			} else if existingTag != "" {
				c.log.Debug("skipping PR: merge commit already tagged",
					"pr", pr.Number,
					"merge_sha", ShortSHA(pr.MergeCommitSHA),
					"tag", existingTag,
				)
				c.backstopCheckReleaseMissing(ctx, rel, pr.Number, issueNum, existingTag, mergedAt)
				continue
			}
		}

		if isPilotPR {
			c.log.Info("found merged Pilot PR needing release",
				"pr", pr.Number,
				"branch", pr.Head.Ref,
				"merged_at", mergedAt,
				"merge_sha", ShortSHA(pr.MergeCommitSHA),
			)
		} else {
			c.log.Info("found merged human PR needing release",
				"pr", pr.Number,
				"branch", pr.Head.Ref,
				"title", pr.Title,
			)
		}

		// GH-3989: on_scope_close/on_schedule may hold this PR instead of
		// registering it at StageReleasing. Held PRs are simply skipped here —
		// no StageReleasing registration — since they're fully reconstructable
		// from GitHub once the scope/schedule fires.
		if action, scopeKey, scopeTitle := c.releaseActionFor(ctx, issueNum); action == releaseActionHold {
			c.log.Info("holding merged PR for scope release (scan)",
				"pr", pr.Number, "scope", scopeKey, "scope_title", scopeTitle,
			)
			continue
		}

		// Create PR state and trigger release
		prState := &PRState{
			PRNumber:        pr.Number,
			PRURL:           pr.HTMLURL,
			IssueNumber:     issueNum,
			BranchName:      pr.Head.Ref,
			HeadSHA:         pr.MergeCommitSHA,
			CreatedAt:       time.Now(),
			EnvironmentName: c.config.EnvironmentName(),
			PRTitle:         pr.Title,
			TargetBranch:    pr.Base.Ref,
		}
		// GH-3994: require_ci must gate scan-recovery the same way it now gates
		// checkExternalMergeOrClose — route through StagePostMergeCI instead of
		// registering directly at StageReleasing with an assumed CISuccess.
		if rel.RequireCI {
			prState.Stage = StagePostMergeCI
			prState.PostMergeSHA = pr.MergeCommitSHA
			prState.PostMergeCIStartedAt = time.Now()
		} else {
			prState.Stage = StageReleasing
			prState.CIStatus = CISuccess // Assume CI passed if merged
		}

		// Register and trigger release
		c.mu.Lock()
		c.activePRs[pr.Number] = prState
		c.mu.Unlock()
		// prState is now published in activePRs, so a concurrent ProcessPR or
		// webhook could already hold the pointer — persist under prState.mu per
		// the caller-holds-the-lock contract (mirrors OnPRCreated).
		prState.mu.Lock()
		c.persistPRState(prState)
		prState.mu.Unlock()

		triggered++
	}

	c.log.Info("completed merged PR scan",
		"triggered", triggered,
		"window", scanWindow,
	)

	return nil
}

// Run starts the autopilot processing loop.
// It continuously processes all active PRs until context is cancelled.
func (c *Controller) Run(ctx context.Context) error {
	c.log.Info("autopilot controller started",
		"env", c.config.EnvironmentName(),
		"poll_interval", c.config.CIPollInterval,
		"ci_timeout", c.config.CIWaitTimeout,
		"auto_merge", c.config.AutoMerge,
		"release_enabled", c.resolvedRelease() != nil && c.resolvedRelease().Enabled,
	)

	// GH-5541: stamp liveness at loop start so the tick-stale alert measures
	// from here even if the first tick never completes.
	c.metrics.RecordTick(time.Now())

	// Dynamic poll interval settings
	basePollInterval := c.config.CIPollInterval
	fastPollInterval := 10 * time.Second
	idlePollInterval := 60 * time.Second
	currentInterval := basePollInterval

	// GH-3113: Periodic reconciliation loop — registers orphan PRs that OnPRCreated missed.
	go c.startReconciler(ctx)

	// GH-2251: Periodic scan for externally-merged PRs.
	// Use half the scan window as the interval so merges are detected well within the window.
	mergedScanInterval := c.config.MergedPRScanWindow / 2
	if mergedScanInterval < 5*time.Minute {
		mergedScanInterval = 5 * time.Minute
	}
	mergedScanTicker := time.NewTicker(mergedScanInterval)
	defer mergedScanTicker.Stop()

	// GH-3939: Periodic epic-parent reconciliation. maybeCloseParentIssue only
	// fires reactively (when a sibling's own PR merges) and recoverStaleParentIssues
	// only runs once at startup, so a parent left behind by any other close path
	// (e.g. a child closed out-of-band) would otherwise never be revisited. This
	// ticker sweeps every open decomposed parent each poll cycle.
	epicParentTicker := time.NewTicker(basePollInterval)
	defer epicParentTicker.Stop()

	// GH-5770: opt-in stale pilot/* branch sweep. A nil channel never fires, so
	// the select case is inert when disabled. Run starts after the startup
	// merged-PR catch-up scan, so the boot sweep below runs after it.
	var staleBranchC <-chan time.Time
	if c.config.StaleBranchSweep && c.branchSweepClient == nil {
		c.log.Warn("stale_branch_sweep is enabled but no branch-sweep client is wired — sweep stays off")
	} else if c.config.StaleBranchSweep {
		staleBranchTicker := time.NewTicker(c.staleBranchSweepInterval())
		defer staleBranchTicker.Stop()
		staleBranchC = staleBranchTicker.C
		go c.sweepStaleBranches(ctx)
	}

	ticker := time.NewTicker(currentInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			c.log.Info("autopilot controller stopping")
			return ctx.Err()
		case <-mergedScanTicker.C:
			// GH-2251: Periodically scan for externally-merged PRs that
			// were never tracked by autopilot (e.g. merged via gh pr merge).
			if err := c.ScanRecentlyMergedPRs(ctx); err != nil {
				c.log.Warn("periodic merged PR scan failed", "error", err)
			}
		case <-staleBranchC:
			go c.sweepStaleBranches(ctx)
		case <-epicParentTicker.C:
			// GH-5657: the reconcilers run off the loop. Run inline, one slow
			// GitHub call here starved processAllPRs for 57 minutes.
			go c.runEpicParentPass(ctx)
		case <-ticker.C:
			c.processAllPRs(ctx)

			// Adjust interval based on active PR states
			newInterval := idlePollInterval
			activePRs := c.GetActivePRs()
			for _, pr := range activePRs {
				if pr.Stage == StageWaitingCI || pr.Stage == StagePRCreated {
					newInterval = fastPollInterval
					break
				}
			}

			// Update ticker interval if it changed
			if newInterval != currentInterval {
				c.log.Debug("adjusting poll interval",
					"old_interval", currentInterval,
					"new_interval", newInterval,
					"active_prs", len(activePRs),
				)
				ticker.Reset(newInterval)
				currentInterval = newInterval
			}
		}
	}
}

// epicParentSteps returns the reconcilers of one epic-parent pass, in order.
func (c *Controller) epicParentSteps() []epicParentStep {
	if c.epicParentStepsFn != nil {
		return c.epicParentStepsFn()
	}
	return []epicParentStep{
		// GH-3939: poll-cycle epic-parent auto-close sweep.
		{"reconcileEpicParents", c.reconcileEpicParents},
		// GH-3990: sweep closed epics that completed without an enqueued scope
		// release (daemon down at close time, or crashed between close and enqueue).
		{"reconcileClosedEpicScopes", c.reconcileClosedEpicScopes},
		// GH-3991: label-scope completion sweep — the second scope kind (sibling
		// issues sharing a "scope:<name>" label, no epic parent).
		{"reconcileLabelScopes", c.reconcileLabelScopes},
		// GH-3990: claim any scope releases now unblocked, and re-drive stale
		// 'releasing' rows with no live carrier.
		{"startPendingScopeReleases", c.startPendingScopeReleases},
		// GH-4370: heal autopilot_pr_state residue (failed/releasing rows orphaned
		// by a manual tag push that bypassed the release train) whose PR is, in
		// fact, already merged and tagged.
		{"reconcileReleaseBackfill", c.reconcileReleaseBackfill},
		// GH-4454: lane-starvation sweep — this project's lane has open
		// pilot-labeled issues but nothing queued/running.
		{"reconcileLaneStarvation", c.reconcileLaneStarvation},
		// GH-4488: board-sourcing audit — board sourcing is enabled but has open
		// labeled issues it isn't covering (absent from the board, or wrong status).
		{"reconcileUnsourcedBoardIssues", c.reconcileUnsourcedBoardIssues},
	}
}

// runEpicParentPass runs one epic-parent reconciler pass (GH-5657). Run starts
// it in its own goroutine so a slow reconciler can no longer starve
// processAllPRs: on 2026-10-13 reconcileReleaseBackfill sat in a GitHub compare
// for 57 minutes inside the Run goroutine and the controller did nothing else.
//
// Only one pass runs at a time — a tick that finds the previous pass still
// running skips (debug log). Each pass gets Config.EffectiveStageTimeout() as a
// deadline; when it fires, one WARN names the reconciler that was running and
// autopilot_epic_parent_pass_timeouts_total is incremented. Reconcilers honor
// the cancelled ctx at their next API call; one that ignores it keeps the
// inflight guard held until it returns, so passes never pile up.
//
// Decision: this does not call Metrics.RecordTick. That gauge measures
// processAllPRs; stamping it from here would hide a stuck PR loop from
// tickStaleness. The pass has its own LastEpicParentPassAt stamp.
func (c *Controller) runEpicParentPass(ctx context.Context) {
	c.epicParentMu.Lock()
	if c.epicParentInflight {
		c.epicParentMu.Unlock()
		c.log.Debug("epic-parent pass: previous pass still running, skipping")
		return
	}
	c.epicParentInflight = true
	c.epicParentMu.Unlock()

	timeout := c.config.EffectiveStageTimeout()
	passCtx, cancel := context.WithTimeout(ctx, timeout)
	started := time.Now()

	// currentStep is pass-local (not a Controller field) and never cleared, so
	// the watcher below still names the slow reconciler when it runs a moment
	// after the pass has already unwound.
	var currentStep atomic.Value
	currentStep.Store("")

	// Deadline watcher: logs at expiry even when a reconciler ignores ctx and
	// never returns. A normal finish cancels passCtx with context.Canceled,
	// which this ignores. recordTimeout is once-only because both the watcher
	// and the pass-exit defer below may call it.
	recordTimeout := sync.OnceFunc(func() {
		if passCtx.Err() != context.DeadlineExceeded || ctx.Err() != nil {
			return
		}
		c.log.Warn("epic-parent pass exceeded deadline, cancelling",
			"reconciler", currentStep.Load(),
			"elapsed", time.Since(started).Round(time.Millisecond),
			"pass_timeout", timeout,
		)
		c.metrics.RecordEpicParentPassTimeout()
	})
	stopWatch := context.AfterFunc(passCtx, recordTimeout)

	// Deferred in this order so they run: recover, clear guard, stop watcher,
	// cancel. The guard is cleared BEFORE the context is cancelled (GH-5554's
	// ordering in processPRWithDeadline): a cancel-first order lets the watcher
	// race a finished pass into a false timeout.
	defer cancel()
	defer func() {
		// GH-5784: a reconciler that honors the cancelled ctx returns within
		// microseconds of the deadline, before the AfterFunc goroutine has
		// started; stopWatch() would then win and the timeout would go unlogged
		// and uncounted. Record it here — recordTimeout is a no-op if the
		// watcher already did, or if the pass did not hit its deadline.
		recordTimeout()
		stopWatch()
	}()
	defer func() {
		c.epicParentMu.Lock()
		c.epicParentInflight = false
		c.epicParentMu.Unlock()
	}()
	defer func() {
		if r := recover(); r != nil {
			c.log.Error("epic-parent pass panicked",
				"panic", fmt.Sprint(r),
				"stack", string(debug.Stack()),
			)
		}
	}()

	for _, step := range c.epicParentSteps() {
		if passCtx.Err() != nil {
			return
		}
		currentStep.Store(step.name)
		step.run(passCtx)
	}
	c.metrics.RecordEpicParentPass(time.Now())
}

// rateLimitCooldownActive reports whether a prior GitHub primary-rate-limit
// response is still within its backoff window. GH-3784.
func (c *Controller) rateLimitCooldownActive() bool {
	c.mu.RLock()
	until := c.rateLimitedUntil
	c.mu.RUnlock()
	return time.Now().Before(until)
}

// backgroundScanAllowed reports whether a PriorityBackground GitHub consumer
// (merged-PR scan, orphan-PR sweep, reconciler evidence fetch) may proceed,
// consulting the shared rate-budget tracker (GH-4391). A nil c.rateBudget
// (floor gating not wired) always allows, matching pre-GH-4391 behavior.
//
// On the first tick the floor is engaged, logs one WARN and increments the
// RateLimitFloorEngagements metric — not on every subsequent tick while it
// stays engaged (budgetFloorSkipped latches until the floor clears), so a
// sustained low-budget window doesn't spam the log the way the pre-GH-4391
// incident's 44 unthrottled cooldown-pause WARNs did.
func (c *Controller) backgroundScanAllowed(scanName string) bool {
	if c.rateBudget.Allow(ghbudget.PriorityBackground) {
		c.mu.Lock()
		wasSkipped := c.budgetFloorSkipped
		c.budgetFloorSkipped = false
		c.mu.Unlock()
		if wasSkipped {
			c.log.Info("rate-limit budget floor cleared, resuming background scans", "scan", scanName)
		}
		return true
	}

	c.mu.Lock()
	alreadyWarned := c.budgetFloorSkipped
	c.budgetFloorSkipped = true
	c.mu.Unlock()

	if !alreadyWarned {
		c.log.Warn("skipping background scan, GitHub rate-limit budget floor engaged — pollers and active-PR CI watches are unaffected",
			"scan", scanName, "owner", c.owner, "repo", c.repo)
		c.metrics.RecordRateLimitFloorEngaged()
	}
	return false
}

// enterRateLimitCooldown records a backoff window so processAllPRs and
// reconcileOrphanPRs stop re-hitting the GitHub API on every tracked PR every
// tick and instead wait out the reported quota reset. Returns the (bounded)
// cooldown actually applied, for logging.
//
// GH-3784: PRs #3778/#3781 sat approved-and-green for 40-80 minutes because a
// sustained "API rate limit exceeded" 403 window had no backoff — every 10-60s
// tick re-fetched every tracked PR, burning the little quota headroom that
// existed and extending the outage instead of waiting it out.
func (c *Controller) enterRateLimitCooldown(retryAfter time.Duration) time.Duration {
	const minCooldown = 30 * time.Second
	const maxCooldown = 20 * time.Minute
	if retryAfter < minCooldown {
		retryAfter = minCooldown
	}
	if retryAfter > maxCooldown {
		retryAfter = maxCooldown
	}
	c.mu.Lock()
	c.rateLimitedUntil = time.Now().Add(retryAfter)
	c.mu.Unlock()
	return retryAfter
}

// processAllPRs processes all active PRs in one iteration.
func (c *Controller) processAllPRs(ctx context.Context) {
	if c.rateLimitCooldownActive() {
		c.log.Debug("processAllPRs: skipping tick, GitHub rate-limit cooldown active")
		return
	}

	// GH-5494: merged PRs have left the active set, but post-merge reviews are
	// the common case — sweep them (throttled) on every tick, including ticks
	// with no active PRs.
	defer c.sweepMergedPRReviews(ctx)

	prs := c.GetActivePRs()

	// Update active PR gauges every tick
	c.metrics.UpdateActivePRs(prs)

	// GH-5541: liveness stamp — at tick start, and again after every PR below,
	// so a long tick of healthy PRs is not mistaken for a wedged loop.
	c.metrics.RecordTick(time.Now())

	if len(prs) == 0 {
		return
	}

	c.log.Info("processing active PRs", "count", len(prs))

	for _, snap := range prs {
		if ctx.Err() != nil {
			return
		}
		if c.processPRWithDeadline(ctx, snap) {
			return
		}
		c.metrics.RecordTick(time.Now())
	}
}

// stageRun tracks one in-flight per-PR stage handler (GH-5541).
type stageRun struct {
	snap      *PRState // detached snapshot taken before the handler started
	abandoned bool     // the per-stage deadline fired; handler still running
}

// processPRWithDeadline runs processOnePR for one PR under the per-stage
// deadline (Config.StageTimeout), so a single blocked handler can no longer
// hold every other PR in the tick — GH-5541: a releasing-stage call stalled
// the loop for 57 minutes on 2026-09-30 while the rest of the controller ran.
//
// Decision: the work runs in its own goroutine and the loop stops WAITING at
// the deadline rather than trusting the handler to honor ctx. Handlers do
// honor the cancelled ctx when they make context-aware calls, but a handler
// stuck in a call that ignores it would otherwise wedge the loop all over
// again. The abandoned goroutine is tracked in stageInflight so the PR is not
// re-entered (and pr.mu not contended) until it actually returns.
//
// On expiry: one WARN naming PR, stage and elapsed time, one
// autopilot_stage_timeouts_total{stage} increment, then move on. The PR keeps
// its stage and is retried next tick. Returns true when the tick should stop
// (GitHub rate-limit cooldown entered).
func (c *Controller) processPRWithDeadline(ctx context.Context, snap *PRState) (stopTick bool) {
	prNumber := snap.PRNumber

	c.mu.Lock()
	if _, busy := c.stageInflight[prNumber]; busy {
		c.mu.Unlock()
		c.log.Debug("processAllPRs: stage handler from an earlier tick still running, skipping PR",
			"pr", prNumber, "stage", snap.Stage)
		return false
	}
	if c.stageInflight == nil {
		c.stageInflight = make(map[int]*stageRun)
	}
	run := &stageRun{snap: snap}
	c.stageInflight[prNumber] = run
	c.mu.Unlock()

	timeout := c.config.EffectiveStageTimeout()
	stageCtx, cancel := context.WithTimeout(ctx, timeout)
	started := time.Now()

	type result struct {
		stop     bool
		panicked any
		// expired: the stage deadline had already fired when the handler
		// returned. Sampled before the send on done, while cancel() has not
		// yet run (GH-5559 ordering), so it is only true for a real expiry
		// (or a cancelled parent, which the caller filters out).
		expired bool
	}
	done := make(chan result, 1) // buffered: an abandoned goroutine must never block on send
	go func() {
		// Deferred so an early return added later cannot leak the timeout
		// context. It runs after the send on done below, preserving the
		// ordering guard-delete → send → cancel (GH-5559).
		defer cancel()
		var res result
		func() {
			defer func() {
				if r := recover(); r != nil {
					// GH-5547: always log + count here. When the loop already
					// abandoned this run nobody reads done, so without this the
					// panic would vanish; when the loop is still waiting it
					// re-panics via finish(), as before the goroutine split.
					c.log.Error("autopilot stage handler panicked",
						"pr", prNumber,
						"stage", snap.Stage,
						"panic", fmt.Sprint(r),
						"stack", string(debug.Stack()),
					)
					c.metrics.RecordStagePanic(string(snap.Stage))
					res = result{panicked: r}
				}
			}()
			res = result{stop: c.processOnePR(stageCtx, snap)}
		}()
		res.expired = stageCtx.Err() != nil

		// GH-5554: release the in-flight guard BEFORE signalling done. With the
		// delete in a defer (running after the send), a caller that received
		// the result could start the next tick while the guard was still set,
		// so processPRWithDeadline skipped the PR as "busy" and per-PR counters
		// (e.g. the 404-eviction count) silently missed a tick.
		//
		// The deferred cancel() above runs AFTER this send: cancelling stageCtx
		// first lets the waiting loop wake on stageCtx.Done() before done is
		// readable and misreport a finished handler as a stage timeout.
		c.mu.Lock()
		delete(c.stageInflight, prNumber)
		c.mu.Unlock()
		done <- res
	}()

	recordTimeout := func() {
		c.log.Warn("autopilot stage exceeded deadline, moving on to next PR",
			"pr", prNumber,
			"stage", snap.Stage,
			"elapsed", time.Since(started).Round(time.Millisecond),
			"stage_timeout", timeout,
		)
		c.metrics.RecordStageTimeout(string(snap.Stage))
	}

	finish := func(r result) bool {
		// GH-5771: a handler that honors the cancelled stage ctx returns within
		// microseconds of the deadline, so the loop can find its result already
		// on done. That is still a stage timeout — the handler ran into its
		// deadline — and must be counted, not mistaken for a normal finish.
		if r.expired && ctx.Err() == nil {
			recordTimeout()
		}
		if r.panicked != nil {
			// Same outcome as before the goroutine split: a handler panic
			// propagates out of the tick.
			panic(r.panicked)
		}
		return r.stop
	}

	select {
	case r := <-done:
		return finish(r)
	case <-stageCtx.Done():
	}

	// Deadline and completion can race; prefer a finished result (finish()
	// still counts it as a timeout when the handler returned past its deadline).
	select {
	case r := <-done:
		return finish(r)
	default:
	}
	if ctx.Err() != nil {
		return false // parent context cancelled (daemon stopping), not a stage timeout
	}

	c.mu.Lock()
	run.abandoned = true
	c.mu.Unlock()

	recordTimeout()
	return false
}

// processOnePR is the per-PR body of one processAllPRs tick: fetch the PR,
// run the external-merge/close and revive checks, then ProcessPR. Returns true
// when the whole tick should stop (GitHub rate-limit cooldown entered).
func (c *Controller) processOnePR(ctx context.Context, snap *PRState) (stopTick bool) {
	c.log.Debug("checking PR",
		"pr", snap.PRNumber,
		"stage", snap.Stage,
		"ci_status", snap.CIStatus,
	)

	// TASK-324: `snap` is a detached snapshot from GetActivePRs. Re-fetch the
	// LIVE pointer by number so the pre-ProcessPR mutations below (and
	// checkExternalMergeOrClose) operate on the shared state under its mutex.
	c.mu.RLock()
	pr, ok := c.activePRs[snap.PRNumber]
	c.mu.RUnlock()
	if !ok {
		// PR was removed between snapshot and now — skip.
		return false
	}

	// Fetch PR once, use twice - cache to avoid redundant API calls
	ghPR, err := c.ghClient.GetPullRequest(ctx, c.owner, c.repo, pr.PRNumber)
	if err != nil {
		var rlErr *github.RateLimitError
		if errors.As(err, &rlErr) {
			wait := c.enterRateLimitCooldown(rlErr.RetryAfter)
			c.log.Warn("processAllPRs: GitHub rate limit hit, pausing PR processing until cooldown elapses",
				"pr", pr.PRNumber, "cooldown", wait, "error", err)
			return true
		}
		if isNotFoundError(err) {
			pr.mu.Lock()
			pr.NotFoundCount++
			notFoundCount := pr.NotFoundCount
			pr.mu.Unlock()
			if notFoundCount >= notFoundEvictionThreshold {
				c.evictNotFoundPR(pr.PRNumber)
				return false
			}
			c.log.Warn("failed to fetch PR", "pr", pr.PRNumber, "error", err, "not_found_count", notFoundCount)
			return false
		}
		c.log.Warn("failed to fetch PR", "pr", pr.PRNumber, "error", err)
		return false
	}
	pr.mu.Lock()
	pr.NotFoundCount = 0
	pr.mu.Unlock()

	// GH-5494: record any new review verdicts before the merge check
	// below can remove the PR from tracking.
	c.collectActivePRReviews(ctx, pr)

	// TASK-324: hold pr.mu around the external-merge/close check and the
	// polling-mode changes-requested read-modify-write + persist. Release it
	// BEFORE calling ProcessPR, which re-acquires pr.mu for its whole body
	// (Go's sync.Mutex is non-reentrant). Lock ordering preserved: pr.mu is
	// taken before any c.mu that checkExternalMergeOrClose→removePR acquires.
	pr.mu.Lock()
	externallyResolved := c.checkExternalMergeOrClose(ctx, pr, ghPR)
	if externallyResolved {
		pr.mu.Unlock()
		return false
	}

	// GH-4610: revive a needs-manual-rebase hold back into the pipeline
	// once its branch has moved (operator pushed a fix) — a no-op for
	// every PR not currently held in exactly that state. Must run before
	// ProcessPR, which treats StageFailed as terminal and would never
	// look at this PR again otherwise.
	c.reAdoptHeldRebasePR(ctx, pr, ghPR)

	// GH-5066 leg 2b: revive a StageFailed PR whose failure implicated
	// a non-default base once GitHub has retargeted it back to the
	// default branch — a no-op for every PR whose TargetBranch was
	// already the default (a genuine, unrelated terminal failure). Must
	// also run before ProcessPR for the same reason as reAdoptHeldRebasePR
	// above.
	c.redriveFailedPRForBaseRetarget(ctx, pr, ghPR)

	// GH-6056: poll a PR held under a CI-poll API outage on its backoff and
	// release the hold on the first good read — a no-op for every PR not
	// currently held. Also before ProcessPR, which leaves a held PR alone.
	c.redriveAPIOutageHeldPR(ctx, pr, ghPR)

	// GH-5378: revive a CI-fix-size-guard hold back into the pipeline
	// once its branch has moved — a no-op for every PR not currently
	// held in exactly that state. Must also run before ProcessPR for
	// the same reason as reAdoptHeldRebasePR above.
	c.redriveHeldPR(ctx, pr, ghPR)

	// GH-5801: same-SHA leg — revive a size-guard hold whose CI went green
	// on the held head (flaky rerun). Also before ProcessPR.
	c.redriveSizeGuardHoldOnGreen(ctx, pr, ghPR)

	// GH-6327: take back a PR held after a CI timeout with no check reported,
	// on a new head or on checks that went green. Also before ProcessPR.
	c.redriveCITimeoutHeldPR(ctx, pr, ghPR)

	// Detect changes_requested reviews in polling mode (webhook mode uses OnReviewRequested).
	// GH-5327: reviewTriggerEligible replaces the old two-stage exclusion with
	// the same include-list guard OnReviewRequested uses.
	if reviewTriggerEligible(pr.Stage) &&
		c.config.ReviewFeedback != nil && c.config.ReviewFeedback.Enabled {
		// GH-5266: ghPR is the same live fetch used above for
		// checkExternalMergeOrClose/reAdoptHeldRebasePR — reuse it so the
		// review-hold cutoff anchors on the PR's own GitHub creation time,
		// which stays correct across a reconciler re-adoption (unlike
		// pr.CreatedAt, which the reconciler resets to time.Now()).
		if c.hasChangesRequested(ctx, pr, ghPR) {
			c.log.Info("detected changes_requested review in polling mode",
				"pr", pr.PRNumber,
				"stage", pr.Stage,
			)
			pr.Stage = StageReviewRequested
			c.persistPRState(pr)
		}
	}
	pr.mu.Unlock()

	process := c.ProcessPR
	if c.processPRFn != nil {
		process = c.processPRFn
	}
	// Error already logged in ProcessPR
	_ = process(ctx, pr.PRNumber, ghPR)
	return false
}

// isNotFoundError reports whether err represents a GitHub API 404 response.
// studio-sdk's github client wraps non-2xx responses as a plain
// fmt.Errorf("API error (status %d): ...", code, msg) with no typed error to
// check via errors.As, so the status-code substring is the only signal available.
func isNotFoundError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "status 404")
}

// notFoundEvictionThreshold bounds how many consecutive 404s fetching a
// tracked PR are tolerated before the row is evicted. Guards against a stale
// or foreign PR-state row (e.g. GH-3903: rows written before repo scoping
// existed, or any future collision) driving an infinite "failed to fetch PR"
// retry loop.
const notFoundEvictionThreshold = 5

// externalCloseGraceWindow bounds how long after a PR enters tracking
// (real OnPRCreated registration, or the reconciler's adoption of an
// untracked orphan PR — both set CreatedAt to time.Now()) a single "closed"
// read from GitHub is trusted at face value. GH-4570: a PR adopted by the
// reconciler was read as closed exactly once, seconds later, and autopilot
// destructively acted on that single read (attempted branch delete, issue
// relabel) while the PR was open on GitHub the entire time — GitHub does
// not guarantee read-after-write consistency immediately after a PR is
// created (the same window saw a sibling PR 404 three times in a row on
// fresh reads). Chosen generously above the observed propagation delay.
const externalCloseGraceWindow = 5 * time.Minute

// externalCloseConfirmThreshold is how many consecutive "closed" reads,
// while still inside externalCloseGraceWindow, are required before
// checkExternalMergeOrClose believes a PR is genuinely closed and proceeds
// with the destructive close flow. Mirrors notFoundEvictionThreshold's
// tolerance for repeated 404s on the fetch path — GH-4570 applies that same
// reasoning to the closed-detection path, which previously acted on a
// single read.
const externalCloseConfirmThreshold = 3

// evictNotFoundPR drops a PR that has 404'd repeatedly from in-memory
// tracking and the persisted state store. Unlike removePR, it deliberately
// does NOT attempt remote branch cleanup: a repeated 404 means this
// controller has no verified relationship to the PR, so touching c.owner/
// c.repo's remote state based on nothing but a matching number would repeat
// the exact wrong-repo mutation this eviction exists to prevent (GH-3903).
func (c *Controller) evictNotFoundPR(prNumber int) {
	c.mu.Lock()
	prState, ok := c.activePRs[prNumber]
	var headSHA string
	if ok {
		headSHA = prState.HeadSHA
		delete(c.activePRs, prNumber)
	}
	delete(c.prFailures, prNumber)
	delete(c.recordedMerges, prNumber)
	c.mu.Unlock()

	// GH-862: mirror removePR's discovery-state cleanup so an evicted PR
	// doesn't leak an entry in ciMonitor's discovery map forever.
	if headSHA != "" {
		c.ciMonitor.ClearDiscovery(headSHA)
	}

	c.persistRemovePR(prNumber)
	c.removePRFailures(prNumber)
	c.log.Warn("evicted PR after repeated 404s fetching it — stale or foreign state-store row",
		"pr", prNumber, "repo", c.repoKey(), "threshold", notFoundEvictionThreshold)
}

// checkExternalMergeOrClose checks if a PR was merged or closed externally (by human).
// Returns true if the PR was removed from tracking, false otherwise.
// Accepts cached ghPR to avoid redundant API calls.
func (c *Controller) checkExternalMergeOrClose(ctx context.Context, prState *PRState, ghPR *github.PullRequest) bool {
	// GH-5073: snapshot the pre-transition stage once, at entry, the same
	// way ProcessPR's own transition detector does (previousStage local,
	// see the switch there) — never re-derive it from prState.Stage at the
	// recordExecutionEvent call site below. The guards immediately below
	// already return early for StagePostMergeCI/StageReleasing/StageMerged,
	// and the only other mutations of prState.Stage in this function
	// (StagePostMergeCI/StageReleasing further down) each return
	// immediately after, so today this snapshot is always identical to a
	// re-read at the call site — but a re-read is one stray line away from
	// silently observing this function's own StagePostMergeCI/StageReleasing
	// write instead of the true previous stage, which would wrongly suppress
	// (or wrongly allow) the StageFailed reclassify guard in
	// recordExecutionEvent for an externally-merged PR.
	previousStage := prState.Stage

	// GH-3990: this PRState is a scope-release carrier, not the real PR entry
	// for prState.PRNumber (its anchor is an already-merged member PR reused
	// as the release vehicle). The external-merge hijack must never touch it —
	// the carrier's own StagePostMergeCI/StageReleasing flow owns its lifecycle.
	if prState.ScopeKey != "" {
		return false
	}

	// GH-3994: once a PR has entered StagePostMergeCI — via handleMerged's
	// webhook path or via the RequireCI branch below — it stays Merged=true
	// on GitHub for the rest of its life. Without this guard the polled tick
	// loop calls this function again on every subsequent tick and re-runs the
	// whole external-merge flow (re-notify, re-close-issue, re-post the merge
	// comment) and — worse — the GH-411 block below would re-evaluate release
	// and force the PR straight to StageReleasing on the very next tick,
	// skipping the CI wait outright. handlePostMergeCI's own tick now owns it.
	if prState.Stage == StagePostMergeCI {
		return false
	}

	// GH-4124: a PR already in the release pipeline is owned by handleReleasing's
	// own tick — the external-merge drain below must not remove it before the tag
	// is cut (same reasoning as the StagePostMergeCI guard above; GH-3994). Without
	// this guard, a require_ci merged PR routed post_merge_ci -> releasing gets
	// drained here on the very next tick because the GH-411 block below only fires
	// when Stage != StageReleasing, and execution falls through straight to
	// removePR — so handleReleasing never runs and no tag is ever cut.
	if prState.Stage == StageReleasing {
		return false
	}

	// GH-4872 (item 3): once a PR reaches StageMerged, ghPR.Merged stays
	// true on GitHub for the rest of its life, exactly like the
	// StagePostMergeCI case above — but this stage had no guard at all.
	// checkExternalMergeOrClose runs BEFORE ProcessPR every tick
	// (processAllPRs), so without this guard, the tick immediately after
	// handleMerging's own finalize (which leaves Stage=StageMerged) re-ran
	// the entire external-merge flow a second time: a second issue-close
	// call, a second completion comment (no MergeNotificationPosted guard
	// existed on this path), a second StageMerged execution-event write
	// (recordExecutionEvent has no idempotency key), and a second
	// removePR/DeleteBranch. handleMerged (dispatched by ProcessPR's normal
	// switch once this function bounces off) owns StageMerged's own tick.
	if prState.Stage == StageMerged {
		return false
	}

	// Check if PR was merged externally
	if ghPR.Merged {
		c.log.Info("PR merged externally", "pr", prState.PRNumber)

		// GH-4872 (item 2): a PR merged into a base other than the repo's
		// default branch never delivered its content to the branch
		// "delivered" implies. This PR was merged by something other than
		// autopilot's own guarded handleMerging (a human ran `gh pr merge`,
		// or GitHub's UI) — alert, leave the issue retryable, and stop
		// tracking. Do not close the issue, label done, board-sync, or
		// trigger a release off this merge.
		if defaultBranch := c.resolveMainBranchName(); ghPR.Base.Ref != "" && ghPR.Base.Ref != defaultBranch {
			c.log.Warn("checkExternalMergeOrClose: PR merged into non-default base — not marking issue delivered",
				"pr", prState.PRNumber, "issue", prState.IssueNumber, "target_branch", ghPR.Base.Ref, "default_branch", defaultBranch)
			c.alertBaseMismatchOnce(prState.PRNumber, prState.IssueNumber, ghPR.Base.Ref, defaultBranch, true)
			c.postBasePivotComment(ctx, prState.IssueNumber, prState.PRNumber, ghPR.Base.Ref, defaultBranch)
			c.removePR(prState.PRNumber)
			return true
		}

		c.notifyExternalMerge(ctx, prState)

		// GH-4999: fire the Jira merge-side done leg for a human/externally
		// merged pilot/JIRA-* PR (the KAN-6/PR#4955 case) — PR#4992 wired
		// notifyJiraDone into handleMerging only, but a PR merged by anything
		// other than autopilot's own guarded merge (a human `gh pr merge`, or
		// GitHub's UI) never reaches handleMerging at all; this is the only
		// site that ever sees that merge. Independent of the
		// prState.IssueNumber > 0 block below — Jira-originated PRs carry
		// IssueNumber == 0 — and gated purely on the branch-derived task ID
		// (jiraIssueKeyFromBranch returns "" for GH-/Linear-originated
		// branches), so those are untouched.
		c.notifyJiraDone(ctx, prState)

		// GH-5701: same for a human/externally merged pilot/LIN-* PR.
		c.notifyLinearDone(ctx, prState)

		// GH-6751: same for a human/externally merged PR with a Plane link.
		c.notifyPlaneDone(ctx, prState)

		// GH-1486: Close associated issue and add pilot-done label on external merge
		if prState.IssueNumber > 0 {
			// Add pilot-done, remove pilot-in-progress/pilot-failed. GH-5042:
			// also shed any escalation hold (pilot-needs-human,
			// needs-manual-rebase) — same terminal-state hygiene as the
			// polled-merge finalization path above.
			// GH-5409: same pilot-done/pilot-needs-clarification coexistence
			// fix as the polled-merge finalization path above.
			c.mutateIssueLabels(ctx, prState.IssueNumber, []string{github.LabelDone}, []string{
				github.LabelInProgress,
				github.LabelFailed,
				labelNeedsHuman,
				labelNeedsManualRebase,
				github.LabelNeedsClarification,
			})
			// GH-4021: same stale-label cleanup as the polled-merge path.
			c.clearRetryLabels(ctx, prState.IssueNumber)
			// GH-6276: the PR merged, so reconcile the issue's 'failed' execution
			// row (failed auto-rebase, then a human merge) whether or not the
			// close call below succeeds — this path runs once per PR.
			c.reconcileExecutionAfterMerge(prState.IssueNumber, prState.PRURL)
			// Close the issue
			if err := c.ghClient.UpdateIssueState(ctx, c.owner, c.repo, prState.IssueNumber, "closed"); err != nil {
				c.log.Warn("failed to close issue after external merge", "issue", prState.IssueNumber, "error", err)
			} else {
				c.log.Info("closed issue after external merge", "issue", prState.IssueNumber, "pr", prState.PRNumber)
				c.forgetBorrowedBranchForIssue(prState.IssueNumber) // GH-5927

				// GH-2297: Post success comment so last comment isn't stale failure.
				// GH-4872: guard against re-entry producing duplicate comments — this
				// path had no such guard, which combined with the missing StageMerged
				// guard above (checkExternalMergeOrClose running before ProcessPR every
				// tick) meant every autopilot-merged PR got a second completion comment
				// on the tick right after handleMerging's own finalize.
				if !prState.MergeNotificationPosted {
					comment := buildMergeCompletionComment(prState)
					if _, err := c.ghClient.AddComment(ctx, c.owner, c.repo, prState.IssueNumber, comment); err != nil {
						c.log.Warn("failed to post merge completion comment on external merge", "issue", prState.IssueNumber, "error", err)
					} else {
						prState.MergeNotificationPosted = true
					}
				}
			}
		}

		// GH-4475: Sync board card to "Done" column on external merge, same as
		// the internal merge path (line ~2472). Without this the card stays
		// stuck in "In Review" until moved by hand — the issue/branch/PR
		// bookkeeping above all ran, but the board itself was never told.
		if c.boardSync != nil && prState.IssueNodeID != "" && c.doneStatus != "" {
			if err := c.boardSync.UpdateProjectItemStatus(ctx, prState.IssueNodeID, c.doneStatus); err != nil {
				c.log.Warn("board sync on external merge failed", "pr", prState.PRNumber, "error", err)
				c.alertBoardSyncScopeFailureOnce(err)
			}
		}

		// GH-411: Trigger release for externally merged PRs if auto-release is enabled
		if c.releaseConfigured() && prState.Stage != StageReleasing {
			action, scopeKey, _ := c.releaseActionFor(ctx, prState.IssueNumber)
			if action == releaseActionRelease {
				// GH-3994: require_ci must gate the polled/external-merge path the
				// same way it gates handleMerged — route through StagePostMergeCI
				// instead of hijacking straight to StageReleasing.
				if c.resolvedRelease().RequireCI {
					c.log.Info("externally merged PR requires post-merge CI before releasing", "pr", prState.PRNumber)
					if ghPR.MergeCommitSHA != "" {
						prState.PostMergeSHA = ghPR.MergeCommitSHA
					}
					prState.PostMergeCIStartedAt = time.Now()
					prState.Stage = StagePostMergeCI
					c.persistPRState(prState)
					return false // Continue processing; handlePostMergeCI takes over next tick
				}
				c.log.Info("triggering release for externally merged PR", "pr", prState.PRNumber)
				// Update SHA to merge commit if available
				if ghPR.MergeCommitSHA != "" {
					prState.HeadSHA = ghPR.MergeCommitSHA
				}
				prState.Stage = StageReleasing
				c.persistPRState(prState)
				return false // Continue processing to handle release
			}

			// GH-3989: held for scope/schedule release — drain the PR like any
			// other externally-merged, non-releasing PR, but leave a one-time
			// breadcrumb on the issue so held-vs-forgotten is visible from GitHub.
			c.log.Info("holding externally merged PR for scope release", "pr", prState.PRNumber, "scope", scopeKey)
			if prState.IssueNumber > 0 {
				comment := fmt.Sprintf("held for scope release %s", scopeKey)
				if _, err := c.ghClient.AddComment(ctx, c.owner, c.repo, prState.IssueNumber, comment); err != nil {
					c.log.Warn("failed to post scope-hold comment after external merge", "issue", prState.IssueNumber, "error", err)
				}
			}
		}

		// GH-4869: append the same terminal journal event the internal
		// handleMerging path writes on the StageMerging -> StageMerged
		// transition (via processPR's stage-transition detector,
		// executionEventStageFor + recordExecutionEvent above). An
		// externally-merged PR never makes that transition — it is drained
		// straight out of tracking below — so without this write the
		// execution_events journal simply stops at whatever stage it was in
		// (e.g. awaiting_approval for a size-held PR) and the dashboard
		// history strip renders that stale label forever, even across a
		// daemon restart. recordExecutionEvent is best-effort: a lookup miss
		// logs a WARN and returns, it never fails finalization.
		prURL := ghPR.HTMLURL
		if prURL == "" {
			prURL = prState.PRURL
		}
		c.recordExecutionEvent(prState, previousStage, memory.StageMerged,
			fmt.Sprintf("pr #%d: merged externally (%s)", prState.PRNumber, prURL))

		// GH-5071: same stacked-PR resume loop closed on the internal
		// handleMerging path above — an externally merged base (a human ran
		// `gh pr merge`, or GitHub's UI) hits the exact same
		// safeDeleteBranch(GH-4872) deadlock via removePR below, so retarget
		// any stacked descendant before removePR attempts the branch delete.
		if prState.BranchName != "" {
			c.retargetDescendants(ctx, prState.BranchName, c.resolveMainBranchName())
		}

		c.removePR(prState.PRNumber)
		return true
	}

	// Check if PR was closed (without merge)
	if ghPR.State == "closed" {
		// GH-4458: a stamped self-close is autopilot's own internal state
		// transition, not a human rejection — skip notifyExternalClose's
		// reclassify-to-failed + retry-ready relabeling and removePR's branch
		// delete (both reserved for real external closes, GH-3818/D10) and
		// just stop tracking the PR. Whatever internal flow closed it may
		// still need the branch.
		if c.consumeSelfClosedMarker(prState) {
			c.log.Info("PR closed internally (self-close marker), skipping external-close handling", "pr", prState.PRNumber)
			c.removePRTracking(prState.PRNumber, false)
			return true
		}

		// GH-4570: inside the grace window since this PR entered tracking, a
		// single "closed" read is not enough evidence — require
		// externalCloseConfirmThreshold consecutive closed reads before
		// believing it. A read of "open" anywhere resets the counter (below),
		// so a flapping open/closed/open sequence never accumulates enough
		// confirmations to trigger the destructive path. Past the grace
		// window a single read is trusted, same as before this fix.
		if age := time.Since(prState.CreatedAt); age < externalCloseGraceWindow {
			prState.ClosedReadCount++
			if prState.ClosedReadCount < externalCloseConfirmThreshold {
				c.log.Warn("PR read as closed within grace window — not yet confirmed, treating as transient",
					"pr", prState.PRNumber,
					"age", age.Round(time.Second),
					"closed_read_count", prState.ClosedReadCount,
					"confirm_threshold", externalCloseConfirmThreshold,
				)
				return false
			}
			c.log.Info("PR closed read confirmed after repeated reads within grace window",
				"pr", prState.PRNumber, "closed_read_count", prState.ClosedReadCount)
		}

		c.log.Info("PR closed externally, removing from tracking", "pr", prState.PRNumber)

		// GH-4570: order the remaining actions by reversibility. Dropping
		// tracking and relabeling are both cheap to have wrong — tracking
		// self-heals via the reconciler's orphan-PR adoption, and labels can
		// be corrected by hand. Deleting the head branch cannot be undone,
		// so it happens last, in finalizeExternalClose, and only after one
		// more fresh read confirms the PR is not open.
		branchName := prState.BranchName
		c.removePRTracking(prState.PRNumber, false)
		c.notifyExternalClose(ctx, prState)

		// GH-4475: Sync board card to the failed status on external close
		// (unmerged) — mirrors the Done sync above for external merge, and
		// the failStatus syncs used on internal execution failures.
		//
		// GH-5249: skip when notifyExternalClose (just above) classified this
		// as a supersededClose — a healthy hand-off to a fix/revision issue,
		// not a failure. Moving the card to the fail column here would
		// contradict the ledger, which notifyExternalClose already reclassified
		// as 'superseded' rather than 'failed' for exactly this case.
		if c.boardSync != nil && prState.IssueNodeID != "" && c.failStatus != "" && prState.TerminalLabel != github.LabelSuperseded {
			if err := c.boardSync.UpdateProjectItemStatus(ctx, prState.IssueNodeID, c.failStatus); err != nil {
				c.log.Warn("board sync on external close failed", "pr", prState.PRNumber, "error", err)
				c.alertBoardSyncScopeFailureOnce(err)
			}
		}

		c.finalizeExternalClose(ctx, prState.PRNumber, branchName)
		return true
	}

	// PR observed in any other state (i.e. still open): clear any pending
	// closed-read streak so a later transient closed read starts counting
	// from zero again (GH-4570 flapping protection).
	prState.ClosedReadCount = 0
	return false
}

// finalizeExternalClose performs the last, irreversible step of the
// external-close flow: deleting the PR's head branch. GH-4570: by the time
// this runs, tracking has already been dropped and the issue relabeled —
// both cheap to have gotten wrong. A branch delete is not, so this re-reads
// the PR fresh one more time immediately before acting: if GitHub now
// reports it open, the delete is aborted entirely instead of trusting the
// earlier confirmed-closed read.
func (c *Controller) finalizeExternalClose(ctx context.Context, prNumber int, branchName string) {
	if branchName == "" || c.ghClient == nil {
		return
	}
	fresh, err := c.ghClient.GetPullRequest(ctx, c.owner, c.repo, prNumber)
	if err != nil {
		c.log.Warn("GH-4570: could not re-verify PR state before branch delete, skipping delete",
			"pr", prNumber, "branch", branchName, "error", err)
		return
	}
	if fresh.State == "open" {
		c.log.Warn("GH-4570: PR re-read as open immediately before branch delete — aborting delete",
			"pr", prNumber, "branch", branchName)
		return
	}
	deleted, err := c.safeDeleteBranch(ctx, branchName, prNumber)
	if err != nil {
		c.log.Debug("branch cleanup on PR removal", "branch", branchName, "pr", prNumber, "error", err)
		return
	}
	if deleted {
		c.log.Info("deleted branch on PR removal", "branch", branchName, "pr", prNumber)
	}
}

// notifyExternalMerge sends notification when a PR is merged externally.
func (c *Controller) notifyExternalMerge(ctx context.Context, prState *PRState) {
	if c.notifier == nil {
		return
	}

	// Reuse the existing NotifyMerged notification
	if err := c.notifier.NotifyMerged(ctx, prState); err != nil {
		c.log.Warn("failed to send external merge notification", "pr", prState.PRNumber, "error", err)
	}
}

// getBotLogin returns the authenticated GitHub login of the Pilot token.
// The value comes from SetBotLogin; without it, it is resolved lazily on first
// call and then cached. Returns "" when the
// login cannot be determined; callers must skip the human-recovery-PR guard in that case.
func (c *Controller) getBotLogin(ctx context.Context) string {
	c.mu.RLock()
	login := c.cachedBotLogin
	c.mu.RUnlock()
	if login != "" {
		return login
	}

	user, err := c.ghClient.GetAuthenticatedUser(ctx)
	if err != nil {
		c.log.Warn("could not fetch authenticated user login, GH-3417 recovery-PR human-guard disabled", "error", err)
		return ""
	}
	c.mu.Lock()
	c.cachedBotLogin = user.Login
	c.mu.Unlock()
	return user.Login
}

// clearRetryLabels removes any pilot-retry-* bookkeeping labels once an issue's
// work has genuinely shipped (merged, internally or externally). Left in place,
// a stale pilot-retry-ready/pilot-retry-N label survives to the next poll and
// arms a redundant auto-retry dispatch against already-shipped work — GH-4021:
// pilot-retry-ready outlived a successful merge by five minutes and fired a
// third, redundant dispatch that raced the orphan-row cleanup into a false
// task_failed alert.
func (c *Controller) clearRetryLabels(ctx context.Context, issueNumber int) {
	// GH-5042: routed through mutateIssueLabels so this cleanup emits the
	// same "issue #N: +[] -[...]" delta log as every other label mutation
	// in the escalation/retry/finalization lifecycle.
	c.mutateIssueLabels(ctx, issueNumber, nil, []string{
		github.LabelRetryReady, github.LabelRetry1, github.LabelRetry2, github.LabelRetryExhausted,
	})
}

// markSelfClosed records, durably on the PR's own state row, that prState's
// PR is about to be closed by autopilot itself (GH-5351) — specifically
// because a continuation fix issue was just spawned to own the work. This
// used to live only in an in-memory Controller.selfClosedPRs map with a
// selfCloseMarkerTTL, which had zero callers wired to it (the #275
// incident: handleCIFailed's own close was never marked, so the next
// poll's checkExternalMergeOrClose read it back as an "external" close and
// ran the destructive relabel/branch-delete path meant for a human closing
// the PR). Persisting on PRState instead of the Controller map means the
// marker survives a daemon restart landing between the close and the next
// poll (SavePRState/LoadAllPRStates already round-trip every PRState
// field), which the old in-memory map could not.
//
// Callers must already hold prState.mu — true for every current caller
// (handleCIFailed runs inside ProcessPR's prState.mu.Lock()).
func (c *Controller) markSelfClosed(prState *PRState, fixIssueNum int) {
	prState.SelfClosedFixIssue = fixIssueNum
}

// markOriginalSuperseded records the original task's execution row as
// "superseded" (reason "continued by fix issue #N") the moment autopilot
// hands its PR to a fix/revision issue. GH-5741: the self-close marker makes
// checkExternalMergeOrClose skip notifyExternalClose — the only other
// ReclassifyCompletionAsSuperseded caller — and recordExecutionEvent's
// StageFailed branch then demotes the original's completed row to failed,
// which HasTerminalCompletion does not count as done. The dispatcher
// re-picked the original from scratch while the fix run owned its branch
// (GH-5731 x3, 2026-10-16). Writing superseded here, before the StageFailed
// transition, leaves nothing for the failed demotion to touch
// (ReclassifyCompletionAsFailed only matches status='completed'), and
// tryRearmSuperseded still re-arms the task on a human relabel or reopen.
//
// Decision: write at the self-close sites rather than branching inside the
// StageFailed demotion, so the intent is stated where the hand-off happens
// and the demotion chokepoint keeps one meaning.
//
// cmd/pilot wires evalStore only when the learning system is enabled, while
// memoryStore is always wired, so fall back to the latter (the same
// *memory.Store) rather than silently skipping the write.
func (c *Controller) markOriginalSuperseded(prState *PRState, fixIssueNum int) {
	if prState.IssueNumber <= 0 {
		return
	}
	type supersedeStore interface {
		ReclassifyCompletionAsSuperseded(taskID, projectPath, reason string) error
		TerminateNonTerminalExecutionAsSuperseded(taskID, projectPath, reason string) error
	}
	var store supersedeStore
	switch {
	case c.evalStore != nil:
		store = c.evalStore
	case c.memoryStore != nil:
		if s, ok := c.memoryStore.(supersedeStore); ok {
			store = s
		}
	}
	if store == nil {
		return
	}
	taskID := fmt.Sprintf("GH-%d", prState.IssueNumber)
	reason := fmt.Sprintf("continued by fix issue #%d", fixIssueNum)
	if err := store.ReclassifyCompletionAsSuperseded(taskID, c.projectPath, reason); err != nil {
		c.log.Warn("failed to mark original task superseded after self-close hand-off",
			"task_id", taskID, "pr", prState.PRNumber, "fix_issue", fixIssueNum, "error", err)
	}
	// GH-5747: the reclassify above only matches a "completed" row. An
	// original whose latest row is still queued/pending/running (poller never
	// finalized it, or the PR-opening run was killed) would otherwise be
	// demoted to failed by the StageFailed transition and re-picked
	// (GH-5731 loop). Mirrors notifyExternalClose's second call.
	if err := store.TerminateNonTerminalExecutionAsSuperseded(taskID, c.projectPath, reason); err != nil {
		c.log.Warn("failed to terminate non-terminal original execution after self-close hand-off",
			"task_id", taskID, "pr", prState.PRNumber, "fix_issue", fixIssueNum, "error", err)
	}
}

// consumeSelfClosedMarker reports whether prState carries a self-close
// marker set by markSelfClosed, clearing it in the same call (one-shot,
// mirrors the old map-based consume semantics). Callers use this to decide
// whether an observed GitHub close was autopilot's own doing (skip the
// external-close watcher entirely) rather than a human/external close.
//
// Callers must already hold prState.mu — true for checkExternalMergeOrClose,
// the only caller, which runs inside its own pr.mu.Lock() in processAllPRs.
func (c *Controller) consumeSelfClosedMarker(prState *PRState) bool {
	if prState.SelfClosedFixIssue <= 0 {
		return false
	}
	prState.SelfClosedFixIssue = 0
	return true
}

// notifyExternalClose runs once autopilot observes a PR closed without a merge —
// whether a human closed it, or autopilot closed it itself a poll cycle earlier
// (handleCIFailed/handleReviewRequested/handleMergeConflict set prState.Error and
// return; this is the next place execution reaches once the close is visible on
// GitHub). Every non-merge close converges here, which makes it the single place
// to guarantee GH-3806's audit trail: a PR comment naming the reason (plus a CI
// run link when a SHA is known) and a matching issue comment, even along the
// branches that intentionally skip label changes below.
//
// GH-1015: Marks the issue as pilot-retry-ready so it can be re-picked by the
// poller — unless prState.TerminalLabel says the failure is terminal or already
// continues under a different issue number, in which case that label is used
// instead so the issue is never silently re-queued.
func (c *Controller) notifyExternalClose(ctx context.Context, prState *PRState) {
	c.log.Info("PR closed externally without merge", "pr", prState.PRNumber, "issue", prState.IssueNumber)

	// GH-6131: a PR parked awaiting_approval for a pre-PR review REQUEST-CHANGES
	// that a human then closes by hand has no recorded Error — name the hold
	// instead of "no reason recorded" so the execution row, the PR/issue
	// comments and the dashboard card say why it was parked when it died.
	reason := prState.Error
	if reason == "" {
		if prState.Stage == StageAwaitApproval && strings.Contains(prState.EscalationReason, preReviewReasonPrefix) {
			reason = "closed by hand while held: pre-PR review REQUEST-CHANGES"
		} else {
			reason = "closed without merging (no reason recorded)"
		}
	}

	// GH-6131: the PR is gone, so the approval request that gates its merge is
	// moot — cancel it, or a later Slack click on the live card records
	// "approved" for a closed PR (PR#6117, 2026-11-05).
	if c.approvalMgr != nil && prState.ApprovalRequestID != "" {
		c.approvalMgr.Cancel(ctx, prState.ApprovalRequestID)
		c.log.Info("PR closed externally: cancelled pending approval request",
			"pr", prState.PRNumber, "request_id", prState.ApprovalRequestID)
	}

	// GH-4701: prState.TerminalLabel already says pilot-superseded when an
	// earlier stage (e.g. closeConflictSourceIssueClosed) proved a
	// sibling/duplicate execution delivered this issue's scope first — that
	// is deliberate operator/execution-invalidation cleanup, not a genuine
	// pipeline failure, so it must not collapse into "failed" below. Without
	// this split the row freezes at whatever ladder rung it last reached and
	// HISTORY renders it as a pipeline ✗ (the 2026-08-03 #4655 cluster:
	// #4660-#4665 closed en masse and re-filed as #4677 rendered this way).
	supersededClose := prState.TerminalLabel == github.LabelSuperseded

	// GH-3818/D10: reclassify any "completed" execution row for this issue to
	// "failed" now that we know its PR was discarded — otherwise HasCompletedExecution
	// keeps trusting the stale row and the poller re-marks the issue pilot-done on
	// every subsequent poll even though nothing shipped. A later merge heals this
	// back to "completed" via SelfHealExecutionAfterMerge.
	//
	// GH-4701: unless supersededClose says this was deliberate operator
	// cleanup, not a failure — then the row is reclassified to "superseded"
	// instead, so HISTORY renders it muted rather than as a pipeline ✗.
	if c.evalStore != nil && prState.IssueNumber > 0 {
		taskID := fmt.Sprintf("GH-%d", prState.IssueNumber)
		var err error
		if supersededClose {
			err = c.evalStore.ReclassifyCompletionAsSuperseded(taskID, c.projectPath, reason)
		} else {
			err = c.evalStore.ReclassifyCompletionAsFailed(taskID, c.projectPath, reason)
		}
		if err != nil {
			c.log.Warn("failed to reclassify completed execution after PR close",
				"task_id", taskID, "pr", prState.PRNumber, "error", err)
		}
	}

	// GH-4499: terminate any still-queued/pending/running execution row for
	// this issue now that its PR was closed without merging. Unlike the
	// reclassify call above (which only demotes a genuine "completed" row),
	// this catches the case where the execution row never reached
	// "completed" before the close was observed — without it, the row stays
	// non-terminal forever, HydrateFromStore re-seeds it into the Monitor as
	// a running card on the next restart, and Monitor.ReconcileWithStore
	// (GH-4490) can't rescue it because the reconciler trusts the executions
	// row as source of truth. GH-4701: same supersededClose split as above.
	if c.evalStore != nil && prState.IssueNumber > 0 {
		taskID := fmt.Sprintf("GH-%d", prState.IssueNumber)
		var err error
		if supersededClose {
			err = c.evalStore.TerminateNonTerminalExecutionAsSuperseded(taskID, c.projectPath, reason)
		} else {
			err = c.evalStore.TerminateNonTerminalExecution(taskID, c.projectPath, reason)
		}
		if err != nil {
			c.log.Warn("failed to terminate non-terminal execution after PR close",
				"task_id", taskID, "pr", prState.PRNumber, "error", err)
		}
	}

	// GH-4490 subtask 3: drive the in-memory dashboard card straight to a
	// terminal Failed state the moment we observe the close. The card is
	// almost always already StatusCompleted here — the execution that opened
	// this PR called monitor.Complete() when it finished successfully — which
	// puts it outside ReconcileWithStore's periodic-backstop candidate set
	// (subtask 1 only rescues Running/Queued/Pending cards). Without this
	// event-driven call the card is left showing "done" indefinitely even
	// though the PR it shipped was discarded unmerged.
	//
	// GH-5247: skip this for a supersededClose — the card's existing
	// StatusCompleted (set by monitor.Complete() above) already reflects a
	// healthy hand-off; there is no dedicated "superseded" Monitor status, so
	// leaving the card at Completed rather than flipping it to Failed is the
	// accurate outcome (mirrors the same supersededClose split used for the
	// evalStore reclassify calls above).
	if c.monitor != nil && prState.IssueNumber > 0 && !supersededClose {
		c.monitor.Fail(fmt.Sprintf("GH-%d", prState.IssueNumber), reason)
	}

	prComment := fmt.Sprintf("This PR was closed without merging: %s", reason)
	if prState.HeadSHA != "" {
		prComment += fmt.Sprintf("\n\nCI run: https://github.com/%s/%s/commit/%s/checks", c.owner, c.repo, prState.HeadSHA)
	}
	if _, err := c.ghClient.AddPRComment(ctx, c.owner, c.repo, prState.PRNumber, prComment); err != nil {
		c.log.Warn("failed to comment on closed PR", "pr", prState.PRNumber, "error", err)
	}

	// GH-6779: open the Plane work item of this PR for a second run. Before
	// the GitHub issue block below, whose branches return early.
	c.notifyPlaneClosed(ctx, prState)

	// GH-1015: Add pilot-retry-ready label so the issue can be retried
	// Remove pilot-in-progress to allow the poller to re-pick it
	if prState.IssueNumber > 0 {
		issueComment := fmt.Sprintf("PR #%d was closed without merging: %s", prState.PRNumber, reason)

		// GH-2340: Skip pilot-retry-ready when the issue already carries
		// pilot-done. This happens when Pilot itself closed a duplicate PR
		// (e.g. via handleMergeConflict) after the original PR was already
		// merged. Adding pilot-retry-ready in that case strands the label
		// on a closed/done issue forever (poller skips non-open issues).
		issue, err := c.ghClient.GetIssue(ctx, c.owner, c.repo, prState.IssueNumber)
		if err != nil {
			c.log.Warn("failed to fetch issue for label check", "issue", prState.IssueNumber, "error", err)
		} else {
			c.forgetBorrowedBranchIfDeadIssue(issue) // GH-5937
		}
		if err == nil && github.HasLabel(issue, github.LabelDone) {
			c.log.Info("skipping pilot-retry-ready: issue already pilot-done", "issue", prState.IssueNumber, "pr", prState.PRNumber)
			// GH-3806: pilot-done here means an earlier PR for this issue already
			// shipped — the label is intentionally left untouched, but this PR's
			// discarded work must not vanish silently just because of that.
			issueComment += "\n\nThe issue is already marked pilot-done from an earlier PR, so its labels were left unchanged. This closed PR represents separate, discarded work."
			if _, cerr := c.ghClient.AddComment(ctx, c.owner, c.repo, prState.IssueNumber, issueComment); cerr != nil {
				c.log.Warn("failed to comment on issue after PR close", "issue", prState.IssueNumber, "error", cerr)
			}
			c.maybeCloseParentIssue(ctx, prState)
			return
		}

		// GH-3417: Skip pilot-retry-ready when a human recovery PR is already open
		// for this issue. Re-dispatching via retry-ready would overwrite the human's
		// branch (git checkout -B in worktree.go). Guard only fires when we can
		// resolve the bot's own login; if the lookup fails, fall through to the
		// existing retry-ready behaviour (safe default).
		if botLogin := c.getBotLogin(ctx); botLogin != "" {
			prs, searchErr := c.ghClient.SearchOpenPRsForIssue(ctx, c.owner, c.repo, prState.IssueNumber)
			if searchErr == nil {
				for _, pr := range prs {
					if pr.User != nil && !strings.EqualFold(pr.User.Login, botLogin) {
						c.log.Info("skipping pilot-retry-ready: human recovery PR already open",
							"issue", prState.IssueNumber,
							"recovery_pr", pr.HTMLURL,
							"author", pr.User.Login)
						issueComment += fmt.Sprintf("\n\nA human recovery PR (%s) is already open for this issue, so it was left as-is instead of being re-queued.", pr.HTMLURL)
						if _, cerr := c.ghClient.AddComment(ctx, c.owner, c.repo, prState.IssueNumber, issueComment); cerr != nil {
							c.log.Warn("failed to comment on issue after PR close", "issue", prState.IssueNumber, "error", cerr)
						}
						c.maybeCloseParentIssue(ctx, prState)
						return
					}
				}
			}
		}

		// GH-3806: a close path that already knows the failure is terminal, or
		// that a dependent follow-up issue now owns the retry, sets TerminalLabel
		// so this issue is marked pilot-failed instead of silently re-queued
		// (which would either retry a cascade that already hit its cap, or
		// double-dispatch work a follow-up issue is already doing).
		issueLabel := github.LabelRetryReady
		nextSteps := "The issue has been marked pilot-retry-ready and will be retried automatically."
		// GH-6191: the dead owner's branch, carried on the retry-ready comment
		// below so this path continues it like reactToDeadFixIssue does.
		var deadOwnerCarry *rearmCarry
		var deadOwnerReason string
		if prState.TerminalLabel != "" {
			issueLabel = prState.TerminalLabel
			nextSteps = "This issue will not be retried automatically under its own number — see the reason above for what happens next."
		} else if c.stateStore != nil {
			// GH-4841: prState.TerminalLabel is in-memory only and can be lost to
			// a daemon restart landing between the PR close (handleCIFailed/
			// handlePostMergeCI/handleReviewRequested) and the end-of-ProcessPR
			// persistPRState call — the exact window that resurrected the #4818
			// double-arm shape. Fall back to the durable spawned-fix claim, which
			// CreateFailureIssue/CreateReviewIssue record synchronously before
			// either handler ever closes the PR, so it survives that restart.
			if fixIssue, err := c.stateStore.HasSpawnedFixForPR(c.repoKey(), prState.PRNumber); err != nil {
				c.log.Warn("durable spawned-fix lookup failed, falling back to retry-ready",
					"pr", prState.PRNumber, "error", err)
			} else if fixIssue > 0 {
				// GH-4852: the claim only records that a fix issue was
				// spawned — it says nothing about whether that issue is
				// still alive. A human can close it during daemon downtime
				// (no race needed); trusting the claim blindly here labels
				// the source pilot-failed pointing at a corpse, and GH-4842's
				// reactions are event-driven only (preflight-decline hook,
				// dedup-path re-check inside CreateFailureIssue) so they
				// cannot fire for an already-closed, untracked issue —
				// permanent strand. Health-check before trusting it.
				fixGH, ghErr := c.ghClient.GetIssue(ctx, c.owner, c.repo, fixIssue)
				if ghErr == nil {
					c.forgetBorrowedBranchIfDeadIssue(fixGH) // GH-5937
				}
				switch {
				case ghErr != nil:
					// Fail open: trust the claim, mirroring the GH-4842
					// dedup path's "owner-health check failed, returning
					// existing fix issue unverified" behavior in
					// CreateFailureIssue.
					c.log.Warn("owner-health check on claimed fix issue failed, trusting claim",
						"pr", prState.PRNumber, "fix_issue", fixIssue, "error", ghErr)
					issueLabel = github.LabelFailed
					nextSteps = fmt.Sprintf("This issue will not be retried automatically under its own number — fix issue #%d already owns this work.", fixIssue)
				case classifyOwnerHealth(fixGH) == ownerDead:
					// Dead owner: fall through to the default retry-ready
					// label/nextSteps set above instead of stranding the
					// source on pilot-failed, and surface it the same way
					// the other owner-death reactions do.
					reasonMsg := fmt.Sprintf("its designated fix issue #%d died (closed without shipping, discovered during external-close scan)", fixIssue)
					c.log.Warn("owner-death: claimed fix issue is dead, re-arming source instead of stranding it",
						"pr", prState.PRNumber, "fix_issue", fixIssue, "source", prState.IssueNumber)
					c.fireOwnerDeathAlert(prState.IssueNumber, reasonMsg, "rearmed")
					if carry, ok := parseRearmCarry(fixGH.Body); ok {
						deadOwnerCarry, deadOwnerReason = &carry, reasonMsg
					}
				default:
					issueLabel = github.LabelFailed
					nextSteps = fmt.Sprintf("This issue will not be retried automatically under its own number — fix issue #%d already owns this work.", fixIssue)
				}
			}
		}

		// TASK-459 Phase 3 Task 5e: skip the label writes below on positive
		// evidence the issue is already closed — reuse the `issue`/`err` fetch
		// from the pilot-done check above (line ~7336) instead of a fresh
		// GitHub call. err != nil there already fails open (issue is nil), so
		// only a clean read with State == closed counts as positive evidence.
		issueAlreadyClosed := err == nil && issue != nil && issue.State == github.StateClosed
		// GH-5099: exhaustion outranks close-supersedes-hold. GH-5042 above
		// made "this close always supersedes an escalation hold" the default
		// rule (needs-human/needs-manual-rebase stripped unconditionally),
		// but an issue already parked at pilot-failed-retry-exhausted
		// (bda03368/GH-5079) is a stronger signal than an ordinary hold: its
		// retry budget is spent, not merely paused. A stale PR — opened
		// before that parking — closing without merge must not silently
		// strip pilot-needs-human and re-arm pilot-retry-ready on it; that
		// would resurrect an issue Pilot has already given up on. Only the
		// default retry-ready resolution is gated: a TerminalLabel-driven
		// close (pilot-failed/-superseded/etc., handled below) still
		// proceeds normally since it isn't re-arming anything.
		exhaustedParked := err == nil && issue != nil && issueLabel == github.LabelRetryReady &&
			github.HasLabel(issue, github.LabelFailedRetryExhausted)
		if issueAlreadyClosed {
			// GH-6131: a closed issue is never re-queued — no retry-ready label,
			// no retry text — but the status labels this PR's run left on it
			// (pilot-in-progress, pilot-review-rc) are still stale and are
			// removed. Nothing is added to a closed issue.
			removeLabels := []string{github.LabelInProgress}
			if github.HasLabel(issue, executor.PrePRReviewRCLabel) {
				removeLabels = append(removeLabels, executor.PrePRReviewRCLabel)
			}
			c.mutateIssueLabels(ctx, prState.IssueNumber, nil, removeLabels)
			c.log.Info("closed issue: removed status labels only", "issue", prState.IssueNumber, "pr", prState.PRNumber, "removed", removeLabels)
			nextSteps = "The issue is already closed; no retry will run. Reopen it or refile to run again."
		} else if exhaustedParked {
			c.log.Info("skipping issue label correction: pilot-failed-retry ladder already exhausted, issue stays parked under pilot-needs-human",
				"issue", prState.IssueNumber, "pr", prState.PRNumber)
			nextSteps = "The issue has already exhausted its pilot-failed-retry ladder and stays parked under pilot-needs-human, so its labels were left unchanged."
		} else {
			addLabels := []string{issueLabel}
			// GH-5042/GH-5032: pilot-retry-ready must always imply pollable —
			// ensure the pilot label is present in the very same mutation
			// instead of trusting it survived whatever state the issue was
			// already in. GH-5032's live incident: an escalateAndHold hold
			// had left `pilot` absent, so setting pilot-retry-ready alone
			// stranded a "ready to retry" issue the poller could never see
			// for 2+ hours.
			if issueLabel == github.LabelRetryReady {
				addLabels = append(addLabels, github.LabelPilot)
			}
			// GH-5042: whatever this close resolves to — retry-ready,
			// superseded, or failed-owned-elsewhere — it always supersedes
			// any escalation hold still standing on the issue (the hold
			// existed for a PR that is now closed; there is nothing left
			// for it to hold). Strip pilot-needs-human/needs-manual-rebase
			// here unconditionally, mirroring escalateAndHold's reverse
			// direction (needs-human supersedes retry-ready).
			removeLabels := []string{github.LabelInProgress, labelNeedsManualRebase}
			// GH-5298: pilot-superseded and pilot must never coexist on an
			// open issue — pilot-superseded means another run already owns
			// this scope, so leaving `pilot` standing lets the poller pick
			// the issue back up and double-dispatch work that is already
			// spoken for. Strip it in the same mutation that applies
			// pilot-superseded rather than as a follow-up call.
			if issueLabel == github.LabelSuperseded {
				removeLabels = append(removeLabels, github.LabelPilot)
			}
			// GH-5115: broaden GH-5099's exhaustion-outranks-close-supersedes-hold
			// rule (see exhaustedParked above, which only covers the
			// issueLabel == LabelRetryReady resolution and fully skips this
			// whole block) to every close resolution that still reaches here,
			// including a TerminalLabel-driven close (pilot-failed/
			// pilot-superseded/etc). An issue already parked at
			// pilot-failed-retry-exhausted is a stronger signal than an
			// ordinary hold no matter what this particular stale PR's close
			// resolves to: pilot-needs-human must stay standing so the issue
			// doesn't silently un-park. pilot-in-progress still clears
			// unconditionally above so the issue doesn't render as stuck
			// mid-execution.
			exhaustedLabelPresent := err == nil && issue != nil && github.HasLabel(issue, github.LabelFailedRetryExhausted)
			if !exhaustedLabelPresent {
				removeLabels = append(removeLabels, labelNeedsHuman)
			}
			if issueLabel != github.LabelFailed {
				// Remove stale pilot-failed label (GH-1302 gap) — only when we're not
				// the ones setting it above.
				removeLabels = append(removeLabels, github.LabelFailed)
			} else if issue != nil {
				// GH-5099: this close resolves to pilot-failed (a
				// TerminalLabel set above — e.g. the dead-fix-issue
				// re-strand case) — fold the shared pilot-failed-retry-N
				// ladder advance (internal/retryladder, GH-5098) into the
				// very same label mutation instead of leaving it a
				// follow-up call, matching postTitleRejectionEscalation
				// (title_rejection.go, GH-5077) and NotifyTaskFailed
				// (adapters/github/notifier.go, GH-5100). `issue` was
				// fetched above and nothing has written to it since, so its
				// Labels are still the correct pre-mutation snapshot
				// retryladder.Advance needs to tell a fresh pilot-failed
				// application from a duplicate one (which must not advance
				// the rung again).
				currentLabels := make([]string, len(issue.Labels))
				for i, l := range issue.Labels {
					currentLabels[i] = l.Name
				}
				if add, remove, _ := retryladder.Advance(currentLabels, github.HasLabel(issue, github.LabelFailed)); add != "" {
					addLabels = append(addLabels, add)
					if remove != "" {
						removeLabels = append(removeLabels, remove)
					}
				}
			}
			c.mutateIssueLabels(ctx, prState.IssueNumber, addLabels, removeLabels)
		}

		// Task 5e: unlike the other gated sites, this one still posts the
		// informational comment on skip — the issue is already closed, so
		// there's no retry/label state to protect, but the PR-closed context
		// is still useful history on the issue.
		issueComment += "\n\n" + nextSteps
		// GH-6191: only a comment that actually re-queues the source carries the
		// branch; a closed or exhausted source keeps the plain text.
		if deadOwnerCarry != nil && issueLabel == github.LabelRetryReady && !issueAlreadyClosed && !exhaustedParked {
			issueComment += fmt.Sprintf("\n\n\U0001F501 **%s**: %s.", RearmCommentMarker, deadOwnerReason) +
				c.applyRearmCarry(prState.IssueNumber, *deadOwnerCarry)
		}
		if _, cerr := c.ghClient.AddComment(ctx, c.owner, c.repo, prState.IssueNumber, issueComment); cerr != nil {
			c.log.Warn("failed to comment on issue after PR close", "issue", prState.IssueNumber, "error", cerr)
		}
	}

	// GH-2198: Close parent epic when all sub-issues are done (even if this one
	// was closed without merge). maybeCloseParentIssue no-ops for non-sub-issues.
	c.maybeCloseParentIssue(ctx, prState)
}

// MultiControllerStateWriter routes approval decisions to whichever controller
// owns the matching ApprovalRequestID. Use this when multiple controllers share
// a single approval.Manager (multi-repo deployments).
type MultiControllerStateWriter struct {
	controllers []*Controller
}

// NewMultiControllerStateWriter creates a writer that delegates SetApprovalDecision
// to each controller in order, stopping at the first match.
func NewMultiControllerStateWriter(controllers ...*Controller) *MultiControllerStateWriter {
	return &MultiControllerStateWriter{controllers: controllers}
}

// SetApprovalDecision implements approval.PRStateWriter by trying each controller.
// GH-4777: Controller.SetApprovalDecision now returns the typed store error
// (memory.ErrApprovalAlreadyDecided, sql.ErrNoRows) instead of swallowing it,
// so the first controller that actually owns requestID's PR — success or
// error — stops the loop here; a controller that doesn't own it always
// returns nil ("not found"), so trying the next one is still safe.
func (w *MultiControllerStateWriter) SetApprovalDecision(ctx context.Context, requestID string, decision string, by string) error {
	for _, c := range w.controllers {
		if err := c.SetApprovalDecision(ctx, requestID, decision, by); err != nil {
			return err
		}
	}
	return nil
}

// SetApprovalDecisionWithReason implements approval.ReasonedPRStateWriter with
// the same first-owner-wins semantics as SetApprovalDecision (GH-6305). A
// DecisionChangesRequested that no controller tracks returns sql.ErrNoRows
// (GH-6926, see Controller.SetApprovalDecisionWithReason).
func (w *MultiControllerStateWriter) SetApprovalDecisionWithReason(ctx context.Context, requestID string, decision string, by string, reason string) error {
	for _, c := range w.controllers {
		found, err := c.recordApprovalDecision(ctx, requestID, decision, by, reason)
		if err != nil || found {
			return err
		}
	}
	return changesRequestUntracked(requestID, decision)
}

// MultiControllerMergeRecorder fans an externally-detected merge (see
// executor.MergeMetricsRecorder) out to every controller in a multi-repo
// deployment. Each Controller.RecordExternalMerge call no-ops unless its own
// projectPath matches, so exactly one controller — the one that owns the
// executor-supplied projectPath — actually records the merge (GH-4390).
type MultiControllerMergeRecorder struct {
	controllers []*Controller
}

// NewMultiControllerMergeRecorder creates a recorder that delegates
// RecordExternalMerge to every controller, relying on each controller's own
// projectPath scoping (RecordExternalMerge) to land on exactly one.
func NewMultiControllerMergeRecorder(controllers ...*Controller) *MultiControllerMergeRecorder {
	return &MultiControllerMergeRecorder{controllers: controllers}
}

// RecordExternalMerge implements executor.MergeMetricsRecorder.
func (m *MultiControllerMergeRecorder) RecordExternalMerge(projectPath string, prNumber int) {
	for _, c := range m.controllers {
		c.RecordExternalMerge(projectPath, prNumber)
	}
}
