package github

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/qf-studio/pilot/internal/ghissue"
	"github.com/qf-studio/pilot/internal/logging"
	"github.com/qf-studio/pilot/internal/memory"
)

// pilotTerminalExecutionStatuses mirrors memory.terminalExecutionStatuses
// (internal/memory/store.go) — that slice is unexported, and importing
// internal/executor's IsTerminalStatus wrapper would introduce an
// internal/adapters/github <-> internal/executor cross-package coupling
// this codebase deliberately avoids elsewhere (see the cycle-avoidance
// comment in internal/executor/contract_evidence.go). Duplicated here
// rather than imported, same pattern.
//
// GH-5408: includes "needs_human" (holdPushedBranch's hand-off status,
// GH-5399) and "superseded" — without them, isPilotTerminalStatus below
// would not recognize a needs_human-parked or superseded issue's latest
// execution as terminal, and the pilot-in-progress staleness gate above
// (GH-5299) could wrongly treat the parked/superseded hand-off as a crash
// orphan and re-admit it. Kept in sync with memory.terminalExecutionStatuses
// and executor.terminalExecutionStatuses by
// TestTerminalExecutionStatusSets_Match (internal/executor).
var pilotTerminalExecutionStatuses = []string{
	"completed", "failed", "cancelled", "canceled", "declined", "stalled", "no_op", "rate_limited", "infra", "skipped", "needs_human", "superseded",
}

func isPilotTerminalStatus(status string) bool {
	for _, s := range pilotTerminalExecutionStatuses {
		if status == s {
			return true
		}
	}
	return false
}

// Cleaner handles automatic cleanup of stale pilot labels (pilot-in-progress and pilot-failed).
// When Pilot crashes or is killed, labels remain on issues. This cleaner
// periodically checks for such orphaned labels and removes them.
type Cleaner struct {
	client          *Client
	store           *memory.Store
	owner           string
	repo            string
	interval        time.Duration
	threshold       time.Duration
	failedThreshold time.Duration
	logger          *slog.Logger

	// OnFailedCleaned is called when a pilot-failed label is removed.
	// Used to clear the issue from the poller's processed map.
	OnFailedCleaned func(issueNumber int)

	// OnInProgressCleaned is called when a pilot-in-progress label is removed
	// from a closed issue. Used to prune the dashboard monitor so the task
	// stops appearing in the queue view (GH-2354).
	OnInProgressCleaned func(issueNumber int)

	// OnBlockedCleaned is called when a pilot-blocked label is removed.
	// Used to clear the issue from the poller's processed map so it can be
	// re-dispatched after a human resolves the blocking condition (GH-2402).
	OnBlockedCleaned func(issueNumber int)

	// OnStartupRecovered is called for each issue that has its pilot-in-progress
	// label stripped during daemon startup recovery (GH-2589). Used to clear the
	// issue from the poller's persistent processed store so it can be re-dispatched.
	OnStartupRecovered func(issueNumber int)

	// OnRetryReadyCleaned is called when a pilot-retry-ready label is removed
	// from a closed issue. GH-4794: a superseded/canceled execution can leave
	// (or find already present) a stale retry label on an issue that was
	// closed out from under it; that label must not survive closure and
	// misrepresent the queue as still needing a re-pick.
	OnRetryReadyCleaned func(issueNumber int)

	// IsRunningChecker, if set, is consulted alongside the memory store's
	// active-executions snapshot before any pilot-in-progress/failed/blocked
	// label is stripped. GH-5409: the store's GetActiveExecutions() row can
	// lag or miss an in-flight run entirely (e.g. a decomposed subtask whose
	// row hasn't landed yet), and the cleanup previously trusted that row
	// alone — which is what stripped pilot-in-progress from #5386/#5385
	// while their runs were still live ("no active execution found") and
	// caused them to be re-picked. The runner's execCancel-backed IsRunning
	// is the authoritative liveness signal; a task is only treated as
	// stale/orphaned if BOTH the store and the runner agree it isn't active.
	IsRunningChecker func(taskID string) bool

	mu      sync.Mutex
	running bool
	stopCh  chan struct{}
}

// CleanerOption configures a Cleaner
type CleanerOption func(*Cleaner)

