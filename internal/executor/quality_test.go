package executor

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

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

// TestGateEnvironmentSummaryAndHeadline pins GH-6924: a gate that cannot run in
// this environment says "cannot run in this environment (CAUSE): not a code
// failure" with the cause cut to 160 characters, and the headline names no
// count of auto-retries, also beside a gate that failed for code.
func TestGateEnvironmentSummaryAndHeadline(t *testing.T) {
	long := strings.Repeat("d", 200)
	tests := []struct {
		name  string
		gates []QualityGateDetail
		want  string
	}{
		{
			name: "make tool permission denied",
			gates: []QualityGateDetail{{Name: "build", Command: "make build", ExitCode: 2,
				EnvironmentFailure: true, EnvironmentCause: "make: bun: Permission denied"}},
			want: "- gate `build`: `make build` cannot run in this environment (make: bun: Permission denied): not a code failure",
		},
		{
			name: "cause cut to 160 characters",
			gates: []QualityGateDetail{{Name: "test", Command: "make test", ExitCode: 2,
				EnvironmentFailure: true, EnvironmentCause: long}},
			want: "- gate `test`: `make test` cannot run in this environment (" + long[:160] + "): not a code failure",
		},
		{
			name: "beside a code failure",
			gates: []QualityGateDetail{
				{Name: "test", Command: "make test", ExitCode: 2, EnvironmentFailure: true,
					EnvironmentCause: `check host "unix:///var/run/docker.sock": docker info: permission denied`},
				{Name: "lint", Command: "make lint", ExitCode: 1},
			},
			want: "- gate `test`: `make test` cannot run in this environment (check host \"unix:///var/run/docker.sock\": docker info: permission denied): not a code failure\n" +
				"- gate `lint`: `make lint` exited with code 1",
		},
		{
			// GH-6944: Docker not reachable carries the same marker.
			name: "docker daemon not running",
			gates: []QualityGateDetail{{Name: "test", Command: "make test", ExitCode: 2, EnvironmentFailure: true,
				EnvironmentCause: "Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?"}},
			want: "- gate `test`: `make test` cannot run in this environment (Cannot connect to the Docker daemon at unix:///var/run/docker.sock. Is the docker daemon running?): not a code failure",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			outcome := &QualityOutcome{GateDetails: tt.gates}
			if got := qualityGateFailureSummary(outcome); got != tt.want {
				t.Errorf("summary = %q, want %q", got, tt.want)
			}
			if !isGateEnvironmentFailure(qualityGateFailureSummary(outcome)) {
				t.Error("isGateEnvironmentFailure(summary) = false, want true")
			}
			headline := qualityGateFailureHeadline(outcome, 0, 2)
			if !strings.Contains(headline, "could not run in this environment") || strings.Contains(headline, "auto-retries") {
				t.Errorf("headline = %q", headline)
			}
			if !outcomeGateEnvironmentFailure(outcome) {
				t.Error("outcomeGateEnvironmentFailure = false, want true")
			}
		})
	}
	ordinary := &QualityOutcome{GateDetails: []QualityGateDetail{{Name: "test", Command: "go test ./...", ExitCode: 1}}}
	if outcomeGateEnvironmentFailure(ordinary) {
		t.Error("an ordinary test failure must not be an environment failure")
	}
}

// gateEnvironmentChecker reports one gate that cannot run in this environment
// and one gate that failed for code, with ShouldRetry set, and counts calls.
type gateEnvironmentChecker struct{ calls int }

func (c *gateEnvironmentChecker) Check(ctx context.Context) (*QualityOutcome, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.calls++
	return &QualityOutcome{
		Passed:        false,
		ShouldRetry:   true,
		RetryFeedback: "fix the lint findings",
		GateDetails: []QualityGateDetail{
			{
				Name: "build", Command: "make build", ExitCode: 2,
				EnvironmentFailure: true, EnvironmentCause: "make: bun: Permission denied",
				Output: "make: bun: Permission denied\nmake: *** [Makefile:4: build] Error 127",
			},
			{Name: "lint", Command: "make lint", ExitCode: 1, Output: "x.go:1: unused"},
		},
	}, nil
}

// gateEnvCountingBackend records the ExecuteOptions of every Execute call: a
// second call is a retry prompt.
type gateEnvCountingBackend struct {
	mu   sync.Mutex
	opts []ExecuteOptions
}

func (b *gateEnvCountingBackend) Name() string      { return "mock" }
func (b *gateEnvCountingBackend) IsAvailable() bool { return true }
func (b *gateEnvCountingBackend) Execute(_ context.Context, opts ExecuteOptions) (*BackendResult, error) {
	b.mu.Lock()
	b.opts = append(b.opts, opts)
	b.mu.Unlock()
	return &BackendResult{Success: true, Output: "done"}, nil
}

