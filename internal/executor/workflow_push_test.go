package executor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qf-studio/pilot/internal/executor/secretpatterns"
)

// GH-7326: a push that GitHub refuses because of a workflow file ends the run as
// needs_human with a clear reason, after one push.

const (
	workflowTestFile     = ".github/workflows/ci.yml"
	workflowAppRefusal   = "refusing to allow a GitHub App to create or update workflow `" + workflowTestFile + "` without `workflows` permission"
	workflowPATRefusal   = "refusing to allow a Personal Access Token to create or update workflow `" + workflowTestFile + "` without `workflow` scope"
	workflowOAuthRefusal = "refusing to allow an OAuth App to create or update workflow `" + workflowTestFile + "` without `workflow` scope"
)

func TestWorkflowPushError(t *testing.T) {
	rejected := func(branch, reason string) string {
		return "To https://github.com/o/r.git\n ! [remote rejected] " + branch + " -> " + branch + " (" + reason + ")\nerror: failed to push some refs to 'https://github.com/o/r.git'\n"
	}
	const named = "push refused: GitHub does not let this token create or change the workflow file " + workflowTestFile
	const unnamed = "push refused: GitHub does not let this token create or change the workflow file"
	for _, tt := range []struct {
		name   string
		output string
		want   string // "" for no match
	}{
		{"GitHub App", rejected("pilot/GH-9", workflowAppRefusal), named},
		{"personal access token", rejected("pilot/GH-9", workflowPATRefusal), named},
		{"OAuth app", rejected("pilot/GH-9", workflowOAuthRefusal), named},
		{"no backticks", rejected("pilot/GH-9", strings.ReplaceAll(workflowAppRefusal, "`", "")), named},
		{"other letter case", rejected("pilot/GH-9", "Refusing To Allow a GitHub App To Create Or Update Workflow `"+workflowTestFile+"`"), named},
		{"path only", rejected("pilot/GH-9", "refusing to allow a GitHub App to create or update workflow "+workflowTestFile), named},
		{"no path", rejected("pilot/GH-9", "refusing to allow a GitHub App to create or update workflow without `workflows` permission"), unnamed},
		{"branch name", rejected("refusing-to-allow-workflow", "pre-receive hook declined"), ""},
		{"non-fast-forward", " ! [rejected]        pilot/GH-9 -> pilot/GH-9 (non-fast-forward)\nerror: failed to push some refs to 'origin'\n", ""},
		{"parts on two lines", "remote: refusing to allow this\nremote: to create or update workflow " + workflowTestFile + "\n", ""},
		{"parts in the other order", "remote: to create or update workflow x, refusing to allow it\n", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := newWorkflowPushError([]byte(tt.output))
			if tt.want == "" {
				if err != nil {
					t.Fatalf("got %q, want no match", err)
				}
				return
			}
			if err == nil {
				t.Fatal("no match")
			}
			if err.Error() != tt.want {
				t.Errorf("Error() = %q, want %q", err.Error(), tt.want)
			}
			if !IsPushRefused(fmt.Errorf("wrapped: %w", err)) {
				t.Error("IsPushRefused = false")
			}
		})
	}
}

// refuseWorkflowPushes installs a hook in the bare remote that prints GitHub's
// text and refuses, and returns a function that counts the pushes it refused.
func refuseWorkflowPushes(t *testing.T, remote string) func() int {
	t.Helper()
	log := filepath.Join(t.TempDir(), "pushes")
	script := "#!/bin/sh\necho push >> '" + log + "'\ncat <<'EOF'\n" + workflowAppRefusal + "\nEOF\nexit 1\n"
	hooks := filepath.Join(remote, "hooks")
	if err := os.MkdirAll(hooks, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(hooks, "pre-receive"), []byte(script), 0o755); err != nil { //nolint:gosec // a hook must be executable
		t.Fatal(err)
	}
	return func() int {
		b, err := os.ReadFile(log)
		if err != nil {
			return 0
		}
		return strings.Count(string(b), "push\n")
	}
}

