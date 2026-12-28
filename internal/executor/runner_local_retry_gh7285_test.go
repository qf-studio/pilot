package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// failingFirstQualityChecker fails its first checks and then passes. calls is
// shared by the checkers of one run.
type failingFirstQualityChecker struct {
	calls    *int
	failures int
}

func (c *failingFirstQualityChecker) Check(ctx context.Context) (*QualityOutcome, error) {
	*c.calls++
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if *c.calls <= c.failures {
		return &QualityOutcome{ShouldRetry: true, RetryFeedback: "synthetic gate failure", Attempt: 1}, nil
	}
	return &QualityOutcome{Passed: true}, nil
}

// TestRunner_LocalModeRetry_KeepsUserFiles is the GH-7285 regression guard: a
// LocalMode task runs in the directory of the user, and the reset of a failed
// run or of a quality-gate retry removed the changes that the user had there
// before the run.
func TestRunner_LocalModeRetry_KeepsUserFiles(t *testing.T) {
	const (
		trackedFile = "README.md"
		lockFile    = "package-lock.json"
		userFile    = "notes/user.txt"
		agentFile   = "agent.txt"
		stateFile   = ".agent/private.md"
		edited      = "edited by the user\n"
		written     = "written before the run\n"
		agentText   = "written by the agent\n"
	)
	userFiles := map[string]string{trackedFile: edited, userFile: written}

	tests := []struct {
		name         string
		before       map[string]string // written before the run
		hideNewFiles bool              // status.showUntrackedFiles=no
		branch       string            // a task with a branch is not LocalMode
		backendFails bool
		gateFailures int
		wantSuccess  bool
		wantCalls    int
		wantAgent    bool // the file of the agent is there after the run
		checkPrompt  bool
	}{
		{name: "the backend fails", before: userFiles, backendFails: true, wantAgent: true},
		{name: "the gates fail once and then pass", before: userFiles, gateFailures: 1, wantSuccess: true, wantCalls: 2, wantAgent: true, checkPrompt: true},
		{name: "the gates always fail", before: userFiles, gateFailures: 100, wantCalls: 3, wantAgent: true},
		{name: "only an edit of a tracked lock file", before: map[string]string{lockFile: edited}, backendFails: true, wantAgent: true},
		{name: "only a new file that the git config hides", before: map[string]string{userFile: written}, hideNewFiles: true, backendFails: true, wantAgent: true},
		{name: "no change before the run", backendFails: true},
		{name: "only an untracked file below .agent", before: map[string]string{stateFile: written}, backendFails: true},
		{name: "a task with a branch and no worktree", branch: "pilot/GH-7285-direct", backendFails: true},
	}
	for _, tt := range tests {
		for _, useWorktree := range []bool{true, false} {
			if tt.branch != "" && useWorktree {
				continue // it would get a worktree
			}
			t.Run(fmt.Sprintf("%s/use_worktree=%t", tt.name, useWorktree), func(t *testing.T) {
				dir, _ := setupTestRepoWithRemote(t)
				writeFileT(t, dir, lockFile, "{}\n")
				runGit(t, dir, "add", lockFile)
				runGit(t, dir, "commit", "-m", "add the lock file")
				runGit(t, dir, "push", "origin", "HEAD:main")
				if tt.hideNewFiles {
					runGit(t, dir, "config", "status.showUntrackedFiles", "no")
				}
				for name, body := range tt.before {
					if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
						t.Fatal(err)
					}
					writeFileT(t, dir, name, body)
				}

				backend := &recordingRetryBackend{run: func(_ context.Context, _ int, opts ExecuteOptions) (*BackendResult, error) {
					if err := os.WriteFile(filepath.Join(opts.ProjectPath, agentFile), []byte(agentText), 0o644); err != nil {
						return nil, err
					}
					if tt.backendFails {
						return nil, errors.New("synthetic backend failure")
					}
					return &BackendResult{Success: true, Output: "done"}, nil
				}}
				runner := NewRunnerWithBackend(backend)
				runner.config = &BackendConfig{UseWorktree: boolPtr(useWorktree)}
				runner.SetSkipPreflightChecks(true)
				runner.SetRecordingEnabled(false)
				checks := 0
				runner.SetQualityCheckerFactory(func(_, _, _ string) QualityChecker {
					return &failingFirstQualityChecker{calls: &checks, failures: tt.gateFailures}
				})

				ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				defer cancel()
				result, err := runner.Execute(ctx, &Task{
					ID:          "GH-7285",
					Title:       "a run in the directory of the user",
					Description: "Write the file of the agent",
					ProjectPath: dir,
					Branch:      tt.branch,
					LocalMode:   tt.branch == "",
				})
				if got := err == nil && result != nil && result.Success; got != tt.wantSuccess {
					t.Fatalf("success = %v, want %v (result %+v, error %v)", got, tt.wantSuccess, result, err)
				}
				if backend.callCount() == 0 {
					t.Fatal("the backend did not run")
				}
				if tt.wantCalls != 0 && backend.callCount() != tt.wantCalls {
					t.Errorf("backend calls = %d, want %d", backend.callCount(), tt.wantCalls)
				}

				for name, body := range tt.before {
					if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != body {
						t.Errorf("the change of the user in %s is lost: %q, %v", name, got, err)
					}
				}
				if _, err := os.Stat(filepath.Join(dir, agentFile)); (err == nil) != tt.wantAgent {
					t.Errorf("the file of the agent is there: %v, want %v", err == nil, tt.wantAgent)
				}

				if tt.checkPrompt {
					prompt := backend.recordedPrompts()[1]
					for _, want := range []string{"synthetic gate failure", "Do NOT run `git reset`, `git checkout`, `git restore`, `git clean` or `git stash`", "Write the file of the agent"} {
						if !strings.Contains(prompt, want) {
							t.Errorf("the retry prompt does not hold %q:\n%s", want, prompt)
						}
					}
					for _, forbidden := range []string{"DELETE your previous approach", "HEAD~1", "approach FAILED", "same strategy", "git log"} {
						if strings.Contains(prompt, forbidden) {
							t.Errorf("the retry prompt holds %q:\n%s", forbidden, prompt)
						}
					}
					if strings.Contains(strings.ToLower(prompt), "commit") {
						t.Errorf("the retry prompt of a LocalMode task speaks of a commit:\n%s", prompt)
					}
				}
			})
		}
	}

	t.Run("createSubtasks copies the field to each subtask", func(t *testing.T) {
		decomposer := NewTaskDecomposer(&DecomposeConfig{Enabled: true, MaxSubtasks: 5})
		for _, keep := range []bool{true, false} {
			parent := &Task{ID: "GH-7285", ProjectPath: "/test/project", LocalMode: true, keepWorkspace: keep}
			subtasks := decomposer.createSubtasks(parent, []string{"first part", "second part"}, "task")
			if len(subtasks) != 2 {
				t.Fatalf("got %d subtasks, want 2", len(subtasks))
			}
			for _, subtask := range subtasks {
				if subtask.keepWorkspace != keep {
					t.Errorf("%s: keepWorkspace = %v, want %v", subtask.ID, subtask.keepWorkspace, keep)
				}
				if subtask.LocalMode {
					t.Errorf("%s: LocalMode is copied", subtask.ID)
				}
			}
		}
	})
}

