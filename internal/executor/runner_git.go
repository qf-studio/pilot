package executor

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/qf-studio/pilot/internal/executor/secretpatterns"
	"github.com/qf-studio/pilot/internal/procgroup"
)

// syncMainBranch syncs the local main branch with origin after task completion.
// GH-1018: prevents local/remote divergence over time when multiple PRs are merged.
//
// Strategy:
//  1. Detect current branch first (so we can target origin/<branch>, not hardcode main)
//  2. If on a feature branch, skip (don't disrupt worktrees)
//  3. Fetch origin/<branch>
//  4. git merge --ff-only origin/<branch>  ← non-destructive
//
// GH-3018: previously used `git reset --hard origin/main`. That silently
// destroyed local commits when GitHub push-propagation lagged behind the
// immediately-following fetch+reset. `merge --ff-only` is a no-op when
// local is ahead/diverged, and a safe fast-forward when local is behind.
//
// This is opt-in via executor.sync_main_after_task config for the post-task
// call site (runner.go). The epic.go:1498 call site fires unconditionally
// during sequential epic execution — both are now safe.
func (r *Runner) syncMainBranch(ctx context.Context, repoPath string) error {
	log := r.log.With(slog.String("repo", repoPath))
	log.Debug("Syncing main branch with origin")

	// Detect current branch first so we target the correct remote ref.
	branchCmd := gitCommandIn(ctx, repoPath, "rev-parse", "--abbrev-ref", "HEAD")
	branchOutput, err := branchCmd.Output()
	if err != nil {
		return fmt.Errorf("failed to get current branch: %w", err)
	}
	currentBranch := strings.TrimSpace(string(branchOutput))

	// Only sync on main/master. Feature branches and worktrees are off-limits.
	if currentBranch != "main" && currentBranch != "master" {
		log.Debug("Not on main branch, skipping sync", slog.String("branch", currentBranch))
		return nil
	}

	remoteRef := "origin/" + currentBranch

	// Fetch the matching remote ref. Only a GitHub host gets the token, and only
	// a fetch with the token has the hooks off (withGitCredentials).
	fetchCmd := gitCommandIn(ctx, repoPath, "fetch", "origin", currentBranch)
	if originOnGitHub(ctx, repoPath) {
		withGitCredentials(ctx, fetchCmd)
	} else {
		appendGitEnv(fetchCmd, gitNoPromptEnv)
	}
	if output, err := fetchCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("failed to fetch %s: %w: %s", remoteRef, err, output)
	}

	// GH-3018: --ff-only prevents silent commit loss when local is ahead of origin.
	// Fails safely on: (a) local ahead, (b) divergence, (c) dirty working tree.
	output, mergeErr := fastForwardClone(ctx, repoPath, remoteRef, r.chatClones.mergeLimits())
	if mergeErr != nil {
		// All failure modes are safe to skip. Raw git output lets operators
		// distinguish local-ahead vs. divergence vs. dirty tree.
		log.Warn("Skipped main sync — fast-forward not possible (non-fatal)",
			slog.String("branch", currentBranch),
			slog.String("remote_ref", remoteRef),
			slog.Any("error", mergeErr),
			slog.String("git_output", output),
			slog.String("hint", "To sync manually: cd <repo> && git fetch && git merge --ff-only "+remoteRef),
		)
		return nil
	}

	log.Info("Synced main branch with origin", slog.String("branch", currentBranch))
	return nil
}

// gitNoPromptEnv keeps a fetch or a merge from a login prompt on the terminal
// of the daemon. withGitCredentials sets it only when it has a token.
const gitNoPromptEnv = "GIT_TERMINAL_PROMPT=0"

// originOnGitHub reports whether the origin of the clone at dir is on a GitHub
// host, the only host that gets the GitHub token. A local path is none.
//
// Decision: it reads the URL that a fetch uses, after the url.<base>.insteadOf
// rewrites, and not the configured one of originURL: the token goes to the
// host that git connects to.
func originOnGitHub(ctx context.Context, dir string) bool {
	out, err := gitCommandIn(ctx, dir, "remote", "get-url", "origin").Output()
	if err != nil {
		return false
	}
	return isGitHubHost(parseRemoteHost(strings.TrimSpace(string(out))))
}

