package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewGitOperations(t *testing.T) {
	git := NewGitOperations("/test/path")

	if git == nil {
		t.Fatal("NewGitOperations returned nil")
	}
	if git.projectPath != "/test/path" {
		t.Errorf("projectPath = %q, want /test/path", git.projectPath)
	}
}

func TestGitOperationsInTempRepo(t *testing.T) {
	// Skip if git is not available
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	// Create temp directory
	tmpDir, err := os.MkdirTemp("", "pilot-git-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	ctx := context.Background()

	// Initialize git repo
	cmd := exec.CommandContext(ctx, "git", "init")
	cmd.Dir = tmpDir
	if err := cmd.Run(); err != nil {
		t.Fatalf("failed to init git repo: %v", err)
	}

	// Configure git user for commits
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "config", "user.email", "test@test.com").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "config", "user.name", "Test User").Run()

	// Create initial commit
	testFile := filepath.Join(tmpDir, "test.txt")
	if err := os.WriteFile(testFile, []byte("initial"), 0644); err != nil {
		t.Fatalf("failed to write test file: %v", err)
	}
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "add", ".").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "commit", "-m", "initial").Run()

	git := NewGitOperations(tmpDir)

	t.Run("GetCurrentBranch", func(t *testing.T) {
		branch, err := git.GetCurrentBranch(ctx)
		if err != nil {
			t.Fatalf("GetCurrentBranch failed: %v", err)
		}
		// Could be main or master depending on git config
		if branch != "main" && branch != "master" {
			t.Errorf("branch = %q, want main or master", branch)
		}
	})

	t.Run("CreateBranch", func(t *testing.T) {
		err := git.CreateBranch(ctx, "test-branch")
		if err != nil {
			t.Fatalf("CreateBranch failed: %v", err)
		}

		branch, _ := git.GetCurrentBranch(ctx)
		if branch != "test-branch" {
			t.Errorf("branch = %q, want test-branch", branch)
		}
	})

	t.Run("SwitchBranch", func(t *testing.T) {
		// Switch back to main/master
		mainBranch := "main"
		if git.branchExists(ctx, "master") && !git.branchExists(ctx, "main") {
			mainBranch = "master"
		}

		err := git.SwitchBranch(ctx, mainBranch)
		if err != nil {
			t.Fatalf("SwitchBranch failed: %v", err)
		}

		branch, _ := git.GetCurrentBranch(ctx)
		if branch != mainBranch {
			t.Errorf("branch = %q, want %s", branch, mainBranch)
		}
	})

	t.Run("CreateOrResetBranch_NewBranch", func(t *testing.T) {
		// GH-1235: CreateOrResetBranch should create new branch
		err := git.CreateOrResetBranch(ctx, "new-reset-branch")
		if err != nil {
			t.Fatalf("CreateOrResetBranch (new) failed: %v", err)
		}

		branch, _ := git.GetCurrentBranch(ctx)
		if branch != "new-reset-branch" {
			t.Errorf("branch = %q, want new-reset-branch", branch)
		}
	})

	t.Run("CreateOrResetBranch_ExistingBranch", func(t *testing.T) {
		// GH-1235: CreateOrResetBranch should succeed even if branch exists
		// First, go back to main
		mainBranch := "main"
		if git.branchExists(ctx, "master") && !git.branchExists(ctx, "main") {
			mainBranch = "master"
		}
		_ = git.SwitchBranch(ctx, mainBranch)

		// Now try to create/reset the branch that already exists
		err := git.CreateOrResetBranch(ctx, "new-reset-branch")
		if err != nil {
			t.Fatalf("CreateOrResetBranch (existing) failed: %v", err)
		}

		branch, _ := git.GetCurrentBranch(ctx)
		if branch != "new-reset-branch" {
			t.Errorf("branch = %q, want new-reset-branch", branch)
		}
	})

	t.Run("HasUncommittedChanges", func(t *testing.T) {
		// Should have no changes
		hasChanges, err := git.HasUncommittedChanges(ctx)
		if err != nil {
			t.Fatalf("HasUncommittedChanges failed: %v", err)
		}
		if hasChanges {
			t.Error("expected no uncommitted changes")
		}

		// Make a change
		_ = os.WriteFile(testFile, []byte("modified"), 0644)

		hasChanges, err = git.HasUncommittedChanges(ctx)
		if err != nil {
			t.Fatalf("HasUncommittedChanges failed: %v", err)
		}
		if !hasChanges {
			t.Error("expected uncommitted changes")
		}
	})

	t.Run("Commit", func(t *testing.T) {
		sha, err := git.Commit(ctx, "test commit")
		if err != nil {
			t.Fatalf("Commit failed: %v", err)
		}

		if !isValidSHA(sha) {
			t.Errorf("invalid SHA returned: %q", sha)
		}
	})

	t.Run("GetChangedFiles", func(t *testing.T) {
		files, err := git.GetChangedFiles(ctx)
		if err != nil {
			t.Fatalf("GetChangedFiles failed: %v", err)
		}
		// After commit, should be empty
		if len(files) != 0 {
			t.Errorf("expected no changed files, got %v", files)
		}
	})
}

func TestBranchExists(t *testing.T) {
	// Skip if git is not available
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	// Create temp directory
	tmpDir, err := os.MkdirTemp("", "pilot-git-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	ctx := context.Background()

	// Initialize git repo
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "init").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "config", "user.email", "test@test.com").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "config", "user.name", "Test User").Run()

	// Create initial commit
	testFile := filepath.Join(tmpDir, "test.txt")
	_ = os.WriteFile(testFile, []byte("initial"), 0644)
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "add", ".").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "commit", "-m", "initial").Run()

	git := NewGitOperations(tmpDir)

	// Current branch should exist
	currentBranch, _ := git.GetCurrentBranch(ctx)
	if !git.branchExists(ctx, currentBranch) {
		t.Errorf("branchExists(%q) = false, want true", currentBranch)
	}

	// Nonexistent branch
	if git.branchExists(ctx, "nonexistent-branch-12345") {
		t.Error("branchExists(nonexistent) = true, want false")
	}
}

func TestSwitchToDefaultBranchAndPull(t *testing.T) {
	// Skip if git is not available
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	// Create temp directory
	tmpDir, err := os.MkdirTemp("", "pilot-git-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	ctx := context.Background()

	// Initialize git repo
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "init").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "config", "user.email", "test@test.com").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "config", "user.name", "Test User").Run()

	// Create initial commit on main
	testFile := filepath.Join(tmpDir, "test.txt")
	_ = os.WriteFile(testFile, []byte("initial"), 0644)
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "add", ".").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "commit", "-m", "initial").Run()

	git := NewGitOperations(tmpDir)

	// Get default branch name (main or master)
	defaultBranch, _ := git.GetCurrentBranch(ctx)

	// Create and switch to a feature branch
	_ = git.CreateBranch(ctx, "feature-branch")
	currentBranch, _ := git.GetCurrentBranch(ctx)
	if currentBranch != "feature-branch" {
		t.Fatalf("expected to be on feature-branch, got %s", currentBranch)
	}

	// Make a commit on feature branch
	_ = os.WriteFile(testFile, []byte("feature change"), 0644)
	_, _ = git.Commit(ctx, "feature commit")

	// Now SwitchToDefaultBranchAndPull should switch us back to main/master
	// Note: Pull will fail since there's no remote, but the function handles this gracefully
	branch, err := git.SwitchToDefaultBranchAndPull(ctx)
	if err != nil {
		// The switch should succeed even if pull fails (no remote)
		t.Logf("SwitchToDefaultBranchAndPull returned error (expected, no remote): %v", err)
	}

	if branch != defaultBranch {
		t.Errorf("returned branch = %q, want %q", branch, defaultBranch)
	}

	// Verify we're now on the default branch
	currentBranch, _ = git.GetCurrentBranch(ctx)
	if currentBranch != defaultBranch {
		t.Errorf("current branch = %q, want %q", currentBranch, defaultBranch)
	}
}

// TestSwitchToBranchAndPull verifies that SwitchToBranchAndPull honors an
// explicit branch override (GH-2290: project.default_branch / branch_from).
func TestSwitchToBranchAndPull(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	tmpDir, err := os.MkdirTemp("", "pilot-git-test-*")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	ctx := context.Background()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "init").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "config", "user.email", "t@t").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "config", "user.name", "T").Run()

	testFile := filepath.Join(tmpDir, "a.txt")
	_ = os.WriteFile(testFile, []byte("x"), 0644)
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "add", ".").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "commit", "-m", "init").Run()

	git := NewGitOperations(tmpDir)

	// Create a `dev` branch and a feature branch off of it.
	_ = git.CreateBranch(ctx, "dev")
	_ = os.WriteFile(testFile, []byte("dev"), 0644)
	_, _ = git.Commit(ctx, "dev commit")
	_ = git.CreateBranch(ctx, "feature")

	// Explicit override must switch to dev, not the git default.
	branch, err := git.SwitchToBranchAndPull(ctx, "dev")
	if err != nil {
		t.Logf("pull failed (expected, no remote): %v", err)
	}
	if branch != "dev" {
		t.Errorf("branch = %q, want dev", branch)
	}
	current, _ := git.GetCurrentBranch(ctx)
	if current != "dev" {
		t.Errorf("current = %q, want dev", current)
	}

	// Empty override should fall back to SwitchToDefaultBranchAndPull.
	if _, err := git.SwitchToBranchAndPull(ctx, ""); err != nil {
		t.Logf("fallback returned err (ok): %v", err)
	}
}

func TestSwitchToDefaultBranchAndPull_NewBranchFromMain(t *testing.T) {
	// This test verifies the fix for GH-279: new branches should fork from main, not previous branch
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	// Create temp directory
	tmpDir, err := os.MkdirTemp("", "pilot-git-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	ctx := context.Background()

	// Initialize git repo
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "init").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "config", "user.email", "test@test.com").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "config", "user.name", "Test User").Run()

	// Create initial commit on main
	testFile := filepath.Join(tmpDir, "test.txt")
	_ = os.WriteFile(testFile, []byte("main content"), 0644)
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "add", ".").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "commit", "-m", "initial main commit").Run()

	git := NewGitOperations(tmpDir)
	defaultBranch, _ := git.GetCurrentBranch(ctx)

	// Get the main branch commit SHA
	mainSHA, _ := git.GetCurrentCommitSHA(ctx)

	// Create first feature branch and add commits (simulating pilot/GH-18)
	_ = git.CreateBranch(ctx, "pilot/GH-18")
	_ = os.WriteFile(filepath.Join(tmpDir, "feature1.txt"), []byte("feature 1"), 0644)
	_, _ = git.Commit(ctx, "feat: GH-18 changes")
	gh18SHA, _ := git.GetCurrentCommitSHA(ctx)

	// WITHOUT the fix: creating a new branch from here would fork from GH-18
	// WITH the fix: we switch to main first, so new branch forks from main

	// Switch to main first (this is what the fix does)
	_, _ = git.SwitchToDefaultBranchAndPull(ctx)

	// Create second feature branch (simulating pilot/GH-20)
	_ = git.CreateBranch(ctx, "pilot/GH-20")
	gh20ParentSHA, _ := git.GetCurrentCommitSHA(ctx)

	// The parent of GH-20 should be main, NOT GH-18
	if gh20ParentSHA != mainSHA {
		t.Errorf("GH-20 forked from wrong commit: got %s (GH-18=%s), want %s (main)", gh20ParentSHA, gh18SHA, mainSHA)
	}

	// Verify we're on the new branch
	currentBranch, _ := git.GetCurrentBranch(ctx)
	if currentBranch != "pilot/GH-20" {
		t.Errorf("expected to be on pilot/GH-20, got %s", currentBranch)
	}

	// Double-check: the main branch SHA should be our starting point
	_ = git.SwitchBranch(ctx, defaultBranch)
	currentMainSHA, _ := git.GetCurrentCommitSHA(ctx)
	if currentMainSHA != mainSHA {
		t.Errorf("main branch SHA changed unexpectedly: was %s, now %s", mainSHA, currentMainSHA)
	}
}

