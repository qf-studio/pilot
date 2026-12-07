// Package quality provides quality gate enforcement for task execution.
// Gates run after implementation to ensure code quality before PR creation.
package quality

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// Errors for quality gate enforcement
var (
	ErrGateFailed     = errors.New("quality gate failed")
	ErrGateTimeout    = errors.New("quality gate timed out")
	ErrRetryExhausted = errors.New("quality gate retries exhausted")
	ErrGateNotFound   = errors.New("quality gate not found")
	// ErrGateRunnerMissing means the gate's command could not be started because
	// the runner binary (e.g. `make`) is not installed (shell exit 127). It is not
	// a code failure, so retrying — with the gate or with Claude — cannot fix it.
	ErrGateRunnerMissing = errors.New("quality gate runner missing")
	// ErrGateTargetMissing means a `make` gate named a target the Makefile does not
	// define ("No rule to make target"). Like a missing runner it is a config
	// problem, not a code failure, so re-invoking Claude on it only corrupts the Makefile.
	ErrGateTargetMissing = errors.New("quality gate make target missing")
	// ErrGateEnvironment means the gate cannot run in this environment: the
	// gate command exited 126, a make recipe command could not start, or the
	// docker socket refused the gate's user (GH-6924). The host must change,
	// so neither a retry nor an edit of the code by the agent can pass it.
	ErrGateEnvironment = errors.New("quality gate cannot run in this environment")
)

// GateEnvironmentError is the Err of a gate in the ErrGateEnvironment class.
// Cause is the output line that showed the class, cut to
// gateEnvironmentCauseLen characters.
type GateEnvironmentError struct {
	Command string
	Cause   string
}

func (e *GateEnvironmentError) Error() string {
	return fmt.Sprintf("%s: %q (%s)", ErrGateEnvironment, e.Command, e.Cause)
}

func (e *GateEnvironmentError) Unwrap() error { return ErrGateEnvironment }

// exitCodeCommandNotFound is the POSIX shell exit status for "command not found".
const exitCodeCommandNotFound = 127

// exitCodeCannotExecute is the POSIX shell exit status for a command that was
// found but could not be executed (no execute or read permission).
const exitCodeCannotExecute = 126

// exitCodeMakeError is the exit status make uses for any error, including a missing target.
const exitCodeMakeError = 2

// GateType identifies built-in gate types
type GateType string

const (
	GateBuild     GateType = "build"
	GateTest      GateType = "test"
	GateLint      GateType = "lint"
	GateCoverage  GateType = "coverage"
	GateSecurity  GateType = "security"
	GateTypeCheck GateType = "typecheck"
	GateCustom    GateType = "custom"
)

// GateStatus represents the current state of a gate check
type GateStatus string

const (
	StatusPending  GateStatus = "pending"
	StatusRunning  GateStatus = "running"
	StatusPassed   GateStatus = "passed"
	StatusFailed   GateStatus = "failed"
	StatusSkipped  GateStatus = "skipped"
	StatusRetrying GateStatus = "retrying"
)

// Gate defines a single quality gate check
type Gate struct {
	Name        string        `yaml:"name" json:"name"`
	Type        GateType      `yaml:"type" json:"type"`
	Command     string        `yaml:"command" json:"command"`
	Required    bool          `yaml:"required" json:"required"`         // Fail pipeline if gate fails
	Timeout     time.Duration `yaml:"timeout" json:"timeout"`           // Max execution time
	Threshold   float64       `yaml:"threshold" json:"threshold"`       // For coverage gates (percentage)
	MaxRetries  int           `yaml:"max_retries" json:"max_retries"`   // Retry count on failure
	RetryDelay  time.Duration `yaml:"retry_delay" json:"retry_delay"`   // Delay between retries
	FailureHint string        `yaml:"failure_hint" json:"failure_hint"` // Hint for Claude on failure
}

// DefaultTimeout returns default timeout for a gate type
func (g *Gate) DefaultTimeout() time.Duration {
	if g.Timeout > 0 {
		return g.Timeout
	}
	switch g.Type {
	case GateBuild:
		return 5 * time.Minute
	case GateTest:
		return 10 * time.Minute
	case GateLint:
		return 2 * time.Minute
	case GateCoverage:
		return 10 * time.Minute
	case GateSecurity:
		return 5 * time.Minute
	case GateTypeCheck:
		return 3 * time.Minute
	default:
		return 5 * time.Minute
	}
}

