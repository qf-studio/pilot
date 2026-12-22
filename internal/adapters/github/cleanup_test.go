package github

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/memory"
	"github.com/qf-studio/pilot/internal/testutil"
)

func TestNewCleaner(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	tests := []struct {
		name    string
		repo    string
		config  *StaleLabelCleanupConfig
		wantErr bool
	}{
		{
			name: "valid repo format",
			repo: "owner/repo",
			config: &StaleLabelCleanupConfig{
				Enabled:   true,
				Interval:  30 * time.Minute,
				Threshold: 1 * time.Hour,
			},
			wantErr: false,
		},
		{
			name: "invalid repo format - no slash",
			repo: "ownerrepo",
			config: &StaleLabelCleanupConfig{
				Enabled: true,
			},
			wantErr: true,
		},
		{
			name: "invalid repo format - multiple slashes",
			repo: "owner/repo/extra",
			config: &StaleLabelCleanupConfig{
				Enabled: true,
			},
			wantErr: true,
		},
		{
			name: "invalid repo format - empty",
			repo: "",
			config: &StaleLabelCleanupConfig{
				Enabled: true,
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := NewClient(testutil.FakeGitHubToken)
			cleaner, err := NewCleaner(client, store, tt.repo, tt.config)

			if (err != nil) != tt.wantErr {
				t.Errorf("NewCleaner() error = %v, wantErr %v", err, tt.wantErr)
				return
			}

			if !tt.wantErr {
				if cleaner == nil {
					t.Fatal("NewCleaner returned nil")
				}
				if cleaner.client != client {
					t.Error("cleaner.client not set correctly")
				}
				if cleaner.store != store {
					t.Error("cleaner.store not set correctly")
				}
			}
		})
	}
}

func TestNewCleaner_DefaultValues(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	client := NewClient(testutil.FakeGitHubToken)

	// Test with zero values - should use defaults
	config := &StaleLabelCleanupConfig{
		Enabled:   true,
		Interval:  0, // Should default to 30m
		Threshold: 0, // Should default to 1h
	}

	cleaner, err := NewCleaner(client, store, "owner/repo", config)
	if err != nil {
		t.Fatalf("NewCleaner() error = %v", err)
	}

	if cleaner.interval != 30*time.Minute {
		t.Errorf("cleaner.interval = %v, want 30m", cleaner.interval)
	}
	if cleaner.threshold != 1*time.Hour {
		t.Errorf("cleaner.threshold = %v, want 1h", cleaner.threshold)
	}
}

func TestWithCleanerLogger(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	client := NewClient(testutil.FakeGitHubToken)
	customLogger := slog.Default()

	cleaner, err := NewCleaner(client, store, "owner/repo",
		&StaleLabelCleanupConfig{Enabled: true},
		WithCleanerLogger(customLogger),
	)
	if err != nil {
		t.Fatalf("NewCleaner() error = %v", err)
	}

	if cleaner.logger != customLogger {
		t.Error("custom logger should be set")
	}
}

func TestCleaner_Cleanup_NoIssues(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]*Issue{})
	}))
	defer server.Close()

	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled:   true,
		Interval:  30 * time.Minute,
		Threshold: 1 * time.Hour,
	})

	err := cleaner.Cleanup(context.Background())
	if err != nil {
		t.Errorf("Cleanup() error = %v", err)
	}
}

func TestCleaner_Cleanup_StaleIssuesRemoved(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	// Create stale issue (updated 2 hours ago)
	staleTime := time.Now().Add(-2 * time.Hour)
	issues := []*Issue{
		{
			Number:    123,
			Title:     "Stale Issue",
			Labels:    []Label{{Name: LabelInProgress}},
			UpdatedAt: staleTime,
		},
	}

	var removeLabelCalled bool
	var addCommentCalled bool
	var mu sync.Mutex

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		w.Header().Set("Content-Type", "application/json")

		// List issues endpoint
		if r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues" {
			_ = json.NewEncoder(w).Encode(issues)
			return
		}

		// Remove label endpoint
		if r.Method == http.MethodDelete && r.URL.Path == "/repos/owner/repo/issues/123/labels/"+LabelInProgress {
			removeLabelCalled = true
			w.WriteHeader(http.StatusOK)
			return
		}

		// Add comment endpoint
		if r.Method == http.MethodPost && r.URL.Path == "/repos/owner/repo/issues/123/comments" {
			addCommentCalled = true
			_ = json.NewEncoder(w).Encode(&Comment{ID: 1, Body: "cleanup"})
			return
		}

		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled:   true,
		Interval:  30 * time.Minute,
		Threshold: 1 * time.Hour,
	})

	err := cleaner.Cleanup(context.Background())
	if err != nil {
		t.Errorf("Cleanup() error = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()

	if !removeLabelCalled {
		t.Error("RemoveLabel should have been called for stale issue")
	}
	if !addCommentCalled {
		t.Error("AddComment should have been called for stale issue")
	}
}

// TestCleaner_Cleanup_SupersededIssueLeftAlone is a GH-5299 regression test:
// a stale pilot-in-progress issue that has since been marked
// pilot-superseded (a hand-off already owns the work under a different
// issue number) must not have its label removed or a cleanup comment
// posted — doing so would misrepresent the issue as "available for
// processing again" and race the continuation.
func TestCleaner_Cleanup_SupersededIssueLeftAlone(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	staleTime := time.Now().Add(-2 * time.Hour)
	issues := []*Issue{
		{
			Number:    321,
			Title:     "Superseded Issue",
			Labels:    []Label{{Name: LabelInProgress}, {Name: LabelSuperseded}},
			UpdatedAt: staleTime,
		},
	}

	var removeLabelCalled, addCommentCalled bool
	var mu sync.Mutex

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		w.Header().Set("Content-Type", "application/json")

		if r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues" {
			_ = json.NewEncoder(w).Encode(issues)
			return
		}

		if r.Method == http.MethodDelete {
			removeLabelCalled = true
		}
		if r.Method == http.MethodPost && r.URL.Path == "/repos/owner/repo/issues/321/comments" {
			addCommentCalled = true
			_ = json.NewEncoder(w).Encode(&Comment{ID: 1, Body: "cleanup"})
			return
		}

		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled:   true,
		Interval:  30 * time.Minute,
		Threshold: 1 * time.Hour,
	})

	if err := cleaner.Cleanup(context.Background()); err != nil {
		t.Errorf("Cleanup() error = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()

	if removeLabelCalled {
		t.Error("RemoveLabel should NOT have been called for a superseded issue")
	}
	if addCommentCalled {
		t.Error("AddComment should NOT have been called for a superseded issue")
	}
}

// TestCleaner_Cleanup_TerminalExecutionIssueLeftAlone is a GH-5299
// regression test: a stale pilot-in-progress issue whose task's latest
// execution already reached a terminal status (e.g. "completed") must not
// have its label removed or a cleanup comment posted — the label is stale
// bookkeeping on finished work, not a crash orphan, and posting "available
// for processing again" would misrepresent the issue's true state.
func TestCleaner_Cleanup_TerminalExecutionIssueLeftAlone(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	exec := &memory.Execution{
		ID:     "exec-terminal-001",
		TaskID: "GH-654",
		Status: "completed",
	}
	if err := store.SaveExecution(exec); err != nil {
		t.Fatalf("Failed to save execution: %v", err)
	}

	staleTime := time.Now().Add(-2 * time.Hour)
	issues := []*Issue{
		{
			Number:    654,
			Title:     "Issue With Terminal Execution",
			Labels:    []Label{{Name: LabelInProgress}},
			UpdatedAt: staleTime,
		},
	}

	var removeLabelCalled, addCommentCalled bool
	var mu sync.Mutex

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		w.Header().Set("Content-Type", "application/json")

		if r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues" {
			_ = json.NewEncoder(w).Encode(issues)
			return
		}

		if r.Method == http.MethodDelete {
			removeLabelCalled = true
		}
		if r.Method == http.MethodPost && r.URL.Path == "/repos/owner/repo/issues/654/comments" {
			addCommentCalled = true
			_ = json.NewEncoder(w).Encode(&Comment{ID: 1, Body: "cleanup"})
			return
		}

		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled:   true,
		Interval:  30 * time.Minute,
		Threshold: 1 * time.Hour,
	})

	if err := cleaner.Cleanup(context.Background()); err != nil {
		t.Errorf("Cleanup() error = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()

	if removeLabelCalled {
		t.Error("RemoveLabel should NOT have been called for an issue with a terminal execution")
	}
	if addCommentCalled {
		t.Error("AddComment should NOT have been called for an issue with a terminal execution")
	}
}

func TestCleaner_Cleanup_RecentIssuesSkipped(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	// Create recent issue (updated 30 minutes ago - under 1h threshold)
	recentTime := time.Now().Add(-30 * time.Minute)
	issues := []*Issue{
		{
			Number:    456,
			Title:     "Recent Issue",
			Labels:    []Label{{Name: LabelInProgress}},
			UpdatedAt: recentTime,
		},
	}

	removeLabelCalled := false

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		// List issues endpoint
		if r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues" {
			_ = json.NewEncoder(w).Encode(issues)
			return
		}

		// Remove label endpoint - should not be called
		if r.Method == http.MethodDelete {
			removeLabelCalled = true
		}

		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled:   true,
		Interval:  30 * time.Minute,
		Threshold: 1 * time.Hour,
	})

	err := cleaner.Cleanup(context.Background())
	if err != nil {
		t.Errorf("Cleanup() error = %v", err)
	}

	if removeLabelCalled {
		t.Error("RemoveLabel should NOT have been called for recent issue")
	}
}