// WithCleanerLogger sets the logger for the cleaner
func WithCleanerLogger(logger *slog.Logger) CleanerOption {
	return func(c *Cleaner) {
		c.logger = logger
	}
}

// WithOnFailedCleaned sets the callback for when a pilot-failed label is removed.
// The callback receives the issue number and should clear it from the poller's processed map.
func WithOnFailedCleaned(fn func(issueNumber int)) CleanerOption {
	return func(c *Cleaner) {
		c.OnFailedCleaned = fn
	}
}

// WithOnInProgressCleaned sets the callback for when a pilot-in-progress label
// is removed from a closed issue. The callback receives the issue number and
// should remove the task from the dashboard monitor (GH-2354).
func WithOnInProgressCleaned(fn func(issueNumber int)) CleanerOption {
	return func(c *Cleaner) {
		c.OnInProgressCleaned = fn
	}
}

// WithOnRetryReadyCleaned sets the callback for when a pilot-retry-ready
// label is removed from a closed issue. GH-4794: a superseded/canceled
// execution can leave (or find already present) a stale retry label on an
// issue that closed out from under it; the callback receives the issue
// number so callers can clear any related poller/queue state.
func WithOnRetryReadyCleaned(fn func(issueNumber int)) CleanerOption {
	return func(c *Cleaner) {
		c.OnRetryReadyCleaned = fn
	}
}

// WithOnBlockedCleaned sets the callback for when a pilot-blocked label is
// detected as removed. The callback receives the issue number and should
// clear it from the poller's processed map so the next poll can re-dispatch.
// GH-2402.
func WithOnBlockedCleaned(fn func(issueNumber int)) CleanerOption {
	return func(c *Cleaner) {
		c.OnBlockedCleaned = fn
	}
}

// WithOnStartupRecovered sets the callback invoked for each issue that has its
// pilot-in-progress label stripped by StartupRecover (GH-2589). The callback
// receives the issue number and should clear it from the poller's persistent
// processed store so the issue can be re-dispatched on the next poll cycle.
func WithOnStartupRecovered(fn func(issueNumber int)) CleanerOption {
	return func(c *Cleaner) {
		c.OnStartupRecovered = fn
	}
}

// WithIsRunningChecker sets a function consulted alongside the memory
// store's active-executions snapshot before a pilot-in-progress/failed/
// blocked label is stripped as stale. GH-5409: pass the runner's IsRunning
// method so the cleanup never strips a label from a task the runner itself
// reports as actively executing, even if the store's row is stale or
// missing.
func WithIsRunningChecker(fn func(taskID string) bool) CleanerOption {
	return func(c *Cleaner) {
		c.IsRunningChecker = fn
	}
}

// NewCleaner creates a new stale label cleaner.
// The repo parameter should be in "owner/repo" format.
func NewCleaner(client *Client, store *memory.Store, repo string, config *StaleLabelCleanupConfig, opts ...CleanerOption) (*Cleaner, error) {
	parts := strings.Split(repo, "/")
	if len(parts) != 2 {
		return nil, fmt.Errorf("invalid repo format, expected owner/repo: %s", repo)
	}

	interval := config.Interval
	if interval == 0 {
		interval = 30 * time.Minute
	}

	threshold := config.Threshold
	if threshold == 0 {
		threshold = 1 * time.Hour
	}

	failedThreshold := config.FailedThreshold
	if failedThreshold == 0 {
		failedThreshold = 24 * time.Hour
	}

	c := &Cleaner{
		client:          client,
		store:           store,
		owner:           parts[0],
		repo:            parts[1],
		interval:        interval,
		threshold:       threshold,
		failedThreshold: failedThreshold,
		logger:          logging.WithComponent("github-cleanup"),
		stopCh:          make(chan struct{}),
	}

	for _, opt := range opts {
		opt(c)
	}

	return c, nil
}

