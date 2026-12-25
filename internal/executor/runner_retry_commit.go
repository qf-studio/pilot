package executor

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// retryCommitMaxPaths is the number of changed paths that the error of a
// failed commit of the retry edits lists.
const retryCommitMaxPaths = 20

// commitRetryEdits commits what the session of a quality-gate retry left
// uncommitted (GH-7245) and sets result.CommitSHA to HEAD, with or without a
// new commit. Without it the gates tested the edits in the working tree and
// passed, and the pull request held only the commit that had failed them.
//
// It does nothing for a task without a pull request branch of its own: there
// HEAD can be the base, which would look like a delivered commit.
//
// Decision: the commands do not run on ctx, whose deadline the retry can have
// used up; they keep its values and have one limit of their own.
func (r *Runner) commitRetryEdits(ctx context.Context, task *Task, git *GitOperations, result *ExecutionResult, attempt int, log *slog.Logger) error {
	if git == nil || task.Branch == "" || !task.CreatePR || task.DirectCommit {
		return nil
	}

	limit := cmp.Or(r.retryCommitTimeout, finalizeGitTimeout)
	commitCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancel()

	// Read before the commit: after the limit no command can run any more.
	changed := git.changedPathsText(commitCtx)
	commitErr := git.commitWorkspaceEdits(commitCtx, fmt.Sprintf("fix(%s): quality gate retry %d", task.ID, attempt))
	if commitErr != nil && commitCtx.Err() != nil {
		commitErr = fmt.Errorf("the limit of %s was reached: %w", limit, commitErr)
	}

	// A child of a hook can have used up the limit after a good commit, so HEAD
	// is read on a context of its own.
	headCtx, headCancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer headCancel()
	if sha, err := git.GetCurrentCommitSHA(headCtx); err != nil {
		log.Warn("Could not read HEAD after the quality-gate retry, using the tracked SHA",
			slog.String("task_id", task.ID),
			slog.Any("error", err),
		)
	} else {
		result.CommitSHA = sha
	}

	if commitErr != nil {
		return fmt.Errorf("the edits of the quality-gate retry could not be committed (changed paths: %s): %w", changed, commitErr)
	}
	return nil
}

// changedPathsText lists the changed paths of the workspace for an error text,
// at most retryCommitMaxPaths, the excluded ones (isExcluded) last.
func (g *GitOperations) changedPathsText(ctx context.Context) string {
	cmd := g.gitHardened(ctx, "status", "--porcelain", "-z")
	out, err := runGitInGroup(cmd, cmd.Output)
	if err != nil {
		return fmt.Sprintf("not known, git status failed: %v", err)
	}
	stage, skipped := splitStatusPaths(string(out))
	paths := append(stage, skipped...)
	if more := len(paths) - retryCommitMaxPaths; more > 0 {
		return fmt.Sprintf("%s and %d more", strings.Join(paths[:retryCommitMaxPaths], ", "), more)
	}
	return strings.Join(paths, ", ")
}