// cloneMergeOptions are the limits and the arguments of fastForwardClone.
type cloneMergeOptions struct {
	timeout   time.Duration // the merge gets SIGTERM after it
	waitDelay time.Duration // SIGKILL this long after the SIGTERM
	gitArgs   []string      // arguments of git before "merge"
	options   []string      // arguments of the merge
}

// fastForwardClone moves the current branch of repoPath to ref with
// `git merge --ff-only` and returns the trimmed output of git. Git refuses the
// merge when the clone is diverged or a changed or untracked file is in the
// way. A file that git ignores is overwritten, unless m.options holds
// --no-overwrite-ignore.
//
// Decision: the end of ctx does not stop a merge. A stopped merge leaves the
// files that it already wrote, with HEAD at the old commit, and each later
// update of the clone fails until a person cleans it. The merge has its own
// limit, so that one that hangs does not hold the lock of the clone and the
// self-upgrade (CloneMergesInFlight) with no end, and at its end SIGTERM, on
// which git removes its lock files.
func fastForwardClone(ctx context.Context, repoPath, ref string, m cloneMergeOptions) (string, error) {
	mergeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), m.timeout)
	defer cancel()
	cmd := gitCommandIn(mergeCtx, repoPath, slices.Concat(m.gitArgs, []string{"merge", "--ff-only"}, m.options, []string{ref})...)
	if !gitRouteFailed(cmd) {
		cmd.Cancel = func() error { return terminateGit(cmd, m.waitDelay) }
		cmd.WaitDelay = m.waitDelay
	}
	// The checkout of a merge can contact the remote (git-lfs, a partial clone).
	appendGitEnv(cmd, gitNoPromptEnv)
	cloneMergesInFlight.Add(1)
	defer cloneMergesInFlight.Add(-1)
	raw, err := cmd.CombinedOutput()
	output := strings.TrimSpace(string(raw))
	switch {
	case errors.Is(err, exec.ErrWaitDelay):
		// Git ended well and only a child of it still holds the output pipe.
		err = nil
	case err != nil && mergeCtx.Err() != nil:
		err = fmt.Errorf("the merge reached its time limit of %s, the clone can hold half-written files and a person must clean it: %w", m.timeout, err)
	}
	return output, err
}

// terminateGit sends SIGTERM to a git command whose context has ended. On the
// agent route the daemon may signal neither sudo nor git, so the signal goes to
// the process group through sudo, and so does the SIGKILL after waitDelay: the
// kill of os/exec does not reach that group.
func terminateGit(cmd *exec.Cmd, waitDelay time.Duration) error {
	agentUser, agent := agentCmdUser(cmd)
	if !agent {
		return cmd.Process.Signal(syscall.SIGTERM)
	}
	err := killAgentProcessGroup(cmd, agentUser, syscall.SIGTERM)
	for end := time.Now().Add(waitDelay); procgroup.Alive(cmd.Process.Pid); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			return killAgentProcessGroup(cmd, agentUser, syscall.SIGKILL)
		}
	}
	return err
}

const (
	// defaultChatCloneTimeout is how long a chat turn waits for the update of
	// the clone, its own or the one of another turn. It ends the wait and not
	// the update: the fetch and the merge have their own limits below.
	defaultChatCloneTimeout = 15 * time.Second
	// defaultChatCloneInterval is the minimum gap between the starts of two
	// fetches of one clone.
	defaultChatCloneInterval = 60 * time.Second
	// chatCloneFetchTimeout bounds the fetch: a slow first fetch goes on after
	// the turn has stopped waiting for it.
	chatCloneFetchTimeout = 5 * time.Minute
	// chatCloneFetchRetryDelay is the pause before the second fetch when the
	// first one lost a ref lock.
	chatCloneFetchRetryDelay = time.Second
	// chatCloneMergeTimeout bounds the merge; git gets SIGTERM at its end. It is
	// long because a stopped merge leaves half-written files: a large repository
	// or a slow smudge filter (git-lfs) can need more than 5 minutes (GH-7222).
	// It also bounds how long a merge that hangs holds the self-upgrade.
	chatCloneMergeTimeout = 30 * time.Minute
	// chatCloneMergeWaitDelay is the time from the SIGTERM to the SIGKILL, and
	// the wait for a child of an ended merge that holds the output pipe.
	chatCloneMergeWaitDelay = 10 * time.Second
)

