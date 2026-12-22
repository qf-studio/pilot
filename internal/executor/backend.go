package executor

import (
	"context"
	"strings"
	"time"

	"github.com/qf-studio/pilot/internal/executor/ghguard"
	"github.com/qf-studio/pilot/internal/typesafe"
)

// Backend defines the interface for AI execution backends.
// Implementations handle the specifics of invoking different AI coding agents
// (Claude Code, OpenCode, etc.) while providing a unified interface to the Runner.
type Backend interface {
	// Name returns the backend identifier (e.g., "claude-code", "opencode")
	Name() string

	// Execute runs a prompt against the backend and streams events.
	// The eventHandler is called for each event received from the backend.
	// Returns the final result or error.
	Execute(ctx context.Context, opts ExecuteOptions) (*BackendResult, error)

	// IsAvailable checks if the backend is properly configured and accessible.
	IsAvailable() bool
}

// ExecuteOptions contains parameters for backend execution.
type ExecuteOptions struct {
	// Prompt is the full prompt to send to the AI backend
	Prompt string

	// TaskID identifies the task driving this execution, for correlating
	// backend-level log lines (e.g. model-routing decisions) with the task.
	TaskID string

	// ProjectPath is the working directory for execution
	ProjectPath string

	// Verbose enables detailed output logging
	Verbose bool

	// Model specifies the model to use for execution (e.g., "claude-haiku-4-5-20251001", "claude-sonnet-5-6").
	// If empty, the backend's default model is used.
	Model string

	// Effort specifies the effort level for execution (e.g., "low", "medium", "high", "max").
	// If empty, the backend's default effort is used (high).
	// Maps to Claude API output_config.effort or Claude Code --effort flag.
	Effort string

	// MaxTurns limits the number of agentic turns Claude Code may take.
	// When > 0, passed as --max-turns to the Claude Code subprocess.
	// Zero means no limit (Claude Code default).
	MaxTurns int

	// ResumeSessionID enables session resume for continued context (GH-1265).
	// When set, uses --resume <session_id> to continue an existing Claude Code session,
	// eliminating context rebuild overhead (~40% token savings for self-review).
	ResumeSessionID string

	// NoResumeFallback, when true, makes the backend return the "session not
	// found" error of a resume to the caller and not run again by itself
	// without the resume (GH-7013). The caller then decides how to run a
	// fresh session, e.g. with a full prompt instead of a follow-up text.
	NoResumeFallback bool

	// FromPR specifies a PR number to use for --from-pr session resumption (GH-1267).
	// When set, uses --from-pr <N> to resume the session linked to that PR,
	// giving Claude full context of what was previously changed.
	FromPR int

	// EventHandler receives streaming events during execution
	// The handler receives the raw event line from the backend
	EventHandler func(event BackendEvent)

	// HeartbeatCallback is invoked when subprocess heartbeat timeout is detected.
	// The callback receives the process PID and the time since the last event.
	// After callback invocation, the process will be killed.
	HeartbeatCallback func(pid int, lastEventAge time.Duration)

	// WatchdogTimeout is the absolute time limit after which the subprocess will be
	// forcibly killed. This is a safety net for processes that ignore context cancellation.
	// When set (> 0), a watchdog goroutine will kill the process after this duration.
	WatchdogTimeout time.Duration

	// LivenessPolicy carries the task's resolved stdout-silence thresholds
	// (LivenessPolicy.HeartbeatFloor raises the backend's hard heartbeat
	// timeout for this call when it exceeds the backend's own configured/
	// default value — the backend must apply max(its own heartbeatTimeout,
	// LivenessPolicy.HeartbeatFloor); the zero value means no floor).
	//
	// GH-4691: the hard heartbeat (backend_claudecode.go) SIGKILLs on a flat,
	// backend-construction-time timeout with zero per-task awareness, so it
	// always fired before the effort-aware stall watchdog's higher floor
	// could apply for high-effort/heavy-complexity (complex/epic) lanes.
	// GH-4715: the runner resolves ONE LivenessPolicy per task
	// (ResolveLivenessPolicy, liveness_policy.go) from the same
	// effort/complexity signal used by the stall watchdog, and threads it
	// through here, so both mechanisms read the identical instance instead
	// of two independently-tuned constants.
	LivenessPolicy LivenessPolicy

	// WatchdogCallback is invoked when the watchdog kills a subprocess.
	// The callback receives the process PID and the watchdog timeout duration.
	// Called BEFORE the process is killed, allowing for alert emission.
	WatchdogCallback func(pid int, watchdogTimeout time.Duration)

	// AllowedTools restricts the set of tools the subprocess may use.
	// Maps to the Claude Code CLI --allowedTools flag. GH-2432.
	AllowedTools []string

	// DisallowedTools is passed as --disallowedTools. Unlike AllowedTools (an
	// auto-approve list, inert under --dangerously-skip-permissions) a deny
	// list holds under that flag.
	DisallowedTools []string

	// WriteBoundary, when non-empty, limits file-writing tools (Write, Edit,
	// MultiEdit, NotebookEdit) to paths inside this directory, relative to
	// ProjectPath (or absolute). Enforced by a PreToolUse hook in a per-run
	// --settings file, because AllowedTools cannot restrict writes under
	// --dangerously-skip-permissions. WriteBoundaryDenyAll blocks every
	// write. Only the Claude Code backend honours it. Empty means no guard.
	WriteBoundary string

	// MCPConfigPath is passed to the subprocess via --mcp-config. When empty,
	// no MCP servers are loaded (avoiding tool-definition token bloat). GH-2432.
	MCPConfigPath string

	// SourceRepo is "owner/repo" for the task's source repo. Threaded through
	// to the backend so it can set PILOT_TASK_REPO on the subprocess env for
	// the gh-guard shim (GH-4671) — the Backend interface only sees
	// ExecuteOptions, never the Task itself.
	SourceRepo string

	// SourceIssueID is the task's source issue number (as a string, no "#").
	// Sets PILOT_TASK_ISSUE for gh-guard (GH-4671).
	SourceIssueID string

	// Branch is the task's working branch (the PR head once one exists).
	// Sets PILOT_TASK_BRANCH for gh-guard (GH-4671).
	Branch string
}

// BackendEvent represents a streaming event from the backend.
// Each backend maps its native events to this common format.
type BackendEvent struct {
	// Type identifies the event category
	Type BackendEventType

	// Raw contains the original event data (JSON string). When one stream
	// line yields several events (one per content block), only the first
	// carries Raw (and usage/model); the rest have it empty so the line is
	// recorded and counted once (GH-6210).
	Raw string

	// Phase indicates the current execution phase (if detectable)
	Phase string

	// Message contains a human-readable description
	Message string

	// ToolName is set for tool_use events
	ToolName string

	// ToolInput contains tool parameters for tool_use events
	ToolInput map[string]interface{}

	// ToolUseID is the block id on tool_use events and the referenced
	// tool_use id on tool_result events (GH-6210).
	ToolUseID string

	// ParentToolUseID is the Task/Agent tool_use id this event ran under;
	// empty for the main agent (GH-6210). Copied onto every event of a line.
	ParentToolUseID string

	// ToolResult contains the output for tool_result events
	ToolResult string

	// IsError indicates if this is an error event
	IsError bool

	// TokensInput is the input token count (if available)
	TokensInput int64

	// TokensOutput is the output token count (if available)
	TokensOutput int64

	// CacheCreationInputTokens is the cache creation input token count (GH-2164)
	CacheCreationInputTokens int64

	// CacheCreation1hInputTokens is the 1-hour TTL part of
	// CacheCreationInputTokens, when the stream reports it (GH-6355)
	CacheCreation1hInputTokens int64

	// CacheReadInputTokens is the cache read input token count (GH-2164)
	CacheReadInputTokens int64

	// Model is the model name used (if available)
	Model string

	// ReportedCostUSD is the CLI-reported total_cost_usd carried by a result
	// event; nil on every other event or when absent (GH-5676).
	ReportedCostUSD *float64

	// SessionID is the Claude Code session ID for resume support (GH-1265)
	SessionID string

	// BackgroundTaskID correlates task_started with its terminating
	// task_notification for the same background task (GH-4357).
	BackgroundTaskID string

	// BackgroundTaskStatus carries the terminal status ("completed", "failed",
	// or "stopped") on EventTypeTaskNotification events (GH-4357).
	BackgroundTaskStatus string

	// IsRefusal indicates this stream_delta carried a message_delta with
	// stop_reason "refusal" — the model declined to continue the task rather
	// than erroring out. Distinct from IsError: a refusal is a deliberate
	// model decision, not a subprocess/API failure, and exits with no
	// stderr, which otherwise surfaces as an undiagnosable
	// "unknown: exit status 1". GH-5232.
	IsRefusal bool

	// RefusalCategory carries stop_details.category from the refusal
	// message_delta (e.g. "cyber"). Empty if IsRefusal is false. GH-5232.
	RefusalCategory string

	// RefusalExplanation carries stop_details.explanation from the refusal
	// message_delta. Empty if IsRefusal is false. GH-5232.
	RefusalExplanation string
}

// BackendError is implemented by all backend-specific error types (ClaudeCodeError,
// QwenCodeError, etc.) to enable unified error handling in retry logic and runner.
type BackendError interface {
	error
	// ErrorType returns the error category as a string (e.g., "rate_limit", "api_error").
	ErrorType() string
	// ErrorMessage returns the human-readable error description.
	ErrorMessage() string
	// ErrorStderr returns the captured stderr output.
	ErrorStderr() string
}

// BackendEventType categorizes backend events.
type BackendEventType string

