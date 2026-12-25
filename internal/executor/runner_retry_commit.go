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

	"github.com/qf-studio/pilot/internal/procgroup"
)

// retryCommitMaxPaths is the number of changed paths that the error of a
// failed commit of the retry edits lists.
const retryCommitMaxPaths = 20

// retryCommitMaxOutput is the number of characters, the last ones, that the
// error of a failed commit of the retry edits holds of the output of git, and
// that the prompt of the next retry holds of that error (GH-7254).
const retryCommitMaxOutput = 3000

// commitsRetryEdits reports whether Pilot commits the edits of a quality-gate
// retry of task. It does not for a task without a pull request branch of its
// own: there HEAD can be the base, which would look like a delivered commit.
func commitsRetryEdits(task *Task, git *GitOperations) bool {
	return git != nil && task.Branch != "" && task.CreatePR && !task.DirectCommit
}

// commitRetryEdits commits what the session of a quality-gate retry left
// uncommitted (GH-7245) and sets result.CommitSHA to HEAD, with or without a
// new commit. Without it the gates tested the edits in the working tree and
// passed, and the pull request held only the commit that had failed them.
//
// It does nothing for a task for which commitsRetryEdits is false.
//
// Decision: the commands do not run on ctx, whose deadline the retry can have
// used up; they keep its values and have one limit of their own.
func (r *Runner) commitRetryEdits(ctx context.Context, task *Task, git *GitOperations, result *ExecutionResult, attempt int, log *slog.Logger) error {
	if !commitsRetryEdits(task, git) {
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

// gitStepError is the failure of one step of the commit of the retry edits,
// with the output of git.
type gitStepError struct {
	what   string
	err    error
	output string
}

func (e *gitStepError) Error() string {
	return fmt.Sprintf("failed to %s: %v: %s", e.what, e.err, lastChars(e.output, retryCommitMaxOutput))
}

func (e *gitStepError) Unwrap() error { return e.err }

// runGitStep runs cmd in a process group of its own; its failure is a
// *gitStepError.
func runGitStep(what string, cmd *exec.Cmd) error {
	if output, err := runGitInGroup(cmd, cmd.CombinedOutput); err != nil {
		return &gitStepError{what: what, err: err, output: string(output)}
	}
	return nil
}

// lastChars is the last n characters of s.
func lastChars(s string, n int) string {
	if runes := []rune(s); len(runes) > n {
		return string(runes[len(runes)-n:])
	}
	return s
}

// commitWorkspaceEdits stages the changes of the workspace (stageWorkspaceEdits)
// and commits them with message. When the index is then equal to HEAD there is
// no commit.
//
// A hook that formats changes the files and refuses the commit, so that a
// person stages again. Pilot does the same one time (GH-7254): when the commit
// was refused, ctx has not ended and the working tree is not what was staged,
// it stages again and tries the commit one more time.
func (g *GitOperations) commitWorkspaceEdits(ctx context.Context, message string) error {
	tree, changed, err := g.stageWorkspaceEdits(ctx)
	if err != nil || !changed {
		return err
	}
	commit := func() error { return runGitStep("commit", g.gitCmd(ctx, "commit", "-m", message)) }
	refused := commit()
	if refused == nil || ctx.Err() != nil {
		return refused
	}

	newTree, changed, err := g.stageWorkspaceEdits(ctx)
	if err == nil {
		if tree == "" || newTree == "" || newTree == tree {
			return refused
		}
		if !changed {
			return nil // The hook took the edits back: HEAD is what the gates test.
		}
		if err = commit(); err == nil || ctx.Err() == nil {
			return err
		}
	}
	// The second try did not get an answer of the hook, so the error holds the
	// first one too, each with half of the output.
	var first, second *gitStepError
	if errors.As(refused, &first) && errors.As(err, &second) {
		second.output = "\n" + lastChars(second.output, retryCommitMaxOutput/2) +
			"\nthe first try of the commit was refused: " + lastChars(first.output, retryCommitMaxOutput/2)
	}
	return err
}

// stageWorkspaceEdits stages each change of the workspace (git add -A) and
// takes the paths of pathsToUnstage out of the index again. changed reports
// whether the index then differs from HEAD. tree is the tree of the working
// tree, before the paths are taken out; "" when git could not write it.
//
// Decision: the stage of stageAndAmendCommit and not Commit: the path list of
// Commit fails on a file that is deleted in the index (git rm), and it leaves
// out a tracked lock file, which the gates tested.
func (g *GitOperations) stageWorkspaceEdits(ctx context.Context) (tree string, changed bool, err error) {
	if err := runGitStep("stage changes", g.gitCmd(ctx, "add", "-A")); err != nil {
		return "", false, err
	}
	treeCmd := g.gitHardened(ctx, "write-tree")
	if out, err := runGitInGroup(treeCmd, treeCmd.Output); err == nil {
		tree = strings.TrimSpace(string(out))
	}
	// The settings file with the hook entries of the daemon goes first, so that
	// it is never the target of a rename (unstageHookSettings).
	if g.hookSettingsLeftChanged != nil && g.hookSettingsLeftChanged() {
		if err := runGitStep("take "+hookSettingsRelPath+" out of the index", g.resetPathsCmd(ctx, []string{hookSettingsRelPath})); err != nil {
			return "", false, err
		}
	}
	// The private files go before the renames are listed, for the same reason.
	if err := g.unstageUntrackedAgentState(ctx); err != nil {
		return "", false, err
	}
	listCmd := g.gitHardened(ctx, "diff", "--cached", "--name-status", "-M", "-z")
	list, err := runGitInGroup(listCmd, listCmd.Output)
	if err != nil {
		return "", false, &gitStepError{what: "list the changes of the index", err: err}
	}
	if unstage := pathsToUnstage(string(list), g.untrackedAgentState != nil); len(unstage) > 0 {
		if err := runGitStep("take the excluded paths out of the index", g.resetPathsCmd(ctx, unstage)); err != nil {
			return "", false, err
		}
	}

	// Exit 0: the index is HEAD, nothing to commit; exit 1: it differs.
	err = runGitStep("compare the index with HEAD", g.gitCmd(ctx, "diff", "--cached", "--quiet"))
	if err == nil {
		return tree, false, nil
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		return "", false, err
	}
	return tree, true, nil
}

// recordUntrackedAgentState records the untracked files below .agent and
// .claude in g.untrackedAgentState (GH-7254). Pilot copies the .agent folder of
// the clone into the worktree, with the private files that the clone never
// committed. The record is made before the first session, so that a file that
// a session moved there is not in it.
func (g *GitOperations) recordUntrackedAgentState(ctx context.Context) error {
	cmd := g.gitHardened(ctx, "status", "--porcelain", "-z", "--untracked-files=all", "--", ":(top).agent", ":(top).claude")
	out, err := runGitInGroup(cmd, cmd.Output)
	if err != nil {
		g.untrackedAgentState = nil
		return fmt.Errorf("failed to list the untracked files below .agent and .claude: %w", err)
	}
	g.untrackedAgentState = map[string]bool{}
	for _, entry := range strings.Split(string(out), "\x00") {
		if path, ok := strings.CutPrefix(entry, "?? "); ok {
			g.untrackedAgentState[path] = true
		}
	}
	return nil
}

// unstageUntrackedAgentState takes the new files of the index that are in the
// record of recordUntrackedAgentState out of it. git pairs a deleted document
// with the most similar new file, which can be a private file and not the file
// that the session moved into .agent: the commit then held the deletion and not
// the moved file (GH-7257).
func (g *GitOperations) unstageUntrackedAgentState(ctx context.Context) error {
	if len(g.untrackedAgentState) == 0 {
		return nil
	}
	cmd := g.gitHardened(ctx, "diff", "--cached", "--name-only", "--no-renames", "--diff-filter=A", "-z")
	out, err := runGitInGroup(cmd, cmd.Output)
	if err != nil {
		return &gitStepError{what: "list the new files of the index", err: err}
	}
	var private []string
	for _, path := range strings.Split(string(out), "\x00") {
		if g.untrackedAgentState[path] {
			private = append(private, path)
		}
	}
	if len(private) == 0 {
		return nil
	}
	return runGitStep("take the private files out of the index", g.resetPathsCmd(ctx, private))
}

// pathsToUnstage returns the paths that the commit of the retry edits leaves
// out. nameStatus is the output of `git diff --cached --name-status -M -z`.
// They are the new paths for which isExcluded is true, as in
// unstageNewExcludedPaths, and each path of .agent and .claude, new or
// tracked. A rename with exactly one side in these two folders stays complete,
// so that no move is committed as a deletion only.
//
// recorded is false when recordUntrackedAgentState made no record. With one,
// unstageUntrackedAgentState took the private files out of the index, so each
// rename into the two folders is a move. With none, no target can be told from
// a private file, and both sides of such a rename are left out (GH-7254).
//
// Decision: stricter than the lint amend for the tracked files of .agent and
// .claude: Pilot copies the .agent folder of the clone into the worktree, so
// such a file can differ from HEAD with no edit of the session.
func pathsToUnstage(nameStatus string, recorded bool) []string {
	var unstage []string
	fields := strings.Split(strings.TrimSuffix(nameStatus, "\x00"), "\x00")
	for i := 0; i+1 < len(fields); {
		status, path := fields[i], fields[i+1]
		i += 2
		if strings.HasPrefix(status, "R") && i < len(fields) {
			target := fields[i]
			i++
			if isAgentStatePath(target) && (isAgentStatePath(path) || !recorded) {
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

// pinRetryEdits keeps the edits of a quality-gate retry that no commit holds
// when the task ends (GH-7254): it commits them with no hooks and puts HEAD
// under the recovery ref of the task, in the clone only; nothing is pushed. The
// returned text for the error of the task says where the edits are, or that
// they are not kept. A step that fails is one warning; the task fails for its
// own reason.
//
// direct is true for a run in the clone itself: there the task branch goes
// back to the HEAD from before the commit once the ref holds it, so that the
// refused edits are not the base of the next run.
//
// base is the HEAD that the session of the retry started from, "" when it is
// not known. With nothing to commit and HEAD still at base, no commit holds the
// edits: the reset before the retry or the session itself removed them. In
// direct mode base holds no work of the run, or the task branch of the clone
// keeps it, so the recovery ref, which can hold an earlier one, stays as it is.
//
// Decision: the text holds no output of git: the callers add it to an error
// that TerminalStatus classifies by its text.
func (r *Runner) pinRetryEdits(ctx context.Context, task *Task, git *GitOperations, direct bool, base string, log *slog.Logger) string {
	const notKept = "the edits of the quality-gate retry are not kept"
	pinCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), finalizeGitTimeout)
	defer cancel()
	warn := func(msg string, err error) {
		log.Warn(msg, slog.String("task_id", task.ID), slog.Any("error", err))
	}

	before, headErr := git.commitSHAInGroup(pinCtx, "HEAD")
	committed, commitErr := git.commitWithoutHooks(pinCtx, fmt.Sprintf("wip(%s): edits of the quality-gate retry that git refused", task.ID))
	pinned, pinnedErr := git.commitSHAInGroup(pinCtx, "HEAD")
	commitErr = cmp.Or(headErr, commitErr, pinnedErr)
	if commitErr != nil {
		warn("Could not commit the edits of the quality-gate retry without hooks, the recovery ref gets HEAD", commitErr)
	}
	noEdits := commitErr == nil && !committed && (base == "" || pinned == base)
	if noEdits {
		warn("No edits of the quality-gate retry are left to keep", fmt.Errorf("nothing to commit and HEAD is %s, the retry started from %q", pinned, base))
		if direct && pinned == base {
			return notKept
		}
	}

	// In an agent workspace CreateRecoveryRef takes the last hand-over of the
	// run, which can be older than this commit.
	if git.daemonRepo != "" {
		if err := git.handOverTaskBranch(pinCtx, task.ID); err != nil {
			warn("Could not hand over the task branch with the edits of the quality-gate retry", err)
		}
	}
	ref, err := git.CreateRecoveryRef(pinCtx, task.ID, "HEAD")
	if err != nil {
		warn("Could not keep the edits of the quality-gate retry under a recovery ref", err)
		return notKept
	}
	if commitErr != nil || noEdits {
		return notKept
	}
	kept, err := git.recoveryRefSHA(pinCtx, ref)
	if err != nil || kept != pinned {
		warn("The recovery ref does not hold the edits of the quality-gate retry",
			fmt.Errorf("%s is %q, want %s: %w", ref, kept, pinned, cmp.Or(err, errors.New("another commit"))))
		return notKept
	}
	if direct && committed {
		if err := git.ResetHardToCommit(pinCtx, before); err != nil {
			warn("Could not take the edits of the quality-gate retry off the task branch", err)
		}
	}
	return "the edits of the quality-gate retry are kept under " + ref
}

// commitWithoutHooks stages the changes of the workspace (stageWorkspaceEdits)
// and commits them with no hook of the repository. committed is false when
// there was nothing to commit.
func (g *GitOperations) commitWithoutHooks(ctx context.Context, message string) (committed bool, err error) {
	_, changed, err := g.stageWorkspaceEdits(ctx)
	if err != nil || !changed {
		return false, err
	}
	// gitHardened sets core.hooksPath to a path that cannot exist.
	err = runGitStep("commit", g.gitHardened(ctx, "commit", "--no-verify", "-m", message))
	return err == nil, err
}

// commitSHAInGroup is the SHA of the commit rev names in the workspace.
func (g *GitOperations) commitSHAInGroup(ctx context.Context, rev string) (string, error) {
	cmd := g.gitHardened(ctx, "rev-parse", "--verify", "-q", rev+"^{commit}")
	out, err := runGitInGroup(cmd, cmd.Output)
	if err != nil {
		return "", fmt.Errorf("failed to read %s: %w", rev, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// recoveryRefSHA is the commit of a ref that CreateRecoveryRef made: it is in
// the daemon's repository for an agent workspace.
func (g *GitOperations) recoveryRefSHA(ctx context.Context, ref string) (string, error) {
	if g.daemonRepo == "" {
		return g.commitSHAInGroup(ctx, ref)
	}
	if sha := daemonRefSHA(ctx, g.daemonRepo, ref); sha != "" {
		return sha, nil
	}
	return "", fmt.Errorf("failed to read %s in the daemon's repository", ref)
}

// handOverTaskBranch hands the task branch of the agent workspace over to the
// daemon's repository and records it as the last hand-over of the run.
func (g *GitOperations) handOverTaskBranch(ctx context.Context, taskID string) error {
	sha, err := handOverBranch(ctx, g.projectPath, g.daemonRepo, taskID, g.taskBranch(), g.handOverBase)
	if err != nil {
		return err
	}
	g.handOverMu.Lock()
	defer g.handOverMu.Unlock()
	if g.workspace != nil {
		g.workspace.setHandOver(sha, false)
	}
	return nil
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
// its own group and its own kill (agentCommandAs). On a system with no process
// groups the kill of os/exec stays, with the same wait delay (GH-7254).
func runGitInGroup(cmd *exec.Cmd, run func() ([]byte, error)) ([]byte, error) {
	var cancelled time.Time
	if _, agent := agentCmdUser(cmd); agent || gitRouteFailed(cmd) {
		// Its own kill stays.
	} else if !procgroup.Supported {
		cmd.WaitDelay = procgroup.DefaultWaitDelay
	} else {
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