// mutation pin: the pre-push lint gate of runner.go without !task.LocalMode or without !task.keepWorkspace -> this test fails
//
// TestRunner_LocalMode_NoLintAmend (GH-7292): the lint fix amends the last
// commit with all changes of the directory. A LocalMode task and a task with
// keepWorkspace leave the last commit as it is; the lint gate still runs for
// another task.
func TestRunner_LocalMode_NoLintAmend(t *testing.T) {
	const edited = "edited by the user\n"
	tests := []struct {
		name     string
		task     Task
		wantLint bool
	}{
		{"a LocalMode task", Task{LocalMode: true}, false},
		{"a subtask with keepWorkspace", Task{keepWorkspace: true}, false},
		{"another task", Task{}, true},
	}
	for _, tt := range tests {
		for _, userEdit := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s/user_edit=%t", tt.name, userEdit), func(t *testing.T) {
				dir, _ := setupTestRepoWithRemote(t)
				writeFileT(t, dir, "go.mod", "module example.com/lint\n\ngo 1.21\n")
				runGit(t, dir, "add", "go.mod")
				runGit(t, dir, "commit", "-m", "the last commit of the user")
				headBefore := gitOutput(t, dir, "rev-parse", "HEAD")
				if userEdit {
					writeFileT(t, dir, "README.md", edited)
				}
				lintOut := mockLintFixWrites(t)
				setRunAsStateForTest(t, nil, "")

				backend := &recordingRetryBackend{run: func(context.Context, int, ExecuteOptions) (*BackendResult, error) {
					return &BackendResult{Success: true, Output: "done"}, nil
				}}
				runner := NewRunnerWithBackend(backend)
				runner.config = &BackendConfig{UseWorktree: boolPtr(false), PrePushLint: boolPtr(true)}
				runner.SetSkipPreflightChecks(true)
				runner.SetRecordingEnabled(false)

				ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
				defer cancel()
				task := tt.task
				task.ID, task.Title, task.Description = "GH-7292", "a local run", "Read the files"
				task.ProjectPath, task.SkipQualityGates = dir, true
				result, err := runner.Execute(ctx, &task)
				if err != nil || result == nil || !result.Success {
					t.Fatalf("result = %+v, error = %v, want success", result, err)
				}

				_, statErr := os.Stat(filepath.Join(lintOut, "fixed"))
				if got := statErr == nil; got != tt.wantLint {
					t.Errorf("the lint fix ran: %v, want %v", got, tt.wantLint)
				}
				headAfter := gitOutput(t, dir, "rev-parse", "HEAD")
				if amended := headAfter != headBefore; amended != tt.wantLint {
					t.Errorf("the last commit is amended: %v, want %v", amended, tt.wantLint)
				}
				if userEdit {
					if got, err := os.ReadFile(filepath.Join(dir, "README.md")); err != nil || string(got) != edited {
						t.Errorf("the change of the user is lost: %q, %v", got, err)
					}
				}
			})
		}
	}
}