const (
	// EventTypeInit indicates the backend is starting
	EventTypeInit BackendEventType = "init"

	// EventTypeText indicates a text/message block
	EventTypeText BackendEventType = "text"

	// EventTypeToolUse indicates a tool is being invoked
	EventTypeToolUse BackendEventType = "tool_use"

	// EventTypeToolResult indicates a tool execution result
	EventTypeToolResult BackendEventType = "tool_result"

	// EventTypeResult indicates final execution result
	EventTypeResult BackendEventType = "result"

	// EventTypeError indicates an error occurred
	EventTypeError BackendEventType = "error"

	// EventTypeProgress indicates a progress update
	EventTypeProgress BackendEventType = "progress"

	// EventTypeTaskStarted indicates a background task (e.g. a long-running
	// Bash command or sub-agent) started executing asynchronously. The agent
	// legitimately emits zero further events until the task resolves, so the
	// stall watchdog must treat an in-flight task as activity rather than
	// silence (GH-4357).
	EventTypeTaskStarted BackendEventType = "task_started"

	// EventTypeTaskNotification indicates a previously started background
	// task finished (BackgroundTaskStatus carries "completed"/"failed"/
	// "stopped"). GH-4357.
	EventTypeTaskNotification BackendEventType = "task_notification"

	// EventTypeStreamDelta indicates a partial/delta stream-json chunk
	// (message_start, content_block_start/delta/stop, message_delta,
	// message_stop) emitted only when --include-partial-messages is passed to
	// the CLI. These exist purely to keep stdout non-silent — and thus the
	// stall watchdog's idle clock fresh — during a long single-turn "thinking"
	// stretch that produces no complete message for minutes (GH-4501). They
	// must not be treated as complete assistant/tool events: the full
	// "assistant" event for the same turn still arrives separately once the
	// turn finishes, so processing deltas as text/tool_use would double-count
	// output. Deliberately unhandled in processBackendEvent's switch (no
	// case) so they generate no per-delta log lines.
	EventTypeStreamDelta BackendEventType = "stream_delta"
)

// BackendResult contains the outcome of a backend execution.
type BackendResult struct {
	// Success indicates whether execution completed successfully
	Success bool

	// Output contains the final output text
	Output string

	// Error contains error details if execution failed
	Error string

	// TokensInput is the total input tokens consumed
	TokensInput int64

	// TokensOutput is the total output tokens generated
	TokensOutput int64

	// CacheCreationInputTokens is the total cache creation input tokens (GH-2164)
	CacheCreationInputTokens int64

	// CacheCreation1hInputTokens is the 1-hour TTL part of
	// CacheCreationInputTokens (GH-6355)
	CacheCreation1hInputTokens int64

	// CacheReadInputTokens is the total cache read input tokens (GH-2164)
	CacheReadInputTokens int64

	// Model is the model used for execution
	Model string

	// ReportedCostUSD is the cost the CLI reported (total_cost_usd) summed over
	// the result events seen; nil when none carried one (GH-5676).
	ReportedCostUSD *float64

	// SessionID is the Claude Code session ID for resume support (GH-1265)
	SessionID string

	// SawSuccessResult tracks whether a successful result event was observed during
	// stream-json parsing. Used to recover success when the process exits with an error
	// after completing work (e.g., timeout on final summary). GH-2107.
	SawSuccessResult bool

	// Stderr is the full captured stderr output from the backend subprocess.
	// Populated even on success so Pilot can log warnings; critical on failure
	// for diagnosing `unknown: exit status 1`. GH-2328.
	Stderr string

	// LastAssistantText is the final assistant `text` block observed in the
	// stream-json output. When Claude refuses a task (exits 0 or non-zero with
	// no stderr), this captures the refusal reason for diagnosis. GH-2328.
	LastAssistantText string

	// StdoutTail captures the last portion of raw stdout emitted by the
	// backend subprocess, populated on nonzero exit. This is a fallback
	// diagnostic for the "unknown: exit status 1" signature where Stderr
	// and LastAssistantText are BOTH empty (e.g. the CLI crashes before
	// completing a stream-json event or writes its error to stdout instead
	// of stderr) — without it, triage requires re-running the task with a
	// patched binary just to see what happened. GH-4395.
	StdoutTail string

	// ErrorType classifies the failure (rate_limit, api_error, oom_killed,
	// session_not_found, timeout, invalid_config, unknown). GH-2328.
	ErrorType string

	// PeakRSSMB is the peak resident set size of the subprocess in MiB. GH-3028.
	// Zero when RSS sampling is unavailable (non-Linux/darwin platforms).
	PeakRSSMB int

	// FinalRSSMB is the RSS at subprocess exit. GH-3028.
	FinalRSSMB int

	// GhGuardDenials is the set of `gh` invocations the gh-guard shim (GH-4671)
	// refused during this execution, read back from the per-execution guard
	// journal after the subprocess exits. Empty when gh-guard is disabled, no
	// denial occurred, or the journal was empty/unreadable (fails open — see
	// ghguard_spawn.go). The Runner turns each entry into an execution_events
	// row and an alert, mirroring the GH-4670 side-effect audit's evidence
	// trail for the case that audit cannot see: a call that never reached
	// GitHub because gh-guard blocked it first.
	GhGuardDenials []ghguard.JournalEntry

	// Refused indicates the model declined to continue the task via an
	// explicit stop_reason "refusal" (observed in a message_delta stream
	// event), rather than the subprocess erroring out. When true, ErrorType
	// is "refusal" and Error/RefusalCategory/RefusalExplanation describe why,
	// so the failure is diagnosable from the execution ledger alone instead
	// of surfacing as "unknown: exit status 1". GH-5232.
	Refused bool

	// RefusalCategory is the stop_details.category from the refusal signal
	// (e.g. "cyber"). Empty unless Refused is true. GH-5232.
	RefusalCategory string

	// RefusalExplanation is the stop_details.explanation from the refusal
	// signal. Empty unless Refused is true. GH-5232.
	RefusalExplanation string
}