func TestCountNewCommits(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	tmpDir, err := os.MkdirTemp("", "pilot-git-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	ctx := context.Background()

	// Initialize git repo with initial commit
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "init").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "config", "user.email", "test@test.com").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "config", "user.name", "Test User").Run()
	_ = os.WriteFile(filepath.Join(tmpDir, "test.txt"), []byte("initial"), 0644)
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "add", ".").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "commit", "-m", "initial").Run()

	git := NewGitOperations(tmpDir)
	defaultBranch, _ := git.GetCurrentBranch(ctx)

	// Create feature branch
	_ = git.CreateBranch(ctx, "pilot/GH-99")

	t.Run("zero commits on new branch", func(t *testing.T) {
		count, err := git.CountNewCommits(ctx, defaultBranch)
		if err != nil {
			t.Fatalf("CountNewCommits failed: %v", err)
		}
		if count != 0 {
			t.Errorf("count = %d, want 0", count)
		}
	})

	t.Run("one commit on branch", func(t *testing.T) {
		_ = os.WriteFile(filepath.Join(tmpDir, "feature.txt"), []byte("feature"), 0644)
		_, _ = git.Commit(ctx, "feat: add feature")

		count, err := git.CountNewCommits(ctx, defaultBranch)
		if err != nil {
			t.Fatalf("CountNewCommits failed: %v", err)
		}
		if count != 1 {
			t.Errorf("count = %d, want 1", count)
		}
	})

	t.Run("multiple commits on branch", func(t *testing.T) {
		_ = os.WriteFile(filepath.Join(tmpDir, "feature2.txt"), []byte("feature2"), 0644)
		_, _ = git.Commit(ctx, "feat: add feature2")
		_ = os.WriteFile(filepath.Join(tmpDir, "feature3.txt"), []byte("feature3"), 0644)
		_, _ = git.Commit(ctx, "feat: add feature3")

		count, err := git.CountNewCommits(ctx, defaultBranch)
		if err != nil {
			t.Fatalf("CountNewCommits failed: %v", err)
		}
		if count != 3 {
			t.Errorf("count = %d, want 3", count)
		}
	})
}

func TestExtractPRURL(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "simple URL",
			input: "https://github.com/owner/repo/pull/123",
			want:  "https://github.com/owner/repo/pull/123",
		},
		{
			name:  "URL with already exists message",
			input: "a]ready exists:\nhttps://github.com/owner/repo/pull/456\n",
			want:  "https://github.com/owner/repo/pull/456",
		},
		{
			name:  "gh CLI already exists output",
			input: "a pull request for branch `feature` into `main` already exists:\nhttps://github.com/qf-studio/pilot/pull/285",
			want:  "https://github.com/qf-studio/pilot/pull/285",
		},
		{
			name:  "URL with trailing text",
			input: "https://github.com/owner/repo/pull/789 (created)",
			want:  "https://github.com/owner/repo/pull/789",
		},
		{
			name:  "no URL",
			input: "failed to create pull request",
			want:  "",
		},
		{
			name:  "empty string",
			input: "",
			want:  "",
		},
		{
			name:  "github URL but not PR",
			input: "https://github.com/owner/repo/issues/123",
			want:  "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := extractPRURL(tt.input)
			if got != tt.want {
				t.Errorf("extractPRURL(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

// TestParseCreatePROutput covers GH-5459: gh pr create's CombinedOutput()
// interleaves stderr warnings with the stdout URL on success, so the
// success-path parser must extract the URL rather than returning the raw
// combined output verbatim.
func TestParseCreatePROutput(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "warning before URL",
			input: "Warning: 1 uncommitted change\nhttps://github.com/o/r/pull/4\n",
			want:  "https://github.com/o/r/pull/4",
		},
		{
			name:  "plain URL unchanged",
			input: "https://github.com/o/r/pull/4\n",
			want:  "https://github.com/o/r/pull/4",
		},
		{
			name:  "no URL falls back to trimmed text",
			input: "  some unexpected gh output with no url  \n",
			want:  "some unexpected gh output with no url",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseCreatePROutput(tt.input)
			if got != tt.want {
				t.Errorf("parseCreatePROutput(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

// TestSwitchToDefaultBranchAndPull_FailsOnNonGitDir validates that
// SwitchToDefaultBranchAndPull returns an error for non-git directories.
// GH-836: This error MUST cause execution to abort (hard fail) rather than
// continuing on the wrong branch which corrupts PRs.
func TestSwitchToDefaultBranchAndPull_FailsOnNonGitDir(t *testing.T) {
	// Create temp directory without git init
	tmpDir, err := os.MkdirTemp("", "pilot-git-test-nogit-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	ctx := context.Background()
	git := NewGitOperations(tmpDir)

	// SwitchToDefaultBranchAndPull should fail on non-git directory
	_, err = git.SwitchToDefaultBranchAndPull(ctx)
	if err == nil {
		t.Error("SwitchToDefaultBranchAndPull should fail on non-git directory")
	}
}

// TestSwitchBranch_FailsOnNonExistentBranch validates that
// SwitchBranch returns an error for non-existent branches.
// GH-836: This error MUST cause execution to abort when branch doesn't exist.
func TestSwitchBranch_FailsOnNonExistentBranch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	tmpDir, err := os.MkdirTemp("", "pilot-git-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	ctx := context.Background()

	// Initialize git repo with initial commit
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "init").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "config", "user.email", "test@test.com").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "config", "user.name", "Test User").Run()
	_ = os.WriteFile(filepath.Join(tmpDir, "test.txt"), []byte("initial"), 0644)
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "add", ".").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "commit", "-m", "initial").Run()

	git := NewGitOperations(tmpDir)

	// SwitchBranch should fail on non-existent branch
	err = git.SwitchBranch(ctx, "nonexistent-branch-xyz123")
	if err == nil {
		t.Error("SwitchBranch should fail on non-existent branch")
	}
}

// TestRemoteBranchExists_NoRemote validates that RemoteBranchExists returns false
// when there is no remote configured.
// GH-1389: This method is used to detect if push actually succeeded despite worktree errors.
func TestRemoteBranchExists_NoRemote(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	tmpDir, err := os.MkdirTemp("", "pilot-git-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	ctx := context.Background()

	// Initialize git repo with initial commit (no remote)
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "init").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "config", "user.email", "test@test.com").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "config", "user.name", "Test User").Run()
	_ = os.WriteFile(filepath.Join(tmpDir, "test.txt"), []byte("initial"), 0644)
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "add", ".").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "commit", "-m", "initial").Run()

	git := NewGitOperations(tmpDir)

	// RemoteBranchExists should return false when no remote is configured
	exists := git.RemoteBranchExists(ctx, "main")
	if exists {
		t.Error("RemoteBranchExists should return false when no remote configured")
	}

	// Should also return false for any branch name
	exists = git.RemoteBranchExists(ctx, "nonexistent-branch")
	if exists {
		t.Error("RemoteBranchExists should return false for nonexistent branch")
	}
}

// TestRemoteBranchExists_WithRemote validates that RemoteBranchExists correctly
// detects branches on a remote.
// GH-1389: This verifies the core fix for detecting successful pushes.
func TestRemoteBranchExists_WithRemote(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	// Create a "remote" repo (bare)
	remoteDir, err := os.MkdirTemp("", "pilot-git-remote-*")
	if err != nil {
		t.Fatalf("failed to create remote dir: %v", err)
	}
	defer func() { _ = os.RemoveAll(remoteDir) }()

	// Create local repo
	localDir, err := os.MkdirTemp("", "pilot-git-local-*")
	if err != nil {
		t.Fatalf("failed to create local dir: %v", err)
	}
	defer func() { _ = os.RemoveAll(localDir) }()

	ctx := context.Background()

	// Initialize bare remote repo
	_ = exec.CommandContext(ctx, "git", "-C", remoteDir, "init", "--bare").Run()

	// Initialize local repo
	_ = exec.CommandContext(ctx, "git", "-C", localDir, "init").Run()
	_ = exec.CommandContext(ctx, "git", "-C", localDir, "config", "user.email", "test@test.com").Run()
	_ = exec.CommandContext(ctx, "git", "-C", localDir, "config", "user.name", "Test User").Run()

	// Add remote
	_ = exec.CommandContext(ctx, "git", "-C", localDir, "remote", "add", "origin", remoteDir).Run()

	// Create initial commit
	_ = os.WriteFile(filepath.Join(localDir, "test.txt"), []byte("initial"), 0644)
	_ = exec.CommandContext(ctx, "git", "-C", localDir, "add", ".").Run()
	_ = exec.CommandContext(ctx, "git", "-C", localDir, "commit", "-m", "initial").Run()

	git := NewGitOperations(localDir)

	// Get current branch name
	currentBranch, _ := git.GetCurrentBranch(ctx)

	// Branch doesn't exist on remote yet (not pushed)
	exists := git.RemoteBranchExists(ctx, currentBranch)
	if exists {
		t.Error("RemoteBranchExists should return false before push")
	}

	// Push the branch
	_ = exec.CommandContext(ctx, "git", "-C", localDir, "push", "-u", "origin", currentBranch).Run()

	// Now branch should exist on remote
	exists = git.RemoteBranchExists(ctx, currentBranch)
	if !exists {
		t.Error("RemoteBranchExists should return true after push")
	}

	// Nonexistent branch should still return false
	exists = git.RemoteBranchExists(ctx, "nonexistent-branch-12345")
	if exists {
		t.Error("RemoteBranchExists should return false for nonexistent branch")
	}
}

// TestResolveFixContinuationBaseRef_BranchExists validates that when the
// autopilot-fix branch still exists on the remote, ResolveFixContinuationBaseRef
// returns its origin ref (preserving any commits already on it) rather than
// falling back to the recorded SHA.
// GH-5348: this is the "branch still exists" half of the fix-continuation spec.
func TestResolveFixContinuationBaseRef_BranchExists(t *testing.T) {
	remoteDir, localDir, cleanup := newRemoteAndLocalRepo(t)
	defer cleanup()

	ctx := context.Background()
	_ = remoteDir

	branch := "pilot/GH-9999"
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", localDir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("checkout", "-b", branch)
	_ = os.WriteFile(filepath.Join(localDir, "fix.txt"), []byte("fix"), 0644)
	run("add", "fix.txt")
	run("commit", "-m", "fix commit")
	run("push", "-u", "origin", branch)

	git := NewGitOperations(localDir)
	got := git.ResolveFixContinuationBaseRef(ctx, branch, "")
	want := "origin/" + branch
	if got != want {
		t.Errorf("ResolveFixContinuationBaseRef() = %q, want %q", got, want)
	}
}