var (
	// errChatCloneLimit is the cause of the context of an update when the turn
	// has waited its time. Each other cause is the end of the turn itself.
	errChatCloneLimit = errors.New("the turn stopped waiting for the clone update")
	// errChatTurnCancelled is the error of an update that ended before its
	// merge because its turn was cancelled.
	errChatTurnCancelled = errors.New("the turn was cancelled")
)

// chatTurnCancelled reports whether ctx, the context of an update, ended with
// the turn and not at the time limit of the wait.
func chatTurnCancelled(ctx context.Context) bool {
	return ctx.Err() != nil && !errors.Is(context.Cause(ctx), errChatCloneLimit)
}

// chatCloneUpdates is the in-memory state of refreshCloneForChat. The zero
// value is ready to use; tests set the limits and the clock.
type chatCloneUpdates struct {
	timeout         time.Duration    // defaultChatCloneTimeout when zero
	interval        time.Duration    // defaultChatCloneInterval when zero
	fetchTimeout    time.Duration    // chatCloneFetchTimeout when zero
	fetchRetryDelay time.Duration    // chatCloneFetchRetryDelay when zero
	mergeTimeout    time.Duration    // chatCloneMergeTimeout when zero
	mergeWaitDelay  time.Duration    // chatCloneMergeWaitDelay when zero
	now             func() time.Time // time.Now when nil

	mu     sync.Mutex
	clones map[string]*chatCloneState
}

// chatCloneState is the state of one clone. The fields below lock are guarded
// by it.
type chatCloneState struct {
	// lock holds one token while an update runs. A channel and not a mutex,
	// so that the wait for it can end with a context.
	lock chan struct{}
	// lastStart is the start of the last try to fetch, failed or not. A try
	// that ended because its turn was cancelled does not count.
	lastStart time.Time
	// mergeDue is true when a fetch ended well after its turn had stopped
	// waiting: the next turn merges what it fetched. It stays true when that
	// merge fails, until a merge or a new fetch ends well.
	mergeDue bool
}

// mergeLimits returns the limits of a merge in a project clone.
func (u *chatCloneUpdates) mergeLimits() cloneMergeOptions {
	return cloneMergeOptions{
		timeout:   cmp.Or(u.mergeTimeout, chatCloneMergeTimeout),
		waitDelay: cmp.Or(u.mergeWaitDelay, chatCloneMergeWaitDelay),
	}
}

// state returns the state of the clone at path.
func (u *chatCloneUpdates) state(path string) *chatCloneState {
	u.mu.Lock()
	defer u.mu.Unlock()
	path = filepath.Clean(path)
	st := u.clones[path]
	if st == nil {
		st = &chatCloneState{lock: make(chan struct{}, 1)}
		if u.clones == nil {
			u.clones = map[string]*chatCloneState{}
		}
		u.clones[path] = st
	}
	return st
}

