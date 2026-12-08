package executor

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/qf-studio/pilot/internal/memory"
)

// Reasons conflictsWithRunning gives for a conflict, one fixed text per rule,
// for a log line (TASK-664).
const (
	runConflictMissingRow      = "a row is missing"
	runConflictTaskIDForm      = "task ID is not of the form GH-<number>"
	runConflictSameTask        = "the same task ID is running"
	runConflictMayDecompose    = "a ticket has no no-decompose label"
	runConflictContinuesBranch = "a ticket continues an existing branch"
	runConflictNonGitHubSource = "a ticket source is not github"
	runConflictUnknownScope    = "a ticket text names no file and no directory"
	runConflictScopeOverlap    = "the tickets name a common directory"
	runConflictDependency      = "one ticket depends on the other"
)

// runTaskIDPattern is the only task ID form that may run beside a different
// ticket of its project; its group is the issue number.
var runTaskIDPattern = regexp.MustCompile(`^GH-(\d+)$`)

// conflictsWithRunning reports whether candidate must not run beside the
// running rows of its project, with a fixed reason for the first rule that
// holds. Each fact it cannot read (a missing row, an unknown ID form, a text
// with no path) counts as a conflict.
//
// Decision: rules about one ticket alone (ID form, label, branch fields,
// source, unknown scope) apply to the candidate and to each running row, so a
// running row that is unsafe to share blocks every candidate (TASK-664).
func conflictsWithRunning(candidate *memory.Execution, running []*memory.Execution) (conflict bool, reason string) {
	if len(running) == 0 {
		return false, ""
	}
	if candidate == nil {
		return true, runConflictMissingRow
	}
	if r := soloRunConflict(candidate); r != "" {
		return true, r
	}
	candidateNum, _ := runIssueNumber(candidate.TaskID)
	candidateText := runTicketText(candidate)
	candidateScope := ticketScope(candidateText)
	candidateDeps := ExtractDependencyRefs(candidateText)

	for _, r := range running {
		if r == nil {
			return true, runConflictMissingRow
		}
		if r.TaskID == candidate.TaskID {
			return true, runConflictSameTask
		}
		if reason := soloRunConflict(r); reason != "" {
			return true, reason
		}
		runningText := runTicketText(r)
		if scopesOverlap(candidateScope, ticketScope(runningText)) {
			return true, runConflictScopeOverlap
		}
		runningNum, _ := runIssueNumber(r.TaskID)
		if containsInt(candidateDeps, runningNum) || containsInt(ExtractDependencyRefs(runningText), candidateNum) {
			return true, runConflictDependency
		}
	}
	return false, ""
}

// soloRunConflict returns the reason a single row cannot share its project
// with a different run, or "" when nothing about the row alone forbids it.
func soloRunConflict(e *memory.Execution) string {
	if _, ok := runIssueNumber(e.TaskID); !ok {
		return runConflictTaskIDForm
	}
	// Without no-decompose the ticket can become an epic in its run, and the
	// takeover of a self-owned queued child assumes one runner per project.
	if !HasLabel(&Task{Labels: e.TaskLabels}, NoDecomposeLabel) {
		return runConflictMayDecompose
	}
	// Every row records its branch: the default pilot/<task ID> of the ticket
	// itself is no conflict. A branch of a different ticket (a fix on a
	// borrowed branch, a child of a decomposed ticket on its parent's branch;
	// see mergedPRCheckBranch), a continued or inherited head and the pull
	// request a fix ticket continues (GH-6960) are.
	if (e.TaskBranch != "" && e.TaskBranch != "pilot/"+e.TaskID) || e.ContinueBranchSHA != "" || e.InheritedHead != "" ||
		e.FromPR > 0 || e.FixFromSHA != "" {
		return runConflictContinuesBranch
	}
	// Only the GitHub poller holds back tickets that name the same directories.
	if e.TaskSourceAdapter != "" && !strings.EqualFold(e.TaskSourceAdapter, "github") {
		return runConflictNonGitHubSource
	}
	if len(ticketScope(runTicketText(e))) == 0 {
		return runConflictUnknownScope
	}
	return ""
}

// runIssueNumber returns the issue number of a task ID of the form GH-<number>.
func runIssueNumber(taskID string) (int, bool) {
	m := runTaskIDPattern.FindStringSubmatch(taskID)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// runTicketText is the text of the ticket a row runs: its title and body.
func runTicketText(e *memory.Execution) string {
	return e.TaskTitle + "\n" + e.TaskDescription
}

// ticketScope returns the directories a ticket text names: the directory of
// each file path, each directory reference, and RootScopeKey for a root config
// file or a bare top-level file. An empty set means the scope is unknown.
func ticketScope(text string) map[string]bool {
	scope := make(map[string]bool)
	for _, m := range filePathPattern.FindAllStringSubmatch(text, -1) {
		if i := strings.LastIndex(m[1], "/"); i > 0 {
			scope[m[1][:i]] = true
		}
	}
	for _, m := range dirOnlyPattern.FindAllStringSubmatch(text, -1) {
		if dir := strings.TrimRight(m[1], "/"); dir != "" {
			scope[dir] = true
		}
	}
	if rootConfigFilePattern.MatchString(text) {
		scope[RootScopeKey] = true
	}
	for _, m := range bareFilePattern.FindAllStringSubmatchIndex(text, -1) {
		if start := m[2]; start > 0 && text[start-1] == '/' {
			continue // tail of a longer path handled above
		}
		scope[RootScopeKey] = true
		break
	}
	return scope
}

// scopesOverlap reports whether a directory of one scope is equal to or inside
// a directory of the other.
func scopesOverlap(a, b map[string]bool) bool {
	for da := range a {
		for db := range b {
			if da == db || strings.HasPrefix(da, db+"/") || strings.HasPrefix(db, da+"/") {
				return true
			}
		}
	}
	return false
}

func containsInt(list []int, n int) bool {
	for _, v := range list {
		if v == n {
			return true
		}
	}
	return false
}
