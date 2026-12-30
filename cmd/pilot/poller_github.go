package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	sdkcore "github.com/qf-studio/studio-sdk/sdk/core"
	githubSDK "github.com/qf-studio/studio-sdk/sdk/integrations/github"

	"github.com/qf-studio/pilot/internal/adapters/sdkshim"
	"github.com/qf-studio/pilot/internal/adapters/skipreason"
	"github.com/qf-studio/pilot/internal/alerts"
	"github.com/qf-studio/pilot/internal/autopilot"
	"github.com/qf-studio/pilot/internal/config"
	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/logging"
)

// githubPollerMetricsAdapter bridges *autopilot.Metrics to the SDK's
// sdkcore.PollerMetricsRecorder (GH-5336). autopilot.Metrics already
// satisfies the narrower internal/adapters/skipreason.PollerMetricsRecorder
// interface (used directly by the in-tree GitLab/AzureDevOps pollers), but
// not the SDK's 4-method interface — the gauge method is named and typed
// differently (SetUnsourcedLabeledIssues(repo string, count int64) vs
// RecordUnsourcedLabeledIssues(repo string, count int)) — so this adapter
// exists to bridge that gap for the GitHub SDK poller specifically.
//
// It also logs at INFO when a candidate is skipped for a pending dependency:
// the SDK poller's own log line for that skip only fires at Debug in its
// parallel-mode path (poller.go:1072), invisible at production's `level:
// info`, which is exactly why the fix-issue deadlock (#5321→#5322,
// #5324→#5325, 2026-09-06) produced zero daemon.log lines for over two
// hours. This does not change the SDK's own log level or skip logic.
type githubPollerMetricsAdapter struct {
	metrics *autopilot.Metrics
	log     *slog.Logger
}

func newGithubPollerMetricsAdapter(metrics *autopilot.Metrics, log *slog.Logger) githubPollerMetricsAdapter {
	return githubPollerMetricsAdapter{metrics: metrics, log: log}
}

func (a githubPollerMetricsAdapter) RecordPollerSkipped(repo, reason string) {
	a.metrics.RecordPollerSkipped(repo, reason)
	if reason == skipreason.ReasonPendingDependency {
		a.log.Info("GitHub SDK poller: skipping candidate with pending dependency", slog.String("repo", repo))
	}
}

func (a githubPollerMetricsAdapter) RecordPollerDispatched(repo string) {
	a.metrics.RecordPollerDispatched(repo)
}

func (a githubPollerMetricsAdapter) RecordPollerDeferredScopeOverlap(repo string) {
	a.metrics.RecordPollerDeferredScopeOverlap(repo)
}

func (a githubPollerMetricsAdapter) RecordUnsourcedLabeledIssues(repo string, count int) {
	a.metrics.SetUnsourcedLabeledIssues(repo, int64(count))
}

// applyGithubExecutionSettings copies the orchestrator execution settings the
// SDK poller honours onto its PollerDeps. Unset values stay zero/nil so the SDK
// applies its own defaults (auto mode, wait true, 30s, 1h).
//
// Mode (since #5207) was the only execution field passed; wait_for_merge,
// poll_interval and pr_timeout were read by the daemon for the banner and the
// epic merge waiter only, so the GitHub poller ran sequential mode on SDK
// defaults regardless of config (GH-5903, closes #5897/#5898). The triple is
// carried via resolveExecutionWaitSettings, the same resolver the banner and
// the epic merge waiter use.
func applyGithubExecutionSettings(pd *sdkcore.PollerDeps, cfg *config.Config) {
	if cfg.Orchestrator == nil {
		return
	}
	if cfg.Orchestrator.MaxConcurrent > 0 {
		pd.MaxConcurrent = cfg.Orchestrator.MaxConcurrent
	}
	if cfg.Orchestrator.Execution != nil && cfg.Orchestrator.Execution.Mode != "" {
		pd.ExecutionMode = cfg.Orchestrator.Execution.Mode
	}
	wait := resolveExecutionWaitSettings(cfg)
	pd.WaitForMerge = wait.WaitForMerge
	pd.PRPollInterval = wait.PollInterval
	pd.PRTimeout = wait.PRTimeout
}

// borrowedBranchReader is the narrow seam githubOnPRCreatedHandler needs to
// detect a fix issue whose task was dispatched onto a borrowed origin branch
// (GH-5421) — satisfied by *executor.Runner's BorrowedBranch method. A
// separate interface (rather than depending on *executor.Runner directly)
// lets tests supply a minimal fake without constructing a real Runner.
type borrowedBranchReader interface {
	BorrowedBranch(taskID string) (branch string, fromPR int, ok bool)
}

// githubOnPRCreatedHandler builds the callback wired into pollerDeps.OnPRCreated:
// it forwards the SDK's PRCreatedEvent into Controller.OnPRCreated, the sole live
// entry point for the GH-4130 throughput-histogram observation. Extracted to its
// own function (GH-4211) so a regression test can drive the real handler that
// production wires up, instead of calling ctrl.OnPRCreated directly — the gap
// that let GH-4130's observation ship false-green in the first place.
//
// GH-5421: borrowed (may be nil) is consulted first. GH-5413 added
// OnPRCreatedForFixIssue for a fix/revision issue dispatched onto its origin
// PR's branch (resolveAutopilotFixBranch, cmd/pilot/handlers.go) but only
// wired the routing into the rate-limit retry path (githubRetryCallback
// below) — this primary path, which fires on every non-rate-limited run,
// kept calling plain OnPRCreated, whose branch/issue guard (GH-5409) then
// silently dropped the registration. handlers.go's RecordBorrowedBranch call
// is what populates borrowed for this lookup to find.
func githubOnPRCreatedHandler(ctrl *autopilot.Controller, borrowed borrowedBranchReader) func(sdkcore.PRCreatedEvent) {
	return func(prEv sdkcore.PRCreatedEvent) {
		issueNumber, _ := strconv.Atoi(prEv.IssueID)
		if borrowed != nil {
			taskID := fmt.Sprintf("GH-%d", issueNumber)
			if branch, fromPR, ok := borrowed.BorrowedBranch(taskID); ok && fromPR > 0 && branch == prEv.BranchName {
				ctrl.OnPRCreatedForFixIssue(prEv.PRNumber, prEv.PRURL, issueNumber, fromPR, prEv.HeadSHA, prEv.BranchName, prEv.IssueNodeID)
				return
			}
		}
		ctrl.OnPRCreated(prEv.PRNumber, prEv.PRURL, issueNumber, prEv.HeadSHA, prEv.BranchName, prEv.IssueNodeID)
	}
}