func TestCleaner_Cleanup_ActiveExecutionsSkipped(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	// Create an active execution for issue 789
	exec := &memory.Execution{
		ID:          "exec-001",
		TaskID:      "GH-789",
		ProjectPath: "/test/project",
		Status:      "running",
	}
	if err := store.SaveExecution(exec); err != nil {
		t.Fatalf("Failed to save execution: %v", err)
	}

	// Create stale issue that has an active execution
	staleTime := time.Now().Add(-2 * time.Hour)
	issues := []*Issue{
		{
			Number:    789,
			Title:     "Issue with Active Execution",
			Labels:    []Label{{Name: LabelInProgress}},
			UpdatedAt: staleTime,
		},
	}

	removeLabelCalled := false

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		// List issues endpoint
		if r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues" {
			_ = json.NewEncoder(w).Encode(issues)
			return
		}

		// Remove label endpoint - should not be called
		if r.Method == http.MethodDelete {
			removeLabelCalled = true
		}

		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled:   true,
		Interval:  30 * time.Minute,
		Threshold: 1 * time.Hour,
	})

	err := cleaner.Cleanup(context.Background())
	if err != nil {
		t.Errorf("Cleanup() error = %v", err)
	}

	if removeLabelCalled {
		t.Error("RemoveLabel should NOT have been called for issue with active execution")
	}
}

// TestCleaner_Cleanup_IsRunningCheckerSkipped covers GH-5409: the store's
// GetActiveExecutions() row can lag or be missing entirely for a task the
// runner still reports as live (this is what stripped pilot-in-progress from
// #5386/#5385 mid-run and caused their re-picks). No execution row exists in
// the store here — only IsRunningChecker reports the task as live — and the
// label must still survive.
func TestCleaner_Cleanup_IsRunningCheckerSkipped(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	// Deliberately do NOT save any execution row for GH-789 — the store has
	// no active-execution evidence at all.

	staleTime := time.Now().Add(-2 * time.Hour)
	issues := []*Issue{
		{
			Number:    789,
			Title:     "Issue Live Per Runner Only",
			Labels:    []Label{{Name: LabelInProgress}},
			UpdatedAt: staleTime,
		},
	}

	removeLabelCalled := false

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		if r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues" {
			_ = json.NewEncoder(w).Encode(issues)
			return
		}

		if r.Method == http.MethodDelete {
			removeLabelCalled = true
		}

		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled:   true,
		Interval:  30 * time.Minute,
		Threshold: 1 * time.Hour,
	}, WithIsRunningChecker(func(taskID string) bool {
		return taskID == "GH-789"
	}))

	err := cleaner.Cleanup(context.Background())
	if err != nil {
		t.Errorf("Cleanup() error = %v", err)
	}

	if removeLabelCalled {
		t.Error("RemoveLabel should NOT have been called for issue the runner reports as running")
	}
}

func TestCleaner_Cleanup_APIError(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled:   true,
		Interval:  30 * time.Minute,
		Threshold: 1 * time.Hour,
	})

	err := cleaner.Cleanup(context.Background())
	if err == nil {
		t.Error("Cleanup() should return error on API failure")
	}
}

func TestCleaner_StartStop(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]*Issue{})
	}))
	defer server.Close()

	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled:   true,
		Interval:  50 * time.Millisecond,
		Threshold: 1 * time.Hour,
	})

	ctx, cancel := context.WithCancel(context.Background())

	// Start cleaner
	done := make(chan struct{})
	go func() {
		cleaner.Start(ctx)
		close(done)
	}()

	// Let it run briefly
	time.Sleep(100 * time.Millisecond)

	// Stop via context cancellation
	cancel()

	// Should exit within reasonable time
	select {
	case <-done:
		// Good - cleaner stopped
	case <-time.After(1 * time.Second):
		t.Error("cleaner did not stop within timeout after context cancellation")
	}
}

func TestCleaner_Stop(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]*Issue{})
	}))
	defer server.Close()

	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled:   true,
		Interval:  50 * time.Millisecond,
		Threshold: 1 * time.Hour,
	})

	ctx := context.Background()

	// Start cleaner
	done := make(chan struct{})
	go func() {
		cleaner.Start(ctx)
		close(done)
	}()

	// Let it run briefly
	time.Sleep(100 * time.Millisecond)

	// Stop via Stop method
	cleaner.Stop()

	// Should exit within reasonable time
	select {
	case <-done:
		// Good - cleaner stopped
	case <-time.After(1 * time.Second):
		t.Error("cleaner did not stop within timeout after Stop()")
	}
}

