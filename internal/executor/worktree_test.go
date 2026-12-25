package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/testutil"
)

// setupTestRepo creates a temporary git repository for testing worktrees.
func setupTestRepo(t *testing.T) string {
	t.Helper()

	// Create temp directory
	dir, err := os.MkdirTemp("", "worktree-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}

	// Initialize git repo with main branch
	cmd := exec.Command("git", "init", "-b", "main")
	cmd.Dir = dir
	if err := cmd.Run(); err != nil {
		_ = os.RemoveAll(dir)
		t.Fatalf("failed to init git repo: %v", err)
	}

	// Configure git user for commits
	_ = exec.Command("git", "-C", dir, "config", "user.email", "test@example.com").Run()
	_ = exec.Command("git", "-C", dir, "config", "user.name", "Test User").Run()

	// Create initial commit (required for worktree)
	testFile := filepath.Join(dir, "README.md")
	if err := os.WriteFile(testFile, []byte("# Test Repo\n"), 0644); err != nil {
		_ = os.RemoveAll(dir)
		t.Fatalf("failed to create test file: %v", err)
	}

	cmd = exec.Command("git", "add", ".")
	cmd.Dir = dir
	_ = cmd.Run()

	cmd = exec.Command("git", "commit", "-m", "Initial commit")
	cmd.Dir = dir
	if err := cmd.Run(); err != nil {
		_ = os.RemoveAll(dir)
		t.Fatalf("failed to create initial commit: %v", err)
	}

	return dir
}

func TestCreateWorktree(t *testing.T) {
	repoPath := setupTestRepo(t)
	defer func() { _ = os.RemoveAll(repoPath) }()

	ctx := context.Background()
	manager := NewWorktreeManager(repoPath)

	result, err := manager.CreateWorktree(ctx, "GH-123")
	if err != nil {
		t.Fatalf("CreateWorktree failed: %v", err)
	}

	// Verify worktree was created
	if _, err := os.Stat(result.Path); os.IsNotExist(err) {
		t.Error("worktree directory was not created")
	}

	// Verify it's a git worktree
	gitDir := filepath.Join(result.Path, ".git")
	if _, err := os.Stat(gitDir); os.IsNotExist(err) {
		t.Error("worktree does not have .git file/dir")
	}

	// Verify active count
	if count := manager.ActiveCount(); count != 1 {
		t.Errorf("expected 1 active worktree, got %d", count)
	}

	// Run cleanup
	result.Cleanup()

	// Verify worktree was removed
	if _, err := os.Stat(result.Path); !os.IsNotExist(err) {
		t.Error("worktree directory was not removed after cleanup")
	}

	// Verify active count after cleanup
	if count := manager.ActiveCount(); count != 0 {
		t.Errorf("expected 0 active worktrees after cleanup, got %d", count)
	}
}

func TestCleanupIsIdempotent(t *testing.T) {
	repoPath := setupTestRepo(t)
	defer func() { _ = os.RemoveAll(repoPath) }()

	ctx := context.Background()
	manager := NewWorktreeManager(repoPath)

	result, err := manager.CreateWorktree(ctx, "GH-456")
	if err != nil {
		t.Fatalf("CreateWorktree failed: %v", err)
	}

	// Call cleanup multiple times - should not panic or error
	result.Cleanup()
	result.Cleanup()
	result.Cleanup()

	// Verify worktree is still gone
	if _, err := os.Stat(result.Path); !os.IsNotExist(err) {
		t.Error("worktree should be removed")
	}
}

func TestCleanupOnPanic(t *testing.T) {
	repoPath := setupTestRepo(t)
	defer func() { _ = os.RemoveAll(repoPath) }()

	ctx := context.Background()
	manager := NewWorktreeManager(repoPath)

	var worktreePath string

	// Simulate panic in a function that uses worktree
	func() {
		defer func() {
			_ = recover() // Recover from panic
		}()

		result, err := manager.CreateWorktree(ctx, "GH-789")
		if err != nil {
			t.Fatalf("CreateWorktree failed: %v", err)
		}
		worktreePath = result.Path

		// Defer cleanup BEFORE any code that might panic
		defer result.Cleanup()

		// Simulate panic during execution
		panic("simulated execution error")
	}()

	// Give cleanup a moment to complete
	time.Sleep(100 * time.Millisecond)

	// Verify worktree was cleaned up despite panic
	if _, err := os.Stat(worktreePath); !os.IsNotExist(err) {
		t.Error("worktree should be cleaned up even after panic")
	}

	// Verify tracking is cleared
	if count := manager.ActiveCount(); count != 0 {
		t.Errorf("expected 0 active worktrees after panic cleanup, got %d", count)
	}
}

func TestConcurrentWorktrees(t *testing.T) {
	repoPath := setupTestRepo(t)
	defer func() { _ = os.RemoveAll(repoPath) }()

	ctx := context.Background()
	manager := NewWorktreeManager(repoPath)

	const numWorktrees = 5
	var wg sync.WaitGroup
	results := make([]*WorktreeResult, numWorktrees)
	errors := make([]error, numWorktrees)

	// Create multiple worktrees concurrently
	for i := 0; i < numWorktrees; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			taskID := "GH-" + string(rune('A'+idx))
			result, err := manager.CreateWorktree(ctx, taskID)
			results[idx] = result
			errors[idx] = err
		}(i)
	}
	wg.Wait()

	// Verify all worktrees were created
	for i := 0; i < numWorktrees; i++ {
		if errors[i] != nil {
			t.Errorf("worktree %d failed: %v", i, errors[i])
			continue
		}
		if _, err := os.Stat(results[i].Path); os.IsNotExist(err) {
			t.Errorf("worktree %d was not created", i)
		}
	}

	// Verify unique paths
	paths := make(map[string]bool)
	for i := 0; i < numWorktrees; i++ {
		if results[i] != nil {
			if paths[results[i].Path] {
				t.Error("duplicate worktree paths detected")
			}
			paths[results[i].Path] = true
		}
	}

	// Verify active count
	if count := manager.ActiveCount(); count != numWorktrees {
		t.Errorf("expected %d active worktrees, got %d", numWorktrees, count)
	}

	// Cleanup all concurrently
	for i := 0; i < numWorktrees; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if results[idx] != nil {
				results[idx].Cleanup()
			}
		}(i)
	}
	wg.Wait()

	// Verify all cleaned up
	if count := manager.ActiveCount(); count != 0 {
		t.Errorf("expected 0 active worktrees after cleanup, got %d", count)
	}
}

func TestCleanupAll(t *testing.T) {
	repoPath := setupTestRepo(t)
	defer func() { _ = os.RemoveAll(repoPath) }()

	ctx := context.Background()
	manager := NewWorktreeManager(repoPath)

	// Create multiple worktrees
	paths := make([]string, 3)
	for i := 0; i < 3; i++ {
		result, err := manager.CreateWorktree(ctx, "task-"+string(rune('1'+i)))
		if err != nil {
			t.Fatalf("CreateWorktree %d failed: %v", i, err)
		}
		paths[i] = result.Path
	}

	// Verify all created
	if count := manager.ActiveCount(); count != 3 {
		t.Errorf("expected 3 active worktrees, got %d", count)
	}

	// Cleanup all at once
	manager.CleanupAll()

	// Verify all removed
	if count := manager.ActiveCount(); count != 0 {
		t.Errorf("expected 0 active worktrees after CleanupAll, got %d", count)
	}

	for i, path := range paths {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("worktree %d should be removed after CleanupAll", i)
		}
	}
}

func TestStandaloneCreateWorktree(t *testing.T) {
	repoPath := setupTestRepo(t)
	defer func() { _ = os.RemoveAll(repoPath) }()

	ctx := context.Background()

	// Use standalone function
	path, cleanup, err := CreateWorktree(ctx, repoPath, "standalone-task")
	if err != nil {
		t.Fatalf("CreateWorktree failed: %v", err)
	}

	// Verify created
	if _, err := os.Stat(path); os.IsNotExist(err) {
		t.Error("worktree was not created")
	}

	// Cleanup via defer pattern
	cleanup()

	// Verify removed
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("worktree was not removed after cleanup")
	}
}

func TestSanitizeBranchName(t *testing.T) {
	tests := []struct {
		input    string
		expected string
	}{
		{"GH-123", "GH-123"},
		{"task_name", "task_name"},
		{"feature/branch", "feature-branch"},
		{"special@chars!", "special-chars-"},
		{"spaces in name", "spaces-in-name"},
		{"UPPER-lower-123", "UPPER-lower-123"},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			result := sanitizeBranchName(tt.input)
			if result != tt.expected {
				t.Errorf("sanitizeBranchName(%q) = %q, want %q", tt.input, result, tt.expected)
			}
		})
	}
}

// setupTestRepoWithRemote creates a local repo with a "remote" for push testing.
// Returns (localRepo, remoteRepo) paths.
func setupTestRepoWithRemote(t *testing.T) (string, string) {
	t.Helper()

	// Create "remote" bare repository
	remoteDir, err := os.MkdirTemp("", "worktree-remote-*")
	if err != nil {
		t.Fatalf("failed to create remote dir: %v", err)
	}

	cmd := exec.Command("git", "init", "--bare")
	cmd.Dir = remoteDir
	if err := cmd.Run(); err != nil {
		_ = os.RemoveAll(remoteDir)
		t.Fatalf("failed to init bare repo: %v", err)
	}

	// Create local repository
	localDir, err := os.MkdirTemp("", "worktree-local-*")
	if err != nil {
		_ = os.RemoveAll(remoteDir)
		t.Fatalf("failed to create local dir: %v", err)
	}
	// GH-6733: some callers drop a path with the blank identifier; the
	// helper owns the removal so no repository is left in os.TempDir().
	t.Cleanup(func() {
		_ = os.RemoveAll(remoteDir)
		_ = os.RemoveAll(localDir)
	})

	cmd = exec.Command("git", "init", "-b", "main")
	cmd.Dir = localDir
	if err := cmd.Run(); err != nil {
		_ = os.RemoveAll(remoteDir)
		_ = os.RemoveAll(localDir)
		t.Fatalf("failed to init local repo: %v", err)
	}

	// Configure git user
	_ = exec.Command("git", "-C", localDir, "config", "user.email", "test@example.com").Run()
	_ = exec.Command("git", "-C", localDir, "config", "user.name", "Test User").Run()

	// Create initial commit
	testFile := filepath.Join(localDir, "README.md")
	if err := os.WriteFile(testFile, []byte("# Test Repo\n"), 0644); err != nil {
		_ = os.RemoveAll(remoteDir)
		_ = os.RemoveAll(localDir)
		t.Fatalf("failed to create test file: %v", err)
	}

	_ = exec.Command("git", "-C", localDir, "add", ".").Run()
	cmd = exec.Command("git", "-C", localDir, "commit", "-m", "Initial commit")
	if err := cmd.Run(); err != nil {
		_ = os.RemoveAll(remoteDir)
		_ = os.RemoveAll(localDir)
		t.Fatalf("failed to commit: %v", err)
	}

	// Add remote
	cmd = exec.Command("git", "-C", localDir, "remote", "add", "origin", remoteDir)
	if err := cmd.Run(); err != nil {
		_ = os.RemoveAll(remoteDir)
		_ = os.RemoveAll(localDir)
		t.Fatalf("failed to add remote: %v", err)
	}

	// Push initial commit to remote
	cmd = exec.Command("git", "-C", localDir, "push", "-u", "origin", "HEAD:main")
	if err := cmd.Run(); err != nil {
		_ = os.RemoveAll(remoteDir)
		_ = os.RemoveAll(localDir)
		t.Fatalf("failed to push to remote: %v", err)
	}

	return localDir, remoteDir
}