// BackendConfig contains configuration for executor backends.
type BackendConfig struct {
	// Type specifies which backend to use ("claude-code", "opencode", or "qwen-code")
	Type string `yaml:"type"`

	// AutoCreatePR controls whether PRs are created by default after successful execution.
	// Default: true. Use --no-pr flag to disable for individual tasks.
	AutoCreatePR *bool `yaml:"auto_create_pr,omitempty"`

	// DirectCommit enables committing directly to main without branches or PRs.
	// DANGER: Requires BOTH this config option AND --direct-commit CLI flag.
	// Intended for users who rely on manual QA instead of code review.
	DirectCommit bool `yaml:"direct_commit,omitempty"`

	// DetectEphemeral enables automatic detection of ephemeral tasks (serve, run, etc.)
	// that shouldn't create PRs. When true (default), commands like "serve the app"
	// or "run dev server" will execute without creating a PR.
	DetectEphemeral *bool `yaml:"detect_ephemeral,omitempty"`

	// SkipSelfReview is a deprecated no-op: the self-review phase was retired in
	// GH-6157 and the pre-PR review covers it. Kept so existing configs still load.
	SkipSelfReview bool `yaml:"skip_self_review,omitempty"`

	// ClaudeCode contains Claude Code specific settings
	ClaudeCode *ClaudeCodeConfig `yaml:"claude_code,omitempty"`

	// OpenCode contains OpenCode specific settings
	OpenCode *OpenCodeConfig `yaml:"opencode,omitempty"`

	// QwenCode contains Qwen Code specific settings
	QwenCode *QwenCodeConfig `yaml:"qwen_code,omitempty"`

	// OpenAI contains OpenAI-compatible direct HTTP backend settings
	OpenAI *OpenAIConfig `yaml:"openai,omitempty"`

	// ModelRouting contains model selection based on task complexity
	ModelRouting *ModelRoutingConfig `yaml:"model_routing,omitempty"`

	// Timeout contains execution timeout settings
	Timeout *TimeoutConfig `yaml:"timeout,omitempty"`

	// EffortRouting contains effort level selection based on task complexity
	EffortRouting *EffortRoutingConfig `yaml:"effort_routing,omitempty"`

	// EffortClassifier contains LLM-based effort classification settings (GH-727)
	EffortClassifier *EffortClassifierConfig `yaml:"effort_classifier,omitempty"`

	// Decompose contains auto-decomposition settings for complex tasks
	Decompose *DecomposeConfig `yaml:"decompose,omitempty"`

	// IntentJudge keeps the intent_judge config block loadable. The in-run
	// diff-vs-ticket judge was retired in GH-6157 (the pre-PR review replaces it);
	// the pre-flight issue judge is built from PreFlightJudge.
	IntentJudge *IntentJudgeConfig `yaml:"intent_judge,omitempty"`

	// PrePRReview configures the pre-PR reviewer that runs after the quality
	// gates and before the push (TASK-620). Default off.
	PrePRReview *PrePRReviewConfig `yaml:"pre_pr_review,omitempty"`

	// PreFlightJudge contains pre-flight issue quality judge settings (GH-2802).
	// When enabled, each issue is evaluated by Haiku before dispatch; vague/question/
	// conflicting/stale/out-of-scope issues are declined without burning a worker slot.
	PreFlightJudge *PreFlightJudgeConfig `yaml:"pre_flight_judge,omitempty"`

	// MemoryInjection contains knowledge-graph memory recall settings for
	// executor prompts (TASK-387).
	MemoryInjection *MemoryInjectionConfig `yaml:"memory_injection,omitempty"`

	// AcceptanceEvidence controls the acceptance-checklist evidence gate
	// (GH-5435/GH-5437): running "paste the output" / mutation-style
	// acceptance items in the task worktree and recording their (redacted)
	// results in the PR body. Default: enabled.
	AcceptanceEvidence *AcceptanceEvidenceConfig `yaml:"acceptance_evidence,omitempty"`

	// BasePresence holds the optional TypeSafe (Jev) classifier for the
	// dispatch base-presence gate (TASK-506/GH-5543). Nil means regex only.
	BasePresence *BasePresenceConfig `yaml:"base_presence,omitempty"`

	// TypeSafe is the shared TypeSafe (Jev) connection block. It is populated
	// by config.Load from the top-level `typesafe:` YAML key; the runner reads
	// it from here. The API key comes from TYPESAFE_API_KEY only.
	//
	// Decision: yaml:"-" makes the top-level `typesafe:` block the single
	// canonical shape. A bindable tag let a nested `executor.typesafe:` block
	// unmarshal, only for Load's unconditional copy to overwrite it with nil
	// (GH-5525) — and would double-emit the block when marshalled.
	TypeSafe *typesafe.Config `yaml:"-"`

	// Navigator contains Navigator auto-init settings
	Navigator *NavigatorConfig `yaml:"navigator,omitempty"`

	// Hooks contains Claude Code hooks settings for quality gates during execution
	Hooks *HooksConfig `yaml:"hooks,omitempty"`

	// Planning controls the model used for epic planning subprocesses (GH-2432).
	// Planning gets Opus while execution stays on Sonnet for cost savings.
	Planning *PlanningConfig `yaml:"planning,omitempty"`

	// DailyTicketCap limits how many tickets Pilot starts per calendar day
	// (GH-5806). 0 means unlimited (default). The day boundary is computed in
	// DailyTicketCapTimezone.
	DailyTicketCap int `yaml:"daily_ticket_cap,omitempty"`

	// DailyTicketCapTimezone is the IANA zone name (e.g. "Europe/Berlin")
	// defining the calendar day for DailyTicketCap. Empty means UTC. "Local"
	// is rejected by config validation so the day boundary never depends on
	// the host's timezone.
	DailyTicketCapTimezone string `yaml:"daily_ticket_cap_timezone,omitempty"`

	// UsageLimitPause holds task admission after a run ends rate_limited
	// (a Claude usage-limit failure) until the reported reset (GH-5862).
	// Nil means the defaults: enabled, 6h max, 30m fallback.
	UsageLimitPause *UsageLimitPauseConfig `yaml:"usage_limit_pause,omitempty"`

	// UseWorktree enables git worktree isolation for execution.
	// When true, Pilot creates a temporary worktree for each task, allowing
	// execution even when the user has uncommitted changes in their working directory.
	// Tri-state: nil (key absent) means true. Default: true since GH-5908;
	// an explicit false keeps direct mode (tasks edit the project clone in place).
	// Read through EffectiveUseWorktree(), never the raw field.
	UseWorktree *bool `yaml:"use_worktree,omitempty"`

	// WorktreePoolSize sets the number of pre-created worktrees to pool.
	// When > 0, worktrees are reused across tasks in sequential mode, saving 500ms-2s per task.
	// Pool paths: /tmp/pilot-worktree-pool-N/
	// Set to 0 to disable pooling (current behavior).
	// Default: 0 (disabled)
	WorktreePoolSize int `yaml:"worktree_pool_size,omitempty"`

	// SyncMainAfterTask enables syncing the local main branch with origin after task completion.
	// When true, Pilot fetches origin/main and resets local main to match after each task.
	// This prevents local/remote divergence over time.
	// Default: false (opt-in feature)
	// GH-1018: Added to prevent local/remote main branch divergence
	SyncMainAfterTask bool `yaml:"sync_main_after_task,omitempty"`

	// Retry contains error-type-specific retry strategies (GH-920)
	Retry *RetryConfig `yaml:"retry,omitempty"`

	// Stagnation contains stagnation detection settings (GH-925)
	Stagnation *StagnationConfig `yaml:"stagnation,omitempty"`

	// SubprocessLimits controls memory caps and RSS telemetry for the Claude Code
	// subprocess. Enabled=false by default; flip after collecting a baseline week of
	// peak_rss_mb data to choose a safe cap. GH-3028. The cap is enforced via a
	// cgroup v2 memory.max leaf on Linux (best-effort — degrades to
	// telemetry-only if cgroup v2 isn't delegated) plus a cooperative
	// NODE_OPTIONS=--max-old-space-size V8 heap bound on every platform.
	// GH-4401: NEVER RLIMIT_AS — it caps virtual address space, not RSS, and
	// broke 100% of executor subprocesses on Linux by making every Node/V8
	// HTTPS fetch fail instantly.
	SubprocessLimits *SubprocessLimitsConfig `yaml:"subprocess_limits,omitempty"`

	// Simplification contains code simplification settings (GH-995)
	// When enabled, Pilot auto-simplifies code after implementation for clarity.
	Simplification *SimplifyConfig `yaml:"simplification,omitempty"`

	// PrePushLint enables lint checking before pushing to remote.
	// When true (default), Pilot runs linter (golangci-lint for Go projects) after commit.
	// If fixable issues are found, they are auto-fixed and re-committed.
	// Unfixable issues are included in the execution result.
	// GH-1376: Added to prevent lint-failure cascades
	PrePushLint *bool `yaml:"pre_push_lint,omitempty"`

	// HeartbeatTimeout is the time to wait for any stream-json event before
	// considering the subprocess hung and killing it.
	// Valid range: 1m to 30m. Default: 5m.
	HeartbeatTimeout time.Duration `yaml:"heartbeat_timeout,omitempty"`

	// StallTimeoutMs is the duration (in milliseconds) without any agent event
	// before a session is considered stalled and killed. 0 disables stall detection.
	// Default: 180000 (3 minutes). TASK-308.
	StallTimeoutMs int `yaml:"stall_timeout_ms,omitempty"`

	// PlanningTimeout is the maximum time to wait for epic planning (PlanEpic).
	// If planning exceeds this timeout, execution falls through to direct (non-epic) mode.
	// Default: 2m
	PlanningTimeout time.Duration `yaml:"planning_timeout,omitempty"`

	// DefaultModel overrides all model name references throughout the executor.
	// When set, all internal LLM calls (classifiers, judges, parsers, summaries)
	// use this model instead of hardcoded Anthropic model names.
	// For claude-code backend, main execution does NOT pass --model (lets CC use its own settings).
	// When empty, existing Anthropic defaults are used.
	DefaultModel string `yaml:"default_model,omitempty"`

	// SessionModel is the model of chat turns and of the Navigator bootstrap
	// (TASK-696). It wins over DefaultModel for these sessions. No ticket run,
	// helper or review reads it. When empty, these sessions behave as without
	// the key: Claude Code selects its own model, other backends use DefaultModel.
	SessionModel string `yaml:"session_model,omitempty"`

	// APIBaseURL overrides the Anthropic API base URL for all direct API calls.
	// Used by effort classifier, intent judge, subtask parser, release summary.
	// Example: "https://api.z.ai/api/anthropic" for Z.AI provider.
	// When empty, defaults to "https://api.anthropic.com".
	APIBaseURL string `yaml:"api_base_url,omitempty"`

	// APIAuthToken is the auth token for non-Anthropic providers (GH-2371).
	// Supports ${ENV_VAR} expansion (via os.ExpandEnv during config load).
	// When set together with APIBaseURL, Pilot injects ANTHROPIC_BASE_URL,
	// ANTHROPIC_AUTH_TOKEN, and ANTHROPIC_MODEL into the Claude Code
	// subprocess env so a single config drives both Pilot-internal HTTP calls
	// and the CC subprocess. When empty, the CC subprocess uses its own auth
	// (~/.claude/settings.json, ANTHROPIC_API_KEY, or CC OAuth).
	APIAuthToken string `yaml:"api_auth_token,omitempty"`

	// Version is the Pilot binary version, set at startup from the build-time version var.
	// Used for feature matrix updates and execution reports. Not a config file field.
	Version string `yaml:"-"`

	// FinalizeTimeout bounds the fresh context finalizeCtx grants once the
	// backend has finished and the task's own timeout ctx has already
	// expired: quality gates, pre-PR review, contract-evidence
	// verification, and push/PR creation all run on it. Mirrors
	// orchestrator.execution.finalize_timeout (config.ExecutionConfig),
	// which is copied here at startup. Default: 15m. GH-5346.
	FinalizeTimeout time.Duration `yaml:"finalize_timeout,omitempty"`

	// SelfReviewTimeout is a deprecated no-op (self-review retired in GH-6157);
	// kept so existing configs still load and validate.
	SelfReviewTimeout time.Duration `yaml:"self_review_timeout,omitempty"`

	// AcceptanceEvidenceBudget bounds the whole acceptance-evidence step
	// (every paste-output and mutation item together) so a slow evidence
	// command cannot eat the task budget the PR-create step still needs.
	// Once exhausted, remaining items render "Not verified: evidence budget
	// exhausted". Default: 15m. GH-5867.
	AcceptanceEvidenceBudget time.Duration `yaml:"acceptance_evidence_budget,omitempty"`
}

// defaultAcceptanceEvidenceBudget is the AcceptanceEvidenceBudget default.
const defaultAcceptanceEvidenceBudget = 15 * time.Minute

// EffectiveAcceptanceEvidenceBudget returns the acceptance-evidence step
// budget, applying the 15-minute default when unset or non-positive. GH-5867.
func (c *BackendConfig) EffectiveAcceptanceEvidenceBudget() time.Duration {
	if c == nil || c.AcceptanceEvidenceBudget <= 0 {
		return defaultAcceptanceEvidenceBudget
	}
	return c.AcceptanceEvidenceBudget
}

// EffectiveFinalizeTimeout returns the post-backend finalization budget,
// applying the 15-minute default when FinalizeTimeout is zero or unset.
// GH-5346.
func (c *BackendConfig) EffectiveFinalizeTimeout() time.Duration {
	if c == nil || c.FinalizeTimeout <= 0 {
		return 15 * time.Minute
	}
	return c.FinalizeTimeout
}

// EffectiveStallTimeout returns the stall detection threshold, applying the
// default of 3 minutes when StallTimeoutMs is zero or unset.
// Returns 0 only when StallTimeoutMs is explicitly set to a negative value,
// which disables stall detection entirely.
func (c *BackendConfig) EffectiveStallTimeout() time.Duration {
	if c == nil || c.StallTimeoutMs == 0 {
		return 3 * time.Minute
	}
	if c.StallTimeoutMs < 0 {
		return 0
	}
	return time.Duration(c.StallTimeoutMs) * time.Millisecond
}

// EffectiveHeartbeatTimeout returns the heartbeat timeout to use, applying
// defaults and clamping to the valid range [1m, 30m].
func (c *BackendConfig) EffectiveHeartbeatTimeout() time.Duration {
	if c == nil || c.HeartbeatTimeout <= 0 {
		return DefaultHeartbeatTimeout
	}
	if c.HeartbeatTimeout < MinHeartbeatTimeout {
		return MinHeartbeatTimeout
	}
	if c.HeartbeatTimeout > MaxHeartbeatTimeout {
		return MaxHeartbeatTimeout
	}
	return c.HeartbeatTimeout
}

// ResolveModel returns the default model if set, otherwise falls back to the explicit model name.
// Use this wherever a model name is needed: classifiers, judges, parsers, summaries.
func (c *BackendConfig) ResolveModel(explicit string) string {
	if c != nil && c.DefaultModel != "" {
		return c.DefaultModel
	}
	return explicit
}