// refreshCloneForChat fetches the base branch of the project clone and
// fast-forwards the clone to it, so that a chat turn reads the newest merged
// code (TASK-697). It starts at most one fetch per clone in the interval and
// returns within the timeout, also when the update goes on: a fetch or a merge
// that has started ends at its own limit, with the lock of the clone held, and
// counts in RunsInFlight until then. It returns no error: a problem gives a
// Warn line and the turn runs with the clone as it is.
func (r *Runner) refreshCloneForChat(ctx context.Context, projectPath string) {
	log := r.log.With(slog.String("project", projectPath))
	skip := func(reason string) {
		log.Debug("Chat: clone update skipped", slog.String("reason", reason))
	}
	if !r.config.EffectiveUseWorktree() {
		skip("use_worktree is false, a ticket run works in the clone itself")
		return
	}
	if projectPath == "" {
		skip("no project path")
		return
	}
	// The .git entry of the path itself: a plain folder below some other
	// repository must not move that repository.
	if _, err := os.Stat(filepath.Join(projectPath, ".git")); err != nil {
		skip("not a git repository")
		return
	}

	u := &r.chatClones
	timeout := cmp.Or(u.timeout, defaultChatCloneTimeout)
	interval := cmp.Or(u.interval, defaultChatCloneInterval)
	now := u.now
	if now == nil {
		now = time.Now
	}

	limitCtx, cancel := context.WithTimeoutCause(ctx, timeout, errChatCloneLimit)
	defer cancel()

	st := u.state(projectPath)
	select {
	case st.lock <- struct{}{}:
	case <-limitCtx.Done():
		if chatTurnCancelled(limitCtx) {
			skip(errChatTurnCancelled.Error())
			return
		}
		log.Warn("Chat: an earlier update of the clone still runs, the turn runs with the clone as it is",
			slog.String("reason", fmt.Sprintf("time limit of %s reached", timeout)))
		return
	}
	start, lastStart := now(), st.lastStart
	fetchDue := lastStart.IsZero() || start.Sub(lastStart) >= interval
	if !fetchDue && !st.mergeDue {
		<-st.lock
		skip("the last update started less than " + interval.String() + " ago")
		return
	}
	if fetchDue {
		st.lastStart = start
	}

	merge := u.mergeLimits()
	merge.gitArgs = secretpatterns.HooksOffArgs()
	merge.options = []string{"--no-overwrite-ignore"}
	update := chatCloneUpdate{
		log:             log,
		repoPath:        projectPath,
		state:           st,
		fetchDue:        fetchDue,
		fetchTimeout:    cmp.Or(u.fetchTimeout, chatCloneFetchTimeout),
		fetchRetryDelay: cmp.Or(u.fetchRetryDelay, chatCloneFetchRetryDelay),
		merge:           merge,
	}

	// The goroutine and not this function releases the lock: a fetch or a merge
	// that has started can outlive the time limit, and the next turn waits for
	// it.
	done := make(chan error, 1)
	go func() {
		err := update.run(limitCtx)
		if errors.Is(err, errChatTurnCancelled) {
			st.lastStart = lastStart
		}
		<-st.lock
		done <- err
	}()
	warn := func(err error) {
		log.Warn("Chat: clone not updated, the turn runs with the clone as it is", slog.Any("reason", err))
	}
	select {
	case err := <-done:
		switch {
		case errors.Is(err, errChatTurnCancelled):
			skip(err.Error())
		case err != nil:
			warn(err)
		}
	case <-limitCtx.Done():
		// The run of the turn ends with the turn, so an update that outlives
		// it counts as a run of its own: a restart must not cut its merge. The
		// self-upgrade does not read this count, it reads CloneMergesInFlight.
		endRun := beginRunInFlight()
		if chatTurnCancelled(limitCtx) {
			skip(errChatTurnCancelled.Error())
		} else {
			warn(fmt.Errorf("time limit of %s reached, the update goes on in the background", timeout))
		}
		go func() {
			defer endRun()
			if err := <-done; err != nil && !errors.Is(err, errChatTurnCancelled) {
				log.Warn("Chat: the clone update in the background failed", slog.Any("reason", err))
			}
		}()
	}
}

// chatCloneUpdate is one update of refreshCloneForChat; its caller holds the
// lock of state.
type chatCloneUpdate struct {
	log                           *slog.Logger
	repoPath                      string
	state                         *chatCloneState
	fetchDue                      bool // false: only the merge that is due
	fetchTimeout, fetchRetryDelay time.Duration
	merge                         cloneMergeOptions
}

