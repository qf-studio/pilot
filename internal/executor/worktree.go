package executor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/qf-studio/pilot/internal/executor/secretpatterns"
)

// PooledWorktree represents a worktree in the pool.
type PooledWorktree struct {
	Path      string    // Absolute path to the worktree directory
	CreatedAt time.Time // When this worktree was created
	InUse     bool      // Whether currently acquired
}

// WorktreeManager handles git worktree creation and cleanup for isolated task execution.
// GH-936: Enables Pilot to work in repos where users have uncommitted changes.
// GH-1078: Supports worktree pooling for sequential mode to save 500ms-2s per task.
type WorktreeManager struct {
	repoPath string
	mu       sync.Mutex
	active   map[string]string // taskID -> worktreePath
	createMu *sync.Mutex       // GH-1312: Serializes worktree creation to avoid git race conditions; GH-6804: shared by every manager of the repository (repoCreationLock)

	// baseBranch is the configured branch new worktrees are based on (the
	// project's default_branch / branch_from, as carried by Task.BaseBranch).
	// Empty means "detect it from the repo"; see resolveBaseBranch. Guarded by mu.
	baseBranch string

	// Pool support (GH-1078)
	pool     []*PooledWorktree // Pre-created worktrees for reuse
	poolSize int               // Configured pool size (0 = disabled)
	poolMu   sync.Mutex        // Protects pool operations
}

// repoCreationLocks holds the creation lock of each repository: the key is
// the canonical repository path (canonicalRepoPath), the value a *sync.Mutex.
var repoCreationLocks sync.Map

// worktreeCreationSectionHook is a test seam: when non-nil it is called inside
// the creation section (with the repository creation lock held). It is nil in
// production.
var worktreeCreationSectionHook func()

// repoCreationLock returns the one creation lock of the repository at
// repoPath. Every WorktreeManager of one repository shares it, so two runs of
// one repository never run `git worktree add` at the same time (GH-1312), even
// though each run builds its own manager.
//
// Decision: a lock per repository, not a manager per repository — a manager
// holds the base branch of its task (SetBaseBranch), and two tasks of one
// repository can have different base branches (GH-6804).
//
// The holder of the lock can wait for the network, and the wait for the lock
// does not end with a context. What bounds the time for the network is the
// fetch of the base branch: two tries at most, each with the limit
// worktreeFetchTimeout and the wait delay after it, and no second try after
// one that reached its limit (fetchOriginBranchForWorktree, GH-7263).
func repoCreationLock(repoPath string) *sync.Mutex {
	lock, _ := repoCreationLocks.LoadOrStore(canonicalRepoPath(repoPath), new(sync.Mutex))
	return lock.(*sync.Mutex)
}

// canonicalRepoPath returns the absolute path of repoPath with symbolic links
// resolved, so each spelling of one repository gives one key. When a step
// fails it returns the cleaned path of the step before.
func canonicalRepoPath(repoPath string) string {
	abs, err := filepath.Abs(repoPath)
	if err != nil {
		return filepath.Clean(repoPath)
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return abs
	}
	return resolved
}

// liveWorktrees is the set of the worktree paths a run of this process uses:
// each path a manager holds in its active map, in the cleaned form
// (filepath.Clean). The cleanup of stale worktrees of one run reads it so it
// never removes the worktree of a different run of the same repository: each
// run builds its own manager, so no active map sees the others (GH-6811).
var (
	liveWorktreesMu sync.Mutex
	liveWorktrees   = make(map[string]struct{})
)

// registerLiveWorktree records path as the worktree of a run in flight.
func registerLiveWorktree(path string) {
	liveWorktreesMu.Lock()
	defer liveWorktreesMu.Unlock()
	liveWorktrees[filepath.Clean(path)] = struct{}{}
}

// unregisterLiveWorktree removes path from the live worktrees.
func unregisterLiveWorktree(path string) {
	liveWorktreesMu.Lock()
	defer liveWorktreesMu.Unlock()
	delete(liveWorktrees, filepath.Clean(path))
}

// isLiveWorktree reports whether path is the worktree of a run in flight. A
// path that git lists can be another spelling of the registered one (a
// temporary directory behind a symbolic link), so when the cleaned path is not
// in the set it compares the canonical paths (canonicalRepoPath).
func isLiveWorktree(path string) bool {
	liveWorktreesMu.Lock()
	defer liveWorktreesMu.Unlock()
	if _, ok := liveWorktrees[filepath.Clean(path)]; ok {
		return true
	}
	canonical := canonicalRepoPath(path)
	for live := range liveWorktrees {
		if canonicalRepoPath(live) == canonical {
			return true
		}
	}
	return false
}

// NewWorktreeManager creates a worktree manager for the given repository.
func NewWorktreeManager(repoPath string) *WorktreeManager {
	return &WorktreeManager{
		repoPath: repoPath,
		createMu: repoCreationLock(repoPath),
		active:   make(map[string]string),
		pool:     make([]*PooledWorktree, 0),
		poolSize: 0,
	}
}

// NewWorktreeManagerWithPool creates a worktree manager with pool support.
// poolSize specifies the number of worktrees to pre-create (0 = no pooling).
// GH-1078: Worktree pooling saves 500ms-2s per task in sequential mode.
func NewWorktreeManagerWithPool(repoPath string, poolSize int) *WorktreeManager {
	return &WorktreeManager{
		repoPath: repoPath,
		createMu: repoCreationLock(repoPath),
		active:   make(map[string]string),
		pool:     make([]*PooledWorktree, 0, poolSize),
		poolSize: poolSize,
	}
}

// SetBaseBranch sets the branch new worktrees are based on when the caller
// does not pass an explicit base ref. It is the project's configured
// default_branch / branch_from (Task.BaseBranch); an empty or blank value
// restores auto-detection from the repository.
func (m *WorktreeManager) SetBaseBranch(branch string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.baseBranch = strings.TrimSpace(branch)
}

// defaultWorktreeBaseBranch is what the worktree base falls back to when
// nothing is configured and the repository does not say what its default
// branch is. It is the historical behaviour, so repos that never needed
// anything else are unaffected.
const defaultWorktreeBaseBranch = "main"

// resolveBaseBranch returns the branch name (without the "origin/" prefix)
// that worktrees are based on and fetched from. Resolution order:
//
//  1. The configured branch (SetBaseBranch).
//  2. The branch refs/remotes/origin/HEAD points at, which `git clone` sets.
//  3. "main".
//
// Previously every worktree was hardcoded to origin/main, so a repository
// whose default branch is anything else (master, mainline, develop, ...)
// failed every task at worktree creation with "couldn't find remote ref main".
func (m *WorktreeManager) resolveBaseBranch(ctx context.Context) string {
	m.mu.Lock()
	configured := m.baseBranch
	m.mu.Unlock()
	if configured != "" {
		return configured
	}

	if detected := detectOriginDefaultBranch(ctx, m.repoPath); detected != "" {
		return detected
	}
	return defaultWorktreeBaseBranch
}

// detectOriginDefaultBranch returns the branch refs/remotes/origin/HEAD points
// at, or "" when it is unset. It keeps any slashes in the branch name
// ("release/1.x"), which a split on "/" would lose.
func detectOriginDefaultBranch(ctx context.Context, repoDir string) string {
	cmd := gitCommandIn(ctx, repoDir, "symbolic-ref", "--short", "refs/remotes/origin/HEAD")
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimPrefix(strings.TrimSpace(string(out)), "origin/")
}

// WorktreeResult contains the worktree path and cleanup function.
// The Cleanup function MUST be called when execution completes (success or failure).
type WorktreeResult struct {
	Path    string
	Cleanup func()
}

