package executor

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/executor/secretpatterns"
	"github.com/qf-studio/pilot/internal/memory"
)

// conventionalCommitPrefixRegex matches conventional-commit type prefixes like
// "fix:", "feat(scope):", "chore(epic):" at the start of a title.
var conventionalCommitPrefixRegex = regexp.MustCompile(`^(?i)(fix|feat|chore|docs|test|refactor|style|perf|ci|build|revert)(\([^)]+\))?:`)

// subtaskActionVerbs is the allow-list of first words that identify a subtask
// title as an action item (vs LLM analysis/prose). Kept intentionally broad to
// cover normal engineering verbs without admitting analysis sentences.
var subtaskActionVerbs = map[string]bool{
	"add": true, "adjust": true, "allow": true, "apply": true, "audit": true,
	"block": true, "build": true, "bump": true, "cache": true, "check": true,
	"clean": true, "cleanup": true, "clear": true, "consolidate": true,
	"convert": true, "create": true, "decouple": true, "dedupe": true,
	"delete": true, "deploy": true, "deprecate": true, "detect": true,
	"disable": true, "document": true, "drop": true, "emit": true, "enable": true,
	"enforce": true, "ensure": true, "expose": true, "extract": true,
	"fallback": true, "filter": true, "fix": true, "gate": true, "generate": true,
	"guard": true, "handle": true, "harden": true, "hide": true, "implement": true,
	"improve": true, "init": true, "inject": true, "install": true,
	"instrument": true, "introduce": true, "invalidate": true, "limit": true,
	"load": true, "log": true, "make": true, "merge": true, "migrate": true,
	"move": true, "normalize": true, "parse": true, "patch": true, "persist": true,
	"plumb": true, "port": true, "prefix": true, "prevent": true, "propagate": true,
	"protect": true, "provide": true, "publish": true, "refactor": true,
	"register": true, "reject": true, "remove": true, "rename": true,
	"replace": true, "reset": true, "restore": true, "retry": true, "return": true,
	"revert": true, "rewrite": true, "route": true, "sanitize": true, "scope": true,
	"seed": true, "send": true, "serialize": true, "set": true, "setup": true,
	"simplify": true, "skip": true, "split": true, "standardize": true,
	"stop": true, "store": true, "strip": true, "support": true, "surface": true,
	"switch": true, "sync": true, "teach": true, "test": true, "throttle": true,
	"trim": true, "truncate": true, "unify": true, "unwire": true, "update": true,
	"upgrade": true, "use": true, "validate": true, "verify": true, "wait": true,
	"warn": true, "wire": true, "wrap": true, "write": true,
}

// subtaskProseIndicators are phrases that strongly signal a subtask "title" is
// actually LLM analysis/prose rather than an action item. See GH-2324 / GH-2315.
var subtaskProseIndicators = []string{
	", not ", " but ", " however", "however,",
	"appears correct", "appears to ", "looks good", "looks correct",
	" is fine", " is correct", " is actually ", " already ",
	"already marks", "already handles", "already does",
	" seems to ", " seems like", " should already",
	"the status appears", "the current code",
}

// propagatableLabelAllowlist contains exact label names that survive parent→child
// propagation during epic decomposition.
var propagatableLabelAllowlist = map[string]struct{}{
	"no-decompose": {},
	"no-plan":      {},
}

// propagatableLabelPrefixes are prefix patterns whose matching labels survive propagation.
var propagatableLabelPrefixes = []string{"area:", "priority:", "scope:"}

// alwaysBlockedLabels are pilot lifecycle markers that must never propagate to sub-issues.
var alwaysBlockedLabels = map[string]struct{}{
	"pilot":                     {},
	"pilot-done":                {},
	"pilot-failed":              {},
	"pilot-in-progress":         {},
	"pilot-superseded":          {},
	"pilot-needs-clarification": {},
}

// filterPropagatableLabels returns the subset of parent labels that sub-issues
// should inherit during epic decomposition. It lowercases and trims each label,
// drops empties, drops lifecycle labels, and keeps anything in the allow-list or
// matching a propagatable prefix.
func filterPropagatableLabels(parentLabels []string) []string {
	out := make([]string, 0, len(parentLabels))
	for _, raw := range parentLabels {
		l := strings.ToLower(strings.TrimSpace(raw))
		if l == "" {
			continue
		}
		if _, blocked := alwaysBlockedLabels[l]; blocked {
			continue
		}
		if _, ok := propagatableLabelAllowlist[l]; ok {
			out = append(out, l)
			continue
		}
		for _, p := range propagatableLabelPrefixes {
			if strings.HasPrefix(l, p) {
				out = append(out, l)
				break
			}
		}
	}
	return out
}

// validateSubtaskTitle reports an error when a subtask title extracted from LLM
// planning output is structurally unsuitable for use as a GitHub issue title.
//
// Incident (GH-2324): the decomposition of GH-2314 produced GH-2315 with this
// as its title, directly from the LLM's skeptical analysis of the parent issue:
//
//	"Dispatcher `recoverStaleTasks()` (line 188) already marks orphans as
//	 `\"failed\"`, not `\"completed\"`. The status appears correct in the
//	 current code."
//
// The string flowed verbatim into the sub-issue title, PR #2317 title, the
// squash-merge commit subject, and the public v2.95.3 changelog. This validator
// rejects such titles before they reach the tracker.
//
// Rejection criteria:
//  1. Contains prose/analysis indicators (", not ", " but ", "appears correct",
//     "already", ...).
//  2. Exceeds 15 words — real action titles are terse.
//  3. First significant word is neither a conventional-commit type prefix nor
//     an allow-listed action verb.
func validateSubtaskTitle(title string) error {
	t := strings.TrimSpace(title)
	if t == "" {
		return fmt.Errorf("empty title")
	}

	lower := strings.ToLower(t)
	for _, ind := range subtaskProseIndicators {
		if strings.Contains(lower, ind) {
			return fmt.Errorf("title contains analysis/prose indicator %q", strings.TrimSpace(ind))
		}
	}

	words := strings.Fields(t)
	if len(words) > 15 {
		return fmt.Errorf("title has %d words (>15); action titles should be terse", len(words))
	}

	if conventionalCommitPrefixRegex.MatchString(t) {
		return nil
	}

	firstWord := strings.ToLower(strings.Trim(words[0], "*_`\"'.,:;()[]"))
	if firstWord == "" {
		return fmt.Errorf("title has no leading word")
	}
	if !subtaskActionVerbs[firstWord] {
		return fmt.Errorf("title does not start with an action verb or conventional-commit prefix (got %q)", firstWord)
	}
	return nil
}

// syntheticSubtaskTitle builds a fallback title for subtasks whose LLM-produced
// title failed validateSubtaskTitle. Uses the parent ID so the sub-issue is
// still traceable back to the epic. GH-2324.
func syntheticSubtaskTitle(parent *Task, order int) string {
	parentID := "epic"
	if parent != nil && parent.ID != "" {
		parentID = parent.ID
	}
	return fmt.Sprintf("%s: Subtask %d", parentID, order)
}

// HasNoPlanKeyword checks whether the task title or description contains the [no-plan]
// keyword, allowing users to bypass epic planning (GH-1687).
func HasNoPlanKeyword(task *Task) bool {
	return strings.Contains(strings.ToLower(task.Title), strings.ToLower(NoPlanKeyword)) ||
		strings.Contains(strings.ToLower(task.Description), strings.ToLower(NoPlanKeyword))
}

// EpicPlan represents the result of planning an epic task.
// Contains the parent task and the subtasks derived from Claude Code's planning output.
type EpicPlan struct {
	// ParentTask is the original epic task that was planned
	ParentTask *Task

	// Subtasks are the sequential subtasks derived from the planning phase
	Subtasks []PlannedSubtask

	// TotalEffort is the estimated total effort (if provided by the planner)
	TotalEffort string

	// PlanOutput is the raw Claude Code output for reference
	PlanOutput string
}

// PlannedSubtask represents a single subtask derived from epic planning.
type PlannedSubtask struct {
	// Title is the short title of the subtask
	Title string

	// Description is the detailed description of what needs to be done
	Description string

	// Order is the execution order (1-indexed)
	Order int

	// DependsOn contains the orders of subtasks this depends on
	DependsOn []int
}

// CreatedIssue represents an issue created from a planned subtask.
// Supports both GitHub (numeric Number) and other trackers (string Identifier).
type CreatedIssue struct {
	// Number is the GitHub issue number (0 for non-GitHub adapters)
	Number int

	// Identifier is the issue identifier string (GH-1471).
	// For GitHub: same as Number as string (e.g., "123")
	// For Linear: full identifier (e.g., "APP-123")
	// For Jira: issue key (e.g., "PROJ-456")
	// This field is always populated; Number is for backwards compatibility.
	Identifier string

	// URL is the full issue URL
	URL string

	// State is the issue state ("open" or "closed") populated by recoverExistingSubIssues.
	State string

	// Subtask is the planned subtask this issue was created from
	Subtask PlannedSubtask
}

// numberedListRegex matches numbered patterns: "1. ", "1) ", "Step 1:", "Phase 1:", "**1.", etc.
// Allows optional markdown bold markers (**) before the number (GH-490 fix).
// Also handles markdown heading prefixes (### 1.), dash/asterisk bullets (- 1., * 1.),
// and combinations like "- **1. Title**" or "### Step 1: Title" (GH-542 fix).
// Used by parseSubtasks as the regex fallback in the parsing pipeline:
//
//	PlanEpic → parseSubtasksWithFallback → SubtaskParser (Haiku API) → parseSubtasks (regex)
var numberedListRegex = regexp.MustCompile(`(?mi)^(?:\s*)(?:#{1,6}\s+)?(?:[-*]\s+)?(?:\*{0,2})(?:step|phase|task)?\s*(\d+)[.):]\s*(.+)`)

// claudeCodeConfig returns the runner's Claude Code config, or nil.
func (r *Runner) claudeCodeConfig() *ClaudeCodeConfig {
	if r.config == nil {
		return nil
	}
	return r.config.ClaudeCode
}

// PlanEpic runs Claude Code in planning mode to break an epic into subtasks.
// Returns an EpicPlan with 3-5 sequential subtasks.
// executionPath may differ from task.ProjectPath when using worktree isolation (GH-968).
func (r *Runner) PlanEpic(ctx context.Context, task *Task, executionPath string) (*EpicPlan, error) {
	// Build planning prompt
	prompt := buildPlanningPrompt(task)

	// Get claude command from config or use default
	claudeCmd := "claude"
	if r.config != nil && r.config.ClaudeCode != nil && r.config.ClaudeCode.Command != "" {
		claudeCmd = r.config.ClaudeCode.Command
	}

	// GH-2432: Planning gets Opus for stronger reasoning; execution stays on
	// Sonnet (set via the regular runner path). The model is also exported via
	// ANTHROPIC_MODEL because Pilot's global env may otherwise win on Node's
	// last-write lookup inside Claude Code (see backend_claudecode.go).
	planningModel := "claude-opus-4-7"
	if r.config != nil && r.config.Planning != nil && r.config.Planning.Model != "" {
		planningModel = r.config.Planning.Model
	}

	// Run Claude Code with --print flag for planning. Restrict tools to
	// read-only — planning must not write code.
	args := []string{
		"--print", "-p", prompt,
		"--model", planningModel,
		"--allowedTools", strings.Join(DefaultAllowedToolsPlanning(), ","),
	}

	// GH-6252: the planning session reads files with Read/Grep/Glob, so it
	// gets the same read guard as an execution run. GH-6888: and refuses
	// messages from other Claude Code sessions.
	cc := r.claudeCodeConfig()
	readSpec, refusePeers := cc.readGuardSpec(), cc.RefusePeerMessagesEnabled()
	if readSpec != nil || refusePeers {
		settingsPath, guardCleanup, guardErr := setupRunGuards(executionPath, "", readSpec, refusePeers)
		if guardErr != nil {
			return nil, guardErr
		}
		defer guardCleanup()
		args = append(args, "--settings", settingsPath)
	}

	cmd, err := agentCommand(ctx, claudeCmd, args...)
	if err != nil {
		return nil, err
	}
	// Set working directory - use executionPath which respects worktree isolation
	if executionPath != "" {
		cmd.Dir = executionPath
	}

	// GH-5278: scrub the ambient environment before layering the explicit
	// ANTHROPIC_MODEL override on top — this subprocess is model-controlled.
	// After cmd.Dir: the git identity of the agent user follows the directory.
	setAgentEnv(cmd, append(modelSubprocessEnvFor(ctx, os.Environ()), "ANTHROPIC_MODEL="+planningModel))

	// Capture output
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	r.log.Debug("Running Claude Code planning",
		"task_id", task.ID,
		"command", claudeCmd,
		"args", args,
	)

	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("claude planning failed: %w (stderr: %s)", err, stderr.String())
	}

	output := stdout.String()
	if output == "" {
		return nil, fmt.Errorf("claude planning returned empty output")
	}

	// Parse subtasks: tries Haiku structured extraction first, falls back to regex.
	// See parseSubtasksWithFallback in subtask_parser.go for the fallback chain.
	subtasks := parseSubtasksWithFallback(r.subtaskParser, output)
	if len(subtasks) == 0 {
		return nil, fmt.Errorf("no subtasks found in planning output")
	}

	// Validate and fix subtask titles: enforce conventional-commits format,
	// reject placeholders, re-prompt via LLM or fall back to parent type/scope.
	subtasks = validateAndFixSubtaskTitles(ctx, subtasks, task, r.subtaskParser, r.log)

	return &EpicPlan{
		ParentTask: task,
		Subtasks:   subtasks,
		PlanOutput: output,
	}, nil
}

// buildPlanningPrompt creates the prompt for epic planning.
func buildPlanningPrompt(task *Task) string {
	var sb strings.Builder

	sb.WriteString("You are a software architect planning an implementation.\n\n")
	sb.WriteString("Break down this epic task into 3-5 sequential subtasks that can each be completed independently.\n")
	sb.WriteString("Each subtask should be a concrete, implementable unit of work.\n\n")

	sb.WriteString("## CRITICAL: Subtask Title Format\n\n")
	sb.WriteString("Every subtask title MUST follow the conventional-commits format:\n\n")
	sb.WriteString("  type(scope): description\n\n")
	sb.WriteString("Accepted types: feat, fix, chore, refactor, test, docs, perf, build, ci, style\n")
	sb.WriteString("Format templates (these are placeholders, NOT real subtasks — do NOT copy them verbatim):\n")
	sb.WriteString("  feat(SCOPE): IMPERATIVE_SUMMARY\n")
	sb.WriteString("  fix(SCOPE): WHAT_IS_BEING_FIXED\n")
	sb.WriteString("  chore(SCOPE): MAINTENANCE_ACTION\n\n")
	sb.WriteString("Replace SCOPE and the ALL_CAPS slots with terms drawn from the actual task being planned.\n")
	sb.WriteString("Do NOT emit titles like \"GH-123: Subtask 1\" or plain action phrases without a type prefix.\n\n")

	sb.WriteString("## CRITICAL: Avoid Single-Package Splits\n\n")
	sb.WriteString("If all the work lives in one package or directory (e.g., all files in `cmd/pilot/`),\n")
	sb.WriteString("DO NOT split into separate subtasks. Instead, return a SINGLE subtask with the full scope.\n")
	sb.WriteString("Splitting work within the same package causes merge conflicts when subtasks execute in parallel.\n")
	sb.WriteString("Only split when subtasks genuinely touch DIFFERENT packages or directories.\n\n")

	sb.WriteString("## Task to Plan\n\n")
	fmt.Fprintf(&sb, "**Title:** %s\n\n", task.Title)
	if task.Description != "" {
		fmt.Fprintf(&sb, "**Description:**\n%s\n\n", task.Description)
	}

	sb.WriteString("## Output Format\n\n")
	sb.WriteString("List each subtask with a number, title, and description:\n\n")
	sb.WriteString("1. **Subtask title** - Description of what needs to be done\n")
	sb.WriteString("2. **Next subtask** - Its description\n")
	sb.WriteString("...\n\n")

	sb.WriteString("Focus on:\n")
	sb.WriteString("- Clear boundaries between subtasks\n")
	sb.WriteString("- Logical ordering (dependencies flow naturally)\n")
	sb.WriteString("- Each subtask should be testable/verifiable\n")
	sb.WriteString("- Include any setup/infrastructure subtasks first\n")
	sb.WriteString("- NEVER split work that belongs to the same Go package or directory into separate subtasks\n")

	return sb.String()
}

// consolidateEpicPlan merges the original task description with the planned subtasks
// into a single description for non-decomposed execution. The executor gets the full
// implementation plan but executes it as one unit on one branch.
//
// GH-4052: steps are rendered as bullet prose ("- Step N: ...") rather than a
// line-anchored numbered list ("N. ..."). The regex TaskDecomposer (decompose.go
// extractNumberedSteps) matches `^\d+[.)]\s+` and `^step\s+\d+[:\s]+` against the
// task description — a numbered list here would hand it a trivially matchable
// pattern and re-explode a task the epic planner already decided was single-scope.
func consolidateEpicPlan(originalDesc string, subtasks []PlannedSubtask) string {
	var sb strings.Builder
	sb.WriteString(originalDesc)
	sb.WriteString("\n\n## Planned Steps (execute all in sequence)\n\n")
	for _, st := range subtasks {
		fmt.Fprintf(&sb, "- Step %d: **%s**", st.Order, st.Title)
		if st.Description != "" {
			sb.WriteString(" — ")
			sb.WriteString(st.Description)
		}
		sb.WriteString("\n")
	}
	return sb.String()
}

