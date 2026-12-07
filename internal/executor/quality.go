package executor

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/qf-studio/pilot/internal/quality"
)

// QualityGateDetail represents detailed information about a single gate check.
// This is used to pass gate results from the quality package to the executor
// without creating import cycles.
type QualityGateDetail struct {
	Name       string
	Passed     bool
	Duration   time.Duration
	RetryCount int
	Error      string
	// Command is the command that actually ran (after any toolchain fallback).
	Command string
	// ExitCode is the gate command's exit status.
	ExitCode int
	// Output is the combined stdout+stderr of the final attempt.
	Output string
	// RunnerMissing is true when the gate's runner binary was not found (exit 127 or an absent make target).
	RunnerMissing bool
	// EnvironmentFailure is true when the gate cannot run in this environment
	// (quality.ErrGateEnvironment, GH-6924); EnvironmentCause is the output
	// line that showed it.
	EnvironmentFailure bool
	EnvironmentCause   string
	// Optional is true when the gate is not required: its failure never
	// fails the run, so its environment failure stops nothing (GH-6929).
	Optional bool
}

// QualityOutcome represents the result of quality gate checks.
// This mirrors quality.ExecutionOutcome to avoid import cycles.
type QualityOutcome struct {
	Passed        bool
	ShouldRetry   bool
	RetryFeedback string // Error feedback to send to Claude for retry
	Attempt       int
	// GateDetails contains detailed results for each gate
	GateDetails []QualityGateDetail
	// TotalDuration is the total time spent running all gates
	TotalDuration time.Duration
}

// QualityChecker is an interface for running quality gate checks.
// This interface allows the executor to run quality gates without
// importing the quality package directly, avoiding import cycles.
type QualityChecker interface {
	// Check runs all quality gates and returns the outcome
	Check(ctx context.Context) (*QualityOutcome, error)
}

// QualityCheckerFactory creates a QualityChecker for a specific task.
// This allows the runner to create quality checkers on demand with
// the correct task context without knowing about the quality package.
// The factory is typically implemented in main.go where both packages
// can be imported.
//
// GH-5577: projectPath is the task's project root (Task.ProjectPath) and is
// what per-project config lookups (e.g. a project's `quality:` override) must
// key on; executionPath is the directory the gates actually run in, which for
// an isolated-worktree execution is a throwaway worktree that matches no
// configured project. The two are equal when the task runs in place.
type QualityCheckerFactory func(taskID, projectPath, executionPath string) QualityChecker

const (
	// gateFailureOutputLines caps the output lines quoted per failed gate.
	gateFailureOutputLines = 20
	// gateFailureLineLen caps the length of each quoted output line.
	gateFailureLineLen = 300
)

// gateTimeoutLimit reports whether a gate error holds the text of
// quality.ErrGateTimeout (the gate runner killed the gate at its time limit)
// and returns the limit from "quality gate timed out: after 10m0s", or "" when
// the error carries no duration.
func gateTimeoutLimit(gateErr string) (limit string, timedOut bool) {
	marker := quality.ErrGateTimeout.Error()
	i := strings.Index(gateErr, marker)
	if i < 0 {
		return "", false
	}
	rest := strings.TrimSpace(gateErr[i+len(marker):])
	rest = strings.TrimSpace(strings.TrimPrefix(rest, ":"))
	if !strings.HasPrefix(rest, "after ") {
		return "", true
	}
	fields := strings.Fields(strings.TrimPrefix(rest, "after "))
	if len(fields) == 0 {
		return "", true
	}
	if _, err := time.ParseDuration(fields[0]); err != nil {
		return "", true
	}
	return fields[0], true
}

// gateEnvironmentMarker is the text of a gate line of qualityGateFailureSummary
// for a gate that cannot run in this environment; isGateEnvironmentFailure
// reads it back from the stored error text (GH-6924).
const gateEnvironmentMarker = "cannot run in this environment"

