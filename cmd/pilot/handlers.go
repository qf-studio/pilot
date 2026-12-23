package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	sdkcore "github.com/qf-studio/studio-sdk/sdk/core"
	gitlabSDK "github.com/qf-studio/studio-sdk/sdk/integrations/gitlab"
	planeSDK "github.com/qf-studio/studio-sdk/sdk/integrations/plane"

	"github.com/qf-studio/pilot/internal/adapters/github"
	"github.com/qf-studio/pilot/internal/adapters/linear"
	"github.com/qf-studio/pilot/internal/adapters/sdkshim"
	"github.com/qf-studio/pilot/internal/alerts"
	"github.com/qf-studio/pilot/internal/autopilot"
	"github.com/qf-studio/pilot/internal/budget"
	"github.com/qf-studio/pilot/internal/config"
	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/ghissue"
	"github.com/qf-studio/pilot/internal/logging"
	githubSDK "github.com/qf-studio/studio-sdk/sdk/integrations/github"
)

// logGitHubAPIError logs a warning when a GitHub API call fails.
func logGitHubAPIError(operation string, owner, repo string, issueNum int, err error) {
	if err != nil {
		logging.WithComponent("github").Warn("GitHub API call failed",
			slog.String("operation", operation),
			slog.String("repo", owner+"/"+repo),
			slog.Int("issue", issueNum),
			slog.Any("error", err),
		)
	}
}

// resolveProjectBaseBranch returns the configured default/branch_from for the given
// project path, or "" when no project matches. Used by adapter handlers to honor
// `default_branch` / `branch_from` overrides (GH-2290).
func resolveProjectBaseBranch(cfg *config.Config, projectPath string) string {
	if cfg == nil {
		return ""
	}
	return cfg.FindProjectByPath(projectPath).ResolveBaseBranch()
}

var (
	// fencedCodeBlockRe strips ```...``` fenced code blocks (DOTALL) so a
	// footer quoted inside one is never mistaken for the real trailing
	// marker (GH-5390).
	fencedCodeBlockRe = regexp.MustCompile("(?s)```.*?```")

	// inlineCodeSpanRe strips single-line `...` inline code spans so a
	// footer quoted inline (e.g. a bug report describing the format) is
	// never mistaken for the real trailing marker (GH-5390).
	inlineCodeSpanRe = regexp.MustCompile("`[^`\n]*`")

	// autopilotMetaFooterLineRe matches the autopilot-meta HTML comment only
	// when it is the *entire* content of a line (after trimming).
	autopilotMetaFooterLineRe = regexp.MustCompile(`^<!-- autopilot-meta(.*)-->$`)

	autopilotBranchFieldRe    = regexp.MustCompile(`\bbranch:(\S+)`)
	autopilotPRFieldRe        = regexp.MustCompile(`\bpr:(\d+)`)
	autopilotIterationFieldRe = regexp.MustCompile(`\biteration:(\d+)`)
	autopilotSHAFieldRe       = regexp.MustCompile(`\bsha:(\S+)`)

	// autopilotBranchCharsRe is the ref-safe character set a parsed branch
	// value must be restricted to (GH-5390).
	autopilotBranchCharsRe = regexp.MustCompile(`^[A-Za-z0-9._/-]+$`)
)

// extractAutopilotMetaFooter returns the raw `<!-- autopilot-meta ... -->`
// comment text, but only when it is the last non-empty line of the body
// (the documented placement) and lies outside any fenced code block or
// inline code span. Returns "" otherwise.
//
// GH-5390: before this gate, the field regexes matched `<!-- autopilot-meta
// ... -->` anywhere in the body with no positional or validation
// constraints. An issue that merely quotes the documented footer format —
// in backticks, in a fenced code block, or as a placeholder example, the
// way a bug report or task doc naturally would — was parsed as if it
// carried a real footer and got dispatched onto that bogus branch (this
// issue's own body is an instance of the failure mode it describes).
func extractAutopilotMetaFooter(body string) string {
	stripped := fencedCodeBlockRe.ReplaceAllString(body, "")
	stripped = inlineCodeSpanRe.ReplaceAllString(stripped, "")

	lines := strings.Split(stripped, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		if autopilotMetaFooterLineRe.MatchString(line) {
			return line
		}
		// The last non-empty line isn't the footer — not the documented
		// placement, so nothing earlier in the body counts either.
		return ""
	}
	return ""
}

// isValidAutopilotBranch reports whether branch is a plausible pilot branch
// name: it must start with "pilot/" and use only ref-safe characters
// (GH-5390). Without this check, descriptive or placeholder text quoted
// from the documented footer format (e.g. a literal "pilot/GH-<issue>" in
// a bug report) would be accepted as a real git ref.
func isValidAutopilotBranch(branch string) bool {
	if !strings.HasPrefix(branch, "pilot/") {
		return false
	}
	if strings.Contains(branch, "..") || strings.HasSuffix(branch, "/") || strings.HasSuffix(branch, ".lock") {
		return false
	}
	return autopilotBranchCharsRe.MatchString(branch)
}

// parseAutopilotBranch extracts the target branch from an autopilot-fix issue's metadata comment.
// Returns empty string if no metadata found, if the footer isn't the last
// non-empty line of the body, or if the parsed branch value fails
// isValidAutopilotBranch (logged at Warn — GH-5390).
// Supports both old format (branch:X) and new format (branch:X pr:N).
func parseAutopilotBranch(body string) string {
	footer := extractAutopilotMetaFooter(body)
	if footer == "" {
		return ""
	}
	m := autopilotBranchFieldRe.FindStringSubmatch(footer)
	if len(m) < 2 {
		return ""
	}
	branch := m[1]
	if !isValidAutopilotBranch(branch) {
		logging.WithComponent("github").Warn("autopilot-meta footer branch failed validation, falling back to default branch",
			slog.String("branch", branch),
		)
		return ""
	}
	return branch
}

