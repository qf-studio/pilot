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
// folder on its base branch (this one) gets no line: its agent commits new
// memory files on purpose.

// navigatorGitExcludeLine ignores the Navigator folder at the root of the
// workspace only.
const navigatorGitExcludeLine = "/.agent/"

// navigatorGitExcludeTimeout bounds the helper when the caller has no context.
const navigatorGitExcludeTimeout = 30 * time.Second

// navigatorTrackedOnBase reports whether the base branch of the project clone
// at projectPath has an entry for the Navigator folder. The base branch is the
// one GetDefaultBranch gives for the clone; the tree read is its
// remote-tracking ref, then the local branch when the remote ref is absent,
// then HEAD of the clone when no branch resolves. A repository with no commit
// gives false and no error.
//
// Decision: the answer comes from the clone, never from the workspace. The
// HEAD of a workspace of a continuation or a fix run is the tip of its task
// branch; a task branch that already holds Navigator files (a `git add -A` of
// an older run) would read as "the repository tracks the folder" and the next
// run would add more of them to the same pull request.
func navigatorTrackedOnBase(ctx context.Context, projectPath string) (bool, error) {
	revision := ""
	if branch, err := NewGitOperations(projectPath).GetDefaultBranch(ctx); err == nil && branch != "" {
		for _, ref := range []string{"refs/remotes/origin/" + branch, "refs/heads/" + branch} {
			if gitCommandIn(ctx, projectPath, "rev-parse", "--verify", "--quiet", ref+"^{commit}").Run() == nil {
				revision = ref
				break
			}
		}
	}
	if revision == "" {
		if gitCommandIn(ctx, projectPath, "rev-parse", "--verify", "--quiet", "HEAD^{commit}").Run() != nil {
			// No commit yet: an unborn HEAD tracks nothing. A path that is no
			// repository fails at the ls-tree below.
			if gitCommandIn(ctx, projectPath, "rev-parse", "--git-dir").Run() == nil {
				return false, nil
			}
		}
		revision = "HEAD"
	}
	out, err := gitCommandIn(ctx, projectPath, "ls-tree", "--name-only", revision, "--", navigatorDirName).Output()
	if err != nil {
		return false, fmt.Errorf("navigator git exclude: ls-tree %s in %s: %w", revision, projectPath, err)
	}
	return strings.TrimSpace(string(out)) != "", nil
}

// ensureNavigatorGitExclude makes sure the info/exclude file of the git
// directory of workspacePath holds navigatorGitExcludeLine, unless
// trackedOnBase (navigatorTrackedOnBase of the project clone) says the base
// branch has the Navigator folder. The commit HEAD of the workspace is not
// read. The line is added once and every other line of the file stays. The
// file is the one git names (`git rev-parse --git-path info/exclude`): for a
// worktree that is the file of the common git directory. Reads and writes take
// the agent route of agentFileRoute, so the daemon writes no file of an agent
// workspace.
func ensureNavigatorGitExclude(ctx context.Context, workspacePath string, trackedOnBase bool) error {
	if trackedOnBase {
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
// put the folder into a workspace, with the answer of navigatorTrackedOnBase
// for projectPath (the project clone of the daemon). An error never fails the
// task, it is one Warn line. When the base branch cannot be read no line is
// written: a wrong line in a repository that tracks the folder hides new
// memory files, the worse fault.
func excludeNavigatorFromGit(ctx context.Context, log *slog.Logger, projectPath, workspacePath string) {
	if log == nil {
		log = slog.Default()
	}
	tracked, err := navigatorTrackedOnBase(ctx, projectPath)
	if err != nil {
		log.Warn("Navigator folder not excluded from git: the base branch of the project was not read",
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