// Start begins the periodic cleanup loop.
// It runs in the background and can be stopped with Stop().
func (c *Cleaner) Start(ctx context.Context) {
	c.mu.Lock()
	if c.running {
		c.mu.Unlock()
		return
	}
	c.running = true
	c.stopCh = make(chan struct{})
	c.mu.Unlock()

	c.logger.Info("Starting stale label cleaner",
		slog.String("repo", c.owner+"/"+c.repo),
		slog.Duration("interval", c.interval),
		slog.Duration("in_progress_threshold", c.threshold),
		slog.Duration("failed_threshold", c.failedThreshold),
	)

	// Run initial cleanup
	if err := c.Cleanup(ctx); err != nil {
		c.logger.Warn("Initial cleanup failed", slog.Any("error", err))
	}

	ticker := time.NewTicker(c.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			c.logger.Info("Stale label cleaner stopped (context cancelled)")
			return
		case <-c.stopCh:
			c.logger.Info("Stale label cleaner stopped")
			return
		case <-ticker.C:
			if err := c.Cleanup(ctx); err != nil {
				c.logger.Warn("Cleanup failed", slog.Any("error", err))
			}
		}
	}
}

// Stop stops the periodic cleanup loop
func (c *Cleaner) Stop() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.running {
		close(c.stopCh)
		c.running = false
	}
}

// Cleanup performs a single cleanup pass:
// 1. Lists all issues with pilot-in-progress label and removes stale ones
// 2. Lists all issues with pilot-failed label and removes stale ones
// 3. Cross-references with active executions in memory store
func (c *Cleaner) Cleanup(ctx context.Context) error {
	c.logger.Debug("Running stale label cleanup")

	// Get live executions (queued/pending/running/decomposed) from the memory
	// store. GH-6171: a queued row is a task waiting for its turn, not an
	// abandoned one — counting only 'running' stripped its labels.
	activeExecutions, err := c.store.GetLiveExecutions()
	if err != nil {
		return fmt.Errorf("failed to get live executions: %w", err)
	}

	// Build a map of active task IDs for quick lookup
	activeTaskIDs := make(map[string]bool)
	for _, exec := range activeExecutions {
		activeTaskIDs[exec.TaskID] = true
	}

	c.logger.Debug("Active executions found", slog.Int("count", len(activeExecutions)))

	// Clean up stale pilot-in-progress labels
	inProgressCleaned, err := c.cleanupLabel(ctx, LabelInProgress, c.threshold, activeTaskIDs)
	if err != nil {
		return fmt.Errorf("failed to cleanup in-progress labels: %w", err)
	}

	// GH-2354: Also clean up pilot-in-progress labels left on CLOSED issues.
	// Externally closed issues (e.g. `gh issue close`) retain the label; the
	// dashboard monitor keeps them in its queue view until the task is pruned.
	closedCleaned, err := c.cleanupClosedLabel(ctx, LabelInProgress, c.OnInProgressCleaned, activeTaskIDs)
	if err != nil {
		return fmt.Errorf("failed to cleanup closed in-progress labels: %w", err)
	}

	// Clean up stale pilot-failed labels
	failedCleaned, err := c.cleanupLabel(ctx, LabelFailed, c.failedThreshold, activeTaskIDs)
	if err != nil {
		return fmt.Errorf("failed to cleanup failed labels: %w", err)
	}

	// GH-2402: Clean up stale pilot-blocked labels. Blocked issues are paused
	// until human intervention, but the same staleness threshold as pilot-failed
	// is applied as a safety net so a forgotten label doesn't strand work forever.
	// GH-7190: the threshold does not apply to a ticket parked for a person
	// (pilot-needs-human, or a stalled latest execution) — see cleanupLabel.
	blockedCleaned, err := c.cleanupLabel(ctx, LabelBlocked, c.failedThreshold, activeTaskIDs)
	if err != nil {
		return fmt.Errorf("failed to cleanup blocked labels: %w", err)
	}

	// GH-4794: Clean up pilot-retry-ready labels left on CLOSED issues. A
	// superseded/canceled execution's issue may have been closed while a
	// retry label was still (or newly) attached; left alone it misrepresents
	// the queue as still needing a re-pick.
	closedRetryReadyCleaned, err := c.cleanupClosedLabel(ctx, LabelRetryReady, c.OnRetryReadyCleaned, activeTaskIDs)
	if err != nil {
		return fmt.Errorf("failed to cleanup closed retry-ready labels: %w", err)
	}

	totalCleaned := inProgressCleaned + closedCleaned + failedCleaned + blockedCleaned + closedRetryReadyCleaned
	if totalCleaned > 0 {
		c.logger.Info("Stale label cleanup completed",
			slog.Int("in_progress_cleaned", inProgressCleaned),
			slog.Int("closed_in_progress_cleaned", closedCleaned),
			slog.Int("failed_cleaned", failedCleaned),
			slog.Int("blocked_cleaned", blockedCleaned),
			slog.Int("closed_retry_ready_cleaned", closedRetryReadyCleaned),
		)
	}

	return nil
}