// githubRetryCallback builds the rate-limit-retry callback for the GitHub SDK
// poller: it re-fetches the issue and re-enters the SDK handler path, then
// forwards any resulting PR to autopilot the same way the primary path does
// (GH-797). Extracted to its own function (GH-4211: test the handler
// production wires up, not a lower-level method called directly) so a test
// can drive this exact callback the scheduler invokes.
//
// GH-5413: pendingTask.Task.FromPR > 0 means this task was dispatched by
// resolveAutopilotFixBranch onto its origin PR's branch — the branch is named
// after the ORIGIN issue, not the fix issue in pendingTask.Task.ID/issue.Number.
// Controller.OnPRCreated's branch/issue guard (GH-5409) would silently drop
// registration in that case, so route through OnPRCreatedForFixIssue instead,
// which records the PR under the fix issue while preserving the (borrowed)
// branch name.
func githubRetryCallback(deps *PollerDeps, target githubSDKPollerTarget, sdkClient *githubSDK.Client, repoOwner, repoName string, controller *autopilot.Controller) func(context.Context, *executor.PendingTask) error {
	return func(retryCtx context.Context, pendingTask *executor.PendingTask) error {
		var issueNum int
		if _, err := fmt.Sscanf(pendingTask.Task.ID, "GH-%d", &issueNum); err != nil {
			return fmt.Errorf("invalid task ID format: %s", pendingTask.Task.ID)
		}

		issue, err := sdkClient.GetIssue(retryCtx, repoOwner, repoName, issueNum)
		if err != nil {
			return fmt.Errorf("failed to fetch issue for retry: %w", err)
		}

		logging.WithComponent("scheduler").Info("Retrying rate-limited issue (SDK path)",
			slog.Int("issue", issueNum),
			slog.Int("attempt", pendingTask.Attempts),
			slog.String("repo", target.repoFullName),
		)

		labelNames := make([]string, 0, len(issue.Labels))
		for _, l := range issue.Labels {
			labelNames = append(labelNames, l.Name)
		}
		ev := sdkcore.IssueEvent{
			Action:     "created",
			IssueID:    strconv.Itoa(issue.Number),
			SequenceID: pendingTask.Task.ID,
			Title:      issue.Title,
			Body:       issue.Body,
			Labels:     labelNames,
			ProjectID:  repoName,
		}

		result, err := handleGithubIssueEventSDK(retryCtx, deps.Cfg, ev, target.projectPath, target.repoFullName, deps.Dispatcher, deps.Runner, deps.Monitor, deps.Program, deps.AlertsEngine, deps.Enforcer, resolveRepoMetrics(deps, target.repoFullName))

		// GH-797: surface retried-issue PRs to autopilot so their merge gates run.
		githubRetryOnPRCreated(controller, result, issue.Number, issue.NodeID, pendingTask.Task.FromPR)

		return err
	}
}

// githubRetryOnPRCreated routes a retried issue's resulting PR (if any) to the
// autopilot controller, extracted out of githubRetryCallback (GH-4211: test
// the handler production wires up) so this decision can be driven directly
// without also having to fetch a real issue and run the full executor
// pipeline through handleGithubIssueEventSDK.
//
// GH-5413: fromPR > 0 means this task was dispatched by
// resolveAutopilotFixBranch onto its origin PR's branch — that branch is
// named after the ORIGIN issue, not issueNumber (the fix issue). Plain
// Controller.OnPRCreated's branch/issue guard (GH-5409) would silently drop
// registration in that case, so route through OnPRCreatedForFixIssue instead,
// which records the PR under the fix issue while preserving the (borrowed)
// branch name unchanged.
func githubRetryOnPRCreated(controller *autopilot.Controller, result *sdkcore.IssueResult, issueNumber int, issueNodeID string, fromPR int) {
	if result == nil || result.PRNumber <= 0 || controller == nil {
		return
	}
	if fromPR > 0 {
		controller.OnPRCreatedForFixIssue(result.PRNumber, result.PRURL, issueNumber, fromPR, result.HeadSHA, result.BranchName, issueNodeID)
	} else {
		controller.OnPRCreated(result.PRNumber, result.PRURL, issueNumber, result.HeadSHA, result.BranchName, issueNodeID)
	}
}

// sdkPollerVerifyTimeout bounds the one-off authenticated call made before
// the SDK poller starts (GH-3917), matching preflightVerifyTimeout's budget
// for the equivalent in-tree adapter checks (adapter_preflight.go).
const sdkPollerVerifyTimeout = 8 * time.Second

// verifySDKGithubToken makes one authenticated call to confirm the SDK
// poller's resolved token actually works, fail-loud (GH-3917): live incident
// 2026-07-06 had the SDK poller sending empty credentials on every 30s poll
// for ~16 minutes while startup still logged "polling enabled". Mirrors
// validateGitHubToken's in-tree pattern (main.go) — a confirmed 401
// (AuthError) disables the poller (returns false); network errors, rate
// limits, etc. are not evidence the token itself is dead, so the poller
// still starts. With the token file as source (GH-7325) it returns true also
// after a 401: the next file ends the fault, so the poller must keep running.
// With botLogin (adapters.github.bot_login, GH-7330) set, a 403 means that the
// token is valid and belongs to an app: GitHub refuses GET /user to it.
func verifySDKGithubToken(ctx context.Context, client *githubSDK.Client, tokenSource githubTokenSource, botLogin string, alertsEngine *alerts.Engine) bool {
	log := logging.WithComponent("github-sdk-poller")

	vctx, cancel := context.WithTimeout(ctx, sdkPollerVerifyTimeout)
	defer cancel()

	if _, err := client.GetAuthenticatedUser(vctx); err != nil {
		var authErr *githubSDK.AuthError
		if errors.As(err, &authErr) {
			fromFile := tokenSource == githubTokenSourceFile
			msg := "GitHub SDK poller disabled: token rejected by API (401)"
			if fromFile {
				msg = "GitHub SDK poller: token rejected by API (401), polls fail until the next token file"
			}
			log.Error(msg,
				slog.String("token_source", string(tokenSource)),
				slog.String("fix", githubTokenFix(tokenSource)),
			)
			if alertsEngine != nil {
				alertsEngine.ProcessEvent(alerts.Event{
					Type:      alerts.EventTypeConfigError,
					Error:     fmt.Sprintf("GitHub SDK poller token (source: %s) is invalid or expired — 401 from GitHub API", tokenSource),
					Timestamp: time.Now(),
				})
			}
			return fromFile
		}
		if isAppTokenRefusal(botLogin, err) {
			log.Info("GitHub SDK poller token is valid, it belongs to an app",
				slog.String("token_source", string(tokenSource)),
				slog.String("bot_login", botLogin),
			)
			return true
		}
		log.Warn("could not verify GitHub SDK poller token validity at startup — proceeding anyway",
			slog.String("token_source", string(tokenSource)),
			slog.String("error", err.Error()),
		)
		return true
	}

	log.Info("GitHub SDK poller token validated", slog.String("token_source", string(tokenSource)))
	return true
}