// qualityGateFailureSummary lists each failed gate with its command and exit
// code, one bullet per gate. Returns "" when no gate in outcome failed.
//
// GH-6889: a gate killed at its time limit says "timed out" instead of
// "exited with code -1", so the issue comment and the ledger name the time
// limit and isGateTimeoutFailure can keep it out of the identical-failure
// streak.
//
// GH-6924: a gate that cannot run in this environment says "cannot run in
// this environment (CAUSE): not a code failure", so isGateEnvironmentFailure
// can stop the ticket at its first failure.
func qualityGateFailureSummary(outcome *QualityOutcome) string {
	if outcome == nil {
		return ""
	}
	var sb strings.Builder
	for _, g := range outcome.GateDetails {
		if g.Passed {
			continue
		}
		cmd := g.Command
		if cmd == "" {
			cmd = "(unknown command)"
		}
		if limit, timedOut := gateTimeoutLimit(g.Error); timedOut {
			fmt.Fprintf(&sb, "- gate `%s`: `%s` timed out", g.Name, cmd)
			if limit != "" {
				fmt.Fprintf(&sb, " after %s (time limit of the gate: not a code failure)", limit)
			}
			sb.WriteString("\n")
			continue
		}
		// GH-6929: only a required gate gets the marker; isGateEnvironmentFailure
		// would stop the ticket on the line of an optional gate.
		if g.EnvironmentFailure && !g.Optional {
			fmt.Fprintf(&sb, "- gate `%s`: `%s` %s (%s): not a code failure\n", g.Name, cmd, gateEnvironmentMarker, quality.ClipGateEnvironmentCause(g.EnvironmentCause))
			continue
		}
		fmt.Fprintf(&sb, "- gate `%s`: `%s` exited with code %d", g.Name, cmd, g.ExitCode)
		if g.RunnerMissing {
			sb.WriteString(" (command not found or make target absent: not a code failure)")
		}
		sb.WriteString("\n")
	}
	return strings.TrimRight(sb.String(), "\n")
}

// qualityGateFailureDetails renders the tail of each failed gate's combined
// output in a collapsed <details> block so the cause (e.g. "make: command not
// found" vs a red test) is visible without box access. Returns "" when there is
// no output to show.
func qualityGateFailureDetails(outcome *QualityOutcome) string {
	if outcome == nil {
		return ""
	}
	var sb strings.Builder
	for _, g := range outcome.GateDetails {
		if g.Passed {
			continue
		}
		tail := tailLines(g.Output, gateFailureOutputLines, gateFailureLineLen)
		if tail == "" {
			continue
		}
		if sb.Len() > 0 {
			sb.WriteString("\n\n")
		}
		fmt.Fprintf(&sb, "<details>\n<summary>%s gate output (exit %d, last %d lines max)</summary>\n\n```\n%s\n```\n\n</details>",
			g.Name, g.ExitCode, gateFailureOutputLines, tail)
	}
	return sb.String()
}

// tailLines returns the last n non-blank lines of s, each clipped to maxLen,
// with code fences defanged so the result can sit inside a markdown fence.
func tailLines(s string, n, maxLen int) string {
	var lines []string
	for _, l := range strings.Split(s, "\n") {
		l = strings.TrimRight(l, " \t\r")
		if l == "" {
			continue
		}
		if len(l) > maxLen {
			l = l[:maxLen] + "..."
		}
		lines = append(lines, strings.ReplaceAll(l, "```", "'''"))
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// qualityGateFailureHeadline picks the task-failure headline. A missing runner
// (exit 127 or an absent make target) and a gate that cannot run in this
// environment (GH-6924) are not retried, so they must not claim
// "N auto-retries".
func qualityGateFailureHeadline(outcome *QualityOutcome, retryAttempt, maxAutoRetries int) string {
	switch {
	case outcomeGateEnvironmentFailure(outcome):
		return "quality gates could not run in this environment (not a code failure)"
	case outcomeRunnerMissing(outcome):
		return "quality gates failed: a gate command was not found or its make target is absent (not a code failure)"
	case retryAttempt >= maxAutoRetries:
		return fmt.Sprintf("quality gates failed after %d auto-retries", maxAutoRetries)
	}
	return "quality gates failed, max retries exhausted"
}

// formatQualityGateFailure builds the task error for failed quality gates.
// plain is the headline plus per-gate command/exit-code lines (safe for chat
// alerts and webhooks); full additionally carries the collapsed output block
// for the issue comment and execution record.
func formatQualityGateFailure(headline string, outcome *QualityOutcome) (plain, full string) {
	plain = headline
	if summary := qualityGateFailureSummary(outcome); summary != "" {
		plain = headline + "\n\n" + summary
	}
	full = plain
	if details := qualityGateFailureDetails(outcome); details != "" {
		full = plain + "\n\n" + details
	}
	return plain, full
}

// outcomeGateEnvironmentFailure reports whether any failed required gate in
// outcome cannot run in this environment (GH-6924). Such an outcome is not
// sent back to the agent: it cannot repair the host, so the execution cannot
// pass. An optional gate never fails the run, so it is skipped (GH-6929).
func outcomeGateEnvironmentFailure(outcome *QualityOutcome) bool {
	if outcome == nil {
		return false
	}
	for _, g := range outcome.GateDetails {
		if !g.Passed && g.EnvironmentFailure && !g.Optional {
			return true
		}
	}
	return false
}