// TestResolveFixContinuationBaseRef_BranchDeletedShaFetchable validates that
// when the autopilot-fix branch was deleted from the remote but the original
// commit is still retained (not garbage-collected), the fallback SHA is
// fetched directly and returned instead of the caller silently defaulting to
// main.
// GH-5348: this is the pilot-console #275 fix — the exact scenario where the
// PR branch is gone but the original commit is recoverable.
func TestResolveFixContinuationBaseRef_BranchDeletedShaFetchable(t *testing.T) {
	remoteDir, localDir, cleanup := newRemoteAndLocalRepo(t)
	defer cleanup()

	ctx := context.Background()

	// Allow the bare remote to serve fetches for arbitrary reachable commits,
	// not just ones currently pointed to by a ref -- this is the behavior
	// GitHub's servers already support and that ResolveFixContinuationBaseRef
	// relies on.
	if out, err := exec.Command("git", "-C", remoteDir, "config", "uploadpack.allowReachableSHA1InWant", "true").CombinedOutput(); err != nil {
		t.Fatalf("failed to configure remote: %v\n%s", err, out)
	}

	branch := "pilot/GH-8888"
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", localDir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("checkout", "-b", branch)
	_ = os.WriteFile(filepath.Join(localDir, "fix.txt"), []byte("original diff"), 0644)
	run("add", "fix.txt")
	run("commit", "-m", "original fix commit")
	sha := run("rev-parse", "HEAD")
	run("push", "-u", "origin", branch)

	// Simulate the branch being deleted on the remote (e.g. on PR close),
	// while the commit object itself is retained by the remote.
	run("push", "origin", "--delete", branch)

	git := NewGitOperations(localDir)
	got := git.ResolveFixContinuationBaseRef(ctx, branch, sha)
	if got != sha {
		t.Errorf("ResolveFixContinuationBaseRef() = %q, want fallback sha %q", got, sha)
	}
}

// TestResolveFixContinuationBaseRef_WorktreeFromSHA_FilesPresent is GH-5351's
// end-to-end guard (task spec item 4): the tests above only assert the
// resolved ref *string* — they never prove a worktree cut from that ref
// actually carries the original commit's files. This drives the full path a
// real autopilot-fix task takes (runner.go's worktree-creation block): after
// the remote branch is deleted, resolve the base ref, then actually build a
// worktree from it via CreateWorktreeWithBranch (the same call runner.go
// makes) and assert the file the original PR added is present both in the
// worktree's working tree and in a diff against the default branch —
// proving the worktree was cut from the real commit rather than silently
// rebuilt from main (the pilot-console #275 failure mode).
func TestResolveFixContinuationBaseRef_WorktreeFromSHA_FilesPresent(t *testing.T) {
	remoteDir, localDir, cleanup := newRemoteAndLocalRepo(t)
	defer cleanup()

	ctx := context.Background()

	// Allow the bare remote to serve fetches for arbitrary reachable commits,
	// not just ones currently pointed to by a ref (mirrors GitHub's server
	// behavior and TestResolveFixContinuationBaseRef_BranchDeletedShaFetchable).
	if out, err := exec.Command("git", "-C", remoteDir, "config", "uploadpack.allowReachableSHA1InWant", "true").CombinedOutput(); err != nil {
		t.Fatalf("failed to configure remote: %v\n%s", err, out)
	}

	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", localDir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}

	mainBranch, err := NewGitOperations(localDir).GetCurrentBranch(ctx)
	if err != nil {
		t.Fatalf("GetCurrentBranch: %v", err)
	}

	branch := "pilot/GH-7777"
	const fixContent = "original PR content GH-7777"
	run("checkout", "-b", branch)
	if err := os.WriteFile(filepath.Join(localDir, "fix.txt"), []byte(fixContent), 0644); err != nil {
		t.Fatalf("write fix.txt: %v", err)
	}
	run("add", "fix.txt")
	run("commit", "-m", "original fix commit")
	sha := run("rev-parse", "HEAD")
	run("push", "-u", "origin", branch)

	// Simulate the branch being deleted on the remote (e.g. on PR close),
	// while the commit object itself is retained by the remote.
	run("push", "origin", "--delete", branch)

	// Switch the local repo off the fix branch — `git worktree add` refuses
	// to check out a branch that's already checked out elsewhere, and
	// CreateWorktreeWithBranch force-resets `branch` with -B, which would
	// otherwise collide with the branch still being checked out here.
	run("checkout", mainBranch)

	git := NewGitOperations(localDir)
	baseRef := git.ResolveFixContinuationBaseRef(ctx, branch, sha)
	if baseRef != sha {
		t.Fatalf("ResolveFixContinuationBaseRef() = %q, want fallback sha %q", baseRef, sha)
	}

	worktreePath, worktreeCleanup, err := CreateWorktreeWithBranch(ctx, localDir, "gh5351-worktree-test", branch, baseRef)
	if err != nil {
		t.Fatalf("CreateWorktreeWithBranch: %v", err)
	}
	defer worktreeCleanup()

	gotContent, err := os.ReadFile(filepath.Join(worktreePath, "fix.txt"))
	if err != nil {
		t.Fatalf("fix.txt missing from worktree cut from SHA base: %v", err)
	}
	if string(gotContent) != fixContent {
		t.Errorf("fix.txt content = %q, want %q", gotContent, fixContent)
	}

	diffCmd := exec.Command("git", "-C", worktreePath, "diff", mainBranch, "--", "fix.txt")
	diffOut, err := diffCmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git diff %s -- fix.txt: %v\n%s", mainBranch, err, diffOut)
	}
	if !strings.Contains(string(diffOut), "fix.txt") {
		t.Errorf("expected fix.txt to appear in diff against %s, got: %q", mainBranch, diffOut)
	}
	if !strings.Contains(string(diffOut), fixContent) {
		t.Errorf("expected diff against %s to contain the original fix content, got: %q", mainBranch, diffOut)
	}
}

// TestResolveFixContinuationBaseRef_BranchDeletedShaUnfetchable validates that
// when the branch is gone and the fallback SHA cannot be fetched (invalid or
// garbage-collected), ResolveFixContinuationBaseRef returns "" so the caller
// falls back to its own default base instead of erroring or hanging.
func TestResolveFixContinuationBaseRef_BranchDeletedShaUnfetchable(t *testing.T) {
	_, localDir, cleanup := newRemoteAndLocalRepo(t)
	defer cleanup()

	ctx := context.Background()
	git := NewGitOperations(localDir)

	got := git.ResolveFixContinuationBaseRef(ctx, "pilot/GH-nonexistent", "0000000000000000000000000000000000000000")
	if got != "" {
		t.Errorf("ResolveFixContinuationBaseRef() = %q, want \"\" for unfetchable sha", got)
	}
}

// TestResolveFixContinuationBaseRef_BranchDeletedNoFallback validates the
// pre-GH-5348 degraded behavior: when the branch is gone and there is no
// recorded fallback SHA (e.g. an older fix issue created before this field
// existed), ResolveFixContinuationBaseRef returns "" rather than fabricating
// a ref.
func TestResolveFixContinuationBaseRef_BranchDeletedNoFallback(t *testing.T) {
	_, localDir, cleanup := newRemoteAndLocalRepo(t)
	defer cleanup()

	ctx := context.Background()
	git := NewGitOperations(localDir)

	got := git.ResolveFixContinuationBaseRef(ctx, "pilot/GH-nonexistent", "")
	if got != "" {
		t.Errorf("ResolveFixContinuationBaseRef() = %q, want \"\" when no fallback sha recorded", got)
	}
}

// newRemoteAndLocalRepo creates a bare "remote" repo and a local repo with an
// initial commit already pushed to it, returning both paths and a combined
// cleanup func. Mirrors the setup in TestRemoteBranchExists_WithRemote.
func newRemoteAndLocalRepo(t *testing.T) (remoteDir, localDir string, cleanup func()) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	remoteDir, err := os.MkdirTemp("", "pilot-git-remote-*")
	if err != nil {
		t.Fatalf("failed to create remote dir: %v", err)
	}
	localDir, err = os.MkdirTemp("", "pilot-git-local-*")
	if err != nil {
		_ = os.RemoveAll(remoteDir)
		t.Fatalf("failed to create local dir: %v", err)
	}

	ctx := context.Background()
	_ = exec.CommandContext(ctx, "git", "-C", remoteDir, "init", "--bare").Run()

	_ = exec.CommandContext(ctx, "git", "-C", localDir, "init").Run()
	_ = exec.CommandContext(ctx, "git", "-C", localDir, "config", "user.email", "test@test.com").Run()
	_ = exec.CommandContext(ctx, "git", "-C", localDir, "config", "user.name", "Test User").Run()
	_ = exec.CommandContext(ctx, "git", "-C", localDir, "remote", "add", "origin", remoteDir).Run()

	_ = os.WriteFile(filepath.Join(localDir, "test.txt"), []byte("initial"), 0644)
	_ = exec.CommandContext(ctx, "git", "-C", localDir, "add", ".").Run()
	_ = exec.CommandContext(ctx, "git", "-C", localDir, "commit", "-m", "initial").Run()

	currentBranch, _ := NewGitOperations(localDir).GetCurrentBranch(ctx)
	_ = exec.CommandContext(ctx, "git", "-C", localDir, "push", "-u", "origin", currentBranch).Run()

	return remoteDir, localDir, func() {
		_ = os.RemoveAll(remoteDir)
		_ = os.RemoveAll(localDir)
	}
}

// initTestRepo creates a temp git repo with a user config and initial commit,
// returning the repo path and a cleanup func.
func initTestRepo(t *testing.T) (string, func()) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init")
	run("config", "user.email", "test@test.com")
	run("config", "user.name", "Test User")

	// Initial commit so HEAD exists.
	_ = os.WriteFile(filepath.Join(dir, "README.md"), []byte("root"), 0644)
	run("add", "README.md")
	run("commit", "-m", "init")
	return dir, func() {} // t.TempDir cleans up automatically
}