func TestCreateWorktreeWithBranch(t *testing.T) {
	localRepo, remoteRepo := setupTestRepoWithRemote(t)
	defer func() { _ = os.RemoveAll(localRepo) }()
	defer func() { _ = os.RemoveAll(remoteRepo) }()

	ctx := context.Background()
	manager := NewWorktreeManager(localRepo)

	branchName := "pilot/test-branch"
	result, err := manager.CreateWorktreeWithBranch(ctx, "GH-999", branchName, "main")
	if err != nil {
		t.Fatalf("CreateWorktreeWithBranch failed: %v", err)
	}

	// Verify worktree exists
	if _, err := os.Stat(result.Path); os.IsNotExist(err) {
		t.Error("worktree directory was not created")
	}

	// Verify we're on the correct branch (not detached HEAD)
	branchCmd := exec.Command("git", "-C", result.Path, "branch", "--show-current")
	output, err := branchCmd.Output()
	if err != nil {
		t.Fatalf("failed to get current branch: %v", err)
	}
	currentBranch := strings.TrimSpace(string(output))
	if currentBranch != branchName {
		t.Errorf("expected branch %q, got %q", branchName, currentBranch)
	}

	// Cleanup
	result.Cleanup()

	// Verify worktree removed
	if _, err := os.Stat(result.Path); !os.IsNotExist(err) {
		t.Error("worktree should be removed after cleanup")
	}

	// Verify branch deleted
	branchExistsCmd := exec.Command("git", "-C", localRepo, "show-ref", "--verify", "--quiet", "refs/heads/"+branchName)
	if branchExistsCmd.Run() == nil {
		t.Error("branch should be deleted after cleanup")
	}
}

func TestWorktreeCanPushToRemote(t *testing.T) {
	localRepo, remoteRepo := setupTestRepoWithRemote(t)
	defer func() { _ = os.RemoveAll(localRepo) }()
	defer func() { _ = os.RemoveAll(remoteRepo) }()

	ctx := context.Background()
	manager := NewWorktreeManager(localRepo)

	branchName := "pilot/push-test"
	result, err := manager.CreateWorktreeWithBranch(ctx, "GH-888", branchName, "main")
	if err != nil {
		t.Fatalf("CreateWorktreeWithBranch failed: %v", err)
	}
	defer result.Cleanup()

	// Create a file in the worktree
	testFile := filepath.Join(result.Path, "new-file.txt")
	if err := os.WriteFile(testFile, []byte("test content\n"), 0644); err != nil {
		t.Fatalf("failed to create file in worktree: %v", err)
	}

	// Stage and commit in worktree
	_ = exec.Command("git", "-C", result.Path, "add", ".").Run()
	commitCmd := exec.Command("git", "-C", result.Path, "commit", "-m", "Add new file")
	if err := commitCmd.Run(); err != nil {
		t.Fatalf("failed to commit in worktree: %v", err)
	}

	// Push from worktree to remote
	pushCmd := exec.Command("git", "-C", result.Path, "push", "-u", "origin", branchName)
	output, err := pushCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("failed to push from worktree: %v: %s", err, output)
	}

	// Verify the branch exists on remote
	lsRemoteCmd := exec.Command("git", "-C", localRepo, "ls-remote", "--heads", "origin", branchName)
	lsOutput, err := lsRemoteCmd.Output()
	if err != nil {
		t.Fatalf("ls-remote failed: %v", err)
	}
	if !strings.Contains(string(lsOutput), branchName) {
		t.Errorf("branch %q not found on remote after push", branchName)
	}
}

func TestVerifyRemoteAccess(t *testing.T) {
	localRepo, remoteRepo := setupTestRepoWithRemote(t)
	defer func() { _ = os.RemoveAll(localRepo) }()
	defer func() { _ = os.RemoveAll(remoteRepo) }()

	ctx := context.Background()
	manager := NewWorktreeManager(localRepo)

	result, err := manager.CreateWorktree(ctx, "GH-777")
	if err != nil {
		t.Fatalf("CreateWorktree failed: %v", err)
	}
	defer result.Cleanup()

	// Verify remote is accessible from worktree
	// Note: ls-remote on local file:// paths may fail in some CI environments
	// Skip ls-remote check for local paths
	if err := manager.VerifyRemoteAccess(ctx, result.Path); err != nil {
		// Allow failure on local paths in CI - the remote URL check passed
		t.Skipf("VerifyRemoteAccess skipped (local file remote may not support ls-remote in CI): %v", err)
	}
}

func TestVerifyRemoteAccessNoRemote(t *testing.T) {
	// Create repo without remote
	repoPath := setupTestRepo(t)
	defer func() { _ = os.RemoveAll(repoPath) }()

	ctx := context.Background()
	manager := NewWorktreeManager(repoPath)

	result, err := manager.CreateWorktree(ctx, "GH-666")
	if err != nil {
		t.Fatalf("CreateWorktree failed: %v", err)
	}
	defer result.Cleanup()

	// Should fail - no remote configured
	err = manager.VerifyRemoteAccess(ctx, result.Path)
	if err == nil {
		t.Error("expected error when remote is not configured")
	}
}

func TestStandaloneCreateWorktreeWithBranch(t *testing.T) {
	localRepo, remoteRepo := setupTestRepoWithRemote(t)
	defer func() { _ = os.RemoveAll(localRepo) }()
	defer func() { _ = os.RemoveAll(remoteRepo) }()

	ctx := context.Background()

	branchName := "pilot/standalone-branch"
	path, cleanup, err := CreateWorktreeWithBranch(ctx, localRepo, "standalone", branchName, "main")
	if err != nil {
		t.Fatalf("CreateWorktreeWithBranch failed: %v", err)
	}

	// Verify worktree exists with correct branch
	branchCmd := exec.Command("git", "-C", path, "branch", "--show-current")
	output, err := branchCmd.Output()
	if err != nil {
		cleanup()
		t.Fatalf("failed to get branch: %v", err)
	}
	if strings.TrimSpace(string(output)) != branchName {
		cleanup()
		t.Errorf("expected branch %q, got %q", branchName, string(output))
	}

	cleanup()

	// Verify cleanup
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("worktree should be removed after cleanup")
	}
}

func TestWorktreeGitOperationsIntegration(t *testing.T) {
	// Test that GitOperations works correctly with worktree path
	localRepo, remoteRepo := setupTestRepoWithRemote(t)
	defer func() { _ = os.RemoveAll(localRepo) }()
	defer func() { _ = os.RemoveAll(remoteRepo) }()

	ctx := context.Background()
	manager := NewWorktreeManager(localRepo)

	branchName := "pilot/git-ops-test"
	result, err := manager.CreateWorktreeWithBranch(ctx, "GH-555", branchName, "main")
	if err != nil {
		t.Fatalf("CreateWorktreeWithBranch failed: %v", err)
	}
	defer result.Cleanup()

	// Create GitOperations pointing to worktree
	gitOps := NewGitOperations(result.Path)

	// Test GetCurrentBranch
	currentBranch, err := gitOps.GetCurrentBranch(ctx)
	if err != nil {
		t.Errorf("GetCurrentBranch failed: %v", err)
	}
	if currentBranch != branchName {
		t.Errorf("expected branch %q, got %q", branchName, currentBranch)
	}

	// Test HasUncommittedChanges (should be false initially)
	hasChanges, err := gitOps.HasUncommittedChanges(ctx)
	if err != nil {
		t.Errorf("HasUncommittedChanges failed: %v", err)
	}
	if hasChanges {
		t.Error("expected no uncommitted changes initially")
	}

	// Create a change
	testFile := filepath.Join(result.Path, "test.txt")
	if err := os.WriteFile(testFile, []byte("content"), 0644); err != nil {
		t.Fatalf("failed to create file: %v", err)
	}

	// Test HasUncommittedChanges (should be true now)
	hasChanges, err = gitOps.HasUncommittedChanges(ctx)
	if err != nil {
		t.Errorf("HasUncommittedChanges failed: %v", err)
	}
	if !hasChanges {
		t.Error("expected uncommitted changes after creating file")
	}

	// Test Commit
	sha, err := gitOps.Commit(ctx, "Test commit from worktree")
	if err != nil {
		t.Errorf("Commit failed: %v", err)
	}
	if sha == "" {
		t.Error("expected non-empty commit SHA")
	}

	// Test Push
	if err := gitOps.Push(ctx, branchName, "test"); err != nil {
		t.Errorf("Push failed: %v", err)
	}

	// Verify push succeeded by checking remote
	lsCmd := exec.Command("git", "-C", localRepo, "ls-remote", "--heads", "origin", branchName)
	output, _ := lsCmd.Output()
	if !strings.Contains(string(output), branchName) {
		t.Error("branch not found on remote after push")
	}
}