// ResolveAPIBaseURL returns the configured API base URL, or the Anthropic default.
// Callers should append "/v1/messages" for the full endpoint.
func (c *BackendConfig) ResolveAPIBaseURL() string {
	if c != nil && c.APIBaseURL != "" {
		return c.APIBaseURL
	}
	return "https://api.anthropic.com"
}

// ModelRoutingConfig controls which model to use based on task complexity.
// Enables cost optimization by using cheaper models for simple tasks.
//
// Example YAML configuration:
//
//	executor:
//	  model_routing:
//	    enabled: true
//	    trivial: "claude-haiku-4-5-20251001"    # Typos, log additions, renames
//	    simple: "claude-sonnet-5-6"             # Small fixes, add fields
//	    medium: "claude-sonnet-5-6"             # Standard feature work
//	    complex: "claude-sonnet-5-6"            # Refactors, migrations
//
// Task complexity is auto-detected from the issue description and labels.
// When enabled, reduces costs by ~40% while maintaining quality for complex tasks.
type ModelRoutingConfig struct {
	// Enabled controls whether model routing is active.
	// When false (default), the orchestrator's model setting is used for all tasks.
	Enabled bool `yaml:"enabled"`

	// Trivial is the model for trivial tasks (typos, log additions, renames).
	// Default: "claude-haiku-4-5-20251001"
	Trivial string `yaml:"trivial"`

	// Simple is the model for simple tasks (small fixes, add field, update config).
	// Default: "claude-sonnet-5-6"
	Simple string `yaml:"simple"`

	// Medium is the model for standard feature work (new endpoints, components).
	// Default: "claude-sonnet-5-6"
	Medium string `yaml:"medium"`

	// Complex is the model for architectural work (refactors, migrations, new systems).
	// Default: "claude-sonnet-5-6"
	Complex string `yaml:"complex"`
}

// TimeoutConfig controls execution timeouts to prevent stuck tasks.
type TimeoutConfig struct {
	// Default is the default timeout for all tasks
	Default string `yaml:"default"`

	// Trivial is the timeout for trivial tasks (shorter)
	Trivial string `yaml:"trivial"`

	// Simple is the timeout for simple tasks
	Simple string `yaml:"simple"`

	// Medium is the timeout for medium tasks
	Medium string `yaml:"medium"`

	// Complex is the timeout for complex tasks (longer)
	Complex string `yaml:"complex"`
}

// EffortRoutingConfig controls the effort level based on task complexity.
// Effort controls how many tokens Claude uses when responding — trading off
// between thoroughness and efficiency. Works with Claude API output_config.effort.
//
// Example YAML configuration:
//
//	executor:
//	  effort_routing:
//	    enabled: true
//	    trivial: "low"     # Fast, minimal token spend
//	    simple: "medium"   # Balanced
//	    medium: "high"     # Standard (default behavior)
//	    complex: "max"     # Deepest reasoning
type EffortRoutingConfig struct {
	// Enabled controls whether effort routing is active.
	// When false (default), effort is not set (uses model default of "high").
	Enabled bool `yaml:"enabled"`

	// Trivial effort for trivial tasks. Default: "low"
	Trivial string `yaml:"trivial"`

	// Simple effort for simple tasks. Default: "medium"
	Simple string `yaml:"simple"`

	// Medium effort for standard tasks. Default: "high"
	Medium string `yaml:"medium"`

	// Complex effort for architectural work. Default: "max"
	Complex string `yaml:"complex"`
}

// EffortClassifierConfig configures the LLM-based effort classifier that analyzes
// task content to recommend the appropriate effort level before execution.
// Falls back to static complexity→effort mapping on failure.
//
// GH-727: Smarter effort selection via LLM analysis.
// Cost: ~$0.0002 per classification (negligible vs execution savings).
//
// Example YAML configuration:
//
//	executor:
//	  effort_classifier:
//	    enabled: true
//	    model: "claude-haiku-4-5-20251001"
//	    timeout: 30s
type EffortClassifierConfig struct {
	// Enabled controls whether LLM effort classification is active.
	// When false (default), static complexity→effort mapping is used.
	Enabled bool `yaml:"enabled"`

	// Model is the model to use for effort classification.
	// Default: "claude-haiku-4-5-20251001"
	Model string `yaml:"model,omitempty"`

	// Timeout is the maximum time to wait for LLM response.
	// Default: "30s"
	Timeout string `yaml:"timeout,omitempty"`
}

// DefaultEffortClassifierConfig returns default effort classifier configuration.
func DefaultEffortClassifierConfig() *EffortClassifierConfig {
	return &EffortClassifierConfig{
		Enabled: true,
		Model:   "claude-haiku-4-5-20251001",
		Timeout: "30s",
	}
}

// IntentJudgeConfig is the executor.intent_judge block. It configured the in-run
// intent judge, retired in GH-6157 (the pre-PR review replaces it); no runner
// code reads it now and it stays so existing configs load.
//
// Example YAML configuration:
//
//	executor:
//	  intent_judge:
//	    enabled: true
//	    model: "claude-haiku-4-5-20251001"
//	    max_diff_chars: 32000
type IntentJudgeConfig struct {
	// Enabled is not read since the in-run judge was retired.
	// Default: true (when config block is present).
	Enabled *bool `yaml:"enabled,omitempty"`

	// Model is the model to use for intent evaluation. Default: "claude-haiku-4-5-20251001"
	Model string `yaml:"model,omitempty"`

	// MaxDiffChars is the maximum diff size in characters before truncation
	// falls back to per-file truncation with a full file manifest (GH-4407).
	// Default: 32000.
	MaxDiffChars int `yaml:"max_diff_chars,omitempty"`

	// Timeout is the maximum time to wait for the judge subprocess. GH-4669:
	// raised default from 30s to 60s after live-box reproduction showed real
	// (non-trivial diff) invocations baseline at 18.7-22.5s, leaving the old
	// deadline almost no margin and causing a 17-day, 100%-failure fail-open
	// streak. Default: "60s".
	Timeout string `yaml:"timeout,omitempty"`
}

// DefaultIntentJudgeConfig returns default intent judge configuration.
func DefaultIntentJudgeConfig() *IntentJudgeConfig {
	enabled := true
	return &IntentJudgeConfig{
		Enabled:      &enabled,
		Model:        "claude-haiku-4-5-20251001",
		MaxDiffChars: 32000,
		Timeout:      "60s",
	}
}

// Pre-PR review modes (executor.pre_pr_review.mode).
const (
	// PrePRReviewModeOff runs no pre-PR review.
	PrePRReviewModeOff = "off"
	// PrePRReviewModeShadow runs the review after the gates, records the
	// verdict and writes nothing to GitHub.
	PrePRReviewModeShadow = "shadow"
	// PrePRReviewModeEnforce is shadow plus acting on the verdict: a REQUEST-CHANGES
	// with a blocking defect gets one fix round before the push (runReviewFix).
	PrePRReviewModeEnforce = "enforce"

	// PrePRReviewOnUnfixedHold ends a run whose blocking defects survive the fix
	// round needs_human: the branch is pushed, no PR is opened (default).
	PrePRReviewOnUnfixedHold = "hold"
	// PrePRReviewOnUnfixedOpenPR opens the PR anyway; autopilot parks it
	// awaiting approval.
	PrePRReviewOnUnfixedOpenPR = "open_pr"
)

const (
	defaultPrePRReviewTimeout    = 6 * time.Minute
	defaultPrePRReviewFixTimeout = 10 * time.Minute
	defaultPrePRReviewFixRounds  = 1
	// defaultPrePRReviewRegateTimeout bounds the re-gate after a fix: above the
	// slowest observed full gate run (a 17m test gate), with the per-gate
	// timeouts still applying inside it.
	defaultPrePRReviewRegateTimeout = 20 * time.Minute
)

// PrePRReviewConfig configures the pre-PR review: the post-merge reviewer's
// checklist run over the full diff inside the executor, after the quality
// gates and before the push. It replaced the self-review phase and the in-run
// intent judge, which GH-6157 removed.
//
// Example YAML configuration:
//
//	executor:
//	  pre_pr_review:
//	    mode: shadow
//	    timeout: 6m
type PrePRReviewConfig struct {
	// Mode is off (default), shadow (review, record the verdict, write nothing
	// to GitHub) or enforce (shadow plus acting on the verdict).
	Mode string `yaml:"mode,omitempty"`

	// Model is the reviewer model. Empty uses the executor's default model.
	Model string `yaml:"model,omitempty"`

	// Timeout bounds one review. Default: 6m.
	Timeout time.Duration `yaml:"timeout,omitempty"`

	// FixTimeout bounds one fix round (enforce mode). Default: 10m.
	FixTimeout time.Duration `yaml:"fix_timeout,omitempty"`

	// RegateTimeout bounds the quality-gate re-run after a fix (enforce mode). It
	// must exceed the project's slowest gate run; the per-gate timeouts still
	// apply inside it. Default: 20m.
	RegateTimeout time.Duration `yaml:"regate_timeout,omitempty"`

	// OnUnfixed is what enforce mode does with a REQUEST-CHANGES whose blocking
	// defects survive the fix round: hold (default; push the branch, open no PR,
	// post the defects on the issue under pilot-needs-human, end needs_human) or
	// open_pr (open the PR and let autopilot park it awaiting approval).
	// Daemon-wide: there is no per-project override.
	OnUnfixed string `yaml:"on_unfixed,omitempty"`

	// MaxFixRounds is the number of fix rounds a REQUEST-CHANGES may start
	// (used by a later leg). Default: 1.
	MaxFixRounds int `yaml:"max_fix_rounds,omitempty"`

	// MaxDiffChars is the reviewer's diff budget; 0 keeps the reviewer default
	// (DefaultPostMergeReviewMaxDiffChars).
	MaxDiffChars int `yaml:"max_diff_chars,omitempty"`

	// Passes is the number of reviewer passes per review: 1 (default; 0 means 1)
	// or 2 — a hunk pass and an adjacent pass on one checkout, defects united by
	// location (GH-5977). Each pass gets the full Timeout (GH-5980).
	Passes int `yaml:"passes,omitempty"`

	// SkipComplexity lists task complexities that skip the review. Unset
	// defaults to [trivial]; an explicit empty list skips none.
	SkipComplexity []string `yaml:"skip_complexity,omitempty"`
}