// isSinglePackageScope checks whether all planned subtasks reference files within
// the same Go package or directory. When true, creating separate GitHub issues
// would cause merge conflicts because each sub-issue branches from main independently.
//
// Detection strategy:
//  0. A plan with 0 or 1 subtasks can never conflict with a sibling — short-circuit
//     to true before the directory/title heuristics below even run (GH-4219/GH-4220:
//     a single-subtask plan fell through to detectSameComponentFromTitles, which
//     requires >=2 titles and always returned false, so the epic parent created one
//     sub-issue for a single-item plan and then re-implemented that same slice
//     itself instead of deferring to the child).
//  1. Extract file paths from subtask titles and descriptions — they define the
//     actual work scope. Paths cited only in the parent description are context
//     (e.g. code being defended against) and must not flip the verdict (GH-3597:
//     #3582 cited grouping.go as context while all work was in internal/executor/,
//     which bypassed this guard and caused a 4-way split of a single-PR task).
//  2. Compute unique parent directories
//  3. If only 1 directory → single-package scope. If subtasks cite no paths,
//     fall back to the parent description, then to the title heuristic.
//
// GH-1265: This prevents the "serial conflict cascade" bug where N sub-issues
// all touching cmd/pilot/ create N branches from main, each redeclaring shared types.
func isSinglePackageScope(subtasks []PlannedSubtask, taskDescription string) bool {
	if len(subtasks) <= 1 {
		return true
	}

	var subtaskText strings.Builder
	for _, st := range subtasks {
		subtaskText.WriteString(st.Title)
		subtaskText.WriteString("\n")
		subtaskText.WriteString(st.Description)
		subtaskText.WriteString("\n")
	}

	dirs := extractUniqueDirectories(subtaskText.String())

	// Subtasks cite no paths — fall back to the parent description (GH-1265 behavior)
	if len(dirs) == 0 {
		dirs = extractUniqueDirectories(taskDescription)
	}

	// If we found file references and they all point to 1 directory → single package
	if len(dirs) == 1 {
		return true
	}

	// If no file references found, use heuristic: check if subtask titles suggest
	// the same component (e.g., all mention "onboard", "dashboard", "config")
	if len(dirs) == 0 {
		return detectSameComponentFromTitles(subtasks)
	}

	return false
}

// extractUniqueDirectories finds file paths in text and returns their unique parent directories.
// Delegates to the shared ExtractDirectoriesFromText (scope.go) for reuse across packages.
func extractUniqueDirectories(text string) map[string]bool {
	return ExtractDirectoriesFromText(text)
}

// detectSameComponentFromTitles checks if subtask titles all reference the same component.
// Uses a simple heuristic: extract the most common significant word from titles.
// If one word appears in >80% of subtask titles, it's likely single-scope.
func detectSameComponentFromTitles(subtasks []PlannedSubtask) bool {
	if len(subtasks) < 2 {
		return false
	}

	// Count word frequency across titles
	wordCounts := make(map[string]int)
	stopWords := map[string]bool{
		"the": true, "a": true, "an": true, "and": true, "or": true, "for": true,
		"to": true, "in": true, "of": true, "with": true, "from": true, "by": true,
		"add": true, "create": true, "implement": true, "update": true, "fix": true,
		"setup": true, "set": true, "up": true, "new": true, "test": true, "tests": true,
		// conventional-commit type prefixes are not component names
		"feat": true, "chore": true, "refactor": true, "docs": true, "perf": true,
		"build": true, "ci": true, "style": true, "revert": true,
	}

	for _, st := range subtasks {
		words := strings.Fields(strings.ToLower(st.Title))
		seen := make(map[string]bool) // dedupe within a single title
		for _, w := range words {
			w = strings.Trim(w, ".,:-()[]\"'`*")
			if len(w) < 3 || stopWords[w] {
				continue
			}
			if !seen[w] {
				wordCounts[w]++
				seen[w] = true
			}
		}
	}

	// Check if any significant word appears in >80% of titles
	threshold := int(float64(len(subtasks)) * 0.8)
	for _, count := range wordCounts {
		if count >= threshold {
			return true
		}
	}

	return false
}

// parseSubtasks extracts subtasks from Claude's planning output using regex.
// This is the fallback parser when Haiku API is unavailable (see subtask_parser.go).
// Looks for numbered patterns: "1. Title - Description", "Step 1: Title", "**1. Title**"
func parseSubtasks(output string) []PlannedSubtask {
	var subtasks []PlannedSubtask
	seenOrders := make(map[int]bool)

	scanner := bufio.NewScanner(strings.NewReader(output))
	var currentSubtask *PlannedSubtask
	var descriptionLines []string

	for scanner.Scan() {
		line := scanner.Text()

		// Try to match numbered list patterns
		matches := numberedListRegex.FindStringSubmatch(line)
		if len(matches) >= 3 {
			// Save previous subtask if exists
			if currentSubtask != nil {
				finalizeSubtask(currentSubtask, descriptionLines)
				if currentSubtask.Title != "" && !seenOrders[currentSubtask.Order] {
					subtasks = append(subtasks, *currentSubtask)
					seenOrders[currentSubtask.Order] = true
				}
			}

			order := 0
			_, _ = fmt.Sscanf(matches[1], "%d", &order)

			// Extract title and possibly inline description
			titleAndDesc := strings.TrimSpace(matches[2])
			title, desc := splitTitleDescription(titleAndDesc)

			currentSubtask = &PlannedSubtask{
				Title:       title,
				Description: desc,
				Order:       order,
			}
			descriptionLines = nil
			continue
		}

		// Accumulate description lines for current subtask
		if currentSubtask != nil && strings.TrimSpace(line) != "" {
			// Skip markdown headers that might be formatting
			if !strings.HasPrefix(strings.TrimSpace(line), "#") {
				descriptionLines = append(descriptionLines, strings.TrimSpace(line))
			}
		}
	}

	// Save last subtask
	if currentSubtask != nil {
		finalizeSubtask(currentSubtask, descriptionLines)
		if currentSubtask.Title != "" && !seenOrders[currentSubtask.Order] {
			subtasks = append(subtasks, *currentSubtask)
		}
	}

	return subtasks
}

// splitTitleDescription splits "**Title** - Description" or "Title: Description" patterns.
func splitTitleDescription(s string) (title, description string) {
	// Remove markdown bold markers
	s = strings.ReplaceAll(s, "**", "")

	// Try common separators (em-dash first since Claude often uses it)
	separators := []string{" — ", " - ", ": ", " – "}
	for _, sep := range separators {
		if idx := strings.Index(s, sep); idx > 0 {
			return strings.TrimSpace(s[:idx]), strings.TrimSpace(s[idx+len(sep):])
		}
	}

	// No separator found, entire string is title
	return strings.TrimSpace(s), ""
}

// finalizeSubtask combines inline description with accumulated description lines.
func finalizeSubtask(subtask *PlannedSubtask, lines []string) {
	if len(lines) == 0 {
		return
	}

	accumulated := strings.TrimSpace(strings.Join(lines, "\n"))
	if subtask.Description == "" {
		subtask.Description = accumulated
	} else {
		// Prepend inline description to accumulated lines
		subtask.Description = subtask.Description + "\n" + accumulated
	}
}

// conventionalSubtaskTitleRE mirrors the conventional-commit regex from the github
// package but is defined here to avoid an import cycle (adapters/github → executor).
var conventionalSubtaskTitleRE = regexp.MustCompile(
	`^(feat|fix|chore|refactor|test|docs|perf|build|ci|style)(\([^)]+\))?: .+$`,
)

// placeholderSubtaskTitleRE matches synthetic fallback titles like "GH-123: Subtask 1"
// produced by syntheticSubtaskTitle. Their presence in a batch signals a re-prompt is needed.
var placeholderSubtaskTitleRE = regexp.MustCompile(`^[A-Z][A-Z0-9]*(-[A-Z0-9]+)*-\d+:\s+Subtask\s+\d+$`)

// parentTypeScopeRE extracts the conventional-commit prefix from a parent task title.
// Used by Approach B fallback: "feat(auth):" → "feat(auth): " prepended to the subtask description.
var parentTypeScopeRE = regexp.MustCompile(
	`^(feat|fix|chore|refactor|test|docs|perf|build|ci|style)(\([^)]+\))?:`,
)

// ErrSubIssuesAlreadyExist is returned by CreateSubIssues when open sub-issues
// referencing the parent already exist, preventing duplicate batch creation.
var ErrSubIssuesAlreadyExist = errors.New("open sub-issues already exist for this parent")

// ErrParentDone is returned by CreateSubIssues when the parent task is already
// closed or skipped, so spawning sub-issues would be wasteful (GH-2867).
var ErrParentDone = errors.New("parent task is already done; refusing to create sub-issues")

// IsParentDoneSkip reports whether an execution error string stems from the
// ErrParentDone guard. The error crosses process/DB boundaries as wrapped text
// ("execution failed: failed to create sub-issues: ..."), so substring matching
// is the only reliable detection. GH-3513 wave 2: callers treat this as a
// benign skip — the parent is already closed + pilot-done — instead of a
// failure that stacks pilot-failed on top.
func IsParentDoneSkip(errStr string) bool {
	return strings.Contains(errStr, ErrParentDone.Error())
}

// SubIssueCoverageGapError is returned when fewer sub-issues exist for a
// decomposed epic than its plan called for, even after retrying transient
// creation failures (GH-4300).
//
// Incident 2026-07-14 (pilot-console#1): a transient TLS handshake timeout
// on the second of two planned subtasks' `gh issue create` call aborted
// creation after only the first subtask's issue existed. A later run's
// recovery pass (ErrSubIssuesAlreadyExist branch, runner.go) then found that
// one issue, saw it was already closed, and treated the partial set as "the
// epic" — closing the parent with the second subtask (db+log) never
// dispatched. Any caller that receives this error must NOT execute-and-
// finalize the partial set as if it were the whole plan. Both call sites
// that can detect a gap (CreateSubIssues' own creation loop and the
// recovery path in runner.go) route through handleSubIssueCoverageGap,
// which — before returning this error — leaves the parent issue open, labels
// it pilot-needs-clarification, posts a comment naming the missing
// subtasks, and records a planned/created ledger event.
type SubIssueCoverageGapError struct {
	Planned int
	Created int
	Missing []string
	Cause   error
}

func (e *SubIssueCoverageGapError) Error() string {
	msg := fmt.Sprintf("sub-issue creation incomplete: planned=%d created=%d missing=%s",
		e.Planned, e.Created, strings.Join(e.Missing, "; "))
	if e.Cause != nil {
		msg += fmt.Sprintf(" (cause: %v)", e.Cause)
	}
	return msg
}

func (e *SubIssueCoverageGapError) Unwrap() error { return e.Cause }

// missingSubtaskTitles returns the titles of planned subtasks with no
// corresponding entry in created, matched by Order — Title may have been
// rewritten by validateSubtaskTitle's conventional-commit fallback before
// the issue was actually created, so Order is the stable join key.
func missingSubtaskTitles(planned []PlannedSubtask, created []CreatedIssue) []string {
	haveOrder := make(map[int]bool, len(created))
	for _, c := range created {
		haveOrder[c.Subtask.Order] = true
	}
	var missing []string
	for _, st := range planned {
		if !haveOrder[st.Order] {
			missing = append(missing, st.Title)
		}
	}
	return missing
}

