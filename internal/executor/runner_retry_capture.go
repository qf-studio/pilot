package executor

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/qf-studio/pilot/internal/text"
)

// retryCaptureLimit is the limit of the git commands that read one part of the
// attempt before the reset of a direct-mode quality-gate retry.
const retryCaptureLimit = 10 * time.Second

// retryPromptMaxPaths is the number of paths that one list of the retry prompt
// names.
const retryPromptMaxPaths = 50

// attemptChanges is what git showed of one part of an attempt before the reset
// of a direct-mode quality-gate retry (GH-7286). An Unread field is true when
// the command failed: the empty value then does not mean that there was no
// change.
type attemptChanges struct {
	// Diff is the bounded unified diff, without the paths of isExcluded.
	Diff string
	// DiffTruncated is true when Diff hit the capture cap.
	DiffTruncated bool
	DiffUnread    bool
	// Changed is the list of GitOperations.attemptChanged, Untracked the one of
	// attemptUntracked. The names in both start at the top of the repository.
	Changed         []changedPath
	ChangedUnread   bool
	Untracked       []string
	UntrackedUnread bool
	// Top is the top folder of the repository, for the names of Untracked.
	Top string
}

func (c attemptChanges) hasDiff() bool  { return strings.TrimSpace(c.Diff) != "" }
func (c attemptChanges) hasPaths() bool { return len(c.Changed)+len(c.Untracked) > 0 }
func (c attemptChanges) unread() bool   { return c.DiffUnread || c.ChangedUnread || c.UntrackedUnread }

// dropExisting takes the untracked files that are still there after the reset
// out of the list: git clean keeps the excluded ones, and its rule for a folder
// such as build matches at each depth, which isExcluded does not.
func (c *attemptChanges) dropExisting() {
	c.Untracked = slices.DeleteFunc(c.Untracked, func(path string) bool {
		_, err := os.Lstat(filepath.Join(c.Top, path))
		return err == nil
	})
}

// captureAttempt reads the diff and the paths from commit to the working tree,
// or of commit against its parent. A command that fails is a warning, and the
// results of the others are still used.
//
// Decision: the commands do not run on ctx, whose deadline the attempt can have
// used up; they keep its values and have one limit of their own. The diff is the
// last one, because it runs the clean filters: when one hangs until the limit,
// the lists are there, and the reset is about to delete the untracked files
// (GH-7298). The untracked files get at most half of the limit, so that a slow
// walk of the folders does not cost the other two parts (GH-7319).
func (r *Runner) captureAttempt(ctx context.Context, task *Task, git *GitOperations, commit string, againstParent bool, log *slog.Logger) attemptChanges {
	limit := cmp.Or(r.retryCaptureTimeout, retryCaptureLimit)
	partCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancel()

	var c attemptChanges
	var diffErr, changedErr, untrackedErr error
	if againstParent {
		c.Changed, changedErr = git.attemptChanged(partCtx, commit+"^", commit)
		c.Diff, c.DiffTruncated, diffErr = git.DiffCommitAgainstParent(partCtx, commit)
	} else {
		untrackedCtx, cancelUntracked := context.WithTimeout(partCtx, limit/2)
		defer cancelUntracked()
		// Without the top, dropExisting cannot tell which files the reset kept.
		if c.Top, untrackedErr = git.repositoryTop(untrackedCtx); untrackedErr == nil {
			c.Untracked, untrackedErr = git.attemptUntracked(untrackedCtx)
		}
		c.Changed, changedErr = git.attemptChanged(partCtx, commit, "")
		c.Diff, c.DiffTruncated, diffErr = git.DiffAgainstCommit(partCtx, commit)
	}
	c.DiffUnread, c.ChangedUnread, c.UntrackedUnread = diffErr != nil, changedErr != nil, untrackedErr != nil
	for _, err := range []error{untrackedErr, changedErr, diffErr} {
		if err != nil {
			log.Warn("Could not read a part of the attempt before the quality-gate retry reset",
				slog.String("task_id", task.ID),
				slog.String("commit", commit),
				slog.Bool("against_parent", againstParent),
				slog.Any("error", err),
			)
		}
	}
	return c
}

// writeAttemptChanges writes the diff and the path lists of c. diffName is the
// name of the diff at the start of a sentence.
func writeAttemptChanges(sb *strings.Builder, c attemptChanges, diffName string) {
	if !c.hasDiff() && !c.hasPaths() && !c.unread() {
		sb.WriteString("No change outside .agent and .claude was found.\n\n")
		return
	}

	if c.DiffUnread {
		sb.WriteString(diffName + " could not be read.\n\n")
	} else if c.hasDiff() {
		diff := strings.TrimRight(promptSafe(c.Diff), "\n")
		fence := diffFence(diff)
		fmt.Fprintf(sb, "%s:\n\n%sdiff\n%s\n%s\n\n", diffName, fence, diff, fence)
		if c.DiffTruncated {
			sb.WriteString("(The diff above was truncated.)\n\n")
		}
	}

	if c.ChangedUnread {
		sb.WriteString("The list of the changed paths could not be read.\n\n")
	} else if len(c.Changed) > 0 {
		lines := make([]string, len(c.Changed))
		for i, p := range c.Changed {
			lines[i] = p.Status + " " + strconv.Quote(promptSafe(p.Path))
		}
		sb.WriteString("The changed paths with the status letter of git. A diff leaves out lock files, dependencies and build output; this list does not:\n\n")
		writePathLines(sb, lines)
	}

	if c.UntrackedUnread {
		sb.WriteString("The list of the new files that git did not track could not be read.\n\n")
	} else if len(c.Untracked) > 0 {
		lines := make([]string, len(c.Untracked))
		for i, path := range c.Untracked {
			lines[i] = strconv.Quote(promptSafe(path))
		}
		sb.WriteString("New files that git did not track. The reset removed them; write them again when you need them:\n\n")
		writePathLines(sb, lines)
	}
}

// writePathLines writes at most retryPromptMaxPaths lines as a list, and then
// how many more there are.
func writePathLines(sb *strings.Builder, lines []string) {
	for _, line := range lines[:min(len(lines), retryPromptMaxPaths)] {
		sb.WriteString("- " + line + "\n")
	}
	if more := len(lines) - retryPromptMaxPaths; more > 0 {
		fmt.Fprintf(sb, "- and %d more\n", more)
	}
	sb.WriteString("\n")
}

// diffFence is the fence of a code block around diff: one backtick longer than
// the longest run of backticks in it, at least three. The run is counted as
// sanitizePromptReturn leaves it: without the invisible characters, which can
// hold two shorter runs apart.
func diffFence(diff string) string {
	longest, run := 2, 0
	for _, c := range text.SanitizeUntrustedString(diff) {
		if c != '`' {
			run = 0
			continue
		}
		run++
		longest = max(longest, run)
	}
	return strings.Repeat("`", longest+1)
}

// promptSafe replaces each NUL byte and each invalid UTF-8 sequence of s with
// one question mark. Claude Code and Qwen get the prompt as an argument, and a
// process with a NUL byte in an argument does not start (GH-7286).
func promptSafe(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "?"), "\x00", "?")
}