// mutation pin: the epic condition of runner.go without !task.LocalMode -> this test fails
//
// TestRunner_LocalModeEpic_NoSubIssues (GH-7292): the epic block creates
// sub-issues, branches and pull requests on GitHub. A LocalMode task with the
// text of an epic does not go into it: it runs one time in the directory, and a
// failed run keeps the edit of the user. A task with no LocalMode still goes
// into it.
func TestRunner_LocalModeEpic_NoSubIssues(t *testing.T) {
	const edited = "edited by the user\n"
	for _, local := range []bool{true, false} {
		t.Run(fmt.Sprintf("local=%t", local), func(t *testing.T) {
			dir, _ := setupTestRepoWithRemote(t)
			if local {
				writeFileT(t, dir, "README.md", edited)
			}

			var runDir string
			backend := &recordingRetryBackend{run: func(_ context.Context, _ int, opts ExecuteOptions) (*BackendResult, error) {
				runDir = opts.ProjectPath
				return nil, errors.New("synthetic backend failure")
			}}
			runner := NewRunnerWithBackend(backend)
			runner.config = &BackendConfig{UseWorktree: boolPtr(false)}
			runner.SetSkipPreflightChecks(true)
			runner.SetRecordingEnabled(false)
			planned := 0
			runner.planEpicFn = func(context.Context, *Task, string) (*EpicPlan, error) {
				planned++
				if local {
					t.Error("planEpicFn is called for a LocalMode task")
				}
				return nil, errors.New("synthetic planning failure")
			}

			task := &Task{
				ID:          "GH-7292",
				Title:       "[epic] a large run",
				Description: "Change two packages",
				ProjectPath: dir,
				LocalMode:   local,
			}
			if !DetectComplexity(task).IsEpic() {
				t.Fatal("the text of the task is not an epic")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			result, err := runner.Execute(ctx, task)
			if err == nil && result != nil && result.Success {
				t.Fatalf("result = %+v, want a failed run", result)
			}

			if !local {
				if planned != 1 {
					t.Errorf("planEpicFn calls = %d, want 1", planned)
				}
				return
			}
			if backend.callCount() != 1 || runDir != dir {
				t.Errorf("backend calls = %d in %q, want 1 in %q", backend.callCount(), runDir, dir)
			}
			if got, err := os.ReadFile(filepath.Join(dir, "README.md")); err != nil || string(got) != edited {
				t.Errorf("the change of the user is lost: %q, %v", got, err)
			}
		})
	}
}

// mutation pin: keepSubtasksOffGitHub without the no-decompose label -> this test fails
//
// TestRunner_LocalModeEpic_SubtasksNoSubIssues (GH-7292): a LocalMode task that
// the decomposer splits in the process has subtasks with no LocalMode and with
// the title of the parent in their text. They do not go into the epic block.
func TestRunner_LocalModeEpic_SubtasksNoSubIssues(t *testing.T) {
	dir, _ := setupTestRepoWithRemote(t)
	backend := &recordingRetryBackend{run: func(context.Context, int, ExecuteOptions) (*BackendResult, error) {
		return &BackendResult{Success: true, Output: "done"}, nil
	}}
	runner := NewRunnerWithBackend(backend)
	runner.config = &BackendConfig{UseWorktree: boolPtr(false)}
	runner.SetSkipPreflightChecks(true)
	runner.SetRecordingEnabled(false)
	runner.EnableDecomposition(&DecomposeConfig{Enabled: true, MinComplexity: "complex", MaxSubtasks: 5})
	runner.planEpicFn = func(_ context.Context, task *Task, _ string) (*EpicPlan, error) {
		t.Errorf("planEpicFn is called for %s of a LocalMode task", task.ID)
		return nil, errors.New("synthetic planning failure")
	}

	// `pilot task --local` sets the full text as the title and the description.
	// Five of the phases start a line in the text of a subtask: an epic.
	text := "Phase 1\nPhase 2\nPhase 3\nPhase 4\nPhase 5\nPhase 6\n- [ ] read the first file\n- [ ] read the second file\n"
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	result, err := runner.Execute(ctx, &Task{
		ID:          "GH-7292",
		Title:       text,
		Description: text,
		ProjectPath: dir,
		LocalMode:   true,
	})
	if err != nil {
		t.Fatalf("result = %+v, error = %v", result, err)
	}
	prompts := strings.Join(backend.recordedPrompts(), "\n")
	for _, want := range []string{"Subtask 1 of 2", "Subtask 2 of 2"} {
		if !strings.Contains(prompts, want) {
			t.Errorf("no prompt holds %q", want)
		}
	}
}

// TestBuildRetryPrompt_KeepWorkspaceSubtask: a subtask of a LocalMode task has
// no LocalMode, so its previous attempt can be a commit and it is told so; the
// only sentence on a commit is the one at the end of the prompt (GH-7285).
func TestBuildRetryPrompt_KeepWorkspaceSubtask(t *testing.T) {
	t.Parallel()
	const last = "Commit the fix before you end.\n"
	task := &Task{ID: "GH-7285-1", Description: "Something to retry", keepWorkspace: true}
	prompt := NewRunner().buildRetryPrompt(task, "gate failed", 1, retryPromptContext{})
	for _, want := range []string{"`git log`", "Keep them.", last + "Work autonomously."} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the prompt does not hold %q:\n%s", want, prompt)
		}
	}
	if strings.Contains(strings.ToLower(strings.Replace(prompt, last, "", 1)), "commit") {
		t.Errorf("the text for keepWorkspace speaks of a commit:\n%s", prompt)
	}
}