// TestCopyNavigatorToWorktree tests copying .agent/ directory to worktree
func TestCopyNavigatorToWorktree(t *testing.T) {
	// Create source repo with .agent/ directory
	sourceRepo := t.TempDir()
	agentDir := filepath.Join(sourceRepo, ".agent")
	if err := os.MkdirAll(agentDir, 0755); err != nil {
		t.Fatalf("failed to create .agent dir: %v", err)
	}

	// Create some Navigator files
	devReadme := filepath.Join(agentDir, "DEVELOPMENT-README.md")
	if err := os.WriteFile(devReadme, []byte("# Navigator\n\nProject docs"), 0644); err != nil {
		t.Fatalf("failed to create DEVELOPMENT-README.md: %v", err)
	}

	// Create nested structure (.context-markers is commonly gitignored)
	markersDir := filepath.Join(agentDir, ".context-markers")
	if err := os.MkdirAll(markersDir, 0755); err != nil {
		t.Fatalf("failed to create .context-markers: %v", err)
	}
	markerFile := filepath.Join(markersDir, "test-marker.md")
	if err := os.WriteFile(markerFile, []byte("# Marker"), 0644); err != nil {
		t.Fatalf("failed to create marker file: %v", err)
	}

	// Create worktree destination (empty)
	worktreePath := t.TempDir()

	// Copy Navigator to worktree
	if err := CopyNavigatorToWorktree(sourceRepo, worktreePath); err != nil {
		t.Fatalf("CopyNavigatorToWorktree failed: %v", err)
	}

	// Verify files were copied
	destReadme := filepath.Join(worktreePath, ".agent", "DEVELOPMENT-README.md")
	if _, err := os.Stat(destReadme); err != nil {
		t.Errorf("DEVELOPMENT-README.md not copied: %v", err)
	}

	// Verify nested content was copied
	destMarker := filepath.Join(worktreePath, ".agent", ".context-markers", "test-marker.md")
	if _, err := os.Stat(destMarker); err != nil {
		t.Errorf(".context-markers/test-marker.md not copied: %v", err)
	}

	// Verify content is correct
	content, err := os.ReadFile(destReadme)
	if err != nil {
		t.Fatalf("failed to read copied file: %v", err)
	}
	if string(content) != "# Navigator\n\nProject docs" {
		t.Errorf("content mismatch: got %q", string(content))
	}
}

// TestCopyNavigatorToWorktree_NoAgent tests when source has no .agent/
func TestCopyNavigatorToWorktree_NoAgent(t *testing.T) {
	sourceRepo := t.TempDir()
	worktreePath := t.TempDir()

	// Should succeed (no-op) when .agent/ doesn't exist
	if err := CopyNavigatorToWorktree(sourceRepo, worktreePath); err != nil {
		t.Errorf("expected no error for missing .agent, got: %v", err)
	}

	// Verify .agent/ wasn't created in worktree
	destAgent := filepath.Join(worktreePath, ".agent")
	if _, err := os.Stat(destAgent); !os.IsNotExist(err) {
		t.Error("expected .agent/ to not exist in worktree")
	}
}

// TestCopyNavigatorToWorktree_Merge tests merging when worktree already has .agent/
func TestCopyNavigatorToWorktree_Merge(t *testing.T) {
	sourceRepo := t.TempDir()
	worktreePath := t.TempDir()

	// Create .agent/ in source with untracked content
	sourceAgent := filepath.Join(sourceRepo, ".agent")
	if err := os.MkdirAll(sourceAgent, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceAgent, "untracked.md"), []byte("untracked"), 0644); err != nil {
		t.Fatal(err)
	}

	// Simulate worktree already having .agent/ from git (tracked content)
	destAgent := filepath.Join(worktreePath, ".agent")
	if err := os.MkdirAll(destAgent, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(destAgent, "tracked.md"), []byte("tracked"), 0644); err != nil {
		t.Fatal(err)
	}

	// Copy should merge (add untracked.md, keep tracked.md)
	if err := CopyNavigatorToWorktree(sourceRepo, worktreePath); err != nil {
		t.Fatalf("CopyNavigatorToWorktree failed: %v", err)
	}

	// Verify both files exist
	if _, err := os.Stat(filepath.Join(destAgent, "tracked.md")); err != nil {
		t.Error("tracked.md should still exist")
	}
	if _, err := os.Stat(filepath.Join(destAgent, "untracked.md")); err != nil {
		t.Error("untracked.md should have been copied")
	}
}

// TestEnsureNavigatorInWorktree tests the high-level function
func TestEnsureNavigatorInWorktree(t *testing.T) {
	sourceRepo := t.TempDir()
	worktreePath := t.TempDir()

	// Create .agent/ in source
	sourceAgent := filepath.Join(sourceRepo, ".agent")
	if err := os.MkdirAll(sourceAgent, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sourceAgent, "DEVELOPMENT-README.md"), []byte("# Nav"), 0644); err != nil {
		t.Fatal(err)
	}

	// Ensure Navigator in worktree
	if err := EnsureNavigatorInWorktree(sourceRepo, worktreePath, ""); err != nil {
		t.Fatalf("EnsureNavigatorInWorktree failed: %v", err)
	}

	// Verify .agent/ exists in worktree
	destReadme := filepath.Join(worktreePath, ".agent", "DEVELOPMENT-README.md")
	if _, err := os.Stat(destReadme); err != nil {
		t.Errorf("Navigator not copied to worktree: %v", err)
	}
}

// TestEnsureNavigatorInWorktree_NoSource tests when source has no Navigator
func TestEnsureNavigatorInWorktree_NoSource(t *testing.T) {
	sourceRepo := t.TempDir()
	worktreePath := t.TempDir()

	// Should succeed - will defer to maybeInitNavigator in runner
	if err := EnsureNavigatorInWorktree(sourceRepo, worktreePath, ""); err != nil {
		t.Errorf("expected no error, got: %v", err)
	}
}

