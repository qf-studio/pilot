package executor

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// keepWorkspaceStatusTimeout is the limit of the git status that looks for the
// changes of the user before a LocalMode run (GH-7285).
const keepWorkspaceStatusTimeout = 30 * time.Second

// markKeepWorkspace sets task.keepWorkspace for a LocalMode task whose
// directory dir has changes before the run (GH-7285). A field that is already
// true stays true.
//
// Decision: when git status fails in a git repository, the changes are not
// known and the field is true: a file that the run left can be removed later,
// a file of the user that a reset removed cannot come back.
func (r *Runner) markKeepWorkspace(ctx context.Context, task *Task, dir string) {
	if !task.LocalMode || task.keepWorkspace {
		return
	}
	statusCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), keepWorkspaceStatusTimeout)
	defer cancel()

	changed, err := NewGitOperations(dir).hasChangesToKeep(statusCtx)
	if err != nil {
		if !insideGitRepository(dir) {
			return
		}
		r.log.Warn("Could not read the changes before the local run; the run will not reset the directory",
			slog.String("task_id", task.ID),
			slog.Any("error", err),
		)
		changed = true
	}
	task.keepWorkspace = changed
}

// hasChangesToKeep reports whether the working tree has a change that
// ResetHardToCommit would remove: each entry of git status, except an untracked
// path for which isExcluded is true, which git clean keeps.
func (g *GitOperations) hasChangesToKeep(ctx context.Context) (bool, error) {
	// --untracked-files=all: status.showUntrackedFiles=no hides a new file.
	cmd := g.gitHardened(ctx, "status", "--porcelain", "-z", "--untracked-files=all")
	out, err := runGitInGroup(cmd, cmd.Output)
	if err != nil {
		return false, err
	}
	for _, entry := range strings.Split(string(out), "\x00") {
		if entry == "" {
			continue
		}
		if path, untracked := strings.CutPrefix(entry, "?? "); untracked && isExcluded(path) {
			continue
		}
		return true, nil
	}
	return false, nil
}

// insideGitRepository reports whether dir or a directory above it has a .git
// entry. It does not ask git: git also fails in a repository that it cannot
// read, and that one counts.
func insideGitRepository(dir string) bool {
	path, err := filepath.Abs(dir)
	if err != nil {
		return true
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		path = resolved
	}
	for {
		if _, err := os.Lstat(filepath.Join(path, ".git")); err == nil || !errors.Is(err, fs.ErrNotExist) {
			return true
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}