// DefaultPrePRReviewConfig returns the default pre-PR review configuration:
// off, with the documented defaults for everything else.
func DefaultPrePRReviewConfig() *PrePRReviewConfig {
	return &PrePRReviewConfig{
		Mode:           PrePRReviewModeOff,
		Timeout:        defaultPrePRReviewTimeout,
		FixTimeout:     defaultPrePRReviewFixTimeout,
		MaxFixRounds:   defaultPrePRReviewFixRounds,
		SkipComplexity: []string{string(ComplexityTrivial)},
	}
}

// EffectiveMode returns the mode, off when unset.
func (c *PrePRReviewConfig) EffectiveMode() string {
	if c == nil || c.Mode == "" {
		return PrePRReviewModeOff
	}
	return c.Mode
}

// EffectiveTimeout returns the review timeout, 6m when unset.
func (c *PrePRReviewConfig) EffectiveTimeout() time.Duration {
	if c == nil || c.Timeout <= 0 {
		return defaultPrePRReviewTimeout
	}
	return c.Timeout
}

// EffectivePasses returns the number of reviewer passes: 2 or the default 1.
func (c *PrePRReviewConfig) EffectivePasses() int {
	if c != nil && c.Passes == 2 {
		return 2
	}
	return 1
}

// EffectiveFixTimeout returns the fix-round timeout, 10m when unset.
func (c *PrePRReviewConfig) EffectiveFixTimeout() time.Duration {
	if c == nil || c.FixTimeout <= 0 {
		return defaultPrePRReviewFixTimeout
	}
	return c.FixTimeout
}

// EffectiveRegateTimeout returns the re-gate budget, 20m when unset.
func (c *PrePRReviewConfig) EffectiveRegateTimeout() time.Duration {
	if c == nil || c.RegateTimeout <= 0 {
		return defaultPrePRReviewRegateTimeout
	}
	return c.RegateTimeout
}

// EffectiveOnUnfixed returns on_unfixed, hold when unset.
func (c *PrePRReviewConfig) EffectiveOnUnfixed() string {
	if c == nil || c.OnUnfixed == "" {
		return PrePRReviewOnUnfixedHold
	}
	return c.OnUnfixed
}

// EffectiveMaxFixRounds returns the fix-round bound, 1 when unset.
func (c *PrePRReviewConfig) EffectiveMaxFixRounds() int {
	if c == nil || c.MaxFixRounds <= 0 {
		return defaultPrePRReviewFixRounds
	}
	return c.MaxFixRounds
}

// SkipsComplexity reports whether tasks of complexity cx skip the review.
func (c *PrePRReviewConfig) SkipsComplexity(cx Complexity) bool {
	skip := []string{string(ComplexityTrivial)}
	if c != nil && c.SkipComplexity != nil {
		skip = c.SkipComplexity
	}
	for _, s := range skip {
		if strings.EqualFold(strings.TrimSpace(s), string(cx)) {
			return true
		}
	}
	return false
}

// PrePRReviewMode returns the effective pre-PR review mode of the config.
func (c *BackendConfig) PrePRReviewMode() string {
	if c == nil {
		return PrePRReviewModeOff
	}
	return c.PrePRReview.EffectiveMode()
}

// PreFlightJudgeConfig configures the pre-flight issue quality judge (GH-2802).
// When enabled, Haiku evaluates each issue before dispatch and declines
// vague/question/conflicting/stale/out-of-scope issues without burning a worker slot.
//
// Example YAML configuration:
//
//	executor:
//	  pre_flight_judge:
//	    enabled: true
//	    api_key: "${ANTHROPIC_API_KEY}"
type PreFlightJudgeConfig struct {
	// Enabled controls whether the pre-flight judge runs before dispatch. Default: false.
	Enabled bool `yaml:"enabled"`

	// Deprecated: API key is no longer used. Pre-flight judge calls Claude Code subprocess
	// and bills to the operator's subscription. Field retained for backwards-compatible YAML
	// parsing; will be removed in a future major version.
	APIKey string `yaml:"api_key,omitempty"`

	// Timeout is the maximum time to wait for the judge subprocess. GH-4669:
	// empty falls back to IntentJudge's raised 60s default (see
	// IntentJudgeConfig.Timeout doc for the RCA behind the raise).
	Timeout string `yaml:"timeout,omitempty"`
}

// DefaultAcceptanceEvidenceAllowedCommands is the default command allowlist
// for the acceptance-evidence gate (GH-5437): an evidence command is only
// ever spawned when its first whitespace-delimited token is one of these.
// Everything else is reported "Not verified: command not in allowlist" and
// never reaches exec — this is what stops an issue-authored `env` or
// `cat ~/.pilot/config.yaml` from running at all, not just from having its
// output redacted.
func DefaultAcceptanceEvidenceAllowedCommands() []string {
	return []string{"go", "make", "npm", "npx", "bun", "bunx", "pnpm", "yarn", "pytest", "cargo"}
}

// defaultAcceptanceEvidenceCommandTimeout bounds a single evidence/mutation
// command's runtime (GH-5437): PR #5436 ran commands under the task's own
// context with no independent timeout, so a hung command blocked PR
// creation for the rest of the task budget.
const defaultAcceptanceEvidenceCommandTimeout = 10 * time.Minute

// AcceptanceEvidenceConfig controls the acceptance-checklist evidence gate
// (GH-5435, revised GH-5437). When enabled, the executor recognises
// acceptance items asking for a command's output to be "pasted into the PR
// body" (patterns: "pasted into the PR body", "paste the output", "terminal
// output") and mutation-style items ("change/delete/remove … -> TestY
// fails"), runs them against the task's own worktree after implementation,
// and appends "## Evidence" / "## Not verified" sections to the PR body.
// Same Enabled flag also gates the GH-5466 diff-coverage check
// (acceptance_evidence_diff_coverage.go / runDiffCoverageCheck in
// acceptance_evidence_run.go): a file path named under the issue's Change/
// Changes/Implementation/Fix/Acceptance sections that the PR's own diff
// against base never touches is appended into the same "## Not verified"
// section, one bullet per uncovered path.
// Default: enabled — see DefaultBackendConfig.
//
// Example YAML configuration:
//
//	executor:
//	  acceptance_evidence:
//	    enabled: true
//	    allowed_commands: [go, make, npm, npx, bun, bunx, pnpm, yarn, pytest, cargo]
//	    command_timeout: 10m
type AcceptanceEvidenceConfig struct {
	// Enabled controls whether the gate runs at all. When false, PR-body
	// assembly is byte-identical to the pre-GH-5435 behavior — no commands
	// are run and no sections are appended.
	Enabled *bool `yaml:"enabled,omitempty"`

	// AllowedCommands is the command allowlist (GH-5437): an evidence
	// command is only spawned when its first token matches an entry here.
	// Empty/omitted falls back to DefaultAcceptanceEvidenceAllowedCommands.
	AllowedCommands []string `yaml:"allowed_commands,omitempty"`

	// CommandTimeout bounds a single command's runtime (GH-5437), e.g.
	// "10m". Empty/invalid falls back to
	// defaultAcceptanceEvidenceCommandTimeout (10 minutes).
	CommandTimeout string `yaml:"command_timeout,omitempty"`

	// Classifier optionally layers a TypeSafe (Jev) classifier on top of the
	// regex classifier, which stays the floor and fallback.
	Classifier *AcceptanceClassifierConfig `yaml:"classifier,omitempty"`
}

const (
	// AcceptanceClassifierRegex is the deterministic, offline classifier.
	AcceptanceClassifierRegex = "regex"
	// AcceptanceClassifierJev is the optional TypeSafe Jev classifier.
	AcceptanceClassifierJev = "jev"

	defaultAcceptanceClassifierMinConfidence = 0.8
)

// AcceptanceClassifierConfig configures the optional model classifier for
// acceptance items. Only checklist text leaves the machine, and only when
// provider is "jev" and TYPESAFE_API_KEY is set.
type AcceptanceClassifierConfig struct {
	// Provider is "regex" (default) or "jev".
	Provider string `yaml:"provider,omitempty"`
	// MinConfidence is the confidence (0..1) a model verdict needs to override
	// the regex verdict. Default 0.8; out-of-range falls back.
	MinConfidence *float64 `yaml:"min_confidence,omitempty"`
	// Shadow, when true (default), records what the model would have decided
	// without changing behaviour.
	Shadow *bool `yaml:"shadow,omitempty"`
}

// EffectiveClassifierProvider returns "regex" unless provider is "jev" and
// TYPESAFE_API_KEY is non-empty. Safe on nil receivers.
func (c *AcceptanceEvidenceConfig) EffectiveClassifierProvider() string {
	if c == nil || c.Classifier == nil {
		return AcceptanceClassifierRegex
	}
	if strings.EqualFold(strings.TrimSpace(c.Classifier.Provider), AcceptanceClassifierJev) {
		if key, _ := typesafe.APIKeyFromEnv(); key != "" {
			return AcceptanceClassifierJev
		}
	}
	return AcceptanceClassifierRegex
}

// EffectiveMinConfidence returns the configured minimum confidence, or 0.8
// when unset or outside 0..1. Safe on nil receivers.
func (c *AcceptanceEvidenceConfig) EffectiveMinConfidence() float64 {
	if c == nil || c.Classifier == nil || c.Classifier.MinConfidence == nil {
		return defaultAcceptanceClassifierMinConfidence
	}
	v := *c.Classifier.MinConfidence
	if !(v >= 0 && v <= 1) { // also rejects NaN
		return defaultAcceptanceClassifierMinConfidence
	}
	return v
}

// EffectiveShadow returns whether the classifier runs in shadow mode; default
// true. Safe on nil receivers.
func (c *AcceptanceEvidenceConfig) EffectiveShadow() bool {
	if c == nil || c.Classifier == nil || c.Classifier.Shadow == nil {
		return true
	}
	return *c.Classifier.Shadow
}

