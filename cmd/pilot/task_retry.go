package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/qf-studio/pilot/internal/adapters/github"
	"github.com/qf-studio/pilot/internal/gateway"
	"github.com/qf-studio/pilot/internal/logging"
)

// taskRetryTimeout bounds the GitHub calls of one retry gesture: GetIssue,
// the open pull request lookup and at most six label calls.
const taskRetryTimeout = 30 * time.Second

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

// retryRelabelTrigger removes the trigger label when it is on the issue and
// then adds it. GitHub writes a labeled event only for a label that is not on
// the issue, and that event, newer than the end of the row, is the evidence
// that each re-arm probe looks for.
func retryRelabelTrigger(issue *github.Issue, triggerLabel string) []retryLabelChange {
	out := retryRemoveIfPresent(issue, triggerLabel)
	return append(out, retryLabelChange{add: true, label: triggerLabel})
}

// retryGestures is the label gesture of each status that a retry covers
// (GH-7061): the changes, in order, that make the existing code of the daemon
// take the ticket again. A status that is not in the table is not retriable.
var retryGestures = map[string]func(issue *github.Issue, triggerLabel string) []retryLabelChange{
	// canceled: read by tryRearmCanceled (rearm_canceled.go). It needs an open
	// issue with the trigger label and a labeled event of the trigger label
	// newer than the cancel (latestRearmEvent). It checks no hold label.
	"canceled": func(issue *github.Issue, triggerLabel string) []retryLabelChange {
		return retryRelabelTrigger(issue, triggerLabel)
	},
	// needs_human: read by tryRearmNeedsHuman (rearm_needs_human.go). It needs
	// an open issue with the trigger label and WITHOUT pilot-needs-human, and
	// a labeled event of the trigger label or an unlabeled event of
	// pilot-needs-human newer than the hold (latestNeedsHumanRearmEvent).
	"needs_human": func(issue *github.Issue, triggerLabel string) []retryLabelChange {
		out := retryRemoveIfPresent(issue, labelPilotNeedsHumanSDK)
		return append(out, retryRelabelTrigger(issue, triggerLabel)...)
	},
	// stalled: read by sweepStalledRearm (rearm_stalled.go), which looks only
	// at open issues with pilot-blocked or a retry-ready label
	// (retryReadyRearmLabels) and skips an issue with pilot-needs-human, and
	// then by tryRearmStalled: a labeled event of the trigger label newer than
	// the stall. pilot-blocked is never removed here: tryRearmStalled removes
	// it after its evidence check, and without it (and with no retry-ready
	// label) the sweep never sees the issue. It is added when the issue has
	// neither.
	"stalled": func(issue *github.Issue, triggerLabel string) []retryLabelChange {
		out := retryRemoveIfPresent(issue, labelPilotNeedsHumanSDK)
		if !github.HasLabel(issue, github.LabelBlocked) && !isRetryReadyLabeled(issue) {
			out = append(out, retryLabelChange{add: true, label: github.LabelBlocked})
		}
		return append(out, retryRelabelTrigger(issue, triggerLabel)...)
	},
	// failed: no probe reads it. A failed row is not terminal, so the
	// candidate filter of the studio-sdk poller (checkForNewIssues,
	// findOldestUnprocessedIssue) takes the issue again once it has none of
	// pilot-in-progress, pilot-blocked, pilot-needs-clarification and
	// pilot-done; pilot-failed has its own rule there (an in-memory count of
	// tries for each process). pilot-in-progress is removed too (GH-7067): a
	// dropped pickup leaves it behind for good, and the row is not queued or
	// running here, so no run owns it. The trigger label stays; it is added
	// when it is absent.
	"failed": func(issue *github.Issue, triggerLabel string) []retryLabelChange {
		out := retryRemoveIfPresent(issue, github.LabelFailed, github.LabelBlocked, github.LabelNeedsClarification, github.LabelInProgress)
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
// is the repick wait (repickBackoff.recordSuccess).
//
// A refusal changes no label. An error of GitHub in the middle of the
// gesture stops it: the changes made before it are returned with the error
// and are not undone.
func (c terminalCompletionChecker) applyRetryGesture(ctx context.Context, taskID, projectPath string) (gateway.TaskRetryResult, []string, error) {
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

	var issueNum int
	if _, scanErr := fmt.Sscanf(taskID, "GH-%d", &issueNum); scanErr != nil || issueNum <= 0 {
		return gateway.TaskRetryNotRetriable + ": not a GitHub task", nil, nil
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
	for _, ch := range gesture(issue, c.triggerLabel) {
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

	// recordSuccess clears the in-memory wait of the task and its persisted
	// repick_backoff row (Dispatcher.ClearRepickBackoffState); it writes no
	// execution row and no claim. Each re-arm probe calls it on success; here
	// it lets the probe run at its next tick instead of after the wait.
	repickBackoff.recordSuccess(repickBackoffKey(exec.ProjectPath, taskID))
	logging.WithComponent("dispatch").Info("GH-7061: retry gesture applied",
		slog.String("task_id", taskID), slog.String("status", exec.Status),
		slog.String("changes", strings.Join(changes, ", ")))
	return gateway.TaskRetryApplied, changes, nil
}