// CreateWorktree creates an isolated worktree for task execution.
// Returns a WorktreeResult containing the path and a cleanup function.
//
// CRITICAL: The cleanup function is safe to call multiple times and handles:
// - Normal completion
// - Context cancellation
// - Panic recovery (via defer in caller)
// - Process termination (best-effort via runtime finalizer)
//
// Usage:
//
//	result, err := manager.CreateWorktree(ctx, taskID)
//	if err != nil {
//	    return err
//	}
//	defer result.Cleanup() // Always cleanup, even on panic
//
//	// ... use result.Path for execution ...
func (m *WorktreeManager) CreateWorktree(ctx context.Context, taskID string) (*WorktreeResult, error) {
	// Generate unique worktree path using taskID and timestamp to handle concurrent tasks
	worktreeName := fmt.Sprintf("pilot-worktree-%s-%d", sanitizeBranchName(taskID), time.Now().UnixNano())
	worktreePath := filepath.Join(os.TempDir(), worktreeName)

	// GH-1312: Serialize worktree creation to avoid git race conditions.
	// Git's worktree implementation has internal races on .git/worktrees/*/commondir
	// when multiple worktrees are created concurrently. Rather than relying solely on
	// retries, we serialize creation operations while still allowing concurrent execution
	// in the worktrees themselves.
	m.createMu.Lock()
	defer m.createMu.Unlock()
	if worktreeCreationSectionHook != nil {
		worktreeCreationSectionHook()
	}

	// Create worktree from HEAD (current commit of default branch)
	// Retry with exponential backoff to handle git race conditions on concurrent worktree creation
	// (git has internal races on .git/worktrees/*/commondir when creating multiple worktrees concurrently)
	var output []byte
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		cmd := gitCommandIn(ctx, m.repoPath, "worktree", "add", "--detach", worktreePath, "HEAD")
		output, err = cmd.CombinedOutput()
		if err == nil {
			break
		}
		// Check for transient git worktree race condition errors
		outputStr := string(output)
		if strings.Contains(outputStr, "commondir") || strings.Contains(outputStr, "gitdir") {
			time.Sleep(time.Duration(10*(attempt+1)) * time.Millisecond)
			continue
		}
		// Non-transient error, don't retry
		break
	}
	if err != nil {
		return nil, fmt.Errorf("failed to create worktree: %w: %s", err, output)
	}

	// Track active worktree
	m.mu.Lock()
	m.active[taskID] = worktreePath
	m.mu.Unlock()
	registerLiveWorktree(worktreePath)

	// Create cleanup function with panic-safe, idempotent behavior
	var cleanupOnce sync.Once
	cleanup := func() {
		cleanupOnce.Do(func() {
			m.cleanupWorktree(taskID, worktreePath)
		})
	}

	return &WorktreeResult{
		Path:    worktreePath,
		Cleanup: cleanup,
	}, nil
}

// cleanupWorktree removes a worktree and cleans up tracking state.
// This is called by the cleanup function returned from CreateWorktree.
func (m *WorktreeManager) cleanupWorktree(taskID, worktreePath string) {
	// Remove from tracking first
	m.mu.Lock()
	delete(m.active, taskID)
	m.mu.Unlock()
	unregisterLiveWorktree(worktreePath)

	// Remove the git worktree reference
	// Use --force to handle any uncommitted changes in the worktree
	removeCmd := gitCommand(context.Background(), m.repoPath, "-C", m.repoPath, "worktree", "remove", "--force", worktreePath)
	_ = removeCmd.Run() // Ignore error - worktree may already be removed

	// Belt and suspenders: also remove the directory if it still exists
	// This handles edge cases where git worktree remove didn't fully clean up
	_ = os.RemoveAll(worktreePath)

	// Prune stale worktree references from git
	pruneCmd := gitCommand(context.Background(), m.repoPath, "-C", m.repoPath, "worktree", "prune")
	_ = pruneCmd.Run()
}

// CleanupAll removes all active worktrees managed by this instance.
// Useful for graceful shutdown or error recovery.
func (m *WorktreeManager) CleanupAll() {
	m.mu.Lock()
	active := make(map[string]string)
	for k, v := range m.active {
		active[k] = v
	}
	m.mu.Unlock()

	for taskID, path := range active {
		m.cleanupWorktree(taskID, path)
	}
}

// ActiveCount returns the number of active worktrees.
func (m *WorktreeManager) ActiveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.active)
}

// WarmPool pre-creates poolSize worktrees for fast acquisition.
// GH-1078: Called at Runner startup when worktree pooling is enabled.
// Each pooled worktree is created in detached HEAD state at origin/<base branch>.
func (m *WorktreeManager) WarmPool(ctx context.Context) error {
	if m.poolSize <= 0 {
		return nil // Pooling disabled
	}

	m.poolMu.Lock()
	defer m.poolMu.Unlock()

	// Already warmed?
	if len(m.pool) >= m.poolSize {
		return nil
	}

	slog.Info("Warming worktree pool",
		slog.Int("pool_size", m.poolSize),
		slog.String("repo", m.repoPath),
	)

	for i := len(m.pool); i < m.poolSize; i++ {
		pooledWT, err := m.createPooledWorktree(ctx, i)
		if err != nil {
			slog.Warn("Failed to create pooled worktree",
				slog.Int("index", i),
				slog.Any("error", err),
			)
			// Continue trying to create remaining worktrees
			continue
		}
		m.pool = append(m.pool, pooledWT)
	}

	slog.Info("Worktree pool warmed",
		slog.Int("created", len(m.pool)),
		slog.Int("target", m.poolSize),
	)

	return nil
}

// createPooledWorktree creates a single worktree for the pool.
func (m *WorktreeManager) createPooledWorktree(ctx context.Context, index int) (*PooledWorktree, error) {
	// Pool paths use consistent naming: /tmp/pilot-worktree-pool-N/
	worktreePath := filepath.Join(os.TempDir(), fmt.Sprintf("pilot-worktree-pool-%d", index))

	// Remove any existing directory at this path
	_ = os.RemoveAll(worktreePath)

	// Remove any stale git worktree reference
	pruneCmd := gitCommandIn(ctx, m.repoPath, "worktree", "prune")
	_ = pruneCmd.Run()

	// Fetch latest origin/<base branch> to ensure fresh base.
	// GH-5449: same fallback rule as CreateWorktreeWithBranch — a fetch that
	// fails to update refs/remotes/origin/<base branch> must not be silently treated
	// as non-fatal, since this worktree is later reset onto a task branch by
	// preparePooledWorktree.
	baseRef, err := fetchOriginBranchForWorktree(ctx, m.repoPath, m.resolveBaseBranch(ctx))
	if err != nil {
		return nil, fmt.Errorf("failed to prepare pooled worktree base: %w", err)
	}

	// Create worktree in detached HEAD state at the resolved base
	cmd := gitCommandIn(ctx, m.repoPath, "worktree", "add", "--detach", worktreePath, baseRef)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("failed to create pooled worktree: %w: %s", err, output)
	}

	logWorktreeBaseResolved(fmt.Sprintf("pool-warm-%d", index), "(detached)", worktreePath, baseRef)

	return &PooledWorktree{
		Path:      worktreePath,
		CreatedAt: time.Now().UTC(),
		InUse:     false,
	}, nil
}

// Acquire gets a worktree from the pool and prepares it for the given branch.
// If the pool is empty, falls back to CreateWorktreeWithBranch.
// GH-1078: Reuses pooled worktrees by running git clean -fd && git checkout -B <branch>.
//
// Returns a WorktreeResult with a cleanup function that calls Release instead of destroying.
func (m *WorktreeManager) Acquire(ctx context.Context, taskID, branchName, baseBranch string) (*WorktreeResult, error) {
	m.poolMu.Lock()

	// Find an available worktree in the pool
	var acquired *PooledWorktree
	for _, wt := range m.pool {
		if !wt.InUse {
			wt.InUse = true
			acquired = wt
			break
		}
	}

	m.poolMu.Unlock()

	// Pool empty or no available worktrees - fall back to standard creation
	if acquired == nil {
		slog.Debug("Pool empty, falling back to CreateWorktreeWithBranch",
			slog.String("task_id", taskID),
		)
		return m.CreateWorktreeWithBranch(ctx, taskID, branchName, baseBranch)
	}

	slog.Info("Acquired pooled worktree",
		slog.String("task_id", taskID),
		slog.String("path", acquired.Path),
		slog.String("branch", branchName),
	)

	// Prepare the pooled worktree for this task
	if err := m.preparePooledWorktree(ctx, acquired, branchName, baseBranch); err != nil {
		// Mark as not in use and fall back
		m.poolMu.Lock()
		acquired.InUse = false
		m.poolMu.Unlock()

		slog.Warn("Failed to prepare pooled worktree, falling back to create",
			slog.String("path", acquired.Path),
			slog.Any("error", err),
		)
		return m.CreateWorktreeWithBranch(ctx, taskID, branchName, baseBranch)
	}

	// Track as active
	m.mu.Lock()
	m.active[taskID] = acquired.Path
	m.mu.Unlock()
	registerLiveWorktree(acquired.Path)

	// Create cleanup function that releases back to pool instead of destroying
	var cleanupOnce sync.Once
	cleanup := func() {
		cleanupOnce.Do(func() {
			m.Release(taskID, acquired)
		})
	}

	return &WorktreeResult{
		Path:    acquired.Path,
		Cleanup: cleanup,
	}, nil
}