// newWorkflowPushFixture is a pushRefusedFixture (the branch is on the remote at
// an older head) with a workflow file in place of the secret, and a remote that
// refuses every push the way GitHub does.
func newWorkflowPushFixture(t *testing.T) (*pushRefusedFixture, func() int) {
	t.Helper()
	f := newPushRefusedFixture(t)
	f.run("reset", "--hard", "HEAD~1")
	if err := os.MkdirAll(filepath.Join(f.local, ".github", "workflows"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.commit(workflowTestFile, "on: push\n", "ci: add workflow")
	return f, refuseWorkflowPushes(t, f.remote)
}

// Each site that asks IsPushRefused ends the run after one push that reached the
// remote, with a text that follows the cause.
//
// mutation pin: remove the method Is of WorkflowPushError -> this test fails
func TestPushRefused_Workflow(t *testing.T) {
	for _, tt := range []struct {
		name  string
		setup func(t *testing.T, f *pushRefusedFixture, task *Task)
		run   func(r *Runner, f *pushRefusedFixture, task *Task, result *ExecutionResult)
	}{
		{name: "task branch", run: runWorkflowTaskBranch},
		{
			name: "direct commit",
			setup: func(_ *testing.T, f *pushRefusedFixture, task *Task) {
				f.run("checkout", "main")
				f.run("merge", "--ff-only", "pilot/GH-9")
				task.DirectCommit = true
			},
			run: func(r *Runner, f *pushRefusedFixture, task *Task, result *ExecutionResult) {
				if r.pushDirectCommit(context.Background(), task, f.git, result, r.log) {
					f.t.Error("pushDirectCommit continued after a refusal")
				}
			},
		},
		{
			name: "repair of an open pull request",
			setup: func(_ *testing.T, f *pushRefusedFixture, task *Task) {
				task.FromPR, task.FixFromSHA, task.continuesFixPR = 12, f.run("rev-parse", "origin/pilot/GH-9"), true
			},
			run: runWorkflowTaskBranch,
		},
		{
			// git itself rejects the plain push, so the lease push is the one
			// that reaches the remote.
			name: "rebased repair, lease push",
			setup: func(_ *testing.T, f *pushRefusedFixture, task *Task) {
				task.FromPR, task.FixFromSHA, task.continuesFixPR = 12, f.run("rev-parse", "origin/pilot/GH-9"), true
				f.run("reset", "--soft", "main")
				f.run("commit", "-m", "feat: rewritten")
			},
			run: runWorkflowTaskBranch,
		},
		{name: "hold", run: func(r *Runner, f *pushRefusedFixture, task *Task, result *ExecutionResult) {
			var preserve bool
			r.holdPushedBranch(context.Background(), task, f.git, result, r.log, "backend timeout", "", &preserve)
			if !preserve {
				f.t.Error("worktree not preserved after a refused hold push")
			}
		}},
		{name: "timeout salvage", run: func(r *Runner, f *pushRefusedFixture, task *Task, result *ExecutionResult) {
			var preserve bool
			r.pushAndCreatePRAfterTimeout(context.Background(), task, f.git, result, nil, r.log, "", &preserve)
		}},
		{name: "epic", run: func(r *Runner, f *pushRefusedFixture, task *Task, result *ExecutionResult) {
			result.IsEpic = true
			r.finalizeEpicBranchPR(context.Background(), task, f.git, result, []string{"completed"})
		}},
		{name: "decomposed parent", run: func(r *Runner, f *pushRefusedFixture, task *Task, result *ExecutionResult) {
			result.CommitSHA = "placeholder"
			r.finalizeDecomposedParentPR(context.Background(), task, f.git, result)
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f, pushes := newWorkflowPushFixture(t)
			f.t = t
			r := newSilentRunnerTask359()
			r.prCreator = f.creator
			task := f.task()
			if tt.setup != nil {
				tt.setup(t, f, task)
			}
			remoteRefs := f.run("--git-dir", f.remote, "for-each-ref")
			result := &ExecutionResult{TaskID: "GH-9", Success: true}

			tt.run(r, f, task, result)

			assertRefusedTerminal(t, result)
			f.assertNoPR(t, result)
			if result.Outcome != "needs_human" {
				t.Errorf("Outcome = %q, want needs_human", result.Outcome)
			}
			if n := pushes(); n != 1 {
				t.Errorf("%d pushes reached the remote, want 1", n)
			}
			if got := f.run("--git-dir", f.remote, "for-each-ref"); got != remoteRefs {
				t.Errorf("the refs of the remote moved:\n%s\nwant\n%s", got, remoteRefs)
			}
			if !strings.Contains(result.Error, workflowTestFile) || strings.Contains(result.Error, "refusing to allow") {
				t.Errorf("Error = %q, want the file and no raw git output", result.Error)
			}
			if !strings.Contains(result.Error, "recovery_ref=refs/pilot-recovery/GH-9") {
				t.Errorf("Error = %q, want the recovery ref named", result.Error)
			}
			if got := f.run("rev-parse", "refs/pilot-recovery/GH-9"); got != f.run("rev-parse", "HEAD") {
				t.Errorf("recovery ref = %s, want HEAD", got)
			}
			if len(f.sink.events) != 0 {
				t.Errorf("%d security alerts, want none", len(f.sink.events))
			}

			calls := f.ghCalls(t)
			if n := strings.Count(calls, "issue comment 9"); n != 1 {
				t.Errorf("%d issue comments, want 1:\n%s", n, calls)
			}
			for _, want := range []string{workflowTestFile, "no permission for workflows", "Nothing was pushed", "by hand", "clear the label", "refs/pilot-recovery/GH-9", "--add-label pilot-needs-human"} {
				if !strings.Contains(calls, want) {
					t.Errorf("gh calls lack %q:\n%s", want, calls)
				}
			}
			for _, bad := range []string{"secret", "rotate"} {
				if strings.Contains(strings.ToLower(calls+result.Error), bad) {
					t.Errorf("a text for a person says %q:\n%s\n%s", bad, result.Error, calls)
				}
			}
			if got, want := strings.Contains(calls, "no PR was opened"), task.FromPR == 0; got != want {
				t.Errorf("comment says no PR was opened = %v, want %v:\n%s", got, want, calls)
			}
		})
	}
}

func runWorkflowTaskBranch(r *Runner, f *pushRefusedFixture, task *Task, result *ExecutionResult) {
	if r.pushTaskBranch(context.Background(), task, f.git, result, nil, r.log) {
		f.t.Error("pushTaskBranch continued after a refusal")
	}
}

// The push of an agent workspace (TASK-651) gives the same error, with a lease
// and without one, and publishes nothing.
func TestPushRefused_WorkflowHandOver(t *testing.T) {
	e := newHandOverPushEnv(t)
	ctx := context.Background()
	commitFile(t, e.ws, "a.txt", "one")
	if err := e.git.Push(ctx, e.branch, handOverTestTask); err != nil {
		t.Fatalf("setup push: %v", err)
	}
	remoteHead := e.remoteHead(t, e.branch)
	commitFile(t, e.ws, "b.txt", "two")
	pushes := refuseWorkflowPushes(t, e.remote)

	for i, push := range []func() error{
		func() error { return e.git.Push(ctx, e.branch, handOverTestTask) },
		func() error { return e.git.PushForceWithLease(ctx, e.branch, remoteHead, handOverTestTask) },
	} {
		err := push()
		if !IsPushRefused(err) || !strings.Contains(err.Error(), workflowTestFile) {
			t.Fatalf("push %d: got %v, want the workflow refusal", i, err)
		}
		if n := pushes(); n != i+1 {
			t.Errorf("push %d: %d pushes reached the remote", i, n)
		}
	}
	if got := e.remoteHead(t, e.branch); got != remoteHead {
		t.Errorf("remote head moved to %s", got)
	}
}

// The remote branch at the local HEAD excuses an ordinary push error (GH-1389),
// never a refused workflow file.
func TestPushRefused_WorkflowIsNeverForgiven(t *testing.T) {
	f := newPushRefusedFixture(t)
	f.run("reset", "--hard", "origin/pilot/GH-9")
	ctx := context.Background()
	if !pushFailureForgiven(ctx, f.git, "pilot/GH-9", os.ErrClosed) {
		t.Fatal("setup: the remote must hold the local HEAD")
	}
	err := &WorkflowPushError{File: workflowTestFile}
	if !pushNeverForgiven(err) || pushFailureForgiven(ctx, f.git, "pilot/GH-9", err) {
		t.Error("a refused workflow file was forgiven because the branch exists on the remote")
	}
	if !strings.HasPrefix(err.Error(), secretpatterns.ErrPushRefused.Error()+": ") {
		t.Errorf("Error() = %q, want the text of ErrPushRefused first", err.Error())
	}
}
