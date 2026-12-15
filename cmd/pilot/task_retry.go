package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/qf-studio/pilot/internal/adapters/github"
	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/gateway"
	"github.com/qf-studio/pilot/internal/ghissue"
	"github.com/qf-studio/pilot/internal/logging"
)

// taskRetryTimeout bounds one retry gesture: the repository check of a
// shared project path, GetIssue, the open pull request lookup and the label
// calls (GH-7072). It stays below the write timeout of the gateway server
// (15 s, http.Server WriteTimeout in internal/gateway/server.go) and the call
// timeout of the MCP caller (15 s), so the client gets the answer of the
// gesture and does not call again while the daemon still changes labels.
// The add of the trigger label after its removal may run
// taskRetryTriggerAddTimeout past it.
const taskRetryTimeout = 10 * time.Second

// taskRetryTriggerAddTimeout is the own time limit of the add of the trigger
// label once its removal ran (GH-7072). The add runs with it also when the
// limit of the gesture has passed: an issue must not be left without the
// trigger label because the time ended between the two calls.
const taskRetryTriggerAddTimeout = 3 * time.Second

// taskRetryInProgressLabel is the refusal of an issue with
// pilot-in-progress whose last execution row is not queued or running
// (GH-7087). A pickup that was dropped can leave the label on the issue with
// no run that owns it; the refusal names the label and the step by hand, so
// the caller is not left with a bare "in progress" that never clears.
const taskRetryInProgressLabel = gateway.TaskRetryInProgress +
	": the issue has the label " + github.LabelInProgress + " but no run of the task is queued or running;" +
	" a dropped pickup can leave this label behind: when no run owns it, remove it by hand, then retry"

// retryLabelChange is one label change of a retry gesture.
type retryLabelChange struct {
	add   bool
	label string
}

// String is the text of the change in the answer of the retry route.
func (ch retryLabelChange) String() string {
	if ch.add {
		return "add " + ch.label
	}
	return "remove " + ch.label
}

// retryHoldLabels are the hold labels of Pilot that a gesture removes
// (GH-7072): pilot-failed and the admission set of the host gate
// (ghissue.AdmissionGateLabels: pilot-needs-human, pilot-blocked,
// pilot-needs-clarification). A gesture that leaves one of them says
// "gesture applied" for an issue that the admission check of the host or
// the candidate filter of the poller still refuses.
var retryHoldLabels = append([]string{github.LabelFailed}, ghissue.AdmissionGateLabels...)

// retryRemoveIfPresent removes each label that is on the issue.
func retryRemoveIfPresent(issue *github.Issue, labels ...string) []retryLabelChange {
	var out []retryLabelChange
	for _, l := range labels {
		if github.HasLabel(issue, l) {
			out = append(out, retryLabelChange{label: l})
		}
	}
	return out
}

// retryRemoveHolds removes each label of retryHoldLabels that is on the
// issue, except the labels in keep.
func retryRemoveHolds(issue *github.Issue, keep ...string) []retryLabelChange {
	var labels []string
	for _, l := range retryHoldLabels {
		if !slices.Contains(keep, l) {
			labels = append(labels, l)
		}
	}
	return retryRemoveIfPresent(issue, labels...)
}

// retryRelabelTrigger removes the trigger label when it is on the issue and
// then adds it. GitHub writes a labeled event only for a label that is not on
// the issue, and that event, newer than the end of the row, is the evidence
// that each re-arm probe looks for. applyRetryGesture runs the pair through
// relabelTriggerPair.
func retryRelabelTrigger(issue *github.Issue, triggerLabel string) []retryLabelChange {
	out := retryRemoveIfPresent(issue, triggerLabel)
	return append(out, retryLabelChange{add: true, label: triggerLabel})
}

