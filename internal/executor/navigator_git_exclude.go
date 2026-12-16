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

// ensureNavigatorGitExclude makes sure the info/exclude file of the git
// directory of workspacePath holds navigatorGitExcludeLine, unless the commit
// HEAD of the workspace has an entry for the Navigator folder. The line is
// added once and every other line of the file stays. The file is the one git
// names (`git rev-parse --git-path info/exclude`): for a worktree that is the
// file of the common git directory. Reads and writes take the agent route of
// agentFileRoute, so the daemon writes no file of an agent workspace.
func ensureNavigatorGitExclude(ctx context.Context, workspacePath string) error {
	out, err := gitCommandIn(ctx, workspacePath, "ls-tree", "--name-only", "HEAD", "--", ".agent").Output()
	if err != nil {
		return fmt.Errorf("navigator git exclude: ls-tree HEAD in %s: %w", workspacePath, err)
	}
	if strings.TrimSpace(string(out)) != "" {
		return nil
	}

	out, err = gitCommandIn(ctx, workspacePath, "rev-parse", "--git-path", "info/exclude").Output()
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
// put the folder into a workspace: an error never fails the task, it is one
// Warn line with the workspace path.
func excludeNavigatorFromGit(ctx context.Context, log *slog.Logger, workspacePath string) {
	if log == nil {
		log = slog.Default()
	}
	if err := ensureNavigatorGitExclude(ctx, workspacePath); err != nil {
		log.Warn("Navigator folder not excluded from git in the workspace",
			slog.String("workspace", workspacePath),
			slog.Any("error", err),
		)
	}
}
