package executor

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/procgroup"
)

// retryPathRecordingBackend records the ProjectPath of every Execute call so a
// test can assert which working tree a retry ran in. It always reports success
// but never creates a commit, which forces the runner's no-commit retry path.
type retryPathRecordingBackend struct {
	mu           sync.Mutex
	projectPaths []string
}

func (b *retryPathRecordingBackend) Name() string      { return "retry-path-recording" }
func (b *retryPathRecordingBackend) IsAvailable() bool { return true }

func (b *retryPathRecordingBackend) Execute(ctx context.Context, opts ExecuteOptions) (*BackendResult, error) {
	b.mu.Lock()
	b.projectPaths = append(b.projectPaths, opts.ProjectPath)
	b.mu.Unlock()
	return &BackendResult{Success: true, Output: "no changes made"}, nil
}

func (b *retryPathRecordingBackend) paths() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]string, len(b.projectPaths))
	copy(out, b.projectPaths)
	return out
}

// TestRunner_NoCommitRetry_RunsInWorktree is the TASK-323 regression guard.
//
// Before the fix both retry paths passed ProjectPath: task.ProjectPath, so a
// retry executed against the user's real repository instead of the isolated
// worktree — defeating worktree isolation AND guaranteeing the post-retry
// CountNewCommits (which inspects the worktree) always saw zero commits, so the
// retry could never clear a no_changes failure. With the fix the retry runs in
// the worktree (executionPath).
func TestRunner_NoCommitRetry_RunsInWorktree(t *testing.T) {
	localRepo, remoteRepo := setupTestRepoWithRemote(t)
	defer func() { _ = os.RemoveAll(localRepo) }()
	defer func() { _ = os.RemoveAll(remoteRepo) }()

	backend := &retryPathRecordingBackend{}
	runner := NewRunnerWithBackend(backend)
	runner.config = &BackendConfig{UseWorktree: boolPtr(true)} // enable worktree isolation
	runner.SetSkipPreflightChecks(true)                        // mock backend: skip env preflight
	runner.SetRecordingEnabled(false)

	task := &Task{
		ID:          "GH-323",
		Title:       "force a no-commit retry in worktree mode",
		Description: "the backend never commits, so the no-commit retry fires",
		ProjectPath: localRepo,
		Branch:      "pilot/GH-323", // Branch + CreatePR + !DirectCommit → worktree + no-commit retry
		CreatePR:    true,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Result is a no_changes failure (no commits ever produced) — we only care
	// about which path the retry executed in.
	_, _ = runner.Execute(ctx, task)

	paths := backend.paths()
	if len(paths) < 2 {
		t.Fatalf("expected >=2 backend calls (initial + no-commit retry), got %d: %v", len(paths), paths)
	}

	// The initial execution must run in the worktree (existing GH-936 guarantee).
	if !strings.Contains(paths[0], "pilot-worktree-") {
		t.Errorf("initial execution ProjectPath %q should be the isolated worktree", paths[0])
	}

	// TASK-323: the retry must ALSO run in the worktree, not task.ProjectPath.
	retryPath := paths[len(paths)-1]
	if retryPath == task.ProjectPath {
		t.Errorf("retry ran in task.ProjectPath %q; it must run in the worktree", task.ProjectPath)
	}
	if !strings.Contains(retryPath, "pilot-worktree-") {
		t.Errorf("retry ProjectPath %q should be the isolated worktree (contain 'pilot-worktree-')", retryPath)
	}
}

// commitAndRecordBackend records the ProjectPath of every Execute call and
// creates a real commit in that path, so the runner proceeds past the
// no-commit checks into the quality-gate loop.
type commitAndRecordBackend struct {
	retryPathRecordingBackend
	commits int
}

func (b *commitAndRecordBackend) Execute(ctx context.Context, opts ExecuteOptions) (*BackendResult, error) {
	b.mu.Lock()
	b.projectPaths = append(b.projectPaths, opts.ProjectPath)
	b.commits++
	n := b.commits
	b.mu.Unlock()

	fname := filepath.Join(opts.ProjectPath, fmt.Sprintf("change_%d.txt", n))
	if err := os.WriteFile(fname, []byte("x"), 0o644); err != nil {
		return nil, err
	}
	for _, args := range [][]string{{"add", "."}, {"commit", "-m", fmt.Sprintf("change %d", n)}} {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = opts.ProjectPath
		if out, err := cmd.CombinedOutput(); err != nil {
			return nil, fmt.Errorf("git %v: %v (%s)", args, err, out)
		}
	}
	return &BackendResult{Success: true, Output: "done"}, nil
}

// failingQualityChecker always fails with ShouldRetry so the quality-gate
// retry path fires.
type failingQualityChecker struct{}

func (c *failingQualityChecker) Check(_ context.Context) (*QualityOutcome, error) {
	return &QualityOutcome{
		Passed:        false,
		ShouldRetry:   true,
		RetryFeedback: "synthetic gate failure",
		Attempt:       1,
	}, nil
}

// TestRunner_QualityRetry_RunsInWorktree is the GH-3577 regression guard.
//
// Before the fix the quality-gate retry (and intent retry) passed
// ProjectPath: task.ProjectPath — the daemon's repo root — so retry workers
// executed outside the isolated worktree. Their fixes were invisible to the
// gate loop re-testing the worktree, making quality retries structurally
// unable to succeed, and the retry sessions ran loose in the user's real repo
// (the GH-3573 incident: a retry reimplemented the whole task in a foreign
// .claude/worktrees branch while gates kept failing against the worktree).
func TestRunner_QualityRetry_RunsInWorktree(t *testing.T) {
	localRepo, remoteRepo := setupTestRepoWithRemote(t)
	defer func() { _ = os.RemoveAll(localRepo) }()
	defer func() { _ = os.RemoveAll(remoteRepo) }()

	backend := &commitAndRecordBackend{}
	runner := NewRunnerWithBackend(backend)
	runner.config = &BackendConfig{UseWorktree: boolPtr(true)} // enable worktree isolation
	runner.SetSkipPreflightChecks(true)
	runner.SetRecordingEnabled(false)
	runner.SetQualityCheckerFactory(func(taskID, projectPath, _ string) QualityChecker {
		return &failingQualityChecker{}
	})

	task := &Task{
		ID:          "GH-3577",
		Title:       "force a quality-gate retry in worktree mode",
		Description: "gates always fail, so the quality retry fires",
		ProjectPath: localRepo,
		Branch:      "pilot/GH-3577",
		CreatePR:    true,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()

	// The task fails (gates never pass) — we only care which path every
	// backend invocation, including the quality retries, executed in.
	_, _ = runner.Execute(ctx, task)

	paths := backend.paths()
	if len(paths) < 2 {
		t.Fatalf("expected >=2 backend calls (initial + quality retry), got %d: %v", len(paths), paths)
	}
	for i, p := range paths {
		if p == task.ProjectPath {
			t.Errorf("backend call %d ran in task.ProjectPath %q; it must run in the worktree", i, p)
		}
		if !strings.Contains(p, "pilot-worktree-") {
			t.Errorf("backend call %d ProjectPath %q should be the isolated worktree (contain 'pilot-worktree-')", i, p)
		}
	}
}

// retryEditsRun is what one case of TestRunner_QualityRetry_CommitsEdits left.
type retryEditsRun struct {
	result *ExecutionResult
	alerts *recordingAlertProcessor
	local  string
	remote string
	branch string
	// heads and dirty are HEAD and the short status of the worktree at each
	// gate run.
	heads []string
	dirty []string
	// prompts are the prompts of the backend calls; steps is the order of the
	// backend calls ("session") and the gate runs ("gates").
	prompts []string
	steps   []string
	// afterRetry is the time from the end of the last retry to the end of the run.
	afterRetry time.Duration
}

// pushedFiles is the file list of the branch on the remote.
func (o *retryEditsRun) pushedFiles(t *testing.T) []string {
	t.Helper()
	return strings.Fields(gitOutput(t, o.remote, "ls-tree", "-r", "--name-only", o.branch))
}

// wantPushed checks the content of one file of the branch on the remote.
func (o *retryEditsRun) wantPushed(t *testing.T, file, want string) {
	t.Helper()
	if !slices.Contains(o.pushedFiles(t), file) {
		t.Errorf("the pushed branch does not hold %s, it holds %v", file, o.pushedFiles(t))
		return
	}
	if got := gitOutput(t, o.remote, "show", o.branch+":"+file); got != want {
		t.Errorf("%s on the pushed branch = %q, want %q", file, got, want)
	}
}

// wantSubjects checks the commits of the pushed branch that main does not have,
// the newest first, and that the run succeeded.
func (o *retryEditsRun) wantSubjects(t *testing.T, want ...string) {
	t.Helper()
	if !o.result.Success {
		t.Fatalf("the task failed: %s", o.result.Error)
	}
	got := strings.Split(strings.TrimSpace(gitOutput(t, o.remote, "log", "--format=%s", "main.."+o.branch)), "\n")
	if !slices.Equal(got, want) {
		t.Errorf("commits of the pushed branch = %q, want %q", got, want)
	}
}

// wantCommitFailure checks that the run failed on the commit of the retry
// edits: the text, the category, one gate run and no branch on the remote.
func (o *retryEditsRun) wantCommitFailure(t *testing.T, inError ...string) {
	t.Helper()
	if o.result.Success {
		t.Fatal("the task succeeded, want a failure")
	}
	for _, want := range append(inError, "the edits of the quality-gate retry could not be committed") {
		if !strings.Contains(o.result.Error, want) {
			t.Errorf("the error does not hold %q: %s", want, o.result.Error)
		}
	}
	if len(o.heads) != 1 {
		t.Errorf("%d gate runs, want no gate run after the failed commit", len(o.heads))
	}
	if refs := gitOutput(t, o.remote, "for-each-ref", "--format=%(refname:short)", "refs/heads"); strings.TrimSpace(refs) != "main" {
		t.Errorf("branches on the remote = %q, want only main", refs)
	}
	var categories []string
	o.alerts.mu.Lock()
	defer o.alerts.mu.Unlock()
	for _, e := range o.alerts.events {
		if e.Type == AlertEventTypeTaskFailed {
			categories = append(categories, e.Metadata["error_category"])
		}
	}
	if !slices.Equal(categories, []string{"commit_failed"}) {
		t.Errorf("categories of the task_failed alerts = %q, want one commit_failed", categories)
	}
}

// recoveryRefRe finds the recovery ref in the error of a task.
var recoveryRefRe = regexp.MustCompile(`refs/pilot-recovery/\S+`)

// wantRecoveryRef checks that the error of the run names a recovery ref of the
// clone, that the ref holds file with the content want, and that its commits
// above main are subjects, the newest first.
func (o *retryEditsRun) wantRecoveryRef(t *testing.T, file, want string, subjects ...string) {
	t.Helper()
	ref := recoveryRefRe.FindString(o.result.Error)
	if ref == "" {
		t.Fatalf("the error names no recovery ref: %s", o.result.Error)
	}
	if got := gitOutput(t, o.local, "show", ref+":"+file); got != want {
		t.Errorf("%s in %s = %q, want %q", file, ref, got, want)
	}
	got := strings.Split(strings.TrimSpace(gitOutput(t, o.local, "log", "--format=%s", "main.."+ref)), "\n")
	if !slices.Equal(got, subjects) {
		t.Errorf("commits of %s = %q, want %q", ref, got, subjects)
	}
}

// TestRunner_QualityRetry_CommitsEdits pins GH-7245: what a quality-gate retry
// leaves uncommitted is committed before the gates run again, so the pushed
// branch holds the code that passed them. The cases with a hook that refuses pin
// GH-7254: a refused commit loses no work.
//
// mutation pin: no call of commitRetryEdits -> the cases with a tracked file and with a new file fail
// mutation pin: stage with the path list of GitOperations.Commit -> the case with git rm fails
// mutation pin: take only new excluded paths out of the index -> the case with the tracked file below .agent fails
// mutation pin: runGitInGroup signals only git and not its group -> the cases with a hook that hangs fail
// mutation pin: commit after the gates pass -> the case that reads HEAD in the second gate run fails
// mutation pin: commitRetryEdits does not set result.CommitSHA -> the case with two retries and a refused push fails
// mutation pin: no second try of the commit -> the case with the hook that changes a file fails
// mutation pin: a refused commit ends the task with a retry left -> the case with the second file fails
// mutation pin: record the untracked files before the retry and not before the first session -> the case with the plain mv fails
// mutation pin: leave result.Outcome empty -> the case with "rate limit" fails
// mutation pin: no call of pinRetryEdits -> the case with the hook that always refuses fails
// mutation pin: no reset after the pin in direct mode -> the case in direct mode fails
// mutation pin: pinRetryEdits does not compare HEAD with base -> the cases with a rate limit and no edits left fail
// mutation pin: no call of unstageUntrackedAgentState -> the case with private.md fails
func TestRunner_QualityRetry_CommitsEdits(t *testing.T) {
	setUpFakeGhPRCreatePATH(t)

	const (
		first  = "feat: first session"
		retry  = "fix(GH-7245): quality gate retry 1"
		retry2 = "fix(GH-7245): quality gate retry 2"
		pinned = "wip(GH-7245): edits of the quality-gate retry that git refused"
		plan   = "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\n"
	)
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	// hangingHook starts a child in the background and waits for it.
	hangingHook := func(before string) map[string]string {
		return map[string]string{"pre-commit": before + "sleep 300 &\necho $! > '" + pidFile + "'\nwait\n"}
	}
	childPID := func(t *testing.T) int {
		t.Helper()
		raw, err := os.ReadFile(pidFile)
		if err != nil {
			t.Fatalf("the hook did not run: %v", err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil {
			t.Fatal(err)
		}
		return pid
	}
	wantHookEnded := func(t *testing.T, o *retryEditsRun, max time.Duration) {
		t.Helper()
		pid := childPID(t)
		o.wantCommitFailure(t, "README.md", "the limit of 3s was reached")
		if o.afterRetry > max {
			t.Errorf("the run ended %v after the retry, want at most %v", o.afterRetry, max)
		}
		if procgroup.Alive(pid) {
			_ = exec.Command("kill", "-9", strconv.Itoa(pid)).Run()
			t.Error("the child of the hook is still alive")
		}
		locks, err := filepath.Glob(filepath.Join(o.local, ".git", "worktrees", "*", "index.lock"))
		if err != nil {
			t.Fatal(err)
		}
		if len(locks) != 0 {
			t.Errorf("lock files left: %v", locks)
		}
	}
	editReadme := func(t *testing.T, wt string) {
		writeTestFile(t, filepath.Join(wt, "README.md"), "retry\n")
	}
	commitOwnFix := func(t *testing.T, wt string) {
		writeTestFile(t, filepath.Join(wt, "own.txt"), "own fix\n")
		runGit(t, wt, "add", "own.txt")
		runGit(t, wt, "commit", "-m", "fix: own commit")
	}

	wantNotKept := func(t *testing.T, o *retryEditsRun) {
		t.Helper()
		if got := TerminalStatus(o.result); got != "rate_limited" {
			t.Errorf("TerminalStatus = %q, want rate_limited", got)
		}
		if !strings.HasSuffix(o.result.Error, "the edits of the quality-gate retry are not kept") {
			t.Errorf("the error does not say that the edits are not kept: %s", o.result.Error)
		}
	}

	tests := []struct {
		name string
		// tracked are more files of main.
		tracked map[string]string
		// hooks are the hooks of the repository. The first session commits
		// without them.
		hooks map[string]string
		// dirtyClone are uncommitted files of the clone; Pilot copies the ones
		// below .agent into the worktree.
		dirtyClone map[string]string
		noBranch   bool
		// direct runs the task in the clone and not in a worktree.
		direct     bool
		refusePush bool
		limit      time.Duration
		// firstEdit are edits that the first session leaves uncommitted.
		firstEdit func(t *testing.T, wt string)
		// retries are the edits of the retries.
		retries []func(t *testing.T, wt string)
		// gateFailures is the number of gate runs that fail, 0: one for each retry.
		gateFailures int
		// rateLimited ends the last retry with a rate limit of the backend.
		rateLimited bool
		check       func(t *testing.T, o *retryEditsRun)
	}{
		{
			name:    "a tracked file",
			retries: []func(*testing.T, string){editReadme},
			check: func(t *testing.T, o *retryEditsRun) {
				o.wantSubjects(t, retry, first)
				o.wantPushed(t, "README.md", "retry\n")
				head := strings.TrimSpace(gitOutput(t, o.remote, "rev-parse", o.branch))
				if o.result.CommitSHA != head {
					t.Errorf("CommitSHA = %q, want the new commit %q", o.result.CommitSHA, head)
				}
				if o.result.QualityGates == nil || o.result.QualityGates.HeadSHA != head {
					t.Errorf("QualityGates = %+v, want the HeadSHA %q", o.result.QualityGates, head)
				}
			},
		},
		{
			name: "a new file",
			retries: []func(*testing.T, string){func(t *testing.T, wt string) {
				writeTestFile(t, filepath.Join(wt, "pkg", "new.txt"), "new\n")
			}},
			check: func(t *testing.T, o *retryEditsRun) {
				o.wantSubjects(t, retry, first)
				o.wantPushed(t, "pkg/new.txt", "new\n")
			},
		},
		{
			name:    "a file deleted with git rm and a changed file",
			tracked: map[string]string{"old.txt": "old\n"},
			retries: []func(*testing.T, string){func(t *testing.T, wt string) {
				runGit(t, wt, "rm", "-q", "old.txt")
				editReadme(t, wt)
			}},
			check: func(t *testing.T, o *retryEditsRun) {
				o.wantSubjects(t, retry, first)
				o.wantPushed(t, "README.md", "retry\n")
				if slices.Contains(o.pushedFiles(t), "old.txt") {
					t.Error("the pushed branch still holds old.txt")
				}
			},
		},
		{
			name:       "a tracked file below .agent that differs before the retry",
			tracked:    map[string]string{".agent/index.md": "committed\n"},
			dirtyClone: map[string]string{".agent/index.md": "changed in the clone\n"},
			retries:    []func(*testing.T, string){editReadme},
			check: func(t *testing.T, o *retryEditsRun) {
				if !strings.Contains(o.dirty[0], ".agent/index.md") {
					t.Fatalf("test setup: .agent/index.md does not differ before the retry: %q", o.dirty[0])
				}
				o.wantSubjects(t, retry, first)
				o.wantPushed(t, "README.md", "retry\n")
				o.wantPushed(t, ".agent/index.md", "committed\n")
			},
		},
		{
			name:       "a tracked file below .agent and a retry that commits its fix",
			tracked:    map[string]string{".agent/index.md": "committed\n"},
			dirtyClone: map[string]string{".agent/index.md": "changed in the clone\n"},
			retries:    []func(*testing.T, string){commitOwnFix},
			check: func(t *testing.T, o *retryEditsRun) {
				o.wantSubjects(t, "fix: own commit", first)
				o.wantPushed(t, ".agent/index.md", "committed\n")
			},
		},
		{
			name:    "package.json and the tracked lock file",
			tracked: map[string]string{"package.json": "{}\n", "package-lock.json": "{}\n"},
			retries: []func(*testing.T, string){func(t *testing.T, wt string) {
				writeTestFile(t, filepath.Join(wt, "package.json"), "{\"a\":1}\n")
				writeTestFile(t, filepath.Join(wt, "package-lock.json"), "{\"lock\":1}\n")
			}},
			check: func(t *testing.T, o *retryEditsRun) {
				o.wantSubjects(t, retry, first)
				o.wantPushed(t, "package.json", "{\"a\":1}\n")
				o.wantPushed(t, "package-lock.json", "{\"lock\":1}\n")
			},
		},
		{
			name:    "a tracked document moved into .agent",
			tracked: map[string]string{"docs/plan.md": "the plan\n", ".agent/index.md": "index\n"},
			retries: []func(*testing.T, string){func(t *testing.T, wt string) {
				runGit(t, wt, "mv", "docs/plan.md", ".agent/plan.md")
			}},
			check: func(t *testing.T, o *retryEditsRun) {
				o.wantSubjects(t, retry, first)
				o.wantPushed(t, ".agent/plan.md", "the plan\n")
				if slices.Contains(o.pushedFiles(t), "docs/plan.md") {
					t.Error("the pushed branch still holds docs/plan.md")
				}
			},
		},
		{
			name:    "the retry commits its own fix",
			retries: []func(*testing.T, string){commitOwnFix},
			check: func(t *testing.T, o *retryEditsRun) {
				o.wantSubjects(t, "fix: own commit", first)
				o.wantPushed(t, "own.txt", "own fix\n")
			},
		},
		{
			name: "only a file below .claude",
			retries: []func(*testing.T, string){func(t *testing.T, wt string) {
				writeTestFile(t, filepath.Join(wt, ".claude", "notes.md"), "notes\n")
			}},
			check: func(t *testing.T, o *retryEditsRun) {
				o.wantSubjects(t, first)
			},
		},
		{
			name:    "two retries, only the first one commits",
			retries: []func(*testing.T, string){commitOwnFix, editReadme},
			check: func(t *testing.T, o *retryEditsRun) {
				o.wantSubjects(t, "fix(GH-7245): quality gate retry 2", "fix: own commit", first)
				o.wantPushed(t, "own.txt", "own fix\n")
				o.wantPushed(t, "README.md", "retry\n")
				if head := strings.TrimSpace(gitOutput(t, o.remote, "rev-parse", o.branch)); o.result.CommitSHA != head {
					t.Errorf("CommitSHA = %q, want the head of the branch %q", o.result.CommitSHA, head)
				}
			},
		},
		{
			// A push that succeeds reads HEAD again; with a refused one the SHA
			// of the retry loop is the SHA of the result.
			name:       "two retries, only the first one commits, and the remote refuses the push",
			refusePush: true,
			retries:    []func(*testing.T, string){commitOwnFix, editReadme},
			check: func(t *testing.T, o *retryEditsRun) {
				if o.result.Success {
					t.Fatal("the task succeeded with a refused push")
				}
				if head := o.heads[len(o.heads)-1]; o.result.CommitSHA != head {
					t.Errorf("CommitSHA = %q, want the head of the branch %q", o.result.CommitSHA, head)
				}
			},
		},
		{
			name:    "a pre-commit hook changes a file and refuses the first try",
			hooks:   map[string]string{"pre-commit": "grep -q formatted README.md && exit 0\necho formatted >> README.md\nexit 1\n"},
			retries: []func(*testing.T, string){editReadme},
			check: func(t *testing.T, o *retryEditsRun) {
				o.wantSubjects(t, retry, first)
				o.wantPushed(t, "README.md", "retry\nformatted\n")
			},
		},
		{
			name:         "a pre-commit hook refuses until the next retry writes a second file",
			hooks:        map[string]string{"pre-commit": "test -e second.txt && exit 0\necho second.txt is missing\nexit 1\n"},
			gateFailures: 1,
			retries: []func(*testing.T, string){editReadme, func(t *testing.T, wt string) {
				writeTestFile(t, filepath.Join(wt, "second.txt"), "second\n")
			}},
			check: func(t *testing.T, o *retryEditsRun) {
				o.wantSubjects(t, retry2, first)
				o.wantPushed(t, "README.md", "retry\n")
				o.wantPushed(t, "second.txt", "second\n")
				if want := []string{"session", "gates", "session", "session", "gates"}; !slices.Equal(o.steps, want) {
					t.Errorf("steps = %q, want no gate run after the refused commit: %q", o.steps, want)
				}
				prompt := o.prompts[2]
				for _, want := range []string{"second.txt is missing", "Keep it.", "exercise the no_op decline contract"} {
					if !strings.Contains(prompt, want) {
						t.Errorf("the prompt after the refused commit does not hold %q:\n%s", want, prompt)
					}
				}
				if strings.Contains(prompt, "DELETE") {
					t.Errorf("the prompt after the refused commit tells the agent to delete its work:\n%s", prompt)
				}
			},
		},
		{
			name:         "a pre-commit hook always refuses",
			hooks:        map[string]string{"pre-commit": "echo refused by the hook\nexit 1\n"},
			gateFailures: 1,
			retries: []func(*testing.T, string){editReadme, func(t *testing.T, wt string) {
				writeTestFile(t, filepath.Join(wt, "README.md"), "second retry\n")
			}},
			check: func(t *testing.T, o *retryEditsRun) {
				o.wantCommitFailure(t, "README.md", "refused by the hook")
				o.wantRecoveryRef(t, "README.md", "second retry\n", pinned, first)
			},
		},
		{
			name:         "a pre-commit hook always refuses in direct mode",
			direct:       true,
			hooks:        map[string]string{"pre-commit": "echo refused by the hook\nexit 1\n"},
			gateFailures: 1,
			retries:      []func(*testing.T, string){editReadme, editReadme},
			check: func(t *testing.T, o *retryEditsRun) {
				o.wantCommitFailure(t, "README.md", "refused by the hook")
				// The reset before each retry takes the first commit away.
				o.wantRecoveryRef(t, "README.md", "retry\n", pinned)
				if got, want := headSHA(t, o.local), gitOutput(t, o.local, "rev-parse", "main"); got != want {
					t.Errorf("the task branch of the clone is at %s, want %s without the refused edits", got, want)
				}
				if got := gitOutput(t, o.local, "rev-parse", o.branch); got != headSHA(t, o.local) {
					t.Errorf("HEAD of the clone is not the task branch: %s", got)
				}
				// The reset removed the edits, so the prompt does not say to keep them.
				if prompt := o.prompts[2]; !strings.Contains(prompt, "refused by the hook") || strings.Contains(prompt, "Keep it.") {
					t.Errorf("the prompt of the second retry in direct mode:\n%s", prompt)
				}
			},
		},
		{
			name:         "a pre-commit hook prints rate limit after a long output and refuses",
			hooks:        map[string]string{"pre-commit": "printf 'start%09000d\\n' 0\necho rate limit\nexit 1\n"},
			gateFailures: 1,
			retries:      []func(*testing.T, string){editReadme, editReadme},
			check: func(t *testing.T, o *retryEditsRun) {
				o.wantCommitFailure(t, "rate limit")
				if got := TerminalStatus(o.result); got != "failed" {
					t.Errorf("TerminalStatus = %q, want failed", got)
				}
				if zeros := strings.Count(o.result.Error, "0"); zeros < 2900 || zeros > retryCommitMaxOutput {
					t.Errorf("the error holds %d characters of the long line, want the end of it only", zeros)
				}
			},
		},
		{
			name:         "a refused commit and then a rate limit of the backend",
			hooks:        map[string]string{"pre-commit": "echo refused by the hook\nexit 1\n"},
			gateFailures: 1,
			retries:      []func(*testing.T, string){editReadme, func(*testing.T, string) {}},
			rateLimited:  true,
			check: func(t *testing.T, o *retryEditsRun) {
				if got := TerminalStatus(o.result); got != "rate_limited" {
					t.Errorf("TerminalStatus = %q, want rate_limited", got)
				}
				if want := "retry execution failed: rate_limit: You've hit your limit; "; !strings.HasPrefix(o.result.Error, want) {
					t.Errorf("error = %q, want the prefix %q", o.result.Error, want)
				}
				o.wantRecoveryRef(t, "README.md", "retry\n", pinned, first)
			},
		},
		{
			// The reset before the second retry removed the refused edits.
			name:   "a refused commit and then a rate limit with no edits left in direct mode",
			direct: true,
			hooks:  map[string]string{"pre-commit": "exit 1\n"},
			firstEdit: func(t *testing.T, wt string) {
				runGit(t, wt, "update-ref", "refs/pilot-recovery/GH-7245", "HEAD") // Of an earlier run.
			},
			gateFailures: 1,
			retries:      []func(*testing.T, string){editReadme, func(*testing.T, string) {}},
			rateLimited:  true,
			check: func(t *testing.T, o *retryEditsRun) {
				wantNotKept(t, o)
				if got := strings.TrimSpace(gitOutput(t, o.local, "log", "-1", "--format=%s", "refs/pilot-recovery/GH-7245")); got != first {
					t.Errorf("the older recovery ref now holds %q, want %q", got, first)
				}
			},
		},
		{
			name:         "a refused commit and then a rate limit after the session took the edits back",
			hooks:        map[string]string{"pre-commit": "exit 1\n"},
			gateFailures: 1,
			retries: []func(*testing.T, string){editReadme, func(t *testing.T, wt string) {
				runGit(t, wt, "reset", "-q", "--hard")
			}},
			rateLimited: true,
			check:       wantNotKept,
		},
		{
			name:         "a refused commit and then a rate limit after the session committed the edits",
			hooks:        map[string]string{"pre-commit": "test -e second.txt\n"},
			gateFailures: 1,
			retries: []func(*testing.T, string){editReadme, func(t *testing.T, wt string) {
				writeTestFile(t, filepath.Join(wt, "second.txt"), "second\n")
				runGit(t, wt, "add", "README.md", "second.txt")
				runGit(t, wt, "commit", "-m", "fix: own commit")
			}},
			rateLimited: true,
			check: func(t *testing.T, o *retryEditsRun) {
				o.wantRecoveryRef(t, "README.md", "retry\n", "fix: own commit", first)
			},
		},
		{
			name:       "an untracked private file below .agent similar to a deleted document",
			tracked:    map[string]string{"docs/plan.md": plan, ".agent/index.md": "index\n"},
			dirtyClone: map[string]string{".agent/private.md": plan + "private\n"},
			retries: []func(*testing.T, string){func(t *testing.T, wt string) {
				runGit(t, wt, "rm", "-q", "docs/plan.md")
			}},
			check: func(t *testing.T, o *retryEditsRun) {
				if !strings.Contains(o.dirty[0], ".agent/private.md") {
					t.Fatalf("test setup: .agent/private.md is not in the worktree: %q", o.dirty[0])
				}
				o.wantSubjects(t, retry, first)
				for _, file := range []string{".agent/private.md", "docs/plan.md"} {
					if slices.Contains(o.pushedFiles(t), file) {
						t.Errorf("the pushed branch holds %s", file)
					}
				}
			},
		},
		{
			name:    "a document that the first session moved into .agent with a plain mv",
			tracked: map[string]string{"docs/plan.md": plan, ".agent/index.md": "index\n"},
			firstEdit: func(t *testing.T, wt string) {
				if err := os.Rename(filepath.Join(wt, "docs", "plan.md"), filepath.Join(wt, ".agent", "plan.md")); err != nil {
					t.Fatal(err)
				}
			},
			retries: []func(*testing.T, string){editReadme},
			check: func(t *testing.T, o *retryEditsRun) {
				o.wantSubjects(t, retry, first)
				o.wantPushed(t, ".agent/plan.md", plan)
				if slices.Contains(o.pushedFiles(t), "docs/plan.md") {
					t.Error("the pushed branch still holds docs/plan.md")
				}
			},
		},
		{
			// The second retry hangs at once, so only the prompt of the second
			// retry quotes the first refusal.
			name:         "a pre-commit hook changes a file and hangs on the second try",
			hooks:        map[string]string{"pre-commit": "grep -q formatted README.md || { echo formatted >> README.md; echo refused by the hook; exit 1; }\n" + hangingHook("")["pre-commit"]},
			limit:        3 * time.Second,
			gateFailures: 1,
			retries:      []func(*testing.T, string){editReadme, func(*testing.T, string) {}},
			check: func(t *testing.T, o *retryEditsRun) {
				wantHookEnded(t, o, 3*time.Second+2*procgroup.DefaultWaitDelay)
				for _, want := range []string{"the limit of 3s was reached", "refused by the hook"} {
					if !strings.Contains(o.prompts[2], want) {
						t.Errorf("the prompt of the second retry does not hold %q:\n%s", want, o.prompts[2])
					}
				}
			},
		},
		{
			name:         "a pre-commit hook hangs",
			hooks:        hangingHook(""),
			limit:        3 * time.Second,
			gateFailures: 1,
			retries:      []func(*testing.T, string){editReadme, editReadme},
			check: func(t *testing.T, o *retryEditsRun) {
				// Less than the limit and the wait delay: SIGTERM ends the group.
				wantHookEnded(t, o, 3*time.Second+procgroup.DefaultWaitDelay-500*time.Millisecond)
			},
		},
		{
			name:         "a pre-commit hook hangs and ignores SIGTERM",
			hooks:        hangingHook("trap '' TERM\n"),
			limit:        3 * time.Second,
			gateFailures: 1,
			retries:      []func(*testing.T, string){editReadme, editReadme},
			check: func(t *testing.T, o *retryEditsRun) {
				wantHookEnded(t, o, 3*time.Second+2*procgroup.DefaultWaitDelay)
			},
		},
		{
			name:    "a post-commit hook leaves a child that holds the output",
			hooks:   map[string]string{"post-commit": "sleep 300 &\necho $! > '" + pidFile + "'\n"},
			retries: []func(*testing.T, string){editReadme},
			check: func(t *testing.T, o *retryEditsRun) {
				_ = exec.Command("kill", "-9", strconv.Itoa(childPID(t))).Run()
				o.wantSubjects(t, retry, first)
				o.wantPushed(t, "README.md", "retry\n")
			},
		},
		{
			name:     "a task with no branch",
			noBranch: true,
			retries:  []func(*testing.T, string){editReadme},
			check: func(t *testing.T, o *retryEditsRun) {
				if len(o.heads) != 2 {
					t.Fatalf("%d gate runs, want 2", len(o.heads))
				}
				// The short SHA of the output of the first session. HEAD is the
				// base here: without a worktree the retry starts with a reset.
				if got := o.result.CommitSHA; got != o.heads[0][:7] {
					t.Errorf("CommitSHA = %q, want %q as before", got, o.heads[0][:7])
				}
			},
		},
		{
			name:    "the commit exists before the second gate run",
			retries: []func(*testing.T, string){editReadme},
			check: func(t *testing.T, o *retryEditsRun) {
				if len(o.heads) != 2 {
					t.Fatalf("%d gate runs, want 2", len(o.heads))
				}
				if o.heads[1] == o.heads[0] {
					t.Error("HEAD at the second gate run is the commit that failed")
				}
				// Pilot itself leaves .claude in the worktree.
				if strings.Contains(o.dirty[1], "README.md") {
					t.Errorf("the edit is not committed at the second gate run: %q", o.dirty[1])
				}
				if head := strings.TrimSpace(gitOutput(t, o.remote, "rev-parse", o.branch)); o.heads[1] != head {
					t.Errorf("HEAD at the second gate run = %q, want the pushed head %q", o.heads[1], head)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_ = os.Remove(pidFile)
			local, remote := setupTestRepoWithRemote(t)
			if len(tt.tracked) > 0 {
				for file, content := range tt.tracked {
					writeTestFile(t, filepath.Join(local, file), content)
				}
				runGit(t, local, "add", "-A")
				runGit(t, local, "commit", "-m", "tracked files")
				runGit(t, local, "push", "origin", "main")
			}
			for file, content := range tt.dirtyClone {
				writeTestFile(t, filepath.Join(local, file), content)
			}
			writeHook := func(gitDir, name, body string) {
				hook := filepath.Join(gitDir, "hooks", name)
				writeTestFile(t, hook, "#!/bin/sh\n"+body)
				if err := os.Chmod(hook, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for name, body := range tt.hooks {
				writeHook(filepath.Join(local, ".git"), name, body)
			}
			if tt.refusePush {
				writeHook(remote, "pre-receive", "exit 1\n")
			}

			o := &retryEditsRun{alerts: &recordingAlertProcessor{}, local: local, remote: remote, branch: "pilot/GH-7245"}
			var wt string
			var retryEnd time.Time
			backend := &ctxRespectingBackend{run: func(_ context.Context, call int, opts ExecuteOptions) (*BackendResult, error) {
				wt = opts.ProjectPath
				o.prompts = append(o.prompts, opts.Prompt)
				o.steps = append(o.steps, "session")
				if call > 1+len(tt.retries) {
					return nil, fmt.Errorf("the case has no retry %d", call-1)
				}
				if call > 1 {
					tt.retries[call-2](t, wt)
					retryEnd = time.Now()
					if tt.rateLimited && call == 1+len(tt.retries) {
						return nil, &ClaudeCodeError{Type: ErrorTypeRateLimit, Message: "You've hit your limit"}
					}
					return &BackendResult{Success: true, Output: "fixed"}, nil
				}
				writeTestFile(t, filepath.Join(wt, "feature.txt"), "feature\n")
				runGit(t, wt, "add", "feature.txt")
				runGit(t, wt, "-c", "core.hooksPath=/dev/null", "commit", "-m", first)
				if tt.firstEdit != nil {
					tt.firstEdit(t, wt)
				}
				opts.EventHandler(BackendEvent{
					Type:       EventTypeToolResult,
					ToolResult: fmt.Sprintf("[%s %s] %s", o.branch, strings.TrimSpace(headSHA(t, wt))[:7], first),
				})
				return &BackendResult{Success: true, Output: "done"}, nil
			}}
			checker := &gh5718Checker{fn: func(call int) (*QualityOutcome, error) {
				o.heads = append(o.heads, strings.TrimSpace(headSHA(t, wt)))
				o.dirty = append(o.dirty, strings.TrimSpace(gitOutput(t, wt, "status", "--porcelain")))
				o.steps = append(o.steps, "gates")
				if call <= cmp.Or(tt.gateFailures, len(tt.retries)) {
					return &QualityOutcome{ShouldRetry: true, RetryFeedback: "synthetic gate failure", Attempt: 1}, nil
				}
				return &QualityOutcome{Passed: true}, nil
			}}

			runner := newGH4964Runner(backend)
			runner.config.UseWorktree = boolPtr(!tt.direct)
			runner.SetAlertProcessor(o.alerts)
			runner.retryCommitTimeout = tt.limit
			runner.SetQualityCheckerFactory(func(string, string, string) QualityChecker { return checker })
			task := newGH4964Task("GH-7245", o.branch, local)
			if tt.noBranch {
				task.Branch = ""
			}

			ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
			defer cancel()
			result, err := runner.Execute(ctx, task)
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}
			if got, want := backend.callCount(), 1+len(tt.retries); got != want {
				t.Fatalf("%d backend calls, want %d (error of the task: %q)", got, want, result.Error)
			}
			if !tt.noBranch && !tt.direct && !strings.Contains(wt, "pilot-worktree-") {
				t.Fatalf("the retry ran in %q, want a worktree", wt)
			}
			o.result, o.afterRetry = result, time.Since(retryEnd)
			tt.check(t, o)
		})
	}
}

// TestQualityRetry_PathsToUnstage pins GH-7254: a move into .agent stays
// complete only with a record of the untracked files before the first session.
func TestQualityRetry_PathsToUnstage(t *testing.T) {
	t.Parallel()
	const intoAgent = "R090\x00docs/plan.md\x00.agent/plan.md\x00"
	tests := []struct {
		name       string
		nameStatus string
		recorded   bool
		want       []string
	}{
		{"a move into .agent", intoAgent, true, nil},
		{"no record", intoAgent, false, []string{"docs/plan.md", ".agent/plan.md"}},
		{"a move out of .agent with no record", "R100\x00.agent/plan.md\x00docs/plan.md\x00", false, nil},
		{"a move inside .agent", "R100\x00.agent/a.md\x00.agent/b.md\x00", true, []string{".agent/a.md", ".agent/b.md"}},
		{"a move of code with no record", "R100\x00a.go\x00b.go\x00M\x00c.go\x00", false, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := pathsToUnstage(tt.nameStatus, tt.recorded); !slices.Equal(got, tt.want) {
				t.Errorf("pathsToUnstage = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestQualityRetry_MoveIntoAgentWithPrivateFile pins GH-7257: the commit holds
// both sides of a move into .agent and no private file, also when a private
// file is more similar to the deleted document than the moved one.
//
// mutation pin: a private file more similar than the moved one hides the move into .agent -> this test fails
func TestQualityRetry_MoveIntoAgentWithPrivateFile(t *testing.T) {
	const plan = "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\n"
	for _, moved := range []bool{true, false} {
		t.Run(fmt.Sprintf("moved=%v", moved), func(t *testing.T) {
			local, _ := setupTestRepoWithRemote(t)
			ctx := context.Background()
			git := NewGitOperations(local)
			writeTestFile(t, filepath.Join(local, "docs", "plan.md"), plan)
			runGit(t, local, "add", "-A")
			runGit(t, local, "commit", "-m", "tracked files")
			for _, file := range []string{"private.md", "private2.md"} {
				writeTestFile(t, filepath.Join(local, ".agent", file), plan) // The same text: git takes it first.
			}
			if err := git.recordUntrackedAgentState(ctx); err != nil {
				t.Fatal(err)
			}

			runGit(t, local, "rm", "-q", "docs/plan.md")
			want := []string{"D\tdocs/plan.md"}
			if moved {
				writeTestFile(t, filepath.Join(local, ".agent", "moved.md"), plan+"changed\n")
				want = []string{"A\t.agent/moved.md", "D\tdocs/plan.md"}
			}
			if err := git.commitWorkspaceEdits(ctx, "retry"); err != nil {
				t.Fatal(err)
			}

			got := strings.Split(strings.TrimSpace(gitOutput(t, local, "show", "--format=", "--name-status", "--no-renames", "HEAD")), "\n")
			if !slices.Equal(got, want) {
				t.Errorf("the commit holds %q, want %q", got, want)
			}
		})
	}
}

// failGitCommand puts a git first on PATH that fails, while the returned file
// exists, each command whose arguments match the shell pattern.
func failGitCommand(t *testing.T, pattern string) (flag string) {
	t.Helper()
	next, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not found")
	}
	dir := t.TempDir()
	flag = filepath.Join(t.TempDir(), "failing")
	writeTestFile(t, flag, "")
	wrapper := filepath.Join(dir, "git")
	writeTestFile(t, wrapper, fmt.Sprintf("#!/bin/sh\nif [ -e '%s' ]; then case \"$*\" in %s) echo made to fail >&2; exit 128;; esac; fi\nexec '%s' \"$@\"\n", flag, pattern, next))
	if err := os.Chmod(wrapper, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return flag
}

// TestRunner_QualityRetry_NoUntrackedRecord pins GH-7257: when the untracked
// files cannot be listed before the first session, there is one warning and the
// commit of the retry holds no side of a move into .agent.
//
// mutation pin: the error of the read of the untracked list is dropped, or gives an empty record -> this test fails
func TestRunner_QualityRetry_NoUntrackedRecord(t *testing.T) {
	setUpFakeGhPRCreatePATH(t)
	logs := captureLog(t)
	local, remote := setupTestRepoWithRemote(t)
	writeTestFile(t, filepath.Join(local, "docs", "plan.md"), "the plan\n")
	runGit(t, local, "add", "-A")
	runGit(t, local, "commit", "-m", "tracked files")
	runGit(t, local, "push", "origin", "main")
	failGitCommand(t, `*" status "*":(top).agent"*`)

	const first, branch = "feat: first session", "pilot/GH-7257"
	backend := &ctxRespectingBackend{run: func(_ context.Context, call int, opts ExecuteOptions) (*BackendResult, error) {
		wt := opts.ProjectPath
		if call == 1 {
			writeTestFile(t, filepath.Join(wt, "feature.txt"), "feature\n")
			runGit(t, wt, "add", "feature.txt")
			runGit(t, wt, "commit", "-m", first)
			return &BackendResult{Success: true, Output: "done"}, nil
		}
		writeTestFile(t, filepath.Join(wt, "README.md"), "retry\n")
		writeTestFile(t, filepath.Join(wt, ".agent", "plan.md"), "the plan\n")
		runGit(t, wt, "rm", "-q", "docs/plan.md")
		return &BackendResult{Success: true, Output: "fixed"}, nil
	}}
	runner := newGH4964Runner(backend)
	runner.log = slog.Default()
	runner.config.UseWorktree = boolPtr(true)
	checker := &gh5718Checker{fn: func(call int) (*QualityOutcome, error) {
		return &QualityOutcome{Passed: call > 1, ShouldRetry: call == 1, RetryFeedback: "synthetic gate failure", Attempt: 1}, nil
	}}
	runner.SetQualityCheckerFactory(func(string, string, string) QualityChecker { return checker })

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	result, err := runner.Execute(ctx, newGH4964Task("GH-7257", branch, local))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	o := &retryEditsRun{result: result, local: local, remote: remote, branch: branch}
	o.wantSubjects(t, "fix(GH-7257): quality gate retry 1", first)
	o.wantPushed(t, "README.md", "retry\n")
	o.wantPushed(t, "docs/plan.md", "the plan\n")
	if slices.Contains(o.pushedFiles(t), ".agent/plan.md") {
		t.Error("the pushed branch holds .agent/plan.md with no record of the private files")
	}
	warnings := logLines(logs.String(), "WARN", "will hold no move into .agent or .claude")
	if len(warnings) != 1 || !strings.Contains(warnings[0], "failed to list the untracked files") {
		t.Errorf("warnings about the record = %q, want one with the error", warnings)
	}
}

// TestRunner_QualityRetry_PinWithNoPreAttemptSHA pins GH-7257: a run in the
// clone whose pre-attempt SHA is not known is still a run in the clone, so the
// recovery ref holds the refused edits and the task branch does not.
//
// mutation pin: the direct flag of the pin comes from the pre-attempt SHA -> this test fails
func TestRunner_QualityRetry_PinWithNoPreAttemptSHA(t *testing.T) {
	for _, rateLimited := range []bool{false, true} {
		t.Run(fmt.Sprintf("rateLimited=%v", rateLimited), func(t *testing.T) {
			setUpFakeGhPRCreatePATH(t)
			logs := captureLog(t)
			local, remote := setupTestRepoWithRemote(t)
			hook := filepath.Join(local, ".git", "hooks", "pre-commit")
			writeTestFile(t, hook, "#!/bin/sh\nexit 1\n")
			if err := os.Chmod(hook, 0o755); err != nil {
				t.Fatal(err)
			}
			failing := failGitCommand(t, `*"rev-parse HEAD"`)

			const first, branch = "feat: first session", "pilot/GH-7257"
			var firstSHA string
			backend := &ctxRespectingBackend{run: func(_ context.Context, call int, opts ExecuteOptions) (*BackendResult, error) {
				if call == 1 {
					if err := os.Remove(failing); err != nil {
						return nil, err
					}
					writeTestFile(t, filepath.Join(local, "feature.txt"), "feature\n")
					runGit(t, local, "add", "feature.txt")
					runGit(t, local, "commit", "--no-verify", "-m", first)
					firstSHA = headSHA(t, local)
					return &BackendResult{Success: true, Output: "done"}, nil
				}
				if call == 3 && rateLimited {
					return nil, &ClaudeCodeError{Type: ErrorTypeRateLimit, Message: "You've hit your limit"}
				}
				writeTestFile(t, filepath.Join(local, "README.md"), "retry\n")
				return &BackendResult{Success: true, Output: "fixed"}, nil
			}}
			runner := newGH4964Runner(backend)
			runner.log = slog.Default()
			runner.SetQualityCheckerFactory(func(string, string, string) QualityChecker { return &failingQualityChecker{} })

			ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
			defer cancel()
			result, err := runner.Execute(ctx, newGH4964Task("GH-7257", branch, local))
			if err != nil {
				t.Fatalf("Execute: %v", err)
			}

			if warnings := logLines(logs.String(), "WARN", "Failed to capture pre-attempt commit SHA"); len(warnings) != 1 {
				t.Fatalf("test setup: warnings about the pre-attempt SHA = %q, want one", warnings)
			}
			if got := strings.HasPrefix(result.Error, "retry execution failed: rate_limit"); got != rateLimited {
				t.Errorf("error = %q, want one of the backend: %v", result.Error, rateLimited)
			}
			o := &retryEditsRun{result: result, local: local, remote: remote, branch: branch}
			o.wantRecoveryRef(t, "README.md", "retry\n", "wip(GH-7257): edits of the quality-gate retry that git refused", first)
			if got := gitOutput(t, local, "rev-parse", "refs/heads/"+branch); got != firstSHA {
				t.Errorf("the task branch of the clone is at %s, want the commit of the first session %s", strings.TrimSpace(got), firstSHA)
			}
		})
	}
}

// TestQualityRetry_PinInAgentWorkspace pins GH-7254 for an agent workspace: the
// recovery ref of the daemon's repository holds the refused edits also when an
// older hand-over of the run exists, and the text says so only then.
func TestQualityRetry_PinInAgentWorkspace(t *testing.T) {
	for _, failHandOver := range []bool{false, true} {
		t.Run(fmt.Sprintf("failHandOver=%v", failHandOver), func(t *testing.T) {
			e := newHandOverPushEnv(t)
			ctx := context.Background()
			logs := captureLog(t)
			older := commitFile(t, e.ws, "a.txt", "one")
			if err := e.git.handOverTaskBranch(ctx, handOverTestTask); err != nil {
				t.Fatalf("handOverTaskBranch: %v", err)
			}
			writeTestFile(t, filepath.Join(e.ws, "a.txt"), "refused\n")
			if failHandOver {
				e.git.handOverBase = ""
			}

			text := NewRunner().pinRetryEdits(ctx, &Task{ID: handOverTestTask}, e.git, false, older, slog.Default())

			ref := recoveryRefName(handOverTestTask)
			head := wsGit(t, e.ws, "rev-parse", "HEAD")
			if head == older {
				t.Fatal("no commit with the edits in the workspace")
			}
			want, wantText := head, "are kept under "+ref
			if failHandOver {
				want, wantText = older, "are not kept"
				if warnings := logLines(logs.String(), "WARN", "The recovery ref does not hold the edits"); len(warnings) != 1 {
					t.Errorf("warnings about the ref = %q, want one", warnings)
				}
			}
			if got := wsGit(t, e.repo, "rev-parse", ref); got != want {
				t.Errorf("recovery ref = %s, want %s", got, want)
			}
			if !strings.HasSuffix(text, wantText) {
				t.Errorf("text = %q, want the end %q", text, wantText)
			}
		})
	}
}

// TestQualityRetry_PinWithNoCommit pins GH-7254: when the commit without hooks
// fails too, the recovery ref holds HEAD and the text does not name it as the
// place of the edits.
func TestQualityRetry_PinWithNoCommit(t *testing.T) {
	logs := captureLog(t)
	local, _ := setupTestRepoWithRemote(t)
	writeTestFile(t, filepath.Join(local, "README.md"), "refused\n")
	writeTestFile(t, filepath.Join(local, ".git", "index.lock"), "")
	head := headSHA(t, local)

	text := NewRunner().pinRetryEdits(context.Background(), &Task{ID: "GH-7254"}, NewGitOperations(local), true, strings.TrimSpace(head), slog.Default())

	if !strings.HasSuffix(text, "are not kept") {
		t.Errorf("text = %q, want that the edits are not kept", text)
	}
	if got := gitOutput(t, local, "rev-parse", recoveryRefName("GH-7254")); got != head {
		t.Errorf("recovery ref = %s, want HEAD %s", got, head)
	}
	if warnings := logLines(logs.String(), "WARN", "Could not commit the edits"); len(warnings) != 1 {
		t.Errorf("warnings about the commit = %q, want one", warnings)
	}
}

// headRecordingBackend records the worktree HEAD at the first Execute call, which
// is the base ref the worktree was cut from before any task commit exists.
type headRecordingBackend struct {
	retryPathRecordingBackend
	head string
}

func (b *headRecordingBackend) Execute(ctx context.Context, opts ExecuteOptions) (*BackendResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.projectPaths = append(b.projectPaths, opts.ProjectPath)
	if b.head == "" {
		out, err := exec.CommandContext(ctx, "git", "-C", opts.ProjectPath, "rev-parse", "HEAD").Output()
		if err != nil {
			return nil, err
		}
		b.head = strings.TrimSpace(string(out))
	}
	return &BackendResult{Success: true, Output: "no changes made"}, nil
}

// holdFooterRe reads the hold-meta footer the way the dispatcher does.
var holdFooterRe = regexp.MustCompile(`<!-- ` + PrePRHoldMetaMarker + ` branch:(\S+) sha:(\S+) source:(\d+) -->`)

// TestRetryWorktree_ContinuesHeldBranch pins GH-6233: a retry after a pre-PR hold
// builds its worktree from the branch the hold pushed. The branch and sha come
// out of a real hold comment's footer, so a hold that stops writing the footer
// fails here too.
func TestRetryWorktree_ContinuesHeldBranch(t *testing.T) {
	localRepo, remoteRepo := setupTestRepoWithRemote(t)
	defer func() { _ = os.RemoveAll(localRepo) }()
	defer func() { _ = os.RemoveAll(remoteRepo) }()

	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", localRepo}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	// The held branch: one commit past main, on origin only.
	mainSHA := git("rev-parse", "HEAD")
	git("checkout", "-b", "held-tmp")
	if err := os.WriteFile(filepath.Join(localRepo, "held.txt"), []byte("held work"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-m", "held work")
	holdSHA := git("rev-parse", "HEAD")
	git("push", "origin", "held-tmp:refs/heads/pilot/GH-6233")
	git("checkout", "main")
	git("branch", "-D", "held-tmp")
	if holdSHA == mainSHA {
		t.Fatal("test setup: the held commit equals main")
	}

	// What the hold wrote on the issue, and what the dispatcher reads back.
	pushed := true
	review := &PrePRReviewOutcome{
		Mode:    PrePRReviewModeEnforce,
		Verdict: PostMergeRequestChanges,
		Review:  &PostMergeReview{Verdict: PostMergeRequestChanges, Defects: holdDefects},
	}
	holdTask := &Task{ID: "GH-6233", Branch: "pilot/GH-6233"}
	comment := renderPrePRHoldComment(holdTask, review, &ExecutionResult{BranchPushed: &pushed}, holdSHA, "")
	m := holdFooterRe.FindStringSubmatch(comment)
	if m == nil {
		t.Fatalf("the hold comment carries no hold-meta footer:\n%s", comment)
	}

	// run queues the task the way the daemon does: the dispatcher saves it on the
	// execution row and the worker runs buildTaskFromExecution's rebuild, not the
	// task the handler built. A field that is not persisted never reaches the runner.
	run := func(t *testing.T, continueSHA string) (head string, runner *Runner, task *Task) {
		t.Helper()
		store, cleanup := setupTestStore(t)
		defer cleanup()
		queued := &Task{
			ID:                "GH-6233",
			Title:             "retry after a pre-PR hold",
			Description:       "continue the held branch",
			ProjectPath:       localRepo,
			Branch:            m[1],
			CreatePR:          true,
			ContinueBranchSHA: continueSHA,
		}
		execID, err := NewExecutionLifecycle(store).Begin(queued, ExecStatusQueued, 0)
		if err != nil {
			t.Fatalf("Begin: %v", err)
		}
		row, err := store.GetExecution(execID)
		if err != nil {
			t.Fatalf("GetExecution: %v", err)
		}
		task = buildTaskFromExecution(row)

		backend := &headRecordingBackend{}
		runner = NewRunnerWithBackend(backend)
		runner.config = &BackendConfig{UseWorktree: boolPtr(true)}
		runner.SetSkipPreflightChecks(true)
		runner.SetRecordingEnabled(false)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		_, _ = runner.Execute(ctx, task)
		backend.mu.Lock()
		defer backend.mu.Unlock()
		return backend.head, runner, task
	}

	t.Run("continuation starts at the hold sha, not a borrow", func(t *testing.T) {
		head, runner, task := run(t, m[2])
		if task.ContinueBranchSHA != m[2] {
			t.Fatalf("the task rebuilt from the execution row carries ContinueBranchSHA %q, want %q", task.ContinueBranchSHA, m[2])
		}
		if head != holdSHA {
			t.Errorf("worktree HEAD = %q, want the hold sha %q", head, holdSHA)
		}
		if runner.onBorrowedBranch(task) {
			t.Error("a hold continuation must not read as a borrowed branch: the retry has to be able to hold again")
		}
	})

	t.Run("without the continuation the worktree is cut from the default branch", func(t *testing.T) {
		_ = exec.Command("git", "-C", localRepo, "branch", "-D", "pilot/GH-6233").Run()
		head, _, _ := run(t, "")
		if head != mainSHA {
			t.Errorf("worktree HEAD = %q, want main %q", head, mainSHA)
		}
	})
}

// TestRetryWorktree_ContinuationRecordsNoInheritedHead pins GH-6233: a hold
// continuation re-picked at generation > 0 must not stamp the held head as an
// inherited head, since the lease push on it would replace the held work.
func TestRetryWorktree_ContinuationRecordsNoInheritedHead(t *testing.T) {
	tests := []struct {
		name        string
		continueSHA string
		want        string
	}{
		{"fresh re-pick inherits the stale head", "", "deadbeefcafe"},
		{"hold continuation records nothing", "b57d141c0ffee0123456789abcdef0123456789a", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()

			const taskID, projectPath = "GH-6233", "/project-gh-6233"
			priorID, err := NewExecutionLifecycle(store).Begin(&Task{ID: taskID, ProjectPath: projectPath}, ExecStatusRunning, 0)
			if err != nil {
				t.Fatalf("setup: generation 0 Begin failed: %v", err)
			}
			// "failed" rather than needs_human: the latter is a terminal completion
			// the dispatcher refuses to re-admit, and the re-arm that clears it is
			// not what this test exercises — only the generation > 0 re-pick is.
			if err := store.UpdateExecutionStatus(priorID, "failed", "earlier run"); err != nil {
				t.Fatalf("setup: mark failed: %v", err)
			}

			prev := staleBranchHeadProbe
			staleBranchHeadProbe = func(context.Context, string, string) string { return "deadbeefcafe" }
			defer func() { staleBranchHeadProbe = prev }()

			dispatcher := NewDispatcher(store, NewRunner(), nil)
			if err := dispatcher.Start(context.Background()); err != nil {
				t.Fatalf("failed to start dispatcher: %v", err)
			}
			defer dispatcher.Stop()

			task := &Task{ID: taskID, ProjectPath: projectPath, Branch: "pilot/" + taskID, ContinueBranchSHA: tt.continueSHA}
			execID, err := dispatcher.queueSingleTask(context.Background(), task)
			if err != nil || execID == "" {
				t.Fatalf("queueSingleTask = %q, %v, want a queued execution", execID, err)
			}
			exec, err := store.GetExecution(execID)
			if err != nil {
				t.Fatalf("GetExecution: %v", err)
			}
			if exec.InheritedHead != tt.want {
				t.Errorf("InheritedHead = %q, want %q", exec.InheritedHead, tt.want)
			}
			// What the worker runs is the rebuild, so neither field may be lost to it.
			rebuilt := buildTaskFromExecution(exec)
			if rebuilt.ContinueBranchSHA != tt.continueSHA || rebuilt.inheritedHeadSHA != tt.want {
				t.Errorf("rebuilt task (ContinueBranchSHA %q, inheritedHeadSHA %q), want (%q, %q)",
					rebuilt.ContinueBranchSHA, rebuilt.inheritedHeadSHA, tt.continueSHA, tt.want)
			}
		})
	}
}