// preparePooledWorktree cleans and switches a pooled worktree to the target branch.
// Runs: git clean -fd, the removal of an untracked Navigator folder (TASK-690),
// git reset --hard <base> and git checkout -B <branch> <base>.
func (m *WorktreeManager) preparePooledWorktree(ctx context.Context, wt *PooledWorktree, branchName, baseBranch string) error {
	// Determine base ref
	branch := m.resolveBaseBranch(ctx)
	baseRef := "origin/" + branch
	if baseBranch != "" {
		baseRef = baseBranch
	}

	// Fetch latest to ensure we have fresh refs
	fetchCmd := gitCommandIn(ctx, wt.Path, "fetch", "origin", branch)
	withGitCredentials(ctx, fetchCmd)
	_, _ = fetchCmd.CombinedOutput() // Non-fatal

	// Clean any leftover files from previous task
	cleanCmd := gitCommandIn(ctx, wt.Path, "clean", "-fd")
	if output, err := cleanCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git clean failed: %w: %s", err, output)
	}

	// TASK-690: git clean keeps ignored paths, and the info/exclude line of
	// the Navigator folder ignores it: the folder of the last task would
	// stay. Remove it when baseRef does not track it. A tracked folder is
	// restored by the reset below; its ignored files (a line of Pilot from
	// before the base branch tracked the folder) go with git clean -x.
	if tracked, err := navigatorTrackedAtRef(ctx, wt.Path, baseRef, ""); err == nil && tracked {
		cleanNavCmd := gitCommandIn(ctx, wt.Path, "clean", "-fdx", "--", ".agent")
		if output, err := cleanNavCmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git clean of the Navigator folder failed: %w: %s", err, output)
		}
	} else if err := agentRemoveAll(ctx, filepath.Join(wt.Path, ".agent")); err != nil {
		return fmt.Errorf("remove the Navigator folder of the last task: %w", err)
	}

	// Reset to base ref (discard any local changes).
	// SAFE: this is an isolated pooled worktree (tmp dir), not a user-facing
	// branch. Unlike syncMainBranch (GH-3018), there are no local commits
	// that could be silently lost here — the worktree is reused across tasks
	// and reset to baseRef at the start of each one by design.
	resetCmd := gitCommandIn(ctx, wt.Path, "reset", "--hard", baseRef)
	if output, err := resetCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git reset failed: %w: %s", err, output)
	}

	// Create/reset the target branch
	checkoutCmd := gitCommandIn(ctx, wt.Path, "checkout", "-B", branchName, baseRef)
	if output, err := checkoutCmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git checkout failed: %w: %s", err, output)
	}

	return nil
}

// Release returns a worktree to the pool after task completion.
// Validates the worktree is in a clean state before returning to pool.
// GH-1078: If validation fails, the worktree is recreated.
func (m *WorktreeManager) Release(taskID string, wt *PooledWorktree) {
	// Remove from active tracking
	m.mu.Lock()
	delete(m.active, taskID)
	m.mu.Unlock()
	unregisterLiveWorktree(wt.Path)

	// Validate worktree is still usable
	if !m.validatePooledWorktree(wt) {
		slog.Warn("Released worktree failed validation, will recreate",
			slog.String("path", wt.Path),
		)
		// Try to recreate it
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		m.poolMu.Lock()
		// Find index of this worktree in pool
		for i, pooledWT := range m.pool {
			if pooledWT == wt {
				// Remove from pool
				m.pool = append(m.pool[:i], m.pool[i+1:]...)

				// Clean up the broken worktree
				_ = os.RemoveAll(wt.Path)
				pruneCmd := gitCommand(context.Background(), m.repoPath, "-C", m.repoPath, "worktree", "prune")
				_ = pruneCmd.Run()

				// Create a new one
				newWT, err := m.createPooledWorktree(ctx, i)
				if err == nil {
					m.pool = append(m.pool, newWT)
				}
				break
			}
		}
		m.poolMu.Unlock()
		return
	}

	// Mark as available
	m.poolMu.Lock()
	wt.InUse = false
	m.poolMu.Unlock()

	slog.Debug("Released worktree back to pool",
		slog.String("task_id", taskID),
		slog.String("path", wt.Path),
	)
}

// validatePooledWorktree checks if a worktree is in a valid state for reuse.
func (m *WorktreeManager) validatePooledWorktree(wt *PooledWorktree) bool {
	// Check directory exists
	if _, err := os.Stat(wt.Path); err != nil {
		return false
	}

	// Check .git file exists (indicates valid worktree)
	gitFile := filepath.Join(wt.Path, ".git")
	if _, err := os.Stat(gitFile); err != nil {
		return false
	}

	// Check git status runs without error
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	statusCmd := gitCommandIn(ctx, wt.Path, "status", "--porcelain")
	if err := statusCmd.Run(); err != nil {
		return false
	}

	return true
}

// Close drains the worktree pool and removes all pooled worktrees.
// Should be called during graceful shutdown.
// GH-1078: Ensures clean shutdown without leaving orphaned worktrees.
func (m *WorktreeManager) Close() {
	m.poolMu.Lock()
	defer m.poolMu.Unlock()

	if len(m.pool) == 0 {
		return
	}

	slog.Info("Draining worktree pool",
		slog.Int("count", len(m.pool)),
	)

	for _, wt := range m.pool {
		unregisterLiveWorktree(wt.Path)

		// Remove the git worktree reference
		removeCmd := gitCommand(context.Background(), m.repoPath, "-C", m.repoPath, "worktree", "remove", "--force", wt.Path)
		_ = removeCmd.Run()

		// Remove directory if still exists
		_ = os.RemoveAll(wt.Path)
	}

	// Clear pool
	m.pool = m.pool[:0]

	// Prune any stale references
	pruneCmd := gitCommand(context.Background(), m.repoPath, "-C", m.repoPath, "worktree", "prune")
	_ = pruneCmd.Run()

	slog.Info("Worktree pool drained")
}

// PoolSize returns the configured pool size.
func (m *WorktreeManager) PoolSize() int {
	return m.poolSize
}

// PoolAvailable returns the number of available (not in use) worktrees in the pool.
func (m *WorktreeManager) PoolAvailable() int {
	m.poolMu.Lock()
	defer m.poolMu.Unlock()

	count := 0
	for _, wt := range m.pool {
		if !wt.InUse {
			count++
		}
	}
	return count
}

// sanitizeBranchName converts a task ID into a safe worktree directory name.
func sanitizeBranchName(taskID string) string {
	result := make([]byte, 0, len(taskID))
	for i := 0; i < len(taskID); i++ {
		c := taskID[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
			result = append(result, c)
		} else {
			result = append(result, '-')
		}
	}
	return string(result)
}

// worktreeFetchRetryDelay is the pause before retrying a failed origin/<branch>
// fetch when FETCH_HEAD wasn't updated by the first attempt.
// GH-5449: ref-lock contention between concurrent fetches (e.g. two Pilot
// tasks fetching the same clone) typically clears within a second.
const worktreeFetchRetryDelay = 500 * time.Millisecond

const (
	// worktreeFetchTimeout bounds one try of the fetch; git gets SIGTERM at its
	// end. The other runs of the repository wait for the fetch (GH-7263).
	worktreeFetchTimeout = 10 * time.Minute
	// worktreeFetchWaitDelay is the time from the SIGTERM to the SIGKILL, and
	// the wait for a child of an ended git (ssh, git-remote-https) that holds
	// the output pipe.
	worktreeFetchWaitDelay = 5 * time.Second
)

// worktreeFetchTimeoutForTest is a test seam: when it is not zero it is the
// limit in place of worktreeFetchTimeout, in nanoseconds. It is zero in
// production, and atomic because a fetch of an earlier test can still run.
var worktreeFetchTimeoutForTest atomic.Int64

// errWorktreeFetchLimit is the cause of the context of a try that reached
// worktreeFetchTimeout. Each other cause is the end of the context of the caller.
var errWorktreeFetchLimit = errors.New("the fetch reached its limit")

// fetchHeadWasWritten reports whether a `git fetch` invocation's combined
// output shows it wrote FETCH_HEAD (a "* branch ... -> FETCH_HEAD" line),
// even if the fetch went on to fail updating refs/remotes/origin/<branch> (e.g.
// a ref-lock race). GH-5449: when true, FETCH_HEAD reflects the fetch that
// was just run and is safe to use as a base ref even though the local
// origin/<branch> tracking ref update lost the race.
func fetchHeadWasWritten(output string) bool {
	return strings.Contains(output, "-> FETCH_HEAD")
}

// originFetchOptions are the options of a caller of fetchOriginBranchForWorktree
// that is no worktree creation; the zero value is the fetch for a worktree.
type originFetchOptions struct {
	// quiet logs a failed fetch at Debug and not at Warn: the caller reports
	// the returned error itself.
	quiet bool
	// hooksOff runs the fetch with no hook and no fsmonitor program of the
	// repository, with or without the GitHub token.
	hooksOff bool
	// ambientLogin leaves the GitHub token out: the remote is no GitHub host.
	ambientLogin bool
	// noPrompt keeps git from a login prompt on the terminal of the daemon,
	// with or without the GitHub token.
	noPrompt bool
}