// commitWorkspaceEdits stages each change of the workspace (git add -A), takes
// the paths of pathsToUnstage out of the index again and commits the rest with
// message. When the index is then equal to HEAD there is no commit.
//
// Decision: the stage of stageAndAmendCommit and not Commit: the path list of
// Commit fails on a file that is deleted in the index (git rm), and it leaves
// out a tracked lock file, which the gates tested.
func (g *GitOperations) commitWorkspaceEdits(ctx context.Context, message string) error {
	run := func(what string, cmd *exec.Cmd) error {
		if output, err := runGitInGroup(cmd, cmd.CombinedOutput); err != nil {
			return fmt.Errorf("failed to %s: %w: %s", what, err, output)
		}
		return nil
	}

	if err := run("stage changes", g.gitCmd(ctx, "add", "-A")); err != nil {
		return err
	}
	// The settings file with the hook entries of the daemon goes first, so that
	// it is never the target of a rename (unstageHookSettings).
	if g.hookSettingsLeftChanged != nil && g.hookSettingsLeftChanged() {
		if err := run("take "+hookSettingsRelPath+" out of the index", g.resetPathsCmd(ctx, []string{hookSettingsRelPath})); err != nil {
			return err
		}
	}
	listCmd := g.gitHardened(ctx, "diff", "--cached", "--name-status", "-M", "-z")
	list, err := runGitInGroup(listCmd, listCmd.Output)
	if err != nil {
		return fmt.Errorf("failed to list the changes of the index: %w", err)
	}
	if unstage := pathsToUnstage(string(list)); len(unstage) > 0 {
		if err := run("take the excluded paths out of the index", g.resetPathsCmd(ctx, unstage)); err != nil {
			return err
		}
	}

	// Exit 0: the index is HEAD, nothing to commit; exit 1: it differs.
	err = run("compare the index with HEAD", g.gitCmd(ctx, "diff", "--cached", "--quiet"))
	if err == nil {
		return nil
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		return err
	}
	return run("commit", g.gitCmd(ctx, "commit", "-m", message))
}

// pathsToUnstage returns the paths that the commit of the retry edits leaves
// out. nameStatus is the output of `git diff --cached --name-status -M -z`.
// They are the new paths for which isExcluded is true, as in
// unstageNewExcludedPaths, and each path of .agent and .claude, new or
// tracked. A rename with exactly one side in these two folders stays complete,
// so that no move is committed as a deletion only.
//
// Decision: stricter than the lint amend for the tracked files of .agent and
// .claude: Pilot copies the .agent folder of the clone into the worktree, so
// such a file can differ from HEAD with no edit of the session.
func pathsToUnstage(nameStatus string) []string {
	var unstage []string
	fields := strings.Split(strings.TrimSuffix(nameStatus, "\x00"), "\x00")
	for i := 0; i+1 < len(fields); {
		status, path := fields[i], fields[i+1]
		i += 2
		if strings.HasPrefix(status, "R") && i < len(fields) {
			target := fields[i]
			i++
			if isAgentStatePath(path) && isAgentStatePath(target) {
				unstage = append(unstage, path, target)
			}
			continue
		}
		if isAgentStatePath(path) || (status == "A" && isExcluded(path)) {
			unstage = append(unstage, path)
		}
	}
	return unstage
}

// isAgentStatePath reports whether path is .agent or .claude (either can be a
// symlink) or a path below them.
func isAgentStatePath(path string) bool {
	top, _, _ := strings.Cut(path, "/")
	return top == ".agent" || top == ".claude"
}

// runGitInGroup runs cmd with run (its Output or CombinedOutput) in a process
// group of its own. When the context of cmd ends, the whole group gets
// SIGTERM, on which git removes its lock files, and what is left of it gets
// SIGKILL after the wait delay: the kill of os/exec reaches only git, not a
// hook or a clean filter and its children. A command of the agent user keeps
// its own group and its own kill (agentCommandAs).
func runGitInGroup(cmd *exec.Cmd, run func() ([]byte, error)) ([]byte, error) {
	var cancelled time.Time
	if _, agent := agentCmdUser(cmd); !agent && !gitRouteFailed(cmd) {
		configureProcessGroup(cmd)
		cmd.Cancel = func() error {
			cancelled = time.Now()
			return killProcessGroup(cmd, syscall.SIGTERM)
		}
	}
	out, err := run()
	if errors.Is(err, exec.ErrWaitDelay) {
		// Git ended with exit code 0 and only a child of it, one that a hook
		// left, still held the output.
		err = nil
	}
	if !cancelled.IsZero() {
		// Signal 0 finds out whether the group still has a member.
		for end := cancelled.Add(cmd.WaitDelay); killProcessGroup(cmd, syscall.Signal(0)) == nil; time.Sleep(20 * time.Millisecond) {
			if time.Now().After(end) {
				_ = killProcessGroup(cmd, syscall.SIGKILL)
				break
			}
		}
	}
	return out, err
}
