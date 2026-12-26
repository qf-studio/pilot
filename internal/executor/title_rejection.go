package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/qf-studio/pilot/internal/executor/secretpatterns"
	"github.com/qf-studio/pilot/internal/retryladder"
)

// GH-2363: After the 2nd consecutive rejection for the same title, stop
// retrying the issue and post a structured "how to fix" comment instead of
// spamming the same "PR creation refused" error comment every retry.

// titleRejectionMaxCount is the threshold at which Pilot emits the structured
// comment + escalation labels. 2 means: first failure uses normal retry path,
// second failure (same title) escalates.
const titleRejectionMaxCount = 2

// labelPilotFailed mirrors adapters/github.LabelFailed, defined locally for
// the same import-cycle reason as labelPilotSuperseded (issue_state.go):
// adapters/github imports internal/comms, which imports internal/executor.
// Aliased to retryladder.LabelFailed (GH-5098) rather than a separate string
// literal so the value has a single source of truth despite the local name
// duplication.
const labelPilotFailed = retryladder.LabelFailed

// labelPilotTitleRejected mirrors adapters/github.LabelTitleRejected, local for
// the same import-cycle reason.
const labelPilotTitleRejected = "pilot-title-rejected"

// titleRejectedErrorPrefix starts the error text of a run whose PR the title
// guard refused (executeWithOptions).
const titleRejectedErrorPrefix = "PR creation refused"

// isTitleRejectedFailure reports whether errStr is the error of such a run.
func isTitleRejectedFailure(errStr string) bool {
	return strings.HasPrefix(errStr, titleRejectedErrorPrefix)
}

// GH-5077: pilot-failed-retry-N ladder labels mirror
// adapters/github.LabelFailedRetry1/2/Exhausted (types.go:159-161), defined
// locally for the same import-cycle reason as labelPilotSuperseded
// (issue_state.go). Escalation order matches
// adapters/github.FailedRetryStateLabels (types.go:169). Aliased to
// retryladder's constants (GH-5098) rather than separate string literals.
const (
	labelPilotFailedRetry1         = retryladder.LabelFailedRetry1
	labelPilotFailedRetry2         = retryladder.LabelFailedRetry2
	labelPilotFailedRetryExhausted = retryladder.LabelFailedRetryExhausted
)

// nextFailedRetryLabel computes the pilot-failed-retry-N ladder mutation
// (none -> pilot-failed-retry-1 -> pilot-failed-retry-2 ->
// pilot-failed-retry-exhausted) for a single, fresh pilot-failed
// application. currentLabels is the issue's live label set read immediately
// before this event's mutation. Returns the label to add and (if any) the
// label to remove — the ladder holds exactly one rung label at a time, so
// advancing always removes the previous rung.
//
// Both return values are empty once the issue has already reached the
// terminal pilot-failed-retry-exhausted rung: GH-5077 requires no further
// advancement past exhaustion.
//
// Callers must only invoke this for a fresh pilot-failed application (the
// issue did not already carry pilot-failed) — a repeat escalation for an
// issue that's already failed is a duplicate fail-label event and must not
// advance the ladder again. See postTitleRejectionEscalation's
// already-failed guard.
//
// GH-5098: thin wrapper over retryladder.NextRung, the package-independent
// rung-computation routine every pilot-failed call site (executor,
// autopilot, adapters/github, cmd/pilot) can reach without an import cycle.
// Kept here under its original name/signature so this package's own tests
// (gh5077/gh5079/gh5080) stay byte-identical.
func nextFailedRetryLabel(currentLabels []string) (add, remove string) {
	return retryladder.NextRung(currentLabels)
}

// titleRejection tracks consecutive rejections for a single issue.
type titleRejection struct {
	hash  string // sha256 of the rejected title (hex)
	count int    // consecutive rejections of that exact hash
}

// titleRejectionTracker is a process-local counter keyed by task ID.
// Process restarts reset the counter — acceptable because the user still gets
// at most a handful of redundant comments before the guard re-engages.
type titleRejectionTracker struct {
	mu   sync.Mutex
	seen map[string]*titleRejection
}

