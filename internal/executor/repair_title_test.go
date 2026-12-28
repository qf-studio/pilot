package executor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	repairTicketTitle = "fix(ci): resolve CI failure from PR #7288"
	repairFirstTitle  = "GH-7285: fix(executor): keep the files of the user"
	repairNewTitle    = "GH-7289: fix(executor): keep the files of the user"
	repairTodayTitle  = "GH-7289: " + repairTicketTitle
	repairBranch      = "pilot/GH-7285"
	repairFromPR      = 7288
	repairWarning     = "No usable title of the first pull request"
)

// TestIsGeneratedRepairTitle pins GH-7294: only the two titles of a repair that
// goes on with a branch count.
func TestIsGeneratedRepairTitle(t *testing.T) {
	tests := []struct {
		title string
		want  bool
	}{
		{"fix(ci): resolve CI failure from PR #7288", true},
		{"fix(review): address review feedback on PR #7288", true},
		{"fix(ci): resolve post-merge CI failure from PR #7288", false},
		{"fix(merge): resolve merge conflict for PR #7288", false},
		{"fix(deploy): resolve deployment failure from PR #7288", false},
		{"fix(autopilot): resolve issue from PR #7288", false},
		{"fix(ci): resolve CI failure from PR #7288 and more", false},
		{"fix(review): address review feedback on PR #7288: the names", false},
		{"fix(ci): resolve CI failure from PR #7288\n", false},
		{"fix(ci): resolve CI failure from PR #", false},
		{"fix(ci): resolve CI failure from PR #abc", false},
		{"GH-7289: fix(ci): resolve CI failure from PR #7288", false},
		{"GH-7289: fix(review): address review feedback on PR #7288", false},
		{"", false},
	}
	for _, tt := range tests {
		t.Run(tt.title, func(t *testing.T) {
			if got := IsGeneratedRepairTitle(tt.title); got != tt.want {
				t.Errorf("IsGeneratedRepairTitle(%q) = %v, want %v", tt.title, got, tt.want)
			}
		})
	}
}

// repairGh is a fake gh on PATH. view is the shell code of `gh pr view`.
type repairGh struct{ created, views string }

func setUpRepairGh(t *testing.T, view string) *repairGh {
	t.Helper()
	bin := t.TempDir()
	gh := &repairGh{created: filepath.Join(bin, "title.txt"), views: filepath.Join(bin, "views.txt")}
	script := fmt.Sprintf(`#!/bin/sh
case "$1 $2" in
  "pr view")
    echo "$*" >> %q
    %s
    ;;
  "pr create")
    prev=""
    for arg in "$@"; do
      if [ "$prev" = "--title" ]; then printf '%%s' "$arg" > %q; fi
      prev="$arg"
    done
    echo "https://github.com/o/r/pull/7290"
    ;;
  *) echo "[]" ;;
esac
`, gh.views, view, gh.created)
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0o755); err != nil { //nolint:gosec // the fake gh must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(filepath.ListSeparator)+os.Getenv("PATH"))
	return gh
}

// ghTitle is the shell code that prints title as gh does, with a notice on
// standard error that must not become a part of it.
func ghTitle(title string) string {
	return fmt.Sprintf(`echo "A new release of gh is available" >&2; echo '{"title":"%s"}'`, title)
}

func (gh *repairGh) wantTitle(t *testing.T, want string) {
	t.Helper()
	got, err := os.ReadFile(gh.created)
	if err != nil {
		t.Fatalf("no pull request was made: %v", err)
	}
	if string(got) != want {
		t.Errorf("title of the pull request = %q, want %q", got, want)
	}
}

// wantTitleReads checks the calls of gh pr view.
func (gh *repairGh) wantTitleReads(t *testing.T, want int) {
	t.Helper()
	data, err := os.ReadFile(gh.views)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if got := strings.Count(string(data), "\n"); got != want {
		t.Errorf("%d calls of gh pr view, want %d:\n%s", got, want, data)
	}
	if want > 0 && !strings.Contains(string(data), "pr view 7288 --json title,state") {
		t.Errorf("gh pr view did not read the title of PR 7288:\n%s", data)
	}
}

// repairRepo is a clone with the branch of the first pull request, here and on
// the remote. sha is the head of that pull request.
func repairRepo(t *testing.T) (dir, sha string) {
	t.Helper()
	dir = retryRepo(t)
	runGit(t, dir, "checkout", "-b", repairBranch)
	commitFiles(t, dir, "fix(executor): first work", "first.go", "package first\n")
	runGit(t, dir, "push", "origin", repairBranch)
	sha = strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	runGit(t, dir, "checkout", "main")
	return dir, sha
}