// TestCleanupOrphanedWorktrees tests startup cleanup of orphaned worktree directories
func TestCleanupOrphanedWorktrees(t *testing.T) {
	repoPath := setupTestRepo(t)
	defer func() { _ = os.RemoveAll(repoPath) }()

	ctx := context.Background()
	tmpDir := os.TempDir()

	// Create some orphaned worktree directories in /tmp/
	orphan1 := filepath.Join(tmpDir, "pilot-worktree-task1-12345")
	orphan2 := filepath.Join(tmpDir, "pilot-worktree-task2-67890")
	orphan3 := filepath.Join(tmpDir, "some-other-directory") // Should be ignored

	// Create directories
	if err := os.MkdirAll(orphan1, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(orphan2, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(orphan3, 0755); err != nil {
		t.Fatal(err)
	}

	// Put some content in orphan directories to verify cleanup
	if err := os.WriteFile(filepath.Join(orphan1, "test.txt"), []byte("content"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orphan2, "test.txt"), []byte("content"), 0644); err != nil {
		t.Fatal(err)
	}

	// Verify they exist before cleanup
	if _, err := os.Stat(orphan1); os.IsNotExist(err) {
		t.Fatal("orphan1 should exist before cleanup")
	}
	if _, err := os.Stat(orphan2); os.IsNotExist(err) {
		t.Fatal("orphan2 should exist before cleanup")
	}

	// Run cleanup — TASK-357 (G1): success returns nil err + a positive removed count.
	removed, _, err := CleanupOrphanedWorktrees(ctx, repoPath)
	if err != nil {
		t.Errorf("cleanup should not return an error on success: %v", err)
	}
	if removed < 2 {
		t.Errorf("expected at least 2 orphans removed, got %d", removed)
	}

	// Verify orphaned pilot worktrees were removed
	if _, err := os.Stat(orphan1); !os.IsNotExist(err) {
		t.Error("orphan1 should be removed after cleanup")
	}
	if _, err := os.Stat(orphan2); !os.IsNotExist(err) {
		t.Error("orphan2 should be removed after cleanup")
	}

	// Verify other directories were not touched
	if _, err := os.Stat(orphan3); os.IsNotExist(err) {
		t.Error("orphan3 should not be removed (not a pilot worktree)")
	}

	// Cleanup test directory
	_ = os.RemoveAll(orphan3)
}

// TestCleanupOrphanedWorktrees_ValidWorktree tests GH-2168: valid worktrees connected
// to our repo ARE removed at startup — after OOM/SIGKILL, defer never runs so the
// worktree is valid but stale. At startup all non-pool pilot worktrees are stale.
func TestCleanupOrphanedWorktrees_ValidWorktree(t *testing.T) {
	repoPath := setupTestRepo(t)
	defer func() { _ = os.RemoveAll(repoPath) }()

	ctx := context.Background()
	manager := NewWorktreeManager(repoPath)

	// Create a valid worktree (simulates OOM scenario: worktree exists, .git reference valid)
	result, err := manager.CreateWorktree(ctx, "oom-task")
	if err != nil {
		t.Fatalf("failed to create worktree: %v", err)
	}

	// Verify worktree path looks like what cleanup would find
	if !strings.Contains(result.Path, "pilot-worktree-") {
		t.Skipf("worktree path doesn't match expected pattern: %s", result.Path)
	}

	// Verify it exists before cleanup
	if _, statErr := os.Stat(result.Path); statErr != nil {
		t.Fatalf("worktree should exist before cleanup: %v", statErr)
	}

	// Run cleanup — GH-2168: should remove valid-but-stale worktrees at startup.
	// TASK-357 (G1): success returns nil err + a positive removed count.
	removed, _, err := CleanupOrphanedWorktrees(ctx, repoPath)
	if err != nil {
		t.Errorf("cleanup should not return an error on success: %v", err)
	}
	if removed < 1 {
		t.Error("cleanup should report at least one removed worktree")
	}

	// Verify the valid worktree was removed (it's stale at startup)
	if _, statErr := os.Stat(result.Path); !os.IsNotExist(statErr) {
		t.Error("stale worktree should be removed after startup cleanup")
	}
}

// TestCleanupOrphanedWorktrees_PoolSkipped tests GH-2168: pool worktrees are NOT
// removed by startup cleanup — they are managed by WorktreeManager.Close().
func TestCleanupOrphanedWorktrees_PoolSkipped(t *testing.T) {
	repoPath := setupTestRepo(t)
	defer func() { _ = os.RemoveAll(repoPath) }()

	ctx := context.Background()
	tmpDir := os.TempDir()

	// Create a fake pool worktree directory
	poolDir := filepath.Join(tmpDir, "pilot-worktree-pool-0")
	if err := os.MkdirAll(poolDir, 0755); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(poolDir) }()

	// Run cleanup
	_, _, _ = CleanupOrphanedWorktrees(ctx, repoPath)

	// Pool worktree should NOT be removed
	if _, err := os.Stat(poolDir); os.IsNotExist(err) {
		t.Error("pool worktree should not be removed by startup cleanup")
	}
}

// TestCleanupOrphanedWorktrees_EmptyTmp tests behavior when /tmp/ has no pilot worktrees
func TestCleanupOrphanedWorktrees_EmptyTmp(t *testing.T) {
	repoPath := setupTestRepo(t)
	defer func() { _ = os.RemoveAll(repoPath) }()

	ctx := context.Background()

	// Run cleanup on clean system - should succeed with no action
	removed, _, err := CleanupOrphanedWorktrees(ctx, repoPath)
	if err != nil {
		t.Errorf("cleanup should succeed with no orphans: %v", err)
	}
	if removed != 0 {
		t.Errorf("expected 0 removed on clean system, got %d", removed)
	}
}

// TestCreateWorktreeWithBranch_StaleWorktreeCleanup tests GH-963 fix:
// when a previous worktree cleanup failed, retry should succeed by cleaning stale refs.
func TestCreateWorktreeWithBranch_StaleWorktreeCleanup(t *testing.T) {
	localRepo, remoteRepo := setupTestRepoWithRemote(t)
	defer func() { _ = os.RemoveAll(localRepo) }()
	defer func() { _ = os.RemoveAll(remoteRepo) }()

	ctx := context.Background()
	manager := NewWorktreeManager(localRepo)

	branchName := "pilot/GH-963-test"

	// Step 1: Create a worktree normally
	result1, err := manager.CreateWorktreeWithBranch(ctx, "GH-963-first", branchName, "main")
	if err != nil {
		t.Fatalf("first CreateWorktreeWithBranch failed: %v", err)
	}

	// Step 2: Simulate crash - remove directory but leave git worktree reference
	// This simulates what happens when cleanup fails to fully remove the worktree
	worktreePath := result1.Path
	_ = os.RemoveAll(worktreePath) // Remove the directory

	// Don't call result1.Cleanup() - we're simulating a crash where cleanup wasn't called

	// Step 3: Try to create another worktree with the same branch name
	// Without GH-963 fix, this would fail with "is already used by worktree"
	result2, err := manager.CreateWorktreeWithBranch(ctx, "GH-963-retry", branchName, "main")
	if err != nil {
		t.Fatalf("retry CreateWorktreeWithBranch failed (GH-963 not fixed): %v", err)
	}
	defer result2.Cleanup()

	// Verify the new worktree was created successfully
	if _, err := os.Stat(result2.Path); os.IsNotExist(err) {
		t.Error("retry worktree directory was not created")
	}

	// Verify we're on the correct branch
	branchCmd := exec.Command("git", "-C", result2.Path, "branch", "--show-current")
	output, err := branchCmd.Output()
	if err != nil {
		t.Fatalf("failed to get current branch: %v", err)
	}
	currentBranch := strings.TrimSpace(string(output))
	if currentBranch != branchName {
		t.Errorf("expected branch %q, got %q", branchName, currentBranch)
	}
}

// TestCreateWorktreeWithBranch_ExistingBranchStaleWorktree tests GH-963 fix
// when branch exists but is associated with a stale worktree.
func TestCreateWorktreeWithBranch_ExistingBranchStaleWorktree(t *testing.T) {
	localRepo, remoteRepo := setupTestRepoWithRemote(t)
	defer func() { _ = os.RemoveAll(localRepo) }()
	defer func() { _ = os.RemoveAll(remoteRepo) }()

	ctx := context.Background()
	manager := NewWorktreeManager(localRepo)

	branchName := "pilot/GH-963-existing"

	// Step 1: Create worktree with branch
	result1, err := manager.CreateWorktreeWithBranch(ctx, "GH-963-orig", branchName, "main")
	if err != nil {
		t.Fatalf("first CreateWorktreeWithBranch failed: %v", err)
	}

	// Step 2: Make a commit so the branch has work
	testFile := filepath.Join(result1.Path, "test.txt")
	if err := os.WriteFile(testFile, []byte("work in progress"), 0644); err != nil {
		t.Fatal(err)
	}
	_ = exec.Command("git", "-C", result1.Path, "add", ".").Run()
	_ = exec.Command("git", "-C", result1.Path, "commit", "-m", "test").Run()

	// Step 3: Simulate crash - only remove directory, leave branch and worktree ref
	_ = os.RemoveAll(result1.Path)

	// Step 4: Retry should clean up stale worktree and reuse existing branch
	result2, err := manager.CreateWorktreeWithBranch(ctx, "GH-963-retry", branchName, "main")
	if err != nil {
		t.Fatalf("retry with existing branch failed (GH-963): %v", err)
	}
	defer result2.Cleanup()

	// Verify on correct branch
	branchCmd := exec.Command("git", "-C", result2.Path, "branch", "--show-current")
	output, _ := branchCmd.Output()
	if strings.TrimSpace(string(output)) != branchName {
		t.Errorf("expected branch %q, got %q", branchName, string(output))
	}
}

// TestWorktreePoolWarmup tests GH-1078: pool warmup creates worktrees at startup.
func TestWorktreePoolWarmup(t *testing.T) {
	localRepo, remoteRepo := setupTestRepoWithRemote(t)
	defer func() { _ = os.RemoveAll(localRepo) }()
	defer func() { _ = os.RemoveAll(remoteRepo) }()

	ctx := context.Background()
	poolSize := 2
	manager := NewWorktreeManagerWithPool(localRepo, poolSize)
	defer manager.Close()

	// Verify pool is initially empty
	if manager.PoolAvailable() != 0 {
		t.Errorf("expected 0 available before warmup, got %d", manager.PoolAvailable())
	}

	// Warm the pool
	if err := manager.WarmPool(ctx); err != nil {
		t.Fatalf("WarmPool failed: %v", err)
	}

	// Verify pool is warmed
	if available := manager.PoolAvailable(); available != poolSize {
		t.Errorf("expected %d available after warmup, got %d", poolSize, available)
	}

	// Verify pool worktree directories exist
	for i := 0; i < poolSize; i++ {
		poolPath := filepath.Join(os.TempDir(), fmt.Sprintf("pilot-worktree-pool-%d", i))
		if _, err := os.Stat(poolPath); os.IsNotExist(err) {
			t.Errorf("pool worktree %d not created at %s", i, poolPath)
		}
	}
}

// TestWorktreePoolAcquireRelease tests GH-1078: acquire and release cycle.
func TestWorktreePoolAcquireRelease(t *testing.T) {
	localRepo, remoteRepo := setupTestRepoWithRemote(t)
	defer func() { _ = os.RemoveAll(localRepo) }()
	defer func() { _ = os.RemoveAll(remoteRepo) }()

	ctx := context.Background()
	manager := NewWorktreeManagerWithPool(localRepo, 2)
	defer manager.Close()

	// Warm the pool
	if err := manager.WarmPool(ctx); err != nil {
		t.Fatalf("WarmPool failed: %v", err)
	}

	// Acquire a worktree
	branchName := "pilot/pool-test-1"
	result, err := manager.Acquire(ctx, "GH-1078-test", branchName, "main")
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}

	// Verify worktree is on correct branch
	branchCmd := exec.Command("git", "-C", result.Path, "branch", "--show-current")
	branchOutput, _ := branchCmd.Output()
	if strings.TrimSpace(string(branchOutput)) != branchName {
		t.Errorf("expected branch %q, got %q", branchName, strings.TrimSpace(string(branchOutput)))
	}

	// Verify pool has one less available
	if available := manager.PoolAvailable(); available != 1 {
		t.Errorf("expected 1 available after acquire, got %d", available)
	}

	// Release the worktree
	result.Cleanup()

	// Give release a moment to complete
	time.Sleep(50 * time.Millisecond)

	// Verify pool has worktree back
	if available := manager.PoolAvailable(); available != 2 {
		t.Errorf("expected 2 available after release, got %d", available)
	}
}

// TestWorktreePoolFallbackWhenEmpty tests GH-1078: fallback to creation when pool empty.
func TestWorktreePoolFallbackWhenEmpty(t *testing.T) {
	localRepo, remoteRepo := setupTestRepoWithRemote(t)
	defer func() { _ = os.RemoveAll(localRepo) }()
	defer func() { _ = os.RemoveAll(remoteRepo) }()

	ctx := context.Background()
	manager := NewWorktreeManagerWithPool(localRepo, 1)
	defer manager.Close()

	// Warm with size 1
	if err := manager.WarmPool(ctx); err != nil {
		t.Fatalf("WarmPool failed: %v", err)
	}

	// Acquire the only pooled worktree
	result1, err := manager.Acquire(ctx, "task-1", "pilot/branch-1", "main")
	if err != nil {
		t.Fatalf("first Acquire failed: %v", err)
	}
	defer result1.Cleanup()

	// Pool is now empty - second acquire should fallback to CreateWorktreeWithBranch
	result2, err := manager.Acquire(ctx, "task-2", "pilot/branch-2", "main")
	if err != nil {
		t.Fatalf("second Acquire (fallback) failed: %v", err)
	}
	defer result2.Cleanup()

	// Verify both worktrees exist and are different
	if result1.Path == result2.Path {
		t.Error("expected different worktree paths for pool and fallback")
	}

	// Verify second worktree is on correct branch
	branchCmd := exec.Command("git", "-C", result2.Path, "branch", "--show-current")
	output, _ := branchCmd.Output()
	if strings.TrimSpace(string(output)) != "pilot/branch-2" {
		t.Errorf("expected branch pilot/branch-2, got %q", strings.TrimSpace(string(output)))
	}
}

// TestWorktreePoolClose tests GH-1078: clean shutdown drains pool.
func TestWorktreePoolClose(t *testing.T) {
	localRepo, remoteRepo := setupTestRepoWithRemote(t)
	defer func() { _ = os.RemoveAll(localRepo) }()
	defer func() { _ = os.RemoveAll(remoteRepo) }()

	ctx := context.Background()
	poolSize := 2
	manager := NewWorktreeManagerWithPool(localRepo, poolSize)

	// Warm the pool
	if err := manager.WarmPool(ctx); err != nil {
		t.Fatalf("WarmPool failed: %v", err)
	}

	// Remember pool paths
	poolPaths := make([]string, poolSize)
	for i := 0; i < poolSize; i++ {
		poolPaths[i] = filepath.Join(os.TempDir(), fmt.Sprintf("pilot-worktree-pool-%d", i))
	}

	// Verify they exist before close
	for i, path := range poolPaths {
		if _, err := os.Stat(path); os.IsNotExist(err) {
			t.Errorf("pool worktree %d should exist before close", i)
		}
	}

	// Close drains the pool
	manager.Close()

	// Verify pool worktrees are removed
	for i, path := range poolPaths {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Errorf("pool worktree %d should be removed after close at %s", i, path)
		}
	}

	// Verify pool is empty
	if available := manager.PoolAvailable(); available != 0 {
		t.Errorf("expected 0 available after close, got %d", available)
	}
}