func newTitleRejectionTracker() *titleRejectionTracker {
	return &titleRejectionTracker{seen: make(map[string]*titleRejection)}
}

// record returns the updated consecutive-rejection count for taskID/title.
// A different title resets the counter to 1.
func (t *titleRejectionTracker) record(taskID, title string) int {
	h := hashTitle(title)
	t.mu.Lock()
	defer t.mu.Unlock()
	cur, ok := t.seen[taskID]
	if !ok || cur.hash != h {
		t.seen[taskID] = &titleRejection{hash: h, count: 1}
		return 1
	}
	cur.count++
	return cur.count
}

// clear drops any tracked rejection for taskID. Called on successful PR
// creation so a future title change starts from a clean slate.
func (t *titleRejectionTracker) clear(taskID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.seen, taskID)
}

// recordTitleRejection wraps the record → escalate → report-progress sequence
// shared by every PR-title finalize path (direct, epic-parent,
// decomposed-parent). GH-4220 (e): only the direct path (runner.go
// executeWithOptions) wired the GH-2363 escalation — finalizeEpicBranchPR and
// finalizeDecomposedParentPR returned on titleErr without ever recording or
// escalating, so a non-conventional epic/decomposed title that survives
// normalizeTitle's auto-correct machinery (rare given the "chore" fallback,
// but possible when diff stats are unavailable) would retry forever instead
// of tripping the stop-retry guidance comment. Call this from every path that
// fails on titleErr; it is a no-op if the tracker was never configured.
func (r *Runner) recordTitleRejection(ctx context.Context, task *Task, result *ExecutionResult) {
	if r.titleRejections == nil {
		return
	}
	count := r.titleRejections.record(task.ID, task.Title)
	if count < titleRejectionMaxCount {
		return
	}
	if err := r.postTitleRejectionEscalation(ctx, task); err != nil {
		r.log.Warn("title-rejection escalation failed",
			slog.String("task_id", task.ID),
			slog.Any("error", err),
		)
		return
	}
	result.TitleRejected = true
	r.log.Info("title-rejection escalated — posted guidance comment, stopping retries",
		slog.String("task_id", task.ID),
		slog.Int("count", count),
	)
}

// clearTitleRejectionState drops any tracked rejection bookkeeping for task
// once its title has been accepted, so a future title change starts counting
// from a clean slate. Call this from every path that successfully normalizes
// a title, mirroring recordTitleRejection's coverage.
func (r *Runner) clearTitleRejectionState(task *Task) {
	if r.titleRejections != nil {
		r.titleRejections.clear(task.ID)
	}
}

func hashTitle(title string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(title)))
	return hex.EncodeToString(sum[:])
}

// suggestConventionalTitle generates a best-effort conventional-commit rewrite
// for a non-conventional title. Heuristic only — the human is expected to
// refine it. Falls back to `chore(repo): <title>` when no signal is found.
func suggestConventionalTitle(title string, labels []string) string {
	trimmed := strings.TrimSpace(title)
	if trimmed == "" {
		return "chore: update repository"
	}
	// Strip any leading issue-id prefix the user may have typed (e.g. "GH-123: ")
	trimmed = issuePrefixRegex.ReplaceAllString(trimmed, "")

	// Prefer a label-derived prefix when available.
	if prefixed, ok := autoPrefixTitle(trimmed, labels); ok {
		return lowercaseFirstRune(prefixed)
	}

	// Heuristic: first verb in the title hints at the commit type.
	first := strings.ToLower(firstWord(trimmed))
	verbToType := map[string]string{
		"fix":       "fix",
		"fixes":     "fix",
		"fixed":     "fix",
		"bug":       "fix",
		"add":       "feat",
		"adds":      "feat",
		"added":     "feat",
		"implement": "feat",
		"introduce": "feat",
		"migrate":   "chore",
		"rename":    "refactor",
		"refactor":  "refactor",
		"cleanup":   "chore",
		"remove":    "chore",
		"update":    "chore",
		"document":  "docs",
		"docs":      "docs",
		"test":      "test",
		"tests":     "test",
	}
	kind := verbToType[first]
	if kind == "" {
		kind = "chore"
	}
	return fmt.Sprintf("%s(repo): %s", kind, lowercaseFirstRune(trimmed))
}

