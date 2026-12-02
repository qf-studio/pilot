package executor

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/quality"
)

// mockQualityChecker implements QualityChecker for testing
type mockQualityChecker struct {
	outcome *QualityOutcome
	err     error
}

func (m *mockQualityChecker) Check(ctx context.Context) (*QualityOutcome, error) {
	return m.outcome, m.err
}

func TestQualityCheckerFactory(t *testing.T) {
	tests := []struct {
		name    string
		outcome *QualityOutcome
		wantErr bool
	}{
		{
			name: "all gates pass",
			outcome: &QualityOutcome{
				Passed:      true,
				ShouldRetry: false,
				Attempt:     0,
			},
			wantErr: false,
		},
		{
			name: "gates fail with retry",
			outcome: &QualityOutcome{
				Passed:        false,
				ShouldRetry:   true,
				RetryFeedback: "test failed: expected true got false",
				Attempt:       0,
			},
			wantErr: false,
		},
		{
			name: "gates fail no retry",
			outcome: &QualityOutcome{
				Passed:      false,
				ShouldRetry: false,
				Attempt:     2,
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			checker := &mockQualityChecker{
				outcome: tt.outcome,
			}

			result, err := checker.Check(context.Background())
			if (err != nil) != tt.wantErr {
				t.Errorf("Check() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if result.Passed != tt.outcome.Passed {
				t.Errorf("Check() Passed = %v, want %v", result.Passed, tt.outcome.Passed)
			}
			if result.ShouldRetry != tt.outcome.ShouldRetry {
				t.Errorf("Check() ShouldRetry = %v, want %v", result.ShouldRetry, tt.outcome.ShouldRetry)
			}
		})
	}
}

func TestRunnerSetQualityCheckerFactory(t *testing.T) {
	runner := NewRunner()

	// Initially nil
	if runner.qualityCheckerFactory != nil {
		t.Error("Expected qualityCheckerFactory to be nil initially")
	}

	// Set factory
	factory := func(taskID, projectPath, _ string) QualityChecker {
		return &mockQualityChecker{
			outcome: &QualityOutcome{Passed: true},
		}
	}
	runner.SetQualityCheckerFactory(factory)

	if runner.qualityCheckerFactory == nil {
		t.Error("Expected qualityCheckerFactory to be set")
	}

	// Test factory creates checker
	checker := runner.qualityCheckerFactory("task-1", "/tmp/project", "/tmp/project")
	if checker == nil {
		t.Error("Expected factory to create a checker")
	}

	outcome, err := checker.Check(context.Background())
	if err != nil {
		t.Errorf("Unexpected error: %v", err)
	}
	if !outcome.Passed {
		t.Error("Expected outcome to pass")
	}
}

func TestQualityOutcomeFields(t *testing.T) {
	outcome := &QualityOutcome{
		Passed:        false,
		ShouldRetry:   true,
		RetryFeedback: "Build failed:\n  go build ./...\n  undefined: foo",
		Attempt:       1,
	}

	if outcome.Passed {
		t.Error("Expected Passed to be false")
	}
	if !outcome.ShouldRetry {
		t.Error("Expected ShouldRetry to be true")
	}
	if outcome.RetryFeedback == "" {
		t.Error("Expected RetryFeedback to be set")
	}
	if outcome.Attempt != 1 {
		t.Errorf("Expected Attempt to be 1, got %d", outcome.Attempt)
	}
}

// TestQualityGateTimeoutSummarySaysTimedOut pins GH-6889: a gate killed at its
// time limit says "timed out after LIMIT", not "exited with code -1"; a failed
// test and a missing runner keep their lines.
func TestQualityGateTimeoutSummarySaysTimedOut(t *testing.T) {
	timeoutErr := fmt.Errorf("%w: after %s", quality.ErrGateTimeout, 10*time.Minute).Error()
	tests := []struct {
		name    string
		gate    QualityGateDetail
		want    string
		notWant string
	}{
		{
			name:    "time limit",
			gate:    QualityGateDetail{Name: "test", Command: "make test-changed", ExitCode: -1, Error: timeoutErr},
			want:    "- gate `test`: `make test-changed` timed out after 10m0s (time limit of the gate: not a code failure)",
			notWant: "exited with code -1",
		},
		{
			name:    "time limit without a duration",
			gate:    QualityGateDetail{Name: "test", Command: "make test-changed", ExitCode: -1, Error: quality.ErrGateTimeout.Error()},
			want:    "- gate `test`: `make test-changed` timed out",
			notWant: "exited with code -1",
		},
		{
			name:    "failed test",
			gate:    QualityGateDetail{Name: "test", Command: "go test ./...", ExitCode: 1, Error: "exit status 1"},
			want:    "- gate `test`: `go test ./...` exited with code 1",
			notWant: "timed out",
		},
		{
			name:    "missing runner",
			gate:    QualityGateDetail{Name: "lint", Command: "make lint", ExitCode: 127, RunnerMissing: true},
			want:    "- gate `lint`: `make lint` exited with code 127 (command not found or make target absent: not a code failure)",
			notWant: "timed out",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := qualityGateFailureSummary(&QualityOutcome{GateDetails: []QualityGateDetail{tt.gate}})
			if got != tt.want {
				t.Errorf("summary = %q, want %q", got, tt.want)
			}
			if strings.Contains(got, tt.notWant) {
				t.Errorf("summary %q holds %q", got, tt.notWant)
			}
		})
	}
}