func TestCleaner_DoubleStart(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]*Issue{})
	}))
	defer server.Close()

	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled:   true,
		Interval:  100 * time.Millisecond,
		Threshold: 1 * time.Hour,
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Start cleaner twice - should not panic or block
	go cleaner.Start(ctx)
	time.Sleep(50 * time.Millisecond)
	go cleaner.Start(ctx) // Second call should return immediately

	time.Sleep(100 * time.Millisecond)
	cleaner.Stop()
}

func TestStaleLabelCleanupConfig_InDefaultConfig(t *testing.T) {
	cfg := DefaultConfig()

	if cfg.StaleLabelCleanup == nil {
		t.Fatal("StaleLabelCleanup should be set in default config")
	}

	if !cfg.StaleLabelCleanup.Enabled {
		t.Error("StaleLabelCleanup.Enabled should be true by default")
	}

	if cfg.StaleLabelCleanup.Interval != 30*time.Minute {
		t.Errorf("StaleLabelCleanup.Interval = %v, want 30m", cfg.StaleLabelCleanup.Interval)
	}

	if cfg.StaleLabelCleanup.Threshold != 1*time.Hour {
		t.Errorf("StaleLabelCleanup.Threshold = %v, want 1h", cfg.StaleLabelCleanup.Threshold)
	}

	if cfg.StaleLabelCleanup.FailedThreshold != 24*time.Hour {
		t.Errorf("StaleLabelCleanup.FailedThreshold = %v, want 24h", cfg.StaleLabelCleanup.FailedThreshold)
	}
}

func TestCleaner_Cleanup_StaleFailedLabelsRemoved(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	// Create stale failed issue (updated 25 hours ago - over 24h threshold)
	staleTime := time.Now().Add(-25 * time.Hour)
	// Note: ListIssues does post-fetch filtering (client filters by label after API call)
	// So we return all issues with any label, and the client filters by label name
	allIssues := []*Issue{
		{
			Number:    456,
			Title:     "Stale Failed Issue",
			Labels:    []Label{{Name: LabelFailed}},
			UpdatedAt: staleTime,
		},
	}

	var removeLabelCalled bool
	var addCommentCalled bool
	var onFailedCleanedCalled bool
	var cleanedIssueNumber int
	var mu sync.Mutex

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		w.Header().Set("Content-Type", "application/json")

		// List issues endpoint - return all issues (client filters by label)
		if r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues" {
			_ = json.NewEncoder(w).Encode(allIssues)
			return
		}

		// Remove label endpoint
		if r.Method == http.MethodDelete && r.URL.Path == "/repos/owner/repo/issues/456/labels/"+LabelFailed {
			removeLabelCalled = true
			w.WriteHeader(http.StatusOK)
			return
		}

		// Add comment endpoint
		if r.Method == http.MethodPost && r.URL.Path == "/repos/owner/repo/issues/456/comments" {
			addCommentCalled = true
			_ = json.NewEncoder(w).Encode(&Comment{ID: 1, Body: "cleanup"})
			return
		}

		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled:         true,
		Interval:        30 * time.Minute,
		Threshold:       1 * time.Hour,
		FailedThreshold: 24 * time.Hour,
	}, WithOnFailedCleaned(func(issueNumber int) {
		mu.Lock()
		onFailedCleanedCalled = true
		cleanedIssueNumber = issueNumber
		mu.Unlock()
	}))

	err := cleaner.Cleanup(context.Background())
	if err != nil {
		t.Errorf("Cleanup() error = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()

	if !removeLabelCalled {
		t.Error("RemoveLabel should have been called for stale failed issue")
	}
	if !addCommentCalled {
		t.Error("AddComment should have been called for stale failed issue")
	}
	if !onFailedCleanedCalled {
		t.Error("OnFailedCleaned callback should have been called")
	}
	if cleanedIssueNumber != 456 {
		t.Errorf("OnFailedCleaned called with issue %d, want 456", cleanedIssueNumber)
	}
}

// GH-2402: Cleaner removes stale pilot-blocked labels and fires OnBlockedCleaned
// so the poller can clear the issue from its processed map.
func TestCleaner_Cleanup_StaleBlockedLabelsRemoved(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	staleTime := time.Now().Add(-25 * time.Hour)
	allIssues := []*Issue{
		{
			Number:    789,
			Title:     "Stale Blocked Issue",
			Labels:    []Label{{Name: LabelBlocked}},
			UpdatedAt: staleTime,
		},
	}

	var (
		mu                     sync.Mutex
		removeLabelCalled      bool
		addCommentCalled       bool
		onBlockedCleanedCalled bool
		cleanedIssueNumber     int
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")

		if r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues" {
			_ = json.NewEncoder(w).Encode(allIssues)
			return
		}
		if r.Method == http.MethodDelete && r.URL.Path == "/repos/owner/repo/issues/789/labels/"+LabelBlocked {
			removeLabelCalled = true
			w.WriteHeader(http.StatusOK)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/repos/owner/repo/issues/789/comments" {
			addCommentCalled = true
			_ = json.NewEncoder(w).Encode(&Comment{ID: 1, Body: "cleanup"})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled:         true,
		Interval:        30 * time.Minute,
		Threshold:       1 * time.Hour,
		FailedThreshold: 24 * time.Hour,
	}, WithOnBlockedCleaned(func(issueNumber int) {
		mu.Lock()
		onBlockedCleanedCalled = true
		cleanedIssueNumber = issueNumber
		mu.Unlock()
	}))

	if err := cleaner.Cleanup(context.Background()); err != nil {
		t.Errorf("Cleanup() error = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !removeLabelCalled {
		t.Error("RemoveLabel should have been called for stale blocked issue")
	}
	if !addCommentCalled {
		t.Error("AddComment should have been called for stale blocked issue")
	}
	if !onBlockedCleanedCalled {
		t.Error("OnBlockedCleaned callback should have been called")
	}
	if cleanedIssueNumber != 789 {
		t.Errorf("OnBlockedCleaned called with issue %d, want 789", cleanedIssueNumber)
	}
}

// GH-7190: a stale pilot-blocked label stays on a ticket that is parked for a
// person. The stalled re-arm sweep finds its candidates by that label, so a
// removal strands the ticket while the comment says that Pilot can retry.
func TestCleaner_Cleanup_BlockedKeptOnParkedIssue(t *testing.T) {
	tests := []struct {
		name        string
		extraLabels []Label
		rowStatus   string // status of the latest execution; "" means no row
		wantRemoved bool
	}{
		{name: "pilot-needs-human keeps the label", extraLabels: []Label{{Name: "pilot-needs-human"}}},
		{name: "stalled last row keeps the label", rowStatus: "stalled"},
		{name: "neither removes the label", rowStatus: "failed", wantRemoved: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := createTestStore(t)
			defer func() { _ = store.Close() }()

			if tt.rowStatus != "" {
				if err := store.SaveExecution(&memory.Execution{
					ID:     "exec-parked-001",
					TaskID: "GH-790",
					Status: tt.rowStatus,
				}); err != nil {
					t.Fatalf("Failed to save execution: %v", err)
				}
			}

			issues := []*Issue{
				{
					Number:    790,
					Title:     "Parked Blocked Issue",
					Labels:    append([]Label{{Name: LabelBlocked}}, tt.extraLabels...),
					UpdatedAt: time.Now().Add(-25 * time.Hour),
				},
			}

			var (
				mu                                sync.Mutex
				removed, commented, callbackFired bool
			)

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				w.Header().Set("Content-Type", "application/json")

				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues":
					_ = json.NewEncoder(w).Encode(issues)
				case r.Method == http.MethodDelete && r.URL.Path == "/repos/owner/repo/issues/790/labels/"+LabelBlocked:
					removed = true
					w.WriteHeader(http.StatusOK)
				case r.Method == http.MethodPost && r.URL.Path == "/repos/owner/repo/issues/790/comments":
					commented = true
					_ = json.NewEncoder(w).Encode(&Comment{ID: 1, Body: "cleanup"})
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()

			client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
			cleaner, err := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
				Enabled:         true,
				Interval:        30 * time.Minute,
				Threshold:       1 * time.Hour,
				FailedThreshold: 24 * time.Hour,
			}, WithOnBlockedCleaned(func(int) {
				mu.Lock()
				callbackFired = true
				mu.Unlock()
			}))
			if err != nil {
				t.Fatalf("NewCleaner() error = %v", err)
			}

			if err := cleaner.Cleanup(context.Background()); err != nil {
				t.Errorf("Cleanup() error = %v", err)
			}

			mu.Lock()
			defer mu.Unlock()
			if removed != tt.wantRemoved {
				t.Errorf("pilot-blocked removed = %v, want %v", removed, tt.wantRemoved)
			}
			if commented != tt.wantRemoved {
				t.Errorf("cleanup comment posted = %v, want %v", commented, tt.wantRemoved)
			}
			if callbackFired != tt.wantRemoved {
				t.Errorf("OnBlockedCleaned fired = %v, want %v", callbackFired, tt.wantRemoved)
			}
		})
	}
}