// judgeFailureStreakAlertThreshold mirrors repickLoopBreakerThreshold
// (cmd/pilot/repick_backoff.go): the number of consecutive pre-flight judge
// failures (fail-open) after which sdkPreFlightJudge.JudgeIssue fires
// alerts.EventTypeIntentJudgeFailureStreak exactly once (GH-4669). This is
// the "observable fail-open" requirement — without it, a dead judge silently
// fails open forever, which is exactly what hid the 17-day, 4,321-invocation
// incident this issue is named after.
const judgeFailureStreakAlertThreshold = 10

// sdkPreFlightJudge adapts *executor.IntentJudge to sdkcore.PreFlightJudger,
// returning the SDK's core.Verdict. Pointer receiver (GH-4669) so its
// alerts.DeadManTracker (TASK-441 L2, GH-4709 — the intent-judge streak
// counter generalized into a reusable primitive) can be mutated across calls
// from the SDK poller's per-repo goroutine.
type sdkPreFlightJudge struct {
	judge *executor.IntentJudge
	// metrics records judge subprocess failures by cause (GH-4377); nil-safe
	// (a repo with no autopilot controller just skips the metric).
	metrics *autopilot.Metrics
	// alertsEngine backs trackerFor's registration; nil-safe (see
	// alerts.Engine.RegisterDeadManTracker).
	alertsEngine *alerts.Engine
	// repoFullName identifies the repo in the fired alert's metadata, and
	// scopes this judge's tracker name so per-repo streaks don't share state.
	repoFullName string
	// ghClient reads the autopilot-fix label for the footer bypass
	// (hasAutopilotFixLabel); nil disables the bypass.
	ghClient *githubSDK.Client

	// listed/listedAt cache the last open-issue listing (see openIssues).
	listMu   sync.Mutex
	listed   []*githubSDK.Issue
	listedAt time.Time

	trackerOnce sync.Once
	tracker     *alerts.DeadManTracker
}

// labelAutopilotFix is the label FeedbackLoop puts on every generated fix issue.
const labelAutopilotFix = "autopilot-fix"

// autopilotFixBodyHeading is the heading FeedbackLoop.generateBody writes on CI-fix
// issues. Review-feedback issues (CreateReviewIssue) carry the same label and
// footer but a different heading and embed untrusted reviewer text, so they stay judged.
const autopilotFixBodyHeading = "# Autopilot: Auto-Generated Fix Request"

// autopilotFixFooterVerdict is the footer half of the deterministic pre-flight
// bypass for autopilot-generated CI-fix issues (GH-6182). ok is true when body
// ends with a well-formed autopilot-meta footer carrying branch, pr, source and
// sha under the CI-fix heading. The bypass additionally needs the autopilot-fix label —
// hasAutopilotFixLabel — because hand-filed revision issues
// (resolveAutopilotFixBranch, GH-5379) carry the footer without it.
func autopilotFixFooterVerdict(body string) (branch string, pr int, ok bool) {
	if !strings.HasPrefix(strings.TrimSpace(body), autopilotFixBodyHeading) {
		return "", 0, false
	}
	footer := extractAutopilotMetaFooter(body)
	if footer == "" {
		return "", 0, false
	}
	branch = parseAutopilotBranch(body)
	pr = parseAutopilotPR(body)
	if branch == "" || pr <= 0 || parseAutopilotSHA(body) == "" || !autopilotSourceFieldRe.MatchString(footer) {
		return "", 0, false
	}
	return branch, pr, true
}

// autopilotFixListTTL bounds how long one open-issue listing is reused across
// JudgeIssue calls. The SDK lists every open issue (paged, labels filtered in
// code), so a poll cycle with several CI-fix candidates would otherwise pay
// one full listing each. It is kept well under the 30s poll interval so a
// listing never carries over into the next cycle: a copy filed, or a label
// removed, after the listing is only missed by candidates judged in the same
// burst, and a missed copy fails open only for that burst.
const autopilotFixListTTL = 5 * time.Second

// openIssues returns the repo's open issues, reusing a listing younger than
// autopilotFixListTTL unless fresh is set. cached reports whether the result
// came from the reuse.
func (s *sdkPreFlightJudge) openIssues(ctx context.Context, owner, repo string, fresh bool) (issues []*githubSDK.Issue, cached bool, err error) {
	s.listMu.Lock()
	defer s.listMu.Unlock()
	if !fresh && s.listed != nil && time.Since(s.listedAt) < autopilotFixListTTL {
		return s.listed, true, nil
	}
	// The label is deliberately not passed as a filter: the copies of this
	// issue that lack it are exactly what hasAutopilotFixLabel must see.
	issues, err = s.ghClient.ListIssues(ctx, owner, repo, &githubSDK.ListIssuesOptions{
		State: githubSDK.StateOpen,
	})
	if err != nil {
		return nil, false, err
	}
	s.listed, s.listedAt = issues, time.Now()
	return issues, false, nil
}

// hasAutopilotFixLabel reports whether the open issue with this exact title
// and body carries the autopilot-fix label.
//
// Decision: sdkcore.PreFlightJudger (studio-sdk v0.38.7, sdk/core/registry.go)
// hands the judge only title, body and repoContext, and the SDK poller calls
// it as JudgeIssue(ctx, issue.Title, issue.Body, "") — issue.Labels never
// reaches this shim, and the issue number is not passed either. The label is
// therefore read back from GitHub, matching the issue by title and body. With
// no number to tell identical issues apart, every open issue sharing that
// title and body must carry the label: a hand-filed, unlabelled copy of a live
// autopilot-fix issue makes the match ambiguous and the issue is judged. Any
// failure (no client, API error, no match) returns false so the issue is
// judged as before.
func (s *sdkPreFlightJudge) hasAutopilotFixLabel(ctx context.Context, title, body string) bool {
	if s.ghClient == nil {
		return false
	}
	owner, repo, found := strings.Cut(s.repoFullName, "/")
	if !found || owner == "" || repo == "" {
		return false
	}
	want := strings.TrimSpace(body)
	count := func(issues []*githubSDK.Issue) (matched, labelled int) {
		for _, is := range issues {
			if is.PullRequest == nil && is.Title == title && strings.TrimSpace(is.Body) == want {
				matched++
				if githubSDK.HasLabel(is, labelAutopilotFix) {
					labelled++
				}
			}
		}
		return matched, labelled
	}
	issues, cached, err := s.openIssues(ctx, owner, repo, false)
	if err != nil {
		logging.WithComponent("github-sdk-poller").Warn("pre-flight: autopilot-fix label lookup failed; judging the issue",
			slog.String("repo", s.repoFullName),
			slog.Any("error", err))
		return false
	}
	matched, labelled := count(issues)
	if matched == 0 && cached {
		// The issue may have been created after the reused listing.
		if issues, _, err = s.openIssues(ctx, owner, repo, true); err != nil {
			logging.WithComponent("github-sdk-poller").Warn("pre-flight: autopilot-fix label lookup failed; judging the issue",
				slog.String("repo", s.repoFullName),
				slog.Any("error", err))
			return false
		}
		matched, labelled = count(issues)
	}
	return matched > 0 && matched == labelled
}