// BasePresenceConfig configures the dispatch base-presence gate's optional
// model classifier (TASK-506/GH-5543). The regex extractor
// (ExtractReferencedPaths) always runs first and stays the floor.
//
//	executor:
//	  base_presence:
//	    classifier:
//	      provider: regex   # regex (default) | jev
//	      min_confidence: 0.8
//	      shadow: true
type BasePresenceConfig struct {
	// Classifier mirrors acceptance_evidence.classifier: same keys, same
	// defaults, same TYPESAFE_API_KEY requirement.
	Classifier *AcceptanceClassifierConfig `yaml:"classifier,omitempty"`
}

// EffectiveClassifierProvider returns "regex" unless provider is "jev" and
// TYPESAFE_API_KEY is non-empty. Safe on nil receivers.
func (c *BasePresenceConfig) EffectiveClassifierProvider() string {
	if c == nil {
		return AcceptanceClassifierRegex
	}
	return (&AcceptanceEvidenceConfig{Classifier: c.Classifier}).EffectiveClassifierProvider()
}

// EffectiveMinConfidence returns the configured minimum confidence, or 0.8
// when unset or outside 0..1. Safe on nil receivers.
func (c *BasePresenceConfig) EffectiveMinConfidence() float64 {
	if c == nil {
		return defaultAcceptanceClassifierMinConfidence
	}
	return (&AcceptanceEvidenceConfig{Classifier: c.Classifier}).EffectiveMinConfidence()
}

// EffectiveShadow returns whether the classifier runs in shadow mode; default
// true. Safe on nil receivers.
func (c *BasePresenceConfig) EffectiveShadow() bool {
	if c == nil {
		return true
	}
	return (&AcceptanceEvidenceConfig{Classifier: c.Classifier}).EffectiveShadow()
}

// IsEnabled reports whether the acceptance-evidence gate should run,
// treating a nil config or nil Enabled pointer as enabled (the documented
// default) — only an explicit `enabled: false` turns the gate off.
func (c *AcceptanceEvidenceConfig) IsEnabled() bool {
	if c == nil || c.Enabled == nil {
		return true
	}
	return *c.Enabled
}

// EffectiveAllowedCommands returns the configured command allowlist, or
// DefaultAcceptanceEvidenceAllowedCommands when unset.
func (c *AcceptanceEvidenceConfig) EffectiveAllowedCommands() []string {
	if c == nil || len(c.AllowedCommands) == 0 {
		return DefaultAcceptanceEvidenceAllowedCommands()
	}
	return c.AllowedCommands
}

// EffectiveCommandTimeout returns the configured per-command timeout, or
// defaultAcceptanceEvidenceCommandTimeout when unset or unparseable.
func (c *AcceptanceEvidenceConfig) EffectiveCommandTimeout() time.Duration {
	if c == nil || c.CommandTimeout == "" {
		return defaultAcceptanceEvidenceCommandTimeout
	}
	d, err := time.ParseDuration(c.CommandTimeout)
	if err != nil || d <= 0 {
		return defaultAcceptanceEvidenceCommandTimeout
	}
	return d
}

// MemoryInjectionConfig controls whether relevant knowledge-graph memories
// (pitfalls, patterns, decisions, learnings) are appended to executor
// prompts. Recall is pure local computation over .agent/knowledge/graph.json
// (see internal/memory/graphrecall) — fail-open on a missing or malformed
// graph, so injection never blocks execution. Skipped for LocalMode tasks
// (GH-2103) and when the project has no .agent/ directory. TASK-387.
//
// Example YAML configuration:
//
//	executor:
//	  memory_injection:
//	    enabled: true
//	    max_memories: 5
type MemoryInjectionConfig struct {
	// Enabled controls whether the "Known pitfalls from project memory"
	// block is appended to the prompt. Default: true.
	Enabled bool `yaml:"enabled"`

	// MaxMemories caps how many ranked memories are included in the
	// injected block (also capped at ~1500 chars total, whichever is
	// smaller). Default: 5.
	MaxMemories int `yaml:"max_memories"`
}

// DefaultMemoryInjectionConfig returns default memory injection configuration.
func DefaultMemoryInjectionConfig() *MemoryInjectionConfig {
	return &MemoryInjectionConfig{
		Enabled:     true,
		MaxMemories: 5,
	}
}

// ClaudeCodeConfig contains Claude Code backend configuration.
type ClaudeCodeConfig struct {
	// Command is the path to the claude CLI (default: "claude")
	Command string `yaml:"command,omitempty"`

	// ExtraArgs are additional arguments to pass to the CLI
	ExtraArgs []string `yaml:"extra_args,omitempty"`

	// UseStructuredOutput enables --json-schema structured output for classifiers and post-execution summary (default: false)
	UseStructuredOutput bool `yaml:"use_structured_output,omitempty"`

	// UseSessionResume enables session resume for the review-fix round (GH-1265).
	// When true, the round uses --resume <session_id> to continue the
	// original session, eliminating ~40% token waste from context rebuild.
	// Default: false
	UseSessionResume bool `yaml:"use_session_resume,omitempty"`

	// UseFromPR enables --from-pr session resumption for autopilot fix issues (GH-1267).
	// When true and a FromPR is specified, uses --from-pr <N> to resume the session
	// linked to the original PR, giving Claude full context of previous changes.
	// Default: false
	UseFromPR bool `yaml:"use_from_pr,omitempty"`

	// Disable1MContext opts out of 1M context (sets CLAUDE_CODE_DISABLE_1M_CONTEXT=1).
	// When true, forces 200K context window. Default false = use Claude Code defaults.
	Disable1MContext bool `yaml:"disable_1m_context,omitempty"`

	// MaxOutputTokens sets CLAUDE_CODE_MAX_OUTPUT_TOKENS. Default 0 = Claude Code default (32K).
	MaxOutputTokens int `yaml:"max_output_tokens,omitempty"`

	// DisableNavigatorForEpic skips Navigator context injection (project README,
	// SOPs, knowledge graph, memories) for COMPLEX / EPIC tasks. GH-2332: large
	// Navigator prompts on Opus 4.7 have correlated with OOM-killed subprocesses
	// on long runs. When true, such tasks fall back to the lean non-Navigator
	// prompt. Default: false (Navigator context always injected when available).
	DisableNavigatorForEpic bool `yaml:"disable_navigator_for_epic,omitempty"`

	// AllowedTools restricts the set of tools the Claude Code subprocess may use.
	// Maps to the CLI's --allowedTools flag. Default (when unset, see
	// DefaultAllowedToolsExecution) keeps the standard execution toolbox while
	// excluding heavy MCP-loaded tools, cutting per-turn token cost. GH-2432.
	AllowedTools []string `yaml:"allowed_tools,omitempty"`

	// MCPConfigPath points to an MCP server config file passed via --mcp-config.
	// When empty, the subprocess does NOT load any MCP servers — drastically
	// reducing tool-definition tokens replayed on every turn. GH-2432.
	MCPConfigPath string `yaml:"mcp_config_path,omitempty"`

	// GhGuard enables the gh-guard shim (GH-4671): a per-execution `gh` CLI
	// interceptor prepended onto the subprocess PATH that classifies every
	// `gh` invocation against a data-driven allowlist (reads and the
	// session's own PR/issue always allowed; issue/PR lifecycle mutations,
	// cross-issue targeting, and other-repo targeting always denied) before
	// exec-ing the real `gh`. This is the durable/preventive half of the
	// GH-4649 containment pair — the detective half (GH-4670) can only
	// report a bad `gh` call after it already reached GitHub.
	// Default: true. Escape hatch for environments where the shim causes
	// friction (e.g. `gh` used in ways this guard doesn't yet recognize);
	// use GhGuardEnabled() to read, which treats unset as enabled.
	GhGuard *bool `yaml:"gh_guard,omitempty"`

	// ReadGuard enables the read guard (GH-6252): a per-run PreToolUse hook
	// that blocks Read/Grep/Glob/NotebookRead/Bash calls touching the Pilot
	// home, the config file or /proc/*/environ. A guard against accidental
	// reads, not a security boundary. Default: true; use ReadGuardEnabled() to
	// read (unset is enabled).
	ReadGuard *bool `yaml:"read_guard,omitempty"`

	// RefusePeerMessages puts crossSessionInbound: refuse into the run
	// settings file of every Claude Code session (GH-6888): the session drops
	// messages other Claude Code sessions of the same Unix user send to its
	// inbox socket. Needs Claude Code 2.1.224 or later; an older version
	// ignores the key. Default: true; use RefusePeerMessagesEnabled() to read
	// (unset is enabled).
	RefusePeerMessages *bool `yaml:"refuse_peer_messages,omitempty"`

	// RunAsUser starts every model process as this Unix user through sudo
	// (TASK-651). Empty (the default) runs them as the daemon user, exactly as
	// before. Linux only; leave empty until the agent workspace legs of
	// TASK-651 are released. RunAsGroup is passed as `sudo -g` and is the
	// group of the run guard files.
	RunAsUser  string `yaml:"run_as_user,omitempty"`
	RunAsGroup string `yaml:"run_as_group,omitempty"`
	// RunAsWorkspaceDir is the root of the agent workspaces (TASK-651): with
	// run_as_user set, every git command of the executor in a directory below
	// it runs as the agent user, and each task run gets an agent-owned clone
	// there (agent_workspace.go). Empty: /var/lib/pilot/agent/workspaces, the
	// layout of scripts/box/setup-agent-user.sh. Has no effect while
	// run_as_user is empty.
	RunAsWorkspaceDir string `yaml:"run_as_workspace_dir,omitempty"`
	// RunAsDataDir is the data directory of the daemon (TASK-651), the
	// --data-dir of scripts/box/setup-agent-user.sh. With run_as_user set, the
	// preflight and every agent workspace creation check that it and its
	// top-level entries are closed to the agent user (checkRunAsDataDirModes);
	// the entry that holds the workspace root is skipped. Empty:
	// /var/lib/pilot. Has no effect while run_as_user is empty.
	RunAsDataDir string `yaml:"run_as_data_dir,omitempty"`

	// PilotHome and ConfigPath tell the read guard what to protect. Set by the
	// daemon from the loaded config; empty means ~/.pilot and
	// <home>/config.yaml. Not YAML-configurable.
	PilotHome  string `yaml:"-"`
	ConfigPath string `yaml:"-"`
	// RunAsGatewayPort is the gateway port of the loaded config, which the
	// run_as_user firewall probe checks is closed to the agent user
	// (checkRunAsFirewall). Set by the daemon start only; 0 skips that part
	// of the probe. Not YAML-configurable.
	RunAsGatewayPort int `yaml:"-"`
	// RunAsGatewayHost is the gateway host of the loaded config: it decides
	// the addresses on which the probe checks the gateway port
	// (gatewayProbeAddrs). Set with RunAsGatewayPort. Not YAML-configurable.
	RunAsGatewayHost string `yaml:"-"`
	// RunAsGatewayRequired is set by the daemon start only: with run_as_user
	// set, a RunAsGatewayPort of 0 or below is then a refusal, not a skip of
	// the gateway part of the probe (GH-6480). Not YAML-configurable.
	RunAsGatewayRequired bool `yaml:"-"`
	// RunAsGatewayLiveListenerOK accepts a listener of another process on the
	// gateway port: where the probe cannot listen because the port is in use,
	// it proves the listener answers the daemon user and probes the agent
	// user against it (GH-6829). Set by the pen test harness, which runs
	// next to a running daemon; never by the daemon start. Not
	// YAML-configurable.
	RunAsGatewayLiveListenerOK bool `yaml:"-"`

	// EnvPassthrough lists environment variable names that survive the
	// model-subprocess env scrub (GH-5275/GH-5276) even if they would
	// otherwise be dropped as a secret-shaped name (e.g. an *_API_KEY a
	// project's own test suite legitimately reads). Names only — never
	// logged with values. Default: empty (no exceptions).
	EnvPassthrough []string `yaml:"env_passthrough,omitempty"`

	// ResultExitGrace bounds how long the backend waits for the subprocess to
	// exit after a successful stream-json `result` event (GH-5530). A Bash
	// tool call that outlived its tool timeout can keep the process — and the
	// stdout/stderr pipes — alive after the model already reported completion;
	// once the grace expires the process group is killed and the run is
	// finalized as a success with the parsed result. Zero means the default
	// (DefaultResultExitGrace); a negative value disables the kill.
	ResultExitGrace time.Duration `yaml:"result_exit_grace,omitempty"`

	// Billing chooses how model calls are paid for: the Claude subscription
	// (default) or an Anthropic API key resolved per execution (GH-6016).
	Billing *BillingConfig `yaml:"billing,omitempty"`
}