// retryGestures is the label gesture of each status that a retry covers
// (GH-7061): the changes, in order, that make the existing code of the daemon
// take the ticket again. A status that is not in the table is not retriable.
// Each gesture first removes each hold label of retryHoldLabels on the issue
// (GH-7072); only the stalled gesture keeps pilot-blocked. An issue with
// pilot-in-progress never gets a gesture: applyRetryGesture refuses it.
var retryGestures = map[string]func(issue *github.Issue, triggerLabel string) []retryLabelChange{
	// canceled: read by tryRearmCanceled (rearm_canceled.go). It needs an open
	// issue with the trigger label and a labeled event of the trigger label
	// newer than the cancel (latestRearmEvent). It checks no hold label, but
	// the admission check of the host and the candidate filter of the poller
	// refuse the issue while one is on it.
	"canceled": func(issue *github.Issue, triggerLabel string) []retryLabelChange {
		out := retryRemoveHolds(issue)
		return append(out, retryRelabelTrigger(issue, triggerLabel)...)
	},
	// needs_human: read by tryRearmNeedsHuman (rearm_needs_human.go). It needs
	// an open issue with the trigger label and WITHOUT pilot-needs-human, and
	// a labeled event of the trigger label or an unlabeled event of
	// pilot-needs-human newer than the hold (latestNeedsHumanRearmEvent).
	"needs_human": func(issue *github.Issue, triggerLabel string) []retryLabelChange {
		out := retryRemoveHolds(issue)
		return append(out, retryRelabelTrigger(issue, triggerLabel)...)
	},
	// stalled: read by sweepStalledRearm (rearm_stalled.go), which looks only
	// at open issues with pilot-blocked or a retry-ready label
	// (retryReadyRearmLabels) and skips an issue with pilot-needs-human, and
	// then by tryRearmStalled: a labeled event of the trigger label newer than
	// the stall. pilot-blocked is the one hold label that is never removed
	// here: tryRearmStalled removes it after its evidence check, and without
	// it (and with no retry-ready label) the sweep never sees the issue. It is
	// added when the issue has neither.
	"stalled": func(issue *github.Issue, triggerLabel string) []retryLabelChange {
		out := retryRemoveHolds(issue, github.LabelBlocked)
		if !github.HasLabel(issue, github.LabelBlocked) && !isRetryReadyLabeled(issue) {
			out = append(out, retryLabelChange{add: true, label: github.LabelBlocked})
		}
		return append(out, retryRelabelTrigger(issue, triggerLabel)...)
	},
	// failed: no probe reads it. A failed row is not terminal, so the
	// candidate filter of the studio-sdk poller (checkForNewIssues,
	// findOldestUnprocessedIssue) takes the issue again once it has none of
	// pilot-in-progress, pilot-blocked, pilot-needs-clarification and
	// pilot-done, and the admission check of the host once it has no
	// pilot-needs-human; pilot-failed has its own rule there (an in-memory
	// count of tries for each process). The trigger label stays; it is added
	// when it is absent.
	"failed": func(issue *github.Issue, triggerLabel string) []retryLabelChange {
		out := retryRemoveHolds(issue)
		if !github.HasLabel(issue, triggerLabel) {
			out = append(out, retryLabelChange{add: true, label: triggerLabel})
		}
		return out
	},
}

// retryExhaustedLabels are the labels of the retry ladder of the daemon that
// say its retry budget is spent.
var retryExhaustedLabels = []string{github.LabelRetryExhausted, github.LabelFailedRetryExhausted}