func (s *sdkPreFlightJudge) JudgeIssue(ctx context.Context, title, body, repoContext string) (sdkcore.Verdict, error) {
	if branch, pr, ok := autopilotFixFooterVerdict(body); ok && s.hasAutopilotFixLabel(ctx, title, body) {
		logging.WithComponent("github-sdk-poller").Info("pre-flight: accepted autopilot-fix issue without a judge call",
			slog.String("title", title),
			slog.String("branch", branch),
			slog.Int("pr", pr))
		return sdkcore.Verdict{
			Accepted:   true,
			Decision:   string(executor.PreFlightAccept),
			Reason:     "autopilot-fix footer",
			Confidence: 1,
		}, nil
	}
	// GH-6456: the SDK poller always passes an empty repoContext, so without
	// this the judge sees no repository and reads links to it as external.
	if repoContext == "" && s.repoFullName != "" {
		repoContext = preflightRepoContext(s.repoFullName)
	}
	v, err := s.judge.JudgeIssue(ctx, title, body, repoContext)
	if err != nil {
		if s.metrics != nil {
			s.metrics.RecordIntentJudgeFailure(judgeFailureCause(err))
		}
		s.trackerFor().RecordFailure(map[string]string{"repo": s.repoFullName})
		return sdkcore.Verdict{}, err
	}
	s.trackerFor().RecordSuccess()
	if v.Decision == executor.PreFlightRejectOutOfScope && onlyOwnRepoLinks(body, s.repoFullName) {
		logging.WithComponent("github-sdk-poller").Warn("pre-flight: overrode reject_out_of_scope, links point to the project repository",
			slog.String("title", title),
			slog.String("repo", s.repoFullName),
			slog.String("judge_reason", v.Reason))
		return sdkcore.Verdict{
			Accepted:   true,
			Decision:   string(executor.PreFlightAccept),
			Reason:     "links point to the project repository",
			Confidence: v.Confidence,
		}, nil
	}
	return sdkcore.Verdict{
		Accepted:   !v.IsRejection(),
		Decision:   string(v.Decision),
		Reason:     v.Reason,
		Confidence: v.Confidence,
	}, nil
}

// preflightRepoContext is the repoContext the shim sends the judge when the
// caller sends none (GH-6456).
func preflightRepoContext(repoFullName string) string {
	return "This issue is filed in the GitHub repository " + repoFullName +
		". The code of that repository is available to the developer. Links to github.com/" + repoFullName +
		", and issue or PR numbers such as #123, point to this repository and are not external resources."
}

// githubRepoLinkRe matches github.com/OWNER/NAME links in any case.
var githubRepoLinkRe = regexp.MustCompile(`(?i)github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)`)

// onlyOwnRepoLinks reports whether body links to github.com/repoFullName at
// least once and to no other github.com/OWNER/NAME. Slugs are compared whole
// and case-insensitively, so qf-studio/pilot-console is not qf-studio/pilot.
func onlyOwnRepoLinks(body, repoFullName string) bool {
	if repoFullName == "" {
		return false
	}
	matches := githubRepoLinkRe.FindAllStringSubmatch(body, -1)
	if len(matches) == 0 {
		return false
	}
	for _, m := range matches {
		// A sentence-ending dot or a clone suffix is not part of the name.
		name := strings.TrimSuffix(strings.TrimRight(m[2], "."), ".git")
		if !strings.EqualFold(m[1]+"/"+name, repoFullName) {
			return false
		}
	}
	return true
}

// warnAutopilotFixLabelMissing logs when the configured autopilot issue_labels
// omit autopilot-fix: the producer then stops labelling CI-fix issues with it
// and the pre-flight footer bypass (hasAutopilotFixLabel) never fires, so every
// generated issue goes to the judge. It fails safe, but silently, hence the warning.
func warnAutopilotFixLabelMissing(cfg *config.Config, repoFullName string, repoLog *slog.Logger) {
	if cfg.Orchestrator == nil || cfg.Orchestrator.Autopilot == nil || !cfg.Orchestrator.Autopilot.AutoCreateIssues {
		return
	}
	for _, l := range cfg.Orchestrator.Autopilot.IssueLabels {
		if strings.EqualFold(l, labelAutopilotFix) {
			return
		}
	}
	repoLog.Warn("Pre-flight footer bypass disabled: autopilot.issue_labels lacks "+labelAutopilotFix+"; autopilot-generated CI-fix issues will be judged",
		slog.String("repo", repoFullName),
		slog.Any("issue_labels", cfg.Orchestrator.Autopilot.IssueLabels))
}

// newPreFlightJudge builds the pre-flight issue judge for one repo, or nil when
// it is disabled in config or the claude binary is missing. It is the only
// intent-judge wiring left since GH-6157 retired the in-run judge.
func newPreFlightJudge(cfg *config.Config, repoFullName string, controller *autopilot.Controller, alertsEngine *alerts.Engine, repoLog *slog.Logger) *sdkPreFlightJudge {
	if cfg.Executor == nil || cfg.Executor.PreFlightJudge == nil || !cfg.Executor.PreFlightJudge.Enabled {
		return nil
	}
	claudeCmd := ""
	if cfg.Executor.ClaudeCode != nil {
		claudeCmd = cfg.Executor.ClaudeCode.Command
	}
	if claudeCmd == "" {
		claudeCmd = "claude"
	}
	if _, err := exec.LookPath(claudeCmd); err != nil {
		repoLog.Warn("Pre-flight judge disabled: claude binary not found",
			slog.String("command", claudeCmd))
		return nil
	}
	// GH-4377: wire this repo's autopilot metrics (if any) so judge
	// subprocess failures are visible as pilot_intent_judge_failures_total
	// instead of only a WARN log line the SDK poller emits on fail-open.
	var judgeMetrics *autopilot.Metrics
	if controller != nil {
		judgeMetrics = controller.Metrics()
	}
	warnAutopilotFixLabelMissing(cfg, repoFullName, repoLog)
	preflightJudge := executor.NewIntentJudge(claudeCmd)
	// GH-4669: allow overriding the raised 60s default from config.
	if cfg.Executor.PreFlightJudge.Timeout != "" {
		if d, err := time.ParseDuration(cfg.Executor.PreFlightJudge.Timeout); err == nil {
			preflightJudge.SetPreflightTimeout(d)
		}
	}
	return &sdkPreFlightJudge{
		judge:        preflightJudge,
		metrics:      judgeMetrics,
		alertsEngine: alertsEngine,
		repoFullName: repoFullName,
	}
}