// fetchOriginBranchForWorktree fetches origin/<branch> in repoDir and resolves
// the ref that should be used as the freshest available base for a new
// worktree.
//
// GH-5449: a fetch that fails to update refs/remotes/origin/<branch> (e.g. a
// ref-lock race losing to a concurrent fetch) must not be silently treated
// as non-fatal and fall back to the stale local origin/<branch> — that produced
// a worktree ~100 commits behind main whose PR failed to merge
// (aws-infrastructure-pilot#11, observed 2026-09-23). Resolution order:
//
//  1. Fetch succeeds outright -> use "origin/<branch>".
//  2. Fetch fails but wrote FETCH_HEAD (visible in the fetch output as
//     "-> FETCH_HEAD") -> use "FETCH_HEAD" as the base; it reflects this
//     fetch even though the refs/remotes/origin/<branch> update lost a lock race.
//  3. Fetch fails and FETCH_HEAD wasn't written -> retry once after a short
//     delay (lock races typically clear within a second).
//  4. Still failing -> return an error so the caller fails closed instead of
//     guessing at a base.
//
// Each try ends with the context of the caller or after worktreeFetchTimeout,
// also when a child of git hangs and holds the output pipe. After such an end
// step 3 is left out: a connection that hung once would hold the creation lock
// of the repository for the same time again (GH-7263).
//
// An error after the end of the context of the caller wraps the error of that
// context too, first in the text: TerminalStatus reads "context canceled" there
// and git itself reports only its signal (GH-7267).
//
// Decision: git stays in the process group of Pilot. A run that a person
// starts in a terminal can ask for the passphrase of an ssh key, and a new
// group could not read the terminal. So a child that hangs can live on after
// the cut, until its connection ends; it holds no lock of the repository.
//
// branch is the repository's base branch (see WorktreeManager.resolveBaseBranch),
// not necessarily "main"; a branch that does not exist on the remote is a hard
// failure (step 4), never a fallback to some other branch.
func fetchOriginBranchForWorktree(ctx context.Context, repoDir, branch string, options ...originFetchOptions) (string, error) {
	baseRef := "origin/" + branch
	var opts originFetchOptions
	if len(options) > 0 {
		opts = options[0]
	}
	level := slog.LevelWarn
	if opts.quiet {
		level = slog.LevelDebug
	}
	args := []string{"fetch", "origin", branch}
	if opts.hooksOff {
		args = append(secretpatterns.HooksOffArgs(), args...)
	}

	limit := worktreeFetchTimeout
	if d := worktreeFetchTimeoutForTest.Load(); d != 0 {
		limit = time.Duration(d)
	}

	// ended reports whether the context of the try is over, by the limit or by
	// the caller.
	runFetch := func() (output string, headWritten, ended bool, err error) {
		fetchCtx, cancel := context.WithTimeoutCause(ctx, limit, errWorktreeFetchLimit)
		defer cancel()
		fetchCmd := gitCommandIn(fetchCtx, repoDir, args...)
		if !gitRouteFailed(fetchCmd) {
			fetchCmd.Cancel = func() error { return terminateGit(fetchCmd, worktreeFetchWaitDelay) }
			fetchCmd.WaitDelay = worktreeFetchWaitDelay
		}
		if !opts.ambientLogin {
			withGitCredentials(fetchCtx, fetchCmd)
		}
		if opts.noPrompt {
			appendGitEnv(fetchCmd, gitNoPromptEnv)
		}
		out, fetchErr := fetchCmd.CombinedOutput()
		switch {
		case errors.Is(fetchErr, exec.ErrWaitDelay):
			// Git ended well and only a child of it still holds the output pipe.
			fetchErr = nil
		case fetchErr != nil && errors.Is(context.Cause(fetchCtx), errWorktreeFetchLimit):
			fetchErr = fmt.Errorf("the limit of %s was reached: %w", limit, fetchErr)
		}
		return string(out), fetchHeadWasWritten(string(out)), fetchCtx.Err() != nil, fetchErr
	}

	failed := func(err error, output string) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("worktree base fetch failed: %w: %w: %s", ctxErr, err, output)
		}
		return fmt.Errorf("worktree base fetch failed: %w: %s", err, output)
	}

	output, headWritten, ended, err := runFetch()
	if err == nil {
		return baseRef, nil
	}

	slog.Log(ctx, level, fmt.Sprintf("Failed to fetch %s before worktree creation", baseRef),
		slog.Any("error", err),
		slog.String("output", output),
	)

	if headWritten {
		return "FETCH_HEAD", nil
	}

	// FETCH_HEAD wasn't written at all (e.g. transient network failure) —
	// retry once before failing closed, but not when a context ended the try
	// or ends the pause.
	if !ended {
		select {
		case <-time.After(worktreeFetchRetryDelay):
		case <-ctx.Done():
			ended = true
		}
	}
	if ended {
		return "", failed(err, output)
	}

	output, headWritten, _, err = runFetch()
	if err == nil {
		return baseRef, nil
	}
	if headWritten {
		slog.Log(ctx, level, fmt.Sprintf("Retried fetch of %s also failed but wrote FETCH_HEAD, using it as base", baseRef),
			slog.Any("error", err),
			slog.String("output", output),
		)
		return "FETCH_HEAD", nil
	}

	return "", failed(err, output)
}

// logWorktreeBaseResolved logs the resolved base commit SHA and commit date
// for a newly created worktree at INFO level.
// GH-5449: makes a stale base visible directly in the daemon log without
// having to cross-reference the intent judge's "diff base resolved" line.
func logWorktreeBaseResolved(taskID, branchName, worktreePath, baseRef string) {
	shaCmd := gitCommand(context.Background(), worktreePath, "-C", worktreePath, "rev-parse", "HEAD")
	shaOutput, err := shaCmd.Output()
	if err != nil {
		slog.Warn("Failed to resolve worktree base SHA for logging",
			slog.String("task_id", taskID),
			slog.String("path", worktreePath),
			slog.Any("error", err),
		)
		return
	}
	baseSHA := strings.TrimSpace(string(shaOutput))

	dateCmd := gitCommand(context.Background(), worktreePath, "-C", worktreePath, "log", "-1", "--format=%cI", "HEAD")
	baseDate := ""
	if dateOutput, dateErr := dateCmd.Output(); dateErr == nil {
		baseDate = strings.TrimSpace(string(dateOutput))
	}

	slog.Info("Created worktree with branch",
		slog.String("task_id", taskID),
		slog.String("branch", branchName),
		slog.String("base_ref", baseRef),
		slog.String("base_sha", baseSHA),
		slog.String("base_commit_date", baseDate),
	)
}

// CreateWorktreeWithBranch creates an isolated worktree with a proper branch (not detached HEAD).
// This is the preferred method when the worktree needs to push to remote, as detached HEAD
// makes push operations more complex.
//
// The branch is created from the specified baseBranch (e.g., "main"), an explicit
// ref that is used as-is without fetching. If baseBranch is empty, the worktree is
// based on a fresh fetch of origin/<base branch>, where the base branch is the one
// set with SetBaseBranch, else the repo's origin/HEAD, else "main".
//
// GH-1016: Uses atomic creation with retry to handle race conditions when two Pilots
// try to create the same branch simultaneously. Uses git worktree add -B to force
// create/reset the branch.
//
// Usage:
//
//	result, err := manager.CreateWorktreeWithBranch(ctx, taskID, "pilot/GH-123", "main")
//	if err != nil {
//	    return err
//	}
//	defer result.Cleanup()
//
//	// Worktree is on branch "pilot/GH-123", ready for commits and push
func (m *WorktreeManager) CreateWorktreeWithBranch(ctx context.Context, taskID, branchName, baseBranch string) (*WorktreeResult, error) {
	// Generate unique worktree path
	worktreeName := fmt.Sprintf("pilot-worktree-%s-%d", sanitizeBranchName(taskID), time.Now().UnixNano())
	worktreePath := filepath.Join(os.TempDir(), worktreeName)

	// GH-1312: Serialize worktree creation to avoid git race conditions.
	// Git's worktree implementation has internal races on .git/worktrees/*/commondir
	// when multiple worktrees are created concurrently.
	m.createMu.Lock()
	defer m.createMu.Unlock()
	if worktreeCreationSectionHook != nil {
		worktreeCreationSectionHook()
	}

	// GH-1211: Always fetch origin before creating worktree to prevent branching
	// from stale local main. This avoids conflicts when local main diverges from origin.
	//
	// GH-5449: when baseBranch is empty we're about to build on "origin/<base branch>",
	// so a fetch that fails to update the local tracking ref must not be
	// treated as non-fatal — see fetchOriginBranchForWorktree for the fallback
	// order. When an explicit baseBranch is supplied (e.g. a fix-continuation
	// SHA/branch resolved by ResolveFixContinuationBaseRef), that ref already
	// carries its own freshness guarantee, so no fetch is needed here.
	baseRef := baseBranch
	if baseRef == "" {
		resolvedRef, fetchErr := fetchOriginBranchForWorktree(ctx, m.repoPath, m.resolveBaseBranch(ctx))
		if fetchErr != nil {
			return nil, fetchErr
		}
		baseRef = resolvedRef
	}

	// GH-963: Clean up any stale worktree for this branch before creating.
	// This handles retries where previous cleanup failed to fully remove the worktree reference.
	m.cleanupStaleWorktreeForBranch(ctx, taskID, branchName)

	// Use -B to force create/reset the branch atomically
	// git worktree add -B <branch> <path> <base>
	// -B creates the branch if it doesn't exist, or resets it if it does
	cmd := gitCommandIn(ctx, m.repoPath, "worktree", "add", "-B", branchName, worktreePath, baseRef)
	output, err := cmd.CombinedOutput()

	if err != nil {
		return nil, fmt.Errorf("failed to create worktree with branch: %w: %s", err, output)
	}

	// GH-5449: log the resolved base SHA/date so a stale base is visible in
	// the daemon log without inspecting the intent judge's diff-base output.
	logWorktreeBaseResolved(taskID, branchName, worktreePath, baseRef)

	// Success - track and return
	m.mu.Lock()
	m.active[taskID] = worktreePath
	m.mu.Unlock()
	registerLiveWorktree(worktreePath)

	var cleanupOnce sync.Once
	cleanup := func() {
		cleanupOnce.Do(func() {
			m.cleanupWorktreeAndBranch(taskID, worktreePath, branchName)
		})
	}

	return &WorktreeResult{
		Path:    worktreePath,
		Cleanup: cleanup,
	}, nil
}

