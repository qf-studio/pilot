package autopilot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	ghadapter "github.com/qf-studio/pilot/internal/adapters/github"
	"github.com/qf-studio/pilot/internal/testutil"
	github "github.com/qf-studio/studio-sdk/sdk/integrations/github"
)

// TestCIAggregation_PendingBeatsFailure_B4 verifies the B4 debounce (TASK-345):
// a failure alongside a still-pending check yields CIPending (wait), not a
// premature CIFailure; a failure with all siblings terminal yields CIFailure.
func TestCIAggregation_PendingBeatsFailure_B4(t *testing.T) {
	m := &CIMonitor{}

	// aggregateStatus (map-based)
	if got := m.aggregateStatus(map[string]CIStatus{"a": CIFailure, "b": CIPending}); got != CIPending {
		t.Errorf("aggregateStatus failure+pending = %v, want CIPending", got)
	}
	if got := m.aggregateStatus(map[string]CIStatus{"a": CIFailure, "b": CISuccess}); got != CIFailure {
		t.Errorf("aggregateStatus failure+success = %v, want CIFailure", got)
	}

	// checkAllRuns (CheckRunsResponse-based)
	failPending := &github.CheckRunsResponse{TotalCount: 2, CheckRuns: []github.CheckRun{
		{Name: "a", Status: github.CheckRunCompleted, Conclusion: github.ConclusionFailure},
		{Name: "b", Status: github.CheckRunInProgress},
	}}
	if got := m.checkAllRuns(failPending); got != CIPending {
		t.Errorf("checkAllRuns failed+in_progress = %v, want CIPending", got)
	}
	failDone := &github.CheckRunsResponse{TotalCount: 2, CheckRuns: []github.CheckRun{
		{Name: "a", Status: github.CheckRunCompleted, Conclusion: github.ConclusionFailure},
		{Name: "b", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
	}}
	if got := m.checkAllRuns(failDone); got != CIFailure {
		t.Errorf("checkAllRuns failed+success = %v, want CIFailure", got)
	}
}

func TestNewCIMonitor(t *testing.T) {
	ghClient := github.NewClient(testutil.FakeGitHubToken)
	cfg := DefaultConfig()

	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	if monitor == nil {
		t.Fatal("NewCIMonitor returned nil")
	}
	if monitor.owner != "owner" {
		t.Errorf("owner = %s, want owner", monitor.owner)
	}
	if monitor.repo != "repo" {
		t.Errorf("repo = %s, want repo", monitor.repo)
	}
	if monitor.pollInterval != cfg.CIPollInterval {
		t.Errorf("pollInterval = %v, want %v", monitor.pollInterval, cfg.CIPollInterval)
	}
	if monitor.waitTimeout != cfg.CIWaitTimeout {
		t.Errorf("waitTimeout = %v, want %v", monitor.waitTimeout, cfg.CIWaitTimeout)
	}
}

func TestNewCIMonitor_DevCITimeout(t *testing.T) {
	ghClient := github.NewClient(testutil.FakeGitHubToken)
	cfg := DefaultConfig()
	cfg.Environment = EnvDev
	cfg.DevCITimeout = 5 * time.Minute
	cfg.CIWaitTimeout = 30 * time.Minute

	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	if monitor == nil {
		t.Fatal("NewCIMonitor returned nil")
	}
	// Dev environment should use DevCITimeout
	if monitor.waitTimeout != cfg.DevCITimeout {
		t.Errorf("waitTimeout = %v, want %v (DevCITimeout for dev env)", monitor.waitTimeout, cfg.DevCITimeout)
	}
}

func TestNewCIMonitor_StageProdUseCIWaitTimeout(t *testing.T) {
	ghClient := github.NewClient(testutil.FakeGitHubToken)

	// Test stage environment
	cfgStage := DefaultConfig()
	cfgStage.Environment = EnvStage
	cfgStage.DevCITimeout = 5 * time.Minute
	cfgStage.CIWaitTimeout = 30 * time.Minute

	monitorStage := NewCIMonitor(ghClient, "owner", "repo", cfgStage)
	if monitorStage.waitTimeout != cfgStage.CIWaitTimeout {
		t.Errorf("stage waitTimeout = %v, want %v (CIWaitTimeout)", monitorStage.waitTimeout, cfgStage.CIWaitTimeout)
	}

	// Test prod environment
	cfgProd := DefaultConfig()
	cfgProd.Environment = EnvProd
	cfgProd.DevCITimeout = 5 * time.Minute
	cfgProd.CIWaitTimeout = 30 * time.Minute

	monitorProd := NewCIMonitor(ghClient, "owner", "repo", cfgProd)
	if monitorProd.waitTimeout != cfgProd.CIWaitTimeout {
		t.Errorf("prod waitTimeout = %v, want %v (CIWaitTimeout)", monitorProd.waitTimeout, cfgProd.CIWaitTimeout)
	}
}

func TestCIMonitor_WaitForCI_Success(t *testing.T) {
	// Mock GitHub client returning success after 2 polls
	pollCount := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pollCount++
		resp := github.CheckRunsResponse{
			TotalCount: 3,
			CheckRuns: []github.CheckRun{
				{Name: "build", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
				{Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
				{Name: "lint", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
			},
		}
		// First poll: pending, subsequent polls: success
		if pollCount == 1 {
			resp.CheckRuns[0].Status = github.CheckRunInProgress
			resp.CheckRuns[0].Conclusion = ""
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cfg := DefaultConfig()
	cfg.CIPollInterval = 10 * time.Millisecond
	cfg.CIWaitTimeout = 1 * time.Second
	cfg.RequiredChecks = []string{"build", "test", "lint"}

	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	status, err := monitor.WaitForCI(context.Background(), "abc1234")
	if err != nil {
		t.Fatalf("WaitForCI() error = %v", err)
	}
	if status != CISuccess {
		t.Errorf("WaitForCI() status = %s, want %s", status, CISuccess)
	}
	if pollCount < 2 {
		t.Errorf("expected at least 2 polls, got %d", pollCount)
	}
}

func TestCIMonitor_WaitForCI_Failure(t *testing.T) {
	// Mock GitHub client returning failure
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := github.CheckRunsResponse{
			TotalCount: 3,
			CheckRuns: []github.CheckRun{
				{Name: "build", Status: github.CheckRunCompleted, Conclusion: github.ConclusionFailure},
				{Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
				{Name: "lint", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
			},
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cfg := DefaultConfig()
	cfg.CIPollInterval = 10 * time.Millisecond
	cfg.CIWaitTimeout = 1 * time.Second
	cfg.RequiredChecks = []string{"build", "test", "lint"}

	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	status, err := monitor.WaitForCI(context.Background(), "abc1234")
	if err != nil {
		t.Fatalf("WaitForCI() error = %v", err)
	}
	if status != CIFailure {
		t.Errorf("WaitForCI() status = %s, want %s", status, CIFailure)
	}
}

func TestCIMonitor_WaitForCI_Timeout(t *testing.T) {
	// Mock GitHub client always returning pending
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := github.CheckRunsResponse{
			TotalCount: 1,
			CheckRuns: []github.CheckRun{
				{Name: "build", Status: github.CheckRunInProgress, Conclusion: ""},
			},
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cfg := DefaultConfig()
	cfg.CIPollInterval = 10 * time.Millisecond
	cfg.CIWaitTimeout = 50 * time.Millisecond
	cfg.RequiredChecks = []string{"build"}

	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	status, err := monitor.WaitForCI(context.Background(), "abc1234")
	if err == nil {
		t.Fatal("WaitForCI() should return timeout error")
	}
	if status != CIPending {
		t.Errorf("WaitForCI() status = %s, want %s", status, CIPending)
	}
}

func TestCIMonitor_WaitForCI_ContextCancelled(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := github.CheckRunsResponse{
			TotalCount: 1,
			CheckRuns: []github.CheckRun{
				{Name: "build", Status: github.CheckRunInProgress, Conclusion: ""},
			},
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cfg := DefaultConfig()
	cfg.CIPollInterval = 100 * time.Millisecond
	cfg.CIWaitTimeout = 10 * time.Second

	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Cancel immediately

	status, err := monitor.WaitForCI(ctx, "abc1234")
	if err == nil {
		t.Fatal("WaitForCI() should return error on context cancellation")
	}
	if status != CIPending {
		t.Errorf("WaitForCI() status = %s, want %s", status, CIPending)
	}
}

func TestCIMonitor_RequiredChecksOnly(t *testing.T) {
	// Verify the allowlist scopes which checks are WAITED on (a still-running,
	// unrequired check must not hold up the gate), while a completed,
	// unrequired FAILURE still blocks (GH-5468 — see
	// TestCIMonitor_UnlistedCheckFailure_GH5468 for the dedicated regression
	// coverage of that override).
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := github.CheckRunsResponse{
			TotalCount: 4,
			CheckRuns: []github.CheckRun{
				{Name: "build", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
				{Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
				{Name: "lint", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess}, // Not required, but green
				{Name: "coverage", Status: github.CheckRunInProgress, Conclusion: ""},                  // Still running but not required
			},
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cfg := DefaultConfig()
	cfg.CIPollInterval = 10 * time.Millisecond
	cfg.CIWaitTimeout = 1 * time.Second
	// Use manual mode with specific required checks
	cfg.CIChecks = &CIChecksConfig{
		Mode:     "manual",
		Required: []string{"build", "test"},
	}

	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	status, err := monitor.WaitForCI(context.Background(), "abc1234")
	if err != nil {
		t.Fatalf("WaitForCI() error = %v", err)
	}
	if status != CISuccess {
		t.Errorf("WaitForCI() status = %s, want %s (a still-running unrequired check must not hold up the gate)", status, CISuccess)
	}
}

func TestCIMonitor_NoRequiredChecks(t *testing.T) {
	// When no required checks are configured, all checks are monitored
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := github.CheckRunsResponse{
			TotalCount: 2,
			CheckRuns: []github.CheckRun{
				{Name: "build", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
				{Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
			},
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cfg := DefaultConfig()
	cfg.CIPollInterval = 10 * time.Millisecond
	cfg.CIWaitTimeout = 1 * time.Second
	cfg.RequiredChecks = []string{} // No required checks

	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	status, err := monitor.WaitForCI(context.Background(), "abc1234")
	if err != nil {
		t.Fatalf("WaitForCI() error = %v", err)
	}
	if status != CISuccess {
		t.Errorf("WaitForCI() status = %s, want %s", status, CISuccess)
	}
}

func TestCIMonitor_NoChecks(t *testing.T) {
	// When no checks exist at all, return pending
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := github.CheckRunsResponse{
			TotalCount: 0,
			CheckRuns:  []github.CheckRun{},
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cfg := DefaultConfig()
	cfg.CIPollInterval = 10 * time.Millisecond
	cfg.CIWaitTimeout = 50 * time.Millisecond
	cfg.RequiredChecks = []string{} // No required checks, monitor all

	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	_, err := monitor.WaitForCI(context.Background(), "abc1234")
	// Should timeout because no checks exist and status stays pending
	if err == nil {
		t.Fatal("WaitForCI() should timeout when no checks exist")
	}
}

func TestCIMonitor_GetFailedChecks(t *testing.T) {
	tests := []struct {
		name       string
		checkRuns  []github.CheckRun
		wantFailed []string
		wantErr    bool
	}{
		{
			name: "multiple failures",
			checkRuns: []github.CheckRun{
				{Name: "build", Conclusion: github.ConclusionFailure},
				{Name: "test", Conclusion: github.ConclusionSuccess},
				{Name: "lint", Conclusion: github.ConclusionFailure},
			},
			wantFailed: []string{"build", "lint"},
			wantErr:    false,
		},
		{
			name: "no failures",
			checkRuns: []github.CheckRun{
				{Name: "build", Conclusion: github.ConclusionSuccess},
				{Name: "test", Conclusion: github.ConclusionSuccess},
			},
			wantFailed: nil,
			wantErr:    false,
		},
		{
			name: "all failures",
			checkRuns: []github.CheckRun{
				{Name: "build", Conclusion: github.ConclusionFailure},
				{Name: "test", Conclusion: github.ConclusionFailure},
			},
			wantFailed: []string{"build", "test"},
			wantErr:    false,
		},
		{
			name:       "empty check runs",
			checkRuns:  []github.CheckRun{},
			wantFailed: nil,
			wantErr:    false,
		},
		{
			// GH-4779 acceptance criterion #6: a cancelled-conclusion check
			// (mapCheckStatus's completed-cancelled case has always been
			// CIFailure) must still be gathered as evidence here — this is
			// the parity the evidence-filter fix guarantees, so a PR whose
			// only failed check was cancelled (e.g. GitHub aborted a sibling
			// job after another one in the same run failed) never falls
			// through to the zero-evidence FailureClassUnknown path for want
			// of a filter that simply forgot about "cancelled".
			name: "cancelled conclusion is gathered as evidence",
			checkRuns: []github.CheckRun{
				{Name: "build", Conclusion: github.ConclusionSuccess},
				{Name: "integration", Conclusion: github.ConclusionCancelled},
			},
			wantFailed: []string{"integration"},
			wantErr:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				resp := github.CheckRunsResponse{
					TotalCount: len(tt.checkRuns),
					CheckRuns:  tt.checkRuns,
				}
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(resp)
			}))
			defer server.Close()

			ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
			cfg := DefaultConfig()

			monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

			failed, err := monitor.GetFailedChecks(context.Background(), "abc1234")
			if (err != nil) != tt.wantErr {
				t.Fatalf("GetFailedChecks() error = %v, wantErr %v", err, tt.wantErr)
			}

			if len(failed) != len(tt.wantFailed) {
				t.Errorf("GetFailedChecks() = %v, want %v", failed, tt.wantFailed)
			}

			for i, name := range failed {
				if i < len(tt.wantFailed) && name != tt.wantFailed[i] {
					t.Errorf("GetFailedChecks()[%d] = %s, want %s", i, name, tt.wantFailed[i])
				}
			}
		})
	}
}

func TestCIMonitor_GetFailedChecks_APIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cfg := DefaultConfig()

	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	_, err := monitor.GetFailedChecks(context.Background(), "abc1234")
	if err == nil {
		t.Error("GetFailedChecks() should return error on API failure")
	}
}

func TestCIMonitor_GetCheckStatus(t *testing.T) {
	tests := []struct {
		name       string
		checkName  string
		checkRuns  []github.CheckRun
		wantStatus CIStatus
		wantErr    bool
	}{
		{
			name:      "check found - success",
			checkName: "build",
			checkRuns: []github.CheckRun{
				{Name: "build", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
			},
			wantStatus: CISuccess,
			wantErr:    false,
		},
		{
			name:      "check found - failure",
			checkName: "build",
			checkRuns: []github.CheckRun{
				{Name: "build", Status: github.CheckRunCompleted, Conclusion: github.ConclusionFailure},
			},
			wantStatus: CIFailure,
			wantErr:    false,
		},
		{
			name:      "check found - in progress",
			checkName: "build",
			checkRuns: []github.CheckRun{
				{Name: "build", Status: github.CheckRunInProgress, Conclusion: ""},
			},
			wantStatus: CIRunning,
			wantErr:    false,
		},
		{
			name:      "check not found",
			checkName: "nonexistent",
			checkRuns: []github.CheckRun{
				{Name: "build", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
			},
			wantStatus: CIPending,
			wantErr:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				resp := github.CheckRunsResponse{
					TotalCount: len(tt.checkRuns),
					CheckRuns:  tt.checkRuns,
				}
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(resp)
			}))
			defer server.Close()

			ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
			cfg := DefaultConfig()

			monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

			status, err := monitor.GetCheckStatus(context.Background(), "abc1234", tt.checkName)
			if (err != nil) != tt.wantErr {
				t.Fatalf("GetCheckStatus() error = %v, wantErr %v", err, tt.wantErr)
			}
			if status != tt.wantStatus {
				t.Errorf("GetCheckStatus() = %s, want %s", status, tt.wantStatus)
			}
		})
	}
}

func TestCIMonitor_MapCheckStatus(t *testing.T) {
	tests := []struct {
		name       string
		status     string
		conclusion string
		want       CIStatus
	}{
		{"queued", github.CheckRunQueued, "", CIRunning},
		{"in_progress", github.CheckRunInProgress, "", CIRunning},
		{"completed success", github.CheckRunCompleted, github.ConclusionSuccess, CISuccess},
		{"completed failure", github.CheckRunCompleted, github.ConclusionFailure, CIFailure},
		{"completed cancelled", github.CheckRunCompleted, github.ConclusionCancelled, CIFailure},
		{"completed timed_out", github.CheckRunCompleted, github.ConclusionTimedOut, CIFailure},
		{"completed skipped", github.CheckRunCompleted, github.ConclusionSkipped, CISuccess},
		{"completed neutral", github.CheckRunCompleted, github.ConclusionNeutral, CISuccess},
		// GH-4779: startup_failure/stale (studio-sdk doesn't vendor these
		// yet, hence the local literals) and action_required must all be
		// explicit CIFailure cases, not fall through to the CIPending
		// default — a job that never started or went stale is a completed
		// failure, not something still in flight.
		{"completed startup_failure", github.CheckRunCompleted, conclusionStartupFailure, CIFailure},
		{"completed stale", github.CheckRunCompleted, conclusionStale, CIFailure},
		{"completed action_required", github.CheckRunCompleted, github.ConclusionActionRequired, CIFailure},
		{"completed unknown", github.CheckRunCompleted, "unknown", CIPending},
		{"unknown status", "unknown", "", CIPending},
		// PR#5981: GitHub wrote the conclusion but never flipped status to
		// completed — a non-empty conclusion is terminal.
		{"stuck in_progress success", github.CheckRunInProgress, github.ConclusionSuccess, CISuccess},
		{"stuck in_progress failure", github.CheckRunInProgress, github.ConclusionFailure, CIFailure},
		{"stuck queued success", github.CheckRunQueued, github.ConclusionSuccess, CISuccess},
		{"in_progress empty conclusion stays running", github.CheckRunInProgress, "", CIRunning},
	}

	ghClient := github.NewClient(testutil.FakeGitHubToken)
	cfg := DefaultConfig()
	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := monitor.mapCheckStatus(tt.status, tt.conclusion)
			if got != tt.want {
				t.Errorf("mapCheckStatus(%s, %s) = %s, want %s", tt.status, tt.conclusion, got, tt.want)
			}
		})
	}
}

// TestCIMonitor_MapCheckStatus_FailureConclusionParity is GH-4779's explicit
// anti-drift guard for acceptance criterion #3: every conclusion that
// mapCheckStatus treats as a completed CIFailure must also be a conclusion
// the evidence-gathering functions (GetFailedChecks, GetFailedCheckLogsByCheck,
// GetFailedCheckExcerpts) collect via isCIFailureConclusion — both sides now
// read the same ciFailureConclusions table, so this test would catch any
// future edit that updates one without the other.
func TestCIMonitor_MapCheckStatus_FailureConclusionParity(t *testing.T) {
	ghClient := github.NewClient(testutil.FakeGitHubToken)
	cfg := DefaultConfig()
	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	allConclusions := []string{
		github.ConclusionSuccess,
		github.ConclusionFailure,
		github.ConclusionCancelled,
		github.ConclusionTimedOut,
		github.ConclusionSkipped,
		github.ConclusionNeutral,
		github.ConclusionActionRequired,
		conclusionStartupFailure,
		conclusionStale,
	}

	for _, conclusion := range allConclusions {
		t.Run(conclusion, func(t *testing.T) {
			mappedFailure := monitor.mapCheckStatus(github.CheckRunCompleted, conclusion) == CIFailure
			gatheredAsEvidence := isCIFailureConclusion(conclusion)
			if mappedFailure != gatheredAsEvidence {
				t.Errorf("conclusion %q: mapCheckStatus treats as CIFailure=%v but isCIFailureConclusion=%v — the two must agree or evidence gathering can silently miss a check the aggregate already counted as failed",
					conclusion, mappedFailure, gatheredAsEvidence)
			}
		})
	}
}

func TestCIMonitor_AggregateStatus(t *testing.T) {
	tests := []struct {
		name     string
		statuses map[string]CIStatus
		want     CIStatus
	}{
		{
			name:     "all success",
			statuses: map[string]CIStatus{"build": CISuccess, "test": CISuccess},
			want:     CISuccess,
		},
		{
			name:     "one failure",
			statuses: map[string]CIStatus{"build": CISuccess, "test": CIFailure},
			want:     CIFailure,
		},
		{
			name:     "one pending",
			statuses: map[string]CIStatus{"build": CISuccess, "test": CIPending},
			want:     CIPending,
		},
		{
			name:     "one running",
			statuses: map[string]CIStatus{"build": CISuccess, "test": CIRunning},
			want:     CIPending,
		},
		{
			// B4 (TASK-345): a failure while a sibling is still pending must NOT
			// declare CIFailure — wait for the suite to finish (premature-close fix).
			name:     "pending defers failure (B4 debounce)",
			statuses: map[string]CIStatus{"build": CIFailure, "test": CIPending},
			want:     CIPending,
		},
		{
			name:     "failure with all siblings terminal",
			statuses: map[string]CIStatus{"build": CIFailure, "test": CISuccess},
			want:     CIFailure,
		},
		{
			name:     "empty statuses",
			statuses: map[string]CIStatus{},
			want:     CISuccess,
		},
	}

	ghClient := github.NewClient(testutil.FakeGitHubToken)
	cfg := DefaultConfig()
	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := monitor.aggregateStatus(tt.statuses)
			if got != tt.want {
				t.Errorf("aggregateStatus() = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestCIMonitor_CheckAllRuns(t *testing.T) {
	tests := []struct {
		name      string
		checkRuns *github.CheckRunsResponse
		want      CIStatus
	}{
		{
			name: "all success",
			checkRuns: &github.CheckRunsResponse{
				TotalCount: 2,
				CheckRuns: []github.CheckRun{
					{Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
					{Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
				},
			},
			want: CISuccess,
		},
		{
			name: "one failure",
			checkRuns: &github.CheckRunsResponse{
				TotalCount: 2,
				CheckRuns: []github.CheckRun{
					{Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
					{Status: github.CheckRunCompleted, Conclusion: github.ConclusionFailure},
				},
			},
			want: CIFailure,
		},
		{
			name: "one pending",
			checkRuns: &github.CheckRunsResponse{
				TotalCount: 2,
				CheckRuns: []github.CheckRun{
					{Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
					{Status: github.CheckRunInProgress, Conclusion: ""},
				},
			},
			want: CIPending,
		},
		{
			name: "no checks",
			checkRuns: &github.CheckRunsResponse{
				TotalCount: 0,
				CheckRuns:  []github.CheckRun{},
			},
			want: CIPending,
		},
	}

	ghClient := github.NewClient(testutil.FakeGitHubToken)
	cfg := DefaultConfig()
	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := monitor.checkAllRuns(tt.checkRuns)
			if got != tt.want {
				t.Errorf("checkAllRuns() = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestCIMonitor_WaitForCI_APIErrorContinues(t *testing.T) {
	// Test that API errors during polling are logged but don't fail the wait
	callCount := 0

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		if callCount == 1 {
			// First call fails
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		// Subsequent calls succeed
		resp := github.CheckRunsResponse{
			TotalCount: 1,
			CheckRuns: []github.CheckRun{
				{Name: "build", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
			},
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cfg := DefaultConfig()
	cfg.CIPollInterval = 10 * time.Millisecond
	cfg.CIWaitTimeout = 1 * time.Second
	cfg.RequiredChecks = []string{"build"}

	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	status, err := monitor.WaitForCI(context.Background(), "abc1234")
	if err != nil {
		t.Fatalf("WaitForCI() should recover from API errors: %v", err)
	}
	if status != CISuccess {
		t.Errorf("WaitForCI() status = %s, want %s", status, CISuccess)
	}
	if callCount < 2 {
		t.Errorf("expected at least 2 calls, got %d", callCount)
	}
}

func TestCIMonitor_WaitForCI_RequiredCheckNotFound(t *testing.T) {
	// Test behavior when a required check doesn't exist in the response
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := github.CheckRunsResponse{
			TotalCount: 1,
			CheckRuns: []github.CheckRun{
				// Only 'build' exists, but 'test' is required
				{Name: "build", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
			},
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cfg := DefaultConfig()
	cfg.CIPollInterval = 10 * time.Millisecond
	cfg.CIWaitTimeout = 50 * time.Millisecond
	// Use manual mode with specific required checks
	cfg.CIChecks = &CIChecksConfig{
		Mode:     "manual",
		Required: []string{"build", "test"}, // 'test' doesn't exist
	}

	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)
	monitor.mismatchGrace = 0 // GH-6862: the verdict at the first call

	// GH-4646: 'test' never appears and 'build' (the only check-run on this
	// SHA) has already completed — a config mismatch, not a transient
	// pending state. WaitForCI must return CIConfigMismatch immediately
	// rather than silently polling CIPending until the timeout elapses (the
	// auth-service/studio-sdk RCA: this exact shape held release-train
	// scopes stuck for a full 30m per carrier attempt, indefinitely).
	status, err := monitor.WaitForCI(context.Background(), "abc1234")
	if err != nil {
		t.Fatalf("WaitForCI() error = %v, want nil (must resolve immediately, not time out)", err)
	}
	if status != CIConfigMismatch {
		t.Errorf("WaitForCI() status = %s, want %s", status, CIConfigMismatch)
	}
}

func TestCIMonitor_GetCIStatus(t *testing.T) {
	// Test GetCIStatus returns point-in-time status
	tests := []struct {
		name       string
		checkRuns  []github.CheckRun
		wantStatus CIStatus
	}{
		{
			name: "all checks success",
			checkRuns: []github.CheckRun{
				{Name: "build", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
				{Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
			},
			wantStatus: CISuccess,
		},
		{
			name: "one check failing",
			checkRuns: []github.CheckRun{
				{Name: "build", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
				{Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionFailure},
			},
			wantStatus: CIFailure,
		},
		{
			name: "one check pending",
			checkRuns: []github.CheckRun{
				{Name: "build", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
				{Name: "test", Status: github.CheckRunQueued, Conclusion: ""},
			},
			wantStatus: CIPending,
		},
		{
			name: "one check running",
			checkRuns: []github.CheckRun{
				{Name: "build", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
				{Name: "test", Status: github.CheckRunInProgress, Conclusion: ""},
			},
			wantStatus: CIPending, // Running maps to pending in aggregate
		},
		{
			// GH-3873: GetCIStatus's sole production caller (verifyCIBeforeMerge) only
			// runs after CI already resolved once for this SHA, so it skips the
			// no-CI discovery grace entirely (skipGrace=true) and falls straight
			// through to the commit-status fallback. The mock server here answers
			// every path with the same TotalCount:0 body, so that fallback also
			// reports no statuses configured → CISuccess, not CIPending.
			name:       "no checks",
			checkRuns:  []github.CheckRun{},
			wantStatus: CISuccess,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				resp := github.CheckRunsResponse{
					TotalCount: len(tt.checkRuns),
					CheckRuns:  tt.checkRuns,
				}
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(resp)
			}))
			defer server.Close()

			ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
			cfg := DefaultConfig()
			cfg.RequiredChecks = []string{} // Check all runs

			monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

			status, err := monitor.GetCIStatus(context.Background(), "abc1234")
			if err != nil {
				t.Fatalf("GetCIStatus() error = %v", err)
			}
			if status != tt.wantStatus {
				t.Errorf("GetCIStatus() status = %s, want %s", status, tt.wantStatus)
			}
		})
	}
}

func TestCIMonitor_AutoDiscovery(t *testing.T) {
	// Test auto mode discovers checks from API and returns correct status
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := github.CheckRunsResponse{
			TotalCount: 3,
			CheckRuns: []github.CheckRun{
				{Name: "build", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
				{Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
				{Name: "lint", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
			},
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cfg := DefaultConfig()
	cfg.CIPollInterval = 10 * time.Millisecond
	cfg.CIWaitTimeout = 1 * time.Second
	// Use auto mode (default when no RequiredChecks set)
	cfg.RequiredChecks = nil
	cfg.CIChecks = &CIChecksConfig{
		Mode:                 "auto",
		DiscoveryGracePeriod: 10 * time.Millisecond,
	}

	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	status, err := monitor.CheckCI(context.Background(), "abc1234")
	if err != nil {
		t.Fatalf("CheckCI() error = %v", err)
	}
	if status != CISuccess {
		t.Errorf("CheckCI() status = %s, want %s", status, CISuccess)
	}

	// Verify discovered checks are stored
	discovered := monitor.GetDiscoveredChecks("abc1234")
	if len(discovered) != 3 {
		t.Errorf("GetDiscoveredChecks() = %v, want 3 checks", discovered)
	}
}

func TestCIMonitor_AutoDiscovery_WithExclusions(t *testing.T) {
	// Test auto mode excludes checks matching patterns
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := github.CheckRunsResponse{
			TotalCount: 4,
			CheckRuns: []github.CheckRun{
				{Name: "build", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
				{Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
				{Name: "codecov/patch", Status: github.CheckRunCompleted, Conclusion: github.ConclusionFailure},     // Should be excluded
				{Name: "coverage-optional", Status: github.CheckRunCompleted, Conclusion: github.ConclusionFailure}, // Should be excluded
			},
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cfg := DefaultConfig()
	cfg.CIPollInterval = 10 * time.Millisecond
	cfg.CIWaitTimeout = 1 * time.Second
	cfg.RequiredChecks = nil
	cfg.CIChecks = &CIChecksConfig{
		Mode:                 "auto",
		Exclude:              []string{"codecov/*", "*-optional"},
		DiscoveryGracePeriod: 10 * time.Millisecond,
	}

	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	// Should succeed because the failing checks are excluded
	status, err := monitor.CheckCI(context.Background(), "abc1234")
	if err != nil {
		t.Fatalf("CheckCI() error = %v", err)
	}
	if status != CISuccess {
		t.Errorf("CheckCI() status = %s, want %s (excluded checks should be ignored)", status, CISuccess)
	}

	// Verify only non-excluded checks are discovered
	discovered := monitor.GetDiscoveredChecks("abc1234")
	if len(discovered) != 2 {
		t.Errorf("GetDiscoveredChecks() = %v, want 2 checks (build, test)", discovered)
	}
}

// TestCIMonitor_GH4310_ScheduledCanaryExcludedFromFailedChecks is the GH-4310
// regression guard for the Exclude-only production path (no `required_checks`
// configured — the actual pilot config only sets `ci_checks.exclude`). It
// mirrors the real incident: a scheduled-canary check run
// ("epic-lifecycle / run", GH-4265's `pilot-canary.yml`, schedule +
// workflow_dispatch, no push trigger) attaches a permanently-failing check
// run to a merged PR's merge SHA. Table-driven per gh-4310.md Step 3:
//
//	(a) canary failure + passing test/lint -> no CIFailure, canary absent from GetFailedChecks
//	(b) canary failure alongside a REAL (non-excluded) failing check -> CIFailure, only the real check reported
//
// This closes a coverage gap left by GH-4307/PR#4320: TestCIMonitor_AutoDiscovery_WithExclusions
// only asserted CheckCI()/GetDiscoveredChecks(), never GetFailedChecks() scoping
// under Exclude, and TestCIMonitor_GetFailedChecks only ever runs with DefaultConfig()
// (no Exclude), so isScopedCheck's exclude branch was never exercised for GetFailedChecks.
func TestCIMonitor_GH4310_ScheduledCanaryExcludedFromFailedChecks(t *testing.T) {
	tests := []struct {
		name       string
		checkRuns  []github.CheckRun
		wantStatus CIStatus
		wantFailed []string
	}{
		{
			name: "scheduled canary fails alone -- excluded, no CIFailure",
			checkRuns: []github.CheckRun{
				{Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
				{Name: "lint", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
				{Name: "epic-lifecycle / run", Status: github.CheckRunCompleted, Conclusion: github.ConclusionFailure},
			},
			wantStatus: CISuccess,
			wantFailed: nil,
		},
		{
			name: "scheduled canary fails alongside a real push-triggered failure -- real failure still fires",
			checkRuns: []github.CheckRun{
				{Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
				{Name: "lint", Status: github.CheckRunCompleted, Conclusion: github.ConclusionFailure},
				{Name: "epic-lifecycle / run", Status: github.CheckRunCompleted, Conclusion: github.ConclusionFailure},
			},
			wantStatus: CIFailure,
			wantFailed: []string{"lint"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				resp := github.CheckRunsResponse{
					TotalCount: len(tt.checkRuns),
					CheckRuns:  tt.checkRuns,
				}
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(resp)
			}))
			defer server.Close()

			ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
			cfg := DefaultConfig()
			cfg.CIPollInterval = 10 * time.Millisecond
			cfg.CIWaitTimeout = 1 * time.Second
			cfg.CIChecks = &CIChecksConfig{
				Mode:                 "auto",
				Exclude:              []string{"epic-lifecycle / run", "version-bump / run"},
				DiscoveryGracePeriod: 10 * time.Millisecond,
			}

			monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

			status, err := monitor.CheckCI(context.Background(), "abc1234")
			if err != nil {
				t.Fatalf("CheckCI() error = %v", err)
			}
			if status != tt.wantStatus {
				t.Errorf("CheckCI() status = %s, want %s", status, tt.wantStatus)
			}

			failed, err := monitor.GetFailedChecks(context.Background(), "abc1234")
			if err != nil {
				t.Fatalf("GetFailedChecks() error = %v", err)
			}
			if len(failed) != len(tt.wantFailed) {
				t.Errorf("GetFailedChecks() = %v, want %v", failed, tt.wantFailed)
			}
			for i, name := range failed {
				if i < len(tt.wantFailed) && name != tt.wantFailed[i] {
					t.Errorf("GetFailedChecks()[%d] = %s, want %s", i, name, tt.wantFailed[i])
				}
			}
		})
	}
}

// TestCIMonitor_AutoMode_RequiredChecksOverrideDiscovery is the GH-4307
// regression guard: a scheduled canary check (e.g. "epic-lifecycle / run")
// can attach a failing check run to the same merge SHA a post-merge monitor
// is watching. Before GH-4307, an explicit Required allowlist was only
// honored in manual mode, so auto-discovery aggregated every check —
// including the unrelated canary — and a single always-red scheduled check
// flipped status to CIFailure.
//
// GH-5468 changed what "out of scope" means: a check merely absent from
// Required is no longer silently ignored on failure (see
// TestCIMonitor_UnlistedCheckFailure_GH5468) — it must be named in
// ci_checks.exclude to be treated as genuinely unrelated. This test's canary
// is therefore excluded explicitly, which is also the correct operator fix
// for a real scheduled canary: name it once in Exclude rather than relying on
// it happening to be absent from Required.
func TestCIMonitor_AutoMode_RequiredChecksOverrideDiscovery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := github.CheckRunsResponse{
			TotalCount: 3,
			CheckRuns: []github.CheckRun{
				{Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
				{Name: "lint", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
				{Name: "epic-lifecycle / run", Status: github.CheckRunCompleted, Conclusion: github.ConclusionFailure}, // unrelated scheduled canary
			},
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cfg := DefaultConfig()
	cfg.CIPollInterval = 10 * time.Millisecond
	cfg.CIWaitTimeout = 1 * time.Second
	cfg.CIChecks = &CIChecksConfig{
		Mode:                 "auto",
		Required:             []string{"test", "lint"},
		Exclude:              []string{"epic-lifecycle / run"},
		DiscoveryGracePeriod: 10 * time.Millisecond,
	}

	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	status, err := monitor.CheckCI(context.Background(), "abc1234")
	if err != nil {
		t.Fatalf("CheckCI() error = %v", err)
	}
	if status != CISuccess {
		t.Errorf("CheckCI() status = %s, want %s (excluded canary check should be ignored)", status, CISuccess)
	}

	failed, err := monitor.GetFailedChecks(context.Background(), "abc1234")
	if err != nil {
		t.Fatalf("GetFailedChecks() error = %v", err)
	}
	if len(failed) != 0 {
		t.Errorf("GetFailedChecks() = %v, want none (canary is excluded via ci_checks.exclude)", failed)
	}
}

func TestCIMonitor_matchesExclude_GlobPatterns(t *testing.T) {
	ghClient := github.NewClient(testutil.FakeGitHubToken)
	cfg := DefaultConfig()
	cfg.CIChecks = &CIChecksConfig{
		Mode: "auto",
		Exclude: []string{
			"codecov/*",       // Glob pattern
			"*-optional",      // Glob pattern
			"skip-me",         // Exact match
			"prefix-*-suffix", // Complex glob
		},
	}

	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	tests := []struct {
		name string
		want bool
	}{
		{"codecov/patch", true},
		{"codecov/project", true},
		{"codecov", false}, // No glob match
		{"test-optional", true},
		{"optional", false}, // Doesn't match *-optional
		{"skip-me", true},   // Exact match
		{"skip-me-too", false},
		{"prefix-x-suffix", true},
		{"prefix--suffix", true},
		{"build", false},
		{"test", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := monitor.matchesExclude(tt.name)
			if got != tt.want {
				t.Errorf("matchesExclude(%q) = %v, want %v", tt.name, got, tt.want)
			}
		})
	}
}

func TestCIMonitor_AutoDiscovery_GracePeriod(t *testing.T) {
	// Test that auto mode waits during grace period when no checks exist
	callCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		resp := github.CheckRunsResponse{
			TotalCount: 0,
			CheckRuns:  []github.CheckRun{},
		}
		// After grace period (3rd call), return checks
		if callCount >= 3 {
			resp = github.CheckRunsResponse{
				TotalCount: 1,
				CheckRuns: []github.CheckRun{
					{Name: "build", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
				},
			}
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cfg := DefaultConfig()
	cfg.CIPollInterval = 10 * time.Millisecond
	cfg.CIWaitTimeout = 1 * time.Second
	cfg.RequiredChecks = nil
	cfg.CIChecks = &CIChecksConfig{
		Mode:                 "auto",
		DiscoveryGracePeriod: 50 * time.Millisecond,
	}

	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	// Wait for CI - should eventually succeed when checks appear
	status, err := monitor.WaitForCI(context.Background(), "abc1234")
	if err != nil {
		t.Fatalf("WaitForCI() error = %v", err)
	}
	if status != CISuccess {
		t.Errorf("WaitForCI() status = %s, want %s", status, CISuccess)
	}
	if callCount < 3 {
		t.Errorf("expected at least 3 calls (waiting for checks), got %d", callCount)
	}
}

func TestCIMonitor_AutoDiscovery_GracePeriodExpired(t *testing.T) {
	// Test that auto mode returns success if grace period expires with no checks
	// and no commit statuses (genuine no-CI repo).
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/owner/repo/commits/abc1234/check-runs":
			resp := github.CheckRunsResponse{TotalCount: 0, CheckRuns: []github.CheckRun{}}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(resp)
		case "/repos/owner/repo/commits/abc1234/status":
			// No commit statuses → genuine no-CI repo
			resp := github.CombinedStatus{State: github.StatusPending, TotalCount: 0, Statuses: []github.CommitStatus{}}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(resp)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cfg := DefaultConfig()
	cfg.CIPollInterval = 10 * time.Millisecond
	cfg.CIWaitTimeout = 1 * time.Second
	cfg.RequiredChecks = nil
	cfg.CIChecks = &CIChecksConfig{
		Mode:                 "auto",
		DiscoveryGracePeriod: 20 * time.Millisecond, // Very short grace period
	}

	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	// First call starts grace period
	status, _ := monitor.CheckCI(context.Background(), "abc1234")
	if status != CIPending {
		t.Errorf("First CheckCI() status = %s, want %s", status, CIPending)
	}

	// Wait for grace period to expire
	time.Sleep(30 * time.Millisecond)

	// Second call should return success after grace period expired
	status, err := monitor.CheckCI(context.Background(), "abc1234")
	if err != nil {
		t.Fatalf("CheckCI() error = %v", err)
	}
	if status != CISuccess {
		t.Errorf("CheckCI() after grace period status = %s, want %s", status, CISuccess)
	}
}

// TestCIMonitor_GetCIStatus_DoesNotRestartGraceAfterResolved is the regression
// test for GH-3873: once a no-CI SHA has resolved to CISuccess via CheckCI
// (grace expired, discoveryStart entry evicted per TASK-357 B6b),
// verifyCIBeforeMerge's GetCIStatus call for the SAME SHA must return
// CISuccess immediately — not restart the grace period and return CIPending.
func TestCIMonitor_GetCIStatus_DoesNotRestartGraceAfterResolved(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/owner/repo/commits/abc1234/check-runs":
			resp := github.CheckRunsResponse{TotalCount: 0, CheckRuns: []github.CheckRun{}}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(resp)
		case "/repos/owner/repo/commits/abc1234/status":
			// No commit statuses → genuine no-CI repo
			resp := github.CombinedStatus{State: github.StatusPending, TotalCount: 0, Statuses: []github.CommitStatus{}}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(resp)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cfg := DefaultConfig()
	cfg.CIPollInterval = 10 * time.Millisecond
	cfg.CIWaitTimeout = 1 * time.Second
	cfg.RequiredChecks = nil
	cfg.CIChecks = &CIChecksConfig{
		Mode:                 "auto",
		DiscoveryGracePeriod: 20 * time.Millisecond, // Very short grace period
	}

	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	// First call (mirrors handleWaitingCI) starts the grace period.
	status, _ := monitor.CheckCI(context.Background(), "abc1234")
	if status != CIPending {
		t.Fatalf("First CheckCI() status = %s, want %s", status, CIPending)
	}

	// Wait for grace period to expire.
	time.Sleep(30 * time.Millisecond)

	// Second CheckCI (still mirrors handleWaitingCI's periodic poll) resolves
	// the SHA to CISuccess and evicts discoveryStart[sha] (TASK-357 B6b).
	status, err := monitor.CheckCI(context.Background(), "abc1234")
	if err != nil {
		t.Fatalf("CheckCI() error = %v", err)
	}
	if status != CISuccess {
		t.Fatalf("CheckCI() after grace period status = %s, want %s", status, CISuccess)
	}

	// This mirrors verifyCIBeforeMerge's pre-merge re-verification. Before the
	// GH-3873 fix, discoveryStart[sha] was gone, so this call would treat the
	// SHA as first-seen, restart the grace period, and return CIPending here —
	// causing "CI checks still pending" merge failures on the very first
	// handleMerging attempt.
	status, err = monitor.GetCIStatus(context.Background(), "abc1234")
	if err != nil {
		t.Fatalf("GetCIStatus() error = %v", err)
	}
	if status != CISuccess {
		t.Errorf("GetCIStatus() after CheckCI resolved = %s, want %s (grace period must not restart)", status, CISuccess)
	}
}

func TestCIMonitor_LegacyRequiredChecksUsesManualMode(t *testing.T) {
	// Test that legacy RequiredChecks config is converted to manual mode
	ghClient := github.NewClient(testutil.FakeGitHubToken)
	cfg := DefaultConfig()
	cfg.RequiredChecks = []string{"build", "test"}
	cfg.CIChecks = nil // No new-style config

	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	if monitor.ciChecks == nil {
		t.Fatal("ciChecks should be set")
	}
	if monitor.ciChecks.Mode != "manual" {
		t.Errorf("ciChecks.Mode = %s, want manual", monitor.ciChecks.Mode)
	}
	if len(monitor.requiredChecks) != 2 {
		t.Errorf("requiredChecks = %v, want [build, test]", monitor.requiredChecks)
	}
}

func TestCIMonitor_NewConfigUsesManualMode(t *testing.T) {
	// Test that CIChecks with manual mode uses Required list
	ghClient := github.NewClient(testutil.FakeGitHubToken)
	cfg := DefaultConfig()
	cfg.RequiredChecks = nil // Ignored when CIChecks is set
	cfg.CIChecks = &CIChecksConfig{
		Mode:     "manual",
		Required: []string{"ci", "deploy"},
	}

	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	if monitor.ciChecks.Mode != "manual" {
		t.Errorf("ciChecks.Mode = %s, want manual", monitor.ciChecks.Mode)
	}
	if len(monitor.requiredChecks) != 2 {
		t.Errorf("requiredChecks = %v, want [ci, deploy]", monitor.requiredChecks)
	}
}

// TestNewCIMonitor_RequiredChecksPrecedence is the GH-4333 regression test:
// RCA of #4331 found that with ci_checks.required empty, the legacy
// required_checks allowlist was silently dropped whenever cfg.CIChecks was
// non-nil (which DefaultConfig always sets) — the operator's believed
// shield was inert with zero warning. Verifies the corrected precedence:
// new key wins when non-empty, legacy is a warned fallback, and both-empty
// logs a startup warning.
func TestNewCIMonitor_RequiredChecksPrecedence(t *testing.T) {
	tests := []struct {
		name           string
		ciChecks       *CIChecksConfig
		requiredChecks []string
		wantRequired   []string
		wantMode       string
		wantLogSubstr  string
	}{
		{
			name:           "new key set, legacy unset",
			ciChecks:       &CIChecksConfig{Mode: "manual", Required: []string{"ci"}},
			requiredChecks: nil,
			wantRequired:   []string{"ci"},
			wantMode:       "manual",
		},
		{
			name:           "legacy only, ci_checks.required empty but ci_checks non-nil",
			ciChecks:       &CIChecksConfig{Mode: "auto", Required: []string{}},
			requiredChecks: []string{"test", "lint"},
			wantRequired:   []string{"test", "lint"},
			wantMode:       "manual",
			wantLogSubstr:  "deprecated required_checks allowlist",
		},
		{
			name:           "legacy only, ci_checks nil",
			ciChecks:       nil,
			requiredChecks: []string{"test", "lint"},
			wantRequired:   []string{"test", "lint"},
			wantMode:       "manual",
			wantLogSubstr:  "deprecated required_checks allowlist",
		},
		{
			name:           "both set, new key wins",
			ciChecks:       &CIChecksConfig{Mode: "manual", Required: []string{"ci"}},
			requiredChecks: []string{"test", "lint"},
			wantRequired:   []string{"ci"},
			wantMode:       "manual",
		},
		{
			name:           "both empty, warns that no allowlist is active",
			ciChecks:       &CIChecksConfig{Mode: "auto", Required: []string{}},
			requiredChecks: nil,
			wantRequired:   nil,
			wantMode:       "auto",
			wantLogSubstr:  "no CI required-checks allowlist configured",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ghClient := github.NewClient(testutil.FakeGitHubToken)
			cfg := DefaultConfig()
			cfg.CIChecks = tt.ciChecks
			cfg.RequiredChecks = tt.requiredChecks

			var buf bytes.Buffer
			h := slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})
			prev := slog.Default()
			slog.SetDefault(slog.New(h))
			defer slog.SetDefault(prev)

			monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

			if len(monitor.requiredChecks) != len(tt.wantRequired) {
				t.Errorf("requiredChecks = %v, want %v", monitor.requiredChecks, tt.wantRequired)
			}
			for i, want := range tt.wantRequired {
				if monitor.requiredChecks[i] != want {
					t.Errorf("requiredChecks = %v, want %v", monitor.requiredChecks, tt.wantRequired)
					break
				}
			}
			if monitor.ciChecks.Mode != tt.wantMode {
				t.Errorf("ciChecks.Mode = %s, want %s", monitor.ciChecks.Mode, tt.wantMode)
			}

			out := buf.String()
			if tt.wantLogSubstr != "" {
				if !strings.Contains(out, "level=WARN") {
					t.Errorf("expected WARN level log, got: %s", out)
				}
				if !strings.Contains(out, tt.wantLogSubstr) {
					t.Errorf("expected log to contain %q, got: %s", tt.wantLogSubstr, out)
				}
			} else if strings.Contains(out, "level=WARN") {
				t.Errorf("expected no WARN log, got: %s", out)
			}
		})
	}
}

// TestCIMonitor_GetCheckLogs verifies GetCheckLogs (GH-4329) fetches logs for
// completed check runs regardless of conclusion — unlike GetFailedCheckLogsByCheck,
// a successful (or skipped) run's output must be included so the test-evidence
// gate can inspect what a *passing* test job actually did.
func TestCIMonitor_GetCheckLogs(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/owner/repo/commits/abc123/check-runs":
			resp := github.CheckRunsResponse{
				TotalCount: 2,
				CheckRuns: []github.CheckRun{
					{ID: 100, Name: "test", Status: "completed", Conclusion: "success"},
					{ID: 101, Name: "build", Status: "in_progress"},
				},
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(resp)
		case "/repos/owner/repo/actions/jobs/100/logs":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("ok  \tgithub.com/qf-studio/pilot/internal/fleet\t0.010s"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cfg := DefaultConfig()
	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	logs := monitor.GetCheckLogs(context.Background(), "abc123", 2000)

	if !contains(logs, "=== test ===") {
		t.Errorf("logs should contain the successful check's header, got %q", logs)
	}
	if !contains(logs, "ok") {
		t.Errorf("logs should contain the successful check's output, got %q", logs)
	}
	if contains(logs, "=== build ===") {
		t.Errorf("logs should not include the still-running check, got %q", logs)
	}
}

// TestCIMonitor_CommitStatusFallback tests the fallback to the GitHub commit-status
// API when check-runs returns empty. Providers like CircleCI, Jenkins, and Travis
// use the statuses API exclusively, so empty check-runs must not auto-approve.
func TestCIMonitor_CommitStatusFallback(t *testing.T) {
	tests := []struct {
		name          string
		combinedState string
		totalCount    int
		wantStatus    CIStatus
	}{
		{
			name:          "failing combined status → CIFailure",
			combinedState: github.StatusFailure,
			totalCount:    1,
			wantStatus:    CIFailure,
		},
		{
			name:          "error combined status → CIFailure",
			combinedState: github.StatusError,
			totalCount:    1,
			wantStatus:    CIFailure,
		},
		{
			name:          "pending combined status → CIPending",
			combinedState: github.StatusPending,
			totalCount:    1,
			wantStatus:    CIPending,
		},
		{
			name:          "empty combined statuses (TotalCount=0) → CISuccess",
			combinedState: github.StatusPending, // GitHub returns "pending" with no statuses
			totalCount:    0,
			wantStatus:    CISuccess,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/owner/repo/commits/abc1234/check-runs":
					resp := github.CheckRunsResponse{TotalCount: 0, CheckRuns: []github.CheckRun{}}
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(resp)
				case "/repos/owner/repo/commits/abc1234/status":
					resp := github.CombinedStatus{
						State:      tt.combinedState,
						TotalCount: tt.totalCount,
					}
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(resp)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()

			ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
			cfg := DefaultConfig()
			cfg.RequiredChecks = nil
			cfg.CIChecks = &CIChecksConfig{
				Mode:                 "auto",
				DiscoveryGracePeriod: 20 * time.Millisecond,
			}
			monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

			// First call starts grace period
			firstStatus, _ := monitor.CheckCI(context.Background(), "abc1234")
			if firstStatus != CIPending {
				t.Errorf("first CheckCI() = %s, want %s", firstStatus, CIPending)
			}

			// Wait for grace period to expire
			time.Sleep(30 * time.Millisecond)

			// Second call: grace period expired, fallback to commit-status API
			status, err := monitor.CheckCI(context.Background(), "abc1234")
			if err != nil {
				t.Fatalf("CheckCI() error = %v", err)
			}
			if status != tt.wantStatus {
				t.Errorf("CheckCI() after grace period = %s, want %s", status, tt.wantStatus)
			}
		})
	}
}

func TestCIMonitor_CommitStatusFallback_APIError(t *testing.T) {
	// GH-5233: a failed combined-status lookup is not evidence CI passed —
	// it must hold (CIPending), not resolve to CISuccess. Before this fix, an
	// API error was the one path that could unblock a merge without CI ever
	// actually reporting.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/owner/repo/commits/abc1234/check-runs":
			resp := github.CheckRunsResponse{TotalCount: 0, CheckRuns: []github.CheckRun{}}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(resp)
		case "/repos/owner/repo/commits/abc1234/status":
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cfg := DefaultConfig()
	cfg.RequiredChecks = nil
	cfg.CIChecks = &CIChecksConfig{
		Mode:                 "auto",
		DiscoveryGracePeriod: 20 * time.Millisecond,
	}
	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	// Start grace period
	_, _ = monitor.CheckCI(context.Background(), "abc1234")
	time.Sleep(30 * time.Millisecond)

	// After grace period, status API fails → hold, do not resolve to success.
	status, err := monitor.CheckCI(context.Background(), "abc1234")
	if err != nil {
		t.Fatalf("CheckCI() error = %v", err)
	}
	if status != CIPending {
		t.Errorf("CheckCI() on status API error = %s, want %s (must not resolve to success on an API error)", status, CIPending)
	}
}

// TestCIMonitor_NoCIRepo_StillResolvesSuccess is the "unaffected" control for
// GH-5233: a repository that has never produced a check-run for ANY sha
// during the monitor's lifetime must keep resolving a checkless SHA to
// CISuccess after the grace period, exactly as it did before this fix.
func TestCIMonitor_NoCIRepo_StillResolvesSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/owner/repo/commits/abc1234/check-runs":
			resp := github.CheckRunsResponse{TotalCount: 0, CheckRuns: []github.CheckRun{}}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(resp)
		case "/repos/owner/repo/commits/abc1234/status":
			resp := github.CombinedStatus{State: github.StatusPending, TotalCount: 0, Statuses: []github.CommitStatus{}}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(resp)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cfg := DefaultConfig()
	cfg.CIPollInterval = 10 * time.Millisecond
	cfg.CIWaitTimeout = 1 * time.Second
	cfg.RequiredChecks = nil
	cfg.CIChecks = &CIChecksConfig{
		Mode:                 "auto",
		DiscoveryGracePeriod: 20 * time.Millisecond,
	}
	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	_, _ = monitor.CheckCI(context.Background(), "abc1234")
	time.Sleep(30 * time.Millisecond)

	status, err := monitor.CheckCI(context.Background(), "abc1234")
	if err != nil {
		t.Fatalf("CheckCI() error = %v", err)
	}
	if status != CISuccess {
		t.Errorf("CheckCI() for a repo that never produced a check-run = %s, want %s (no-CI behavior must be unaffected)", status, CISuccess)
	}
}

// TestCIMonitor_CIBearingRepo_MissingChecksHeld is the GH-5233 regression
// test: once this repo has produced check-runs for SOME sha, a DIFFERENT sha
// that reports zero check-runs after the grace period must be held
// (CIPending), never resolved to CISuccess via the combined-status fallback —
// reproducing qf-studio/pilot-console PR#221 (2026-08-26), where a CI trigger
// failure on a CI-bearing repo let a red PR look green.
func TestCIMonitor_CIBearingRepo_MissingChecksHeld(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/owner/repo/commits/withchecks/check-runs":
			resp := github.CheckRunsResponse{TotalCount: 1, CheckRuns: []github.CheckRun{
				{ID: 1, Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
			}}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(resp)
		case "/repos/owner/repo/commits/nochecks/check-runs":
			resp := github.CheckRunsResponse{TotalCount: 0, CheckRuns: []github.CheckRun{}}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(resp)
		case "/repos/owner/repo/commits/nochecks/status":
			// Actions-only repo: combined-status legitimately reports empty.
			resp := github.CombinedStatus{State: github.StatusPending, TotalCount: 0, Statuses: []github.CommitStatus{}}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(resp)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cfg := DefaultConfig()
	cfg.CIPollInterval = 10 * time.Millisecond
	cfg.CIWaitTimeout = 1 * time.Second
	cfg.RequiredChecks = nil
	cfg.CIChecks = &CIChecksConfig{
		Mode:                 "auto",
		DiscoveryGracePeriod: 20 * time.Millisecond,
	}
	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	// A sibling SHA on this repo has produced check-runs — this is the
	// repo's own recent-history signal that CI is wired up here.
	status, err := monitor.CheckCI(context.Background(), "withchecks")
	if err != nil {
		t.Fatalf("CheckCI(withchecks) error = %v", err)
	}
	if status != CISuccess {
		t.Fatalf("CheckCI(withchecks) = %s, want %s", status, CISuccess)
	}

	// Now a different SHA on the same repo reports zero check-runs. Start
	// the grace period and let it expire.
	status, _ = monitor.CheckCI(context.Background(), "nochecks")
	if status != CIPending {
		t.Fatalf("first CheckCI(nochecks) = %s, want %s", status, CIPending)
	}
	time.Sleep(30 * time.Millisecond)

	status, err = monitor.CheckCI(context.Background(), "nochecks")
	if err != nil {
		t.Fatalf("CheckCI(nochecks) error = %v", err)
	}
	if status != CIPending {
		t.Errorf("CheckCI(nochecks) after grace period on a CI-bearing repo = %s, want %s (must hold, not resolve to success)", status, CIPending)
	}
}

func TestCIMonitor_MapCombinedStatus(t *testing.T) {
	ghClient := github.NewClient(testutil.FakeGitHubToken)
	cfg := DefaultConfig()
	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	tests := []struct {
		name       string
		combined   *github.CombinedStatus
		wantStatus CIStatus
	}{
		{"failure state", &github.CombinedStatus{State: github.StatusFailure, TotalCount: 2}, CIFailure},
		{"error state", &github.CombinedStatus{State: github.StatusError, TotalCount: 1}, CIFailure},
		{"pending state", &github.CombinedStatus{State: github.StatusPending, TotalCount: 1}, CIPending},
		{"success state", &github.CombinedStatus{State: github.StatusSuccess, TotalCount: 2}, CISuccess},
		{"zero total count (no statuses)", &github.CombinedStatus{State: github.StatusPending, TotalCount: 0}, CISuccess},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := monitor.mapCombinedStatus(tt.combined)
			if got != tt.wantStatus {
				t.Errorf("mapCombinedStatus(%+v) = %s, want %s", tt.combined, got, tt.wantStatus)
			}
		})
	}
}

// TestCIMonitor_GetFailedCheckLogsByCheck covers GH-4533: per-check logs
// scoped the same way GetFailedChecks is (isScopedCheck), used to feed
// classifyPRFailure. Unlike GetFailedCheckLogs (single combined string), this
// keeps each check's logs separate along with its job ID, and a log-fetch
// error is preserved as an empty-Logs entry rather than dropped — dropping it
// would let classifyPRFailure wrongly see a partial check list as "all
// infra".
func TestCIMonitor_GetFailedCheckLogsByCheck(t *testing.T) {
	t.Run("fetches per-check logs for failed, in-scope checks only", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/owner/repo/commits/abc123/check-runs":
				resp := github.CheckRunsResponse{
					TotalCount: 3,
					CheckRuns: []github.CheckRun{
						{ID: 100, Name: "lint", Status: "completed", Conclusion: "failure"},
						{ID: 101, Name: "test", Status: "completed", Conclusion: "success"},
						{ID: 102, Name: "build", Status: "completed", Conclusion: "failure"},
					},
				}
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(resp)
			case "/repos/owner/repo/actions/jobs/100/logs":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("lint failure output"))
			case "/repos/owner/repo/actions/jobs/102/logs":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("build failure output"))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer server.Close()

		ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
		cfg := DefaultConfig()
		monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

		results := monitor.GetFailedCheckLogsByCheck(context.Background(), "abc123")

		if len(results) != 2 {
			t.Fatalf("len(results) = %d, want 2 (only failed checks)", len(results))
		}
		byName := make(map[string]FailedCheckLog)
		for _, r := range results {
			byName[r.CheckName] = r
		}
		if lint, ok := byName["lint"]; !ok || lint.JobID != 100 || !contains(lint.Logs, "lint failure output") {
			t.Errorf("lint entry = %+v, want job 100 with lint failure output", lint)
		}
		if build, ok := byName["build"]; !ok || build.JobID != 102 || !contains(build.Logs, "build failure output") {
			t.Errorf("build entry = %+v, want job 102 with build failure output", build)
		}
		if _, ok := byName["test"]; ok {
			t.Error("passing check 'test' should not appear in results")
		}
	})

	t.Run("log fetch error keeps the check with empty logs, not dropped", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/owner/repo/commits/abc123/check-runs":
				resp := github.CheckRunsResponse{
					TotalCount: 1,
					CheckRuns: []github.CheckRun{
						{ID: 100, Name: "lint", Status: "completed", Conclusion: "failure"},
					},
				}
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(resp)
			case "/repos/owner/repo/actions/jobs/100/logs":
				w.WriteHeader(http.StatusInternalServerError)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer server.Close()

		ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
		cfg := DefaultConfig()
		monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

		results := monitor.GetFailedCheckLogsByCheck(context.Background(), "abc123")

		if len(results) != 1 {
			t.Fatalf("len(results) = %d, want 1 (check preserved despite log fetch error)", len(results))
		}
		if results[0].Logs != "" {
			t.Errorf("Logs = %q, want empty string on fetch error", results[0].Logs)
		}
		if results[0].CheckName != "lint" || results[0].JobID != 100 {
			t.Errorf("result = %+v, want CheckName=lint JobID=100", results[0])
		}
	})

	// GH-5776: an unlisted failed check no longer falls out of scope (it fails
	// the gate per GH-5468); only ci_checks.exclude matches stay out.
	t.Run("respects scoping (excludes ci_checks.exclude-matched failed checks)", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/owner/repo/commits/abc123/check-runs":
				resp := github.CheckRunsResponse{
					TotalCount: 2,
					CheckRuns: []github.CheckRun{
						{ID: 100, Name: "lint", Status: "completed", Conclusion: "failure"},
						{ID: 101, Name: "unrelated-check", Status: "completed", Conclusion: "failure"},
					},
				}
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(resp)
			case "/repos/owner/repo/actions/jobs/100/logs":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("lint failure output"))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer server.Close()

		ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
		cfg := DefaultConfig()
		cfg.RequiredChecks = []string{"lint"}
		cfg.CIChecks = &CIChecksConfig{Mode: "auto", Exclude: []string{"unrelated-check"}}
		monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

		results := monitor.GetFailedCheckLogsByCheck(context.Background(), "abc123")

		if len(results) != 1 {
			t.Fatalf("len(results) = %d, want 1 (excluded unrelated-check out of scope)", len(results))
		}
		if results[0].CheckName != "lint" {
			t.Errorf("CheckName = %q, want lint", results[0].CheckName)
		}
	})

	// GH-4779 acceptance criterion #6: a cancelled-conclusion check must
	// still produce a non-empty evidence entry (with Conclusion populated),
	// not be silently dropped by the same stale-filter bug the structural
	// fix targets — cancelled is one of mapCheckStatus's CIFailure
	// conclusions.
	t.Run("cancelled conclusion is gathered with Conclusion populated", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/owner/repo/commits/abc123/check-runs":
				resp := github.CheckRunsResponse{
					TotalCount: 1,
					CheckRuns: []github.CheckRun{
						{ID: 100, Name: "integration", Status: "completed", Conclusion: "cancelled"},
					},
				}
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(resp)
			case "/repos/owner/repo/actions/jobs/100/logs":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("a sibling job in this run failed, so GitHub cancelled this one"))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer server.Close()

		ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
		cfg := DefaultConfig()
		monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

		results := monitor.GetFailedCheckLogsByCheck(context.Background(), "abc123")

		if len(results) != 1 {
			t.Fatalf("len(results) = %d, want 1 (cancelled conclusion must be gathered as evidence)", len(results))
		}
		if results[0].Conclusion != "cancelled" {
			t.Errorf("Conclusion = %q, want %q", results[0].Conclusion, "cancelled")
		}
	})
}

// TestCIMonitor_GetFailedCheckLogsByCheck_JobsNeverStarted covers GH-4591:
// GetFailedCheckLogsByCheck must populate AnnotationText from the check
// run's own Output.Summary/Text (no extra API call — it rides along with the
// ListCheckRuns response already fetched) and, when a StepLogClient is
// wired, StepsKnown/StepsCount from the jobs API — the two signals
// classifyPRFailure's isJobsNeverStartedInfra needs to recognize a billing
// refusal that never produced a real job log.
func TestCIMonitor_GetFailedCheckLogsByCheck_JobsNeverStarted(t *testing.T) {
	t.Run("populates AnnotationText from check-run Output and StepsCount from jobs API", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/owner/repo/commits/abc123/check-runs":
				resp := github.CheckRunsResponse{
					TotalCount: 1,
					CheckRuns: []github.CheckRun{
						{
							ID:         100,
							Name:       "build",
							Status:     "completed",
							Conclusion: "failure",
							Output: &github.CheckOutput{
								Title:   "Billing error",
								Summary: "The job was not started because recent account payments have failed or your spending limit needs to be increased.",
							},
						},
					},
				}
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(resp)
			case "/repos/owner/repo/actions/jobs/100/logs":
				// A job that never started has no log at all.
				w.WriteHeader(http.StatusNotFound)
			case "/repos/owner/repo/actions/jobs/100":
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(ghadapter.WorkflowJob{
					ID:     100,
					Name:   "build",
					Status: "completed",
					Steps:  []ghadapter.JobStep{},
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer server.Close()

		sdkClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
		adapterClient := ghadapter.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
		monitor := NewCIMonitor(sdkClient, "owner", "repo", DefaultConfig())
		monitor.SetStepLogClient(adapterClient)

		results := monitor.GetFailedCheckLogsByCheck(context.Background(), "abc123")

		if len(results) != 1 {
			t.Fatalf("len(results) = %d, want 1", len(results))
		}
		got := results[0]
		if !strings.Contains(got.AnnotationText, "was not started") {
			t.Errorf("AnnotationText = %q, want it to contain the billing-refusal phrase", got.AnnotationText)
		}
		if !got.StepsKnown {
			t.Error("StepsKnown = false, want true (jobs API lookup succeeded)")
		}
		if got.StepsCount != 0 {
			t.Errorf("StepsCount = %d, want 0", got.StepsCount)
		}
		if classifyPRFailure(results) != FailureClassInfraBilling {
			t.Errorf("classifyPRFailure(results) = %q, want %q", classifyPRFailure(results), FailureClassInfraBilling)
		}
	})

	t.Run("StepsKnown stays false when no StepLogClient is wired", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/repos/owner/repo/commits/abc123/check-runs":
				resp := github.CheckRunsResponse{
					TotalCount: 1,
					CheckRuns: []github.CheckRun{
						{ID: 100, Name: "build", Status: "completed", Conclusion: "failure"},
					},
				}
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(resp)
			case "/repos/owner/repo/actions/jobs/100/logs":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte("build failure output"))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer server.Close()

		ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
		monitor := NewCIMonitor(ghClient, "owner", "repo", DefaultConfig())
		// Deliberately do not call SetStepLogClient.

		results := monitor.GetFailedCheckLogsByCheck(context.Background(), "abc123")

		if len(results) != 1 {
			t.Fatalf("len(results) = %d, want 1", len(results))
		}
		if results[0].StepsKnown {
			t.Error("StepsKnown = true, want false when no StepLogClient is wired")
		}
	})
}

// gh7069BillingAnnotation is GitHub's billing-refusal message as it arrived
// on 2026-12-14: the only text of the check run, in one failure annotation.
const gh7069BillingAnnotation = "The job was not started because recent account payments have failed or your spending limit needs to be increased. Please check the 'Billing & plans' section in your settings"

// TestCIMonitor_GetFailedCheckLogsByCheck_BillingTextInAnnotation covers
// GH-7069: a check run whose output title, summary and text are null and
// whose job log is empty gets its failure annotations read into
// AnnotationText, so the billing refusal GitHub reports only there reaches
// isJobsNeverStartedInfra. A check with a log or an output text gets no
// annotations request.
func TestCIMonitor_GetFailedCheckLogsByCheck_BillingTextInAnnotation(t *testing.T) {
	thirtyFailures := make([]ghadapter.CheckRunAnnotation, 30)
	for i := range thirtyFailures {
		thirtyFailures[i] = ghadapter.CheckRunAnnotation{AnnotationLevel: "failure", Message: fmt.Sprintf("failure-%02d", i)}
	}

	tests := []struct {
		name         string
		output       *github.CheckOutput
		log          string // "" -> the logs route answers 404
		annStatus    int
		anns         []ghadapter.CheckRunAnnotation
		wantAnnCalls int32
		wantClass    FailureClass
		check        func(t *testing.T, text string)
	}{
		{
			name:         "billing text only in the annotation",
			output:       &github.CheckOutput{},
			annStatus:    http.StatusOK,
			anns:         []ghadapter.CheckRunAnnotation{{AnnotationLevel: "failure", Message: gh7069BillingAnnotation}},
			wantAnnCalls: 1,
			wantClass:    FailureClassInfraBilling,
			check: func(t *testing.T, text string) {
				if text != gh7069BillingAnnotation {
					t.Errorf("AnnotationText = %q, want the billing message", text)
				}
			},
		},
		{
			name:         "annotations route answers 500",
			annStatus:    http.StatusInternalServerError,
			wantAnnCalls: 1,
			wantClass:    FailureClassCode,
			check: func(t *testing.T, text string) {
				if text != "" {
					t.Errorf("AnnotationText = %q, want empty on an annotations error", text)
				}
			},
		},
		{
			name:         "check with a log gets no annotations request",
			log:          "FAIL: TestSomething\nexpected 1, got 2",
			annStatus:    http.StatusOK,
			anns:         []ghadapter.CheckRunAnnotation{{AnnotationLevel: "failure", Message: gh7069BillingAnnotation}},
			wantAnnCalls: 0,
			wantClass:    FailureClassCode,
			check: func(t *testing.T, text string) {
				if text != "" {
					t.Errorf("AnnotationText = %q, want empty (annotations not read for a check with a log)", text)
				}
			},
		},
		{
			name:         "output title alone holds the billing text",
			output:       &github.CheckOutput{Title: gh7069BillingAnnotation},
			annStatus:    http.StatusOK,
			wantAnnCalls: 0,
			wantClass:    FailureClassInfraBilling,
			check: func(t *testing.T, text string) {
				if text != gh7069BillingAnnotation {
					t.Errorf("AnnotationText = %q, want the output title", text)
				}
			},
		},
		{
			name:      "warning annotation is not added, title joins message",
			annStatus: http.StatusOK,
			anns: []ghadapter.CheckRunAnnotation{
				{AnnotationLevel: "warning", Message: "Node.js 16 actions are deprecated"},
				{AnnotationLevel: "failure", Title: "Billing", Message: "spending limit reached"},
			},
			wantAnnCalls: 1,
			wantClass:    FailureClassInfraBilling,
			check: func(t *testing.T, text string) {
				if strings.Contains(text, "deprecated") {
					t.Errorf("AnnotationText = %q, must not hold a warning annotation", text)
				}
				if text != "Billing\nspending limit reached" {
					t.Errorf("AnnotationText = %q, want title and message of the failure annotation", text)
				}
			},
		},
		{
			name:         "message of 2000 characters is cut to 500",
			annStatus:    http.StatusOK,
			anns:         []ghadapter.CheckRunAnnotation{{AnnotationLevel: "failure", Message: strings.Repeat("x", 2000)}},
			wantAnnCalls: 1,
			wantClass:    FailureClassCode,
			check: func(t *testing.T, text string) {
				if len(text) != 500 {
					t.Errorf("len(AnnotationText) = %d, want 500", len(text))
				}
			},
		},
		{
			name:         "30 annotations give at most 10",
			annStatus:    http.StatusOK,
			anns:         thirtyFailures,
			wantAnnCalls: 1,
			wantClass:    FailureClassCode,
			check: func(t *testing.T, text string) {
				if lines := strings.Split(text, "\n"); len(lines) != 10 {
					t.Errorf("AnnotationText has %d lines, want 10: %q", len(lines), text)
				}
				if strings.Contains(text, "failure-10") {
					t.Errorf("AnnotationText = %q, must stop after 10 annotations", text)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var annCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/owner/repo/commits/abc123/check-runs":
					resp := github.CheckRunsResponse{
						TotalCount: 1,
						CheckRuns: []github.CheckRun{
							{ID: 100, Name: "build", Status: "completed", Conclusion: "failure", Output: tt.output},
						},
					}
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(resp)
				case "/repos/owner/repo/actions/jobs/100/logs":
					if tt.log == "" {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(tt.log))
				case "/repos/owner/repo/check-runs/100/annotations":
					annCalls.Add(1)
					w.WriteHeader(tt.annStatus)
					if tt.annStatus == http.StatusOK {
						_ = json.NewEncoder(w).Encode(tt.anns)
					}
				default:
					// The jobs route (step data) answers 404: no step count.
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer server.Close()

			sdkClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
			adapterClient := ghadapter.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
			monitor := NewCIMonitor(sdkClient, "owner", "repo", DefaultConfig())
			monitor.SetStepLogClient(adapterClient)

			results := monitor.GetFailedCheckLogsByCheck(context.Background(), "abc123")

			if len(results) != 1 {
				t.Fatalf("len(results) = %d, want 1", len(results))
			}
			if results[0].StepsKnown {
				t.Fatal("StepsKnown = true, want false (the jobs route answers 404)")
			}
			if got := annCalls.Load(); got != tt.wantAnnCalls {
				t.Errorf("annotations requests = %d, want %d", got, tt.wantAnnCalls)
			}
			tt.check(t, results[0].AnnotationText)

			c := NewController(DefaultConfig(), sdkClient, nil, "owner", "repo")
			if got := c.classifyCIFailure(context.Background(), results).Class; got != tt.wantClass {
				t.Errorf("classifyCIFailure class = %q, want %q", got, tt.wantClass)
			}
		})
	}
}

// TestLatestCheckRunsByName is the unit test for the GH-4781 dedup helper:
// a SHA carrying more than one check-run per name (a rerun/recovery workflow
// creates a new check suite rather than replacing the old one) must collapse
// to exactly one entry per name — the one with the highest check-run ID,
// regardless of the order runs appear in the API response.
func TestLatestCheckRunsByName(t *testing.T) {
	tests := []struct {
		name string
		in   []github.CheckRun
		want []github.CheckRun
	}{
		{
			name: "old failed attempt then new passing attempt for same name",
			in: []github.CheckRun{
				{ID: 100, Name: "test", Conclusion: github.ConclusionFailure},
				{ID: 200, Name: "test", Conclusion: github.ConclusionSuccess},
			},
			want: []github.CheckRun{
				{ID: 200, Name: "test", Conclusion: github.ConclusionSuccess},
			},
		},
		{
			name: "old passing attempt then new failing attempt for same name (reversed)",
			in: []github.CheckRun{
				{ID: 100, Name: "test", Conclusion: github.ConclusionSuccess},
				{ID: 200, Name: "test", Conclusion: github.ConclusionFailure},
			},
			want: []github.CheckRun{
				{ID: 200, Name: "test", Conclusion: github.ConclusionFailure},
			},
		},
		{
			name: "newest attempt appears first in the API response",
			in: []github.CheckRun{
				{ID: 200, Name: "test", Conclusion: github.ConclusionSuccess},
				{ID: 100, Name: "test", Conclusion: github.ConclusionFailure},
			},
			want: []github.CheckRun{
				{ID: 200, Name: "test", Conclusion: github.ConclusionSuccess},
			},
		},
		{
			name: "single attempt per name is unchanged",
			in: []github.CheckRun{
				{ID: 1, Name: "build", Conclusion: github.ConclusionSuccess},
				{ID: 2, Name: "lint", Conclusion: github.ConclusionFailure},
			},
			want: []github.CheckRun{
				{ID: 1, Name: "build", Conclusion: github.ConclusionSuccess},
				{ID: 2, Name: "lint", Conclusion: github.ConclusionFailure},
			},
		},
		{
			name: "three attempts for one name keeps only the highest id",
			in: []github.CheckRun{
				{ID: 300, Name: "test", Conclusion: github.ConclusionFailure},
				{ID: 100, Name: "test", Conclusion: github.ConclusionFailure},
				{ID: 200, Name: "test", Conclusion: github.ConclusionSuccess},
			},
			want: []github.CheckRun{
				{ID: 300, Name: "test", Conclusion: github.ConclusionFailure},
			},
		},
		{
			name: "empty input",
			in:   []github.CheckRun{},
			want: []github.CheckRun{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := latestCheckRunsByName(tt.in)
			if len(got) != len(tt.want) {
				t.Fatalf("latestCheckRunsByName() = %+v, want %+v", got, tt.want)
			}
			for i, run := range got {
				if run.ID != tt.want[i].ID || run.Name != tt.want[i].Name || run.Conclusion != tt.want[i].Conclusion {
					t.Errorf("latestCheckRunsByName()[%d] = %+v, want %+v", i, run, tt.want[i])
				}
			}
		})
	}
}

// TestCIMonitor_CheckCI_DedupesSupersededCheckRuns is the GH-4781 regression
// test: a SHA with an old (superseded) attempt and a new attempt for the
// same check name must aggregate on the new attempt only, across every
// status-aggregation mode (checkRequiredChecks, checkAutoDiscoveredRuns,
// checkAllRuns). Reproduces the PR#4770 incident — an outage-era failed run
// plus a fresh passing run for the same SHA must resolve to CISuccess, not
// CIFailure on the stale attempt.
func TestCIMonitor_CheckCI_DedupesSupersededCheckRuns(t *testing.T) {
	type mode struct {
		name      string
		configure func(cfg *Config)
		checkRuns func(oldConclusion, newConclusion string) []github.CheckRun
	}

	modes := []mode{
		{
			name: "checkRequiredChecks (required-checks allowlist)",
			configure: func(cfg *Config) {
				cfg.RequiredChecks = []string{"test"}
				cfg.CIChecks = nil
			},
			checkRuns: func(oldC, newC string) []github.CheckRun {
				return []github.CheckRun{
					{ID: 100, Name: "test", Status: github.CheckRunCompleted, Conclusion: oldC},
					{ID: 200, Name: "test", Status: github.CheckRunCompleted, Conclusion: newC},
				}
			},
		},
		{
			name: "checkAutoDiscoveredRuns (auto mode, no required checks)",
			configure: func(cfg *Config) {
				cfg.RequiredChecks = nil
				cfg.CIChecks = &CIChecksConfig{Mode: "auto", DiscoveryGracePeriod: 50 * time.Millisecond}
			},
			checkRuns: func(oldC, newC string) []github.CheckRun {
				return []github.CheckRun{
					{ID: 100, Name: "test", Status: github.CheckRunCompleted, Conclusion: oldC},
					{ID: 200, Name: "test", Status: github.CheckRunCompleted, Conclusion: newC},
				}
			},
		},
		{
			name: "checkAllRuns (manual mode, no required checks)",
			configure: func(cfg *Config) {
				cfg.RequiredChecks = nil
				cfg.CIChecks = &CIChecksConfig{Mode: "manual"}
			},
			checkRuns: func(oldC, newC string) []github.CheckRun {
				return []github.CheckRun{
					{ID: 100, Name: "test", Status: github.CheckRunCompleted, Conclusion: oldC},
					{ID: 200, Name: "test", Status: github.CheckRunCompleted, Conclusion: newC},
				}
			},
		},
	}

	for _, m := range modes {
		t.Run(m.name, func(t *testing.T) {
			t.Run("old failure, new success -> CISuccess", func(t *testing.T) {
				runs := m.checkRuns(github.ConclusionFailure, github.ConclusionSuccess)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					resp := github.CheckRunsResponse{TotalCount: len(runs), CheckRuns: runs}
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(resp)
				}))
				defer server.Close()

				ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
				cfg := DefaultConfig()
				m.configure(cfg)
				monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

				status, err := monitor.CheckCI(context.Background(), "abc1234")
				if err != nil {
					t.Fatalf("CheckCI() error = %v", err)
				}
				if status != CISuccess {
					t.Errorf("CheckCI() with old failure + new success = %s, want %s (stale failure must not count)", status, CISuccess)
				}
			})

			t.Run("old success, new failure -> CIFailure", func(t *testing.T) {
				runs := m.checkRuns(github.ConclusionSuccess, github.ConclusionFailure)
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					resp := github.CheckRunsResponse{TotalCount: len(runs), CheckRuns: runs}
					w.WriteHeader(http.StatusOK)
					_ = json.NewEncoder(w).Encode(resp)
				}))
				defer server.Close()

				ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
				cfg := DefaultConfig()
				m.configure(cfg)
				monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

				status, err := monitor.CheckCI(context.Background(), "abc1234")
				if err != nil {
					t.Fatalf("CheckCI() error = %v", err)
				}
				if status != CIFailure {
					t.Errorf("CheckCI() with old success + new failure = %s, want %s (new attempt's failure must count)", status, CIFailure)
				}
			})
		})
	}
}

// TestCIMonitor_GetFailedChecks_DedupesSupersededAttempts verifies evidence
// gathering agrees with status aggregation (GH-4781 acceptance #1): when the
// latest attempt for a check name passed, GetFailedChecks must not report it
// even though an older, superseded attempt for the same name failed; when
// the latest attempt failed, it must be reported exactly once.
func TestCIMonitor_GetFailedChecks_DedupesSupersededAttempts(t *testing.T) {
	t.Run("old failure superseded by new success yields no evidence", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			resp := github.CheckRunsResponse{
				TotalCount: 2,
				CheckRuns: []github.CheckRun{
					{ID: 100, Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionFailure},
					{ID: 200, Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
				},
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(resp)
		}))
		defer server.Close()

		ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
		monitor := NewCIMonitor(ghClient, "owner", "repo", DefaultConfig())

		failed, err := monitor.GetFailedChecks(context.Background(), "abc1234")
		if err != nil {
			t.Fatalf("GetFailedChecks() error = %v", err)
		}
		if len(failed) != 0 {
			t.Errorf("GetFailedChecks() = %v, want empty (stale failure must not be gathered as evidence)", failed)
		}
	})

	t.Run("old success superseded by new failure yields the new attempt as evidence", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			resp := github.CheckRunsResponse{
				TotalCount: 2,
				CheckRuns: []github.CheckRun{
					{ID: 100, Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
					{ID: 200, Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionFailure},
				},
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(resp)
		}))
		defer server.Close()

		ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
		monitor := NewCIMonitor(ghClient, "owner", "repo", DefaultConfig())

		failed, err := monitor.GetFailedChecks(context.Background(), "abc1234")
		if err != nil {
			t.Fatalf("GetFailedChecks() error = %v", err)
		}
		if len(failed) != 1 || failed[0] != "test" {
			t.Errorf("GetFailedChecks() = %v, want [test] exactly once", failed)
		}
	})
}

// TestCIMonitor_GetFailedCheckLogsByCheck_DedupesSupersededAttempts verifies
// that per-check evidence gathering (GH-4533's classifier input) fetches
// logs from the NEW attempt's job ID, not the stale one — and never returns
// two entries for the same check name.
func TestCIMonitor_GetFailedCheckLogsByCheck_DedupesSupersededAttempts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/owner/repo/commits/abc1234/check-runs":
			resp := github.CheckRunsResponse{
				TotalCount: 2,
				CheckRuns: []github.CheckRun{
					{ID: 100, Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
					{ID: 200, Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionFailure},
				},
			}
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(resp)
		case "/repos/owner/repo/actions/jobs/100/logs":
			// Stale attempt's log must never be consulted.
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("stale outage-era log"))
		case "/repos/owner/repo/actions/jobs/200/logs":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("fresh failure log"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	monitor := NewCIMonitor(ghClient, "owner", "repo", DefaultConfig())

	results := monitor.GetFailedCheckLogsByCheck(context.Background(), "abc1234")

	if len(results) != 1 {
		t.Fatalf("len(results) = %d, want 1 (one entry per check name, not one per attempt)", len(results))
	}
	if results[0].JobID != 200 {
		t.Errorf("results[0].JobID = %d, want 200 (the new attempt's job ID)", results[0].JobID)
	}
	if results[0].Logs != "fresh failure log" {
		t.Errorf("results[0].Logs = %q, want the new attempt's log, not the stale one", results[0].Logs)
	}
}

// TestCIMonitor_GetDiscoveredChecks_DedupesSupersededNames is the regression
// test for the "CI checks discovered" log line (GH-4781 acceptance #3): a
// duplicated name in that line was the tell that superseded check-runs were
// still being aggregated. Once discovery goes through the dedup, a SHA
// carrying two attempts of the same check name must record that name once.
func TestCIMonitor_GetDiscoveredChecks_DedupesSupersededNames(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		resp := github.CheckRunsResponse{
			TotalCount: 3,
			CheckRuns: []github.CheckRun{
				{ID: 100, Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionFailure},
				{ID: 101, Name: "lint", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
				{ID: 200, Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
			},
		}
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer server.Close()

	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL)
	cfg := DefaultConfig()
	cfg.RequiredChecks = nil
	cfg.CIChecks = &CIChecksConfig{Mode: "auto", DiscoveryGracePeriod: 50 * time.Millisecond}
	monitor := NewCIMonitor(ghClient, "owner", "repo", cfg)

	if _, err := monitor.CheckCI(context.Background(), "abc1234"); err != nil {
		t.Fatalf("CheckCI() error = %v", err)
	}

	discovered := monitor.GetDiscoveredChecks("abc1234")
	seen := make(map[string]int)
	for _, name := range discovered {
		seen[name]++
	}
	for name, count := range seen {
		if count > 1 {
			t.Errorf("discovered check %q reported %d times, want 1 (duplicate name is the GH-4781 tell)", name, count)
		}
	}
	if len(discovered) != 2 {
		t.Errorf("GetDiscoveredChecks() = %v, want 2 unique names (test, lint)", discovered)
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(s) > 0 && containsHelper(s, substr))
}

func containsHelper(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

// TestCIMonitor_FailureInScope pins the single scope shared by the gate
// decision and the three failure collectors (GH-5776): a check whose failure
// may fail the gate must also be visible to GetFailedChecks /
// GetFailedCheckLogsByCheck / GetFailedCheckExcerpts.
func TestCIMonitor_FailureInScope(t *testing.T) {
	const unlisted = "Check Wire-Contract Tests"

	tests := []struct {
		name       string
		cfgMut     func(*Config)
		run        github.CheckRun
		wantScope  bool
		wantStatus CIStatus
	}{
		{
			name:       "listed failed",
			cfgMut:     func(c *Config) { c.RequiredChecks = []string{"test", "lint"} },
			run:        github.CheckRun{ID: 1, Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionFailure},
			wantScope:  true,
			wantStatus: CIFailure,
		},
		{
			name:       "unlisted failed (GH-5468 case)",
			cfgMut:     func(c *Config) { c.RequiredChecks = []string{"test", "lint"} },
			run:        github.CheckRun{ID: 2, Name: unlisted, Status: github.CheckRunCompleted, Conclusion: github.ConclusionFailure},
			wantScope:  true,
			wantStatus: CIFailure,
		},
		{
			name: "excluded failed with allowlist",
			cfgMut: func(c *Config) {
				c.RequiredChecks = []string{"test", "lint"}
				c.CIChecks = &CIChecksConfig{Mode: "auto", Exclude: []string{"epic-lifecycle / run"}}
			},
			run:        github.CheckRun{ID: 3, Name: "epic-lifecycle / run", Status: github.CheckRunCompleted, Conclusion: github.ConclusionFailure},
			wantScope:  false,
			wantStatus: CISuccess,
		},
		{
			name: "excluded failed in auto mode without allowlist",
			cfgMut: func(c *Config) {
				c.CIChecks = &CIChecksConfig{Mode: "auto", Exclude: []string{"epic-lifecycle / run"}}
			},
			run:        github.CheckRun{ID: 4, Name: "epic-lifecycle / run", Status: github.CheckRunCompleted, Conclusion: github.ConclusionFailure},
			wantScope:  false,
			wantStatus: CISuccess,
		},
		{
			name:       "listed success",
			cfgMut:     func(c *Config) { c.RequiredChecks = []string{"test", "lint"} },
			run:        github.CheckRun{ID: 5, Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
			wantScope:  true,
			wantStatus: CISuccess,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runs := []github.CheckRun{tt.run}
			// Keep the allowlisted checks green so only tt.run decides the gate.
			for _, name := range []string{"test", "lint"} {
				if name != tt.run.Name {
					runs = append(runs, github.CheckRun{ID: 90, Name: name, Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess})
				}
			}

			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/logs") {
					_, _ = w.Write([]byte("script printed the exact cause"))
					return
				}
				_ = json.NewEncoder(w).Encode(github.CheckRunsResponse{TotalCount: len(runs), CheckRuns: runs})
			}))
			defer server.Close()

			cfg := DefaultConfig()
			cfg.CIPollInterval = 10 * time.Millisecond
			cfg.CIWaitTimeout = time.Second
			tt.cfgMut(cfg)
			monitor := NewCIMonitor(github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL), "owner", "repo", cfg)

			if got := monitor.failureInScope(tt.run.Name); got != tt.wantScope {
				t.Errorf("failureInScope(%q) = %v, want %v", tt.run.Name, got, tt.wantScope)
			}

			status, err := monitor.GetCIStatus(context.Background(), "sha")
			if err != nil {
				t.Fatalf("GetCIStatus: %v", err)
			}
			if status != tt.wantStatus {
				t.Errorf("gate status = %s, want %s", status, tt.wantStatus)
			}

			failing := isCIFailureConclusion(tt.run.Conclusion)
			wantCollected := tt.wantScope && failing

			failed, err := monitor.GetFailedChecks(context.Background(), "sha")
			if err != nil {
				t.Fatalf("GetFailedChecks: %v", err)
			}
			if got := len(failed) == 1 && failed[0] == tt.run.Name; got != wantCollected {
				t.Errorf("GetFailedChecks = %v, collected=%v want %v", failed, got, wantCollected)
			}

			logs := monitor.GetFailedCheckLogsByCheck(context.Background(), "sha")
			if got := len(logs) == 1 && logs[0].CheckName == tt.run.Name && logs[0].Logs != ""; got != wantCollected {
				t.Errorf("GetFailedCheckLogsByCheck = %+v, collected=%v want %v", logs, got, wantCollected)
			}

			excerpts := monitor.GetFailedCheckExcerpts(context.Background(), "sha")
			if got := strings.Contains(excerpts, tt.run.Name); got != wantCollected {
				t.Errorf("GetFailedCheckExcerpts contains %q = %v, want %v (body %q)", tt.run.Name, got, wantCollected, excerpts)
			}

			// The gate and the collectors must agree: a gate failure always has evidence.
			if tt.wantStatus == CIFailure && len(failed) == 0 {
				t.Error("gate failed but GetFailedChecks is empty — zero-evidence drift (GH-5776)")
			}
		})
	}
}

// TestCIMonitor_FailedUnlistedChecks_StuckFailure: an unlisted run whose
// status is stuck at in_progress but whose conclusion is failure still blocks
// (PR#5981 shape — checkRunTerminal, not a direct status read).
func TestCIMonitor_FailedUnlistedChecks_StuckFailure(t *testing.T) {
	tests := []struct {
		name string
		run  github.CheckRun
		want []string
	}{
		{"stuck in_progress failure blocks", github.CheckRun{Name: "drift", Status: github.CheckRunInProgress, Conclusion: github.ConclusionFailure}, []string{"drift"}},
		{"stuck in_progress success does not block", github.CheckRun{Name: "drift", Status: github.CheckRunInProgress, Conclusion: github.ConclusionSuccess}, nil},
		{"in_progress without conclusion does not block", github.CheckRun{Name: "drift", Status: github.CheckRunInProgress}, nil},
		{"completed failure blocks", github.CheckRun{Name: "drift", Status: github.CheckRunCompleted, Conclusion: github.ConclusionFailure}, []string{"drift"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.RequiredChecks = []string{"build"}
			monitor := NewCIMonitor(github.NewClient(testutil.FakeGitHubToken), "owner", "repo", cfg)
			runs := &github.CheckRunsResponse{CheckRuns: []github.CheckRun{
				{Name: "build", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
				tt.run,
			}}
			got := monitor.failedUnlistedChecks(runs, map[string]CIStatus{"build": CISuccess})
			if len(got) != len(tt.want) || (len(got) == 1 && got[0] != tt.want[0]) {
				t.Errorf("failedUnlistedChecks = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestCIMonitor_RequiredCheckMismatch_StuckSuccess: a stuck-success run is
// terminal, so it neither triggers a mismatch when the required name is
// present nor keeps the SHA looking "still executing" when it is not.
func TestCIMonitor_RequiredCheckMismatch_StuckSuccess(t *testing.T) {
	tests := []struct {
		name        string
		required    []string
		runs        []github.CheckRun
		wantMissing []string
		wantOK      bool
	}{
		{
			name:     "stuck success run is the required check: no mismatch",
			required: []string{"build"},
			runs:     []github.CheckRun{{Name: "build", Status: github.CheckRunInProgress, Conclusion: github.ConclusionSuccess}},
		},
		{
			name:     "in_progress without conclusion defers the verdict",
			required: []string{"deploy"},
			runs:     []github.CheckRun{{Name: "build", Status: github.CheckRunInProgress}},
		},
		{
			name:        "stuck success run does not defer a real mismatch",
			required:    []string{"deploy"},
			runs:        []github.CheckRun{{Name: "build", Status: github.CheckRunInProgress, Conclusion: github.ConclusionSuccess}},
			wantMissing: []string{"deploy"},
			wantOK:      true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.RequiredChecks = tt.required
			monitor := NewCIMonitor(github.NewClient(testutil.FakeGitHubToken), "owner", "repo", cfg)
			missing, _, ok := monitor.requiredCheckMismatch(&github.CheckRunsResponse{CheckRuns: tt.runs})
			if ok != tt.wantOK || len(missing) != len(tt.wantMissing) {
				t.Errorf("requiredCheckMismatch = (missing=%v, ok=%v), want (missing=%v, ok=%v)", missing, ok, tt.wantMissing, tt.wantOK)
			}
		})
	}
}

// GH-5991: stuckPromotionLogged tracks only currently stuck runs — a run seen
// with a conclusion but a non-completed status, then observed completed, leaves
// no key behind.
func TestCIMonitor_StuckPromotionLogCleared(t *testing.T) {
	m := &CIMonitor{log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil))}
	count := func() int {
		n := 0
		m.stuckPromotionLogged.Range(func(_, _ any) bool { n++; return true })
		return n
	}
	stuck := github.CheckRun{ID: 7, Name: "build", Status: github.CheckRunInProgress, Conclusion: github.ConclusionSuccess}
	done := stuck
	done.Status = github.CheckRunCompleted

	if got := m.mapCheckRun(stuck); got != CISuccess {
		t.Fatalf("stuck run = %v, want CISuccess", got)
	}
	if got := count(); got != 1 {
		t.Fatalf("stuck run tracked %d keys, want 1", got)
	}
	m.mapCheckRun(stuck)
	if got := count(); got != 1 {
		t.Errorf("a repeat observation tracked %d keys, want 1", got)
	}
	if got := m.mapCheckRun(done); got != CISuccess {
		t.Fatalf("completed run = %v, want CISuccess", got)
	}
	if got := count(); got != 0 {
		t.Errorf("completed run left %d keys, want 0", got)
	}
}

// ---- GH-6283: CI verdict without check runs (fine-grained tokens) ----

// forbiddenCheckRunsBody is the body GitHub answers a fine-grained token with
// on the check-runs route, verbatim from the incident.
const forbiddenCheckRunsBody = `{"message":"Resource not accessible by personal access token","documentation_url":"https://docs.github.com/rest/checks/runs#list-check-runs-for-a-git-reference","status":"403"}`

// fallbackGitHub is a fake GitHub whose check-runs route is refused and whose
// Actions runs, run jobs and combined status routes are scripted per test.
type fallbackGitHub struct {
	checkRunsStatus int    // default 403
	checkRunsBody   string // default forbiddenCheckRunsBody
	checkRunsHeader map[string]string

	runs       []map[string]interface{}
	runsStatus int // 0 = 200
	jobs       map[int64][]map[string]interface{}
	jobsStatus int
	combined   map[string]interface{} // nil = no statuses
	statusCode int

	checkRunsCalls atomic.Int32
	runsCalls      atomic.Int32
}

func (f *fallbackGitHub) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			f.checkRunsCalls.Add(1)
			for k, v := range f.checkRunsHeader {
				w.Header().Set(k, v)
			}
			code, body := f.checkRunsStatus, f.checkRunsBody
			if code == 0 {
				code, body = http.StatusForbidden, forbiddenCheckRunsBody
			}
			w.WriteHeader(code)
			_, _ = w.Write([]byte(body))
		case r.URL.Path == "/repos/owner/repo/actions/runs":
			f.runsCalls.Add(1)
			if f.runsStatus != 0 {
				w.WriteHeader(f.runsStatus)
				_, _ = w.Write([]byte(`{"message":"Resource not accessible by personal access token"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"total_count": len(f.runs), "workflow_runs": f.runs})
		case strings.HasPrefix(r.URL.Path, "/repos/owner/repo/actions/runs/") && strings.HasSuffix(r.URL.Path, "/jobs"):
			if f.jobsStatus != 0 {
				w.WriteHeader(f.jobsStatus)
				_, _ = w.Write([]byte(`{"message":"Not Found"}`))
				return
			}
			id := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/owner/repo/actions/runs/"), "/jobs")
			var runID int64
			_, _ = fmt.Sscanf(id, "%d", &runID)
			jobs := f.jobs[runID]
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"total_count": len(jobs), "jobs": jobs})
		case strings.HasSuffix(r.URL.Path, "/status"):
			if f.statusCode != 0 {
				w.WriteHeader(f.statusCode)
				_, _ = w.Write([]byte(`{"message":"Resource not accessible by personal access token"}`))
				return
			}
			combined := f.combined
			if combined == nil {
				combined = map[string]interface{}{"state": "pending", "total_count": 0, "statuses": []interface{}{}}
			}
			_ = json.NewEncoder(w).Encode(combined)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func (f *fallbackGitHub) monitor(t *testing.T, mutate func(*Config)) *CIMonitor {
	t.Helper()
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	sdkClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, srv.URL)
	stepClient := ghadapter.NewClientWithBaseURL(testutil.FakeGitHubToken, srv.URL)
	cfg := DefaultConfig()
	cfg.CIPollInterval = 10 * time.Millisecond
	cfg.CIWaitTimeout = time.Second
	cfg.RequiredChecks = nil
	cfg.CIChecks = &CIChecksConfig{Mode: "auto", DiscoveryGracePeriod: 30 * time.Millisecond}
	if mutate != nil {
		mutate(cfg)
	}
	m := NewCIMonitor(sdkClient, "owner", "repo", cfg)
	m.SetStepLogClient(stepClient)
	return m
}

func wfRun(id, workflowID int64, name, status, conclusion string, attempt int) map[string]interface{} {
	return map[string]interface{}{
		"id": id, "workflow_id": workflowID, "name": name, "status": status,
		"conclusion": conclusion, "head_sha": "abc1234", "run_attempt": attempt,
	}
}

func commitStatuses(state string, contexts map[string]string) map[string]interface{} {
	statuses := []map[string]interface{}{}
	for name, st := range contexts {
		statuses = append(statuses, map[string]interface{}{"context": name, "state": st})
	}
	return map[string]interface{}{"state": state, "total_count": len(statuses), "statuses": statuses}
}

func TestCIMonitor_CheckRunsForbidden_FallbackVerdict(t *testing.T) {
	tests := []struct {
		name     string
		runs     []map[string]interface{}
		combined map[string]interface{}
		want     CIStatus
	}{
		{
			name: "check-runs forbidden, green Actions run is success",
			runs: []map[string]interface{}{wfRun(1, 10, "CI", "completed", "success", 1)},
			want: CISuccess,
		},
		{
			name: "skipped and neutral runs are green",
			runs: []map[string]interface{}{
				wfRun(1, 10, "CI", "completed", "success", 1),
				wfRun(2, 11, "Docs", "completed", "skipped", 1),
				wfRun(3, 12, "Lint", "completed", "neutral", 1),
			},
			want: CISuccess,
		},
		{
			name: "in-progress run is pending",
			runs: []map[string]interface{}{wfRun(1, 10, "CI", "in_progress", "", 1)},
			want: CIPending,
		},
		{
			name: "waiting run is pending",
			runs: []map[string]interface{}{
				wfRun(1, 10, "CI", "completed", "success", 1),
				wfRun(2, 11, "Deploy", "waiting", "", 1),
			},
			want: CIPending,
		},
		{
			name: "failed run is failure",
			runs: []map[string]interface{}{wfRun(1, 10, "CI", "completed", "failure", 1)},
			want: CIFailure,
		},
		{
			name: "failure waits for a pending sibling",
			runs: []map[string]interface{}{
				wfRun(1, 10, "CI", "completed", "failure", 1),
				wfRun(2, 11, "Lint", "queued", "", 1),
			},
			want: CIPending,
		},
		{
			name:     "failure status context with green runs is failure",
			runs:     []map[string]interface{}{wfRun(1, 10, "CI", "completed", "success", 1)},
			combined: commitStatuses("failure", map[string]string{"ci/other": "failure"}),
			want:     CIFailure,
		},
		{
			name:     "error status context is failure",
			runs:     []map[string]interface{}{wfRun(1, 10, "CI", "completed", "success", 1)},
			combined: commitStatuses("error", map[string]string{"ci/other": "error"}),
			want:     CIFailure,
		},
		{
			name:     "pending status context holds green runs",
			runs:     []map[string]interface{}{wfRun(1, 10, "CI", "completed", "success", 1)},
			combined: commitStatuses("pending", map[string]string{"ci/other": "pending"}),
			want:     CIPending,
		},
		{
			name:     "success status context with green runs is success",
			runs:     []map[string]interface{}{wfRun(1, 10, "CI", "completed", "success", 1)},
			combined: commitStatuses("success", map[string]string{"ci/other": "success"}),
			want:     CISuccess,
		},
		{
			name: "two attempts of one workflow, first failed, second success",
			runs: []map[string]interface{}{
				wfRun(1, 10, "CI", "completed", "failure", 1),
				wfRun(1, 10, "CI", "completed", "success", 2),
			},
			want: CISuccess,
		},
		{
			name: "two attempts of one workflow, newest still running",
			runs: []map[string]interface{}{
				wfRun(1, 10, "CI", "completed", "success", 1),
				wfRun(1, 10, "CI", "in_progress", "", 2),
			},
			want: CIPending,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gh := &fallbackGitHub{runs: tt.runs, combined: tt.combined}
			m := gh.monitor(t, nil)
			got, err := m.CheckCI(context.Background(), "abc1234")
			if err != nil {
				t.Fatalf("CheckCI() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("CheckCI() = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestCIMonitor_CheckRunsForbidden_RemembersAndSkipsCheckRuns(t *testing.T) {
	gh := &fallbackGitHub{runs: []map[string]interface{}{wfRun(1, 10, "CI", "completed", "success", 1)}}
	m := gh.monitor(t, nil)
	for i := 0; i < 3; i++ {
		if got, err := m.CheckCI(context.Background(), "abc1234"); err != nil || got != CISuccess {
			t.Fatalf("poll %d: CheckCI() = %s, %v, want success", i+1, got, err)
		}
	}
	if n := gh.checkRunsCalls.Load(); n != 1 {
		t.Errorf("check-runs calls = %d, want 1 (later polls must skip the forbidden call)", n)
	}
	if n := gh.runsCalls.Load(); n != 3 {
		t.Errorf("Actions runs calls = %d, want 3", n)
	}
	if !m.hasEverSeenCheckRuns() {
		t.Error("a seen workflow run must count as a seen check run")
	}
}

func TestCIMonitor_CheckRunsForbidden_ZeroRunsZeroStatusesFollowGracePeriod(t *testing.T) {
	gh := &fallbackGitHub{} // no runs, combined status with total_count 0 (state pending)
	m := gh.monitor(t, nil)

	// A combined status with zero statuses must add nothing: the first poll
	// starts the discovery grace period instead of resolving to success.
	got, err := m.CheckCI(context.Background(), "abc1234")
	if err != nil {
		t.Fatalf("CheckCI() error = %v", err)
	}
	if got != CIPending {
		t.Fatalf("first poll with zero runs and zero statuses = %s, want %s (grace period)", got, CIPending)
	}
	m.mu.RLock()
	_, started := m.discoveryStart["abc1234"]
	m.mu.RUnlock()
	if !started {
		t.Error("discovery grace period not started")
	}

	// Within the grace period it stays pending; past it the repo with no CI
	// at all resolves exactly as zero check runs do today.
	time.Sleep(50 * time.Millisecond)
	got, err = m.CheckCI(context.Background(), "abc1234")
	if err != nil {
		t.Fatalf("CheckCI() after grace error = %v", err)
	}
	if got != CISuccess {
		t.Errorf("after the grace period = %s, want %s", got, CISuccess)
	}
}

func TestCIMonitor_CheckRunsForbidden_RepoWithPriorRunsHoldsEmptySha(t *testing.T) {
	gh := &fallbackGitHub{runs: []map[string]interface{}{wfRun(1, 10, "CI", "completed", "success", 1)}}
	m := gh.monitor(t, nil)
	if got, err := m.CheckCI(context.Background(), "abc1234"); err != nil || got != CISuccess {
		t.Fatalf("seed poll = %s, %v", got, err)
	}

	gh.runs = nil
	_, _ = m.CheckCI(context.Background(), "other00")
	time.Sleep(50 * time.Millisecond)
	got, err := m.CheckCI(context.Background(), "other00")
	if err != nil {
		t.Fatalf("CheckCI() error = %v", err)
	}
	if got != CIPending {
		t.Errorf("sha without runs on a repo that has had runs = %s, want %s (GH-5233 hold)", got, CIPending)
	}
}

func TestCIMonitor_CheckRunsForbidden_Unreadable(t *testing.T) {
	green := []map[string]interface{}{wfRun(1, 10, "CI", "completed", "success", 1)}
	tests := []struct {
		name        string
		gh          *fallbackGitHub
		wantSources []string
	}{
		{"Actions 403", &fallbackGitHub{runsStatus: http.StatusForbidden}, []string{"actions runs"}},
		{"Actions 404", &fallbackGitHub{runsStatus: http.StatusNotFound}, []string{"actions runs"}},
		{"statuses 403", &fallbackGitHub{runs: green, statusCode: http.StatusForbidden}, []string{"commit statuses"}},
		{"both 403", &fallbackGitHub{runsStatus: http.StatusForbidden, statusCode: http.StatusForbidden}, []string{"actions runs", "commit statuses"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := tt.gh.monitor(t, nil)
			got, err := m.CheckCI(context.Background(), "abc1234")
			var unreadable *ErrCIUnreadable
			if !errors.As(err, &unreadable) {
				t.Fatalf("CheckCI() error = %v, want *ErrCIUnreadable", err)
			}
			if !errors.Is(err, &ErrCIUnreadable{}) {
				t.Error("errors.Is(err, &ErrCIUnreadable{}) = false")
			}
			if got != CIPending {
				t.Errorf("status = %s, want %s", got, CIPending)
			}
			if strings.Join(unreadable.Sources, ",") != strings.Join(tt.wantSources, ",") {
				t.Errorf("Sources = %v, want %v", unreadable.Sources, tt.wantSources)
			}
		})
	}
}

func TestCIMonitor_CheckRunsForbidden_TransientFallbackErrorIsNotUnreadable(t *testing.T) {
	gh := &fallbackGitHub{runsStatus: http.StatusBadRequest}
	m := gh.monitor(t, nil)
	_, err := m.CheckCI(context.Background(), "abc1234")
	if err == nil {
		t.Fatal("CheckCI() error = nil, want the Actions error")
	}
	var unreadable *ErrCIUnreadable
	if errors.As(err, &unreadable) {
		t.Errorf("a 400 from the Actions call must not read as unreadable: %v", err)
	}
}

func TestCIMonitor_CheckRunsRateLimited403_NotForbidden(t *testing.T) {
	gh := &fallbackGitHub{
		checkRunsStatus: http.StatusForbidden,
		checkRunsBody:   `{"message":"You have exceeded a secondary rate limit."}`,
		runs:            []map[string]interface{}{wfRun(1, 10, "CI", "completed", "success", 1)},
	}
	m := gh.monitor(t, nil)
	_, err := m.CheckCI(context.Background(), "abc1234")
	if err == nil {
		t.Fatal("CheckCI() error = nil, want the rate-limit error")
	}
	if n := gh.runsCalls.Load(); n != 0 {
		t.Errorf("Actions runs calls = %d, want 0: a rate limit is not a forbidden token", n)
	}
	if m.checkRunsForbidden.Load() {
		t.Error("a rate-limited 403 was remembered as forbidden")
	}
}

func TestIsCheckRunsForbidden(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"adapter APIError 403", &ghadapter.APIError{StatusCode: 403, Message: "x"}, true},
		{"adapter APIError 404", &ghadapter.APIError{StatusCode: 404, Message: "x"}, false},
		{"adapter rate limit 403", &ghadapter.RateLimitError{StatusCode: 403, Message: "x"}, false},
		{"sdk rate limit 403", &github.RateLimitError{StatusCode: 403, Message: "x"}, false},
		{"sdk plain 403", fmt.Errorf("API error (status 403): %s", forbiddenCheckRunsBody), true},
		{"wrapped sdk plain 403", fmt.Errorf("poll: %w", fmt.Errorf("API error (status 403): x")), true},
		{"500", fmt.Errorf("API error (status 500): x"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ghadapter.IsCheckRunsForbidden(tt.err); got != tt.want {
				t.Errorf("IsCheckRunsForbidden() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCIMonitor_CheckRunsForbidden_RequiredChecksResolveJobNames(t *testing.T) {
	jobs := map[int64][]map[string]interface{}{
		1: {
			{"id": 101, "name": "test", "status": "completed", "conclusion": "success"},
			{"id": 102, "name": "lint", "status": "completed", "conclusion": "success"},
		},
	}
	required := func(names ...string) func(*Config) {
		return func(cfg *Config) {
			cfg.CIChecks = &CIChecksConfig{Mode: "manual", Required: names, DiscoveryGracePeriod: 30 * time.Millisecond}
		}
	}
	tests := []struct {
		name     string
		runs     []map[string]interface{}
		jobs     map[int64][]map[string]interface{}
		combined map[string]interface{}
		required []string
		want     CIStatus
	}{
		{
			name:     "required job names all green",
			runs:     []map[string]interface{}{wfRun(1, 10, "CI", "completed", "success", 1)},
			jobs:     jobs,
			required: []string{"test", "lint"},
			want:     CISuccess,
		},
		{
			name: "required job failed",
			runs: []map[string]interface{}{wfRun(1, 10, "CI", "completed", "failure", 1)},
			jobs: map[int64][]map[string]interface{}{1: {
				{"id": 101, "name": "test", "status": "completed", "conclusion": "failure"},
				{"id": 102, "name": "lint", "status": "completed", "conclusion": "success"},
			}},
			required: []string{"test", "lint"},
			want:     CIFailure,
		},
		{
			name: "required job still running",
			runs: []map[string]interface{}{wfRun(1, 10, "CI", "in_progress", "", 1)},
			jobs: map[int64][]map[string]interface{}{1: {
				{"id": 101, "name": "test", "status": "completed", "conclusion": "success"},
				{"id": 102, "name": "lint", "status": "in_progress"},
			}},
			required: []string{"test", "lint"},
			want:     CIPending,
		},
		{
			name:     "required name that is a status context",
			runs:     []map[string]interface{}{wfRun(1, 10, "CI", "completed", "success", 1)},
			jobs:     jobs,
			combined: commitStatuses("success", map[string]string{"ci/external": "success"}),
			required: []string{"test", "ci/external"},
			want:     CISuccess,
		},
		{
			name:     "required name that is neither job nor status context stays pending while CI runs",
			runs:     []map[string]interface{}{wfRun(1, 10, "CI", "in_progress", "", 1), wfRun(2, 11, "Slow", "queued", "", 1)},
			jobs:     jobs,
			required: []string{"test", "missing"},
			want:     CIPending,
		},
		{
			name: "unlisted failing run still fails the gate",
			runs: []map[string]interface{}{
				wfRun(1, 10, "CI", "completed", "success", 1),
				wfRun(2, 11, "Wire-Contract", "completed", "failure", 1),
			},
			jobs:     jobs,
			required: []string{"test", "lint"},
			want:     CIFailure,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gh := &fallbackGitHub{runs: tt.runs, jobs: tt.jobs, combined: tt.combined}
			m := gh.monitor(t, required(tt.required...))
			got, err := m.CheckCI(context.Background(), "abc1234")
			if err != nil {
				t.Fatalf("CheckCI() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("CheckCI() = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestCIMonitor_CheckRunsForbidden_JobsUnreadable(t *testing.T) {
	gh := &fallbackGitHub{
		runs:       []map[string]interface{}{wfRun(1, 10, "CI", "completed", "success", 1)},
		jobsStatus: http.StatusNotFound,
	}
	m := gh.monitor(t, func(cfg *Config) {
		cfg.CIChecks = &CIChecksConfig{Mode: "manual", Required: []string{"test"}, DiscoveryGracePeriod: time.Second}
	})
	_, err := m.CheckCI(context.Background(), "abc1234")
	var unreadable *ErrCIUnreadable
	if !errors.As(err, &unreadable) || len(unreadable.Sources) != 1 || unreadable.Sources[0] != "actions jobs" {
		t.Fatalf("CheckCI() error = %v, want ErrCIUnreadable for actions jobs", err)
	}
}

func TestCIMonitor_CheckRunsForbidden_OtherConsumers(t *testing.T) {
	gh := &fallbackGitHub{runs: []map[string]interface{}{
		wfRun(1, 10, "CI", "completed", "failure", 1),
		wfRun(2, 11, "Lint", "completed", "success", 1),
	}}
	m := gh.monitor(t, nil)
	ctx := context.Background()

	failed, err := m.GetFailedChecks(ctx, "abc1234")
	if err != nil || len(failed) != 1 || failed[0] != "CI" {
		t.Errorf("GetFailedChecks() = %v, %v, want [CI]", failed, err)
	}
	if got, err := m.GetCheckStatus(ctx, "abc1234", "Lint"); err != nil || got != CISuccess {
		t.Errorf("GetCheckStatus(Lint) = %s, %v, want success", got, err)
	}
	if ok, err := m.HasAnyCIConfigured(ctx, "abc1234"); err != nil || !ok {
		t.Errorf("HasAnyCIConfigured() = %v, %v, want true", ok, err)
	}
	// Log collection stays degraded: a workflow-level entry has no job to read.
	for _, l := range m.GetFailedCheckLogsByCheck(ctx, "abc1234") {
		if l.CheckName == "CI" && l.Logs != "" {
			t.Errorf("logs for a workflow-level entry = %q, want empty", l.Logs)
		}
	}
}

func TestLatestWorkflowRuns(t *testing.T) {
	runs := []ghadapter.WorkflowRun{
		{ID: 1, WorkflowID: 10, Name: "CI", RunAttempt: 1, Conclusion: "failure"},
		{ID: 1, WorkflowID: 10, Name: "CI", RunAttempt: 2, Conclusion: "success"},
		{ID: 5, WorkflowID: 11, Name: "Lint", RunAttempt: 1, Conclusion: "failure"},
		{ID: 6, WorkflowID: 11, Name: "Lint", RunAttempt: 1, Conclusion: "success"},
	}
	got := latestWorkflowRuns(runs)
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2: %+v", len(got), got)
	}
	if got[0].Conclusion != "success" || got[0].RunAttempt != 2 {
		t.Errorf("CI kept %+v, want attempt 2", got[0])
	}
	if got[1].ID != 6 {
		t.Errorf("Lint kept run %d, want the higher run ID 6", got[1].ID)
	}
}

// pagedCheckRunsServer serves runs as GitHub does (GH-7250): per_page is 30
// and page is 1 when the query has none, and a page holds 100 runs at most.
func pagedCheckRunsServer(t *testing.T, runs []github.CheckRun) *httptest.Server {
	t.Helper()
	queryInt := func(r *http.Request, key string, fallback int) int {
		if n, err := strconv.Atoi(r.URL.Query().Get(key)); err == nil && n > 0 {
			return n
		}
		return fallback
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/check-runs") {
			http.NotFound(w, r)
			return
		}
		perPage := min(queryInt(r, "per_page", 30), 100)
		start := min((queryInt(r, "page", 1)-1)*perPage, len(runs))
		end := min(start+perPage, len(runs))
		_ = json.NewEncoder(w).Encode(github.CheckRunsResponse{TotalCount: len(runs), CheckRuns: runs[start:end]})
	}))
	t.Cleanup(server.Close)
	return server
}

// passedCheckRuns returns n completed check runs that passed, named check-1
// to check-n.
func passedCheckRuns(n int) []github.CheckRun {
	runs := make([]github.CheckRun, n)
	for i := range runs {
		runs[i] = github.CheckRun{
			ID:         int64(i + 1),
			Name:       fmt.Sprintf("check-%d", i+1),
			Status:     github.CheckRunCompleted,
			Conclusion: github.ConclusionSuccess,
		}
	}
	return runs
}

// TestCIMonitor_RequiredCheckOnPageTwo: a commit has 120 check runs and the
// required one is the last. A client that reads only the first page takes it
// for a check that never ran and fails a green pull request (GH-7226).
func TestCIMonitor_RequiredCheckOnPageTwo(t *testing.T) {
	runs := passedCheckRuns(120)
	server := pagedCheckRunsServer(t, runs)

	cfg := DefaultConfig()
	cfg.CIChecks = &CIChecksConfig{
		Mode:                 "manual",
		Required:             []string{runs[len(runs)-1].Name},
		DiscoveryGracePeriod: time.Minute,
	}
	monitor := NewCIMonitor(github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL), "owner", "repo", cfg)
	clock := time.Now()
	monitor.now = func() time.Time { return clock }

	for _, when := range []string{"at the first poll", "after the grace time"} {
		status, err := monitor.CheckCI(context.Background(), "abc1234")
		if err != nil {
			t.Fatalf("CheckCI() %s: error = %v", when, err)
		}
		if status != CISuccess {
			t.Errorf("CheckCI() %s = %s, want %s", when, status, CISuccess)
		}
		clock = clock.Add(2 * time.Minute)
	}

	missing, _, mismatched, err := monitor.ProbeRequiredCheckCoverage(context.Background(), "abc1234")
	if err != nil {
		t.Fatalf("ProbeRequiredCheckCoverage() error = %v", err)
	}
	if mismatched {
		t.Errorf("ProbeRequiredCheckCoverage() reports a config mismatch, missing = %v", missing)
	}
}

// TestCIMonitor_UnlistedFailureOnPageTwo: the required check on page 1 passed,
// but a check outside the allowlist failed on page 2. It must still block the
// merge (GH-5468).
func TestCIMonitor_UnlistedFailureOnPageTwo(t *testing.T) {
	runs := passedCheckRuns(120)
	runs[len(runs)-1].Conclusion = github.ConclusionFailure
	server := pagedCheckRunsServer(t, runs)

	cfg := DefaultConfig()
	cfg.CIChecks = &CIChecksConfig{Mode: "manual", Required: []string{runs[0].Name}}
	monitor := NewCIMonitor(github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL), "owner", "repo", cfg)

	status, err := monitor.CheckCI(context.Background(), "abc1234")
	if err != nil {
		t.Fatalf("CheckCI() error = %v", err)
	}
	if status != CIFailure {
		t.Errorf("CheckCI() = %s, want %s", status, CIFailure)
	}
}