func TestCleaner_Cleanup_RecentFailedIssuesSkipped(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	// Create recent failed issue (updated 12 hours ago - under 24h threshold)
	recentTime := time.Now().Add(-12 * time.Hour)
	allIssues := []*Issue{
		{
			Number:    789,
			Title:     "Recent Failed Issue",
			Labels:    []Label{{Name: LabelFailed}},
			UpdatedAt: recentTime,
		},
	}

	removeLabelCalled := false

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		// List issues endpoint - return all issues (client filters by label)
		if r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues" {
			_ = json.NewEncoder(w).Encode(allIssues)
			return
		}

		// Remove label endpoint - should not be called
		if r.Method == http.MethodDelete {
			removeLabelCalled = true
		}

		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled:         true,
		Interval:        30 * time.Minute,
		Threshold:       1 * time.Hour,
		FailedThreshold: 24 * time.Hour,
	})

	err := cleaner.Cleanup(context.Background())
	if err != nil {
		t.Errorf("Cleanup() error = %v", err)
	}

	if removeLabelCalled {
		t.Error("RemoveLabel should NOT have been called for recent failed issue")
	}
}

// GH-5078: the stale-label janitor must honor the pilot-failed-retry ladder.
// An issue that has exhausted the ladder (pilot-failed-retry-exhausted) is
// parked deliberately — clearing pilot-failed on it would re-admit it into
// the queue and defeat the durable, restart-proof retry cap (GH-3715/GH-5074).
// Issues still on retry-1/retry-2 must continue to be cleared normally, and
// in every case the ladder label itself must never be touched by the janitor
// — only pilot-failed is removed.
func TestCleaner_Cleanup_FailedLadderHonored(t *testing.T) {
	tests := []struct {
		name              string
		issueNumber       int
		extraLabel        string // ladder label present alongside pilot-failed, if any
		wantFailedRemoved bool
		wantLadderRemoved bool // whether a DELETE for the ladder label itself should occur
	}{
		{
			name:              "exhausted issue skipped",
			issueNumber:       5078,
			extraLabel:        LabelFailedRetryExhausted,
			wantFailedRemoved: false,
			wantLadderRemoved: false,
		},
		{
			name:              "retry-1 issue cleared normally, ladder untouched",
			issueNumber:       5079,
			extraLabel:        LabelFailedRetry1,
			wantFailedRemoved: true,
			wantLadderRemoved: false,
		},
		{
			name:              "retry-2 issue cleared normally, ladder untouched",
			issueNumber:       5080,
			extraLabel:        LabelFailedRetry2,
			wantFailedRemoved: true,
			wantLadderRemoved: false,
		},
		{
			name:              "non-laddered issue cleared unchanged",
			issueNumber:       5081,
			extraLabel:        "",
			wantFailedRemoved: true,
			wantLadderRemoved: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := createTestStore(t)
			defer func() { _ = store.Close() }()

			staleTime := time.Now().Add(-25 * time.Hour)
			labels := []Label{{Name: LabelFailed}}
			if tt.extraLabel != "" {
				labels = append(labels, Label{Name: tt.extraLabel})
			}
			allIssues := []*Issue{
				{
					Number:    tt.issueNumber,
					Title:     tt.name,
					Labels:    labels,
					UpdatedAt: staleTime,
				},
			}

			var (
				mu             sync.Mutex
				failedRemoved  bool
				ladderRemoved  bool
				onFailedCalled bool
			)

			path := fmt.Sprintf("/repos/owner/repo/issues/%d", tt.issueNumber)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()

				w.Header().Set("Content-Type", "application/json")

				if r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues" {
					_ = json.NewEncoder(w).Encode(allIssues)
					return
				}

				if r.Method == http.MethodDelete && r.URL.Path == path+"/labels/"+LabelFailed {
					failedRemoved = true
					w.WriteHeader(http.StatusOK)
					return
				}

				if tt.extraLabel != "" && r.Method == http.MethodDelete && r.URL.Path == path+"/labels/"+tt.extraLabel {
					ladderRemoved = true
					w.WriteHeader(http.StatusOK)
					return
				}

				if r.Method == http.MethodPost && r.URL.Path == path+"/comments" {
					_ = json.NewEncoder(w).Encode(&Comment{ID: 1, Body: "cleanup"})
					return
				}

				w.WriteHeader(http.StatusNotFound)
			}))
			defer server.Close()

			client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
			cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
				Enabled:         true,
				Interval:        30 * time.Minute,
				Threshold:       1 * time.Hour,
				FailedThreshold: 24 * time.Hour,
			}, WithOnFailedCleaned(func(_ int) {
				mu.Lock()
				onFailedCalled = true
				mu.Unlock()
			}))

			if err := cleaner.Cleanup(context.Background()); err != nil {
				t.Fatalf("Cleanup() error = %v", err)
			}

			mu.Lock()
			defer mu.Unlock()

			if failedRemoved != tt.wantFailedRemoved {
				t.Errorf("pilot-failed removed = %v, want %v", failedRemoved, tt.wantFailedRemoved)
			}
			if onFailedCalled != tt.wantFailedRemoved {
				t.Errorf("OnFailedCleaned fired = %v, want %v", onFailedCalled, tt.wantFailedRemoved)
			}
			if ladderRemoved != tt.wantLadderRemoved {
				t.Errorf("ladder label removed = %v, want %v (janitor must never touch ladder labels)", ladderRemoved, tt.wantLadderRemoved)
			}
		})
	}
}