// trackerFor lazily registers this judge's alerts.DeadManTracker against
// s.alertsEngine (TASK-441 L2, GH-4709) — RegisterDeadManTracker is
// nil-receiver-safe (a nil *alerts.Engine, e.g. a repo with no alerts
// engine wired, returns a standalone unregistered tracker: counting still
// works, alert delivery no-ops), so this method never needs its own nil
// guard. Registered lazily (sync.Once) rather than in the struct literal
// because repoFullName must already be set to scope the tracker name.
// WithDeadManEventType keeps the threshold alert routed through the
// pre-existing, ops-watched EventTypeIntentJudgeFailureStreak /
// handleIntentJudgeFailureStreak pair (GH-4669's original alert contract)
// rather than switching to the new generic EventTypeDeadManStreak /
// handleDeadManStreak path — same alert type, threshold, and message text
// as before this migration.
func (s *sdkPreFlightJudge) trackerFor() *alerts.DeadManTracker {
	s.trackerOnce.Do(func() {
		s.tracker = s.alertsEngine.RegisterDeadManTracker(
			"intent_judge:"+s.repoFullName,
			alerts.AlertTypeIntentJudgeFailureStreak,
			judgeFailureStreakAlertThreshold,
			alerts.DefaultDeadManWindow,
			alerts.WithDeadManEventType(alerts.EventTypeIntentJudgeFailureStreak),
		)
	})
	return s.tracker
}

// judgeFailureCause extracts the GH-4377 diagnostic cause (context_deadline,
// external_sigkill) from a judge subprocess error, defaulting to "other" for
// errors with no structured cause (e.g. a malformed-response parse failure,
// which isn't a subprocess kill at all).
func judgeFailureCause(err error) string {
	var jerr *executor.JudgeSubprocessError
	if errors.As(err, &jerr) {
		return jerr.Cause
	}
	return "other"
}

// sdkRateLimitScheduler adapts *executor.Scheduler to sdkcore.RateLimitScheduler.
// Classification and task construction stay host-side by design (studio-sdk#71):
// the SDK poller hands over (taskID, title, body, errText) and only needs to know
// whether the error was recognized and queued.
type sdkRateLimitScheduler struct {
	scheduler *executor.Scheduler
}

func (s sdkRateLimitScheduler) QueueRetryIfRateLimited(taskID, title, body, errText string) bool {
	if s.scheduler == nil || !executor.IsRateLimitError(errText) {
		return false
	}
	rlInfo, ok := executor.ParseRateLimitError(errText)
	if !ok {
		return false
	}
	// GH-5413: a fix/revision issue runs on its origin PR's (borrowed) branch —
	// resolveAutopilotFixBranch recovers that from the autopilot-meta footer in
	// body alone (labels only affect its logged source string). Without FromPR
	// set here, the retry callback below has no way to tell a borrowed-branch
	// dispatch from a mis-paired PR event once the rate-limited task is
	// re-queued and replayed.
	_, fromPR, _, _, _ := resolveAutopilotFixBranch(nil, body)
	s.scheduler.QueueTask(&executor.Task{
		ID:          taskID,
		Title:       title,
		Description: body,
		FromPR:      fromPR,
	}, rlInfo)
	return true
}

// githubPollerRegistration returns the studio-sdk GitHub issue-poller registration.
//
// M7 Phase 4b (studio-sdk v0.27.0): LIVE behind adapters.github.use_sdk_poller.
// M7 Phase 4d.2b (studio-sdk v0.30.0): fans out one SDK poller per repo — the
// DEFAULT repo (adapters.github.repo) plus every projects[] GitHub entry — each
// with full host-hook parity (rate-limit scheduler, pre-flight judge, execution
// checkers, issue metrics, per-repo autopilot controller and PR creator). The
// default repo additionally gets board source/sync wiring; project repos do not
// (parity with the in-tree path).
// M7 Phase 4d.6 (GH-4171): the in-tree fallback poller is gone (GH-4170), so this
// registration is now unconditional for every GitHub repo — UseSDKPoller is still
// parsed off adapters.github.use_sdk_poller for backward-compat config loading
// but no longer gates anything here (see config.CheckDeprecations for the
// startup warning).
func githubPollerRegistration() PollerRegistration {
	return PollerRegistration{
		Name: "github",
		Enabled: func(cfg *config.Config) bool {
			return cfg.Adapters.GitHub != nil && cfg.Adapters.GitHub.Enabled &&
				cfg.Adapters.GitHub.Repo != "" &&
				cfg.Adapters.GitHub.Polling != nil && cfg.Adapters.GitHub.Polling.Enabled
		},
		CreateAndStart: func(ctx context.Context, deps *PollerDeps) {
			log := logging.WithComponent("github-sdk-poller")

			// GH-3917: resolve the token via the same chain every in-tree GitHub
			// path uses (config -> GITHUB_TOKEN env -> `gh auth token` CLI) instead
			// of trusting ghCfg.Token verbatim. With token: "" in config (the common
			// setup), the SDK poller previously sent empty credentials on every poll
			// while startup still logged "polling enabled". Only used here to check
			// whether ANY credential resolves and to label the shared client's
			// source in logs — the client built below re-resolves per request.
			_, tokenSource := resolveGitHubToken(deps.Cfg)
			if tokenSource == githubTokenSourceNone {
				log.Error("GitHub SDK poller disabled: no token resolved",
					slog.String("resolution_chain", "adapters.github.token config -> GITHUB_TOKEN env -> gh auth token CLI"),
				)
				return
			}

			// TASK-461 Leg 2: one shared TokenFunc-backed client for the whole
			// fan-out (matches the pre-existing one-token-shared design — the
			// rate-limit budget is per-credential, not per-repo) instead of a
			// frozen boot-time string. Injected into each repo's adapter via
			// WithAdapterClient below, so the poller, MergeWaiter, and board
			// sync/source all re-resolve the token per request instead of
			// freezing it for the daemon's lifetime.
			client := newGitHubSDKClient(deps.Cfg)

			// GH-3917: fail loud on a dead/invalid token once, up front, instead of
			// letting every repo's poll silently 401.
			if !verifySDKGithubToken(ctx, client, tokenSource, githubBotLogin(deps.Cfg), deps.AlertsEngine) {
				return
			}

			// M7 4d.2b: one SDK poller per repo — default adapter repo + projects[].
			targets := githubSDKPollerTargets(deps.Cfg, deps.ProjectPath)
			started := 0
			for _, target := range targets {
				if startGithubSDKPollerForRepo(ctx, deps, log, client, tokenSource, target) {
					started++
				}
			}
			log.Info("GitHub SDK polling enabled (M7 4b/4d.2b)",
				slog.Int("repos_configured", len(targets)),
				slog.Int("repos_started", started),
				slog.String("token_source", string(tokenSource)),
			)
		},
	}
}

// githubSDKPollerTarget is one repo the SDK poller fan-out drives.
type githubSDKPollerTarget struct {
	repoFullName string // "owner/repo"
	projectPath  string
	isDefault    bool // the default adapter repo — the only target that gets board wiring
}