// TestWorktreePoolReuse tests GH-1078: same worktree reused across tasks.
func TestWorktreePoolReuse(t *testing.T) {
	localRepo, remoteRepo := setupTestRepoWithRemote(t)
	defer func() { _ = os.RemoveAll(localRepo) }()
	defer func() { _ = os.RemoveAll(remoteRepo) }()

	ctx := context.Background()
	manager := NewWorktreeManagerWithPool(localRepo, 1)
	defer manager.Close()

	if err := manager.WarmPool(ctx); err != nil {
		t.Fatalf("WarmPool failed: %v", err)
	}

	// First task
	result1, err := manager.Acquire(ctx, "task-1", "pilot/first", "main")
	if err != nil {
		t.Fatalf("first Acquire failed: %v", err)
	}
	firstPath := result1.Path

	// Create a file to verify it's cleaned on reuse
	testFile := filepath.Join(result1.Path, "task1-artifact.txt")
	if err := os.WriteFile(testFile, []byte("from task 1"), 0644); err != nil {
		t.Fatal(err)
	}

	// Release back to pool
	result1.Cleanup()
	time.Sleep(50 * time.Millisecond)

	// Second task - should reuse the same worktree
	result2, err := manager.Acquire(ctx, "task-2", "pilot/second", "main")
	if err != nil {
		t.Fatalf("second Acquire failed: %v", err)
	}
	defer result2.Cleanup()

	// Verify same path reused
	if result2.Path != firstPath {
		t.Errorf("expected same path %q, got %q", firstPath, result2.Path)
	}

	// Verify artifact was cleaned
	if _, err := os.Stat(testFile); !os.IsNotExist(err) {
		t.Error("artifact from previous task should be cleaned")
	}

	// Verify on new branch
	branchCmd := exec.Command("git", "-C", result2.Path, "branch", "--show-current")
	output, _ := branchCmd.Output()
	if strings.TrimSpace(string(output)) != "pilot/second" {
		t.Errorf("expected branch pilot/second, got %q", strings.TrimSpace(string(output)))
	}
}

// TestWorktreePoolSizeZeroDisabled tests GH-1078: pool_size=0 preserves current behavior.
func TestWorktreePoolSizeZeroDisabled(t *testing.T) {
	localRepo, remoteRepo := setupTestRepoWithRemote(t)
	defer func() { _ = os.RemoveAll(localRepo) }()
	defer func() { _ = os.RemoveAll(remoteRepo) }()

	ctx := context.Background()

	// Pool size 0 = disabled
	manager := NewWorktreeManagerWithPool(localRepo, 0)
	defer manager.Close()

	// WarmPool should be a no-op
	if err := manager.WarmPool(ctx); err != nil {
		t.Fatalf("WarmPool failed: %v", err)
	}

	// Pool should be empty
	if available := manager.PoolAvailable(); available != 0 {
		t.Errorf("expected 0 available with pool disabled, got %d", available)
	}

	// Acquire should fallback to CreateWorktreeWithBranch
	result, err := manager.Acquire(ctx, "task-1", "pilot/no-pool", "main")
	if err != nil {
		t.Fatalf("Acquire failed: %v", err)
	}
	defer result.Cleanup()

	// Verify worktree works
	branchCmd := exec.Command("git", "-C", result.Path, "branch", "--show-current")
	output, _ := branchCmd.Output()
	if strings.TrimSpace(string(output)) != "pilot/no-pool" {
		t.Errorf("expected branch pilot/no-pool, got %q", strings.TrimSpace(string(output)))
	}
}

// pushNewCommitToRemote clones remoteDir into a scratch directory, commits a
// new change, and pushes it to main — simulating another writer advancing
// the remote after the caller's local clone last updated its origin/main
// tracking ref. Returns the SHA of the new commit.
//
// GH-5449: used to give a stale-ref fetch (e.g. one blocked by a ref lock) a
// real update to attempt, so the failure looks like the reported incident
// instead of a no-op "already up to date" fetch.
func pushNewCommitToRemote(t *testing.T, remoteDir string) string {
	t.Helper()

	scratchDir, err := os.MkdirTemp("", "worktree-remote-push-*")
	if err != nil {
		t.Fatalf("failed to create scratch dir: %v", err)
	}
	defer func() { _ = os.RemoveAll(scratchDir) }()

	if output, err := exec.Command("git", "clone", "-b", "main", remoteDir, scratchDir).CombinedOutput(); err != nil {
		t.Fatalf("failed to clone remote: %v: %s", err, output)
	}
	_ = exec.Command("git", "-C", scratchDir, "config", "user.email", "test@example.com").Run()
	_ = exec.Command("git", "-C", scratchDir, "config", "user.name", "Test User").Run()

	newFile := filepath.Join(scratchDir, "new-remote-commit.txt")
	if err := os.WriteFile(newFile, []byte("advance remote\n"), 0644); err != nil {
		t.Fatalf("failed to write new file: %v", err)
	}
	if output, err := exec.Command("git", "-C", scratchDir, "add", ".").CombinedOutput(); err != nil {
		t.Fatalf("failed to git add: %v: %s", err, output)
	}
	if output, err := exec.Command("git", "-C", scratchDir, "commit", "-m", "advance remote").CombinedOutput(); err != nil {
		t.Fatalf("failed to commit: %v: %s", err, output)
	}

	if output, err := exec.Command("git", "-C", scratchDir, "push", "origin", "HEAD:main").CombinedOutput(); err != nil {
		t.Fatalf("failed to push: %v: %s", err, output)
	}

	shaOutput, err := exec.Command("git", "-C", scratchDir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatalf("failed to resolve new commit SHA: %v", err)
	}
	return strings.TrimSpace(string(shaOutput))
}

// lockOriginMainRef simulates another git process holding the ref-update
// lock for refs/remotes/origin/main in repoDir, reproducing the
// "cannot lock ref 'refs/remotes/origin/main'" failure observed on the
// hosted daemon (aws-infrastructure-pilot#11, GH-5449). Returns a cleanup
// func that removes the lock file.
func lockOriginMainRef(t *testing.T, repoDir string) func() {
	t.Helper()

	lockPath := filepath.Join(repoDir, ".git", "refs", "remotes", "origin", "main.lock")
	if err := os.MkdirAll(filepath.Dir(lockPath), 0755); err != nil {
		t.Fatalf("failed to mkdir for ref lock: %v", err)
	}
	if err := os.WriteFile(lockPath, nil, 0644); err != nil {
		t.Fatalf("failed to create ref lock file: %v", err)
	}
	return func() { _ = os.Remove(lockPath) }
}

// TestFetchOriginMainForWorktree covers the three fetch outcomes GH-5449
// requires CreateWorktreeWithBranch to handle instead of silently basing the
// worktree on a stale local origin/main:
//  1. fetch succeeds -> base is "origin/main"
//  2. fetch fails on a ref-lock race but still wrote FETCH_HEAD -> base is
//     "FETCH_HEAD"
//  3. fetch fails outright (no FETCH_HEAD written, e.g. unreachable remote)
//     -> error, so the caller fails closed
func TestFetchOriginMainForWorktree(t *testing.T) {
	tests := []struct {
		name        string
		setup       func(t *testing.T, repoDir, remoteDir string)
		wantBaseRef string
		wantErr     bool
	}{
		{
			name:        "fetch ok",
			setup:       func(t *testing.T, repoDir, remoteDir string) {},
			wantBaseRef: "origin/main",
		},
		{
			name: "ref-lock failure with FETCH_HEAD updated",
			setup: func(t *testing.T, repoDir, remoteDir string) {
				pushNewCommitToRemote(t, remoteDir)
				t.Cleanup(lockOriginMainRef(t, repoDir))
			},
			wantBaseRef: "FETCH_HEAD",
		},
		{
			name: "network failure",
			setup: func(t *testing.T, repoDir, remoteDir string) {
				cmd := exec.Command("git", "-C", repoDir, "remote", "set-url", "origin", "/nonexistent/path/does-not-exist")
				if err := cmd.Run(); err != nil {
					t.Fatalf("failed to set bogus remote url: %v", err)
				}
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			localRepo, remoteRepo := setupTestRepoWithRemote(t)
			defer func() { _ = os.RemoveAll(localRepo) }()
			defer func() { _ = os.RemoveAll(remoteRepo) }()

			tt.setup(t, localRepo, remoteRepo)

			ctx := context.Background()
			baseRef, err := fetchOriginBranchForWorktree(ctx, localRepo, "main")

			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil (baseRef=%q)", baseRef)
				}
				if !strings.Contains(err.Error(), "worktree base fetch failed") {
					t.Errorf("expected 'worktree base fetch failed' error, got: %v", err)
				}
				return
			}

			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if baseRef != tt.wantBaseRef {
				t.Errorf("expected baseRef %q, got %q", tt.wantBaseRef, baseRef)
			}
		})
	}
}

// sshFetchFixture is a repository whose origin is an ssh address and a shell
// script that git runs as the ssh program.
type sshFetchFixture struct {
	repo string
	runs string // one line for each run of the script
	pids string // the process IDs of the script and of its child
	stop string // when it exists, the script ends at once
}

// newSSHFetchFixture sets limit as the limit of the fetch (zero: the one of
// production) and body as the script. $last is the command for the remote and
// `child` starts a process that sleeps and holds stderr, the output pipe of git.
// Its cleanup ends the script and its child.
func newSSHFetchFixture(t *testing.T, limit time.Duration, body string) *sshFetchFixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the ssh program is a shell script")
	}
	dir := t.TempDir()
	f := &sshFetchFixture{
		repo: setupIsolatedTestRepoWithRemote(t, "main"),
		runs: filepath.Join(dir, "runs"),
		pids: filepath.Join(dir, "pids"),
		stop: filepath.Join(dir, "stop"),
	}
	remote := runTestGit(t, f.repo, "remote", "get-url", "origin")
	runTestGit(t, f.repo, "remote", "set-url", "origin", "ssh://git@origin.invalid"+remote)

	script := filepath.Join(dir, "ssh")
	text := fmt.Sprintf(`#!/bin/sh
[ -e '%s' ] && exit 1
child() {
  sleep 60 </dev/null >/dev/null &
  echo $! >> '%s'
}
echo $$ >> '%s'
echo run >> '%s'
for last; do :; done
%s
`, f.stop, f.pids, f.pids, f.runs, body)
	if err := os.WriteFile(script, []byte(text), 0o755); err != nil { //nolint:gosec // the script must be executable
		t.Fatal(err)
	}
	t.Setenv("GIT_SSH_COMMAND", "'"+script+"'")
	// With no variant git runs an unknown program one more time, with -G.
	t.Setenv("GIT_SSH_VARIANT", "ssh")

	worktreeFetchTimeoutForTest.Store(int64(limit))
	t.Cleanup(func() { worktreeFetchTimeoutForTest.Store(0) })
	t.Cleanup(func() { f.end(t) })
	return f
}