// TestIsExcluded covers the isExcluded helper with a table of known cases.
func TestIsExcluded(t *testing.T) {
	cases := []struct {
		path string
		want bool
	}{
		{".agent/tasks/TASK-99.md", true},
		{".claude/settings.json", true},
		{"node_modules/pkg/index.js", true},
		{"node_modules/foo", true},
		{"dist/bundle.js", true},
		{"build/out.o", true},
		{"coverage/lcov.info", true},
		{".cache/foo", true},
		{"package-lock.json", true},
		{"yarn.lock", true},
		{".DS_Store", true},
		{"Thumbs.db", true},
		// prefix must not substring-match
		{".agentless/foo.md", false},
		// regular source files must not be excluded
		{"internal/executor/git.go", false},
		{"cmd/pilot/main.go", false},
		{"README.md", false},
	}
	for _, tc := range cases {
		got := isExcluded(tc.path)
		if got != tc.want {
			t.Errorf("isExcluded(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

// TestCommitScopedStaging runs integration tests against a real temp git repo.
func TestCommitScopedStaging(t *testing.T) {
	dir, _ := initTestRepo(t)
	ctx := context.Background()
	git := NewGitOperations(dir)

	mkdir := func(rel string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(dir, rel), 0755); err != nil {
			t.Fatalf("mkdir %s: %v", rel, err)
		}
	}
	write := func(rel, content string) {
		t.Helper()
		mkdir(filepath.Dir(rel))
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(content), 0644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	t.Run("pure code change commits cleanly", func(t *testing.T) {
		write("internal/foo.go", "package foo")
		sha, err := git.Commit(ctx, "feat: add foo")
		if err != nil {
			t.Fatalf("Commit failed: %v", err)
		}
		if !isValidSHA(sha) {
			t.Errorf("bad SHA: %q", sha)
		}
		// file should be committed (no longer untracked/modified)
		hasChanges, _ := git.HasUncommittedChanges(ctx)
		if hasChanges {
			t.Error("expected clean state after commit")
		}
	})

	t.Run("pure exclude change returns ErrNoStageableChanges", func(t *testing.T) {
		write(".agent/tasks/TASK-99.md", "# draft")
		_, err := git.Commit(ctx, "should not commit")
		if err == nil {
			t.Fatal("expected error, got nil")
		}
		if !errors.Is(err, ErrNoStageableChanges) {
			t.Errorf("expected ErrNoStageableChanges, got: %v", err)
		}
		// excluded file must remain untracked (repo unchanged)
		cmd := exec.Command("git", "status", "--porcelain")
		cmd.Dir = dir
		out, _ := cmd.Output()
		if len(out) == 0 {
			t.Error("expected dirty state; excluded file should still be untracked")
		}
	})

	t.Run("mixed scope commits only code file", func(t *testing.T) {
		// .agent file already exists from previous sub-test; add a new code file.
		write("internal/bar.go", "package bar")
		sha, err := git.Commit(ctx, "feat: add bar")
		if err != nil {
			t.Fatalf("Commit failed: %v", err)
		}
		if !isValidSHA(sha) {
			t.Errorf("bad SHA: %q", sha)
		}
		// .agent/tasks/TASK-99.md should still be untracked
		cmd := exec.Command("git", "ls-files", "--others", "--exclude-standard", ".agent/tasks/TASK-99.md")
		cmd.Dir = dir
		out, _ := cmd.Output()
		if len(out) == 0 {
			t.Error(".agent/tasks/TASK-99.md should remain untracked after mixed-scope commit")
		}
	})

	t.Run("lock file excluded", func(t *testing.T) {
		write("internal/baz.go", "package baz")
		write("package-lock.json", "{}")
		sha, err := git.Commit(ctx, "feat: add baz")
		if err != nil {
			t.Fatalf("Commit failed: %v", err)
		}
		if !isValidSHA(sha) {
			t.Errorf("bad SHA: %q", sha)
		}
		// lock file should remain untracked
		cmd := exec.Command("git", "ls-files", "--others", "--exclude-standard", "package-lock.json")
		cmd.Dir = dir
		out, _ := cmd.Output()
		if len(out) == 0 {
			t.Error("package-lock.json should remain untracked after commit")
		}
	})

	t.Run("nested node_modules excluded", func(t *testing.T) {
		write("internal/qux.go", "package qux")
		write("node_modules/some-pkg/bin.js", "// bin")
		sha, err := git.Commit(ctx, "feat: add qux")
		if err != nil {
			t.Fatalf("Commit failed: %v", err)
		}
		if !isValidSHA(sha) {
			t.Errorf("bad SHA: %q", sha)
		}
		// node_modules entry should remain untracked
		cmd := exec.Command("git", "ls-files", "--others", "--exclude-standard", "node_modules/some-pkg/bin.js")
		cmd.Dir = dir
		out, _ := cmd.Output()
		if len(out) == 0 {
			t.Error("node_modules/some-pkg/bin.js should remain untracked after commit")
		}
	})

	// GH-7136: a rename is two -z entries; the old path has no status prefix
	// and must not reach git add with its first three characters cut.
	t.Run("rename commits the new path", func(t *testing.T) {
		write("internal/oldname.go", "package oldname")
		if _, err := git.Commit(ctx, "feat: add oldname"); err != nil {
			t.Fatalf("Commit failed: %v", err)
		}
		mv := exec.Command("git", "mv", "internal/oldname.go", "internal/newname.go")
		mv.Dir = dir
		if out, err := mv.CombinedOutput(); err != nil {
			t.Fatalf("git mv: %v: %s", err, out)
		}
		if _, err := git.Commit(ctx, "refactor: rename oldname"); err != nil {
			t.Fatalf("Commit failed: %v", err)
		}
		cmd := exec.Command("git", "show", "--name-status", "--format=", "HEAD")
		cmd.Dir = dir
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("git show: %v", err)
		}
		if got := strings.Fields(string(out)); len(got) != 3 || !strings.HasPrefix(got[0], "R") ||
			got[1] != "internal/oldname.go" || got[2] != "internal/newname.go" {
			t.Errorf("HEAD = %q, want the rename of internal/oldname.go to internal/newname.go", out)
		}
	})
}

// TestStripUnindexedMemoryDocs covers GH-4286: a task whose session commits a
// memory doc under .agent/knowledge/memories without indexing it in
// graph.json must have that doc stripped from the branch before push, so the
// PR never trips the Knowledge Graph Drift Gate (scripts/check-graph.py).
func TestStripUnindexedMemoryDocs(t *testing.T) {
	dir, _ := initTestRepo(t)
	ctx := context.Background()
	git := NewGitOperations(dir)

	base, err := git.GetCurrentBranch(ctx)
	if err != nil {
		t.Fatalf("GetCurrentBranch failed: %v", err)
	}

	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatalf("mkdir for %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte(content), 0644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	// A graph.json must exist on the base branch for any of these scenarios to
	// be meaningful: without one there is no drift gate to protect, and the
	// guard intentionally no-ops (see the "no graph.json" case covered by
	// indexedMemoryPaths' fail-open behavior).
	write(".agent/knowledge/graph.json", `{"nodes":{"memories":{}}}`)
	run("add", ".agent/knowledge/graph.json")
	run("commit", "-m", "chore: seed empty graph.json")

	t.Run("strips an unindexed memory doc, keeps code commits", func(t *testing.T) {
		run("checkout", "-b", "pilot/GH-unindexed")

		write("internal/foo.go", "package foo")
		run("add", "internal/foo.go")
		run("commit", "-m", "feat: add foo")

		docRel := ".agent/knowledge/memories/learnings/mem_task_unindexed.md"
		write(docRel, "# a learning the session captured but never indexed")
		run("add", docRel)
		run("commit", "-m", "docs: capture learning")

		stripped, err := git.StripUnindexedMemoryDocs(ctx, base)
		if err != nil {
			t.Fatalf("StripUnindexedMemoryDocs failed: %v", err)
		}
		if len(stripped) != 1 || stripped[0] != docRel {
			t.Fatalf("stripped = %v, want [%s]", stripped, docRel)
		}

		if _, statErr := os.Stat(filepath.Join(dir, docRel)); !os.IsNotExist(statErr) {
			t.Errorf("expected %s removed from working tree, stat err = %v", docRel, statErr)
		}

		// The code commit must survive untouched.
		diffCmd := exec.Command("git", "diff", "--name-only", base+"...HEAD")
		diffCmd.Dir = dir
		out, err := diffCmd.Output()
		if err != nil {
			t.Fatalf("git diff failed: %v", err)
		}
		if !strings.Contains(string(out), "internal/foo.go") {
			t.Errorf("expected internal/foo.go still in branch diff, got: %s", out)
		}
		if strings.Contains(string(out), docRel) {
			t.Errorf("expected %s removed from branch diff, got: %s", docRel, out)
		}
	})

	t.Run("leaves an indexed memory doc alone", func(t *testing.T) {
		run("checkout", base)
		run("checkout", "-b", "pilot/GH-indexed")

		docRel := ".agent/knowledge/memories/learnings/mem_task_indexed.md"
		write(docRel, "# a learning the session captured and indexed")

		graph := fmt.Sprintf(`{"nodes":{"memories":{"mem-test":{"file":%q}}}}`, docRel)
		write(".agent/knowledge/graph.json", graph)

		run("add", docRel, ".agent/knowledge/graph.json")
		run("commit", "-m", "docs: capture and index learning")

		stripped, err := git.StripUnindexedMemoryDocs(ctx, base)
		if err != nil {
			t.Fatalf("StripUnindexedMemoryDocs failed: %v", err)
		}
		if len(stripped) != 0 {
			t.Fatalf("stripped = %v, want none (doc is indexed)", stripped)
		}
		if _, statErr := os.Stat(filepath.Join(dir, docRel)); statErr != nil {
			t.Errorf("expected %s to remain, stat err = %v", docRel, statErr)
		}
	})

	t.Run("no-op when no memory docs were added", func(t *testing.T) {
		run("checkout", base)
		run("checkout", "-b", "pilot/GH-plain")

		write("internal/bar.go", "package bar")
		run("add", "internal/bar.go")
		run("commit", "-m", "feat: add bar")

		stripped, err := git.StripUnindexedMemoryDocs(ctx, base)
		if err != nil {
			t.Fatalf("StripUnindexedMemoryDocs failed: %v", err)
		}
		if len(stripped) != 0 {
			t.Fatalf("stripped = %v, want none", stripped)
		}
	})

	// GH-4496 strike 3 (PR #4495, commit 78870958): a doc whose node is
	// keyed by its slug (current convention: no "file" field at all, just
	// type/summary/concepts) was deleted because the exact-path check found
	// nothing to resolve. The slug fallback must protect it.
	t.Run("leaves a doc indexed only by node-ID slug alone", func(t *testing.T) {
		run("checkout", base)
		run("checkout", "-b", "pilot/GH-slug-indexed")

		docRel := ".agent/knowledge/memories/pitfalls/board-sourced-repo-ignores-labeled-issues.md"
		write(docRel, "# a pitfall indexed by convention, no file field")

		graph := `{"nodes":{"memories":{"board-sourced-repo-ignores-labeled-issues":{"type":"pitfall","summary":"no file field, node id is the slug"}}}}`
		write(".agent/knowledge/graph.json", graph)

		run("add", docRel, ".agent/knowledge/graph.json")
		run("commit", "-m", "docs: capture pitfall, indexed by node id only")

		stripped, err := git.StripUnindexedMemoryDocs(ctx, base)
		if err != nil {
			t.Fatalf("StripUnindexedMemoryDocs failed: %v", err)
		}
		if len(stripped) != 0 {
			t.Fatalf("stripped = %v, want none (doc is indexed by node id)", stripped)
		}
		if _, statErr := os.Stat(filepath.Join(dir, docRel)); statErr != nil {
			t.Errorf("expected %s to remain, stat err = %v", docRel, statErr)
		}
	})

	// GH-4496: a doc referenced only via concept_index (no matching node ID
	// or file/path field at all) must still be protected — the strip pass
	// must never delete a doc whose slug appears ANYWHERE in the graph.
	t.Run("leaves a doc indexed only via concept_index alone", func(t *testing.T) {
		run("checkout", base)
		run("checkout", "-b", "pilot/GH-concept-indexed")

		docRel := ".agent/knowledge/memories/pitfalls/mem_task_concept_only.md"
		write(docRel, "# a pitfall referenced only from concept_index")

		graph := `{"nodes":{"memories":{"mem-other":{"file":".agent/knowledge/memories/pitfalls/unrelated.md"}}},` +
			`"concept_index":{"poller":["mem_task_concept_only"]}}`
		write(".agent/knowledge/graph.json", graph)

		run("add", docRel, ".agent/knowledge/graph.json")
		run("commit", "-m", "docs: capture pitfall, indexed via concept_index only")

		stripped, err := git.StripUnindexedMemoryDocs(ctx, base)
		if err != nil {
			t.Fatalf("StripUnindexedMemoryDocs failed: %v", err)
		}
		if len(stripped) != 0 {
			t.Fatalf("stripped = %v, want none (doc is indexed via concept_index)", stripped)
		}
		if _, statErr := os.Stat(filepath.Join(dir, docRel)); statErr != nil {
			t.Errorf("expected %s to remain, stat err = %v", docRel, statErr)
		}
	})
}

// TestRestoreDeletedIndexedMemoryDocs covers GH-4398: the restore leg of the
// GH-4387 protected-memory guard. A session that deletes a memory doc still
// referenced by .agent/knowledge/graph.json must have that file restored via
// `git checkout <base> -- <path>` and staged into a follow-up commit, so the
// PR never trips the Knowledge Graph Drift Gate; deleting a genuinely
// unindexed doc must remain allowed.
func TestRestoreDeletedIndexedMemoryDocs(t *testing.T) {
	dir, _ := initTestRepo(t)
	ctx := context.Background()
	git := NewGitOperations(dir)

	base, err := git.GetCurrentBranch(ctx)
	if err != nil {
		t.Fatalf("GetCurrentBranch failed: %v", err)
	}

	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatalf("mkdir for %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte(content), 0644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	t.Run("restores an indexed memory doc deleted via the file key", func(t *testing.T) {
		docRel := ".agent/knowledge/memories/pitfalls/mem_task_indexed.md"
		graph := fmt.Sprintf(`{"nodes":{"memories":{"mem-restore-1":{"file":%q}}}}`, docRel)
		write(docRel, "# an indexed pitfall the branch base already carries")
		write(".agent/knowledge/graph.json", graph)
		run("add", docRel, ".agent/knowledge/graph.json")
		run("commit", "-m", "chore: seed indexed memory doc on base")
		base2, err := git.GetCurrentBranch(ctx)
		if err != nil {
			t.Fatalf("GetCurrentBranch failed: %v", err)
		}

		run("checkout", "-b", "pilot/GH-restore-indexed")
		run("rm", docRel)
		run("commit", "-m", "chore(memory): strip what looked like an unused doc")

		if _, statErr := os.Stat(filepath.Join(dir, docRel)); !os.IsNotExist(statErr) {
			t.Fatalf("expected %s deleted before restore, stat err = %v", docRel, statErr)
		}

		restored, err := git.RestoreDeletedIndexedMemoryDocs(ctx, base2)
		if err != nil {
			t.Fatalf("RestoreDeletedIndexedMemoryDocs failed: %v", err)
		}
		if len(restored) != 1 || restored[0].Path != docRel || restored[0].NodeID != "mem-restore-1" {
			t.Fatalf("restored = %+v, want [{%s mem-restore-1}]", restored, docRel)
		}

		content, statErr := os.ReadFile(filepath.Join(dir, docRel))
		if statErr != nil {
			t.Fatalf("expected %s restored to disk, err = %v", docRel, statErr)
		}
		if string(content) != "# an indexed pitfall the branch base already carries" {
			t.Errorf("restored content = %q, want original base content", content)
		}

		// The restoration must be committed so it rides the same PR/branch.
		hasChanges, err := git.HasUncommittedChanges(ctx)
		if err != nil {
			t.Fatalf("HasUncommittedChanges failed: %v", err)
		}
		if hasChanges {
			t.Error("expected restoration committed, working tree still dirty")
		}
		diffCmd := exec.Command("git", "diff", "--name-only", base2+"...HEAD")
		diffCmd.Dir = dir
		out, err := diffCmd.Output()
		if err != nil {
			t.Fatalf("git diff failed: %v", err)
		}
		if strings.Contains(string(out), docRel) {
			t.Errorf("expected %s to have zero net diff vs base after restore, got: %s", docRel, out)
		}
	})

	t.Run("leaves a genuinely unindexed memory doc deletion alone", func(t *testing.T) {
		run("checkout", base)
		docRel := ".agent/knowledge/memories/learnings/mem_task_unindexed.md"
		write(docRel, "# never indexed")
		write(".agent/knowledge/graph.json", `{"nodes":{"memories":{}}}`)
		run("add", docRel, ".agent/knowledge/graph.json")
		run("commit", "-m", "chore: seed unindexed memory doc on base")
		base3, err := git.GetCurrentBranch(ctx)
		if err != nil {
			t.Fatalf("GetCurrentBranch failed: %v", err)
		}

		run("checkout", "-b", "pilot/GH-restore-unindexed")
		run("rm", docRel)
		run("commit", "-m", "chore(memory): strip unindexed doc")

		restored, err := git.RestoreDeletedIndexedMemoryDocs(ctx, base3)
		if err != nil {
			t.Fatalf("RestoreDeletedIndexedMemoryDocs failed: %v", err)
		}
		if len(restored) != 0 {
			t.Fatalf("restored = %v, want none (doc was never indexed)", restored)
		}
		if _, statErr := os.Stat(filepath.Join(dir, docRel)); !os.IsNotExist(statErr) {
			t.Errorf("expected %s to remain deleted, stat err = %v", docRel, statErr)
		}
	})

	t.Run("protects a legacy path-key node", func(t *testing.T) {
		run("checkout", base)
		docRel := ".agent/knowledge/memories/pitfalls/mem_task_legacy.md"
		write(docRel, "# indexed via the legacy path key")
		write(".agent/knowledge/graph.json", `{"nodes":{"memories":{"mem-legacy-1":{"path":"memories/pitfalls/mem_task_legacy.md"}}}}`)
		run("add", docRel, ".agent/knowledge/graph.json")
		run("commit", "-m", "chore: seed legacy-path-indexed memory doc on base")
		base4, err := git.GetCurrentBranch(ctx)
		if err != nil {
			t.Fatalf("GetCurrentBranch failed: %v", err)
		}

		run("checkout", "-b", "pilot/GH-restore-legacy")
		run("rm", docRel)
		run("commit", "-m", "chore(memory): strip legacy-indexed doc")

		restored, err := git.RestoreDeletedIndexedMemoryDocs(ctx, base4)
		if err != nil {
			t.Fatalf("RestoreDeletedIndexedMemoryDocs failed: %v", err)
		}
		if len(restored) != 1 || restored[0].Path != docRel || restored[0].NodeID != "mem-legacy-1" {
			t.Fatalf("restored = %+v, want [{%s mem-legacy-1}]", restored, docRel)
		}
		if _, statErr := os.Stat(filepath.Join(dir, docRel)); statErr != nil {
			t.Errorf("expected %s restored to disk, err = %v", docRel, statErr)
		}
	})

	t.Run("no-op when graph.json is absent at base", func(t *testing.T) {
		noGraphDir := t.TempDir()
		runIn := func(args ...string) {
			t.Helper()
			cmd := exec.Command("git", args...)
			cmd.Dir = noGraphDir
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("git %v: %v\n%s", args, err, out)
			}
		}
		writeIn := func(rel, content string) {
			t.Helper()
			full := filepath.Join(noGraphDir, rel)
			if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
				t.Fatalf("mkdir for %s: %v", rel, err)
			}
			if err := os.WriteFile(full, []byte(content), 0644); err != nil {
				t.Fatalf("write %s: %v", rel, err)
			}
		}

		runIn("init")
		runIn("config", "user.email", "test@test.com")
		runIn("config", "user.name", "Test User")
		docRel := ".agent/knowledge/memories/pitfalls/mem_task_no_graph.md"
		writeIn(docRel, "# no graph.json in this project")
		runIn("add", docRel)
		runIn("commit", "-m", "chore: seed doc, no graph.json")
		noGraphGit := NewGitOperations(noGraphDir)
		noGraphBase, err := noGraphGit.GetCurrentBranch(ctx)
		if err != nil {
			t.Fatalf("GetCurrentBranch failed: %v", err)
		}

		runIn("checkout", "-b", "pilot/GH-restore-no-graph")
		runIn("rm", docRel)
		runIn("commit", "-m", "chore(memory): strip doc, no graph.json to protect")

		restored, err := noGraphGit.RestoreDeletedIndexedMemoryDocs(ctx, noGraphBase)
		if err != nil {
			t.Fatalf("RestoreDeletedIndexedMemoryDocs failed: %v", err)
		}
		if len(restored) != 0 {
			t.Fatalf("restored = %v, want none (no graph.json to protect)", restored)
		}
	})
}

// TestEnforceMemoryDocDeletionGuard covers GH-4496's hard-veto guard: run
// AFTER StripUnindexedMemoryDocs/RestoreDeletedIndexedMemoryDocs, it must
// refuse (return an error) any net deletion, relative to baseBranch, of a
// .agent/knowledge/memories/**.md file that WAS graph-indexed on baseBranch
// — unless the task explicitly targets memory files. It deliberately checks
// baseBranch's graph.json rather than HEAD's: strikes 1-2 of the TASK-410
// series (GH-4484, GH-4489) deleted the doc AND its graph.json node
// together, so an indexed check against the current tree would see nothing
// dangling and miss it. Deleting a doc that was never indexed on baseBranch
// either must remain allowed (see
// TestFinalizeDecomposedParentPR_AllowsDeletingUnindexedMemoryDoc) — this
// guard protects existing knowledge, it doesn't ban all memory-doc
// deletions outright.
func TestEnforceMemoryDocDeletionGuard(t *testing.T) {
	dir, _ := initTestRepo(t)
	ctx := context.Background()
	git := NewGitOperations(dir)

	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	write := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatalf("mkdir for %s: %v", rel, err)
		}
		if err := os.WriteFile(full, []byte(content), 0644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}

	docRel := ".agent/knowledge/memories/pitfalls/mem_task_preexisting.md"
	write(docRel, "# a pre-existing, indexed doc on base")
	write(".agent/knowledge/graph.json", `{"nodes":{"memories":{"mem-preexisting":{"file":"`+docRel+`"}}}}`)
	run("add", docRel, ".agent/knowledge/graph.json")
	run("commit", "-m", "chore: seed pre-existing indexed doc on base")
	base, err := git.GetCurrentBranch(ctx)
	if err != nil {
		t.Fatalf("GetCurrentBranch failed: %v", err)
	}

	t.Run("vetoes a deletion when the task does not target memory files", func(t *testing.T) {
		run("checkout", "-b", "pilot/GH-veto-deny")
		run("rm", docRel)
		// Strikes 1-2 shape: the node is removed from graph.json in the same
		// commit that deletes the file, so a HEAD-relative indexed check
		// would find nothing dangling. The guard must still catch this by
		// checking baseBranch's graph.json.
		write(".agent/knowledge/graph.json", `{"nodes":{"memories":{}}}`)
		run("add", ".agent/knowledge/graph.json")
		run("commit", "-m", "feat: unrelated change that also deleted a memory doc + its node")

		vetoed, err := git.EnforceMemoryDocDeletionGuard(ctx, base, false)
		if err == nil {
			t.Fatal("expected EnforceMemoryDocDeletionGuard to veto the deletion, got nil error")
		}
		if !errors.Is(err, ErrMemoryDocDeletionVetoed) {
			t.Errorf("expected ErrMemoryDocDeletionVetoed, got: %v", err)
		}
		if len(vetoed) != 1 || vetoed[0] != docRel {
			t.Fatalf("vetoed = %v, want [%s]", vetoed, docRel)
		}
	})

	t.Run("allows the deletion when the task explicitly targets memory files", func(t *testing.T) {
		run("checkout", base)
		run("checkout", "-b", "pilot/GH-veto-allow")
		run("rm", docRel)
		write(".agent/knowledge/graph.json", `{"nodes":{"memories":{}}}`)
		run("add", ".agent/knowledge/graph.json")
		run("commit", "-m", "chore(memory): intentionally remove a stale doc")

		vetoed, err := git.EnforceMemoryDocDeletionGuard(ctx, base, true)
		if err != nil {
			t.Fatalf("expected no veto when allowMemoryChanges=true, got: %v", err)
		}
		if len(vetoed) != 0 {
			t.Fatalf("vetoed = %v, want none", vetoed)
		}
	})

	t.Run("allows a deletion of a doc that was never indexed on base", func(t *testing.T) {
		run("checkout", base)
		run("checkout", "-b", "pilot/GH-veto-unindexed")
		unindexedRel := ".agent/knowledge/memories/pitfalls/mem_task_unindexed.md"
		write(unindexedRel, "# never indexed")
		run("add", unindexedRel)
		run("commit", "-m", "chore: seed an unindexed doc")
		run("rm", unindexedRel)
		run("commit", "-m", "feat: unrelated change that deletes an unindexed doc")

		vetoed, err := git.EnforceMemoryDocDeletionGuard(ctx, base, false)
		if err != nil {
			t.Fatalf("expected no veto for a doc never indexed on base, got: %v", err)
		}
		if len(vetoed) != 0 {
			t.Fatalf("vetoed = %v, want none", vetoed)
		}
	})

	t.Run("no-op when no memory docs were deleted", func(t *testing.T) {
		run("checkout", base)
		run("checkout", "-b", "pilot/GH-veto-noop")
		write("internal/qux.go", "package qux")
		run("add", "internal/qux.go")
		run("commit", "-m", "feat: add qux")

		vetoed, err := git.EnforceMemoryDocDeletionGuard(ctx, base, false)
		if err != nil {
			t.Fatalf("expected no veto, got: %v", err)
		}
		if len(vetoed) != 0 {
			t.Fatalf("vetoed = %v, want none", vetoed)
		}
	})
}