// Result represents the outcome of running a gate
type Result struct {
	GateName    string        `json:"gate_name"`
	Status      GateStatus    `json:"status"`
	Command     string        `json:"command"` // Command actually executed (after any toolchain fallback)
	ExitCode    int           `json:"exit_code"`
	Output      string        `json:"output"` // stdout + stderr
	Error       string        `json:"error"`  // Error message if failed
	Duration    time.Duration `json:"duration"`
	RetryCount  int           `json:"retry_count"` // How many retries were attempted
	Coverage    float64       `json:"coverage"`    // Parsed coverage percentage (for coverage gates)
	StartedAt   time.Time     `json:"started_at"`
	CompletedAt time.Time     `json:"completed_at"`
	// Err describes the last attempt: it wraps ErrGateRunnerMissing (exit 127),
	// ErrGateTargetMissing (absent make target), ErrGateEnvironment (the gate
	// cannot run in this environment) or ErrGateTimeout, or is the raw
	// execution error; nil when the command ran to an exit code.
	Err error `json:"-"`
}

// RunnerMissing reports whether the gate failed because its runner binary is
// not installed or its make target is absent rather than because the checked
// code is wrong.
func (r *Result) RunnerMissing() bool {
	return errors.Is(r.Err, ErrGateRunnerMissing) || errors.Is(r.Err, ErrGateTargetMissing)
}

// EnvironmentFailure reports whether the gate failed because it cannot run in
// this environment (ErrGateEnvironment) and returns the line that showed it.
func (r *Result) EnvironmentFailure() (cause string, ok bool) {
	var envErr *GateEnvironmentError
	if errors.As(r.Err, &envErr) {
		return envErr.Cause, true
	}
	return "", false
}

// Passed returns true if the gate passed
func (r *Result) Passed() bool {
	return r.Status == StatusPassed
}

// CheckResults holds all gate check results for a task
type CheckResults struct {
	TaskID      string        `json:"task_id"`
	AllPassed   bool          `json:"all_passed"`
	Results     []*Result     `json:"results"`
	StartedAt   time.Time     `json:"started_at"`
	CompletedAt time.Time     `json:"completed_at"`
	TotalTime   time.Duration `json:"total_time"`
}

// GetFailedGates returns all failed required gates
func (cr *CheckResults) GetFailedGates() []*Result {
	var failed []*Result
	for _, r := range cr.Results {
		if r.Status == StatusFailed {
			failed = append(failed, r)
		}
	}
	return failed
}

// Config holds quality gates configuration
type Config struct {
	Enabled   bool          `yaml:"enabled" json:"enabled"`
	Parallel  *bool         `yaml:"parallel" json:"parallel"` // Run gates in parallel (default: false; see TASK-289 / SOP parallel-gate-cache-race)
	Gates     []*Gate       `yaml:"gates" json:"gates"`
	OnFailure FailureConfig `yaml:"on_failure" json:"on_failure"`
}

// IsParallel returns whether gates should run in parallel.
//
// Defaults to false: concurrent `make build` / `make test` / `make lint` race on the
// shared `~/.cache/go-build` and `~/.cache/golangci-lint` caches, producing spurious
// gate failures (see .agent/sops/quality/parallel-gate-cache-race.md and TASK-289).
// Set `quality.parallel: true` explicitly only when per-gate cache isolation is in place.
func (c *Config) IsParallel() bool {
	if c.Parallel == nil {
		return false // Default to sequential — avoids shared-cache races (TASK-289)
	}
	return *c.Parallel
}

// FailureConfig defines behavior when gates fail
type FailureConfig struct {
	Action     FailureAction `yaml:"action" json:"action"`
	MaxRetries int           `yaml:"max_retries" json:"max_retries"`
	NotifyOn   []GateStatus  `yaml:"notify_on" json:"notify_on"` // Statuses to notify on
}

// FailureAction defines what to do when a required gate fails
type FailureAction string

const (
	ActionRetry FailureAction = "retry" // Retry with error feedback
	ActionFail  FailureAction = "fail"  // Stop immediately
	ActionWarn  FailureAction = "warn"  // Warn but continue
)