// bulletList renders items as a markdown bullet list for the coverage-gap
// comment; "(none identifiable)" covers the degenerate case where every
// planned subtask's Order collides with a created one despite the count
// mismatch (should not happen in practice, but the comment must never come
// back empty).
func bulletList(items []string) string {
	if len(items) == 0 {
		return "_(none identifiable)_"
	}
	var b strings.Builder
	for _, it := range items {
		b.WriteString("- ")
		b.WriteString(it)
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// handleSubIssueCoverageGap records and surfaces a sub-issue coverage gap
// (GH-4300): len(created) < len(plan.Subtasks) for plan.ParentTask, either
// because creation failed partway through (even after retries) or because a
// recovery pass found fewer previously-created issues than this run
// planned. Side effects (ledger event, label, comment) are best-effort and
// logged on failure — the returned error is authoritative for the caller's
// control flow regardless of whether they landed.
func (r *Runner) handleSubIssueCoverageGap(ctx context.Context, plan *EpicPlan, created []CreatedIssue, executionPath string, cause error) *SubIssueCoverageGapError {
	missing := missingSubtaskTitles(plan.Subtasks, created)
	gap := &SubIssueCoverageGapError{
		Planned: len(plan.Subtasks),
		Created: len(created),
		Missing: missing,
		Cause:   cause,
	}

	parentID := ""
	if plan.ParentTask != nil {
		parentID = plan.ParentTask.ID
	}
	r.log.Error("sub-issue creation incomplete — refusing to finalize epic parent",
		"parent_id", parentID,
		"planned", gap.Planned,
		"created", gap.Created,
		"missing", missing,
		"cause", cause,
	)

	if plan.ParentTask == nil {
		return gap
	}

	detail := fmt.Sprintf("planned=%d created=%d missing=%s", gap.Planned, gap.Created, strings.Join(missing, "; "))
	r.recordExecutionEvent(plan.ParentTask.LogExecutionID(), memory.StageSubIssuesIncomplete, truncateForLog(detail, 500))

	// Label/comment use the gh CLI, so they only apply to GitHub-sourced
	// parents — mirrors the useAdapterCreator condition in CreateSubIssues.
	// Non-GitHub adapters (Linear, Jira, ...) still get the ledger event and
	// log above; their own tracker's label/comment surface is out of scope
	// here (no gh CLI equivalent for those trackers).
	isGitHubParent := plan.ParentTask.SourceAdapter == "" || plan.ParentTask.SourceAdapter == "github"
	if r.dryRun || !isGitHubParent {
		return gap
	}

	// GH-4405: gh CLI's positional issue argument requires the bare number
	// ("95"), not the human-readable prefixed parentID used for logging
	// above ("GH-95") — passing the prefixed form fails every call below
	// with "invalid issue format" and these side-effects silently degrade
	// to WARN.
	ghRef := plan.ParentTask.GHIssueRef()

	// TASK-459 Phase 3 Task 5d: skip the label/comment on positive evidence
	// the parent issue is already closed (fail open on lookup error) — the
	// comment below asserts "this issue stays open", which would be
	// misleading if the parent was externally closed between decomposition
	// and this coverage-gap check.
	if state, err := fetchIssueState(ctx, r, plan.ParentTask, executionPath); err != nil {
		r.log.Warn("coverage-gap: failed to check parent issue state before labeling; proceeding (fail-open)",
			"parent_id", parentID, "error", err)
	} else if state.Closed {
		r.log.Info("coverage-gap: parent issue already closed, skipping pilot-needs-clarification label and comment",
			"parent_id", parentID)
		return gap
	}

	if err := ghAddLabels(ctx, executionPath, ghRef, []string{"pilot-needs-clarification"}); err != nil {
		r.log.Warn("failed to label parent with pilot-needs-clarification after coverage gap",
			"parent_id", parentID, "error", err)
	}
	comment := fmt.Sprintf(
		"⚠️ **Epic decomposition incomplete: %d/%d planned sub-issues created**\n\n"+
			"The following planned subtasks have no issue and were never dispatched:\n\n%s\n\n"+
			"This issue stays open. Resolve the underlying failure and remove `pilot-needs-clarification` to retry decomposition.",
		gap.Created, gap.Planned, bulletList(missing))
	if err := ghIssueComment(ctx, executionPath, ghRef, comment); err != nil {
		r.log.Warn("failed to post coverage-gap comment on parent",
			"parent_id", parentID, "error", err)
	}

	return gap
}

// isParentDone reports whether a task should be treated as done based on its
// labels (pilot-done, pilot-skip) or its state (closed, merged).
//
// Defensive fallback: whenever `State` is empty and the task ID looks like a
// GitHub issue ("GH-N"), this function shells out to `gh issue view` to fetch
// the authoritative state. This catches every code path that produces a Task
// without `State`:
//
//   - The dispatcher worker (`dispatcher.go:639`) reconstructs Task from a
//     persisted execution row; the `executions` schema has no `task_state`
//     column.
//   - The `task_labels` column may be populated but stale (frozen at queue
//     time) — a parent queued with `["pilot"]` and later closed with
//     `pilot-done` produces a Task whose labels still say `["pilot"]`.
//
// Both cases bypassed the gate during the 2026-05-08 GH-201 incident
// (70+ spurious OAuth sub-issues). Non-fatal on lookup error: returns false
// so this never blocks legitimate dispatches.
//
// Tests can override this var to assert the fallback path or to keep the
// production default no-op when constructing tasks with deterministic GH-* IDs.
var isParentDoneLiveFallback = func(taskID, dir string) bool {
	// Never shell out during `go test` — tests override this var explicitly
	// when they want to exercise the fallback path.
	if testing.Testing() {
		return false
	}
	return queryParentDoneViaGitHub(taskID, dir)
}

func isParentDone(t *Task) bool {
	if t == nil {
		return false
	}
	for _, label := range t.Labels {
		if label == "pilot-done" || label == "pilot-skip" {
			return true
		}
	}
	if t.State == "closed" || t.State == "merged" {
		return true
	}
	// Live fallback when State is missing — Labels alone are not authoritative
	// because dispatcher-restored Tasks carry stale labels from queue time.
	// We only reach here when no terminal label was found above; the remaining
	// label values are non-terminal and therefore inconclusive.
	if t.State == "" && strings.HasPrefix(t.ID, "GH-") {
		if isParentDoneLiveFallback(t.ID, t.ProjectPath) {
			return true
		}
	}
	return false
}

// queryParentDoneViaGitHub returns true when the GitHub issue identified by
// taskID ("GH-N") is closed/merged or carries pilot-done / pilot-skip labels.
// Non-fatal: any subprocess or parse error returns false so the caller falls
// back to the default decision.
func queryParentDoneViaGitHub(taskID, dir string) bool {
	issueNum := strings.TrimPrefix(taskID, "GH-")
	if issueNum == "" || issueNum == taskID {
		return false
	}
	ghDir, repoArgs, err := ghDirForExecutionPath(context.Background(), dir)
	if err != nil {
		return false
	}
	args := append([]string{"issue", "view", issueNum, "--json", "state,labels"}, repoArgs...)
	cmd := withGhCredentials(context.Background(), exec.Command("gh", args...))
	if ghDir != "" {
		cmd.Dir = ghDir
	}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return false
	}
	var resp struct {
		State  string `json:"state"`
		Labels []struct {
			Name string `json:"name"`
		} `json:"labels"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &resp); err != nil {
		return false
	}
	state := strings.ToLower(strings.TrimSpace(resp.State))
	if state == "closed" || state == "merged" {
		return true
	}
	for _, l := range resp.Labels {
		switch strings.ToLower(strings.TrimSpace(l.Name)) {
		case "pilot-done", "pilot-skip":
			return true
		}
	}
	return false
}

// isConventionalSubtaskTitle reports whether title is in conventional-commits format.
func isConventionalSubtaskTitle(title string) bool {
	return conventionalSubtaskTitleRE.MatchString(strings.TrimSpace(title))
}

// isPlaceholderSubtaskTitle reports whether title is a synthetic placeholder like "GH-123: Subtask 1".
func isPlaceholderSubtaskTitle(title string) bool {
	return placeholderSubtaskTitleRE.MatchString(strings.TrimSpace(title))
}

// scopeKeywords returns body keywords that confirm a conventional-commit scope is legit.
// Only covers scopes that have caused cascade contamination; all others return nil (always trusted).
func scopeKeywords(scope string) []string {
	switch scope {
	case "auth":
		return []string{"auth", "oauth", "login", "token", "session", "identity", "credential", "password", "jwt"}
	default:
		return nil
	}
}

// extractScope pulls the scope name out of a conventional-commit prefix like "feat(auth):".
// Returns "" when the prefix has no scope (e.g. "fix:").
func extractScope(prefix string) string {
	start := strings.Index(prefix, "(")
	end := strings.Index(prefix, ")")
	if start < 0 || end < 0 || end <= start+1 {
		return ""
	}
	return prefix[start+1 : end]
}

// isCascadeArtefact returns true when the parent title carries a scoped prefix but
// the parent body contains no keywords matching that scope — a signal that the title
// was inherited from an unrelated earlier ticket (cascade-artefact pattern, GH-2587).
func isCascadeArtefact(prefix, body string) bool {
	scope := extractScope(prefix)
	if scope == "" {
		return false // no scope to verify
	}
	keywords := scopeKeywords(scope)
	if keywords == nil {
		return false // scope not in watchlist — trust it
	}
	bodyLower := strings.ToLower(body)
	for _, kw := range keywords {
		if strings.Contains(bodyLower, kw) {
			return false // body confirms scope is legit
		}
	}
	return true // title claims scope X but body never mentions X
}

// extractParentTypeScope returns the conventional-commit prefix (e.g. "feat(auth):") from
// parentTitle. Falls back to "chore:" when the parent title is not in conventional-commit format
// or when the scoped prefix looks like a cascade artefact (GH-2587: title scope not reflected in body).
func extractParentTypeScope(parentTitle, parentBody string) string {
	m := parentTypeScopeRE.FindString(strings.TrimSpace(parentTitle))
	if m == "" {
		return "chore:"
	}
	if isCascadeArtefact(m, parentBody) {
		return "chore:"
	}
	return m
}

// applyParentTypeScopeFallback rewrites the subtasks at invalidIdx using the parent's
// conventional-commit prefix (Approach B). The result is guaranteed to satisfy
// conventionalSubtaskTitleRE.
func applyParentTypeScopeFallback(subtasks []PlannedSubtask, invalidIdx []int, parentTitle, parentBody string) []PlannedSubtask {
	prefix := extractParentTypeScope(parentTitle, parentBody) // e.g. "feat(auth):"
	result := make([]PlannedSubtask, len(subtasks))
	copy(result, subtasks)
	for _, idx := range invalidIdx {
		if idx < 0 || idx >= len(result) {
			continue
		}
		st := &result[idx]
		raw := strings.TrimSpace(st.Title)
		// Strip any existing issue-id prefix like "GH-N: "
		raw = issuePrefixRegex.ReplaceAllString(raw, "")
		// Replace bare "Subtask N" placeholders with a meaningful verb phrase
		if raw == "" || strings.HasPrefix(strings.ToLower(raw), "subtask") {
			raw = fmt.Sprintf("implement subtask %d", st.Order)
		}
		st.Title = prefix + " " + lowercaseFirstRune(raw)
	}
	return result
}

// findInvalidSubtaskTitleIdx returns the indices of subtasks whose titles are either
// not in conventional-commits format or are synthetic placeholder strings.
func findInvalidSubtaskTitleIdx(subtasks []PlannedSubtask) []int {
	var invalid []int
	for i, st := range subtasks {
		if isPlaceholderSubtaskTitle(st.Title) || !isConventionalSubtaskTitle(st.Title) {
			invalid = append(invalid, i)
		}
	}
	return invalid
}

// validateAndFixSubtaskTitles ensures every subtask title follows conventional-commits
// format (type(scope): description). Invalid or placeholder titles trigger a re-prompt
// via SubtaskParser; if the re-prompt fails or no parser is available, Approach B
// inherits the parent's type/scope prefix.
func validateAndFixSubtaskTitles(ctx context.Context, subtasks []PlannedSubtask, parent *Task, parser *SubtaskParser, log *slog.Logger) []PlannedSubtask {
	invalid := findInvalidSubtaskTitleIdx(subtasks)
	if len(invalid) == 0 {
		return subtasks
	}

	parentTitle := ""
	parentBody := ""
	if parent != nil {
		parentTitle = parent.Title
		parentBody = parent.Description
	}

	// Attempt re-prompt via SubtaskParser API.
	if parser != nil {
		invalidSubtasks := make([]PlannedSubtask, 0, len(invalid))
		for _, idx := range invalid {
			invalidSubtasks = append(invalidSubtasks, subtasks[idx])
		}

		reformatted, err := parser.ReformatTitles(ctx, parentTitle, invalidSubtasks)
		if err == nil && len(reformatted) > 0 {
			// Merge reformatted titles back by order.
			byOrder := make(map[int]string, len(reformatted))
			for _, st := range reformatted {
				byOrder[st.Order] = st.Title
			}
			updated := make([]PlannedSubtask, len(subtasks))
			copy(updated, subtasks)
			for _, idx := range invalid {
				if t, ok := byOrder[updated[idx].Order]; ok && t != "" {
					updated[idx].Title = t
				}
			}
			// Re-check: if all valid after re-prompt, done.
			if len(findInvalidSubtaskTitleIdx(updated)) == 0 {
				return updated
			}
			// Partial fix — use the updated slice as base for Approach B.
			subtasks = updated
			invalid = findInvalidSubtaskTitleIdx(subtasks)
		} else if log != nil {
			log.Warn("subtask title re-prompt failed; applying Approach B fallback",
				"invalid_count", len(invalid),
				"error", err,
			)
		}
	}

	// Approach B: inherit parent's type/scope for remaining invalid titles.
	return applyParentTypeScopeFallback(subtasks, invalid, parentTitle, parentBody)
}

// queryRecentSubIssues returns true when there are open or recently-closed GitHub
// issues (created within the last 24 hours) that include "Parent: <parentID>" in
// their body. Used by CreateSubIssues as a dedup guard (GH-2867).
// Non-fatal: if the gh CLI call fails the check returns (false, nil) to allow creation,
// but a call that never started without the GitHub credential of the daemon is an error.
func queryRecentSubIssues(ctx context.Context, dir, parentID string) (bool, error) {
	since := time.Now().UTC().Add(-24 * time.Hour).Format("2006-01-02T15:04:05Z")
	args := []string{
		"issue", "list",
		"--state", "all",
		"--search", fmt.Sprintf("\"Parent: %s\" in:body created:>=%s", parentID, since),
		"--json", "number",
		"--limit", "3",
	}
	ghDir, repoArgs, err := ghDirForExecutionPath(ctx, dir)
	if err != nil {
		return false, err
	}
	cmd := withGhCredentials(ctx, exec.CommandContext(ctx, "gh", append(args, repoArgs...)...))
	if ghDir != "" {
		cmd.Dir = ghDir
	}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		if isDaemonCredentialError(err) {
			return false, fmt.Errorf("search for sub-issues of %s: %w", parentID, err)
		}
		return false, nil // non-fatal
	}
	var issues []struct{ Number int }
	if err := json.Unmarshal(stdout.Bytes(), &issues); err != nil {
		return false, nil
	}
	return len(issues) > 0, nil
}

// recoverExistingSubIssues lists all issues (any state) whose body contains
// "Parent: <parentID>" and reconstructs them as []CreatedIssue so the epic
// orchestrator can decide whether to no-op or continue executing open children.
// Non-fatal: returns an empty slice on gh CLI failure, but an error for a call that
// never started without the GitHub credential of the daemon.
func recoverExistingSubIssues(ctx context.Context, dir, parentID string) ([]CreatedIssue, error) {
	args := []string{
		"issue", "list",
		"--state", "all",
		"--search", fmt.Sprintf("\"Parent: %s\" in:body", parentID),
		"--json", "number,url,state,title,body",
		"--limit", "50",
	}
	ghDir, repoArgs, err := ghDirForExecutionPath(ctx, dir)
	if err != nil {
		return nil, err
	}
	cmd := withGhCredentials(ctx, exec.CommandContext(ctx, "gh", append(args, repoArgs...)...))
	if ghDir != "" {
		cmd.Dir = ghDir
	}
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		if isDaemonCredentialError(err) {
			return nil, fmt.Errorf("search for sub-issues of %s: %w", parentID, err)
		}
		return nil, nil // non-fatal
	}
	var raw []struct {
		Number int    `json:"number"`
		URL    string `json:"url"`
		State  string `json:"state"`
		Title  string `json:"title"`
		Body   string `json:"body"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &raw); err != nil {
		return nil, nil
	}
	out := make([]CreatedIssue, 0, len(raw))
	for _, r := range raw {
		out = append(out, CreatedIssue{
			Number:     r.Number,
			Identifier: strconv.Itoa(r.Number),
			URL:        r.URL,
			State:      r.State,
			Subtask: PlannedSubtask{
				Title:       r.Title,
				Description: r.Body,
			},
		})
	}
	return out, nil
}

// allChildrenDone reports whether every issue in the slice is in a non-open state.
func allChildrenDone(issues []CreatedIssue) bool {
	// GH-3053: empty slice must not vacuously satisfy "all done". A
	// recoverExistingSubIssues call that returns zero issues (gh search
	// hiccup, no sub-issues created yet, network blip) would otherwise
	// trip the false epic-complete path in runner.go: empty → true →
	// "All sub-issues already completed (100%)" → exit without work.
	if len(issues) == 0 {
		return false
	}
	for _, iss := range issues {
		if strings.ToLower(iss.State) == "open" {
			return false
		}
	}
	return true
}

// issueNumberRegex extracts the issue number from a GitHub issue URL.
// Matches patterns like: https://github.com/owner/repo/issues/123
var issueNumberRegex = regexp.MustCompile(`/issues/(\d+)`)

// descSanitizeMetaRe strips model-emitted <!--autopilot-meta ... --> blocks.
var descSanitizeMetaRe = regexp.MustCompile(`(?s)<!--autopilot-meta.*?-->`)

// descSanitizeParentRe strips model-emitted "Parent: ..." lines.
var descSanitizeParentRe = regexp.MustCompile(`(?m)^Parent:[ \t][^\n]*\n?`)

// parseIssueNumber extracts the issue number from a GitHub issue URL.
// Returns 0 if no issue number is found.
func parseIssueNumber(url string) int {
	matches := issueNumberRegex.FindStringSubmatch(url)
	if len(matches) < 2 {
		return 0
	}
	var num int
	_, _ = fmt.Sscanf(matches[1], "%d", &num)
	return num
}

// parsePRNumberFromURL extracts a PR number from a GitHub PR URL.
// Returns 0 if the URL doesn't contain a valid PR number.
func parsePRNumberFromURL(url string) int {
	// Match /pull/123 at the end of the URL
	idx := strings.LastIndex(url, "/pull/")
	if idx < 0 {
		return 0
	}
	numStr := strings.TrimSpace(url[idx+len("/pull/"):])
	// Strip any trailing path segments
	if slashIdx := strings.Index(numStr, "/"); slashIdx >= 0 {
		numStr = numStr[:slashIdx]
	}
	n, err := strconv.Atoi(numStr)
	if err != nil {
		return 0
	}
	return n
}

// CreateSubIssues creates issues from the planned subtasks.
// For GitHub-sourced tasks (or when no SubIssueCreator is set), uses gh CLI.
// For non-GitHub adapters with a SubIssueCreator, dispatches via that interface (GH-1471).
// Returns a slice of CreatedIssue with issue identifiers and URLs.
// executionPath may differ from task.ProjectPath when using worktree isolation (GH-968).
func (r *Runner) CreateSubIssues(ctx context.Context, plan *EpicPlan, executionPath string) ([]CreatedIssue, error) {
	if plan == nil || len(plan.Subtasks) == 0 {
		return nil, fmt.Errorf("plan has no subtasks to create issues from")
	}

	if plan.ParentTask != nil && isParentDone(plan.ParentTask) {
		// GH-2867: refuse to spawn sub-issues for a parent that is already done.
		r.log.Info("Skipping sub-issue creation: parent is already done",
			"parent_id", plan.ParentTask.ID,
			"state", plan.ParentTask.State,
			"labels", plan.ParentTask.Labels,
		)
		return nil, ErrParentDone
	}

	// GH-1471: pick the creation backend up front. The adapter path is
	// non-GitHub (Linear, Jira, …) and uses its own per-adapter auth, so
	// the repo allowlist guardrail below is skipped for that branch.
	useAdapterCreator := r.subIssueCreator != nil &&
		plan.ParentTask != nil &&
		plan.ParentTask.SourceAdapter != "" &&
		plan.ParentTask.SourceAdapter != "github"

	// TASK-286 / GH-3027: guardrail must run BEFORE queryRecentSubIssues
	// because that helper also shells out to `gh` against the worktree's
	// inferred origin remote. Without this ordering, a misconfigured Pilot
	// would still leak `gh issue list` calls to an unmanaged repo even if
	// no sub-issue was created. Only enforced when a RepoAllowlist has been
	// wired onto the Runner; production callers do this in cmd/pilot via
	// SetRepoAllowlist(newConfigRepoAllowlist(cfg)).
	if !useAdapterCreator && r.repoAllowlist != nil && executionPath != "" {
		owner, repo, remoteErr := resolveGitRemote(ctx, executionPath)
		if remoteErr != nil {
			r.log.Error("sub-issue guardrail: could not resolve origin remote",
				"execution_path", executionPath, "error", remoteErr)
			if err := ValidateTargetRepo(r.repoAllowlist, "", "", executionPath); err != nil {
				return nil, fmt.Errorf("sub-issue guardrail (no origin remote at %s): %w", executionPath, err)
			}
		} else if err := ValidateTargetRepo(r.repoAllowlist, owner, repo, executionPath); err != nil {
			r.log.Error("sub-issue guardrail rejected target repo",
				"owner", owner, "repo", repo,
				"execution_path", executionPath, "error", err)
			return nil, fmt.Errorf("sub-issue guardrail: %w", err)
		} else {
			r.log.Debug("sub-issue guardrail passed",
				"owner", owner, "repo", repo, "execution_path", executionPath)
		}
	} else if !useAdapterCreator && r.repoAllowlist == nil {
		r.log.Warn("sub-issue guardrail skipped: no RepoAllowlist configured on Runner; production callers must invoke Runner.SetRepoAllowlist",
			"execution_path", executionPath)
	}

	if plan.ParentTask != nil {
		// Dedup guard: skip creation if recent sub-issues referencing this parent already exist.
		// Uses an injectable checker so tests can control the result without spawning gh CLI.
		checker := r.openSubIssueCheck
		if checker == nil {
			checker = queryRecentSubIssues
		}
		exists, checkErr := checker(ctx, executionPath, plan.ParentTask.ID)
		if !useAdapterCreator && isDaemonCredentialError(checkErr) {
			// The search never ran: a token file that is good again a moment
			// later would create the sub-issues a second time (GH-7329).
			return nil, checkErr
		}
		if exists {
			r.log.Info("Skipping sub-issue creation: open children already exist",
				"parent_id", plan.ParentTask.ID,
			)
			return nil, ErrSubIssuesAlreadyExist
		}
	}

	// GH-3513 wave 2 (#3538/#3553) / GH-4235/GH-4233: filter to the subtasks
	// CreateSubIssues will actually attempt to create issues for — see
	// creatableSubtasks. Runs AFTER the dedup guard so recovery of
	// already-created children is never blocked by plan quality. The plan is
	// rebuilt rather than mutated so the caller's copy stays intact.
	parentID := ""
	if plan.ParentTask != nil {
		parentID = plan.ParentTask.ID
	}
	valid := creatableSubtasks(plan.Subtasks, parentID, r.log)
	if len(valid) == 0 {
		return nil, fmt.Errorf("decomposition produced %d subtasks but none had a description — refusing to create empty sub-issues", len(plan.Subtasks))
	}
	if len(valid) < len(plan.Subtasks) {
		plan = &EpicPlan{ParentTask: plan.ParentTask, Subtasks: valid, TotalEffort: plan.TotalEffort, PlanOutput: plan.PlanOutput}
	}

	var created []CreatedIssue
	var createErr error
	if useAdapterCreator {
		created, createErr = r.createSubIssuesViaAdapter(ctx, plan)
	} else {
		created, createErr = r.createSubIssuesViaGitHub(ctx, plan, executionPath)
		if r.dryRun {
			// dry-run intentionally creates nothing (createSubIssuesViaGitHub
			// short-circuits above) — there is no coverage gap to gate on.
			return created, createErr
		}
	}

	// GH-4300: never let a caller (runner.go) treat a partial creation batch
	// as a clean, fully-decomposed plan — whether that partial batch came
	// from an outright creation error (transient retries exhausted, or a
	// non-transient failure) or, in principle, a creator that silently
	// under-delivered. handleSubIssueCoverageGap leaves the parent open,
	// labels it, comments the gap, and records the ledger event before
	// returning the sentinel error below.
	if len(created) < len(plan.Subtasks) {
		return created, r.handleSubIssueCoverageGap(ctx, plan, created, executionPath, createErr)
	}

	return created, createErr
}

// creatableSubtasks filters subtasks down to the set CreateSubIssues will
// actually attempt to create issues for:
//
//   - GH-3513 wave 2 (#3538/#3553): drops subtasks whose Description is
//     empty — they produce junk sub-issues whose body is just the
//     autopilot-meta marker and a scope fence wrapping nothing.
//   - GH-4235/GH-4233: folds any subtask that is pure verification of its
//     immediate predecessor's work into that predecessor, dropping the
//     verify-only entry so it never becomes its own empty-work sub-issue.
//
// log, when non-nil, records a warning for each dropped empty-description
// subtask; pass nil to compute the filtered set without duplicate logging —
// GH-4300's sub-issue recovery path (runner.go) needs the exact same
// "planned" definition CreateSubIssues uses to detect a coverage gap, but
// must not re-log what CreateSubIssues will already log on its own next
// attempt.
func creatableSubtasks(subtasks []PlannedSubtask, parentID string, log *slog.Logger) []PlannedSubtask {
	valid := make([]PlannedSubtask, 0, len(subtasks))
	for _, st := range subtasks {
		if strings.TrimSpace(st.Description) == "" {
			if log != nil {
				log.Warn("Skipping subtask with empty description",
					"title", st.Title, "order", st.Order, "parent", parentID)
			}
			continue
		}
		valid = append(valid, st)
	}
	return foldVerifyOnlySubtasks(valid)
}

// normalizeSubtaskTitleForMatch canonicalizes a subtask title for recovery
// reconciliation (GH-4406): case-insensitive, whitespace-trimmed, and
// truncated to the same 80-char limit createSubIssuesViaGitHub/
// createSubIssuesViaAdapter enforce via truncateTitle. This mirrors the
// deterministic part of those functions' title-resolution pipeline, so a
// freshly planned subtask's raw title compares equal to an already-created
// issue's title in the common case (a well-formed conventional-commit title
// never hits the analysis-title fallback in validateSubtaskTitle).
func normalizeSubtaskTitleForMatch(title string) string {
	return strings.ToLower(strings.TrimSpace(truncateTitle(title, 80)))
}

// reconcileRecoveredSubIssues matches recovered (already-existing) sub-issues
// against the current plan's subtasks by normalized title (GH-4406). Matched
// recovered issues are "adopted" — kept with their real tracker state/number,
// but re-attached to this run's PlannedSubtask so Order/DependsOn/
// Description reflect the current plan rather than whatever the prior run's
// issue body happened to contain. Planned subtasks with no matching
// recovered issue are returned as `missing` for the caller to create.
func reconcileRecoveredSubIssues(planned []PlannedSubtask, recovered []CreatedIssue) (adopted []CreatedIssue, missing []PlannedSubtask) {
	byTitle := make(map[string]CreatedIssue, len(recovered))
	for _, iss := range recovered {
		byTitle[normalizeSubtaskTitleForMatch(iss.Subtask.Title)] = iss
	}

	claimed := make(map[string]bool, len(recovered))
	for _, st := range planned {
		key := normalizeSubtaskTitleForMatch(st.Title)
		if iss, ok := byTitle[key]; ok && !claimed[key] {
			iss.Subtask = st
			adopted = append(adopted, iss)
			claimed[key] = true
			continue
		}
		missing = append(missing, st)
	}
	return adopted, missing
}

// reconcilePartialSubIssueRecovery is the GH-4406 fix for the epic recovery
// livelock: when recoverExistingSubIssues finds fewer children than the
// current plan calls for, the old behavior treated ANY shortfall as a hard
// coverage gap and declined unconditionally — so a partially-decomposed
// epic (e.g., 2 of 9 planned sub-issues created by a prior, interrupted run)
// would replan the same subtasks, recover the same 2 pre-existing children,
// and decline again on every retry cycle, forever.
//
// This adopts recovered issues that match a planned subtask by (normalized)
// title, then creates issues ONLY for the planned subtasks that have no
// match — it never re-creates a sub-issue that already exists. If none of
// the recovered issues match any planned subtask, the existing children are
// assumed to be stale/unrelated to this plan (a genuine conflict) and are
// returned unchanged so the caller falls back to its existing
// decline-and-flag path (handleSubIssueCoverageGap).
func (r *Runner) reconcilePartialSubIssueRecovery(ctx context.Context, plan *EpicPlan, planned []PlannedSubtask, recovered []CreatedIssue, executionPath string) ([]CreatedIssue, error) {
	adopted, missing := reconcileRecoveredSubIssues(planned, recovered)
	if len(adopted) == 0 || len(missing) == 0 {
		// Nothing recognizable to adopt (a genuine conflict — let the caller
		// decline), or nothing missing (the recovered set already covers the
		// plan by title despite a raw count mismatch, e.g. duplicate titles).
		return recovered, nil
	}

	r.log.Info("Reconciling partial sub-issue recovery: adopting matched children, creating missing subtasks",
		"parent_id", plan.ParentTask.ID,
		"adopted", len(adopted),
		"missing", len(missing),
	)

	missingPlan := &EpicPlan{
		ParentTask:  plan.ParentTask,
		Subtasks:    missing,
		TotalEffort: plan.TotalEffort,
		PlanOutput:  plan.PlanOutput,
	}

	// Mirrors the useAdapterCreator determination in CreateSubIssues so the
	// missing subtasks are created through the same backend the initial
	// (blocked) creation attempt would have used.
	useAdapterCreator := r.subIssueCreator != nil &&
		plan.ParentTask != nil &&
		plan.ParentTask.SourceAdapter != "" &&
		plan.ParentTask.SourceAdapter != "github"

	var createdMissing []CreatedIssue
	var err error
	if useAdapterCreator {
		createdMissing, err = r.createSubIssuesViaAdapter(ctx, missingPlan)
	} else {
		createdMissing, err = r.createSubIssuesViaGitHub(ctx, missingPlan, executionPath)
	}

	merged := make([]CreatedIssue, 0, len(adopted)+len(createdMissing))
	merged = append(merged, adopted...)
	for _, iss := range createdMissing {
		// createSubIssuesViaGitHub/createSubIssuesViaAdapter never set State —
		// it's only populated by recoverExistingSubIssues. A sub-issue that
		// was just created is always open; without this, the caller's
		// State=="open" filter (runner.go, after this reconciliation) would
		// silently drop every freshly-created child from execution.
		if iss.State == "" {
			iss.State = "open"
		}
		merged = append(merged, iss)
	}
	return merged, err
}

// createSubIssuesViaAdapter creates sub-issues using the SubIssueCreator interface.
// Used for non-GitHub adapters like Linear, Jira, GitLab, Azure DevOps.
func (r *Runner) createSubIssuesViaAdapter(ctx context.Context, plan *EpicPlan) ([]CreatedIssue, error) {
	var created []CreatedIssue
	parentID := plan.ParentTask.SourceIssueID

	// Map subtask order → created issue identifier for dependency annotation (GH-1794)
	orderToIdentifier := make(map[int]string)

	r.log.Info("Creating sub-issues via adapter",
		"adapter", plan.ParentTask.SourceAdapter,
		"parent_id", parentID,
		"subtask_count", len(plan.Subtasks),
	)

	for _, subtask := range plan.Subtasks {
		// Build the issue body
		body := subtask.Description
		if plan.ParentTask.ID != "" {
			body = subIssueBody(plan.ParentTask.ID, body)
		}

		// Wire DependsOn annotations into the body (GH-1794)
		for _, depOrder := range subtask.DependsOn {
			if depID, ok := orderToIdentifier[depOrder]; ok {
				body += fmt.Sprintf("\n\nDepends on: %s", depID)
			}
		}

		// Truncate title (adapter may have different limits, but 80 is reasonable)
		title := truncateTitle(subtask.Title, 80)

		// GH-2324: Reject LLM analysis-style titles before they reach the tracker.
		// Falls back to a parent-scope conventional title (not a placeholder).
		if err := validateSubtaskTitle(title); err != nil {
			fallback := applyParentTypeScopeFallback(
				[]PlannedSubtask{{Title: title, Order: subtask.Order}},
				[]int{0},
				plan.ParentTask.Title,
				plan.ParentTask.Description,
			)[0].Title
			r.log.Warn("Rejected invalid LLM subtask title; using conventional fallback",
				"original_title", subtask.Title,
				"fallback_title", fallback,
				"reason", err.Error(),
				"subtask_order", subtask.Order,
				"parent_id", parentID,
			)
			r.emitAlertEvent(AlertEvent{
				Type:      AlertEventTypeConfigError,
				TaskID:    parentID,
				TaskTitle: plan.ParentTask.Title,
				Project:   plan.ParentTask.ProjectPath,
				Error:     fmt.Sprintf("invalid subtask title rejected: %v", err),
				Metadata: map[string]string{
					"event":          "invalid_subtask_title",
					"original_title": subtask.Title,
					"fallback_title": fallback,
					"subtask_order":  strconv.Itoa(subtask.Order),
				},
				Timestamp: time.Now(),
			})
			title = fallback
		}

		// Final CC-format guard for adapter path.
		if !isConventionalSubtaskTitle(title) {
			title = applyParentTypeScopeFallback(
				[]PlannedSubtask{{Title: title, Order: subtask.Order}},
				[]int{0},
				plan.ParentTask.Title,
				plan.ParentTask.Description,
			)[0].Title
		}

		r.log.Debug("Creating sub-issue via adapter",
			"subtask_order", subtask.Order,
			"title", title,
			"parent_id", parentID,
		)

		subLabels := append([]string{"pilot"}, filterPropagatableLabels(plan.ParentTask.Labels)...)
		identifier, url, err := r.subIssueCreator.CreateIssue(ctx, parentID, title, body, subLabels)
		if err != nil {
			return created, fmt.Errorf("failed to create sub-issue for subtask %d via %s adapter: %w",
				subtask.Order, plan.ParentTask.SourceAdapter, err)
		}

		created = append(created, CreatedIssue{
			Number:     0, // Non-GitHub adapters don't use numeric IDs
			Identifier: identifier,
			URL:        url,
			Subtask:    subtask,
		})

		// Track order → identifier for dependency resolution (GH-1794)
		orderToIdentifier[subtask.Order] = identifier

		r.log.Info("Created sub-issue via adapter",
			"subtask_order", subtask.Order,
			"identifier", identifier,
			"url", url,
		)
	}

	return created, nil
}

// sanitizeDescription strips model-emitted autopilot-meta blocks and Parent:
// lines from a subtask description before embedding it in a sub-issue body.
// Without this, a model that copies boilerplate from its context would produce
// duplicate autopilot-meta markers and/or conflicting Parent: references.
func sanitizeDescription(description string) string {
	s := descSanitizeMetaRe.ReplaceAllString(description, "")
	s = descSanitizeParentRe.ReplaceAllString(s, "")
	return strings.TrimSpace(s)
}

// subIssueBody assembles a decomposer-generated sub-issue body: the
// autopilot-meta marker (GH-2695, lets spec_validator's inherited-spec bailout
// recognise the issue), the parent reference, the subtask's planned slice, and
// a scope fence.
//
// The fence exists because of the GH-3513 incident: executors that see
// "Parent: GH-N" fetch the parent issue and treat its full spec as their task,
// so every sibling re-implements the entire feature and the redundant PRs
// collide. The fence pins the executor to this subtask's slice.
func subIssueBody(parentID, description string) string {
	description = sanitizeSubtaskDescription(description)
	return fmt.Sprintf(`<!--autopilot-meta
parent: %[1]s
inherited-spec: true
-->

Parent: %[1]s

%[2]s

## Scope fence

Implement ONLY the slice described above. The parent issue %[1]s is decomposed
into sibling sub-issues that cover the rest of its spec — consult the parent
for context, but do NOT implement parts of it that fall outside this subtask.`,
		parentID, sanitizeDescription(description))
}

// sanitizeSubtaskDescription removes parent-reference artefacts that the
// decomposing LLM may have echoed into a subtask description.
//
// Strips:
//   - <!--autopilot-meta ... --> HTML comment blocks (subIssueBody re-stamps
//     the correct one programmatically)
//   - Bare "Parent: GH-N" / "Parent: #N" lines (subIssueBody re-stamps the
//     correct programmatic reference)
//
// Without this, a model-emitted Parent: pointing at the wrong issue number
// would survive into the final body and cause ParseParentIssueNumber to
// return a stale or foreign parent — breaking epic grouping and the
// inherited-spec bailout.
var (
	sanitizeMetaBlockRe  = regexp.MustCompile(`(?s)<!--autopilot-meta.*?-->`)
	sanitizeParentLineRe = regexp.MustCompile(`(?im)^\s*Parent:\s*(?:GH-|#)?\d+\s*$`)
)

func sanitizeSubtaskDescription(description string) string {
	description = sanitizeMetaBlockRe.ReplaceAllString(description, "")
	description = sanitizeParentLineRe.ReplaceAllString(description, "")
	return strings.TrimSpace(description)
}

// defaultSubIssueCreateRetryAttempts / defaultSubIssueCreateRetryDelay bound
// the retry loop around each per-subtask `gh issue create` call (GH-4300).
// Runner.subIssueCreateRetryAttempts/Delay override these per-instance (zero
// uses the default); tests shrink the delay for fast runs. Exponential
// backoff (delay * 2^(attempt-1)) mirrors the shape of the existing
// gitPushRetryAttempts/prCreateRetryAttempts sibling retry loops in
// runner.go.
const (
	defaultSubIssueCreateRetryAttempts = 3
	defaultSubIssueCreateRetryDelay    = 500 * time.Millisecond
)

// subIssueCreateRetryConfig resolves the effective attempts/delay for the
// sub-issue creation retry loop, falling back to the package defaults when
// the Runner fields are unset (zero value).
func (r *Runner) subIssueCreateRetryConfig() (attempts int, delay time.Duration) {
	attempts = r.subIssueCreateRetryAttempts
	if attempts <= 0 {
		attempts = defaultSubIssueCreateRetryAttempts
	}
	delay = r.subIssueCreateRetryDelay
	if delay <= 0 {
		delay = defaultSubIssueCreateRetryDelay
	}
	return attempts, delay
}

// transientSubIssueCreateErrorSignatures are substrings (case-insensitive)
// that identify a `gh issue create` failure as transient — worth retrying
// rather than aborting the whole decomposition on the first blip. Covers
// the raw incident signature ("net/http: TLS handshake timeout", GH-4300)
// plus the network/5xx/rate-limit classes studio-sdk's github retry helper
// (sdk/integrations/github/retry.go) already treats as retryable. That
// helper isn't reusable as-is here: its classifier is unexported with no
// injectable predicate, and — critically — it does not cover TLS handshake
// timeouts, the exact signature from this incident. The equivalent list is
// kept locally so it can include that pattern.
var transientSubIssueCreateErrorSignatures = []string{
	"tls handshake timeout",
	"handshake timeout",
	"connection reset",
	"connection refused",
	"i/o timeout",
	"context deadline exceeded",
	"dial tcp",
	"no such host",
	"network is unreachable",
	"http 500", "http 502", "http 503", "http 504",
	"status 500", "status 502", "status 503", "status 504",
	"secondary rate limit",
	"api rate limit exceeded",
	"you have exceeded a secondary rate limit",
}

// isTransientSubIssueCreateError reports whether errText (a `gh issue
// create` error combined with its stderr) matches a known-transient
// failure signature. Non-transient errors (4xx auth/validation, malformed
// input) return false so the caller fails fast instead of burning retry
// attempts on a failure retrying can't fix.
func isTransientSubIssueCreateError(errText string) bool {
	lower := strings.ToLower(errText)
	for _, sig := range transientSubIssueCreateErrorSignatures {
		if strings.Contains(lower, sig) {
			return true
		}
	}
	return false
}

// runGHIssueCreateWithRetry runs `gh issue create` (args must already
// include the full argument list) with bounded exponential-backoff retry
// for transient failures (GH-4300). Returns the trimmed stdout (the created
// issue's URL) on success. A non-transient error, or exhausting all
// attempts, returns the last error unchanged — same shape callers already
// handled before this helper existed.
func (r *Runner) runGHIssueCreateWithRetry(ctx context.Context, args []string, executionPath string, subtaskOrder int) (string, error) {
	attempts, delay := r.subIssueCreateRetryConfig()
	ghDir, repoArgs, err := ghDirForExecutionPath(ctx, executionPath)
	if err != nil {
		return "", fmt.Errorf("failed to create issue for subtask %d: %w", subtaskOrder, err)
	}
	ghArgs := append(append([]string{}, args...), repoArgs...)

	var lastErr error
	for attempt := 1; attempt <= attempts; attempt++ {
		cmd := withGhCredentials(ctx, exec.CommandContext(ctx, "gh", ghArgs...))
		if ghDir != "" {
			cmd.Dir = ghDir
		}
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr

		runErr := cmd.Run()
		if runErr == nil {
			return strings.TrimSpace(stdout.String()), nil
		}

		lastErr = fmt.Errorf("failed to create issue for subtask %d: %w (stderr: %s)",
			subtaskOrder, runErr, stderr.String())

		if !isTransientSubIssueCreateError(lastErr.Error()) || attempt == attempts {
			return "", lastErr
		}

		backoff := delay * time.Duration(uint(1)<<uint(attempt-1))
		r.log.Warn("gh issue create failed with transient error, retrying",
			"subtask_order", subtaskOrder,
			"attempt", attempt,
			"max_attempts", attempts,
			"backoff", backoff,
			"error", runErr,
		)
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(backoff):
		}
	}
	return "", lastErr
}

