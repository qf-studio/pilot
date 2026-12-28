package executor

import (
	"context"
	"errors"
	"log/slog"
	"os/exec"
	"strings"
	"time"
)

// repairTitleTimeout is the limit of the read of the title of the first pull
// request (GH-7294). A variable so tests can shorten it.
var repairTitleTimeout = 30 * time.Second

// fixContinuesPR reports whether the checked-out branch holds the commits of the
// pull request that task repairs: task.FixFromSHA is an ancestor of HEAD. It is
// false when the branch was cut again from the base branch, and when the check
// fails.
func (r *Runner) fixContinuesPR(ctx context.Context, task *Task, git *GitOperations) bool {
	if task.FixFromSHA == "" {
		return false
	}
	_, err := git.gitOutput(ctx, "merge-base", "--is-ancestor", task.FixFromSHA, "HEAD")
	if err == nil {
		return true
	}
	// Exit code 1 is the answer "not an ancestor".
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		r.log.Warn("Could not check that the branch holds the commits of the first pull request",
			slog.String("task_id", task.ID),
			slog.Int("from_pr", task.FromPR),
			slog.String("sha", task.FixFromSHA),
			slog.Any("error", err),
		)
	}
	return false
}

// firstPRRepo returns the repository ("owner/repo") of the pull request that task
// repairs, for the --repo of gh (GH-7306): task.SourceRepo, or the remote origin
// of the clone for a task from the queue of the dispatcher, which has none. It is
// empty, and gh chooses, when origin is not on github.com or cannot be read.
//
// Decision: the host is from the URL that git connects to, after the
// url.<base>.insteadOf rewrites, as in resolveGitRemote and originOnGitHub, so the
// host and the repository are of the same URL.
func firstPRRepo(ctx context.Context, task *Task, git *GitOperations) string {
	out, err := git.gitOutput(ctx, "remote", "get-url", "origin")
	if err != nil || !strings.EqualFold(parseRemoteHost(strings.TrimSpace(out)), "github.com") {
		return ""
	}
	owner, repo, err := resolveOwnerRepoForBasePresence(ctx, task, git.ProjectPath())
	if err != nil {
		return ""
	}
	return owner + "/" + repo
}

// pullRequestTitle returns the title for the pull request of task, without a
// ticket number in front. It is task.Title, except for a repair ticket of
// autopilot whose run went on with the commits of the pull request FromPR
// (GH-7294): the new pull request holds the whole change, so it gets the title
// of the first one. A first pull request that is already merged gives task.Title:
// its title is in the release notes, and a second one would count the change
// twice (GH-7306). Each problem with that title gives task.Title and a warning.
func (r *Runner) pullRequestTitle(ctx context.Context, task *Task, git *GitOperations, log *slog.Logger) string {
	if !IsGeneratedRepairTitle(task.Title) || task.FromPR <= 0 || !task.continuesFixPR {
		return task.Title
	}

	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), repairTitleTimeout)
	defer cancel()

	title, state, err := git.GetPRTitle(readCtx, task.FromPR, firstPRRepo(readCtx, task, git))
	if err == nil && state == "MERGED" {
		log.Info("The first pull request is merged, the new one gets the title of the repair ticket",
			slog.String("task_id", task.ID),
			slog.Int("from_pr", task.FromPR),
		)
		return task.Title
	}
	if err == nil {
		title = StripIssuePrefix(strings.TrimSpace(title))
		err = validatePRTitle(title)
	}
	if err != nil {
		log.Warn("No usable title of the first pull request, the new one gets the title of the repair ticket",
			slog.String("task_id", task.ID),
			slog.Int("from_pr", task.FromPR),
			slog.Any("error", err),
		)
		return task.Title
	}
	return title
}
