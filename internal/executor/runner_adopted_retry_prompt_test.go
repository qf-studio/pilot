package executor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// recordingRetryBackend is a scriptable backend that also keeps every prompt
// it was invoked with, so a quality-gate retry test can assert what the agent
// was actually told.
type recordingRetryBackend struct {
	mu      sync.Mutex
	calls   int
	prompts []string
	run     func(ctx context.Context, call int, opts ExecuteOptions) (*BackendResult, error)
}

func (b *recordingRetryBackend) Name() string      { return "recording-retry" }
func (b *recordingRetryBackend) IsAvailable() bool { return true }

func (b *recordingRetryBackend) Execute(ctx context.Context, opts ExecuteOptions) (*BackendResult, error) {
	b.mu.Lock()
	b.calls++
	call := b.calls
	b.prompts = append(b.prompts, opts.Prompt)
	b.mu.Unlock()
	return b.run(ctx, call, opts)
}

func (b *recordingRetryBackend) callCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
}

func (b *recordingRetryBackend) recordedPrompts() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.prompts...)
}

// TestRunner_AdoptedPreservedRun_DirectModeRetryPromptShowsAdoptedDiff is the
// adopted-work regression guard: the rejected attempt was preserved as an
// adopted commit (GH-5718), so resetTarget is adoption.sha and the reset is a
// no-op. The retry prompt must not claim the attempt's changes were discarded
// or that its diff is unavailable; it must show the adopted commit's diff
// against its parent and say that commit stays as the baseline at HEAD.
func TestRunner_AdoptedPreservedRun_DirectModeRetryPromptShowsAdoptedDiff(t *testing.T) {
	setUpFakeGhPRCreatePATH(t)

	const branch = "pilot/GH-5718-adopted-prompt"
	dir, bareDir := setupFreshnessRepo(t)
	runGit(t, dir, "checkout", "-b", branch)

	const adoptedFile = "adopted-feature.go"
	backend := &recordingRetryBackend{
		run: func(_ context.Context, call int, _ ExecuteOptions) (*BackendResult, error) {
			if call == 1 {
				writeUncommittedFile(t, dir, adoptedFile) // never committed by the session
				return &BackendResult{Success: true, Output: "once it reports, I'll commit"}, nil
			}
			writeUncommittedFile(t, dir, "retry-fix.go")
			runGit(t, dir, "add", "retry-fix.go")
			runGit(t, dir, "commit", "-m", "fix: address gate feedback")
			return &BackendResult{Success: true, Output: "fixed"}, nil
		},
	}
	runner := newGH4964Runner(backend)
	checker := &gh5718Checker{fn: func(call int) (*QualityOutcome, error) {
		if call == 1 {
			// The adopted wip commit is already on origin by the time the gates run.
			if got := gitOutput(t, bareDir, "log", "-1", "--format=%s", "refs/heads/"+branch); !strings.Contains(got, "auto-preserved") {
				t.Errorf("expected the wip commit on origin before the gates, got %q", got)
			}
			return &QualityOutcome{Passed: false, ShouldRetry: true, RetryFeedback: "fix the build"}, nil
		}
		return &QualityOutcome{Passed: true}, nil
	}}
	runner.qualityCheckerFactory = func(string, string, string) QualityChecker { return checker }

	task := newGH4964Task("GH-5718", branch, dir)
	result, err := runner.Execute(context.Background(), task)
	if err != nil {
		t.Fatalf("Execute() returned error: %v", err)
	}
	if !result.Success {
		t.Fatalf("expected the adopted run to complete after the retry, got error %q", result.Error)
	}
	if backend.callCount() != 2 {
		t.Fatalf("backend invoked %d times, want 2 (initial + gate retry)", backend.callCount())
	}

	prompts := backend.recordedPrompts()
	if len(prompts) != 2 {
		t.Fatalf("recorded %d prompts, want 2", len(prompts))
	}
	retryPrompt := prompts[1]
	for _, forbidden := range []string{
		"git diff HEAD~1",
		"DELETE your previous approach entirely",
		"Implement a COMPLETELY DIFFERENT solution",
		"discarded",
		"diff is unavailable",
		"diff against its parent is unavailable",
		"reset to the clean pre-attempt baseline",
	} {
		if strings.Contains(retryPrompt, forbidden) {
			t.Errorf("adopted-baseline retry prompt must not contain %q:\n%s", forbidden, retryPrompt)
		}
	}
	for _, want := range []string{
		"fix the build",
		"adopted commit",
		"stays at HEAD as the baseline",
		"not rolled back past that commit",
		adoptedFile,
		"+package x",
	} {
		if !strings.Contains(retryPrompt, want) {
			t.Errorf("adopted-baseline retry prompt missing %q:\n%s", want, retryPrompt)
		}
	}
}