// parseAutopilotPR extracts the PR number from an autopilot-fix issue's metadata comment.
// Returns 0 if no PR metadata found. Used for --from-pr session resumption (GH-1267).
func parseAutopilotPR(body string) int {
	footer := extractAutopilotMetaFooter(body)
	if footer == "" {
		return 0
	}
	m := autopilotPRFieldRe.FindStringSubmatch(footer)
	if len(m) < 2 {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// parseAutopilotIteration extracts the CI fix iteration counter from an issue's metadata comment.
// Returns 0 if no iteration metadata found (GH-1566).
func parseAutopilotIteration(body string) int {
	footer := extractAutopilotMetaFooter(body)
	if footer == "" {
		return 0
	}
	m := autopilotIterationFieldRe.FindStringSubmatch(footer)
	if len(m) < 2 {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// isPlausibleGitSHA reports whether sha is 7-40 hex characters, the range a
// real (abbreviated or full) commit hash falls in.
func isPlausibleGitSHA(sha string) bool {
	if len(sha) < 7 || len(sha) > 40 {
		return false
	}
	for _, c := range sha {
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

// parseAutopilotSHA extracts the original PR's full head commit SHA from an
// autopilot-fix issue's metadata comment. Returns "" if no sha metadata is
// found (older fix issues created before GH-5348, or issues with no resolved
// HeadSHA at creation time) or if the captured token isn't a plausible git
// commit hash (GH-5351) — git accepts abbreviated hashes down to 4 chars in
// practice but pads its own short-SHA output to 7, and a full SHA-1 is 40;
// anything outside [7,40] hex chars is metadata corruption, not a real
// commit, and letting it through would hand `git fetch origin <garbage>` to
// ResolveFixContinuationBaseRef instead of failing here where the cause is
// obvious.
//
// GH-5348: branch:X alone is not enough to recover a fix issue's original
// diff — pilot-console #275 showed that when the PR branch is deleted (e.g.
// on PR close), reusing the branch name just creates a fresh branch off
// main, silently discarding the original commits. sha:X carries the full
// commit (not the 7-char prefix in the human-readable Context section) so
// the worktree can be recreated from that exact commit even with the branch
// gone — see ResolveFixContinuationBaseRef.
func parseAutopilotSHA(body string) string {
	footer := extractAutopilotMetaFooter(body)
	if footer == "" {
		return ""
	}
	m := autopilotSHAFieldRe.FindStringSubmatch(footer)
	if len(m) < 2 {
		return ""
	}
	sha := m[1]
	if !isPlausibleGitSHA(sha) {
		return ""
	}
	return sha
}

// resolveAutopilotFixBranch determines the branch to reuse, the PR to resume
// from, and the recorded head SHA for a fix issue, given its labels and body.
// matched=false means neither the footer nor the label applied, so the
// caller should keep its own default pilot/GH-<issue> branch.
//
// GH-5379: the footer is honored whenever it parses, regardless of the
// autopilot-fix label. The documented hand-filed revision-issue flow
// (founder REQUEST-CHANGES; decision memory: Pilot never reads GH comments,
// precedent #5261) files a plain `pilot`-labeled issue carrying the footer
// but NOT autopilot-fix — gating on the label alone silently dropped the
// footer and left the fix on a stray pilot/GH-<issue> branch (pointing at
// main) instead of the original PR's branch (#5361, #5374). The label is
// kept only as a secondary signal reflected in the returned source string
// for logging; it changes no behavior of its own, since parsing the footer
// is a no-op when the footer is absent.
func resolveAutopilotFixBranch(labels []string, body string) (branchName string, fromPR int, fixFromSHA string, source string, matched bool) {
	hasLabel := false
	for _, l := range labels {
		if l == "autopilot-fix" {
			hasLabel = true
			break
		}
	}

	parsed := parseAutopilotBranch(body)
	if parsed == "" {
		return "", 0, "", "", false
	}

	branchName = parsed
	if pr := parseAutopilotPR(body); pr > 0 {
		fromPR = pr
	}
	// GH-5348: recorded head SHA lets the worktree recreate this branch from
	// the exact original commit if it was deleted, instead of silently
	// rebuilding the fix from main (see ResolveFixContinuationBaseRef).
	fixFromSHA = parseAutopilotSHA(body)

	source = "autopilot-meta footer"
	if hasLabel {
		source = "autopilot-fix label + footer"
	}
	return branchName, fromPR, fixFromSHA, source, true
}

// resolveGitHubMemberIDByLogin resolves a GitHub login/email pair to a team member ID
// (GH-634). Uses the global teamAdapter (set at startup); returns "" if no adapter is
// configured or no matching member is found — callers treat "" as "skip RBAC".
func resolveGitHubMemberIDByLogin(login, email string) string {
	if teamAdapter == nil {
		return ""
	}
	memberID, err := teamAdapter.ResolveGitHubIdentity(login, email)
	if err != nil {
		logging.WithComponent("teams").Warn("failed to resolve GitHub identity",
			slog.String("github_user", login),
			slog.Any("error", err),
		)
		return ""
	}
	if memberID != "" {
		logging.WithComponent("teams").Info("resolved GitHub user to team member",
			slog.String("github_user", login),
			slog.String("member_id", memberID),
		)
	}
	return memberID
}

// extractGitHubLabelNames returns label name strings from a GitHub issue (GH-727).
// Used to flow labels into executor.Task for decomposition/complexity decisions.
func extractGitHubLabelNames(issue *github.Issue) []string {
	if issue == nil || len(issue.Labels) == 0 {
		return nil
	}
	names := make([]string, len(issue.Labels))
	for i, l := range issue.Labels {
		names[i] = l.Name
	}
	return names
}

// handleLinearIssueWithResult processes a Linear issue delivered as a SDK core.IssueEvent.
// onClaimed (nil-safe) fires once the dispatch has passed every admission gate
// and won its claim (GH-5703: the Linear start-state move hangs off it).
// ev.SequenceID is already prefixed (e.g. "APP-123") by the SDK adapter — use it directly.
func handleLinearIssueWithResult(ctx context.Context, cfg *config.Config, ev sdkcore.IssueEvent, projectPath string, dispatcher *executor.Dispatcher, runner *executor.Runner, monitor *executor.Monitor, program *tea.Program, alertsEngine *alerts.Engine, enforcer *budget.Enforcer, onClaimed func()) (*linearRun, error) {
	taskID := ev.SequenceID // e.g., "APP-123"; already prefixed by the SDK adapter
	title := ev.Title

	taskDesc := fmt.Sprintf("Linear Issue %s: %s\n\n%s", taskID, title, ev.Body)
	branchName := fmt.Sprintf("pilot/%s", taskID)

	// ResolveRepoForEvent is Phase-0 stub; ErrRepoNotResolved is expected — log and continue.
	if _, _, _, err := sdkshim.ResolveRepoForEvent(cfg, "linear", ev); err != nil && err.Error() != sdkshim.ErrRepoNotResolved.Error() {
		logging.WithComponent("linear").Warn("Unexpected repo resolution error",
			slog.String("task_id", taskID),
			slog.Any("error", err),
		)
	}

	task := &executor.Task{
		ID:                 taskID,
		Title:              title,
		Description:        taskDesc,
		ProjectPath:        projectPath,
		Branch:             branchName,
		CreatePR:           true,
		AcceptanceCriteria: github.ExtractAcceptanceCriteria(ev.Body),
		SourceAdapter:      "linear",
		SourceIssueID:      ev.IssueID,
		Priority:           sdkshim.PriorityFromSDK(ev.Priority),
		BaseBranch:         resolveProjectBaseBranch(cfg, projectPath), // GH-2290
	}

	// GH-1472: Wire Linear client as SubIssueCreator for epic decomposition.
	// Uses internal linear.Client which implements executor.SubIssueCreator.CreateIssue.
	if wss := cfg.Adapters.Linear.GetWorkspaces(); len(wss) > 0 {
		runner.SetSubIssueCreator(linear.NewClient(wss[0].APIKey))
	}

	deps := HandlerDeps{
		Cfg:          cfg,
		Dispatcher:   dispatcher,
		Runner:       runner,
		Monitor:      monitor,
		Program:      program,
		AlertsEngine: alertsEngine,
		Enforcer:     enforcer,
		ProjectPath:  projectPath,
		OnClaimed:    onClaimed,
	}
	// Without a dispatcher there are no admission gates (handleIssueGeneric
	// executes directly), so the work is admitted as of now.
	if dispatcher == nil && onClaimed != nil {
		onClaimed()
	}
	info := IssueInfo{
		TaskID:  taskID,
		Title:   title,
		URL:     fmt.Sprintf("https://linear.app/issue/%s", taskID),
		Adapter: "linear",
		LogMark: "▸",
	}

	hr, execErr := handleIssueGeneric(ctx, deps, info, task)

	// GH-5705: carry the classified outcome next to the SDK result, so the
	// Linear comment and state move follow the execution status rather than
	// Success/PRURL alone.
	return &linearRun{
		Result: &sdkcore.IssueResult{
			Success:    hr.EffectiveSuccess(), // GH-4587/GH-4794: admission-gate declines and superseded/canceled executions are not genuine failures
			BranchName: hr.BranchName,
			PRNumber:   hr.PRNumber,
			PRURL:      hr.PRURL,
			HeadSHA:    hr.HeadSHA,
			Error:      hr.Error,
		},
		Outcome:      linearOutcome(hr),
		BranchName:   hr.BranchName,
		CommitSHA:    hr.HeadSHA,
		BranchPushed: hr.BranchPushed,
		Detail:       linearOutcomeDetail(hr),
	}, execErr
}

// linearOutcome is the classified outcome of a finished handler run: the
// result's Outcome (the runner's tag, or the persisted row status on the
// dispatcher path), else "completed" for a plain success ("" for a failure
// with no classification, e.g. a failed row, which has no result).
func linearOutcome(hr *HandlerResult) string {
	if hr.Result != nil && hr.Result.Outcome != "" {
		return hr.Result.Outcome
	}
	if hr.Success {
		return string(executor.ExecStatusCompleted)
	}
	return ""
}

// linearOutcomeDetail is the execution row's error text for a run whose
// HandlerResult.Error is nil — a rate_limited, stalled or needs_human row
// reports its message in the row's Error string, not as a Go error.
func linearOutcomeDetail(hr *HandlerResult) string {
	if hr.Error == nil && hr.Result != nil {
		return hr.Result.Error
	}
	return ""
}

// handleJiraSDKIssueWithResult processes a Jira issue delivered as a SDK core.IssueEvent
// from the poll path. ev.SequenceID is already "JIRA-PROJ-42" (prefixed by the SDK adapter) —
// use it directly as the task ID to avoid double-prefixing.
func handleJiraSDKIssueWithResult(ctx context.Context, cfg *config.Config, ev sdkcore.IssueEvent, projectPath string, dispatcher *executor.Dispatcher, runner *executor.Runner, monitor *executor.Monitor, program *tea.Program, alertsEngine *alerts.Engine, enforcer *budget.Enforcer) (*sdkcore.IssueResult, error) {
	taskID := ev.SequenceID // "JIRA-PROJ-42"; already prefixed by the SDK adapter
	title := ev.Title

	taskDesc := fmt.Sprintf("Jira Issue %s: %s\n\n%s", taskID, title, ev.Body)
	branchName := fmt.Sprintf("pilot/%s", taskID)

	// ResolveRepoForEvent is Phase-0 stub; ErrRepoNotResolved is expected — log and continue.
	if _, _, _, err := sdkshim.ResolveRepoForEvent(cfg, "jira", ev); err != nil && err.Error() != sdkshim.ErrRepoNotResolved.Error() {
		logging.WithComponent("jira").Warn("Unexpected repo resolution error",
			slog.String("task_id", taskID),
			slog.Any("error", err),
		)
	}

	task := &executor.Task{
		ID:            taskID,
		Title:         title,
		Description:   taskDesc,
		ProjectPath:   projectPath,
		Branch:        branchName,
		CreatePR:      true,
		SourceAdapter: "jira",
		SourceIssueID: ev.IssueID,
		Priority:      sdkshim.PriorityFromSDK(ev.Priority),
		BaseBranch:    resolveProjectBaseBranch(cfg, projectPath), // GH-2290
	}

	deps := HandlerDeps{
		Cfg:          cfg,
		Dispatcher:   dispatcher,
		Runner:       runner,
		Monitor:      monitor,
		Program:      program,
		AlertsEngine: alertsEngine,
		Enforcer:     enforcer,
		ProjectPath:  projectPath,
	}
	info := IssueInfo{
		TaskID:  taskID,
		Title:   title,
		URL:     fmt.Sprintf("%s/browse/%s", cfg.Adapters.Jira.BaseURL, ev.IssueID),
		Adapter: "jira",
		LogMark: "▸",
	}

	hr, execErr := handleIssueGeneric(ctx, deps, info, task)

	issueResult := &sdkcore.IssueResult{
		Success:    hr.EffectiveSuccess(), // GH-4587/GH-4794: admission-gate declines and superseded/canceled executions are not genuine failures
		BranchName: hr.BranchName,
		PRNumber:   hr.PRNumber,
		PRURL:      hr.PRURL,
		HeadSHA:    hr.HeadSHA,
		Error:      hr.Error,
	}

	return issueResult, execErr
}

// handleAsanaIssueWithResult processes an Asana task delivered as a SDK core.IssueEvent.
// ev.SequenceID is already prefixed ("ASANA-<GID>") by the SDK adapter — use it directly.
func handleAsanaIssueWithResult(ctx context.Context, cfg *config.Config, ev sdkcore.IssueEvent, projectPath string, dispatcher *executor.Dispatcher, runner *executor.Runner, monitor *executor.Monitor, program *tea.Program, alertsEngine *alerts.Engine, enforcer *budget.Enforcer) (*sdkcore.IssueResult, error) {
	taskID := ev.SequenceID // "ASANA-<GID>"; already prefixed by the SDK adapter
	title := ev.Title

	taskDesc := fmt.Sprintf("Asana Task %s: %s\n\n%s", taskID, title, ev.Body)
	branchName := fmt.Sprintf("pilot/%s", taskID)

	// ResolveRepoForEvent is Phase-0 stub; ErrRepoNotResolved is expected — log and continue.
	if _, _, _, err := sdkshim.ResolveRepoForEvent(cfg, "asana", ev); err != nil && err.Error() != sdkshim.ErrRepoNotResolved.Error() {
		logging.WithComponent("asana").Warn("Unexpected repo resolution error",
			slog.String("task_id", taskID),
			slog.Any("error", err),
		)
	}

	task := &executor.Task{
		ID:            taskID,
		Title:         title,
		Description:   taskDesc,
		ProjectPath:   projectPath,
		Branch:        branchName,
		CreatePR:      true,
		SourceAdapter: "asana",
		SourceIssueID: ev.IssueID,
		Priority:      sdkshim.PriorityFromSDK(ev.Priority),
		BaseBranch:    resolveProjectBaseBranch(cfg, projectPath), // GH-2290
	}

	deps := HandlerDeps{
		Cfg:          cfg,
		Dispatcher:   dispatcher,
		Runner:       runner,
		Monitor:      monitor,
		Program:      program,
		AlertsEngine: alertsEngine,
		Enforcer:     enforcer,
		ProjectPath:  projectPath,
	}
	info := IssueInfo{
		TaskID:  taskID,
		Title:   title,
		URL:     fmt.Sprintf("https://app.asana.com/0/0/%s", ev.IssueID),
		Adapter: "asana",
		LogMark: "▸",
	}

	hr, execErr := handleIssueGeneric(ctx, deps, info, task)

	issueResult := &sdkcore.IssueResult{
		Success:    hr.EffectiveSuccess(), // GH-4587/GH-4794: admission-gate declines and superseded/canceled executions are not genuine failures
		BranchName: hr.BranchName,
		PRNumber:   hr.PRNumber,
		PRURL:      hr.PRURL,
		HeadSHA:    hr.HeadSHA,
		Error:      hr.Error,
	}

	return issueResult, execErr
}

// buildExecutionComment formats a comment for successful executions.
func buildExecutionComment(result *executor.ExecutionResult, branchName string) string {
	var sb strings.Builder

	sb.WriteString("✅ Pilot completed!\n\n")
	sb.WriteString("| Metric | Value |\n")
	sb.WriteString("|--------|-------|\n")

	// Duration (always present)
	fmt.Fprintf(&sb, "| Duration | %s |\n", result.Duration.Round(time.Second))

	// Model
	if result.ModelName != "" {
		fmt.Fprintf(&sb, "| Model | `%s` |\n", result.ModelName)
	}

	// Tokens
	if result.TokensTotal > 0 {
		fmt.Fprintf(&sb, "| Tokens | %s (↑%s ↓%s) |\n",
			formatTokenCountComment(result.TokensTotal),
			formatTokenCountComment(result.TokensInput),
			formatTokenCountComment(result.TokensOutput))
	}

	// Cost
	if result.EstimatedCostUSD > 0 {
		fmt.Fprintf(&sb, "| Cost | ~$%.2f |\n", result.EstimatedCostUSD)
	}

	// Files changed
	if result.FilesChanged > 0 || result.LinesAdded > 0 || result.LinesRemoved > 0 {
		fmt.Fprintf(&sb, "| Files | %d changed (+%d -%d) |\n",
			result.FilesChanged, result.LinesAdded, result.LinesRemoved)
	}

	// Branch
	if branchName != "" {
		fmt.Fprintf(&sb, "| Branch | `%s` |\n", branchName)
	}

	// PR
	if result.PRUrl != "" {
		fmt.Fprintf(&sb, "| PR | %s |\n", result.PRUrl)
	}

	// Warning line: unfixable pre-push lint issues, and with run_as_user set a
	// failed restore of the settings file after the PR was opened (GH-6626; the
	// in-run intent judge that also wrote it was retired in GH-6157)
	if result.IntentWarning != "" {
		fmt.Fprintf(&sb, "\n⚠️ **Intent Warning:** %s\n", result.IntentWarning)
	}

	return sb.String()
}

// formatTokenCountComment formats a token count for display in comments.
func formatTokenCountComment(tokens int64) string {
	if tokens >= 1000000 {
		return fmt.Sprintf("%.1fM", float64(tokens)/1000000)
	}
	if tokens >= 1000 {
		return fmt.Sprintf("%.1fK", float64(tokens)/1000)
	}
	return fmt.Sprintf("%d", tokens)
}

// handlePlaneIssueWithResult processes a Plane.so work item delivered as a SDK core.IssueEvent.
// ev.SequenceID is already prefixed ("PLANE-42") by the SDK adapter — use it directly.
func handlePlaneIssueWithResult(ctx context.Context, cfg *config.Config, client *planeSDK.Client, ev sdkcore.IssueEvent, projectPath string, dispatcher *executor.Dispatcher, runner *executor.Runner, monitor *executor.Monitor, program *tea.Program, alertsEngine *alerts.Engine, enforcer *budget.Enforcer) (*sdkcore.IssueResult, error) {
	taskID := ev.SequenceID // "PLANE-42"; already prefixed by the SDK adapter
	title := ev.Title

	taskDesc := fmt.Sprintf("Plane Issue %s: %s\n\n%s", taskID, title, ev.Body)
	branchName := fmt.Sprintf("pilot/%s", taskID)

	// ResolveRepoForEvent is Phase-0 stub; ErrRepoNotResolved is expected — log and continue.
	if _, _, _, err := sdkshim.ResolveRepoForEvent(cfg, "plane", ev); err != nil && err.Error() != sdkshim.ErrRepoNotResolved.Error() {
		logging.WithComponent("plane").Warn("Unexpected repo resolution error",
			slog.String("task_id", taskID),
			slog.Any("error", err),
		)
	}

	task := &executor.Task{
		ID:            taskID,
		Title:         title,
		Description:   taskDesc,
		ProjectPath:   projectPath,
		Branch:        branchName,
		CreatePR:      true,
		SourceAdapter: "plane",
		SourceIssueID: ev.IssueID,
		Priority:      sdkshim.PriorityFromSDK(ev.Priority),
		BaseBranch:    resolveProjectBaseBranch(cfg, projectPath), // GH-2290
	}

	// Wire SDK client as SubIssueCreator for epic decomposition (GH-1833)
	subCreatorClient := planeSDK.NewClient(
		cfg.Adapters.Plane.BaseURL,
		cfg.Adapters.Plane.APIKey,
		planeSDK.WithWorkspaceSlug(cfg.Adapters.Plane.WorkspaceSlug),
		planeSDK.WithDefaultProjectID(ev.ProjectID),
	)
	runner.SetSubIssueCreator(subCreatorClient)

	deps := HandlerDeps{
		Cfg:          cfg,
		Dispatcher:   dispatcher,
		Runner:       runner,
		Monitor:      monitor,
		Program:      program,
		AlertsEngine: alertsEngine,
		Enforcer:     enforcer,
		ProjectPath:  projectPath,
	}
	info := IssueInfo{
		TaskID:  taskID,
		Title:   title,
		URL:     fmt.Sprintf("%s/workspaces/%s/projects/%s/work-items/%s", cfg.Adapters.Plane.BaseURL, cfg.Adapters.Plane.WorkspaceSlug, ev.ProjectID, ev.IssueID),
		Adapter: "plane",
		LogMark: "▸",
	}

	hr, execErr := handleIssueGeneric(ctx, deps, info, task)

	issueResult := &sdkcore.IssueResult{
		Success:    hr.EffectiveSuccess(), // GH-4587/GH-4794: admission-gate declines and superseded/canceled executions are not genuine failures
		BranchName: hr.BranchName,
		PRNumber:   hr.PRNumber,
		PRURL:      hr.PRURL,
		HeadSHA:    hr.HeadSHA,
		Error:      hr.Error,
	}

	// Post-execution: one HTML comment for the event (TASK-658, GH-6741)
	if planeNoChanges(execErr, hr) {
		issueResult.Success = false
	}
	if comment, post := planeResultComment(execErr, hr, branchName); post {
		if err := client.AddComment(ctx, cfg.Adapters.Plane.WorkspaceSlug, ev.ProjectID, ev.IssueID, comment); err != nil {
			logging.WithComponent("plane").Warn("Failed to add result comment",
				slog.String("issue_id", ev.IssueID),
				slog.Any("error", err),
			)
		}
	}

	return issueResult, execErr
}

// planeNoChanges reports whether a successful run made no commit and no pull
// request (and was not an epic); such a run counts as not successful (GH-3053).
func planeNoChanges(execErr error, hr *HandlerResult) bool {
	return execErr == nil && hr != nil && hr.Result != nil && hr.Result.Success &&
		!hr.Result.IsEpic && hr.Result.CommitSHA == "" && hr.Result.PRUrl == ""
}

// planeResultComment decides the comment the Plane handler posts after a run
// and returns its HTML; post is false when no comment is posted.
//
// Decision: one comment for each event (TASK-658, GH-6741). A run with a pull
// request posts no comment here: the SDK poller posts the "PR created" comment
// (with a tracking ID, so a rerun does not repeat it) after the handler
// returns. A superseded or canceled run posts nothing (GH-4794/GH-4801).
func planeResultComment(execErr error, hr *HandlerResult, branchName string) (comment string, post bool) {
	switch {
	case execErr != nil:
		return fmt.Sprintf("<p>❌ Pilot execution failed:</p><pre>%s</pre>", execErr.Error()), true
	case hr == nil || hr.Result == nil:
		return "", false
	case planeNoChanges(execErr, hr):
		return fmt.Sprintf("<p>⚠️ Pilot execution completed but no changes were made.</p><p>Duration: %s<br>Branch: <code>%s</code></p><p>No commits or PR were created. The task may need clarification or manual intervention.</p>",
			hr.Result.Duration, branchName), true
	case hr.Result.Success && hr.Result.PRUrl != "":
		return "", false
	case hr.Result.Success:
		return buildPlaneExecutionComment(hr.Result, branchName), true
	case hr.IsTerminalByDesign():
		return "", false
	default:
		return fmt.Sprintf("<p>❌ Pilot execution failed:</p><pre>%s</pre>", hr.Result.Error), true
	}
}

// buildPlaneExecutionComment creates an HTML comment for a successful Plane.so execution.
func buildPlaneExecutionComment(result *executor.ExecutionResult, branchName string) string {
	comment := "<p>✅ Pilot execution completed successfully.</p>"
	if result.PRUrl != "" {
		comment += fmt.Sprintf("<p>🔗 <a href=\"%s\">View Pull Request</a></p>", result.PRUrl)
	}
	comment += fmt.Sprintf("<p>🌿 Branch: <code>%s</code></p>", branchName)
	if result.Duration > 0 {
		comment += fmt.Sprintf("<p>⏱ Duration: %s</p>", result.Duration)
	}
	return comment
}

// handleGitlabIssueWithResult processes a GitLab issue delivered as a SDK core.IssueEvent.
// ev.SequenceID is already prefixed ("GL-42") by the SDK adapter — use it directly.
func handleGitlabIssueWithResult(ctx context.Context, cfg *config.Config, client *gitlabSDK.Client, ev sdkcore.IssueEvent, projectPath string, dispatcher *executor.Dispatcher, runner *executor.Runner, monitor *executor.Monitor, program *tea.Program, alertsEngine *alerts.Engine, enforcer *budget.Enforcer) (*sdkcore.IssueResult, error) {
	taskID := ev.SequenceID // "GL-42"; already prefixed by the SDK adapter
	title := ev.Title

	taskDesc := fmt.Sprintf("GitLab Issue %s: %s\n\n%s", taskID, title, ev.Body)
	branchName := fmt.Sprintf("pilot/%s", taskID)

	// ResolveRepoForEvent is Phase-0 stub; ErrRepoNotResolved is expected — log and continue.
	if _, _, _, err := sdkshim.ResolveRepoForEvent(cfg, "gitlab", ev); err != nil && err.Error() != sdkshim.ErrRepoNotResolved.Error() {
		logging.WithComponent("gitlab").Warn("Unexpected repo resolution error",
			slog.String("task_id", taskID),
			slog.Any("error", err),
		)
	}

	task := &executor.Task{
		ID:            taskID,
		Title:         title,
		Description:   taskDesc,
		ProjectPath:   projectPath,
		Branch:        branchName,
		CreatePR:      true,
		SourceAdapter: "gitlab",
		SourceIssueID: ev.IssueID,
		Priority:      sdkshim.PriorityFromSDK(ev.Priority),
		BaseBranch:    resolveProjectBaseBranch(cfg, projectPath), // GH-2290
	}

	// Wire SDK client directly as PRCreator so the runner creates MRs via
	// the GitLab API instead of the gh CLI.
	runner.SetPRCreator(client)

	deps := HandlerDeps{
		Cfg:          cfg,
		Dispatcher:   dispatcher,
		Runner:       runner,
		Monitor:      monitor,
		Program:      program,
		AlertsEngine: alertsEngine,
		Enforcer:     enforcer,
		ProjectPath:  projectPath,
	}
	info := IssueInfo{
		TaskID:  taskID,
		Title:   title,
		URL:     fmt.Sprintf("%s/%s/-/issues/%s", cfg.Adapters.GitLab.BaseURL, cfg.Adapters.GitLab.Project, ev.IssueID),
		Adapter: "gitlab",
		LogMark: "▸",
	}

	hr, execErr := handleIssueGeneric(ctx, deps, info, task)

	issueResult := &sdkcore.IssueResult{
		Success:    hr.EffectiveSuccess(), // GH-4587/GH-4794: admission-gate declines and superseded/canceled executions are not genuine failures
		BranchName: hr.BranchName,
		PRNumber:   hr.PRNumber,
		PRURL:      hr.PRURL,
		HeadSHA:    hr.HeadSHA,
		Error:      hr.Error,
	}

	// Post-execution: add issue note via SDK client.
	issueIID, _ := strconv.Atoi(ev.IssueID)
	if execErr != nil {
		note := fmt.Sprintf("❌ Pilot execution failed:\n\n%s", execErr.Error())
		if _, err := client.AddIssueNote(ctx, issueIID, note); err != nil {
			logging.WithComponent("gitlab").Warn("Failed to add failure note",
				slog.String("task_id", taskID),
				slog.Any("error", err),
			)
		}
	} else if hr.Result != nil && hr.Result.Success {
		if !hr.Result.IsEpic && hr.Result.CommitSHA == "" && hr.Result.PRUrl == "" { // GH-3053
			note := fmt.Sprintf("⚠️ Pilot execution completed but no changes were made.\n\nDuration: %s\nBranch: %s\n\nNo commits or MR were created. The task may need clarification or manual intervention.",
				hr.Result.Duration, branchName)
			if _, err := client.AddIssueNote(ctx, issueIID, note); err != nil {
				logging.WithComponent("gitlab").Warn("Failed to add note",
					slog.String("task_id", taskID),
					slog.Any("error", err),
				)
			}
			// GH-4817 (TASK-459 Phase 3): only demote to failure when the
			// absent commit/PR is anomalous. A no_op/terminal-by-design
			// outcome deliberately produced no deliverable — consult the
			// recorded classification instead of inferring failure from
			// artifact absence alone (the exact GH-4794 mechanism, which
			// re-arms the vendored SDK poller's unmark-for-retry branch).
			if !hr.IsTerminalByDesign() && !executor.IsNoArtifactExplainedOutcome(hr.Result.Outcome) {
				issueResult.Success = false
			}
		} else {
			var parts []string
			parts = append(parts, "✅ Pilot execution completed successfully!")
			parts = append(parts, "")
			if hr.Result.PRUrl != "" {
				parts = append(parts, fmt.Sprintf("Merge Request: %s", hr.Result.PRUrl))
			}
			if hr.Result.CommitSHA != "" {
				parts = append(parts, fmt.Sprintf("Commit: %s", hr.Result.CommitSHA[:min(8, len(hr.Result.CommitSHA))]))
			}
			parts = append(parts, fmt.Sprintf("Branch: %s", branchName))
			parts = append(parts, fmt.Sprintf("Duration: %s", hr.Result.Duration))
			note := strings.Join(parts, "\n")
			if _, err := client.AddIssueNote(ctx, issueIID, note); err != nil {
				logging.WithComponent("gitlab").Warn("Failed to add success note",
					slog.String("task_id", taskID),
					slog.Any("error", err),
				)
			}
		}
	} else if hr.Result != nil && !hr.IsTerminalByDesign() {
		// GH-4794: a superseded/canceled execution is the success path for
		// "this work is no longer wanted" — don't post a failure note for it.
		note := fmt.Sprintf("❌ Pilot execution failed\n\nError: %s\nDuration: %s", hr.Result.Error, hr.Result.Duration)
		if _, err := client.AddIssueNote(ctx, issueIID, note); err != nil {
			logging.WithComponent("gitlab").Warn("Failed to add failure note",
				slog.String("task_id", taskID),
				slog.Any("error", err),
			)
		}
	}

	return issueResult, execErr
}

// handleAzureDevOpsIssueWithResult processes an Azure DevOps work item delivered as a SDK core.IssueEvent
// from the poll path. ev.SequenceID is already "AZDO-42" (prefixed by the SDK adapter) — use directly.
func handleAzureDevOpsIssueWithResult(ctx context.Context, cfg *config.Config, ev sdkcore.IssueEvent, projectPath string, dispatcher *executor.Dispatcher, runner *executor.Runner, monitor *executor.Monitor, program *tea.Program, alertsEngine *alerts.Engine, enforcer *budget.Enforcer) (*sdkcore.IssueResult, error) {
	taskID := ev.SequenceID // "AZDO-42"; already prefixed by the SDK adapter
	title := ev.Title

	taskDesc := fmt.Sprintf("Azure DevOps Work Item %s: %s\n\n%s", taskID, title, ev.Body)
	branchName := fmt.Sprintf("pilot/%s", taskID)

	// ResolveRepoForEvent is Phase-0 stub; ErrRepoNotResolved is expected — log and continue.
	if _, _, _, err := sdkshim.ResolveRepoForEvent(cfg, "azuredevops", ev); err != nil && err.Error() != sdkshim.ErrRepoNotResolved.Error() {
		logging.WithComponent("azuredevops").Warn("Unexpected repo resolution error",
			slog.String("task_id", taskID),
			slog.Any("error", err),
		)
	}

	task := &executor.Task{
		ID:            taskID,
		Title:         title,
		Description:   taskDesc,
		ProjectPath:   projectPath,
		Branch:        branchName,
		CreatePR:      true,
		SourceAdapter: "azuredevops",
		SourceIssueID: ev.IssueID,
		Priority:      sdkshim.PriorityFromSDK(ev.Priority),
		BaseBranch:    resolveProjectBaseBranch(cfg, projectPath), // GH-2290
	}

	deps := HandlerDeps{
		Cfg:          cfg,
		Dispatcher:   dispatcher,
		Runner:       runner,
		Monitor:      monitor,
		Program:      program,
		AlertsEngine: alertsEngine,
		Enforcer:     enforcer,
		ProjectPath:  projectPath,
	}
	info := IssueInfo{
		TaskID:  taskID,
		Title:   title,
		URL:     fmt.Sprintf("https://dev.azure.com/_workitems/edit/%s", ev.IssueID),
		Adapter: "azuredevops",
		LogMark: "▸",
	}

	hr, execErr := handleIssueGeneric(ctx, deps, info, task)

	issueResult := &sdkcore.IssueResult{
		// GH-4801: azuredevops previously omitted the GH-4587 IsDispatchGated()
		// term (PR#4800 only added IsTerminalByDesign() here) — git history
		// shows GH-4587 was scoped to "GitHub/GitLab SDK translation sites"
		// only, never a deliberate azuredevops exclusion, so unifying onto the
		// shared helper is a genuine bug fix, not a behavior regression.
		Success:    hr.EffectiveSuccess(), // GH-4587/GH-4794: admission-gate declines and superseded/canceled executions are not genuine failures
		BranchName: hr.BranchName,
		PRNumber:   hr.PRNumber,
		PRURL:      hr.PRURL,
		HeadSHA:    hr.HeadSHA,
		Error:      hr.Error,
	}

	return issueResult, execErr
}

// handleGithubIssueEventSDK processes a GitHub issue delivered as a studio-sdk core.IssueEvent
// (M7 Phase 4a). The GitHub adapter always uses the studio-sdk poller now (the
// legacy in-tree GitHub poller/handler was removed; adapters.github.use_sdk_poller
// is deprecated and ignored — see internal/config/config.go), so this is the sole
// GitHub issue handler.
//
// ev.SequenceID is already "GH-42" (prefixed by the SDK adapter) — used verbatim as the task ID to
// avoid a GH-GH-42 double-prefix.
// Board sync is handled at the SDK-poller level (config-driven); the spec-guard gate runs below
// (M7 4d.3).
func handleGithubIssueEventSDK(ctx context.Context, cfg *config.Config, ev sdkcore.IssueEvent, projectPath string, repoFullName string, dispatcher *executor.Dispatcher, runner *executor.Runner, monitor *executor.Monitor, program *tea.Program, alertsEngine *alerts.Engine, enforcer *budget.Enforcer, metrics *autopilot.Metrics) (*sdkcore.IssueResult, error) {
	taskID := ev.SequenceID // "GH-42"; already prefixed by the SDK adapter — do NOT re-prefix
	title := ev.Title

	// GH-5072: PR#5064 residual — the needs-human skip below holds the park,
	// but the studio-sdk bridge drops Skipped/SkipReason converting
	// core.IssueResult -> github.IssueResult (sdk adapter.go:98-113), so the
	// vendor poller reads the skip as "failed without PR" and unmarks the
	// issue for retry (poller.go:1169-1175) — every subsequent poll tick
	// re-enters this function. Arming handler_common.go:198's shared repick
	// backoff on the skip can't reach into the vendor's own dispatch loop
	// (GetIssue refresh + preflight judge run before this function is even
	// called — sdk leg, deferred per GH-5072 non-goals), but it DOES close
	// the host's own hole: consult it here, before repeating the GH-4050
	// issue fetch, spec-guard, and pilot-in-progress label/comment writes
	// this function would otherwise redo every ~30s while parked.
	if dispatcher != nil {
		repickBackoff.setPersister(dispatcher)
	}
	backoffKey := repickBackoffKey(projectPath, taskID)
	if dispatcher != nil && !repickBackoff.allow(backoffKey) {
		logging.WithComponent("github").Debug("SDK-dispatch: repick backoff window still active for needs-human park, skipping",
			slog.String("task_id", taskID),
		)
		return &sdkcore.IssueResult{Success: false, Skipped: true, SkipReason: skipReasonNeedsHuman}, nil
	}

	// Resolve owner/repo. M7 4d.2c: the per-repo SDK poller passes its repo
	// explicitly (repoFullName) because resolveGithubRepo matches by repo NAME only
	// and is ambiguous when two projects share a repo name under different owners
	// (repo_resolver.go documents this limitation). Event-based resolution remains
	// the fallback for the webhook / rate-limit-retry paths that don't carry it.
	var repoOwner, repoName string
	if repoFullName != "" {
		if parts := strings.SplitN(repoFullName, "/", 2); len(parts) == 2 {
			repoOwner, repoName = parts[0], parts[1]
		}
	}
	if repoOwner == "" || repoName == "" {
		_, ro, rn, resolveErr := sdkshim.ResolveRepoForEvent(cfg, "github", ev)
		if resolveErr != nil && resolveErr.Error() != sdkshim.ErrRepoNotResolved.Error() {
			logging.WithComponent("github").Warn("Unexpected repo resolution error",
				slog.String("task_id", taskID),
				slog.Any("error", resolveErr),
			)
		}
		repoOwner, repoName = ro, rn
	}

	// GH-4050: Fetch the real issue so State (and author, for MemberID) flow into the
	// task the same way the legacy in-tree path sets them. sdkcore.IssueEvent doesn't
	// surface issue state — without it, an empty State + empty Labels combo bypasses
	// the epic.go parent-done gate and permits spurious sub-issue spawning on
	// re-dispatch of a closed/merged parent (GH-201 OAuth dispatch loop).
	//
	// GH-5849: the fetch runs before the admission checks (it has no side effects)
	// because ev is a pre-slot-wait snapshot — the SDK poller blocks on its
	// concurrency semaphore after it marks the issue processed, so by the time
	// this function runs the issue may have been closed or relabeled. The live
	// labels drive the admission checks and the task's Labels below.
	issueNum, _ := strconv.Atoi(ev.IssueID)
	var issueState, memberID string
	// GH-4631: default to the poll-tick snapshot; overwritten below with the
	// fresh GET body when the fetch succeeds, so the spec-quality gate
	// validates the current issue body rather than a stale list-snapshot.
	specBody := ev.Body
	var specClient *githubSDK.Client
	var realIssue *githubSDK.Issue
	// Fail open on fetch failure: liveLabels stays the ev.Labels snapshot.
	liveLabels := ev.Labels
	if repoOwner != "" && repoName != "" {
		if ghToken, _ := resolveGitHubToken(cfg); ghToken != "" {
			// TASK-461 Leg 2: built via newGitHubSDKClient for uniformity with
			// the daemon-lifetime sites — this per-event client already
			// re-resolved ghToken fresh above, so the swap is low-risk, not a
			// behavior fix.
			specClient = newGitHubSDKClient(cfg, githubTaskClientOpts...)
			if realIssue = fetchGithubIssueForSDKTask(ctx, specClient, repoOwner, repoName, issueNum, taskID); realIssue != nil {
				issueState = realIssue.State
				memberID = resolveGitHubMemberIDByLogin(realIssue.User.Login, realIssue.User.Email)
				specBody = realIssue.Body
				liveLabels = make([]string, 0, len(realIssue.Labels))
				for _, l := range realIssue.Labels {
					liveLabels = append(liveLabels, l.Name)
				}
			}
		}
	}

	// GH-5849: live admission check — the issue was closed, lost the trigger
	// label, or gained an admission-blocking label while it waited for a slot.
	// Only runs on positive evidence (successful fetch); a failed fetch fails
	// open. Same GH-5072 reasoning as the needs-human skip below: the SDK
	// bridge drops Skipped, so the poller unmarks and re-picks — park the key
	// in the repick backoff to damp that loop.
	if realIssue != nil {
		triggerLabel := "pilot"
		if cfg != nil && cfg.Adapters != nil && cfg.Adapters.GitHub != nil && cfg.Adapters.GitHub.PilotLabel != "" {
			triggerLabel = cfg.Adapters.GitHub.PilotLabel
		}
		if reason := githubLiveAdmissionSkipReason(issueState, liveLabels, triggerLabel); reason != "" {
			logging.WithComponent("github").Info("SDK-dispatch: skipping admission, live issue no longer eligible",
				slog.String("task_id", taskID),
				slog.String("reason", reason),
			)
			if dispatcher != nil {
				repickBackoff.recordGrowingPark(backoffKey)
			}
			return &sdkcore.IssueResult{Success: false, Skipped: true, SkipReason: reason}, nil
		}
	}

	// GH-5056: admission backstop — an issue carrying pilot-needs-human must
	// never be (re-)admitted through this chokepoint, no matter what
	// unmarked it. The SDK poller's own candidate filter (studio-sdk
	// poller.go:742-815) checks pilot-in-progress/done/blocked/needs-
	// clarification/failed/retry-ready but never pilot-needs-human — and a
	// park (escalateBasePresenceHold, autopilot's escalateAndHold) strips
	// pilot-in-progress while leaving the pilot trigger label standing, so
	// once isTaskStillQueued goes false the poller unmarks and re-dispatches
	// after its 5-min grace: re-hold, re-escalate, on a slow loop that
	// re-blocks this project's queue head each cycle. Checked before any
	// other side effect (spec-guard, pilot-in-progress label/comment, task
	// construction, dispatch) so a re-admitted needs-human issue costs
	// nothing beyond this one check.
	if githubEventHasNeedsHumanLabel(liveLabels) {
		logging.WithComponent("github").Info("SDK-dispatch: skipping admission, issue carries pilot-needs-human",
			slog.String("task_id", taskID),
			slog.String("reason", labelPilotNeedsHumanSDK),
		)
		// GH-5072: arm the backoff so a re-pick within the cooldown window is
		// caught by the allow() check above instead of repeating this skip's
		// cost every poll tick. A park (GH-7188), not recordDrop or
		// recordClaimLostDrop: this is a deliberate skip, not a failed
		// dispatch attempt and not a lost claim, so it sets the wait and
		// counts toward neither dispatcherRepickHardCap nor
		// terminalDropPilotStripThreshold. The wait grows (GH-7200), because
		// the pre-flight judge ran before this handler: each offer of a
		// parked issue costs a model call.
		if dispatcher != nil {
			repickBackoff.recordGrowingPark(backoffKey)
		}
		return &sdkcore.IssueResult{Success: false, Skipped: true, SkipReason: skipReasonNeedsHuman}, nil
	}

	// GH-6020: open-PR admission gate — an issue whose pilot branch already
	// has an open PR must not start a second run. Autopilot's redrive
	// (Controller.redriveHeldPR) deliberately strips pilot-needs-human when
	// a new commit lands on a held PR, and a failed execution row is not
	// terminal, so neither the label backstop above nor the SDK poller's
	// candidate filter (which never looks at PRs) stops a fresh worktree
	// being cut from origin/main and the PR's work re-implemented. A lookup
	// error or missing client admits (fail open) so a GitHub blip can't
	// wedge the queue.
	if specClient != nil && repoOwner != "" && repoName != "" {
		prBranch := fmt.Sprintf("pilot/%s", taskID)
		hasOpenPR, prErr := specClient.FindOpenPRByBranch(ctx, repoOwner, repoName, prBranch)
		switch {
		case prErr != nil:
			logging.WithComponent("github").Warn("SDK-dispatch: open-PR lookup failed, admitting issue",
				slog.String("task_id", taskID),
				slog.Any("error", prErr),
			)
		case hasOpenPR:
			logging.WithComponent("github").Info("SDK-dispatch: skipping admission, pilot branch has an open PR",
				slog.String("task_id", taskID),
				slog.String("branch", prBranch),
				slog.String("reason", skipReasonOpenPR),
			)
			// Same backoff arming as the needs-human park (GH-5072): the
			// SDK bridge drops Skipped, so the poller re-picks every tick.
			if dispatcher != nil {
				repickBackoff.recordGrowingPark(backoffKey)
			}
			return &sdkcore.IssueResult{Success: false, Skipped: true, SkipReason: skipReasonOpenPR}, nil
		}
	}

	taskDesc := fmt.Sprintf("GitHub Issue %s: %s\n\n%s", taskID, title, ev.Body)
	branchName := fmt.Sprintf("pilot/%s", taskID)

	// GH-489/GH-1267/GH-5379: reuse the original branch for fix issues so the
	// fix lands on the same branch as the failed PR, and extract the PR
	// number for --from-pr session resumption. See resolveAutopilotFixBranch
	// for why this keys off the autopilot-meta footer rather than the
	// autopilot-fix label.
	var fromPR int
	var fixFromSHA string
	if fb, fp, fs, source, matched := resolveAutopilotFixBranch(ev.Labels, ev.Body); matched {
		branchName = fb
		fromPR = fp
		fixFromSHA = fs
		logging.WithComponent("github").Info("Reusing branch from autopilot-meta footer",
			slog.String("task_id", taskID),
			slog.String("branch", branchName),
			slog.Int("from_pr", fromPR),
			slog.String("source", source),
		)
	}
	// GH-6183: an owner-death re-armed source carries its dead fix issue's
	// branch in a comment footer, not in the body — continue that branch
	// (verified on the remote) instead of cutting a fresh worktree from main.
	// Only reached when the body footer did not already resolve a branch.
	if specClient != nil {
		branchName, fromPR, fixFromSHA = continueRearmBranch(ctx, specClient, repoOwner, repoName, issueNum, projectPath, taskID, liveLabels, branchName, fromPR, fixFromSHA)
	}
	// GH-6233: a pre-PR hold leaves its pushed branch and sha in a hold-meta
	// comment footer, with no PR. When neither footer above resolved a branch,
	// continue the held branch instead of redoing the work from the default branch.
	var continueBranchSHA string
	if specClient != nil {
		branchName, continueBranchSHA = continueHeldBranch(ctx, specClient, repoOwner, repoName, issueNum, projectPath, taskID, branchName, fromPR)
	}
	// GH-5421: record the borrowed branch/origin-PR before dispatch so the
	// primary SDK OnPRCreated hook (githubOnPRCreatedHandler in
	// poller_github.go) can route this task's resulting PR to
	// OnPRCreatedForFixIssue instead of losing it to
	// Controller.OnPRCreated's branch/issue guard (GH-5409) — GH-5413 only
	// wired that routing into the rate-limit retry path, not this primary
	// one, which is the gap this issue closes. Only recorded when the
	// resolved branch actually differs from this task's own default branch
	// (fromPR > 0 alone isn't enough — resolveAutopilotFixBranch's fallback
	// sources can in principle resolve back to the task's own branch).
	if fromPR > 0 && branchName != fmt.Sprintf("pilot/%s", taskID) && runner != nil {
		runner.RecordBorrowedBranch(taskID, branchName, fromPR)
	}

	// M7 4d.3: pre-dispatch spec quality gate on the SDK path (GH-2619 parity —
	// previously exclusive to the legacy in-tree handler). The issue is
	// reconstructed from the event; labels ride along so the
	// pilot-skip-spec-check opt-out works.
	if specClient != nil {
		specLabels := make([]githubSDK.Label, 0, len(liveLabels))
		for _, l := range liveLabels {
			specLabels = append(specLabels, githubSDK.Label{Name: l})
		}
		specIssue := &githubSDK.Issue{Number: issueNum, Title: title, Body: specBody, Labels: specLabels}
		parentResolver := func(parentNum int) (*githubSDK.Issue, error) {
			return specClient.GetIssue(ctx, repoOwner, repoName, parentNum)
		}
		if specResult := ghissue.ValidateSpec(specIssue, parentResolver); !specResult.Valid && specResult.SkipReason == "" {
			applySpecGuardSDK(ctx, specClient, repoOwner, repoName, specIssue, specResult.FailureReasons)
			return &sdkcore.IssueResult{Success: false, Skipped: true, SkipReason: "spec_incomplete"}, nil
		}
	}

	// GH-4687: apply pilot-in-progress at the start of work on the SDK-dispatch
	// path. Since the 2026-07-16 SDK-poller cutover this was the only dispatch
	// path with zero label operations — the legacy webhook-only handler
	// (internal/pilot/pilot.go:1191) was the sole producer — which permanently
	// disabled recoverOrphanedIssues (studio-sdk poller.go:350-380, cannot find
	// in-flight issues by label after a restart) and made the pilot-in-progress
	// removal at controller.go:3014 a silent no-op on every poller-dispatched
	// issue. studio-sdk's Notifier.NotifyTaskStarted is already tested and
	// auto-creates the label via AddLabels if the repo doesn't have it yet.
	// Mirrors the non-fatal (WARN-only) pattern at pilot.go:1191-1195 and
	// controller.go:3011-3015 — labeling must never block dispatch.
	// TASK-459 Phase 3 Task 5b: skip the pilot-in-progress label/comment write
	// only on positive evidence the issue is already closed. issueState is ""
	// on fetch failure or when specClient is nil (fail-open default set above,
	// GH-4050) — treat that as unknown, not closed, so the label still fires
	// when state can't be determined. Mirrors the surfaceStalledIssue guard
	// (dispatcher.go).
	// notifyAttempted and labelTracker are captured here (rather than kept
	// local to the block below) so the post-dispatch unwind further down —
	// GH-4961 — can reuse the exact same client/label/tracker that applied
	// pilot-in-progress, without re-deriving them.
	var notifyAttempted bool
	var pilotLabel string
	var labelTracker *alerts.DeadManTracker
	if specClient != nil && issueState != githubSDK.StateClosed {
		if cfg.Adapters != nil && cfg.Adapters.GitHub != nil {
			pilotLabel = cfg.Adapters.GitHub.PilotLabel
		}
		if pilotLabel == "" {
			pilotLabel = "pilot"
		}
		// TASK-441 L2 (GH-4709): dead-man tracker for this path — the exact
		// seam that went silent for 19 days (GH-4687) with zero errors
		// surfaced, because nothing called it at all. RecordAttempt fires
		// regardless of outcome, so a future "wired to nothing" regression
		// (zero attempts despite issues flowing) is detectable the same way
		// zero attempts already are (Stale) instead of hiding behind an
		// error-only counter.
		labelTracker = alertsEngine.RegisterDeadManTracker(
			labelLifecycleDeadManTrackerName(repoOwner+"/"+repoName),
			alerts.AlertTypeLabelLifecycleFailureStreak,
			alerts.DefaultDeadManFailureThreshold,
			alerts.DefaultDeadManWindow,
		)
		notifyAttempted = true
		labelTracker.RecordAttempt()
		// GH-5300: only the label applies pre-claim now — the "started
		// working" comment moved to the OnClaimed hook below (deps
		// construction) so it fires after the dispatch actually wins the
		// claim, not before the attempt is even made.
		if err := applyGithubInProgressLabelSDK(ctx, specClient, repoOwner, repoName, issueNum); err != nil {
			labelTracker.RecordFailure(map[string]string{"repo": repoOwner + "/" + repoName})
			logging.WithComponent("github").Warn("Failed to apply pilot-in-progress label (SDK path)",
				slog.String("task_id", taskID),
				slog.Int("issue", issueNum),
				slog.Any("error", err))
		} else {
			labelTracker.RecordSuccess()
		}
	} else if specClient != nil {
		logging.WithComponent("github").Info("SDK-dispatch: issue already closed, skipping pilot-in-progress label and comment",
			slog.String("task_id", taskID),
			slog.Int("issue", issueNum))
	}

	task := &executor.Task{
		ID:                 taskID,
		Title:              title,
		Description:        taskDesc,
		ProjectPath:        projectPath,
		Branch:             branchName,
		CreatePR:           true,
		SourceAdapter:      "github",
		SourceIssueID:      ev.IssueID,
		Priority:           sdkshim.PriorityFromSDK(ev.Priority),
		BaseBranch:         resolveProjectBaseBranch(cfg, projectPath), // GH-2290
		MemberID:           memberID,                                   // GH-634: RBAC lookup
		Labels:             liveLabels,                                 // GH-727/GH-5849: live labels (ev.Labels on fetch failure) for complexity/no-decompose classifier
		AcceptanceCriteria: github.ExtractAcceptanceCriteria(ev.Body),  // GH-920: acceptance criteria in prompts
		FromPR:             fromPR,                                     // GH-1267: session resumption from PR context
		FixFromSHA:         fixFromSHA,                                 // GH-5348: recreate a deleted fix branch from the original commit
		ContinueBranchSHA:  continueBranchSHA,                          // GH-6233: continue the branch a pre-PR hold pushed
		// Propagate parent state so isParentDone() can refuse sub-issue creation
		// when the daemon re-dispatches a closed/merged parent (GH-201 gate parity).
		State: issueState,
	}
	if repoOwner != "" && repoName != "" {
		// M7 4d.4: lets the runner select the startup-registered SDK PR creator
		// ("github:owner/repo"); tasks without it keep the gh-CLI path.
		task.SourceRepo = repoOwner + "/" + repoName
	}

	deps := HandlerDeps{
		Cfg:          cfg,
		Dispatcher:   dispatcher,
		Runner:       runner,
		Monitor:      monitor,
		Program:      program,
		AlertsEngine: alertsEngine,
		Enforcer:     enforcer,
		ProjectPath:  projectPath,
		Metrics:      metrics,
		// GH-5300: post the "started working" comment only once the dispatch
		// claim is actually won (handleIssueGeneric invokes this right after
		// QueueTask returns a non-empty execID) — a dropped pickup never
		// reaches this callback, so it never posts. notifyAttempted mirrors
		// the same "was pilot-in-progress actually applied this call" gate
		// the pre-claim label write and the post-dispatch unwind both use.
		OnClaimed: func() {
			if !notifyAttempted || specClient == nil {
				return
			}
			if err := postGithubTaskStartedCommentSDK(ctx, specClient, repoOwner, repoName, issueNum, taskID); err != nil {
				logging.WithComponent("github").Warn("Failed to post task started comment (SDK path)",
					slog.String("task_id", taskID),
					slog.Int("issue", issueNum),
					slog.Any("error", err))
			}
		},
	}
	if repoOwner != "" && repoName != "" {
		// GH-4833: pass the already-resolved repo match through so
		// handleIssueGeneric's canary-stamping prefers it over the
		// (possibly default-project-colliding) projectPath.
		deps.ProjectRepo = repoOwner + "/" + repoName
	}
	info := IssueInfo{
		TaskID:  taskID,
		Title:   title,
		URL:     githubIssueURL(cfg, repoOwner, repoName, ev.IssueID),
		Adapter: "github",
		LogMark: "▸",
	}

	hr, execErr := handleIssueGeneric(ctx, deps, info, task)

	// GH-4961: applyGithubInProgressLabelSDK above applies pilot-in-progress
	// BEFORE the dispatcher has actually claimed the task (preserving the
	// GH-4687 pre-claim ordering for the happy path). When the dispatcher
	// instead drops this pickup — repick backoff, claim lost, or any other
	// admission-gate decline surfaced as hr.IsDispatchGated() — and no other
	// execution genuinely owns the task, the label just applied is the only
	// evidence of "in progress" left behind with nothing running to clear it
	// later. Unwind it here so the next poll tick isn't permanently skipped.
	//
	// dispatcher.IsActive is the same live-ownership check
	// handleIssueGeneric's own admission gates consult (GH-4008): if it
	// reports true, a *different*, genuinely active execution owns this
	// task (e.g. a legitimate concurrent dispatch) and the label correctly
	// reflects that — must not strip it. hr.IsDispatchGated() can only be
	// true when dispatcher != nil (every ErrDispatchGated-setting branch in
	// handleIssueGeneric requires it), but dispatcherActive is still guarded
	// explicitly here since it's evaluated as a plain argument before
	// shouldUnwindGithubInProgressLabel's own short-circuit ever runs — a
	// bare dispatcher.IsActive(...) call would otherwise risk a nil-pointer
	// dereference if that invariant is ever violated.
	dispatcherActive := dispatcher != nil && dispatcher.IsActive(taskID, projectPath)
	if shouldUnwindGithubInProgressLabel(notifyAttempted, hr, dispatcherActive) {
		// GH-5300: a claim_lost/already-terminal drop that keeps recurring
		// (claim_lost_drops >= terminalDropPilotStripThreshold) on an open,
		// pilot-labeled issue is not a transient wedge the unwind-and-wait
		// correction can ever resolve — the poller keeps re-offering it and
		// the dispatcher keeps refusing it, unwind or not (#5276: 9 label
		// cycles and 3 duplicate "started working" comments inside an hour).
		// Past the threshold, stop: strip the pilot trigger label and post
		// one explanatory comment — removing pilotLabel itself suppresses
		// further pickups, since the poller's own candidate query requires
		// it. The stop also parks the issue with pilot-needs-human and does
		// the unwind of pilot-in-progress itself (GH-7188).
		_, _, claimLostDrops, _ := repickBackoff.gateDetail(backoffKey)
		if shouldStripPilotAfterTerminalDrops(claimLostDrops, issueState, ev.Labels, pilotLabel) {
			labelTracker.RecordAttempt()
			outOfQueue, err := stripPilotLabelAndCommentSDK(ctx, specClient, repoOwner, repoName, issueNum, pilotLabel, claimLostDrops)
			if outOfQueue {
				// GH-7189: the stop is done, so its count starts again. A person
				// who restarts the issue gets the full number of tries.
				repickBackoff.resetClaimLostDrops(backoffKey)
			}
			if err != nil {
				labelTracker.RecordFailure(map[string]string{"repo": repoOwner + "/" + repoName})
				logging.WithComponent("github").Warn("Failed to strip pilot label after repeated terminal drops",
					slog.String("task_id", taskID),
					slog.Int("issue", issueNum),
					slog.Int("claim_lost_drops", claimLostDrops),
					slog.Any("error", err))
			} else {
				labelTracker.RecordSuccess()
				logging.WithComponent("github").Info("Removed pilot label after repeated terminal drops — suppressing further pickups",
					slog.String("task_id", taskID),
					slog.Int("issue", issueNum),
					slog.Int("claim_lost_drops", claimLostDrops))
			}
		} else {
			labelTracker.RecordAttempt()
			if err := unwindGithubStartedLabel(ctx, specClient, repoOwner, repoName, issueNum); err != nil {
				// A failed unwind is a genuine label-lifecycle failure (the
				// label is now stranded), unlike the unwind itself — which is a
				// deliberate correction, not evidence the original apply/notify
				// path is broken.
				labelTracker.RecordFailure(map[string]string{"repo": repoOwner + "/" + repoName})
				logging.WithComponent("github").Warn("Failed to unwind pilot-in-progress after dropped dispatch pickup",
					slog.String("task_id", taskID),
					slog.Int("issue", issueNum),
					slog.Any("error", err))
			} else {
				labelTracker.RecordSuccess()
				logging.WithComponent("github").Info("Unwound pilot-in-progress label after dropped dispatch pickup",
					slog.String("task_id", taskID),
					slog.Int("issue", issueNum))
			}
		}
	}

	issueResult := &sdkcore.IssueResult{
		Success:    hr.EffectiveSuccess(), // GH-4587/GH-4794: admission-gate declines and superseded/canceled executions are not genuine failures
		BranchName: hr.BranchName,
		PRNumber:   hr.PRNumber,
		PRURL:      hr.PRURL,
		HeadSHA:    hr.HeadSHA,
		Error:      hr.Error,
	}

	return issueResult, execErr
}

// labelPilotNeedsHumanSDK mirrors internal/executor's labelPilotNeedsHuman
// and internal/autopilot's labelNeedsHuman. It aliases ghissue.LabelNeedsHuman
// (GH-6391) so the admission gate below and the lane-starvation count
// (ghissue.PollerAdmits) read one constant.
const labelPilotNeedsHumanSDK = ghissue.LabelNeedsHuman

// skipReasonNeedsHuman is the sdkcore.IssueResult.SkipReason value for the
// needs-human admission park (GH-5056). sdkcore's registry.go documents
// SkipReason as "a reason constant from sdk/util/skipreason" — pilot-needs-
// human is a host-only concept with no such constant there, so this local
// const stands in until (if ever) the field survives the studio-sdk bridge
// (GH-5072 nit fold-in).
const skipReasonNeedsHuman = "needs_human"

// skipReasonOpenPR is the host-only SkipReason for the GH-6020 open-PR
// admission gate: the issue's pilot branch already has an open pull request.
const skipReasonOpenPR = "open_pr"

// githubTaskClientOpts are extra options for the per-event GitHub client
// handleGithubIssueEventSDK builds. Production leaves it empty; tests point
// the client at an httptest server via githubSDK.WithClientBaseURL.
var githubTaskClientOpts []githubSDK.ClientOption

// Skip reasons for the GH-5849 live-issue admission check. Like
// skipReasonNeedsHuman these are host-only values (not in sdk/util/skipreason).
const (
	skipReasonIssueClosed         = "issue_closed"
	skipReasonTriggerLabelRemoved = "trigger_label_removed"
	skipReasonPilotBlocked        = "pilot_blocked"
	skipReasonNeedsClarification  = "needs_clarification"
)

// githubLiveAdmissionSkipReason returns the skip reason when the live issue
// (state + label names re-fetched after the slot wait) must not be admitted,
// or "" when it is still eligible (GH-5849). liveLabels must come from the
// fresh fetch, not the pre-wait ev.Labels snapshot.
//
// The refused labels come from ghissue.AdmissionGateLabels (GH-6391), the
// list the lane-starvation count (ghissue.PollerAdmits) reads, so the two
// cannot disagree on which labels park an issue.
func githubLiveAdmissionSkipReason(state string, liveLabels []string, triggerLabel string) string {
	switch {
	case state == githubSDK.StateClosed:
		return skipReasonIssueClosed
	case !githubEventHasLabel(liveLabels, triggerLabel):
		return skipReasonTriggerLabelRemoved
	}
	for _, l := range ghissue.AdmissionGateLabels {
		if githubEventHasLabel(liveLabels, l) {
			if reason, ok := admissionGateSkipReasons[l]; ok {
				return reason
			}
			return l
		}
	}
	return ""
}

// admissionGateSkipReasons maps each ghissue.AdmissionGateLabels entry to the
// skip reason githubLiveAdmissionSkipReason reports for it.
var admissionGateSkipReasons = map[string]string{
	labelPilotNeedsHumanSDK:           skipReasonNeedsHuman,
	githubSDK.LabelBlocked:            skipReasonPilotBlocked,
	githubSDK.LabelNeedsClarification: skipReasonNeedsClarification,
}

// githubEventHasNeedsHumanLabel reports whether labels carries
// pilot-needs-human (GH-5056). See handleGithubIssueEventSDK's call site
// for the re-admission loop this check exists to close.
func githubEventHasNeedsHumanLabel(labels []string) bool {
	return githubEventHasLabel(labels, labelPilotNeedsHumanSDK)
}

// githubEventHasLabel reports whether labels contains label, compared
// case-insensitively. Shared by the live admission gate, the needs-human
// re-admission check above and the terminal-drop pilot-strip guard (GH-5300,
// shouldStripPilotAfterTerminalDrops).
// Decision: GitHub treats label names case-insensitively, and the SDK poller
// (HasLabel) and webhook handler both use strings.EqualFold, so a config
// pilot_label of "Pilot" must still match a repo label "pilot" here (GH-5889).
func githubEventHasLabel(labels []string, label string) bool {
	for _, l := range labels {
		if strings.EqualFold(l, label) {
			return true
		}
	}
	return false
}

// fetchGithubIssueForSDKTask fetches the real issue via the studio-sdk GitHub client so
// State (and author, for MemberID resolution) can flow into the executor.Task the SDK-poller
// path constructs (GH-4050). sdkcore.IssueEvent does not surface issue state itself, so
// without this fetch the epic.go parent-done gate silently no-ops on every SDK-dispatched
// task. Returns nil on any fetch error — best-effort, matching the existing spec-guard
// fetch tolerance elsewhere in this file.
func fetchGithubIssueForSDKTask(ctx context.Context, client *githubSDK.Client, owner, repo string, issueNum int, taskID string) *githubSDK.Issue {
	issue, err := client.GetIssue(ctx, owner, repo, issueNum)
	if err != nil {
		logging.WithComponent("github").Warn("failed to fetch issue for state/member resolution",
			slog.String("task_id", taskID),
			slog.Any("error", err),
		)
		return nil
	}
	return issue
}

// labelLifecycleDeadManTrackerPrefix is the alerts.DeadManTracker
// registration name prefix (TASK-441 L2, GH-4709) for the
// applyGithubInProgressLabelSDK call site above. GH-4866: per-repo, not global — a
// global shared counter let one repo's real, sustained label-lifecycle
// failures get diluted by every other (healthy) repo's RecordSuccess calls
// on the same tracker, so a single broken repo's streak could take far
// longer to reach threshold (or never reach it at all, on a large
// multi-repo fleet) than the DefaultDeadManFailureThreshold consecutive
// failures the tracker is supposed to guarantee. Mirrors
// sdkPreFlightJudge's per-repo "intent_judge:"+repoFullName keying
// (poller_github.go) for the same reason.
const labelLifecycleDeadManTrackerPrefix = "label_lifecycle:"

// labelLifecycleDeadManTrackerName returns the per-repo tracker name for
// repoFullName ("owner/repo"). Registered once per repo poller at startup
// (startGithubSDKPollerForRepo, poller_github.go — mirroring the self-review
// tracker registered there) and resolved again here by the same name on
// every event, relying on RegisterDeadManTracker's memoize-by-name so both
// call sites share one set of counters per repo instead of the startup
// registration and the event-time registration racing to create two.
func labelLifecycleDeadManTrackerName(repoFullName string) string {
	return labelLifecycleDeadManTrackerPrefix + repoFullName
}

// shouldUnwindGithubInProgressLabel reports whether a pilot-in-progress label
// applied earlier in handleGithubIssueEventSDK (before the dispatch attempt,
// per GH-4687's pre-claim ordering) must be removed again because the
// dispatch that followed never actually claimed the task (GH-4961).
//
// notifyAttempted is true only when applyGithubInProgressLabelSDK was
// actually called for this event (skipped entirely for a closed issue, or
// when specClient couldn't be built) — nothing to unwind if the label was
// never touched.
//
// hr.IsDispatchGated() is true for every admission-gate decline
// handleIssueGeneric can return with no execution having been claimed:
// already-active/backoff/terminal-completion pre-checks, and the dispatcher's
// own repick-backoff/claim-lost drops (QueueTask returning "", nil) — see
// executor.ErrDispatchGated and handler_common.go's gatedDrop paths.
//
// dispatcherActive distinguishes the two ways a gated decline can arise:
//   - false: nothing is running for this task — the label just applied is
//     now the sole (stale) evidence of "in progress" and must be removed, or
//     every future poll tick will skip the issue forever (the wedge this
//     bug fixes).
//   - true: a *different*, genuinely active execution owns the task (e.g. a
//     legitimate concurrent dispatch race) — the label correctly describes
//     reality and must be left alone.
//
// A successful (non-gated) dispatch must never reach here with a true
// result — see the call site — so the happy path never performs the extra
// label round-trip this function exists to avoid.
func shouldUnwindGithubInProgressLabel(notifyAttempted bool, hr *HandlerResult, dispatcherActive bool) bool {
	// GH-6171: a claim lost to a live owner keeps the label the poller applied.
	return notifyAttempted && hr.IsDispatchGated() && !dispatcherActive && !hr.ClaimLostLiveOwner
}

// unwindGithubStartedLabel removes exactly the label
// applyGithubInProgressLabelSDK applied — githubSDK.LabelInProgress
// ("pilot-in-progress") — never the poller's own trigger label ("pilot",
// cfg.Adapters.GitHub.PilotLabel).
//
// GH-5028: the unwind call at this call site used to remove pilotLabel (the
// trigger label) instead of the label the pre-claim step actually applies
// (studio-sdk's Notifier.NotifyTaskStarted — which applyGithubInProgressLabelSDK
// now supersedes for the label leg — only ever added the constant
// LabelInProgress; the triggerLabel it was constructed with was never read).
// A dispatch pickup dropped after the label went on (repick backoff, claim
// lost) then had its "correction" strip the wrong label: the issue was left
// with pilot-in-progress still on it but pilot gone, invisible to the next
// poll's `Labels: []string{p.label}` query, with zero execution ever having
// started — exactly the live incident (issue queued 16:35Z, pilot label
// removed, no PR, no ledger progress, sat invisible until an operator
// manually restored it). Extracted so the exact label targeted by the
// unwind is unit-testable without standing up the full SDK dispatch path.
func unwindGithubStartedLabel(ctx context.Context, client *githubSDK.Client, owner, repo string, issueNum int) error {
	return client.RemoveLabel(ctx, owner, repo, issueNum, githubSDK.LabelInProgress)
}

// applyGithubInProgressLabelSDK applies the pilot-in-progress label
// (GH-4687's pre-claim ordering — the studio-sdk poller's orphan recovery on
// restart depends on the label being present before the dispatch attempt is
// even made). Extracted so the SDK-dispatch label wiring can be unit tested
// directly against a mock GitHub server — handleGithubIssueEventSDK itself
// resolves a real token/repo and can't be exercised end-to-end in a unit
// test.
//
// GH-5300: this used to also post the "Pilot started working" comment
// (studio-sdk's Notifier.NotifyTaskStarted did both in one call). The
// comment now posts separately, from postGithubTaskStartedCommentSDK via the
// HandlerDeps.OnClaimed hook, so it only fires once the dispatch actually
// wins the claim — dropped pickups (repick backoff, claim lost) no longer
// post a comment at all (previously up to 3 duplicate comments could land
// for pickups dropped within seconds of each other; see #5276).
func applyGithubInProgressLabelSDK(ctx context.Context, client *githubSDK.Client, owner, repo string, issueNum int) error {
	return client.AddLabels(ctx, owner, repo, issueNum, []string{githubSDK.LabelInProgress})
}

// postGithubTaskStartedCommentSDK posts the "Pilot started working on this
// issue" comment. Called only from HandlerDeps.OnClaimed (GH-5300), i.e.
// only once a dispatch attempt has actually won the claim — never for a
// dropped/gated pickup.
func postGithubTaskStartedCommentSDK(ctx context.Context, client *githubSDK.Client, owner, repo string, issueNum int, taskID string) error {
	comment := fmt.Sprintf(
		"🤖 **Pilot started working on this issue**\n\nTask ID: `%s`\n\nI'll post updates as I make progress.",
		taskID,
	)
	_, err := client.AddComment(ctx, owner, repo, issueNum, comment)
	return err
}

// terminalDropPilotStripThreshold is the number of consecutive claim-lost /
// already-terminal drops (repickBackoffTracker.claimLostDrops) after which
// handleGithubIssueEventSDK gives up unwinding pilot-in-progress and instead
// strips the pilot trigger label itself (GH-5300). Below this threshold the
// existing GH-4961 unwind behavior applies unchanged — this only kicks in
// once the same task has been repeatedly re-offered and dropped without ever
// running, the wedge class documented in
// poller-labels-in-progress-before-dispatcher-claim-wedge.md.
const terminalDropPilotStripThreshold = 3

// shouldStripPilotAfterTerminalDrops reports whether handleGithubIssueEventSDK
// should stop unwinding pilot-in-progress and instead remove the pilot
// trigger label (suppressing all further pickups — the poller's candidate
// query requires the label) and post a single explanatory comment.
//
// claimLostDrops is the current repickBackoffTracker count for this task
// (read via repickBackoff.gateDetail after handleIssueGeneric returns).
// issueState/labels are the event's own issue snapshot: a closed issue or
// one that has already lost the pilot label (e.g. a previous tick already
// stripped it) must not re-fire — this keeps the strip a one-shot action
// even though claimLostDrops keeps climbing on every subsequent dropped
// tick.
func shouldStripPilotAfterTerminalDrops(claimLostDrops int, issueState string, labels []string, pilotLabel string) bool {
	if claimLostDrops < terminalDropPilotStripThreshold {
		return false
	}
	if issueState == githubSDK.StateClosed {
		return false
	}
	if pilotLabel == "" {
		return false
	}
	return githubEventHasLabel(labels, pilotLabel)
}

// stripPilotLabelAndCommentSDK is the stop after repeated terminal drops
// (GH-5300): it adds pilot-needs-human, removes the pilot trigger label,
// removes pilot-in-progress, and posts one comment. Extracted so the behavior
// is unit testable against a mock GitHub server without standing up the full
// SDK dispatch path.
//
// GH-7188: pilot-in-progress goes too. applyGithubInProgressLabelSDK added it
// before the claim, no run owns it, and the poller never takes an issue that
// has it. A failed step does not end the stop: the next steps still run, the
// comment names only the labels that did change, and the joined error goes to
// the caller's log line.
//
// GH-7189: outOfQueue reports whether pilot-needs-human was added or the
// trigger label was removed; each of the two alone keeps the issue from a new
// dispatch. When both failed the poller offers the issue again, so there is no
// comment that says Pilot stopped, and the next refused dispatch tries the
// stop again.
func stripPilotLabelAndCommentSDK(ctx context.Context, client *githubSDK.Client, owner, repo string, issueNum int, pilotLabel string, claimLostDrops int) (outOfQueue bool, err error) {
	var errs []error
	var changed, failed []string
	record := func(verb, pastVerb, label string, err error) {
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to %s label %s: %w", verb, label, err))
			failed = append(failed, fmt.Sprintf("%s `%s`", verb, label))
			return
		}
		changed = append(changed, fmt.Sprintf("%s `%s`", pastVerb, label))
	}
	addErr := client.AddLabels(ctx, owner, repo, issueNum, []string{labelPilotNeedsHumanSDK})
	record("add", "added", labelPilotNeedsHumanSDK, addErr)
	removeErr := client.RemoveLabel(ctx, owner, repo, issueNum, pilotLabel)
	record("remove", "removed", pilotLabel, removeErr)
	record("remove", "removed", githubSDK.LabelInProgress,
		unwindGithubStartedLabel(ctx, client, owner, repo, issueNum))

	if addErr != nil && removeErr != nil {
		return false, errors.Join(errs...)
	}
	if _, err := client.AddComment(ctx, owner, repo, issueNum, terminalDropStopComment(pilotLabel, claimLostDrops, changed, failed)); err != nil {
		errs = append(errs, fmt.Errorf("failed to post terminal-drop comment: %w", err))
	}
	return true, errors.Join(errs...)
}

// terminalDropStopComment is the comment of the stop (GH-7188). changed and
// failed are the label changes that were and were not made.
func terminalDropStopComment(pilotLabel string, claimLostDrops int, changed, failed []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "⚠️ **Pilot stopped retrying this issue**\n\nPilot did not start a run for this issue %d times: each time the claim was lost or the task was already in a terminal state.", claimLostDrops)
	if len(changed) > 0 {
		fmt.Fprintf(&b, "\n\nPilot changed these labels: %s.", strings.Join(changed, ", "))
	}
	if len(failed) > 0 {
		fmt.Fprintf(&b, "\n\nThese label changes failed, check the labels by hand: %s.", strings.Join(failed, ", "))
	}
	fmt.Fprintf(&b, "\n\nTo start this issue again:\n1. Remove the label `%s`.\n2. Add the label `%s` again.", labelPilotNeedsHumanSDK, pilotLabel)
	return b.String()
}

// githubIssueURL builds the HTML URL for a GitHub issue. It prefers the resolved
// owner/repo (M7 4d.2c: under the per-repo poller fan-out an event may belong to a
// project repo, not the default adapter repo) and falls back to the default adapter
// repo. Returns "" when neither is available.
func githubIssueURL(cfg *config.Config, owner, repo, issueID string) string {
	if owner != "" && repo != "" {
		return fmt.Sprintf("https://github.com/%s/%s/issues/%s", owner, repo, issueID)
	}
	if cfg.Adapters != nil && cfg.Adapters.GitHub != nil && cfg.Adapters.GitHub.Repo != "" {
		return fmt.Sprintf("https://github.com/%s/issues/%s", cfg.Adapters.GitHub.Repo, issueID)
	}
	return ""
}