// TestTaskExplicitlyTargetsMemoryFiles covers the keyword heuristic that
// scopes EnforceMemoryDocDeletionGuard's veto (GH-4496): a task whose title
// or description mentions the memory-doc/knowledge-graph system should not
// have its memory-doc deletions vetoed.
func TestTaskExplicitlyTargetsMemoryFiles(t *testing.T) {
	cases := []struct {
		name string
		task *Task
		want bool
	}{
		{"nil task", nil, false},
		{"unrelated task", &Task{Title: "fix: dashboard queue card status", Description: "reconcile stuck cards"}, false},
		{"title mentions memory doc", &Task{Title: "fix(memory): strip unindexed memory doc pass"}, true},
		{"description mentions knowledge graph", &Task{Title: "chore", Description: "clean up the Knowledge Graph Drift Gate"}, true},
		{"description mentions graph.json path", &Task{Title: "chore", Description: "touches .agent/knowledge/memories/pitfalls"}, true},
		{"case-insensitive match", &Task{Title: "Chore: tidy GRAPH.JSON"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := taskExplicitlyTargetsMemoryFiles(tc.task); got != tc.want {
				t.Errorf("taskExplicitlyTargetsMemoryFiles(%+v) = %v, want %v", tc.task, got, tc.want)
			}
		})
	}
}