// createSubIssuesViaGitHub creates sub-issues using the gh CLI.
// This is the original implementation and fallback path.
//
// The TASK-286 / GH-3027 repo guardrail runs one level up in CreateSubIssues
// (it must fire before queryRecentSubIssues, which also shells out to gh).
func (r *Runner) createSubIssuesViaGitHub(ctx context.Context, plan *EpicPlan, executionPath string) ([]CreatedIssue, error) {
	// GH-3579: dry-run must short-circuit BEFORE any gh invocation. Previously
	// only the progress/close paths honored dryRun, so tests that set it still
	// fired live `gh issue create` on machines with an authed gh — the source
	// of the GH-201 fixture ghost issues (#3562-64, #3576).
	if r.dryRun {
		r.log.Info("dry-run: skipping createSubIssuesViaGitHub",
			"subtasks", len(plan.Subtasks))
		return nil, nil
	}

	var created []CreatedIssue

	// Map subtask order → created GitHub issue number for dependency annotation (GH-1794)
	orderToIssueNumber := make(map[int]int)

	for _, subtask := range plan.Subtasks {
		// Build the issue body
		body := subtask.Description
		if plan.ParentTask != nil && plan.ParentTask.ID != "" {
			body = subIssueBody(plan.ParentTask.ID, body)
		}

		// Wire DependsOn annotations into the body (GH-1794)
		for _, depOrder := range subtask.DependsOn {
			if depNum, ok := orderToIssueNumber[depOrder]; ok {
				body += fmt.Sprintf("\n\nDepends on: #%d", depNum)
			}
		}

		// Truncate title to max 80 chars for GitHub issue limits (GH-1133)
		title := truncateTitle(subtask.Title, 80)

		// GH-2324: Reject LLM analysis-style titles before they reach GitHub.
		// Falls back to a parent-scope conventional title (not a placeholder).
		if err := validateSubtaskTitle(title); err != nil {
			parentID := ""
			parentProject := ""
			parentTitle := ""
			parentBody := ""
			if plan.ParentTask != nil {
				parentID = plan.ParentTask.ID
				parentProject = plan.ParentTask.ProjectPath
				parentTitle = plan.ParentTask.Title
				parentBody = plan.ParentTask.Description
			}
			fallback := applyParentTypeScopeFallback(
				[]PlannedSubtask{{Title: title, Order: subtask.Order}},
				[]int{0},
				parentTitle,
				parentBody,
			)[0].Title
			r.log.Warn("Rejected invalid LLM subtask title; using conventional fallback",
				"original_title", subtask.Title,
				"fallback_title", fallback,
				"reason", err.Error(),
				"subtask_order", subtask.Order,
				"parent_id", parentID,
			)
			r.emitAlertEvent(AlertEvent{
				Type:      AlertEventTypeConfigError,
				TaskID:    parentID,
				TaskTitle: parentTitle,
				Project:   parentProject,
				Error:     fmt.Sprintf("invalid subtask title rejected: %v", err),
				Metadata: map[string]string{
					"event":          "invalid_subtask_title",
					"original_title": subtask.Title,
					"fallback_title": fallback,
					"subtask_order":  strconv.Itoa(subtask.Order),
				},
				Timestamp: time.Now(),
			})
			title = fallback
		}

		// Final CC-format guard: ensures the title passed to gh is always conventional-commit.
		// Catches titles that satisfy validateSubtaskTitle (action verb) but lack type prefix.
		if !isConventionalSubtaskTitle(title) {
			parentTitle := ""
			parentBody := ""
			if plan.ParentTask != nil {
				parentTitle = plan.ParentTask.Title
				parentBody = plan.ParentTask.Description
			}
			title = applyParentTypeScopeFallback(
				[]PlannedSubtask{{Title: title, Order: subtask.Order}},
				[]int{0},
				parentTitle,
				parentBody,
			)[0].Title
		}

		// Create issue using gh CLI — GH-4300: retries transient failures
		// (TLS handshake timeout, network errors, 5xx, rate-limit) with
		// bounded exponential backoff instead of aborting the whole
		// decomposition on the first blip. Non-transient errors (4xx auth/
		// validation) fail fast, same as before.
		subLabels := append([]string{"pilot"}, filterPropagatableLabels(plan.ParentTask.Labels)...)
		// GH-6272: a registered value or secret shape never reaches a public issue.
		args := []string{"issue", "create", "--title", secretpatterns.Redact(title), "--body", secretpatterns.Redact(body)}
		for _, l := range subLabels {
			args = append(args, "--label", l)
		}

		r.log.Debug("Creating GitHub issue",
			"subtask_order", subtask.Order,
			"title", subtask.Title,
		)

		issueURL, err := r.runGHIssueCreateWithRetry(ctx, args, executionPath, subtask.Order)
		if err != nil {
			return created, err
		}

		issueNumber := parseIssueNumber(issueURL)

		created = append(created, CreatedIssue{
			Number:     issueNumber,
			Identifier: strconv.Itoa(issueNumber), // For consistency, populate Identifier too
			URL:        issueURL,
			Subtask:    subtask,
		})

		// GH-3240: pre-mark in the poller so the sub-issue is not re-dispatched
		// on the next poll cycle (the epic will execute it directly via ExecuteSubIssues).
		// GH-4110: scope the mark to the parent's repo (sub-issues are created in it)
		// so it reaches that repo's poller and no other.
		if r.subIssuePollerSkip != nil && issueNumber > 0 {
			skipRepo := ""
			if plan.ParentTask != nil {
				skipRepo = plan.ParentTask.SourceRepo
			}
			r.subIssuePollerSkip(issueNumber, skipRepo)
		}

		// Track order → issue number for dependency resolution (GH-1794)
		orderToIssueNumber[subtask.Order] = issueNumber

		// GH-2211: Wire native GitHub sub-issue link (non-fatal — text marker is fallback)
		if r.subIssueLinker != nil &&
			plan.ParentTask != nil &&
			plan.ParentTask.SourceRepo != "" &&
			plan.ParentTask.SourceIssueID != "" {
			if parts := strings.SplitN(plan.ParentTask.SourceRepo, "/", 2); len(parts) == 2 {
				if parentNum, parseErr := strconv.Atoi(plan.ParentTask.SourceIssueID); parseErr == nil {
					if linkErr := r.subIssueLinker.LinkSubIssue(ctx, parts[0], parts[1], parentNum, issueNumber); linkErr != nil {
						r.log.Warn("Failed to link native sub-issue",
							"parent", parentNum,
							"child", issueNumber,
							"error", linkErr,
						)
					}
				}
			}
		}

		r.log.Info("Created GitHub issue",
			"subtask_order", subtask.Order,
			"issue_number", issueNumber,
			"url", issueURL,
		)
	}

	return created, nil
}