// run changes nothing when the clone is not on the base branch. ctx ends when
// the turn stops waiting or is cancelled. Once the turn has stopped waiting,
// run starts no merge after a fetch: the turn may read the files.
func (u chatCloneUpdate) run(ctx context.Context) error {
	branch, err := u.baseBranch(ctx)
	if chatTurnCancelled(ctx) {
		return errChatTurnCancelled
	}
	if ctx.Err() != nil {
		return context.Cause(ctx) // a git command of baseBranch may be killed
	}
	if err != nil {
		return err
	}
	if u.state.mergeDue {
		// Before a new fetch, which can be slow again.
		err := u.fastForward(ctx, branch)
		u.state.mergeDue = err != nil
		if err != nil {
			if !u.fetchDue {
				return err
			}
			u.log.Warn("Chat: the merge of the last fetch failed, a new fetch follows", slog.Any("reason", err))
		}
	}
	if !u.fetchDue {
		return nil
	}
	if err := u.fetch(ctx, branch); err != nil {
		return err
	}
	u.state.mergeDue = false
	if chatTurnCancelled(ctx) {
		return errChatTurnCancelled
	}
	if ctx.Err() != nil {
		u.state.mergeDue = true
		u.log.Debug("Chat: the fetch ended after the time limit of the turn, the next turn merges", slog.String("branch", branch))
		return nil
	}
	return u.fastForward(ctx, branch)
}

// baseBranch returns the branch of the update, on which the clone is: the
// configured base branch of the project, else the branch of origin/HEAD, else
// main or master.
func (u chatCloneUpdate) baseBranch(ctx context.Context) (string, error) {
	current, err := NewGitOperations(u.repoPath).GetCurrentBranch(ctx)
	if err != nil {
		return "", err
	}
	if current == "" {
		current = "detached HEAD"
	}
	// Decision: the settings of the push gate are where this package has the
	// ResolveBaseBranch of a project by its path; each entry point that loads
	// the config registers them.
	branch := SecretGateOptionsFor(ctx, u.repoPath).DefaultBranch
	if branch == "" {
		branch = detectOriginDefaultBranch(ctx, u.repoPath)
	}
	if branch == "" {
		if current != "main" && current != "master" {
			return "", fmt.Errorf("the default branch of origin is not known and the clone is on %q, not on main or master", current)
		}
		branch = current
	}
	if current != branch {
		return "", fmt.Errorf("the clone is on %q, not on the default branch %q", current, branch)
	}
	return branch, nil
}

// fetch updates origin/<branch> within its own limit; the end of ctx stops it
// only when the turn was cancelled.
//
// Decision: a fetch that updated only FETCH_HEAD is tried one more time and is
// then an error. Each fetch in the clone writes that one file, so a merge of
// it can move the clone to a commit of a different fetch, for example of an
// unmerged pull request.
func (u chatCloneUpdate) fetch(ctx context.Context, branch string) error {
	fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), u.fetchTimeout)
	defer cancel()
	stop := context.AfterFunc(ctx, func() {
		if chatTurnCancelled(ctx) {
			cancel()
		}
	})
	defer stop()
	ended := func() error {
		if chatTurnCancelled(ctx) {
			return errChatTurnCancelled
		}
		return fmt.Errorf("the fetch reached its time limit of %s", u.fetchTimeout)
	}

	opts := originFetchOptions{quiet: true, hooksOff: true, ambientLogin: !originOnGitHub(fetchCtx, u.repoPath), noPrompt: true}
	type result struct {
		ref string
		err error
	}
	for try := 1; ; try++ {
		// In a goroutine: a child of a killed fetch can hold the output pipe
		// open, and the wait for it must not hold the lock of the clone.
		fetched := make(chan result, 1)
		go func() {
			ref, err := fetchOriginBranchForWorktree(fetchCtx, u.repoPath, branch, opts)
			fetched <- result{ref, err}
		}()
		var res result
		select {
		case res = <-fetched:
		case <-fetchCtx.Done():
			return ended()
		}
		if res.err != nil {
			if fetchCtx.Err() != nil {
				return ended()
			}
			return res.err
		}
		if res.ref == "origin/"+branch {
			return nil
		}
		if try == 2 {
			return fmt.Errorf("two fetches did not update origin/%s, its ref is locked", branch)
		}
		select {
		case <-time.After(u.fetchRetryDelay):
		case <-fetchCtx.Done():
			return ended()
		}
	}
}

