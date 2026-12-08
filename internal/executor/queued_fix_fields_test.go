package executor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// queuedViaRow runs task through the queue the way the daemon does: Begin saves
// the execution row, the worker reads it back and runs buildTaskFromExecution.
func queuedViaRow(t *testing.T, task *Task) *Task {
	t.Helper()
	store, cleanup := setupTestStore(t)
	defer cleanup()
	execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusQueued, 0)
	if err != nil {
		t.Fatalf("Begin: %v", err)
	}
	row, err := store.GetExecution(execID)
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	return buildTaskFromExecution(row)
}

// TestBuildTaskFromExecution_KeepsFixFields pins GH-6960: a fix ticket that
// waits in the queue keeps the pull request and the commit its footer names.
// Without them the worker's task started from the default branch and failed at
// the push, six times on a production host on 2026-12-08.
func TestBuildTaskFromExecution_KeepsFixFields(t *testing.T) {
	const fixSHA = "0123456789abcdef0123456789abcdef01234567"
	const holdSHA = "b57d141c0ffee0123456789abcdef0123456789a"
	tests := []struct {
		name         string
		task         *Task
		wantFromPR   int
		wantFixSHA   string
		wantContinue string
	}{
		{
			name:       "fix ticket keeps its pull request and commit",
			task:       &Task{ID: "GH-6960", ProjectPath: "/p", Branch: "pilot/GH-6953", FromPR: 6953, FixFromSHA: fixSHA},
			wantFromPR: 6953,
			wantFixSHA: fixSHA,
		},
		{
			name: "plain task has no fix field",
			task: &Task{ID: "GH-6961", ProjectPath: "/p", Branch: "pilot/GH-6961"},
		},
		{
			name:         "hold continuation keeps its sha and has no fix field",
			task:         &Task{ID: "GH-6962", ProjectPath: "/p", Branch: "pilot/GH-6962", ContinueBranchSHA: holdSHA},
			wantContinue: holdSHA,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := queuedViaRow(t, tt.task)
			if got.FromPR != tt.wantFromPR || got.FixFromSHA != tt.wantFixSHA || got.ContinueBranchSHA != tt.wantContinue {
				t.Errorf("rebuilt task (FromPR %d, FixFromSHA %q, ContinueBranchSHA %q), want (%d, %q, %q)",
					got.FromPR, got.FixFromSHA, got.ContinueBranchSHA, tt.wantFromPR, tt.wantFixSHA, tt.wantContinue)
			}
		})
	}
}

// fixRecordingBackend records the arguments of every Execute call and the HEAD
// of the working tree the first call ran in.
type fixRecordingBackend struct {
	mu    sync.Mutex
	calls []ExecuteOptions
	head  string
}

func (b *fixRecordingBackend) Name() string      { return "fix-recording" }
func (b *fixRecordingBackend) IsAvailable() bool { return true }

func (b *fixRecordingBackend) Execute(ctx context.Context, opts ExecuteOptions) (*BackendResult, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, opts)
	if b.head == "" {
		out, err := exec.CommandContext(ctx, "git", "-C", opts.ProjectPath, "rev-parse", "HEAD").Output()
		if err != nil {
			return nil, err
		}
		b.head = strings.TrimSpace(string(out))
	}
	return &BackendResult{Success: true, Output: "no changes made"}, nil
}

// TestQueuedFixTicket_FixContinuationBase pins GH-6960 at the runner: a fix
// ticket rebuilt from its queued row reaches the backend in a worktree cut from
// the head of the pull request branch, not from the default branch.
func TestQueuedFixTicket_FixContinuationBase(t *testing.T) {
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

	// The pull request branch: one commit past main, on origin only.
	const prBranch = "pilot/GH-6953"
	mainSHA := git("rev-parse", "HEAD")
	git("checkout", "-b", "pr-tmp")
	if err := os.WriteFile(filepath.Join(localRepo, "pr.txt"), []byte("pull request work"), 0o644); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("commit", "-m", "pull request work")
	prSHA := git("rev-parse", "HEAD")
	git("push", "origin", "pr-tmp:refs/heads/"+prBranch)
	git("checkout", "main")
	git("branch", "-D", "pr-tmp")
	if prSHA == mainSHA {
		t.Fatal("test setup: the pull request commit equals main")
	}

	task := queuedViaRow(t, &Task{
		ID:          "GH-6960",
		Title:       "fix the pull request",
		Description: "autopilot fix",
		ProjectPath: localRepo,
		Branch:      prBranch,
		CreatePR:    true,
		FromPR:      6953,
		FixFromSHA:  prSHA,
	})

	backend := &fixRecordingBackend{}
	runner := NewRunnerWithBackend(backend)
	runner.config = &BackendConfig{UseWorktree: boolPtr(true)}
	runner.SetSkipPreflightChecks(true)
	runner.SetRecordingEnabled(false)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	_, _ = runner.Execute(ctx, task)

	backend.mu.Lock()
	defer backend.mu.Unlock()
	if len(backend.calls) == 0 {
		t.Fatal("the backend was never called")
	}
	if got := backend.calls[0].FromPR; got != 6953 {
		t.Errorf("backend received FromPR %d, want 6953", got)
	}
	if backend.head != prSHA {
		t.Errorf("worktree HEAD = %q, want the pull request head %q (main is %q)", backend.head, prSHA, mainSHA)
	}
}