func TestCleaner_FailedThreshold_DefaultValue(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	client := NewClient(testutil.FakeGitHubToken)

	// Test with zero FailedThreshold - should default to 24h
	config := &StaleLabelCleanupConfig{
		Enabled:         true,
		Interval:        30 * time.Minute,
		Threshold:       1 * time.Hour,
		FailedThreshold: 0, // Should default to 24h
	}

	cleaner, err := NewCleaner(client, store, "owner/repo", config)
	if err != nil {
		t.Fatalf("NewCleaner() error = %v", err)
	}

	if cleaner.failedThreshold != 24*time.Hour {
		t.Errorf("cleaner.failedThreshold = %v, want 24h", cleaner.failedThreshold)
	}
}

// GH-2354: pilot-in-progress label on externally-closed issues should be
// cleaned up immediately, and the dashboard monitor callback should fire.
func TestCleaner_Cleanup_ClosedInProgressIssueCleaned(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	closedIssues := []*Issue{
		{
			Number:    2348,
			Title:     "Externally closed issue",
			Labels:    []Label{{Name: LabelInProgress}},
			State:     StateClosed,
			UpdatedAt: time.Now(), // recent — threshold must be ignored for closed
		},
	}

	var (
		mu              sync.Mutex
		removeLabelHit  bool
		sawStateClosed  bool
		commentOnClosed bool
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		w.Header().Set("Content-Type", "application/json")

		if r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues" {
			state := r.URL.Query().Get("state")
			if state == "closed" {
				sawStateClosed = true
				_ = json.NewEncoder(w).Encode(closedIssues)
				return
			}
			_ = json.NewEncoder(w).Encode([]*Issue{})
			return
		}

		if r.Method == http.MethodDelete && r.URL.Path == "/repos/owner/repo/issues/2348/labels/"+LabelInProgress {
			removeLabelHit = true
			w.WriteHeader(http.StatusOK)
			return
		}

		if r.Method == http.MethodPost && r.URL.Path == "/repos/owner/repo/issues/2348/comments" {
			commentOnClosed = true
			_ = json.NewEncoder(w).Encode(&Comment{ID: 1})
			return
		}

		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	var callbackIssue int
	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled:   true,
		Interval:  30 * time.Minute,
		Threshold: 1 * time.Hour,
	}, WithOnInProgressCleaned(func(n int) { callbackIssue = n }))

	if err := cleaner.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup() error = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()

	if !sawStateClosed {
		t.Error("expected ListIssues to be called with state=closed")
	}
	if !removeLabelHit {
		t.Error("RemoveLabel should have been called for closed in-progress issue")
	}
	if commentOnClosed {
		t.Error("AddComment must NOT be called for closed-issue cleanup (silent)")
	}
	if callbackIssue != 2348 {
		t.Errorf("OnInProgressCleaned callback issue = %d, want 2348", callbackIssue)
	}
}

// GH-2354: active executions for closed issues must NOT have the label stripped
// while the task is still running in-memory.
func TestCleaner_Cleanup_ClosedInProgressWithActiveExecutionSkipped(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	if err := store.SaveExecution(&memory.Execution{
		ID:          "exec-2351",
		TaskID:      "GH-2351",
		ProjectPath: "/test/project",
		Status:      "running",
	}); err != nil {
		t.Fatalf("SaveExecution: %v", err)
	}

	closedIssues := []*Issue{
		{Number: 2351, Title: "Closed but still running", Labels: []Label{{Name: LabelInProgress}}, State: StateClosed, UpdatedAt: time.Now()},
	}

	removeLabelHit := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues" {
			if r.URL.Query().Get("state") == "closed" {
				_ = json.NewEncoder(w).Encode(closedIssues)
				return
			}
			_ = json.NewEncoder(w).Encode([]*Issue{})
			return
		}
		if r.Method == http.MethodDelete {
			removeLabelHit = true
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	callbackFired := false
	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled: true, Interval: 30 * time.Minute, Threshold: 1 * time.Hour,
	}, WithOnInProgressCleaned(func(int) { callbackFired = true }))

	if err := cleaner.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup() error = %v", err)
	}

	if removeLabelHit {
		t.Error("RemoveLabel must NOT be called for closed issue with active execution")
	}
	if callbackFired {
		t.Error("OnInProgressCleaned must NOT fire for closed issue with active execution")
	}
}

// TestCleaner_Cleanup_ClosedInProgressIsRunningCheckerSkipped covers GH-5409
// for the closed-issue path: no store row exists for the task, but the
// IsRunningChecker reports it as live, so the label must survive.
func TestCleaner_Cleanup_ClosedInProgressIsRunningCheckerSkipped(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	closedIssues := []*Issue{
		{Number: 2352, Title: "Closed but still running per runner", Labels: []Label{{Name: LabelInProgress}}, State: StateClosed, UpdatedAt: time.Now()},
	}

	removeLabelHit := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues" {
			if r.URL.Query().Get("state") == "closed" {
				_ = json.NewEncoder(w).Encode(closedIssues)
				return
			}
			_ = json.NewEncoder(w).Encode([]*Issue{})
			return
		}
		if r.Method == http.MethodDelete {
			removeLabelHit = true
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	callbackFired := false
	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled: true, Interval: 30 * time.Minute, Threshold: 1 * time.Hour,
	}, WithOnInProgressCleaned(func(int) { callbackFired = true }),
		WithIsRunningChecker(func(taskID string) bool { return taskID == "GH-2352" }))

	if err := cleaner.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup() error = %v", err)
	}

	if removeLabelHit {
		t.Error("RemoveLabel must NOT be called for closed issue the runner reports as running")
	}
	if callbackFired {
		t.Error("OnInProgressCleaned must NOT fire for closed issue the runner reports as running")
	}
}

// GH-4794: pilot-retry-ready label on externally-closed issues should be
// cleaned up immediately (a superseded/canceled execution can leave this
// label on an issue that closed out from under it), and the callback should
// fire so callers can clear related poller/queue state.
func TestCleaner_Cleanup_ClosedRetryReadyIssueCleaned(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	closedIssues := []*Issue{
		{
			Number:    4794,
			Title:     "Externally closed issue with stray retry label",
			Labels:    []Label{{Name: LabelRetryReady}},
			State:     StateClosed,
			UpdatedAt: time.Now(), // recent — threshold must be ignored for closed
		},
	}

	var (
		mu              sync.Mutex
		removeLabelHit  bool
		sawStateClosed  bool
		commentOnClosed bool
	)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		w.Header().Set("Content-Type", "application/json")

		if r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues" {
			state := r.URL.Query().Get("state")
			if state == "closed" {
				sawStateClosed = true
				_ = json.NewEncoder(w).Encode(closedIssues)
				return
			}
			_ = json.NewEncoder(w).Encode([]*Issue{})
			return
		}

		if r.Method == http.MethodDelete && r.URL.Path == "/repos/owner/repo/issues/4794/labels/"+LabelRetryReady {
			removeLabelHit = true
			w.WriteHeader(http.StatusOK)
			return
		}

		if r.Method == http.MethodPost && r.URL.Path == "/repos/owner/repo/issues/4794/comments" {
			commentOnClosed = true
			_ = json.NewEncoder(w).Encode(&Comment{ID: 1})
			return
		}

		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	var callbackIssue int
	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled:   true,
		Interval:  30 * time.Minute,
		Threshold: 1 * time.Hour,
	}, WithOnRetryReadyCleaned(func(n int) { callbackIssue = n }))

	if err := cleaner.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup() error = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()

	if !sawStateClosed {
		t.Error("expected ListIssues to be called with state=closed")
	}
	if !removeLabelHit {
		t.Error("RemoveLabel should have been called for closed retry-ready issue")
	}
	if commentOnClosed {
		t.Error("AddComment must NOT be called for closed-issue cleanup (silent)")
	}
	if callbackIssue != 4794 {
		t.Errorf("OnRetryReadyCleaned callback issue = %d, want 4794", callbackIssue)
	}
}

