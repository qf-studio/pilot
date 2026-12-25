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

// branchedRunRow returns safeRunRow with its default branch pilot/<task ID>
// in TaskBranch, as each production row carries it (GH-6839).
func branchedRunRow(taskID, dir string) *memory.Execution {
	e := safeRunRow(taskID, dir)
	e.TaskBranch = "pilot/" + taskID
	return e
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
			candidate: branchedRunRow("GH-1", "internal/alpha"),
			running:   nil,
			want:      false,
		},
		{
			name:      "two tickets that can run together",
			candidate: branchedRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{branchedRunRow("GH-2", "internal/beta")},
			want:      false,
		},
		{
			name:      "empty source counts as no other adapter",
			candidate: with(branchedRunRow("GH-1", "internal/alpha"), func(e *memory.Execution) { e.TaskSourceAdapter = "" }),
			running:   []*memory.Execution{branchedRunRow("GH-2", "internal/beta")},
			want:      false,
		},
		{
			name:      "missing candidate",
			candidate: nil,
			running:   []*memory.Execution{branchedRunRow("GH-2", "internal/beta")},
			want:      true,
			reason:    runConflictMissingRow,
		},
		{
			name:      "missing running row",
			candidate: branchedRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{nil},
			want:      true,
			reason:    runConflictMissingRow,
		},
		{
			name:      "same task ID runs already",
			candidate: branchedRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{branchedRunRow("GH-1", "internal/beta")},
			want:      true,
			reason:    runConflictSameTask,
		},
		{
			name:      "candidate task ID is not GH-<number>",
			candidate: branchedRunRow("LIN-1", "internal/alpha"),
			running:   []*memory.Execution{branchedRunRow("GH-2", "internal/beta")},
			want:      true,
			reason:    runConflictTaskIDForm,
		},
		{
			name:      "running task ID is not GH-<number>",
			candidate: branchedRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{branchedRunRow("GH-2-retry", "internal/beta")},
			want:      true,
			reason:    runConflictTaskIDForm,
		},
		{
			name:      "candidate has no no-decompose label",
			candidate: with(branchedRunRow("GH-1", "internal/alpha"), func(e *memory.Execution) { e.TaskLabels = []string{"pilot"} }),
			running:   []*memory.Execution{branchedRunRow("GH-2", "internal/beta")},
			want:      true,
			reason:    runConflictMayDecompose,
		},
		{
			name:      "running row has no no-decompose label",
			candidate: branchedRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{with(branchedRunRow("GH-2", "internal/beta"), func(e *memory.Execution) { e.TaskLabels = nil })},
			want:      true,
			reason:    runConflictMayDecompose,
		},
		{
			name:      "candidate has the branch of a different ticket",
			candidate: with(branchedRunRow("GH-1", "internal/alpha"), func(e *memory.Execution) { e.TaskBranch = "pilot/GH-9" }),
			running:   []*memory.Execution{branchedRunRow("GH-2", "internal/beta")},
			want:      true,
			reason:    runConflictContinuesBranch,
		},
		{
			name:      "running row has the branch of a different ticket",
			candidate: branchedRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{with(branchedRunRow("GH-2", "internal/beta"), func(e *memory.Execution) { e.TaskBranch = "pilot/GH-9" })},
			want:      true,
			reason:    runConflictContinuesBranch,
		},
		{
			name:      "candidate has a continue-branch SHA",
			candidate: with(branchedRunRow("GH-1", "internal/alpha"), func(e *memory.Execution) { e.ContinueBranchSHA = "abc123" }),
			running:   []*memory.Execution{branchedRunRow("GH-2", "internal/beta")},
			want:      true,
			reason:    runConflictContinuesBranch,
		},
		{
			name:      "running row has a continue-branch SHA",
			candidate: branchedRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{with(branchedRunRow("GH-2", "internal/beta"), func(e *memory.Execution) { e.ContinueBranchSHA = "abc123" })},
			want:      true,
			reason:    runConflictContinuesBranch,
		},
		{
			name:      "candidate is a fix ticket of a pull request",
			candidate: with(branchedRunRow("GH-1", "internal/alpha"), func(e *memory.Execution) { e.FromPR = 6953 }),
			running:   []*memory.Execution{branchedRunRow("GH-2", "internal/beta")},
			want:      true,
			reason:    runConflictContinuesBranch,
		},
		{
			name:      "running row has the commit of a fix ticket",
			candidate: branchedRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{with(branchedRunRow("GH-2", "internal/beta"), func(e *memory.Execution) { e.FixFromSHA = "abc123" })},
			want:      true,
			reason:    runConflictContinuesBranch,
		},
		{
			name:      "candidate has an inherited head",
			candidate: with(branchedRunRow("GH-1", "internal/alpha"), func(e *memory.Execution) { e.InheritedHead = "def456" }),
			running:   []*memory.Execution{branchedRunRow("GH-2", "internal/beta")},
			want:      true,
			reason:    runConflictContinuesBranch,
		},
		{
			name:      "running row has an inherited head",
			candidate: branchedRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{with(branchedRunRow("GH-2", "internal/beta"), func(e *memory.Execution) { e.InheritedHead = "def456" })},
			want:      true,
			reason:    runConflictContinuesBranch,
		},
		{
			name:      "candidate source is not github",
			candidate: with(branchedRunRow("GH-1", "internal/alpha"), func(e *memory.Execution) { e.TaskSourceAdapter = "linear" }),
			running:   []*memory.Execution{branchedRunRow("GH-2", "internal/beta")},
			want:      true,
			reason:    runConflictNonGitHubSource,
		},
		{
			name:      "running source is not github",
			candidate: branchedRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{with(branchedRunRow("GH-2", "internal/beta"), func(e *memory.Execution) { e.TaskSourceAdapter = "gitlab" })},
			want:      true,
			reason:    runConflictNonGitHubSource,
		},
		{
			name: "candidate text names no path",
			candidate: with(branchedRunRow("GH-1", "internal/alpha"), func(e *memory.Execution) {
				e.TaskTitle = "feat: make it faster"
				e.TaskDescription = "Improve the speed of the worker."
			}),
			running: []*memory.Execution{branchedRunRow("GH-2", "internal/beta")},
			want:    true,
			reason:  runConflictUnknownScope,
		},
		{
			name:      "candidate text is empty",
			candidate: with(branchedRunRow("GH-1", "internal/alpha"), func(e *memory.Execution) { e.TaskTitle, e.TaskDescription = "", "" }),
			running:   []*memory.Execution{branchedRunRow("GH-2", "internal/beta")},
			want:      true,
			reason:    runConflictUnknownScope,
		},
		{
			name:      "running text names no path",
			candidate: branchedRunRow("GH-1", "internal/alpha"),
			running: []*memory.Execution{with(branchedRunRow("GH-2", "internal/beta"), func(e *memory.Execution) {
				e.TaskTitle = "fix: flaky retry"
				e.TaskDescription = "The retry is flaky."
			})},
			want:   true,
			reason: runConflictUnknownScope,
		},
		{
			name:      "tickets name a common directory",
			candidate: branchedRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{branchedRunRow("GH-2", "internal/alpha")},
			want:      true,
			reason:    runConflictScopeOverlap,
		},
		{
			name:      "candidate names a directory inside the running one",
			candidate: branchedRunRow("GH-1", "internal/alpha/sub"),
			running: []*memory.Execution{with(branchedRunRow("GH-2", "internal/beta"), func(e *memory.Execution) {
				e.TaskDescription = "Rework internal/alpha/ as a whole."
			})},
			want:   true,
			reason: runConflictScopeOverlap,
		},
		{
			name: "running row names a directory inside the candidate one",
			candidate: with(branchedRunRow("GH-1", "internal/alpha"), func(e *memory.Execution) {
				e.TaskDescription = "Rework internal/alpha/ as a whole."
			}),
			running: []*memory.Execution{branchedRunRow("GH-2", "internal/alpha/sub")},
			want:    true,
			reason:  runConflictScopeOverlap,
		},
		{
			name:      "both name a root config file",
			candidate: with(branchedRunRow("GH-1", "internal/alpha"), func(e *memory.Execution) { e.TaskDescription += " Bump go.mod." }),
			running:   []*memory.Execution{with(branchedRunRow("GH-2", "internal/beta"), func(e *memory.Execution) { e.TaskDescription += " Tidy go.sum." })},
			want:      true,
			reason:    runConflictScopeOverlap,
		},
		{
			name:      "candidate depends on the running ticket",
			candidate: with(branchedRunRow("GH-1", "internal/alpha"), func(e *memory.Execution) { e.TaskDescription += "\nDepends on: #2" }),
			running:   []*memory.Execution{branchedRunRow("GH-2", "internal/beta")},
			want:      true,
			reason:    runConflictDependency,
		},
		{
			name:      "running ticket depends on the candidate",
			candidate: branchedRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{with(branchedRunRow("GH-2", "internal/beta"), func(e *memory.Execution) { e.TaskDescription += "\nBlocked by: #1" })},
			want:      true,
			reason:    runConflictDependency,
		},
		{
			// GH-6835: the gap the review of PR 6833 found — only the running
			// text names the dependency, and the scopes are apart.
			name:      "running ticket names the candidate as a dependency, different directories",
			candidate: branchedRunRow("GH-10", "cmd/pilot"),
			running:   []*memory.Execution{with(branchedRunRow("GH-20", "internal/gateway"), func(e *memory.Execution) { e.TaskDescription += "\nDepends on: #10" })},
			want:      true,
			reason:    runConflictDependency,
		},
		{
			// GH-7244: the two tickets of the report #7241.
			name: "each ticket names a file and its test file, different directories",
			candidate: with(branchedRunRow("GH-1", "web/src/chart"), func(e *memory.Execution) {
				e.TaskDescription = "Edit web/src/chart/Axis.tsx and web/src/chart/Axis.test.tsx."
			}),
			running: []*memory.Execution{with(branchedRunRow("GH-2", "server/src/mail"), func(e *memory.Execution) {
				e.TaskDescription = "Edit server/src/mail/send.ts and server/src/mail/send.test.ts."
			})},
			want: false,
		},
		{
			name: "tickets name different test files of one directory",
			candidate: with(branchedRunRow("GH-1", "web/src/chart"), func(e *memory.Execution) {
				e.TaskTitle, e.TaskDescription = "test: the axis", "Edit web/src/chart/Axis.test.tsx."
			}),
			running: []*memory.Execution{with(branchedRunRow("GH-2", "web/src/chart"), func(e *memory.Execution) {
				e.TaskTitle, e.TaskDescription = "test: the legend", "Edit web/src/chart/Legend.test.tsx."
			})},
			want:   true,
			reason: runConflictScopeOverlap,
		},
		{
			name:      "both name a bare vite.config.ts",
			candidate: with(branchedRunRow("GH-1", "internal/alpha"), func(e *memory.Execution) { e.TaskDescription += " Set the port in vite.config.ts." }),
			running:   []*memory.Execution{with(branchedRunRow("GH-2", "internal/beta"), func(e *memory.Execution) { e.TaskDescription += " Add a plugin to vite.config.ts." })},
			want:      true,
			reason:    runConflictScopeOverlap,
		},
		{
			name:      "second running row conflicts",
			candidate: branchedRunRow("GH-1", "internal/alpha"),
			running:   []*memory.Execution{branchedRunRow("GH-2", "internal/beta"), branchedRunRow("GH-3", "internal/alpha")},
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

// GH-6839: every production row records its branch, so the default branch
// pilot/<task ID> of the row itself must not count as a continued branch.
func TestConflictsWithRunning_DefaultBranchIsNoConflict(t *testing.T) {
	candidate := branchedRunRow("GH-1", "internal/alpha")
	running := branchedRunRow("GH-2", "internal/beta")
	if candidate.TaskBranch != "pilot/GH-1" || running.TaskBranch != "pilot/GH-2" {
		t.Fatalf("rows lack their default branch: %q, %q", candidate.TaskBranch, running.TaskBranch)
	}
	if got, reason := conflictsWithRunning(candidate, []*memory.Execution{running}); got {
		t.Fatalf("default branches: conflictsWithRunning() = (true, %q), want (false, \"\")", reason)
	}

	// A child of a decomposed ticket works on the branch of its parent.
	borrowed := branchedRunRow("GH-1", "internal/alpha")
	borrowed.TaskBranch = "pilot/GH-100"
	if got, reason := conflictsWithRunning(borrowed, []*memory.Execution{running}); !got || reason != runConflictContinuesBranch {
		t.Errorf("candidate on a different ticket's branch: conflictsWithRunning() = (%v, %q), want (true, %q)", got, reason, runConflictContinuesBranch)
	}

	borrowedRunning := branchedRunRow("GH-2", "internal/beta")
	borrowedRunning.TaskBranch = "pilot/GH-100"
	if got, reason := conflictsWithRunning(candidate, []*memory.Execution{borrowedRunning}); !got || reason != runConflictContinuesBranch {
		t.Errorf("running row on a different ticket's branch: conflictsWithRunning() = (%v, %q), want (true, %q)", got, reason, runConflictContinuesBranch)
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
			name: "test file with two dots",
			text: "Edit web/src/chart/Axis.test.tsx.",
			want: map[string]bool{"web/src/chart": true},
		},
		{
			name: "spec file with two dots",
			text: "Edit server/src/mail/send.spec.ts.",
			want: map[string]bool{"server/src/mail": true},
		},
		{
			name: "CSS module with two dots",
			text: "Edit web/src/chart/Axis.module.css.",
			want: map[string]bool{"web/src/chart": true},
		},
		{
			name: "bare top-level file with two dots",
			text: "Set the port in vite.config.ts.",
			want: map[string]bool{RootScopeKey: true},
		},
		{
			name: "file path at the end of a sentence",
			text: "Edit internal/a/x.go. Then internal/b/y.go",
			want: map[string]bool{"internal/a": true, "internal/b": true},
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
