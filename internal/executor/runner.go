package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/executor/workflow"
	"github.com/qf-studio/pilot/internal/logging"
	"github.com/qf-studio/pilot/internal/memory"
	"github.com/qf-studio/pilot/internal/pricing"
	"github.com/qf-studio/pilot/internal/quality"
	"github.com/qf-studio/pilot/internal/replay"
	"github.com/qf-studio/pilot/internal/webhooks"
)

// permanentFailurePatterns are substrings in error messages that indicate
// failures which won't change between retries (e.g. invalid issue title).
// GH-2402: terminal-classify these so the poller stops the retry loop.
var permanentFailurePatterns = []string{
	titleRejectedErrorPrefix,
	// GH-6272: the secret gate refused the push; the same commits hold the same
	// secret on every retry. GH-7326: or GitHub refused it for a workflow file.
	pushRefusedMarker,
	// GH-3224: a no-op run (ghost-SHA guard tripped — both the worktree-HEAD and
	// post-push variants begin with this prefix) is deterministic: retrying the
	// identical prompt reproduces it (observed 4× on GH-3228). Classify terminal
	// so the poller labels pilot-blocked instead of burning cycles on pilot-failed
	// retries. A human (or a re-dispatch carrying the EvidenceBackedSpecDirective)
	// resolves it.
	"no new commit produced",
	// GH-4586: the GH-4496 memory-doc deletion hard veto (git.go
	// EnforceMemoryDocDeletionGuard) is deterministic — the branch's diff
	// deleted an indexed memory doc outside its lane, and re-running the
	// identical prompt against the identical diff reproduces the same veto
	// every time. Referencing the sentinel error directly (rather than
	// duplicating its text) keeps this pattern from drifting out of sync with
	// git.go if the wording ever changes there.
	ErrMemoryDocDeletionVetoed.Error(),
	// GH-5445: an auto-preserve outcome — fired from either
	// git_freshness.go's no-op-classification path (applyGhostSHAGuard) or
	// this file's preserveDirtyOrFail dirty-worktree path — means the
	// worktree's real uncommitted work was already auto-committed and pushed
	// onto the task branch under a wip(...) commit. Re-picking is not just
	// wasteful here, it's actively destructive: CreateWorktreeWithBranch
	// always resets -B to origin/main, so a fresh retry generation can never
	// see the preserved commit, and that generation's own `git push -u`
	// can't land over it either (non-fast-forward against the sha already
	// pushed to the same branch). Observed on console GH-308
	// (2026-09-13, daemon.log 16:21:35Z–16:22:20Z): the preserved commit was
	// complete, test-passing work that a blind repick would have stranded.
	// Classify terminal so the dispatcher escalates to a human with the
	// preserved sha/branch instead of burning a retry generation.
	autoPreservedFailureMarker,
	// GH-5762: a push rejected as non-fast-forward against a remote head this
	// run did not push is deterministic — a re-pick starts from origin/main
	// and never fetches origin/<branch>, so it hits the identical rejection
	// (observed 6× on GH-5756, each run ~15 min). Terminal so the dispatcher
	// escalates with the remote SHA and recovery ref instead of burning up to
	// dispatcherInfraRepickCap runs.
	nonFastForwardTaskBranchMarker,
}

// nonFastForwardTaskBranchMarker is the phrase pushBranchWithRetry embeds in
// the error of a non-fast-forward rejection against a remote head the run did
// not push. IsPermanentFailure and TerminalStatus key off it (GH-5762).
const nonFastForwardTaskBranchMarker = "non-fast-forward against task branch"

// autoPreservedFailureMarker is the substring shared by both GH-4517
// auto-preserve error producers — git_freshness.go's
// "worktree had uncommitted work at no-op classification — auto-preserved
// as <sha> on branch <branch>; ..." and this file's preserveDirtyOrFail
// "worktree had uncommitted work <stage> — auto-preserved as <sha> on
// branch <branch>; ..." — that IsPermanentFailure above keys off to
// terminal-classify an auto-preserve outcome (GH-5445). dispatcher.go's
// parseAutoPreservedSHABranch scans for the same marker to pull the sha and
// branch out for the escalation comment.
const autoPreservedFailureMarker = "auto-preserved as "

// IsPermanentFailure reports whether an error message represents a
// deterministic failure that won't change between retries. Callers should
// label such failures with pilot-blocked instead of pilot-failed so the
// poller doesn't burn cycles on identical retries. GH-2402.
func IsPermanentFailure(errStr string) bool {
	if errStr == "" {
		return false
	}
	for _, pat := range permanentFailurePatterns {
		if strings.Contains(errStr, pat) {
			return true
		}
	}
	return false
}

// deterministicFailurePrefix marks a hard-guard veto (e.g. the GH-4496
// memory-doc deletion guard, or the intent-judge/quality-gate vetoes in
// runner.go / runner_decompose.go) that formats result.Error as
// "blocked: <underlying error>". Every such veto is deterministic by
// construction: it fires on the branch's actual diff/content, which a bare
// retry reproduces byte-for-byte. GH-4586.
const deterministicFailurePrefix = "blocked:"

// IsDeterministicFailure reports whether an error message represents a
// failure class that will reproduce identically on a bare retry — either a
// "blocked:"-prefixed hard-guard veto or any pattern IsPermanentFailure
// already flags. Dispatcher.beginWithGenerationRetry consults this (GH-4586)
// to route such failures straight to the operator-attention path instead of
// spending a fresh generation reproducing a failure that was never going to
// succeed.
func IsDeterministicFailure(errStr string) bool {
	if errStr == "" {
		return false
	}
	if IsPermanentFailure(errStr) {
		return true
	}
	return strings.HasPrefix(strings.TrimSpace(errStr), deterministicFailurePrefix)
}

// refusalErrorPrefix marks an execution error as a model refusal — the
// backend observed an explicit stop_reason "refusal" in the stream (not a
// text heuristic on the final error string) and formatted the resulting
// ClaudeCodeError as "refusal: <category>: <explanation>"
// (backend_claudecode.go, ErrorTypeRefusal). GH-5232: unlike env-class or
// deterministic failures, no execution-row structural corroboration is
// needed here — an explicit stop_reason is a stronger, unambiguous signal,
// so the dispatcher-side re-detection from persisted history (which only has
// exec.Error free text, no structural ErrorType column) can rely on prefix
// matching alone, mirroring deterministicFailurePrefix.
const refusalErrorPrefix = "refusal:"

// IsRefusalFailure reports whether an error message represents a model
// refusal (the model explicitly declined to continue the task via
// stop_reason "refusal") rather than a subprocess/API failure. Refusals are
// exempt from the dispatcher's identical-failure streak escalation
// (dispatcher.go priorClaimWasRefusal) because retrying reproduces the same
// decline every time — no amount of retrying fixes a policy-declined
// request; only revising the task text can. GH-5232.
func IsRefusalFailure(errStr string) bool {
	if errStr == "" {
		return false
	}
	return strings.HasPrefix(strings.TrimSpace(errStr), refusalErrorPrefix)
}

// envClassFailureSignatures are substrings in error messages that indicate
// the executor process itself could not authenticate to its model backend —
// a missing or invalid credential/env var, or a backend construction
// failure because none of the recognized credential env vars were set (see
// AnthropicBackend.IsAvailable, backend_anthropic.go:71, and the env var
// priority list at backend_anthropic.go:59-64) — rather than a genuine code
// failure. GH-5211: a missing ANTHROPIC_API_KEY reproduces byte-identically
// on every retry (same error text, 0 tokens, no diff, ~4s), which otherwise
// trips the dispatcher's identical-failure streak escalation
// (dispatcher.go priorClaimsHadIdenticalFailureStreak) after just
// consecutiveIdenticalFailureThreshold attempts, treating pure
// infrastructure as if the task's own code were broken.
var envClassFailureSignatures = []string{
	"ANTHROPIC_API_KEY",
	"PILOT_ENGINE_API_KEY",
	"ANTHROPIC_AUTH_TOKEN",
	"CLAUDE_CODE_OAUTH_TOKEN",
	// Backend-not-available construction errors — backend_anthropic.go:547
	// ("no API key configured for anthropic-api backend"), the analogous
	// backend_openai.go message, and preflight.go's checkOpenAIAPIKey
	// ("<type> backend requires an API key: ...") all phrase the failure
	// this way regardless of which specific env var was missing.
	"no API key configured",
	"requires an API key",
}

// EnvClassFailureDurationThreshold bounds how short an execution's duration
// must be for a text-matching failure to additionally qualify as env-class
// (IsEnvClassFailure). A genuine code failure that happens to mention one of
// these env var names (e.g. quoting a diff or config file) still takes real
// wall-clock time and produces tokens/output; a credential/env failure fails
// at process-start, before any model call completes. GH-5211.
const EnvClassFailureDurationThreshold = 60 * time.Second

// IsEnvClassFailureText reports whether errStr matches a credential/env
// signature. Text alone is NOT sufficient to classify a failure as
// env-class — see IsEnvClassFailure, which additionally requires structural
// corroboration from the execution record. GH-5211.
func IsEnvClassFailureText(errStr string) bool {
	if errStr == "" {
		return false
	}
	return containsAny(errStr, envClassFailureSignatures)
}

// IsEnvClassFailure reports whether a failed execution represents a
// credential/environment failure — infrastructure the executor could not
// even start against, not a genuine code failure — and should therefore be
// exempt from the dispatcher's identical-failure streak escalation. GH-5211.
// Both text and structural corroboration must hold:
//   - errStr matches a credential/env signature (IsEnvClassFailureText)
//   - the execution produced zero total tokens, no commit SHA, no PR URL,
//     and finished inside EnvClassFailureDurationThreshold
//
// The structural check guards against a genuine code failure that merely
// mentions one of these env var names (e.g. in output or a diff) — which
// would still have tokens and/or a deliverable — from being waved through
// as infrastructure.
func IsEnvClassFailure(errStr string, tokensTotal int64, commitSHA, prURL string, duration time.Duration) bool {
	if !IsEnvClassFailureText(errStr) {
		return false
	}
	return tokensTotal == 0 && commitSHA == "" && prURL == "" && duration < EnvClassFailureDurationThreshold
}

// MatchedEnvClassFailureSignature returns the first envClassFailureSignatures
// entry found in errStr (case-insensitive, the same matching logic
// IsEnvClassFailureText's containsAny uses), or "" if none match. GH-5217:
// the dispatcher's env-class failure streak alert names which
// credential/env signature is recurring (e.g. "ANTHROPIC_API_KEY") so an
// operator can tell which credential rotted without reading the raw error
// text.
func MatchedEnvClassFailureSignature(errStr string) string {
	if errStr == "" {
		return ""
	}
	textLower := toLowerASCII(errStr)
	for _, sig := range envClassFailureSignatures {
		if containsSubstr(textLower, toLowerASCII(sig)) {
			return sig
		}
	}
	return ""
}

// reapErrorSignatures are substrings written by the dispatcher's stale-task
// recovery (dispatcher.go recoverStaleRunningTasks / recoverStaleQueuedTasks)
// when a daemon restart orphans a running or queued execution row. These
// describe operational noise from the restart itself, not a genuine
// execution failure — the underlying task may already be shipped, or simply
// waiting for its next dispatch attempt. GH-3787.
var reapErrorSignatures = []string{
	"stale running task recovered",
	"stale queued task recovered",
	"queued task orphaned by restart",
}

// preflightFailureSignature marks an error produced by
// RunPreflightChecksCustom (preflight.go). GH-3787.
const preflightFailureSignature = "preflight check"

// PreflightBootGrace bounds how long after process start a preflight
// failure is treated as startup noise instead of a persistent problem.
// GH-3787: a check like claude_available can transiently fail immediately
// after a daemon restart/upgrade while its own environment (PATH, auth)
// is still settling.
const PreflightBootGrace = 2 * time.Minute

// processStartTime marks when this process began, used by IsInfraNoise to
// gate preflight failures to the PreflightBootGrace window. GH-3787.
var processStartTime = time.Now()

// IsInfraNoise reports whether an execution error represents operational
// noise — a dispatcher restart-reap row, rate limiting, an infra/plumbing
// failure, or a preflight check that failed within the startup grace window
// — rather than a genuine execution failure. GH-3787: callers that track a
// bounded failed-retry budget (poller pilot-failed-retry-N labels) must not
// consume that budget for these outcomes, or a daemon restart can exhaust
// retries on work that already shipped.
func IsInfraNoise(errStr string) bool {
	return isInfraNoiseAt(errStr, time.Since(processStartTime))
}

// isInfraNoiseAt is the time-injectable core of IsInfraNoise so tests don't
// depend on real elapsed wall-clock time.
func isInfraNoiseAt(errStr string, sinceProcessStart time.Duration) bool {
	if errStr == "" {
		return false
	}
	if containsAny(errStr, reapErrorSignatures) {
		return true
	}
	if containsAny(errStr, rateLimitedSignatures) {
		return true
	}
	if containsAny(errStr, infraErrorSignatures) {
		return true
	}
	if sinceProcessStart < PreflightBootGrace && containsAny(errStr, []string{preflightFailureSignature}) {
		return true
	}
	return false
}

// gitPushRetryAttempts / gitPushRetryDelay and prCreateRetryAttempts /
// prCreateRetryDelay bound the retry loops around the child push/PR-create
// step (GH-3785). Prior behavior gave up on the first transient failure,
// leaving committed work reachable only via a bare sha in the parent's
// failure message. A short bounded retry absorbs transient network/API
// blips without materially slowing down a genuine, persistent failure.
const (
	gitPushRetryAttempts  = 3
	gitPushRetryDelay     = 300 * time.Millisecond
	prCreateRetryAttempts = 3
	prCreateRetryDelay    = 300 * time.Millisecond
)

// finalizeGitTimeout bounds the fresh context finalizeCtx grants once the
// backend has finished and the task's own timeout ctx has already expired.
// Commit-count verification, push, and PR/MR creation never legitimately
// need anywhere near the (up to 60m) ceiling given to a Claude Code session
// — a handful of `git`/`gh` calls plus their small built-in retry loops
// (gitPushRetryAttempts/prCreateRetryAttempts) comfortably fit in 5 minutes.
const finalizeGitTimeout = 5 * time.Minute

// finalizeCtx returns a context safe to run post-backend git/gh finalization
// (commit-count guard, push, PR/MR create) on.
//
// GH-5342: the task ctx is deadline-bound to the complexity timeout
// (executeWithOptions ~runner.go:3203) and stays in force across the whole
// backend execution. When the backend legitimately uses the full timeout —
// e.g. a long, successful Claude Code run that lands real commits right up
// against the wall clock — ctx's deadline has already passed by the time
// finalization runs. Every downstream git/gh call on that same ctx then
// fails instantly with "context deadline exceeded", and (before this fix)
// the no-commits guard immediately below treated that failure as "zero
// commits" and recorded the task as no_op — discarding a fully committed,
// never-pushed solution (GH-263 x3: same committed work, same false no_op,
// three separate runs).
//
// A real cancellation (context.Canceled — explicit stop request or process
// shutdown) is left untouched, since that's a genuine "stop now" signal, not
// an exhausted budget on otherwise-complete work. Only a blown (or, GH-5891,
// nearly blown) deadline gets a fresh, bounded window to finish saving
// already-completed work.
//
// GH-5346: the fresh window is built on context.WithoutCancel(ctx) rather
// than context.Background() — a plain Background() root silently dropped
// every value threaded onto the task ctx (request-scoped trace/log fields,
// per-task deadlines set by callers further up the stack) the moment a
// deadline blew, even though the whole point of this function is to keep
// finalization working like nothing happened. WithoutCancel preserves ctx's
// values and detaches only its Done()/Err() (which are already spent) and
// its cancellation propagation — exactly the two properties we need to shed.
//
// GH-5891: the window is also granted while the deadline is still ahead but
// closer than budget (the "seconds left" tail): a child of the task ctx would
// die mid-step and all CreatePR attempts, 300 ms apart, would fail with
// "context deadline exceeded" (GH-5861 signature). A cancel that arrives during
// the fresh window still ends it (AfterFunc, as in evidenceBudgetCtx), but a
// cancel issued after the deadline already blew is not seen — ctx.Err() is
// sticky at DeadlineExceeded.
func finalizeCtx(ctx context.Context, budget time.Duration) (context.Context, context.CancelFunc) {
	if ctx.Err() == nil {
		deadline, ok := ctx.Deadline()
		if !ok {
			return context.WithCancel(ctx)
		}
		remaining := time.Until(deadline)
		if remaining >= budget {
			return context.WithCancel(ctx)
		}
		logging.WithComponent("executor.finalize").Info("Finalize window granted on a live ctx with a short deadline",
			slog.Duration("remaining", remaining),
			slog.Duration("budget", budget),
		)
	} else if ctx.Err() != context.DeadlineExceeded {
		return context.WithCancel(ctx)
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), budget)
	stop := context.AfterFunc(ctx, func() {
		if errors.Is(ctx.Err(), context.Canceled) {
			cancel()
		}
	})
	return wctx, func() {
		stop()
		cancel()
	}
}

// logGitCtxErr logs a post-backend git/gh call failure, downgrading to
// Debug only when the call ran on a ctx whose deadline had already blown
// (context.DeadlineExceeded) at the time it was made.
//
// GH-5342 (subtask 4): several classification-only git calls made right
// after the backend returns — the no-commit-retry's pre/post commit-count
// checks (runner.go ~4354/~4477) and the ghost-SHA / dirty-worktree
// backstop checks (git_freshness.go) — deliberately keep sharing the
// task's own ctx rather than getting a finalizeCtx-style fresh window,
// because their fast failure on an already-exhausted ctx is exactly what
// gates the retry/backstop logic that follows them (see GH-5342-3's
// resolution note on the no-commit-retry gate). That's correct behavior,
// but every one of those fast failures is a "context deadline exceeded"
// that used to log at Warn — daemon-log noise for an expected, designed
// outcome, not evidence of an actual git/gh problem.
//
// GH-5346: an explicit context.Canceled is NOT downgraded here — unlike a
// blown deadline, a real cancellation (stop request, process shutdown) is
// exactly the kind of unexpected mid-flight interruption that's worth a
// Warn: it's the signal the push+hold path uses to decide committed work
// needs a human's attention. Debug is reserved for the designed, expected
// deadline-exceeded case.
func logGitCtxErr(ctx context.Context, log *slog.Logger, msg string, attrs ...any) {
	if ctx.Err() == context.DeadlineExceeded {
		log.Debug(msg, attrs...)
		return
	}
	log.Warn(msg, attrs...)
}

// formatGitStepFailureWithRecovery builds the result.Error string for a
// push or PR-create step that exhausted its retries while committed work
// still sits in the worktree. It pins the current HEAD under a
// refs/pilot-recovery/<task-id> ref (GitOperations.CreateRecoveryRef) so
// cleanup can never garbage-collect the commits, then names the failing
// step, the attempt count, and the raw stderr (already embedded in stepErr
// via GitOperations' "%w: %s" wrapping) alongside recovery instructions —
// branch name, sha, and the pinned ref — so the parent failure message and
// issue comment are actionable instead of a bare sha. GH-3785.
func formatGitStepFailureWithRecovery(ctx context.Context, git *GitOperations, step string, attempts int, stepErr error, taskID, branch, sha string) string {
	// GH-5867: the step that just failed may have burned the remainder of the
	// task deadline (evidence, retries); the recovery ref is the only thing
	// keeping the pushed commits reachable, so it gets a fresh window rather
	// than failing instantly on the dead ctx. A real cancellation is not
	// extended (finalizeCtx).
	ctx, cancel := finalizeCtx(ctx, finalizeGitTimeout)
	defer cancel()
	recoveryRef, refErr := git.CreateRecoveryRef(ctx, taskID, "HEAD")
	shortSHA := sha
	if len(shortSHA) > 7 {
		shortSHA = shortSHA[:7]
	}
	recovery := fmt.Sprintf("branch=%s sha=%s", branch, shortSHA)
	if refErr == nil && recoveryRef != "" {
		recovery += fmt.Sprintf(" recovery_ref=%s", recoveryRef)
	} else if refErr != nil {
		recovery += fmt.Sprintf(" (recovery ref also failed: %v)", refErr)
	}
	// GH-5720: a push error is git's whole stderr ("To <url>" header first);
	// the Linear/GitHub reason text keeps only the first line, which would be
	// that header and cut off the recovery tail. Reduce it to the one-line cause.
	detail := fmt.Sprint(stepErr)
	if step == "push" {
		detail = PushFailureReason(stepErr)
	}
	return fmt.Sprintf("%s failed after %d attempt(s): %s — recovery: %s", step, attempts, detail, recovery)
}

// Non-failure terminal-outcome signatures. The dispatcher classifies an execution
// by the deterministic fragments the runner (or its subprocess) writes to
// result.Error, so the dashboard's "failed" count reflects genuine task failures
// only. Matching is case-insensitive (see containsAny). Evaluation order in
// outcomeClassifiers is significant. TASK-358.
var (
	// noOp: the agent produced no code change for a non-failure reason — the work
	// was already on the base branch (TASK-321 phantom no-op) or it made no edits.
	noOpErrorSignatures = []string{
		"no new commit produced",      // ghost-SHA guard: HEAD/post-push SHA matches base
		"no commits relative to base", // PR guard: empty branch
		"no_changes",                  // tagged no-change run
		"made no code changes",        // legacy no-change message (lacks the "no_changes:" prefix)
	}
	// rateLimited: provider/model quota was hit — transient, not a failure.
	rateLimitedSignatures = []string{
		"hit your limit",
		"rate limit",
		"usage limit",
	}
	// skipped: the task never really executed — no worker picked it up, or the run
	// was cancelled (shutdown / context canceled).
	skippedSignatures = []string{
		"stale queued task recovered",
		"context canceled",
		"context cancelled",
		// GH-3764: a stale queued epic attempt that fires after the parent already
		// closed correctly refuses via ErrParentDone (epic.go:602) — wrapped as
		// "failed to create sub-issues: parent task is already done; refusing to
		// create sub-issues" (runner.go ExecuteSubIssues path). IsParentDoneSkip
		// (epic.go:610) already documents this as a benign skip; this signature is
		// what actually makes TerminalStatus honor that instead of reporting "failed"
		// for duplicate work.
		ErrParentDone.Error(),
	}
	// stalled: an incomplete run — watchdog stall or per-task budget cap.
	stalledErrorSignatures = []string{
		"session stalled",
		"budget limit exceeded",
	}
	// infra: operational/plumbing failure — the agent's work may be fine but Pilot
	// could not run or land it (resource kill, push/PR/worktree/branch failure).
	infraErrorSignatures = []string{
		"oom_killed",
		"exit code 137",
		"sigkill",
		"signal: killed",
		"push failed",
		"pr creation failed", // distinct from "PR creation refused" (a genuine title-guard failure)
		"worktree creation failed",
		"create/switch branch",
		"branch switch failed",
	}
)

// outcomeClassifiers is the ordered fallback table used when result.Outcome was
// not set explicitly (older rows, or terminal paths that pre-date Outcome). First
// match wins, so the most "this isn't a failure" signal (no-op) is checked before
// the most failure-like (infra). TASK-358.
var outcomeClassifiers = []struct {
	status     string
	signatures []string
}{
	{"no_op", noOpErrorSignatures},
	{"rate_limited", rateLimitedSignatures},
	{"skipped", skippedSignatures},
	{"stalled", stalledErrorSignatures},
	{"infra", infraErrorSignatures},
}

// OutcomeQualityGateFailed tags a result whose quality gates failed. The error
// text quotes raw gate output, so TerminalStatus must not substring-classify it.
const OutcomeQualityGateFailed = "quality_gate_failed"

// TerminalStatus maps a finished ExecutionResult to the status persisted in the
// executions table so the dashboard's "failed" count reflects genuine task
// failures only. Non-failure outcomes (no-op / rate-limited / skipped / stalled /
// infra / declined) get their own status instead of collapsing into "failed",
// which historically inflated the QUEUE card. TASK-358.
//
// Precedence: Success → Declined → explicit Outcome tag → ordered error-signature
// table → "failed". A genuine failure (quality gates, planning, unknown exit) has
// none of the non-failure signals and correctly falls through to "failed".
func TerminalStatus(result *ExecutionResult) string {
	if result == nil {
		return "failed"
	}
	if result.Success {
		return "completed"
	}
	if result.Declined {
		return "declined"
	}
	switch result.Outcome {
	case "declined":
		return "declined"
	case "no_op", "no_commits":
		return "no_op"
	case "stalled", "budget_exceeded":
		return "stalled"
	case "rate_limited":
		return "rate_limited"
	case "infra":
		return "infra"
	case "skipped":
		return "skipped"
	case "superseded":
		return "superseded"
	case "needs_human":
		return "needs_human"
	case OutcomeQualityGateFailed:
		// Genuine failure; its Error quotes gate output, which must not be
		// scanned for the non-failure signatures below (GH-5622).
		return "failed"
	}
	// GH-6272: a push the secret gate refused is held for a human, never infra;
	// so is one GitHub refused for a workflow file (GH-7326).
	if strings.HasPrefix(strings.TrimSpace(result.Error), pushRefusedMarker) {
		return "needs_human"
	}
	// GH-5762: the error still reads "push failed" (an infra signature), but a
	// non-fast-forward against the task branch is deterministic, not infra: the
	// dispatcher must see "failed" so it escalates instead of re-picking.
	if strings.Contains(result.Error, nonFastForwardTaskBranchMarker) {
		return "failed"
	}
	for _, c := range outcomeClassifiers {
		if containsAny(result.Error, c.signatures) {
			return c.status
		}
	}
	return "failed"
}

// StreamEvent represents a Claude Code stream-json event
type StreamEvent struct {
	Type          string          `json:"type"`
	Subtype       string          `json:"subtype,omitempty"`
	Message       *AssistantMsg   `json:"message,omitempty"`
	Result        string          `json:"result,omitempty"`
	IsError       bool            `json:"is_error,omitempty"`
	DurationMS    int             `json:"duration_ms,omitempty"`
	NumTurns      int             `json:"num_turns,omitempty"`
	ToolUseResult json.RawMessage `json:"tool_use_result,omitempty"`
	// Token usage (TASK-13)
	Usage *UsageInfo `json:"usage,omitempty"`
	Model string     `json:"model,omitempty"`
	// TotalCostUSD is the cost the CLI reports on its result event
	// (total_cost_usd). A pointer so an absent field stays distinguishable
	// from a reported $0. GH-5676.
	TotalCostUSD *float64 `json:"total_cost_usd,omitempty"`
	// Session ID for resume support (GH-1265)
	SessionID string `json:"session_id,omitempty"`
	// TaskID identifies a background task on task_started/task_notification
	// system events (GH-4357).
	TaskID string `json:"task_id,omitempty"`
	// Status carries the terminal status ("completed"/"failed"/"stopped") on
	// task_notification system events (GH-4357).
	Status string `json:"status,omitempty"`
	// Event carries the inner partial-message chunk when Type == "stream_event"
	// (emitted only with --include-partial-messages, GH-4501). These arrive
	// mid-turn — message_start, content_block_start/delta/stop, message_delta,
	// message_stop — solely to keep stdout non-silent during long "thinking"
	// turns; the complete "assistant" event still arrives separately afterward,
	// so only Type is captured here for classification, not full delta content.
	Event *StreamEventInner `json:"event,omitempty"`
	// ParentToolUseID is the id of the Task/Agent tool_use that spawned this
	// line's sub-agent; empty for the main agent (GH-6210).
	ParentToolUseID string `json:"parent_tool_use_id,omitempty"`
}

// StreamEventInner captures just the inner event type for a "stream_event"
// wrapper line (GH-4501). The delta/content_block payload shape varies by
// inner type (message_start, content_block_delta, message_delta, ...) and is
// intentionally not modeled here — these chunks exist to reset the stall
// watchdog's idle clock, not to be re-parsed as complete assistant output.
//
// Delta is the one exception: for a "message_delta" inner event, the model
// may report StopReason "refusal" — a deliberate decline to continue that is
// otherwise invisible outside the raw stream recording and surfaces as an
// undiagnosable "unknown: exit status 1" (empty stderr, generic exit code).
// GH-5232.
type StreamEventInner struct {
	Type  string            `json:"type"`
	Delta *StreamEventDelta `json:"delta,omitempty"`
}

// StreamEventDelta captures the fields of a "message_delta" inner stream
// event needed to detect a model refusal. GH-5232.
type StreamEventDelta struct {
	// StopReason is "refusal" when the model declined to continue the task.
	StopReason string `json:"stop_reason,omitempty"`
	// StopDetails carries the structured refusal category/explanation when
	// StopReason is "refusal".
	StopDetails *StreamStopDetails `json:"stop_details,omitempty"`
}

// StreamStopDetails is the structured payload accompanying a refusal
// stop_reason: a category (e.g. "cyber") and a human-readable explanation.
// GH-5232.
type StreamStopDetails struct {
	Type        string `json:"type,omitempty"`
	Category    string `json:"category,omitempty"`
	Explanation string `json:"explanation,omitempty"`
}

// UsageInfo represents token usage in stream events
type UsageInfo struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens,omitempty"`
	// CacheCreation splits CacheCreationInputTokens by cache TTL when the
	// stream reports it (GH-6355).
	CacheCreation *CacheCreationUsage `json:"cache_creation,omitempty"`
}

// CacheCreationUsage is the per-TTL split of the cache write tokens in a
// usage object: ephemeral_5m_input_tokens + ephemeral_1h_input_tokens equals
// cache_creation_input_tokens (GH-6355).
type CacheCreationUsage struct {
	Ephemeral5mInputTokens int64 `json:"ephemeral_5m_input_tokens,omitempty"`
	Ephemeral1hInputTokens int64 `json:"ephemeral_1h_input_tokens,omitempty"`
}

// CacheCreation1hInputTokens returns the 1-hour cache write tokens, or 0 when
// the stream gave only the total (then every write is priced as 5-minute).
func (u *UsageInfo) CacheCreation1hInputTokens() int64 {
	if u == nil || u.CacheCreation == nil {
		return 0
	}
	return u.CacheCreation.Ephemeral1hInputTokens
}

// AssistantMsg represents the message field in assistant events
type AssistantMsg struct {
	Content []ContentBlock `json:"content"`
}

// ContentBlock represents content in assistant messages.
// Also used for tool_result blocks in user messages (Qwen Code sends these
// in message.content[] instead of Claude Code's flat tool_use_result field).
type ContentBlock struct {
	Type string `json:"type"`
	// ID is the tool_use id on tool_use blocks (GH-6210).
	ID string `json:"id,omitempty"`
	// ToolUseID references the tool_use a tool_result block answers (GH-6210).
	ToolUseID string                 `json:"tool_use_id,omitempty"`
	Text      string                 `json:"text,omitempty"`
	Content   string                 `json:"content,omitempty"` // For tool_result blocks
	Name      string                 `json:"name,omitempty"`
	Input     map[string]interface{} `json:"input,omitempty"`
	IsError   bool                   `json:"is_error,omitempty"` // For tool_result blocks
}

// ToolResultContent represents tool result in user events
type ToolResultContent struct {
	ToolUseID string `json:"tool_use_id"`
	Type      string `json:"type"`
	Content   string `json:"content"`
	IsError   bool   `json:"is_error"`
}

// progressState tracks execution phase for compact progress reporting
type progressState struct {
	phase        string   // Current phase: Exploring, Implementing, Testing, Committing
	filesRead    int      // Count of files read
	filesWrite   int      // Count of files written
	commands     int      // Count of bash commands
	hasNavigator bool     // Project has Navigator
	navPhase     string   // Navigator phase: INIT, RESEARCH, IMPL, VERIFY, COMPLETE
	navIteration int      // Navigator loop iteration
	navProgress  int      // Navigator-reported progress
	exitSignal   bool     // Navigator EXIT_SIGNAL detected
	commitSHAs   []string // Extracted commit SHAs from git output
	// GH-4964: captured only when a structured exit signal explicitly opts
	// into the no-op/decline branch (no_op:true + non-empty reason) — see
	// SignalParser.NoOpExitReason. The bare mandatory exit signal never sets
	// these; exitSignalReason is empty unless exitSignalNoOp is true.
	exitSignalNoOp   bool
	exitSignalReason string
	// Metrics tracking (TASK-13)
	tokensInput              int64    // Input tokens used
	tokensOutput             int64    // Output tokens used
	cacheCreationInputTokens int64    // Cache creation input tokens (GH-2164)
	cacheCreation1hTokens    int64    // 1-hour TTL share of cacheCreationInputTokens (GH-6355)
	cacheReadInputTokens     int64    // Cache read input tokens (GH-2164)
	modelName                string   // Model used
	reportedCostUSD          *float64 // GH-5676: sum of CLI-reported total_cost_usd across invocations; nil if none reported
	// Note: filesChanged/linesAdded/linesRemoved tracked via git diff at commit time
	// Budget enforcement (GH-539)
	budgetExceeded bool               // Set when per-task token/duration limit is exceeded
	budgetReason   string             // Human-readable reason for budget cancellation
	budgetCancel   context.CancelFunc // Cancel function to terminate execution on budget breach
	// Stall detection (TASK-308)
	stallDetected bool // Set by stall watchdog when no event for stall_timeout
	// Smart retry tracking (GH-920)
	smartRetryAttempt int // Current retry attempt for error-based retries
	// Session resume support (GH-1265)
	sessionID string // Claude Code session ID for resume in the review-fix round
	// Modified files tracking (GH-1388)
	modifiedFiles []string // List of actually modified files from Write/Edit tool events
}

// addReportedCost folds one CLI-reported total_cost_usd into the running sum.
// nil (nothing reported) is a no-op, so reportedCostUSD stays nil — NULL in
// the store — unless at least one invocation actually reported a cost. GH-5676.
func (s *progressState) addReportedCost(v *float64) {
	if v == nil {
		return
	}
	sum := *v
	if s.reportedCostUSD != nil {
		sum += *s.reportedCostUSD
	}
	s.reportedCostUSD = &sum
}

// Task represents a task to be executed by the Runner.
// It contains all the information needed to execute a development task
// using Claude Code, including project context, branching options, and PR creation settings.
type Task struct {
	// ID is the unique identifier for this task (e.g., "TASK-123"). This is a
	// human-assigned label, not the DB primary key — it stays a separate log
	// field (e.g. for WS live-tail filters) even where ExecutionID is available.
	ID string
	// ExecutionID is the UUID of the memory.Execution row the dispatcher created
	// for this run (GH-3764). Set by the dispatcher before Execute is called so
	// that log/diagnostic/learning writes join against executions.id instead of
	// the human-readable task ID, which is not unique across retries/decompositions.
	ExecutionID string
	// Title is the human-readable title of the task.
	Title string
	// Description contains the full task description and requirements.
	Description string
	// Priority indicates task priority (lower numbers = higher priority).
	Priority int
	// ProjectPath is the absolute path to the project directory.
	ProjectPath string
	// Branch is the git branch name to create for this task (optional).
	Branch string
	// Verbose enables streaming Claude Code output to console when true.
	Verbose bool
	// CreatePR enables automatic GitHub PR creation after successful execution.
	CreatePR bool
	// BaseBranch specifies the base branch for PR creation (defaults to main/master).
	BaseBranch string
	// ImagePath is the path to an image file for multimodal analysis tasks (optional).
	ImagePath string
	// DirectCommit enables pushing directly to main without branches or PRs.
	// Requires executor.direct_commit=true in config AND --direct-commit flag.
	DirectCommit bool
	// SourceRepo is the source repository in "owner/repo" format (GH-386).
	// Used for cross-project execution validation to prevent issues from one repo
	// being executed against a different project.
	SourceRepo string
	// MemberID is the team member ID for permission checks (GH-634).
	// When set and a TeamChecker is configured, the runner enforces RBAC before execution.
	MemberID string
	// Labels contains issue labels (e.g., "no-decompose", "pilot").
	// Flows from GitHub/Linear adapter → executor for decomposition decisions (GH-727).
	Labels []string
	// AcceptanceCriteria contains extracted acceptance criteria from the issue body (GH-920).
	// When present, included in the prompt and verified before commit.
	AcceptanceCriteria []string
	// FromPR is the PR number to resume session context from (GH-1267).
	// When set and UseFromPR is enabled, uses --from-pr <N> to resume the session
	// linked to the original PR, giving Claude full context of previous changes.
	// Typically set for autopilot-fix issues to continue from the failed PR's session.
	FromPR int
	// FixFromSHA is the original PR's full head commit SHA, set only for
	// autopilot-fix issues that carried a sha: field in their autopilot-meta
	// comment (GH-5348). When set, the worktree for this task is cut from
	// this exact commit if Branch no longer exists on the remote (e.g. the
	// original PR's branch was deleted on close) — see
	// GitOperations.ResolveFixContinuationBaseRef. Without this, a deleted
	// fix branch silently rebuilt from main, discarding the original diff
	// (pilot-console #275 incident).
	FixFromSHA string
	// continuesFixPR is true when the run started on the commits of the pull
	// request FromPR: FixFromSHA was an ancestor of HEAD before the first session
	// (GH-7294). The runner sets it before a session runs (fixContinuesPR), because
	// the session can rebase the branch later, and again only when it cuts the
	// branch again for a split. pullRequestTitle and leasePushFixContinuation read
	// it. Never copied to a subtask.
	continuesFixPR bool
	// ContinueBranchSHA is the head a pre-PR hold pushed to origin/<Branch>
	// (GH-6233). The dispatcher sets it, with Branch, when the re-armed issue's
	// latest hold comment names a branch that still exists on the remote; the
	// worktree is then cut from that branch instead of the default branch, so the
	// retry continues the held work. Unlike FromPR it marks no borrowed PR
	// branch: the run may hold again, and no inherited-head lease is recorded.
	ContinueBranchSHA string
	// pushedWIPSHA is the commit SHA this run itself pushed to origin/<Branch>
	// through the GH-4517 auto-preserve backstop (GH-5762). Later steps
	// (adoption, self-review, co-author strip) may rewrite the branch, so the
	// final push is then a non-fast-forward against Pilot's own earlier push;
	// pushBranchWithRetry may lease against exactly this SHA and no other.
	// Unexported and run-scoped: never persisted, never set for a SHA Pilot did
	// not push.
	pushedWIPSHA string
	// inheritedHeadSHA is a stale task-branch head a previous run of this same
	// task left on origin with no open PR (GH-5864). The dispatcher records it
	// on the execution row on a re-pick and buildTaskFromExecution restores it
	// here; pushBranchWithRetry may lease on exactly this SHA and no other.
	// Never set for autopilot-fix continuations (FromPR > 0).
	inheritedHeadSHA string
	// billingMode is how this task's execution row is billed (GH-6016), set by
	// the dispatcher from the resolved credential before ExecutionLifecycle.Begin
	// stamps it. Empty reads back as unknown.
	billingMode string
	// SourceAdapter identifies the adapter that originated this task (GH-1471).
	// Examples: "github", "linear", "jira", "gitlab", "azuredevops"
	// When non-empty and not "github", epic sub-issue creation uses the SubIssueCreator
	// interface instead of the gh CLI.
	SourceAdapter string
	// SourceIssueID is the issue identifier in the source adapter (GH-1471).
	// For GitHub: numeric issue number as string (e.g., "123")
	// For Linear: full identifier (e.g., "APP-456")
	// For Jira: issue key (e.g., "PROJ-789")
	// Used as parentID when creating sub-issues via SubIssueCreator.
	SourceIssueID string
	// LocalMode enables problem-solving prompt without PR constraints (GH-2103).
	// When true, BuildPrompt skips Navigator detection and uses a focused
	// problem-solving prompt suitable for local execution.
	LocalMode bool
	// keepWorkspace is true when the directory of a LocalMode task had changes
	// before the run (GH-7285). They are the files of the user, so the run never
	// resets the directory. The runner sets it (markKeepWorkspace) and a subtask
	// inherits it (decompose.go createSubtasks).
	keepWorkspace bool
	// State is the current issue state in the source adapter (GH-2867).
	// Examples: "open", "closed", "merged"
	State string
	// ParentExecutionID is the resolved LogExecutionID() of the parent task that
	// spawned this one via in-process decomposition (decompose.go createSubtasks).
	// Decomposed subtasks never get their own dispatcher-assigned executions row —
	// they run inline inside the parent's single Execute() call — so without this,
	// LogExecutionID() fell back to the subtask's human-readable ID (e.g.
	// "GH-4021-2"), which has no matching executions row and trips the
	// execution_events FOREIGN KEY constraint on every stage write (GH-4032).
	ParentExecutionID string
	// IsCanary marks this task as belonging to a synthetic sandbox project
	// (ProjectConfig.Canary, GH-4240). Threaded through the executions row so
	// metrics/hydrators/dashboards can exclude it — the ledger
	// (executions/execution_events/execution_logs) is written exactly the
	// same regardless of this flag.
	//
	// Set at every fresh-intake construction site (GH-4648) by resolving the
	// owning project's config — there is no single chokepoint. Each adapter/
	// entrypoint that builds a brand-new Task from external input (issue,
	// chat message, CLI flag) is responsible for stamping it:
	//   - cmd/pilot/handler_common.go's handleIssueGeneric (all 7 SDK-adapter
	//     poller handlers: GitHub/Linear/Jira/Asana/Plane/GitLab/AzureDevOps)
	//   - internal/comms/handler.go (chat-triggered tasks: Telegram/Slack)
	//   - cmd/pilot/interactive.go and cmd/pilot/commands.go (direct CLI
	//     execution: `pilot task`, `pilot github run`, interactive prompt)
	// Sites that instead derive a Task from an existing parent/execution
	// (decomposed subtasks, epic sub-issues, dispatcher requeue/replay) must
	// propagate the parent's IsCanary rather than re-resolving config, so a
	// canary parent's descendants stay canary even if project config changes
	// mid-run.
	IsCanary bool
	// SkipQualityGates marks this task as read-only Q&A/analysis with no code
	// produced by design (GH-4876): comms question/research/planning/chat
	// tasks explicitly instructed "DO NOT make any changes". CreatePR==false
	// is NOT a reliable proxy for this — direct-commit and other non-PR code
	// tasks also have CreatePR==false but do write files and must still run
	// gates. Only set this for task-construction sites that are certain no
	// code will be written; it skips both the GH-363 build/test auto-enable
	// and any explicitly configured quality checker.
	SkipQualityGates bool
}

// LogExecutionID returns the ID that runner-side writes (execution_logs.execution_id,
// pattern_feedback.execution_id, execution_events.execution_id) should join against
// the executions table with. It prefers ExecutionID (the dispatcher-assigned UUID),
// then ParentExecutionID (borrowed from the parent task for decomposed subtasks,
// GH-4032), then falls back to the human-readable ID — the last resort for epic
// sub-issues built directly via &Task{} (epic.go) and local/bench runs outside the
// dispatcher, where logging still works, just without a join. GH-3764.
func (t *Task) LogExecutionID() string {
	if t.ExecutionID != "" {
		return t.ExecutionID
	}
	if t.ParentExecutionID != "" {
		return t.ParentExecutionID
	}
	return t.ID
}

// GHIssueRef returns the bare issue number the gh CLI's positional issue
// argument requires (e.g. "95"). Passing the human-readable, prefixed ID
// ("GH-95") instead fails every gh issue close/edit/comment call with
// "invalid issue format" (GH-4405) — the epic close/label/comment
// side-effects (parent close, coverage-gap label, coverage-gap comment,
// progress comments) silently degraded to WARN because callers used t.ID
// directly. Prefers SourceIssueID (already bare for GitHub-sourced tasks —
// see its field doc above), falling back to stripping the "GH-" prefix from
// ID for tasks built directly as &Task{} without SourceIssueID populated
// (e.g. epic.go sub-issue helpers).
func (t *Task) GHIssueRef() string {
	if t.SourceIssueID != "" {
		return t.SourceIssueID
	}
	return strings.TrimPrefix(t.ID, "GH-")
}

// QualityGateResult represents the result of a single quality gate check.
type QualityGateResult struct {
	// Name is the gate name (e.g., "build", "test", "lint")
	Name string
	// Passed indicates whether the gate passed
	Passed bool
	// Duration is how long the gate took to run
	Duration time.Duration
	// RetryCount is the number of retries attempted (0 if passed first try)
	RetryCount int
	// Error contains the error message if the gate failed
	Error string
	// Command is the command that actually ran (after any toolchain fallback)
	Command string
	// ExitCode is the gate command's exit status
	ExitCode int
	// Output is the combined stdout+stderr of the final attempt
	Output string
	// RunnerMissing is true when the gate's runner binary was not found (exit 127 or an absent make target)
	RunnerMissing bool
}

// QualityGatesResult represents the aggregate quality gate results.
type QualityGatesResult struct {
	// Enabled indicates whether quality gates were configured and run
	Enabled bool
	// AllPassed indicates whether all gates passed
	AllPassed bool
	// Gates contains individual gate results
	Gates []QualityGateResult
	// TotalDuration is the total time spent running all gates
	TotalDuration time.Duration
	// TotalRetries is the sum of all retry attempts across gates
	TotalRetries int
	// HeadSHA is the worktree HEAD when the gate run ended (GH-5890). Empty
	// when it could not be read. Acceptance evidence reuses gate output only
	// while the pushed HEAD still equals it.
	HeadSHA string
}

// ExecutionResult represents the result of task execution by the Runner.
// It contains the execution outcome, any output or errors, and metrics
// about resource usage including token counts and estimated costs.
type ExecutionResult struct {
	// TaskID is the identifier of the executed task.
	TaskID string
	// Success indicates whether the task completed successfully.
	Success bool
	// Output contains the final output from Claude Code.
	Output string
	// Error contains error details if the execution failed.
	Error string
	// Duration is the total execution time.
	Duration time.Duration
	// PRUrl is the URL of the created pull request (if CreatePR was enabled).
	PRUrl string
	// CommitSHA is the git commit SHA of the last commit made during execution.
	CommitSHA string
	// BranchPushed is holdPushedBranch's push result: true pushed, false the
	// push failed, nil no push was attempted (direct-commit mode). Persisted
	// as executions.branch_pushed. GH-5715. GH-6664: also true when a PR
	// creation site fails after the push (acceptance evidence left a file
	// changed).
	BranchPushed *bool
	// TokensInput is the number of input tokens consumed.
	TokensInput int64
	// TokensOutput is the number of output tokens generated.
	TokensOutput int64
	// TokensTotal is the total token count (input + output).
	TokensTotal int64
	// CacheCreationInputTokens is the number of cache creation input tokens (GH-2164).
	CacheCreationInputTokens int64
	// CacheCreation1hInputTokens is the part of CacheCreationInputTokens
	// written with the 1-hour cache TTL, priced at 2x input (GH-6355).
	CacheCreation1hInputTokens int64
	// CacheReadInputTokens is the number of cache read input tokens (GH-2164).
	CacheReadInputTokens int64
	// ResearchTokens is the number of tokens used by parallel research phase (GH-217).
	ResearchTokens int64
	// EstimatedCostUSD is the estimated cost in USD based on token usage.
	EstimatedCostUSD float64
	// ReportedCostUSD is the cost the Claude Code CLI itself reported
	// (total_cost_usd), summed across invocations. Nil when none was reported.
	// Kept beside EstimatedCostUSD, which it does not replace. GH-5676.
	ReportedCostUSD *float64
	// FilesChanged is the number of files modified during execution.
	FilesChanged int
	// LinesAdded is the number of lines added across all changes.
	LinesAdded int
	// LinesRemoved is the number of lines removed across all changes.
	LinesRemoved int
	// ModelName is the Claude model used for execution.
	ModelName string
	// EffortLevel is the API effort level used (e.g., "low", "medium", "high"). GH-2807.
	EffortLevel string
	// ComplexityLevel is the detected task complexity tier (e.g., "trivial", "simple", "medium", "complex"). GH-2807.
	ComplexityLevel string
	// QualityGates contains the results of quality gate checks (if enabled)
	QualityGates *QualityGatesResult
	// ContractEvidence contains the outcome of the Contract Evidence gate
	// (TASK-460 doc-vs-wire leg, GH-5009/GH-5012), when the gate ran. Nil
	// when no ContractDependencyLookup is configured or the diff touched no
	// contract_files-matching path.
	ContractEvidence *ContractEvidenceOutcome
	// IsEpic indicates this result is from epic planning (not execution)
	IsEpic bool
	// EpicPlan contains the planning result for epic tasks (GH-405)
	EpicPlan *EpicPlan
	// PrePRReview is the outcome of the pre-PR review (TASK-620); nil when the
	// mode is off. Shadow mode records it and acts on nothing.
	PrePRReview *PrePRReviewOutcome
	// IntentWarning carries the unfixable pre-push lint issues, and with
	// run_as_user set a failed restore of the settings file in the deferred
	// cleanup of a run that has a PR it did not push (failRunOnSettingsRestore,
	// GH-6626, GH-6661). Only pilot github run shows the warning, in its
	// execution comment (buildExecutionComment); the completion memory holds
	// the lint issues but not the restore failure, which on a daemon run
	// reaches only the log.
	IntentWarning string
	// TitleRejected indicates the task failed at the conventional-commit title
	// guard and the runner has already posted a structured "how to fix" comment
	// (GH-2363). Callers should skip their generic failure-comment path.
	TitleRejected bool
	// Declined is true when Claude explicitly refused the task as unactionable,
	// emitting a DECLINED:<reason> marker in its response (GH-2777).
	// When true, callers should add pilot-needs-clarification instead of pilot-failed.
	Declined bool
	// DeclinedReason is the human-readable reason Claude provided for the decline.
	DeclinedReason string
	// Outcome is a fine-grained terminal classification ("declined", "no_op",
	// "no_commits", "stalled", "budget_exceeded", "superseded", "needs_human")
	// used by the dispatcher to pick the persisted execution status instead of
	// collapsing every !Success result into "failed". Empty means "classify
	// from Success/Declined/Error". TASK-358. "superseded" (GH-4656): the
	// PR-creation preflight found the task's GitHub issue already closed —
	// another run delivered this scope first. "needs_human" (GH-5399): set by
	// holdPushedBranch when salvaged work was pushed but automated gates
	// couldn't run/pass without re-invoking the backend past its deadline —
	// a human needs to review the held branch.
	Outcome string
	// PeakRSSMB is the peak subprocess RSS in MiB collected by the RSS sampler. GH-3028.
	// Zero on non-Linux/darwin platforms or when the sampler had no data.
	PeakRSSMB int
	// FinalRSSMB is the subprocess RSS at exit. GH-3028.
	FinalRSSMB int
}

// ProgressCallback is a function called during execution with progress updates.
// It receives the task ID, current phase name, progress percentage (0-100),
// and a human-readable message describing the current activity.
type ProgressCallback func(taskID string, phase string, progress int, message string)

// TokenCallback is a function called during execution with token usage updates.
// It receives the task ID, input tokens, output tokens, and the model name (may be empty
// before the first stream event arrives — callers should fall back to a default).
type TokenCallback func(taskID string, inputTokens, outputTokens int64, modelName string)

// TokenLimitCallback is called during execution with per-event token deltas.
// It returns true if execution should continue, false if the per-task token/duration
// limit has been exceeded and execution should be cancelled.
type TokenLimitCallback func(taskID string, deltaInput, deltaOutput int64) bool

// SubIssuePRCallback is called when a sub-issue PR is created during epic execution.
// Signature matches Controller.OnPRCreated so it can be wired directly.
type SubIssuePRCallback func(prNumber int, prURL string, issueNumber int, headSHA string, branchName string, issueNodeID string)

// SubIssueMergeWaitFn blocks until the given PR number is merged (or returns an error
// if the PR was closed, conflicted, or the wait timed out). Used by ExecuteSubIssues
// to enforce sequential ordering: sub-issue N+1 only starts after sub-issue N is merged.
type SubIssueMergeWaitFn func(ctx context.Context, prNumber int) error

// SubIssuePRState is the merge state of a sub-issue's PR, as queried
// immediately before the child issue would be closed (GH-4697). State is
// GitHub's own vocabulary ("OPEN", "MERGED", "CLOSED") from `gh pr view
// --json state`.
type SubIssuePRState struct {
	State  string
	Merged bool
}

// SubIssuePRStateFn queries the current state of a sub-issue's PR by number.
// Optional override on Runner for testing; production default shells out to
// `gh pr view` (GH-4697).
type SubIssuePRStateFn func(ctx context.Context, projectPath string, prNumber int) (*SubIssuePRState, error)

// SubIssuePollerSkipFn is called with each newly-created GitHub sub-issue number and the
// owner/repo it was created in so the poller for that repo marks it as already-processed
// and does not re-dispatch it (GH-3240). The repo scopes the mark so a sub-issue number
// in one repo cannot suppress an unrelated same-numbered issue in another (GH-4110); an
// empty repo marks all pollers as a safe fallback.
type SubIssuePollerSkipFn func(issueNumber int, repo string)

// SubIssueCreator is an interface for creating sub-issues in external issue trackers.
// Adapters like Linear, Jira, GitLab, and Azure DevOps can implement this interface
// to allow epic decomposition to create sub-issues in the source tracker rather than GitHub.
type SubIssueCreator interface {
	// CreateIssue creates a new issue as a child of the given parent.
	// parentID: The parent issue identifier (e.g., "APP-123" for Linear, "PROJ-456" for Jira)
	// title: The issue title
	// body: The issue description/body
	// labels: Labels to apply to the new issue
	// Returns: identifier (e.g., "APP-124"), URL, error
	CreateIssue(ctx context.Context, parentID, title, body string, labels []string) (identifier string, url string, err error)
}

// PRCreator is an interface for creating pull/merge requests in external forges.
// Adapters like GitLab, Azure DevOps, etc. can implement this interface so the runner
// creates MRs via their native API instead of the gh CLI.
type PRCreator interface {
	// CreatePR creates a pull/merge request and returns its URL.
	CreatePR(ctx context.Context, sourceBranch, targetBranch, title, body string) (url string, err error)
}

// SubIssueLinker links a child issue to a parent issue using GitHub's native sub-issue API (GH-2211).
// *github.Client satisfies this interface via its LinkSubIssue method.
type SubIssueLinker interface {
	LinkSubIssue(ctx context.Context, owner, repo string, parentNum, childNum int) error
}

// Runner executes development tasks using an AI backend (Claude Code, OpenCode, etc.).
// It manages task lifecycle including branch creation, AI invocation,
// progress tracking, PR creation, and execution recording. Runner is safe for
// concurrent use and tracks all running tasks for cancellation support.
type Runner struct {
	// backend is the AI execution backend. GH-4703: do not call
	// r.backend.Execute(...) directly outside of backendExecute
	// (backend_execute_guard.go) — that wrapper is the single chokepoint
	// that assigns ExecuteOptions.ProjectPath and guards against it
	// silently collapsing to task.ProjectPath when worktree isolation was
	// expected. A direct r.backend.Execute call bypasses that guard.
	backend Backend // AI execution backend
	// navBootstrapAttempted holds project paths whose automatic Navigator
	// bootstrap already ran (or failed) in this process.
	navBootstrapAttempted sync.Map
	config                *BackendConfig
	onProgress            ProgressCallback
	progressCallbacks     map[string]ProgressCallback // Named callbacks for multi-listener support
	progressMu            sync.RWMutex                // Protects progressCallbacks
	tokenCallbacks        map[string]TokenCallback    // Named callbacks for token usage updates
	tokenMu               sync.RWMutex                // Protects tokenCallbacks
	mu                    sync.Mutex
	running               map[string]*exec.Cmd
	// execCancel holds a STACK of context.CancelFunc for each task.ID
	// currently inside executeWithOptions, guarded by mu alongside running.
	// GH-5400: `running` is populated only by direct exec.Cmd tracking, which
	// nothing in the current Claude Code / OpenCode / etc. backend path ever
	// writes to (ClaudeCodeBackend.executeWithFromPR owns its *exec.Cmd
	// entirely internally) — Cancel/IsRunning were therefore always no-ops
	// for a real execution despite reading like they worked (see
	// lifecycle.go's Cancel, which documents the same gap: "no PID/handle is
	// tracked anywhere for a running row"). execCancel closes that gap
	// without touching the Backend interface: executeWithOptions wraps its
	// ctx in context.WithCancel and registers the cancel func here for the
	// lifetime of the call, so canceling it propagates down through
	// backendExecute's ctx into exec.CommandContext, which SIGKILLs the
	// whole process group (see cmd.Cancel override in backend_claudecode.go).
	// Cancel/IsRunning check this map first and fall back to the legacy
	// running map so any existing caller that does populate running directly
	// keeps working unchanged.
	//
	// GH-5409: a plain single-slot map (taskID -> one CancelFunc) broke when
	// escalateDecomposedNoOp (runner_decompose.go) invoked executeWithOptions
	// a second time with the SAME task ID while the outer call for that ID
	// was still in flight — the inner call's registration overwrote the
	// outer's, and its defer then deleted the entry entirely on return,
	// making IsRunning report false for the rest of the outer call even
	// though it was still actively executing (exactly the false-negative the
	// stale-label cleanup's liveness check depends on being accurate). A
	// stack fixes this: register pushes, unregister pops only the top, so
	// the outer's entry survives until the outer call itself returns —
	// LIFO unregistration is guaranteed by nesting (the inner call's own
	// defer always runs, and completes, before the outer call's tail
	// resumes).
	execCancel map[string][]context.CancelFunc
	// declinedCancel records the reason a task's execCancel was invoked by
	// CancelDeclined rather than a plain Cancel, keyed by task.ID. GH-5409:
	// a spec-guard decline that lands while the task is still mid-execution
	// must classify as "declined", not the generic "failed" the plain
	// ctx.Err()==context.Canceled path defaults to (that stacked
	// pilot-failed on top of pilot-needs-clarification). executeWithOptions
	// consults and clears this via takeDeclinedCancelReason once its own
	// ctx observes the cancellation. Guarded by mu alongside execCancel.
	declinedCancel map[string]string
	// borrowedBranch maps task ID -> the borrowed origin branch/PR it was
	// dispatched onto by resolveAutopilotFixBranch (cmd/pilot/handlers.go),
	// recorded via RecordBorrowedBranch — GH-5421. The primary SDK
	// OnPRCreated hook (poller_github.go's githubOnPRCreatedHandler) has no
	// other way to tell a fix/revision issue's borrowed-branch dispatch
	// apart from a plain issue running on its own default branch; without
	// this record it silently drops the PR via Controller.OnPRCreated's
	// branch/issue guard (GH-5413 only fixed the rate-limit retry path, not
	// this primary path). In-memory only — does not survive a daemon
	// restart, which is out of scope for GH-5421; a restart mid-execution
	// just falls back to the pre-existing (broken) drop behavior, not a new
	// regression.
	//
	// Lifetime (GH-5425 revises the original GH-5421 "never cleared" design):
	// entries are deliberately NOT cleared by unregisterExecCancel/the task's
	// own terminal-state defer — the SDK poller's OnPRCreated hook fires
	// after handleGithubIssueEventSDK returns, which is always after this
	// call's unregisterExecCancel has already run, so a terminal-state
	// delete there would erase the record before its consumer ever reads it
	// (that ordering can't be changed, so a Finish-path hook gated on "has
	// the PR-created hook already fired" would never actually fire). Instead:
	//   - FixIssueForBranch (the reconciler's fallback consumer) deletes the
	//     entry the moment it returns a match — from the reconciler's
	//     perspective that read IS the PR-created hook firing for this task,
	//     and the resulting PR becomes tracked immediately after, so the
	//     entry is never needed again.
	//   - BorrowedBranch (the primary SDK-hook consumer) stays a
	//     non-destructive peek, since the SDK poller can redeliver the same
	//     PRCreatedEvent and a destructive read there would break the retry.
	//   - Both consumers additionally expire (and prune) entries older than
	//     borrowedBranchTTL, so a task that ends without ever creating a PR
	//     (declined, failed, or the hook simply never fires) doesn't leave
	//     the mapping around indefinitely — that staleness is exactly what
	//     let a later, unrelated PR on the same branch (a manual push, or a
	//     fresh re-run of the origin issue) get mis-attributed to a
	//     long-closed fix issue.
	//
	// GH-5430: recordedAt starts at dispatch time (RecordBorrowedBranch,
	// before the task is even admitted into the queue), but
	// touchBorrowedBranchStart re-stamps it to the queued→running transition
	// (executeWithOptions) — so once execution actually starts, the original
	// dispatch-time stamp is overwritten and borrowedBranchTTL bounds run
	// time only, not queue-wait time at all (GH-5432 follow-up: this comment
	// previously said the TTL bounds queue-wait plus run time, which was the
	// pre-re-stamp behavior this very change replaced).
	// Guarded by mu alongside execCancel/declinedCancel.
	borrowedBranch map[string]borrowedBranchRecord
	// borrowedBranchByBranch is the reverse index (branch -> task ID) kept in
	// lockstep with borrowedBranch, used by FixIssueForBranch so the
	// autopilot reconciler (internal/autopilot Controller.reconcileOrphanPRs)
	// can find which fix issue, if any, is driving a given borrowed branch.
	borrowedBranchByBranch map[string]string
	log                    *slog.Logger
	recordingsPath         string                                                          // Path to recordings directory (empty = default)
	enableRecording        bool                                                            // Whether to record executions
	alertProcessor         AlertEventProcessor                                             // Optional alert processor for event emission
	alertProcessorWarnOnce sync.Once                                                       // GH-3734: log the first dropped alert event only, not every one
	mergeMetrics           MergeMetricsRecorder                                            // Optional recorder for externally-detected PR merges (GH-4390)
	mergeMetricsWarnOnce   sync.Once                                                       // Log the first dropped merge-metric event only, not every one
	webhooks               *webhooks.Manager                                               // Optional webhook manager for event delivery
	qualityCheckerFactory  QualityCheckerFactory                                           // Optional factory for creating quality checkers
	qualityDetectRefused   bool                                                            // qualityCheckerFactory is the refusal of ensureQualityCheckerFactory (TASK-651)
	modelRouter            *ModelRouter                                                    // Model and timeout routing based on complexity
	parallelRunner         *ParallelRunner                                                 // Optional parallel research runner (GH-217)
	decomposer             *TaskDecomposer                                                 // Optional task decomposer for complex tasks (GH-218)
	subtaskParser          *SubtaskParser                                                  // Haiku-based subtask parser; nil falls back to regex (GH-501)
	suppressProgressLogs   bool                                                            // Suppress slog output for progress (use when visual display is active)
	tokenLimitCheck        TokenLimitCallback                                              // Optional per-task token/duration limit check (GH-539)
	onSubIssuePRCreated    SubIssuePRCallback                                              // Optional callback when a sub-issue PR is created (GH-596)
	subIssueMergeWait      SubIssueMergeWaitFn                                             // Optional fn to block between sub-issues until PR is merged (GH-2178)
	subIssuePRStateCheck   SubIssuePRStateFn                                               // Optional override for querying a sub-issue PR's state before close (GH-4697); nil uses the gh CLI default
	subIssuePollerSkip     SubIssuePollerSkipFn                                            // GH-3240: marks sub-issues in poller so they aren't re-dispatched
	prePRReviewer          PrePRReviewer                                                   // Optional pre-PR reviewer, nil when pre_pr_review.mode is off (TASK-620)
	teamChecker            TeamChecker                                                     // Optional team RBAC checker (GH-633)
	executeFunc            func(ctx context.Context, task *Task) (*ExecutionResult, error) // Internal override for testing
	skipPreflightChecks    bool                                                            // Skip preflight checks (for testing with mock backends)
	retrier                *Retrier                                                        // Optional smart retry handler (GH-920)
	signalParser           *SignalParser                                                   // Structured signal parser v2 for progress extraction (GH-960)
	knowledge              *memory.KnowledgeStore                                          // Optional knowledge store for experiential memories (GH-994)
	profileManager         *memory.ProfileManager                                          // Optional profile manager for user preferences (GH-994)
	driftDetector          *DriftDetector                                                  // Optional drift detector for collaboration drift (GH-997)
	monitor                *Monitor                                                        // Optional monitor for state transitions (queued→running)
	taskProgress           map[string]int                                                  // Per-task progress high-water mark (monotonic enforcement)
	taskProgressMu         sync.RWMutex                                                    // Protects taskProgress
	// GH-1077: AGENTS.md caching
	agentsContent     string       // Cached AGENTS.md content, loaded once per Runner
	agentsProjectPath string       // Project path for agents cache (invalidate on change)
	agentsMu          sync.RWMutex // Protects agents cache
	// GH-1078: Worktree pooling
	worktreeManager *WorktreeManager // Optional worktree manager with pool support
	// GH-1471: SubIssueCreator for non-GitHub adapters
	subIssueCreator SubIssueCreator // Optional creator for sub-issues in external trackers
	prCreator       PRCreator       // Optional creator for MRs/PRs in external forges
	// prCreators holds startup-registered per-repo PR creators keyed by
	// "adapter:owner/repo" (M7 4d.4). Guarded separately from prCreator,
	// which legacy handlers still mutate per-event.
	prCreators   map[string]PRCreator
	prCreatorsMu sync.RWMutex
	// GH-4656: issueStateCheckers holds startup-registered per-repo GitHub
	// issue-state checkers keyed "adapter:owner/repo" — same key shape and
	// registration timing as prCreators, populated alongside RegisterPRCreator
	// (see issue_state.go). Used by fetchIssueState for the pickup-time and
	// PR-creation preflight guards.
	issueStateCheckers   map[string]IssueStateChecker
	issueStateCheckersMu sync.RWMutex
	// GH-5045/GH-5052: basePresenceProbes holds startup-registered per-repo
	// BasePresenceProbes keyed "adapter:owner/repo" — same key shape and
	// registration timing as issueStateCheckers above (see base_presence.go).
	// Used by checkBasePresence for the dispatch claim-path guard.
	basePresenceProbes   map[string]BasePresenceProbe
	basePresenceProbesMu sync.RWMutex
	// GH-5608: baseRefCache holds the per-project fetched default-branch ref
	// for the local (non-GitHub) base-presence probe.
	baseRefCache baseRefCache
	// GH-2211: SubIssueLinker for native GitHub sub-issue API linking
	subIssueLinker SubIssueLinker // Optional linker for native GitHub parent→child wiring
	// GH-1599: Execution log store for milestone entries
	logStore *memory.Store // Optional log store for writing execution milestones
	// GH-1811: Learning system (self-improvement)
	learningLoop   LearningRecorder            // Optional learning loop for pattern extraction + feedback
	patternContext *PatternContext             // Optional pattern context for prompt injection
	outcomeTracker *memory.ModelOutcomeTracker // Optional outcome tracker for model escalation (GH-1991)
	// GH-2015: Knowledge graph integration for execution learnings
	knowledgeGraph KnowledgeGraphRecorder // Optional knowledge graph for cross-project learnings
	// GH-2256: Dry-run mode to suppress real gh CLI calls (issue close/comment)
	dryRun bool
	// GH-2363: Track consecutive title-rejection failures per issue so we stop
	// retrying and post a helpful comment after the 2nd identical rejection.
	titleRejections *titleRejectionTracker
	// openSubIssueCheck detects whether recent sub-issues for a parent already exist.
	// Injectable for testing; defaults to queryRecentSubIssues (gh CLI).
	openSubIssueCheck func(ctx context.Context, dir, parentID string) (bool, error)
	// recoverSubIssuesFn reconstructs existing sub-issues when ErrSubIssuesAlreadyExist is hit.
	// Injectable for testing; defaults to recoverExistingSubIssues (gh CLI).
	recoverSubIssuesFn func(ctx context.Context, dir, parentID string) ([]CreatedIssue, error)
	// planEpicFn overrides PlanEpic for testing; nil uses the real PlanEpic implementation.
	planEpicFn func(ctx context.Context, task *Task, executionPath string) (*EpicPlan, error)
	// GH-2855: Prometheus counters for tokens, cost, and executions.
	metricsRecorder MetricsRecorder
	// GH-3027 / TASK-286: Allowlist used to refuse `gh issue create` calls on
	// repos that are not in the user's configured project list. Set via
	// SetRepoAllowlist at construction time by cmd/pilot. When nil the
	// guardrail logs a one-shot WARN and (without PILOT_ALLOW_UNMANAGED_REPO=1)
	// refuses to create sub-issues — safe default for newly-wired call paths.
	repoAllowlist RepoAllowlist
	// GH-3786: bounds reconcileChildOutcome's poll loop that re-checks a sub-issue's
	// own execution row before letting a synchronous exec failure fail the epic.
	// Zero uses the package defaults (defaultChildOutcomeReconcilePollInterval /
	// defaultChildOutcomeReconcileTimeout); tests shrink these for fast runs.
	childOutcomeReconcilePollInterval time.Duration
	childOutcomeReconcileTimeout      time.Duration
	// GH-4536 (TASK-419): absolute backstop on reconcileChildOutcome's
	// queued-phase poll, which is otherwise unbounded by design (GH-4413).
	// Zero uses defaultChildOutcomeQueuedAbsoluteCeiling; tests shrink this
	// for fast runs.
	childOutcomeQueuedAbsoluteCeiling time.Duration
	// GH-4300: bounds the retry loop around each per-subtask `gh issue create`
	// call. Zero uses the package defaults (defaultSubIssueCreateRetryAttempts /
	// defaultSubIssueCreateRetryDelay); tests shrink the delay for fast runs.
	subIssueCreateRetryAttempts int
	subIssueCreateRetryDelay    time.Duration
	// reclaimSelfOwnedQueuedChildFn lets reconcileChildOutcome (epic.go,
	// GH-4536/TASK-419) take over a queued child that only this Runner's own
	// ProjectWorker could ever run — force-stalling the dead-end claim and
	// re-claiming it via the shared beginWithGenerationRetry/repick_backoff
	// path instead of polling forever. Wired by NewDispatcher to
	// Dispatcher.reclaimSelfOwnedQueuedChild; nil in tests/call paths that
	// bypass the real Dispatcher (e.g. direct ExecuteSubIssues calls), in
	// which case a detected self-owned deadlock fails the sub-issue instead
	// of hanging.
	reclaimSelfOwnedQueuedChildFn func(subTask *Task) (execID string, ok bool, err error)
	// GH-4670: post-run GitHub side-effect audit searcher. nil disables the
	// audit (auditGithubSideEffects becomes a no-op) — set via
	// SetGithubSideEffectSearcher (sideeffect_audit.go).
	githubSideEffectSearcher GithubSideEffectSearcher
	// GH-5009/GH-5012: Contract Evidence gate (TASK-460 doc-vs-wire leg).
	// contractDependencyLookup returns a project's configured contract
	// dependencies; nil disables the gate entirely (no-op, zero new GitHub
	// API calls). Set via SetContractDependencyLookup.
	contractDependencyLookup ContractDependencyLookup
	// contractContentFetcher independently fetches producer source to
	// verify citations; nil makes every citation a hard fetch_error
	// rejection rather than a silent pass. Set via SetContractContentFetcher.
	contractContentFetcher ContractContentFetcher
	// GH-5710: navigatorEnabledLookup reports whether a project opted into
	// Navigator (`navigator: true` in its project config). nil means "no
	// per-project knowledge" and leaves copy-back governed by the global
	// navigator.copy_back switch alone. Set via SetNavigatorEnabledLookup.
	navigatorEnabledLookup NavigatorEnabledLookup
	// TASK-651: agentTokenRepoLookup gives the GitHub repository of the
	// project config entry of a task path, the only repository a read token
	// of the agent is made for. Set via SetAgentTokenRepoLookup.
	agentTokenRepoLookup AgentTokenRepoLookup
	// contractEvidenceFetchFn overrides getContractEvidence for testing, so
	// tests can supply fake evidence without shelling out to the real
	// `claude` CLI. nil uses the real getContractEvidence implementation.
	contractEvidenceFetchFn func(ctx context.Context, dir string, fields []string) ([]ContractEvidence, error)
	// acceptanceRunner overrides the shell runner for acceptance-evidence
	// commands. nil in production; tests inject a fake command runner.
	acceptanceRunner AcceptanceCommandRunner
	// acceptanceClassifier classifies acceptance-checklist items before the
	// evidence runner executes them. Set in NewRunnerWithConfig; nil means
	// the regex classifier.
	acceptanceClassifier AcceptanceClassifier
	// basePresenceClassifier optionally filters the dispatch base-presence
	// gate's extracted path spans (TASK-506). nil means regex only.
	basePresenceClassifier BasePresenceClassifier

	// dailyCapGate is built once from config.DailyTicketCap (GH-5808) and
	// shared by every ExecutionLifecycle the dispatcher and epic loop create,
	// so the once-per-day log/alert state is process-wide. See DailyCapGate.
	dailyCapGate *DailyCapGate
	dailyCapOnce sync.Once

	// chatClones holds the clone updates before chat turns (TASK-697).
	chatClones chatCloneUpdates
	// retryCommitTimeout is the limit of the git commands that commit the edits
	// of a quality-gate retry (GH-7245); finalizeGitTimeout when zero.
	retryCommitTimeout time.Duration
	// retryCaptureTimeout is the limit of the git commands of one part of the
	// attempt that a direct-mode retry resets (GH-7286); retryCaptureLimit when
	// zero.
	retryCaptureTimeout time.Duration
}

// SetRepoAllowlist injects the allowlist used by the sub-issue creation
// guardrail (TASK-286 / GH-3027). cmd/pilot wires this from the top-level
// *config.Config so the executor stays decoupled from concrete config types.
// Passing nil disables the allowlist (the guardrail then refuses unless
// PILOT_ALLOW_UNMANAGED_REPO=1 is set, which logs a WARN).
func (r *Runner) SetRepoAllowlist(allow RepoAllowlist) {
	r.repoAllowlist = allow
}

// setReclaimSelfOwnedQueuedChildFn wires the takeover mechanism used when
// reconcileChildOutcome (epic.go, GH-4536/TASK-419) detects a queued child
// only this Runner's own ProjectWorker could ever run. Called by
// NewDispatcher; unexported since only the Dispatcher constructor should set
// it — everything else should treat the Runner/Dispatcher wiring as an
// implementation detail.
func (r *Runner) setReclaimSelfOwnedQueuedChildFn(fn func(subTask *Task) (execID string, ok bool, err error)) {
	r.reclaimSelfOwnedQueuedChildFn = fn
}

// NewRunner creates a new Runner instance with Claude Code backend by default.
// The Runner is ready to execute tasks immediately after creation.
func NewRunner() *Runner {
	log := logging.WithComponent("executor")
	return &Runner{
		backend:           NewClaudeCodeBackend(nil),
		running:           make(map[string]*exec.Cmd),
		execCancel:        make(map[string][]context.CancelFunc),
		progressCallbacks: make(map[string]ProgressCallback),
		tokenCallbacks:    make(map[string]TokenCallback),
		taskProgress:      make(map[string]int),
		log:               log,
		enableRecording:   true, // Recording enabled by default
		modelRouter:       NewModelRouter(nil, nil),
		signalParser:      NewSignalParser(log),
		titleRejections:   newTitleRejectionTracker(),
	}
}

// NewRunnerWithBackend creates a Runner with a specific backend.
func NewRunnerWithBackend(backend Backend) *Runner {
	if backend == nil {
		backend = NewClaudeCodeBackend(nil)
	}
	log := logging.WithComponent("executor")
	return &Runner{
		backend:           backend,
		running:           make(map[string]*exec.Cmd),
		execCancel:        make(map[string][]context.CancelFunc),
		progressCallbacks: make(map[string]ProgressCallback),
		tokenCallbacks:    make(map[string]TokenCallback),
		taskProgress:      make(map[string]int),
		log:               log,
		enableRecording:   true,
		modelRouter:       NewModelRouter(nil, nil),
		signalParser:      NewSignalParser(log),
		titleRejections:   newTitleRejectionTracker(),
	}
}

// NewRunnerWithConfig creates a Runner from backend configuration.
func NewRunnerWithConfig(config *BackendConfig) (*Runner, error) {
	// Ensure we have a valid config (GH-956: nil config breaks worktree)
	if config == nil {
		slog.Warn("NewRunnerWithConfig called with nil config, using defaults")
		config = DefaultBackendConfig()
	} else {
		slog.Info("NewRunnerWithConfig",
			slog.Bool("use_worktree", config.EffectiveUseWorktree()),
			slog.String("type", config.Type),
		)
	}

	// GH-5302: this is the single choke point every runner-construction path
	// (daemon startup, `pilot task`, `pilot github run`, orchestrator,
	// interactive mode) goes through before any model subprocess can spawn —
	// wire claude_code.env_passthrough here rather than duplicating the call
	// across each cmd/pilot call site. Without this, EnvPassthrough parses
	// from config (GH-5277/PR#5288) but modelSubprocessEnv never sees it and
	// every listed name is still scrubbed (GH-5302).
	if config.ClaudeCode != nil {
		SetModelEnvPassthrough(config.ClaudeCode.EnvPassthrough)
	}

	// GH-6038: the configured billing mode is the process default for spawn
	// sites that run on a bare ctx (classifiers, planners, intent judge).
	var billingCfg *BillingConfig
	if config.ClaudeCode != nil {
		billingCfg = config.ClaudeCode.Billing
	}
	publishConfiguredBillingMode(billingCfg.EffectiveMode())

	backend, err := NewBackend(config)
	if err != nil {
		return nil, err
	}
	runner := NewRunnerWithBackend(backend)
	runner.config = config
	runner.acceptanceClassifier = newAcceptanceClassifier(config, runner.log)
	runner.basePresenceClassifier = newBasePresenceClassifier(config, runner.log)

	// Configure model routing, timeouts, and effort from config
	if config != nil {
		runner.modelRouter = NewModelRouterWithEffort(config.ModelRouting, config.Timeout, config.EffortRouting)

		// GH-727: Attach LLM effort classifier if enabled
		// Uses Claude Code subprocess with Haiku - no ANTHROPIC_API_KEY needed
		if config.EffortClassifier != nil && config.EffortClassifier.Enabled {
			classifier := NewEffortClassifier()
			if config.EffortClassifier.Model != "" {
				classifier.model = config.EffortClassifier.Model
			}
			if config.EffortClassifier.Timeout != "" {
				if d, err := time.ParseDuration(config.EffortClassifier.Timeout); err == nil {
					classifier.timeout = d
				}
			}
			if config.ClaudeCode != nil {
				classifier.SetUseStructuredOutput(config.ClaudeCode.UseStructuredOutput)
			}
			if config.DefaultModel != "" {
				classifier.model = config.DefaultModel
			}
			if config.APIBaseURL != "" {
				classifier.apiURL = config.ResolveAPIBaseURL() + "/v1/messages"
			}
			runner.modelRouter.SetEffortClassifier(classifier)
			runner.log.Info("LLM effort classifier initialized",
				slog.String("model", classifier.model),
				slog.Duration("timeout", classifier.timeout),
			)
		}

		// Configure task decomposition (GH-218)
		if config.Decompose != nil && config.Decompose.Enabled {
			runner.decomposer = NewTaskDecomposer(config.Decompose)

			// GH-727, GH-868: Attach LLM complexity classifier using Claude Code subprocess
			// No ANTHROPIC_API_KEY needed - uses existing Claude Code subscription
			complexityClassifier := NewComplexityClassifier()
			if config.DefaultModel != "" {
				complexityClassifier.model = config.DefaultModel
			}
			if config.ClaudeCode != nil {
				complexityClassifier.SetUseStructuredOutput(config.ClaudeCode.UseStructuredOutput)
			}
			runner.decomposer.SetClassifier(complexityClassifier)
		}
	}

	// Initialize subtask parser using claude subprocess; nil if binary missing (GH-501, GH-2931)
	{
		claudeCmd := ""
		if config != nil && config.ClaudeCode != nil {
			claudeCmd = config.ClaudeCode.Command
		}
		if claudeCmd == "" {
			claudeCmd = "claude"
		}
		runner.subtaskParser = NewSubtaskParser(claudeCmd, runner.log)
		if runner.subtaskParser != nil && config != nil && config.DefaultModel != "" {
			runner.subtaskParser.model = config.DefaultModel
		}
	}

	// Initialize the pre-PR reviewer (TASK-620): the post-merge reviewer run over
	// the full diff before the push. Built only when the mode is not off.
	if config != nil && config.PrePRReviewMode() != PrePRReviewModeOff {
		claudeCmd := ""
		if config.ClaudeCode != nil {
			claudeCmd = config.ClaudeCode.Command
		}
		if claudeCmd == "" {
			claudeCmd = "claude"
		}
		if _, err := exec.LookPath(claudeCmd); err != nil {
			runner.log.Warn("Pre-PR review disabled: claude binary not found", slog.String("command", claudeCmd))
		} else {
			model := config.PrePRReview.Model
			if model == "" {
				model = config.ResolveModel("")
			}
			reviewer := NewPostMergeReviewer(claudeCmd, model, config.PrePRReview.EffectiveTimeout())
			reviewer.SetMaxDiffChars(config.PrePRReview.MaxDiffChars)
			reviewer.SetPasses(config.PrePRReview.Passes)
			runner.prePRReviewer = reviewer
			runner.log.Info("Pre-PR review initialized",
				slog.String("mode", config.PrePRReviewMode()),
				slog.String("model", reviewer.Model()),
				slog.Duration("timeout", reviewer.Timeout()),
				slog.Int("max_diff_chars", reviewer.MaxDiffChars()),
				slog.Int("passes", reviewer.Passes()),
			)
		}
	}

	// Initialize smart retrier (GH-920)
	if config != nil && config.Retry != nil {
		runner.retrier = NewRetrier(config.Retry)
	}

	// Initialize profile manager and drift detector (GH-1027)
	// Global profile: ~/.pilot/profile.json, Project profile: .agent/.user-profile.json
	homeDir, _ := os.UserHomeDir()
	globalProfilePath := filepath.Join(homeDir, ".pilot", "profile.json")
	// Note: project path will be resolved per-task; using empty default here
	runner.profileManager = memory.NewProfileManager(globalProfilePath, "")

	// Drift detector uses default threshold of 3 corrections within 30-minute window
	runner.driftDetector = NewDriftDetector(3, runner.profileManager)
	runner.log.Debug("Profile manager and drift detector initialized")

	return runner, nil
}

// Config returns the runner's backend configuration.
func (r *Runner) Config() *BackendConfig {
	return r.config
}

// backendType returns the configured backend type, defaulting to "claude-code".
func (r *Runner) backendType() string {
	if r.config != nil && r.config.Type != "" {
		return r.config.Type
	}
	return "claude-code"
}

// effectiveStallTimeout returns the stall detection threshold from config.
// Delegates to BackendConfig.EffectiveStallTimeout(); returns the 3m default when
// no config is set. TASK-308.
func (r *Runner) effectiveStallTimeout() time.Duration {
	return r.config.EffectiveStallTimeout()
}

// finalizeTimeout returns the budget finalizeCtx should grant post-backend
// finalization calls (quality gates, pre-PR review, contract
// evidence, push/PR create). Delegates to
// BackendConfig.EffectiveFinalizeTimeout(); returns the 15m default when no
// config is set. GH-5346.
func (r *Runner) finalizeTimeout() time.Duration {
	return r.config.EffectiveFinalizeTimeout()
}

// fallbackModelName returns the best-known model name for telemetry rows when
// the backend stream did not surface a model field. Used to distinguish
// "telemetry-missing" from "true-zero" runs in execution_metrics. Resolution:
//  1. config.DefaultModel (set when running via OpenCode/GLM/etc.)
//  2. OpenCode config.Model (e.g. "anthropic/claude-sonnet-5-5")
//  3. Backend type prefix (e.g. "claude-code", "opencode") — never empty.
//
// GH-2428: previously runner.go hardcoded "claude-opus-4-6" as the fallback,
// which (a) was stale (real Claude Code runs report 4-7) and (b) silently
// labelled OpenCode/GLM runs as Claude Opus, biasing cost/model metrics.
func (r *Runner) fallbackModelName() string {
	if r.config != nil {
		if r.config.DefaultModel != "" {
			return r.config.DefaultModel
		}
		if r.config.OpenCode != nil && r.config.Type == BackendTypeOpenCode && r.config.OpenCode.Model != "" {
			return r.config.OpenCode.Model
		}
	}
	return r.backendType()
}

// executionToolOptions returns the AllowedTools and MCPConfigPath that should
// be applied to every backend.Execute call site driven by this Runner. These
// shave the per-turn token cost by scoping the subprocess toolbox. GH-2432.
func (r *Runner) executionToolOptions() (allowed []string, mcpPath string) {
	if r.config != nil && r.config.ClaudeCode != nil {
		return r.config.ClaudeCode.AllowedTools, r.config.ClaudeCode.MCPConfigPath
	}
	return nil, ""
}

// SetBackend changes the execution backend.
func (r *Runner) SetBackend(backend Backend) {
	r.backend = backend
}

// GetBackend returns the current execution backend.
func (r *Runner) GetBackend() Backend {
	return r.backend
}

// SetRecordingsPath sets a custom directory path for storing execution recordings.
// If not set, recordings are stored in the default location (~/.pilot/recordings).
func (r *Runner) SetRecordingsPath(path string) {
	r.recordingsPath = path
}

// SetRecordingEnabled enables or disables execution recording.
// When enabled, all Claude Code stream events are captured for replay and debugging.
func (r *Runner) SetRecordingEnabled(enabled bool) {
	r.enableRecording = enabled
}

// SetSkipPreflightChecks disables preflight checks (for testing with mock backends).
func (r *Runner) SetSkipPreflightChecks(skip bool) {
	r.skipPreflightChecks = skip
}

// InitWorktreePool initializes the worktree pool for a given repository.
// Should be called before executing tasks when worktree pooling is enabled.
// GH-1078: Saves 500ms-2s per task by reusing pre-created worktrees.
func (r *Runner) InitWorktreePool(ctx context.Context, repoPath string) error {
	if r.config == nil || r.config.WorktreePoolSize <= 0 {
		return nil // Pooling disabled
	}

	r.worktreeManager = NewWorktreeManagerWithPool(repoPath, r.config.WorktreePoolSize)
	return r.worktreeManager.WarmPool(ctx)
}

// CloseWorktreePool drains and closes the worktree pool.
// Should be called during graceful shutdown.
// GH-1078: Ensures clean shutdown without leaving orphaned worktrees.
func (r *Runner) CloseWorktreePool() {
	if r.worktreeManager != nil {
		r.worktreeManager.Close()
	}
}

// SetAlertProcessor sets the alert processor for emitting task lifecycle events.
// When set, the runner will emit events for task started, completed, and failed.
// The processor interface is satisfied by alerts.Engine.
func (r *Runner) SetAlertProcessor(processor AlertEventProcessor) {
	r.alertProcessor = processor
	SetSecretGateAlertProcessor(processor)
}

// DailyCapGate returns the gate for executor.daily_ticket_cap, or nil when no
// cap is configured (or the receiver is nil) — a nil gate never holds. Callers
// that begin tickets wire it into their ExecutionLifecycle (GH-5808).
func (r *Runner) DailyCapGate() *DailyCapGate {
	if r == nil {
		return nil
	}
	r.dailyCapOnce.Do(func() {
		if r.config == nil || r.config.DailyTicketCap <= 0 {
			return
		}
		g := NewDailyCapGate(r.config.DailyTicketCap, r.config.DailyTicketCapTimezone)
		g.alerts = r.AlertProcessor
		r.dailyCapGate = g
	})
	return r.dailyCapGate
}

// AlertProcessor returns the runner's configured alert processor (nil if
// none is wired). TASK-441 L5 (GH-4716): lets a caller that constructs its
// own *ExecutionLifecycle outside the runner (dispatcher.go's ProjectWorker,
// epic.go's sub-issue finalizers) propagate the same processor into
// ExecutionLifecycle.SetAlertProcessor, so the finish-tripwire sweep's
// dead-man relay reaches the same alerts engine the review-fix round/decompose
// alerts already do — one processor, wired once at daemon startup, reused by
// every terminal-write call site instead of each guessing its own.
func (r *Runner) AlertProcessor() AlertEventProcessor {
	return r.alertProcessor
}

// SetMergeMetricsRecorder sets the recorder for externally-detected PR merges
// (self-heal / pre-execute short-circuit paths — see MergeMetricsRecorder
// doc comment). The recorder interface is satisfied by autopilot.Controller
// and autopilot.MultiControllerMergeRecorder (GH-4390).
func (r *Runner) SetMergeMetricsRecorder(recorder MergeMetricsRecorder) {
	r.mergeMetrics = recorder
}

// SetWebhookManager sets the webhook manager for delivering task lifecycle events.
// When set, the runner can dispatch webhook events for task started, progress,
// completed, failed, and PR created events to configured endpoints.
func (r *Runner) SetWebhookManager(mgr *webhooks.Manager) {
	r.webhooks = mgr
}

// SetQualityCheckerFactory sets the factory for creating quality checkers.
// The factory is called with the task ID and project path to create a checker
// that runs quality gates (build, test, lint) before PR creation.
func (r *Runner) SetQualityCheckerFactory(factory QualityCheckerFactory) {
	r.qualityCheckerFactory = factory
}

// SetContractDependencyLookup sets the lookup used by the Contract
// Evidence gate (TASK-460 doc-vs-wire leg, GH-5009/GH-5012) to determine a
// project's configured contract dependencies. A nil lookup (the default)
// disables the gate entirely: ExecuteTask makes zero new GitHub API calls
// and never blocks on missing/unverified citations.
func (r *Runner) SetContractDependencyLookup(lookup ContractDependencyLookup) {
	r.contractDependencyLookup = lookup
}

// SetContractContentFetcher sets the fetcher the Contract Evidence gate
// uses to independently verify a citation's producer source (GH-5009
// Requirement 5c). A nil fetcher (the default) makes every citation a hard
// fetch_error rejection rather than a silent pass, so partially wiring the
// gate (lookup set, fetcher not yet set) fails closed, not open.
func (r *Runner) SetContractContentFetcher(fetcher ContractContentFetcher) {
	r.contractContentFetcher = fetcher
}

// SetNavigatorEnabledLookup sets the per-project Navigator opt-in lookup
// (GH-5710). A project that reports false gets no Navigator copy-back into
// its clone. A nil lookup (the default) leaves copy-back enabled.
func (r *Runner) SetNavigatorEnabledLookup(lookup NavigatorEnabledLookup) {
	r.navigatorEnabledLookup = lookup
}

// SetAgentTokenRepoLookup sets the lookup of the repository a run_as_user run
// gets a read token for (TASK-651). A nil lookup (the default) gives no run a
// token.
func (r *Runner) SetAgentTokenRepoLookup(lookup AgentTokenRepoLookup) {
	r.agentTokenRepoLookup = lookup
}

// AgentTokenRepoLookup returns the lookup SetAgentTokenRepoLookup set, nil
// when none: the wiring tests of the callers call it.
func (r *Runner) AgentTokenRepoLookup() AgentTokenRepoLookup {
	return r.agentTokenRepoLookup
}

// SetModelRouter sets the model router for complexity-based model and timeout selection.
func (r *Runner) SetModelRouter(router *ModelRouter) {
	r.modelRouter = router
}

// resolveSelectedModel returns the model name to pass to the backend for a task.
// GH-2450: model_routing wins when configured. Only fall back to default_model
// (or CC empty-passthrough) when the router returned an empty string. Setting
// default_model previously clobbered routing for the Claude Code backend.
func (r *Runner) resolveSelectedModel(task *Task) string {
	model := r.modelRouter.SelectModel(task)
	if model != "" {
		return model
	}
	if r.config == nil || r.config.DefaultModel == "" {
		return ""
	}
	if r.config.Type == BackendTypeClaudeCode {
		// CC reads ANTHROPIC_MODEL / its own settings; pass empty to avoid
		// overriding the user's CC-side configuration.
		return ""
	}
	return r.config.DefaultModel
}

// SetParallelRunner sets the parallel runner for research phase execution (GH-217).
// When set and enabled, medium/complex tasks run parallel research subagents
// before the main implementation to gather codebase context.
func (r *Runner) SetParallelRunner(runner *ParallelRunner) {
	r.parallelRunner = runner
}

// EnableParallelResearch creates and configures a default parallel runner.
// This is a convenience method to enable parallel research with default settings.
func (r *Runner) EnableParallelResearch() {
	r.parallelRunner = NewParallelRunner(DefaultParallelConfig(), r.modelRouter)
	if r.config != nil && r.config.DefaultModel != "" {
		r.parallelRunner.SetDefaultModel(r.config.DefaultModel)
	}
}

// SetTeamChecker sets the team permission checker for RBAC enforcement (GH-634).
// When set, Execute() validates that Task.MemberID has the required permissions
// before proceeding. If not set, all tasks are allowed (backward compatible).
func (r *Runner) SetTeamChecker(tc TeamChecker) {
	r.teamChecker = tc
}

// SetDecomposer sets the task decomposer for auto-splitting complex tasks (GH-218).
// When set and enabled, complex tasks are decomposed into subtasks that run sequentially,
// with only the final subtask creating a PR.
func (r *Runner) SetDecomposer(decomposer *TaskDecomposer) {
	r.decomposer = decomposer
}

// EnableDecomposition creates and configures a default task decomposer.
// This is a convenience method to enable decomposition with default settings.
func (r *Runner) EnableDecomposition(config *DecomposeConfig) {
	if config == nil {
		config = DefaultDecomposeConfig()
		config.Enabled = true // Enable by default when called explicitly
	}
	r.decomposer = NewTaskDecomposer(config)
}

// SetTokenLimitCheck sets the per-task token/duration limit callback (GH-539).
// When set, the callback is invoked on each stream event with cumulative token counts.
// If the callback returns false, the execution context is cancelled and the task
// terminates with a budget-exceeded error.
func (r *Runner) SetTokenLimitCheck(cb TokenLimitCallback) {
	r.tokenLimitCheck = cb
}

// SetOnSubIssuePRCreated sets the callback invoked when a sub-issue PR is created
// during epic execution (GH-588). This allows the autopilot controller to track
// each sub-issue PR individually for CI monitoring and auto-merge.
func (r *Runner) SetOnSubIssuePRCreated(fn SubIssuePRCallback) {
	r.onSubIssuePRCreated = fn
}

// SetSubIssueMergeWait sets the function that blocks between sequential sub-issues until
// the previous sub-issue's PR is merged (GH-2178). When set, ExecuteSubIssues waits for
// each PR to merge before starting the next sub-issue, ensuring ordering is preserved.
func (r *Runner) SetSubIssueMergeWait(fn SubIssueMergeWaitFn) {
	r.subIssueMergeWait = fn
}

// HasSubIssueMergeWait reports whether a merge-wait function is wired.
func (r *Runner) HasSubIssueMergeWait() bool { return r.subIssueMergeWait != nil }

// SetSubIssuePollerSkip wires the callback that marks a newly-created GitHub
// sub-issue as already-processed in the poller so it is not re-dispatched (GH-3240).
func (r *Runner) SetSubIssuePollerSkip(fn SubIssuePollerSkipFn) {
	r.subIssuePollerSkip = fn
}

// SetSubIssueCreator sets the creator for sub-issues in external issue trackers (GH-1471).
// When set and the task's SourceAdapter is non-GitHub, CreateSubIssues will dispatch
// via this interface instead of using the gh CLI.
func (r *Runner) SetSubIssueCreator(creator SubIssueCreator) {
	r.subIssueCreator = creator
}

// SetPRCreator sets the creator for pull/merge requests in external forges.
func (r *Runner) SetPRCreator(creator PRCreator) {
	r.prCreator = creator
}

// RegisterPRCreator registers a PR creator under an explicit key
// ("adapter:owner/repo"), looked up per-task via SourceAdapter+SourceRepo.
// Unlike SetPRCreator (a single shared slot mutated per-event by handlers),
// registrations happen once at startup, so concurrent tasks from different
// adapters or repos can never observe another repo's creator (M7 4d.4).
func (r *Runner) RegisterPRCreator(key string, creator PRCreator) {
	r.prCreatorsMu.Lock()
	defer r.prCreatorsMu.Unlock()
	if r.prCreators == nil {
		r.prCreators = make(map[string]PRCreator)
	}
	r.prCreators[key] = creator
}

// prCreatorFor returns the registered creator for key, or nil.
func (r *Runner) prCreatorFor(key string) PRCreator {
	r.prCreatorsMu.RLock()
	defer r.prCreatorsMu.RUnlock()
	return r.prCreators[key]
}

// HasPRCreator reports whether a creator is registered under key
// (RegisterPRCreator). Lets wiring code and tests assert startup registration
// without reaching into the unexported registry.
func (r *Runner) HasPRCreator(key string) bool {
	return r.prCreatorFor(key) != nil
}

// SetSubIssueLinker sets the linker for native GitHub sub-issue linking (GH-2211).
// When set, createSubIssuesViaGitHub will call LinkSubIssue after each child issue is
// created to establish the native parent→child relationship. Failures are non-fatal
// (warn-level log only) — the text "Parent: GH-N" body marker remains as fallback.
func (r *Runner) SetSubIssueLinker(linker SubIssueLinker) {
	r.subIssueLinker = linker
}

// SetPrePRReviewer sets the pre-PR reviewer (TASK-620).
func (r *Runner) SetPrePRReviewer(reviewer PrePRReviewer) {
	r.prePRReviewer = reviewer
}

// SetKnowledgeStore sets the knowledge store for experiential memories (GH-994).
// When set, relevant memories are surfaced in the prompt and decisions are captured post-task.
func (r *Runner) SetKnowledgeStore(k *memory.KnowledgeStore) {
	r.knowledge = k
}

// SetProfileManager sets the profile manager for user preferences (GH-994).
// When set, user preferences (verbosity, code patterns) are applied to prompts.
func (r *Runner) SetProfileManager(pm *memory.ProfileManager) {
	r.profileManager = pm
}

// SetDriftDetector sets the drift detector for collaboration drift (GH-997).
// When set, prompts may include re-anchoring instructions if drift is detected.
func (r *Runner) SetDriftDetector(dd *DriftDetector) {
	r.driftDetector = dd
}

// SetMonitor sets the task monitor for state transitions.
// When set, Runner signals monitor.Start() when execution actually begins,
// enabling accurate queued→running transitions in the dashboard.
func (r *Runner) SetMonitor(m *Monitor) {
	r.monitor = m
}

// SetLogStore sets the memory store used for writing execution milestone log entries (GH-1599).
func (r *Runner) SetLogStore(store *memory.Store) {
	r.logStore = store
}

// SetLearningLoop sets the learning loop for post-execution pattern learning.
func (r *Runner) SetLearningLoop(loop LearningRecorder) {
	r.learningLoop = loop
}

// SetMetricsRecorder wires the Prometheus metrics recorder for token/cost/execution counters (GH-2855).
func (r *Runner) SetMetricsRecorder(rec MetricsRecorder) {
	r.metricsRecorder = rec
}

// SetPatternContext sets the pattern context for pre-execution pattern injection.
func (r *Runner) SetPatternContext(ctx *PatternContext) {
	r.patternContext = ctx
}

// HasLearningLoop reports whether a learning loop is wired.
func (r *Runner) HasLearningLoop() bool { return r.learningLoop != nil }

// HasPatternContext reports whether a pattern context is wired.
func (r *Runner) HasPatternContext() bool { return r.patternContext != nil }

// SetOutcomeTracker sets the outcome tracker for model escalation (GH-1991).
func (r *Runner) SetOutcomeTracker(t *memory.ModelOutcomeTracker) {
	r.outcomeTracker = t
}

// HasOutcomeTracker reports whether an outcome tracker is wired.
func (r *Runner) HasOutcomeTracker() bool { return r.outcomeTracker != nil }

// SetKnowledgeGraph sets the knowledge graph for execution learning recording (GH-2015).
func (r *Runner) SetKnowledgeGraph(kg KnowledgeGraphRecorder) {
	r.knowledgeGraph = kg
}

// HasKnowledgeGraph reports whether a knowledge graph is wired.
func (r *Runner) HasKnowledgeGraph() bool { return r.knowledgeGraph != nil }

// HasTokenLimitCheck reports whether a token limit check callback is wired.
func (r *Runner) HasTokenLimitCheck() bool { return r.tokenLimitCheck != nil }

// HasKnowledge reports whether a knowledge store is wired.
func (r *Runner) HasKnowledge() bool { return r.knowledge != nil }

// HasLogStore reports whether a log store is wired.
func (r *Runner) HasLogStore() bool { return r.logStore != nil }

// HasTeamChecker reports whether a team checker is wired.
func (r *Runner) HasTeamChecker() bool { return r.teamChecker != nil }

// HasQualityCheckerFactory reports whether a quality checker factory is wired.
func (r *Runner) HasQualityCheckerFactory() bool { return r.qualityCheckerFactory != nil }

// HasOnSubIssuePRCreated reports whether a sub-issue PR callback is wired.
func (r *Runner) HasOnSubIssuePRCreated() bool { return r.onSubIssuePRCreated != nil }

// HasDecomposer reports whether a task decomposer is wired.
func (r *Runner) HasDecomposer() bool { return r.decomposer != nil }

// HasMonitor reports whether a task monitor is wired.
func (r *Runner) HasMonitor() bool { return r.monitor != nil }

// HasAlertProcessor reports whether an alert processor is wired.
func (r *Runner) HasAlertProcessor() bool { return r.alertProcessor != nil }

// HasModelRouter reports whether a model router is wired.
func (r *Runner) HasModelRouter() bool { return r.modelRouter != nil }

// ModelRouter returns the model router (may be nil).
func (r *Runner) ModelRouter() *ModelRouter { return r.modelRouter }

// HasDriftDetector reports whether a drift detector is wired.
func (r *Runner) HasDriftDetector() bool { return r.driftDetector != nil }

// HasProfileManager reports whether a profile manager is wired.
func (r *Runner) HasProfileManager() bool { return r.profileManager != nil }

// HasParallelRunner reports whether a parallel runner is wired.
func (r *Runner) HasParallelRunner() bool { return r.parallelRunner != nil }

// HasSubIssueCreator reports whether a sub-issue creator is wired.
func (r *Runner) HasSubIssueCreator() bool { return r.subIssueCreator != nil }

// saveLogEntry writes a structured log entry to the log store (fire-and-forget).
func (r *Runner) saveLogEntry(executionID, level, message string) {
	if r.logStore == nil {
		return
	}
	if err := r.logStore.SaveLogEntry(&memory.LogEntry{
		ExecutionID: executionID,
		// GH-3764: executions rows use SQLite CURRENT_TIMESTAMP (UTC); local wall-clock
		// here would misalign execution_logs.timestamp by the host's UTC offset.
		Timestamp: time.Now().UTC(),
		Level:     level,
		Message:   message,
		Component: "executor",
	}); err != nil {
		r.log.Warn("Failed to save log entry",
			slog.String("execution_id", executionID),
			slog.Any("error", err),
		)
	}
}

// recordExecutionEvent writes a best-effort stage-transition record to the
// execution_events audit trail (GH-3846). Mirrors saveLogEntry's fire-and-
// forget semantics: a missing store, missing parent execution row (GH-4244
// validate-first via memory.Store.RecordExecutionEvent), or insert failure is
// logged and swallowed, never fails the execution.
func (r *Runner) recordExecutionEvent(executionID string, stage memory.Stage, detail string) {
	if r.logStore == nil {
		return
	}
	if err := r.logStore.RecordExecutionEvent(executionID, stage, detail); err != nil {
		r.log.Warn("Failed to record execution event",
			slog.String("execution_id", executionID),
			slog.String("stage", string(stage)),
			slog.Any("error", err),
		)
	}
}

// fillDiffMetrics populates LinesAdded, LinesRemoved and FilesChanged on the
// result from `git diff --numstat origin/<base>...HEAD`. Best-effort: on a
// diff error or an empty diff the fields are left as the caller set them
// (FilesChanged keeps its Write-tool-call fallback; line counts stay zero).
// It never fails the task.
func fillDiffMetrics(ctx context.Context, task *Task, git *GitOperations, result *ExecutionResult, log *slog.Logger) {
	baseBranch := task.BaseBranch
	if baseBranch == "" {
		baseBranch, _ = git.GetDefaultBranch(ctx)
		if baseBranch == "" {
			baseBranch = "main"
		}
	}
	diff, err := git.GetDiffStats(ctx, baseBranch)
	if err != nil {
		log.Debug("diff stats unavailable; leaving line metrics at zero",
			slog.String("task_id", task.ID),
			slog.Any("error", err),
		)
		return
	}
	if len(diff.Files) == 0 {
		return
	}
	result.LinesAdded = diff.Added
	result.LinesRemoved = diff.Removed
	result.FilesChanged = len(diff.Files)
}

// runPrePushLint runs the pre-push lint gate (GH-1376) and puts the lint
// issues it could not fix in IntentWarning. It returns false when the run
// stops: a lint command refused with run_as_user set (GH-6668) fails the step
// with the text of the refusal and one Error line; it is not a missing linter.
func (r *Runner) runPrePushLint(ctx context.Context, task *Task, git *GitOperations, result *ExecutionResult, log *slog.Logger) bool {
	r.reportProgress(task.ID, "Linting", 95, "Running pre-push lint check...")
	lintResult := git.autoFixLint(ctx, task.BaseBranch)
	if lintResult.Err != nil {
		log.Error("Pre-push lint command refused with run_as_user set: the run fails",
			slog.String("task_id", task.ID),
			slog.Any("error", lintResult.Err),
		)
		result.Success = false
		result.Error = fmt.Sprintf("pre-push lint: %v", lintResult.Err)
		r.reportProgress(task.ID, "Lint Failed", 100, result.Error)
		return false
	}
	if !lintResult.Clean && !lintResult.FixedAll {
		// Include unfixable lint issues in the execution result
		if len(lintResult.Issues) > 0 {
			result.IntentWarning = "Lint issues detected but not auto-fixable:\n" + strings.Join(lintResult.Issues, "\n")
		}
	}
	return true
}

// applyGhostSHAGuardWithPreserve wraps the free applyGhostSHAGuard so a
// GH-4517 dirty-worktree auto-preserve is also recorded to the
// execution_events audit trail — without this, the only trace of a
// ~44-minute rescue is a WARN log line, invisible in `pilot trace` and the
// dashboard (AC3).
func (r *Runner) applyGhostSHAGuardWithPreserve(ctx context.Context, task *Task, result *ExecutionResult, executionPath string, log *slog.Logger) bool {
	preserved := applyGhostSHAGuard(ctx, task, result, executionPath, log)
	if preserved {
		r.recordExecutionEvent(task.LogExecutionID(), memory.StageWorkPreserved, result.Error)
	}
	return preserved
}

// recordResearchPhaseEvent persists the parallel-research phase's cost to the
// execution_events ledger — previously only slog.Info, so per-execution
// research spend wasn't queryable (GH-4129).
func (r *Runner) recordResearchPhaseEvent(executionID string, research *ResearchResult) {
	if research == nil {
		return
	}
	detail, err := json.Marshal(struct {
		DurationMS  int64 `json:"duration_ms"`
		TotalTokens int64 `json:"total_tokens"`
		Findings    int   `json:"findings"`
	}{
		DurationMS:  research.Duration.Milliseconds(),
		TotalTokens: research.TotalTokens,
		Findings:    len(research.Findings),
	})
	if err != nil {
		return
	}
	r.recordExecutionEvent(executionID, memory.StageResearchPhase, string(detail))
}

// recordRetryAttemptEvent tags a retried backend invocation with the loop
// that triggered it (smart_retry, quality_gate_retry, intent_judge_retry) so
// retry wall-clock share is queryable from execution_events (GH-4129).
func (r *Runner) recordRetryAttemptEvent(executionID, loop string, attempt int) {
	detail, err := json.Marshal(struct {
		Loop    string `json:"loop"`
		Attempt int    `json:"attempt"`
	}{Loop: loop, Attempt: attempt})
	if err != nil {
		return
	}
	r.recordExecutionEvent(executionID, memory.StageRetryAttempt, string(detail))
}

// recordMemoryGuardRestoreEvents is the record-the-intervention leg of the
// GH-4387 protected-memory guard (GH-4398): given the docs
// GitOperations.RestoreDeletedIndexedMemoryDocs already restored on disk and
// staged into a follow-up commit, it WARN-logs each restoration by file and
// graph node id, then records a StageMemoryGuardRestore execution event per
// file so the intervention shows up in `pilot trace` / the execution_events
// ledger — a fail-safe that silently rewrote the branch would otherwise be
// invisible to anyone reviewing the PR. GH-4397 owns deciding when in the
// push/PR-create path this fires; this only records what already happened.
func (r *Runner) recordMemoryGuardRestoreEvents(executionID string, restored []RestoredMemoryDoc) {
	for _, doc := range restored {
		r.log.Warn("Restored protected memory doc deleted during execution",
			slog.String("execution_id", executionID),
			slog.String("path", doc.Path),
			slog.String("graph_node_id", doc.NodeID),
		)

		detail, err := json.Marshal(struct {
			Path   string `json:"path"`
			NodeID string `json:"node_id"`
		}{Path: doc.Path, NodeID: doc.NodeID})
		if err != nil {
			continue
		}
		r.recordExecutionEvent(executionID, memory.StageMemoryGuardRestore, string(detail))
	}
}

// Diagnostic truncation caps used by persistBackendDiagnostics. Exposed as
// constants so tests can assert the ceiling and project-side tooling can
// depend on a fixed upper bound. GH-2328.
const (
	diagnosticsStderrMaxChars  = 16 * 1024
	diagnosticsMessageMaxChars = 4 * 1024
	// diagnosticsStdoutTailMaxChars bounds the persisted raw-stdout-tail
	// diagnostic (GH-4395). Matches the stderr ceiling since both serve the
	// same triage purpose.
	diagnosticsStdoutTailMaxChars = 16 * 1024
)

// truncateDiagnostic trims `s` to at most `max` characters, appending a
// "\n[...truncated]" marker when truncation occurs. Callers should TrimSpace
// the input first so empty messages don't hit the log store.
func truncateDiagnostic(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + "\n[...truncated]"
}

// epicCoverageGapDeclinedResult builds the declined result for an epic whose
// decomposition left a sub-issue coverage gap. GH-6042: DeclinedReason is
// deliberately left empty — the gap can be transient (a failed GitHub create),
// and a reason would make Classify persist the `declined: ` prefix that stalls
// the task on the first decline (declinedStallReason). Without it the decline
// keeps counting toward the generic no-progress cap. Error still carries the
// gap text for the row, progress and comments.
func epicCoverageGapDeclinedResult(taskID string, plan *EpicPlan, gapErr error, start time.Time) *ExecutionResult {
	return &ExecutionResult{
		TaskID:   taskID,
		Success:  false,
		Declined: true,
		Outcome:  "declined",
		Error:    gapErr.Error(),
		Duration: time.Since(start),
		IsEpic:   true,
		EpicPlan: plan,
	}
}

// parseDeclinedReason extracts the reason from a DECLINED:<reason> marker
// emitted by Claude when a task is explicitly unactionable. Returns the reason
// and true if found, or ("", false) if no marker is present. GH-2777.
func parseDeclinedReason(text string) (string, bool) {
	const marker = "DECLINED:"
	idx := strings.Index(text, marker)
	if idx == -1 {
		return "", false
	}
	reason := strings.TrimSpace(text[idx+len(marker):])
	// Trim to the first newline so we don't swallow prose that follows.
	if nl := strings.Index(reason, "\n"); nl != -1 {
		reason = strings.TrimSpace(reason[:nl])
	}
	if reason == "" {
		return "", false
	}
	return reason, true
}

// finishDeclined centralizes the decline-completion path shared by every
// insertion point (ghost-SHA, GH-916 pre-retry, post-retry): mark the result
// declined, persist diagnostics, and finish the recorder as "declined" —
// never "failed", and with no alert/webhook dispatch, matching the existing
// DECLINED-marker behavior. GH-4964. Callers must `return result, nil`
// immediately after calling this.
func (r *Runner) finishDeclined(task *Task, result *ExecutionResult, backendResult *BackendResult, recorder *replay.Recorder, state *progressState, log *slog.Logger, reason string) {
	result.Success = false
	result.Declined = true
	result.DeclinedReason = reason
	result.Outcome = "declined"     // TASK-358
	r.ForgetBorrowedBranch(task.ID) // GH-5927
	if backendResult != nil {
		backendResult.ErrorType = string(ErrorTypeDeclined)
	}
	log.Warn("Task declined by executor",
		slog.String("task_id", task.ID),
		slog.String("reason", reason),
	)
	r.reportProgress(task.ID, "Declined", 100, "Task declined: "+reason)
	r.persistBackendDiagnostics(task.LogExecutionID(), backendResult)

	if recorder != nil {
		recorder.SetModel(result.ModelName)
		recorder.SetNavigator(state.hasNavigator)
		if finErr := recorder.Finish("declined"); finErr != nil {
			log.Warn("Failed to finish recording", slog.Any("error", finErr))
		}
	}
}

// preserveDirtyOrFail is the GH-4517 backstop shared by every no-commit
// classification point (ghost-SHA path, GH-916 pre-retry, post-retry): if
// the worktree still holds uncommitted work, auto-preserve it and fail with
// "needs manual review" — real, uncommitted diffs must always win over any
// DECLINED marker or no_op+reason signal, since they contradict the claim
// that nothing needed to change. GH-4517/GH-4964. Returns true when it
// already finished `result` (auto-preserved); the caller must
// `return result, nil` immediately.
func (r *Runner) preserveDirtyOrFail(ctx context.Context, git *GitOperations, task *Task, result *ExecutionResult, backendResult *BackendResult, recorder *replay.Recorder, state *progressState, log *slog.Logger, stage string) bool {
	sha, preserved := preserveDirtyWorktreeAsWIP(ctx, git, task, log)
	if !preserved {
		return false
	}
	result.CommitSHA = sha
	result.Success = false
	result.Error = fmt.Sprintf(
		"worktree had uncommitted work %s — auto-preserved as %s on branch %s; needs manual review, not a genuine no-op",
		stage, sha[:min(7, len(sha))], task.Branch,
	)
	r.recordExecutionEvent(task.LogExecutionID(), memory.StageWorkPreserved, result.Error)
	log.Warn("executor: auto-preserved dirty worktree",
		slog.String("task_id", task.ID),
		slog.String("stage", stage),
		slog.String("sha", sha[:min(7, len(sha))]),
	)
	r.reportProgress(task.ID, "Auto-Preserved", 100, result.Error)
	r.persistBackendDiagnostics(task.LogExecutionID(), backendResult)
	if recorder != nil {
		recorder.SetModel(result.ModelName)
		recorder.SetNavigator(state.hasNavigator)
		if finErr := recorder.Finish("failed"); finErr != nil {
			log.Warn("Failed to finish recording", slog.Any("error", finErr))
		}
	}
	return true
}

// persistBackendDiagnostics writes the backend's stderr, error type, final
// assistant text, and raw stdout tail to execution_logs so `unknown: exit
// status 1` failures are actually diagnosable. Previously these bytes were
// only emitted via slog to stdout and disappeared when Pilot restarted.
// GH-2328, GH-4395.
func (r *Runner) persistBackendDiagnostics(executionID string, backendResult *BackendResult) {
	if backendResult == nil || r.logStore == nil {
		return
	}

	if backendResult.ErrorType != "" {
		r.saveLogEntry(executionID, "error",
			"Backend error classification: "+backendResult.ErrorType)
	}

	if stderr := strings.TrimSpace(backendResult.Stderr); stderr != "" {
		r.saveLogEntry(executionID, "error",
			"Backend stderr:\n"+truncateDiagnostic(stderr, diagnosticsStderrMaxChars))
	}

	if msg := strings.TrimSpace(backendResult.LastAssistantText); msg != "" {
		r.saveLogEntry(executionID, "error",
			"Final assistant message:\n"+truncateDiagnostic(msg, diagnosticsMessageMaxChars))
	}

	// GH-4395: the "unknown: exit status 1" signature is diagnostically dead
	// when Stderr and LastAssistantText are both empty (CLI crashed before a
	// stream-json event completed, or wrote to stdout instead of stderr).
	// The raw stdout tail is the only remaining evidence, so persist it
	// whenever present rather than requiring a rerun to see what happened.
	if tail := strings.TrimSpace(backendResult.StdoutTail); tail != "" {
		r.saveLogEntry(executionID, "error",
			"Backend stdout tail:\n"+truncateDiagnostic(tail, diagnosticsStdoutTailMaxChars))
	}
}

// getRecordingsPath returns the recordings path, using default if not set
func (r *Runner) getRecordingsPath() string {
	if r.recordingsPath != "" {
		return r.recordingsPath
	}
	return replay.DefaultRecordingsPath()
}

// OnProgress registers a callback function to receive progress updates during task execution.
// The callback is invoked whenever the execution phase changes or significant events occur.
// Deprecated: Use AddProgressCallback for multi-listener support. This method remains for
// backward compatibility but will overwrite any callback set via OnProgress (not AddProgressCallback).
func (r *Runner) OnProgress(callback ProgressCallback) {
	r.onProgress = callback
}

// AddProgressCallback registers a named callback for progress updates.
// Multiple callbacks can be registered with different names. Use RemoveProgressCallback
// to unregister. This is thread-safe and works alongside the legacy OnProgress callback.
func (r *Runner) AddProgressCallback(name string, callback ProgressCallback) {
	r.progressMu.Lock()
	defer r.progressMu.Unlock()
	if r.progressCallbacks == nil {
		r.progressCallbacks = make(map[string]ProgressCallback)
	}
	r.progressCallbacks[name] = callback
}

// RemoveProgressCallback removes a named callback registered via AddProgressCallback.
func (r *Runner) RemoveProgressCallback(name string) {
	r.progressMu.Lock()
	defer r.progressMu.Unlock()
	delete(r.progressCallbacks, name)
}

// AddTokenCallback registers a named callback for token usage updates.
// Multiple callbacks can be registered with different names. Use RemoveTokenCallback
// to unregister. This is thread-safe.
func (r *Runner) AddTokenCallback(name string, callback TokenCallback) {
	r.tokenMu.Lock()
	defer r.tokenMu.Unlock()
	if r.tokenCallbacks == nil {
		r.tokenCallbacks = make(map[string]TokenCallback)
	}
	r.tokenCallbacks[name] = callback
}

// RemoveTokenCallback removes a named callback registered via AddTokenCallback.
func (r *Runner) RemoveTokenCallback(name string) {
	r.tokenMu.Lock()
	defer r.tokenMu.Unlock()
	delete(r.tokenCallbacks, name)
}

// reportTokens sends token usage updates to all registered callbacks.
func (r *Runner) reportTokens(taskID string, inputTokens, outputTokens int64, modelName string) {
	r.tokenMu.RLock()
	defer r.tokenMu.RUnlock()
	for _, cb := range r.tokenCallbacks {
		cb(taskID, inputTokens, outputTokens, modelName)
	}
}

// SuppressProgressLogs disables slog output for progress updates.
// Use this when a visual progress display is active to prevent log spam.
func (r *Runner) SuppressProgressLogs(suppress bool) {
	r.suppressProgressLogs = suppress
}

// EmitProgress exposes the progress callback for external callers (e.g., Dispatcher).
// This allows the dispatcher to emit progress events using the runner's registered callback.
func (r *Runner) EmitProgress(taskID, phase string, progress int, message string) {
	r.reportProgress(taskID, phase, progress, message)
}

// Execute runs a task using the configured backend and returns the execution result.
// It handles the complete task lifecycle: branch creation, prompt building,
// backend invocation, progress tracking, and optional PR creation.
// The context can be used to cancel execution. Returns an error only for
// setup failures; execution failures are reported in ExecutionResult.
//
// When a decomposer is configured and enabled, complex tasks are automatically
// split into subtasks that run sequentially (GH-218). Only the final subtask
// creates a PR, accumulating all changes from previous subtasks.
func (r *Runner) Execute(ctx context.Context, task *Task) (*ExecutionResult, error) {
	// GH-7148: one run for the ticket with its nested sessions; not counted
	// again in executeWithOptions or the bootstrap.
	defer beginRunInFlight()()
	ctx, release, err := r.prepareBilling(ctx, task)
	if err != nil {
		return nil, err
	}
	defer release()
	return r.executeWithOptions(ctx, task, true)
}

// finishEmptyEpicBranch ends an epic whose branch has no commit relative to
// base (GH-2743/GH-3779): evaluateEmptyBranchPRGuard on the children's
// terminal states, no PR.
func (r *Runner) finishEmptyEpicBranch(task *Task, result *ExecutionResult, baseBranch string, childTerminalStates []string) {
	evaluateEmptyBranchPRGuard(true, childTerminalStates, result)
	if result.Outcome == "no_op" {
		r.log.Warn("Epic branch has no commits vs base and all children no-op'd, recording epic as no_op",
			slog.String("task_id", task.ID),
			slog.String("base_branch", baseBranch),
			slog.String("summary", result.Error),
		)
		r.reportProgress(task.ID, "No-Op", 100, result.Error)
		return
	}
	r.log.Warn("Epic branch has no commits vs base, skipping PR creation",
		slog.String("task_id", task.ID),
		slog.String("base_branch", baseBranch),
	)
	r.reportProgress(task.ID, "PR Skipped", 97, "epic branch has no commits relative to base")
}

// finalizeEpicBranchPR runs the epic parent's push → PR-create finalization with
// the SAME error contract as the direct path (executeWithOptions ~runner.go:3336):
// any non-recoverable failure sets result.Success=false (Shape A), and an
// already-merged branch short-circuits PR creation (Shape C). TASK-359 Layer 1.
//
// Before TASK-359 this logic was inline and warn-only: a push or PR-create
// failure logged a warning and continued, leaving epicResult.Success=true. The
// dispatcher then wrote a "completed" row with an empty pr_url and the issue was
// stranded open.
//
// Ordering mirrors the direct path: the no-commits guard runs BEFORE push, so an
// epic whose deliverables shipped via child PRs (empty parent branch) is a clean
// success, while a parent branch carrying real commits MUST push and PR
// successfully or the epic is reported as failed.
//
// childTerminalStates is each executed child sub-issue's TerminalStatus
// ("completed", "no_op", ...); see evaluateEmptyBranchPRGuard (epic.go, GH-3779)
// for how it's used to classify the parent when the branch guard trips.
func (r *Runner) finalizeEpicBranchPR(ctx context.Context, task *Task, git *GitOperations, result *ExecutionResult, childTerminalStates []string) {
	// GH-5342: finalization (commit count, push, PR create) must not inherit
	// an already-exhausted task ctx — see finalizeCtx's doc comment for why.
	// GH-5346: budget is now configurable (orchestrator.execution.finalize_timeout).
	ctx, cancel := finalizeCtx(ctx, r.finalizeTimeout())
	defer cancel()

	// Determine base branch before the no-commits guard.
	baseBranch := task.BaseBranch
	if baseBranch == "" {
		baseBranch, _ = git.GetDefaultBranch(ctx)
		if baseBranch == "" {
			baseBranch = "main"
		}
	}

	// GH-2743 / TASK-356 #1: no-commits guard. An orchestrator-only epic worktree
	// whose HEAD == base HEAD produced no parent-branch deliverable (work, if any,
	// shipped via child PRs). Skipping PR creation here is a legitimate success —
	// and we must NOT harvest the (foreign base) SHA in that case.
	//
	// GH-3779: classify the parent from its children's terminal states instead of
	// always leaving Success untouched — a decomposed parent whose children ALL
	// no-op'd shipped nothing anywhere and must record as no_op, not completed.
	//
	// GH-4566: compares against origin/<base>, not the (possibly stale) local
	// <base> ref — see CountNewCommitsAgainstOrigin's doc comment.
	//
	// GH-5342: a count failure is NOT evidence of zero commits — with the
	// error silently discarded (guardCount always reads 0 on error), a
	// "context deadline exceeded" from a stale ctx used to be indistinguishable
	// from a genuinely empty branch, so a fully committed epic got recorded as
	// no_op. Only trip the guard on a confirmed zero count; a real count
	// failure is a hard failure that feeds the normal retry/escalation path.
	guardCount, guardErr := git.CountNewCommitsAgainstOrigin(ctx, baseBranch)
	if guardErr != nil {
		result.Success = false
		result.Error = fmt.Sprintf("failed to verify epic branch commit count before PR creation: %v", guardErr)
		r.log.Warn("Epic commit-count guard failed to verify commits",
			slog.String("task_id", task.ID),
			slog.String("base_branch", baseBranch),
			slog.Any("error", guardErr),
		)
		r.reportProgress(task.ID, "PR Failed", 100, result.Error)
		// GH-4561: see the push-failure sweep below — same abandoned-child risk.
		r.sweepEpicChildrenOnAbort(task, result.Error)
		return
	}
	if guardCount == 0 {
		r.finishEmptyEpicBranch(task, result, baseBranch, childTerminalStates)
		return
	}

	// GH-4286: strip any memory doc the epic session committed without indexing
	// in graph.json — left in place it trips the Knowledge Graph Drift Gate and
	// can cost this PR to the autopilot CI-fix/size-guard path (see PR #4279).
	if stripped, stripErr := git.StripUnindexedMemoryDocs(ctx, baseBranch); stripErr != nil {
		r.log.Warn("Failed to strip unindexed memory doc(s) from epic branch",
			slog.String("task_id", task.ID),
			slog.Any("error", stripErr),
		)
	} else if len(stripped) > 0 {
		r.log.Info("Stripped unindexed memory doc(s) from epic branch to avoid drift-gate failure",
			slog.String("task_id", task.ID),
			slog.Any("files", stripped),
		)
	}

	// GH-4397: restore any graph-indexed memory doc the epic session deleted —
	// the file's graph.json node survives, so an unrestored deletion trips the
	// Knowledge Graph Drift Gate the same way an unindexed addition does (see
	// GH-4286 above). Runs after the strip guard and before push so the
	// restoration commit rides the same branch this PR is built from.
	if restored, restoreErr := git.RestoreDeletedIndexedMemoryDocs(ctx, baseBranch); restoreErr != nil {
		r.log.Warn("Failed to restore deleted protected memory doc(s) on epic branch",
			slog.String("task_id", task.ID),
			slog.Any("error", restoreErr),
		)
	} else if len(restored) > 0 {
		r.recordMemoryGuardRestoreEvents(task.LogExecutionID(), restored)
	}

	// GH-4496: hard veto — after strip+restore above, any memory doc still
	// net-deleted vs baseBranch is a pre-existing, currently-unindexed doc an
	// epic session deleted outside its lane. Three strikes in 26 hours showed
	// advisory-only handling here lets deletions ride into unrelated PRs
	// unnoticed; block the push instead.
	if vetoed, vetoErr := git.EnforceMemoryDocDeletionGuard(ctx, baseBranch, taskExplicitlyTargetsMemoryFiles(task)); vetoErr != nil {
		result.Success = false
		result.Error = fmt.Sprintf("blocked: %v", vetoErr)
		r.log.Warn("Vetoed memory doc deletion(s) outside epic branch's lane",
			slog.String("task_id", task.ID),
			slog.Any("files", vetoed),
			slog.Any("error", vetoErr),
		)
		r.reportProgress(task.ID, "PR Failed", 100, result.Error)
		return
	}

	r.reportProgress(task.ID, "Creating PR", 96, "Pushing epic branch...")

	// Push the parent branch. TASK-359: a real deliverable that fails to push is a
	// failure, not an advisory warning (was warn+continue pre-TASK-359 — Shape A).
	if err := git.Push(ctx, task.Branch, task.ID); err != nil {
		// GH-1389: a worktree push may report a chdir error even though the data
		// reached the remote. Treat the remote branch at the local HEAD as success.
		if IsPushRefused(err) {
			// GH-6272: the commits were refused (by the gate, or by GitHub for a
			// workflow file); an older head on the remote does not make this
			// push a success.
			r.failPushRefused(ctx, task, git, result, r.log, err)
			r.sweepEpicChildrenOnAbort(task, result.Error)
			return
		}
		if IsPushNothingNew(err) {
			// TASK-651: the hand-over found no commit above the base; the epic
			// ends as the no-commits guard above ends it.
			r.finishEmptyEpicBranch(task, result, baseBranch, childTerminalStates)
			return
		}
		if pushFailureForgiven(ctx, git, task.Branch, err) {
			r.log.Warn("Epic push reported error but branch exists on remote, continuing",
				slog.String("task_id", task.ID),
				slog.String("branch", task.Branch),
				slog.Any("error", err),
			)
		} else {
			result.Success = false
			result.Error = fmt.Sprintf("epic branch push failed: %s", PushFailureReason(err))
			r.log.Warn("Epic branch push failed",
				slog.String("task_id", task.ID),
				slog.String("branch", task.Branch),
				slog.Any("error", err),
			)
			r.reportProgress(task.ID, "PR Failed", 100, result.Error)
			// GH-4561: a child sub-issue may already be running/queued on
			// another dispatch channel while this parent-terminal failure
			// leaves it permanently unreconciled — sweep it stalled so it
			// becomes re-dispatchable instead of stuck forever.
			r.sweepEpicChildrenOnAbort(task, result.Error)
			return
		}
	}

	// Parent branch carries real commits — safe to record its HEAD as the epic's
	// deliverable SHA (no longer the foreign base SHA). TASK-356 #1.
	if sha, shaErr := git.GetCurrentCommitSHA(ctx); shaErr == nil && sha != "" {
		result.CommitSHA = sha
	}

	// TASK-359 Layer 1 (Shape C): if this branch's work is already merged, do not
	// open a duplicate PR. Record the existing merged PR's URL and finish.
	// GH-5400: skip when the merged PR found is task.FromPR itself — that's
	// the origin PR this fix-issue branch was continued from, not evidence
	// this epic's own work already shipped (see isBorrowedOriginPR).
	if mergedURL, mergedErr := git.FindMergedPRByBranch(ctx, task.Branch); mergedErr == nil && mergedURL != "" && !isBorrowedOriginPR(task, mergedURL) {
		result.PRUrl = mergedURL
		r.log.Info("Epic branch already merged, skipping duplicate PR",
			slog.String("task_id", task.ID),
			slog.String("pr_url", mergedURL),
		)
		r.reportProgress(task.ID, "Complete", 100, "epic work already merged")
		return
	}

	// Create the parent PR with a GitHub auto-close keyword.
	// GH-5589: resolve the creator first (same four-tier order as the direct
	// path) so an epic on a GitLab-hosted project opens an MR, not `gh pr create`.
	epicCreator, epicCreatorKind := r.resolvePRCreator(task)
	r.log.Info("PR creator resolved", slog.String("task_id", task.ID), slog.String("kind", epicCreatorKind))
	epicIssueNum := strings.TrimPrefix(task.ID, "GH-")
	var prBody string
	if epicCreatorKind == prCreatorKindProject || epicCreatorKind == prCreatorKindShared {
		// GH-5191/GH-5589: no extraFixesKeyword on MR paths; "Closes #" only
		// for gitlab-sourced tasks, "Source:" line otherwise (mrSourceSuffix).
		prBody = fmt.Sprintf("## Summary\n\nAutomated MR created by Pilot for epic task %s.%s\n\n## Changes\n\n%s", task.ID, mrSourceSuffix(task, epicCreatorKind), task.Description)
	} else {
		prBody = fmt.Sprintf("## Summary\n\nAutomated PR created by Pilot for epic task %s.\n\nCloses #%s%s\n\n## Changes\n\n%s", task.ID, epicIssueNum, extraFixesKeyword(task.Description, epicIssueNum), task.Description)
	}
	prBody, evidenceErr := r.appendAcceptanceEvidence(ctx, task, git.ProjectPath(), prBody, nil)
	if evidenceErr != nil {
		// GH-6617: the branch is pushed; a file the evidence left changed fails
		// the run before the PR. GH-6664: this path returns before the reset of
		// a failed run without a worktree, so the file is put back here, and the
		// failure is alerted as at the sites of Execute.
		pushed := true
		result.BranchPushed = &pushed
		result.Success = false
		result.Error = evidenceLeftChangedAtPRCreation(evidenceErr, task.Branch)
		r.logEvidenceLeftChanged(task, evidenceErr, evidenceLeftChangedAtPRCreationLog)
		if putErr := putBackEvidenceLeftChanged(git.ProjectPath(), evidenceErr); putErr != nil {
			r.log.Warn("Epic: could not put back the file the acceptance evidence left changed",
				slog.String("task_id", task.ID),
				slog.Any("error", putErr),
			)
		}
		r.reportProgress(task.ID, "Acceptance Evidence Failed", 100, result.Error)
		r.emitAlertEvent(AlertEvent{
			Type:      AlertEventTypeTaskFailed,
			TaskID:    task.ID,
			TaskTitle: task.Title,
			Project:   task.ProjectPath,
			Error:     result.Error,
			Timestamp: time.Now(),
		})
		r.dispatchWebhook(ctx, webhooks.EventTaskFailed, webhooks.TaskFailedData{
			TaskID:   task.ID,
			Title:    task.Title,
			Project:  task.ProjectPath,
			Duration: result.Duration,
			Error:    result.Error,
			Phase:    "Acceptance Evidence",
		})
		r.sweepEpicChildrenOnAbort(task, result.Error)
		return
	}
	// GH-5867: evidence runs on its own budget ctx, so the task deadline may have
	// blown meanwhile. Re-derive the finalize window right before PR/MR creation
	// so CreatePR and the recovery ref get a live ctx (a real cancellation is
	// not extended).
	ctx, prCreateCancel := finalizeCtx(ctx, r.finalizeTimeout())
	defer prCreateCancel()

	// GH-4220 (b): route the epic parent's title through the same
	// autoPrefixTitle/inferConventionalPrefix machinery as the direct path
	// (executeWithOptions ~runner.go:4001) before CreatePR. Raw issue titles
	// (e.g. "GH-4211: Throughput histograms record zero…") are never
	// conventional commits, so without this the epic finalize path failed
	// validatePRTitle deterministically (called from git.go:178) — see
	// TASK-401 repro (PR #4213 vs #4214, same fix implemented twice).
	epicDiffStats, _ := git.GetDiffStats(ctx, baseBranch)
	normalizedEpicTitle, titleErr := normalizeTitle(task.Title, task.Labels, epicDiffStats)
	if titleErr != nil {
		result.Success = false
		result.Error = fmt.Sprintf("epic PR creation failed: %v", titleErr)
		r.log.Warn("Epic PR creation refused: non-conventional title",
			slog.String("task_id", task.ID),
			slog.String("title", task.Title),
			slog.Any("labels", task.Labels),
		)
		// GH-4220 (e): parity with the direct path's GH-2363 escalation — without
		// this, an epic parent whose title keeps failing normalization retries
		// forever instead of tripping the stop-retry guidance comment.
		r.recordTitleRejection(ctx, task, result)
		r.reportProgress(task.ID, "PR Failed", 100, result.Error)
		// GH-4561: see the push-failure sweep above — same abandoned-child risk.
		r.sweepEpicChildrenOnAbort(task, result.Error)
		return
	}
	r.clearTitleRejectionState(task)
	epicPRTitle := fmt.Sprintf("%s: %s", task.ID, normalizedEpicTitle)
	var prURL string
	var prErr error
	if epicCreator != nil {
		prURL, prErr = epicCreator.CreatePR(ctx, task.Branch, baseBranch, epicPRTitle, prBody)
	} else {
		prURL, prErr = git.CreatePR(ctx, epicPRTitle, prBody, baseBranch)
	}
	if prErr != nil {
		// GH-4566 backstop: the origin-relative guard above (line ~1666) should
		// already have caught an empty umbrella branch before we ever pushed.
		// If GitHub itself still reports "No commits between" here — some
		// stale-ref edge case the guard fix doesn't cover, or a push that
		// landed nothing new — classify it the same way that guard would
		// (evaluateEmptyBranchPRGuard/GH-3779, off the children's terminal
		// states) instead of recording a false "infra" failure + alert on an
		// epic whose work already shipped via child PRs. Defense in depth:
		// this is a backstop for the guard, not a replacement for it.
		if containsAny(prErr.Error(), []string{"no commits between"}) {
			evaluateEmptyBranchPRGuard(true, childTerminalStates, result)
			if result.Outcome == "no_op" {
				r.log.Warn("Epic PR creation reported no commits and all children no-op'd, recording epic as no_op",
					slog.String("task_id", task.ID),
					slog.Any("error", prErr),
					slog.String("summary", result.Error),
				)
				r.reportProgress(task.ID, "No-Op", 100, result.Error)
			} else {
				r.log.Warn("Epic PR creation reported no commits but children shipped, recording epic as completed",
					slog.String("task_id", task.ID),
					slog.Any("error", prErr),
				)
				r.reportProgress(task.ID, "Complete", 100, "epic branch had no commits at PR-create time; deliverables shipped via child sub-issue PRs")
			}
			// GH-4561: still sweep any child left genuinely non-terminal — this
			// is a no-op for the (expected) case where every child already
			// reached a terminal state, and a safety net otherwise.
			r.sweepEpicChildrenOnAbort(task, fmt.Sprintf("epic PR creation reported no commits: %v", prErr))
			return
		}
		result.Success = false
		result.Error = fmt.Sprintf("epic PR creation failed: %v", prErr)
		r.log.Warn("Epic PR creation failed",
			slog.String("task_id", task.ID),
			slog.Any("error", prErr),
		)
		r.reportProgress(task.ID, "PR Failed", 100, result.Error)
		// GH-4561: see the push-failure sweep above — same abandoned-child risk.
		r.sweepEpicChildrenOnAbort(task, result.Error)
		return
	}
	result.PRUrl = prURL
	r.log.Info("Epic PR created", slog.String("pr_url", prURL))

	// TASK-359 Layer 1 invariant: a PR-mode task that finished without a PR URL is
	// NOT a success (the direct path enforces the same). Guards against CreatePR
	// returning a non-error empty URL.
	if task.CreatePR && result.PRUrl == "" {
		result.Success = false
		result.Error = "epic finalize produced no PR URL"
		r.reportProgress(task.ID, "PR Failed", 100, result.Error)
		// GH-4561: see the push-failure sweep above — same abandoned-child risk.
		r.sweepEpicChildrenOnAbort(task, result.Error)
		return
	}

	r.reportProgress(task.ID, "Complete", 100, "Epic completed successfully")
}

// checkAlreadyMergedBranch consults FindMergedPRByBranch on the direct
// (non-epic) execution path, BEFORE push+CreatePR. GH-4022: mirrors the
// TASK-359 Shape C short-circuit on the epic finalization path
// (finalizeEpicBranchPR above, Shape C check), which runs the same lookup
// AFTER push. The direct path must check first: a retried/duplicate dispatch
// of a branch whose PR already merged may find autopilot has already deleted
// the remote branch, so push would fail (or resurrect stale work) here.
//
// On a hit, the existing PR's pr_created + merged events are recorded so the
// execution row carries a deliverable reference instead of stranding with an
// empty pr_url and possibly opening a second PR for the same work.
// Regression shape: execution 76c1c97f (retried dispatch raced a merge and
// opened a duplicate PR because the direct path never re-checked branch state
// before push+create).
func (r *Runner) checkAlreadyMergedBranch(ctx context.Context, git *GitOperations, task *Task, result *ExecutionResult, recorder *replay.Recorder) bool {
	mergedURL, mergedErr := git.FindMergedPRByBranch(ctx, task.Branch)
	if mergedErr != nil || mergedURL == "" {
		return false
	}
	// GH-5400: a fix-issue task's branch is often borrowed from the origin
	// PR it continues (task.FromPR) via resolveAutopilotFixBranch. That
	// origin PR being merged already is not evidence THIS task's own work
	// shipped — it's the reason this fix issue exists in the first place.
	// Without this check, a fresh fix-issue dispatch that hasn't pushed a
	// single commit yet short-circuited here on tick one, reported the
	// origin PR as its own deliverable, and got closed "done" citing
	// someone else's merge (incident behind fix issue #5385 / PR #5384).
	if isBorrowedOriginPR(task, mergedURL) {
		r.log.Info("Branch's merged PR is the origin PR this fix-issue branch was continued from, not this task's own deliverable — proceeding with push+PR creation",
			slog.String("task_id", task.ID),
			slog.String("branch", task.Branch),
			slog.Int("from_pr", task.FromPR),
			slog.String("origin_pr_url", mergedURL),
		)
		return false
	}
	result.PRUrl = mergedURL
	r.log.Info("Branch already merged, skipping push and PR creation",
		slog.String("task_id", task.ID),
		slog.String("branch", task.Branch),
		slog.String("pr_url", mergedURL),
	)
	r.reportProgress(task.ID, "Completed", 100, fmt.Sprintf("work already merged: %s", mergedURL))
	r.saveLogEntry(task.LogExecutionID(), "info", "branch already merged, existing PR: "+mergedURL)
	r.recordExecutionEvent(task.LogExecutionID(), memory.StagePRCreated, "pr already exists (pre-push merge check): "+mergedURL)
	r.recordExecutionEvent(task.LogExecutionID(), memory.StageMerged, "branch already merged: "+mergedURL)
	if recorder != nil {
		recorder.SetPRUrl(mergedURL)
	}
	return true
}

// adoptOpenBranchPR consults FindOpenPRByBranch on the direct execution path,
// AFTER push (the branch must exist on the remote for gh CLI to find it) but
// BEFORE CreatePR. GH-4022: a retried dispatch that already pushed this
// branch in a prior run may find an open PR awaiting review — reuse it
// instead of racing gh CLI into a duplicate PR for the same branch. Unlike
// checkAlreadyMergedBranch, push still runs first here so any new commits
// from this run reach the existing open PR.
func (r *Runner) adoptOpenBranchPR(ctx context.Context, git *GitOperations, task *Task, result *ExecutionResult, recorder *replay.Recorder) bool {
	openURL, openErr := git.FindOpenPRByBranch(ctx, task.Branch)
	if openErr != nil || openURL == "" {
		return false
	}
	// GH-5400: an open PR still equal to task.FromPR is the origin PR this
	// fix-issue branch was continued from (see isBorrowedOriginPR /
	// checkAlreadyMergedBranch above), not evidence this task already has
	// its own PR — do not adopt it.
	if isBorrowedOriginPR(task, openURL) {
		r.log.Info("Branch's open PR is the origin PR this fix-issue branch was continued from, not this task's own PR — not adopting",
			slog.String("task_id", task.ID),
			slog.String("branch", task.Branch),
			slog.Int("from_pr", task.FromPR),
			slog.String("origin_pr_url", openURL),
		)
		return false
	}
	result.PRUrl = openURL
	r.log.Info("Branch already has an open PR, adopting instead of creating a duplicate",
		slog.String("task_id", task.ID),
		slog.String("branch", task.Branch),
		slog.String("pr_url", openURL),
	)
	r.reportProgress(task.ID, "Completed", 100, fmt.Sprintf("adopted existing PR: %s", openURL))
	r.saveLogEntry(task.LogExecutionID(), "info", "adopted existing open PR: "+openURL)
	r.recordExecutionEvent(task.LogExecutionID(), memory.StagePRCreated, "adopted existing open pr: "+openURL)
	if recorder != nil {
		recorder.SetPRUrl(openURL)
	}
	return true
}

// resolveEmptyBranchWithFallback is the GH-5359 fix for the direct
// (non-epic) empty-branch PR guard (~runner.go:5580 at the time of writing).
// A bare git.CountNewCommitsAgainstOrigin call can misreport a confirmed
// "zero" — or error outright — when git merge-base against
// origin/<baseBranch> can't be resolved in this worktree. GH-5351 run 1
// committed, pushed, and opened PR #5356, yet the guard still recorded
// no_op: "could not resolve merge-base for \"main\" against origin/main"
// fired, and the rev-list-based count the guard trusted alone read as if
// the branch were empty even though the PR already existed.
//
// firstErr is whatever error (if any) the caller's own
// CountNewCommitsAgainstOrigin call produced — nil if it succeeded and read
// a confirmed zero. This function is only worth calling in that "zero or
// error" case; a confirmed nonzero count needs no fallback.
//
// Cross-checks, in order, before agreeing the branch is empty:
//  1. Does git merge-base even resolve against origin/<baseBranch> (or the
//     local fallback ref)? If the first count call already succeeded with a
//     confirmed zero AND merge-base also resolves cleanly, there is nothing
//     to add — the branch is genuinely empty and no further git/GitHub calls
//     are made.
//  2. Otherwise, retry git rev-list --count origin/<base>..HEAD after a
//     fresh git fetch origin <base> (mirrors CountNewCommitsAgainstOrigin
//     exactly) — isolates a one-off transient failure from a structurally
//     unresolvable base ref.
//  3. Whether an open PR already exists for task.Branch on GitHub. A PR can
//     only exist if a real commit was already pushed, so its existence is
//     conclusive evidence the branch isn't empty regardless of what the
//     local git state currently resolves to.
//
// Returns hasCommits=true if either git signal found commits or step 3 found
// an open PR (prURL is set only in the latter case, so the caller can adopt
// it directly — mirroring adoptOpenBranchPR above — instead of re-pushing or
// racing gh CLI into a duplicate PR). Returns confirmed=false when merge-base
// failed, the rev-list retry also errored, and no PR was found: genuinely
// unknown, never reported as "confirmed empty" (mirrors the GH-5342 posture
// that a count failure is not evidence of zero commits). method is for
// caller logging only.
func (r *Runner) resolveEmptyBranchWithFallback(ctx context.Context, git *GitOperations, task *Task, baseBranch string, firstErr error) (hasCommits bool, confirmed bool, method string, prURL string) {
	_, mergeBaseErr := git.resolveMergeBaseSHA(ctx, baseBranch)
	if firstErr == nil && mergeBaseErr == nil {
		return false, true, "merge-base-resolved-zero", ""
	}

	r.log.Info("PR guard: commit-count check inconclusive, cross-checking rev-list retry and PR existence before concluding branch state",
		slog.String("task_id", task.ID),
		slog.String("branch", task.Branch),
		slog.String("base_branch", baseBranch),
		slog.Any("count_error", firstErr),
		slog.Any("merge_base_error", mergeBaseErr),
	)

	retryCount, retryErr := git.CountNewCommitsAgainstOrigin(ctx, baseBranch)
	if retryErr == nil && retryCount > 0 {
		r.log.Info("PR guard: rev-list retry found commits, branch is not empty",
			slog.String("task_id", task.ID),
			slog.String("branch", task.Branch),
			slog.Int("commit_count", retryCount),
		)
		return true, true, "rev-list-retry", ""
	}

	if task.Branch != "" {
		if url, prErr := git.FindOpenPRByBranch(ctx, task.Branch); prErr == nil && url != "" && !isBorrowedOriginPR(task, url) {
			r.log.Info("PR guard: an open PR already exists for the branch, treating as having commits",
				slog.String("task_id", task.ID),
				slog.String("branch", task.Branch),
				slog.String("base_branch", baseBranch),
				slog.String("pr_url", url),
			)
			return true, true, "pr-exists", url
		}
	}

	if retryErr != nil {
		r.log.Warn("PR guard: merge-base, rev-list retry, and PR-existence check all inconclusive",
			slog.String("task_id", task.ID),
			slog.String("branch", task.Branch),
			slog.String("base_branch", baseBranch),
			slog.Any("rev_list_error", retryErr),
		)
		return false, false, "inconclusive", ""
	}

	r.log.Info("PR guard: rev-list retry and PR-existence check both confirm no commits",
		slog.String("task_id", task.ID),
		slog.String("branch", task.Branch),
		slog.String("base_branch", baseBranch),
	)
	return false, true, "confirmed-empty-after-fallback", ""
}

// checkIssueSupersededBeforePR is the GH-4656 PR-creation preflight: it
// refetches the task's live GitHub issue state immediately before opening a
// PR and, if the issue is already closed, refuses to create the PR. Runs
// AFTER push/adoptOpenBranchPR (mirroring adoptOpenBranchPR's own ordering
// note) so it sits directly on the critical path the 2026-07-31 incident
// exploited: PR#4653 was opened at 19:58 against an issue that had already
// been closed as superseded by a sibling/parent's PR at 19:43. Fails open on
// any lookup error — pipeline availability outranks the guard (acceptance
// #4) — and is a no-op for non-GitHub-sourced tasks (SourceAdapter set to
// anything other than "" or "github").
//
// Returns true when the PR must not be opened (result has already been
// populated with the superseded outcome); false when the caller should
// proceed to normal PR creation.
func (r *Runner) checkIssueSupersededBeforePR(ctx context.Context, task *Task, result *ExecutionResult) bool {
	if task.SourceAdapter != "" && task.SourceAdapter != "github" {
		return false
	}
	state, ghErr := fetchIssueState(ctx, r, task, task.ProjectPath)
	if ghErr != nil {
		r.log.Warn("Failed to revalidate issue state before PR creation; proceeding (fail-open)",
			slog.String("task_id", task.ID),
			slog.Any("error", ghErr))
		return false
	}
	if !state.Closed {
		return false
	}
	detail := fmt.Sprintf("issue closed before PR creation (superseded_label=%t, labels=%v)", state.HasLabel(labelPilotSuperseded), state.Labels)
	r.log.Info("Task's issue closed before PR creation; refusing to open PR",
		slog.String("task_id", task.ID),
		slog.Any("labels", state.Labels),
	)
	r.recordExecutionEvent(task.LogExecutionID(), memory.StageSuperseded, detail)
	result.Success = false
	result.Outcome = "superseded"
	result.Error = detail
	r.reportProgress(task.ID, "Superseded", 100, detail)
	return true
}

// escalateUnfetchableFixSHA handles the GH-5348 (subtask 2) case where an
// autopilot-fix task recorded a base SHA (task.FixFromSHA != "") but neither
// the original branch nor that exact commit could be resolved on the remote
// — ResolveFixContinuationBaseRef (git.go) already logged the underlying
// fetch failure. The only two options at that point are (a) silently start
// the "fix" from origin/main, discarding whatever the original PR delivered
// (the pilot-console #275 incident this task exists to close), or (b) fail
// loudly and hand the fix issue to a human. This implements (b).
//
// Scoped to the fix issue itself: applies pilot-needs-human plus an
// explanatory comment there and nothing else. The original issue that spawned
// this fix is never touched — it is not this task's issue, and GH-5348's
// spec is explicit that it must stay untouched by this path (superseding it
// is only ever justified by delivery evidence, not by the fix run's own
// inability to start).
func (r *Runner) escalateUnfetchableFixSHA(ctx context.Context, task *Task) (*ExecutionResult, error) {
	detail := fmt.Sprintf(
		"autopilot-fix could not resolve a worktree base: recorded SHA %s is unfetchable and branch %q no longer exists on origin — refusing to fall back to main and silently drop the original commits",
		task.FixFromSHA, task.Branch,
	)
	r.log.Error("autopilot-fix: recorded base SHA unfetchable; parking fix issue instead of falling back to main",
		slog.String("task_id", task.ID),
		slog.String("branch", task.Branch),
		slog.String("sha", task.FixFromSHA),
	)

	if task.SourceAdapter == "" || task.SourceAdapter == "github" {
		issueNum := task.GHIssueRef()
		if issueNum != "" {
			labelCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			defer cancel()

			commentBody := fmt.Sprintf(
				"Pilot parked this task under `pilot-needs-human`: %s\n\nThis fix issue continues a PR whose branch was deleted; the original commit is no longer fetchable either, so there is nothing safe to continue from. Recreate the branch manually (or re-open the original PR) before clearing this label.",
				detail,
			)
			if err := ghIssueComment(labelCtx, task.ProjectPath, issueNum, commentBody); err != nil {
				r.log.Warn("unfetchable-fix-SHA escalation: failed to post explanatory comment",
					slog.String("task_id", task.ID), slog.Any("error", err))
			}
			if err := ghEditLabels(labelCtx, task.ProjectPath, issueNum, []string{labelPilotNeedsHuman}, []string{labelPilotRetryReady}); err != nil {
				r.log.Warn("unfetchable-fix-SHA escalation: failed to apply pilot-needs-human label",
					slog.String("task_id", task.ID), slog.Any("error", err))
			}
		}
	}

	r.recordExecutionEvent(task.LogExecutionID(), memory.StageFailed, detail)
	r.reportProgress(task.ID, "NeedsHuman", 100, detail)
	r.emitAlertEvent(AlertEvent{
		Type:      AlertEventTypeTaskFailed,
		TaskID:    task.ID,
		TaskTitle: task.Title,
		Project:   task.ProjectPath,
		Error:     detail,
		Timestamp: time.Now(),
		Metadata: map[string]string{
			"task_id": task.ID,
			"project": task.ProjectPath,
			"reason":  detail,
			"label":   labelPilotNeedsHuman,
		},
	})

	return &ExecutionResult{
		TaskID:  task.ID,
		Success: false,
		Error:   detail,
	}, fmt.Errorf("autopilot-fix: %s", detail)
}

// qualityLookupPath returns the project root a QualityCheckerFactory must use
// for per-project config lookups (GH-5577). task.ProjectPath is the registered
// project root; executionPath may be an isolated worktree that matches no
// configured project. Falls back to executionPath when the task carries no
// project path.
func qualityLookupPath(task *Task, executionPath string) string {
	if task != nil && task.ProjectPath != "" {
		return task.ProjectPath
	}
	return executionPath
}

// ensureQualityCheckerFactory auto-enables a minimal build (and, when
// detectable, test) gate when no quality checker has been configured (GH-363).
// This ensures broken code never becomes a PR even without explicit quality
// config. Extracted from the first-pass quality-gate block in
// executeWithOptions (GH-5346) so attemptBackendTimeoutSalvage's single
// gate-check can reuse the exact same auto-enable behavior instead of running
// with no gate at all just because it takes a different code path than the
// ordinary success flow.
//
// TASK-651: with run_as_user set the detection reads the workspace through the
// builder of internal/quality. With any builder but the gate builder of the
// executor it reads nothing and every gate start returns the refusal of
// gateBuilderError; a later call detects again.
func (r *Runner) ensureQualityCheckerFactory(executionPath string, log *slog.Logger) {
	if r.qualityCheckerFactory != nil && !r.qualityDetectRefused {
		return
	}
	if err := gateBuilderError(); err != nil {
		log.Warn("Quality gate auto-detection refused", slog.Any("error", err))
		r.qualityCheckerFactory = func(string, string, string) QualityChecker { return refusedGateChecker{err} }
		r.qualityDetectRefused = true
		return
	}
	if r.qualityDetectRefused {
		r.qualityCheckerFactory, r.qualityDetectRefused = nil, false
	}
	buildCmd := quality.DetectBuildCommand(executionPath)
	testCmd := quality.DetectTestCommand(executionPath)
	if buildCmd == "" {
		return
	}
	log.Info("Auto-enabling build gate (no quality config)",
		slog.String("command", buildCmd),
	)

	// Create minimal quality checker with auto-detected build command
	minimalConfig := quality.MinimalBuildGate()
	minimalConfig.Gates[0].Command = buildCmd

	// GH-2398: also auto-enable a test gate when a test runner is
	// detectable. Empty testCmd → skip the gate entirely instead of
	// failing it on workspaces that lack a Makefile / test harness.
	if testCmd != "" {
		log.Info("Auto-enabling test gate", slog.String("command", testCmd))
		minimalConfig.Gates = append(minimalConfig.Gates, &quality.Gate{
			Name:        "test",
			Type:        quality.GateTest,
			Command:     testCmd,
			Required:    true,
			Timeout:     5 * time.Minute,
			MaxRetries:  1,
			RetryDelay:  3 * time.Second,
			FailureHint: "Fix failing tests in the changed files",
		})
	}

	r.qualityCheckerFactory = func(taskID, _, executionPath string) QualityChecker {
		return &simpleQualityChecker{
			config:      minimalConfig,
			projectPath: executionPath,
			taskID:      taskID,
		}
	}
}

// attemptBackendTimeoutSalvage runs when the backend call itself ended
// because the task ctx hit its deadline (timedOut == true at the call site
// in executeWithOptions), instead of an ordinary classified backend failure.
// GH-5346: a ctx that expires mid-run does not mean Claude Code did no
// useful work — the deadline can fire after real commits already landed in
// the worktree. Pre-GH-5346 that work was discarded unconditionally (the
// backend-error branch always fell through to a bare "task failed" return).
//
// This is deliberately NOT the same as the ordinary quality-gate retry loop
// (the `for retryAttempt := range maxAutoRetries` loop further down in
// executeWithOptions): that loop re-invokes Claude Code on a gate failure,
// and the backend has already burned its budget getting here, so
// re-invoking it is exactly what step 2 of GH-5346 forbids. Gates run
// exactly once, on a finalization ctx, and the result is a straight
// pass/fail branch — never a retry.
//
// Returns true if it fully handled the result (result is populated and the
// caller in executeWithOptions should return immediately). Returns false if
// there was nothing to salvage (no commits on the branch) — the caller
// should fall through to its normal "task failed" return.
func (r *Runner) attemptBackendTimeoutSalvage(ctx context.Context, task *Task, git *GitOperations, result *ExecutionResult, executionPath string, log *slog.Logger, recorder *replay.Recorder, preserveWorktree *bool) bool {
	if git == nil || task.Branch == "" || task.DirectCommit || !task.CreatePR {
		// Direct-commit tasks push straight to main with no branch/PR to
		// salvage this way, and a task that never wanted a PR/branch has
		// nothing here worth pushing either.
		return false
	}

	finCtx, cancel := finalizeCtx(ctx, r.finalizeTimeout())
	defer cancel()

	baseBranch := task.BaseBranch
	if baseBranch == "" {
		baseBranch, _ = git.GetDefaultBranch(finCtx)
		if baseBranch == "" {
			baseBranch = "main"
		}
	}

	commitCount, countErr := git.CountNewCommitsAgainstOrigin(finCtx, baseBranch)
	if countErr != nil {
		// GH-5342/GH-5346: one re-count before giving up — a transient git
		// error is not proof there is nothing to salvage, and treating it
		// as such is exactly the silent-data-loss bug both issues fix.
		commitCount, countErr = git.CountNewCommitsAgainstOrigin(finCtx, baseBranch)
	}
	if countErr != nil {
		r.holdPushedBranch(finCtx, task, git, result, log,
			fmt.Sprintf("task ended by %v and commit count could not be verified after a retry: %v", ctx.Err(), countErr),
			executionPath, preserveWorktree)
		return true
	}
	if commitCount == 0 {
		// Nothing to salvage — let the caller's ordinary "task failed"
		// return run; there is no branch worth pushing or holding.
		return false
	}

	log.Info("timeout salvage: backend ended by ctx expiry with commits present, attempting to save the work",
		slog.String("task_id", task.ID),
		slog.String("branch", task.Branch),
		slog.Int("commit_count", commitCount),
		slog.Any("ctx_err", ctx.Err()),
	)

	if !task.SkipQualityGates {
		r.ensureQualityCheckerFactory(executionPath, log)
		if r.qualityCheckerFactory != nil {
			checker := guardGateChecker(r.qualityCheckerFactory(task.ID, qualityLookupPath(task, executionPath), executionPath))
			outcome, qErr := checker.Check(finCtx)
			switch {
			case errors.Is(qErr, errGateNoAgentBuilder):
				// GH-6629: the guard refused the gates, so no gate checked the
				// commits. The run fails with the text of the guard and pushes
				// nothing; the worktree is kept, as for a failed hold push, so
				// the cleanup does not delete the only copy of the work.
				result.Success = false
				result.Error = fmt.Sprintf("timeout salvage: quality gate error: %v", qErr)
				log.Error("timeout salvage: quality gates refused, nothing pushed",
					slog.String("task_id", task.ID),
					slog.String("branch", task.Branch),
					slog.Any("error", qErr),
				)
				if preserveWorktree != nil {
					*preserveWorktree = true
				}
				r.reportProgress(task.ID, "Quality Failed", 100, result.Error)
				r.recordExecutionEvent(task.LogExecutionID(), memory.StageFailed, result.Error)
				return true
			case qErr != nil:
				r.holdPushedBranch(finCtx, task, git, result, log,
					fmt.Sprintf("timeout salvage: quality gate error: %v", qErr),
					executionPath, preserveWorktree)
				return true
			case outcome == nil || !outcome.Passed:
				r.holdPushedBranch(finCtx, task, git, result, log,
					"timeout salvage: quality gates failed after task timeout",
					executionPath, preserveWorktree)
				return true
			default:
				result.QualityGates = r.buildQualityGatesResult(outcome, 0)
				r.stampQualityGatesHead(finCtx, git, result.QualityGates, log)
				r.recordQualityGateEvents(task.LogExecutionID(), outcome)
			}
		}
	}

	r.pushAndCreatePRAfterTimeout(finCtx, task, git, result, recorder, log, executionPath, preserveWorktree)
	return true
}

// holdPushBudget is the push-specific timeout holdPushedBranch gives
// git.Push, separate from (and much longer than) the comment/label window
// that follows it. GH-5399: a 30s window sized for a couple of GitHub API
// calls previously also had to cover the push itself — a large salvaged
// diff can legitimately take longer than that, and timing it out there
// produced a false "push failed" that then let the worktree cleanup defer
// force-delete the local branch, destroying the only remaining copy of the
// work. 5 minutes comfortably covers realistic salvage-diff pushes without
// blocking the run indefinitely.
const holdPushBudget = 5 * time.Minute

// holdPushedBranch pushes task.Branch (if it is not already on the remote)
// and parks the source issue under pilot-needs-human instead of silently
// discarding committed work or leaving the branch stranded only in the
// (about-to-be-deleted) local worktree. Modeled on escalateUnfetchableFixSHA
// above, which uses the same push/comment/label idiom for a "no more
// automatic progress possible" state. GH-5346.
//
// The push and the comment/label calls run on two separate fresh,
// value-preserving contexts (context.WithoutCancel(ctx), not ctx directly) —
// by the time this runs, ctx itself is very often already exhausted (that is
// frequently WHY this is being called), and building the escalation calls on
// a dead ctx would fail them before they start. GH-5399: they are separate
// budgets (holdPushBudget for the push, 30s for comment/label) rather than
// one shared window, so a slow-but-successful push can no longer starve the
// comment/label calls (or vice versa) of time.
//
// executionPath is included in the hold comment (and preserveWorktree is set)
// when the push itself fails, so a human reviewing the parked issue — and
// executeWithOptions's worktree-cleanup defer — both know where to look for
// the commits before the worktree is gone. GH-5408: the worktree is NOT the
// durable copy, despite preserveWorktree's name — CleanupOrphanedWorktrees
// (worktree.go) wipes every pilot-worktree-* directory unconditionally on
// the next daemon start (it has no marker distinguishing "preserved for
// human triage" from ordinary startup staleness), so the worktree only
// survives until then. task.Branch — part of the repo's own .git, untouched
// by that cleanup — is what actually survives long-term; the worktree path
// is only a head start for triage that happens before the daemon restarts.
// Both may be zero-value (""/nil) for callers that have no worktree to
// preserve (e.g. direct-commit-mode tasks).
func (r *Runner) holdPushedBranch(ctx context.Context, task *Task, git *GitOperations, result *ExecutionResult, log *slog.Logger, reason string, executionPath string, preserveWorktree *bool) {
	pushCtx, pushCancel := context.WithTimeout(context.WithoutCancel(ctx), holdPushBudget)
	defer pushCancel()

	pushed := false
	pushFailed := false
	nothingNew := false
	result.BranchPushed = nil
	if git != nil && task.Branch != "" {
		if pushErr := git.Push(pushCtx, task.Branch, task.ID); pushErr != nil {
			if IsPushRefused(pushErr) {
				// GH-6272: the secret gate refused the commits, or GitHub refused
				// a workflow file in them (GH-7326), so the hold ends as a push
				// refusal like every other site: "push refused" leads the
				// error and the commits are pinned under a recovery ref. The
				// worktree is kept for the same reason as a failed hold push.
				log.Warn("timeout salvage: hold push refused",
					slog.String("task_id", task.ID),
					slog.String("branch", task.Branch),
					slog.String("hold_reason", reason),
					slog.Any("error", pushErr),
				)
				if preserveWorktree != nil {
					*preserveWorktree = true
				}
				r.failPushRefused(ctx, task, git, result, log, pushErr)
				return
			}
			if IsPushNothingNew(pushErr) {
				// TASK-651: the hand-over found no commit above the base. Not a
				// push failure: there is nothing to hold on the remote, and the
				// worktree is not kept for it.
				nothingNew = true
				log.Warn("timeout salvage: hand-over found no commit above the base, nothing to push for the hold",
					slog.String("task_id", task.ID),
					slog.String("branch", task.Branch),
				)
			} else if pushFailureForgiven(pushCtx, git, task.Branch, pushErr) {
				pushed = true
			} else {
				pushFailed = true
				log.Warn("timeout salvage: failed to push branch for human hold",
					slog.String("task_id", task.ID),
					slog.String("branch", task.Branch),
					slog.Any("error", pushErr),
				)
				reason = fmt.Sprintf("%s (branch push also failed: %s)", reason, PushFailureReason(pushErr))
			}
		} else {
			pushed = true
		}
		// GH-5715: structured push result, persisted via the lifecycle.
		result.BranchPushed = &pushed
	}

	if pushFailed && preserveWorktree != nil {
		*preserveWorktree = true
	}

	log.Warn("timeout salvage: holding branch for human triage",
		slog.String("task_id", task.ID),
		slog.String("branch", task.Branch),
		slog.Bool("pushed", pushed),
		slog.String("reason", reason),
	)

	holdCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()

	if task.SourceAdapter == "" || task.SourceAdapter == "github" {
		if issueNum := task.GHIssueRef(); issueNum != "" {
			outcomeNote := "The branch could not be pushed either — check the worktree/logs before retrying."
			switch {
			case pushed:
				outcomeNote = fmt.Sprintf("Branch `%s` was pushed with the commits Pilot completed before this happened — review and finish it manually, or clear the label to let Pilot retry.", task.Branch)
			case nothingNew:
				outcomeNote = fmt.Sprintf("Branch `%s` has no commit above the base, so there was nothing to push — clear the label to let Pilot retry.", task.Branch)
			case executionPath != "":
				// GH-5399: the push failed and the worktree cleanup defer has
				// been told to preserve it — name both so a human can recover
				// the commits directly from the Pilot host instead of assuming
				// they're gone. GH-5408: branch `%s` (not the worktree) is the
				// durable copy — CleanupOrphanedWorktrees wipes the worktree
				// unconditionally on the next Pilot restart, so it's only a
				// head start for triage before then.
				outcomeNote = fmt.Sprintf("The branch could not be pushed either — the commits are on branch `%s` (the durable copy) and still on disk in the worktree at `%s` on the Pilot host, but that worktree is wiped on the next Pilot restart; check the worktree/logs before retrying, ideally before any restart.", task.Branch, executionPath)
			}
			commentBody := fmt.Sprintf("Pilot parked this task under `pilot-needs-human`: %s\n\n%s", reason, outcomeNote)
			if commentErr := ghIssueComment(holdCtx, task.ProjectPath, issueNum, commentBody); commentErr != nil {
				log.Warn("timeout salvage: failed to post hold comment",
					slog.String("task_id", task.ID), slog.Any("error", commentErr))
			}
			if labelErr := ghEditLabels(holdCtx, task.ProjectPath, issueNum, []string{labelPilotNeedsHuman}, []string{labelPilotRetryReady}); labelErr != nil {
				log.Warn("timeout salvage: failed to apply pilot-needs-human label",
					slog.String("task_id", task.ID), slog.Any("error", labelErr))
			}
		}
	}

	result.Success = false
	result.Outcome = "needs_human"
	result.Error = reason
	r.reportProgress(task.ID, "NeedsHuman", 100, reason)
	r.recordExecutionEvent(task.LogExecutionID(), memory.StageFailed, reason)
}

// PushFailureReason reduces a failed `git push` error to one line: the first
// line of git's output that starts with "!" or contains "rejected", "denied" or
// "error:", else the last non-empty line; a "fatal:" line (a bad remote URL)
// wins from the keyword on. Git prints the remote URL header ("To https://…")
// first, which says nothing about why. GH-5715, GH-5720.
func PushFailureReason(err error) string {
	var last string
	for _, line := range strings.Split(err.Error(), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		last = line
		// The first stderr line carries Push's "failed to push: exit status N: "
		// wrapper; a fatal: cause starts at the keyword.
		if i := strings.Index(line, "fatal:"); i >= 0 {
			return line[i:]
		}
		if strings.HasPrefix(line, "!") || strings.Contains(line, "rejected") ||
			strings.Contains(line, "denied") || strings.Contains(line, "error:") {
			return line
		}
	}
	return last
}

// isNonFastForwardPush reports whether a Push error is git's rejection of a
// push that would not fast-forward the remote branch. Retrying it cannot help.
func isNonFastForwardPush(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "non-fast-forward") || strings.Contains(msg, "(fetch first)")
}

// pushDirectCommit pushes the default branch of a direct-commit task. It
// returns false when the run ended here: a push refusal (IsPushRefused) parks the
// task needs_human, any other failure fails it.
func (r *Runner) pushDirectCommit(ctx context.Context, task *Task, git *GitOperations, result *ExecutionResult, log *slog.Logger) bool {
	if err := git.PushToMain(ctx, task.ID); err != nil {
		if IsPushRefused(err) {
			r.failPushRefused(ctx, task, git, result, log, err)
			return false
		}
		result.Success = false
		result.Error = fmt.Sprintf("push to main failed: %v", err)
		r.reportProgress(task.ID, "Push Failed", 100, result.Error)
		return false
	}
	return true
}

// pushTaskBranch pushes task.Branch for the PR path, retrying transient
// failures, and keeps the push-retry dead-man tracker (GH-4866). It returns
// false when the run ended here, with result set. A hand-over with no commit
// above the base ends as the no-commit path of the PR guard: the guard error
// and, when backendResult is not nil, ErrorTypeNoChanges.
func (r *Runner) pushTaskBranch(ctx context.Context, task *Task, git *GitOperations, result *ExecutionResult, backendResult *BackendResult, log *slog.Logger) bool {
	pushes := 0
	pushErr := r.pushBranchCounting(ctx, git, task, log, &pushes)
	if IsPushNothingNew(pushErr) {
		// TASK-651: the hand-over found no commit above the base. Not a push
		// failure: the run ends as a run with no new commit does (the PR
		// guard of the option empty).
		r.emitAlertEvent(AlertEvent{
			Type:      AlertEventTypeDeadManSuccess,
			TaskID:    task.ID,
			Metadata:  map[string]string{"tracker": PushRetryExhaustedDeadManTrackerName},
			Timestamp: time.Now(),
		})
		log.Warn("Hand-over found no commit above the base, skipping PR creation",
			slog.String("task_id", task.ID),
			slog.String("branch", task.Branch),
		)
		evaluateEmptyBranchPRGuard(false, nil, result)
		if backendResult != nil {
			backendResult.ErrorType = string(ErrorTypeNoChanges)
		}
		r.reportProgress(task.ID, "PR Failed", 100, result.Error)
		return false
	}
	if IsPushRefused(pushErr) {
		// GH-6272: a refusal is terminal and not an infra failure: the
		// push machinery worked, the commits were held back. The tracker
		// counts retry exhaustion only.
		r.emitAlertEvent(AlertEvent{
			Type:      AlertEventTypeDeadManSuccess,
			TaskID:    task.ID,
			Metadata:  map[string]string{"tracker": PushRetryExhaustedDeadManTrackerName},
			Timestamp: time.Now(),
		})
		r.failPushRefused(ctx, task, git, result, log, pushErr)
		return false
	}
	if pushErr != nil {
		r.emitAlertEvent(AlertEvent{
			Type:      AlertEventTypeDeadManFailure,
			TaskID:    task.ID,
			Error:     pushErr.Error(),
			Metadata:  map[string]string{"tracker": PushRetryExhaustedDeadManTrackerName},
			Timestamp: time.Now(),
		})
		result.Success = false
		result.Error = formatGitStepFailureWithRecovery(ctx, git, "push", pushes, pushErr, task.ID, task.Branch, result.CommitSHA)
		r.reportProgress(task.ID, "PR Failed", 100, result.Error)
		return false
	}
	r.emitAlertEvent(AlertEvent{
		Type:      AlertEventTypeDeadManSuccess,
		TaskID:    task.ID,
		Metadata:  map[string]string{"tracker": PushRetryExhaustedDeadManTrackerName},
		Timestamp: time.Now(),
	})
	return true
}

// pushBranchWithRetry pushes task.Branch, retrying transient failures
// (GH-3785). A failed push is only forgiven when origin's branch head equals
// the local HEAD — the GH-1389 chdir false positive, where the data had
// already landed. A mere existing remote branch is not enough (GH-5729: a
// rejected non-fast-forward push was swallowed because the branch existed, and
// the stale PR was adopted as success). TASK-651: for an agent workspace the
// compare is with the hand-over SHA of the attempt, never the local HEAD. A
// hand-over with no commit above the base (IsPushNothingNew) is not retried;
// each other failed hand-over (IsHandOverError, errHandOverInProgress among
// them) is never forgiven and never taken as a non-fast-forward, but it is
// retried as any other failure.
//
// An autopilot-fix continuation (FromPR > 0 and FixFromSHA != "") rebases the
// branch, so it can never fast-forward: when the rejection is non-fast-forward
// and origin still sits on the footer SHA, it is pushed once more with a lease
// on that SHA. If origin is anywhere else, or the run did not start on the
// footer SHA (GH-7306), the push is not forced.
//
// GH-5762: a run that auto-preserved its dirty worktree pushed that wip commit
// itself (task.pushedWIPSHA); if later steps rewrote the branch, origin's head
// is that SHA and the push is retried once with a lease on it. A non-fast-forward
// against any other remote head fails with nonFastForwardTaskBranchMarker, which
// the dispatcher treats as deterministic (a re-pick from origin/main cannot
// fast-forward it) and escalates instead of re-picking.
func (r *Runner) pushBranchWithRetry(ctx context.Context, git *GitOperations, task *Task, log *slog.Logger) error {
	var pushes int
	return r.pushBranchCounting(ctx, git, task, log, &pushes)
}

// pushBranchCounting is pushBranchWithRetry that reports in *pushes how many
// pushes it ran, the leased ones included. A gate stop or a non-fast-forward
// escalation returns after the first, and the failure text must say so
// (GH-6318), not claim the retry limit.
func (r *Runner) pushBranchCounting(ctx context.Context, git *GitOperations, task *Task, log *slog.Logger, pushes *int) error {
	var pushErr error
	for attempt := 1; attempt <= gitPushRetryAttempts; attempt++ {
		*pushes++
		pushErr = git.Push(ctx, task.Branch, task.ID)
		if pushErr == nil {
			return nil
		}
		if pushGateStop(pushErr) {
			// GH-6263: the secret gate refused the commits or could not run;
			// retrying, or forgiving the failure, would publish them another way.
			// GH-7326: or GitHub refused a workflow file in them, and refuses
			// it again on each retry.
			return pushErr
		}
		if IsPushNothingNew(pushErr) {
			// TASK-651: the hand-over found no commit above the base. Nothing
			// to push, and a retry finds nothing either; not a failure. It is a
			// HandOverError too, so this check comes before the one below.
			return pushErr
		}
		if IsHandOverError(pushErr) {
			// TASK-651: a failed hand-over published nothing; the remote head
			// is never its own (pushNeverForgiven), so it is not forgiven and
			// not a non-fast-forward. It is retried: another hand-over of the
			// task in progress (errHandOverInProgress) passes.
			waitPushRetry(log, task, attempt, pushErr)
			continue
		}
		localHead, localErr := git.LocalHead(ctx)
		remoteHead, remoteOK := git.RemoteBranchHead(ctx, task.Branch)
		if forgiveHead, ok := pushFailureForgivenHead(git, localHead, localErr); ok && remoteOK && remoteHead == forgiveHead {
			// GH-1389: worktree push may fail with a chdir error even though the
			// data was already pushed. TASK-651: for an agent workspace the
			// head is the hand-over SHA of this attempt, not the local HEAD.
			log.Warn("Push reported error but remote head equals the pushed head, continuing",
				slog.String("task_id", task.ID),
				slog.Any("error", pushErr),
				slog.String("branch", task.Branch),
				slog.String("head", forgiveHead),
			)
			acceptForgivenPush(git, task.Branch, forgiveHead)
			return nil
		}
		if isNonFastForwardPush(pushErr) {
			if task.FromPR > 0 && task.FixFromSHA != "" {
				return r.leasePushFixContinuation(ctx, git, task, log, pushes, pushErr, localHead, remoteHead, remoteOK)
			}
			// GH-5762: origin sits on the auto-preserve commit this run pushed
			// and later steps rewrote the branch. Lease on that SHA only.
			if remoteOK && task.pushedWIPSHA != "" && remoteHead == task.pushedWIPSHA {
				log.Warn("Push rejected as non-fast-forward against this run's own auto-preserve push — retrying with lease (option: lease)",
					slog.String("task_id", task.ID),
					slog.String("branch", task.Branch),
					slog.String("remote_head", remoteHead),
					slog.String("local_head", localHead),
				)
				*pushes++
				if leaseErr := git.PushForceWithLease(ctx, task.Branch, task.pushedWIPSHA, task.ID); leaseErr != nil {
					return leaseErr
				}
				task.pushedWIPSHA = pushedHead(git, localHead)
				return nil
			}
			// GH-5864: origin sits on the head a previous run of this task left
			// behind without a PR. Replace it once, leased on that SHA.
			if remoteOK && task.inheritedHeadSHA != "" && remoteHead == task.inheritedHeadSHA {
				replaced, leaseErr := r.leasePushInheritedHead(ctx, git, task, log, pushes, localHead)
				if replaced {
					return nil
				}
				if pushGateStop(leaseErr) {
					// GH-6284: the gate stopped the lease push; escalating as a
					// non-fast-forward would hide that.
					return leaseErr
				}
			}
			// Deterministic: re-running from origin/main cannot fast-forward a
			// remote head this run did not push, so escalate instead of re-picking.
			if !remoteOK {
				// Origin could not be queried, so the remote head is unknown;
				// keep the plain (infra) error rather than claim determinism.
				log.Warn("Push rejected as non-fast-forward, remote head unknown — not retrying",
					slog.String("task_id", task.ID),
					slog.String("branch", task.Branch),
					slog.String("local_head", localHead),
					slog.Any("error", pushErr),
				)
				return pushErr
			}
			log.Warn("Push rejected as non-fast-forward against a SHA this run did not push — not retrying, escalating (option: escalate)",
				slog.String("task_id", task.ID),
				slog.String("branch", task.Branch),
				slog.String("remote_head", remoteHead),
				slog.String("local_head", localHead),
				slog.Any("error", pushErr),
			)
			// The SHA line goes first: PushFailureReason surfaces the first line
			// that mentions "rejected".
			return fmt.Errorf("push rejected, %s %s: remote head %s is not a SHA this run pushed (local HEAD %s); re-running from origin/main cannot fast-forward it\n%w",
				nonFastForwardTaskBranchMarker, task.Branch, remoteHead, localHead, pushErr)
		}
		waitPushRetry(log, task, attempt, pushErr)
	}
	return pushErr
}

// waitPushRetry logs the failed push attempt of the push loop and waits
// before the next one; after the last attempt it does nothing.
func waitPushRetry(log *slog.Logger, task *Task, attempt int, pushErr error) {
	if attempt >= gitPushRetryAttempts {
		return
	}
	log.Warn("Push failed, retrying",
		slog.String("task_id", task.ID),
		slog.Int("attempt", attempt),
		slog.Int("max_attempts", gitPushRetryAttempts),
		slog.Any("error", pushErr),
	)
	time.Sleep(gitPushRetryDelay)
}

// pushedHead is the head a successful Push of git published: the published
// hand-over SHA for an agent workspace (TASK-651, publishedHandOverSHA), never
// the HEAD of the workspace, which the agent chose; localHead (from LocalHead)
// otherwise. The two lease pushes of the push loop record it as pushedWIPSHA.
func pushedHead(git *GitOperations, localHead string) string {
	if git.daemonRepo != "" {
		return git.publishedHandOverSHA()
	}
	return localHead
}

// inheritedHeadOpenPRCheck reports the URL of an open PR whose head is branch.
// A var so tests can stand in for `gh pr list`; it short-circuits under
// `go test` like the other gh probes in this package.
var inheritedHeadOpenPRCheck = func(ctx context.Context, git *GitOperations, branch string) (string, error) {
	if testing.Testing() {
		return "", nil
	}
	return git.FindOpenPRByBranch(ctx, branch)
}

// recordReplaceableBranchHead is called when the worktree is cut from the
// default branch. If origin already has task.Branch at a head this run did not
// push (a hold comment that was superseded, a SHA that did not resolve, or no
// continuation at all), the run's final push can never fast-forward it and used
// to fail only after the whole run (GH-6281). The head is recorded as
// task.inheritedHeadSHA, so pushBranchWithRetry may replace it once with a lease
// on exactly that SHA, behind leasePushInheritedHead's open-PR guard.
// Decision: a lease, not a worktree cut from the remote head. The run was
// already told to start from the default branch, and rebasing it onto unknown
// work would change what it builds; the replaced commit stays recoverable by SHA
// through the issue comment leasePushInheritedHead posts.
// Autopilot-fix continuations and a head the dispatcher already recorded are
// left alone. Best-effort: an unreachable origin records nothing.
func (r *Runner) recordReplaceableBranchHead(ctx context.Context, task *Task) {
	if task.Branch == "" || task.FromPR > 0 || task.FixFromSHA != "" || task.inheritedHeadSHA != "" {
		return
	}
	probeCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	sha, ok := NewGitOperations(task.ProjectPath).RemoteBranchHead(probeCtx, task.Branch)
	if !ok || sha == "" {
		return
	}
	task.inheritedHeadSHA = sha
	r.log.Info("worktree starts from the default branch but origin already has the task branch — final push may lease on that head",
		slog.String("task_id", task.ID),
		slog.String("branch", task.Branch),
		slog.String("remote_head", sha),
		slog.Bool("hold_continuation_requested", task.ContinueBranchSHA != ""),
	)
}

// leasePushInheritedHead is the single leased push a re-pick gets over the
// stale head a previous run left on task.Branch (GH-5864). It refuses when an
// open PR now has the branch as its head (that is the autopilot continuation
// path, not an abandoned run) or when the PR lookup fails, and the caller then
// escalates as before. On success it posts one issue comment naming the
// replaced SHA so that run's work stays recoverable, and returns true. A secret
// gate stop of the lease push comes back as the error (GH-6284) so the caller
// ends the run on it; any other failure returns (false, nil) and the caller escalates.
// Decision: the lease pins the recorded SHA, so a push that landed on the
// branch since the dispatcher looked is rejected rather than overwritten.
func (r *Runner) leasePushInheritedHead(ctx context.Context, git *GitOperations, task *Task, log *slog.Logger, pushes *int, localHead string) (bool, error) {
	if url, err := inheritedHeadOpenPRCheck(ctx, git, task.Branch); err != nil || url != "" {
		log.Warn("Push rejected against an inherited head but the branch has an open PR (or the PR lookup failed) — not leasing",
			slog.String("task_id", task.ID),
			slog.String("branch", task.Branch),
			slog.String("open_pr", url),
			slog.Any("error", err),
		)
		return false, nil
	}
	log.Warn("Push rejected as non-fast-forward against the head a previous run left without a PR — retrying with lease (option: lease)",
		slog.String("task_id", task.ID),
		slog.String("branch", task.Branch),
		slog.String("remote_head", task.inheritedHeadSHA),
		slog.String("local_head", localHead),
	)
	*pushes++
	if err := git.PushForceWithLease(ctx, task.Branch, task.inheritedHeadSHA, task.ID); err != nil {
		log.Warn("Lease push over the inherited head failed — escalating",
			slog.String("task_id", task.ID), slog.Any("error", err))
		if pushGateStop(err) {
			return false, err
		}
		return false, nil
	}
	replaced := task.inheritedHeadSHA
	task.inheritedHeadSHA = ""
	task.pushedWIPSHA = pushedHead(git, localHead)
	r.commentInheritedHeadReplaced(ctx, task, replaced, log)
	return true, nil
}

// commentInheritedHeadReplaced posts the one issue comment that names the
// replaced head, so the previous run's commit stays findable (GH-5864).
func (r *Runner) commentInheritedHeadReplaced(ctx context.Context, task *Task, replaced string, log *slog.Logger) {
	if task.SourceAdapter != "" && task.SourceAdapter != "github" {
		return
	}
	issueNum := task.GHIssueRef()
	if issueNum == "" {
		return
	}
	commentCtx, cancel := finalizeCtx(ctx, finalizeGitTimeout)
	defer cancel()
	body := fmt.Sprintf("Pilot replaced the head of `%s` (`%s`), left by a previous run of this task that opened no PR, with this run's work. The old commit stays recoverable by SHA: `git fetch origin %s`.",
		task.Branch, replaced, replaced)
	if err := ghIssueComment(commentCtx, task.ProjectPath, issueNum, body); err != nil {
		log.Warn("failed to post the replaced-inherited-head comment",
			slog.String("task_id", task.ID), slog.Any("error", err))
	}
}

// leasePushFixContinuation is the single forced push an autopilot-fix
// continuation gets after a non-fast-forward rejection (GH-5729). It only
// fires when origin's branch is still at the footer SHA task.FixFromSHA.
//
// GH-7306: and only when the run started on that commit (task.continuesFixPR).
// A branch that was cut again from the base branch does not hold the first
// change, so the lease push would erase it from the remote. That is
// deterministic: the error has nonFastForwardTaskBranchMarker, so the dispatcher
// does not run the same session again.
func (r *Runner) leasePushFixContinuation(ctx context.Context, git *GitOperations, task *Task, log *slog.Logger, pushes *int, pushErr error, localHead, remoteHead string, remoteOK bool) error {
	remote := remoteHead
	if !remoteOK {
		remote = "unknown"
	}
	if !task.continuesFixPR {
		return fmt.Errorf("push rejected, %s %s: the branch does not start from footer SHA %s (remote head %s, local HEAD %s), so a forced push would erase the commits of the first pull request\n%w",
			nonFastForwardTaskBranchMarker, task.Branch, task.FixFromSHA, remote, localHead, pushErr)
	}
	if !remoteOK || remoteHead != task.FixFromSHA {
		// The SHA line goes first: PushFailureReason surfaces the first line
		// that mentions "rejected", and this is the one that names the SHAs.
		return fmt.Errorf("push rejected, refusing to force-push %s: remote head %s is neither local HEAD %s nor footer SHA %s\n%w",
			task.Branch, remote, localHead, task.FixFromSHA, pushErr)
	}
	log.Warn("Autopilot-fix continuation rejected as non-fast-forward, pushing with lease on footer SHA",
		slog.String("task_id", task.ID),
		slog.String("branch", task.Branch),
		slog.String("old_sha", task.FixFromSHA),
		slog.String("new_sha", localHead),
	)
	*pushes++
	return git.PushForceWithLease(ctx, task.Branch, task.FixFromSHA, task.ID)
}

// pushAndCreatePRAfterTimeout pushes task.Branch and opens (or adopts) its
// PR after attemptBackendTimeoutSalvage confirmed real commits and (if
// quality gates are configured) a passing single gate run. Simplified,
// non-epic sibling of finalizeEpicBranchPR above: no epic-child sweep, and
// none of the ordinary direct path's extra guards (adopt-open-PR,
// issue-superseded check, dead-man push tracker, post-push ghost-SHA
// re-check) — this is an edge-case salvage path for a task whose backend
// call already burned its full budget, not the place to add more
// finalization work. Any failure here falls back to holdPushedBranch so the
// commits are never silently lost. GH-5346.
func (r *Runner) pushAndCreatePRAfterTimeout(ctx context.Context, task *Task, git *GitOperations, result *ExecutionResult, recorder *replay.Recorder, log *slog.Logger, executionPath string, preserveWorktree *bool) {
	baseBranch := task.BaseBranch
	if baseBranch == "" {
		baseBranch, _ = git.GetDefaultBranch(ctx)
		if baseBranch == "" {
			baseBranch = "main"
		}
	}

	// GH-7306: the push of the direct path. A repair whose session rebased the
	// branch needs the lease, and a remote branch with an older head is a failure.
	var pushes int
	if err := r.pushBranchCounting(ctx, git, task, log, &pushes); err != nil {
		if IsPushRefused(err) {
			r.failPushRefused(ctx, task, git, result, log, err)
			return
		}
		if IsPushNothingNew(err) {
			// TASK-651: the hand-over found no commit above the base; the run
			// ends as a run with no new commit (the PR guard), not on hold.
			log.Warn("timeout salvage: hand-over found no commit above the base, skipping PR creation",
				slog.String("task_id", task.ID), slog.String("branch", task.Branch))
			evaluateEmptyBranchPRGuard(false, nil, result)
			r.reportProgress(task.ID, "PR Failed", 100, result.Error)
			return
		}
		log.Warn("timeout salvage: branch push failed",
			slog.String("task_id", task.ID),
			slog.String("branch", task.Branch),
			slog.Int("pushes", pushes),
			slog.Any("error", err))
		// GH-5720: no raw Push error here — it is git's multi-line stderr and
		// holdPushedBranch re-pushes and appends the single one-line reason.
		r.holdPushedBranch(ctx, task, git, result, log,
			"timeout salvage: branch push failed",
			executionPath, preserveWorktree)
		return
	}

	if sha, shaErr := git.GetCurrentCommitSHA(ctx); shaErr == nil && sha != "" {
		result.CommitSHA = sha
	}

	// TASK-359 Layer 1 (Shape C) parity: don't open a duplicate PR for work
	// that is already merged (e.g. a retried dispatch of a branch salvaged
	// once already). GH-5400: excludes a match on task.FromPR — the origin
	// PR this fix-issue branch was continued from, not this task's own work.
	if mergedURL, mergedErr := git.FindMergedPRByBranch(ctx, task.Branch); mergedErr == nil && mergedURL != "" && !isBorrowedOriginPR(task, mergedURL) {
		result.PRUrl = mergedURL
		result.Success = true
		log.Info("timeout salvage: branch already merged, adopting existing PR",
			slog.String("task_id", task.ID), slog.String("pr_url", mergedURL))
		r.reportProgress(task.ID, "Complete", 100, "timeout salvage: work already merged")
		if recorder != nil {
			recorder.SetPRUrl(mergedURL)
		}
		return
	}

	diffStats, _ := git.GetDiffStats(ctx, baseBranch)
	normalizedTitle, titleErr := normalizeTitle(r.pullRequestTitle(ctx, task, git, log), task.Labels, diffStats)
	if titleErr != nil {
		r.holdPushedBranch(ctx, task, git, result, log,
			fmt.Sprintf("timeout salvage: PR title normalization failed: %v", titleErr),
			executionPath, preserveWorktree)
		return
	}
	prTitle := fmt.Sprintf("%s: %s", task.ID, normalizedTitle)
	issueNum := strings.TrimPrefix(task.ID, "GH-")
	prBody := fmt.Sprintf("## Summary\n\nAutomated PR created by Pilot after a task timeout (GH-5346 salvage path) for %s.\n\nCloses #%s%s\n\n## Changes\n\n%s",
		task.ID, issueNum, extraFixesKeyword(task.Description, issueNum), task.Description)
	prBody, evidenceErr := r.appendAcceptanceEvidence(ctx, task, git.ProjectPath(), prBody, nil)
	if evidenceErr != nil {
		// GH-6617: a file the evidence left changed fails the salvage before the
		// PR, through the same hold as a failed PR creation. GH-6664: the Error
		// line follows the push of the hold.
		r.holdPushedBranch(ctx, task, git, result, log,
			"timeout salvage: "+evidenceLeftChangedOnHold(evidenceErr),
			executionPath, preserveWorktree)
		r.logEvidenceLeftChanged(task, evidenceErr, evidenceLeftChangedOnHoldLog)
		return
	}
	// GH-5867: evidence runs on its own budget ctx, so the task deadline may have
	// blown meanwhile. Re-derive the finalize window right before PR/MR creation
	// so CreatePR and the recovery ref get a live ctx (a real cancellation is
	// not extended).
	ctx, prCreateCancel := finalizeCtx(ctx, r.finalizeTimeout())
	defer prCreateCancel()

	// GH-5346: adapter-aware routing, matching the ordinary direct-path
	// PR-create leg (executeWithOptions) — a GitHub-SDK-managed repo, a
	// non-GitHub adapter's PRCreator, and the gh-CLI fallback all need PRs
	// opened through their own creator, not just `gh pr create`.
	var prURL string
	var createErr error
	// GH-5583: resolve by project first (project-keyed registration), then the
	// pre-existing github-sdk / shared-slot / gh-CLI ladder.
	creator, creatorKind := r.resolvePRCreator(task)
	log.Info("PR creator resolved", slog.String("task_id", task.ID), slog.String("kind", creatorKind))
	switch creatorKind {
	case prCreatorKindGitHubSDK:
		prURL, createErr = creator.CreatePR(ctx, task.Branch, baseBranch, prTitle, prBody)
	case prCreatorKindProject, prCreatorKindShared:
		mrBody := fmt.Sprintf("## Summary\n\nAutomated MR created by Pilot after a task timeout (GH-5346 salvage path) for %s.%s\n\n## Changes\n\n%s", task.ID, mrSourceSuffix(task, creatorKind), task.Description)
		prURL, createErr = creator.CreatePR(ctx, task.Branch, baseBranch, prTitle, mrBody)
	default:
		prURL, createErr = git.CreatePR(ctx, prTitle, prBody, baseBranch)
	}
	if createErr != nil {
		r.holdPushedBranch(ctx, task, git, result, log,
			fmt.Sprintf("timeout salvage: PR creation failed: %v", createErr),
			executionPath, preserveWorktree)
		return
	}

	result.PRUrl = prURL
	result.Success = true
	log.Info("timeout salvage: PR created", slog.String("task_id", task.ID), slog.String("pr_url", prURL))
	r.reportProgress(task.ID, "Complete", 100, "timeout salvage: PR created from committed work")
	r.recordExecutionEvent(task.LogExecutionID(), memory.StagePRCreated, "timeout salvage: pr created: "+prURL)
	if recorder != nil {
		recorder.SetPRUrl(prURL)
	}
}

// classifyZeroDeliveryEpicCompletion reclassifies an epic-parent result that
// reports Success=true but carries no evidence any real work happened —
// zero tokens burned by Claude (planning or children), zero files changed,
// and no commit or PR anywhere — as a no_op instead of a silent "completed".
// Mirrors the GH-3224 ghost-SHA guard shape (bug_pilot_ghost_closes.md
// Variant 4): a bare Success flag is not proof of work; the row must carry a
// deliverable. GH-3938.
//
// Scoped to IsEpic results: non-epic zero-deliverable completions (e.g.
// analysis-only LocalMode tasks, GH-3846's synthetic-dispatch coverage) are
// legitimate and must not be touched here.
func classifyZeroDeliveryEpicCompletion(result *ExecutionResult) {
	if result == nil || !result.Success || !result.IsEpic {
		return
	}
	if result.TokensInput != 0 || result.TokensOutput != 0 || result.FilesChanged != 0 {
		return
	}
	if result.CommitSHA != "" || result.PRUrl != "" {
		return
	}
	result.Success = false
	result.Outcome = "no_op"
	result.Error = "epic completed with zero tokens, zero files changed, and no commit/PR — reclassified as no_op"
}

// recordEpicTerminalEvent writes the epic-parent's terminal execution_events
// milestone (completed / no_op / failed) so `pilot trace` shows the full
// lifecycle instead of stopping at spec_validated. GH-3938.
func (r *Runner) recordEpicTerminalEvent(executionID string, result *ExecutionResult) {
	switch {
	case result.Outcome == "no_op":
		r.recordExecutionEvent(executionID, memory.StageNoOp, result.Error)
	case !result.Success:
		r.recordExecutionEvent(executionID, memory.StageFailed, truncateForLog(result.Error, 200))
	default:
		r.recordExecutionEvent(executionID, memory.StageCompleted, result.Output)
	}
}

// decomposedChildLedgerNonTerminal reports whether taskID has a recorded
// StageDecomposed ledger event (Store.GetDecomposedChildTaskIDs) AND at
// least one parsed child is non-terminal (still in flight) or failed —
// anything childCompletionEvidence (dispatcher.go:2842-2858) would NOT tag
// "completed", "no_op", or "merged_pr". It reuses that same terminal-status
// vocabulary rather than defining a new one, so a child counts as terminal
// here exactly when decomposedChildrenAllComplete's per-child loop would
// treat it as done.
//
// GH-4655/GH-4659: this is the check half of the GH-4648/GH-4649
// duplicate-execution race fix (TASK-437) — a decomposed parent's retry
// must resume coordination rather than re-implement once ANY child is
// recorded, not only when every child has already shipped
// (decomposedChildrenAllComplete is all-or-nothing and silently falls
// through when a child failed). Deliberately scoped to the check alone:
// wiring this into the epic-mode decision ahead of DetectComplexity
// (~runner.go:2224) and routing into the recoverExistingSubIssues
// coordinator flow are separate sibling issues (GH-4660/GH-4661); this
// function adds no new tables, config, or helper abstractions beyond
// itself.
//
// Returns false with no children if taskID never decomposed, or if the
// StageDecomposed detail string didn't parse into any child refs
// (malformed/legacy format) — fail safe, matching
// decomposedChildrenAllComplete's own fallback rather than guessing.
func decomposedChildLedgerNonTerminal(store *memory.Store, taskID, projectPath string) (hasNonTerminal bool, childIDs []string, err error) {
	childIDs, found, err := store.GetDecomposedChildTaskIDs(taskID, projectPath)
	if err != nil {
		return false, nil, err
	}
	if !found || len(childIDs) == 0 {
		return false, childIDs, nil
	}

	for _, childID := range childIDs {
		_, complete, cErr := childCompletionEvidence(store, childID, projectPath)
		if cErr != nil {
			return false, childIDs, cErr
		}
		if !complete {
			return true, childIDs, nil
		}
	}
	return false, childIDs, nil
}

// resumeDecomposedParent is the coordinator-resume path a decomposed parent
// MUST take once decomposedChildLedgerNonTerminal shows recorded children
// with at least one non-terminal/failed — it must never re-derive epic mode
// from scratch and re-implement its own scope (GH-4648/GH-4649, TASK-437
// prevention item A). It is the single call site both bypass branches in
// executeWithOptions (planning-failure fallback, isSinglePackageScope
// collapse) are pre-empted by: the caller checks the child ledger BEFORE
// DetectComplexity/PlanEpic ever run, so neither bypass is reachable when
// children are on record.
//
// It hydrates the children via the same recoverExistingSubIssues helper (or
// r.recoverSubIssuesFn override) the ErrSubIssuesAlreadyExist recovery
// branch below uses, then either finalizes the epic as complete (every
// child terminal) or resumes execution of the still-open ones — which
// includes a previously-failed child still sitting open on GitHub. That
// resumed run flows through executeSubIssuesTracked's existing sub-issue
// Begin()/ErrClaimLost/reconcileChildOutcome machinery, the only place that
// grants a failed child a fresh generation (reclaimSelfOwnedQueuedChildFn ->
// beginWithGenerationRetry) — no new retry/claim logic is added here.
func (r *Runner) resumeDecomposedParent(ctx context.Context, task *Task, executionPath string, childIDs []string, start time.Time) (*ExecutionResult, error) {
	r.log.Info("Resuming decomposed-parent coordinator instead of re-classifying",
		slog.String("task_id", task.ID),
		slog.Any("children", childIDs),
	)
	r.reportProgress(task.ID, "Resuming", 10, fmt.Sprintf("Resuming coordination for %d recorded children...", len(childIDs)))

	recoverTimeout := r.modelRouter.GetTimeoutForComplexity(ComplexityComplex) * time.Duration(len(childIDs))
	if recoverTimeout <= 0 {
		recoverTimeout = r.modelRouter.GetTimeoutForComplexity(ComplexityComplex)
	}
	recoverCtx, recoverCancel := context.WithTimeout(ctx, recoverTimeout)
	defer recoverCancel()

	recover := r.recoverSubIssuesFn
	if recover == nil {
		recover = recoverExistingSubIssues
	}
	recovered, err := recover(recoverCtx, executionPath, task.ID)
	if err != nil || len(recovered) == 0 {
		// The ledger says children were recorded but recovery couldn't
		// hydrate them (gh CLI hiccup, non-GitHub adapter, ...). Fail loud
		// rather than falling through to direct execution — that fallthrough
		// is exactly the race this function exists to close.
		failMsg := fmt.Sprintf("decomposed parent has recorded children (%s) but recovery found none: %v", strings.Join(childIDs, ", "), err)
		r.recordExecutionEvent(task.LogExecutionID(), memory.StageFailed, truncateForLog(failMsg, 200))
		return &ExecutionResult{TaskID: task.ID, Success: false, Error: failMsg, Duration: time.Since(start), IsEpic: true}, nil
	}

	if allChildrenDone(recovered) {
		r.log.Info("resumeDecomposedParent: all recorded children already terminal, treating epic as complete",
			slog.String("task_id", task.ID),
			slog.Int("child_count", len(recovered)),
		)
		summary := formatDecomposedChildrenSummary(recovered)
		r.reportProgress(task.ID, "Complete", 100, "All sub-issues already completed")
		r.recordExecutionEvent(task.LogExecutionID(), memory.StageDecomposed, summary)
		r.recordExecutionEvent(task.LogExecutionID(), memory.StageCompleted, summary)
		return &ExecutionResult{
			TaskID:    task.ID,
			Success:   true,
			Output:    fmt.Sprintf("Epic already completed: %s", summary),
			Duration:  time.Since(start),
			IsEpic:    true,
			ModelName: r.fallbackModelName(),
		}, nil
	}

	var open []CreatedIssue
	for _, iss := range recovered {
		if strings.ToLower(iss.State) == "open" {
			open = append(open, iss)
		}
	}
	if len(open) == 0 {
		failMsg := fmt.Sprintf("decomposed parent's recorded children (%s) are all closed but none evidenced completion", strings.Join(childIDs, ", "))
		r.recordExecutionEvent(task.LogExecutionID(), memory.StageFailed, truncateForLog(failMsg, 200))
		return &ExecutionResult{TaskID: task.ID, Success: false, Error: failMsg, Duration: time.Since(start), IsEpic: true}, nil
	}

	r.log.Info("resumeDecomposedParent: resuming execution of open recorded children (includes any previously-failed child)",
		slog.String("task_id", task.ID),
		slog.Int("open_count", len(open)),
	)
	childStates, childMetrics, execErr := r.executeSubIssuesTracked(recoverCtx, task, open, executionPath, task.ProjectPath)
	if held, ok := epicHeldResult(task, execErr, nil, start); ok {
		return held, nil
	}
	if execErr != nil {
		execErrMsg := fmt.Sprintf("sub-issue execution failed: %v", execErr)
		r.recordExecutionEvent(task.LogExecutionID(), memory.StageFailed, truncateForLog(execErrMsg, 200))
		return &ExecutionResult{TaskID: task.ID, Success: false, Error: execErrMsg, Duration: time.Since(start), IsEpic: true}, nil
	}

	epicResult := &ExecutionResult{
		TaskID:    task.ID,
		Success:   true,
		Output:    fmt.Sprintf("Epic completed: %s", formatDecomposedChildrenSummary(open)),
		Duration:  time.Since(start),
		IsEpic:    true,
		ModelName: r.fallbackModelName(),
	}
	if childMetrics != nil {
		epicResult.TokensInput = childMetrics.TokensInput
		epicResult.TokensOutput = childMetrics.TokensOutput
		epicResult.TokensTotal = childMetrics.TokensTotal
		epicResult.CacheCreationInputTokens = childMetrics.CacheCreationInputTokens
		epicResult.CacheReadInputTokens = childMetrics.CacheReadInputTokens
		epicResult.ResearchTokens = childMetrics.ResearchTokens
		epicResult.FilesChanged = childMetrics.FilesChanged
		epicResult.LinesAdded = childMetrics.LinesAdded
		epicResult.LinesRemoved = childMetrics.LinesRemoved
		epicResult.EstimatedCostUSD = childMetrics.EstimatedCostUSD
		if childMetrics.ModelName != "" {
			epicResult.ModelName = childMetrics.ModelName
		}
	}

	if task.CreatePR && task.Branch != "" {
		r.finalizeEpicBranchPR(recoverCtx, task, newGitOperationsForWorkspace(executionPath, task.ProjectPath), epicResult, childStates)
	} else {
		r.reportProgress(task.ID, "Complete", 100, "Epic completed successfully")
	}
	classifyZeroDeliveryEpicCompletion(epicResult)
	r.recordEpicTerminalEvent(task.LogExecutionID(), epicResult)
	return epicResult, nil
}

// agentWorkspaceRefusal returns why a run of task cannot get an agent
// workspace while run_as_user is set, "" when it can or the option is empty:
// the conditions under which executeWithOptions creates no worktree.
func (r *Runner) agentWorkspaceRefusal(task *Task, allowWorktree bool) string {
	if runAsSettingsNow() == nil {
		return ""
	}
	switch {
	case !allowWorktree:
		return "worktree creation is off for this run (sub-issue or decomposed task)"
	case r.config == nil || !r.config.EffectiveUseWorktree():
		return "use_worktree is false (or no executor config)"
	case task.Branch == "":
		return "the task has no branch"
	case task.DirectCommit:
		return "direct commit is set"
	}
	return ""
}

// keepSubtasksOffGitHub gives the no-decompose label to the subtasks of a
// LocalMode task (GH-7292). A subtask has no LocalMode, and its description
// holds the title of the parent, which for `pilot task --local` is the full
// text: it is an epic when the parent is one, and without the label the epic
// block of executeWithOptions would split it into GitHub sub-issues.
func keepSubtasksOffGitHub(parent *Task, subtasks []*Task) {
	if !parent.LocalMode {
		return
	}
	for _, subtask := range subtasks {
		subtask.Labels = append(subtask.Labels, NoDecomposeLabel)
	}
}

// executeWithOptions is the internal implementation that allows controlling worktree creation.
// When allowWorktree is false, it skips worktree creation even if configured.
// This prevents recursive worktree creation in sub-issues and decomposed tasks.
func (r *Runner) executeWithOptions(ctx context.Context, task *Task, allowWorktree bool) (outResult *ExecutionResult, outErr error) {
	start := time.Now()

	// GH-5400: make this task's execution externally cancelable via
	// Cancel(task.ID) (see execCancel field doc). Every ctx derived from
	// this one below (backendExecute's stallExecutionCtx/retryCtx/
	// reviewCtx, git operations, ...) is a child of it, so canceling here
	// reaches all of them, including the live backend subprocess via
	// exec.CommandContext's cmd.Cancel override (backend_claudecode.go) —
	// this is what actually stops a task whose preflight was declined
	// after dispatch instead of letting it run straight through.
	var execCtxCancel context.CancelFunc
	ctx, execCtxCancel = context.WithCancel(ctx)
	r.registerExecCancel(task.ID, execCtxCancel)
	defer func() {
		r.unregisterExecCancel(task.ID)
		execCtxCancel()
	}()

	defer func() {
		// GH-4240: canary executions are still fully logged, just excluded
		// from the live Prometheus metrics they'd otherwise pollute.
		if r.metricsRecorder != nil && !task.IsCanary {
			r.metricsRecorder.RecordExecutionDuration(time.Since(start))
		}
	}()

	// Signal monitor that execution is actually starting (queued→running transition)
	if r.monitor != nil {
		r.monitor.Start(task.ID)
	}

	// GH-5430: re-stamp any borrowed-branch entry's recordedAt to this
	// queued→running transition, the one moment the runner reliably observes
	// execution actually starting. RecordBorrowedBranch (cmd/pilot/handlers.go)
	// runs at dispatch time, before the task is admitted into the queue — a
	// task that then waits in the queue, or itself runs, for more than
	// borrowedBranchTTL reaches the PR-created hook with an entry the TTL
	// already considers expired, dropping the registration (the GH-5421 shape,
	// now for long-queued/long-running tasks only — PR #5427 follow-up gap #2).
	r.touchBorrowedBranchStart(task.ID)

	// GH-1599: Log task started milestone
	r.saveLogEntry(task.LogExecutionID(), "info", "Task started: "+task.Title)

	// TASK-651 (4.2): with run_as_user set a run happens in an agent
	// workspace only. A run for which no worktree would be created stops here,
	// before any process starts.
	if reason := r.agentWorkspaceRefusal(task, allowWorktree); reason != "" {
		r.log.Error("run_as_user: task stopped, it would run without an agent workspace",
			slog.String("task_id", task.ID),
			slog.String("reason", reason),
		)
		return &ExecutionResult{
			TaskID:  task.ID,
			Success: false,
			Error:   "run_as_user: no agent workspace for this run: " + reason,
		}, fmt.Errorf("run_as_user: no agent workspace for task %s: %s", task.ID, reason)
	}

	// GH-386: Validate source repo matches project path to prevent cross-project execution
	if task.SourceRepo != "" && task.ProjectPath != "" {
		if err := ValidateRepoProjectMatch(task.SourceRepo, task.ProjectPath); err != nil {
			return &ExecutionResult{
				TaskID:  task.ID,
				Success: false,
				Error:   fmt.Sprintf("cross-project execution blocked: %v", err),
			}, fmt.Errorf("cross-project execution blocked: %w", err)
		}
	}

	// TASK-651: with run_as_user set the read token of the agent belongs to
	// the run: one directory and one refresh for each backend process of the
	// run (retries included), removed when the run ends on any path.
	if tokenFile := r.startRunAgentTokenFile(ctx, task); tokenFile != nil {
		defer tokenFile.Stop()
		ctx = withAgentTokenFile(ctx, tokenFile)
	}

	// GH-3846: task spec passed its pre-execution validation gates above — record
	// the milestone to the execution-events audit trail.
	r.recordExecutionEvent(task.LogExecutionID(), memory.StageSpecValidated, "task spec validated")

	// GH-634: Enforce team permissions before execution
	if r.teamChecker != nil && task.MemberID != "" {
		if err := r.teamChecker.CheckProjectAccess(task.MemberID, task.ProjectPath, "execute_tasks"); err != nil {
			return &ExecutionResult{
				TaskID:  task.ID,
				Success: false,
				Error:   fmt.Sprintf("permission denied: %v", err),
			}, fmt.Errorf("permission check failed: %w", err)
		}
	}

	// GH-3540: Resolve BaseBranch from the main-repo git context before any
	// worktree is created. Decomposed children (decompose.go:294) inherit
	// BaseBranch from their parent; when the parent's BaseBranch is empty
	// (common when project config omits default_branch/branch_from), the
	// subtask also inherits empty and the old code fell back to
	// GetDefaultBranch inside the worktree — susceptible to concurrent
	// execution or a stale worktree state returning an unexpected ref.
	// Resolving here from task.ProjectPath (the real repo) guarantees
	// CreatePR always receives the repo's true default branch.
	if task.BaseBranch == "" && task.CreatePR && task.Branch != "" {
		mainGit := NewGitOperations(task.ProjectPath)
		if resolved, resolveErr := mainGit.GetDefaultBranch(ctx); resolveErr == nil && resolved != "" {
			task.BaseBranch = resolved
		} else {
			task.BaseBranch = "main"
		}
	}

	// GH-936: Create isolated worktree if configured
	// This allows execution even when user has uncommitted changes in their working directory
	executionPath := task.ProjectPath
	var cleanupWorktree func()

	// Debug: log worktree condition state
	r.log.Info("Worktree condition check",
		slog.Bool("allowWorktree", allowWorktree),
		slog.Bool("configNotNil", r.config != nil),
		slog.Bool("useWorktree", r.config != nil && r.config.EffectiveUseWorktree()),
		slog.String("branch", task.Branch),
		slog.Bool("directCommit", task.DirectCommit),
	)

	if allowWorktree && r.config != nil && r.config.EffectiveUseWorktree() && task.Branch != "" && !task.DirectCommit {
		r.log.Info("Creating isolated worktree for execution",
			slog.String("task_id", task.ID),
			slog.String("branch", task.Branch),
		)
		r.reportProgress(task.ID, "Worktree", 1, "Creating isolated worktree...")

		// GH-5348: autopilot-fix issues reuse the original PR's branch name so
		// the fix continues that PR's diff. But CreateWorktreeWithBranch/Acquire
		// force-create the branch (`git worktree add -B`), which resets it to
		// whatever base ref is passed — an empty baseBranch defaults to
		// origin/main. If the original branch was deleted (e.g. on PR close),
		// that silently rebuilt the "fix" from main and discarded the real
		// commits (pilot-console #275). Resolve the correct base explicitly:
		// the branch's current remote tip if it still exists, else the
		// recorded original commit.
		var worktreeBaseRef string
		if task.FromPR > 0 {
			// GH-5351 (defect 4): FromPR > 0 covers every autopilot-fix task,
			// not just the ones carrying a recorded SHA — pre-#5348 fix
			// issues, and any issue whose HeadSHA was blanked, land here with
			// FixFromSHA == "". Call the resolver regardless so a live
			// origin/<branch> is still preferred over defaulting straight to
			// main (ResolveFixContinuationBaseRef checks the branch first and
			// only falls back to fallbackSHA — a no-op when it's "" — after
			// that).
			mainGit := NewGitOperations(task.ProjectPath)
			worktreeBaseRef = mainGit.ResolveFixContinuationBaseRef(ctx, task.Branch, task.FixFromSHA)
			r.log.Info("Resolved autopilot-fix worktree base",
				slog.String("task_id", task.ID),
				slog.String("branch", task.Branch),
				slog.String("base_ref", worktreeBaseRef),
			)

			if worktreeBaseRef == "" {
				if task.FixFromSHA != "" {
					// GH-5348 (subtask 2): a recorded base SHA that resolves
					// to "" here means ResolveFixContinuationBaseRef could
					// neither find a live origin/<branch> nor fetch the
					// recorded commit (e.g. garbage-collected on the
					// remote) — task.FixFromSHA != "" is exactly the guard
					// that makes "" unambiguous. Falling through to
					// worktree creation would silently default the base to
					// origin/main, reproducing the pilot-console #275
					// incident this task exists to close. Fail loudly
					// instead: park the fix issue itself under
					// pilot-needs-human and stop — the original issue is
					// never touched by this path.
					return r.escalateUnfetchableFixSHA(ctx, task)
				}
				// GH-5351 (defect 4): no recorded SHA to begin with (the
				// pre-#5348 case) and the branch itself is also gone — there
				// is no exact commit to recover, so this degrades to the
				// worktree's normal default base (origin/main). Unlike the
				// FixFromSHA-set case above this isn't a silent data-loss
				// bug (there was never a recorded commit to lose), but it's
				// still a fix continuing as a fresh branch off main, so log
				// it loudly enough to notice.
				r.log.Warn("autopilot-fix: no recorded SHA and branch no longer exists on origin, falling back to default worktree base",
					slog.String("task_id", task.ID),
					slog.String("branch", task.Branch),
				)
			}
		}

		// GH-6233: a retry after a pre-PR hold continues the held branch. No PR
		// backs it (task.FromPR stays 0), so a miss here is not an error: the
		// worktree falls back to the default base like any fresh task.
		// GH-6281: with a continuation SHA exactly one of the two lines below is
		// logged before the worktree exists.
		if task.ContinueBranchSHA != "" && worktreeBaseRef == "" {
			worktreeBaseRef = NewGitOperations(task.ProjectPath).ResolveFixContinuationBaseRef(ctx, task.Branch, task.ContinueBranchSHA)
			if worktreeBaseRef == "" {
				r.log.Info("pre-PR hold continuation: held branch not resolvable on origin, starting from the default branch",
					slog.String("task_id", task.ID),
					slog.String("branch", task.Branch),
					slog.String("sha", task.ContinueBranchSHA),
				)
			} else {
				r.log.Info("Resolved pre-PR hold continuation worktree base",
					slog.String("task_id", task.ID),
					slog.String("branch", task.Branch),
					slog.String("base_ref", worktreeBaseRef),
				)
			}
		}

		// GH-6281: decide once, before any work, what the final push may do about
		// a task branch that already exists on origin.
		if worktreeBaseRef == "" {
			r.recordReplaceableBranchHead(ctx, task)
		}

		var worktreePath string
		var cleanup func()
		var err error

		// GH-1078: Use pool if available, otherwise fall back to direct creation
		//
		// task.BaseBranch (project default_branch / branch_from, else the repo's
		// default branch — resolved above) is what a worktree with no explicit
		// worktreeBaseRef is based on. Without it the manager assumed "main",
		// so a repo whose default branch is anything else failed every task
		// here with "couldn't find remote ref main".
		if runAsSettingsNow() != nil {
			// TASK-651 (4.2): an agent-owned clone under the workspace root
			// instead of a worktree of the daemon's repository.
			manager := NewWorktreeManager(task.ProjectPath)
			manager.SetBaseBranch(task.BaseBranch)
			worktreePath, cleanup, err = manager.createAgentWorkspace(ctx, task.ID, task.Branch, worktreeBaseRef)
		} else if r.worktreeManager != nil && r.worktreeManager.PoolSize() > 0 {
			r.log.Debug("Using worktree pool",
				slog.Int("pool_available", r.worktreeManager.PoolAvailable()),
			)
			r.worktreeManager.SetBaseBranch(task.BaseBranch)
			var result *WorktreeResult
			result, err = r.worktreeManager.Acquire(ctx, task.ID, task.Branch, worktreeBaseRef)
			if err == nil {
				worktreePath = result.Path
				cleanup = result.Cleanup
			}
		} else {
			manager := NewWorktreeManager(task.ProjectPath)
			manager.SetBaseBranch(task.BaseBranch)
			var result *WorktreeResult
			result, err = manager.CreateWorktreeWithBranch(ctx, task.ID, task.Branch, worktreeBaseRef)
			if err == nil {
				worktreePath = result.Path
				cleanup = result.Cleanup
			}
		}

		if err != nil {
			r.log.Error("Failed to create worktree",
				slog.String("task_id", task.ID),
				slog.Any("error", err),
			)
			return &ExecutionResult{
				TaskID:  task.ID,
				Success: false,
				Error:   fmt.Sprintf("failed to create worktree: %v", err),
			}, fmt.Errorf("worktree creation failed: %w", err)
		}
		cleanupWorktree = cleanup
		executionPath = worktreePath

		// Copy Navigator config to worktree (handles untracked .agent/ content)
		if err := EnsureNavigatorInWorktree(task.ProjectPath, worktreePath, task.BaseBranch); err != nil {
			cleanup()
			r.log.Error("Failed to copy Navigator to worktree",
				slog.String("task_id", task.ID),
				slog.Any("error", err),
			)
			return &ExecutionResult{
				TaskID:  task.ID,
				Success: false,
				Error:   fmt.Sprintf("failed to setup navigator in worktree: %v", err),
			}, fmt.Errorf("navigator worktree setup failed: %w", err)
		}

		r.log.Info("Using isolated worktree",
			slog.String("task_id", task.ID),
			slog.String("worktree", worktreePath),
		)
		r.reportProgress(task.ID, "Worktree", 2, "Worktree ready")
	}

	// GH-5399: set to true by holdPushedBranch when it could not push the
	// salvaged branch to the remote even after its own extended push budget
	// — in that case the worktree (and its local branch) hold the ONLY copy
	// of the salvaged commits, and cleanupWorktreeAndBranch's `git branch -D`
	// would destroy them. Declared here, before the cleanup defer below,
	// because Go resolves a defer closure's free variables by lexical
	// position at compile time: a variable declared later in this function's
	// source (e.g. the `result` returned near the bottom) cannot be read by
	// a defer written above it, even though the defer itself runs after that
	// later declaration executes. Threaded by pointer through
	// attemptBackendTimeoutSalvage/pushAndCreatePRAfterTimeout/holdPushedBranch.
	preserveWorktreeOnPushFailure := false

	// Ensure worktree cleanup on exit (handles panic, early return, success).
	// before_remove hook fires just before worktree teardown (TASK-305).
	var beforeRemoveHookFn func()
	if cleanupWorktree != nil {
		defer func() {
			// Runs after the commit and before the worktree goes away, for
			// every outcome: the task's Navigator learnings live only here.
			r.copyNavigatorBack(task.ID, executionPath, task.ProjectPath)
			if preserveWorktreeOnPushFailure {
				r.log.Warn("GH-5399: preserving worktree and local branch after a push failure during timeout salvage — branch is the durable copy, worktree is a head start for triage only until the next Pilot restart (GH-5408)",
					slog.String("task_id", task.ID),
					slog.String("worktree", executionPath),
					slog.String("branch", task.Branch),
				)
				return
			}
			if beforeRemoveHookFn != nil {
				beforeRemoveHookFn()
			}
			cleanupWorktree()
		}()
	}

	// GH-915: Run pre-flight checks to catch environmental issues early
	// Skip when using mock backends in tests (skipPreflightChecks flag)
	// GH-1002: Skip git_clean check when worktree isolation is enabled
	// LocalMode: skip git_clean — bench containers have pre-existing files that
	// create dirty git state after our install script commits.
	if !r.skipPreflightChecks {
		preflightOpts := PreflightOptions{
			SkipGitClean: task.LocalMode || (r.config != nil && r.config.EffectiveUseWorktree()),
			BackendType:  r.backendType(),
		}
		if err := r.runPreflight(ctx, task, executionPath, preflightOpts); err != nil {
			r.log.Warn("Pre-flight check failed",
				slog.String("task_id", task.ID),
				slog.Any("error", err),
			)
			return &ExecutionResult{
				TaskID:  task.ID,
				Success: false,
				Error:   fmt.Sprintf("pre-flight check failed: %v", err),
			}, fmt.Errorf("pre-flight check failed: %w", err)
		}
	}

	// GH-7285: a LocalMode task skips git_clean, so the changes of the user can
	// be in the directory. Read before the decomposition: a subtask has no
	// LocalMode and gets the answer from its parent.
	r.markKeepWorkspace(ctx, task, executionPath)

	// Auto-init Navigator if configured and missing
	// Use executionPath to check/init in worktree if worktree isolation is active
	// Skip for LocalMode — bench/sandbox tasks don't use Navigator (GH-2108)
	// GH-5732: a project with `navigator: false` gets no scaffold either, so the
	// prompt builder (which keys on .agent/ in the worktree) selects the plain
	// prompt. The lookup is keyed by task.ProjectPath: executionPath may be a
	// worktree that matches no registered project.
	if !task.LocalMode && r.config != nil && r.config.Navigator != nil && r.config.Navigator.AutoInit {
		if r.navigatorEnabledLookup != nil && !r.navigatorEnabledLookup(task.ProjectPath) {
			r.log.Debug("Navigator auto-init skipped: navigator disabled for project",
				slog.String("task_id", task.ID),
				slog.String("project_path", task.ProjectPath),
			)
		} else if err := r.maybeInitNavigator(ctx, executionPath, task.ProjectPath, task.BaseBranch); err != nil {
			r.log.Warn("Navigator auto-init failed", slog.Any("error", err))
			// Continue without Navigator - graceful degradation
		}
	}

	// GH-4677 (TASK-437 prevention item A): a decomposed parent's retry must
	// resume coordination, never re-derive epic mode from scratch and
	// re-implement its own scope. Consult the child ledger unconditionally,
	// BEFORE complexity detection or any planning call —
	// decomposedChildrenAllComplete (dispatcher.go, checked at pickup) only
	// short-circuits when EVERY child is terminal; a FAILED child falls
	// through to here, and nothing previously stopped a fresh
	// DetectComplexity/PlanEpic re-derivation from taking over and racing its
	// own still-alive child into a duplicate PR (the GH-4648/GH-4649
	// incident, TASK-437). Placing this ahead of DetectComplexity closes both
	// bypass branches below (planning-failure fallback, isSinglePackageScope
	// collapse) by making them structurally unreachable whenever children are
	// on record — a decomposed parent must be unable to produce code of its
	// own.
	if r.logStore != nil {
		hasNonTerminal, childIDs, ledgerErr := decomposedChildLedgerNonTerminal(r.logStore, task.ID, task.ProjectPath)
		if ledgerErr != nil {
			r.log.Warn("decomposed-parent child ledger check failed; proceeding with normal epic classification",
				slog.String("task_id", task.ID),
				slog.Any("error", ledgerErr),
			)
		} else if hasNonTerminal {
			return r.resumeDecomposedParent(ctx, task, executionPath, childIDs, start)
		}
	}

	// Detect complexity for routing decisions
	complexity := DetectComplexity(task)

	// GH-664: Skip epic mode if task has no-decompose label
	// GH-1687: Also skip if task title or description contains [no-plan] keyword
	// GH-3597: Also skip on standalone no-decompose prose
	// GH-5350: shared predicate — the in-process decomposer check below
	// (r.decomposer.Decompose) reuses the SAME hasNoDecompose value so a
	// no-decompose task never splits via either path.
	hasNoDecompose := TaskOptsOutOfDecomposition(task)

	// GH-1588: Diagnostic logging for epic detection
	r.log.Info("Epic detection check",
		slog.String("task_id", task.ID),
		slog.String("task_title", task.Title),
		slog.Any("labels", task.Labels),
		slog.Bool("has_no_decompose", hasNoDecompose),
		slog.Bool("is_epic", complexity.IsEpic()),
		slog.String("complexity", string(complexity)),
	)

	// GH-405: Epic tasks trigger planning mode instead of execution
	// GH-7292: not for a LocalMode task. This block creates sub-issues, branches
	// and pull requests on GitHub, and a local run has no git workflow; its
	// children would work in the directory of the user with no protection. The
	// task runs as one task in the directory.
	if complexity.IsEpic() && !hasNoDecompose && !task.LocalMode {
		r.log.Info("Epic task detected, running planning mode",
			slog.String("task_id", task.ID),
			slog.String("title", task.Title),
		)
		r.reportProgress(task.ID, "Planning", 10, "Running epic planning...")

		// GH-4536 (TASK-419): the epic block previously ran with no deadline
		// at all — Runner.Execute built its per-task watchdog context (below,
		// ~runner.go:2461) only AFTER this entire block, so an epic that
		// planned successfully and entered sub-issue execution never got a
		// bound and Execute() could block forever, leaving the parent
		// execution row stuck non-terminal (dispatcher.go:2122's
		// lifecycle.Persist is only reached once Execute returns). Bound the
		// epic block from its very first Claude call.
		//
		// Budget choice: a single shared deadline across N sequential
		// sub-issues would starve later sub-issues (planning eats into the
		// same budget the last sub-issue needs). So planning gets its own
		// bounded context here, and once the plan is known the multi-package
		// branch below derives a second, independent context sized off the
		// actual sub-issue count (see epicCtx below) — deriving it fresh from
		// the top-level ctx, not nested under planCtx, so planning's
		// cancellation can't shrink the execution phase's budget.
		planTimeout := r.modelRouter.GetTimeoutForComplexity(ComplexityComplex)
		planCtx, planCancel := context.WithTimeout(ctx, planTimeout)
		defer planCancel()

		planFn := r.planEpicFn
		if planFn == nil {
			planFn = r.PlanEpic
		}
		// GH-3938: mark the point Claude is actually invoked for this task —
		// epic planning is a real Claude Code call, and the epic-parent path
		// previously emitted nothing past spec_validated, leaving `pilot trace`
		// silent for the entire epic lifecycle.
		r.recordExecutionEvent(task.LogExecutionID(), memory.StageClaudeStarted, "epic planning invoked claude")
		plan, err := planFn(planCtx, task, executionPath)
		if err != nil {
			// GH-1687: Planning failure is non-fatal — fall through to direct execution
			r.log.Warn("Epic planning failed, falling back to direct execution",
				slog.String("task_id", task.ID),
				slog.Any("error", err),
			)
			r.reportProgress(task.ID, "Planning", 15, "Planning failed, falling back to direct execution...")
			// Fall through to normal execution below
		} else {
			r.reportProgress(task.ID, "Planning", 30, fmt.Sprintf("Epic planned: %d subtasks", len(plan.Subtasks)))

			// GH-1265: Detect single-package scope — if all subtasks target the same
			// directory/package, consolidate into a single task instead of creating
			// separate GitHub issues. Creating N sub-issues that all touch the same
			// package causes merge conflicts because each sub-issue branches from main
			// independently and redeclares shared types (e.g., the "pilot onboard" cascade).
			if isSinglePackageScope(plan.Subtasks, task.Description) {
				r.log.Info("Single-package scope detected, skipping epic decomposition — executing as single task",
					slog.String("task_id", task.ID),
					slog.Int("planned_subtasks", len(plan.Subtasks)),
				)
				// GH-4271: this path already logged (TASK-401/GH-1265) but never
				// wrote an execution_events row, so `pilot trace` on an
				// epic-classified task that collapsed to single-package scope
				// showed no evidence decomposition was even considered. Unify
				// with the regex-decomposer skip site below via the same stage.
				r.recordExecutionEvent(task.LogExecutionID(), memory.StageDecompositionSkipped,
					fmt.Sprintf("decomposition skipped: reason=single_package_scope complexity=epic planned_subtasks=%d", len(plan.Subtasks)))
				r.reportProgress(task.ID, "Planning", 35, "Single-package scope detected, running as single task...")

				// Enrich the task description with the planned steps so the executor
				// has the full implementation plan but executes it as one unit.
				task.Description = consolidateEpicPlan(task.Description, plan.Subtasks)

				// GH-4052: the planner already decided this is a single unit of
				// work — don't let the regex TaskDecomposer below re-explode it
				// into up to MaxSubtasks in-process subtasks, whether the match
				// comes from the original description's numbered lists or from
				// the "Planned Steps" section just injected above.
				hasNoDecompose = true

				// Fall through to normal execution below (past epic and decomposer blocks)
			} else {
				// Multi-package epic: safe to create separate GitHub issues

				// GH-4536 (TASK-419): size the execution-phase ceiling from the
				// actual planned sub-issue count now that it's known, rather
				// than reusing planCtx's single-task budget (which would
				// starve later sub-issues) or leaving this phase unbounded
				// (the original incident — see epic.go's reconcileChildOutcome
				// for the self-ownership half of this fix). Each planned
				// sub-issue gets a full complex-task budget. Derived fresh
				// from the top-level ctx (not nested under planCtx), so
				// planning's own — already-expired-by-now — deadline can't
				// shrink this one.
				perSubIssueTimeout := r.modelRouter.GetTimeoutForComplexity(ComplexityComplex)
				epicTimeout := perSubIssueTimeout * time.Duration(len(plan.Subtasks))
				if epicTimeout < perSubIssueTimeout {
					epicTimeout = perSubIssueTimeout // overflow/empty-plan guard
				}
				epicCtx, epicCancel := context.WithTimeout(ctx, epicTimeout)
				defer epicCancel()

				// GH-3513 wave 2 (#3538/#3553): refuse to create sub-issues from a
				// plan whose ParentTask diverges from the dispatched task — children
				// were observed claiming "parent: GH-201" while unrelated epics ran.
				// CreateSubIssues' only production caller is here, so this assertion
				// is equivalent to an entry guard with zero signature churn.
				if plan.ParentTask == nil || plan.ParentTask.ID != task.ID {
					planParent := "<nil>"
					if plan.ParentTask != nil {
						planParent = plan.ParentTask.ID
					}
					r.log.Error("epic plan parent mismatch — refusing sub-issue creation",
						slog.String("dispatched", task.ID),
						slog.String("plan_parent", planParent),
					)
					mismatchErr := fmt.Sprintf("epic plan parent %q does not match dispatched task %q — refusing sub-issue creation", planParent, task.ID)
					r.recordExecutionEvent(task.LogExecutionID(), memory.StageFailed, truncateForLog(mismatchErr, 200))
					return &ExecutionResult{
						TaskID:   task.ID,
						Success:  false,
						IsEpic:   true,
						EpicPlan: plan,
						Error:    mismatchErr,
						Duration: time.Since(start),
					}, nil
				}

				// GH-412: Create sub-issues from the plan
				r.reportProgress(task.ID, "Creating Issues", 40, "Creating GitHub sub-issues...")

				issues, err := r.CreateSubIssues(epicCtx, plan, executionPath)
				if err != nil {
					// GH-2883: Recover existing sub-issues instead of failing hard when they
					// were already created by a prior run (e.g., Pilot restarted mid-epic).
					if errors.Is(err, ErrSubIssuesAlreadyExist) {
						r.log.Info("Sub-issues already exist, attempting recovery",
							slog.String("task_id", task.ID),
							slog.String("parent_id", plan.ParentTask.ID),
						)
						recover := r.recoverSubIssuesFn
						if recover == nil {
							recover = recoverExistingSubIssues
						}
						recovered, recoverErr := recover(epicCtx, executionPath, plan.ParentTask.ID)
						if isDaemonCredentialError(recoverErr) {
							// The search never ran: not a coverage gap (GH-7329).
							failMsg := fmt.Sprintf("failed to recover sub-issues: %v", recoverErr)
							r.recordExecutionEvent(task.LogExecutionID(), memory.StageFailed, truncateForLog(failMsg, 200))
							return &ExecutionResult{
								TaskID:   task.ID,
								Success:  false,
								Error:    failMsg,
								Duration: time.Since(start),
								IsEpic:   true,
								EpicPlan: plan,
							}, nil
						}

						// GH-4300: a recovered set smaller than this run's plan means at
						// least one planned subtask never got an issue created at all (the
						// 2026-07-14 pilot-console#1 incident — a transient failure on
						// subtask 2's `gh issue create` left only subtask 1's issue behind;
						// a later recovery pass found that one issue already closed,
						// treated it as "the epic," and closed the parent with subtask 2
						// never dispatched). Gate BEFORE allChildrenDone: even when every
						// recovered issue is done, or when the open subset would execute
						// cleanly, finishing that partial set must never close the parent
						// as if the plan were fully covered.
						plannedNow := creatableSubtasks(plan.Subtasks, plan.ParentTask.ID, nil)
						if len(recovered) < len(plannedNow) {
							// GH-4406: a raw shortfall isn't necessarily a coverage gap —
							// reconcile plan-vs-existing before declining. Adopts recovered
							// children that match a planned subtask by title and creates
							// issues only for the ones genuinely missing; only a real
							// conflict (nothing recovered matches the plan) or a failed
							// creation attempt falls through to the decline below.
							reconciled, reconcileErr := r.reconcilePartialSubIssueRecovery(epicCtx, plan, plannedNow, recovered, executionPath)
							cause := err
							if reconcileErr != nil {
								cause = reconcileErr
							}
							if len(reconciled) < len(plannedNow) {
								gapPlan := &EpicPlan{ParentTask: plan.ParentTask, Subtasks: plannedNow, TotalEffort: plan.TotalEffort, PlanOutput: plan.PlanOutput}
								gapErr := r.handleSubIssueCoverageGap(epicCtx, gapPlan, reconciled, executionPath, cause)
								r.reportProgress(task.ID, "Needs Clarification", 100, gapErr.Error())
								// GH-4561: decompose-abort sweep — reconciled already holds
								// the partial batch of real sub-issues created before this
								// coverage gap aborted the rest of decomposition; any of
								// those already picked up and running elsewhere would
								// otherwise be orphaned by this parent's terminal "declined".
								r.sweepStalledEpicChildren(task.ID, task.ProjectPath, createdIssueTaskIDs(reconciled), gapErr.Error())
								r.ForgetBorrowedBranch(task.ID) // GH-5927
								return epicCoverageGapDeclinedResult(task.ID, plan, gapErr, start), nil
							}
							recovered = reconciled
						}

						if allChildrenDone(recovered) {
							r.log.Info("All recovered sub-issues are done, treating epic as complete",
								slog.String("task_id", task.ID),
								slog.Int("recovered_count", len(recovered)),
							)
							r.reportProgress(task.ID, "Complete", 100, "All sub-issues already completed")
							recoveredSummary := formatDecomposedChildrenSummary(recovered)
							r.recordExecutionEvent(task.LogExecutionID(), memory.StageDecomposed, recoveredSummary)
							r.recordExecutionEvent(task.LogExecutionID(), memory.StageCompleted, recoveredSummary)
							return &ExecutionResult{
								TaskID:    task.ID,
								Success:   true,
								Output:    fmt.Sprintf("Epic already completed: %s", recoveredSummary),
								Duration:  time.Since(start),
								IsEpic:    true,
								EpicPlan:  plan,
								ModelName: r.fallbackModelName(),
							}, nil
						}
						// Filter to open children only and continue execution.
						var open []CreatedIssue
						for _, iss := range recovered {
							if strings.ToLower(iss.State) == "open" {
								open = append(open, iss)
							}
						}
						r.log.Info("Executing recovered open sub-issues",
							slog.String("task_id", task.ID),
							slog.Int("open_count", len(open)),
						)
						issues = open
					} else {
						// GH-4300: CreateSubIssues has already labeled the parent
						// pilot-needs-clarification, posted a comment naming the
						// uncreated subtasks, and recorded the planned/created ledger
						// event before returning this sentinel — surface it as
						// "declined" (parent stays open) instead of stamping a
						// generic pilot-failed StageFailed event on top.
						var gapErr *SubIssueCoverageGapError
						if errors.As(err, &gapErr) {
							r.reportProgress(task.ID, "Needs Clarification", 100, gapErr.Error())
							// GH-4561: decompose-abort sweep — issues already holds the
							// partial batch of real sub-issues CreateSubIssues created
							// before this coverage gap aborted the rest of decomposition.
							r.sweepStalledEpicChildren(task.ID, task.ProjectPath, createdIssueTaskIDs(issues), gapErr.Error())
							r.ForgetBorrowedBranch(task.ID) // GH-5927
							return epicCoverageGapDeclinedResult(task.ID, plan, gapErr, start), nil
						}
						createErr := fmt.Sprintf("failed to create sub-issues: %v", err)
						r.recordExecutionEvent(task.LogExecutionID(), memory.StageFailed, truncateForLog(createErr, 200))
						return &ExecutionResult{
							TaskID:   task.ID,
							Success:  false,
							Error:    createErr,
							Duration: time.Since(start),
							IsEpic:   true,
							EpicPlan: plan,
						}, nil
					}
				}

				r.reportProgress(task.ID, "Executing", 50, fmt.Sprintf("Executing %d sub-issues sequentially...", len(issues)))

				// GH-412: Execute sub-issues sequentially
				// GH-2177: Pass task.ProjectPath as repoPath so sub-issues branch from
				// the real repo, not the parent's worktree path.
				// GH-3779: also collect each child's terminal state so the PR-finalize
				// guard below can tell a genuine no-op epic (all children no-op'd) from
				// one whose deliverables shipped entirely via child sub-issue PRs.
				// GH-3938: childMetrics carries the real tokens/files/cost every child
				// actually burned, rolled up onto the epic-parent's own result below.
				childStates, childMetrics, err := r.executeSubIssuesTracked(epicCtx, task, issues, executionPath, task.ProjectPath)
				if held, ok := epicHeldResult(task, err, plan, start); ok {
					return held, nil
				}
				if err != nil {
					execErr := fmt.Sprintf("sub-issue execution failed: %v", err)
					r.recordExecutionEvent(task.LogExecutionID(), memory.StageFailed, truncateForLog(execErr, 200))
					return &ExecutionResult{
						TaskID:   task.ID,
						Success:  false,
						Error:    execErr,
						Duration: time.Since(start),
						IsEpic:   true,
						EpicPlan: plan,
					}, nil
				}

				// GH-539: Epic sub-executions may have created commits on the branch.
				// Push branch and create PR to propagate deliverables.
				// GH-2428: Set ModelName so the saved row distinguishes "epic
				// orchestrator (no backend call)" from "telemetry-missing".
				epicResult := &ExecutionResult{
					TaskID:    task.ID,
					Success:   true,
					Output:    fmt.Sprintf("Epic completed: %s", formatDecomposedChildrenSummary(issues)),
					Duration:  time.Since(start),
					IsEpic:    true,
					EpicPlan:  plan,
					ModelName: r.fallbackModelName(),
				}
				// GH-3938: roll up the children's real Claude usage onto the parent's
				// own executions row — previously left at zero even after a long
				// sequential run, since only pass/fail strings were tracked per child.
				if childMetrics != nil {
					epicResult.TokensInput = childMetrics.TokensInput
					epicResult.TokensOutput = childMetrics.TokensOutput
					epicResult.TokensTotal = childMetrics.TokensTotal
					epicResult.CacheCreationInputTokens = childMetrics.CacheCreationInputTokens
					epicResult.CacheReadInputTokens = childMetrics.CacheReadInputTokens
					epicResult.ResearchTokens = childMetrics.ResearchTokens
					epicResult.FilesChanged = childMetrics.FilesChanged
					epicResult.LinesAdded = childMetrics.LinesAdded
					epicResult.LinesRemoved = childMetrics.LinesRemoved
					epicResult.EstimatedCostUSD = childMetrics.EstimatedCostUSD
					if childMetrics.ModelName != "" {
						epicResult.ModelName = childMetrics.ModelName
					}
				}

				if task.CreatePR && task.Branch != "" {
					// TASK-359 Layer 1: route epic finalization through the same error
					// contract as the direct path (executeWithOptions ~runner.go:3336).
					// A failed push or PR-create now sets epicResult.Success=false
					// instead of warn-and-continue, so a stranded epic is never recorded
					// as a "completed" row with an empty PR (Shape A). A pre-create
					// merged-work check avoids opening a duplicate PR (Shape C).
					r.finalizeEpicBranchPR(epicCtx, task, newGitOperationsForWorkspace(executionPath, task.ProjectPath), epicResult, childStates)
				} else {
					r.reportProgress(task.ID, "Complete", 100, "Epic completed successfully")
				}
				// GH-3938 / GH-3224 ghost-SHA guard shape: a bare Success=true is not
				// proof of work. If this epic run shipped zero tokens, zero file
				// changes, and no commit/PR anywhere — not even via finalizeEpicBranchPR
				// — reclassify it as no_op instead of silently persisting a "completed"
				// row that hides the fact nothing happened.
				classifyZeroDeliveryEpicCompletion(epicResult)
				r.recordEpicTerminalEvent(task.LogExecutionID(), epicResult)
				return epicResult, nil
			}
		} // else: plan succeeded
	}

	// Check for task decomposition (GH-218)
	// Decomposition happens before timeout setup because subtasks have their own timeouts
	// GH-4052: also gated on hasNoDecompose, which the single-package epic-consolidation
	// branch above sets — Decompose()'s internal label re-check no-ops today when labels
	// are dropped (#4050), so the call site must not rely on it alone.
	if r.decomposer != nil {
		if hasNoDecompose {
			// GH-5350: explicit, unconditional trace. Decompose()'s internal
			// label check (SkipReasonNoDecomposeLabel) only surfaces via
			// ReportableSkip below, and ReportableSkip only fires when the
			// task's complexity tier would otherwise have triggered
			// decomposition — a labelled task below that bar previously
			// skipped silently. Log it here, unconditionally, the same way
			// the epic path's "Epic detection check" above always logs
			// has_no_decompose regardless of complexity.
			r.log.Info("decomposition skipped: no-decompose label",
				slog.String("task_id", task.ID),
			)
		} else {
			result := r.decomposer.Decompose(task)
			if result.Decomposed && len(result.Subtasks) > 1 {
				r.log.Info("Task decomposed",
					slog.String("task_id", task.ID),
					slog.Int("subtask_count", len(result.Subtasks)),
					slog.String("reason", result.Reason),
				)
				keepSubtasksOffGitHub(task, result.Subtasks)
				// GH-7294: no session ran yet, and the parent opens the pull request.
				task.continuesFixPR = r.fixContinuesPR(ctx, task, newGitOperationsForWorkspace(executionPath, task.ProjectPath))
				return r.executeDecomposedTask(ctx, task, result.Subtasks, executionPath)
			}
			// GH-4271: an epic-classified (or otherwise at/above min_complexity)
			// task that does NOT enter decomposition previously left zero trace —
			// a canary run gated on min_description_words was indistinguishable
			// from the TASK-401 defect class without hand-querying
			// execution_events. Surface it as both a structured log line and an
			// execution event so `pilot trace` shows why.
			if r.decomposer.ReportableSkip(result) {
				detail := r.decomposer.SkipLogDetail(result)
				r.log.Info(detail,
					slog.String("task_id", task.ID),
					slog.String("skip_reason", string(result.SkipReason)),
					slog.String("complexity", result.Complexity.String()),
				)
				r.recordExecutionEvent(task.LogExecutionID(), memory.StageDecompositionSkipped, detail)
			}
		}
	}

	// Apply timeout based on task complexity.
	// LocalMode: override to complex timeout (60m minimum) since bench tasks
	// can't be reliably classified from short descriptions alone. A "trivial"
	// classification giving 15m timeout caused filter-js-from-html to fail.
	timeout := r.modelRouter.SelectTimeout(task)
	if task.LocalMode {
		complexTimeout := r.modelRouter.GetTimeoutForComplexity(ComplexityComplex)
		if timeout < complexTimeout {
			timeout = complexTimeout
		}
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	log := r.log.With(
		slog.String("task_id", task.ID),
		slog.String("backend", r.backend.Name()),
		slog.String("complexity", complexity.String()),
		slog.Duration("timeout", timeout),
	)

	selectedModel := r.resolveSelectedModel(task)
	if selectedModel != "" {
		log = log.With(slog.String("routed_model", selectedModel))
	}

	// Select effort if routing is enabled
	selectedEffort := r.modelRouter.SelectEffort(task)
	if selectedEffort != "" {
		log = log.With(slog.String("routed_effort", selectedEffort))
	}

	log.Info("Starting task execution",
		slog.String("project", task.ProjectPath),
		slog.String("branch", task.Branch),
		slog.Bool("create_pr", task.CreatePR),
	)

	// Emit task started event
	r.emitAlertEvent(AlertEvent{
		Type:      AlertEventTypeTaskStarted,
		TaskID:    task.ID,
		TaskTitle: task.Title,
		Project:   task.ProjectPath,
		Timestamp: time.Now(),
	})

	// Dispatch webhook for task started
	r.dispatchWebhook(ctx, webhooks.EventTaskStarted, webhooks.TaskStartedData{
		TaskID:      task.ID,
		Title:       task.Title,
		Description: task.Description,
		Project:     task.ProjectPath,
		Source:      "pilot",
	})

	// Initialize git operations in execution path (worktree or original)
	git := newGitOperationsForWorkspace(executionPath, task.ProjectPath)

	// Create branch if specified (skip for direct commit mode and worktree mode)
	// When using worktree, CreateWorktreeWithBranch already created the branch
	useWorktree := r.config != nil && r.config.EffectiveUseWorktree() && task.Branch != "" && !task.DirectCommit
	if task.Branch != "" && !task.DirectCommit && !useWorktree {
		r.reportProgress(task.ID, "Branching", 3, "Fetching base branch...")

		// GH-2290: Honor task.BaseBranch (sourced from project.default_branch / branch_from) so
		// `main → dev → feature` workflows branch off dev rather than the repo's configured default.
		baseBranch := task.BaseBranch
		if baseBranch == "" {
			var branchErr error
			baseBranch, branchErr = git.GetDefaultBranch(ctx)
			if branchErr != nil || baseBranch == "" {
				baseBranch = "main"
			}
		}

		// GH-4594: cut the task branch directly from a freshly fetched
		// origin/<baseBranch> (falling back to the local ref only when origin
		// isn't reachable) instead of checking out the local base branch and
		// `git pull`-merging it. Pull failure was silently swallowed, so a
		// fetch hiccup on the shared daemon clone left the branch cut from
		// stale local HEAD — and even the old stale-branch recreate path
		// (GH-912) branched off that same stale ambient HEAD instead of the
		// ref it had just checked freshness against. EnsureBranchFromOrigin
		// still preserves an existing, non-stale branch's commits (e.g.
		// legitimate work already committed by an earlier attempt on this
		// clone) rather than resetting it unconditionally.
		// GH-836: Hard fail if we can't create the branch - continuing from the wrong branch causes corrupted PRs.
		baseRef, created, err := git.EnsureBranchFromOrigin(ctx, task.Branch, baseBranch)
		if err != nil {
			return nil, fmt.Errorf("branch creation failed, aborting execution: %w", err)
		}
		if created {
			r.reportProgress(task.ID, "Branching", 8, fmt.Sprintf("Created branch %s from %s", task.Branch, baseRef))
			r.saveLogEntry(task.LogExecutionID(), "info", "Branch created: "+task.Branch)
		} else {
			r.reportProgress(task.ID, "Branching", 8, fmt.Sprintf("Switched to existing branch %s", task.Branch))
		}
	}

	// GH-4594: capture the pre-attempt commit SHA now — before Claude's first
	// invocation touches the tree — so a later quality-gate retry can hard-reset
	// the direct-mode clone back to this exact point instead of stacking its
	// edits on top of a previous (rejected) attempt's leftovers. Worktree mode
	// already gets an isolated, freshly-created copy per execution, so no reset
	// baseline is needed there (preAttemptSHA stays empty and the retry loop's
	// reset is a no-op).
	// GH-7285: it stays empty for a task with keepWorkspace too. The directory
	// had changes of the user before the run, and a reset (git reset --hard, git
	// clean -fd) cannot tell them from those of the run, so neither the deferred
	// function below nor the retry loop resets that directory.
	var preAttemptSHA string
	if !useWorktree && !task.keepWorkspace {
		if sha, shaErr := git.GetCurrentCommitSHA(ctx); shaErr == nil {
			preAttemptSHA = sha
		} else {
			log.Warn("Failed to capture pre-attempt commit SHA", slog.Any("error", shaErr))
		}
	}

	// GH-7294: read at the same point, before a session can rebase the branch.
	task.continuesFixPR = r.fixContinuesPR(ctx, task, git)

	// GH-4594: on a terminal failure (no more quality-gate retries left, or
	// any other failure path below), discard any uncommitted dirt the failed
	// attempt left behind in the direct-mode clone so the *next* dispatch on
	// this same project's shared (non-worktree) clone doesn't wedge on the
	// git_clean preflight check. Deliberately resets to "HEAD" — not
	// preAttemptSHA — so it only discards uncommitted changes and never
	// rewinds commits: both the quality-gate retry loop's kept last-attempt
	// commit and GH-4517's auto-preserved WIP commit are legitimate committed
	// work a human may need to review, and must survive this cleanup. Only
	// genuinely leftover, never-committed dirt (partial fixes, scratch files
	// Claude wrote before erroring out, etc.) gets discarded here. Worktree
	// mode doesn't need this: preAttemptSHA stays empty there and the whole
	// worktree is discarded by cleanupWorktree regardless of outcome. Uses a
	// fresh context (not ctx, which is frequently already Done() here — this
	// cleanup runs precisely when the attempt failed via timeout) with its
	// own short deadline so the cleanup isn't skipped for the most common
	// failure cause.
	defer func() {
		if useWorktree || preAttemptSHA == "" {
			return
		}
		if outResult != nil && outResult.Success {
			return
		}
		resetCtx, resetCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer resetCancel()
		if resetErr := git.ResetHardToCommit(resetCtx, "HEAD"); resetErr != nil {
			log.Warn("Failed to discard uncommitted dirt after failed execution",
				slog.String("task_id", task.ID),
				slog.Any("error", resetErr),
			)
		} else {
			log.Info("Discarded uncommitted dirt after failed direct-mode execution",
				slog.String("task_id", task.ID),
			)
		}
	}()

	// GH-994: Create task documentation if Navigator is present
	agentPath := filepath.Join(executionPath, ".agent")
	if _, err := os.Stat(agentPath); err == nil {
		if err := CreateTaskDoc(agentPath, task); err != nil {
			log.Warn("Failed to create task doc", slog.Any("error", err))
		}
	}

	// Run parallel research phase for medium/complex tasks (GH-217)
	var researchResult *ResearchResult
	if r.parallelRunner != nil && complexity.ShouldRunResearch() {
		r.reportProgress(task.ID, "Research", 10, "Running parallel research...")
		r.saveLogEntry(task.LogExecutionID(), "info", "Exploring codebase...")
		var researchErr error
		researchResult, researchErr = r.parallelRunner.ExecuteResearchPhase(ctx, task)
		if researchErr != nil {
			log.Warn("Research phase failed, continuing without research context",
				slog.String("task_id", task.ID),
				slog.Any("error", researchErr),
			)
		} else if researchResult != nil && len(researchResult.Findings) > 0 {
			log.Info("Research phase completed",
				slog.String("task_id", task.ID),
				slog.Int("findings", len(researchResult.Findings)),
				slog.Duration("duration", researchResult.Duration),
				slog.Int64("tokens", researchResult.TotalTokens),
			)
		}
		// GH-4129: persist research-phase cost to the execution_events ledger —
		// previously only slog.Info, so per-execution research spend wasn't queryable.
		r.recordResearchPhaseEvent(task.LogExecutionID(), researchResult)
	}

	// Load per-repo workflow override (.pilot/workflow.yaml) — TASK-304.
	// Applied before prompt construction so overrides are visible immediately.
	var workflowMaxTurns int
	repoWorkflow, wfErr := loadRepoWorkflow(ctx, executionPath)
	if wfErr != nil {
		log.Warn("Failed to load .pilot/workflow.yaml, using defaults",
			slog.String("task_id", task.ID),
			slog.Any("error", wfErr),
		)
	} else if repoWorkflow != nil {
		log.Info("Loaded .pilot/workflow.yaml",
			slog.String("task_id", task.ID),
			slog.Int("max_turns", repoWorkflow.Agent.MaxTurns),
			slog.String("reasoning_effort", repoWorkflow.Agent.ReasoningEffort),
		)
		if repoWorkflow.Agent.ReasoningEffort != "" {
			selectedEffort = repoWorkflow.Agent.ReasoningEffort
		}
		workflowMaxTurns = repoWorkflow.Agent.MaxTurns
	}

	// TASK-305: fire after_create and wire before_remove now that the workflow is loaded.
	if repoWorkflow != nil {
		runWorkflowHook(ctx, "after_create", repoWorkflow.Hooks.AfterCreate, executionPath, task.ID, log)
		if len(repoWorkflow.Hooks.BeforeRemove) > 0 {
			scripts := repoWorkflow.Hooks.BeforeRemove
			taskID := task.ID
			beforeRemoveHookFn = func() {
				runWorkflowHook(context.Background(), "before_remove", scripts, executionPath, taskID, log)
			}
		}
	}

	// Build the prompt
	prompt := r.BuildPromptContext(ctx, task, executionPath)

	// Append per-repo workflow prompt appendix if present (TASK-304).
	if repoWorkflow != nil && repoWorkflow.PromptAppendix != "" {
		prompt += "\n\n## Project Workflow\n\n" + repoWorkflow.PromptAppendix
	}

	// Append research context if available (GH-217)
	if researchResult != nil && len(researchResult.Findings) > 0 {
		prompt = r.appendResearchContext(prompt, researchResult)
	}

	// State for tracking progress
	state := &progressState{phase: "Starting", budgetCancel: cancel}

	// Initialize recorder if recording is enabled
	var recorder *replay.Recorder
	if r.enableRecording {
		var recErr error
		recorder, recErr = replay.NewRecorder(task.ID, task.ProjectPath, r.getRecordingsPath())
		if recErr != nil {
			log.Warn("Failed to create recorder, continuing without recording", slog.Any("error", recErr))
		} else {
			recorder.SetBranch(task.Branch)
			log.Debug("Recording enabled", slog.String("recording_id", recorder.GetRecordingID()))
		}
	}

	// Report start
	backendName := r.backend.Name()
	r.reportProgress(task.ID, "Starting", 0, fmt.Sprintf("Initializing %s...", backendName))

	// TASK-651: with run_as_user set the settings file is written as the
	// agent user (agent_files.go) and a failed write stops the run with one
	// Error line: the session would run without the hooks and with the
	// co-author trailer on, or with the stale hook entries of the workspace.
	runAsSet := runAsSettingsNow() != nil
	stopOnSettingsWrite := func(path string, err error) (*ExecutionResult, error) {
		log.Error("Claude settings write failed with run_as_user set: the run stops",
			slog.String("task_id", task.ID),
			slog.String("path", path),
			slog.Any("error", err),
		)
		return &ExecutionResult{
			TaskID:  task.ID,
			Success: false,
			Error:   fmt.Sprintf("claude settings write failed: %v", err),
		}, fmt.Errorf("claude settings write failed: %w", err)
	}

	// Clean stale pilot hooks unconditionally — even when hooks.enabled is false.
	// Prevents dead entries from accumulating after OS reboots clear temp dirs (GH-1749).
	// Clean project root first (always), then worktree path if different (GH-1884).
	projectSettingsPath := filepath.Join(task.ProjectPath, ".claude", "settings.json")
	if cleanErr := CleanStalePilotHooks(projectSettingsPath); cleanErr != nil {
		log.Warn("Failed to clean stale pilot hooks in project root", slog.Any("error", cleanErr))
	}
	if executionPath != task.ProjectPath {
		worktreeSettingsPath := filepath.Join(executionPath, ".claude", "settings.json")
		if cleanErr := CleanStalePilotHooks(worktreeSettingsPath); cleanErr != nil && runAsSet {
			// TASK-651: with the option set this is the agent workspace.
			return stopOnSettingsWrite(worktreeSettingsPath, cleanErr)
		} else if cleanErr != nil {
			log.Warn("Failed to clean stale pilot hooks in worktree", slog.Any("error", cleanErr))
		}
	}

	// GH-6668: the settings file before the daemon writes its entries into it,
	// the state the amend of the lint fix compares with
	// (git.hookSettingsLeftChanged below).
	hookSettingsFile := filepath.Join(executionPath, filepath.FromSlash(hookSettingsRelPath))
	hookSettingsBefore, hookSettingsBeforeErr := agentReadFile(ctx, hookSettingsFile)

	// Setup Claude Code hooks if enabled (GH-1266)
	var hookRestoreFunc func() error
	if r.config != nil && r.config.Hooks != nil && r.config.Hooks.Enabled {
		log.Debug("Setting up Claude Code hooks", slog.String("task_id", task.ID))

		// Create temporary directory for hook scripts
		scriptDir, err := os.MkdirTemp("", "pilot-hooks-")
		if err != nil {
			log.Error("Failed to create hooks script directory", slog.Any("error", err))
		} else {
			// Write embedded scripts
			if err := WriteEmbeddedScripts(scriptDir); err != nil {
				log.Error("Failed to write embedded hook scripts", slog.Any("error", err))
				// TASK-357 (A4b): MkdirTemp already created scriptDir; this branch
				// sets no hookRestoreFunc, so without cleanup the temp dir leaks for
				// the process lifetime. Remove it now before falling through.
				if rmErr := os.RemoveAll(scriptDir); rmErr != nil {
					log.Warn("Failed to clean up hook scripts after write failure", slog.Any("error", rmErr))
				}
			} else {
				// Generate Claude settings
				hookSettings := GenerateClaudeSettings(r.config.Hooks, scriptDir)

				// Merge with existing settings.json (worktree-safe path)
				settingsPath := filepath.Join(executionPath, ".claude", "settings.json")
				restoreFunc, preExisted, mergeErr := MergeWithExisting(settingsPath, hookSettings)
				if mergeErr != nil && runAsSet {
					if rmErr := os.RemoveAll(scriptDir); rmErr != nil {
						log.Warn("Failed to clean up hook scripts after merge error", slog.Any("error", rmErr))
					}
					return stopOnSettingsWrite(settingsPath, mergeErr)
				}
				if mergeErr != nil {
					log.Error("Failed to setup Claude hooks", slog.Any("error", mergeErr))
					// Clean up script directory
					if rmErr := os.RemoveAll(scriptDir); rmErr != nil {
						log.Warn("Failed to clean up hook scripts after merge error", slog.Any("error", rmErr))
					}
				} else {
					// GH-5460: RestoreHookSettings reverts settingsPath to its
					// pre-merge state (byte-identical restore, or removal when
					// Pilot created the file this run) instead of the old
					// CleanStalePilotHooks-then-RemoveAll(scriptDir) order, which
					// left a dangling pilot-bash-guard entry behind every task in
					// root-mode execution (no worktree to discard it).
					hookRestoreFunc = hookSettingsRestore(log, settingsPath, runAsSet, func() error {
						return RestoreHookSettings(settingsPath, scriptDir, restoreFunc, preExisted)
					})
					log.Debug("Claude Code hooks configured",
						slog.String("settings_path", settingsPath),
						slog.String("script_dir", scriptDir))
				}
			}
		}
	}

	// GH-5719: includeCoAuthoredBy=false must not depend on the hooks setup —
	// hooks.enabled=false, or a failure above, would otherwise leave the
	// default Claude co-author trailer on. Merge just that key and restore the
	// settings file byte-for-byte afterwards.
	if hookRestoreFunc == nil {
		coAuthorSettingsPath := filepath.Join(executionPath, ".claude", "settings.json")
		coRestore, coPreExisted, coErr := MergeWithExisting(coAuthorSettingsPath, coAuthorSettings())
		if coErr != nil && runAsSet {
			return stopOnSettingsWrite(coAuthorSettingsPath, coErr)
		}
		if coErr != nil {
			log.Warn("Failed to disable co-author trailer in Claude settings", slog.Any("error", coErr))
		} else {
			hookRestoreFunc = coAuthorSettingsRestore(log, coAuthorSettingsPath, runAsSet, coRestore, coPreExisted)
		}
	}

	// runSettingsRestore runs hookRestoreFunc at most once: with run_as_user
	// set the paths that reach the push run it before the push
	// (restoreSettingsBeforePush, GH-6661), and the defer then does nothing.
	settingsRestoreDone := false
	runSettingsRestore := func() error {
		if hookRestoreFunc == nil || settingsRestoreDone {
			return nil
		}
		settingsRestoreDone = true
		return hookRestoreFunc()
	}
	// restoreSettingsBeforePush is the restore of the settings file before a
	// push with run_as_user set: a failure fails the run before the branch
	// leaves the workspace (failRunOnSettingsRestore). With the option empty
	// it does nothing and the defer restores as before.
	restoreSettingsBeforePush := func() error {
		if !runAsSet {
			return nil
		}
		return runSettingsRestore()
	}
	// GH-6668: the amend of the lint fix stages every change; it takes the
	// settings file out of the index again while the restore has not run or
	// did not bring the file back to its state before the run (GH-6676).
	git.hookSettingsLeftChanged = func() bool {
		if hookRestoreFunc == nil {
			return false
		}
		if !settingsRestoreDone {
			return true
		}
		now, err := agentReadFile(context.Background(), hookSettingsFile)
		if os.IsNotExist(err) && os.IsNotExist(hookSettingsBeforeErr) {
			return false
		}
		return err != nil || hookSettingsBeforeErr != nil || !bytes.Equal(now, hookSettingsBefore)
	}

	// Ensure cleanup happens regardless of execution outcome
	// TASK-651: with run_as_user set a failed restore fails the run, or adds
	// a warning when the run already opened a PR (failRunOnSettingsRestore);
	// with it empty the error was logged inside.
	defer func() {
		if err := runSettingsRestore(); err != nil {
			outResult, outErr = failRunOnSettingsRestore(log, task.ID, outResult, outErr, err)
		}
	}()

	// GH-1599: Log implementation phase
	r.saveLogEntry(task.LogExecutionID(), "info", "Implementing changes...")

	// TASK-308: Stall detection — track last event time and spawn a watchdog.
	// GH-4357: also track in-flight background tasks (e.g. a backgrounded
	// Bash command) so the watchdog doesn't kill a session that's legitimately
	// silent while waiting on one.
	var (
		lastEventAt             atomic.Int64
		stallDetectedFlag       atomic.Bool
		inFlightBackgroundTasks atomic.Int64
		stallDone               = make(chan struct{})
	)
	lastEventAt.Store(time.Now().UnixNano())
	// GH-4501/GH-4691/GH-4715: high-effort/complex-lane turns can still
	// produce several minutes of silent stdout even with
	// --include-partial-messages (e.g. an extended non-tool reasoning
	// stretch with no content_block_delta at all), so both the stall
	// watchdog's soft-stall timeout and the backend's hard-heartbeat kill
	// need a raised floor for those lanes. policy resolves both from the
	// same effort/complexity signal exactly once here, and is passed
	// through on every backend.Execute call in this function (initial +
	// retries) so the two mechanisms can never drift apart. An explicit
	// stall_timeout_ms config value higher than the floor still wins.
	policy := ResolveLivenessPolicy(r.effectiveStallTimeout(), selectedEffort, complexity)
	stallTimeout := policy.StallTimeout
	var stallExecutionCtx context.Context
	var stallCancel context.CancelFunc
	if policy.StallTimeout > 0 {
		stallExecutionCtx, stallCancel = context.WithCancel(ctx)
		go r.runStallWatchdog(task.ID, &lastEventAt, &stallDetectedFlag, &inFlightBackgroundTasks, policy, stallDone, stallCancel)
	} else {
		stallExecutionCtx = ctx
		stallCancel = func() {}
	}

	// Execute via backend with watchdog (GH-882)
	// Watchdog kills subprocess after 2x timeout as a safety net for processes
	// that ignore context cancellation.
	// TASK-305: before_run hook fires just before agent execution.
	if repoWorkflow != nil {
		runWorkflowHook(ctx, "before_run", repoWorkflow.Hooks.BeforeRun, executionPath, task.ID, log)
	}

	// GH-7254: before the first session, so that a file it moves below .agent is
	// told from a private file of the clone that Pilot copied there.
	if commitsRetryEdits(task, git) {
		if err := git.recordUntrackedAgentState(ctx); err != nil {
			log.Warn("The commit of a quality-gate retry will hold no move into .agent or .claude",
				slog.String("task_id", task.ID),
				slog.Any("error", err),
			)
		}
	}

	// GH-4129: mirror the epic path's :1919 pattern — record the milestone
	// right before the real Claude invocation so the direct path's
	// execution_events timeline no longer goes silent after spec_validated.
	r.recordExecutionEvent(task.LogExecutionID(), memory.StageClaudeStarted, "direct execution invoked claude")
	r.recordExecutionEvent(task.LogExecutionID(), memory.StageImplementationStarted, "direct path handing off to claude for implementation")

	watchdogTimeout := 2 * timeout
	allowedTools, mcpConfigPath := r.executionToolOptions()
	backendResult, err := r.backendExecute(stallExecutionCtx, task, executionPath, ExecuteOptions{
		Prompt:            prompt,
		TaskID:            task.ID,
		Verbose:           task.Verbose,
		Model:             selectedModel,
		Effort:            selectedEffort,
		MaxTurns:          workflowMaxTurns, // TASK-304: per-repo .pilot/workflow.yaml override
		FromPR:            task.FromPR,      // GH-1267: session resumption from PR context
		WatchdogTimeout:   watchdogTimeout,
		LivenessPolicy:    policy, // GH-4691/GH-4715
		AllowedTools:      allowedTools,
		MCPConfigPath:     mcpConfigPath,
		SourceRepo:        task.SourceRepo,                  // GH-4671: gh-guard task identity
		SourceIssueID:     task.SourceIssueID,               // GH-4671
		Branch:            task.Branch,                      // GH-4671
		HeartbeatCallback: r.heartbeatTimeoutCallback(task), // GH-5498
		WatchdogCallback: func(pid int, watchdogDuration time.Duration) {
			log.Warn("Watchdog killed subprocess",
				slog.Int("pid", pid),
				slog.Duration("watchdog_timeout", watchdogDuration),
				slog.Duration("configured_timeout", timeout),
			)
			r.reportProgress(task.ID, "Watchdog Kill", 100, fmt.Sprintf("Process killed by watchdog after %v (2x timeout)", watchdogDuration))

			// Emit watchdog kill alert
			r.emitAlertEvent(AlertEvent{
				Type:      AlertEventTypeWatchdogKill,
				TaskID:    task.ID,
				TaskTitle: task.Title,
				Project:   task.ProjectPath,
				Error:     fmt.Sprintf("subprocess killed by watchdog after %v", watchdogDuration),
				Metadata: map[string]string{
					"pid":                fmt.Sprintf("%d", pid),
					"watchdog_timeout":   watchdogDuration.String(),
					"configured_timeout": timeout.String(),
					"complexity":         complexity.String(),
				},
				Timestamp: time.Now(),
			})
		},
		EventHandler: func(event BackendEvent) {
			// TASK-308: touch the last-event timestamp so the stall watchdog resets.
			lastEventAt.Store(time.Now().UnixNano())

			// GH-4357: track in-flight background tasks so the stall watchdog
			// suspends its idle clock while one is running.
			switch event.Type {
			case EventTypeTaskStarted:
				inFlightBackgroundTasks.Add(1)
			case EventTypeTaskNotification:
				if inFlightBackgroundTasks.Load() > 0 {
					inFlightBackgroundTasks.Add(-1)
				}
			}

			// Record the event
			if recorder != nil {
				if recErr := recordBackendEvent(recorder, event); recErr != nil {
					log.Warn("Failed to record event", slog.Any("error", recErr))
				}
			}

			// Process event for progress tracking
			r.processBackendEvent(task.ID, event, state)
		},
	})
	r.ingestGhGuardDenials(task, backendResult) // GH-4671

	// Stop stall watchdog and release stall context resources.
	close(stallDone)
	stallCancel()

	// TASK-305: after_run hook fires as soon as the agent finishes (success or error).
	if repoWorkflow != nil {
		runWorkflowHook(ctx, "after_run", repoWorkflow.Hooks.AfterRun, executionPath, task.ID, log)
	}

	// Transfer stallDetected flag to progressState for post-Execute checks.
	if stallDetectedFlag.Load() {
		state.stallDetected = true
	}

	duration := time.Since(start)

	// Build execution result
	result := &ExecutionResult{
		TaskID:          task.ID,
		Duration:        duration,
		EffortLevel:     selectedEffort,
		ComplexityLevel: complexity.String(),
	}

	if err != nil {
		result.Success = false

		// GH-539: Check if this was a per-task budget limit breach
		if state.budgetExceeded {
			result.Outcome = "budget_exceeded" // TASK-358: not a code failure
			result.Error = fmt.Sprintf("per-task budget limit exceeded: %s", state.budgetReason)
			result.TokensInput = state.tokensInput
			result.TokensOutput = state.tokensOutput
			result.TokensTotal = state.tokensInput + state.tokensOutput
			result.CacheCreationInputTokens = state.cacheCreationInputTokens
			result.CacheCreation1hInputTokens = state.cacheCreation1hTokens
			result.CacheReadInputTokens = state.cacheReadInputTokens
			result.ReportedCostUSD = state.reportedCostUSD
			result.ModelName = state.modelName
			if result.ModelName == "" {
				result.ModelName = r.fallbackModelName()
			}
			result.EstimatedCostUSD = estimateCostWithCacheTTL(result.TokensInput, result.TokensOutput, result.CacheCreationInputTokens, result.CacheCreation1hInputTokens, result.CacheReadInputTokens, result.ModelName)
			log.Warn("Task cancelled due to per-task budget limit",
				slog.String("task_id", task.ID),
				slog.String("reason", state.budgetReason),
				slog.Int64("input_tokens", state.tokensInput),
				slog.Int64("output_tokens", state.tokensOutput),
				slog.Duration("duration", duration),
			)
			r.reportProgress(task.ID, "Budget Exceeded", 100, result.Error)

			// Emit budget exceeded alert event
			r.emitAlertEvent(AlertEvent{
				Type:      AlertEventTypeTaskFailed,
				TaskID:    task.ID,
				TaskTitle: task.Title,
				Project:   task.ProjectPath,
				Error:     result.Error,
				Metadata: map[string]string{
					"reason":        "budget_exceeded",
					"input_tokens":  fmt.Sprintf("%d", state.tokensInput),
					"output_tokens": fmt.Sprintf("%d", state.tokensOutput),
				},
				Timestamp: time.Now(),
			})

			if recorder != nil {
				recorder.SetModel(state.modelName)
				recorder.SetNavigator(state.hasNavigator)
				if finErr := recorder.Finish("budget_exceeded"); finErr != nil {
					log.Warn("Failed to finish recording", slog.Any("error", finErr))
				}
			}
			return result, nil
		}

		// TASK-308: Check if this was a stall (no event activity for stall_timeout).
		if state.stallDetected {
			result.Outcome = "stalled" // TASK-358: incomplete run, not a code failure
			result.Error = fmt.Sprintf("session stalled: no agent event for >%v", stallTimeout)
			result.TokensInput = state.tokensInput
			result.TokensOutput = state.tokensOutput
			result.TokensTotal = state.tokensInput + state.tokensOutput
			result.CacheCreationInputTokens = state.cacheCreationInputTokens
			result.CacheCreation1hInputTokens = state.cacheCreation1hTokens
			result.CacheReadInputTokens = state.cacheReadInputTokens
			result.ReportedCostUSD = state.reportedCostUSD
			result.ModelName = state.modelName
			if result.ModelName == "" {
				result.ModelName = r.fallbackModelName()
			}
			result.EstimatedCostUSD = estimateCostWithCacheTTL(result.TokensInput, result.TokensOutput, result.CacheCreationInputTokens, result.CacheCreation1hInputTokens, result.CacheReadInputTokens, result.ModelName)
			log.Warn("Task stalled: no agent event activity",
				slog.String("task_id", task.ID),
				slog.Duration("stall_timeout", stallTimeout),
				slog.Duration("duration", duration),
			)
			r.reportProgress(task.ID, "Stalled", 100, result.Error)
			// GH-3846: record stall detection to the execution-events audit trail.
			r.recordExecutionEvent(task.LogExecutionID(), memory.StageStalled, result.Error)
			if r.monitor != nil {
				r.monitor.Stall(task.ID, result.Error)
			}
			r.emitAlertEvent(AlertEvent{
				Type:      AlertEventTypeTaskFailed,
				TaskID:    task.ID,
				TaskTitle: task.Title,
				Project:   task.ProjectPath,
				Error:     result.Error,
				Metadata: map[string]string{
					"reason":        "stalled",
					"stall_timeout": stallTimeout.String(),
					"duration_ms":   fmt.Sprintf("%d", duration.Milliseconds()),
				},
				Timestamp: time.Now(),
			})
			if r.metricsRecorder != nil && !task.IsCanary {
				r.metricsRecorder.RecordExecution(result.ModelName, "stalled")
			}
			if recorder != nil {
				recorder.SetModel(state.modelName)
				recorder.SetNavigator(state.hasNavigator)
				if finErr := recorder.Finish("stalled"); finErr != nil {
					log.Warn("Failed to finish recording", slog.Any("error", finErr))
				}
			}
			return result, nil
		}

		// GH-5409: a spec-guard decline that arrives while this task is
		// still executing calls CancelDeclined (see its doc), which cancels
		// this ctx via the same execCancel path Cancel(taskID) uses
		// (GH-5400) and stashes the decline reason for pickup here. Without
		// this check, that cancellation fell straight into the generic
		// ctx.Err()==context.Canceled handling below (part of the GH-917
		// classified-error path), which has no decline concept and defaults
		// to "failed" — stacking pilot-failed on top of
		// pilot-needs-clarification. CancelDeclined callers only reach here
		// when no PR exists yet for the task (Controller.HasActivePRForTask
		// gates that) — once a PR exists the work is real and is never
		// canceled, only completed with the clarification label cleared on
		// merge (handleMerging).
		if declinedReason, declined := r.takeDeclinedCancelReason(task.ID); declined {
			r.finishDeclined(task, result, backendResult, recorder, state, log, declinedReason)
			return result, nil
		}

		// Check if this was a timeout
		timedOut := ctx.Err() == context.DeadlineExceeded
		if timedOut {
			result.Error = fmt.Sprintf("task timed out after %v", timeout)
			log.Error("Task timed out",
				slog.String("task_id", task.ID),
				slog.String("complexity", complexity.String()),
				slog.Duration("timeout", timeout),
				slog.Duration("duration", duration),
			)
			r.reportProgress(task.ID, "Timeout", 100, result.Error)

			// Emit task timeout event with complexity metadata
			r.emitAlertEvent(AlertEvent{
				Type:      AlertEventTypeTaskTimeout,
				TaskID:    task.ID,
				TaskTitle: task.Title,
				Project:   task.ProjectPath,
				Error:     result.Error,
				Metadata: map[string]string{
					"complexity":  complexity.String(),
					"timeout":     timeout.String(),
					"duration_ms": fmt.Sprintf("%d", duration.Milliseconds()),
				},
				Timestamp: time.Now(),
			})

			// Dispatch webhook for task timeout
			r.dispatchWebhook(ctx, webhooks.EventTaskTimeout, webhooks.TaskTimeoutData{
				TaskID:     task.ID,
				Title:      task.Title,
				Project:    task.ProjectPath,
				Duration:   duration,
				Timeout:    timeout,
				Complexity: complexity.String(),
				Phase:      state.phase,
			})
		} else {
			// GH-917: Check for classified Claude Code error types
			alertType := AlertEventTypeTaskFailed
			errorCategory := "unknown"
			var suppressAlert bool  // GH-5879: usage_limit_pause replaces the rate_limit alert
			var stderrOutput string // GH-917-5: Always capture stderr for logging

			// GH-4395: some backends return a nil *BackendResult alongside a
			// non-nil error (e.g. failure before any subprocess output could
			// be captured), so guard the stdout-tail lookup rather than
			// assuming backendResult is always populated on failure.
			var stdoutTailForLog string
			if backendResult != nil {
				stdoutTailForLog = backendResult.StdoutTail
			}

			if beErr, ok := err.(BackendError); ok {
				result.Error = beErr.Error()
				stderrOutput = beErr.ErrorStderr() // Capture stderr from classified error

				// Map error type to alert event type and category
				switch beErr.ErrorType() {
				case "rate_limit":
					alertType = AlertEventTypeRateLimit
					errorCategory = "rate_limit"
					suppressAlert = r.usageLimitPauseEnabled()
					log.Warn("Backend hit rate limit",
						slog.String("task_id", task.ID),
						slog.String("stderr", beErr.ErrorStderr()),
						slog.Duration("duration", duration),
					)
					r.reportProgress(task.ID, "Rate Limited", 100, "Backend hit rate limit - retry later")

				case "invalid_config":
					alertType = AlertEventTypeConfigError
					errorCategory = "invalid_config"
					log.Error("Invalid backend configuration",
						slog.String("task_id", task.ID),
						slog.String("message", beErr.ErrorMessage()),
						slog.String("stderr", beErr.ErrorStderr()),
					)
					r.reportProgress(task.ID, "Config Error", 100, beErr.ErrorMessage())

				case "api_error":
					alertType = AlertEventTypeAPIError
					errorCategory = "api_error"
					log.Error("Backend API error",
						slog.String("task_id", task.ID),
						slog.String("message", beErr.ErrorMessage()),
						slog.String("stderr", beErr.ErrorStderr()),
					)
					r.reportProgress(task.ID, "API Error", 100, beErr.ErrorMessage())

				case "oom_killed":
					// GH-2332: distinct alert so operators can spot memory-pressure
					// patterns instead of burying OOM kills in the generic "unknown" bucket.
					alertType = AlertEventTypeOOMKilled
					errorCategory = "oom_killed"
					log.Error("Backend OOM-killed",
						slog.String("task_id", task.ID),
						slog.String("message", beErr.ErrorMessage()),
						slog.String("stderr", beErr.ErrorStderr()),
						slog.Duration("duration", duration),
					)
					r.reportProgress(task.ID, "OOM Killed", 100, beErr.ErrorMessage())

				case "refusal":
					// GH-5232: the model explicitly declined to continue
					// (stop_reason "refusal") — a deliberate policy decision,
					// not infrastructure. Distinct category so this never
					// gets buried in the generic "unknown" bucket that made
					// the original incident undiagnosable; retrying cannot
					// help, so smart-retry's default case (no entry for
					// "refusal") already declines to retry.
					errorCategory = "refusal"
					log.Warn("Backend model refused the task",
						slog.String("task_id", task.ID),
						slog.String("message", beErr.ErrorMessage()),
					)
					r.reportProgress(task.ID, "Refused", 100, beErr.ErrorMessage())

				default:
					// GH-917-5: Log stderr for process errors and unknown errors too
					// GH-4395: also log the raw stdout tail — for the
					// "unknown: exit status 1" signature this log line's
					// stderr field is empty, and the tail is the only
					// diagnostic evidence short of re-running the task.
					log.Error("Backend execution failed",
						slog.String("error", result.Error),
						slog.String("error_type", beErr.ErrorType()),
						slog.String("stderr", beErr.ErrorStderr()),
						slog.String("stdout_tail", truncate(stdoutTailForLog, 500)),
						slog.Duration("duration", duration),
					)
					r.reportProgress(task.ID, "Failed", 100, result.Error)
				}
			} else {
				result.Error = err.Error()
				// GH-917-5: Log even when error is not a classified backend error
				// GH-4395: include the stdout tail here too — an unclassified
				// error still carries whatever raw output the backend produced.
				log.Error("Backend execution failed",
					slog.String("error", result.Error),
					slog.String("error_type", "unclassified"),
					slog.String("stdout_tail", truncate(stdoutTailForLog, 500)),
					slog.Duration("duration", duration),
				)
				r.reportProgress(task.ID, "Failed", 100, result.Error)
			}

			// GH-920: Check for smart retry before emitting alerts
			// Note: state.smartRetryAttempt tracks retry attempts for this error path
			if r.retrier != nil {
				decision := r.retrier.Evaluate(err, state.smartRetryAttempt, timeout)
				if decision.ShouldRetry {
					// GH-1030: Record correction for drift detection
					if r.driftDetector != nil {
						r.driftDetector.RecordCorrection("retry_triggered", fmt.Sprintf("Error: %s, Retry attempt: %d", err.Error(), state.smartRetryAttempt+1))
					}
					state.smartRetryAttempt++
					r.recordRetryAttemptEvent(task.LogExecutionID(), "smart_retry", state.smartRetryAttempt)
					log.Info("Smart retry triggered",
						slog.String("task_id", task.ID),
						slog.String("error_category", errorCategory),
						slog.Int("attempt", state.smartRetryAttempt),
						slog.Duration("backoff", decision.BackoffDuration),
					)
					r.reportProgress(task.ID, "Retrying", 50, fmt.Sprintf("Waiting %v before retry (attempt %d)...", decision.BackoffDuration, state.smartRetryAttempt))

					// Sleep for backoff duration
					if sleepErr := r.retrier.Sleep(ctx, decision.BackoffDuration); sleepErr != nil {
						log.Warn("Retry sleep interrupted", slog.Any("error", sleepErr))
						// Fall through to emit alerts
					} else {
						// Re-execute with potentially extended timeout
						retryTimeout := timeout
						if decision.ExtendedTimeout > 0 {
							retryTimeout = decision.ExtendedTimeout
						}
						// GH-6021: WithoutCancel keeps the billing credential on ctx; a
						// bare Background would drop it and the CLI would bill the
						// subscription in api_key mode.
						retryCtx, retryCancel := context.WithTimeout(context.WithoutCancel(ctx), retryTimeout)

						r.reportProgress(task.ID, "Re-executing", 55, fmt.Sprintf("Retry attempt %d with %v timeout...", state.smartRetryAttempt, retryTimeout))

						smartAllowed, smartMCP := r.executionToolOptions()
						retryResult, retryErr := r.backendExecute(retryCtx, task, executionPath, ExecuteOptions{
							Prompt:            prompt,
							TaskID:            task.ID,
							Verbose:           task.Verbose,
							Model:             selectedModel,
							Effort:            selectedEffort,
							WatchdogTimeout:   2 * retryTimeout,
							LivenessPolicy:    policy, // GH-4691/GH-4715
							AllowedTools:      smartAllowed,
							MCPConfigPath:     smartMCP,
							SourceRepo:        task.SourceRepo,                  // GH-4671: gh-guard task identity
							SourceIssueID:     task.SourceIssueID,               // GH-4671
							Branch:            task.Branch,                      // GH-4671
							HeartbeatCallback: r.heartbeatTimeoutCallback(task), // GH-5498
							EventHandler: func(event BackendEvent) {
								if recorder != nil {
									_ = recordBackendEvent(recorder, event)
								}
								r.processBackendEvent(task.ID, event, state)
							},
						})
						retryCancel()
						r.ingestGhGuardDenials(task, retryResult) // GH-4671

						if retryErr == nil && retryResult != nil && retryResult.Success {
							// Retry succeeded! Update backendResult and continue
							log.Info("Smart retry succeeded",
								slog.String("task_id", task.ID),
								slog.Int("attempt", state.smartRetryAttempt),
							)
							r.reportProgress(task.ID, "Retry Success", 90, "Retry completed successfully")

							// Update results from retry
							backendResult = retryResult
							err = nil
							goto retrySucceeded
						}
						// Retry failed, continue to emit alerts
						log.Warn("Smart retry failed",
							slog.String("task_id", task.ID),
							slog.Int("attempt", state.smartRetryAttempt),
							slog.Any("error", retryErr),
						)
					}
				}
			}

			// GH-1716: If execution was killed and decompose_on_kill is enabled,
			// attempt decomposition as last resort before failing.
			if r.retrier != nil && r.retrier.config.DecomposeOnKill && r.decomposer != nil {
				if beErr, ok := err.(BackendError); ok && beErr.ErrorType() == "timeout" {
					log.Info("Execution killed, attempting decomposition fallback",
						slog.String("task_id", task.ID))

					decompResult := r.decomposer.DecomposeForRetry(ctx, task)
					if decompResult.Decomposed && len(decompResult.Subtasks) > 1 {
						log.Info("Decomposition fallback succeeded",
							slog.String("task_id", task.ID),
							slog.Int("subtask_count", len(decompResult.Subtasks)))
						keepSubtasksOffGitHub(task, decompResult.Subtasks)
						return r.executeDecomposedTask(ctx, task, decompResult.Subtasks, executionPath)
					}
				}
			}

			// GH-917-5: Include stderr in alert metadata for debugging
			metadata := map[string]string{
				"error_category": errorCategory,
			}
			if stderrOutput != "" {
				metadata["stderr"] = stderrOutput
			}

			// Emit alert event with error category metadata. GH-5879: when the
			// usage-limit pause is enabled the dispatcher's usage_limit_pause
			// alert is the one notification for a rate_limit failure.
			if !suppressAlert {
				r.emitAlertEvent(AlertEvent{
					Type:      alertType,
					TaskID:    task.ID,
					TaskTitle: task.Title,
					Project:   task.ProjectPath,
					Error:     result.Error,
					Metadata:  metadata,
					Timestamp: time.Now(),
				})
			}

			// Dispatch webhook for task failed (non-timeout)
			r.dispatchWebhook(ctx, webhooks.EventTaskFailed, webhooks.TaskFailedData{
				TaskID:   task.ID,
				Title:    task.Title,
				Project:  task.ProjectPath,
				Duration: duration,
				Error:    result.Error,
				Phase:    state.phase,
			})
		}

		// GH-5346: a backend call that ended because the task ctx hit its
		// deadline does not mean Claude Code did no useful work — the
		// deadline can fire after real commits already landed in the
		// worktree. Attempt to salvage those commits (push+PR, or
		// push+pilot-needs-human) before falling through to the "task
		// failed" return below, which pre-GH-5346 discarded them
		// unconditionally. Only reachable via the timedOut branch above —
		// ordinary classified backend failures (rate limit, API error,
		// refusal, ...) always fall through here exactly as before.
		if timedOut {
			if err := restoreSettingsBeforePush(); err != nil {
				return failRunOnSettingsRestore(log, task.ID, result, nil, err)
			}
		}
		if timedOut && r.attemptBackendTimeoutSalvage(ctx, task, git, result, executionPath, log, recorder, &preserveWorktreeOnPushFailure) {
			return result, nil
		}

		// GH-1599: Log task failed milestone
		r.saveLogEntry(task.LogExecutionID(), "error", "Task failed: "+result.Error)

		// GH-2328: persist stderr + final assistant message + error type so
		// "unknown: exit status 1" is actually diagnosable. Without this,
		// failures look identical regardless of whether Claude refused, hit a
		// rate limit, was OOM-killed, or crashed silently.
		r.persistBackendDiagnostics(task.LogExecutionID(), backendResult)

		// Finish recording with failed status
		if recorder != nil {
			recorder.SetModel(state.modelName)
			recorder.SetNavigator(state.hasNavigator)
			if finErr := recorder.Finish("failed"); finErr != nil {
				log.Warn("Failed to finish recording", slog.Any("error", finErr))
			}
		}
		return result, nil
	}

retrySucceeded:
	// Copy backend result to execution result
	result.Success = backendResult.Success
	result.Output = backendResult.Output
	result.Error = backendResult.Error
	result.TokensInput = backendResult.TokensInput
	result.TokensOutput = backendResult.TokensOutput
	result.TokensTotal = backendResult.TokensInput + backendResult.TokensOutput
	result.ModelName = backendResult.Model
	// GH-3028: propagate RSS telemetry from backend to execution result.
	result.PeakRSSMB = backendResult.PeakRSSMB
	result.FinalRSSMB = backendResult.FinalRSSMB

	// Track research phase tokens (GH-217)
	if researchResult != nil {
		result.ResearchTokens = researchResult.TotalTokens
		result.TokensTotal += researchResult.TotalTokens
	}

	// Extract commit SHA from state (parsed from Claude Code output)
	if len(state.commitSHAs) > 0 {
		result.CommitSHA = state.commitSHAs[len(state.commitSHAs)-1] // Use last commit
		// GH-3846: record the commit milestone to the execution-events audit trail.
		r.recordExecutionEvent(task.LogExecutionID(), memory.StageCommit, "commit created: "+result.CommitSHA)
	}

	// GH-3569/GH-3570 incident (TASK-320/TASK-355 root cause): harvest the SHA
	// from git in the worktree BEFORE asking an LLM. The structured-output
	// summary used to run first and, lacking cmd.Dir, executed `git log` in the
	// daemon's CWD — reporting the daemon repo's HEAD as "the commit". When that
	// HEAD was an ancestor of origin/main the ghost guard below discarded the
	// worker's real commit as a no-op; when the daemon CWD was a different repo
	// entirely, the foreign SHA failed the ancestor check open and was recorded
	// as a wrong-repo "completed" SHA. Git in the worktree is deterministic and
	// authoritative; the LLM summary is a last resort only.
	if result.CommitSHA == "" && task.Branch != "" && result.Success {
		baseBranch := task.BaseBranch
		if baseBranch == "" {
			baseBranch, _ = git.GetDefaultBranch(ctx)
			if baseBranch == "" {
				baseBranch = "main"
			}
		}
		if commitCount, countErr := git.CountNewCommits(ctx, baseBranch); countErr == nil && commitCount > 0 {
			if sha, shaErr := git.GetCurrentCommitSHA(ctx); shaErr == nil && sha != "" {
				log.Info("CommitSHA recovered via git (output parsing missed it)",
					slog.String("task_id", task.ID),
					slog.String("sha", sha[:min(7, len(sha))]),
					slog.Int("new_commits", commitCount),
				)
				result.CommitSHA = sha
			}
		}
	}

	// Post-execution summary via structured output (GH-1264) — last resort when
	// both stream parsing and the worktree git harvest came up empty. Pinned to
	// executionPath so its git commands run in the worktree, never the daemon CWD.
	if result.CommitSHA == "" && result.Success && r.config != nil && r.config.ClaudeCode != nil && r.config.ClaudeCode.UseStructuredOutput {
		if summary, summaryErr := r.getPostExecutionSummary(ctx, executionPath); summaryErr == nil {
			if summary.CommitSHA != "" {
				result.CommitSHA = summary.CommitSHA
				log.Info("CommitSHA extracted via post-execution summary",
					slog.String("task_id", task.ID),
					slog.String("sha", summary.CommitSHA[:min(7, len(summary.CommitSHA))]),
					slog.String("branch", summary.BranchName),
				)
			}
		} else {
			log.Debug("post-execution summary failed",
				slog.String("task_id", task.ID),
				slog.Any("error", summaryErr),
			)
		}
	}

	// GH-3126: Ghost-SHA guard — reject SHAs that are already on the base branch.
	// Skipped for LocalMode tasks (read-only intents have no commit expectation — GH-3642).
	// GH-4517: also auto-preserves any uncommitted worktree changes it finds
	// before the caller's deferred worktree cleanup can delete them.
	//
	// GH-5709: when that preserved commit is the backend's finished work (a
	// successful result event, quality gates configured, no decline
	// evidence), it is adopted as the deliverable and the normal gate → push →
	// PR flow runs on it; red gates re-fail it with the auto-preserved marker.
	var adoption *preservedAdoption
	if r.applyGhostSHAGuardWithPreserve(ctx, task, result, executionPath, log) {
		adoption = r.adoptGhostPreserved(task, result, backendResult, state, executionPath, log)
	}
	// GH-5718: every begun adoption is finished exactly once. The gate section
	// has several early returns (gate checker error, deadline hold, pre-retry
	// reset failure, retry backend failure) that leave adoption != nil without
	// reaching the red/green finishAdoption sites; without this, those exits
	// lose the auto-preserved marker (so IsPermanentFailure is false and the
	// dispatcher re-picks) and never log the INFO line. Declared here, before
	// the later "before no-commit retry" adoption, so the closure sees both.
	// Deferred ⇒ it runs after holdPushedBranch has rewritten result.Error.
	defer func() {
		if adoption == nil || adoption.finished || result == nil {
			return
		}
		gateResult := "passed"
		if !result.Success {
			gateResult = "failed"
			if !strings.Contains(result.Error, autoPreservedFailureMarker) {
				result.Error = adoption.failureText(result.Error)
			}
		}
		r.finishAdoption(task, adoption, gateResult, log)
	}()

	// GH-4670: post-run GitHub side-effect audit — detective backstop for the
	// GH-4649 incident class. Runs regardless of result.Success (a session
	// that failed its actual task could still have mutated a sibling issue)
	// as long as a searcher is wired and the task is GitHub-sourced; no-ops
	// and makes zero GitHub calls otherwise.
	r.auditGithubSideEffects(ctx, task, start)

	// Fill in additional metrics from state
	result.FilesChanged = state.filesWrite
	// Decision: diff-derived counts are filled at this seam (not at PR
	// creation) because every path reaches it — DirectCommit, LocalMode and
	// the PR early-returns included — after CommitSHA and the ghost-SHA guard
	// are settled.
	fillDiffMetrics(ctx, task, git, result, log)
	result.CacheCreationInputTokens = state.cacheCreationInputTokens
	result.CacheCreation1hInputTokens = state.cacheCreation1hTokens
	result.CacheReadInputTokens = state.cacheReadInputTokens
	result.ReportedCostUSD = state.reportedCostUSD // GH-5676
	if result.ModelName == "" {
		result.ModelName = state.modelName
	}
	if result.ModelName == "" {
		log.Warn("Telemetry produced no model name; recording config-derived guess",
			slog.String("task_id", task.ID),
		)
		// GH-2428: derive from config (DefaultModel/OpenCode.Model/backend type)
		// instead of hardcoding "claude-opus-4-6". The hardcoded value was stale
		// (Claude Code reports 4-7) and silently labelled OpenCode/GLM runs as
		// Claude Opus, biasing model-outcome metrics.
		result.ModelName = r.fallbackModelName()
	}
	// Estimate cost based on token usage (including research tokens) with cache-aware pricing (GH-2164)
	result.EstimatedCostUSD = estimateCostWithCacheTTL(result.TokensInput+result.ResearchTokens, result.TokensOutput, result.CacheCreationInputTokens, result.CacheCreation1hInputTokens, result.CacheReadInputTokens, result.ModelName)

	// Emit Prometheus counters for token usage, cost, and execution outcome
	// (GH-2855). Skipped for canary executions (GH-4240) — they're still
	// fully persisted/event-logged, just excluded from live metrics.
	if r.metricsRecorder != nil && !task.IsCanary {
		model := result.ModelName
		r.metricsRecorder.RecordTokens(model, "input", result.TokensInput+result.ResearchTokens)
		r.metricsRecorder.RecordTokens(model, "output", result.TokensOutput)
		if result.CacheCreationInputTokens > 0 {
			r.metricsRecorder.RecordTokens(model, "cache_creation", result.CacheCreationInputTokens)
		}
		if result.CacheReadInputTokens > 0 {
			r.metricsRecorder.RecordTokens(model, "cache_read", result.CacheReadInputTokens)
		}
		r.metricsRecorder.RecordCost(model, KeySourceFromEnv(), task.billingMode, result.EstimatedCostUSD)
		outcomeLabel := "success"
		if !result.Success {
			outcomeLabel = "failed"
		}
		r.metricsRecorder.RecordExecution(model, outcomeLabel)
	}

	// GH-4964: a ghost-SHA rejection with a genuinely clean worktree (the
	// EXACT ghostSHACleanNoCommitError string — preserveDirtyWorktreeAsWIP
	// already ran inside applyGhostSHAGuardWithPreserve above and found
	// nothing to preserve, so reaching this string is structural proof the
	// tree is clean) is the earliest point a decline can safely be inferred.
	// Only an explicit DECLINED:<reason> marker or a no_op+reason exit
	// signal counts as evidence — the bare mandatory exit signal alone never
	// does, since it's emitted on every run the model believes finished,
	// including the GH-916 "claimed success, never committed" failure class.
	if result.Error == ghostSHACleanNoCommitError {
		refusal := ""
		if backendResult != nil {
			refusal = strings.TrimSpace(backendResult.LastAssistantText)
		}
		if declinedReason, ok := parseDeclinedReason(refusal); ok {
			r.finishDeclined(task, result, backendResult, recorder, state, log, declinedReason)
			return result, nil
		}
		if state.exitSignalNoOp && state.exitSignalReason != "" {
			r.finishDeclined(task, result, backendResult, recorder, state, log, state.exitSignalReason)
			return result, nil
		}
	}

	// GH-5891: the context the post-PR tail (recordLearning below) runs on. The
	// success branch swaps in the finalize window once PR creation has run; every
	// other path keeps the task ctx.
	tailCtx := ctx
	if !result.Success {
		log.Error("Task execution failed",
			slog.String("error", result.Error),
			slog.Duration("duration", duration),
		)
		r.reportProgress(task.ID, "Failed", 100, result.Error)
		r.saveLogEntry(task.LogExecutionID(), "error", "Task failed: "+result.Error)

		// GH-2328: persist stderr + final assistant message + error type.
		r.persistBackendDiagnostics(task.LogExecutionID(), backendResult)

		// Emit task failed event
		r.emitAlertEvent(AlertEvent{
			Type:      AlertEventTypeTaskFailed,
			TaskID:    task.ID,
			TaskTitle: task.Title,
			Project:   task.ProjectPath,
			Error:     result.Error,
			Timestamp: time.Now(),
		})

		// Dispatch webhook for task failed
		r.dispatchWebhook(ctx, webhooks.EventTaskFailed, webhooks.TaskFailedData{
			TaskID:   task.ID,
			Title:    task.Title,
			Project:  task.ProjectPath,
			Duration: duration,
			Error:    result.Error,
			Phase:    state.phase,
		})

		// Finish recording with failed status
		if recorder != nil {
			recorder.SetModel(result.ModelName)
			recorder.SetNavigator(state.hasNavigator)
			if finErr := recorder.Finish("failed"); finErr != nil {
				log.Warn("Failed to finish recording", slog.Any("error", finErr))
			}
		}
	} else {
		result.Success = true

		// Log execution metrics for observability (GH-54 speed optimization)
		metrics := NewExecutionMetrics(
			task.ID,
			complexity,
			result.ModelName,
			duration,
			state,
			timeout,
			false, // not timed out
		)
		log.Info("Task completed",
			slog.String("task_id", metrics.TaskID),
			slog.String("complexity", metrics.Complexity.String()),
			slog.String("model", metrics.Model),
			slog.Duration("duration", metrics.Duration),
			slog.Bool("navigator_skipped", metrics.NavigatorSkipped),
			slog.Int64("tokens_in", metrics.TokensIn),
			slog.Int64("tokens_out", metrics.TokensOut),
			slog.Float64("cost_usd", metrics.EstimatedCostUSD),
			slog.Int("files_read", metrics.FilesRead),
			slog.Int("files_written", metrics.FilesWritten),
		)
		r.reportProgress(task.ID, "Completed", 90, "Execution completed")

		// No-commit detection and retry (GH-916)
		// ~10% of failures are "No commits between main and pilot/GH-XXX"
		// Claude runs successfully but makes no actual changes, then PR creation fails.
		//
		// GH-4566: both commit counts below compare against origin/<base>, not
		// the (possibly stale) local <base> ref — see
		// CountNewCommitsAgainstOrigin's doc comment.
		if task.CreatePR && !task.DirectCommit && task.Branch != "" {
			baseBranch := task.BaseBranch
			if baseBranch == "" {
				baseBranch, _ = git.GetDefaultBranch(ctx)
				if baseBranch == "" {
					baseBranch = "main"
				}
			}

			commitCount, countErr := git.CountNewCommitsAgainstOrigin(ctx, baseBranch)
			if countErr == nil && commitCount == 0 && adoption == nil {
				// GH-5709: a dirty tree after a successful result is likely
				// finished work the session never got to commit (#5701).
				// Preserve it and, if allowed, let the normal gate → PR flow
				// verify it instead of failing as "needs manual review".
				if adoption = r.adoptPreservedWorktree(ctx, git, task, result, backendResult, state, executionPath, log, "before no-commit retry"); adoption != nil {
					commitCount, countErr = git.CountNewCommitsAgainstOrigin(ctx, baseBranch)
					fillDiffMetrics(ctx, task, git, result, log)
				}
			}
			if countErr != nil {
				// GH-5342 (subtask 4): logGitCtxErr downgrades to Debug when
				// ctx is already Done() — that's the designed fast-fail gate
				// (GH-5342-3), not a real git problem.
				logGitCtxErr(ctx, log, "Failed to count commits for no-commit check",
					slog.String("task_id", task.ID),
					slog.Any("error", countErr),
				)
			} else if commitCount == 0 {
				// GH-4964: confirm the worktree is genuinely clean BEFORE
				// even considering a decline or spending a retry — a dirty
				// tree always wins over any DECLINED marker or no_op+reason
				// signal, since real uncommitted diffs contradict any
				// no-op claim (the GH-916 class: model believes it
				// finished, emits the mandatory exit signal, but never ran
				// `git commit`).
				if r.preserveDirtyOrFail(ctx, git, task, result, backendResult, recorder, state, log, "before no-commit retry") {
					return result, nil
				}

				// Tree is clean — an explicit DECLINED marker or
				// no_op+reason exit signal is valid evidence to decline
				// without spending a retry. Everything whose only evidence
				// is the bare mandatory exit signal falls through to the
				// retry below, unchanged from today's behavior.
				refusal := ""
				if backendResult != nil {
					refusal = strings.TrimSpace(backendResult.LastAssistantText)
				}
				if declinedReason, ok := parseDeclinedReason(refusal); ok {
					r.finishDeclined(task, result, backendResult, recorder, state, log, declinedReason)
					return result, nil
				}
				if state.exitSignalNoOp && state.exitSignalReason != "" {
					r.finishDeclined(task, result, backendResult, recorder, state, log, state.exitSignalReason)
					return result, nil
				}

				log.Warn("Claude made no commits, retrying with explicit instruction",
					slog.String("task_id", task.ID),
					slog.String("branch", task.Branch),
				)
				r.reportProgress(task.ID, "Retry", 91, "No commits detected, retrying...")

				// Build retry prompt with explicit instruction.
				// GH-2777: Offer DECLINED:<reason> as an escape hatch so Claude can
				// signal that a task is genuinely unactionable rather than silently
				// producing no output. The DECLINED path avoids the pilot-failed label
				// and adds pilot-needs-clarification instead.
				retryPrompt := fmt.Sprintf(`## Retry: No Changes Detected

The previous execution completed but made no code changes.

**Original Task:** %s

%s

**You have two options:**

**Option A — Implement:** If this task is actionable, implement the required changes and create at least one git commit. Do NOT just analyze or plan — actually write and commit code.

**Option B — Decline:** If this task is genuinely unactionable (e.g. the requirements are ambiguous, the requested feature already exists, or it would require information you don't have), output exactly one line in this format and nothing else after it:

  DECLINED:<concise reason — one sentence>

Examples of valid DECLINED lines:
  DECLINED: The authentication module requested already exists in internal/auth/jwt.go.
  DECLINED: The issue asks to "improve performance" without specifying which endpoint or metric.
  DECLINED: This requires production database credentials that are not available in this environment.

Only use DECLINED if implementation is truly impossible or undefined. Do not decline due to difficulty alone.`, task.Title, task.Description)

				// Execute retry
				noopRetryAllowed, noopRetryMCP := r.executionToolOptions()
				retryResult, retryErr := r.backendExecute(ctx, task, executionPath, ExecuteOptions{
					Prompt:            retryPrompt,
					TaskID:            task.ID,
					Verbose:           task.Verbose,
					Model:             selectedModel,
					Effort:            selectedEffort,
					WatchdogTimeout:   watchdogTimeout,
					LivenessPolicy:    policy, // GH-4691/GH-4715
					AllowedTools:      noopRetryAllowed,
					MCPConfigPath:     noopRetryMCP,
					SourceRepo:        task.SourceRepo,                  // GH-4671: gh-guard task identity
					SourceIssueID:     task.SourceIssueID,               // GH-4671
					Branch:            task.Branch,                      // GH-4671
					HeartbeatCallback: r.heartbeatTimeoutCallback(task), // GH-5498
					EventHandler: func(event BackendEvent) {
						// Track tokens from retry
						state.tokensInput += event.TokensInput
						state.tokensOutput += event.TokensOutput
						state.cacheCreationInputTokens += event.CacheCreationInputTokens
						state.cacheCreation1hTokens += event.CacheCreation1hInputTokens
						state.cacheReadInputTokens += event.CacheReadInputTokens
						state.addReportedCost(event.ReportedCostUSD)
						// Extract any commit SHAs from retry
						if event.Type == EventTypeToolResult && event.ToolResult != "" {
							extractCommitSHA(event.ToolResult, state)
						}
						if recorder != nil {
							if recErr := recordBackendEvent(recorder, event); recErr != nil {
								log.Warn("Failed to record retry event", slog.Any("error", recErr))
							}
						}
					},
				})
				r.ingestGhGuardDenials(task, retryResult) // GH-4671

				// Update result with retry tokens
				if retryResult != nil {
					result.TokensInput += retryResult.TokensInput
					result.TokensOutput += retryResult.TokensOutput
					result.TokensTotal = result.TokensInput + result.TokensOutput
				}

				// Check again after retry.
				//
				// GH-5342: same anti-pattern as the finalize-path guards — a
				// discarded count error here reads identically to a
				// confirmed-empty branch, so a retry whose backend call ran the
				// ctx past its deadline (yet landed real commits) used to be
				// recorded as no_op below. A count failure means "unknown", not
				// "confirmed zero": fall through to the success path (mirroring
				// the pre-retry check above, which already warns-and-continues
				// on error instead of failing) and let the finalize block's own
				// fresh ctx (finalizeCtx) establish the real commit count before
				// push/PR-create.
				commitCount, countErr = git.CountNewCommitsAgainstOrigin(ctx, baseBranch)
				if countErr != nil {
					// GH-5342 (subtask 4): same Debug downgrade as the
					// pre-retry check above — an already-Done() ctx here is
					// the retry's own backendExecute call having run the ctx
					// past its deadline, not an unexpected git failure.
					logGitCtxErr(ctx, log, "Failed to re-verify commit count after no-commit retry, assuming retry succeeded",
						slog.String("task_id", task.ID),
						slog.Any("error", countErr),
					)
				} else if commitCount == 0 {
					result.Success = false

					// GH-2777: Collect the last assistant text from the retry response
					// so we can check for an explicit DECLINED marker first.
					refusal := ""
					if backendResult != nil {
						refusal = strings.TrimSpace(backendResult.LastAssistantText)
					}
					if retryResult != nil && strings.TrimSpace(retryResult.LastAssistantText) != "" {
						refusal = strings.TrimSpace(retryResult.LastAssistantText)
					}

					// GH-4964/GH-4517: confirm the worktree is genuinely clean
					// BEFORE honoring any decline evidence — closes the latent
					// ordering gap where a dirty tree + DECLINED marker would
					// previously have discarded real, uncommitted diffs. The
					// model may have done real work and simply never run
					// `git commit` (pilot-console#26/B8); auto-preserve instead
					// of letting the deferred worktree cleanup delete it.
					if r.preserveDirtyOrFail(ctx, git, task, result, backendResult, recorder, state, log, "after no-commit retry") {
						return result, nil
					}

					// GH-2777: Check for an explicit DECLINED:<reason> marker before
					// classifying as a generic no_changes failure. DECLINED avoids
					// pilot-failed and instead adds pilot-needs-clarification.
					if declinedReason, ok := parseDeclinedReason(refusal); ok {
						r.finishDeclined(task, result, backendResult, recorder, state, log, declinedReason)
						return result, nil
					}

					// GH-4964: an explicit no_op+reason exit signal is equally
					// valid decline evidence — the bare mandatory exit signal
					// alone is not.
					if state.exitSignalNoOp && state.exitSignalReason != "" {
						r.finishDeclined(task, result, backendResult, recorder, state, log, state.exitSignalReason)
						return result, nil
					}

					// GH-2328: classify this as ErrorTypeNoChanges and carry the
					// final assistant message so the failure comment surfaces the
					// refusal reason instead of a generic "no changes" string.
					result.Outcome = "no_op" // TASK-358: no edits made, not a code failure
					if refusal != "" {
						result.Error = fmt.Sprintf("no_changes: Claude completed but made no code changes after retry — %s", refusal)
					} else {
						result.Error = "no_changes: Claude completed but made no code changes after retry"
					}
					if backendResult != nil {
						backendResult.ErrorType = string(ErrorTypeNoChanges)
						if refusal != "" {
							backendResult.LastAssistantText = refusal
						}
					}
					log.Error("No commits after retry",
						slog.String("task_id", task.ID),
					)
					r.reportProgress(task.ID, "Failed", 100, result.Error)

					// GH-2328: persist no_changes classification + refusal text.
					r.persistBackendDiagnostics(task.LogExecutionID(), backendResult)

					// Emit task failed event
					r.emitAlertEvent(AlertEvent{
						Type:      AlertEventTypeTaskFailed,
						TaskID:    task.ID,
						TaskTitle: task.Title,
						Project:   task.ProjectPath,
						Error:     result.Error,
						Metadata: map[string]string{
							"reason": "no_commits_after_retry",
						},
						Timestamp: time.Now(),
					})

					// Finish recording with failed status
					if recorder != nil {
						recorder.SetModel(result.ModelName)
						recorder.SetNavigator(state.hasNavigator)
						if finErr := recorder.Finish("no_commits"); finErr != nil {
							log.Warn("Failed to finish recording", slog.Any("error", finErr))
						}
					}
					return result, nil
				} else if retryErr != nil {
					log.Warn("Retry execution error (but commits exist)",
						slog.String("task_id", task.ID),
						slog.Any("error", retryErr),
						slog.Int("commit_count", commitCount),
					)
				}

				log.Info("Retry successful - commits detected",
					slog.String("task_id", task.ID),
					slog.Int("commit_count", commitCount),
				)
				r.reportProgress(task.ID, "Retry Success", 92, fmt.Sprintf("Retry successful: %d commits", commitCount))

				// Update commit SHA from retry if state captured it
				if len(state.commitSHAs) > 0 {
					result.CommitSHA = state.commitSHAs[len(state.commitSHAs)-1]
				} else if sha, shaErr := git.GetCurrentCommitSHA(ctx); shaErr == nil {
					result.CommitSHA = sha
				}
			}
		}

		// GH-5346: from here through the end of this branch — the quality-gate
		// first pass, pre-PR review, contract-evidence
		// verification, and the final push/PR-create — every stage runs on a
		// finalization ctx, not the raw task ctx. The backend has already
		// returned; a deadline blowing partway through this bookkeeping must
		// not discard a completed, committed solution (see finalizeCtx's doc
		// comment — this is the same class of bug GH-5342 fixed for the
		// epic/decomposed-parent PR-finalize paths, now closed for the direct
		// path too). ctx is shadowed here for the quality-gate first pass,
		// and re-derived again (via further finalizeCtx calls; search
		// "GH-5346: re-derive" below) immediately before each later stage —
		// the pre-PR review, contract evidence, and push/PR-create —
		// rather than once for the whole rest of the function, because each
		// of those stages is itself a real LLM/git call that can consume
		// enough wall-clock to blow a ctx that was still live when the
		// *previous* stage started. Re-deriving is always safe to call
		// again: on a still-live ctx it's just an extra context.WithCancel
		// wrap; it only actually grants a fresh window the moment ctx.Err()
		// is DeadlineExceeded.
		//
		// taskCtxWasDone is captured BEFORE this first shadow so retry-gating
		// decisions downstream (e.g. the intent-judge retry below) keep
		// asking "had the task's own budget already run out when the backend
		// returned" rather than "is the current finalization ctx done" —
		// the latter is essentially always false right after finalizeCtx
		// grants a fresh window, which would silently re-enable a Claude
		// Code re-invocation this GH-5346 revision is explicitly meant to
		// forbid once the backend has timed out.
		taskCtx := ctx
		taskCtxWasDone := ctx.Err() != nil
		ctx, finalizeCancel := finalizeCtx(ctx, r.finalizeTimeout())
		defer finalizeCancel()

		// GH-4876: quality gates only make sense for tasks that actually
		// produce code changes. Read-only comms tasks (question/research/
		// planning/chat) are explicitly instructed not to touch files and
		// stamp task.SkipQualityGates at construction (internal/comms/
		// handler.go) — running gates against them fails deterministically
		// (nothing to lint/test) and triggers a doomed retry cycle against a
		// working tree that was never set up for code work.
		//
		// Deliberately NOT gated on task.CreatePR: that flag only tracks
		// whether a PR gets opened. Direct-commit and other non-PR code
		// tasks also have CreatePR==false but do write files, so they must
		// still run quality gates.
		if !task.SkipQualityGates {

			// Auto-enable minimal build gate if not configured (GH-363)
			// This ensures broken code never becomes a PR, even without explicit quality config
			r.ensureQualityCheckerFactory(executionPath, log)

			// Run quality gates if configured.
			// Previously skipped in LocalMode (v25 OOM concern), re-enabled since
			// deps are now pre-installed and gate runs pytest only (bounded cost).
			if r.qualityCheckerFactory != nil {
				const maxAutoRetries = 2 // Circuit breaker to prevent infinite loops

				// Track quality gate results across retries (GH-209)
				var finalOutcome *QualityOutcome
				var totalQualityRetries int

				// failQualityRetry runs the failure steps of a retry that ends
				// the task before the next gate run: progress, alert, webhook and
				// recorder, with the text of result.Error.
				failQualityRetry := func(errorCategory string) {
					r.reportProgress(task.ID, "Quality Retry Failed", 100, result.Error)

					r.emitAlertEvent(AlertEvent{
						Type:      AlertEventTypeTaskFailed,
						TaskID:    task.ID,
						TaskTitle: task.Title,
						Project:   task.ProjectPath,
						Error:     result.Error,
						Metadata: map[string]string{
							"error_category": errorCategory,
							"phase":          "quality_retry",
						},
						Timestamp: time.Now(),
					})

					r.dispatchWebhook(ctx, webhooks.EventTaskFailed, webhooks.TaskFailedData{
						TaskID:   task.ID,
						Title:    task.Title,
						Project:  task.ProjectPath,
						Duration: time.Since(start),
						Error:    result.Error,
						Phase:    "Quality Retry",
					})

					if recorder != nil {
						recorder.SetModel(result.ModelName)
						recorder.SetNavigator(state.hasNavigator)
						if finErr := recorder.Finish("failed"); finErr != nil {
							log.Warn("Failed to finish recording", slog.Any("error", finErr))
						}
					}
				}

				// refusedCommit is the end of the error of the commit of the last
				// retry when git refused it (GH-7254), else "". The next pass then
				// runs no gates: it starts one more retry with this text.
				var refusedCommit string
				// gateFeedback is the feedback of the last gate run that failed; a
				// pass with refusedCommit runs no gates and keeps it (GH-7286).
				var gateFeedback string

				for retryAttempt := 0; retryAttempt <= maxAutoRetries; retryAttempt++ {
					var checker QualityChecker
					if refusedCommit == "" {
						r.reportProgress(task.ID, "Quality Gates", 91, "Running quality checks...")
						r.saveLogEntry(task.LogExecutionID(), "info", "Running tests...")

						checker = guardGateChecker(r.qualityCheckerFactory(task.ID, qualityLookupPath(task, executionPath), executionPath))
					}

					// GH-5060/GH-5346: the first-pass gate check (retryAttempt == 0)
					// runs on ctx, which by this point is the finalization ctx set up
					// above — not the raw attempt ctx. That's deliberate: this check
					// happens after the backend has already returned, so it must
					// survive an attempt deadline that blew while the backend was
					// still finishing real, committed work (same reasoning as
					// finalizeCtx's doc comment). Retry-pass re-checks (retryAttempt >
					// 0) build their own fresh, unrelated context.Background()-rooted
					// timeout instead: GH-4876 gave the reset (line ~4523) and
					// re-invoke (line ~4593) legs fresh contexts so an exhausted
					// attempt deadline can't doom an otherwise-recoverable retry, but
					// the gate re-check itself was left needing the same treatment. A
					// ctx-respecting checker whose deadline already passed by the time
					// the fresh-ctx re-invoke completes would otherwise die here with
					// "context deadline exceeded", producing a false task_failed right
					// after a successful retry.
					var outcome *QualityOutcome
					var qErr error
					if refusedCommit != "" {
						outcome = &QualityOutcome{ShouldRetry: true, RetryFeedback: refusedCommit}
					} else if retryAttempt > 0 {
						// TASK-651: the fresh context keeps the token file of the
						// run, so the gates of the agent user keep its git helper.
						checkCtx, checkCancel := context.WithTimeout(withAgentTokenFile(context.Background(), agentTokenFileFrom(ctx)), timeout)
						outcome, qErr = checker.Check(checkCtx)
						checkCancel()
					} else {
						outcome, qErr = checker.Check(ctx)
					}
					if qErr != nil {
						log.Error("Quality gate check error", slog.Any("error", qErr))
						result.Success = false
						result.Error = fmt.Sprintf("quality gate error: %v", qErr)
						r.reportProgress(task.ID, "Quality Failed", 100, result.Error)

						// Emit task failed event
						r.emitAlertEvent(AlertEvent{
							Type:      AlertEventTypeTaskFailed,
							TaskID:    task.ID,
							TaskTitle: task.Title,
							Project:   task.ProjectPath,
							Error:     result.Error,
							Timestamp: time.Now(),
						})

						// Dispatch webhook for task failed
						r.dispatchWebhook(ctx, webhooks.EventTaskFailed, webhooks.TaskFailedData{
							TaskID:   task.ID,
							Title:    task.Title,
							Project:  task.ProjectPath,
							Duration: time.Since(start),
							Error:    result.Error,
							Phase:    "Quality Gates",
						})

						if recorder != nil {
							recorder.SetModel(result.ModelName)
							recorder.SetNavigator(state.hasNavigator)
							if finErr := recorder.Finish("failed"); finErr != nil {
								log.Warn("Failed to finish recording", slog.Any("error", finErr))
							}
						}
						return result, nil
					}

					// Quality gates passed - exit retry loop
					if outcome.Passed {
						finalOutcome = outcome
						r.reportProgress(task.ID, "Quality Passed", 94, "All quality gates passed")

						// Run simplification phase if enabled (GH-995)
						if r.config != nil && r.config.Simplification != nil && r.config.Simplification.Enabled {
							r.reportProgress(task.ID, "Simplifying", 95, "Simplifying code...")
							simplified, simplifyErr := SimplifyModifiedFiles(executionPath, r.config.Simplification)
							if simplifyErr != nil {
								log.Warn("Simplification error", slog.Any("error", simplifyErr))
								// Continue anyway - simplification is advisory
							} else if len(simplified) > 0 {
								log.Info("Simplified files", slog.Int("count", len(simplified)), slog.Any("files", simplified))
							}
						}

						// Note: Self-review now runs in parallel with intent judge after quality gates (GH-1079)

						break
					}
					// Track this outcome for potential failure reporting
					finalOutcome = outcome

					// Quality gates failed
					if refusedCommit == "" {
						gateFeedback = outcome.RetryFeedback
						log.Warn("Quality gates failed",
							slog.Bool("should_retry", outcome.ShouldRetry),
							slog.Int("attempt", outcome.Attempt),
							slog.Int("retry_attempt", retryAttempt),
						)
					}

					// GH-5399: taskCtxWasDone (captured before finalizeCtx ran, at the
					// top of this block) means the task's own deadline had already
					// passed before the backend even returned from its first pass —
					// re-invoking it here for a quality-gate retry would be exactly
					// the unbounded second invocation GH-5346 closed for the error
					// path (attemptBackendTimeoutSalvage never re-invokes either).
					// Run gates only once in that case: push whatever this single
					// pass produced and hand it to a human instead of looping,
					// mirroring holdPushedBranch's role on the error path. No
					// recorder.Finish call here — matches attemptBackendTimeoutSalvage's
					// call site (line ~4698), which also returns bare after a
					// successful hold/salvage and lets the caller finalize.
					//
					// GH-5408: only take the hold branch when there is actually
					// something for holdPushedBranch to push/park — the same
					// precondition attemptBackendTimeoutSalvage applies on the error
					// path (~2776: git == nil || task.Branch == "" || task.DirectCommit
					// || !task.CreatePR). A LocalMode/direct-commit/no-PR task has no
					// branch worth pushing or a PR-driven issue to hand off under
					// pilot-needs-human; without this guard it was parked there anyway,
					// hiding it from the ordinary failure ladder below (TaskFailed
					// alert, webhook, recorder.Finish("failed")) that every other
					// exhausted-retries task goes through.
					canHoldBranch := git != nil && task.Branch != "" && !task.DirectCommit && task.CreatePR
					if taskCtxWasDone && canHoldBranch {
						if err := restoreSettingsBeforePush(); err != nil {
							return failRunOnSettingsRestore(log, task.ID, result, nil, err)
						}
						r.holdPushedBranch(ctx, task, git, result, log,
							"quality gates failed and the task's deadline had already passed before the backend returned, so Pilot will not re-invoke Claude Code for a retry",
							executionPath, &preserveWorktreeOnPushFailure)
						return result, nil
					}

					// Check if we should retry with Claude Code. GH-5408: taskCtxWasDone
					// still forbids re-invoking Claude Code even when canHoldBranch was
					// false above — the deadline already passed, so falling through here
					// must skip straight to the unconditional "no more retries" fail
					// block below rather than looping.
					// GH-6924: a gate that cannot run in this environment is never
					// sent back to the agent, also when another gate failed for code:
					// the agent cannot repair the host, so no retry can pass.
					if !taskCtxWasDone && outcome.ShouldRetry && !outcomeGateEnvironmentFailure(outcome) && retryAttempt < maxAutoRetries {
						totalQualityRetries++ // Track total retries across all gates (GH-209)
						r.recordRetryAttemptEvent(task.LogExecutionID(), "quality_gate_retry", totalQualityRetries)
						r.reportProgress(task.ID, "Quality Retry", 92,
							fmt.Sprintf("Fixing issues (attempt %d/%d)...", retryAttempt+1, maxAutoRetries))

						// GH-1066: Record correction for drift detection
						if r.driftDetector != nil {
							r.driftDetector.RecordCorrection("quality_gate_retry", fmt.Sprintf("Quality gate failure: %s, Retry attempt: %d", outcome.RetryFeedback, retryAttempt+1))
						}

						// Emit retry event
						r.emitAlertEvent(AlertEvent{
							Type:      AlertEventTypeTaskRetry,
							TaskID:    task.ID,
							TaskTitle: task.Title,
							Project:   task.ProjectPath,
							Metadata: map[string]string{
								"attempt":  strconv.Itoa(retryAttempt + 1),
								"feedback": truncateText(outcome.RetryFeedback, 500),
							},
							Timestamp: time.Now(),
						})

						// GH-4594: hard-reset the direct-mode clone to the pre-attempt
						// baseline before re-invoking Claude, so this retry starts from a
						// clean state instead of stacking its edits onto the previous
						// (rejected) attempt's leftovers. preAttemptSHA is only set for
						// direct-mode (non-worktree) execution — worktree mode is already
						// isolated and this is a no-op there, and so is a task with
						// keepWorkspace, whose directory holds changes of the user.
						retryPromptCtx := retryPromptContext{}
						if preAttemptSHA != "" {
							// GH-5718: an adopted preserved commit is the retry baseline.
							// In direct mode it was already pushed (before the gates), so
							// rewinding to preAttemptSHA would drop it and the retry's
							// commit would diverge from the remote branch.
							resetTarget := preAttemptSHA
							adoptedBaseline := adoption != nil
							if adoptedBaseline {
								resetTarget = adoption.sha
							}
							// Capture the rejected attempt's diff and paths before the
							// reset discards them, so the retry prompt can still show
							// what was tried. A capture failure is non-fatal: the reset
							// and the retry proceed, and the prompt says what could not
							// be read. Each part has a limit of its own, so a slow diff
							// cannot eat into the reset's timeout budget.
							//
							// GH-5718: an adopted commit stays at HEAD, so show its
							// change against its parent. GH-7286: what is on top of it,
							// the work of an earlier retry or a file that the adoption
							// left out, is removed by the reset and is a part of its own.
							retryPromptCtx.WorkspaceReset = true
							retryPromptCtx.AdoptedBaseline = adoptedBaseline
							retryPromptCtx.RefusedCommit = refusedCommit
							removed := &retryPromptCtx.Previous
							if adoptedBaseline {
								retryPromptCtx.Previous = r.captureAttempt(ctx, task, git, adoption.sha, true, log)
								removed = &retryPromptCtx.RemovedOnTop
							}
							*removed = r.captureAttempt(ctx, task, git, resetTarget, false, log)
							// GH-4876: use a fresh context for the reset instead of the
							// (possibly exhausted) attempt ctx, matching the dirt-discard
							// reset pattern — a parent deadline that has already run out
							// must not doom a retry that is otherwise recoverable.
							resetCtx, resetCancel := context.WithTimeout(context.Background(), 30*time.Second)
							resetErr := git.ResetHardToCommit(resetCtx, resetTarget)
							resetCancel()
							if resetErr != nil {
								// GH-4876: a failed pre-retry reset means the working tree is
								// left in an unknown state — re-invoking Claude on top of it
								// would silently stack edits onto a rejected attempt instead
								// of retrying cleanly. Abort the retry rather than proceeding
								// non-fatally.
								result.Success = false
								result.Error = fmt.Sprintf("failed to reset to pre-attempt state before quality-gate retry: %v", resetErr)

								log.Error("Aborting quality-gate retry: reset to pre-attempt state failed",
									slog.String("task_id", task.ID),
									slog.Int("retry_attempt", retryAttempt+1),
									slog.Any("error", resetErr),
								)
								failQualityRetry("reset_failed")
								return result, nil
							}
							log.Info("Reset clone to pre-attempt state before quality-gate retry",
								slog.String("task_id", task.ID),
								slog.Int("retry_attempt", retryAttempt+1),
								slog.String("sha", resetTarget),
							)
							removed.dropExisting()
						}

						// GH-7254: the HEAD this retry starts from, for pinRetryEdits.
						var retryBase string
						if commitsRetryEdits(task, git) {
							baseCtx, baseCancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
							sha, baseErr := git.GetCurrentCommitSHA(baseCtx)
							baseCancel()
							if baseErr != nil {
								log.Warn("Could not read HEAD before the quality-gate retry",
									slog.String("task_id", task.ID),
									slog.Any("error", baseErr),
								)
							}
							retryBase = sha
						}

						// Build retry prompt with feedback
						retryPrompt := r.buildRetryPrompt(task, gateFeedback, retryAttempt+1, retryPromptCtx)
						if refusedCommit != "" && preAttemptSHA == "" {
							// GH-7254: the edits are still there. In direct mode the
							// reset above removed them, so the retry starts over.
							retryPrompt = r.buildCommitRefusedPrompt(task, refusedCommit, retryAttempt+1)
						}

						log.Info("Re-invoking Claude Code with retry feedback",
							slog.String("task_id", task.ID),
							slog.Int("retry_attempt", retryAttempt+1),
						)

						// Re-invoke backend with retry prompt. GH-4876: use a fresh
						// context (mirroring the smart-retry pattern) rather than the
						// attempt ctx, which may already be exhausted by the time the
						// quality-gate retry loop reaches this point.
						feedbackAllowed, feedbackMCP := r.executionToolOptions()
						retryCtx, retryCancel := context.WithTimeout(context.WithoutCancel(ctx), timeout) // GH-6021: keeps the billing credential
						retryResult, retryErr := r.backendExecute(retryCtx, task, executionPath, ExecuteOptions{
							Prompt:            retryPrompt,
							TaskID:            task.ID,
							Verbose:           task.Verbose,
							Model:             selectedModel,
							Effort:            selectedEffort,
							LivenessPolicy:    policy, // GH-4691/GH-4715
							AllowedTools:      feedbackAllowed,
							MCPConfigPath:     feedbackMCP,
							SourceRepo:        task.SourceRepo,                  // GH-4671: gh-guard task identity
							SourceIssueID:     task.SourceIssueID,               // GH-4671
							Branch:            task.Branch,                      // GH-4671
							HeartbeatCallback: r.heartbeatTimeoutCallback(task), // GH-5498
							EventHandler: func(event BackendEvent) {
								if recorder != nil {
									if recErr := recordBackendEvent(recorder, event); recErr != nil {
										log.Warn("Failed to record retry event", slog.Any("error", recErr))
									}
								}
								r.processBackendEvent(task.ID, event, state)
							},
						})
						retryCancel()
						r.ingestGhGuardDenials(task, retryResult) // GH-4671

						if retryErr != nil {
							result.Success = false

							// GH-917: Check for classified backend error types in retry
							alertType := AlertEventTypeTaskFailed
							errorCategory := "unknown"
							suppressAlert := false // GH-5879

							if beErr, ok := retryErr.(BackendError); ok {
								result.Error = fmt.Sprintf("retry execution failed: %v", beErr)

								switch beErr.ErrorType() {
								case "rate_limit":
									alertType = AlertEventTypeRateLimit
									errorCategory = "rate_limit"
									suppressAlert = r.usageLimitPauseEnabled()
									log.Warn("Retry hit rate limit",
										slog.String("task_id", task.ID),
										slog.Int("retry_attempt", retryAttempt+1),
									)
									r.reportProgress(task.ID, "Rate Limited", 100, "Retry hit rate limit")
								case "invalid_config":
									alertType = AlertEventTypeConfigError
									errorCategory = "invalid_config"
									log.Error("Retry failed: invalid config", slog.String("message", beErr.ErrorMessage()))
									r.reportProgress(task.ID, "Config Error", 100, beErr.ErrorMessage())
								case "api_error":
									alertType = AlertEventTypeAPIError
									errorCategory = "api_error"
									log.Error("Retry failed: API error", slog.String("message", beErr.ErrorMessage()))
									r.reportProgress(task.ID, "API Error", 100, beErr.ErrorMessage())
								case "oom_killed":
									// GH-2332: surface OOM kills distinctly in the retry path too.
									alertType = AlertEventTypeOOMKilled
									errorCategory = "oom_killed"
									log.Error("Retry failed: OOM-killed", slog.String("message", beErr.ErrorMessage()))
									r.reportProgress(task.ID, "OOM Killed", 100, beErr.ErrorMessage())
								default:
									log.Error("Retry execution failed", slog.Any("error", retryErr))
									r.reportProgress(task.ID, "Retry Failed", 100, result.Error)
								}
							} else {
								result.Error = fmt.Sprintf("retry execution failed: %v", retryErr)
								log.Error("Retry execution failed", slog.Any("error", retryErr))
								r.reportProgress(task.ID, "Retry Failed", 100, result.Error)
							}

							if refusedCommit != "" {
								// GH-7254: no commit holds the edits yet.
								result.Error += "; " + r.pinRetryEdits(ctx, task, git, !useWorktree, retryBase, log)
							}

							if !suppressAlert {
								r.emitAlertEvent(AlertEvent{
									Type:      alertType,
									TaskID:    task.ID,
									TaskTitle: task.Title,
									Project:   task.ProjectPath,
									Error:     result.Error,
									Metadata: map[string]string{
										"error_category": errorCategory,
										"phase":          "quality_retry",
									},
									Timestamp: time.Now(),
								})
							}

							// Dispatch webhook for task failed
							r.dispatchWebhook(ctx, webhooks.EventTaskFailed, webhooks.TaskFailedData{
								TaskID:   task.ID,
								Title:    task.Title,
								Project:  task.ProjectPath,
								Duration: time.Since(start),
								Error:    result.Error,
								Phase:    "Quality Retry",
							})

							if recorder != nil {
								recorder.SetModel(result.ModelName)
								recorder.SetNavigator(state.hasNavigator)
								if finErr := recorder.Finish("failed"); finErr != nil {
									log.Warn("Failed to finish recording", slog.Any("error", finErr))
								}
							}
							return result, nil
						}

						// Update result with retry execution stats
						result.TokensInput += retryResult.TokensInput
						result.TokensOutput += retryResult.TokensOutput
						result.TokensTotal = result.TokensInput + result.TokensOutput
						if retryResult.Model != "" {
							result.ModelName = retryResult.Model
						}

						// Extract new commit SHA if any
						if len(state.commitSHAs) > 0 {
							result.CommitSHA = state.commitSHAs[len(state.commitSHAs)-1]
						}

						// GH-7245: the gates test the working tree and the push sends
						// the branch, so the edits of the retry are committed before
						// the gates run again.
						if commitErr := r.commitRetryEdits(ctx, task, git, result, retryAttempt+1, log); commitErr != nil {
							if retryAttempt+1 < maxAutoRetries {
								log.Warn("The edits of the quality-gate retry could not be committed, the next retry gets the error",
									slog.String("task_id", task.ID),
									slog.Int("retry_attempt", retryAttempt+1),
									slog.Any("error", commitErr),
								)
								refusedCommit = lastChars(commitErr.Error(), retryCommitMaxOutput)
								continue
							}
							result.Success = false
							// The error quotes the output of a hook, which
							// TerminalStatus must not search.
							result.Outcome = OutcomeQualityGateFailed
							result.Error = commitErr.Error() + "; " + r.pinRetryEdits(ctx, task, git, !useWorktree, retryBase, log)
							log.Error("Aborting quality-gate retry: the edits of the retry could not be committed",
								slog.String("task_id", task.ID),
								slog.Int("retry_attempt", retryAttempt+1),
								slog.Any("error", commitErr),
							)
							failQualityRetry("commit_failed")
							return result, nil
						}

						refusedCommit = ""

						// Continue to next iteration to re-check quality gates
						r.reportProgress(task.ID, "Re-testing", 93, "Re-running quality gates...")
						continue
					}

					// No more retries allowed - fail the task
					result.Success = false
					// GH-5622: name each failed gate's command + exit code and quote its
					// output so the issue comment shows the cause. A missing runner
					// (exit 127) or an absent make target is not retried, so it must not
					// claim "N auto-retries".
					gateHeadline := qualityGateFailureHeadline(outcome, retryAttempt, maxAutoRetries)
					gatePlainErr, gateFullErr := formatQualityGateFailure(gateHeadline, outcome)
					result.Error = gateFullErr
					result.Outcome = OutcomeQualityGateFailed
					if adoption != nil {
						// GH-5709: the preserved commit failed its gates — keep
						// today's auto-preserved failure (terminal, escalated
						// with the sha/branch) and append the gate output.
						result.Error = adoption.failureText(gateFullErr)
						r.finishAdoption(task, adoption, "failed", log)
					}

					r.reportProgress(task.ID, "Quality Failed", 100, "Quality gates did not pass")

					// Emit task failed event
					r.emitAlertEvent(AlertEvent{
						Type:      AlertEventTypeTaskFailed,
						TaskID:    task.ID,
						TaskTitle: task.Title,
						Project:   task.ProjectPath,
						Error:     gatePlainErr,
						Timestamp: time.Now(),
					})

					// Dispatch webhook for task failed
					r.dispatchWebhook(ctx, webhooks.EventTaskFailed, webhooks.TaskFailedData{
						TaskID:   task.ID,
						Title:    task.Title,
						Project:  task.ProjectPath,
						Duration: time.Since(start),
						Error:    gatePlainErr,
						Phase:    "Quality Gates",
					})

					if recorder != nil {
						recorder.SetModel(result.ModelName)
						recorder.SetNavigator(state.hasNavigator)
						if finErr := recorder.Finish("failed"); finErr != nil {
							log.Warn("Failed to finish recording", slog.Any("error", finErr))
						}
					}
					return result, nil
				}

				// Populate quality gate results in ExecutionResult (GH-209)
				if finalOutcome != nil {
					result.QualityGates = r.buildQualityGatesResult(finalOutcome, totalQualityRetries)
					r.stampQualityGatesHead(ctx, git, result.QualityGates, log)
					r.recordQualityGateEvents(task.LogExecutionID(), finalOutcome)
				}
			}
		} else {
			log.Debug("Quality gates skipped: task.SkipQualityGates=true", slog.String("task_id", task.ID))
		}

		if adoption != nil {
			r.finishAdoption(task, adoption, "passed", log)
		}

		r.reportProgress(task.ID, "Finalizing", 95, "Preparing for completion")

		// Warn if PR creation requested but quality gates not configured (GH-248)
		if task.CreatePR && r.qualityCheckerFactory == nil {
			log.Warn("quality gates not configured - PR created without local validation",
				slog.String("task_id", task.ID),
				slog.String("project", task.ProjectPath),
			)
		}

		// GH-5346: re-derive the finalization ctx here rather than trusting
		// the one from the quality-gate section above — quality gates (and
		// their retries) can themselves burn real wall-clock, so a ctx that
		// was still live when that section started may have gone Done()
		// since. finalizeCtx is idempotent to call again: if ctx is still
		// live, this is just an extra context.WithCancel wrap; if it just
		// blew its deadline, this is what actually grants the fresh window
		// the pre-PR review runs on.
		ctx, reviewCancel := finalizeCtx(ctx, r.finalizeTimeout())
		defer reviewCancel()

		// GH-6037: the acceptance evidence runs before the review so the reviewer
		// reads it as the PR body; nil when the review will not run or there is no
		// time for both, and the evidence then runs at PR creation as before.
		var prePREvidence *AcceptanceEvidenceCollection
		if git != nil {
			prePREvidence = r.collectAcceptanceEvidenceForReview(ctx, task, git.ProjectPath(), result.QualityGates)
		}

		// GH-6606: a mutation line whose file the repair could not bring back
		// stops the run before the review, the fix rounds and the push, which
		// all work on the same tree. GH-6617: at PR creation (atPRCreation) the
		// branch is already pushed; the run fails there and no PR is created.
		// GH-6664: the result then names the branch and records it pushed.
		failEvidenceLeftChanged := func(err error, atPRCreation bool) bool {
			if err == nil {
				return false
			}
			result.Success = false
			if atPRCreation {
				pushed := true
				result.BranchPushed = &pushed
				result.Error = evidenceLeftChangedAtPRCreation(err, task.Branch)
				r.logEvidenceLeftChanged(task, err, evidenceLeftChangedAtPRCreationLog)
			} else {
				result.Error = evidenceLeftChangedBeforeReview(err)
				r.logEvidenceLeftChanged(task, err, evidenceLeftChangedBeforeReviewLog)
			}
			r.reportProgress(task.ID, "Acceptance Evidence Failed", 100, result.Error)
			r.emitAlertEvent(AlertEvent{
				Type:      AlertEventTypeTaskFailed,
				TaskID:    task.ID,
				TaskTitle: task.Title,
				Project:   task.ProjectPath,
				Error:     result.Error,
				Timestamp: time.Now(),
			})
			r.dispatchWebhook(ctx, webhooks.EventTaskFailed, webhooks.TaskFailedData{
				TaskID:   task.ID,
				Title:    task.Title,
				Project:  task.ProjectPath,
				Duration: time.Since(start),
				Error:    result.Error,
				Phase:    "Acceptance Evidence",
			})
			if recorder != nil {
				recorder.SetModel(result.ModelName)
				recorder.SetNavigator(state.hasNavigator)
				if finErr := recorder.Finish("failed"); finErr != nil {
					log.Warn("Failed to finish recording", slog.Any("error", finErr))
				}
			}
			return true
		}
		if failEvidenceLeftChanged(prePREvidence.leftChanged(), false) {
			return result, nil
		}

		// TASK-620: pre-PR review after the gates; shadow mode only records. It is
		// the only review pass after the gates (GH-6157 retired the self-review
		// phase and the in-run intent judge it replaces).
		result.PrePRReview = r.runPrePRReview(ctx, task, executionPath, git, state, result.QualityGates, prePREvidence)

		// TASK-620 L3: enforce mode gives a REQUEST-CHANGES with a blocking defect
		// one session-resumed fix and one gate re-check before the push. It runs on
		// the task ctx's remaining time (taskCtx, not the finalize window) and only
		// reads the finalize window for what comes after.
		if fix := r.runReviewFix(taskCtx, taskCtxWasDone, task, executionPath, git, state, result.PrePRReview); fix != nil && fix.Status == ReviewFixFixed {
			r.stampQualityGatesHead(ctx, git, result.QualityGates, log)
			// GH-6037: the fix moved HEAD, so the first evidence result describes a
			// tree that is not pushed; the PR body carries the rerun instead.
			prePREvidence = r.evidenceAfterFixRound(ctx, task, git.ProjectPath(), fix, prePREvidence)
			if failEvidenceLeftChanged(prePREvidence.leftChanged(), false) {
				return result, nil
			}
		}

		// Handle direct commit mode: push directly to main

		// Pre-push lint gate (GH-1376)
		// GH-7292: not for a LocalMode task, which pushes nothing, and not for a
		// task with keepWorkspace: the amend of the lint fix stages the whole
		// directory (git add -A), so the changes of the user would go into the
		// last commit.
		if !task.LocalMode && !task.keepWorkspace && r.config != nil && r.config.PrePushLint != nil && *r.config.PrePushLint {
			// GH-6676: no restore of the settings file here, the contract
			// evidence session below still runs with the hook entries of the
			// daemon; the amend of the lint fix takes the file out of the index
			// (unstageHookSettings).
			if !r.runPrePushLint(ctx, task, git, result, log) {
				return result, nil
			}
		}

		// GH-5346: re-derive the finalization ctx again — self-review and the
		// intent judge (just above) are themselves real backend/subprocess
		// calls that can run long enough for a still-live ctx to blow its
		// deadline meanwhile. See the matching comment above the self-review
		// refresh for why re-calling finalizeCtx here is safe either way.
		ctx, contractEvidenceCancel := finalizeCtx(ctx, r.finalizeTimeout())
		defer contractEvidenceCancel()

		// Contract Evidence gate (TASK-460 doc-vs-wire leg, GH-5009/GH-5012):
		// hard-blocks tasks whose diff touches a configured contract_files
		// path unless the executor cited real, fetch-verified producer
		// source for every touched field. Skipped entirely (zero new GitHub
		// API calls) when no lookup is configured or the diff doesn't touch
		// a contract file — same failure shape as the QualityChecker gate
		// above (~:4344-4394), spliced after the pre-PR review and
		// its fix round and before the DirectCommit/CreatePR branch
		// below.
		if r.contractDependencyLookup != nil {
			contractBaseBranch := task.BaseBranch
			if contractBaseBranch == "" {
				contractBaseBranch, _ = git.GetDefaultBranch(ctx)
				if contractBaseBranch == "" {
					contractBaseBranch = "main"
				}
			}

			// failContractEvidenceGate runs the standard contract-evidence
			// failure sequence (alert + webhook + recorder, with
			// result.Success=false) shared by every hard-failure exit from
			// this gate: a rejected citation below, and (GH-5021) a diff
			// compute error on a project that actually has contract
			// dependencies configured — that case used to fail open with a
			// Warn log instead of blocking the task.
			failContractEvidenceGate := func(errMsg string) {
				result.Success = false
				result.Error = errMsg
				r.reportProgress(task.ID, "Contract Evidence Failed", 100, result.Error)

				r.emitAlertEvent(AlertEvent{
					Type:      AlertEventTypeTaskFailed,
					TaskID:    task.ID,
					TaskTitle: task.Title,
					Project:   task.ProjectPath,
					Error:     result.Error,
					Timestamp: time.Now(),
				})

				r.dispatchWebhook(ctx, webhooks.EventTaskFailed, webhooks.TaskFailedData{
					TaskID:   task.ID,
					Title:    task.Title,
					Project:  task.ProjectPath,
					Duration: time.Since(start),
					Error:    result.Error,
					Phase:    "Contract Evidence",
				})

				if recorder != nil {
					recorder.SetModel(result.ModelName)
					recorder.SetNavigator(state.hasNavigator)
					if finErr := recorder.Finish("failed"); finErr != nil {
						log.Warn("Failed to finish recording", slog.Any("error", finErr))
					}
				}
			}

			// GH-5021: deps must be resolved before the diffErr branch below
			// decides whether a diff-compute failure is a silent skip (no
			// deps configured for this project — the gate would have been a
			// no-op anyway) or a hard gate failure (deps ARE configured, so
			// we cannot silently let an unverifiable diff through).
			deps := r.contractDependencyLookup(task.ProjectPath)
			contractDiff, _, diffErr := git.GetDiffAgainstOrigin(ctx, contractBaseBranch)
			if diffErr != nil {
				if len(deps) == 0 {
					log.Warn("Contract evidence: failed to compute diff, skipping gate",
						slog.String("task_id", task.ID), slog.Any("error", diffErr))
				} else {
					failContractEvidenceGate(fmt.Sprintf(
						"contract evidence: failed to compute diff against %s: %v", contractBaseBranch, diffErr))
					return result, nil
				}
			} else {
				contractRequired, contractFields := detectTouchedContractFields(contractDiff, deps)

				// GH-5021: a contract file can be touched with zero field
				// tokens extracted (e.g. a non-field hunk inside an
				// allow-listed file) — shortCircuitEmptyContractFields
				// decides whether that means there is nothing to cite, in
				// which case it hands back the trivial outcome directly and
				// the getContractEvidence LLM/structured-output subprocess
				// call below is skipped entirely.
				contractOutcome, needsContractLLM := shortCircuitEmptyContractFields(ctx, r.contractContentFetcher, deps, contractRequired, contractFields)
				if contractOutcome != nil {
					result.ContractEvidence = contractOutcome
					r.recordContractEvidenceEvent(task.LogExecutionID(), contractOutcome)
				} else if needsContractLLM {
					r.reportProgress(task.ID, "Contract Evidence", 97, "Verifying wire-contract citations...")

					evidence, evErr := r.getContractEvidence(ctx, executionPath, contractFields)
					if evErr != nil {
						log.Warn("Contract evidence: fetch failed, treating as zero evidence",
							slog.String("task_id", task.ID), slog.Any("error", evErr))
					}

					contractOutcome := verifyContractEvidence(ctx, r.contractContentFetcher, deps, contractFields, evidence)
					result.ContractEvidence = contractOutcome
					r.recordContractEvidenceEvent(task.LogExecutionID(), contractOutcome)

					if !contractOutcome.Passed {
						failContractEvidenceGate(contractOutcome.Summary())
						return result, nil
					}
				}
			}
		}

		// GH-5342/GH-5346: finalization (commit count, push, PR create) must
		// not inherit an already-exhausted task ctx — see finalizeCtx's doc
		// comment for why. Re-derived one more time here (not reused from
		// the contract-evidence refresh above) since that gate's own git/LLM
		// calls can themselves consume the remainder of a still-live ctx.
		ctx, pushCancel := finalizeCtx(ctx, r.finalizeTimeout())
		defer pushCancel()

		if task.DirectCommit {
			r.reportProgress(task.ID, "Pushing", 96, "Pushing to main...")

			if err := restoreSettingsBeforePush(); err != nil {
				return failRunOnSettingsRestore(log, task.ID, result, nil, err)
			}
			if !r.pushDirectCommit(ctx, task, git, result, log) {
				return result, nil
			}

			// Get commit SHA for result
			sha, _ := git.GetCurrentCommitSHA(ctx)
			if sha != "" {
				result.CommitSHA = sha
			}

			log.Info("Direct commit pushed to main",
				slog.String("task_id", task.ID),
				slog.String("commit_sha", result.CommitSHA),
			)
			r.reportProgress(task.ID, "Completed", 100, "Pushed directly to main")
		} else if task.CreatePR && task.Branch != "" {
			// Create PR if requested and we have commits
			r.reportProgress(task.ID, "Creating PR", 96, "Pushing branch...")

			// GH-4022: an already-merged branch short-circuits push+CreatePR —
			// must run BEFORE the no-commits guard below and before push, since a
			// merged branch may already be deleted on the remote (see
			// checkAlreadyMergedBranch doc comment).
			if r.checkAlreadyMergedBranch(ctx, git, task, result, recorder) {
				return result, nil
			}

			// Determine base branch before the no-commits guard.
			baseBranch := task.BaseBranch
			if baseBranch == "" {
				baseBranch, _ = git.GetDefaultBranch(ctx)
				if baseBranch == "" {
					baseBranch = "main"
				}
			}

			// GH-2743: pre-CreatePR no-commits guard.
			// The no-commit check at ~line 2151 only runs when result.Success==true.
			// If the initial execution fails, that check is bypassed and gh pr create
			// receives an empty branch, producing "No commits between main and <branch>".
			//
			// GH-3779: this is the non-decomposed path — an empty branch here means the
			// task genuinely produced nothing, so it stays a hard failure (unlike the
			// decomposed/epic guard in finalizeEpicBranchPR, which treats an empty parent
			// branch as a legitimate success when children shipped their own PRs).
			//
			// GH-4566: compares against origin/<base>, not the (possibly stale) local
			// <base> ref — see CountNewCommitsAgainstOrigin's doc comment.
			//
			// GH-5342: a count failure is NOT evidence of zero commits. With the
			// error silently discarded here, guardCount always reads 0 on error,
			// so a "context deadline exceeded" from a stale ctx (backend used the
			// full task timeout) was indistinguishable from a genuinely empty
			// branch — a fully committed task got recorded as no_op and its
			// branch was never pushed (GH-263 x3). Only trip the guard on a
			// confirmed zero count; a real count failure is a hard failure that
			// feeds the normal retry/escalation path instead.
			guardCount, guardErr := git.CountNewCommitsAgainstOrigin(ctx, baseBranch)
			if guardErr != nil || guardCount == 0 {
				// GH-5359: a merge-base failure (e.g. origin/<base> unresolvable
				// in this worktree) can make the plain count above read a false
				// "zero", or error outright, even though the branch already has
				// commits — and, in GH-5351's case, an already-opened PR. Before
				// trusting either outcome, cross-check a rev-list retry and a
				// GitHub PR-existence lookup — see resolveEmptyBranchWithFallback's
				// doc comment for the full three-tier rationale.
				hasCommits, confirmed, method, prURL := r.resolveEmptyBranchWithFallback(ctx, git, task, baseBranch, guardErr)
				switch {
				case hasCommits && prURL != "":
					// A PR already exists for this branch — adopt it instead of
					// re-pushing or racing gh CLI into a duplicate (mirrors
					// adoptOpenBranchPR above).
					result.PRUrl = prURL
					log.Info("PR guard: adopted existing PR found via GH-5359 fallback check",
						slog.String("task_id", task.ID),
						slog.String("branch", task.Branch),
						slog.String("base_branch", baseBranch),
						slog.String("method", method),
						slog.String("pr_url", prURL),
					)
					r.reportProgress(task.ID, "Completed", 100, fmt.Sprintf("adopted existing PR (GH-5359 fallback): %s", prURL))
					r.saveLogEntry(task.LogExecutionID(), "info", "adopted existing open PR via GH-5359 fallback: "+prURL)
					r.recordExecutionEvent(task.LogExecutionID(), memory.StagePRCreated, "adopted existing open pr via GH-5359 fallback: "+prURL)
					if recorder != nil {
						recorder.SetPRUrl(prURL)
					}
					return result, nil
				case hasCommits:
					// The rev-list retry confirmed real commits after all — fall
					// through to the normal push+CreatePR flow below exactly as
					// if the original guard had read a nonzero count.
				case !confirmed:
					result.Success = false
					result.Error = fmt.Sprintf("failed to verify commit count before PR creation: could not confirm branch state via merge-base, rev-list, or PR lookup (method=%s)", method)
					log.Warn("Commit-count guard inconclusive after GH-5359 fallback",
						slog.String("task_id", task.ID),
						slog.String("base_branch", baseBranch),
						slog.String("method", method),
						slog.Any("error", guardErr),
					)
					r.reportProgress(task.ID, "PR Failed", 100, result.Error)
					return result, nil
				default:
					evaluateEmptyBranchPRGuard(false, nil, result)
					if backendResult != nil {
						backendResult.ErrorType = string(ErrorTypeNoChanges)
					}
					r.reportProgress(task.ID, "PR Failed", 100, result.Error)
					return result, nil
				}
			}

			// GH-4286: strip any memory doc the session committed without
			// indexing in graph.json — left in place it trips the Knowledge
			// Graph Drift Gate and can cost this PR to the autopilot
			// CI-fix/size-guard path (see PR #4279).
			if stripped, stripErr := git.StripUnindexedMemoryDocs(ctx, baseBranch); stripErr != nil {
				log.Warn("Failed to strip unindexed memory doc(s) from branch",
					slog.String("task_id", task.ID),
					slog.Any("error", stripErr),
				)
			} else if len(stripped) > 0 {
				log.Info("Stripped unindexed memory doc(s) from branch to avoid drift-gate failure",
					slog.String("task_id", task.ID),
					slog.Any("files", stripped),
				)
			}

			// GH-4397: restore any graph-indexed memory doc this session deleted
			// — the file's graph.json node survives, so an unrestored deletion
			// trips the Knowledge Graph Drift Gate the same way an unindexed
			// addition does (see GH-4286 above). Runs after the strip guard and
			// before push so the restoration commit rides the same branch this
			// PR is built from.
			if restored, restoreErr := git.RestoreDeletedIndexedMemoryDocs(ctx, baseBranch); restoreErr != nil {
				log.Warn("Failed to restore deleted protected memory doc(s) from branch",
					slog.String("task_id", task.ID),
					slog.Any("error", restoreErr),
				)
			} else if len(restored) > 0 {
				r.recordMemoryGuardRestoreEvents(task.LogExecutionID(), restored)
			}

			// GH-4496: hard veto — after strip+restore above, any memory doc
			// still net-deleted vs baseBranch is a pre-existing,
			// currently-unindexed doc this session deleted outside its lane.
			// Three strikes in 26 hours showed advisory-only handling here
			// lets deletions ride into unrelated PRs unnoticed; block the
			// push instead.
			if vetoed, vetoErr := git.EnforceMemoryDocDeletionGuard(ctx, baseBranch, taskExplicitlyTargetsMemoryFiles(task)); vetoErr != nil {
				result.Success = false
				result.Error = fmt.Sprintf("blocked: %v", vetoErr)
				log.Warn("Vetoed memory doc deletion(s) outside branch's lane",
					slog.String("task_id", task.ID),
					slog.Any("files", vetoed),
					slog.Any("error", vetoErr),
				)
				r.reportProgress(task.ID, "PR Failed", 100, result.Error)
				return result, nil
			}

			// GH-6661: with run_as_user set the settings file is restored
			// before the lint fix, whose amend stages every change, and before
			// the push; a failure fails the run with no branch on the remote.
			if err := restoreSettingsBeforePush(); err != nil {
				r.reportProgress(task.ID, "PR Failed", 100, err.Error())
				return failRunOnSettingsRestore(log, task.ID, result, nil, err)
			}

			// Pre-push lint gate (GH-1376)
			if r.config != nil && r.config.PrePushLint != nil && *r.config.PrePushLint {
				if !r.runPrePushLint(ctx, task, git, result, log) {
					return result, nil
				}
			}
			// Push branch — retry transient failures before declaring the work
			// stranded (GH-3785: a single failed push previously produced a
			// silent "committed work but no PR" report with no detail).
			//
			// GH-4866: dead-man tracker for this seam — the kill-drill found
			// push-retry exhaustion producing zero dead-man signal despite
			// repeated occurrences during the drill window, the exact
			// "wired to nothing" shape already fixed for self-review/
			// label-lifecycle. RecordAttempt covers the whole retry loop (one
			// push operation, not one per internal retry); only exhausting
			// every attempt counts as a tracker failure — a retry that
			// eventually succeeds, or a chdir false-positive (remote head equals local
			// HEAD, see pushBranchWithRetry), is a success.
			r.emitAlertEvent(AlertEvent{
				Type:      AlertEventTypeDeadManAttempt,
				TaskID:    task.ID,
				Metadata:  map[string]string{"tracker": PushRetryExhaustedDeadManTrackerName},
				Timestamp: time.Now(),
			})
			if !r.pushTaskBranch(ctx, task, git, result, backendResult, log) {
				return result, nil
			}

			// GH-457: Use actual pushed HEAD as CommitSHA source of truth.
			// Self-review or quality retries may push new commits after
			// result.CommitSHA was captured, causing autopilot to check CI
			// against a stale SHA.
			if pushedSHA, pushErr := git.GetCurrentCommitSHA(ctx); pushErr == nil && pushedSHA != "" {
				if result.CommitSHA != "" && result.CommitSHA != pushedSHA {
					log.Info("CommitSHA updated after push (post-execution commits detected)",
						slog.String("task_id", task.ID),
						slog.String("old_sha", result.CommitSHA[:min(7, len(result.CommitSHA))]),
						slog.String("pushed_sha", pushedSHA[:min(7, len(pushedSHA))]),
					)
				}
				result.CommitSHA = pushedSHA
			} else if pushErr != nil {
				log.Warn("Failed to get pushed HEAD SHA, using tracked SHA",
					slog.String("task_id", task.ID),
					slog.Any("error", pushErr),
				)
			}

			// GH-3126: Defense-in-depth ghost-SHA guard after push.
			// The pre-push guard above clears parent SHAs, but re-check here since
			// post-push SHA is the authoritative value that flows into autopilot CI polling.
			// Fail open on errors (missing origin ref) — only block on conclusive stale result.
			if result.CommitSHA != "" {
				if isNew, checkErr := commitSHAIsNew(ctx, executionPath, result.CommitSHA, baseBranch); checkErr != nil {
					log.Warn("executor: post-push ghost-SHA check skipped (will not block)",
						slog.String("task_id", task.ID),
						slog.String("sha", result.CommitSHA[:min(7, len(result.CommitSHA))]),
						slog.Any("error", checkErr),
					)
				} else if !isNew {
					log.Warn("executor: post-push SHA is already on base branch — aborting PR creation",
						slog.String("task_id", task.ID),
						slog.String("sha", result.CommitSHA[:min(7, len(result.CommitSHA))]),
						slog.String("base", baseBranch),
					)
					result.CommitSHA = ""
					result.Success = false
					result.Error = "no new commit produced — post-push SHA matches base branch"
					r.reportProgress(task.ID, "PR Failed", 100, result.Error)
					return result, nil
				}
			}

			// GH-4022: adopt an already-open PR for this branch (e.g. a retried
			// dispatch that pushed in a prior run) instead of racing gh CLI into a
			// duplicate PR. Runs after push so the branch is guaranteed to exist on
			// the remote for the gh CLI lookup.
			if r.adoptOpenBranchPR(ctx, git, task, result, recorder) {
				return result, nil
			}

			// GH-4656: PR-creation preflight — refuses to open a PR if the
			// task's GitHub issue has already been closed (see
			// checkIssueSupersededBeforePR doc for the incident this closes).
			// The branch remains pushed; only PR creation is refused.
			if r.checkIssueSupersededBeforePR(ctx, task, result) {
				return result, nil
			}

			// GH-6138: blocking review defects the fix round did not resolve end the
			// run needs_human here — after the already-merged, no-commits and
			// existing-PR guards, before any PR exists. A borrowed branch never
			// holds: the push already landed on the origin PR's head and that PR
			// keeps its body, so the run goes on to the open_pr path as before.
			if holdReason, hold := prePRHoldReason(result.PrePRReview, prePRFixOf(result.PrePRReview), r.prePRHoldConfig()); hold {
				switch {
				case r.onBorrowedBranch(task):
					log.Warn("Pre-PR review hold skipped: borrowed branch",
						slog.String("task_id", task.ID),
						slog.String("branch", task.Branch),
						slog.Int("from_pr", task.FromPR),
					)
				case task.SourceAdapter != "" && task.SourceAdapter != "github":
					// holdPushedBranch only hands off through GitHub labels; any other
					// adapter would park with nothing to read, so it keeps the PR path.
					log.Warn("Pre-PR review hold skipped: non-GitHub task",
						slog.String("task_id", task.ID),
						slog.String("source_adapter", task.SourceAdapter),
					)
				default:
					r.holdPrePRReview(ctx, task, git, result, recorder, log, holdReason, executionPath, prePREvidence, &preserveWorktreeOnPushFailure)
					return result, nil
				}
			}

			r.reportProgress(task.ID, "Creating PR", 98, "Creating pull request...")

			// GH-2325: ensure the subject passed through to the PR (and the squash
			// commit on main) is a conventional commit. Falls back to a
			// label-derived prefix, then diff heuristic (GH-2735).
			diffStats, _ := git.GetDiffStats(ctx, baseBranch)
			normalizedTitle, titleErr := normalizeTitle(r.pullRequestTitle(ctx, task, git, log), task.Labels, diffStats)
			if titleErr != nil {
				result.Success = false
				result.Error = fmt.Sprintf("%s: %v", titleRejectedErrorPrefix, titleErr)
				log.Warn("PR creation refused: non-conventional title",
					slog.String("task_id", task.ID),
					slog.String("title", task.Title),
					slog.Any("labels", task.Labels),
				)

				// GH-2363: On the 2nd consecutive rejection for this exact title,
				// escalate with a structured comment + stop-retry labels so we
				// don't spam the same failure every retry cycle. GH-4220 (e):
				// shared with the epic/decomposed-parent finalize paths — see
				// recordTitleRejection (title_rejection.go).
				r.recordTitleRejection(ctx, task, result)

				r.reportProgress(task.ID, "PR Failed", 100, result.Error)
				return result, nil
			}
			// Title accepted — clear any prior rejection bookkeeping for this task.
			r.clearTitleRejectionState(task)
			prTitle := fmt.Sprintf("%s: %s", task.ID, normalizedTitle)

			// Route PR/MR creation through adapter-specific creator when available
			var prURL string
			// M7 4d.4: SDK-managed github repos register a per-repo creator at
			// startup; everything else keeps its existing path (shared prCreator
			// slot for non-github adapters, gh CLI for github).
			// GH-5583: a project-keyed registration (per-project `gitlab:`
			// block) is resolved first, ahead of the source-adapter ladder.
			creator, creatorKind := r.resolvePRCreator(task)
			log.Info("PR creator resolved", slog.String("task_id", task.ID), slog.String("kind", creatorKind))
			// GH-5891: the finalize window re-derived after the evidence step below
			// is assigned to this scope's ctx (not shadowed inside the creator
			// branches), so the post-PR tail — task-completed webhook, main sync and
			// learning record — runs on it too instead of the task ctx the evidence
			// step may have run past. It cannot be derived any earlier: evidence is
			// what blows the deadline.
			var prCreateCancel context.CancelFunc
			if creatorKind == prCreatorKindGitHubSDK {
				issueNum := strings.TrimPrefix(task.ID, "GH-")
				prBody := fmt.Sprintf("## Summary\n\nAutomated PR created by Pilot for task %s.\n\nCloses #%s%s\n\n## Changes\n\n%s", task.ID, issueNum, extraFixesKeyword(task.Description, issueNum), task.Description)
				prBody, evidenceErr := r.appendAcceptanceEvidence(ctx, task, git.ProjectPath(), prBody, result.QualityGates, prePREvidence)
				if failEvidenceLeftChanged(evidenceErr, true) {
					return result, nil
				}
				prBody += RenderPrePRReviewSection(result.PrePRReview) // TASK-620
				// GH-5867: evidence runs on its own budget ctx, so the task deadline may have
				// blown meanwhile. Re-derive the finalize window right before PR/MR creation
				// so CreatePR and the recovery ref get a live ctx (a real cancellation is
				// not extended).
				ctx, prCreateCancel = finalizeCtx(ctx, r.finalizeTimeout())
				defer prCreateCancel()
				var createErr error
				for attempt := 1; attempt <= prCreateRetryAttempts; attempt++ {
					prURL, createErr = creator.CreatePR(ctx, task.Branch, baseBranch, prTitle, prBody)
					if createErr == nil {
						break
					}
					if attempt < prCreateRetryAttempts {
						log.Warn("PR creation failed (SDK), retrying",
							slog.String("task_id", task.ID),
							slog.Int("attempt", attempt),
							slog.Int("max_attempts", prCreateRetryAttempts),
							slog.Any("error", createErr),
						)
						time.Sleep(prCreateRetryDelay)
					}
				}
				if createErr != nil {
					result.Success = false
					result.Error = formatGitStepFailureWithRecovery(ctx, git, "pr-create", prCreateRetryAttempts, createErr, task.ID, task.Branch, result.CommitSHA)
					r.reportProgress(task.ID, "PR Failed", 100, result.Error)
					return result, nil
				}
			} else if creatorKind == prCreatorKindProject || creatorKind == prCreatorKindShared {
				// Non-GitHub adapter or project-keyed creator: use PRCreator (e.g., GitLab MR API)
				// Include "Closes #N" keyword so GitLab auto-closes the source issue on merge.
				// GH-5191: deliberately skip extraFixesKeyword here — it emits
				// GitHub closing-keyword syntax ("Fixes #N"), and any extra
				// issue numbers named in the description aren't guaranteed to
				// be same-project GitLab IIDs (or valid at all for whatever
				// non-GitHub adapter is wired to r.prCreator).
				// GH-5583: on the project-keyed path "Closes #" is emitted only
				// for gitlab-sourced tasks (see mrSourceSuffix).
				prBody := fmt.Sprintf("## Summary\n\nAutomated MR created by Pilot for task %s.%s\n\n## Changes\n\n%s", task.ID, mrSourceSuffix(task, creatorKind), task.Description)
				prBody, evidenceErr := r.appendAcceptanceEvidence(ctx, task, git.ProjectPath(), prBody, result.QualityGates, prePREvidence)
				if failEvidenceLeftChanged(evidenceErr, true) {
					return result, nil
				}
				prBody += RenderPrePRReviewSection(result.PrePRReview) // TASK-620
				// GH-5867: evidence runs on its own budget ctx, so the task deadline may have
				// blown meanwhile. Re-derive the finalize window right before PR/MR creation
				// so CreatePR and the recovery ref get a live ctx (a real cancellation is
				// not extended).
				ctx, prCreateCancel = finalizeCtx(ctx, r.finalizeTimeout())
				defer prCreateCancel()
				// Retry MR creation before giving up (GH-3785): the branch is
				// already pushed at this point, so a transient API failure here
				// must not strand delivered commits behind a bare error.
				var createErr error
				for attempt := 1; attempt <= prCreateRetryAttempts; attempt++ {
					prURL, createErr = creator.CreatePR(ctx, task.Branch, baseBranch, prTitle, prBody)
					if createErr == nil {
						break
					}
					if attempt < prCreateRetryAttempts {
						log.Warn("MR creation failed, retrying",
							slog.String("task_id", task.ID),
							slog.Int("attempt", attempt),
							slog.Int("max_attempts", prCreateRetryAttempts),
							slog.Any("error", createErr),
						)
						time.Sleep(prCreateRetryDelay)
					}
				}
				if createErr != nil {
					result.Success = false
					result.Error = formatGitStepFailureWithRecovery(ctx, git, "mr-create", prCreateRetryAttempts, createErr, task.ID, task.Branch, result.CommitSHA)
					r.reportProgress(task.ID, "MR Failed", 100, result.Error)
					return result, nil
				}
			} else {
				// GitHub: use gh CLI with auto-close keyword
				issueNum := strings.TrimPrefix(task.ID, "GH-")
				prBody := fmt.Sprintf("## Summary\n\nAutomated PR created by Pilot for task %s.\n\nCloses #%s%s\n\n## Changes\n\n%s", task.ID, issueNum, extraFixesKeyword(task.Description, issueNum), task.Description)
				prBody, evidenceErr := r.appendAcceptanceEvidence(ctx, task, git.ProjectPath(), prBody, result.QualityGates, prePREvidence)
				if failEvidenceLeftChanged(evidenceErr, true) {
					return result, nil
				}
				prBody += RenderPrePRReviewSection(result.PrePRReview) // TASK-620
				// GH-5867: evidence runs on its own budget ctx, so the task deadline may have
				// blown meanwhile. Re-derive the finalize window right before PR/MR creation
				// so CreatePR and the recovery ref get a live ctx (a real cancellation is
				// not extended).
				ctx, prCreateCancel = finalizeCtx(ctx, r.finalizeTimeout())
				defer prCreateCancel()
				// Retry PR creation before giving up (GH-3785): same rationale as
				// the MR-creator branch above — the branch is already pushed.
				var createErr error
				for attempt := 1; attempt <= prCreateRetryAttempts; attempt++ {
					prURL, createErr = git.CreatePR(ctx, prTitle, prBody, baseBranch)
					if createErr == nil {
						break
					}
					if attempt < prCreateRetryAttempts {
						log.Warn("PR creation failed, retrying",
							slog.String("task_id", task.ID),
							slog.Int("attempt", attempt),
							slog.Int("max_attempts", prCreateRetryAttempts),
							slog.Any("error", createErr),
						)
						time.Sleep(prCreateRetryDelay)
					}
				}
				if createErr != nil {
					result.Success = false
					result.Error = formatGitStepFailureWithRecovery(ctx, git, "pr-create", prCreateRetryAttempts, createErr, task.ID, task.Branch, result.CommitSHA)
					r.reportProgress(task.ID, "PR Failed", 100, result.Error)
					return result, nil
				}
			}

			result.PRUrl = prURL
			log.Info("Pull request created", slog.String("pr_url", prURL))
			// TASK-620: label and ledger row for the pre-PR verdict, best-effort.
			r.publishPrePRReview(ctx, task, git.ProjectPath(), prURL, result.PrePRReview)
			r.reportProgress(task.ID, "Completed", 100, fmt.Sprintf("PR created: %s", prURL))
			r.saveLogEntry(task.LogExecutionID(), "info", "PR created: "+prURL)
			// GH-3846: record the PR-created milestone to the execution-events audit trail.
			r.recordExecutionEvent(task.LogExecutionID(), memory.StagePRCreated, "pr created: "+prURL)

			// Update recording with PR info
			if recorder != nil {
				recorder.SetPRUrl(prURL)
			}
		} else {
			r.reportProgress(task.ID, "Completed", 100, "Task completed successfully")
		}

		// GH-5891: ctx here is the finalize window re-derived after the evidence
		// step (see prCreateCancel above), so the webhook, main sync and learning
		// record below no longer run on a task ctx whose deadline blew meanwhile.
		tailCtx = ctx

		// GH-1599: Log task completed milestone
		completedMsg := "Task completed successfully"
		if result.PrePRReview != nil && result.PrePRReview.Verdict != "" {
			completedMsg += "; Pre-PR review: " + string(result.PrePRReview.Verdict)
			if fix := result.PrePRReview.Fix; fix != nil {
				completedMsg += " (fix: " + string(fix.Status) + ")"
			}
		}
		r.saveLogEntry(task.LogExecutionID(), "info", completedMsg)

		// Emit task completed event
		r.emitAlertEvent(AlertEvent{
			Type:      AlertEventTypeTaskCompleted,
			TaskID:    task.ID,
			TaskTitle: task.Title,
			Project:   task.ProjectPath,
			Metadata: map[string]string{
				"duration_ms": fmt.Sprintf("%d", duration.Milliseconds()),
				"pr_url":      result.PRUrl,
			},
			Timestamp: time.Now(),
		})

		// Dispatch webhook for task completed
		r.dispatchWebhook(ctx, webhooks.EventTaskCompleted, webhooks.TaskCompletedData{
			TaskID:    task.ID,
			Title:     task.Title,
			Project:   task.ProjectPath,
			Duration:  duration,
			PRCreated: result.PRUrl != "",
			PRURL:     result.PRUrl,
		})

		// Finish recording with completed status
		if recorder != nil {
			recorder.SetCommitSHA(result.CommitSHA)
			recorder.SetModel(result.ModelName)
			recorder.SetNavigator(state.hasNavigator)
			if finErr := recorder.Finish("completed"); finErr != nil {
				log.Warn("Failed to finish recording", slog.Any("error", finErr))
			} else {
				log.Info("Recording saved", slog.String("recording_id", recorder.GetRecordingID()))
			}
		}

		// Sync Navigator index (GH-57) - update DEVELOPMENT-README.md
		if state.hasNavigator {
			r.updateNavigatorDocsAfterTask(log, task, result, state.modifiedFiles, executionPath)
		}

		// GH-1018: Sync main branch with origin after task completion
		// This prevents local/remote divergence over time
		if r.config != nil && r.config.SyncMainAfterTask {
			if syncErr := r.syncMainBranch(ctx, task.ProjectPath); syncErr != nil {
				log.Warn("Failed to sync main branch", slog.Any("error", syncErr))
			}
		}

		// GH-1065: Store experiential memory after successful task completion
		if r.knowledge != nil {
			projectID := "pilot" // Default fallback
			if task.ProjectPath != "" {
				projectID = filepath.Base(task.ProjectPath)
			}

			// Enrich content with execution metrics
			content := fmt.Sprintf(
				"Completed %s: %s. Modified %d files. Duration: %v. Model: %s.",
				task.ID, task.Title, result.FilesChanged, duration, result.ModelName,
			)
			if result.IntentWarning != "" {
				content += fmt.Sprintf(" Intent warning: %s.", result.IntentWarning)
			}

			// Enrich context with branch, PR URL, and cost
			contextStr := fmt.Sprintf("Branch: %s, Cost: $%.2f",
				task.Branch, result.EstimatedCostUSD)
			if result.PRUrl != "" {
				contextStr += fmt.Sprintf(", PR: %s", result.PRUrl)
			}

			memory := &memory.Memory{
				Type:       memory.MemoryTypeLearning,
				Content:    content,
				Context:    contextStr,
				Confidence: 1.0,
				ProjectID:  projectID,
			}

			if addErr := r.knowledge.AddMemory(memory); addErr != nil {
				log.Warn("Failed to store task completion memory", slog.Any("error", addErr))
			} else {
				log.Debug("Stored task completion memory", slog.String("task_id", task.ID))
			}
		}
	}

	// GH-1813: Record execution outcome for pattern learning (self-improvement)
	r.recordLearning(tailCtx, task, result)

	// GH-2015: Record execution into knowledge graph for cross-project learnings
	r.recordGraphLearning(task, result)

	// GH-1991: Record outcome for model routing escalation
	r.recordOutcome(task, result, complexity, duration)

	return result, nil
}

// registerExecCancel pushes cancel onto taskID's stack as a way to abort an
// in-flight executeWithOptions call. GH-5400. A stack (not a single slot)
// because a nested call with the same task ID (GH-5409, see the execCancel
// field doc) must not clobber an outer call's entry. Guarded by mu alongside
// running/execCancel.
func (r *Runner) registerExecCancel(taskID string, cancel context.CancelFunc) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.execCancel == nil {
		r.execCancel = make(map[string][]context.CancelFunc)
	}
	r.execCancel[taskID] = append(r.execCancel[taskID], cancel)
}

// unregisterExecCancel pops taskID's most-recently-registered cancel func
// once its executeWithOptions call returns. GH-5400/GH-5409: only the top of
// the stack is removed, so a still-in-flight OUTER call's entry survives a
// nested inner call with the same task ID (see the execCancel field doc).
//
// GH-5415: this is also the safety net for declinedCancel. CancelDeclined
// stashes a reason for executeWithOptions's error path to consume via
// takeDeclinedCancelReason, but that consumption only happens on the
// err != nil branch — if the backend races the cancel and returns err == nil
// (subprocess finished cleanly just before the cancel landed, or the backend
// swallows the ctx cancellation), the reason is never taken and would
// otherwise survive in the map. The NEXT genuine failure of the same task ID
// (a retry generation, a re-pick, a decomposed subtask sharing the parent
// ID) would then be misclassified as "declined" instead of "failed". Clear
// it unconditionally here — once this execution's defer runs, no later,
// unrelated run of the same task ID may inherit its decline reason.
func (r *Runner) unregisterExecCancel(taskID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.declinedCancel, taskID)
	stack := r.execCancel[taskID]
	if len(stack) <= 1 {
		delete(r.execCancel, taskID)
		return
	}
	r.execCancel[taskID] = stack[:len(stack)-1]
}

// Cancel terminates a running task, aborting its execution and killing its
// Claude Code process. Returns an error if the task is not currently running.
//
// GH-5400: prefers the execCancel context-cancel path (registered by
// executeWithOptions for every real execution, including sub-tasks/decomposed
// children) over the legacy running exec.Cmd map, which nothing in the
// current backend path (ClaudeCodeBackend et al.) ever populates — see the
// execCancel field doc for why that map alone was never sufficient. Canceling
// the execCtx propagates into backendExecute's ctx and from there into
// exec.CommandContext, which SIGKILLs the whole process group via the
// cmd.Cancel override in backend_claudecode.go, so this still kills the
// subprocess, not just the Go-level call.
func (r *Runner) Cancel(taskID string) error {
	// GH-5927: a cancelled fix task will never open the PR its borrowed-branch
	// entry exists for; leaving it would let a later PR on that branch be
	// adopted under the cancelled issue.
	r.ForgetBorrowedBranch(taskID)
	r.mu.Lock()
	stack := r.execCancel[taskID]
	cmd, cmdOK := r.running[taskID]
	r.mu.Unlock()

	if len(stack) > 0 {
		// GH-5409: cancel the innermost (most recently registered) call —
		// for a nested executeWithOptions invocation this is the one
		// actually still doing work; in the common non-nested case it's
		// simply the only entry.
		stack[len(stack)-1]()
		return nil
	}

	if !cmdOK {
		return fmt.Errorf("task %s is not running", taskID)
	}

	// GH-4503: signal the whole process group, not just the tracked PID, so
	// backgrounded grandchildren die with it.
	return killProcessGroup(cmd, syscall.SIGKILL)
}

// CancelDeclined aborts taskID's in-flight execution the same way Cancel
// does, but records reason first so executeWithOptions's error path (via
// takeDeclinedCancelReason) classifies the resulting ctx cancellation as a
// decline, not a generic failure. GH-5409: a spec-guard decline landing
// after dispatch but before a PR exists means the work should stop, but it
// is not a code failure — TerminalStatus must report "declined" so
// pilot-failed never stacks on top of pilot-needs-clarification. Callers
// (e.g. SaveDeclinedExecutionRecord) must first confirm no PR already
// exists for this task (Controller.HasActivePRForTask) — once a PR exists
// the work is real and must not be canceled at all.
func (r *Runner) CancelDeclined(taskID, reason string) error {
	r.mu.Lock()
	if r.declinedCancel == nil {
		r.declinedCancel = make(map[string]string)
	}
	r.declinedCancel[taskID] = reason
	r.mu.Unlock()

	if err := r.Cancel(taskID); err != nil {
		// Not running (already finished or never started) — nothing to
		// classify, so don't leave a stale reason behind for a future,
		// unrelated run of the same task ID.
		r.mu.Lock()
		delete(r.declinedCancel, taskID)
		r.mu.Unlock()
		return err
	}
	return nil
}

// takeDeclinedCancelReason returns and clears the decline reason recorded
// for taskID by CancelDeclined, if any. GH-5409.
func (r *Runner) takeDeclinedCancelReason(taskID string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	reason, ok := r.declinedCancel[taskID]
	if ok {
		delete(r.declinedCancel, taskID)
	}
	return reason, ok
}

// borrowedBranchRecord captures the branch/origin-PR pair a task was
// dispatched with when resolveAutopilotFixBranch (cmd/pilot/handlers.go) put
// it on another issue's branch instead of its own default
// "pilot/<taskID>" branch — GH-5421.
type borrowedBranchRecord struct {
	branch     string
	fromPR     int
	recordedAt time.Time
}

// borrowedBranchTTL bounds how long an unconsumed borrowedBranch entry can
// survive — GH-5425. FixIssueForBranch deletes an entry the instant it
// consumes it (see that method's doc), so this TTL only matters for entries
// that are never consumed at all: the recording task declined, failed, or
// otherwise ended without ever opening a PR on the borrowed branch. Without
// it such an entry would linger forever (the pre-GH-5425 behavior), and a
// later, unrelated PR pushed to the same branch (a manual push, or a fresh
// re-run of the origin issue) would be mis-attributed to that long-dead fix
// issue by a subsequent reconciler sweep. Six hours is generous relative to
// a normal task's runtime (minutes) plus the 60s reconciler tick, while still
// bounding the mis-attribution window to hours instead of indefinitely.
const borrowedBranchTTL = 6 * time.Hour

// RecordBorrowedBranch records that taskID's dispatch put it on branch
// (named after a different, origin issue), continuing origin PR fromPR —
// GH-5421. The primary caller (handlers.go, at dispatch time) should only
// record when fromPR > 0 and branch differs from taskID's own default
// branch, since fromPR > 0 is what githubOnPRCreatedHandler's BorrowedBranch
// gate (poller_github.go) requires to route a brand-new PR-created event
// through OnPRCreatedForFixIssue. GH-5432: evictPersistFailedPR
// (internal/autopilot/controller.go) is a second caller that re-records an
// entry consumed only by FixIssueForBranch's destructive read (the
// reconciler's orphan-PR sweep) — that path never inspects fromPR, so it
// deliberately passes 0 when the origin PR number isn't available at
// eviction time; see the call site for why that is still correct there. See
// the borrowedBranch field doc for the in-memory-only lifetime, the TTL
// fallback, and why entries are not cleared on unregister.
func (r *Runner) RecordBorrowedBranch(taskID, branch string, fromPR int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.borrowedBranch == nil {
		r.borrowedBranch = make(map[string]borrowedBranchRecord)
	}
	if r.borrowedBranchByBranch == nil {
		r.borrowedBranchByBranch = make(map[string]string)
	}
	// A task ID borrows at most one branch at a time — drop any stale
	// reverse-index entry for its previously recorded branch first, so
	// FixIssueForBranch never returns this task ID for a branch it no
	// longer runs on.
	if prev, ok := r.borrowedBranch[taskID]; ok && prev.branch != branch {
		if r.borrowedBranchByBranch[prev.branch] == taskID {
			delete(r.borrowedBranchByBranch, prev.branch)
		}
	}
	r.borrowedBranch[taskID] = borrowedBranchRecord{branch: branch, fromPR: fromPR, recordedAt: time.Now()}
	r.borrowedBranchByBranch[branch] = taskID
}

// touchBorrowedBranchStart re-stamps taskID's borrowed-branch entry (if any)
// with recordedAt = now — GH-5430. RecordBorrowedBranch is called at dispatch
// time (cmd/pilot/handlers.go), before the task is admitted into the queue,
// so borrowedBranchTTL's clock previously started counting down queue wait
// time as well as run time. A fix task that waits in the queue, or itself
// runs, for more than six hours would then reach the PR-created hook with an
// entry the TTL already treats as expired, falling back to the guarded
// OnPRCreated path and dropping the registration — the same GH-5421 shape
// this whole registry exists to fix, now specifically for long-queued or
// long-running tasks (PR #5427 follow-up gap #2). Called once execution
// transitions from queued to running (executeWithOptions), the one moment the
// runner reliably observes that boundary. A no-op if taskID never recorded a
// borrowed branch.
func (r *Runner) touchBorrowedBranchStart(taskID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.borrowedBranch[taskID]
	if !ok {
		return
	}
	rec.recordedAt = time.Now()
	r.borrowedBranch[taskID] = rec
}

// ForgetBorrowedBranch drops taskID's borrowed-branch entry (and its reverse
// index) if it has one — GH-5927. Called when the fix issue behind the entry
// is closed, declined at pre-flight, cancelled or unlabeled: the task will
// never open the PR the entry exists to attribute, and a PR that later
// appears on the same branch (a reopened PR, a manual push) must not be
// adopted under that dead fix issue. A no-op when taskID recorded nothing.
func (r *Runner) ForgetBorrowedBranch(taskID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.borrowedBranch[taskID]
	if !ok {
		return
	}
	delete(r.borrowedBranch, taskID)
	if r.borrowedBranchByBranch[rec.branch] == taskID {
		delete(r.borrowedBranchByBranch, rec.branch)
	}
}

// BorrowedBranch returns the borrowed branch/origin-PR recorded for taskID by
// RecordBorrowedBranch, if any — GH-5421. Deliberately a non-destructive peek
// (unlike FixIssueForBranch): the SDK poller can redeliver the same
// PRCreatedEvent, and a destructive read here would break that retry by
// silently falling through to the plain OnPRCreated path on redelivery. An
// entry older than borrowedBranchTTL is treated as expired and pruned —
// GH-5425.
func (r *Runner) BorrowedBranch(taskID string) (branch string, fromPR int, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	rec, ok := r.borrowedBranch[taskID]
	if !ok {
		return "", 0, false
	}
	if time.Since(rec.recordedAt) > borrowedBranchTTL {
		delete(r.borrowedBranch, taskID)
		if r.borrowedBranchByBranch[rec.branch] == taskID {
			delete(r.borrowedBranchByBranch, rec.branch)
		}
		return "", 0, false
	}
	return rec.branch, rec.fromPR, true
}

// BorrowedBranches returns every unexpired branch in the borrowed-branch
// registry — GH-6181. A non-destructive listing (unlike FixIssueForBranch) for
// the autopilot stale-branch sweep, which must not delete a branch a fix issue
// is still recorded as continuing.
func (r *Runner) BorrowedBranches() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.borrowedBranch))
	for _, rec := range r.borrowedBranch {
		if time.Since(rec.recordedAt) <= borrowedBranchTTL {
			out = append(out, rec.branch)
		}
	}
	return out
}

// FixIssueForBranch returns the fix-issue number of the task currently
// recorded (via RecordBorrowedBranch) as running on branch, if any —
// GH-5421. Used by the autopilot reconciler (Controller.reconcileOrphanPRs)
// to avoid re-homing an untracked PR under a closed origin issue when a fix
// issue actually drove that branch. Task IDs are expected in "GH-<N>" form
// (cmd/pilot's GitHub task ID convention); any other form yields ok=false
// since there is no issue number to report.
//
// GH-5425: unlike BorrowedBranch, a successful match here is destructive —
// the entry is deleted before returning. From this method's caller's
// perspective (the reconciler), this lookup IS the PR-created hook firing
// for the task: the caller is about to register the orphan PR under
// fixIssue, which makes that PR number tracked from then on, so no later
// reconciler tick will consult this branch/task pairing again. Deleting here
// — rather than waiting on the recording task's own terminal-state signal —
// sidesteps the ordering problem documented on the borrowedBranch field: that
// signal unavoidably fires before any PR-created hook has run, so a
// terminal-state delete would erase the record before this lookup, the one
// hook that actually needs it, ever ran. A match older than borrowedBranchTTL
// is instead treated as an expired, never-consumed entry: also deleted, but
// reported as not found.
func (r *Runner) FixIssueForBranch(branch string) (fixIssue int, ok bool) {
	fixIssue, _, ok = r.ConsumeBorrowedBranch(branch)
	return fixIssue, ok
}

// ConsumeBorrowedBranch is FixIssueForBranch that also reports the origin PR
// number the entry was recorded with (RecordBorrowedBranch's fromPR), so a
// caller that has to put a consumed entry back can re-record it unchanged —
// GH-5937. Same destructive-read and TTL semantics as FixIssueForBranch.
func (r *Runner) ConsumeBorrowedBranch(branch string) (fixIssue, fromPR int, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	taskID, found := r.borrowedBranchByBranch[branch]
	if !found {
		return 0, 0, false
	}
	rec, recOK := r.borrowedBranch[taskID]
	if !recOK {
		// Reverse index pointed at a taskID with no forward record. Should
		// not happen — RecordBorrowedBranch keeps both in lockstep — but
		// clean up the dangling reverse entry defensively.
		delete(r.borrowedBranchByBranch, branch)
		return 0, 0, false
	}
	expired := time.Since(rec.recordedAt) > borrowedBranchTTL
	if _, err := fmt.Sscanf(taskID, "GH-%d", &fixIssue); err != nil || expired {
		// Either the task ID can't name an issue (nothing to report), or the
		// entry is stale and was never consumed within the TTL — in both
		// cases delete it so it stops accumulating (GH-5425) and report not
		// found.
		delete(r.borrowedBranch, taskID)
		delete(r.borrowedBranchByBranch, branch)
		return 0, 0, false
	}
	delete(r.borrowedBranch, taskID)
	delete(r.borrowedBranchByBranch, branch)
	return fixIssue, rec.fromPR, true
}

// recordLearning records the execution outcome for pattern learning.
// It is non-fatal — errors are logged but do not affect the execution result.
func (r *Runner) recordLearning(ctx context.Context, task *Task, result *ExecutionResult) {
	if r.learningLoop == nil {
		return
	}
	statusStr := "completed"
	if result.Declined {
		statusStr = "declined"
	} else if !result.Success {
		// Distinguish stalled from generic failure for pattern learning.
		if strings.Contains(result.Error, "session stalled") {
			statusStr = "stalled"
		} else {
			statusStr = "failed"
		}
	}
	exec := &memory.Execution{
		// GH-3764: ID must be the dispatcher-assigned execution UUID, not task.ID —
		// LearningLoop.RecordExecution feeds this into pattern_feedback.execution_id
		// (internal/memory/feedback.go:80), which has an FK to executions(id). task.ID
		// (e.g. "GH-3714") never matches that PK, so the FK could never resolve.
		ID:           task.LogExecutionID(),
		TaskID:       task.ID,
		ProjectPath:  task.ProjectPath,
		Status:       statusStr,
		Output:       result.Output,
		Error:        result.Error,
		DurationMs:   result.Duration.Milliseconds(),
		PRUrl:        result.PRUrl,
		CommitSHA:    result.CommitSHA,
		TokensInput:  result.TokensInput,
		TokensOutput: result.TokensOutput,
		FilesChanged: result.FilesChanged,
		ModelName:    result.ModelName,
	}
	// GH-3764 investigation: this call always passes appliedPatterns=nil, so
	// RecordExecution's pattern_feedback insert loop (feedback.go:77) never runs today —
	// the FK path described above is dormant, not actually exercised. When callers start
	// passing real pattern IDs, RecordPatternFeedback (store.go:1605) runs inside a
	// transaction and returns the FK error to learnErr below rather than swallowing it;
	// PRAGMA foreign_keys=ON (store.go:47) makes SQLite enforce it, and it surfaces here
	// as a Warn log, not silently. This exec.ID fix is what makes that FK resolvable once
	// pattern application is wired to pass appliedPatterns.
	if learnErr := r.learningLoop.RecordExecution(ctx, exec, nil); learnErr != nil {
		r.log.Warn("Failed to record execution for learning", slog.Any("error", learnErr))
	}

	// GH-2021: Record per-pattern outcome for contextual confidence tracking
	r.recordPatternOutcomes(task, result)
}

// recordPatternOutcomes records success/failure for each pattern that was applied
// to this task's project+type context. Uses logStore if available.
func (r *Runner) recordPatternOutcomes(task *Task, result *ExecutionResult) {
	if r.logStore == nil {
		return
	}
	taskType := inferTaskType(task)
	model := result.ModelName
	if model == "" {
		// GH-3764: same stale-hardcode bug GH-2428 fixed for execution_metrics —
		// pattern_performance.model (feedback.go RecordPatternOutcome) would
		// otherwise silently mislabel OpenCode/GLM runs as Claude Opus.
		model = r.fallbackModelName()
	}

	// Get patterns linked to this project to record outcomes
	patterns, err := r.logStore.GetCrossPatternsForProject(task.ProjectPath, false)
	if err != nil {
		r.log.Warn("Failed to get patterns for outcome recording", slog.Any("error", err))
		return
	}

	for _, p := range patterns {
		if recErr := r.logStore.RecordPatternOutcome(p.ID, task.ProjectPath, taskType, model, result.Success); recErr != nil {
			r.log.Warn("Failed to record pattern outcome",
				slog.String("pattern_id", p.ID),
				slog.Any("error", recErr),
			)
		}
	}
}

// recordGraphLearning records the execution into the knowledge graph (GH-2015).
// It is non-fatal — errors are logged but do not affect the execution result.
func (r *Runner) recordGraphLearning(task *Task, result *ExecutionResult) {
	if r.knowledgeGraph == nil {
		return
	}
	outcome := "success"
	if !result.Success {
		outcome = "failure"
	}
	// Extract simple patterns from task context
	patterns := extractLearningPatterns(task)
	content := task.Description
	if len(content) > 500 {
		content = content[:500]
	}
	if err := r.knowledgeGraph.AddExecutionLearning(task.Title, content, nil, patterns, outcome); err != nil {
		r.log.Warn("Failed to record graph learning", slog.Any("error", err))
	}
}

// extractLearningPatterns extracts simple pattern hints from a task's title and description.
func extractLearningPatterns(task *Task) []string {
	combined := strings.ToLower(task.Title + " " + task.Description)
	candidates := []string{
		"refactor", "test", "fix", "feature", "api", "database",
		"auth", "webhook", "migration", "config", "ci", "lint",
	}
	var found []string
	for _, c := range candidates {
		if strings.Contains(combined, c) {
			found = append(found, c)
		}
	}
	return found
}

// recordOutcome records the model execution outcome for escalation tracking (GH-1991).
func (r *Runner) recordOutcome(task *Task, result *ExecutionResult, complexity Complexity, duration time.Duration) {
	if r.outcomeTracker == nil {
		return
	}
	outcome := "success"
	if !result.Success {
		outcome = "failure"
	}
	tokens := int(result.TokensInput + result.TokensOutput)
	if err := r.outcomeTracker.RecordOutcome(string(complexity), result.ModelName, outcome, tokens, duration); err != nil {
		r.log.Warn("Failed to record model outcome", slog.Any("error", err))
	}
}

// CancelAll terminates all running subprocesses gracefully.
// It sends SIGTERM to allow processes to clean up, then forcefully kills
// any remaining processes after a 10-second grace period.
// This is called during graceful shutdown to prevent orphaned Claude Code processes.
func (r *Runner) CancelAll() {
	r.mu.Lock()
	// Copy running map to avoid holding lock during signals
	toCancel := make(map[string]*exec.Cmd, len(r.running))
	for id, cmd := range r.running {
		toCancel[id] = cmd
	}
	r.mu.Unlock()

	if len(toCancel) == 0 {
		return
	}

	r.log.Info("Cancelling all running tasks", slog.Int("count", len(toCancel)))

	// Send SIGTERM to all processes for graceful shutdown.
	// GH-4503: signal the whole process group, not just the tracked PID, so
	// backgrounded grandchildren (e.g. Claude Code's Bash tool - GH-4357)
	// get the same chance to shut down cleanly.
	for id, cmd := range toCancel {
		if cmd.Process != nil {
			if err := killProcessGroup(cmd, syscall.SIGTERM); err != nil {
				r.log.Debug("Failed to send SIGTERM", slog.String("task_id", id), slog.Any("error", err))
			} else {
				r.log.Debug("Sent SIGTERM to process", slog.String("task_id", id), slog.Int("pid", cmd.Process.Pid))
			}
		}
	}

	// Wait 10s, then SIGKILL any remaining
	time.AfterFunc(10*time.Second, func() {
		r.mu.Lock()
		remaining := make(map[string]*exec.Cmd, len(r.running))
		for id, cmd := range r.running {
			remaining[id] = cmd
		}
		r.mu.Unlock()

		for id, cmd := range remaining {
			if cmd.Process != nil {
				// GH-4503: signal the whole process group, not just the
				// tracked PID.
				if err := killProcessGroup(cmd, syscall.SIGKILL); err != nil {
					r.log.Debug("Failed to kill process", slog.String("task_id", id), slog.Any("error", err))
				} else {
					r.log.Info("Force killed process after grace period", slog.String("task_id", id), slog.Int("pid", cmd.Process.Pid))
				}
			}
		}
	})
}

// IsRunning reports whether taskID is currently inside executeWithOptions
// (GH-5400: checks execCancel, the map that is actually populated by real
// executions) or has a directly-tracked exec.Cmd in the legacy running map.
func (r *Runner) IsRunning(taskID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if stack, ok := r.execCancel[taskID]; ok && len(stack) > 0 {
		return true
	}
	_, ok := r.running[taskID]
	return ok
}

// recordBackendEvent writes an event's raw stream line to the replay
// recording. A stream line that fans out into several BackendEvents carries
// Raw on the first one only, so an empty Raw is skipped: recording per event
// would duplicate the line and sum its usage once per content block (GH-6210).
func recordBackendEvent(recorder *replay.Recorder, event BackendEvent) error {
	if recorder == nil || event.Raw == "" {
		return nil
	}
	return recorder.RecordEvent(event.Raw)
}

// parseStreamEvent parses a stream-json event and reports progress
// Returns (finalResult, errorMessage) - non-empty when task completes
func (r *Runner) parseStreamEvent(taskID, line string, state *progressState) (string, string) {
	var event StreamEvent
	if err := json.Unmarshal([]byte(line), &event); err != nil {
		// Not valid JSON, skip
		return "", ""
	}

	switch event.Type {
	case "system":
		if event.Subtype == "init" {
			r.reportProgress(taskID, "Started", 5, "Claude Code initialized")
		}

	case "assistant":
		if event.Message != nil {
			for _, block := range event.Message.Content {
				switch block.Type {
				case "tool_use":
					r.handleToolUse(taskID, block.Name, block.Input, state)
				case "text":
					// Parse Navigator-specific patterns from text
					r.parseNavigatorPatterns(taskID, block.Text, state)
				}
			}
		}

	case "user":
		// Tool results - parse for commit SHAs
		if event.ToolUseResult != nil {
			var toolResult ToolResultContent
			if err := json.Unmarshal(event.ToolUseResult, &toolResult); err == nil {
				// Extract commit SHA from git commit output
				// Pattern: "[branch abc1234] commit message" or "[main abc1234] message"
				extractCommitSHA(toolResult.Content, state)
			}
		}

	case "result":
		// Capture final usage stats from result event
		if event.Usage != nil {
			state.tokensInput += event.Usage.InputTokens
			state.tokensOutput += event.Usage.OutputTokens
			state.cacheCreationInputTokens += event.Usage.CacheCreationInputTokens
			state.cacheCreation1hTokens += event.Usage.CacheCreation1hInputTokens()
			state.cacheReadInputTokens += event.Usage.CacheReadInputTokens
		}
		state.addReportedCost(event.TotalCostUSD)
		if event.Model != "" {
			state.modelName = event.Model
		}
		r.log.Debug("Stream result received",
			slog.String("task_id", taskID),
			slog.Bool("is_error", event.IsError),
			slog.String("model", event.Model),
		)
		if event.IsError {
			r.log.Warn("Claude Code returned error", slog.String("task_id", taskID), slog.String("error", event.Result))
			return "", event.Result
		}
		return event.Result, ""
	}

	// Capture model name before reporting tokens so the callback receives the correct model.
	if event.Model != "" && state.modelName == "" {
		state.modelName = event.Model
	}
	// Track usage from any event with usage info
	if event.Usage != nil {
		state.tokensInput += event.Usage.InputTokens
		state.tokensOutput += event.Usage.OutputTokens
		state.cacheCreationInputTokens += event.Usage.CacheCreationInputTokens
		state.cacheCreation1hTokens += event.Usage.CacheCreation1hInputTokens()
		state.cacheReadInputTokens += event.Usage.CacheReadInputTokens
		// Report token usage to callbacks (e.g., dashboard)
		r.reportTokens(taskID, state.tokensInput, state.tokensOutput, state.modelName)
	}

	return "", ""
}

// processBackendEvent handles events from any backend and updates progress state.
// This is the unified event handler that works with both Claude Code and OpenCode.
func (r *Runner) processBackendEvent(taskID string, event BackendEvent, state *progressState) {
	// Track token usage
	state.tokensInput += event.TokensInput
	state.tokensOutput += event.TokensOutput
	state.cacheCreationInputTokens += event.CacheCreationInputTokens
	state.cacheCreation1hTokens += event.CacheCreation1hInputTokens
	state.cacheReadInputTokens += event.CacheReadInputTokens
	state.addReportedCost(event.ReportedCostUSD)
	if event.Model != "" {
		state.modelName = event.Model
	}

	// Report token usage to callbacks (e.g., dashboard)
	if event.TokensInput > 0 || event.TokensOutput > 0 {
		r.reportTokens(taskID, state.tokensInput, state.tokensOutput, state.modelName)
	}

	// GH-539: Check per-task token/duration limit on each event
	if r.tokenLimitCheck != nil && !state.budgetExceeded {
		if !r.tokenLimitCheck(taskID, event.TokensInput, event.TokensOutput) {
			state.budgetExceeded = true
			state.budgetReason = fmt.Sprintf("per-task limit exceeded at %d input + %d output tokens",
				state.tokensInput, state.tokensOutput)
			r.log.Warn("Per-task budget limit exceeded, cancelling execution",
				slog.String("task_id", taskID),
				slog.Int64("input_tokens", state.tokensInput),
				slog.Int64("output_tokens", state.tokensOutput),
			)
			if state.budgetCancel != nil {
				state.budgetCancel()
			}
			return // Skip further event processing
		}
	}

	switch event.Type {
	case EventTypeInit:
		// GH-1265: Capture session ID for resume in the review-fix round
		if event.SessionID != "" {
			state.sessionID = event.SessionID
		}
		r.reportProgress(taskID, "Started", 5, event.Message)

	case EventTypeText:
		// Parse Navigator-specific patterns from text
		if event.Message != "" {
			r.parseNavigatorPatterns(taskID, event.Message, state)
		}

	case EventTypeToolUse:
		r.handleToolUse(taskID, event.ToolName, event.ToolInput, state)

	case EventTypeToolResult:
		// Extract commit SHA from tool output
		if event.ToolResult != "" {
			extractCommitSHA(event.ToolResult, state)
		}

	case EventTypeResult:
		r.log.Debug("Backend result received",
			slog.String("task_id", taskID),
			slog.Bool("is_error", event.IsError),
		)

	case EventTypeError:
		r.log.Warn("Backend error", slog.String("task_id", taskID), slog.String("error", event.Message))

	case EventTypeProgress:
		// Progress events may contain phase information
		if event.Phase != "" {
			r.handleNavigatorPhase(taskID, event.Phase, state)
		}
	}
}

// parseNavigatorPatterns detects Navigator-specific progress signals from text
func (r *Runner) parseNavigatorPatterns(taskID, text string, state *progressState) {
	// Try structured signal parser v2 first (GH-960)
	if r.signalParser != nil {
		signals := r.signalParser.ParseSignals(text)
		if len(signals) > 0 {
			r.handleStructuredSignals(taskID, signals, state)
			return
		}
	}

	// Fall back to legacy string-based parsing for backward compatibility
	// Navigator Session Started
	if strings.Contains(text, "Navigator Session Started") {
		state.hasNavigator = true
		r.reportProgress(taskID, "Navigator", 10, "Navigator session started")
		return
	}

	// Navigator Status Block - extract phase and progress
	if strings.Contains(text, "NAVIGATOR_STATUS") {
		state.hasNavigator = true
		r.parseNavigatorStatusBlock(taskID, text, state)
		return
	}

	// Phase transitions
	if strings.Contains(text, "PHASE:") && strings.Contains(text, "→") {
		// Extract phase from "PHASE: X → Y" pattern
		if idx := strings.Index(text, "→"); idx != -1 {
			after := strings.TrimSpace(text[idx+3:]) // Skip "→ "
			if newline := strings.Index(after, "\n"); newline != -1 {
				after = after[:newline]
			}
			phase := strings.TrimSpace(after)
			if phase != "" {
				r.handleNavigatorPhase(taskID, phase, state)
			}
		}
		return
	}

	// Workflow check - indicates task analysis
	if strings.Contains(text, "WORKFLOW CHECK") {
		if state.phase != "Analyzing" {
			state.phase = "Analyzing"
			r.reportProgress(taskID, "Analyzing", 12, "Workflow check...")
		}
		return
	}

	// Task Mode
	if strings.Contains(text, "TASK MODE ACTIVATED") {
		r.reportProgress(taskID, "Task Mode", 15, "Task mode activated")
		return
	}

	// Completion signals
	if strings.Contains(text, "LOOP COMPLETE") || strings.Contains(text, "TASK MODE COMPLETE") {
		state.exitSignal = true
		r.reportProgress(taskID, "Completing", 95, "Task complete signal received")
		return
	}

	// EXIT_SIGNAL detection
	if strings.Contains(text, "EXIT_SIGNAL: true") || strings.Contains(text, "EXIT_SIGNAL:true") {
		state.exitSignal = true
		r.reportProgress(taskID, "Finishing", 92, "Exit signal detected")
		return
	}

	// Stagnation detection
	if strings.Contains(text, "STAGNATION DETECTED") {
		r.reportProgress(taskID, "Stalled", 0, "Navigator detected stagnation")
		return
	}
}

// parseNavigatorStatusBlock extracts progress from Navigator status block
func (r *Runner) parseNavigatorStatusBlock(taskID, text string, state *progressState) {
	// Extract Phase: from status block
	if idx := strings.Index(text, "Phase:"); idx != -1 {
		line := text[idx:]
		if newline := strings.Index(line, "\n"); newline != -1 {
			line = line[:newline]
		}
		phase := strings.TrimSpace(strings.TrimPrefix(line, "Phase:"))
		if phase != "" {
			r.handleNavigatorPhase(taskID, phase, state)
		}
	}

	// Extract Progress: percentage
	if idx := strings.Index(text, "Progress:"); idx != -1 {
		line := text[idx:]
		if newline := strings.Index(line, "\n"); newline != -1 {
			line = line[:newline]
		}
		// Parse "Progress: 45%" or similar
		line = strings.TrimPrefix(line, "Progress:")
		line = strings.TrimSpace(line)
		line = strings.TrimSuffix(line, "%")
		if pct, err := strconv.Atoi(strings.TrimSpace(line)); err == nil {
			// Clamp progress to valid range (GH-941)
			if pct < 0 {
				r.log.Warn("Legacy parser: clamping negative progress",
					slog.String("task_id", taskID),
					slog.Int("original", pct),
				)
				pct = 0
			}
			if pct > 100 {
				r.log.Warn("Legacy parser: clamping progress > 100",
					slog.String("task_id", taskID),
					slog.Int("original", pct),
				)
				pct = 100
			}
			state.navProgress = pct
		}
	}

	// Extract Iteration
	if idx := strings.Index(text, "Iteration:"); idx != -1 {
		line := text[idx:]
		if newline := strings.Index(line, "\n"); newline != -1 {
			line = line[:newline]
		}
		// Parse "Iteration: 2/5" format
		line = strings.TrimPrefix(line, "Iteration:")
		if slash := strings.Index(line, "/"); slash != -1 {
			if iter, err := strconv.Atoi(strings.TrimSpace(line[:slash])); err == nil {
				state.navIteration = iter
			}
		}
	}
}

// handleStructuredSignals processes v2 structured pilot signals (GH-960)
func (r *Runner) handleStructuredSignals(taskID string, signals []PilotSignal, state *progressState) {
	if len(signals) == 0 {
		return
	}

	// Mark as having Navigator
	state.hasNavigator = true

	// GH-4964: capture an explicit no_op+reason exit signal so the runner can
	// treat it as decline evidence later. Never inferred from the bare
	// mandatory exit signal — see SignalParser.NoOpExitReason.
	if r.signalParser != nil {
		if reason, ok := r.signalParser.NoOpExitReason(signals); ok {
			state.exitSignalNoOp = true
			state.exitSignalReason = reason
		}
	}

	// Process signals in order
	for _, signal := range signals {
		r.log.Debug("Processing structured signal",
			slog.String("task_id", taskID),
			slog.String("type", signal.Type),
			slog.String("phase", signal.Phase),
			slog.Int("progress", signal.Progress),
		)

		switch signal.Type {
		case SignalTypeStatus:
			// Update phase if provided
			if signal.Phase != "" {
				r.handleNavigatorPhase(taskID, signal.Phase, state)
			}
			// Update progress if provided
			if signal.Progress > 0 {
				state.navProgress = signal.Progress
			}
			// Update iteration if provided
			if signal.Iteration > 0 {
				state.navIteration = signal.Iteration
			}

		case SignalTypePhase:
			if signal.Phase != "" {
				r.handleNavigatorPhase(taskID, signal.Phase, state)
			}

		case SignalTypeExit:
			state.exitSignal = true
			r.reportProgress(taskID, "Finishing", 95, signal.Message)

		case SignalTypeStagnation:
			r.reportProgress(taskID, "Stalled", 0, "Navigator detected stagnation")
		}

		// Check for exit signal from any signal type
		if signal.ExitSignal {
			state.exitSignal = true
			message := signal.Message
			if message == "" {
				message = "Exit signal detected"
			}
			r.reportProgress(taskID, "Finishing", 92, message)
		}
	}
}

// handleNavigatorPhase maps Navigator phases to progress
func (r *Runner) handleNavigatorPhase(taskID, phase string, state *progressState) {
	phase = strings.ToUpper(strings.TrimSpace(phase))

	// Skip if same phase
	if state.navPhase == phase {
		return
	}
	state.navPhase = phase

	var displayPhase string
	var progress int
	var message string

	switch phase {
	case "INIT":
		displayPhase = "Init"
		progress = 10
		message = "Initializing task..."
	case "RESEARCH":
		displayPhase = "Research"
		progress = 25
		message = "Researching codebase..."
	case "IMPL", "IMPLEMENTATION":
		displayPhase = "Implement"
		progress = 50
		message = "Implementing changes..."
	case "VERIFY", "VERIFICATION":
		displayPhase = "Verify"
		progress = 80
		message = "Verifying changes..."
	case "COMPLETE", "COMPLETED":
		displayPhase = "Complete"
		progress = 95
		message = "Finalizing..."
	default:
		displayPhase = phase
		progress = 50
		message = fmt.Sprintf("Phase: %s", phase)
	}

	// Use Navigator's reported progress if available
	if state.navProgress > 0 {
		progress = state.navProgress
	}

	state.phase = displayPhase
	r.reportProgress(taskID, displayPhase, progress, message)
}

// handleToolUse processes tool usage and updates phase-based progress
func (r *Runner) handleToolUse(taskID, toolName string, input map[string]interface{}, state *progressState) {
	// Log tool usage at debug level
	r.log.Debug("Tool used",
		slog.String("task_id", taskID),
		slog.String("tool", toolName),
	)

	var newPhase string
	var progress int
	var message string

	switch toolName {
	case "Read", "Glob", "Grep":
		state.filesRead++
		if state.phase != "Exploring" {
			newPhase = "Exploring"
			progress = 15
			message = "Analyzing codebase..."
		}

	case "Write", "Edit":
		state.filesWrite++
		if fp, ok := input["file_path"].(string); ok {
			// Track actual modified files with dedup (GH-1388)
			if !strings.Contains(fp, ".agent/") {
				found := false
				for _, existing := range state.modifiedFiles {
					if existing == fp {
						found = true
						break
					}
				}
				if !found {
					state.modifiedFiles = append(state.modifiedFiles, fp)
				}
			}
			// Check if writing to .agent/ (Navigator activity)
			if strings.Contains(fp, ".agent/") {
				state.hasNavigator = true
				if strings.Contains(fp, ".context-markers/") {
					newPhase = "Checkpoint"
					progress = 88
					message = "Creating context marker..."
				} else if strings.Contains(fp, "/tasks/") {
					newPhase = "Documenting"
					progress = 85
					message = "Updating task docs..."
				}
				// Don't report other .agent/ writes
			} else if state.phase != "Implementing" || state.filesWrite == 1 {
				newPhase = "Implementing"
				progress = 40 + min(state.filesWrite*5, 30)
				message = fmt.Sprintf("Creating %s", filepath.Base(fp))
			}
		} else {
			if state.phase != "Implementing" {
				newPhase = "Implementing"
				progress = 40
				message = "Writing files..."
			}
		}

	case "Bash":
		state.commands++
		if cmd, ok := input["command"].(string); ok {
			cmdLower := strings.ToLower(cmd)

			// Detect phase from command (order matters - check specific patterns first)
			if strings.Contains(cmdLower, "git commit") {
				if state.phase != "Committing" {
					newPhase = "Committing"
					progress = 90
					message = "Committing changes..."
				}
			} else if strings.Contains(cmdLower, "git checkout") || strings.Contains(cmdLower, "git branch") {
				if state.phase != "Branching" {
					newPhase = "Branching"
					progress = 10
					message = "Setting up branch..."
				}
			} else if strings.Contains(cmdLower, "pytest") || strings.Contains(cmdLower, "jest") ||
				strings.Contains(cmdLower, "go test") || strings.Contains(cmdLower, "npm test") ||
				strings.Contains(cmdLower, "make test") {
				if state.phase != "Testing" {
					newPhase = "Testing"
					progress = 75
					message = "Running tests..."
				}
			} else if strings.Contains(cmdLower, "npm install") || strings.Contains(cmdLower, "pip install") ||
				strings.Contains(cmdLower, "go mod") {
				if state.phase != "Installing" {
					newPhase = "Installing"
					progress = 30
					message = "Installing dependencies..."
				}
			}
			// Skip other bash commands - too noisy
		}

	case "Task":
		// Sub-agent spawned
		if state.phase != "Delegating" {
			newPhase = "Delegating"
			progress = 50
			if desc, ok := input["description"].(string); ok {
				message = fmt.Sprintf("Spawning agent: %s", truncateText(desc, 40))
			} else {
				message = "Running sub-task..."
			}
		}

	case "Skill":
		// Navigator skill invocation
		if skill, ok := input["skill"].(string); ok {
			state.hasNavigator = true
			skillLower := strings.ToLower(skill)

			switch {
			case strings.HasPrefix(skillLower, "nav-start"):
				newPhase = "Navigator"
				progress = 10
				message = "Starting Navigator session..."
			case strings.HasPrefix(skillLower, "nav-loop"):
				newPhase = "Loop Mode"
				progress = 20
				message = "Entering loop mode..."
			case strings.HasPrefix(skillLower, "nav-task"):
				newPhase = "Task Mode"
				progress = 15
				message = "Task mode activated..."
			case strings.HasPrefix(skillLower, "nav-compact"):
				newPhase = "Compacting"
				progress = 90
				message = "Compacting context..."
			case strings.HasPrefix(skillLower, "nav-marker"):
				newPhase = "Checkpoint"
				progress = 88
				message = "Creating checkpoint..."
			case strings.HasPrefix(skillLower, "nav-simplify"):
				newPhase = "Simplifying"
				progress = 82
				message = "Simplifying code..."
			default:
				// Other nav skills
				if strings.HasPrefix(skillLower, "nav-") {
					message = fmt.Sprintf("Navigator: %s", skill)
				}
			}
		}
	}

	// Only report if phase changed
	if newPhase != "" && newPhase != state.phase {
		state.phase = newPhase
		r.reportProgress(taskID, newPhase, progress, message)
	}
}

// formatToolMessage creates a human-readable message for tool usage
func formatToolMessage(toolName string, input map[string]interface{}) string {
	switch toolName {
	case "Write":
		if fp, ok := input["file_path"].(string); ok {
			return fmt.Sprintf("Writing %s", filepath.Base(fp))
		}
	case "Edit":
		if fp, ok := input["file_path"].(string); ok {
			return fmt.Sprintf("Editing %s", filepath.Base(fp))
		}
	case "Read":
		if fp, ok := input["file_path"].(string); ok {
			return fmt.Sprintf("Reading %s", filepath.Base(fp))
		}
	case "Bash":
		if cmd, ok := input["command"].(string); ok {
			return fmt.Sprintf("Running: %s", truncateText(cmd, 40))
		}
	case "Glob":
		if pattern, ok := input["pattern"].(string); ok {
			return fmt.Sprintf("Searching: %s", pattern)
		}
	case "Grep":
		if pattern, ok := input["pattern"].(string); ok {
			return fmt.Sprintf("Grep: %s", truncateText(pattern, 30))
		}
	case "Task":
		if desc, ok := input["description"].(string); ok {
			return fmt.Sprintf("Spawning: %s", truncateText(desc, 40))
		}
	}
	return fmt.Sprintf("Using %s", toolName)
}

// truncateText truncates text to maxLen and adds ellipsis
func truncateText(text string, maxLen int) string {
	// Remove newlines for display
	text = strings.ReplaceAll(text, "\n", " ")
	text = strings.TrimSpace(text)
	if len(text) <= maxLen {
		return text
	}
	return text[:maxLen-3] + "..."
}

// min returns the smaller of two ints
func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// extractCommitSHA extracts git commit SHA from tool output
// Pattern: "[branch abc1234]" or "[main abc1234]" from git commit output
func extractCommitSHA(content string, state *progressState) {
	// Look for git commit output pattern: [branch sha]
	// Example: "[main abc1234] feat: add feature"
	// Example: "[pilot/TASK-123 def5678] fix: bug"
	lines := strings.Split(content, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "[") {
			continue
		}

		// Find closing bracket
		closeBracket := strings.Index(line, "]")
		if closeBracket == -1 {
			continue
		}

		// Extract branch and SHA: "[branch sha]"
		inside := line[1:closeBracket]
		parts := strings.Fields(inside)
		if len(parts) >= 2 {
			sha := parts[len(parts)-1]
			// Validate SHA format (7-40 hex characters)
			if isValidSHA(sha) {
				state.commitSHAs = append(state.commitSHAs, sha)
			}
		}
	}
}

// isValidSHA checks if a string looks like a git SHA (7-40 hex chars)
func isValidSHA(s string) bool {
	if len(s) < 7 || len(s) > 40 {
		return false
	}
	for _, c := range s {
		isDigit := c >= '0' && c <= '9'
		isLowerHex := c >= 'a' && c <= 'f'
		isUpperHex := c >= 'A' && c <= 'F'
		if !isDigit && !isLowerHex && !isUpperHex {
			return false
		}
	}
	return true
}

// modelPricing returns (inputPrice, outputPrice) in USD per 1M tokens for the
// given model. The rates live in internal/pricing (GH-6355).
func modelPricing(model string) (inputPrice, outputPrice float64) {
	return pricing.ModelRates(model)
}

// estimateCost calculates estimated cost from token usage (TASK-13).
// Backward-compatible wrapper — treats all input tokens at full price.
func estimateCost(inputTokens, outputTokens int64, model string) float64 {
	return estimateCostWithCache(inputTokens, outputTokens, 0, 0, model)
}

// modelCacheReadPrice returns the USD per 1M tokens charged for cache reads:
// the model's listed rate from internal/pricing, else 10% of its input rate
// (GH-5821, GH-6355). The input rate is looked up by the package, so the
// second argument is kept only for the signature.
func modelCacheReadPrice(model string, _ float64) float64 {
	return pricing.CacheReadRate(model)
}

// estimateCostWithCache calculates estimated cost with cache-aware pricing
// (GH-2164). Every cache write token is priced as a 5-minute write (1.25x
// input); use estimateCostWithCacheTTL when the 1-hour share is known.
func estimateCostWithCache(input, output, cacheCreation, cacheRead int64, model string) float64 {
	return estimateCostWithCacheTTL(input, output, cacheCreation, 0, cacheRead, model)
}

// estimateCostWithCacheTTL is estimateCostWithCache with the 1-hour share of
// the cache write tokens split out (GH-6355). cacheCreation is the total cache
// write count, as cache_creation_input_tokens reports it; cacheCreation1h is
// the part of it written with the 1-hour TTL (2x input). The rest is priced
// as a 5-minute write.
func estimateCostWithCacheTTL(input, output, cacheCreation, cacheCreation1h, cacheRead int64, model string) float64 {
	if cacheCreation1h > cacheCreation {
		cacheCreation1h = cacheCreation
	}
	if cacheCreation1h < 0 {
		cacheCreation1h = 0
	}
	return pricing.Cost(model, input, output, cacheRead, cacheCreation-cacheCreation1h, cacheCreation1h)
}

// emitAlertEvent sends an event to the alert processor if configured
// usageLimitPauseEnabled reports whether the dispatcher's usage-limit admission
// pause is on. When it is, the pause's usage_limit_pause alert is the single
// notification for a rate_limit failure, so the runner skips its per-run
// rate_limit alert (GH-5879).
func (r *Runner) usageLimitPauseEnabled() bool {
	var cfg *UsageLimitPauseConfig
	if r.config != nil {
		cfg = r.config.UsageLimitPause
	}
	return cfg.IsEnabled()
}

func (r *Runner) emitAlertEvent(event AlertEvent) {
	if r.alertProcessor == nil {
		r.alertProcessorWarnOnce.Do(func() {
			r.log.Warn("Alert processor not configured, dropping alert event(s)",
				slog.String("event_type", string(event.Type)))
		})
		return
	}
	r.alertProcessor.ProcessEvent(event)
}

// heartbeatTimeoutCallback returns the ExecuteOptions.HeartbeatCallback that
// the backend invokes just before it kills a subprocess that produced no
// stream events for longer than executor.heartbeat_timeout (GH-5498). It
// surfaces the documented heartbeat_timeout alert; the task itself still
// fails separately via task_failed. idle_minutes is rounded to whole minutes
// so the alert engine's SuppressDuplicates sees a stable message.
func (r *Runner) heartbeatTimeoutCallback(task *Task) func(pid int, lastEventAge time.Duration) {
	return func(pid int, lastEventAge time.Duration) {
		idleMinutes := int(lastEventAge.Round(time.Minute) / time.Minute)
		heartbeatTimeout := r.config.EffectiveHeartbeatTimeout()
		r.log.Warn("Heartbeat timeout killed subprocess",
			slog.String("task_id", task.ID),
			slog.Int("pid", pid),
			slog.Duration("last_event_age", lastEventAge),
			slog.Duration("heartbeat_timeout", heartbeatTimeout),
		)
		r.reportProgress(task.ID, "Heartbeat Timeout", 100, fmt.Sprintf("Process killed after %dm without stream events", idleMinutes))

		r.emitAlertEvent(AlertEvent{
			Type:      AlertEventTypeHeartbeatTimeout,
			TaskID:    task.ID,
			TaskTitle: task.Title,
			Project:   task.ProjectPath,
			Error:     fmt.Sprintf("Executor heartbeat timeout: no stream events for %dm, process %d killed (task %s)", idleMinutes, pid, task.ID),
			Metadata: map[string]string{
				"pid":               fmt.Sprintf("%d", pid),
				"last_event_age":    lastEventAge.String(),
				"idle_minutes":      fmt.Sprintf("%d", idleMinutes),
				"heartbeat_timeout": heartbeatTimeout.String(),
			},
			Timestamp: time.Now(),
		})
	}
}

// EmitAlertEvent exposes emitAlertEvent to callers outside this package's own
// execution loop that hold a *Runner — e.g. Dispatcher's repick-backoff hard
// cap (GH-4394 subtask 5), which needs to raise its own alert when it gives
// up retrying a task, without duplicating the alertProcessor nil-guard/warn-
// once logic that already lives here.
func (r *Runner) EmitAlertEvent(event AlertEvent) {
	r.emitAlertEvent(event)
}

// recordExternalMerge records a merge discovered outside the autopilot
// controller's own merge flow (self-heal / pre-execute short-circuit paths —
// see MergeMetricsRecorder). Nil-safe on both the Runner and its recorder so
// callers (Dispatcher, ProjectWorker) don't need their own guards; a PR URL
// that doesn't parse to a number is silently skipped rather than recording a
// bogus PR 0 (GH-4390).
func (r *Runner) recordExternalMerge(projectPath, prURL string) {
	if r == nil {
		return
	}
	if r.mergeMetrics == nil {
		r.mergeMetricsWarnOnce.Do(func() {
			r.log.Warn("Merge metrics recorder not configured, pilot_prs_merged_total will undercount self-heal/short-circuit merges",
				slog.String("pr_url", prURL))
		})
		return
	}
	prNumber := parsePRNumberFromURL(prURL)
	if prNumber <= 0 {
		r.log.Warn("Could not parse PR number from merged URL, skipping merge-metric record",
			slog.String("pr_url", prURL))
		return
	}
	r.mergeMetrics.RecordExternalMerge(projectPath, prNumber)
}

// dispatchWebhook sends a webhook event if webhook manager is configured
func (r *Runner) dispatchWebhook(ctx context.Context, eventType webhooks.EventType, data any) {
	if r.webhooks == nil {
		return
	}
	event := webhooks.NewEvent(eventType, data)
	r.webhooks.Dispatch(ctx, event)
}

// reportProgress sends a progress update to all registered callbacks.
// Progress is monotonic — values lower than the current high-water mark
// for a task are clamped upward to prevent dashboard progress regression.
func (r *Runner) reportProgress(taskID, phase string, progress int, message string) {
	// Enforce monotonic progress per task (never go backwards)
	if progress < 100 { // Allow 100 from any state (completion/failure)
		r.taskProgressMu.Lock()
		if r.taskProgress == nil {
			r.taskProgress = make(map[string]int)
		}
		if prev, ok := r.taskProgress[taskID]; ok && progress < prev {
			progress = prev // Clamp to high-water mark
		}
		r.taskProgress[taskID] = progress
		r.taskProgressMu.Unlock()
	} else {
		// Task done — clean up tracking
		r.taskProgressMu.Lock()
		delete(r.taskProgress, taskID)
		r.taskProgressMu.Unlock()
	}

	// Emit task progress to alerts engine so stuck-task detection sees updates (GH-2204)
	r.emitAlertEvent(AlertEvent{
		Type:      AlertEventTypeTaskProgress,
		TaskID:    taskID,
		Phase:     phase,
		Progress:  progress,
		Timestamp: time.Now(),
	})

	// Log progress unless suppressed (e.g., when visual progress display is active)
	if !r.suppressProgressLogs {
		r.log.Info("Task progress",
			slog.String("task_id", taskID),
			slog.String("phase", phase),
			slog.Int("progress", progress),
			slog.String("message", message),
		)
	}

	// Send to legacy callback (e.g., Telegram) if registered
	if r.onProgress != nil {
		r.onProgress(taskID, phase, progress, message)
	}

	// Send to all named callbacks (e.g., dashboard, monitors)
	r.progressMu.RLock()
	callbacks := make([]ProgressCallback, 0, len(r.progressCallbacks))
	for _, cb := range r.progressCallbacks {
		callbacks = append(callbacks, cb)
	}
	r.progressMu.RUnlock()

	for _, cb := range callbacks {
		cb(taskID, phase, progress, message)
	}
}

// buildQualityGatesResult converts QualityOutcome to QualityGatesResult for ExecutionResult (GH-209)
func (r *Runner) buildQualityGatesResult(outcome *QualityOutcome, totalRetries int) *QualityGatesResult {
	if outcome == nil {
		return nil
	}

	qgResult := &QualityGatesResult{
		Enabled:       true,
		AllPassed:     outcome.Passed,
		TotalDuration: outcome.TotalDuration,
		TotalRetries:  totalRetries,
		Gates:         make([]QualityGateResult, len(outcome.GateDetails)),
	}

	// GH-6929: a field copy, not a conversion — the gate environment fields
	// of QualityGateDetail drive the retry loop only and are not recorded.
	for i, detail := range outcome.GateDetails {
		qgResult.Gates[i] = QualityGateResult{
			Name:          detail.Name,
			Passed:        detail.Passed,
			Duration:      detail.Duration,
			RetryCount:    detail.RetryCount,
			Error:         detail.Error,
			Command:       detail.Command,
			ExitCode:      detail.ExitCode,
			Output:        detail.Output,
			RunnerMissing: detail.RunnerMissing,
		}
	}

	return qgResult
}

// stampQualityGatesHead records the worktree HEAD at the end of the gate run on
// qg (GH-5890). A read failure leaves HeadSHA empty and is logged.
func (r *Runner) stampQualityGatesHead(ctx context.Context, git *GitOperations, qg *QualityGatesResult, log *slog.Logger) {
	if qg == nil || git == nil {
		return
	}
	sha, err := git.GetCurrentCommitSHA(ctx)
	if err != nil {
		log.Warn("Could not record HEAD after quality gates", slog.Any("error", err))
		return
	}
	qg.HeadSHA = sha
}

// recordQualityGateEvents persists quality.CheckResults timing (computed but
// previously transient — GH-4129) as execution_events: one row per gate
// carrying that gate's Duration, plus a trailing summary row carrying
// TotalDuration, using the same detail-JSON convention as recordRetryAttemptEvent.
func (r *Runner) recordQualityGateEvents(executionID string, outcome *QualityOutcome) {
	if outcome == nil {
		return
	}
	for _, gate := range outcome.GateDetails {
		detail, err := json.Marshal(struct {
			Gate       string `json:"gate"`
			DurationMS int64  `json:"duration_ms"`
			Passed     bool   `json:"passed"`
			RetryCount int    `json:"retry_count"`
		}{
			Gate:       gate.Name,
			DurationMS: gate.Duration.Milliseconds(),
			Passed:     gate.Passed,
			RetryCount: gate.RetryCount,
		})
		if err != nil {
			continue
		}
		r.recordExecutionEvent(executionID, memory.StageQualityGate, string(detail))
	}

	summary, err := json.Marshal(struct {
		TotalDurationMS int64 `json:"total_duration_ms"`
		GateCount       int   `json:"gate_count"`
	}{
		TotalDurationMS: outcome.TotalDuration.Milliseconds(),
		GateCount:       len(outcome.GateDetails),
	})
	if err != nil {
		return
	}
	r.recordExecutionEvent(executionID, memory.StageQualityGate, string(summary))
}

// recordContractEvidenceEvent persists the Contract Evidence gate's outcome
// (TASK-460 doc-vs-wire leg, GH-5009/GH-5012) as execution_events: one row
// per evaluated field carrying its citation/verification/rejection status,
// plus a trailing summary row — same detail-JSON convention as
// recordQualityGateEvents.
func (r *Runner) recordContractEvidenceEvent(executionID string, outcome *ContractEvidenceOutcome) {
	if outcome == nil || !outcome.Required {
		return
	}

	verified := make(map[string]bool, len(outcome.Verified))
	for _, f := range outcome.Verified {
		verified[f] = true
	}
	rejectionByField := make(map[string]ContractFieldRejection, len(outcome.Rejections))
	for _, rej := range outcome.Rejections {
		rejectionByField[rej.Field] = rej
	}

	for _, field := range outcome.Fields {
		rej, rejected := rejectionByField[field]
		detail, err := json.Marshal(struct {
			Field           string `json:"field"`
			Cited           bool   `json:"cited"`
			Verified        bool   `json:"verified"`
			RejectionReason string `json:"rejection_reason,omitempty"`
		}{
			Field:           field,
			Cited:           verified[field] || rejected,
			Verified:        verified[field],
			RejectionReason: string(rej.Reason),
		})
		if err != nil {
			continue
		}
		r.recordExecutionEvent(executionID, memory.StageContractEvidence, string(detail))
	}

	summary, err := json.Marshal(struct {
		Required   bool `json:"required"`
		Passed     bool `json:"passed"`
		FieldCount int  `json:"field_count"`
	}{
		Required:   outcome.Required,
		Passed:     outcome.Passed,
		FieldCount: len(outcome.Fields),
	})
	if err != nil {
		return
	}
	r.recordExecutionEvent(executionID, memory.StageContractEvidence, string(summary))
}

// simpleQualityChecker is a minimal quality checker for auto-enabled build gates (GH-363).
// Used when quality gates aren't explicitly configured but we still want basic build verification.
type simpleQualityChecker struct {
	config      *quality.Config
	projectPath string
	taskID      string
}

// Check runs the build gate and returns the outcome.
func (c *simpleQualityChecker) Check(ctx context.Context) (*QualityOutcome, error) {
	runner := quality.NewRunner(c.config, c.projectPath)

	results, err := runner.RunAll(ctx, c.taskID)
	if err != nil {
		return nil, err
	}

	// Convert to QualityOutcome
	outcome := &QualityOutcome{
		Passed:        results.AllPassed,
		ShouldRetry:   !results.AllPassed && c.config.OnFailure.Action == quality.ActionRetry && !quality.RunnerMissingOnly(c.config, results) && !quality.EnvironmentFailed(c.config, results),
		TotalDuration: results.TotalTime,
		GateDetails:   make([]QualityGateDetail, 0, len(results.Results)),
	}

	// Build retry feedback if failed
	if !results.AllPassed {
		outcome.RetryFeedback = quality.FormatErrorFeedback(results)
	}

	for i, r := range results.Results {
		envCause, envFailure := r.EnvironmentFailure()
		outcome.GateDetails = append(outcome.GateDetails, QualityGateDetail{
			Name:               r.GateName,
			Passed:             r.Status == quality.StatusPassed,
			Duration:           r.Duration,
			RetryCount:         r.RetryCount,
			Error:              r.Error,
			Command:            r.Command,
			ExitCode:           r.ExitCode,
			Output:             r.Output,
			RunnerMissing:      r.RunnerMissing(),
			EnvironmentFailure: envFailure,
			EnvironmentCause:   envCause,
			Optional:           i < len(c.config.Gates) && !c.config.Gates[i].Required,
		})
	}

	return outcome, nil
}

// PostExecutionSummary contains git state information extracted via structured output
type PostExecutionSummary struct {
	BranchName   string   `json:"branch_name"`
	CommitSHA    string   `json:"commit_sha"`
	FilesChanged []string `json:"files_changed"`
	Summary      string   `json:"summary"`
}

// getPostExecutionSummary runs a structured output query to extract git state information.
// This replaces brittle regex parsing of git output with reliable --json-schema extraction.
// dir pins the subprocess working directory to the execution worktree: without it the
// git commands in the prompt ran in the daemon's CWD and reported the wrong repo's HEAD
// (GH-3569/GH-3570 incident — false no-ops and wrong-repo completed SHAs).
func (r *Runner) getPostExecutionSummary(ctx context.Context, dir string) (*PostExecutionSummary, error) {
	if r.config == nil || r.config.ClaudeCode == nil {
		return nil, fmt.Errorf("claude code backend not configured")
	}

	prompt := "Report git state: run 'git log --oneline -1' and 'git branch --show-current' and 'git diff --name-only HEAD~1'. Return branch name, latest commit SHA, and changed files."

	// Use fast Haiku model for this simple task
	claudeCmd := "claude"
	if r.config.ClaudeCode.Command != "" {
		claudeCmd = r.config.ClaudeCode.Command
	}
	args, guardCleanup, err := withReadGuard(r.config.ClaudeCode, []string{
		"--print",
		"-p", prompt,
		"--model", r.config.ResolveModel("claude-haiku-4-5-20251001"),
		"--output-format", "json",
		"--json-schema", PostExecutionSummarySchema,
	})
	if err != nil {
		return nil, fmt.Errorf("read guard: %w", err)
	}
	defer guardCleanup()
	cmd, err := agentCommand(ctx, claudeCmd, args...)
	if err != nil {
		return nil, err
	}
	cmd.Dir = dir
	// GH-5278: scrub the ambient environment before this model-controlled
	// subprocess inherits it.
	setAgentEnv(cmd, modelSubprocessEnvFor(ctx, os.Environ()))

	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("claude command failed: %w", err)
	}

	structuredOutput, err := extractStructuredOutput(output)
	if err != nil {
		return nil, fmt.Errorf("extract structured output: %w", err)
	}

	var summary PostExecutionSummary
	if err := json.Unmarshal(structuredOutput, &summary); err != nil {
		return nil, fmt.Errorf("parse post-execution summary: %w", err)
	}

	return &summary, nil
}

// getContractEvidence runs a structured-output query eliciting per-field
// producer citations for the Contract Evidence gate (TASK-460 doc-vs-wire
// leg, GH-5009 Requirement 7). It mirrors getPostExecutionSummary's shape
// (same --json-schema mechanism, same dir-pinned subprocess) but is only
// ever invoked when detectTouchedContractFields reports required=true, and
// asks specifically for producer-source citations rather than git state.
//
// contractEvidenceFetchFn overrides this for testing so callers don't need
// to shell out to the real `claude` CLI.
func (r *Runner) getContractEvidence(ctx context.Context, dir string, fields []string) ([]ContractEvidence, error) {
	if r.contractEvidenceFetchFn != nil {
		return r.contractEvidenceFetchFn(ctx, dir, fields)
	}

	if r.config == nil || r.config.ClaudeCode == nil {
		return nil, fmt.Errorf("claude code backend not configured")
	}

	prompt := buildContractEvidencePrompt(fields)

	claudeCmd := "claude"
	if r.config.ClaudeCode.Command != "" {
		claudeCmd = r.config.ClaudeCode.Command
	}
	args, guardCleanup, err := withReadGuard(r.config.ClaudeCode, []string{
		"--print",
		"-p", prompt,
		"--model", r.config.ResolveModel("claude-haiku-4-5-20251001"),
		"--output-format", "json",
		"--json-schema", ContractEvidenceSchema,
	})
	if err != nil {
		return nil, fmt.Errorf("read guard: %w", err)
	}
	defer guardCleanup()
	cmd, err := agentCommand(ctx, claudeCmd, args...)
	if err != nil {
		return nil, err
	}
	cmd.Dir = dir
	// GH-5278: scrub the ambient environment before this model-controlled
	// subprocess inherits it.
	setAgentEnv(cmd, modelSubprocessEnvFor(ctx, os.Environ()))

	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("claude command failed: %w", err)
	}

	structuredOutput, err := extractStructuredOutput(output)
	if err != nil {
		return nil, fmt.Errorf("extract structured output: %w", err)
	}

	var resp contractEvidenceResponse
	if err := json.Unmarshal(structuredOutput, &resp); err != nil {
		return nil, fmt.Errorf("parse contract evidence: %w", err)
	}

	return resp.Evidence, nil
}

// runWorkflowHook executes a workflow lifecycle hook, logging output and warning on failure.
// It is a no-op when scripts is empty. The hook gets PILOT_TASK_ID=taskID.
//
// With run_as_user set (TASK-651) the scripts are text of the repository the
// agent can change: each runs as the agent user through agentCommand, with
// the allowlist of setAgentToolEnvIn over gitAgentBaseEnv (no ANTHROPIC_ or
// CLAUDE_ name: no model credential, no header of the model requests) plus
// PILOT_TASK_ID (the value of the task,
// never the one of the daemon process), and a cancel kills its process group
// through sudo. With the option empty the environment is
// the one of the daemon plus PILOT_TASK_ID, as before.
func runWorkflowHook(ctx context.Context, name string, scripts workflow.HookValue, dir, taskID string, log *slog.Logger) {
	if len(scripts) == 0 {
		return
	}
	logFn := func(output string) {
		log.Info("hook output", slog.String("hook", name), slog.String("output", strings.TrimSpace(output)))
	}
	var err error
	if runAsSettingsNow() == nil {
		err = workflow.RunHook(ctx, name, scripts, dir, append(os.Environ(), "PILOT_TASK_ID="+taskID), 0, logFn)
	} else {
		err = workflow.RunHookWith(ctx, name, scripts, dir, append(gitAgentBaseEnv(), "PILOT_TASK_ID="+taskID), 0, logFn, agentHookCommand)
	}
	if err != nil {
		log.Warn("workflow hook failed", slog.String("hook", name), slog.Any("error", err))
	}
}

// agentHookCommand is the workflow.CommandBuilder of the agent user: bash -lc
// script in dir through agentCommand, whose cancel kills the process group
// through sudo, with the allowlisted tool env (agentToolEnv). A command that is not a sudo command
// of the agent user is an error, never a hook that runs as the daemon user.
func agentHookCommand(ctx context.Context, dir string, env []string, script string) (*exec.Cmd, error) {
	s := runAsSettingsNow()
	if s == nil {
		return nil, errors.New("run_as_user: the hook command has no agent user")
	}
	cmd, err := agentCommand(ctx, "bash", "-lc", script)
	if err != nil {
		return nil, err
	}
	if err := agentSudoCommandError(cmd, s, "hook"); err != nil {
		return nil, err
	}
	cmd.Dir = dir
	setAgentToolEnvIn(cmd, env, dir)
	return cmd, nil
}

// outcomeRunnerMissing reports whether any failed gate in outcome failed because
// its runner binary was not found.
func outcomeRunnerMissing(outcome *QualityOutcome) bool {
	if outcome == nil {
		return false
	}
	for _, g := range outcome.GateDetails {
		if !g.Passed && g.RunnerMissing {
			return true
		}
	}
	return false
}