// DefaultResultExitGrace is the default ClaudeCodeConfig.ResultExitGrace (GH-5530).
const DefaultResultExitGrace = 30 * time.Second

// resultExitGrace resolves the effective grace: 0 → default, <0 → disabled
// (returned as 0, meaning "never arm the timer").
func (c *ClaudeCodeConfig) resultExitGrace() time.Duration {
	if c == nil || c.ResultExitGrace == 0 {
		return DefaultResultExitGrace
	}
	if c.ResultExitGrace < 0 {
		return 0
	}
	return c.ResultExitGrace
}

// GhGuardEnabled reports whether the gh-guard shim (GH-4671) should be
// wired onto Claude Code subprocess spawns. Defaults to true (unset or nil
// config means enabled) — mirrors the GetBoolPtrValue tri-state pattern
// used elsewhere in this package (see hooks.go) so a config author must
// explicitly opt out rather than the guard silently going dark.
func (c *ClaudeCodeConfig) GhGuardEnabled() bool {
	if c == nil {
		return true
	}
	return GetBoolPtrValue(c.GhGuard, true)
}

// ReadGuardEnabled reports whether the read guard (GH-6252) is wired onto
// Claude Code runs. Defaults to true; a nil config means enabled.
func (c *ClaudeCodeConfig) ReadGuardEnabled() bool {
	if c == nil {
		return true
	}
	return GetBoolPtrValue(c.ReadGuard, true)
}

// RefusePeerMessagesEnabled reports whether Claude Code sessions refuse
// messages from other sessions (GH-6888). Defaults to true; a nil config
// means enabled.
func (c *ClaudeCodeConfig) RefusePeerMessagesEnabled() bool {
	if c == nil {
		return true
	}
	return GetBoolPtrValue(c.RefusePeerMessages, true)
}

// PlanningConfig controls the model and behavior for epic planning subprocesses.
// Planning runs benefit from stronger reasoning (Opus); execution runs stay on
// the cheaper, verbose-friendly Sonnet. GH-2432.
type PlanningConfig struct {
	// Model is the Claude model name passed to the planning subprocess via
	// --model and the ANTHROPIC_MODEL env var. Default: "claude-opus-4-7".
	Model string `yaml:"model,omitempty"`
}

// DefaultPlanningConfig returns the default planning config (Opus 4.7).
func DefaultPlanningConfig() *PlanningConfig {
	return &PlanningConfig{Model: "claude-opus-4-7"}
}

// DefaultAllowedToolsExecution is the default --allowedTools list for execution
// subprocesses. Excludes MCP and Web* tools to cut per-turn context bloat.
// GH-2432.
func DefaultAllowedToolsExecution() []string {
	return []string{"Read", "Write", "Edit", "Bash", "Grep", "Glob", "Task"}
}

// DefaultAllowedToolsPlanning is the default --allowedTools list for the
// planning subprocess. Planning should not write code. GH-2432.
func DefaultAllowedToolsPlanning() []string {
	return []string{"Read", "Grep", "Glob"}
}

// QwenCodeConfig contains Qwen Code backend configuration.
// Qwen Code is an open-source CLI coding agent (Gemini CLI fork) by Alibaba.
// Uses subprocess execution with --output-format stream-json, similar to Claude Code.
type QwenCodeConfig struct {
	// Command is the path to the qwen CLI (default: "qwen")
	Command string `yaml:"command,omitempty"`

	// ExtraArgs are additional arguments to pass to the CLI
	ExtraArgs []string `yaml:"extra_args,omitempty"`

	// UseSessionResume enables --resume for session continuation.
	// Default: false
	UseSessionResume bool `yaml:"use_session_resume,omitempty"`
}

// OpenCodeConfig contains OpenCode backend configuration.
type OpenCodeConfig struct {
	// ServerURL is the OpenCode server URL (default: "http://127.0.0.1:4096")
	ServerURL string `yaml:"server_url,omitempty"`

	// Model is the model to use (e.g., "anthropic/claude-sonnet-4")
	Model string `yaml:"model,omitempty"`

	// Provider is the provider name (e.g., "anthropic")
	Provider string `yaml:"provider,omitempty"`

	// AutoStartServer starts the server if not running
	AutoStartServer bool `yaml:"auto_start_server,omitempty"`

	// ServerCommand is the command to start the server (default: "opencode serve")
	ServerCommand string `yaml:"server_command,omitempty"`

	// RequestTimeout is the maximum time to wait for OpenCode HTTP responses.
	// Applies to session creation, message send, and SSE response headers.
	// Default: "10m"
	RequestTimeout string `yaml:"request_timeout,omitempty"`
}

// EffectiveRequestTimeout returns the OpenCode HTTP request timeout.
// Falls back to 10m when empty or invalid.
func (c *OpenCodeConfig) EffectiveRequestTimeout() time.Duration {
	if c == nil || c.RequestTimeout == "" {
		return 10 * time.Minute
	}
	d, err := time.ParseDuration(c.RequestTimeout)
	if err != nil || d <= 0 {
		return 10 * time.Minute
	}
	return d
}

// EffectiveUseWorktree reports whether tasks run in an isolated git worktree.
// Unset (nil) means true: worktree isolation is the default (GH-5908), and an
// explicit false is the opt-out that keeps direct mode.
func (c *BackendConfig) EffectiveUseWorktree() bool {
	if c == nil || c.UseWorktree == nil {
		return true
	}
	return *c.UseWorktree
}

// DefaultBackendConfig returns default backend configuration.
func DefaultBackendConfig() *BackendConfig {
	autoCreatePR := true
	useWorktree := true
	detectEphemeral := true
	prePushLint := true
	acceptanceEvidenceEnabled := true
	return &BackendConfig{
		Type:                     "claude-code",
		AutoCreatePR:             &autoCreatePR,
		UseWorktree:              &useWorktree,
		DetectEphemeral:          &detectEphemeral,
		PrePushLint:              &prePushLint,
		AcceptanceEvidence:       &AcceptanceEvidenceConfig{Enabled: &acceptanceEvidenceEnabled},
		AcceptanceEvidenceBudget: defaultAcceptanceEvidenceBudget,
		PlanningTimeout:          2 * time.Minute,
		DailyTicketCap:           0,
		DailyTicketCapTimezone:   "UTC",
		ClaudeCode: &ClaudeCodeConfig{
			Command:      "claude",
			AllowedTools: DefaultAllowedToolsExecution(),
		},
		QwenCode: &QwenCodeConfig{
			Command: "qwen",
		},
		OpenCode: &OpenCodeConfig{
			ServerURL:       "http://127.0.0.1:4096",
			Model:           "anthropic/" + DefaultSonnetModel,
			Provider:        "anthropic",
			AutoStartServer: true,
			ServerCommand:   "opencode serve",
			RequestTimeout:  "10m",
		},
		ModelRouting:     DefaultModelRoutingConfig(),
		Timeout:          DefaultTimeoutConfig(),
		EffortRouting:    DefaultEffortRoutingConfig(),
		EffortClassifier: DefaultEffortClassifierConfig(),
		Decompose:        DefaultDecomposeConfig(),
		IntentJudge:      DefaultIntentJudgeConfig(),
		PrePRReview:      DefaultPrePRReviewConfig(),
		Navigator:        DefaultNavigatorConfig(),
		Hooks:            DefaultHooksConfig(),
		MemoryInjection:  DefaultMemoryInjectionConfig(),
		Planning:         DefaultPlanningConfig(),
		Retry:            DefaultRetryConfig(),
		Stagnation:       DefaultStagnationConfig(),
		Simplification:   DefaultSimplifyConfig(),
		SubprocessLimits: DefaultSubprocessLimitsConfig(),
	}
}