func firstWord(s string) string {
	s = strings.TrimSpace(s)
	for i, r := range s {
		if unicode.IsSpace(r) {
			return s[:i]
		}
	}
	return s
}

func lowercaseFirstRune(s string) string {
	if s == "" {
		return s
	}
	runes := []rune(s)
	runes[0] = unicode.ToLower(runes[0])
	return string(runes)
}

// buildTitleRejectionComment renders the structured "how to fix" comment
// posted on the 2nd consecutive rejection.
func buildTitleRejectionComment(issueNumber int, title string, labels []string) string {
	suggestion := suggestConventionalTitle(title, labels)
	var b strings.Builder
	fmt.Fprintf(&b, "⚠️ Pilot can't open a PR: this issue's title isn't a conventional commit.\n\n")
	fmt.Fprintf(&b, "**Current title**: `%s`\n", strings.TrimSpace(title))
	fmt.Fprintf(&b, "**Suggested rewrite**: `%s`\n\n", suggestion)
	fmt.Fprintf(&b, "To re-dispatch, run:\n")
	fmt.Fprintf(&b, "```\ngh issue edit %d --title %q --remove-label pilot-failed --remove-label pilot-title-rejected --add-label pilot-retry-ready\n```\n\n",
		issueNumber, suggestion)
	fmt.Fprintf(&b, "See the [Conventional Commits spec](https://www.conventionalcommits.org/) for the accepted format.\n")
	return b.String()
}

