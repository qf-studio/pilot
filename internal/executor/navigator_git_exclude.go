package executor

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// TASK-690: a workspace whose repository does not track the Navigator folder
// gets that folder as untracked files (the copy from the clone or the
// scaffold). The agent session commits with its own git commands, so a
// `git add -A` would stage the folder into the pull request of the customer.
// ensureNavigatorGitExclude puts one line for the folder into the info/exclude
// file of the git directory of the workspace. A repository that tracks the
// folder (this one) gets no line: its agent commits new memory files on
// purpose, and a line of Pilot from an earlier run is removed
// (removeNavigatorGitExclude).

// navigatorGitExcludeLine ignores the Navigator folder at the root of the
// repository only. A workspace in a subdirectory of its repository gets the
// line of navigatorGitExcludeLineFor.
const navigatorGitExcludeLine = "/.agent/"

// navigatorGitExcludeMark is the comment line Pilot writes directly before
// its folder line. A folder line with no mark before it is the user's own
// line (or one of GH-7135, before the mark): Pilot never removes it.
const navigatorGitExcludeMark = "# pilot: Navigator folder, not tracked on the base branch"

// navigatorGitExcludeTimeout bounds the helper when the caller has no context.
const navigatorGitExcludeTimeout = 30 * time.Second

// navigatorGitExcludeLocks holds one mutex per info/exclude path: the read
// and the write of one file never interleave inside the process. The worktrees
// of one clone share the file of the common git directory.
var navigatorGitExcludeLocks sync.Map

// navigatorGitExcludeLock is the mutex of the info/exclude file at path.
func navigatorGitExcludeLock(path string) *sync.Mutex {
	key := filepath.Clean(path)
	if dir, err := filepath.EvalSymlinks(filepath.Dir(key)); err == nil {
		key = filepath.Join(dir, filepath.Base(key))
	}
	mu, _ := navigatorGitExcludeLocks.LoadOrStore(key, &sync.Mutex{})
	return mu.(*sync.Mutex)
}

// navigatorGitOutput runs cmd and returns its standard output. An error
// carries the trimmed standard error of git, so a Warn line says more than
// "exit status 128".
func navigatorGitOutput(cmd *exec.Cmd) ([]byte, error) {
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			if msg := strings.TrimSpace(string(exitErr.Stderr)); msg != "" {
				err = fmt.Errorf("%w: %s", err, msg)
			}
		}
		return nil, err
	}
	return out, nil
}

// navigatorGitPrefix is the path of dir from the root of its repository
// (`git rev-parse --show-prefix`), with a slash at the end; empty at the root.
func navigatorGitPrefix(ctx context.Context, dir string) (string, error) {
	out, err := navigatorGitOutput(gitCommandIn(ctx, dir, "rev-parse", "--show-prefix"))
	if err != nil {
		return "", fmt.Errorf("navigator git exclude: rev-parse --show-prefix in %s: %w", dir, err)
	}
	return strings.TrimSpace(string(out)), nil
}

// navigatorGitExcludeLineFor is the folder line for the Navigator folder
// under prefix (navigatorGitPrefix): navigatorGitExcludeLine for an empty
// prefix.
func navigatorGitExcludeLineFor(prefix string) string {
	if prefix == "" {
		return navigatorGitExcludeLine
	}
	return "/" + strings.Trim(prefix, "/") + navigatorGitExcludeLine
}

// navigatorTrackedAtRef reports whether ref in the repository of dir has an
// entry for the Navigator folder under prefix (a path from the repository
// root, as navigatorGitPrefix gives it).
func navigatorTrackedAtRef(ctx context.Context, dir, ref, prefix string) (bool, error) {
	out, err := navigatorGitOutput(gitCommandIn(ctx, dir, "ls-tree", "--full-tree", "--name-only", ref, "--", prefix+".agent"))
	if err != nil {
		return false, fmt.Errorf("navigator git exclude: ls-tree %s in %s: %w", ref, dir, err)
	}
	return strings.TrimSpace(string(out)) != "", nil
}

// navigatorTrackedOnBaseBranch reports whether the base branch of the task
// has an entry for the Navigator folder under prefix (the path of the
// workspace from the root of its repository, navigatorGitPrefix; empty for
// the folder at the root). It answers from the project clone, never from the
// workspace: for a continuation or a fix run HEAD of the workspace is the tip
// of the task branch, and Navigator files that an older run committed there
// would read as "the repository tracks the folder".
//
// The branch is baseBranch (default_branch / branch_from of the project
// config, task.BaseBranch); when that is empty the branch origin/HEAD of the
// clone points at. The remote ref of the branch is fetched first; a failed
// fetch (no network) leaves the ref as it is. The read is on the remote ref,
// else on the local branch, else on HEAD of the clone. A repository with no
// commit gives false and no error.
func navigatorTrackedOnBaseBranch(ctx context.Context, projectPath, baseBranch, prefix string) (bool, error) {
	if _, err := navigatorGitOutput(gitCommandIn(ctx, projectPath, "rev-parse", "--git-dir")); err != nil {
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
		return navigatorTrackedAtRef(ctx, projectPath, ref, prefix)
	}
	// No ref resolves: a repository with no commit tracks nothing.
	return false, nil
}