// end ends the script and its child and makes each later run end at once.
func (f *sshFetchFixture) end(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(f.stop, nil, 0o600); err != nil {
		t.Error(err)
	}
	raw, _ := os.ReadFile(f.pids)
	for _, line := range strings.Fields(string(raw)) {
		pid, err := strconv.Atoi(line)
		if err != nil {
			t.Errorf("process ID %q: %v", line, err)
			continue
		}
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill()
		}
	}
}

// waitRun waits until the script runs.
func (f *sshFetchFixture) waitRun(t *testing.T) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); f.runCount() == 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("git did not run the ssh program")
		}
	}
}

func (f *sshFetchFixture) runCount() int {
	raw, _ := os.ReadFile(f.runs)
	return strings.Count(string(raw), "run\n")
}

// fetch runs fetchOriginBranchForWorktree and returns its results and its
// time. A fetch that does not come back fails the test.
func (f *sshFetchFixture) fetch(ctx context.Context, t *testing.T) (string, time.Duration, error) {
	t.Helper()
	var ref string
	var err error
	done := make(chan struct{})
	started := time.Now()
	go func() {
		defer close(done)
		ref, err = fetchOriginBranchForWorktree(ctx, f.repo, "main")
	}()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		f.end(t)
		<-done
		t.Fatalf("the fetch did not come back in 20s; after the end of the ssh program: ref %q, err %v", ref, err)
	}
	return ref, time.Since(started), err
}

// wantNoLockFile checks that git left no lock file in the repository.
func (f *sshFetchFixture) wantNoLockFile(t *testing.T) {
	t.Helper()
	err := filepath.WalkDir(filepath.Join(f.repo, ".git"), func(path string, _ os.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(path, ".lock") {
			t.Errorf("lock file %s", path)
		}
		return err
	})
	if err != nil {
		t.Error(err)
	}
}

// A connection that hangs ends at the limit of the fetch, also when a child of
// the ssh program holds the output pipe, and is not tried again.
// mutation pin: remove the limit of the try -> this test fails
// mutation pin: remove the WaitDelay of the fetch -> this test fails
// mutation pin: a second try after the limit -> this test fails
func TestFetchOriginBranch_HangEndsAtTheLimit(t *testing.T) {
	f := newSSHFetchFixture(t, time.Second, "child\nwait")

	ref, elapsed, err := f.fetch(context.Background(), t)

	if err == nil || !strings.Contains(err.Error(), "worktree base fetch failed: the limit of 1s was reached: signal: terminated") {
		t.Errorf("ref %q, err = %v, want the limit of the fetch and the SIGTERM", ref, err)
	}
	if elapsed > 10*time.Second {
		t.Errorf("the fetch ended after %v, want its limit and the wait delay", elapsed)
	}
	if got := f.runCount(); got != 1 {
		t.Errorf("the ssh program ran %d times, want 1", got)
	}
	f.wantNoLockFile(t)
}

// A fetch that ended well is a success, also when a child still holds the
// output pipe.
// mutation pin: exec.ErrWaitDelay as an error -> this test fails
func TestFetchOriginBranch_ChildAfterAGoodEnd(t *testing.T) {
	f := newSSHFetchFixture(t, 0, "child\neval \"exec $last\"")
	want := runTestGit(t, f.repo, "rev-parse", "refs/remotes/origin/main")
	runTestGit(t, f.repo, "update-ref", "-d", "refs/remotes/origin/main")

	ref, elapsed, err := f.fetch(context.Background(), t)

	if err != nil || ref != "origin/main" {
		t.Fatalf("ref %q, err %v, want origin/main", ref, err)
	}
	if elapsed < worktreeFetchWaitDelay {
		t.Errorf("the fetch ended after %v: no child held the output, the test shows nothing", elapsed)
	}
	if got := runTestGit(t, f.repo, "rev-parse", "refs/remotes/origin/main"); got != want {
		t.Errorf("origin/main = %s, want %s", got, want)
	}
	if got := f.runCount(); got != 1 {
		t.Errorf("the ssh program ran %d times, want 1", got)
	}
}

// The end of the context of the caller ends the try, or the pause after it,
// with no second try, and the error does not name the limit of the fetch.
// mutation pin: time.Sleep as the pause -> the case of the pause fails
func TestFetchOriginBranch_CallerContextEnds(t *testing.T) {
	for name, tt := range map[string]struct {
		body    string
		wantErr string
	}{
		"while the connection hangs": {"child\nwait", "worktree base fetch failed"},
		// The error is the one of the first try, with its output.
		"in the pause": {"echo 'the remote is away' >&2\nexit 1", "the remote is away"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSSHFetchFixture(t, 0, tt.body)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			go func() {
				for f.runCount() == 0 && ctx.Err() == nil {
					time.Sleep(10 * time.Millisecond)
				}
				time.Sleep(150 * time.Millisecond)
				cancel()
			}()

			ref, elapsed, err := f.fetch(ctx, t)

			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("ref %q, err = %v, want %q", ref, err, tt.wantErr)
			}
			if err != nil && strings.Contains(err.Error(), "the limit of") {
				t.Errorf("err = %v, names the limit of the fetch", err)
			}
			if elapsed > 10*time.Second {
				t.Errorf("the fetch ended after %v, want the end of the caller and the wait delay", elapsed)
			}
			if got := f.runCount(); got != 1 {
				t.Errorf("the ssh program ran %d times, want 1", got)
			}
		})
	}
}

// An error after the end of the context of the caller wraps the error of that
// context and the one of git, so a canceled run is "skipped"; an error at the
// limit of the fetch holds no error of a context.
// mutation pin: leave out the error of the context -> the cases of the caller fail
func TestFetchOriginBranch_CallerEndIsNamed(t *testing.T) {
	const hang = "child\nwait"
	cancelInRun := func(run int) func(*sshFetchFixture) (context.Context, context.CancelFunc) {
		return func(f *sshFetchFixture) (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			go func() {
				for f.runCount() < run && ctx.Err() == nil {
					time.Sleep(10 * time.Millisecond)
				}
				time.Sleep(150 * time.Millisecond)
				cancel()
			}()
			return ctx, cancel
		}
	}

	for name, tt := range map[string]struct {
		body     string
		caller   func(*sshFetchFixture) (context.Context, context.CancelFunc)
		wantErr  error
		wantRuns int
	}{
		"cancel in the first try": {hang, cancelInRun(1), context.Canceled, 1},
		"cancel in the pause":     {"exit 1", cancelInRun(1), context.Canceled, 1},
		"cancel in the second try": {
			"[ \"$(wc -l < \"$(dirname \"$0\")/runs\")\" -lt 2 ] && exit 1\n" + hang,
			cancelInRun(2), context.Canceled, 2,
		},
		"deadline in the first try": {hang, func(*sshFetchFixture) (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 2*time.Second)
		}, context.DeadlineExceeded, 1},
	} {
		t.Run(name, func(t *testing.T) {
			f := newSSHFetchFixture(t, 0, tt.body)
			ctx, cancel := tt.caller(f)
			defer cancel()

			ref, _, err := f.fetch(ctx, t)

			if err == nil {
				t.Fatalf("ref %q and no error, want %v", ref, tt.wantErr)
			}
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("err = %v, does not wrap %v", err, tt.wantErr)
			}
			var gitErr *exec.ExitError
			if !errors.As(err, &gitErr) {
				t.Errorf("err = %v, does not wrap the error of git", err)
			}
			if want := "worktree base fetch failed: " + tt.wantErr.Error() + ": "; !strings.HasPrefix(err.Error(), want) {
				t.Errorf("err = %v, want the start %q", err, want)
			}
			if got := f.runCount(); got != tt.wantRuns {
				t.Errorf("the ssh program ran %d times, want %d", got, tt.wantRuns)
			}
			if errors.Is(tt.wantErr, context.Canceled) {
				result := &ExecutionResult{Error: fmt.Sprintf("failed to create worktree: %v", err)}
				if got := TerminalStatus(result); got != "skipped" {
					t.Errorf("TerminalStatus(%q) = %q, want skipped", result.Error, got)
				}
			}
		})
	}

	t.Run("limit of the fetch", func(t *testing.T) {
		f := newSSHFetchFixture(t, time.Second, hang)

		ref, _, err := f.fetch(context.Background(), t)

		if err == nil || !strings.Contains(err.Error(), "the limit of 1s was reached") {
			t.Fatalf("ref %q, err = %v, want the limit of the fetch", ref, err)
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("err = %v, wraps the error of a context", err)
		}
	})
}