// applyRetryGesture applies the retry gesture of one GitHub ticket of one
// project (GH-7061): the label change on its issue that the poller or the
// re-arm probe of its last status reads (see retryGestures), then it opens
// the repick wait of the task. It returns the result word and the label
// changes that it made, in order.
//
// Decision: a retry writes no execution row and no claim. The probe that
// reads the gesture demotes the row itself after its own evidence check, so
// the dispatcher grants the next generation by its normal rules
// (.agent/knowledge/memories/pitfalls/pilot-stalled-status-is-retry-not-cancel.md,
// hard-cap-rearm-in-memory-gate.md). The only state written outside GitHub
// is the time of the next try of the repick wait (repickBackoff.openWait).
//
// Decision: a retry keeps the repick counts (GH-7072). It opens only the
// wait, and a failed row at dispatcherRepickHardCap consecutive drops is
// refused as "retry budget used up": an agent that retries after each
// failure must not keep a ticket below the hard cap, each loop paying for a
// run.
//
// A refusal changes no label. An error of GitHub in the middle of the
// gesture stops it: the changes made before it are returned with the error
// and are not undone. The one exception is the add of the trigger label
// after its removal (relabelTriggerPair).
func (c terminalCompletionChecker) applyRetryGesture(ctx context.Context, taskID, projectPath string) (gateway.TaskRetryResult, []string, error) {
	issueNum, ok := gateway.ParseGitHubTaskID(taskID)
	if !ok {
		return gateway.TaskRetryNotRetriable + ": not a GitHub task", nil, nil
	}
	exec, err := c.store.GetLatestExecutionByExactTaskID(taskID, projectPath)
	if errors.Is(err, sql.ErrNoRows) {
		return gateway.TaskRetryUnknownTask, nil, nil
	}
	if err != nil {
		return "", nil, fmt.Errorf("reading the last execution of %s: %w: %w", taskID, gateway.ErrTaskRetryStore, err)
	}

	switch exec.Status {
	case "queued", "running":
		return gateway.TaskRetryInProgress, nil, nil
	case "completed":
		return gateway.TaskRetryAlreadyDone, nil, nil
	}
	gesture, ok := retryGestures[exec.Status]
	if !ok {
		return gateway.TaskRetryNotRetriable + gateway.TaskRetryResult(": "+exec.Status), nil, nil
	}
	backoffKey := repickBackoffKey(exec.ProjectPath, taskID)
	// The dispatcher stalls a task at the hard cap (beginWithGenerationRetry);
	// a failed row there was not stalled yet, and a retry must not give it
	// one more run.
	//
	// The count is read from the store of the checker, also when the tracker
	// has no persister yet (GH-7087: it is wired by the first handled issue),
	// and a failed read stops the retry before any GitHub call.
	backoffStore := storeRepickBackoffPersister{store: c.store}
	if exec.Status == "failed" {
		drops, err := repickBackoff.consecutiveDropCount(backoffKey, backoffStore)
		if err != nil {
			return "", nil, fmt.Errorf("reading the repick count of %s: %w: %w", taskID, gateway.ErrTaskRetryStore, err)
		}
		if drops >= executor.DispatcherRepickHardCap {
			return gateway.TaskRetryBudgetUsedUp, nil, nil
		}
	}

	ctx, cancel := context.WithTimeout(ctx, taskRetryTimeout)
	defer cancel()

	issue, err := c.ghClient.GetIssue(ctx, c.repoOwner, c.repoName, issueNum)
	if err != nil {
		return "", nil, fmt.Errorf("fetching issue #%d: %w", issueNum, err)
	}
	if issue.State != "open" {
		return gateway.TaskRetryIssueClosed, nil, nil
	}
	// pilot-in-progress stops the candidate filter of the poller. A run may
	// own it, so the retry does not remove it (GH-7072). The last row is not
	// queued or running here, so the label may be left from a dropped
	// pickup: the refusal says so (GH-7087).
	if github.HasLabel(issue, github.LabelInProgress) {
		return taskRetryInProgressLabel, nil, nil
	}
	openPR, err := c.ghClient.FindOpenPRByBranch(ctx, c.repoOwner, c.repoName, "pilot/"+taskID)
	if err != nil {
		return "", nil, fmt.Errorf("looking up an open pull request of issue #%d: %w", issueNum, err)
	}
	if openPR {
		return gateway.TaskRetryOpenPullRequest, nil, nil
	}
	// A rule of this tool, not of the poller: a retry does not go past the
	// retry ladder of the daemon. The SDK poller set the exhausted label
	// when it decided the budget is spent, and a retry must not undo that.
	for _, l := range retryExhaustedLabels {
		if github.HasLabel(issue, l) {
			return gateway.TaskRetryBudgetUsedUp, nil, nil
		}
	}

	var changes []string
	plan := gesture(issue, c.triggerLabel)
	for i := 0; i < len(plan); i++ {
		ch := plan[i]
		if !ch.add && ch.label == c.triggerLabel && i+1 < len(plan) && plan[i+1] == (retryLabelChange{add: true, label: c.triggerLabel}) {
			done, err := c.relabelTriggerPair(ctx, issueNum)
			changes = append(changes, done...)
			if err != nil {
				return "", changes, err
			}
			i++
			continue
		}
		if ch.add {
			err = c.ghClient.AddLabels(ctx, c.repoOwner, c.repoName, issueNum, []string{ch.label})
		} else {
			err = c.ghClient.RemoveLabel(ctx, c.repoOwner, c.repoName, issueNum, ch.label)
		}
		if err != nil {
			return "", changes, fmt.Errorf("issue #%d: %s: %w", issueNum, ch, err)
		}
		changes = append(changes, ch.String())
	}

	// openWait clears the time of the next try in memory and in the
	// persisted repick_backoff row and keeps each count (GH-7072); it writes
	// no execution row and no claim. The re-arm probe then runs at its next
	// tick instead of after the wait, and calls recordSuccess itself once
	// its evidence check passed.
	repickBackoff.openWait(backoffKey, backoffStore)
	logging.WithComponent("dispatch").Info("GH-7061: retry gesture applied",
		slog.String("task_id", taskID), slog.String("status", exec.Status),
		slog.String("changes", strings.Join(changes, ", ")))
	return gateway.TaskRetryApplied, changes, nil
}