// isRunning reports whether taskID is reported as actively executing by the
// runner's IsRunningChecker (GH-5409). Returns false when no checker is
// configured (e.g. in tests that don't wire one), preserving prior
// store-only behavior for callers that don't set it.
func (c *Cleaner) isRunning(taskID string) bool {
	if c.IsRunningChecker == nil {
		return false
	}
	return c.IsRunningChecker(taskID)
}

// cleanupLabel cleans up a specific label type and returns count of cleaned issues.
//
// GH-7190: a stale pilot-blocked label is kept (no removal, no comment) on a
// ticket that is parked for a person, by either of two rules: the issue has
// the label pilot-needs-human, or the latest execution of the task has the
// status stalled. The stalled re-arm sweep (cmd/pilot sweepStalledRearm) finds
// its candidates by pilot-blocked, and the poller does not run a stalled row
// again, so a removal would strand the ticket.
func (c *Cleaner) cleanupLabel(ctx context.Context, label string, threshold time.Duration, activeTaskIDs map[string]bool) (int, error) {
	issues, err := c.client.ListIssues(ctx, c.owner, c.repo, &ListIssuesOptions{
		Labels: []string{label},
		State:  StateOpen,
	})
	if err != nil {
		return 0, fmt.Errorf("failed to list issues with %s label: %w", label, err)
	}

	if len(issues) == 0 {
		c.logger.Debug("No issues found with label", slog.String("label", label))
		return 0, nil
	}

	c.logger.Debug("Found issues with label",
		slog.String("label", label),
		slog.Int("count", len(issues)),
	)

	cleanedCount := 0
	for _, issue := range issues {
		// Check if there's an active execution for this issue
		taskID := fmt.Sprintf("GH-%d", issue.Number)
		if activeTaskIDs[taskID] || c.isRunning(taskID) {
			c.logger.Debug("Issue has active execution, skipping",
				slog.Int("issue", issue.Number),
				slog.String("task_id", taskID),
				slog.String("label", label),
			)
			continue
		}

		// GH-5078: never clear pilot-failed on an issue that has exhausted the
		// pilot-failed-retry ladder. That label is the durable, restart-proof
		// cap on the slow-retry cycle (GH-3715/GH-5074) — re-admitting an
		// exhausted issue via the 24h staleness janitor would defeat the cap
		// and let it retry indefinitely. Issues still on retry-1/retry-2 are
		// unaffected: clearing pilot-failed there is the normal retry path,
		// and only the pilot-failed label itself is removed, leaving the
		// ladder rung label intact.
		if label == LabelFailed && HasLabel(issue, LabelFailedRetryExhausted) {
			c.logger.Debug("Issue has exhausted failed-retry ladder, skipping",
				slog.Int("issue", issue.Number),
				slog.String("label", label),
			)
			continue
		}

		// Check if the issue's label update is older than threshold
		if time.Since(issue.UpdatedAt) < threshold {
			c.logger.Debug("Issue recently updated, skipping",
				slog.Int("issue", issue.Number),
				slog.Duration("age", time.Since(issue.UpdatedAt)),
				slog.Duration("threshold", threshold),
				slog.String("label", label),
			)
			continue
		}

		// GH-5299: a pilot-in-progress issue that otherwise qualifies for
		// staleness cleanup must still be left alone if either (a) it has
		// since been marked pilot-superseded — a hand-off already owns the
		// work under a different issue number, so re-admitting this one via
		// the "available for processing again" comment would race the
		// continuation — or (b) the task's latest execution already reached
		// a terminal status, meaning the label is stale bookkeeping on an
		// issue whose work is actually done/declined/etc, not a crash
		// orphan. In either case, removing the label and posting the
		// cleanup comment would misrepresent the issue's true state and
		// could wrongly re-admit it into the dispatch queue.
		if label == LabelInProgress {
			if HasLabel(issue, LabelSuperseded) {
				c.logger.Debug("Issue is superseded, leaving stale pilot-in-progress label alone",
					slog.Int("issue", issue.Number),
				)
				continue
			}

			// GH-5996: the exact lookup, so GH-15 never borrows the status of GH-150.
			latest, latestErr := c.store.GetLatestExecutionByExactTaskID(taskID, "")
			switch {
			case latestErr == nil && isPilotTerminalStatus(latest.Status):
				c.logger.Debug("Issue's latest execution is terminal, leaving stale pilot-in-progress label alone",
					slog.Int("issue", issue.Number),
					slog.String("task_id", taskID),
					slog.String("status", latest.Status),
				)
				continue
			case latestErr != nil && !errors.Is(latestErr, sql.ErrNoRows):
				c.logger.Warn("Failed to look up latest execution for staleness gate",
					slog.Int("issue", issue.Number),
					slog.String("task_id", taskID),
					slog.Any("error", latestErr),
				)
			}
		}

		// GH-7190: the two rules for a ticket parked for a person (see the
		// function comment).
		if label == LabelBlocked {
			if reason := c.blockedKeepReason(issue, taskID); reason != "" {
				c.logger.Debug("Issue is parked for a person, leaving pilot-blocked label alone",
					slog.Int("issue", issue.Number),
					slog.String("task_id", taskID),
					slog.String("reason", reason),
				)
				continue
			}
		}

		// Remove the stale label
		c.logger.Info("Removing stale label",
			slog.String("label", label),
			slog.Int("issue", issue.Number),
			slog.String("title", issue.Title),
			slog.Duration("age", time.Since(issue.UpdatedAt)),
		)

		if err := c.client.RemoveLabel(ctx, c.owner, c.repo, issue.Number, label); err != nil {
			c.logger.Warn("Failed to remove stale label",
				slog.Int("issue", issue.Number),
				slog.String("label", label),
				slog.Any("error", err),
			)
			continue
		}

		// Add a comment explaining the cleanup
		var comment string
		switch label {
		case LabelInProgress:
			comment = "🧹 **Pilot cleanup**: Removed stale `pilot-in-progress` label.\n\n" +
				"This issue was marked as in-progress but no active Pilot execution was found. " +
				"This can happen if Pilot was interrupted or crashed. The issue is now available for processing again."
		case LabelFailed:
			comment = "🧹 **Pilot cleanup**: Removed stale `pilot-failed` label.\n\n" +
				"This issue was marked as failed but has been stale for over 24 hours. " +
				"The label has been removed to allow Pilot to retry this issue automatically."
		case LabelBlocked:
			comment = "🧹 **Pilot cleanup**: Removed stale `pilot-blocked` label.\n\n" +
				"This issue was paused on a deterministic failure (e.g. non-conventional title) but has " +
				"been stale for the configured threshold. The label has been removed so Pilot can retry."
		}

		if _, err := c.client.AddComment(ctx, c.owner, c.repo, issue.Number, comment); err != nil {
			c.logger.Warn("Failed to add cleanup comment",
				slog.Int("issue", issue.Number),
				slog.Any("error", err),
			)
		}

		// Notify callbacks so the poller can clear its processed map and pick up the issue again.
		switch label {
		case LabelFailed:
			if c.OnFailedCleaned != nil {
				c.OnFailedCleaned(issue.Number)
			}
		case LabelBlocked:
			if c.OnBlockedCleaned != nil {
				c.OnBlockedCleaned(issue.Number)
			}
		}

		cleanedCount++
	}

	return cleanedCount, nil
}