// cleanupWorktreeAndBranch removes a worktree, its branch, and cleans up tracking state.
// The branch is also deleted since it was created specifically for this worktree.
func (m *WorktreeManager) cleanupWorktreeAndBranch(taskID, worktreePath, branchName string) {
	// First remove the worktree
	m.cleanupWorktree(taskID, worktreePath)

	// Then delete the local branch (it was created for this worktree)
	// Use -D to force delete even if not merged
	deleteCmd := gitCommand(context.Background(), m.repoPath, "-C", m.repoPath, "branch", "-D", branchName)
	_ = deleteCmd.Run() // Ignore error - branch may have been pushed and deleted elsewhere
}

// cleanupStaleWorktreeForBranch removes any stale worktree reference for the given branch.
// GH-963: When a task fails and Pilot retries, the worktree cleanup may have failed to fully
// remove the reference in .git/worktrees/. This leaves git thinking the branch is still in use
// by another worktree, causing "is already used by worktree" errors on retry.
//
// GH-1017: Enhanced cleanup with additional steps:
// 1. Run git worktree prune -v first to clean up orphaned refs
// 2. Scan /tmp/pilot-worktree-* for orphaned directories
// 3. Delete stale branch refs only if no commits ahead of the base branch
//
// GH-6811: two runs of one repository can be in flight at the same time, so
// the cleanup never removes a worktree that a run uses (isLiveWorktree), and
// the scan only matches a directory of this task (isStaleWorktreeDirOfTask),
// not every name that contains the branch text.
//
// This function is best-effort: errors are ignored since we're just trying to clean up
// stale state before creating a new worktree.
func (m *WorktreeManager) cleanupStaleWorktreeForBranch(ctx context.Context, taskID, branchName string) {
	// GH-1017: Run prune first to clean up any orphaned worktree references
	pruneCmd := gitCommandIn(ctx, m.repoPath, "worktree", "prune", "-v")
	_ = pruneCmd.Run()

	// GH-1017: Scan temp directory for orphaned pilot worktree directories
	// These may exist if Pilot crashed before cleanup
	tmpDir := os.TempDir()
	entries, err := os.ReadDir(tmpDir)
	if err == nil {
		taskSafe := sanitizeBranchName(taskID)
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			name := entry.Name()
			if isStaleWorktreeDirOfTask(name, taskSafe) {
				orphanPath := filepath.Join(tmpDir, name)
				if isLiveWorktree(orphanPath) {
					continue
				}
				// Try to remove the worktree via git first
				removeCmd := gitCommandIn(ctx, m.repoPath, "worktree", "remove", "--force", orphanPath)
				_ = removeCmd.Run()
				// Then remove directory
				_ = os.RemoveAll(orphanPath)
			}
		}
	}

	// Get list of all worktrees in porcelain format
	listCmd := gitCommandIn(ctx, m.repoPath, "worktree", "list", "--porcelain")
	output, err := listCmd.Output()
	if err != nil {
		return // Ignore - best effort cleanup
	}

	// Parse output to find worktree using this branch
	// Porcelain format:
	//   worktree /path/to/worktree
	//   HEAD abc123def456...
	//   branch refs/heads/pilot/GH-963
	//   <blank line>
	//   worktree /path/to/another
	//   ...
	lines := strings.Split(string(output), "\n")
	var staleWorktreePath string
	targetBranch := "branch refs/heads/" + branchName

	for i, line := range lines {
		if strings.TrimSpace(line) == targetBranch {
			// Found the branch - now find the worktree path (should be a few lines before)
			for j := i - 1; j >= 0; j-- {
				if strings.HasPrefix(lines[j], "worktree ") {
					staleWorktreePath = strings.TrimPrefix(lines[j], "worktree ")
					break
				}
			}
			break
		}
	}

	if staleWorktreePath == "" || staleWorktreePath == m.repoPath {
		// No stale worktree found, or it's the main repo (don't remove that!)
		return
	}
	if isLiveWorktree(staleWorktreePath) {
		// A run in flight uses this worktree: it is not stale.
		return
	}

	// Found a stale worktree - remove it
	removeCmd := gitCommandIn(ctx, m.repoPath, "worktree", "remove", "--force", staleWorktreePath)
	_ = removeCmd.Run() // Ignore error - may already be partially removed

	// Belt and suspenders: also remove the directory if it still exists
	_ = os.RemoveAll(staleWorktreePath)

	// GH-1017: Clean up stale branch ref if it has no commits ahead of the base branch.
	// GH-6811: compare with origin/<base branch>, not a fixed "main"; when that
	// ref does not exist the branch is kept.
	baseRef := "origin/" + m.resolveBaseBranch(ctx)
	verifyCmd := gitCommandIn(ctx, m.repoPath, "rev-parse", "--verify", "--quiet", baseRef+"^{commit}")
	if verifyCmd.Run() == nil {
		revListCmd := gitCommandIn(ctx, m.repoPath, "rev-list", "--count", baseRef+".."+branchName)
		countOutput, err := revListCmd.Output()
		if err == nil {
			count := strings.TrimSpace(string(countOutput))
			if count == "0" {
				// Branch has no unique commits - safe to delete
				deleteCmd := gitCommandIn(ctx, m.repoPath, "branch", "-D", branchName)
				_ = deleteCmd.Run()
			}
		}
	}

	// Final prune to clean up any remaining references
	finalPruneCmd := gitCommandIn(ctx, m.repoPath, "worktree", "prune")
	_ = finalPruneCmd.Run()
}

// isStaleWorktreeDirOfTask reports whether name is the name of a worktree
// directory of the task whose sanitized ID is taskSafe: "pilot-worktree-",
// then taskSafe, then a dash, then only digits (the nanosecond number of
// CreateWorktree / CreateWorktreeWithBranch). The match is exact, so task
// GH-1 never matches a directory of task GH-12 (GH-6811).
func isStaleWorktreeDirOfTask(name, taskSafe string) bool {
	rest, ok := strings.CutPrefix(name, "pilot-worktree-"+taskSafe+"-")
	if !ok || rest == "" {
		return false
	}
	for i := 0; i < len(rest); i++ {
		if rest[i] < '0' || rest[i] > '9' {
			return false
		}
	}
	return true
}

// VerifyRemoteAccess checks that the worktree can access the remote.
// This is useful for pre-flight validation before long-running tasks.
func (m *WorktreeManager) VerifyRemoteAccess(ctx context.Context, worktreePath string) error {
	// Check that 'origin' remote exists and is accessible
	cmd := gitCommandIn(ctx, worktreePath, "remote", "get-url", "origin")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("remote 'origin' not accessible from worktree: %w: %s", err, output)
	}

	// Verify we can ls-remote (lightweight check without fetching)
	lsCmd := gitCommandIn(ctx, worktreePath, "ls-remote", "--exit-code", "origin", "HEAD")
	withGitCredentials(ctx, lsCmd)
	if lsOutput, lsErr := lsCmd.CombinedOutput(); lsErr != nil {
		return fmt.Errorf("cannot reach remote 'origin': %w: %s", lsErr, lsOutput)
	}

	return nil
}

// CreateWorktree is a standalone helper function for simple use cases.
// Returns the worktree path and a cleanup function.
//
// CRITICAL: The cleanup function MUST be called via defer to ensure cleanup
// even on panic or early return.
//
// Usage:
//
//	worktreePath, cleanup, err := CreateWorktree(ctx, repoPath, taskID)
//	if err != nil {
//	    return err
//	}
//	defer cleanup() // ALWAYS defer cleanup immediately after creation
//
//	// ... use worktreePath for execution ...
func CreateWorktree(ctx context.Context, repoPath, taskID string) (string, func(), error) {
	manager := NewWorktreeManager(repoPath)
	result, err := manager.CreateWorktree(ctx, taskID)
	if err != nil {
		return "", nil, err
	}
	return result.Path, result.Cleanup, nil
}

