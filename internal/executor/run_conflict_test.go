package executor

import (
	"reflect"
	"testing"

	"github.com/qf-studio/pilot/internal/memory"
)

// safeRunRow returns a row that can run beside a different ticket: GitHub,
// no-decompose, no branch fields, and a text that names one directory.
func safeRunRow(taskID, dir string) *memory.Execution {
	return &memory.Execution{
		TaskID:            taskID,
		TaskTitle:         "feat: change " + dir,
		TaskDescription:   "Edit " + dir + "/file.go only.",
		TaskSourceAdapter: "github",
		TaskLabels:        []string{"pilot", NoDecomposeLabel},
	}
}

func TestConflictsWithRunning(t *testing.T) {
	with := func(e *memory.Execution, mutate func(*memory.Execution)) *memory.Execution {
		mutate(e)
		return e
	}

	tests := []struct {
		name      string
		candidate *memory.Execution
		running   []*memory.Execution
		want      bool
		reason    string
	}{
		{
			name:      "no running row",
			candidate: safeRunRow("GH-1", "internal/alpha"),
			running:   nil,
			want:      false,
		},
		{
			name:      "two tickets that can run together",
			candidate: safeRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{safeRunRow("GH-2", "internal/beta")},
			want:      false,
		},
		{
			name:      "empty source counts as no other adapter",
			candidate: with(safeRunRow("GH-1", "internal/alpha"), func(e *memory.Execution) { e.TaskSourceAdapter = "" }),
			running:   []*memory.Execution{safeRunRow("GH-2", "internal/beta")},
			want:      false,
		},
		{
			name:      "missing candidate",
			candidate: nil,
			running:   []*memory.Execution{safeRunRow("GH-2", "internal/beta")},
			want:      true,
			reason:    runConflictMissingRow,
		},
		{
			name:      "missing running row",
			candidate: safeRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{nil},
			want:      true,
			reason:    runConflictMissingRow,
		},
		{
			name:      "same task ID runs already",
			candidate: safeRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{safeRunRow("GH-1", "internal/beta")},
			want:      true,
			reason:    runConflictSameTask,
		},
		{
			name:      "candidate task ID is not GH-<number>",
			candidate: safeRunRow("LIN-1", "internal/alpha"),
			running:   []*memory.Execution{safeRunRow("GH-2", "internal/beta")},
			want:      true,
			reason:    runConflictTaskIDForm,
		},
		{
			name:      "running task ID is not GH-<number>",
			candidate: safeRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{safeRunRow("GH-2-retry", "internal/beta")},
			want:      true,
			reason:    runConflictTaskIDForm,
		},
		{
			name:      "candidate has no no-decompose label",
			candidate: with(safeRunRow("GH-1", "internal/alpha"), func(e *memory.Execution) { e.TaskLabels = []string{"pilot"} }),
			running:   []*memory.Execution{safeRunRow("GH-2", "internal/beta")},
			want:      true,
			reason:    runConflictMayDecompose,
		},
		{
			name:      "running row has no no-decompose label",
			candidate: safeRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{with(safeRunRow("GH-2", "internal/beta"), func(e *memory.Execution) { e.TaskLabels = nil })},
			want:      true,
			reason:    runConflictMayDecompose,
		},
		{
			name:      "candidate has a task branch",
			candidate: with(safeRunRow("GH-1", "internal/alpha"), func(e *memory.Execution) { e.TaskBranch = "pilot/GH-1" }),
			running:   []*memory.Execution{safeRunRow("GH-2", "internal/beta")},
			want:      true,
			reason:    runConflictContinuesBranch,
		},
		{
			name:      "running row has a task branch",
			candidate: safeRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{with(safeRunRow("GH-2", "internal/beta"), func(e *memory.Execution) { e.TaskBranch = "pilot/GH-2" })},
			want:      true,
			reason:    runConflictContinuesBranch,
		},
		{
			name:      "candidate has a continue-branch SHA",
			candidate: with(safeRunRow("GH-1", "internal/alpha"), func(e *memory.Execution) { e.ContinueBranchSHA = "abc123" }),
			running:   []*memory.Execution{safeRunRow("GH-2", "internal/beta")},
			want:      true,
			reason:    runConflictContinuesBranch,
		},
		{
			name:      "running row has a continue-branch SHA",
			candidate: safeRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{with(safeRunRow("GH-2", "internal/beta"), func(e *memory.Execution) { e.ContinueBranchSHA = "abc123" })},
			want:      true,
			reason:    runConflictContinuesBranch,
		},
		{
			name:      "candidate has an inherited head",
			candidate: with(safeRunRow("GH-1", "internal/alpha"), func(e *memory.Execution) { e.InheritedHead = "def456" }),
			running:   []*memory.Execution{safeRunRow("GH-2", "internal/beta")},
			want:      true,
			reason:    runConflictContinuesBranch,
		},
		{
			name:      "running row has an inherited head",
			candidate: safeRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{with(safeRunRow("GH-2", "internal/beta"), func(e *memory.Execution) { e.InheritedHead = "def456" })},
			want:      true,
			reason:    runConflictContinuesBranch,
		},
		{
			name:      "candidate source is not github",
			candidate: with(safeRunRow("GH-1", "internal/alpha"), func(e *memory.Execution) { e.TaskSourceAdapter = "linear" }),
			running:   []*memory.Execution{safeRunRow("GH-2", "internal/beta")},
			want:      true,
			reason:    runConflictNonGitHubSource,
		},
		{
			name:      "running source is not github",
			candidate: safeRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{with(safeRunRow("GH-2", "internal/beta"), func(e *memory.Execution) { e.TaskSourceAdapter = "gitlab" })},
			want:      true,
			reason:    runConflictNonGitHubSource,
		},
		{
			name: "candidate text names no path",
			candidate: with(safeRunRow("GH-1", "internal/alpha"), func(e *memory.Execution) {
				e.TaskTitle = "feat: make it faster"
				e.TaskDescription = "Improve the speed of the worker."
			}),
			running: []*memory.Execution{safeRunRow("GH-2", "internal/beta")},
			want:    true,
			reason:  runConflictUnknownScope,
		},
		{
			name:      "candidate text is empty",
			candidate: with(safeRunRow("GH-1", "internal/alpha"), func(e *memory.Execution) { e.TaskTitle, e.TaskDescription = "", "" }),
			running:   []*memory.Execution{safeRunRow("GH-2", "internal/beta")},
			want:      true,
			reason:    runConflictUnknownScope,
		},
		{
			name:      "running text names no path",
			candidate: safeRunRow("GH-1", "internal/alpha"),
			running: []*memory.Execution{with(safeRunRow("GH-2", "internal/beta"), func(e *memory.Execution) {
				e.TaskTitle = "fix: flaky retry"
				e.TaskDescription = "The retry is flaky."
			})},
			want:   true,
			reason: runConflictUnknownScope,
		},
		{
			name:      "tickets name a common directory",
			candidate: safeRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{safeRunRow("GH-2", "internal/alpha")},
			want:      true,
			reason:    runConflictScopeOverlap,
		},
		{
			name:      "candidate names a directory inside the running one",
			candidate: safeRunRow("GH-1", "internal/alpha/sub"),
			running: []*memory.Execution{with(safeRunRow("GH-2", "internal/beta"), func(e *memory.Execution) {
				e.TaskDescription = "Rework internal/alpha/ as a whole."
			})},
			want:   true,
			reason: runConflictScopeOverlap,
		},
		{
			name: "running row names a directory inside the candidate one",
			candidate: with(safeRunRow("GH-1", "internal/alpha"), func(e *memory.Execution) {
				e.TaskDescription = "Rework internal/alpha/ as a whole."
			}),
			running: []*memory.Execution{safeRunRow("GH-2", "internal/alpha/sub")},
			want:    true,
			reason:  runConflictScopeOverlap,
		},
		{
			name:      "both name a root config file",
			candidate: with(safeRunRow("GH-1", "internal/alpha"), func(e *memory.Execution) { e.TaskDescription += " Bump go.mod." }),
			running:   []*memory.Execution{with(safeRunRow("GH-2", "internal/beta"), func(e *memory.Execution) { e.TaskDescription += " Tidy go.sum." })},
			want:      true,
			reason:    runConflictScopeOverlap,
		},
		{
			name:      "candidate depends on the running ticket",
			candidate: with(safeRunRow("GH-1", "internal/alpha"), func(e *memory.Execution) { e.TaskDescription += "\nDepends on: #2" }),
			running:   []*memory.Execution{safeRunRow("GH-2", "internal/beta")},
			want:      true,
			reason:    runConflictDependency,
		},
		{
			name:      "running ticket depends on the candidate",
			candidate: safeRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{with(safeRunRow("GH-2", "internal/beta"), func(e *memory.Execution) { e.TaskDescription += "\nBlocked by: #1" })},
			want:      true,
			reason:    runConflictDependency,
		},
		{
			// GH-6835: the gap the review of PR 6833 found — only the running
			// text names the dependency, and the scopes are apart.
			name:      "running ticket names the candidate as a dependency, different directories",
			candidate: safeRunRow("GH-10", "cmd/pilot"),
			running:   []*memory.Execution{with(safeRunRow("GH-20", "internal/gateway"), func(e *memory.Execution) { e.TaskDescription += "\nDepends on: #10" })},
			want:      true,
			reason:    runConflictDependency,
		},
		{
			name:      "second running row conflicts",
			candidate: safeRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{safeRunRow("GH-2", "internal/beta"), safeRunRow("GH-3", "internal/alpha")},
			want:      true,
			reason:    runConflictScopeOverlap,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, reason := conflictsWithRunning(tt.candidate, tt.running)
			if got != tt.want || reason != tt.reason {
				t.Errorf("conflictsWithRunning() = (%v, %q), want (%v, %q)", got, reason, tt.want, tt.reason)
			}
		})
	}
}