// relabelTriggerPair removes the trigger label and adds it again (GH-7072).
// It does not start the removal with less than taskRetryTriggerAddTimeout
// left of the time limit of ctx. Once the removal ran, the add runs under
// its own limit of taskRetryTriggerAddTimeout, also when ctx has ended: when
// the removal is done, and when the time ended it with no answer (GitHub
// may have removed the label; an add of a label that is on the issue
// changes nothing). A removal that GitHub refused leaves the label on the
// issue: no add then. An add that fails returns a
// *gateway.TaskRetryTriggerOffError.
func (c terminalCompletionChecker) relabelTriggerPair(ctx context.Context, issueNum int) ([]string, error) {
	remove := retryLabelChange{label: c.triggerLabel}
	add := retryLabelChange{add: true, label: c.triggerLabel}
	if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) < taskRetryTriggerAddTimeout {
		return nil, fmt.Errorf("issue #%d: %s not started: less than %s of the retry time limit left: %w",
			issueNum, remove, taskRetryTriggerAddTimeout, context.DeadlineExceeded)
	}
	var changes []string
	removeErr := c.ghClient.RemoveLabel(ctx, c.repoOwner, c.repoName, issueNum, c.triggerLabel)
	switch {
	case removeErr == nil:
		changes = append(changes, remove.String())
	case ctx.Err() == nil:
		return nil, fmt.Errorf("issue #%d: %s: %w", issueNum, remove, removeErr)
	}

	addCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), taskRetryTriggerAddTimeout)
	defer cancel()
	if err := c.ghClient.AddLabels(addCtx, c.repoOwner, c.repoName, issueNum, []string{c.triggerLabel}); err != nil {
		return changes, fmt.Errorf("issue #%d: %s after its removal: %w", issueNum, add,
			&gateway.TaskRetryTriggerOffError{Label: c.triggerLabel, Err: err})
	}
	changes = append(changes, add.String())
	if removeErr != nil {
		return changes, fmt.Errorf("issue #%d: %s: %w", issueNum, remove, removeErr)
	}
	return changes, nil
}