// fastForward merges origin/<branch> into the clone.
func (u chatCloneUpdate) fastForward(ctx context.Context, branch string) error {
	ref := "origin/" + branch
	output, err := fastForwardClone(ctx, u.repoPath, ref, u.merge)
	if err != nil {
		return fmt.Errorf("fast-forward to %s not possible: %w: %s", ref, err, output)
	}
	u.log.Debug("Chat: clone is up to date with origin", slog.String("branch", branch), slog.String("git_output", output))
	return nil
}

// syncNavigatorIndex updates DEVELOPMENT-README.md after task completion.
// It moves completed tasks from "In Progress" to "Completed" section.
// Supports both TASK-XX and GH-XX formats.
func (r *Runner) syncNavigatorIndex(task *Task, status string, executionPath string) error {
	indexPath := filepath.Join(executionPath, ".agent", "DEVELOPMENT-README.md")

	// Check if Navigator index exists
	if _, err := os.Stat(indexPath); os.IsNotExist(err) {
		r.log.Debug("Navigator index not found, skipping sync",
			slog.String("task_id", task.ID),
			slog.String("path", indexPath),
		)
		return nil
	}

	// Read current index
	content, err := os.ReadFile(indexPath)
	if err != nil {
		return fmt.Errorf("failed to read navigator index: %w", err)
	}

	lines := strings.Split(string(content), "\n")
	var result []string
	var taskEntry string
	var taskTitle string
	inProgressSection := false
	completedSection := false
	completedInsertIdx := -1

	// Extract task number for matching (handles GH-XX and TASK-XX)
	taskNum := extractTaskNumber(task.ID)

	for i, line := range lines {
		// Track sections
		if strings.Contains(line, "### In Progress") {
			inProgressSection = true
			completedSection = false
			result = append(result, line)
			continue
		}
		if strings.Contains(line, "### Backlog") || strings.Contains(line, "## Completed") {
			inProgressSection = false
		}
		if strings.Contains(line, "## Completed") {
			completedSection = true
			result = append(result, line)
			// Find where to insert (after the header and any date line)
			completedInsertIdx = len(result)
			continue
		}
		if completedSection && strings.HasPrefix(strings.TrimSpace(line), "| Item") {
			// After table header in completed section
			result = append(result, line)
			completedInsertIdx = len(result)
			continue
		}
		if completedSection && strings.HasPrefix(strings.TrimSpace(line), "|---") {
			result = append(result, line)
			completedInsertIdx = len(result)
			continue
		}

		// Check if this line contains our task in the In Progress table
		if inProgressSection && strings.Contains(line, "|") {
			// Table row format: | GH# | Title | Status |
			// or: | 54 | Speed Optimization ... | 🔄 Pilot executing |
			if strings.Contains(line, task.ID) || (taskNum != "" && containsTaskNumber(line, taskNum)) {
				// Extract title from the row
				parts := strings.Split(line, "|")
				if len(parts) >= 3 {
					taskTitle = strings.TrimSpace(parts[2]) // Title is second column after GH#
				}
				taskEntry = line
				// Skip this line (don't add to result) - we'll move it to completed
				continue
			}
		}

		result = append(result, line)
		_ = i // suppress unused warning
	}

	// If we found a task entry to move
	if taskEntry != "" && completedInsertIdx >= 0 {
		// Create completed entry
		completedEntry := fmt.Sprintf("| %s | %s |", task.ID, taskTitle)

		// Insert at the right position
		newResult := make([]string, 0, len(result)+1)
		newResult = append(newResult, result[:completedInsertIdx]...)
		newResult = append(newResult, completedEntry)
		newResult = append(newResult, result[completedInsertIdx:]...)
		result = newResult

		// Write updated index
		if err := os.WriteFile(indexPath, []byte(strings.Join(result, "\n")), 0644); err != nil {
			return fmt.Errorf("failed to write navigator index: %w", err)
		}

		r.log.Info("Updated Navigator index",
			slog.String("task_id", task.ID),
			slog.String("status", status),
			slog.String("moved_to", "Completed"),
		)
	} else if taskEntry != "" {
		r.log.Debug("Task found but no Completed section to move to",
			slog.String("task_id", task.ID),
		)
	} else {
		r.log.Debug("Task not found in Navigator index In Progress section",
			slog.String("task_id", task.ID),
		)
	}

	return nil
}