func TestTicketScope(t *testing.T) {
	tests := []struct {
		name string
		text string
		want map[string]bool
	}{
		{
			name: "file paths",
			text: "Change internal/executor/runner.go and cmd/pilot/main.go.",
			want: map[string]bool{"internal/executor": true, "cmd/pilot": true},
		},
		{
			name: "directory references",
			text: "Touch internal/comms/ and src/utils/ only.",
			want: map[string]bool{"internal/comms": true, "src/utils": true},
		},
		{
			name: "root config file",
			text: "Add a dependency to go.mod.",
			want: map[string]bool{RootScopeKey: true},
		},
		{
			name: "bare top-level file",
			text: "Bump the constant in version.go.",
			want: map[string]bool{RootScopeKey: true},
		},
		{
			name: "file path and bare tail are one scope",
			text: "Edit internal/executor/scope.go.",
			want: map[string]bool{"internal/executor": true},
		},
		{
			name: "text with no path",
			text: "Make the worker faster.",
			want: map[string]bool{},
		},
		{
			name: "empty text",
			text: "",
			want: map[string]bool{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ticketScope(tt.text); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("ticketScope(%q) = %v, want %v", tt.text, got, tt.want)
			}
		})
	}

	overlap := []struct {
		name string
		a, b string
		want bool
	}{
		{"nested directory against its parent", "Edit internal/executor/sub/x.go.", "Rework internal/executor/ now.", true},
		{"parent against nested directory", "Rework internal/executor/ now.", "Edit internal/executor/sub/x.go.", true},
		{"equal directories", "Edit internal/a/x.go.", "Edit internal/a/y.go.", true},
		{"sibling with common prefix", "Edit internal/exec/x.go.", "Edit internal/executor/y.go.", false},
		{"different directories", "Edit internal/a/x.go.", "Edit internal/b/y.go.", false},
		{"both root config files", "Update Makefile.", "Update package.json.", true},
		{"root against directory", "Update Makefile.", "Edit internal/a/x.go.", false},
		{"no path against a path", "Make it faster.", "Edit internal/a/x.go.", false},
	}
	for _, tt := range overlap {
		t.Run("overlap/"+tt.name, func(t *testing.T) {
			if got := scopesOverlap(ticketScope(tt.a), ticketScope(tt.b)); got != tt.want {
				t.Errorf("scopesOverlap(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
			}
		})
	}
}