// DefaultConfig returns sensible default quality gates configuration
func DefaultConfig() *Config {
	return &Config{
		Enabled: false, // Disabled by default
		Gates: []*Gate{
			{
				Name:        "build",
				Type:        GateBuild,
				Command:     "make build",
				Required:    true,
				Timeout:     5 * time.Minute,
				MaxRetries:  2,
				RetryDelay:  5 * time.Second,
				FailureHint: "Fix compilation errors in the changed files",
			},
			{
				Name:        "test",
				Type:        GateTest,
				Command:     "make test",
				Required:    true,
				Timeout:     10 * time.Minute,
				MaxRetries:  2,
				RetryDelay:  5 * time.Second,
				FailureHint: "Fix failing tests or update test expectations",
			},
			{
				Name:        "lint",
				Type:        GateLint,
				Command:     "make lint",
				Required:    false, // Warn only by default
				Timeout:     2 * time.Minute,
				MaxRetries:  1,
				RetryDelay:  2 * time.Second,
				FailureHint: "Fix linting errors: formatting, unused imports, etc.",
			},
		},
		OnFailure: FailureConfig{
			Action:     ActionRetry,
			MaxRetries: 2,
			NotifyOn:   []GateStatus{StatusFailed},
		},
	}
}

// GetGate returns a gate by name
func (c *Config) GetGate(name string) *Gate {
	for _, g := range c.Gates {
		if g.Name == name {
			return g
		}
	}
	return nil
}

// GetRequiredGates returns all required gates
func (c *Config) GetRequiredGates() []*Gate {
	var required []*Gate
	for _, g := range c.Gates {
		if g.Required {
			required = append(required, g)
		}
	}
	return required
}

// Validate validates the configuration
func (c *Config) Validate() error {
	for _, g := range c.Gates {
		if g.Name == "" {
			return errors.New("quality gate name is required")
		}
		if g.Command == "" {
			return errors.New("quality gate command is required for gate: " + g.Name)
		}
	}
	return nil
}

// MinimalBuildGate returns a minimal quality gate config with just build verification.
// Used when quality gates are not explicitly configured but we still want basic safety.
// The build command should be set via DetectBuildCommand() based on project type.
func MinimalBuildGate() *Config {
	return &Config{
		Enabled: true,
		Gates: []*Gate{
			{
				Name:        "build",
				Type:        GateBuild,
				Command:     "go build ./...", // Default for Go projects, override via DetectBuildCommand
				Required:    true,
				Timeout:     3 * time.Minute,
				MaxRetries:  1, // Single retry for build fixes
				RetryDelay:  3 * time.Second,
				FailureHint: "Fix compilation errors in the changed files",
			},
		},
		OnFailure: FailureConfig{
			Action:     ActionRetry,
			MaxRetries: 1, // Single retry for build fixes
		},
	}
}

// ResolveConfig determines the effective quality gate config for a project
// using the precedence: per-project config, then the global config, then an
// auto-detected minimal build/test gate (GH-3716). This lets a single Pilot
// deployment mix stacks (e.g. Go/Makefile + pnpm/Node) without a global
// config tuned for one stack forcing the wrong commands onto another.
func ResolveConfig(projectQuality, globalQuality *Config, projectPath string) *Config {
	if projectQuality != nil && projectQuality.Enabled {
		return projectQuality
	}
	if globalQuality != nil && globalQuality.Enabled {
		return globalQuality
	}
	return AutoDetectConfig(projectPath)
}

// AutoDetectConfig synthesizes a minimal quality gate config by detecting
// the project's build and test commands (GH-363). Returns a disabled Config
// if no build command can be detected, so callers can run Check() against
// the result unconditionally without special-casing "no gates".
func AutoDetectConfig(projectPath string) *Config {
	buildCmd := DetectBuildCommand(projectPath)
	if buildCmd == "" {
		return &Config{Enabled: false}
	}

	cfg := MinimalBuildGate()
	cfg.Gates[0].Command = buildCmd

	if testCmd := DetectTestCommand(projectPath); testCmd != "" {
		cfg.Gates = append(cfg.Gates, &Gate{
			Name:        "test",
			Type:        GateTest,
			Command:     testCmd,
			Required:    true,
			Timeout:     5 * time.Minute,
			MaxRetries:  1,
			RetryDelay:  3 * time.Second,
			FailureHint: "Fix failing tests in the changed files",
		})
	}

	return cfg
}