func repairTask(dir, sha string) *Task {
	task := newGH4964Task("GH-7289", repairBranch, dir)
	task.Title = repairTicketTitle
	task.FromPR = repairFromPR
	task.FixFromSHA = sha
	return task
}

// repairRun executes task with a session that commits one file, after before
// when it is set. It returns the log of the runner.
func repairRun(t *testing.T, task *Task, worktree bool, before func(dir string)) string {
	t.Helper()
	backend := &ctxRespectingBackend{run: func(_ context.Context, _ int, opts ExecuteOptions) (*BackendResult, error) {
		if before != nil {
			before(opts.ProjectPath)
		}
		commitFiles(t, opts.ProjectPath, "fix: repair", "repair.go", "package repair\n")
		return &BackendResult{Success: true, Output: "done"}, nil
	}}
	runner := newGH4964Runner(backend)
	runner.config.UseWorktree = boolPtr(worktree)
	logs := &syncBuffer{}
	runner.log = slog.New(slog.NewTextHandler(logs, nil))

	result, err := runner.Execute(context.Background(), task)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !result.Success || result.PRUrl == "" {
		t.Fatalf("Success = %v, PRUrl = %q, error = %q, want a pull request", result.Success, result.PRUrl, result.Error)
	}
	return logs.String()
}

// TestRunner_RepairTitle_TakesTheTitleOfTheFirstPR pins GH-7294: the pull
// request of a repair ticket has the number of the repair and the title of the
// first pull request.
//
// mutation pin: normalizeTitle(task.Title, ...) on the direct path -> this test fails
func TestRunner_RepairTitle_TakesTheTitleOfTheFirstPR(t *testing.T) {
	for _, title := range []string{repairTicketTitle, "fix(review): address review feedback on PR #7288"} {
		for _, worktree := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s worktree=%v", title, worktree), func(t *testing.T) {
				gh := setUpRepairGh(t, ghTitle(repairFirstTitle))
				dir, sha := repairRepo(t)
				task := repairTask(dir, sha)
				task.Title = title

				logs := repairRun(t, task, worktree, nil)

				gh.wantTitle(t, repairNewTitle)
				gh.wantTitleReads(t, 1)
				if task.Title != title {
					t.Errorf("task.Title = %q, want %q", task.Title, title)
				}
				if strings.Contains(logs, repairWarning) {
					t.Errorf("a warning with a usable title:\n%s", logs)
				}
			})
		}
	}
}

// TestRunner_RepairTitle_NoUsableTitle: each problem with the title of the first
// pull request gives the title of the repair ticket and a warning.
//
// mutation pin: no WaitDelay in GetPRTitle -> the case that hangs fails
func TestRunner_RepairTitle_NoUsableTitle(t *testing.T) {
	tests := []struct {
		name  string
		view  string
		limit time.Duration
	}{
		{"gh fails", `echo "HTTP 502" >&2; exit 1`, 0},
		{"empty title", ghTitle(""), 0},
		{"only a ticket number", ghTitle("GH-7285: "), 0},
		{"no conventional form", ghTitle("GH-7285: Keep the files of the user"), 0},
		{"no JSON", `echo "not json"`, 0},
		// The child of the shell holds standard output open after the kill.
		{"gh hangs", `sleep 90`, 200 * time.Millisecond},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.limit > 0 {
				prev := repairTitleTimeout
				repairTitleTimeout = tt.limit
				t.Cleanup(func() { repairTitleTimeout = prev })
			}
			gh := setUpRepairGh(t, tt.view)
			dir, sha := repairRepo(t)

			start := time.Now()
			logs := repairRun(t, repairTask(dir, sha), false, nil)
			if elapsed := time.Since(start); elapsed > 80*time.Second {
				t.Errorf("the run took %v, want the read to end at its limit", elapsed)
			}

			gh.wantTitle(t, repairTodayTitle)
			gh.wantTitleReads(t, 1)
			if !strings.Contains(logs, repairWarning) || !strings.Contains(logs, "task_id=GH-7289 from_pr=7288") {
				t.Errorf("no warning with the task and the pull request:\n%s", logs)
			}
		})
	}
}