// GH-4794: active executions for closed issues must NOT have the
// pilot-retry-ready label stripped while the task is still running in-memory
// (mirrors the pilot-in-progress protection for GH-2354).
func TestCleaner_Cleanup_ClosedRetryReadyWithActiveExecutionSkipped(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	if err := store.SaveExecution(&memory.Execution{
		ID:          "exec-4795",
		TaskID:      "GH-4795",
		ProjectPath: "/test/project",
		Status:      "running",
	}); err != nil {
		t.Fatalf("SaveExecution: %v", err)
	}

	closedIssues := []*Issue{
		{Number: 4795, Title: "Closed but still running", Labels: []Label{{Name: LabelRetryReady}}, State: StateClosed, UpdatedAt: time.Now()},
	}

	removeLabelHit := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues" {
			if r.URL.Query().Get("state") == "closed" {
				_ = json.NewEncoder(w).Encode(closedIssues)
				return
			}
			_ = json.NewEncoder(w).Encode([]*Issue{})
			return
		}
		if r.Method == http.MethodDelete {
			removeLabelHit = true
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	callbackFired := false
	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled: true, Interval: 30 * time.Minute, Threshold: 1 * time.Hour,
	}, WithOnRetryReadyCleaned(func(int) { callbackFired = true }))

	if err := cleaner.Cleanup(context.Background()); err != nil {
		t.Fatalf("Cleanup() error = %v", err)
	}

	if removeLabelHit {
		t.Error("RemoveLabel must NOT be called for closed issue with active execution")
	}
	if callbackFired {
		t.Error("OnRetryReadyCleaned must NOT fire for closed issue with active execution")
	}
}

// TestCleaner_StartupRecover_StuckIssueUnlabeled verifies that an open issue
// carrying pilot-in-progress with no live execution row gets its label stripped.
func TestCleaner_StartupRecover_StuckIssueUnlabeled(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	// No execution rows — simulates daemon restart after crash.
	issues := []*Issue{
		{
			Number:    2564,
			Title:     "Stuck issue",
			State:     StateOpen,
			Labels:    []Label{{Name: LabelInProgress}},
			UpdatedAt: time.Now().Add(-45 * time.Minute),
		},
	}

	var removeLabelCalled bool
	var mu sync.Mutex

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues" {
			_ = json.NewEncoder(w).Encode(issues)
			return
		}
		if r.Method == http.MethodDelete && r.URL.Path == "/repos/owner/repo/issues/2564/labels/"+LabelInProgress {
			removeLabelCalled = true
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	var callbackIssue int
	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled: true, Interval: 30 * time.Minute, Threshold: 1 * time.Hour,
	}, WithOnStartupRecovered(func(n int) { callbackIssue = n }))

	n, err := cleaner.StartupRecover(context.Background())
	if err != nil {
		t.Fatalf("StartupRecover() error = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()

	if !removeLabelCalled {
		t.Error("RemoveLabel should have been called for stuck issue")
	}
	if n != 1 {
		t.Errorf("StartupRecover() returned %d, want 1", n)
	}
	if callbackIssue != 2564 {
		t.Errorf("OnStartupRecovered called with %d, want 2564", callbackIssue)
	}
}

// TestCleaner_StartupRecover_LiveExecutionSkipped verifies that an issue with
// a running execution row created < 30 minutes ago is left alone.
func TestCleaner_StartupRecover_LiveExecutionSkipped(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	// Recent running execution (created_at defaults to now) — daemon may have just restarted.
	if err := store.SaveExecution(&memory.Execution{
		ID:          "exec-live",
		TaskID:      "GH-2589",
		ProjectPath: "/test/project",
		Status:      "running",
	}); err != nil {
		t.Fatalf("SaveExecution: %v", err)
	}

	issues := []*Issue{
		{
			Number:    2589,
			Title:     "In-flight issue",
			State:     StateOpen,
			Labels:    []Label{{Name: LabelInProgress}},
			UpdatedAt: time.Now().Add(-5 * time.Minute),
		},
	}

	removeLabelCalled := false

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues" {
			_ = json.NewEncoder(w).Encode(issues)
			return
		}
		if r.Method == http.MethodDelete {
			removeLabelCalled = true
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled: true, Interval: 30 * time.Minute, Threshold: 1 * time.Hour,
	})

	n, err := cleaner.StartupRecover(context.Background())
	if err != nil {
		t.Fatalf("StartupRecover() error = %v", err)
	}
	if removeLabelCalled {
		t.Error("RemoveLabel must NOT be called for issue with live execution")
	}
	if n != 0 {
		t.Errorf("StartupRecover() returned %d, want 0", n)
	}
}

// TestCleaner_StartupRecover_IsRunningCheckerSkipped covers GH-5409: no
// execution row exists in the store at all (e.g. it hasn't landed yet, or
// the daemon restarted mid-write), but IsRunningChecker reports the task as
// live — StartupRecover must not strip pilot-in-progress in that case.
func TestCleaner_StartupRecover_IsRunningCheckerSkipped(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	issues := []*Issue{
		{
			Number:    2590,
			Title:     "In-flight issue per runner only",
			State:     StateOpen,
			Labels:    []Label{{Name: LabelInProgress}},
			UpdatedAt: time.Now().Add(-5 * time.Minute),
		},
	}

	removeLabelCalled := false

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues" {
			_ = json.NewEncoder(w).Encode(issues)
			return
		}
		if r.Method == http.MethodDelete {
			removeLabelCalled = true
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled: true, Interval: 30 * time.Minute, Threshold: 1 * time.Hour,
	}, WithIsRunningChecker(func(taskID string) bool { return taskID == "GH-2590" }))

	n, err := cleaner.StartupRecover(context.Background())
	if err != nil {
		t.Fatalf("StartupRecover() error = %v", err)
	}
	if removeLabelCalled {
		t.Error("RemoveLabel must NOT be called for issue the runner reports as running")
	}
	if n != 0 {
		t.Errorf("StartupRecover() returned %d, want 0", n)
	}
}