// updateNavigatorDocsAfterTask updates the Navigator files of the workspace
// after a successful task: the index (GH-57), the archive of the task
// document (GH-1063), the feature matrix (GH-1388) and the completion marker
// (GH-1064).
//
// TASK-651: with run_as_user set it writes nothing and logs one Info line.
// The steps run after the PR is created: the session is over, the commit is
// pushed, and the agent workspace is removed after the run, so only the
// daemon would read them.
func (r *Runner) updateNavigatorDocsAfterTask(log *slog.Logger, task *Task, result *ExecutionResult, modifiedFiles []string, executionPath string) {
	if runAsSettingsNow() != nil {
		log.Info("Navigator files after the task skipped: run_as_user is set and the agent workspace is removed after the run",
			slog.String("task_id", task.ID),
			slog.String("skipped", "index sync, task doc archive, feature matrix, context marker"),
		)
		return
	}

	// Sync Navigator index (GH-57) - update DEVELOPMENT-README.md
	if syncErr := r.syncNavigatorIndex(task, "completed", executionPath); syncErr != nil {
		log.Warn("Failed to sync Navigator index", slog.Any("error", syncErr))
	}

	// GH-1063: Archive completed task documentation
	agentPath := filepath.Join(executionPath, ".agent")
	if archiveErr := ArchiveTaskDoc(agentPath, task.ID); archiveErr != nil {
		log.Warn("Failed to archive task documentation", slog.Any("error", archiveErr))
	}

	// GH-1388: Update feature matrix for feature tasks
	if strings.HasPrefix(strings.ToLower(task.Title), "feat(") {
		ver := "unknown"
		if r.config != nil && r.config.Version != "" {
			ver = r.config.Version
		}
		if fmErr := UpdateFeatureMatrix(agentPath, task, ver); fmErr != nil {
			log.Warn("Failed to update feature matrix", slog.Any("error", fmErr))
		}
	}

	// GH-1064: Create context marker for completed task
	marker := &ContextMarker{
		Name:        fmt.Sprintf("task-completed-%s", task.ID),
		Description: fmt.Sprintf("Task completed: %s", task.Title),
		TaskID:      task.ID,
		CurrentFocus: fmt.Sprintf("Completed %s. %d files changed, %d lines added, %d removed. Cost: $%.2f.",
			task.Title, result.FilesChanged, result.LinesAdded, result.LinesRemoved,
			result.EstimatedCostUSD),
	}

	// Add modified files list (GH-1388)
	if len(modifiedFiles) > 0 {
		marker.CurrentFocus += fmt.Sprintf(" Modified: %s.", strings.Join(modifiedFiles, ", "))
	}

	// Add commit SHA and PR info if available
	if result.CommitSHA != "" {
		marker.Commits = append(marker.Commits, result.CommitSHA)
	}
	if result.PRUrl != "" {
		marker.CurrentFocus += fmt.Sprintf(" PR: %s", result.PRUrl)
	}

	if createMarkerErr := CreateMarker(agentPath, marker); createMarkerErr != nil {
		log.Warn("Failed to create completion marker", slog.Any("error", createMarkerErr))
	} else {
		log.Debug("Created completion context marker", slog.String("marker_path", marker.FilePath))
	}
}