// postTitleRejectionEscalation posts the structured comment and adds both
// pilot-failed and pilot-title-rejected labels via the gh CLI. The latter
// is read by the GitHub poller to block auto-retry until the title changes.
//
// Only runs for GitHub-sourced tasks; other adapters will fall through to
// their normal failure path (which is already a one-shot label, not a loop).
func (r *Runner) postTitleRejectionEscalation(ctx context.Context, task *Task) error {
	if task.SourceAdapter != "" && task.SourceAdapter != "github" {
		return nil
	}
	issueNum := strings.TrimPrefix(task.ID, "GH-")
	if task.SourceIssueID != "" {
		issueNum = task.SourceIssueID
	}
	if issueNum == "" {
		return fmt.Errorf("no issue number for task %s", task.ID)
	}
	var parsed int
	if _, err := fmt.Sscanf(issueNum, "%d", &parsed); err != nil || parsed <= 0 {
		return fmt.Errorf("invalid issue number %q: %w", issueNum, err)
	}

	// TASK-459 Phase 3 Task 5c: skip the escalation comment + labels on
	// positive evidence the issue is already closed (fail open on lookup
	// error — never block the existing best-effort path on an unrelated
	// GitHub read failure).
	state, stateErr := fetchIssueState(ctx, r, task, task.ProjectPath)
	if stateErr != nil {
		r.log.Warn("title-rejection escalation: failed to check issue state before labeling; proceeding (fail-open)",
			"task_id", task.ID, "issue", issueNum, "error", stateErr)
	} else if state.Closed {
		r.log.Info("title-rejection escalation: issue already closed, skipping comment and labels",
			"task_id", task.ID, "issue", issueNum)
		return nil
	}

	comment := buildTitleRejectionComment(parsed, task.Title, task.Labels)

	if err := ghIssueComment(ctx, task.ProjectPath, issueNum, comment); err != nil {
		return fmt.Errorf("post comment: %w", err)
	}

	addLabels := []string{labelPilotFailed, labelPilotTitleRejected}
	var removeLabels []string
	// GH-5077: advance the pilot-failed-retry-N ladder in the same label
	// mutation as the pilot-failed application itself — a separate follow-up
	// call would leave a race window where another reader observes
	// pilot-failed without its ladder rung. Only advance when the state read
	// above succeeded (stateErr == nil) and the issue did not already carry
	// pilot-failed: a repeat escalation for an already-failed issue (e.g. the
	// same non-conventional title rejected a 3rd, 4th... time) is a duplicate
	// fail-label event and must not advance the ladder again.
	// GH-5098: retryladder.Advance is the reusable stamp+advance-in-one-
	// mutation helper — it folds the already-failed guard in above (returns
	// "","",false when hasFailed) so this callsite only needs to gate on the
	// state read having succeeded, matching the original inline behavior
	// byte-for-byte.
	var exhausted bool
	if stateErr == nil {
		if add, remove, exh := retryladder.Advance(state.Labels, state.HasLabel(labelPilotFailed)); add != "" {
			addLabels = append(addLabels, add)
			if remove != "" {
				removeLabels = append(removeLabels, remove)
			}
			exhausted = exh
		}
	}
	// GH-5079: the ladder reaching its terminal rung means the retry budget
	// declared for this issue is spent — park it under pilot-needs-human
	// (GH-5056's admission check, handlers.go:751, then refuses to
	// re-dispatch it) in the same mutation, mirroring escalateBasePresenceHold
	// (dispatcher.go) and autopilot's escalateAndHold: sheds pilot-retry-ready
	// too, enforcing the GH-5042/PR#5048 never-coexist invariant at this site.
	if exhausted {
		addLabels = append(addLabels, labelPilotNeedsHuman)
		removeLabels = append(removeLabels, labelPilotRetryReady)
	}

	// Best-effort; log but don't fail.
	if err := ghEditLabels(ctx, task.ProjectPath, issueNum, addLabels, removeLabels); err != nil {
		r.log.Warn("title-rejection: failed to add labels",
			"task_id", task.ID, "issue", issueNum, "error", err)
	}

	// GH-5079: fire the exhaustion escalation regardless of whether the label
	// mutation above succeeded — mirrors escalateBasePresenceHold's stance
	// (dispatcher.go) that operator visibility must not rest entirely on a
	// gh CLI call that can itself fail. Routes as alerts.EventTypeEscalation
	// (AlertEventTypeEscalation) so it renders through the PR#5069
	// event.Error fallback in handleEscalation, rather than the blank
	// circuit-breaker template.
	if exhausted {
		reason := fmt.Sprintf(
			"issue #%s exhausted its pilot-failed-retry ladder (%s) after repeated non-conventional-title rejections — parked pilot-needs-human",
			issueNum, labelPilotFailedRetryExhausted,
		)
		r.emitAlertEvent(AlertEvent{
			Type:      AlertEventTypeEscalation,
			TaskID:    task.ID,
			TaskTitle: task.Title,
			Project:   task.ProjectPath,
			Error:     reason,
			Timestamp: time.Now(),
			Metadata: map[string]string{
				"task_id": task.ID,
				"issue":   issueNum,
				"project": task.ProjectPath,
				"reason":  reason,
				"label":   labelPilotNeedsHuman,
			},
		})
	}
	return nil
}

// ghIssueComment comments on issueID. dir is resolved through
// ghDirForExecutionPath (TASK-651): for an agent workspace on record the
// command runs in the daemon's repository with its `--repo` argument; an
// error of the resolve is the error here and no gh command runs.
func ghIssueComment(ctx context.Context, dir, issueID, body string) error {
	ghDir, repoArgs, err := ghDirForExecutionPath(ctx, dir)
	if err != nil {
		return fmt.Errorf("gh issue comment: %w", err)
	}
	args := append([]string{"issue", "comment", issueID, "--body", secretpatterns.Redact(body)}, repoArgs...)
	cmd := withGhCredentials(ctx, exec.CommandContext(ctx, "gh", args...))
	if ghDir != "" {
		cmd.Dir = ghDir
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("gh issue comment: %w (stderr: %s)", err, stderr.String())
	}
	return nil
}