// blockedKeepReason reports why cleanupLabel must leave pilot-blocked on the
// issue ("" means the label may be removed): the issue has pilot-needs-human,
// or the latest execution of the task is stalled (GH-7190). Without a store
// only the label rule applies. A failed lookup falls through to "", the same
// as the pilot-in-progress staleness gate.
func (c *Cleaner) blockedKeepReason(issue *Issue, taskID string) string {
	if HasLabel(issue, ghissue.LabelNeedsHuman) {
		return "issue has " + ghissue.LabelNeedsHuman
	}
	if c.store == nil {
		return ""
	}

	// GH-5996: the exact lookup, so GH-15 never borrows the status of GH-150.
	latest, err := c.store.GetLatestExecutionByExactTaskID(taskID, "")
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			c.logger.Warn("Failed to look up latest execution for pilot-blocked staleness gate",
				slog.Int("issue", issue.Number),
				slog.String("task_id", taskID),
				slog.Any("error", err),
			)
		}
		return ""
	}
	if latest.Status == "stalled" {
		return "latest execution is stalled"
	}
	return ""
}

// cleanupClosedLabel removes the given label from issues that are CLOSED on
// GitHub but still carry it. This happens when an issue is closed externally
// (e.g. `gh issue close`) without the label being cleared — originally added
// for pilot-in-progress (GH-2354, whose dashboard-monitor tasks stay live in
// the queue view otherwise) and generalized to also cover pilot-retry-ready
// (GH-4794, where a stale retry label on a closed issue misrepresents queue
// state and invites a spurious re-pick).
//
// No staleness threshold is applied: a closed issue should never carry
// either label, so we clean immediately on discovery. Active executions
// (tracked in the memory store) are still skipped so an in-flight run isn't
// silently stripped while it's still working. onCleaned, if non-nil, is
// invoked once per issue actually cleaned (e.g. to prune the dashboard
// monitor or poller processed-map).
func (c *Cleaner) cleanupClosedLabel(ctx context.Context, label string, onCleaned func(issueNumber int), activeTaskIDs map[string]bool) (int, error) {
	issues, err := c.client.ListIssues(ctx, c.owner, c.repo, &ListIssuesOptions{
		Labels: []string{label},
		State:  StateClosed,
	})
	if err != nil {
		return 0, fmt.Errorf("failed to list closed issues with %s label: %w", label, err)
	}

	if len(issues) == 0 {
		return 0, nil
	}

	c.logger.Debug("Found closed issues with label",
		slog.String("label", label),
		slog.Int("count", len(issues)),
	)

	cleanedCount := 0
	for _, issue := range issues {
		// Defensive: only act on issues that are genuinely closed. GitHub's
		// real API honours the state=closed filter, but we don't want to
		// strip labels from open issues if the response is ambiguous.
		if issue.State != StateClosed {
			continue
		}

		taskID := fmt.Sprintf("GH-%d", issue.Number)
		if activeTaskIDs[taskID] || c.isRunning(taskID) {
			c.logger.Debug("Closed issue has active execution, skipping",
				slog.Int("issue", issue.Number),
				slog.String("task_id", taskID),
				slog.String("label", label),
			)
			continue
		}

		c.logger.Info("Removing label from closed issue",
			slog.Int("issue", issue.Number),
			slog.String("title", issue.Title),
			slog.String("label", label),
		)

		if err := c.client.RemoveLabel(ctx, c.owner, c.repo, issue.Number, label); err != nil {
			c.logger.Warn("Failed to remove label from closed issue",
				slog.Int("issue", issue.Number),
				slog.String("label", label),
				slog.Any("error", err),
			)
			continue
		}

		if onCleaned != nil {
			onCleaned(issue.Number)
		}

		cleanedCount++
	}

	return cleanedCount, nil
}