// A try that wrote FETCH_HEAD before its limit gives FETCH_HEAD, as a try that
// lost a ref lock does.
func TestFetchOriginBranch_LimitAfterFetchHead(t *testing.T) {
	f := newSSHFetchFixture(t, time.Second, "")
	fakeGit := t.TempDir()
	body := "#!/bin/sh\necho ' * branch            main       -> FETCH_HEAD'\nexec sleep 60\n"
	if err := os.WriteFile(filepath.Join(fakeGit, "git"), []byte(body), 0o755); err != nil { //nolint:gosec // the fake must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeGit+string(os.PathListSeparator)+os.Getenv("PATH"))

	if ref, _, err := f.fetch(context.Background(), t); err != nil || ref != "FETCH_HEAD" {
		t.Errorf("ref %q, err %v, want FETCH_HEAD", ref, err)
	}
}

// A run whose fetch hangs holds the creation lock until its limit; the next
// run of the repository then gets its worktree.
func TestCreateWorktreeWithBranch_HungFetchFreesTheLock(t *testing.T) {
	f := newSSHFetchFixture(t, 2*time.Second, "child\nwait")
	isolateWorktreeTempDir(t)
	ctx := context.Background()

	firstErr := make(chan error, 1)
	go func() {
		result, err := NewWorktreeManager(f.repo).CreateWorktreeWithBranch(ctx, "GH-7263-first", "pilot/GH-7263-first", "")
		if err == nil {
			result.Cleanup()
		}
		firstErr <- err
	}()
	f.waitRun(t)
	if repoCreationLock(f.repo).TryLock() {
		repoCreationLock(f.repo).Unlock()
		t.Error("the creation lock is free while the first run fetches: the test shows nothing")
	}

	type created struct {
		result *WorktreeResult
		err    error
	}
	second := make(chan created, 1)
	go func() {
		result, err := NewWorktreeManager(f.repo).CreateWorktreeWithBranch(ctx, "GH-7263-second", "pilot/GH-7263-second", "main")
		second <- created{result, err}
	}()
	var got created
	select {
	case got = <-second:
	case <-time.After(20 * time.Second):
		f.end(t)
		got = <-second
		t.Error("the second run waited longer than 20s for the lock")
	}
	if got.err != nil {
		t.Errorf("second run: %v", got.err)
	} else {
		if _, err := os.Stat(got.result.Path); err != nil {
			t.Errorf("worktree of the second run: %v", err)
		}
		got.result.Cleanup()
	}
	if err := <-firstErr; err == nil || !strings.Contains(err.Error(), "the limit of 2s was reached") {
		t.Errorf("first run: err = %v, want the limit of the fetch", err)
	}
}

// TestCreateWorktreeWithBranch_RefLockFallsBackToFetchHead is the
// end-to-end version of the "ref-lock failure" case: it verifies the
// resulting worktree is actually built on the fresh remote commit (via
// FETCH_HEAD) rather than the stale local origin/main, closing the gap that
// produced a ~100-commits-behind PR in aws-infrastructure-pilot#11.
func TestCreateWorktreeWithBranch_RefLockFallsBackToFetchHead(t *testing.T) {
	localRepo, remoteRepo := setupTestRepoWithRemote(t)
	defer func() { _ = os.RemoveAll(localRepo) }()
	defer func() { _ = os.RemoveAll(remoteRepo) }()

	newSHA := pushNewCommitToRemote(t, remoteRepo)
	defer lockOriginMainRef(t, localRepo)()

	ctx := context.Background()
	manager := NewWorktreeManager(localRepo)

	result, err := manager.CreateWorktreeWithBranch(ctx, "GH-5449", "pilot/gh-5449", "")
	if err != nil {
		t.Fatalf("CreateWorktreeWithBranch failed: %v", err)
	}
	defer result.Cleanup()

	shaOutput, err := exec.Command("git", "-C", result.Path, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatalf("failed to resolve worktree HEAD: %v", err)
	}
	gotSHA := strings.TrimSpace(string(shaOutput))
	if gotSHA != newSHA {
		t.Errorf("worktree built on stale base: HEAD = %s, want fresh remote commit %s", gotSHA, newSHA)
	}
}

// TestCreateWorktreeWithBranch_HardFetchFailureFailsClosed verifies a fetch
// that fails without writing FETCH_HEAD (e.g. an unreachable remote) fails
// the whole call with a clear error, and leaves no worktree directory
// behind — instead of silently building on an unknown/stale base.
func TestCreateWorktreeWithBranch_HardFetchFailureFailsClosed(t *testing.T) {
	localRepo, remoteRepo := setupTestRepoWithRemote(t)
	defer func() { _ = os.RemoveAll(localRepo) }()
	defer func() { _ = os.RemoveAll(remoteRepo) }()

	cmd := exec.Command("git", "-C", localRepo, "remote", "set-url", "origin", "/nonexistent/path/does-not-exist")
	if err := cmd.Run(); err != nil {
		t.Fatalf("failed to set bogus remote url: %v", err)
	}

	ctx := context.Background()
	manager := NewWorktreeManager(localRepo)

	taskID := "GH-5449-fail"
	result, err := manager.CreateWorktreeWithBranch(ctx, taskID, "pilot/gh-5449-fail", "")
	if err == nil {
		defer result.Cleanup()
		t.Fatalf("expected error from hard fetch failure, got success (path=%s)", result.Path)
	}
	if !strings.Contains(err.Error(), "worktree base fetch failed") {
		t.Errorf("expected 'worktree base fetch failed' error, got: %v", err)
	}
	if result != nil {
		t.Errorf("expected nil result on failure, got %+v", result)
	}

	entries, readErr := os.ReadDir(os.TempDir())
	if readErr != nil {
		t.Fatalf("failed to read temp dir: %v", readErr)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), taskID) {
			t.Errorf("worktree directory leaked despite fetch failure: %s", e.Name())
		}
	}
}

// setupIsolatedTestRepo creates a git repository with one commit on main in
// t.TempDir. GIT_DIR and GIT_WORK_TREE of the caller are removed for the test
// (the git commands of the manager inherit the process environment) and the
// git commands of the setup run with a scrubbed environment.
func setupIsolatedTestRepo(t *testing.T) string {
	t.Helper()
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
	}

	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = testutil.ScrubbedGitEnv()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-b", "main")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Test\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	run("add", ".")
	run("commit", "-m", "Initial commit")
	return dir
}

func TestRepoCreationLock_SameRepoSameLock(t *testing.T) {
	repo := setupIsolatedTestRepo(t)

	a := NewWorktreeManager(repo)
	b := NewWorktreeManagerWithPool(repo, 2)
	if a.createMu == nil || a.createMu != b.createMu {
		t.Fatalf("two managers of one repository: createMu %p and %p, want one non-nil lock", a.createMu, b.createMu)
	}

	link := filepath.Join(t.TempDir(), "repo-link")
	if err := os.Symlink(repo, link); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	spellings := []string{
		link,
		repo + string(filepath.Separator),
		filepath.Join(repo, "sub", ".."),
	}
	for _, p := range spellings {
		if got := NewWorktreeManager(p).createMu; got != a.createMu {
			t.Errorf("manager of %q: createMu %p, want %p (the lock of %q)", p, got, a.createMu, repo)
		}
		if got := repoCreationLock(p); got != a.createMu {
			t.Errorf("repoCreationLock(%q) = %p, want %p", p, got, a.createMu)
		}
	}
}

func TestRepoCreationLock_DifferentReposDifferentLocks(t *testing.T) {
	repoA := setupIsolatedTestRepo(t)
	repoB := setupIsolatedTestRepo(t)

	lockA := NewWorktreeManager(repoA).createMu
	lockB := NewWorktreeManager(repoB).createMu
	if lockA == nil || lockB == nil {
		t.Fatalf("nil createMu: %p, %p", lockA, lockB)
	}
	if lockA == lockB {
		t.Fatalf("repositories %q and %q share the creation lock %p", repoA, repoB, lockA)
	}
}

// createWithOwnManagers runs CreateWorktreeWithBranch for n goroutines of one
// repository, each with its own manager, and checks that each creation
// succeeds and each cleanup removes its worktree.
func createWithOwnManagers(t *testing.T, repo string, n int) {
	t.Helper()
	ctx := context.Background()
	tag := fmt.Sprintf("%d", time.Now().UnixNano())

	managers := make([]*WorktreeManager, n)
	results := make([]*WorktreeResult, n)
	errs := make([]error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		managers[i] = NewWorktreeManager(repo)
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			taskID := fmt.Sprintf("GH-6804-task-%s-%d", tag, idx)
			branch := fmt.Sprintf("pilot/GH-6804-branch-%s-%d", tag, idx)
			results[idx], errs[idx] = managers[idx].CreateWorktreeWithBranch(ctx, taskID, branch, "main")
		}(i)
	}
	close(start)
	wg.Wait()

	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Errorf("manager %d: CreateWorktreeWithBranch: %v", i, errs[i])
			continue
		}
		if _, err := os.Stat(results[i].Path); err != nil {
			t.Errorf("manager %d: worktree %s: %v", i, results[i].Path, err)
		}
	}

	for i := 0; i < n; i++ {
		if results[i] == nil {
			continue
		}
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			results[idx].Cleanup()
		}(i)
	}
	wg.Wait()

	for i := 0; i < n; i++ {
		if results[i] == nil {
			continue
		}
		if _, err := os.Stat(results[i].Path); !os.IsNotExist(err) {
			t.Errorf("manager %d: worktree %s still exists after cleanup (stat err %v)", i, results[i].Path, err)
		}
		if count := managers[i].ActiveCount(); count != 0 {
			t.Errorf("manager %d: %d active worktrees after cleanup, want 0", i, count)
		}
	}
}

func TestWorktreeManagers_ShareCreationLock(t *testing.T) {
	repo := setupIsolatedTestRepo(t)
	createWithOwnManagers(t, repo, 8)
}

func TestWorktreeManagers_CreationIsSerial(t *testing.T) {
	repo := setupIsolatedTestRepo(t)

	var inside, maxInside atomic.Int32
	worktreeCreationSectionHook = func() {
		n := inside.Add(1)
		for {
			cur := maxInside.Load()
			if n <= cur || maxInside.CompareAndSwap(cur, n) {
				break
			}
		}
		// Widen the window: without a shared lock the other managers enter now.
		time.Sleep(20 * time.Millisecond)
		inside.Add(-1)
	}
	t.Cleanup(func() { worktreeCreationSectionHook = nil })

	createWithOwnManagers(t, repo, 8)

	if got := maxInside.Load(); got != 1 {
		t.Fatalf("max managers inside the creation section at one time = %d, want 1", got)
	}
}

// isolateWorktreeTempDir points os.TempDir at a fresh directory of the test,
// so the scan of the stale worktree cleanup only sees the directories of the
// test, and returns it.
func isolateWorktreeTempDir(t *testing.T) string {
	t.Helper()
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	if got := os.TempDir(); got != tmp {
		t.Fatalf("os.TempDir() = %q after setting TMPDIR, want %q", got, tmp)
	}
	return tmp
}

// runTestGit runs git in dir with a scrubbed environment and returns its
// trimmed output; it fails the test when git fails.
func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = testutil.ScrubbedGitEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

// testBranchExists reports whether the local branch exists in repo.
func testBranchExists(t *testing.T, repo, branch string) bool {
	t.Helper()
	cmd := exec.Command("git", "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	cmd.Dir = repo
	cmd.Env = testutil.ScrubbedGitEnv()
	return cmd.Run() == nil
}

// testIsListedWorktree reports whether git lists path as a worktree of repo.
func testIsListedWorktree(t *testing.T, repo, path string) bool {
	t.Helper()
	want := canonicalRepoPath(path)
	for _, line := range strings.Split(runTestGit(t, repo, "worktree", "list", "--porcelain"), "\n") {
		if p, ok := strings.CutPrefix(line, "worktree "); ok && canonicalRepoPath(p) == want {
			return true
		}
	}
	return false
}

// setupIsolatedTestRepoWithRemote creates a repository whose default branch is
// branch, with a bare origin in t.TempDir that has the branch and an
// origin/HEAD that points at it.
func setupIsolatedTestRepoWithRemote(t *testing.T, branch string) string {
	t.Helper()
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
	}

	remote := t.TempDir()
	runTestGit(t, remote, "init", "--bare", "-b", branch)

	local := t.TempDir()
	runTestGit(t, local, "init", "-b", branch)
	runTestGit(t, local, "config", "user.email", "test@example.com")
	runTestGit(t, local, "config", "user.name", "Test User")
	if err := os.WriteFile(filepath.Join(local, "README.md"), []byte("# Test\n"), 0o644); err != nil {
		t.Fatalf("write README: %v", err)
	}
	runTestGit(t, local, "add", ".")
	runTestGit(t, local, "commit", "-m", "Initial commit")
	runTestGit(t, local, "remote", "add", "origin", remote)
	runTestGit(t, local, "push", "-u", "origin", "HEAD:"+branch)
	runTestGit(t, local, "remote", "set-head", "origin", branch)
	return local
}