// ghAddLabels adds labels to issueID; dir is resolved as in ghIssueComment.
func ghAddLabels(ctx context.Context, dir, issueID string, labels []string) error {
	ghDir, repoArgs, err := ghDirForExecutionPath(ctx, dir)
	if err != nil {
		return fmt.Errorf("gh issue edit: %w", err)
	}
	return ghEditLabelsIn(ctx, ghDir, repoArgs, issueID, labels, nil)
}

// ghEditLabels adds and removes GitHub issue labels via a single `gh issue
// edit` call. Used by stallTaskAfterRepickHardCap (dispatcher.go, GH-4454
// subtask 3) to swap pilot-failed/pilot-in-progress for pilot-blocked in one
// shot, alongside ghAddLabels' add-only callers.
//
// GH-4526: `gh issue edit` validates every label it references — both
// --add-label and --remove-label — against the repo's label set before
// applying anything, and fails the whole call atomically if any one of them
// is missing (`gh issue edit: 'pilot-failed' not found`). Hosted tenant
// repos are onboarded with zero pre-existing pilot-* labels, so the very
// first surfacing call (e.g. stallTaskAfterRepickHardCap) failed outright on
// every fresh repo. Pre-creating whatever labels this call is about to
// reference sidesteps that without a separate onboarding step.
//
// dir is resolved as in ghIssueComment.
func ghEditLabels(ctx context.Context, dir, issueID string, addLabels, removeLabels []string) error {
	ghDir, repoArgs, err := ghDirForExecutionPath(ctx, dir)
	if err != nil {
		return fmt.Errorf("gh issue edit: %w", err)
	}
	return ghEditLabelsIn(ctx, ghDir, repoArgs, issueID, addLabels, removeLabels)
}

// ghEditLabelsIn is ghEditLabels with the directory and the repository
// arguments of ghDirForExecutionPath, for each gh command it starts.
func ghEditLabelsIn(ctx context.Context, dir string, repoArgs []string, issueID string, addLabels, removeLabels []string) error {
	ghEnsureLabels(ctx, dir, repoArgs, append(append([]string{}, addLabels...), removeLabels...))

	args := []string{"issue", "edit", issueID}
	for _, l := range addLabels {
		args = append(args, "--add-label", l)
	}
	for _, l := range removeLabels {
		args = append(args, "--remove-label", l)
	}
	args = append(args, repoArgs...)
	cmd := withGhCredentials(ctx, exec.CommandContext(ctx, "gh", args...))
	if dir != "" {
		cmd.Dir = dir
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("gh issue edit: %w (stderr: %s)", err, stderr.String())
	}
	return nil
}

// pilotLabelColor is applied to any pilot-* label ghEnsureLabels has to
// create on demand — a plain, unobtrusive gray. The color is cosmetic only;
// nothing in the dispatch pipeline reads it back.
const pilotLabelColor = "ededed"

// ghEnsureLabels idempotently creates any of the given labels that don't yet
// exist on the repo. `gh label create --force` updates-in-place rather than
// erroring when the label is already present, so repeat calls are no-ops.
// Best-effort: a creation failure (e.g. missing repo permissions) is not
// fatal here — the caller's own `gh issue edit` is the source of truth for
// whether the edit itself ultimately succeeded. repoArgs (the `--repo`
// argument of ghDirForExecutionPath, or none) go on each command.
func ghEnsureLabels(ctx context.Context, dir string, repoArgs []string, labels []string) {
	seen := make(map[string]bool, len(labels))
	for _, l := range labels {
		if l == "" || seen[l] {
			continue
		}
		seen[l] = true
		args := append([]string{"label", "create", l, "--color", pilotLabelColor, "--force"}, repoArgs...)
		cmd := withGhCredentials(ctx, exec.CommandContext(ctx, "gh", args...))
		if dir != "" {
			cmd.Dir = dir
		}
		_ = cmd.Run()
	}
}