// githubSDKPollerTargets derives the repo set the SDK poller drives when
// use_sdk_poller is on (M7 4d.2b): the default adapter repo (adapters.github.repo)
// first, then every projects[] entry with a GitHub owner/repo, in config order,
// de-duplicated. defaultProjectPath is used for the default repo and as the fallback
// for a project entry with no explicit Path.
func githubSDKPollerTargets(cfg *config.Config, defaultProjectPath string) []githubSDKPollerTarget {
	var targets []githubSDKPollerTarget
	seen := make(map[string]bool)
	if gh := cfg.Adapters.GitHub; gh != nil && gh.Repo != "" {
		targets = append(targets, githubSDKPollerTarget{repoFullName: gh.Repo, projectPath: defaultProjectPath, isDefault: true})
		seen[gh.Repo] = true
	}
	for _, proj := range cfg.Projects {
		if proj.GitHub == nil || proj.GitHub.Owner == "" || proj.GitHub.Repo == "" {
			continue
		}
		full := proj.GitHub.Owner + "/" + proj.GitHub.Repo
		if seen[full] {
			continue
		}
		seen[full] = true
		projPath := proj.Path
		if projPath == "" {
			projPath = defaultProjectPath
		}
		targets = append(targets, githubSDKPollerTarget{repoFullName: full, projectPath: projPath, isDefault: false})
	}
	return targets
}

// resolveSDKProjectBoard resolves this target's effective board config
// (GH-4472: Config.ResolveProjectBoard's project-override → default-repo
// fallback precedence) and maps it to the studio-sdk shape. Split out as its
// own function so the poller-wiring precedence can be unit tested without
// constructing the full SDK poller (network client, rate-limit scheduler).
func resolveSDKProjectBoard(cfg *config.Config, target githubSDKPollerTarget) *githubSDK.ProjectBoardConfig {
	return toSDKProjectBoardConfig(cfg.ResolveProjectBoard(target.repoFullName, target.isDefault))
}

// resolveRepoMetrics returns the autopilot.Metrics for repoFullName's
// per-repo controller, falling back to the default-repo controller, or nil if
// neither is configured. GH-4376: lets the shared handler chokepoint
// (handleIssueGeneric) record repick-storm skips onto the same
// pilot_poller_skipped_total series the SDK poller's own skip reasons use.
func resolveRepoMetrics(deps *PollerDeps, repoFullName string) *autopilot.Metrics {
	if ctrl := deps.AutopilotControllers[repoFullName]; ctrl != nil {
		return ctrl.Metrics()
	}
	if deps.AutopilotController != nil {
		return deps.AutopilotController.Metrics()
	}
	return nil
}

// newPollerExecutionChecker returns checker for a poller and wires the shared
// repick tracker to its store (GH-7200). The poller and the stalled sweep start
// after this call and can clear a repick row before the first issue is handled;
// handleIssueGeneric, which wires the dispatcher, runs only then. Without the
// store, recordSuccess of a re-arm cleared the memory and left the stored
// counts, and the restarted task went back to the hard cap.
func newPollerExecutionChecker(checker terminalCompletionChecker) terminalCompletionChecker {
	repickBackoff.setPersister(storeRepickBackoffPersister{store: checker.store})
	return checker
}