// DefaultSonnetModel is the single source of truth for the default Sonnet model
// id. It feeds the model routing defaults, the OpenCode default (with an
// "anthropic/" provider prefix), and the orchestrator default in
// internal/config and the setup/onboard wizards. memory.DefaultModel mirrors it;
// change both together.
const DefaultSonnetModel = "claude-sonnet-5-6"

// DefaultHaikuModel is the default model id of trivial tasks. It is a full id
// because the value goes to Claude Code's --model unchanged, and Claude Code
// refuses the short name "claude-haiku" (GH-7196).
const DefaultHaikuModel = "claude-haiku-4-5-20251001"

// DefaultModelRoutingConfig returns default model routing configuration.
// Model routing is enabled by default: Haiku for trivial tasks (speed) and
// Sonnet 5.6 for simple, medium and complex tasks. Opus is planning-only
// (GH-2432) and is never selected by complexity routing.
//
// Complexity detection criteria:
//   - Trivial: Single-file changes, typos, logging, renames
//   - Simple: Small fixes, add/remove fields, config updates
//   - Medium: New endpoints, components, moderate refactoring
//   - Complex: Architecture changes, multi-file refactors, migrations
func DefaultModelRoutingConfig() *ModelRoutingConfig {
	return &ModelRoutingConfig{
		Enabled: true,
		Trivial: DefaultHaikuModel,
		Simple:  DefaultSonnetModel,
		Medium:  DefaultSonnetModel,
		// GH-2432: Sonnet for "complex" too — Opus is reserved for planning only.
		Complex: DefaultSonnetModel,
	}
}

// DefaultEffortRoutingConfig returns default effort routing configuration.
// Effort routing is disabled by default; when enabled, maps task complexity
// to Claude API effort levels for optimal cost/quality trade-off.
func DefaultEffortRoutingConfig() *EffortRoutingConfig {
	return &EffortRoutingConfig{
		Enabled: false,
		Trivial: "low",
		Simple:  "medium",
		Medium:  "high",
		Complex: "max",
	}
}

// DefaultTimeoutConfig returns default timeout configuration.
// Timeouts are calibrated to prevent stuck tasks while allowing complex work.
func DefaultTimeoutConfig() *TimeoutConfig {
	return &TimeoutConfig{
		Default: "30m",
		Trivial: "5m",
		Simple:  "10m",
		Medium:  "30m",
		Complex: "60m",
	}
}

const (
	// DefaultUsageLimitMaxPause caps how long a usage-limit pause can hold
	// admission when the parsed reset is further away.
	DefaultUsageLimitMaxPause = 6 * time.Hour
	// DefaultUsageLimitFallbackPause is the pause used when the error carries
	// no parsable reset time.
	DefaultUsageLimitFallbackPause = 30 * time.Minute
)

// UsageLimitPauseConfig controls the admission pause a rate_limited run arms
// (GH-5862). Example YAML:
//
//	executor:
//	  usage_limit_pause:
//	    enabled: true
//	    max_pause: 6h
//	    fallback_pause: 30m
//	    fallback: pause
type UsageLimitPauseConfig struct {
	// Enabled turns the pause on. Nil (omitted) means true.
	Enabled *bool `yaml:"enabled,omitempty"`

	// MaxPause caps the pause when the parsed reset is further away. Zero
	// means DefaultUsageLimitMaxPause.
	MaxPause time.Duration `yaml:"max_pause,omitempty"`

	// FallbackPause is the pause used when no reset time parses. Zero means
	// DefaultUsageLimitFallbackPause.
	FallbackPause time.Duration `yaml:"fallback_pause,omitempty"`

	// Fallback is what a subscription usage limit does: pause (default) holds
	// admission until the reset; api_key switches the daemon to the billing API
	// key through the runtime override until the reset instead.
	Fallback string `yaml:"fallback,omitempty"`
}

// Accepted values of UsageLimitPauseConfig.Fallback.
const (
	UsageLimitFallbackPause  = "pause"
	UsageLimitFallbackAPIKey = "api_key"
)

// EffectiveFallback returns Fallback, or pause when empty.
func (c *UsageLimitPauseConfig) EffectiveFallback() string {
	if c == nil || c.Fallback == "" {
		return UsageLimitFallbackPause
	}
	return c.Fallback
}

// IsEnabled reports whether the pause is on; a nil receiver or nil Enabled is on.
func (c *UsageLimitPauseConfig) IsEnabled() bool {
	if c == nil || c.Enabled == nil {
		return true
	}
	return *c.Enabled
}

// EffectiveMaxPause returns MaxPause or its default.
func (c *UsageLimitPauseConfig) EffectiveMaxPause() time.Duration {
	if c == nil || c.MaxPause <= 0 {
		return DefaultUsageLimitMaxPause
	}
	return c.MaxPause
}

// EffectiveFallbackPause returns FallbackPause or its default.
func (c *UsageLimitPauseConfig) EffectiveFallbackPause() time.Duration {
	if c == nil || c.FallbackPause <= 0 {
		return DefaultUsageLimitFallbackPause
	}
	return c.FallbackPause
}

// StagnationConfig controls stagnation detection and recovery (GH-925).
// Detects when tasks are stuck in loops, making no progress, or spinning.
//
// Example YAML configuration:
//
//	executor:
//	  stagnation:
//	    enabled: true
//	    warn_timeout: 10m
//	    pause_timeout: 20m
//	    abort_timeout: 30m
//	    warn_at_iteration: 8
//	    abort_at_iteration: 15
//	    commit_partial_work: true
type StagnationConfig struct {
	// Enabled controls whether stagnation detection is active.
	// Default: false (disabled by default).
	Enabled bool `yaml:"enabled"`

	// Timeout thresholds - absolute time since task start
	WarnTimeout  time.Duration `yaml:"warn_timeout"`
	PauseTimeout time.Duration `yaml:"pause_timeout"`
	AbortTimeout time.Duration `yaml:"abort_timeout"`

	// Iteration limits - Claude Code turn count
	WarnAtIteration  int `yaml:"warn_at_iteration"`
	PauseAtIteration int `yaml:"pause_at_iteration"`
	AbortAtIteration int `yaml:"abort_at_iteration"`

	// Loop detection - detect identical states
	StateHistorySize         int `yaml:"state_history_size"`
	IdenticalStatesThreshold int `yaml:"identical_states_threshold"`

	// Recovery settings
	GracePeriod       time.Duration `yaml:"grace_period"`
	CommitPartialWork bool          `yaml:"commit_partial_work"`
}

// DefaultStagnationConfig returns default stagnation detection settings.
func DefaultStagnationConfig() *StagnationConfig {
	return &StagnationConfig{
		Enabled:                  false, // Disabled by default
		WarnTimeout:              10 * time.Minute,
		PauseTimeout:             20 * time.Minute,
		AbortTimeout:             30 * time.Minute,
		WarnAtIteration:          8,
		PauseAtIteration:         12,
		AbortAtIteration:         15,
		StateHistorySize:         5,
		IdenticalStatesThreshold: 3,
		GracePeriod:              30 * time.Second,
		CommitPartialWork:        true,
	}
}

// OpenAIConfig contains configuration for the openai-api direct HTTP backend.
// Supports any provider exposing an OpenAI-compatible /v1/chat/completions endpoint:
// OpenAI, OpenRouter, Groq, Together, Synthetic, vLLM, Ollama, etc.
type OpenAIConfig struct {
	// APIKey is the Bearer token. Supports ${ENV_VAR} expansion.
	// Falls back to OPENAI_API_KEY env var when empty.
	APIKey string `yaml:"api_key,omitempty"`

	// BaseURL is the provider base URL (default: https://api.openai.com/v1).
	// Must expose /chat/completions under this prefix.
	BaseURL string `yaml:"base_url,omitempty"`

	// Model is the default model name (default: gpt-4o).
	Model string `yaml:"model,omitempty"`
}

// SubprocessLimitsConfig controls RSS telemetry and optional memory cap for the
// Claude Code subprocess. GH-3028.
//
// Example YAML configuration:
//
//	executor:
//	  subprocess_limits:
//	    enabled: false           # flip to true after one baseline bench cycle
//	    max_rss_mb: 4096         # RSS cap in MiB (cgroup v2 on Linux; NODE_OPTIONS heap bound everywhere)
//	    sample_interval_sec: 10  # how often to poll /proc/<pid>/status
type SubprocessLimitsConfig struct {
	// Enabled controls whether the memory cap is applied to the subprocess
	// (cgroup v2 memory.max leaf on Linux + NODE_OPTIONS heap bound on every
	// platform). Default: false. Flip to true after collecting a baseline
	// week of peak_rss_mb data to choose a safe cap (recommended: p99 × 1.5).
	Enabled bool `yaml:"enabled"`

	// MaxRSSMB is the resident memory cap in MiB. On Linux, best-effort
	// enforced via a cgroup v2 memory.max leaf (degrades to telemetry-only
	// if cgroup v2 isn't mounted/delegated — see CgroupV2MemoryAvailable).
	// On every platform, also passed to the subprocess as
	// NODE_OPTIONS=--max-old-space-size=<MaxRSSMB>, a cooperative V8 heap
	// bound. Ignored when Enabled=false. Default: 4096 (4 GiB).
	// GH-4401: this field previously drove an RLIMIT_AS virtual-address-space
	// cap, which is NOT an RSS cap and broke 100% of Linux executor
	// subprocesses by making every Node/V8 HTTPS fetch fail instantly. Never
	// reintroduce RLIMIT_AS here.
	MaxRSSMB int `yaml:"max_rss_mb,omitempty"`

	// SampleIntervalSec controls how often (in seconds) the RSS sampler polls the subprocess.
	// Default: 10.
	SampleIntervalSec int `yaml:"sample_interval_sec,omitempty"`
}

// DefaultSubprocessLimitsConfig returns safe defaults: telemetry on, cap off.
func DefaultSubprocessLimitsConfig() *SubprocessLimitsConfig {
	return &SubprocessLimitsConfig{
		Enabled:           false,
		MaxRSSMB:          4096,
		SampleIntervalSec: 10,
	}
}

// BackendType constants for configuration.
const (
	BackendTypeClaudeCode = "claude-code"
	BackendTypeOpenCode   = "opencode"
	BackendTypeQwenCode   = "qwen-code"
)