// UpdateIssueProgress adds a progress comment to an issue.
func (r *Runner) UpdateIssueProgress(ctx context.Context, projectPath string, issueID string, message string) error {
	if r.dryRun {
		r.log.Info("dry-run: skipping UpdateIssueProgress", "issue", issueID)
		return nil
	}

	ghDir, repoArgs, err := ghDirForExecutionPath(ctx, projectPath)
	if err != nil {
		return fmt.Errorf("failed to comment on issue %s: %w", issueID, err)
	}
	args := append([]string{"issue", "comment", issueID, "--body", secretpatterns.Redact(message)}, repoArgs...)
	cmd := withGhCredentials(ctx, exec.CommandContext(ctx, "gh", args...))
	if ghDir != "" {
		cmd.Dir = ghDir
	}

	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to comment on issue %s: %w (stderr: %s)", issueID, err, stderr.String())
	}
	return nil
}

// CloseIssueWithComment closes an issue with a completion comment.
// Includes an idempotency check: if the issue is already CLOSED, the close is skipped.
func (r *Runner) CloseIssueWithComment(ctx context.Context, projectPath string, issueID string, comment string) error {
	if r.dryRun {
		r.log.Info("dry-run: skipping CloseIssueWithComment", "issue", issueID)
		return nil
	}

	ghDir, repoArgs, err := ghDirForExecutionPath(ctx, projectPath)
	if err != nil {
		return fmt.Errorf("failed to close issue %s: %w", issueID, err)
	}

	// Idempotency: check if issue is already closed before attempting close.
	stateCmd := withGhCredentials(ctx, exec.CommandContext(ctx, "gh", append([]string{"issue", "view", issueID, "--json", "state", "--jq", ".state"}, repoArgs...)...))
	if ghDir != "" {
		stateCmd.Dir = ghDir
	}
	if stateOut, err := stateCmd.Output(); err == nil {
		if strings.TrimSpace(string(stateOut)) == "CLOSED" {
			r.log.Info("issue already closed, skipping", "issue", issueID)
			return nil
		}
	}

	args := append([]string{"issue", "close", issueID, "--comment", secretpatterns.Redact(comment)}, repoArgs...)
	cmd := withGhCredentials(ctx, exec.CommandContext(ctx, "gh", args...))
	if ghDir != "" {
		cmd.Dir = ghDir
	}

	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to close issue %s: %w (stderr: %s)", issueID, err, stderr.String())
	}
	return nil
}

// getSubIssuePRState queries a sub-issue's PR state before the child issue is
// closed (GH-4697). Uses r.subIssuePRStateCheck if wired (tests), otherwise
// shells out to `gh pr view --json state`. State is one of GitHub's own
// values: "OPEN", "MERGED", "CLOSED" — never derived from `mergedAt`, which
// can read null on an already-merged squash-merge PR (see
// .agent/sops/integrations/cascade-detection-forensics.md, "Ghost merge").
func (r *Runner) getSubIssuePRState(ctx context.Context, projectPath string, prNumber int) (*SubIssuePRState, error) {
	if r.subIssuePRStateCheck != nil {
		return r.subIssuePRStateCheck(ctx, projectPath, prNumber)
	}
	if r.dryRun {
		// dry-run never makes real gh calls, and CloseIssueWithComment already
		// no-ops the close itself — report a terminal state so this check
		// can't be the thing that changes dry-run behavior.
		return &SubIssuePRState{State: "MERGED", Merged: true}, nil
	}

	// TASK-651: projectPath is resolved through ghDirForExecutionPath, so the
	// command never runs in an agent workspace.
	ghDir, repoArgs, err := ghDirForExecutionPath(ctx, projectPath)
	if err != nil {
		return nil, fmt.Errorf("failed to query PR #%d state: %w", prNumber, err)
	}
	args := append([]string{"pr", "view", strconv.Itoa(prNumber), "--json", "state", "--jq", ".state"}, repoArgs...)
	cmd := withGhCredentials(ctx, exec.CommandContext(ctx, "gh", args...))
	if ghDir != "" {
		cmd.Dir = ghDir
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("failed to query PR #%d state: %w (stderr: %s)", prNumber, err, stderr.String())
	}

	state := strings.ToUpper(strings.TrimSpace(string(out)))
	return &SubIssuePRState{State: state, Merged: state == "MERGED"}, nil
}

// childTerminalStateOrder fixes the iteration order summarizeChildTerminalStates
// renders its per-state counts in, so the summary text is deterministic despite
// being built from a map.
var childTerminalStateOrder = []string{
	"completed", "no_op", "skipped", "superseded", "declined", "rate_limited", "stalled", "infra", "failed",
}

// summarizeChildTerminalStates classifies a decomposed parent from its
// children's terminal states (each produced by TerminalStatus): "no_op" only
// when every child no-op'd — nothing shipped anywhere — "completed" otherwise,
// including when there are no children to summarize. GH-3779.
func summarizeChildTerminalStates(states []string) (outcome string, summary string) {
	if len(states) == 0 {
		return "completed", "no child sub-issues to summarize"
	}

	counts := make(map[string]int, len(states))
	allNoOp := true
	for _, s := range states {
		counts[s]++
		if s != "no_op" {
			allNoOp = false
		}
	}

	parts := make([]string, 0, len(counts))
	for _, s := range childTerminalStateOrder {
		if c, ok := counts[s]; ok {
			parts = append(parts, fmt.Sprintf("%s=%d", s, c))
			delete(counts, s)
		}
	}
	// Any state outside the known set still gets counted, just after the known ones.
	for s, c := range counts {
		parts = append(parts, fmt.Sprintf("%s=%d", s, c))
	}

	summary = fmt.Sprintf("%d child sub-issue(s): %s", len(states), strings.Join(parts, ", "))
	if allNoOp {
		return "no_op", summary
	}
	return "completed", summary
}

// evaluateEmptyBranchPRGuard decides what happens when a task's own branch
// carries no commits relative to base, right before `gh pr create` would
// otherwise run (git rev-list --count <base>..<branch> == 0 — see
// GitOperations.CountNewCommits). GH-3779.
//
// Non-decomposed tasks (decomposed=false): unchanged GH-2743 behavior — an
// empty branch means the task genuinely produced nothing, so it's a hard
// failure. childTerminalStates is ignored in this case.
//
// Decomposed (epic) parents (decomposed=true): an empty parent branch is not
// automatically a failure — the real deliverables may have shipped via child
// sub-issue PRs. The parent records as "completed" unless every child also
// no-op'd, in which case nothing shipped anywhere and the parent records as
// "no_op" instead. Either way PR creation is skipped and no failure comment is
// warranted — the caller must NOT push or call gh pr create when this returns.
func evaluateEmptyBranchPRGuard(decomposed bool, childTerminalStates []string, result *ExecutionResult) {
	if !decomposed {
		result.Success = false
		result.Error = "no_changes: branch has no commits relative to base (PR guard)"
		return
	}

	outcome, summary := summarizeChildTerminalStates(childTerminalStates)
	if outcome == "no_op" {
		result.Success = false
		result.Outcome = "no_op"
		// "no new commit produced" matches noOpErrorSignatures (runner.go) so
		// TerminalStatus classifies this row as no_op even if Outcome is ever
		// dropped, and matches noOpErrorMarker (cmd/pilot/handlers.go) so the
		// no-op re-dispatch paths there recognize it instead of posting a
		// generic failure comment.
		result.Error = fmt.Sprintf("no new commit produced — epic branch has no commits relative to base and %s", summary)
		return
	}

	note := fmt.Sprintf("epic branch has no commits relative to base; deliverables shipped via child sub-issue PRs — %s", summary)
	if result.Output == "" {
		result.Output = note
	} else {
		result.Output = result.Output + " — " + note
	}
}

// defaultChildOutcomeReconcilePollInterval / defaultChildOutcomeReconcileTimeout
// bound reconcileChildOutcome's poll loop. GH-3786.
const (
	defaultChildOutcomeReconcilePollInterval = 3 * time.Second
	defaultChildOutcomeReconcileTimeout      = 5 * time.Minute
	// defaultChildOutcomeQueuedAbsoluteCeiling is a GH-4536 (TASK-419)
	// backstop on the queued-phase poll, which by design otherwise has "no
	// ceiling at all" while the child is queued (GH-4413, see the big
	// comment on reconcileChildOutcome below). The self-ownership takeover
	// added alongside this constant is the real fix for the self-deadlock
	// this guards against; this ceiling exists only so an unforeseen variant
	// of the same failure class degrades to a bounded failure instead of
	// reproducing the hang. Sized generously above any legitimate queue-wait
	// this codebase is known to produce (GH-2331's queued-behind-other-work
	// case; the GH-4531 incident's own child sat queued ~7 minutes before
	// the deadlock) so it should never fire for a real wait.
	defaultChildOutcomeQueuedAbsoluteCeiling = 2 * time.Hour
)

// reconcileChildOutcome re-checks a sub-issue's own execution row before
// letting a synchronous exec signal (err or result.Success=false) fail the
// epic. GH-3786 (TASK-382 D3): GH-3760 failed on "sub-issue 3769 failed:
// unknown: exit status 1" while GH-3769's own execution row was still
// "running" — it went on to reach "completed" and ship PR #3778
// independently. The synchronous return from executing a sub-issue is not
// proof the child is actually done: it can race a concurrently-tracked run
// of the same issue (e.g. picked up separately by the normal dispatch
// queue). Only a terminal status on the child's tracked execution row is
// proof.
//
// selfExecID is the UUID of the ledger row ExecuteSubIssuesTracked created
// for THIS run (GH-4141) — it stays "running" for the whole call, so the
// status lookups below must exclude it to find a genuinely separate,
// concurrently-tracked row instead of always observing their own row. When
// this run holds no row of its own (externallyOwned, below), selfExecID is
// "" and excludes nothing.
//
// externallyOwned marks a sub-issue whose Begin call lost the execution
// claim (TASK-407/GH-4349): this run never invoked the backend at all, so
// there is no synchronous err/result to reconcile against — the caller
// passes (nil, nil) and externallyOwned=true to force entry into the poll
// loop below on the success path too, not just the hasFailureSignal
// short-circuit a synchronous exec signal would normally require.
//
// When no failure signal is present and the child is not externally owned,
// or no log store is wired to check against, the original (result, err) pass
// through unchanged. Otherwise this polls findChildExecutionState for taskID
// (scoped to projectPath) until it finds a terminal row or the context is
// cancelled. On terminal success ("completed" / "no_op") it synthesizes a
// passing ExecutionResult from the tracked row so the caller's normal
// success/no-op handling applies; on terminal failure it enriches the
// returned error with the tracked row's real error message instead of the
// uninformative "unknown: exit status 1" backend classification.
//
// GH-4413: childOutcomeReconcileTimeout only bounds time spent with the
// child actually RUNNING, not time spent QUEUED behind a busy project
// worker. Pilot dispatches one task per project at a time (ProjectWorker,
// TASK-393) — a child epic sub-issue landing behind other queued work on a
// busy project can legitimately wait well past 5 minutes before a worker
// ever picks it up, and that queue-wait was previously charged against the
// same 5m ceiling used for detecting a genuinely stuck/silent execution.
// GH-9 (TASK-04) failed exactly this way: child GH-26 was still "queued"
// when the 5m deadline fired, then went on to complete fine standalone
// moments later. The ceiling below is now anchored to the child's own
// started_at (GH-4033's "worker actually began running" stamp, set by
// UpdateExecutionStatus's transition to "running") rather than to when this
// call started polling, so a long queue-wait no longer erodes the budget the
// child gets once it actually starts executing. While the child is still
// "queued" (or no row is visible yet), this keeps polling with no ceiling at
// all — the dispatcher's own recoverStaleQueuedTasks sweep (GH-2331,
// StaleQueuedThreshold) already reaps a queued row whose owning project has
// no live worker (a dead claim) to a terminal status, which surfaces here on
// the next tick via the terminal-row check; a queued row with a live worker
// is, by that same GH-2331 reasoning, just waiting its turn and must not be
// timed out. ctx cancellation remains the only bound while queued — except
// for the self-ownership case immediately below and the absolute backstop
// ceiling further down (both GH-4536/TASK-419).
//
// GH-4536 (TASK-419): a queued child whose project_path matches the project
// this call is ITSELF executing on (per ctx's projectWorkerIdentity, set at
// dispatcher.go's processQueue) is not "just waiting its turn" — under
// TASK-393's one-worker-per-project invariant, this goroutine IS the only
// one that could ever pick it up, so waiting on it is a guaranteed deadlock.
// subTask carries that child's full Task (including ProjectPath) so a
// detected self-deadlock can be taken over inline rather than merely failed.
func (r *Runner) reconcileChildOutcome(ctx context.Context, taskID, projectPath, selfExecID string, result *ExecutionResult, execErr error, externallyOwned bool, subTask *Task) (*ExecutionResult, error) {
	hasFailureSignal := execErr != nil || (result != nil && !result.Success)
	if !hasFailureSignal && !externallyOwned {
		return result, execErr
	}
	if r.logStore == nil {
		return result, execErr
	}

	if !externallyOwned {
		// First lookup outside the poll loop: if the child has no OTHER tracked
		// execution row (the common case for a genuine, non-racing failure),
		// there is nothing to wait for. Only enter the bounded poll when a
		// separate row actually exists and is still in flight, so a plain
		// single-run failure fails immediately instead of paying the full poll
		// timeout on every epic error.
		//
		// externallyOwned children skip this optimization: the winning claim
		// holder claims execution_claims before it writes its own executions
		// row (ExecutionLifecycle.Begin), so an immediate sql.ErrNoRows here
		// means "not visible yet," not "no one owns this" — always enter the
		// bounded poll loop below instead, which already tolerates ErrNoRows
		// on every tick.
		row, err := r.findTerminalChildExecution(taskID, projectPath, selfExecID)
		if err != nil {
			if !errors.Is(err, sql.ErrNoRows) {
				r.log.Warn("reconcileChildOutcome: execution status lookup failed",
					"task_id", taskID, "project_path", projectPath, "error", err)
			}
			return result, execErr
		}
		if row != nil {
			return r.resolveChildTerminalOutcome(row, result, execErr)
		}
	}

	pollInterval := r.childOutcomeReconcilePollInterval
	if pollInterval <= 0 {
		pollInterval = defaultChildOutcomeReconcilePollInterval
	}
	timeout := r.childOutcomeReconcileTimeout
	if timeout <= 0 {
		timeout = defaultChildOutcomeReconcileTimeout
	}
	// GH-4536 (TASK-419): absolute backstop for the queued phase, which is
	// otherwise unbounded by design (see the GH-4413 comment above). Anchored
	// to when this poll loop started, not to any per-tick state, so it can't
	// be reset by a state regression the way runningDeadline deliberately is.
	queuedCeiling := r.childOutcomeQueuedAbsoluteCeiling
	if queuedCeiling <= 0 {
		queuedCeiling = defaultChildOutcomeQueuedAbsoluteCeiling
	}
	pollStart := time.Now()

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	// runningDeadline is set lazily, only once the child is actually
	// observed "running" — until then it stays zero and no timeout applies
	// (GH-4413: queue-wait must not erode the running budget). It anchors to
	// the row's own started_at when available so a slow first poll after the
	// child started doesn't donate free extra time, and falls back to "now"
	// for rows written directly as "running" with no started_at stamp (e.g.
	// the epic loop's own inline sub-issue rows, GH-4141).
	var runningDeadline time.Time

	for {
		select {
		case <-ctx.Done():
			// externallyOwned started with (nil, nil) — passing that through
			// unresolved would leave the caller dereferencing a nil *result
			// (e.g. "!result.Success"). Report the wait itself as the failure
			// instead of fabricating a false success.
			if externallyOwned {
				return &ExecutionResult{TaskID: taskID}, fmt.Errorf("reconcileChildOutcome: context cancelled waiting for externally-owned child execution: %w", ctx.Err())
			}
			return result, execErr
		case <-ticker.C:
		}

		terminal, running, startedAt, err := r.findChildExecutionState(taskID, projectPath, selfExecID)
		if err == nil && terminal != nil {
			return r.resolveChildTerminalOutcome(terminal, result, execErr)
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			r.log.Warn("reconcileChildOutcome: execution status lookup failed",
				"task_id", taskID, "project_path", projectPath, "error", err)
		}

		if !running {
			// GH-4536 (TASK-419): a queued (or not-yet-visible) child that
			// this call is externally owned for, and whose project this call
			// is ITSELF executing on, is not "just waiting its turn" — it is
			// unrunnable by anyone else (TASK-393's one-worker-per-project
			// invariant), so this is a guaranteed structural deadlock, not a
			// legitimate queue-wait. Detected explicitly via ctx identity,
			// never inferred from how long we've been polling. Take over
			// (preferred) or fail distinctly — never keep polling.
			if externallyOwned {
				if workerProject, hasIdentity := projectWorkerIdentity(ctx); hasIdentity && workerProject == projectPath {
					return r.reconcileSelfOwnedTakeover(ctx, taskID, projectPath, subTask)
				}
			}
			// Still queued (or no row visible yet), and not self-owned: no
			// per-tick ceiling applies. A queued row behind a live worker on
			// a DIFFERENT project is legitimately waiting its turn (GH-2331);
			// a queued row with a dead claim gets reaped to a terminal status
			// by recoverStaleQueuedTasks and will be caught by the terminal
			// check above on a later tick. Reset any previously-observed
			// running deadline in case the child regressed to queued (a
			// fresh re-pick row sorting first). The absolute backstop below
			// still bounds the total wait regardless.
			if time.Since(pollStart) > queuedCeiling {
				r.log.Warn("reconcileChildOutcome: gave up waiting for a queued child past the absolute backstop ceiling",
					"task_id", taskID, "project_path", projectPath, "queued_ceiling", queuedCeiling)
				if externallyOwned {
					return &ExecutionResult{TaskID: taskID}, fmt.Errorf("reconcileChildOutcome: queued child %s exceeded absolute backstop ceiling (%s) without reaching a terminal state (GH-4536/TASK-419)", taskID, queuedCeiling)
				}
				return result, execErr
			}
			runningDeadline = time.Time{}
			continue
		}
		if runningDeadline.IsZero() {
			if startedAt != nil {
				runningDeadline = startedAt.Add(timeout)
			} else {
				runningDeadline = time.Now().Add(timeout)
			}
		}
		if time.Now().After(runningDeadline) {
			r.log.Warn("reconcileChildOutcome: gave up waiting for terminal child execution state",
				"task_id", taskID, "project_path", projectPath, "timeout", timeout)
			if externallyOwned {
				return &ExecutionResult{TaskID: taskID}, fmt.Errorf("reconcileChildOutcome: timed out waiting for externally-owned child execution to reach a terminal state")
			}
			return result, execErr
		}
	}
}