// CreateWorktreeWithBranch is a standalone helper that creates a worktree with a branch.
// Returns the worktree path and a cleanup function.
//
// Use this when you need to push changes to remote, as it creates a proper branch
// instead of a detached HEAD state.
func CreateWorktreeWithBranch(ctx context.Context, repoPath, taskID, branchName, baseBranch string) (string, func(), error) {
	manager := NewWorktreeManager(repoPath)
	result, err := manager.CreateWorktreeWithBranch(ctx, taskID, branchName, baseBranch)
	if err != nil {
		return "", nil, err
	}
	return result.Path, result.Cleanup, nil
}

// CopyNavigatorToWorktree copies the .agent/ directory from the original repo to the worktree.
// This handles cases where .agent/ contains untracked content (common when .agent/ is gitignored).
//
// GH-936-4: Worktrees only contain tracked files from HEAD. If .agent/ has untracked content
// (like .context-markers/, research notes, or custom SOPs), they won't exist in the worktree.
// This function copies the entire .agent/ directory to ensure Navigator functionality.
//
// Behavior:
// - If .agent/ doesn't exist in source, returns nil (no-op)
// - If .agent/ already exists in worktree (from git), merges untracked content
// - Preserves file permissions during copy
func CopyNavigatorToWorktree(sourceRepo, worktreePath string) error {
	sourceAgent := filepath.Join(sourceRepo, ".agent")
	destAgent := filepath.Join(worktreePath, ".agent")

	// Check if source .agent/ exists
	sourceInfo, err := os.Stat(sourceAgent)
	if err != nil {
		if os.IsNotExist(err) {
			// No .agent/ in source - nothing to copy
			return nil
		}
		return fmt.Errorf("failed to stat source .agent: %w", err)
	}
	if !sourceInfo.IsDir() {
		return nil // .agent is a file, not a directory - skip
	}

	// Copy directory recursively
	return copyDir(sourceAgent, destAgent)
}

// copyDir recursively copies a directory from src to dst.
// If dst exists, files are merged (existing files in dst are overwritten).
func copyDir(src, dst string) error {
	srcInfo, err := os.Stat(src)
	if err != nil {
		return err
	}

	// Create destination directory with same permissions
	if err := os.MkdirAll(dst, srcInfo.Mode()); err != nil {
		return fmt.Errorf("failed to create directory %s: %w", dst, err)
	}

	entries, err := os.ReadDir(src)
	if err != nil {
		return fmt.Errorf("failed to read directory %s: %w", src, err)
	}

	for _, entry := range entries {
		srcPath := filepath.Join(src, entry.Name())
		dstPath := filepath.Join(dst, entry.Name())

		if entry.IsDir() {
			if err := copyDir(srcPath, dstPath); err != nil {
				return err
			}
		} else {
			if err := copyFile(srcPath, dstPath); err != nil {
				return err
			}
		}
	}

	return nil
}

// copyFile copies a single file from src to dst, preserving permissions.
func copyFile(src, dst string) error {
	srcInfo, err := os.Stat(src)
	if err != nil {
		return err
	}

	// Read source file
	content, err := os.ReadFile(src)
	if err != nil {
		return fmt.Errorf("failed to read %s: %w", src, err)
	}

	// Write to destination with same permissions
	if err := os.WriteFile(dst, content, srcInfo.Mode()); err != nil {
		return fmt.Errorf("failed to write %s: %w", dst, err)
	}

	// Decision: keep the source modification time. CopyNavigatorBackFromWorktree
	// decides "newer wins" by mtime, so a file copied into a worktree and never
	// touched must not look newer than the clone's copy, which another task may
	// have updated in the meantime.
	if err := os.Chtimes(dst, srcInfo.ModTime(), srcInfo.ModTime()); err != nil {
		return fmt.Errorf("failed to set times on %s: %w", dst, err)
	}

	return nil
}

// EnsureNavigatorInWorktree ensures the worktree has Navigator structure.
// This is the primary function to call after creating a worktree.
//
// Strategy:
// 1. Copy .agent/ from source repo (handles untracked content)
// 2. If .agent/ still doesn't exist, initialize Navigator from templates
//
// The sourceRepo is the original repository path where the user may have
// an existing .agent/ directory with project-specific configuration.
//
// TASK-651: with run_as_user set and a worktree inside the workspace root the
// copy goes as a tar stream to the agent user (copyNavigatorToAgentWorkspace).
//
// TASK-690: baseBranch is the base branch of the task (task.BaseBranch); the
// git exclude of the folder asks sourceRepo whether that branch tracks it
// (navigatorTrackedOnBaseBranch). Empty means the default branch of origin.
func EnsureNavigatorInWorktree(sourceRepo, worktreePath, baseBranch string) error {
	agent, err := agentFileRoute(filepath.Join(worktreePath, ".agent"))
	if err != nil {
		return fmt.Errorf("failed to copy navigator to worktree: %w", err)
	}
	if agent {
		if err := copyNavigatorToAgentWorkspace(sourceRepo, worktreePath); err != nil {
			return fmt.Errorf("failed to copy navigator to worktree: %w", err)
		}
		// TASK-690: the daemon cannot stat inside the agent workspace; the
		// copy brought the folder when the source has one.
		if info, err := os.Stat(filepath.Join(sourceRepo, ".agent")); err == nil && info.IsDir() {
			excludeNavigatorInWorktree(worktreePath, sourceRepo, baseBranch)
		}
		return nil
	}

	// First, copy from source to preserve any existing Navigator config
	if err := CopyNavigatorToWorktree(sourceRepo, worktreePath); err != nil {
		return fmt.Errorf("failed to copy navigator to worktree: %w", err)
	}

	// Check if .agent/ now exists in worktree
	agentDir := filepath.Join(worktreePath, ".agent")
	if _, err := os.Stat(agentDir); err == nil {
		// Navigator exists (either from git or from copy)
		excludeNavigatorInWorktree(worktreePath, sourceRepo, baseBranch)
		return nil
	}

	// No .agent/ exists - will be initialized by runner.maybeInitNavigator()
	// Return nil here to let the normal init flow handle it
	return nil
}

// excludeNavigatorInWorktree is excludeNavigatorFromGit for
// EnsureNavigatorInWorktree, which has no context and no logger (TASK-690).
func excludeNavigatorInWorktree(worktreePath, sourceRepo, baseBranch string) {
	ctx, cancel := context.WithTimeout(context.Background(), navigatorGitExcludeTimeout)
	defer cancel()
	excludeNavigatorFromGit(ctx, nil, worktreePath, sourceRepo, baseBranch)
}

// navigatorCopyBackDirs are the Navigator subtrees whose learnings flow back
// from a task worktree to the project clone.
var navigatorCopyBackDirs = []string{
	".agent/knowledge/memories",
	".agent/sops",
	".agent/system",
}

// navigatorCopyBackGraph is the knowledge graph, merged by id rather than copied.
const navigatorCopyBackGraph = ".agent/knowledge/graph.json"

// navigatorCopyBackReadme is the index of the Navigator docs. It is the one
// file at the top of .agent that flows back, under its own rule
// (mergeNavigatorReadmeBack). IsInitialized checks it: without it the clone
// counts as not initialized and every run scaffolds again (TASK-549).
const navigatorCopyBackReadme = ".agent/DEVELOPMENT-README.md"

// navigatorCopyBack is the outcome of a copy-back: merged counts every file
// created or updated on the clone, the README included; readme reports
// whether the README was one of them.
type navigatorCopyBack struct {
	merged int
	readme bool
}

// navigatorCopyBackMu serialises copy-backs so two tasks finishing together
// cannot interleave their graph read-merge-write on the same clone.
var navigatorCopyBackMu sync.Mutex

// CopyNavigatorBackFromWorktree merges the Navigator learnings a task wrote in
// its worktree (knowledge memories, SOPs, system notes, the graph JSON) back to
// the project clone, so the next task starts from them instead of the skeleton.
// It returns the number of files created or updated on the clone.
//
// Rules: new files are appended; for an existing file the newer modification
// time wins (identical content is left alone); a path tracked by git in
// sourceRepo is never written; nothing is ever deleted. The graph JSON is
// merged node-by-node and edge-by-edge so parallel tasks keep each other's
// nodes. A path tracked and unmodified in the worktree is skipped too: it came
// from the branch base and travels with the PR, and writing it to a clone that
// has not pulled yet would leave an untracked file in the way of the pull.
//
// TASK-651: with run_as_user set the copy reads the worktree without
// following a link (copyNavigatorBackNoFollow).
//
// TASK-549: the README (navigatorCopyBackReadme) flows back too, under the
// same rules plus one of its own: a README on the clone is replaced only when
// it still has a placeholder section and the worktree's has none.
func CopyNavigatorBackFromWorktree(worktreePath, sourceRepo string) (int, error) {
	res, err := copyNavigatorBackFromWorktree(worktreePath, sourceRepo)
	return res.merged, err
}