// TestCleaner_StartupRecover_StaleExecutionStripped verifies that an issue with
// a running execution row created > 30 minutes ago (orphaned row) is still
// treated as stuck and gets its label stripped.
func TestCleaner_StartupRecover_StaleExecutionStripped(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	if err := store.SaveExecution(&memory.Execution{
		ID:          "exec-stale",
		TaskID:      "GH-2564",
		ProjectPath: "/test/project",
		Status:      "running",
	}); err != nil {
		t.Fatalf("SaveExecution: %v", err)
	}

	// Backdate created_at so the row appears > 30 minutes old.
	if _, err := store.DB().Exec(
		`UPDATE executions SET created_at = datetime('now', '-3 hours') WHERE id = 'exec-stale'`,
	); err != nil {
		t.Fatalf("backdate created_at: %v", err)
	}

	issues := []*Issue{
		{
			Number:    2564,
			Title:     "Long-stuck issue",
			State:     StateOpen,
			Labels:    []Label{{Name: LabelInProgress}},
			UpdatedAt: time.Now().Add(-3 * time.Hour),
		},
	}

	var removeLabelCalled bool
	var mu sync.Mutex

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues" {
			_ = json.NewEncoder(w).Encode(issues)
			return
		}
		if r.Method == http.MethodDelete && r.URL.Path == "/repos/owner/repo/issues/2564/labels/"+LabelInProgress {
			removeLabelCalled = true
			w.WriteHeader(http.StatusOK)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()

	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled: true, Interval: 30 * time.Minute, Threshold: 1 * time.Hour,
	})

	n, err := cleaner.StartupRecover(context.Background())
	if err != nil {
		t.Fatalf("StartupRecover() error = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()

	if !removeLabelCalled {
		t.Error("RemoveLabel should have been called for stale execution row")
	}
	if n != 1 {
		t.Errorf("StartupRecover() returned %d, want 1", n)
	}
}

// TestCleaner_StartupRecover_OpenPRKeepsLabel covers GH-5984: StartupRecover
// must keep pilot-in-progress and skip the callbacks when the issue's pilot
// branch has an open PR, even with no execution row.
func TestCleaner_StartupRecover_OpenPRKeepsLabel(t *testing.T) {
	runStartupRecoverKeepsLabel(t, "", "", true)
}

// TestCleaner_StartupRecover_FinishedRowKeepsLabel covers GH-5984: a done row
// (completed with a deliverable) keeps the label across a restart.
func TestCleaner_StartupRecover_FinishedRowKeepsLabel(t *testing.T) {
	runStartupRecoverKeepsLabel(t, "completed", "https://github.com/owner/repo/pull/7000", false)
}

// TestCleaner_StartupRecover_DoneRowKeepsLabel covers GH-5991: a completed row
// with a pr_url is done, so the label stays and the callbacks are skipped.
func TestCleaner_StartupRecover_DoneRowKeepsLabel(t *testing.T) {
	runStartupRecoverKeepsLabel(t, "completed", "https://github.com/owner/repo/pull/7001", false)
}

// TestCleaner_StartupRecover_StalledRowWithoutPRStripsLabel covers GH-5991:
// Dispatcher.Start stalls a crash orphan before StartupRecover runs, so a
// stalled (or failed/infra/skipped) latest row with no open PR is not done and
// must lose pilot-in-progress so the issue is re-offered.
func TestCleaner_StartupRecover_StalledRowWithoutPRStripsLabel(t *testing.T) {
	for _, status := range []string{"stalled", "failed", "infra", "skipped"} {
		t.Run(status, func(t *testing.T) {
			store := createTestStore(t)
			defer func() { _ = store.Close() }()

			if err := store.SaveExecution(&memory.Execution{
				ID:          "exec-stalled",
				TaskID:      "GH-5991",
				ProjectPath: "/test/project",
				Status:      status,
			}); err != nil {
				t.Fatalf("SaveExecution: %v", err)
			}
			if _, err := store.DB().Exec(
				`UPDATE executions SET created_at = datetime('now', '-3 hours') WHERE id = 'exec-stalled'`,
			); err != nil {
				t.Fatalf("backdate created_at: %v", err)
			}

			issues := []*Issue{{
				Number:    5991,
				Title:     "Crash orphan",
				State:     StateOpen,
				Labels:    []Label{{Name: LabelInProgress}},
				UpdatedAt: time.Now().Add(-3 * time.Hour),
			}}

			var mu sync.Mutex
			var removeLabelCalled bool

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues":
					_ = json.NewEncoder(w).Encode(issues)
				case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/pulls":
					_ = json.NewEncoder(w).Encode([]*PullRequest{})
				case r.Method == http.MethodDelete && r.URL.Path == "/repos/owner/repo/issues/5991/labels/"+LabelInProgress:
					removeLabelCalled = true
					w.WriteHeader(http.StatusOK)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()

			var recovered int
			client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
			cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
				Enabled: true, Interval: 30 * time.Minute, Threshold: 1 * time.Hour,
			}, WithOnStartupRecovered(func(n int) { recovered = n }))

			n, err := cleaner.StartupRecover(context.Background())
			if err != nil {
				t.Fatalf("StartupRecover() error = %v", err)
			}

			mu.Lock()
			defer mu.Unlock()
			if !removeLabelCalled {
				t.Error("RemoveLabel not called; a non-done latest row without an open PR must lose pilot-in-progress")
			}
			if recovered != 5991 {
				t.Errorf("OnStartupRecovered called with %d, want 5991", recovered)
			}
			if n != 1 {
				t.Errorf("StartupRecover() returned %d, want 1", n)
			}
		})
	}
}

// TestCleaner_StartupRecover_NoExactRowStripsLabel covers GH-5996: an issue
// whose only matching row belongs to another task number (GH-150 for GH-15) has
// no row of its own, so it must not borrow that row's done status.
func TestCleaner_StartupRecover_NoExactRowStripsLabel(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	if err := store.SaveExecution(&memory.Execution{
		ID:          "exec-other-task",
		TaskID:      "GH-150",
		ProjectPath: "/test/project",
		Status:      "completed",
		PRUrl:       "https://github.com/owner/repo/pull/7150",
	}); err != nil {
		t.Fatalf("SaveExecution: %v", err)
	}

	issues := []*Issue{{
		Number:    15,
		Title:     "Crash orphan",
		State:     StateOpen,
		Labels:    []Label{{Name: LabelInProgress}},
		UpdatedAt: time.Now().Add(-3 * time.Hour),
	}}

	var mu sync.Mutex
	var removeLabelCalled bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues":
			_ = json.NewEncoder(w).Encode(issues)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/pulls":
			_ = json.NewEncoder(w).Encode([]*PullRequest{})
		case r.Method == http.MethodDelete && r.URL.Path == "/repos/owner/repo/issues/15/labels/"+LabelInProgress:
			removeLabelCalled = true
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled: true, Interval: 30 * time.Minute, Threshold: 1 * time.Hour,
	})

	n, err := cleaner.StartupRecover(context.Background())
	if err != nil {
		t.Fatalf("StartupRecover() error = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !removeLabelCalled {
		t.Error("RemoveLabel not called; GH-15 must not borrow the done status of GH-150")
	}
	if n != 1 {
		t.Errorf("StartupRecover() returned %d, want 1", n)
	}
}