// CleanupStaleLabels is a convenience method that performs a single cleanup
// without starting the periodic loop. Useful for one-off cleanup operations.
func (c *Cleaner) CleanupStaleLabels(ctx context.Context) error {
	return c.Cleanup(ctx)
}

// StartupRecover scans for open issues carrying the pilot-in-progress label
// that have no live execution row in the store. These issues are stuck from a
// previous daemon run (e.g. daemon was killed while a task was in flight) and
// must be unlabeled so they return to the queue on the next poll cycle.
//
// N=30min staleness floor: an execution row created less than 30 minutes ago is
// treated as live even if the daemon just restarted — the previous process may
// have exited seconds ago and the row status may not yet reflect completion.
// Rows older than 30 minutes with status=running are considered orphaned and
// the corresponding label is stripped.
//
// Returns the number of issues recovered and any error encountered.
// GH-2589.
func (c *Cleaner) StartupRecover(ctx context.Context) (int, error) {
	const staleThreshold = 30 * time.Minute

	activeExecutions, err := c.store.GetActiveExecutions()
	if err != nil {
		return 0, fmt.Errorf("startup recover: get active executions: %w", err)
	}

	// Index running executions that were created recently enough to be live.
	liveByTaskID := make(map[string]bool)
	for _, e := range activeExecutions {
		if time.Since(e.CreatedAt) < staleThreshold {
			liveByTaskID[e.TaskID] = true
		}
	}

	issues, err := c.client.ListIssues(ctx, c.owner, c.repo, &ListIssuesOptions{
		Labels: []string{LabelInProgress},
		State:  StateOpen,
	})
	if err != nil {
		return 0, fmt.Errorf("startup recover: list issues: %w", err)
	}

	cleaned := 0
	for _, issue := range issues {
		taskID := fmt.Sprintf("GH-%d", issue.Number)
		if liveByTaskID[taskID] || c.isRunning(taskID) {
			c.logger.Debug("startup recover: live execution found, skipping",
				slog.String("task_id", taskID),
			)
			continue
		}

		// GH-5984: a restart must not re-offer an issue whose work already
		// shipped. Keep the label (and skip OnStartupRecovered, which would
		// clear the poller's processed entry) when the task is done
		// (a deliverable, clean no_op, canceled, superseded or needs_human row)
		// or when the pilot branch has an open PR waiting in CI/review.
		if reason := c.startupKeepReason(ctx, issue.Number, taskID); reason != "" {
			c.logger.Info("startup recover: keeping pilot-in-progress label",
				slog.Int("issue", issue.Number),
				slog.String("task_id", taskID),
				slog.String("reason", reason),
			)
			continue
		}

		c.logger.Info("startup recover: removing stuck pilot-in-progress label",
			slog.Int("issue", issue.Number),
			slog.String("title", issue.Title),
		)

		if err := c.client.RemoveLabel(ctx, c.owner, c.repo, issue.Number, LabelInProgress); err != nil {
			c.logger.Warn("startup recover: failed to remove label",
				slog.Int("issue", issue.Number),
				slog.Any("error", err),
			)
			continue
		}

		if c.OnStartupRecovered != nil {
			c.OnStartupRecovered(issue.Number)
		}
		if c.OnInProgressCleaned != nil {
			c.OnInProgressCleaned(issue.Number)
		}

		cleaned++
	}

	c.logger.Info("daemon-startup recovery: cleaned up stuck pilot-in-progress labels",
		slog.Int("count", cleaned),
	)

	return cleaned, nil
}