// copyNavigatorBackFromWorktree is CopyNavigatorBackFromWorktree with the
// full outcome, for the log line of Runner.copyNavigatorBack.
func copyNavigatorBackFromWorktree(worktreePath, sourceRepo string) (navigatorCopyBack, error) {
	var res navigatorCopyBack
	if worktreePath == "" || sourceRepo == "" {
		return res, nil
	}
	if runAsSettingsNow() != nil {
		return copyNavigatorBackNoFollow(worktreePath, sourceRepo)
	}
	if info, err := os.Stat(filepath.Join(worktreePath, ".agent")); err != nil || !info.IsDir() {
		return res, nil
	}

	navigatorCopyBackMu.Lock()
	defer navigatorCopyBackMu.Unlock()

	// Failing to learn what git tracks aborts the whole copy-back: the
	// never-overwrite-tracked rule cannot be honoured without it.
	srcTracked, err := gitListPaths(sourceRepo, ".agent")
	if err != nil {
		return res, fmt.Errorf("list tracked navigator files in %s: %w", sourceRepo, err)
	}
	// Best effort: without worktree knowledge the copy just carries more.
	wtTracked, _ := gitListPaths(worktreePath, ".agent")
	wtModified, _ := gitListPaths(worktreePath, ".agent", "-m")

	skip := func(rel string) bool {
		if srcTracked[rel] {
			return true
		}
		return wtTracked[rel] && !wtModified[rel]
	}

	var firstErr error
	note := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}

	for _, dir := range navigatorCopyBackDirs {
		root := filepath.Join(worktreePath, filepath.FromSlash(dir))
		if info, err := os.Lstat(root); err != nil || !info.IsDir() {
			continue
		}
		walkErr := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				note(err)
				return nil
			}
			if !d.Type().IsRegular() { // directories descend; symlinks and specials are ignored
				return nil
			}
			rel, relErr := filepath.Rel(worktreePath, path)
			if relErr != nil {
				note(relErr)
				return nil
			}
			rel = filepath.ToSlash(rel)
			if skip(rel) {
				return nil
			}
			wrote, mergeErr := mergeNavigatorFileBack(path, filepath.Join(sourceRepo, filepath.FromSlash(rel)))
			note(mergeErr)
			if wrote {
				res.merged++
			}
			return nil
		})
		note(walkErr)
	}

	if !skip(navigatorCopyBackReadme) {
		src := filepath.Join(worktreePath, filepath.FromSlash(navigatorCopyBackReadme))
		// A link or a special file is ignored, as in the walk above.
		if info, statErr := os.Lstat(src); statErr == nil && info.Mode().IsRegular() {
			content, readErr := os.ReadFile(src) // #nosec G304 -- a regular file below the worktree's .agent
			note(readErr)
			if readErr == nil {
				wrote, readmeErr := mergeNavigatorReadmeBack(content, info, filepath.Join(sourceRepo, filepath.FromSlash(navigatorCopyBackReadme)))
				note(readmeErr)
				if wrote {
					res.merged++
					res.readme = true
				}
			}
		}
	}

	if !skip(navigatorCopyBackGraph) {
		wrote, graphErr := mergeNavigatorGraphBack(
			filepath.Join(worktreePath, filepath.FromSlash(navigatorCopyBackGraph)),
			filepath.Join(sourceRepo, filepath.FromSlash(navigatorCopyBackGraph)),
		)
		note(graphErr)
		if wrote {
			res.merged++
		}
	}

	return res, firstErr
}

// mergeNavigatorReadmeBack writes content, the README of the worktree with
// the file info srcInfo, to dst, the README of the clone. Both copy-back
// variants call it, so the rule cannot differ between them:
//   - no README on the clone: write it;
//   - a README on the clone: write only when the clone's README has a
//     placeholder section and the worktree's has none;
//   - a link or a special file at dst: never write.
//
// The caller has already skipped a README that git tracks on the clone.
//
// Decision: the modification time plays no part here, unlike the other
// files. A filled README is never replaced by a placeholder, and never by a
// different filled README (a hand edit or a `pilot navigator bootstrap` on
// the clone wins), so only a skeleton on the clone gives way.
func mergeNavigatorReadmeBack(content []byte, srcInfo os.FileInfo, dst string) (bool, error) {
	dstInfo, err := os.Lstat(dst)
	switch {
	case err == nil:
		if !dstInfo.Mode().IsRegular() {
			return false, nil // never write through a symlink or over a special file
		}
		existing, readErr := os.ReadFile(dst) // #nosec G304 -- the README of the clone's .agent
		if readErr != nil {
			return false, fmt.Errorf("read %s: %w", dst, readErr)
		}
		if !navigatorReadmeTextHasPlaceholder(string(existing)) || navigatorReadmeTextHasPlaceholder(string(content)) {
			return false, nil
		}
	case os.IsNotExist(err):
		// no README on the clone: copy it
	default:
		return false, fmt.Errorf("stat %s: %w", dst, err)
	}

	if err := writeFileAtomic(dst, content, srcInfo.Mode().Perm(), srcInfo.ModTime()); err != nil {
		return false, err
	}
	return true, nil
}

// gitListPaths returns the set of slash-separated paths `git ls-files` reports
// under pathspec in repo, relative to repo. extra holds additional ls-files flags.
func gitListPaths(repo, pathspec string, extra ...string) (map[string]bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	args := append([]string{"-C", repo, "ls-files", "-z"}, extra...)
	args = append(args, "--", pathspec)
	out, err := gitCommand(ctx, repo, args...).Output()
	if err != nil {
		return nil, err
	}
	set := make(map[string]bool)
	for _, p := range strings.Split(string(out), "\x00") {
		if p != "" {
			set[p] = true
		}
	}
	return set, nil
}

// mergeNavigatorFileBack copies src to dst unless dst is at least as new or
// identical. It reports whether dst was written.
func mergeNavigatorFileBack(src, dst string) (bool, error) {
	srcInfo, err := os.Lstat(src)
	if err != nil || !srcInfo.Mode().IsRegular() {
		return false, err
	}
	content, err := os.ReadFile(src)
	if err != nil {
		return false, fmt.Errorf("read %s: %w", src, err)
	}
	return mergeNavigatorContentBack(content, srcInfo, dst)
}

// mergeNavigatorContentBack is the merge of mergeNavigatorFileBack for a
// source already read: content with the file info srcInfo.
func mergeNavigatorContentBack(content []byte, srcInfo os.FileInfo, dst string) (bool, error) {
	dstInfo, err := os.Lstat(dst)
	switch {
	case err == nil:
		if !dstInfo.Mode().IsRegular() {
			return false, nil // never write through a symlink or over a special file
		}
		if !srcInfo.ModTime().After(dstInfo.ModTime()) {
			return false, nil // the clone's copy is as new or newer: keep it
		}
		if existing, readErr := os.ReadFile(dst); readErr == nil && string(existing) == string(content) {
			return false, nil
		}
	case os.IsNotExist(err):
		// new file: append
	default:
		return false, fmt.Errorf("stat %s: %w", dst, err)
	}

	if err := writeFileAtomic(dst, content, srcInfo.Mode().Perm(), srcInfo.ModTime()); err != nil {
		return false, err
	}
	return true, nil
}