// DetectBuildCommand returns appropriate build command for the project.
// Checks for common project indicators and returns the build command.
// Returns empty string if project type cannot be detected.
func DetectBuildCommand(projectPath string) string {
	// Check for Go project
	if fileExists(filepath.Join(projectPath, "go.mod")) {
		return "go build ./..."
	}
	// Check for Node.js project with TypeScript
	if fileExists(filepath.Join(projectPath, "package.json")) {
		pm := detectPackageManager(projectPath)
		if fileExists(filepath.Join(projectPath, "tsconfig.json")) {
			return fmt.Sprintf("%s run build || npx tsc --noEmit", pm)
		}
		return fmt.Sprintf("%s run build --if-present", pm)
	}
	// Check for Rust project
	if fileExists(filepath.Join(projectPath, "Cargo.toml")) {
		return "cargo check"
	}
	// Check for Python project
	if fileExists(filepath.Join(projectPath, "pyproject.toml")) || fileExists(filepath.Join(projectPath, "setup.py")) {
		// Basic syntax check for Python files
		return "python -m py_compile $(find . -name '*.py' -not -path './venv/*' -not -path './.venv/*' 2>/dev/null | head -100)"
	}
	// No build command detected
	return ""
}

// fileExists checks if a file or directory exists at the given path.
func fileExists(path string) bool {
	_, err := statTaskFile(path)
	return err == nil
}

// DetectTestCommand returns the appropriate test command for the project.
// Priority order:
//  1. `make test` if Makefile exists and contains a `test:` target
//  2. `pytest -v 2>&1` if any Python sources or Python project markers exist
//  3. `npm test` if package.json exists
//  4. `cargo test` if Cargo.toml exists
//  5. `go test ./...` if go.mod exists
//
// Returns empty string if no test command can be detected.
func DetectTestCommand(projectPath string) string {
	if hasMakefileTarget(filepath.Join(projectPath, "Makefile"), "test") {
		return "make test"
	}
	return detectNativeTestCommand(projectPath)
}

// detectNativeTestCommand is DetectTestCommand without the Makefile preference:
// the language-native test command for the project. It is also the fallback
// used when a gate's `make test` cannot run because make is not installed.
func detectNativeTestCommand(projectPath string) string {
	if hasPythonProject(projectPath) {
		return "pytest -v 2>&1"
	}
	if fileExists(filepath.Join(projectPath, "package.json")) {
		return fmt.Sprintf("%s test", detectPackageManager(projectPath))
	}
	if fileExists(filepath.Join(projectPath, "Cargo.toml")) {
		return "cargo test"
	}
	if fileExists(filepath.Join(projectPath, "go.mod")) {
		return "go test ./..."
	}
	return ""
}

// detectPackageManager returns the Node.js package manager indicated by the
// project's lockfile — pnpm-lock.yaml, yarn.lock, bun.lockb/bun.lock — or
// "npm" if none of those are present (GH-3716).
func detectPackageManager(projectPath string) string {
	switch {
	case fileExists(filepath.Join(projectPath, "pnpm-lock.yaml")):
		return "pnpm"
	case fileExists(filepath.Join(projectPath, "yarn.lock")):
		return "yarn"
	case fileExists(filepath.Join(projectPath, "bun.lockb")), fileExists(filepath.Join(projectPath, "bun.lock")):
		return "bun"
	default:
		return "npm"
	}
}

// hasMakefileTarget reports whether the Makefile at path declares the given
// target (e.g. a line beginning with `test:`). Returns false if the file is
// missing or unreadable.
func hasMakefileTarget(path, target string) bool {
	data, err := readTaskFile(path)
	if err != nil {
		return false
	}

	prefix := target + ":"
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, prefix) {
			return true
		}
	}
	return false
}

// hasPythonProject reports whether projectPath looks like a Python project:
// either a Python project marker file is present, or at least one *.py file
// exists at the top level.
func hasPythonProject(projectPath string) bool {
	for _, marker := range []string{"pyproject.toml", "setup.py", "requirements.txt"} {
		if fileExists(filepath.Join(projectPath, marker)) {
			return true
		}
	}
	entries, err := readTaskDir(projectPath)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if strings.HasSuffix(entry.Name(), ".py") {
			return true
		}
	}
	return false
}