// startupRowIsDone reports whether the store holds terminal-done evidence for
// taskID (Store.HasTerminalCompletion: a completed row with a deliverable, a
// clean no_op, canceled, superseded or needs_human). A stalled, failed, infra
// or skipped row is not done: Dispatcher.Start stalls every claimed running
// row without PR evidence before this runs, so treating any terminal status as
// done would keep the label on a crash orphan forever (GH-5991). Lookup errors
// report false so a transient failure keeps the strip behaviour.
func (c *Cleaner) startupRowIsDone(taskID string) bool {
	// GH-5996: exact task id, so an issue with no row of its own does not borrow
	// the done status of GH-150 (or another repo's row) and keep its orphan label.
	latest, err := c.store.GetLatestExecutionByExactTaskID(taskID, "")
	if err != nil {
		if !errors.Is(err, sql.ErrNoRows) {
			c.logger.Warn("startup recover: failed to look up latest execution",
				slog.String("task_id", taskID), slog.Any("error", err))
		}
		return false
	}
	done, err := c.store.HasTerminalCompletion(latest.TaskID, latest.ProjectPath)
	if err != nil {
		c.logger.Warn("startup recover: failed to check terminal completion",
			slog.String("task_id", taskID), slog.Any("error", err))
		return false
	}
	return done
}

// startupKeepReason reports why StartupRecover must leave pilot-in-progress on
// the issue ("" means strip it): its execution is done, or its pilot branch has
// an open PR. Lookup errors fall through to "" so a transient failure keeps the
// pre-existing strip behaviour (GH-5984).
func (c *Cleaner) startupKeepReason(ctx context.Context, issueNumber int, taskID string) string {
	if c.startupRowIsDone(taskID) {
		return "execution already done"
	}

	branch := fmt.Sprintf("pilot/%s", taskID)
	hasPR, err := c.client.FindOpenPRByBranch(ctx, c.owner, c.repo, branch)
	if err != nil {
		c.logger.Warn("startup recover: failed to check open PR for branch",
			slog.Int("issue", issueNumber), slog.String("branch", branch), slog.Any("error", err))
		return ""
	}
	if hasPR {
		return "open PR on " + branch
	}
	return ""
}