// writeFileAtomic writes content to path through a temp file and a rename, so
// a concurrent reader never sees a half-written Navigator file. A zero modTime
// leaves the time at "now".
func writeFileAtomic(path string, content []byte, perm os.FileMode, modTime time.Time) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create directory for %s: %w", path, err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".copyback-*")
	if err != nil {
		return fmt.Errorf("create temp for %s: %w", path, err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("write %s: %w", tmpName, err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("close %s: %w", tmpName, err)
	}
	if err := os.Chmod(tmpName, perm); err != nil {
		cleanup()
		return fmt.Errorf("chmod %s: %w", tmpName, err)
	}
	if !modTime.IsZero() {
		if err := os.Chtimes(tmpName, modTime, modTime); err != nil {
			cleanup()
			return fmt.Errorf("set times on %s: %w", tmpName, err)
		}
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return fmt.Errorf("rename to %s: %w", path, err)
	}
	return nil
}

// CleanupOrphanedWorktrees scans for orphaned pilot worktree directories and removes them.
// This handles cases where Pilot was killed (OOM/SIGKILL) before deferred cleanup could run,
// leaving stale worktrees in /tmp/ that compound memory pressure on subsequent retries.
//
// GH-962: During normal operation, worktrees are cleaned up by deferred functions.
// GH-2168: OOM-killed processes (exit 137) never run defers, so worktrees persist.
// Heavy JS projects with node_modules (800MB+ per worktree) can exhaust memory fast.
//
// Strategy:
// 1. Scan /tmp/ for directories matching "pilot-worktree-*" pattern (skip pool worktrees)
// 2. For broken worktrees (.git missing or gitdir broken): remove directly
// 3. For valid worktrees connected to our repo: also remove — at startup, all are stale
// 4. For worktrees connected to other repos: skip (may belong to another Pilot instance)
// 5. Run `git worktree prune` to clean up stale references in .git/worktrees/
//
// This function is safe to call at startup. Pool worktrees (pilot-worktree-pool-*)
// are excluded because they are managed by the WorktreeManager lifecycle.
// TASK-651: with run_as_user set the agent workspaces of the project of
// repoPath (pilot-ws-PROJECT-*) under the workspace root are removed too; only
// the daemon calls it, at start. The one-shot commands call
// CleanupOrphanedWorktreesKeepAgentWorkspaces.
// TASK-357 (G1): returns (removedCount, freedBytes, err). err is reserved for
// real failures (e.g. reading the temp dir); a successful cleanup of N orphans
// returns a nil error so idiomatic `if err != nil { return err }` callers don't
// abort startup whenever orphans were reclaimed.
func CleanupOrphanedWorktrees(ctx context.Context, repoPath string) (int, int64, error) {
	return cleanupOrphanedWorktrees(ctx, repoPath, true)
}

// CleanupOrphanedWorktreesKeepAgentWorkspaces is CleanupOrphanedWorktrees
// without the sweep of the agent workspaces: the sweep of a one-shot command
// (pilot task, pilot github run). A one-shot command does not own the
// workspaces of the root; the running daemon's tasks may use them (TASK-651).
func CleanupOrphanedWorktreesKeepAgentWorkspaces(ctx context.Context, repoPath string) (int, int64, error) {
	return cleanupOrphanedWorktrees(ctx, repoPath, false)
}

func cleanupOrphanedWorktrees(ctx context.Context, repoPath string, sweepWorkspaces bool) (int, int64, error) {
	tmpDir := os.TempDir()
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		return 0, 0, fmt.Errorf("failed to read temp directory %s: %w", tmpDir, err)
	}

	// Resolve symlinks in repoPath for reliable comparison with gitdir values.
	// On macOS, os.TempDir() returns /var/folders/... but git resolves to /private/var/folders/...
	resolvedRepoPath := repoPath
	if resolved, err := filepath.EvalSymlinks(repoPath); err == nil {
		resolvedRepoPath = resolved
	}

	orphanCount := 0
	var totalBytes int64
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		// Check if this looks like a pilot worktree
		name := entry.Name()
		if !strings.HasPrefix(name, "pilot-worktree-") {
			continue
		}

		// Skip pool worktrees — they are managed by WorktreeManager.Close()
		if strings.HasPrefix(name, "pilot-worktree-pool-") {
			continue
		}

		worktreePath := filepath.Join(tmpDir, name)

		// Measure size before removal for logging
		dirSize := dirSizeBytes(worktreePath)

		// Check if this is still a valid worktree by checking if .git file exists
		gitFile := filepath.Join(worktreePath, ".git")
		if _, err := os.Stat(gitFile); err != nil {
			// .git file doesn't exist - this is an orphaned directory
			slog.Warn("Removing orphaned pilot worktree (no .git)",
				slog.String("path", worktreePath),
				slog.String("size_mb", fmt.Sprintf("%.1f", float64(dirSize)/(1024*1024))),
			)
			if removeErr := os.RemoveAll(worktreePath); removeErr == nil {
				orphanCount++
				totalBytes += dirSize
			}
			continue
		}

		// Directory has .git file - check if it's actually connected to our repo
		gitContent, err := os.ReadFile(gitFile)
		if err != nil {
			continue
		}

		// .git file contains: "gitdir: /path/to/repo/.git/worktrees/name"
		gitdirLine := strings.TrimSpace(string(gitContent))
		if !strings.HasPrefix(gitdirLine, "gitdir: ") {
			continue
		}

		gitdir := strings.TrimPrefix(gitdirLine, "gitdir: ")

		// Check if the gitdir points to our repository's worktree area.
		// Resolve gitdir symlinks too for consistent comparison.
		resolvedGitdir := gitdir
		if resolved, err := filepath.EvalSymlinks(filepath.Dir(gitdir)); err == nil {
			resolvedGitdir = filepath.Join(resolved, filepath.Base(gitdir))
		}
		expectedPrefix := filepath.Join(resolvedRepoPath, ".git", "worktrees")
		if !strings.HasPrefix(resolvedGitdir, expectedPrefix) {
			// Belongs to a different repo — don't touch it
			continue
		}

		// GH-2168: This worktree belongs to our repo. At startup, any existing
		// pilot worktree is stale — the previous process was killed before cleanup.
		// Use git worktree remove --force for proper cleanup, then RemoveAll as fallback.
		slog.Warn("Removing stale pilot worktree from previous execution",
			slog.String("path", worktreePath),
			slog.String("size_mb", fmt.Sprintf("%.1f", float64(dirSize)/(1024*1024))),
		)

		removeCmd := gitCommandIn(ctx, repoPath, "worktree", "remove", "--force", worktreePath)
		_ = removeCmd.Run()

		// Belt and suspenders: also remove the directory if git worktree remove didn't fully clean up
		_ = os.RemoveAll(worktreePath)
		orphanCount++
		totalBytes += dirSize
	}

	// TASK-651 (4.2): with run_as_user set, the agent workspaces of this
	// project under the workspace root are orphans at startup too. Removed as
	// the agent user; a workspace of another project is never touched.
	if repoPath != "" && sweepWorkspaces {
		wsRemoved, wsBytes := sweepAgentWorkspaces(repoPath, "")
		orphanCount += wsRemoved
		totalBytes += wsBytes
	}

	// Run git worktree prune to clean up any stale references in .git/worktrees/
	// This removes references to worktrees that no longer exist on disk
	if repoPath != "" {
		pruneCmd := gitCommandIn(ctx, repoPath, "worktree", "prune", "-v")
		// Ignore errors - prune is best-effort cleanup
		_ = pruneCmd.Run()
	}

	if orphanCount > 0 {
		slog.Warn("Stale worktree cleanup complete",
			slog.Int("removed", orphanCount),
			slog.String("freed_mb", fmt.Sprintf("%.1f", float64(totalBytes)/(1024*1024))),
		)
	}

	return orphanCount, totalBytes, nil
}

// PruneOrphanedWorktreeForTask removes any worktree directory belonging to
// taskID (matches the "pilot-worktree-<sanitized-taskID>-<timestamp>" naming
// from CreateWorktree/CreateWorktreeWithBranch). Unlike CleanupOrphanedWorktrees
// — a startup-only sweep that treats every pilot worktree as stale — this is
// scoped to a single task, so it's safe to call while the daemon is live and
// other tasks may have their own active worktrees.
//
// GH-4021: recoverStaleRunningTasks deletes a task's orphaned "running" DB row
// once it observes the task actually completed (a redundant re-dispatch that
// never got to clean up after itself), but left the worktree directory on
// disk until the next full restart swept it. Pruning it here reclaims the
// space immediately instead of waiting for a restart.
//
// TASK-651: with run_as_user set it also removes the agent workspaces of the
// task under the workspace root (pilot-ws-PROJECT-TASK-*, the project of
// repoPath only) through sweepAgentWorkspaces, which skips a workspace with a
// record of a live run and keeps a workspace whose commits are in no ref of
// repoPath (agentWorkspaceTipSafe).
func PruneOrphanedWorktreeForTask(ctx context.Context, repoPath, taskID string) (int, error) {
	tmpDir := os.TempDir()
	entries, err := os.ReadDir(tmpDir)
	if err != nil {
		return 0, fmt.Errorf("failed to read temp directory %s: %w", tmpDir, err)
	}

	prefix := "pilot-worktree-" + sanitizeBranchName(taskID) + "-"
	removed := 0
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		worktreePath := filepath.Join(tmpDir, entry.Name())

		removeCmd := gitCommandIn(ctx, repoPath, "worktree", "remove", "--force", worktreePath)
		_ = removeCmd.Run()

		if rmErr := os.RemoveAll(worktreePath); rmErr != nil {
			slog.Warn("Failed to remove orphaned task worktree",
				slog.String("path", worktreePath),
				slog.String("task_id", taskID),
				slog.Any("error", rmErr),
			)
			continue
		}
		removed++
	}

	if removed > 0 && repoPath != "" {
		pruneCmd := gitCommandIn(ctx, repoPath, "worktree", "prune", "-v")
		_ = pruneCmd.Run()
	}

	// TASK-651 (4.2): the agent workspaces of this task and project.
	if repoPath != "" && taskID != "" {
		wsRemoved, _ := sweepAgentWorkspaces(repoPath, taskID)
		removed += wsRemoved
	}

	return removed, nil
}

// dirSizeBytes returns the total size of a directory tree in bytes.
// Returns 0 on any error — used for best-effort logging only.
func dirSizeBytes(path string) int64 {
	var size int64
	_ = filepath.WalkDir(path, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // skip errors, best-effort
		}
		if !d.IsDir() {
			if info, err := d.Info(); err == nil {
				size += info.Size()
			}
		}
		return nil
	})
	return size
}