// TestExecute_GateEnvironmentNoRetryPrompt pins GH-6924: inside one execution
// a gate that cannot run in this environment is not sent back to the agent,
// also when another gate failed for code; the error has its summary line.
// GH-6929: it lives in quality_test.go, the file item 7 of #6924 names.
// mutation pin: the runner sends a gate environment failure back to the agent as a retry prompt -> this test fails
func TestExecute_GateEnvironmentNoRetryPrompt(t *testing.T) {
	backend := &gateEnvCountingBackend{}
	runner := NewRunnerWithBackend(backend)
	runner.config = &BackendConfig{}
	runner.SetRecordingEnabled(false)
	runner.skipPreflightChecks = true

	checker := &gateEnvironmentChecker{}
	runner.SetQualityCheckerFactory(func(_, _, _ string) QualityChecker { return checker })

	task := &Task{
		ID:          "GH-6924-GATE-ENV",
		Title:       "gate cannot run",
		Description: "the agent user cannot read the tool",
		ProjectPath: t.TempDir(),
		LocalMode:   true,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	result, err := runner.Execute(ctx, task)
	if err != nil {
		t.Fatalf("Execute() error: %v", err)
	}
	if result.Success {
		t.Fatal("expected failure")
	}
	if checker.calls != 1 {
		t.Errorf("quality checker called %d times, want 1 (no auto-retries)", checker.calls)
	}
	backend.mu.Lock()
	got := append([]ExecuteOptions(nil), backend.opts...)
	backend.mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("backend called %d times, want 1 (no retry prompt)", len(got))
	}
	if got[0].ProjectPath != task.ProjectPath {
		t.Errorf("backend received ProjectPath %q, want %q", got[0].ProjectPath, task.ProjectPath)
	}
	if !strings.Contains(got[0].Prompt, task.Description) {
		t.Errorf("backend prompt does not carry the task description %q:\n%s", task.Description, got[0].Prompt)
	}
	for _, retryText := range []string{"fix the lint findings", "x.go:1: unused", "make: bun: Permission denied"} {
		if strings.Contains(got[0].Prompt, retryText) {
			t.Errorf("the one backend prompt carries gate feedback %q: it is a retry prompt:\n%s", retryText, got[0].Prompt)
		}
	}
	want := "- gate `build`: `make build` cannot run in this environment (make: bun: Permission denied): not a code failure"
	if !strings.Contains(result.Error, want) {
		t.Errorf("result.Error missing %q:\n%s", want, result.Error)
	}
	if strings.Contains(result.Error, "auto-retries") {
		t.Errorf("a non-retried failure must not claim auto-retries:\n%s", result.Error)
	}
	if !isGateEnvironmentFailure(result.Error) {
		t.Errorf("isGateEnvironmentFailure(result.Error) = false:\n%s", result.Error)
	}
}

// TestGateEnvironmentSummary_CauseCutByRunes pins GH-6929: the cause on a gate
// environment line is cut to 160 characters, not bytes, so a multi-byte rune
// at the cut stays whole.
// mutation pin: the executor cuts the gate environment cause by bytes -> this test fails
func TestGateEnvironmentSummary_CauseCutByRunes(t *testing.T) {
	cause := "x" + strings.Repeat("é", 300)
	outcome := &QualityOutcome{GateDetails: []QualityGateDetail{{Name: "build", Command: "make build", ExitCode: 2,
		EnvironmentFailure: true, EnvironmentCause: cause}}}
	got := qualityGateFailureSummary(outcome)
	if !utf8.ValidString(got) {
		t.Fatalf("summary is not valid UTF-8: %q", got)
	}
	want := "- gate `build`: `make build` cannot run in this environment (x" + strings.Repeat("é", 159) + "): not a code failure"
	if got != want {
		t.Errorf("summary = %q, want %q", got, want)
	}
}

// TestGateEnvironmentSummary_OneCauseCap pins GH-6929: the executor quotes the
// cause through quality.ClipGateEnvironmentCause and declares no cap of its own.
// mutation pin: the executor declares its own gateEnvironmentCauseLen beside internal/quality -> this test fails
func TestGateEnvironmentSummary_OneCauseCap(t *testing.T) {
	for _, cause := range []string{strings.Repeat("d", 500), strings.Repeat("ü", 500), "short cause"} {
		outcome := &QualityOutcome{GateDetails: []QualityGateDetail{{Name: "test", Command: "make test", ExitCode: 2,
			EnvironmentFailure: true, EnvironmentCause: cause}}}
		want := "(" + quality.ClipGateEnvironmentCause(cause) + "): not a code failure"
		if got := qualityGateFailureSummary(outcome); !strings.HasSuffix(got, want) {
			t.Errorf("summary = %q, want suffix %q", got, want)
		}
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("glob: %v", err)
	}
	decl := regexp.MustCompile(`(?m)^\s*(const\s+)?gateEnvironmentCauseLen\s*=`)
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatalf("read %s: %v", f, err)
		}
		if decl.Match(src) {
			t.Errorf("%s declares gateEnvironmentCauseLen: the cap lives in internal/quality only", f)
		}
	}
}