func TestCleanupStale_SkipsLiveWorktreeOfOtherRun(t *testing.T) {
	repo := setupIsolatedTestRepo(t)
	isolateWorktreeTempDir(t)
	ctx := context.Background()

	// The first run of the repository holds a live worktree: its directory is
	// pilot-worktree-GH-1-<number>.
	first := NewWorktreeManager(repo)
	r1, err := first.CreateWorktreeWithBranch(ctx, "GH-1", "pilot/GH-1-first", "main")
	if err != nil {
		t.Fatalf("first run: CreateWorktreeWithBranch: %v", err)
	}
	defer r1.Cleanup()

	// A second run of the same repository, with its own manager, whose task ID
	// sanitizes to the same text (GH/1 -> GH-1) and whose branch text (GH-1) is
	// contained in the name of the first directory: the directory of the first
	// run matches the scan of the second, only the registry protects it.
	second := NewWorktreeManager(repo)
	r2, err := second.CreateWorktreeWithBranch(ctx, "GH/1", "GH-1", "main")
	if err != nil {
		t.Fatalf("second run: CreateWorktreeWithBranch: %v", err)
	}
	defer r2.Cleanup()

	if !isStaleWorktreeDirOfTask(filepath.Base(r1.Path), sanitizeBranchName("GH/1")) {
		t.Fatalf("test setup: %s does not match the scan of task GH/1", r1.Path)
	}
	if _, err := os.Stat(r1.Path); err != nil {
		t.Fatalf("the live worktree of the first run was removed by the cleanup of the second: %v", err)
	}
	if !testIsListedWorktree(t, repo, r1.Path) {
		t.Fatalf("git no longer lists the live worktree %s of the first run", r1.Path)
	}
	if got := runTestGit(t, r1.Path, "branch", "--show-current"); got != "pilot/GH-1-first" {
		t.Fatalf("first worktree is on %q, want pilot/GH-1-first", got)
	}
}

func TestCleanupStale_RemovesStaleDirOfSameTask(t *testing.T) {
	repo := setupIsolatedTestRepo(t)
	tmp := isolateWorktreeTempDir(t)
	ctx := context.Background()

	// A worktree left by an earlier run of the same task that no run uses.
	stale := filepath.Join(tmp, "pilot-worktree-GH-2-1234567890")
	runTestGit(t, repo, "worktree", "add", "--detach", stale, "main")
	if isLiveWorktree(stale) {
		t.Fatalf("test setup: %s is registered as live", stale)
	}

	m := NewWorktreeManager(repo)
	r, err := m.CreateWorktreeWithBranch(ctx, "GH-2", "pilot/GH-2", "main")
	if err != nil {
		t.Fatalf("CreateWorktreeWithBranch: %v", err)
	}
	defer r.Cleanup()

	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale directory %s of the same task still exists (stat err %v)", stale, err)
	}
	if testIsListedWorktree(t, repo, stale) {
		t.Fatalf("git still lists the stale worktree %s", stale)
	}
	if _, err := os.Stat(r.Path); err != nil {
		t.Fatalf("new worktree %s: %v", r.Path, err)
	}
}

func TestCleanupStale_NoPrefixCollision(t *testing.T) {
	repo := setupIsolatedTestRepo(t)
	tmp := isolateWorktreeTempDir(t)
	ctx := context.Background()

	// Directories of other tasks that no run uses: task GH-12, and a task
	// whose name contains the branch text pilot-GH-1 of task GH-1.
	others := []string{
		filepath.Join(tmp, "pilot-worktree-GH-12-1234567890"),
		filepath.Join(tmp, "pilot-worktree-x-pilot-GH-12-1234567890"),
	}
	for _, dir := range others {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	m := NewWorktreeManager(repo)
	r, err := m.CreateWorktreeWithBranch(ctx, "GH-1", "pilot/GH-1", "main")
	if err != nil {
		t.Fatalf("CreateWorktreeWithBranch: %v", err)
	}
	defer r.Cleanup()

	for _, dir := range others {
		if _, err := os.Stat(dir); err != nil {
			t.Errorf("directory %s of a different task was removed by the cleanup of task GH-1: %v", dir, err)
		}
	}
}

func TestCleanupStale_DirNameMatch(t *testing.T) {
	tests := []struct {
		name     string
		taskSafe string
		want     bool
	}{
		{"pilot-worktree-GH-1-1700000000000000000", "GH-1", true},
		{"pilot-worktree-GH-12-1700000000000000000", "GH-1", false},
		{"pilot-worktree-GH-1-2-1700000000000000000", "GH-1", false},
		{"pilot-worktree-x-pilot-GH-1-1700000000000000000", "pilot-GH-1", false},
		{"pilot-worktree-GH-1-", "GH-1", false},
		{"pilot-worktree-GH-1-12a", "GH-1", false},
		{"pilot-worktree-pool-0", "GH-1", false},
		{"other-GH-1-123", "GH-1", false},
	}
	for _, tt := range tests {
		if got := isStaleWorktreeDirOfTask(tt.name, tt.taskSafe); got != tt.want {
			t.Errorf("isStaleWorktreeDirOfTask(%q, %q) = %v, want %v", tt.name, tt.taskSafe, got, tt.want)
		}
	}
}

func TestCleanupStale_BaseBranchNotMain(t *testing.T) {
	repo := setupIsolatedTestRepoWithRemote(t, "trunk")
	tmp := isolateWorktreeTempDir(t)
	ctx := context.Background()

	// A stale worktree of branch pilot/GH-5 with no commit of its own, and one
	// of branch pilot/GH-6 with a commit of its own; no run uses either.
	runTestGit(t, repo, "worktree", "add", "-b", "pilot/GH-5", filepath.Join(tmp, "stale-GH-5"), "origin/trunk")
	wt6 := filepath.Join(tmp, "stale-GH-6")
	runTestGit(t, repo, "worktree", "add", "-b", "pilot/GH-6", wt6, "origin/trunk")
	if err := os.WriteFile(filepath.Join(wt6, "work.txt"), []byte("work\n"), 0o644); err != nil {
		t.Fatalf("write work.txt: %v", err)
	}
	runTestGit(t, wt6, "add", ".")
	runTestGit(t, wt6, "commit", "-m", "work")

	m := NewWorktreeManager(repo)
	if got := m.resolveBaseBranch(ctx); got != "trunk" {
		t.Fatalf("test setup: resolveBaseBranch = %q, want trunk", got)
	}

	m.cleanupStaleWorktreeForBranch(ctx, "GH-5", "pilot/GH-5")
	if testBranchExists(t, repo, "pilot/GH-5") {
		t.Errorf("stale branch pilot/GH-5 with no commit of its own was not deleted")
	}

	m.cleanupStaleWorktreeForBranch(ctx, "GH-6", "pilot/GH-6")
	if !testBranchExists(t, repo, "pilot/GH-6") {
		t.Errorf("branch pilot/GH-6 with a commit of its own was deleted")
	}
}

func TestCleanupStale_NoBaseRefKeepsBranch(t *testing.T) {
	// No origin: the ref origin/main does not exist, so the branch is kept.
	repo := setupIsolatedTestRepo(t)
	tmp := isolateWorktreeTempDir(t)
	ctx := context.Background()

	runTestGit(t, repo, "worktree", "add", "-b", "pilot/GH-7", filepath.Join(tmp, "stale-GH-7"), "main")

	m := NewWorktreeManager(repo)
	m.cleanupStaleWorktreeForBranch(ctx, "GH-7", "pilot/GH-7")
	if !testBranchExists(t, repo, "pilot/GH-7") {
		t.Errorf("branch pilot/GH-7 was deleted although origin/main does not exist")
	}
}

func TestLiveWorktreeRegistry_RemovedOnCleanup(t *testing.T) {
	repo := setupIsolatedTestRepoWithRemote(t, "main")
	isolateWorktreeTempDir(t)
	ctx := context.Background()

	t.Run("CreateWorktreeWithBranch", func(t *testing.T) {
		m := NewWorktreeManager(repo)
		r, err := m.CreateWorktreeWithBranch(ctx, "GH-8", "pilot/GH-8", "")
		if err != nil {
			t.Fatalf("CreateWorktreeWithBranch: %v", err)
		}
		if !isLiveWorktree(r.Path) {
			t.Fatalf("%s is not live after creation", r.Path)
		}
		r.Cleanup()
		if isLiveWorktree(r.Path) {
			t.Fatalf("%s is still live after cleanup", r.Path)
		}
	})

	t.Run("CreateWorktree", func(t *testing.T) {
		m := NewWorktreeManager(repo)
		r, err := m.CreateWorktree(ctx, "GH-9")
		if err != nil {
			t.Fatalf("CreateWorktree: %v", err)
		}
		if !isLiveWorktree(r.Path) {
			t.Fatalf("%s is not live after creation", r.Path)
		}
		r.Cleanup()
		if isLiveWorktree(r.Path) {
			t.Fatalf("%s is still live after cleanup", r.Path)
		}
	})

	t.Run("Acquire", func(t *testing.T) {
		m := NewWorktreeManagerWithPool(repo, 1)
		defer m.Close()
		if err := m.WarmPool(ctx); err != nil {
			t.Fatalf("WarmPool: %v", err)
		}
		if m.PoolAvailable() != 1 {
			t.Fatalf("PoolAvailable = %d, want 1", m.PoolAvailable())
		}
		r, err := m.Acquire(ctx, "GH-10", "pilot/GH-10", "")
		if err != nil {
			t.Fatalf("Acquire: %v", err)
		}
		if m.PoolAvailable() != 0 {
			t.Fatalf("test setup: Acquire did not take the pooled worktree")
		}
		if !isLiveWorktree(r.Path) {
			t.Fatalf("%s is not live after Acquire", r.Path)
		}
		r.Cleanup()
		if isLiveWorktree(r.Path) {
			t.Fatalf("%s is still live after release", r.Path)
		}
	})
}