// TestCreateRecoveryRef verifies GH-3785's recovery-ref mechanism: a commit
// pinned under refs/pilot-recovery/<taskID> resolves to the expected sha,
// survives being looked up independent of any branch, and sanitizes the
// task ID into a safe ref path.
func TestCreateRecoveryRef(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	tmpDir, err := os.MkdirTemp("", "pilot-git-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	ctx := context.Background()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "init").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "config", "user.email", "test@test.com").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "config", "user.name", "Test User").Run()
	_ = os.WriteFile(filepath.Join(tmpDir, "test.txt"), []byte("initial"), 0644)
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "add", ".").Run()
	_ = exec.CommandContext(ctx, "git", "-C", tmpDir, "commit", "-m", "initial").Run()

	headSHA, err := exec.CommandContext(ctx, "git", "-C", tmpDir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatalf("failed to resolve HEAD: %v", err)
	}
	wantSHA := trimNewline(string(headSHA))

	git := NewGitOperations(tmpDir)

	t.Run("pins HEAD under a stable ref name", func(t *testing.T) {
		refName, err := git.CreateRecoveryRef(ctx, "GH-3764", "HEAD")
		if err != nil {
			t.Fatalf("CreateRecoveryRef failed: %v", err)
		}
		if refName != "refs/pilot-recovery/GH-3764" {
			t.Errorf("refName = %q, want refs/pilot-recovery/GH-3764", refName)
		}

		resolved, err := exec.CommandContext(ctx, "git", "-C", tmpDir, "rev-parse", refName).Output()
		if err != nil {
			t.Fatalf("recovery ref did not resolve: %v", err)
		}
		if trimNewline(string(resolved)) != wantSHA {
			t.Errorf("recovery ref resolved to %q, want %q", trimNewline(string(resolved)), wantSHA)
		}
	})

	t.Run("sanitizes unsafe task IDs", func(t *testing.T) {
		refName, err := git.CreateRecoveryRef(ctx, "weird/task id!", "HEAD")
		if err != nil {
			t.Fatalf("CreateRecoveryRef failed: %v", err)
		}
		if strings.ContainsAny(refName, " !") {
			t.Errorf("refName not sanitized: %q", refName)
		}
	})

	t.Run("defaults empty fromRef to HEAD", func(t *testing.T) {
		refName, err := git.CreateRecoveryRef(ctx, "GH-9000", "")
		if err != nil {
			t.Fatalf("CreateRecoveryRef failed: %v", err)
		}
		resolved, err := exec.CommandContext(ctx, "git", "-C", tmpDir, "rev-parse", refName).Output()
		if err != nil {
			t.Fatalf("recovery ref did not resolve: %v", err)
		}
		if trimNewline(string(resolved)) != wantSHA {
			t.Errorf("recovery ref resolved to %q, want %q", trimNewline(string(resolved)), wantSHA)
		}
	})

	t.Run("fails cleanly on invalid fromRef", func(t *testing.T) {
		_, err := git.CreateRecoveryRef(ctx, "GH-9001", "refs/heads/does-not-exist")
		if err == nil {
			t.Fatal("expected error for nonexistent fromRef, got nil")
		}
		if !strings.Contains(err.Error(), "failed to create recovery ref") {
			t.Errorf("error missing context: %v", err)
		}
	})
}

func trimNewline(s string) string {
	return strings.TrimRight(s, "\n")
}

// TestGetDiffStats covers GitOperations.GetDiffStats against real temp repos
// (init, commit base, push so origin/<base> exists, commit changes on a branch).
func TestGetDiffStats(t *testing.T) {
	tests := []struct {
		name        string
		baseFiles   map[string]string // committed on main and pushed to origin
		branchFiles map[string]string // written and committed on the task branch
		baseBranch  string
		wantFiles   []string
		wantAdded   int
		wantRemoved int
		wantErr     bool
	}{
		{
			name:        "added only",
			branchFiles: map[string]string{"a.txt": "one\ntwo\nthree\n"},
			baseBranch:  "main",
			wantFiles:   []string{"a.txt"},
			wantAdded:   3,
		},
		{
			name:        "added and removed",
			baseFiles:   map[string]string{"a.txt": "one\ntwo\nthree\nfour\n"},
			branchFiles: map[string]string{"a.txt": "one\nTWO\nthree\n"},
			baseBranch:  "main",
			wantFiles:   []string{"a.txt"},
			wantAdded:   1,
			wantRemoved: 2,
		},
		{
			name:        "multiple files",
			baseFiles:   map[string]string{"a.txt": "x\ny\n"},
			branchFiles: map[string]string{"a.txt": "x\n", "b.txt": "1\n2\n", "c.txt": "z\n"},
			baseBranch:  "main",
			wantFiles:   []string{"a.txt", "b.txt", "c.txt"},
			wantAdded:   3,
			wantRemoved: 1,
		},
		{
			name:        "binary line dropped",
			branchFiles: map[string]string{"a.txt": "one\ntwo\n", "bin.dat": "\x00\x01\x02\x03"},
			baseBranch:  "main",
			wantFiles:   []string{"a.txt"},
			wantAdded:   2,
		},
		{
			name:       "empty diff",
			baseBranch: "main",
		},
		{
			name:        "missing origin ref returns error",
			branchFiles: map[string]string{"a.txt": "one\n"},
			baseBranch:  "does-not-exist",
			wantErr:     true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir, _ := setupFreshnessRepo(t)
			commitFiles := func(msg string, files map[string]string) {
				for name, content := range files {
					if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
						t.Fatalf("write %s: %v", name, err)
					}
				}
				runGit(t, dir, "add", "-A")
				runGit(t, dir, "commit", "-m", msg)
			}
			if len(tt.baseFiles) > 0 {
				commitFiles("base", tt.baseFiles)
				runGit(t, dir, "push", "origin", "main")
			}
			runGit(t, dir, "checkout", "-b", "pilot/GH-diffstats")
			if len(tt.branchFiles) > 0 {
				commitFiles("branch work", tt.branchFiles)
			}

			diff, err := NewGitOperations(dir).GetDiffStats(context.Background(), tt.baseBranch)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("expected error, got diff %+v", diff)
				}
				return
			}
			if err != nil {
				t.Fatalf("GetDiffStats: %v", err)
			}
			if strings.Join(diff.Files, ",") != strings.Join(tt.wantFiles, ",") {
				t.Errorf("Files = %v, want %v", diff.Files, tt.wantFiles)
			}
			if diff.Added != tt.wantAdded {
				t.Errorf("Added = %d, want %d", diff.Added, tt.wantAdded)
			}
			if diff.Removed != tt.wantRemoved {
				t.Errorf("Removed = %d, want %d", diff.Removed, tt.wantRemoved)
			}
		})
	}
}