// navigatorGitExcludeTarget is the info/exclude file git names for
// workspacePath (`git rev-parse --git-path info/exclude`; for a worktree the
// file of the common git directory) and the folder line of the workspace.
func navigatorGitExcludeTarget(ctx context.Context, workspacePath string) (excludePath, line string, err error) {
	out, err := navigatorGitOutput(gitCommandIn(ctx, workspacePath, "rev-parse", "--git-path", "info/exclude"))
	if err != nil {
		return "", "", fmt.Errorf("navigator git exclude: rev-parse --git-path in %s: %w", workspacePath, err)
	}
	excludePath = strings.TrimSpace(string(out))
	if excludePath == "" {
		return "", "", fmt.Errorf("navigator git exclude: git named no info/exclude file in %s", workspacePath)
	}
	if !filepath.IsAbs(excludePath) {
		excludePath = filepath.Join(workspacePath, excludePath)
	}
	prefix, err := navigatorGitPrefix(ctx, workspacePath)
	if err != nil {
		return "", "", err
	}
	return excludePath, navigatorGitExcludeLineFor(prefix), nil
}

// ensureNavigatorGitExclude makes sure the info/exclude file of the git
// directory of workspacePath holds the folder line of the workspace with
// navigatorGitExcludeMark before it, unless tracked says the base branch of
// the task has the Navigator folder (navigatorTrackedOnBaseBranch): then the
// marked line is removed (removeNavigatorGitExclude). The line is added once
// (a folder line already there, marked or not, is enough) and every other
// line of the file stays. Reads and writes take the agent route of
// agentFileRoute, so the daemon writes no file of an agent workspace.
func ensureNavigatorGitExclude(ctx context.Context, workspacePath string, tracked bool) error {
	if tracked {
		return removeNavigatorGitExclude(ctx, workspacePath)
	}
	excludePath, line, err := navigatorGitExcludeTarget(ctx, workspacePath)
	if err != nil {
		return err
	}
	mu := navigatorGitExcludeLock(excludePath)
	mu.Lock()
	defer mu.Unlock()

	content, err := agentReadFile(ctx, excludePath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("navigator git exclude: read %s: %w", excludePath, err)
	}
	for _, l := range strings.Split(string(content), "\n") {
		if strings.TrimSpace(l) == line {
			return nil
		}
	}

	if err := agentMkdirAll(ctx, filepath.Dir(excludePath), 0o755); err != nil {
		return fmt.Errorf("navigator git exclude: create %s: %w", filepath.Dir(excludePath), err)
	}
	if len(content) > 0 && content[len(content)-1] != '\n' {
		content = append(content, '\n')
	}
	content = append(content, navigatorGitExcludeMark+"\n"+line+"\n"...)
	// Decision: a new file and a rename (agentReplaceFile), never a
	// truncate: a git process or a task of another daemon that reads the
	// file in the window sees the old or the new content, never an empty
	// file.
	if err := agentReplaceFile(ctx, excludePath, content, 0o644); err != nil {
		return fmt.Errorf("navigator git exclude: write %s: %w", excludePath, err)
	}
	return nil
}

// removeNavigatorGitExclude removes the line of Pilot from the info/exclude
// file of the git directory of workspacePath: each navigatorGitExcludeMark
// line directly followed by the folder line of the workspace, both lines. A
// folder line with no mark before it and every other line stay. A missing
// file, or one with no marked line, is not written.
func removeNavigatorGitExclude(ctx context.Context, workspacePath string) error {
	excludePath, line, err := navigatorGitExcludeTarget(ctx, workspacePath)
	if err != nil {
		return err
	}
	mu := navigatorGitExcludeLock(excludePath)
	mu.Lock()
	defer mu.Unlock()

	content, err := agentReadFile(ctx, excludePath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("navigator git exclude: read %s: %w", excludePath, err)
	}
	lines := strings.Split(string(content), "\n")
	kept := make([]string, 0, len(lines))
	for i := 0; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == navigatorGitExcludeMark && i+1 < len(lines) && strings.TrimSpace(lines[i+1]) == line {
			i++
			continue
		}
		kept = append(kept, lines[i])
	}
	if len(kept) == len(lines) {
		return nil
	}
	if err := agentReplaceFile(ctx, excludePath, []byte(strings.Join(kept, "\n")), 0o644); err != nil {
		return fmt.Errorf("navigator git exclude: write %s: %w", excludePath, err)
	}
	return nil
}

// excludeNavigatorFromGit is ensureNavigatorGitExclude for the callers that
// put the folder into a workspace, with the answer of
// navigatorTrackedOnBaseBranch for projectPath and baseBranch, for the folder
// under the prefix of the workspace. An error never fails the task, it is one
// Warn line; when the answer is an error the file is not changed.
func excludeNavigatorFromGit(ctx context.Context, log *slog.Logger, workspacePath, projectPath, baseBranch string) {
	if log == nil {
		log = slog.Default()
	}
	tracked, err := navigatorTrackedForWorkspace(ctx, workspacePath, projectPath, baseBranch)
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

// navigatorTrackedForWorkspace is navigatorTrackedOnBaseBranch for the
// Navigator folder of workspacePath: under the prefix of the workspace in its
// repository.
func navigatorTrackedForWorkspace(ctx context.Context, workspacePath, projectPath, baseBranch string) (bool, error) {
	prefix, err := navigatorGitPrefix(ctx, workspacePath)
	if err != nil {
		return false, err
	}
	return navigatorTrackedOnBaseBranch(ctx, projectPath, baseBranch, prefix)
}