// TestGitOperations_DiffCommitAgainstParent pins the bounded parent-diff
// helper used for an adopted commit: it returns the commit's own change
// (not an empty tree diff), truncates at the cap, and fails for a root commit
// with no parent so the caller can fall back non-fatally.
func TestGitOperations_DiffCommitAgainstParent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	runGit(t, dir, "config", "user.email", "test@test.com")
	runGit(t, dir, "config", "user.name", "Test User")
	runGit(t, dir, "commit", "--allow-empty", "-m", "initial")
	rootSHA := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))

	if err := os.WriteFile(filepath.Join(dir, "adopted.go"), []byte("package x\n"), 0o644); err != nil {
		t.Fatalf("write adopted.go: %v", err)
	}
	runGit(t, dir, "add", "adopted.go")
	runGit(t, dir, "commit", "-m", "auto-preserved work")
	adoptedSHA := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))

	g := NewGitOperations(dir)
	ctx := context.Background()

	diff, truncated, err := g.DiffCommitAgainstParent(ctx, adoptedSHA)
	if err != nil {
		t.Fatalf("DiffCommitAgainstParent() error = %v", err)
	}
	if truncated {
		t.Error("DiffCommitAgainstParent() reported truncation for a tiny diff")
	}
	for _, want := range []string{"adopted.go", "+package x"} {
		if !strings.Contains(diff, want) {
			t.Errorf("DiffCommitAgainstParent() missing %q:\n%s", want, diff)
		}
	}

	// The tree diff against the adopted commit itself is empty — the case the
	// parent-diff helper exists to avoid.
	treeDiff, _, err := g.DiffAgainstCommit(ctx, adoptedSHA)
	if err != nil {
		t.Fatalf("DiffAgainstCommit() error = %v", err)
	}
	if strings.TrimSpace(treeDiff) != "" {
		t.Errorf("DiffAgainstCommit(adopted) = %q, want empty", treeDiff)
	}

	if _, _, err := g.DiffCommitAgainstParent(ctx, rootSHA); err == nil {
		t.Error("DiffCommitAgainstParent(root) error = nil, want an error for a commit with no parent")
	}
	if _, _, err := g.DiffCommitAgainstParent(ctx, ""); err == nil {
		t.Error("DiffCommitAgainstParent(\"\") error = nil, want an error")
	}

	// Bounded output: a commit larger than the cap comes back truncated.
	big := strings.Repeat("line\n", maxPreviousAttemptDiffBytes)
	if err := os.WriteFile(filepath.Join(dir, "big.txt"), []byte(big), 0o644); err != nil {
		t.Fatalf("write big.txt: %v", err)
	}
	runGit(t, dir, "add", "big.txt")
	runGit(t, dir, "commit", "-m", "large adopted work")
	bigSHA := strings.TrimSpace(gitOutput(t, dir, "rev-parse", "HEAD"))
	bigDiff, bigTruncated, err := g.DiffCommitAgainstParent(ctx, bigSHA)
	if err != nil {
		t.Fatalf("DiffCommitAgainstParent(big) error = %v", err)
	}
	if !bigTruncated {
		t.Error("DiffCommitAgainstParent(big) not truncated, want truncated")
	}
	if len(bigDiff) > maxPreviousAttemptDiffBytes {
		t.Errorf("DiffCommitAgainstParent(big) length = %d, want <= %d", len(bigDiff), maxPreviousAttemptDiffBytes)
	}
}