// maybeInitNavigator initializes Navigator structure if not present.
// This enables auto-init for projects that don't have .agent/ yet.
// With navigator.bootstrap=auto it then runs the one-time bootstrap session
// while the README still carries a placeholder section.
//
// executionPath is where the scaffold lives (a worktree when isolation is
// active); projectPath is the registered clone path the config knows, used for
// the per-project `navigator: false` lookup (GH-5739) and the clone the git
// exclude asks whether baseBranch (task.BaseBranch) tracks the folder
// (TASK-690).
func (r *Runner) maybeInitNavigator(ctx context.Context, executionPath, projectPath, baseBranch string) error {
	initializer, err := NewNavigatorInitializer(r.log)
	if err != nil {
		return fmt.Errorf("failed to create navigator initializer: %w", err)
	}

	if !initializer.IsInitialized(executionPath) {
		r.log.Info("Auto-initializing Navigator for project",
			slog.String("path", executionPath),
		)
		if err := initializer.Initialize(executionPath); err != nil {
			// TASK-690: a scaffold that failed in the middle left files;
			// they stay out of git as a whole scaffold does.
			excludeNavigatorFromGit(ctx, r.log, executionPath, projectPath, baseBranch)
			return err
		}
	}
	// TASK-690: the scaffold (or a folder already there) stays out of git
	// when the base branch of the task does not track it.
	excludeNavigatorFromGit(ctx, r.log, executionPath, projectPath, baseBranch)

	r.maybeBootstrapNavigator(ctx, executionPath, projectPath)
	return nil
}

// extractTaskNumber extracts the numeric part from task IDs like "GH-57" or "TASK-123"
func extractTaskNumber(taskID string) string {
	// Handle GH-XX format
	if strings.HasPrefix(taskID, "GH-") {
		return strings.TrimPrefix(taskID, "GH-")
	}
	// Handle TASK-XX format
	if strings.HasPrefix(taskID, "TASK-") {
		return strings.TrimPrefix(taskID, "TASK-")
	}
	return taskID
}

// containsTaskNumber checks if a line contains a task number in various formats
func containsTaskNumber(line, taskNum string) bool {
	// Check for "| 57 |" or "| GH-57 |" or "| TASK-57 |" patterns
	patterns := []string{
		fmt.Sprintf("| %s ", taskNum),
		fmt.Sprintf("|%s ", taskNum),
		fmt.Sprintf("| %s|", taskNum),
		fmt.Sprintf("|%s|", taskNum),
		fmt.Sprintf("GH-%s", taskNum),
		fmt.Sprintf("TASK-%s", taskNum),
	}
	for _, p := range patterns {
		if strings.Contains(line, p) {
			return true
		}
	}
	return false
}

// ExtractRepoName extracts the repository name from "owner/repo" format.
// Returns just the repo part (e.g., "pilot" from "qf-studio/pilot").
func ExtractRepoName(repo string) string {
	parts := strings.Split(repo, "/")
	if len(parts) == 2 {
		return parts[1]
	}
	return repo
}

// ValidateRepoProjectMatch validates that a source repo matches the project path.
// This is a defense against cross-project execution (GH-386).
// Returns an error if there's a mismatch between repo name and project directory name.
func ValidateRepoProjectMatch(sourceRepo, projectPath string) error {
	if sourceRepo == "" || projectPath == "" {
		return nil // Nothing to validate
	}

	repoName := ExtractRepoName(sourceRepo)
	projectDir := filepath.Base(projectPath)

	// Normalize for comparison (case-insensitive)
	repoName = strings.ToLower(repoName)
	projectDir = strings.ToLower(projectDir)

	if repoName != projectDir {
		return fmt.Errorf(
			"repo/project mismatch: issue from '%s' but executing in '%s' (expected project directory '%s')",
			sourceRepo, projectPath, repoName,
		)
	}

	return nil
}
