package executor

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qf-studio/pilot/internal/executor/secretpatterns"
)

// GH-7306: a failed push counts as done only when the branch on the remote holds
// the commit of the run, and a repair takes a title only from an open or closed
// pull request of its own repository.

// TestPushFailureForgiven_NeedsTheCommitOfTheRun: only a remote head that is
// equal to the local HEAD makes a failed push a success.
//
// mutation pin: pushFailureForgiven returns RemoteBranchExists -> this test fails
func TestPushFailureForgiven_NeedsTheCommitOfTheRun(t *testing.T) {
	const branch = "pilot/GH-9"
	push := func(f *secretGateFixture) { f.run("push", "origin", branch) }
	tests := []struct {
		name    string
		setUp   func(f *secretGateFixture)
		pushErr error
		want    bool
	}{
		{"remote head is HEAD", push, os.ErrClosed, true},
		{"remote head is an older commit", func(f *secretGateFixture) {
			push(f)
			f.commit("fix.go", "package fix\n", "fix: repair")
		}, os.ErrClosed, false},
		{"branch is not on the remote", func(*secretGateFixture) {}, os.ErrClosed, false},
		{"remote cannot be read", func(f *secretGateFixture) {
			push(f)
			f.run("remote", "set-url", "origin", filepath.Join(f.local, "no-such-remote"))
		}, os.ErrClosed, false},
		{"local HEAD cannot be read", func(f *secretGateFixture) {
			push(f)
			f.run("checkout", "--orphan", "no-commit")
		}, os.ErrClosed, false},
		{"refused by the gate, remote head is HEAD", push, fmt.Errorf("gate: %w", secretpatterns.ErrPushRefused), false},
		{"gate cannot run, remote head is HEAD", push, &secretGateUnavailableError{err: os.ErrClosed}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newSecretGateFixture(t)
			f.commit("main.go", "package main\n", "feat: first")
			tt.setUp(f)
			if got := pushFailureForgiven(context.Background(), f.git, branch, tt.pushErr); got != tt.want {
				t.Errorf("pushFailureForgiven() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestPushFailed_HoldWithAnOlderRemoteHead: the hold of a branch whose push fails
// says so, also when the remote has the branch at an older commit.
func TestPushFailed_HoldWithAnOlderRemoteHead(t *testing.T) {
	setUpRepairGh(t, `echo "[]"`)
	f := newSecretGateFixture(t)
	f.commit("main.go", "package main\n", "feat: first")
	f.run("push", "origin", "pilot/GH-9")
	f.run("commit", "--amend", "-m", "feat: rewritten") // the push cannot fast-forward
	r := newSilentRunnerTask359()
	result := &ExecutionResult{TaskID: "GH-9"}
	task := &Task{ID: "GH-9", Title: "add feature", Branch: "pilot/GH-9", BaseBranch: "main", CreatePR: true}
	var preserve bool

	r.holdPushedBranch(context.Background(), task, f.git, result, r.log, "backend timeout", "", &preserve)

	if result.BranchPushed == nil || *result.BranchPushed {
		t.Errorf("BranchPushed = %v, want false: the remote holds only the older head", result.BranchPushed)
	}
	if !strings.HasPrefix(result.Error, "backend timeout (branch push also failed: ") {
		t.Errorf("Error = %q, want it to say that the push failed", result.Error)
	}
	if !preserve {
		t.Error("the worktree is not kept after a failed push of the hold")
	}
}

// remoteBranchHead is the head of the repair branch on the remote of dir.
func remoteBranchHead(t *testing.T, dir string) string {
	t.Helper()
	fields := strings.Fields(gitOutput(t, dir, "ls-remote", "origin", "refs/heads/"+repairBranch))
	if len(fields) == 0 {
		t.Fatalf("no branch %s on the remote", repairBranch)
	}
	return fields[0]
}

// wantRemoteFiles checks that the repair branch on the remote holds files.
func wantRemoteFiles(t *testing.T, dir string, files ...string) {
	t.Helper()
	runGit(t, dir, "fetch", "origin", "+refs/heads/"+repairBranch+":refs/test/remote")
	held := strings.Fields(gitOutput(t, dir, "ls-tree", "--name-only", "refs/test/remote"))
	for _, want := range files {
		found := false
		for _, name := range held {
			found = found || name == want
		}
		if !found {
			t.Errorf("the branch on the remote does not hold %s, it holds %v", want, held)
		}
	}
}

func (gh *repairGh) wantNoPR(t *testing.T, result *ExecutionResult) {
	t.Helper()
	if title, err := os.ReadFile(gh.created); err == nil {
		t.Errorf("a pull request was made: %q", title)
	}
	if result.Success || result.PRUrl != "" {
		t.Errorf("Success = %v, PRUrl = %q, want a failure with no pull request", result.Success, result.PRUrl)
	}
}

// moveMain puts one more commit on main, here and on the remote.
func moveMain(t *testing.T, dir string) {
	t.Helper()
	commitFiles(t, dir, "chore: main moves on", "main.go", "package main\n")
	runGit(t, dir, "push", "origin", "main")
}

func rebaseOnMain(t *testing.T, ws string) {
	t.Helper()
	runGit(t, ws, "fetch", "origin", "main")
	runGit(t, ws, "rebase", "origin/main")
}

// moveRemoteBranch puts a commit of somebody else on the repair branch of the
// remote and returns it. HEAD of ws does not change.
func moveRemoteBranch(t *testing.T, ws string) string {
	t.Helper()
	moved := strings.TrimSpace(gitOutput(t, ws, "commit-tree", "HEAD^{tree}", "-p", "HEAD", "-m", "fix: work of a person"))
	runGit(t, ws, "push", "origin", moved+":refs/heads/"+repairBranch)
	return moved
}

// TestRunner_RepairTitle_PushOfTheSalvageAfterARebase: the salvage of a repair
// whose session rebased the branch pushes the repair before it opens the pull
// request.
//
// mutation pin: git.Push in pushAndCreatePRAfterTimeout -> this test fails
func TestRunner_RepairTitle_PushOfTheSalvageAfterARebase(t *testing.T) {
	gh := setUpRepairGh(t, ghTitle(repairFirstTitle))
	dir, sha := repairRepo(t)
	moveMain(t, dir)

	result := repairSalvage(t, repairTask(dir, sha), true, func(ws string) { rebaseOnMain(t, ws) })

	if !result.Success || result.PRUrl == "" {
		t.Fatalf("result = %+v, want a salvaged pull request", result)
	}
	gh.wantTitle(t, repairNewTitle)
	wantRemoteFiles(t, dir, "main.go", "first.go", "repair.go")
}

// TestPushOfTheSalvage_RemoteBranchMoved: the salvage does not push over a commit
// that is not the head of the first pull request; the task is on hold.
func TestPushOfTheSalvage_RemoteBranchMoved(t *testing.T) {
	gh := setUpRepairGh(t, ghTitle(repairFirstTitle))
	dir, sha := repairRepo(t)
	moveMain(t, dir)
	var moved string

	result := repairSalvage(t, repairTask(dir, sha), true, func(ws string) {
		moved = moveRemoteBranch(t, ws)
		rebaseOnMain(t, ws)
	})

	gh.wantNoPR(t, result)
	if got := TerminalStatus(result); got != "needs_human" {
		t.Errorf("TerminalStatus = %q, want needs_human (error %q)", got, result.Error)
	}
	if got := remoteBranchHead(t, dir); got != moved {
		t.Errorf("head on the remote = %s, want it untouched at %s", got, moved)
	}
}

// repairSplit runs a split of the repair of the pull request with the head sha.
// before runs in the workspace before the commit of the first subtask.
func repairSplit(t *testing.T, dir, sha string, worktree bool, before func(ws string)) *ExecutionResult {
	t.Helper()
	path := dir
	if worktree {
		path = filepath.Join(t.TempDir(), "ws")
		runGit(t, dir, "worktree", "add", path, repairBranch)
	}
	parent := repairTask(dir, sha)
	parent.continuesFixPR = true // the answer of executeWithOptions
	subtasks := NewTaskDecomposer(DefaultDecomposeConfig()).createSubtasks(parent, []string{"one", "two"}, "task")
	runner := newSilentRunnerTask359()
	runner.executeFunc = func(_ context.Context, sub *Task) (*ExecutionResult, error) {
		if before != nil {
			before(path)
			before = nil
		}
		commitFiles(t, path, "fix: "+sub.ID, sub.ID+".go", "package sub\n")
		return &ExecutionResult{TaskID: sub.ID, Success: true, CommitSHA: strings.TrimSpace(gitOutput(t, path, "rev-parse", "HEAD"))}, nil
	}
	result, err := runner.executeDecomposedTask(context.Background(), parent, subtasks, path)
	if err != nil {
		t.Fatalf("executeDecomposedTask() error = %v", err)
	}
	return result
}

// TestRunner_RepairTitle_PushOfASplitTaskAfterARebase is the same for the parent
// of a split task.
//
// mutation pin: git.Push in finalizeDecomposedParentPR -> this test fails
func TestRunner_RepairTitle_PushOfASplitTaskAfterARebase(t *testing.T) {
	gh := setUpRepairGh(t, ghTitle(repairFirstTitle))
	dir, sha := repairRepo(t)
	moveMain(t, dir)

	result := repairSplit(t, dir, sha, true, func(ws string) { rebaseOnMain(t, ws) })

	if !result.Success || result.PRUrl == "" {
		t.Fatalf("result = %+v, want a pull request", result)
	}
	gh.wantTitle(t, repairNewTitle)
	wantRemoteFiles(t, dir, "main.go", "first.go", "GH-7289-1.go", "GH-7289-2.go")
}

// TestPushOfASplitTask_BranchCutAgain: a split task with no worktree cuts the
// branch from main, so a push over the first pull request would erase its commit.
// The task fails, and not as infra: the same run would end the same way.
//
// mutation pin: leasePushFixContinuation does not read task.continuesFixPR -> this test fails
func TestPushOfASplitTask_BranchCutAgain(t *testing.T) {
	gh := setUpRepairGh(t, ghTitle(repairFirstTitle))
	dir, sha := repairRepo(t)

	result := repairSplit(t, dir, sha, false, nil)

	gh.wantNoPR(t, result)
	if got := remoteBranchHead(t, dir); got != sha {
		t.Errorf("head on the remote = %s, want the first pull request at %s", got, sha)
	}
	if got := TerminalStatus(result); got != "failed" {
		t.Errorf("TerminalStatus = %q, want failed", got)
	}
	if !strings.HasPrefix(result.Error, "push failed after 1 attempt(s): ") {
		t.Errorf("Error = %q, want the one push that ran", result.Error)
	}
	if want := "does not start from footer SHA " + sha; !strings.Contains(result.Error, want) {
		t.Errorf("Error = %q, want %q", result.Error, want)
	}
}

// TestRunner_RepairTitle_StateOfTheFirstPR: the title of a merged pull request is
// in the release notes already, so the repair keeps its own.
//
// mutation pin: no check of the state MERGED in pullRequestTitle -> this test fails
func TestRunner_RepairTitle_StateOfTheFirstPR(t *testing.T) {
	const mergedLog = "The first pull request is merged"
	for _, tt := range []struct{ state, wantTitle string }{
		{"OPEN", repairNewTitle},
		{"CLOSED", repairNewTitle},
		{"MERGED", repairTodayTitle},
	} {
		t.Run(tt.state, func(t *testing.T) {
			gh := setUpRepairGh(t, fmt.Sprintf(`echo '{"state":%q,"title":%q}'`, tt.state, repairFirstTitle))
			dir, sha := repairRepo(t)

			logs := repairRun(t, repairTask(dir, sha), false, nil)

			gh.wantTitle(t, tt.wantTitle)
			gh.wantTitleReads(t, 1)
			if got := len(logLines(logs, "INFO", mergedLog)) > 0; got != (tt.state == "MERGED") {
				t.Errorf("line %q in the log = %v for the state %s:\n%s", mergedLog, got, tt.state, logs)
			}
			if strings.Contains(logs, repairWarning) {
				t.Errorf("a warning with a title that can be read:\n%s", logs)
			}
		})
	}
}

// TestRunner_RepairTitle_RepositoryOfTheFirstPR: gh gets the repository of the
// task, else the one of origin and not of upstream, or only the one of the daemon
// for an agent workspace.
//
// mutation pin: GetPRTitle does not give its repo to gh -> this test fails
// mutation pin: pullRequestTitle gives task.SourceRepo to GetPRTitle -> the cases with no repository in the task fail
func TestRunner_RepairTitle_RepositoryOfTheFirstPR(t *testing.T) {
	const onGitHub = "https://github.com/origin-owner/origin-repo.git"
	tests := []struct {
		name, sourceRepo string
		origin           string // "" for a clone with no origin
		daemon           bool
		wantRepo         string // "" for a call with no --repo
	}{
		{"repository of the task", "some-owner/some-repo", onGitHub, false, "some-owner/some-repo"},
		{"queue of the dispatcher", "", onGitHub, false, "origin-owner/origin-repo"},
		{"queue of the dispatcher, ssh", "", "git@github.com:origin-owner/origin-repo.git", false, "origin-owner/origin-repo"},
		{"origin on another host", "", "https://git.example.com/origin-owner/origin-repo.git", false, ""},
		{"repository of the task, origin on another host", "some-owner/some-repo", "https://git.example.com/some-owner/some-repo.git", false, ""},
		{"origin with no repository", "", "https://github.com/origin-owner", false, ""},
		{"no origin", "", "", false, ""},
		{"repository of the daemon", "some-owner/some-repo", handOverDaemonRemote, true, "daemon-owner/daemon-repo"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var git *GitOperations
			if tt.daemon {
				e := newHandOverPushEnv(t)
				wsGit(t, e.repo, "remote", "set-url", "origin", tt.origin)
				git = e.git
			} else {
				dir := retryRepo(t)
				runGit(t, dir, "remote", "add", "upstream", "https://github.com/upstream-owner/origin-repo.git")
				if tt.origin == "" {
					runGit(t, dir, "remote", "remove", "origin")
				} else {
					runGit(t, dir, "remote", "set-url", "origin", tt.origin)
				}
				git = NewGitOperations(dir)
			}
			gh := setUpRepairGh(t, ghTitle(repairFirstTitle))
			task := repairTask(git.ProjectPath(), "")
			task.SourceRepo = tt.sourceRepo
			task.continuesFixPR = true

			got := newSilentRunnerTask359().pullRequestTitle(context.Background(), task, git, slog.Default())
			if want := StripIssuePrefix(repairFirstTitle); got != want {
				t.Errorf("pullRequestTitle() = %q, want %q", got, want)
			}

			data, err := os.ReadFile(gh.views)
			if err != nil {
				t.Fatal(err)
			}
			var repos []string
			args := strings.Fields(string(data))
			for i, arg := range args {
				if arg == "--repo" && i+1 < len(args) {
					repos = append(repos, args[i+1])
				}
			}
			if got := strings.Join(repos, " "); got != tt.wantRepo {
				t.Errorf("--repo of gh = %q, want %q: %s", got, tt.wantRepo, data)
			}
		})
	}
}