// TestRunner_LocalModeRetry_MarkKeepWorkspace covers the directories in which
// git status fails, and the tasks whose field the runner does not change
// (GH-7285).
func TestRunner_LocalModeRetry_MarkKeepWorkspace(t *testing.T) {
	t.Parallel()
	repo := func(t *testing.T) string {
		dir, _ := setupTestRepoWithRemote(t)
		return dir
	}
	tests := []struct {
		name string
		dir  func(t *testing.T) string
		task Task
		want bool
	}{
		{"git status fails in a repository", func(t *testing.T) string {
			dir := repo(t)
			writeFileT(t, dir, ".git/index", "not an index")
			return dir
		}, Task{LocalMode: true}, true},
		{"no git repository", func(t *testing.T) string { return t.TempDir() }, Task{LocalMode: true}, false},
		{"true stays true", repo, Task{LocalMode: true, keepWorkspace: true}, true},
		{"a task that is not LocalMode", func(t *testing.T) string {
			dir := repo(t)
			writeFileT(t, dir, "new.txt", "new\n")
			return dir
		}, Task{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			NewRunner().markKeepWorkspace(context.Background(), &tt.task, tt.dir(t))
			if tt.task.keepWorkspace != tt.want {
				t.Errorf("keepWorkspace = %v, want %v", tt.task.keepWorkspace, tt.want)
			}
		})
	}
}
