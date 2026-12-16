package executor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"strings"
	"time"
)

// TASK-690: a workspace whose repository does not track the Navigator folder
// gets that folder as untracked files (the copy from the clone or the
// scaffold). The agent session commits with its own git commands, so a
// `git add -A` would stage the folder into the pull request of the customer.
// ensureNavigatorGitExclude puts one line for the folder into the info/exclude
// file of the git directory of the workspace. A repository that tracks the
// folder (this one) gets no line: its agent commits new memory files on
// purpose.

// navigatorGitExcludeLine ignores the Navigator folder at the root of the
// workspace only.
const navigatorGitExcludeLine = "/.agent/"

// navigatorGitExcludeTimeout bounds the helper when the caller has no context.
const navigatorGitExcludeTimeout = 30 * time.Second

// navigatorTrackedOnBaseBranch reports whether the base branch of the task
// has an entry for the Navigator folder. It answers from the project clone,
// never from the workspace: for a continuation or a fix run HEAD of the
// workspace is the tip of the task branch, and Navigator files that an older
// run committed there would read as "the repository tracks the folder".
//
// The branch is baseBranch (default_branch / branch_from of the project
// config, task.BaseBranch); when that is empty the branch origin/HEAD of the
// clone points at. The remote ref of the branch is fetched first; a failed
// fetch (no network) leaves the ref as it is. The read is on the remote ref,
// else on the local branch, else on HEAD of the clone. A repository with no
// commit gives false and no error.
func navigatorTrackedOnBaseBranch(ctx context.Context, projectPath, baseBranch string) (bool, error) {
	if err := gitCommandIn(ctx, projectPath, "rev-parse", "--git-dir").Run(); err != nil {
		return false, fmt.Errorf("navigator git exclude: %s is no git repository: %w", projectPath, err)
	}

	branch := strings.TrimSpace(baseBranch)
	if branch == "" {
		branch = detectOriginDefaultBranch(ctx, projectPath)
	}
	var refs []string
	if branch != "" {
		// A clone with no origin has nothing to fetch; skip the retry delay
		// of fetchOriginBranchForWorktree.
		if gitCommandIn(ctx, projectPath, "config", "--get", "remote.origin.url").Run() == nil {
			if _, err := fetchOriginBranchForWorktree(ctx, projectPath, branch); err != nil {
				slog.Debug("navigator git exclude: base branch not fetched, reading the ref as it is",
					slog.String("project", projectPath),
					slog.String("branch", branch),
					slog.Any("error", err),
				)
			}
		}
		refs = append(refs, "refs/remotes/origin/"+branch, "refs/heads/"+branch)
	}
	refs = append(refs, "HEAD")

	for _, ref := range refs {
		if gitCommandIn(ctx, projectPath, "rev-parse", "--verify", "--quiet", ref+"^{commit}").Run() != nil {
			continue
		}
		out, err := gitCommandIn(ctx, projectPath, "ls-tree", "--name-only", ref, "--", ".agent").Output()
		if err != nil {
			return false, fmt.Errorf("navigator git exclude: ls-tree %s in %s: %w", ref, projectPath, err)
		}
		return strings.TrimSpace(string(out)) != "", nil
	}
	// No ref resolves: a repository with no commit tracks nothing.
	return false, nil
}

// ensureNavigatorGitExclude makes sure the info/exclude file of the git
// directory of workspacePath holds navigatorGitExcludeLine, unless tracked
// says the base branch of the task has the Navigator folder
// (navigatorTrackedOnBaseBranch). The line is added once and every other line
// of the file stays. The file is the one git names (`git rev-parse --git-path
// info/exclude`): for a worktree that is the file of the common git directory.
// Reads and writes take the agent route of agentFileRoute, so the daemon
// writes no file of an agent workspace.
func ensureNavigatorGitExclude(ctx context.Context, workspacePath string, tracked bool) error {
	if tracked {
		return nil
	}

	out, err := gitCommandIn(ctx, workspacePath, "rev-parse", "--git-path", "info/exclude").Output()
	if err != nil {
		return fmt.Errorf("navigator git exclude: rev-parse --git-path in %s: %w", workspacePath, err)
	}
	excludePath := strings.TrimSpace(string(out))
	if excludePath == "" {
		return fmt.Errorf("navigator git exclude: git named no info/exclude file in %s", workspacePath)
	}
	if !filepath.IsAbs(excludePath) {
		excludePath = filepath.Join(workspacePath, excludePath)
	}

	content, err := agentReadFile(ctx, excludePath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("navigator git exclude: read %s: %w", excludePath, err)
	}
	for _, line := range strings.Split(string(content), "\n") {
		if strings.TrimSpace(line) == navigatorGitExcludeLine {
			return nil
		}
	}

	if err := agentMkdirAll(ctx, filepath.Dir(excludePath), 0o755); err != nil {
		return fmt.Errorf("navigator git exclude: create %s: %w", filepath.Dir(excludePath), err)
	}
	if len(content) > 0 && content[len(content)-1] != '\n' {
		content = append(content, '\n')
	}
	content = append(content, navigatorGitExcludeLine+"\n"...)
	if err := agentWriteFile(ctx, excludePath, content, 0o644); err != nil {
		return fmt.Errorf("navigator git exclude: write %s: %w", excludePath, err)
	}
	return nil
}

// excludeNavigatorFromGit is ensureNavigatorGitExclude for the callers that
// put the folder into a workspace, with the answer of
// navigatorTrackedOnBaseBranch for projectPath and baseBranch. An error never
// fails the task, it is one Warn line; when the answer is an error no line is
// written.
func excludeNavigatorFromGit(ctx context.Context, log *slog.Logger, workspacePath, projectPath, baseBranch string) {
	if log == nil {
		log = slog.Default()
	}
	tracked, err := navigatorTrackedOnBaseBranch(ctx, projectPath, baseBranch)
	if err != nil {
		log.Warn("Navigator folder not excluded from git in the workspace: the base branch could not be read",
			slog.String("project", projectPath),
			slog.String("workspace", workspacePath),
			slog.Any("error", err),
		)
		return
	}
	if err := ensureNavigatorGitExclude(ctx, workspacePath, tracked); err != nil {
		log.Warn("Navigator folder not excluded from git in the workspace",
			slog.String("workspace", workspacePath),
			slog.Any("error", err),
		)
	}
}