// startGithubSDKPollerForRepo constructs and starts one SDK poller for target.
// The shared client is already resolved and verified by the caller. Returns
// false (and logs) without starting when the repo cannot be driven safely
// (invalid repo format). Each poller carries its own repo identity, project
// path, autopilot controller, rate-limit scheduler and PR creator; they share
// the client (TASK-461 Leg 2 — one TokenFunc-backed client across the
// fan-out, matching the pre-existing one-token-shared design) and the
// repo-scoped processed store.
func startGithubSDKPollerForRepo(ctx context.Context, deps *PollerDeps, log *slog.Logger, client *githubSDK.Client, tokenSource githubTokenSource, target githubSDKPollerTarget) bool {
	ghCfg := deps.Cfg.Adapters.GitHub

	repoParts := strings.SplitN(target.repoFullName, "/", 2)
	if len(repoParts) != 2 || repoParts[0] == "" || repoParts[1] == "" {
		log.Error("GitHub SDK poller skipped: invalid repo format",
			slog.String("repo", target.repoFullName))
		return false
	}
	repoOwner, repoName := repoParts[0], repoParts[1]
	repoLog := log.With(slog.String("repo", target.repoFullName))

	// TASK-441 L2 (GH-4709), TASK-620 L3: register the review-fix dead-man
	// tracker here (deps.AlertsEngine is in scope), even though the actual
	// attempt/success/failure recording happens in runReviewFix
	// (internal/executor/pre_pr_fix.go) and runSelfReview
	// (internal/executor/runner.go), which relay through the
	// AlertEventTypeDeadMan{Attempt,Success,Failure} events — runner.go
	// cannot import internal/alerts directly. Registration name matches
	// executor.ReviewFixDeadManTrackerName exactly so the relay resolves
	// to this tracker. RegisterDeadManTracker memoizes by name, so calling
	// this once per repo poller start (this function runs per repo) is
	// safe — every call after the first returns the same shared tracker.
	// Guards the GH-4702 incident class (a review phase silently dead for
	// months).
	deps.AlertsEngine.RegisterDeadManTracker(
		executor.ReviewFixDeadManTrackerName,
		alerts.AlertTypeSelfReviewFailureStreak,
		alerts.DefaultDeadManFailureThreshold,
		alerts.DefaultDeadManWindow,
	)

	// TASK-441 L2 (GH-4709), per-repo (GH-4866): register the label-lifecycle
	// dead-man tracker here too, mirroring the self-review registration just
	// above — unlike self-review, this one is keyed per-repo
	// (labelLifecycleDeadManTrackerName, handlers.go) so one repo's real,
	// sustained label-lifecycle failures can't get diluted by every other
	// repo's successes sharing the same counter. The actual
	// attempt/success/failure recording happens inline in
	// handleGithubIssueEventSDK (handlers.go), which resolves this same
	// per-repo name and relies on RegisterDeadManTracker's memoize-by-name to
	// share this registration's counters rather than racing to create a
	// second tracker at first-event time.
	deps.AlertsEngine.RegisterDeadManTracker(
		labelLifecycleDeadManTrackerName(target.repoFullName),
		alerts.AlertTypeLabelLifecycleFailureStreak,
		alerts.DefaultDeadManFailureThreshold,
		alerts.DefaultDeadManWindow,
	)

	// GH-4866: register the label-strip dead-man tracker here too — the
	// removal-side counterpart of the label-lifecycle tracker just above.
	// Unlike that one, this stays global (executor.LabelStripDeadManTrackerName,
	// not per-repo): the recording site (stripInProgressLabelOnTerminalFailure,
	// internal/executor/lifecycle.go) runs off an ExecutionLifecycle that has
	// no live repo-owner context to key on, only ProjectPath/TaskID. It
	// shares alerts.AlertTypeLabelLifecycleFailureStreak with the apply-side
	// tracker (mirrors the four finish-tripwire trackers sharing one
	// AlertType) since both are the same "label lifecycle silently broken"
	// incident class, just counted independently by name.
	deps.AlertsEngine.RegisterDeadManTracker(
		executor.LabelStripDeadManTrackerName,
		alerts.AlertTypeLabelLifecycleFailureStreak,
		alerts.DefaultDeadManFailureThreshold,
		alerts.DefaultDeadManWindow,
	)

	// GH-4866: register the push-retry-exhausted dead-man tracker here as
	// well — the actual attempt/success/failure recording happens inline in
	// Runner.executeWithOptions's push-retry loop (runner.go), which relays
	// through the AlertEventTypeDeadMan{Attempt,Success,Failure} events the
	// same way runSelfReview does (runner.go cannot import internal/alerts
	// directly). Global, not per-repo, for the same reason as label-strip
	// above — the push-retry loop has no repo-owner context in scope, only
	// task.Branch/task.SourceRepo (SourceRepo is only ever set for
	// GitHub-dispatched tasks, and this loop runs for every adapter).
	deps.AlertsEngine.RegisterDeadManTracker(
		executor.PushRetryExhaustedDeadManTrackerName,
		alerts.AlertTypePushRetryExhaustedFailureStreak,
		alerts.DefaultDeadManFailureThreshold,
		alerts.DefaultDeadManWindow,
	)

	// Determine interval (shared adapter polling config; projects have no per-repo interval).
	interval := 30 * time.Second
	if ghCfg.Polling != nil && ghCfg.Polling.Interval > 0 {
		interval = ghCfg.Polling.Interval
	}

	// Map internal config → SDK config (field names differ: PilotLabel vs TriggerLabel).
	pilotLabel := ghCfg.PilotLabel
	if pilotLabel == "" {
		pilotLabel = "pilot"
	}
	sdkCfg := &githubSDK.Config{
		Enabled: ghCfg.Enabled,
		// Token is intentionally left unset: the adapter is given a
		// TokenFunc-backed client via WithAdapterClient below (TASK-461 Leg
		// 2), which NewPoller uses instead of constructing a static-token
		// client from this field.
		WebhookSecret: ghCfg.WebhookSecret,
		Repo:          target.repoFullName,
		TriggerLabel:  pilotLabel,
		Polling: &githubSDK.PollingConfig{
			Enabled:  true,
			Interval: interval,
		},
	}

	// GH-4472: per-target board resolution — a project repo carries its own
	// github.project_board; the default adapter repo falls back to the
	// global adapters.github.project_board when it has no project-level
	// override (byte-identical to the pre-GH-4472 default-repo-only path).
	sdkCfg.ProjectBoard = resolveSDKProjectBoard(deps.Cfg, target)

	pollerDeps := sdkcore.PollerDeps{
		Handler: sdkcore.IssueHandlerFunc(func(issueCtx context.Context, ev sdkcore.IssueEvent) (*sdkcore.IssueResult, error) {
			// M7 4d.2c: pass the poller's own repo explicitly so the handler does not
			// have to resolve it from the event by name (ambiguous across same-named repos).
			return handleGithubIssueEventSDK(issueCtx, deps.Cfg, ev, target.projectPath, target.repoFullName, deps.Dispatcher, deps.Runner, deps.Monitor, deps.Program, deps.AlertsEngine, deps.Enforcer, resolveRepoMetrics(deps, target.repoFullName))
		}),
		ProjectPath: target.projectPath,
		// GH-3921: tag every poller-originated log line with the component +
		// repo, so incidents no longer reach the daemon log untagged.
		Logger: repoLog,
	}

	if deps.AutopilotStateStore != nil {
		pollerDeps.ProcessedStore = deps.AutopilotStateStore
	}
	applyGithubExecutionSettings(&pollerDeps, deps.Cfg)

	// M7 4d.2b: per-repo autopilot controller (keyed owner/repo). The default repo
	// falls back to the backwards-compat singular controller. When autopilot is
	// enabled but this repo has no controller, fail loud — its PRs would strand
	// unmerged — but still start the poller so issues are not silently dropped.
	controller := deps.AutopilotControllers[target.repoFullName]
	if controller == nil && target.isDefault {
		controller = deps.AutopilotController
	}
	if controller != nil {
		ctrl := controller
		// GitHub's IssueID is the numeric issue number; forwarded (with the node ID)
		// so the autopilot controller's post-merge gates and board-sync-to-Review work.
		pollerDeps.OnPRCreated = githubOnPRCreatedHandler(ctrl, deps.Runner)
		pollerDeps.IssueMetricsRecorder = ctrl.Metrics()
		// GH-5421: wire the same in-process registry into the reconciler so
		// reconcileOrphanPRs's fallback path can find a fix issue driving an
		// untracked PR's branch, not just the durable-but-differently-keyed
		// HasSpawnedFixForPR claim (see controller.go's reconcileOrphanPRs
		// doc for why that lookup alone misses this case).
		if deps.Runner != nil {
			ctrl.SetBorrowedBranchLookup(deps.Runner)
		}
		// GH-5336: wire poller skip/dispatch counters for the GitHub SDK path
		// too — unlike the in-tree GitLab/AzureDevOps pollers, this was never
		// hooked up, so recordSkip calls inside the SDK poller (poller.go:962)
		// were silent no-ops here. Wiring it also gives us a place to add a
		// host-side INFO log for the specific "pending_dependency" reason:
		// the SDK only logs that one at Debug in its parallel-mode path
		// (poller.go:1072), invisible at production's `level: info` — which
		// is exactly why the #5322/#5325 deadlock (2026-09-06) left zero
		// daemon.log lines for over two hours.
		pollerDeps.PollerMetrics = newGithubPollerMetricsAdapter(ctrl.Metrics(), repoLog)
	} else if len(deps.AutopilotControllers) > 0 {
		repoLog.Error("GitHub SDK poller: no autopilot controller for repo — PRs from this repo will not be auto-merged; check projects[] vs autopilot config")
	}

	// GH-2201/GH-2242: task-queued gate + completed-execution guard.
	// GH-4276: storeTaskChecker is scoped to this poller's own project so a
	// same-numbered task_id active in a different project never counts here.
	// GH-4347: terminalCompletionChecker wraps deps.Store rather than passing
	// it directly — see its doc comment for why the raw Store.HasCompletedExecution
	// method under-recognizes a no_op outcome as "done".
	//
	// execChecker is also kept as a local (not just handed to pollerDeps) so
	// GH-5212's stalled re-arm sweep can be started against the same
	// store/ghClient/repo/triggerLabel wiring below — that sweep runs
	// outside the SDK poller's own admission path (see runStalledRearmSweepLoop's
	// doc comment for why), so it can't simply reuse pollerDeps.ExecutionChecker.
	var execChecker terminalCompletionChecker
	if deps.Store != nil {
		pollerDeps.TaskChecker = storeTaskChecker{store: deps.Store, projectPath: target.projectPath}
		// GH-5139: ghClient/repoOwner/repoName/triggerLabel let
		// terminalCompletionChecker probe GitHub for a genuine post-cancel
		// relabel/reopen and re-arm the task-id — see its doc comment.
		execChecker = newPollerExecutionChecker(terminalCompletionChecker{
			store:        deps.Store,
			ghClient:     newGitHubClient(deps.Cfg),
			repoOwner:    repoOwner,
			repoName:     repoName,
			triggerLabel: pilotLabel,
			botLogin:     githubBotLogin(deps.Cfg),
			capGate:      deps.Runner.DailyCapGate(), // GH-5808: nil-safe, nil = no cap
		})
		pollerDeps.ExecutionChecker = execChecker
		// GH-7061: the retry route applies its label gesture with the same
		// client, repo and trigger label that these probes read.
		deps.TaskRetry.add(target.projectPath, execChecker)
	}

	// GH-2802: pre-flight judge (CC subprocess, no API key) — mirrors the
	// in-tree gating incl. the claude-binary lookup.
	if judge := newPreFlightJudge(deps.Cfg, target.repoFullName, controller, deps.AlertsEngine, repoLog); judge != nil {
		judge.ghClient = client
		pollerDeps.PreFlightJudge = judge
		if deps.Store != nil {
			// GH-4842: wire the per-repo controller (may be nil) so a
			// preflight decline of a Pilot-spawned fix issue can react
			// via the owner-death path.
			// GH-5400: also wire the in-process Runner (may be nil) so a
			// decline that fires against a task_id with a live execution
			// (stale-label/rearm race) cancels it instead of letting it
			// run straight through to a PR.
			pollerDeps.ExecutionSaver = storeExecutionSaver{store: deps.Store, cfg: deps.Cfg, controller: controller, runner: deps.Runner}
		}
	}

	// Rate-limit retry scheduler. The retry callback re-fetches the issue via the
	// SDK client and re-enters the SDK handler path, so the whole retry loop stays
	// on core.IssueEvent. Priority is left "" on retry — it only affects queue
	// ordering and the event is already past candidate selection.
	// TASK-461 Leg 2: sdkClient is the shared TokenFunc-backed client passed
	// in by the caller (one client per fan-out, not per repo).
	sdkClient := client
	rateLimitScheduler := executor.NewScheduler(executor.DefaultSchedulerConfig(), nil)
	rateLimitScheduler.SetRetryCallback(githubRetryCallback(deps, target, sdkClient, repoOwner, repoName, controller))
	rateLimitScheduler.SetExpiredCallback(func(expiredCtx context.Context, pendingTask *executor.PendingTask) {
		logging.WithComponent("scheduler").Error("Task exceeded max retry attempts",
			slog.String("task_id", pendingTask.Task.ID),
			slog.Int("attempts", pendingTask.Attempts),
		)
	})
	if schErr := rateLimitScheduler.Start(ctx); schErr != nil {
		logging.WithComponent("start").Warn("Failed to start rate limit scheduler (SDK path)", slog.Any("error", schErr))
	}
	pollerDeps.RateLimitScheduler = sdkRateLimitScheduler{scheduler: rateLimitScheduler}

	// M7 4d.4: PRs for SDK-managed repos go through the SDK client instead of the gh
	// CLI. Startup-time registration keyed by "github:owner/repo" — the runner falls
	// back to gh CLI for any github task without a registered creator.
	if deps.Runner != nil {
		deps.Runner.RegisterPRCreator("github:"+target.repoFullName, sdkshim.NewGitHubPRCreator(sdkClient, repoOwner, repoName))
		// GH-4656: register the same repo's issue-state checker alongside its
		// PR creator, on the same sdkClient — in-process, ghbudget-visible
		// reads for the pickup-time and PR-creation preflight guards.
		deps.Runner.RegisterIssueStateChecker("github:"+target.repoFullName, sdkshim.NewGitHubIssueStateChecker(sdkClient))
		// GH-5053: register the in-tree github adapter (github_base_presence_probe.go)
		// as this repo's base-presence probe — an in-process
		// FileExistsOnDefaultBranch/IssueOrPRState/LinkedPRNumbers implementation for
		// the GH-5052 dispatcher claim-path hold check, replacing the gh-CLI shellout
		// fallback (ghCLIBasePresenceProbe, base_presence.go) that only applies when
		// no probe is registered for a repo.
		deps.Runner.RegisterBasePresenceProbe("github:"+target.repoFullName, newGitHubBasePresenceProbe(deps.Cfg))
	}

	// TASK-461 Leg 2: WithAdapterClient injects the shared TokenFunc-backed
	// client so NewPoller reuses it instead of constructing a static-token
	// client from sdkCfg.Token (which is now left unset) — the Poller, its
	// MergeWaiter, and board sync/source all inherit it.
	githubPoller := githubSDK.New(sdkCfg, githubSDK.WithAdapterClient(client)).NewPoller(pollerDeps)

	// GH-4110: publish the SDK poller handle to the shared repo-keyed registry so
	// the main.go sub-issue-skip / done-remark / stale-label loops can mark/clear it.
	// NewPoller returns the core.Poller interface (Start only), so assert to the
	// mark/clear surface and fail loud if a future SDK drops it.
	if deps.GitHubPollers != nil {
		if marker, ok := githubPoller.(githubProcessedMarker); ok {
			deps.GitHubPollers.add(target.repoFullName, marker)
		} else {
			repoLog.Error("GitHub SDK poller does not expose MarkProcessed/ClearProcessed; cross-poller sub-issue skip and stale-label recovery cannot reach it (GH-4110)")
		}
	}

	repoLog.Info("GitHub SDK poller started",
		slog.String("label", pilotLabel),
		slog.String("token_source", string(tokenSource)),
		slog.Duration("interval", interval),
		slog.Bool("default_repo", target.isDefault),
		slog.Bool("board_wired", sdkCfg.ProjectBoard != nil),
	)
	deps.SafeAdapterGo(ctx, "github:"+target.repoFullName, func() {
		if err := githubPoller.Start(ctx); err != nil {
			repoLog.Error("GitHub SDK poller failed",
				slog.Any("error", err),
			)
		}
	})

	// GH-5212: stalled-row re-arm sweep, run alongside (not inside) the SDK
	// poller's own admission loop — see runStalledRearmSweepLoop's doc
	// comment for why a pilot-blocked issue can never reach that loop's
	// ExecutionChecker hook directly. Same cadence as the poller itself so a
	// relabel/reopen is noticed on a comparable timescale, throttled
	// per-issue via the shared repickBackoff window so it never becomes a
	// hot per-tick GitHub API loop.
	if execChecker.ghClient != nil {
		deps.SafeAdapterGo(ctx, "github:"+target.repoFullName+":stalled-rearm", func() {
			runStalledRearmSweepLoop(ctx, execChecker, target.projectPath, interval, repoLog)
		})
	}
	return true
}