// reconcileSelfOwnedTakeover breaks the GH-4536 (TASK-419) self-deadlock:
// ctx carries proof that this call is running on subTask.ProjectPath's own
// ProjectWorker (TASK-393's sole per-project serialization point), and the
// child is still queued — under the one-worker-per-project model that queued
// child can never be picked up by any other goroutine. Waiting on it, as the
// externally-owned poll loop otherwise would, is a guaranteed hang, not a
// legitimate queue-wait (the GH-2331 assumption reconcileChildOutcome
// otherwise relies on).
//
// Prefers takeover: force-stall the dead-end claim and re-claim it through
// the shared beginWithGenerationRetry/repick_backoff path
// (reclaimSelfOwnedQueuedChildFn, wired by NewDispatcher — see the warning at
// this file's sub-issue Begin() call site about not re-implementing a second,
// driftable claim-retry path), then execute the child inline: this IS the
// worker that would have run it anyway. Falls back to a distinct, greppable
// failure — never a hang, never a silent success — when no reclaim mechanism
// is wired (e.g. a test exercising this path directly, without a real
// Dispatcher) or the reclaim itself is rejected (hard cap already tripped,
// still inside the backoff window, or a genuine race lost to another
// channel).
func (r *Runner) reconcileSelfOwnedTakeover(ctx context.Context, taskID, projectPath string, subTask *Task) (*ExecutionResult, error) {
	if r.reclaimSelfOwnedQueuedChildFn == nil {
		return &ExecutionResult{TaskID: taskID}, fmt.Errorf("reconcileChildOutcome: self-owned-queued-child deadlock detected for task=%s project=%s (GH-4536/TASK-419) and no reclaim mechanism is wired — refusing to wait forever", taskID, projectPath)
	}

	newExecID, ok, err := r.reclaimSelfOwnedQueuedChildFn(subTask)
	if err != nil {
		return &ExecutionResult{TaskID: taskID}, fmt.Errorf("reconcileChildOutcome: self-owned-queued-child takeover failed for task=%s project=%s (GH-4536/TASK-419): %w", taskID, projectPath, err)
	}
	if !ok {
		return &ExecutionResult{TaskID: taskID}, fmt.Errorf("reconcileChildOutcome: self-owned-queued-child takeover rejected for task=%s project=%s (GH-4536/TASK-419): reclaim declined (hard cap, backoff window, or lost a race) — failing instead of hanging", taskID, projectPath)
	}

	r.log.Info("reconcileChildOutcome: took over self-owned queued child after claim-loss deadlock detection",
		"task_id", taskID, "project_path", projectPath, "execution_id", newExecID)

	// GH-6014: keep title/project on the Monitor card for the inline takeover run.
	if r.monitor != nil {
		r.monitor.EnsureSubtask(taskID, subTask.Title, "", "")
		r.monitor.SetProjectInfo(taskID, subTask.ProjectPath, filepath.Base(subTask.ProjectPath))
	}

	var execResult *ExecutionResult
	var execErr error
	if r.executeFunc != nil {
		execResult, execErr = r.executeFunc(ctx, subTask)
	} else {
		execResult, execErr = r.executeWithOptions(ctx, subTask, true)
	}

	return r.reconcileChildOutcome(ctx, taskID, projectPath, newExecID, execResult, execErr, false, subTask)
}

// findTerminalChildExecution scans every execution row tracked for taskID
// (scoped to projectPath), excluding selfExecID, and returns the most recent
// one whose status is terminal per isTerminalExecutionStatus — the same
// definition dispatcher.go's WaitForExecution and GH-4372 retry decider
// consult, so this wait can't grow a third, driftable copy of "what counts
// as done" (mem-154 pitfall class; prior instances: #4350, #4373).
//
// This is deliberately NOT "the latest row's status": GH-4381 observed a
// child whose real, older row had already reached the terminal "no_op"
// outcome while a newer "queued" duplicate row existed alongside it — a
// latest-row-only lookup (ORDER BY created_at DESC LIMIT 1) returns the
// duplicate's non-terminal status and hides the terminal one forever,
// timing out the parent epic. Scanning every row for a terminal one avoids
// that ordering trap the same way Store.HasTerminalCompletion does for
// admission gates (GH-4347).
//
// Returns (nil, nil) when rows exist for the task but none is terminal yet
// (still worth polling), and (nil, sql.ErrNoRows) when no other row exists
// at all (nothing to wait for).
//
// GH-4619: rows are filtered through filterOutTakeoverBookkeepingStalls
// before the scan below, so a GH-4536 takeover's force-stalled dead-end
// claim (reclaimSelfOwnedQueuedChild, dispatcher.go) is invisible here — it
// is administrative bookkeeping to release a claim generation, not a
// genuine outcome, and must never be surfaced as the child's terminal
// status regardless of whether the takeover's own replacement execution row
// is visible in this particular query (it is excluded via selfExecID when
// this call is itself reconciling that replacement's own synchronous
// result). A row that is NOT the exact takeover marker — including any
// other "stalled" row — is unaffected, preserving GH-4381 semantics
// (an older genuine terminal row still wins over a newer non-running
// duplicate).
func (r *Runner) findTerminalChildExecution(taskID, projectPath, selfExecID string) (*memory.Execution, error) {
	rows, err := r.logStore.ListExecutionsByTaskIDExcluding(taskID, projectPath, selfExecID)
	if err != nil {
		return nil, err
	}
	rows = filterOutTakeoverBookkeepingStalls(rows)
	if len(rows) == 0 {
		return nil, sql.ErrNoRows
	}
	for _, row := range rows {
		if isTerminalExecutionStatus(row.Status) {
			return row, nil
		}
	}
	return nil, nil
}

// isSelfOwnedTakeoverBookkeepingStall reports whether row is a "stalled" row
// written purely as GH-4536/TASK-419 takeover bookkeeping
// (reclaimSelfOwnedQueuedChild, dispatcher.go force-stalling a dead-end
// queued claim to release its generation) rather than a genuine execution
// outcome. Recognized by matching row.Error against the exact reason text
// reclaimSelfOwnedQueuedChild stamps — the same exact-reason-match idiom
// escalateStalledTask already uses (dispatcher.go, GH-4502) to distinguish
// an administrative marker from a real status transition, since Status
// alone ("stalled") can't tell the two apart.
func isSelfOwnedTakeoverBookkeepingStall(row *memory.Execution) bool {
	return row != nil && row.Status == string(ExecStatusStalled) && row.Error == selfOwnedTakeoverForceStallReason
}

// filterOutTakeoverBookkeepingStalls drops every row
// isSelfOwnedTakeoverBookkeepingStall flags, preserving the input's
// created_at DESC order. GH-4619: findTerminalChildExecution and
// findChildExecutionState must treat a takeover's force-stalled original
// claim as if it were never written — not merely "not terminal yet", which
// would still let it block reconcileChildOutcome from falling back to a
// synchronous result it already has (sql.ErrNoRows) when the takeover's own
// replacement row is the caller's excluded selfExecID and no other row
// exists to consult.
func filterOutTakeoverBookkeepingStalls(rows []*memory.Execution) []*memory.Execution {
	filtered := rows[:0]
	for _, row := range rows {
		if !isSelfOwnedTakeoverBookkeepingStall(row) {
			filtered = append(filtered, row)
		}
	}
	return filtered
}

// findChildExecutionState is findTerminalChildExecution's sibling for the
// reconcileChildOutcome poll loop (GH-4413): alongside the terminal-row scan
// it also reports whether the child is actually executing, so the loop can
// tell "hasn't started" (queued behind a busy ProjectWorker, TASK-393) apart
// from "stuck" (running but silent past the timeout) instead of charging
// queue-wait against the same ceiling meant for a stalled execution.
//
// running is derived from the newest non-terminal row (rows are ordered
// created_at DESC by ListExecutionsByTaskIDExcluding) rather than any
// non-terminal row, mirroring GH-4381's ordering trap avoidance for the
// terminal case: a fresh re-pick can leave an older "running" row behind a
// newer "queued" duplicate, and the newest row is the one actually governing
// the child's current state. startedAt is that row's started_at column
// (GH-4033: stamped by UpdateExecutionStatus's transition to "running"),
// nil when unset — callers fall back to treating "now" as the observed
// start in that case.
//
// Return shape mirrors findTerminalChildExecution: (nil, false, nil,
// sql.ErrNoRows) when no other row exists at all (nothing to wait for);
// (nil, false, nil, nil) when rows exist but the newest is still "queued";
// (nil, true, startedAt, nil) when the newest is "running".
//
// GH-4619: rows are filtered through filterOutTakeoverBookkeepingStalls
// before classification, same as findTerminalChildExecution — a queued
// child force-stalled purely to release its claim generation for a
// GH-4536 takeover (reclaimSelfOwnedQueuedChild, dispatcher.go) is an
// administrative marker, not a genuine child state, and must not be
// reported as "still queued" (or, if scanned before a still-running
// takeover row, be allowed to hide that the takeover is in fact
// actively running).
func (r *Runner) findChildExecutionState(taskID, projectPath, selfExecID string) (terminal *memory.Execution, running bool, startedAt *time.Time, err error) {
	rows, err := r.logStore.ListExecutionsByTaskIDExcluding(taskID, projectPath, selfExecID)
	if err != nil {
		return nil, false, nil, err
	}
	rows = filterOutTakeoverBookkeepingStalls(rows)
	if len(rows) == 0 {
		return nil, false, nil, sql.ErrNoRows
	}
	for _, row := range rows {
		if isTerminalExecutionStatus(row.Status) {
			return row, false, nil, nil
		}
	}
	if newest := rows[0]; newest.Status == string(ExecStatusRunning) {
		return nil, true, newest.StartedAt, nil
	}
	return nil, false, nil, nil
}

// resolveChildTerminalOutcome turns a terminal execution row into the
// (result, error) pair reconcileChildOutcome should return.
// "completed" / "no_op" become a synthetic success/no-op ExecutionResult so
// the normal caller-side handling (PR registration, merge wait, no-op
// continue) applies unchanged; any other terminal status is a genuine
// failure, reported with the tracked row's real Error message when the
// original signal lacked one.
//
// GH-4185: the synchronous call this reconciles against already ran
// executeWithOptions for taskID, which calls monitor.Start(taskID) (GH-3786
// race) — so the dashboard Monitor entry is left in StatusRunning regardless
// of which branch below fires. A normal (non-raced) completion retires that
// entry via monitor.Complete/monitor.Fail once handleIssueGeneric's own
// exec/result decision is known (cmd/pilot/handler_common.go step 7); since
// this reconciled path returns its own decision straight to the epic loop
// without ever going through that handler, it must retire the same Monitor
// entry itself or the card is stuck showing "● running 100%" forever even
// though the child is done. Mirrors handler_common.go's branch: nil error →
// Complete, non-nil error → Fail.
func (r *Runner) resolveChildTerminalOutcome(row *memory.Execution, result *ExecutionResult, execErr error) (*ExecutionResult, error) {
	taskID := row.TaskID
	status := row.Status

	switch status {
	case "completed":
		synth := &ExecutionResult{TaskID: taskID, Success: true, PRUrl: row.PRUrl, CommitSHA: row.CommitSHA}
		r.log.Info("reconcileChildOutcome: child execution row reached terminal success after a synchronous failure signal; treating as succeeded",
			"task_id", taskID, "status", status)
		if r.monitor != nil {
			r.monitor.Complete(taskID, synth.PRUrl)
		}
		return synth, nil
	case "no_op":
		synth := &ExecutionResult{TaskID: taskID, Success: false, Outcome: "no_op"}
		if row.Error != "" {
			synth.Error = row.Error
		}
		r.log.Info("reconcileChildOutcome: child execution row reached terminal no_op after a synchronous failure signal; treating as no-op",
			"task_id", taskID, "status", status)
		if r.monitor != nil {
			r.monitor.Complete(taskID, "")
		}
		return synth, nil
	default:
		msg := ""
		if strings.TrimSpace(row.Error) != "" {
			msg = row.Error
		} else if execErr != nil {
			msg = execErr.Error()
		} else if result != nil {
			msg = result.Error
		}
		if msg == "" {
			msg = fmt.Sprintf("child execution ended with status %q", status)
		}
		if result == nil {
			result = &ExecutionResult{TaskID: taskID}
		}
		result.Success = false
		result.Error = msg
		if r.monitor != nil {
			r.monitor.Fail(taskID, msg)
		}
		return result, fmt.Errorf("child execution status=%s: %s", status, msg)
	}
}

// ExecuteSubIssues executes created sub-issues sequentially and tracks progress on the parent.
// Each sub-issue is executed as a separate task, and the parent issue is updated with progress.
// Returns an error if any sub-issue fails; completed sub-issues remain done.
// executionPath may differ from task.ProjectPath when using worktree isolation (GH-968).
// GH-2177: repoPath is the real repository path (not a worktree). Sub-issues need this
// as their ProjectPath so they can create their own branches from the real repo.
// executionPath is still used for gh CLI commands (issue comments) that need worktree context.
func (r *Runner) ExecuteSubIssues(ctx context.Context, parent *Task, issues []CreatedIssue, executionPath string, repoPath string) error {
	_, _, err := r.executeSubIssuesTracked(ctx, parent, issues, executionPath, repoPath)
	return err
}

// formatDecomposedChildrenSummary builds the honest, evidence-sourced summary of
// what decomposition actually produced — "decomposed into N children: #a, #b, #c"
// — from the real CreatedIssue list rather than a generic "no changes were made"
// or "N sub-issues executed" placeholder. GH-3938. Used both for the parent-issue
// progress comment and the execution_events StageDecomposed detail.
func formatDecomposedChildrenSummary(issues []CreatedIssue) string {
	refs := make([]string, 0, len(issues))
	for _, iss := range issues {
		if iss.Number > 0 {
			refs = append(refs, fmt.Sprintf("#%d", iss.Number))
		} else if iss.Identifier != "" {
			refs = append(refs, iss.Identifier)
		}
	}
	return fmt.Sprintf("decomposed into %d children: %s", len(issues), strings.Join(refs, ", "))
}

// finalizeSubIssueExecution marks a sub-issue's ledger row (created just
// before backend invocation, GH-4141) terminal and persists its token/cost
// metrics via the GH-4243 ExecutionLifecycle chokepoint, so a sub-issue's row
// is indistinguishable from a direct-dispatch row to GetDailyMetrics and
// HasCompletedExecution. status is caller-decided rather than re-derived from
// result — the work-loss guard in executeSubIssuesTracked forces "failed" for
// a sub-issue that reports Success with commits but no PR, which Finish's
// default classifier would otherwise call "completed". WARN-and-continue on
// store failures (mem-026) — a ledger write must never abort a sub-issue run.
func (r *Runner) finalizeSubIssueExecution(execID, status string, result *ExecutionResult, startedAt time.Time) {
	if r.logStore == nil || execID == "" {
		return
	}
	// TASK-441 L5 (GH-4716): propagate the runner's alert processor so the
	// finish-tripwire sweep this Finish triggers (via Persist) can relay its
	// dead-man attempt/success/failure signals — see NewProjectWorker's
	// identical wiring comment (dispatcher.go) for why this is safe to set
	// once per construction rather than per call.
	lifecycle := NewExecutionLifecycle(r.logStore)
	lifecycle.SetAlertProcessor(r.AlertProcessor())
	if _, err := lifecycle.Finish(execID, result, nil, time.Since(startedAt), Status(status)); err != nil {
		r.log.Warn("Failed to persist sub-issue execution outcome", "execution_id", execID, "status", status, "error", err)
	}
}