// TestRunner_RepairTitle_BranchCutAgain: a branch that does not hold the commits
// of the first pull request holds only the repair, so it keeps that title.
//
// mutation pin: no check of FixFromSHA (fixContinuesPR is always true) -> this test fails
func TestRunner_RepairTitle_BranchCutAgain(t *testing.T) {
	for _, worktree := range []bool{true, false} {
		t.Run(fmt.Sprintf("worktree=%v", worktree), func(t *testing.T) {
			gh := setUpRepairGh(t, ghTitle(repairFirstTitle))
			dir, sha := repairRepo(t)
			runGit(t, dir, "push", "--force", "origin", "main:"+repairBranch)
			runGit(t, dir, "branch", "-D", repairBranch)

			repairRun(t, repairTask(dir, sha), worktree, nil)

			gh.wantTitle(t, repairTodayTitle)
			gh.wantTitleReads(t, 0)
		})
	}
}

// TestRunner_RepairTitle_SessionRebases: the answer is from before the session,
// so a rebase in the session does not change the title.
//
// mutation pin: check FixFromSHA when the title is read -> this test fails
func TestRunner_RepairTitle_SessionRebases(t *testing.T) {
	gh := setUpRepairGh(t, ghTitle(repairFirstTitle))
	dir, sha := repairRepo(t)
	commitFiles(t, dir, "chore: main moves on", "main.go", "package main\n")
	runGit(t, dir, "push", "origin", "main")

	repairRun(t, repairTask(dir, sha), true, func(ws string) {
		runGit(t, ws, "fetch", "origin", "main")
		runGit(t, ws, "rebase", "origin/main")
	})

	if held := gitOutput(t, dir, "log", "--format=%H", "origin/"+repairBranch); strings.Contains(held, sha) {
		t.Fatal("the pushed branch still holds the first commit, want it rebased")
	}
	gh.wantTitle(t, repairNewTitle)
}

// TestRunner_RepairTitle_TicketOfAPerson: a revision ticket with its own title
// keeps it, with no call of gh for a title.
func TestRunner_RepairTitle_TicketOfAPerson(t *testing.T) {
	gh := setUpRepairGh(t, ghTitle(repairFirstTitle))
	dir, sha := repairRepo(t)
	task := repairTask(dir, sha)
	task.Title = "fix(executor): use the shorter name"

	repairRun(t, task, true, nil)

	gh.wantTitle(t, "GH-7289: fix(executor): use the shorter name")
	gh.wantTitleReads(t, 0)
}

// TestRunner_RepairTitle_TimeoutSalvage: the pull request of the salvage has the
// title of the first one too.
//
// mutation pin: normalizeTitle(task.Title, ...) in pushAndCreatePRAfterTimeout -> this test fails
func TestRunner_RepairTitle_TimeoutSalvage(t *testing.T) {
	gh := setUpRepairGh(t, ghTitle(repairFirstTitle))
	dir, sha := repairRepo(t)

	result := repairSalvage(t, repairTask(dir, sha), false, nil)
	if !result.Success {
		t.Fatalf("result = %+v, want a salvaged pull request", result)
	}
	gh.wantTitle(t, repairNewTitle)
}

// repairSalvage executes task with a session that commits one file, after before
// when it is set, and then runs into the timeout of the task.
func repairSalvage(t *testing.T, task *Task, worktree bool, before func(dir string)) *ExecutionResult {
	t.Helper()
	taskCtx := newManualDeadlineCtx()
	defer taskCtx.expire()
	runner := newGH4964Runner(&ctxRespectingBackend{run: func(ctx context.Context, _ int, opts ExecuteOptions) (*BackendResult, error) {
		if before != nil {
			before(opts.ProjectPath)
		}
		commitFiles(t, opts.ProjectPath, "fix: repair", "repair.go", "package repair\n")
		taskCtx.expire()
		<-ctx.Done()
		return nil, ctx.Err()
	}})
	runner.config.UseWorktree = boolPtr(worktree)
	runner.qualityCheckerFactory = func(string, string, string) QualityChecker {
		return &stubQualityChecker{outcome: &QualityOutcome{Passed: true}}
	}

	result, err := runner.Execute(taskCtx, task)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	return result
}