func TestStripAnthropicCoAuthor(t *testing.T) {
	if testing.Short() {
		t.Skip("end-to-end: real git/gh, skipped under -short")
	}
	gitOut := func(t *testing.T, dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	commitWith := func(t *testing.T, dir, msg string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "f.txt"), []byte(msg), 0644); err != nil {
			t.Fatal(err)
		}
		gitOut(t, dir, "add", "f.txt")
		gitOut(t, dir, "commit", "-m", msg)
	}

	t.Run("trailer is amended, tree unchanged", func(t *testing.T) {
		dir, _ := initTestRepo(t)
		commitWith(t, dir, "feat(x): add thing\n\nbody line\n\nCo-Authored-By: Claude Sonnet 5.5 <noreply@anthropic.com>")
		treeBefore := gitOut(t, dir, "rev-parse", "HEAD^{tree}")
		parentBefore := gitOut(t, dir, "rev-parse", "HEAD^")

		stripped, err := NewGitOperations(dir).StripAnthropicCoAuthor(context.Background())
		if err != nil || !stripped {
			t.Fatalf("stripped=%v err=%v, want true,nil", stripped, err)
		}
		msg := gitOut(t, dir, "log", "-1", "--format=%B")
		if strings.Contains(strings.ToLower(msg), "co-authored-by") || strings.Contains(msg, "anthropic") {
			t.Errorf("trailer still present: %q", msg)
		}
		if want := "feat(x): add thing\n\nbody line"; msg != want {
			t.Errorf("message = %q, want %q", msg, want)
		}
		if got := gitOut(t, dir, "rev-parse", "HEAD^{tree}"); got != treeBefore {
			t.Errorf("tree changed: %s -> %s", treeBefore, got)
		}
		if got := gitOut(t, dir, "rev-parse", "HEAD^"); got != parentBefore {
			t.Errorf("parent changed: %s -> %s", parentBefore, got)
		}
	})

	t.Run("staged changes are not swept into the amend", func(t *testing.T) {
		dir, _ := initTestRepo(t)
		commitWith(t, dir, "fix(x): y\n\nCo-Authored-By: Claude <noreply@anthropic.com>")
		treeBefore := gitOut(t, dir, "rev-parse", "HEAD^{tree}")
		if err := os.WriteFile(filepath.Join(dir, "staged.txt"), []byte("s"), 0644); err != nil {
			t.Fatal(err)
		}
		gitOut(t, dir, "add", "staged.txt")
		if _, err := NewGitOperations(dir).StripAnthropicCoAuthor(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := gitOut(t, dir, "rev-parse", "HEAD^{tree}"); got != treeBefore {
			t.Errorf("tree changed: %s -> %s", treeBefore, got)
		}
	})

	t.Run("multi-commit branch: older commits are rewritten message-only", func(t *testing.T) {
		_, dir, cleanup := newRemoteAndLocalRepo(t)
		defer cleanup()
		gitOut(t, dir, "checkout", "-b", "pilot/GH-multi")
		trailer := "\n\nCo-Authored-By: Claude Sonnet 5.5 <noreply@anthropic.com>"
		commitWith(t, dir, "feat(a): one"+trailer)
		commitWith(t, dir, "feat(b): two, no trailer")
		commitWith(t, dir, "feat(c): three"+trailer)
		commitWith(t, dir, "feat(d): four, no trailer")
		treesBefore := gitOut(t, dir, "log", "--format=%T", "-4")
		authorsBefore := gitOut(t, dir, "log", "--format=%an|%ae|%ad", "--date=raw", "-4")

		shas, err := NewGitOperations(dir).StripAnthropicCoAuthorRange(context.Background())
		if err != nil || len(shas) != 2 {
			t.Fatalf("shas=%v err=%v, want 2 rewritten shas", shas, err)
		}
		all := gitOut(t, dir, "log", "--format=%B", "-4")
		if strings.Contains(strings.ToLower(all), "anthropic") || strings.Contains(strings.ToLower(all), "co-authored-by") {
			t.Errorf("trailer still reachable on branch: %q", all)
		}
		if got := gitOut(t, dir, "log", "--format=%T", "-4"); got != treesBefore {
			t.Errorf("tree hashes changed:\n%s\nwant\n%s", got, treesBefore)
		}
		if got := gitOut(t, dir, "log", "--format=%an|%ae|%ad", "--date=raw", "-4"); got != authorsBefore {
			t.Errorf("author identity/date changed:\n%s\nwant\n%s", got, authorsBefore)
		}
		if got := gitOut(t, dir, "log", "--format=%s", "-4"); got != "feat(d): four, no trailer\nfeat(c): three\nfeat(b): two, no trailer\nfeat(a): one" {
			t.Errorf("subjects/order = %q", got)
		}
		if got := gitOut(t, dir, "branch", "--show-current"); got != "pilot/GH-multi" {
			t.Errorf("branch = %q, want pilot/GH-multi", got)
		}
		if st := gitOut(t, dir, "status", "--porcelain"); st != "" {
			t.Errorf("working tree dirty after rewrite: %q", st)
		}
	})

	t.Run("commit without trailer is untouched", func(t *testing.T) {
		dir, _ := initTestRepo(t)
		commitWith(t, dir, "fix(x): plain\n\nCo-Authored-By: Human <human@example.com>")
		shaBefore := gitOut(t, dir, "rev-parse", "HEAD")

		stripped, err := NewGitOperations(dir).StripAnthropicCoAuthor(context.Background())
		if err != nil || stripped {
			t.Fatalf("stripped=%v err=%v, want false,nil", stripped, err)
		}
		if got := gitOut(t, dir, "rev-parse", "HEAD"); got != shaBefore {
			t.Errorf("HEAD changed: %s -> %s", shaBefore, got)
		}
	})

	const trailer = "\n\nCo-Authored-By: Claude Sonnet 5.5 <noreply@anthropic.com>"
	commitFile := func(t *testing.T, dir, name, msg string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(msg), 0644); err != nil {
			t.Fatal(err)
		}
		gitOut(t, dir, "add", name)
		gitOut(t, dir, "commit", "-m", msg)
	}

	// GH-5731: two lines of history in the unpublished range, every commit in
	// the same second, so only --topo-order guarantees parents are rewritten
	// before their children.
	t.Run("merge commit: two lines are rewritten in topo order", func(t *testing.T) {
		_, dir, cleanup := newRemoteAndLocalRepo(t)
		defer cleanup()
		t.Setenv("GIT_AUTHOR_DATE", "2026-01-01T00:00:00Z")
		t.Setenv("GIT_COMMITTER_DATE", "2026-01-01T00:00:00Z")
		gitOut(t, dir, "checkout", "-b", "pilot/GH-merge")

		// HEAD's first parent is the epic-two line, so plain rev-list pops
		// "epic one" after "child two" but before "child one" is re-parented.
		commitFile(t, dir, "epic1.txt", "feat: epic one"+trailer)
		epicOne := gitOut(t, dir, "rev-parse", "HEAD")
		commitFile(t, dir, "epic2.txt", "feat: epic two")
		gitOut(t, dir, "checkout", "-b", "side", epicOne)
		commitFile(t, dir, "child1.txt", "feat: child one"+trailer)
		commitFile(t, dir, "child2.txt", "feat: child two")
		gitOut(t, dir, "checkout", "pilot/GH-merge")
		gitOut(t, dir, "merge", "--no-ff", "-m", "merge side", "side")
		gitOut(t, dir, "branch", "-D", "side")

		countBefore := gitOut(t, dir, "rev-list", "--count", "HEAD")
		treesBefore := gitOut(t, dir, "log", "--format=%T", "--topo-order")

		shas, err := NewGitOperations(dir).StripAnthropicCoAuthorRange(context.Background())
		if err != nil || len(shas) != 2 {
			t.Fatalf("shas=%v err=%v, want 2 rewritten shas", shas, err)
		}
		if got := gitOut(t, dir, "rev-list", "--count", "HEAD"); got != countBefore {
			t.Errorf("commit count = %s, want %s (history duplicated)", got, countBefore)
		}
		if all := gitOut(t, dir, "log", "--format=%B", "HEAD"); strings.Contains(all, "@anthropic.com") {
			t.Errorf("trailer still reachable from HEAD: %q", all)
		}
		if got := gitOut(t, dir, "log", "--format=%T", "--topo-order"); got != treesBefore {
			t.Errorf("tree hashes changed:\n%s\nwant\n%s", got, treesBefore)
		}
		if parents := strings.Fields(gitOut(t, dir, "rev-list", "--parents", "-n", "1", "HEAD")); len(parents) != 3 {
			t.Errorf("HEAD has %d parents, want 2 (merge commit lost): %v", len(parents)-1, parents)
		}
	})

	// GH-5731: the default branch (develop) cannot be resolved — no
	// origin/HEAD symbolic ref and no main/master — so the range must still
	// cover the whole unpublished branch, not HEAD alone.
	t.Run("default branch unresolvable: unpublished branch is still stripped", func(t *testing.T) {
		_, dir, cleanup := newRemoteAndLocalRepo(t)
		defer cleanup()
		orig := gitOut(t, dir, "branch", "--show-current")
		gitOut(t, dir, "branch", "-m", "develop")
		gitOut(t, dir, "push", "-u", "origin", "develop")
		gitOut(t, dir, "update-ref", "-d", "refs/remotes/origin/"+orig)
		if out, err := exec.Command("git", "-C", dir, "symbolic-ref", "refs/remotes/origin/HEAD").CombinedOutput(); err == nil {
			t.Fatalf("origin/HEAD unexpectedly set: %s", out)
		}
		if _, err := NewGitOperations(dir).GetDefaultBranch(context.Background()); err == nil {
			t.Fatal("GetDefaultBranch resolved; test needs it to fail")
		}

		gitOut(t, dir, "checkout", "-b", "pilot/GH-develop")
		commitFile(t, dir, "one.txt", "feat: one"+trailer)
		commitFile(t, dir, "two.txt", "feat: two")

		shas, err := NewGitOperations(dir).StripAnthropicCoAuthorRange(context.Background())
		if err != nil || len(shas) != 1 {
			t.Fatalf("shas=%v err=%v, want 1 rewritten sha", shas, err)
		}
		if all := gitOut(t, dir, "log", "--format=%B", "HEAD"); strings.Contains(all, "@anthropic.com") {
			t.Errorf("trailer survived: %q", all)
		}
		if got := gitOut(t, dir, "log", "--format=%s", "-2"); got != "feat: two\nfeat: one" {
			t.Errorf("subjects/order = %q", got)
		}
	})

	// GH-5731: a commit already published on a second origin ref (an epic
	// branch) and reachable from HEAD must not be rewritten, or the push
	// would no longer fast-forward from it.
	t.Run("epic child: commit published on another origin ref is not rewritten", func(t *testing.T) {
		remoteDir, dir, cleanup := newRemoteAndLocalRepo(t)
		defer cleanup()
		gitOut(t, dir, "checkout", "-b", "pilot/epic-1")
		commitFile(t, dir, "epic.txt", "feat: epic base"+trailer)
		epicSHA := gitOut(t, dir, "rev-parse", "HEAD")
		gitOut(t, dir, "push", "origin", "pilot/epic-1")

		const child = "pilot/GH-epic-child"
		gitOut(t, dir, "checkout", "-b", child)
		commitFile(t, dir, "child.txt", "feat: child"+trailer)
		commitFile(t, dir, "child2.txt", "feat: child two"+trailer)

		if err := NewGitOperations(dir).Push(context.Background(), child, "GH-epic-child"); err != nil {
			t.Fatalf("Push: %v", err)
		}
		if got := gitOut(t, dir, "rev-parse", "origin/pilot/epic-1"); got != epicSHA {
			t.Errorf("origin epic ref moved: %s -> %s", epicSHA, got)
		}
		if err := exec.Command("git", "-C", dir, "merge-base", "--is-ancestor", epicSHA, "HEAD").Run(); err != nil {
			t.Errorf("epic commit %s no longer an ancestor of HEAD: %v", epicSHA, err)
		}
		if msg := gitOut(t, dir, "log", "-1", "--format=%B", epicSHA); !strings.Contains(msg, "@anthropic.com") {
			t.Errorf("published epic commit was rewritten: %q", msg)
		}
		out, err := exec.Command("git", "--git-dir", remoteDir, "log", "--format=%B", "-2", child).CombinedOutput()
		if err != nil {
			t.Fatalf("remote log: %v\n%s", err, out)
		}
		if strings.Contains(string(out), "@anthropic.com") {
			t.Errorf("unpublished child commits still carry the trailer: %q", out)
		}
	})

	// GH-5738: with no ref under refs/remotes/origin/, `--not --remotes=origin`
	// excludes nothing; the strip must stay HEAD-only and warn instead of
	// rewriting the whole history back to the root.
	headOnlyWithWarn := func(t *testing.T, dir string) {
		t.Helper()
		commitFile(t, dir, "one.txt", "feat: one"+trailer)
		commitFile(t, dir, "two.txt", "feat: two, no trailer")
		commitFile(t, dir, "three.txt", "feat: three"+trailer)
		oldest := gitOut(t, dir, "rev-parse", "HEAD~2")
		parentBefore := gitOut(t, dir, "rev-parse", "HEAD^")

		var buf bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
		t.Cleanup(func() { slog.SetDefault(prev) })

		NewGitOperations(dir).stripCoAuthorBeforePush(context.Background(), "pilot/GH-noorigin", "GH-5738")

		if got := gitOut(t, dir, "rev-parse", "HEAD^"); got != parentBefore {
			t.Errorf("HEAD's parent changed: %s -> %s (history rewritten beyond HEAD)", parentBefore, got)
		}
		if msg := gitOut(t, dir, "log", "-1", "--format=%B", oldest); !strings.Contains(msg, "@anthropic.com") {
			t.Errorf("older commit was rewritten: %q", msg)
		}
		if msg := gitOut(t, dir, "log", "-1", "--format=%B", "HEAD"); strings.Contains(msg, "@anthropic.com") {
			t.Errorf("HEAD still carries the trailer: %q", msg)
		}
		if n := gitOut(t, dir, "rev-list", "--count", "HEAD"); n != "4" {
			t.Errorf("commit count = %s, want 4", n)
		}
		log := buf.String()
		for _, want := range []string{"task_id=GH-5738", "branch=pilot/GH-noorigin", `reason="no origin refs; co-author strip limited to HEAD"`} {
			if !strings.Contains(log, want) {
				t.Errorf("log missing %q:\n%s", want, log)
			}
		}
	}

	t.Run("no remote: strip stays HEAD-only and warns", func(t *testing.T) {
		dir, _ := initTestRepo(t)
		headOnlyWithWarn(t, dir)
	})

	t.Run("only a non-origin remote: strip stays HEAD-only and warns", func(t *testing.T) {
		remoteDir, dir, cleanup := newRemoteAndLocalRepo(t)
		defer cleanup()
		gitOut(t, dir, "remote", "rename", "origin", "upstream")
		gitOut(t, dir, "remote", "set-url", "upstream", remoteDir)
		if out := gitOut(t, dir, "for-each-ref", "refs/remotes/origin/"); out != "" {
			t.Fatalf("origin refs unexpectedly present: %q", out)
		}
		headOnlyWithWarn(t, dir)
	})
}