// createdIssueTaskID converts a CreatedIssue into its dispatch task-ID form —
// "GH-N" for GitHub issues (Number > 0) or the raw Identifier for non-GitHub
// adapters (Number == 0, GH-1471) — mirroring the exact issueRef/taskID
// derivation executeSubIssuesTracked uses a few lines into its loop below.
// GH-4561: the decompose-abort sweep (runner.go) must resolve child task IDs
// straight from CreateSubIssues' returned []CreatedIssue — that abort can
// fire before executeSubIssuesTracked ever runs, so no StageDecomposed
// execution_events entry exists yet for GetDecomposedChildTaskIDs to parse.
// Returns "" for a malformed CreatedIssue (neither a positive Number nor a
// non-empty Identifier); callers must skip empty results.
func createdIssueTaskID(issue CreatedIssue) string {
	if issue.Number > 0 {
		return fmt.Sprintf("GH-%d", issue.Number)
	}
	return issue.Identifier
}

// createdIssueTaskIDs maps createdIssueTaskID over issues, dropping any entry
// that resolves to "" (a malformed CreatedIssue with neither a Number nor an
// Identifier). GH-4561: used by the decompose-abort sweep to turn a partial
// CreateSubIssues batch straight into the child task IDs sweepStalledEpicChildren
// expects.
func createdIssueTaskIDs(issues []CreatedIssue) []string {
	ids := make([]string, 0, len(issues))
	for _, iss := range issues {
		if id := createdIssueTaskID(iss); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

// sweepStalledEpicChildren finalizes every non-terminal execution among
// childTaskIDs on parent epic abort, via the ExecutionLifecycle chokepoint
// (GH-4561, refined by GH-4564). Each child sub-issue is dispatched as its
// own independently-claimed GitHub issue (GH-1471) and may already be
// running/queued on another dispatch channel — the poller, a different
// ProjectWorker — at the moment the parent epic aborts terminally: epic PR
// creation failing, the epic's title being rejected, or CreateSubIssues
// itself aborting mid-decomposition with a partial batch already created
// (see createdIssueTaskID's doc comment).
//
// Left unswept, that child's execution row sits "running"/"queued" forever —
// the parent that would have reconciled or retried it is already done, so
// nothing else ever transitions the row, and (per
// Dispatcher.nextRetryGeneration) a live-looking claim blocks any fresh
// re-pick of the child task indefinitely.
//
// GH-4564: a blanket "stalled" is wrong for a child that already shipped —
// the reproducing incident (epic GH-431, 2026-07-26) had all three orphaned
// children reach pr_created and merge to main; only their own Finish was
// skipped because it was coupled to the parent's finalize. Stamping those as
// stalled would mislabel merged work as failed on the dashboard/history and
// pollute outcome metrics — the exact mislabel class this sweep exists to
// fix. So before classifying a child as ExecStatusStalled, this checks
// whether the child's execution_events ladder already reached StagePRCreated
// (the poller/other dispatch channel records that event on the same
// execution row as it drives the child to its own PR). If so, the child is
// finished as ExecStatusCompleted instead, carrying a note that
// finalization came from this parent-abort sweep rather than the child's own
// terminal path. A child that never reached pr_created keeps the original
// stall behavior, carrying the parent's failure text.
//
// Reuses ExecutionLifecycle.Classify/Persist (TASK-404/FK-787: no raw status
// UPDATEs) with result=nil so Persist's metrics write is skipped entirely — a
// child that already burned real tokens/cost before going silent must keep
// that data, not have it zeroed by a synthetic all-empty ExecutionResult. The
// stall reason is threaded through as execErr (rather than result.Error) so
// Classify's nil-result path still lands override=ExecStatusStalled with
// outcome.Error set to the parent-failure text; the completed path passes a
// nil execErr with override=ExecStatusCompleted so Classify's error branch is
// skipped and outcome.Error stays empty. Classify/Persist are called
// directly instead of the Finish shortcut so the execution_events row can be
// recorded between them, per Persist's own doc comment (GH-4259): recording
// the event AFTER Persist would let a poller observe the terminal status via
// GetExecution and read the (still-missing) event ledger before this write
// lands.
//
// Both "stalled" and "completed" are terminal statuses (dispatcher.go's
// terminalExecutionStatuses), so either transition IS the claim release: the
// next scheduling pass sees a terminal-but-not-done claimed execution and
// (per nextRetryGeneration) grants a fresh generation — no separate
// claim-release call is needed.
func (r *Runner) sweepStalledEpicChildren(parentID, projectPath string, childTaskIDs []string, parentFailureReason string) {
	if r.logStore == nil || len(childTaskIDs) == 0 {
		return
	}
	lifecycle := NewExecutionLifecycle(r.logStore)
	lifecycle.SetAlertProcessor(r.AlertProcessor()) // TASK-441 L5 (GH-4716): see finalizeSubIssueExecution's identical comment
	reason := fmt.Sprintf("parent epic %s aborted: %s", parentID, parentFailureReason)
	for _, childID := range childTaskIDs {
		if childID == "" {
			continue
		}
		exec, err := r.logStore.GetLatestExecutionByTaskID(childID, projectPath)
		if err != nil || exec == nil {
			continue
		}
		if isTerminalExecutionStatus(exec.Status) {
			continue
		}

		shippedPR, prCheckErr := r.logStore.HasExecutionEventStage(exec.ID, memory.StagePRCreated)
		if prCheckErr != nil {
			r.log.Warn("sweepStalledEpicChildren: failed to check child pr_created ladder, defaulting to stall",
				slog.String("parent_id", parentID),
				slog.String("child_id", childID),
				slog.String("execution_id", exec.ID),
				slog.Any("error", prCheckErr),
			)
		}

		if shippedPR {
			note := fmt.Sprintf("child reached pr_created before parent epic %s aborted (%s) — finalized as completed via parent-abort sweep", parentID, parentFailureReason)
			outcome := lifecycle.Classify(nil, nil, ExecStatusCompleted)
			r.recordExecutionEvent(exec.ID, memory.StageCompleted, note)
			if persistErr := lifecycle.Persist(exec.ID, outcome, nil, 0); persistErr != nil {
				r.log.Warn("sweepStalledEpicChildren: failed to complete shipped child execution",
					slog.String("parent_id", parentID),
					slog.String("child_id", childID),
					slog.String("execution_id", exec.ID),
					slog.Any("error", persistErr),
				)
				continue
			}
			r.log.Info("sweepStalledEpicChildren: finalized shipped child execution as completed after parent epic abort",
				slog.String("parent_id", parentID),
				slog.String("child_id", childID),
				slog.String("execution_id", exec.ID),
				slog.String("prior_status", exec.Status),
			)
			continue
		}

		outcome := lifecycle.Classify(nil, errors.New(reason), ExecStatusStalled)
		r.recordExecutionEvent(exec.ID, memory.StageStalled, reason)
		if persistErr := lifecycle.Persist(exec.ID, outcome, nil, 0); persistErr != nil {
			r.log.Warn("sweepStalledEpicChildren: failed to stall orphaned child execution",
				slog.String("parent_id", parentID),
				slog.String("child_id", childID),
				slog.String("execution_id", exec.ID),
				slog.Any("error", persistErr),
			)
			continue
		}
		r.log.Warn("sweepStalledEpicChildren: stalled orphaned child execution after parent epic abort",
			slog.String("parent_id", parentID),
			slog.String("child_id", childID),
			slog.String("execution_id", exec.ID),
			slog.String("prior_status", exec.Status),
		)
	}
}

// sweepEpicChildrenOnAbort is sweepStalledEpicChildren for callers that only
// hold the parent Task, not its already-resolved child task IDs (GH-4561):
// finalizeEpicBranchPR's push/title-rejection/PR-creation failure paths run
// AFTER executeSubIssuesTracked has already recorded the StageDecomposed
// execution_events entry (executeSubIssuesTracked, ~L2600), so the children
// can be recovered from the store via GetDecomposedChildTaskIDs instead of
// threading them through every intermediate call site. A lookup miss (no
// decomposed event, or a store error) is silent — there is nothing to sweep.
func (r *Runner) sweepEpicChildrenOnAbort(task *Task, failureReason string) {
	if r.logStore == nil || task == nil {
		return
	}
	childIDs, found, err := r.logStore.GetDecomposedChildTaskIDs(task.ID, task.ProjectPath)
	if err != nil || !found || len(childIDs) == 0 {
		return
	}
	r.sweepStalledEpicChildren(task.ID, task.ProjectPath, childIDs, failureReason)
}

// executeSubIssuesTracked is ExecuteSubIssues plus each child's terminal state
// (TerminalStatus of its ExecutionResult, e.g. "completed" / "no_op") and the
// aggregated token/cost/file metrics rolled up from every child that actually
// ran. GH-3779: childStates lets the decomposed-parent PR-finalize guard
// (evaluateEmptyBranchPRGuard) tell a genuine no-op epic (every child no-op'd —
// nothing shipped anywhere) from one whose deliverables shipped entirely via
// child sub-issue PRs. GH-3938: the aggregated metrics let the epic-parent's
// own executions row report the real tokens/files its children burned —
// previously only childStates (pass/fail strings) were tracked here, so a
// 37-minute epic run persisted as tokens_output=0.
//
// A child that no-ops (isNoOpResult) is non-fatal here and the loop continues —
// mirrors the TASK-320 B2 tolerance already applied to the in-process decomposer
// (runner_decompose.go isNoOpResult). Any other child failure still aborts the
// whole epic, unchanged from ExecuteSubIssues' prior behavior.
func (r *Runner) executeSubIssuesTracked(ctx context.Context, parent *Task, issues []CreatedIssue, executionPath string, repoPath string) ([]string, *ExecutionResult, error) {
	metrics := &ExecutionResult{}
	if len(issues) == 0 {
		return nil, metrics, fmt.Errorf("no sub-issues to execute")
	}

	var childStates []string

	total := len(issues)
	// GH-4234: sibling set for scoping the dependency detector's explicit-ref
	// check — an explicit "Depends on: #N" only counts when N is one of this
	// epic's own children.
	siblingNumbers := siblingIssueNumbers(issues)
	// Use executionPath for gh CLI commands (respects worktree isolation)
	projectPath := executionPath
	if projectPath == "" && parent != nil {
		projectPath = parent.ProjectPath
	}

	// GH-2177: Use repoPath for sub-task ProjectPath so each sub-issue branches
	// from the real repo, not the parent's worktree. Fall back to projectPath
	// for backwards compatibility (non-worktree mode).
	subTaskRepoPath := repoPath
	if subTaskRepoPath == "" {
		subTaskRepoPath = projectPath
	}

	// GH-4405: gh CLI's positional issue argument requires the bare number
	// ("95"); parent.ID is the human-readable prefixed form ("GH-95") used
	// for logging/log-joins throughout this function and fails every
	// UpdateIssueProgress/CloseIssueWithComment call below with "invalid
	// issue format" if passed directly.
	parentRef := parent.GHIssueRef()

	r.log.Info("Starting sequential sub-issue execution",
		"parent_id", parent.ID,
		"total_issues", total,
	)

	// Update parent with an honest, evidence-sourced decomposition summary
	// (GH-3938) instead of a generic "starting" message — the actual child
	// issue numbers are already known at this point.
	startMsg := fmt.Sprintf("🚀 %s — starting sequential execution", formatDecomposedChildrenSummary(issues))
	if err := r.UpdateIssueProgress(ctx, projectPath, parentRef, startMsg); err != nil {
		r.log.Warn("Failed to update parent progress", "error", err)
		// Non-fatal, continue execution
	}
	r.recordExecutionEvent(parent.LogExecutionID(), memory.StageDecomposed, formatDecomposedChildrenSummary(issues))

	for i, issue := range issues {
		// Check context cancellation
		select {
		case <-ctx.Done():
			return childStates, metrics, fmt.Errorf("execution cancelled: %w", ctx.Err())
		default:
		}

		// GH-1471: Determine issue reference and task ID format
		// For GitHub issues (Number > 0): use "GH-N" format for backwards compatibility
		// For non-GitHub adapters (Number == 0): use Identifier directly (e.g., "APP-123")
		var issueRef string
		var taskID string
		if issue.Number > 0 {
			// GitHub issue: use "GH-N" format
			taskID = fmt.Sprintf("GH-%d", issue.Number)
			issueRef = strconv.Itoa(issue.Number)
		} else if issue.Identifier != "" {
			// Non-GitHub adapter: use Identifier directly
			taskID = issue.Identifier
			issueRef = issue.Identifier
		} else {
			// Fallback (shouldn't happen)
			taskID = "unknown"
			issueRef = "unknown"
		}

		// Refuse to dispatch a child with no task description — a recovered child
		// whose Subtask was never rehydrated would produce an empty-prompt run.
		if strings.TrimSpace(issue.Subtask.Description) == "" {
			r.log.Error("sub-issue has no task description — skipping to avoid empty-prompt run",
				"parent_id", parent.ID,
				"sub_issue", issueRef,
			)
			skipNote := "recovered child has no task description — manual dispatch needed"
			_ = r.UpdateIssueProgress(ctx, projectPath, issueRef, skipNote)
			_ = r.UpdateIssueProgress(ctx, projectPath, parentRef,
				fmt.Sprintf("⚠️ Skipped sub-issue #%s: no task description (manual dispatch needed)", issueRef))
			childStates = append(childStates, "skipped")
			continue
		}

		// Update parent with current progress
		progressMsg := fmt.Sprintf("⏳ Progress: %d/%d - Starting: **%s** (%s)",
			i, total, issue.Subtask.Title, issueRef)
		if err := r.UpdateIssueProgress(ctx, projectPath, parentRef, progressMsg); err != nil {
			r.log.Warn("Failed to update parent progress", "error", err)
		}

		// GH-4033: refresh the parent's own stuck-monitor entry as each child
		// starts. UpdateIssueProgress above only posts a GitHub comment — it
		// never reaches the alerts engine — so without this the parent's
		// taskLastProgress[parent.ID] entry is last touched once, right before
		// this loop starts (the "Executing" progress report above), and then
		// frozen for the entire sequential sub-issue run. A long-running epic
		// (several children, each a real Claude Code call) then has its
		// stuck_for measured from that single pre-loop timestamp instead of
		// from the most recent child's actual execution start, and the
		// orphan-eviction sweep (4x the stuck threshold) can evict a parent
		// whose child is still legitimately executing.
		r.reportProgress(parent.ID, "Executing", 50+(40*i/total), progressMsg)

		// Create task from sub-issue
		// GH-2177: Use real repo path so sub-issues can create branches from main,
		// not from inside the parent's worktree (which locks the branch).
		subTask := &Task{
			ID:          taskID,
			Title:       issue.Subtask.Title,
			Description: issue.Subtask.Description,
			ProjectPath: subTaskRepoPath,
			Branch:      fmt.Sprintf("pilot/%s", taskID),
			CreatePR:    true,
			// GH-4240: inherit the canary marker from the epic parent so a
			// sub-issue of a synthetic sandbox run doesn't leak into metrics.
			IsCanary: parent.IsCanary,
			// GH-5699: inherit the parent's base branch (projects[].default_branch
			// / branch_from) so sub-issues branch from and target the integration
			// branch instead of the runner's GetDefaultBranch fallback. Same rule
			// as decomposed subtasks (decompose.go, BaseBranch: parent.BaseBranch).
			BaseBranch: parent.BaseBranch,
		}

		// GH-4944: revalidate the child issue's live GitHub state immediately
		// before dispatch — this is the gap checkIssueSupersededBeforePR
		// (runner.go, the PR-creation backstop below) can't cover: closing a
		// queued epic child is a legitimate operator verb (removing a
		// mis-decomposed fragment), but until now the loop dispatched the
		// CLOSED child anyway. The executor ran to completion and only
		// aborted at PR-creation time — and that single abort failed the
		// WHOLE epic run, triggering a parent retry and full nondeterministic
		// re-decomposition (live specimen: #4929 run 1 / child #4932,
		// 2026-08-18; pitfall memory
		// pilot-issue-missing-no-decompose-fragments-single-fix). Mirrors
		// dispatcher.go's pickup-time guard, which this in-process sub-issue
		// loop never passes through. Fails open on any lookup error —
		// pipeline availability outranks the guard, same contract as every
		// other fetchIssueState call site.
		if state, ghErr := fetchIssueState(ctx, r, subTask, subTaskRepoPath); ghErr != nil {
			r.log.Warn("Failed to revalidate child issue state before dispatch; proceeding (fail-open)",
				"parent_id", parent.ID,
				"sub_issue", issueRef,
				"error", ghErr,
			)
		} else if state.Closed {
			detail := fmt.Sprintf("issue closed before dispatch (superseded_label=%t, labels=%v)", state.HasLabel(labelPilotSuperseded), state.Labels)
			r.log.Info("Child issue closed before dispatch; superseding without execution",
				"parent_id", parent.ID,
				"sub_issue", issueRef,
				"labels", state.Labels,
			)
			skipMsg := fmt.Sprintf("⏭️ Skipped %d/%d: closed externally: %s (%s)",
				i+1, total, issue.Subtask.Title, issueRef)
			_ = r.UpdateIssueProgress(ctx, projectPath, parentRef, skipMsg)
			r.recordExecutionEvent(parent.LogExecutionID(), memory.StageSuperseded, detail)
			childStates = append(childStates, "superseded")
			continue
		}

		// GH-4141: give this in-process sub-issue run its own executions ledger
		// row before invoking the backend. Without one, Task.LogExecutionID()
		// falls back to subTask.ID ("GH-N"), which has no matching executions
		// row — every execution_events write for the sub-issue then trips a
		// FOREIGN KEY constraint failed (787). The row also lets
		// IsTaskQueued("GH-N") see the sub-issue as owned (poller retry-
		// duplicate guard, TASK-394) and gives daily success metrics a
		// completed row to count instead of starving on double-intake no_ops.
		// project_path is the parent's absolute path (project memory pitfall:
		// scoped dashboard queries filter on this being absolute, not a
		// worktree path).
		subExecStart := time.Now()
		// GH-4243: Begin creates the row AND threads subTask.ExecutionID in one
		// call. mem-026: a ledger-write failure is warn-only here — Begin always
		// stamps the generated UUID regardless of the save outcome, so downstream
		// event recording still has a real UUID rather than falling back to the
		// task ID.
		//
		// TASK-407/GH-4349: this loop was the unguarded dispatch channel — it
		// never called IsTaskQueued/QueueTask, so a sibling channel (poller
		// retry, restart reap) racing the same sub-issue could both start real
		// executions. Begin now claims (taskID, subTaskRepoPath, generation 0)
		// atomically before invoking the backend; losing the claim means
		// another channel already owns this sub-issue.
		//
		// GH-4394 subtask 4: this is the "sub-issue paths" entry point named
		// in the parent issue's fix list. It deliberately does NOT consult
		// repick_backoff and never passes generation > 0 — nextRetryGeneration
		// (the only generation+1 decider in this codebase) lives solely in
		// dispatcher.go, reached only through beginWithGenerationRetry, which
		// already backoff-gates every real repick (subtasks 2/3). When an
		// epic is repicked and re-discovers this same still-open child, this
		// Begin() collides with the earlier terminal claim at generation 0 and
		// loses (ErrClaimLost) — the backend is never invoked a second time
		// for an already-failed child, so there is no unthrottled retry here
		// to throttle. See TestExecuteSubIssues_RepickDoesNotBypassBackoff.
		// If this loop ever grows its own generation+1 retry, it must route
		// through the same shared repick_backoff store beginWithGenerationRetry
		// uses instead of re-implementing a second, driftable copy.
		// GH-6014: register the child with the Monitor before anything can
		// report progress for it, so the dashboard shows its title under its
		// project instead of "(no project)" with the bare id as title.
		if r.monitor != nil {
			r.monitor.EnsureSubtask(taskID, issue.Subtask.Title, issue.URL, parent.ID)
			r.monitor.SetProjectInfo(taskID, subTaskRepoPath, filepath.Base(subTaskRepoPath))
		}

		subLifecycle := NewExecutionLifecycle(r.logStore)
		subLifecycle.SetDailyCapGate(r.DailyCapGate())
		if subTask.billingMode == "" {
			subTask.billingMode = parent.billingMode // GH-6016: children run in the parent's mode
		}
		subExecID, err := subLifecycle.Begin(subTask, ExecStatusRunning)

		// GH-5808: the daily ticket cap holds this sub-issue (and, the cap
		// being reached, every one after it). Begin wrote nothing. Stop the
		// sequential run instead of failing the parent: each child was created
		// with the pilot label, so the poller dispatches it on its own once the
		// cap lifts — see epicHeldResult for how the parent run ends.
		var capHold *DailyTicketCapHold
		if errors.As(err, &capHold) {
			r.log.Info("sub-issue held by the daily ticket cap — leaving it and the remaining sub-issues to the poller",
				"parent_id", parent.ID,
				"sub_issue", issueRef,
				"task_id", taskID,
				"resumes_at", capHold.ResumesAt,
			)
			return childStates, metrics, fmt.Errorf("sub-issue %s: %w", issueRef, capHold)
		}

		var result *ExecutionResult
		if errors.Is(err, ErrClaimLost) {
			// Another dispatch channel already won this sub-issue's execution
			// claim. Do not invoke the backend a second time — poll the
			// externally-owned execution row to its terminal state instead of
			// treating the loss as a failure (GH-4359).
			r.log.Info("sub-issue dispatch claim lost — another channel already owns this execution; polling for its outcome",
				"parent_id", parent.ID,
				"sub_issue", issueRef,
				"task_id", taskID,
			)
			r.recordExecutionEvent(parent.LogExecutionID(), memory.StageDispatchClaimLost,
				fmt.Sprintf("sub-issue %s claim lost to another dispatch channel", issueRef))

			result, err = r.reconcileChildOutcome(ctx, taskID, subTaskRepoPath, "", nil, nil, true, subTask)

			// GH-4619: a GH-4536 takeover (reconcileChildOutcome ->
			// reconcileSelfOwnedTakeover) stamps its own replacement
			// execution's ID onto subTask.ExecutionID via
			// ExecutionLifecycle.Begin (lifecycle.go) — subTask is the same
			// pointer threaded all the way down, so this call site observes
			// it once the reconcile above returns. Without re-deriving
			// subExecID here, it stays "" (its value on the ErrClaimLost
			// branch above) and every finalizeSubIssueExecution call below
			// silently no-ops (epic.go's execID=="" guard), leaving the
			// takeover's execution row to never reach a terminal status
			// outside the 2h orphan-eviction sweep.
			if subTask.ExecutionID != "" {
				subExecID = subTask.ExecutionID
			}
		} else {
			if err != nil {
				r.log.Warn("Failed to insert sub-issue execution row",
					"parent_id", parent.ID,
					"sub_issue", issueRef,
					"execution_id", subExecID,
					"error", err,
				)
			}

			r.log.Info("Executing sub-issue",
				"parent_id", parent.ID,
				"sub_issue", issueRef,
				"order", i+1,
				"total", total,
			)

			// Execute the sub-task (use override if set, for testing)
			if r.executeFunc != nil {
				// Use test override function if set
				result, err = r.executeFunc(ctx, subTask)
			} else {
				// GH-2178: Enable worktree isolation for sub-issues. Each sub-issue creates
				// its own worktree from the real repo (safe after GH-2177 set ProjectPath = repoPath).
				// Previously false (GH-948) to prevent nested worktrees, but GH-2177 ensured
				// subTask.ProjectPath points to the real repo, not the parent's worktree.
				result, err = r.executeWithOptions(ctx, subTask, true)
			}

			// GH-3786: a synchronous err/Success=false here is not proof the child
			// is actually done — it can race a separately-tracked run of the same
			// sub-issue. Re-check the child's own execution row before trusting
			// this signal as terminal.
			result, err = r.reconcileChildOutcome(ctx, taskID, subTaskRepoPath, subExecID, result, err, false, subTask)
		}

		if err != nil {
			failMsg := fmt.Sprintf("❌ Failed on %d/%d: %s - Error: %v",
				i+1, total, issue.Subtask.Title, err)
			_ = r.UpdateIssueProgress(ctx, projectPath, parentRef, failMsg)
			r.finalizeSubIssueExecution(subExecID, "failed", result, subExecStart)
			return childStates, metrics, fmt.Errorf("sub-issue %s failed: %w", issueRef, err)
		}

		// GH-3938: fold this child's real Claude usage into the epic-parent's
		// aggregate metrics — every child (success or no-op) that produced an
		// ExecutionResult actually invoked Claude and burned real tokens, even
		// when it delivered no diff. This is what previously went untracked and
		// left the parent's own executions row at tokens_output=0.
		aggregateSubtaskCost(metrics, result)
		metrics.FilesChanged += result.FilesChanged
		metrics.LinesAdded += result.LinesAdded
		metrics.LinesRemoved += result.LinesRemoved
		metrics.EstimatedCostUSD += result.EstimatedCostUSD

		if !result.Success {
			// GH-3779: a genuine no-op child (isNoOpResult — same classification the
			// in-process decomposer uses, TASK-320 B2) is not a failure; it just
			// delivered nothing. Track it and keep executing the remaining children
			// instead of aborting the whole epic.
			if isNoOpResult(result) {
				childStates = append(childStates, "no_op")
				noOpMsg := fmt.Sprintf("↩️ %d/%d produced no changes (no-op): %s — %s",
					i+1, total, issue.Subtask.Title, result.Error)
				_ = r.UpdateIssueProgress(ctx, projectPath, parentRef, noOpMsg)
				r.log.Info("sub-issue no-op; continuing epic",
					"parent_id", parent.ID,
					"sub_issue", issueRef,
					"error", result.Error,
				)
				r.finalizeSubIssueExecution(subExecID, "no_op", result, subExecStart)
				continue
			}
			// GH-4944: the child was closed externally WHILE it executed —
			// checkIssueSupersededBeforePR (runner.go's PR-creation preflight)
			// caught it and refused to open the PR, setting Outcome=
			// "superseded" instead of a bare failure. This is the backstop
			// for closes that happen mid-execution, i.e. after the
			// pre-dispatch check above already passed. Treat it the same as
			// the pre-dispatch case: supersede and continue the sequence
			// rather than failing the whole epic run.
			if result.Outcome == "superseded" {
				childStates = append(childStates, "superseded")
				supersededMsg := fmt.Sprintf("⏭️ Skipped %d/%d: closed externally: %s — %s",
					i+1, total, issue.Subtask.Title, result.Error)
				_ = r.UpdateIssueProgress(ctx, projectPath, parentRef, supersededMsg)
				r.log.Info("sub-issue superseded (closed during execution); continuing epic",
					"parent_id", parent.ID,
					"sub_issue", issueRef,
					"error", result.Error,
				)
				r.finalizeSubIssueExecution(subExecID, "superseded", result, subExecStart)
				continue
			}
			failMsg := fmt.Sprintf("❌ Failed on %d/%d: %s - %s",
				i+1, total, issue.Subtask.Title, result.Error)
			_ = r.UpdateIssueProgress(ctx, projectPath, parentRef, failMsg)
			r.finalizeSubIssueExecution(subExecID, "failed", result, subExecStart)
			return childStates, metrics, fmt.Errorf("sub-issue %s failed: %s", issueRef, result.Error)
		}

		childStates = append(childStates, TerminalStatus(result))

		// TASK-356 #1: work-loss guard. A sub-issue runs with CreatePR=true, so a
		// successful child MUST yield a PR. When it instead reports success with real
		// commits (CommitSHA set) but no PR (empty PRUrl), its work is stranded in a
		// worktree that cleanup will discard — the failure mode that silently lost 26
		// minutes of a real port (studio-sdk #17). Refuse to close the issue or report
		// epic success: fail loud so the child issue stays OPEN for recovery/retry
		// instead of the work vanishing behind a false "completed" record.
		if result.PRUrl == "" && result.CommitSHA != "" {
			shortSHA := result.CommitSHA[:min(7, len(result.CommitSHA))]

			// GH-3785: this branch only fires when the child reported success
			// with no push/PR error at all (an anomaly the push/PR retry path
			// above should now prevent in the common case) — pin the commit
			// under a recovery ref from the shared repo so the recovery
			// instructions below are backed by a ref that survives worktree
			// cleanup, not just a bare sha.
			recoveryGit := NewGitOperations(subTaskRepoPath)
			recoveryRef, refErr := recoveryGit.CreateRecoveryRef(ctx, taskID, "refs/heads/"+subTask.Branch)
			recovery := fmt.Sprintf("branch=%s sha=%s", subTask.Branch, shortSHA)
			if refErr == nil && recoveryRef != "" {
				recovery += fmt.Sprintf(" recovery_ref=%s", recoveryRef)
			} else if refErr != nil {
				recovery += fmt.Sprintf(" (recovery ref also failed: %v)", refErr)
			}

			warnMsg := fmt.Sprintf("⚠️ %d/%d produced commits (%s) but no PR — work not delivered; leaving issue open for retry: %s — recovery: %s",
				i+1, total, shortSHA, issue.Subtask.Title, recovery)
			_ = r.UpdateIssueProgress(ctx, projectPath, parentRef, warnMsg)
			r.log.Error("sub-issue committed work but produced no PR — refusing to discard",
				"parent_id", parent.ID,
				"sub_issue", issueRef,
				"commit_sha", shortSHA,
				"branch", subTask.Branch,
				"recovery_ref", recoveryRef,
			)
			r.finalizeSubIssueExecution(subExecID, "failed", result, subExecStart)
			return childStates, metrics, fmt.Errorf("sub-issue %s committed work (sha %s) but produced no PR — work would be lost, halting epic — recovery: %s", issueRef, shortSHA, recovery)
		}

		r.finalizeSubIssueExecution(subExecID, "completed", result, subExecStart)

		// Register sub-issue PR with autopilot controller (GH-596)
		// Note: PR callback uses int issueNumber for GitHub compatibility
		if result.PRUrl != "" && r.onSubIssuePRCreated != nil {
			if prNum := parsePRNumberFromURL(result.PRUrl); prNum > 0 {
				r.onSubIssuePRCreated(prNum, result.PRUrl, issue.Number, result.CommitSHA, subTask.Branch, "")
			} else {
				r.log.Warn("Failed to extract PR number from sub-issue PR URL",
					"pr_url", result.PRUrl)
			}
		}

		// GH-2178/GH-4234: Decide whether to wait for this sub-issue's PR to merge
		// before starting the next one. Skip for the last sub-issue (no next issue
		// to sequence). wait_for_merge:false remains the global default (TASK-402) —
		// a wait is applied only when the NEXT sibling's own title/description
		// shows it actually depends on this one (explicit "Depends on: #N" /
		// "Blocked by: #N" ref, or verification-shape language). Nil merge-wait fn
		// degrades gracefully — if not wired, execution proceeds without waiting.
		if result.PRUrl != "" && i < total-1 {
			prNum := parsePRNumberFromURL(result.PRUrl)
			if prNum > 0 {
				nextIssue := issues[i+1]
				nextRef := subIssueDisplayRef(nextIssue)
				depends, reason := detectChildDependency(nextIssue.Subtask.Title, nextIssue.Subtask.Description, siblingNumbers)

				switch {
				case depends && r.subIssueMergeWait != nil:
					waitMsg := fmt.Sprintf("⏳ Waiting for PR #%d to merge before starting next sub-issue (%d/%d) — %s depends on it (%s)",
						prNum, i+1, total, nextRef, reason)
					_ = r.UpdateIssueProgress(ctx, projectPath, parentRef, waitMsg)

					// Fail-loud decision log (GH-4234): every wait decision names the
					// dependent child, why it's judged dependent, and the PR it waits on.
					r.log.Info("merge-wait decision: waiting for prior sub-issue PR to merge",
						"parent_id", parent.ID,
						"prior_sub_issue", issueRef,
						"next_sub_issue", nextRef,
						"dependency_reason", string(reason),
						"target_pr", prNum,
						"order", i+1,
						"total", total,
					)

					if err := r.subIssueMergeWait(ctx, prNum); err != nil {
						failMsg := fmt.Sprintf("❌ Merge wait failed for %s (PR #%d): %v", issueRef, prNum, err)
						_ = r.UpdateIssueProgress(ctx, projectPath, parentRef, failMsg)
						return childStates, metrics, fmt.Errorf("merge wait failed for sub-issue %s (PR #%d): %w", issueRef, prNum, err)
					}

					// Sync local main branch so the next sub-issue branches from the merged state.
					if syncErr := r.syncMainBranch(ctx, subTaskRepoPath); syncErr != nil {
						r.log.Warn("Failed to sync main branch after sub-issue merge",
							"sub_issue", issueRef,
							"error", syncErr,
						)
						// Non-fatal: next sub-issue will fetch from origin anyway.
					}

				default:
					skipReason := string(reason)
					if depends && r.subIssueMergeWait == nil {
						skipReason = string(reason) + " (merge-wait not wired)"
					}

					// Fail-loud decision log (GH-4234): a no-wait decision is logged just
					// as loudly as a wait — this is what makes "wait_for_merge:false stays
					// the default for independent siblings" verifiable in production logs.
					r.log.Info("merge-wait decision: not waiting before next sub-issue",
						"parent_id", parent.ID,
						"prior_sub_issue", issueRef,
						"next_sub_issue", nextRef,
						"dependency_reason", skipReason,
						"target_pr", prNum,
						"order", i+1,
						"total", total,
					)
				}
			}
		}

		// Close completed sub-issue
		// GH-1471: Use Identifier for issue reference in close command
		closeComment := fmt.Sprintf("✅ Completed as part of %s", parent.ID)
		if result.PRUrl != "" {
			closeComment = fmt.Sprintf("✅ Completed as part of %s\nPR: %s", parent.ID, result.PRUrl)
		}

		// GH-4697: a child that reports Success with a PR is not necessarily
		// *merged* — this close previously fired unconditionally, seconds after
		// PR creation, regardless of PR state. That is exactly how #4660/#4661
		// were closed while their PRs (#4667/#4672) were still open+unmerged
		// (TASK-437: #4660 closed 10:28:44Z, 3s after PR #4667 opened 10:28:41Z
		// and 97 minutes before that PR itself closed unmerged at 12:05:06Z).
		// Query the PR's real state before closing; an OPEN, not-yet-merged PR
		// blocks the close so the issue stays open until the PR resolves
		// (merged → close normally; closed-unmerged → also safe to close, the
		// PR is already terminal and won't reopen).
		skipClose := false
		if result.PRUrl != "" {
			if prNum := parsePRNumberFromURL(result.PRUrl); prNum > 0 {
				state, stateErr := r.getSubIssuePRState(ctx, subTaskRepoPath, prNum)
				switch {
				case stateErr != nil:
					// Fail safe: can't confirm the PR is done, so don't close
					// blind — leaving the issue open is recoverable, an
					// erroneous close is not.
					r.log.Warn("could not determine sub-issue PR state before close; leaving issue open",
						"parent_id", parent.ID, "sub_issue", issueRef, "pr_number", prNum, "pr_url", result.PRUrl, "error", stateErr)
					skipClose = true
				case state.State == "OPEN":
					r.log.Warn("sub-issue PR still open and unmerged; deferring child-issue close",
						"parent_id", parent.ID, "sub_issue", issueRef, "pr_number", prNum, "pr_url", result.PRUrl)
					skipClose = true
				}
			}
		}

		if skipClose {
			_ = r.UpdateIssueProgress(ctx, projectPath, issueRef,
				fmt.Sprintf("⏳ Work delivered via %s but PR is still open — issue stays open until it merges.", result.PRUrl))
		} else if err := r.CloseIssueWithComment(ctx, projectPath, issueRef, closeComment); err != nil {
			r.log.Warn("Failed to close sub-issue", "issue", issueRef, "error", err)
			// Non-fatal, continue
		}

		r.log.Info("Sub-issue completed",
			"parent_id", parent.ID,
			"sub_issue", issueRef,
			"pr_url", result.PRUrl,
		)
	}

	// All done - update and close parent
	completeMsg := fmt.Sprintf("✅ Completed: %d/%d sub-issues done\n\nAll sub-tasks executed successfully.", total, total)
	_ = r.UpdateIssueProgress(ctx, projectPath, parentRef, completeMsg)

	if err := r.CloseIssueWithComment(ctx, projectPath, parentRef, "All sub-issues completed successfully."); err != nil {
		r.log.Warn("Failed to close parent issue", "error", err)
		// Non-fatal
	}

	r.log.Info("Epic execution completed",
		"parent_id", parent.ID,
		"total_completed", total,
	)

	return childStates, metrics, nil
}