// runStartupRecoverKeepsLabel drives StartupRecover over a stuck issue 5984
// whose only execution row (if rowStatus != "") is backdated past the 30-minute
// live floor, and asserts the label stays and the callbacks are not invoked.
func runStartupRecoverKeepsLabel(t *testing.T, rowStatus, rowPRURL string, openPR bool) {
	t.Helper()
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	if rowStatus != "" {
		if err := store.SaveExecution(&memory.Execution{
			ID:          "exec-finished",
			TaskID:      "GH-5984",
			ProjectPath: "/test/project",
			Status:      rowStatus,
			PRUrl:       rowPRURL,
		}); err != nil {
			t.Fatalf("SaveExecution: %v", err)
		}
		if _, err := store.DB().Exec(
			`UPDATE executions SET created_at = datetime('now', '-3 hours') WHERE id = 'exec-finished'`,
		); err != nil {
			t.Fatalf("backdate created_at: %v", err)
		}
	}

	issues := []*Issue{{
		Number:    5984,
		Title:     "Restarted issue",
		State:     StateOpen,
		Labels:    []Label{{Name: LabelInProgress}},
		UpdatedAt: time.Now().Add(-3 * time.Hour),
	}}

	var mu sync.Mutex
	var removeLabelCalled bool

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues":
			_ = json.NewEncoder(w).Encode(issues)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/pulls":
			prs := []*PullRequest{}
			if openPR {
				pr := &PullRequest{Number: 7000, State: "open", Head: PRRef{Ref: "pilot/GH-5984"}}
				prs = append(prs, pr)
			}
			_ = json.NewEncoder(w).Encode(prs)
		case r.Method == http.MethodDelete && r.URL.Path == "/repos/owner/repo/issues/5984/labels/"+LabelInProgress:
			removeLabelCalled = true
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	var startupCallbacks, cleanedCallbacks int
	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled: true, Interval: 30 * time.Minute, Threshold: 1 * time.Hour,
	},
		WithOnStartupRecovered(func(int) { startupCallbacks++ }),
		WithOnInProgressCleaned(func(int) { cleanedCallbacks++ }),
	)

	n, err := cleaner.StartupRecover(context.Background())
	if err != nil {
		t.Fatalf("StartupRecover() error = %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if removeLabelCalled {
		t.Error("RemoveLabel called; pilot-in-progress must stay")
	}
	if startupCallbacks != 0 || cleanedCallbacks != 0 {
		t.Errorf("callbacks invoked (startup=%d, cleaned=%d), want none", startupCallbacks, cleanedCallbacks)
	}
	if n != 0 {
		t.Errorf("StartupRecover() returned %d, want 0", n)
	}
}

// TestCleaner_StartupRecover_NoIssues verifies StartupRecover is a no-op when
// no issues carry the pilot-in-progress label.
func TestCleaner_StartupRecover_NoIssues(t *testing.T) {
	store := createTestStore(t)
	defer func() { _ = store.Close() }()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode([]*Issue{})
	}))
	defer server.Close()

	client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cleaner, _ := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
		Enabled: true, Interval: 30 * time.Minute, Threshold: 1 * time.Hour,
	})

	n, err := cleaner.StartupRecover(context.Background())
	if err != nil {
		t.Fatalf("StartupRecover() error = %v", err)
	}
	if n != 0 {
		t.Errorf("StartupRecover() returned %d, want 0", n)
	}
}

// Helper function to create a test memory store
func createTestStore(t *testing.T) *memory.Store {
	t.Helper()

	tmpDir, err := os.MkdirTemp("", "cleanup-test-*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}

	// Cleanup on test completion
	t.Cleanup(func() {
		_ = os.RemoveAll(tmpDir)
	})

	store, err := memory.NewStore(filepath.Join(tmpDir, "test-db"))
	if err != nil {
		t.Fatalf("Failed to create store: %v", err)
	}

	return store
}

// TestCleaner_QueuedRowKeepsInProgress covers GH-6171: a task whose row is
// still queued (waiting behind a serial lane or a paused admission) is live,
// not abandoned — the stale-label cleaner must not strip pilot-in-progress
// from it, the same as for a running row. A failed row on a stale pilot-failed
// label is removed exactly as before.
func TestCleaner_QueuedRowKeepsInProgress(t *testing.T) {
	tests := []struct {
		name        string
		rowStatus   string
		label       string
		age         time.Duration
		wantRemoved bool
	}{
		{name: "queued row keeps pilot-in-progress", rowStatus: "queued", label: LabelInProgress, age: 2 * time.Hour, wantRemoved: false},
		{name: "pending row keeps pilot-in-progress", rowStatus: "pending", label: LabelInProgress, age: 2 * time.Hour, wantRemoved: false},
		{name: "running row keeps pilot-in-progress", rowStatus: "running", label: LabelInProgress, age: 2 * time.Hour, wantRemoved: false},
		{name: "decomposed row keeps pilot-in-progress", rowStatus: "decomposed", label: LabelInProgress, age: 2 * time.Hour, wantRemoved: false},
		{name: "failed row on a stale pilot-failed label is removed", rowStatus: "failed", label: LabelFailed, age: 25 * time.Hour, wantRemoved: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := createTestStore(t)
			defer func() { _ = store.Close() }()

			if err := store.SaveExecution(&memory.Execution{
				ID:          "exec-6171",
				TaskID:      "GH-6152",
				ProjectPath: "/test/project",
				Status:      tt.rowStatus,
			}); err != nil {
				t.Fatalf("Failed to save execution: %v", err)
			}

			issues := []*Issue{{
				Number:    6152,
				Title:     "Queued retry",
				Labels:    []Label{{Name: tt.label}},
				UpdatedAt: time.Now().Add(-tt.age),
			}}

			var mu sync.Mutex
			removed := false
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/repos/owner/repo/issues":
					_ = json.NewEncoder(w).Encode(issues)
				case r.Method == http.MethodDelete:
					removed = true
					w.WriteHeader(http.StatusOK)
				case r.Method == http.MethodPost:
					_ = json.NewEncoder(w).Encode(&Comment{ID: 1, Body: "cleanup"})
				default:
					w.WriteHeader(http.StatusOK)
				}
			}))
			defer server.Close()

			client := NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
			cleaner, err := NewCleaner(client, store, "owner/repo", &StaleLabelCleanupConfig{
				Enabled:         true,
				Interval:        30 * time.Minute,
				Threshold:       1 * time.Hour,
				FailedThreshold: 24 * time.Hour,
			})
			if err != nil {
				t.Fatalf("NewCleaner() error = %v", err)
			}

			if err := cleaner.Cleanup(context.Background()); err != nil {
				t.Fatalf("Cleanup() error = %v", err)
			}

			mu.Lock()
			defer mu.Unlock()
			if removed != tt.wantRemoved {
				t.Errorf("RemoveLabel called = %v, want %v (row status %q)", removed, tt.wantRemoved, tt.rowStatus)
			}
		})
	}
}