// TestRunner_RepairTitle_SplitTask: the parent of a split task reads the title;
// in direct mode its branch is cut again from the base branch, so it does not.
//
// mutation pin: normalizeTitle(task.Title, ...) in finalizeDecomposedParentPR -> the case with a worktree fails
func TestRunner_RepairTitle_SplitTask(t *testing.T) {
	for _, tt := range []struct {
		name      string
		worktree  bool
		wantTitle string
	}{
		{"worktree", true, repairNewTitle},
		{"direct mode", false, repairTodayTitle},
	} {
		t.Run(tt.name, func(t *testing.T) {
			gh := setUpRepairGh(t, ghTitle(repairFirstTitle))
			dir, sha := repairRepo(t)
			path := dir
			if tt.worktree {
				path = filepath.Join(t.TempDir(), "ws")
				runGit(t, dir, "worktree", "add", path, repairBranch)
			}
			parent := repairTask(dir, sha)
			parent.continuesFixPR = true // the answer of executeWithOptions
			subtasks := NewTaskDecomposer(DefaultDecomposeConfig()).createSubtasks(parent, []string{"one", "two"}, "task")
			runner := newSilentRunnerTask359()
			runner.executeFunc = func(_ context.Context, sub *Task) (*ExecutionResult, error) {
				if sub.continuesFixPR {
					return nil, errors.New("the subtask has the field of the parent")
				}
				commitFiles(t, path, "fix: "+sub.ID, sub.ID+".go", "package sub\n")
				return &ExecutionResult{TaskID: sub.ID, Success: true, CommitSHA: strings.TrimSpace(gitOutput(t, path, "rev-parse", "HEAD"))}, nil
			}
			if !tt.worktree {
				// The branch that is cut again cannot be pushed over the first one.
				runGit(t, dir, "push", "origin", "--delete", repairBranch)
			}

			result, err := runner.executeDecomposedTask(context.Background(), parent, subtasks, path)
			if err != nil || !result.Success {
				t.Fatalf("executeDecomposedTask() = %+v, %v, want a pull request", result, err)
			}
			gh.wantTitle(t, tt.wantTitle)
		})
	}
}

// TestRunner_RepairTitle_SplitInWorktree: the answer of a split task is from
// before the first session, also when the split comes after a killed session
// that rebased the branch (decompose_on_kill).
//
// mutation pin: fixContinuesPR in executeDecomposedTask also in worktree mode -> the case with the kill fails
// mutation pin: no fixContinuesPR before the split in executeWithOptions -> the case with no session fails
func TestRunner_RepairTitle_SplitInWorktree(t *testing.T) {
	for _, killed := range []bool{false, true} {
		t.Run(fmt.Sprintf("killed=%v", killed), func(t *testing.T) {
			gh := setUpRepairGh(t, ghTitle(repairFirstTitle))
			dir, sha := repairRepo(t)
			commitFiles(t, dir, "chore: main moves on", "main.go", "package main\n")
			runGit(t, dir, "push", "origin", "main")

			backend := &ctxRespectingBackend{run: func(_ context.Context, _ int, opts ExecuteOptions) (*BackendResult, error) {
				runGit(t, opts.ProjectPath, "fetch", "origin", "main")
				runGit(t, opts.ProjectPath, "rebase", "origin/main")
				return nil, &ClaudeCodeError{Type: ErrorTypeTimeout, Message: "killed"}
			}}
			runner := newGH4964Runner(backend)
			runner.config.UseWorktree = boolPtr(true)
			runner.retrier = NewRetrier(&RetryConfig{DecomposeOnKill: true})
			cfg := DefaultDecomposeConfig()
			cfg.Enabled = true
			cfg.MinComplexity = "medium"
			cfg.MinDescriptionWords = 1
			if killed {
				cfg.MinDescriptionWords = 10000 // no split before the session
			}
			runner.decomposer = NewTaskDecomposer(cfg)
			runner.executeFunc = func(_ context.Context, sub *Task) (*ExecutionResult, error) {
				commitFiles(t, sub.ProjectPath, "fix: "+sub.ID, sub.ID+".go", "package sub\n")
				return &ExecutionResult{TaskID: sub.ID, Success: true, CommitSHA: strings.TrimSpace(gitOutput(t, sub.ProjectPath, "rev-parse", "HEAD"))}, nil
			}
			task := repairTask(dir, sha)
			task.Description = "Do these steps:\n\n- [ ] Repair the parser of the config file\n- [ ] Repair the writer of the config file\n- [ ] Repair the reader of the state file\n"

			result, err := runner.Execute(context.Background(), task)
			if err != nil || !result.Success {
				t.Fatalf("Execute() = %+v, %v, want a pull request", result, err)
			}
			if ran := backend.callCount() > 0; ran != killed {
				t.Fatalf("a session ran = %v, want %v", ran, killed)
			}
			gh.wantTitle(t, repairNewTitle)
		})
	}
}