// TestBuildQualityGatesResult_NoGateEnvironmentFields pins GH-6929:
// QualityGateResult carries no gate environment fields (nothing set or read
// them), and buildQualityGatesResult copies every field it has.
// mutation pin: QualityGateResult keeps the dead EnvironmentFailure and EnvironmentCause fields -> this test fails
func TestBuildQualityGatesResult_NoGateEnvironmentFields(t *testing.T) {
	typ := reflect.TypeOf(QualityGateResult{})
	for _, name := range []string{"EnvironmentFailure", "EnvironmentCause"} {
		if _, ok := typ.FieldByName(name); ok {
			t.Errorf("QualityGateResult has the dead field %s", name)
		}
	}
	detail := QualityGateDetail{
		Name: "build", Passed: true, Duration: time.Second, RetryCount: 2, Error: "e",
		Command: "make build", ExitCode: 3, Output: "out", RunnerMissing: true,
		EnvironmentFailure: true, EnvironmentCause: "cause", Optional: true,
	}
	qg := (&Runner{}).buildQualityGatesResult(&QualityOutcome{GateDetails: []QualityGateDetail{detail}}, 0)
	got := reflect.ValueOf(qg.Gates[0])
	src := reflect.ValueOf(detail)
	for i := 0; i < typ.NumField(); i++ {
		name := typ.Field(i).Name
		want := src.FieldByName(name)
		if !want.IsValid() {
			t.Errorf("QualityGateResult.%s has no QualityGateDetail field", name)
			continue
		}
		if !reflect.DeepEqual(got.Field(i).Interface(), want.Interface()) {
			t.Errorf("QualityGateResult.%s = %v, want %v", name, got.Field(i).Interface(), want.Interface())
		}
	}
}

// TestGateEnvironment_OptionalGateStopsNothing pins GH-6929: a failed optional
// gate never fails the run, so its environment failure neither ends the
// retries nor marks the stored error; the required gate's code failure keeps
// its retry.
// mutation pin: outcomeGateEnvironmentFailure and the summary skip no optional gate -> this test fails
func TestGateEnvironment_OptionalGateStopsNothing(t *testing.T) {
	outcome := &QualityOutcome{GateDetails: []QualityGateDetail{
		{Name: "lint", Command: "make lint", ExitCode: 1},
		{Name: "e2e", Command: "make e2e", ExitCode: 126, Optional: true,
			EnvironmentFailure: true, EnvironmentCause: "permission denied: docker.sock"},
	}}
	if outcomeGateEnvironmentFailure(outcome) {
		t.Error("outcomeGateEnvironmentFailure = true for an optional gate, want false")
	}
	summary := qualityGateFailureSummary(outcome)
	if isGateEnvironmentFailure(summary) {
		t.Errorf("the summary of an optional gate stops the ticket:\n%s", summary)
	}
	want := "- gate `lint`: `make lint` exited with code 1\n- gate `e2e`: `make e2e` exited with code 126"
	if summary != want {
		t.Errorf("summary = %q, want %q", summary, want)
	}
	if got := qualityGateFailureHeadline(outcome, 2, 2); got != "quality gates failed after 2 auto-retries" {
		t.Errorf("headline = %q", got)
	}

	cfg := &quality.Config{
		Enabled: true,
		Gates: []*quality.Gate{
			{Name: "lint", Type: quality.GateCustom, Command: "exit 1", Required: true, Timeout: time.Minute},
			{Name: "e2e", Type: quality.GateCustom, Command: "echo 'make: bun: Permission denied' >&2; exit 2", Timeout: time.Minute},
		},
		OnFailure: quality.FailureConfig{Action: quality.ActionRetry, MaxRetries: 2},
	}
	c := &simpleQualityChecker{config: cfg, projectPath: t.TempDir(), taskID: "GH-6929"}
	got, err := c.Check(context.Background())
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if got.Passed || !got.ShouldRetry {
		t.Errorf("Passed=%v ShouldRetry=%v, want false/true", got.Passed, got.ShouldRetry)
	}
	if g := got.GateDetails[1]; !g.EnvironmentFailure || !g.Optional {
		t.Errorf("optional gate detail = %+v", g)
	}
	if got.GateDetails[0].Optional {
		t.Error("the required gate is marked optional")
	}
	if outcomeGateEnvironmentFailure(got) {
		t.Error("outcomeGateEnvironmentFailure = true for the simple checker's optional gate")
	}
}