// TestPush_StripsAnthropicCoAuthorFromWholeBranch pins the wiring (GH-5719):
// Push must strip the trailer from every new commit, not just HEAD, before the
// commits reach the remote. Removing the call from Push turns this red.
func TestPush_StripsAnthropicCoAuthorFromWholeBranch(t *testing.T) {
	remoteDir, localDir, cleanup := newRemoteAndLocalRepo(t)
	defer cleanup()
	ctx := context.Background()

	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = localDir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	const branch = "pilot/GH-5719-push"
	run("checkout", "-b", branch)
	trailer := "\n\nCo-Authored-By: Claude Sonnet 5.5 <noreply@anthropic.com>"
	for i, msg := range []string{"feat(a): one" + trailer, "feat(b): two" + trailer, "feat(c): three"} {
		name := fmt.Sprintf("f%d.txt", i)
		if err := os.WriteFile(filepath.Join(localDir, name), []byte(msg), 0644); err != nil {
			t.Fatal(err)
		}
		run("add", name)
		run("commit", "-m", msg)
	}
	treesBefore := run("log", "--format=%T", "-3")

	if err := NewGitOperations(localDir).Push(ctx, branch, "GH-5719"); err != nil {
		t.Fatalf("Push: %v", err)
	}

	remoteLog := func(format string) string {
		cmd := exec.Command("git", "--git-dir", remoteDir, "log", "--format="+format, "-3", branch)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("remote log: %v\n%s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	if msgs := run("log", "--format=%B", "-3", "origin/"+branch); strings.Contains(msgs, "@anthropic.com") {
		t.Errorf("origin/%s still carries the trailer: %q", branch, msgs)
	}
	if msgs := remoteLog("%B"); strings.Contains(msgs, "@anthropic.com") {
		t.Errorf("remote still carries the trailer: %q", msgs)
	}
	if got := remoteLog("%T"); got != treesBefore {
		t.Errorf("tree hashes changed:\n%s\nwant\n%s", got, treesBefore)
	}
}

// TestRemoteBranchHead_WithRemote (GH-5729) checks RemoteBranchHead returns the
// SHA origin's branch points at, and !ok for an absent branch or no remote.
func TestRemoteBranchHead_WithRemote(t *testing.T) {
	remoteDir, localDir, cleanup := newRemoteAndLocalRepo(t)
	defer cleanup()
	ctx := context.Background()
	git := NewGitOperations(localDir)

	branch, err := git.GetCurrentBranch(ctx)
	if err != nil {
		t.Fatalf("GetCurrentBranch: %v", err)
	}
	want, err := git.LocalHead(ctx)
	if err != nil {
		t.Fatalf("LocalHead: %v", err)
	}

	if got, ok := git.RemoteBranchHead(ctx, branch); !ok || got != want {
		t.Errorf("RemoteBranchHead(%q) = %q, %v; want %q, true", branch, got, ok, want)
	}

	// A new local commit is not on origin yet: the head stays at the old SHA.
	if err := os.WriteFile(filepath.Join(localDir, "more.txt"), []byte("more"), 0644); err != nil {
		t.Fatal(err)
	}
	runGit(t, localDir, "add", "more.txt")
	runGit(t, localDir, "commit", "-m", "more")
	if got, ok := git.RemoteBranchHead(ctx, branch); !ok || got != want {
		t.Errorf("after a local commit RemoteBranchHead = %q, %v; want %q, true", got, ok, want)
	}
	if local, _ := git.LocalHead(ctx); local == want {
		t.Errorf("LocalHead did not move after commit")
	}

	if got, ok := git.RemoteBranchHead(ctx, "no-such-branch"); ok || got != "" {
		t.Errorf("RemoteBranchHead(absent) = %q, %v; want \"\", false", got, ok)
	}
	// A prefix of an existing name must not match.
	if got, ok := git.RemoteBranchHead(ctx, branch[:1]); ok {
		t.Errorf("RemoteBranchHead(prefix) = %q, true; want false", got)
	}

	_ = remoteDir
	noRemote, cleanup2 := initTestRepo(t)
	defer cleanup2()
	if _, ok := NewGitOperations(noRemote).RemoteBranchHead(ctx, branch); ok {
		t.Error("RemoteBranchHead with no remote = ok, want false")
	}
}

// TestEnsureBranchFromOrigin_StaleCheckedOutBranchIsRecreated covers GH-5829:
// in direct mode the clone stays on pilot/GH-N after a task, so a retry finds
// the stale branch checked out and `git branch -D` would be refused.
func TestEnsureBranchFromOrigin_StaleCheckedOutBranchIsRecreated(t *testing.T) {
	const branch = "pilot/GH-5829"

	tests := []struct {
		name        string
		checkedOut  bool
		dirty       bool
		wantErr     string
		wantCreated bool
	}{
		{name: "checked out and clean is recreated at new base", checkedOut: true, wantCreated: true},
		{name: "checked out and dirty is refused", checkedOut: true, dirty: true, wantErr: "checked out in the clone, refusing"},
		{name: "not checked out is recreated as before", wantCreated: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			local, origin := setupSyncTestRepos(t, "main")
			ctx := context.Background()
			git := NewGitOperations(local)

			if err := git.CreateBranch(ctx, branch); err != nil {
				t.Fatalf("seed stale branch: %v", err)
			}
			staleSHA := headSHA(t, local)
			if !tt.checkedOut {
				runGit(t, local, "checkout", "main")
			}
			dirtyFile := filepath.Join(local, "dirty.txt")
			if tt.dirty {
				if err := os.WriteFile(dirtyFile, []byte("uncommitted"), 0644); err != nil {
					t.Fatalf("write dirty file: %v", err)
				}
			}

			pushExtraCommitFromSecondClone(t, origin, "main", "remote advanced")

			baseRef, created, err := git.EnsureBranchFromOrigin(ctx, branch, "main")

			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) || !strings.Contains(err.Error(), branch) {
					t.Fatalf("err = %v, want it to contain %q and %q", err, tt.wantErr, branch)
				}
				if created {
					t.Error("created = true, want false on refusal")
				}
				cur, curErr := git.GetCurrentBranch(ctx)
				if curErr != nil || cur != branch {
					t.Errorf("current branch = %q (%v), want %q untouched", cur, curErr, branch)
				}
				if got := gitOutput(t, local, "rev-parse", branch); got != staleSHA {
					t.Errorf("branch %s = %s, want untouched %s", branch, got, staleSHA)
				}
				if data, readErr := os.ReadFile(dirtyFile); readErr != nil || string(data) != "uncommitted" {
					t.Errorf("dirty file = %q (%v), want preserved", data, readErr)
				}
				return
			}

			if err != nil {
				t.Fatalf("EnsureBranchFromOrigin: %v", err)
			}
			if created != tt.wantCreated {
				t.Errorf("created = %v, want %v", created, tt.wantCreated)
			}
			cur, curErr := git.GetCurrentBranch(ctx)
			if curErr != nil || cur != branch {
				t.Errorf("current branch = %q (%v), want %q", cur, curErr, branch)
			}
			newBase := gitOutput(t, local, "rev-parse", baseRef)
			if head := headSHA(t, local); head != newBase || head == staleSHA {
				t.Errorf("HEAD = %s, want new base %s (stale was %s)", head, newBase, staleSHA)
			}
		})
	}
}
