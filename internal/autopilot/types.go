package autopilot

import (
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/qf-studio/pilot/internal/ghbudget"
	"github.com/qf-studio/pilot/internal/typesafe"
)

// Environment defines deployment environment behavior.
// Different environments have different levels of automation and approval requirements.
type Environment string

const (
	// EnvDev is the development environment with auto-merge, no approval required.
	EnvDev Environment = "dev"
	// EnvStage is the staging environment with auto-merge after CI passes.
	EnvStage Environment = "stage"
	// EnvProd is the production environment requiring human approval.
	EnvProd Environment = "prod"
)

// ApprovalSource specifies which channel to use for approval requests.
type ApprovalSource string

const (
	// ApprovalSourceTelegram uses Telegram for approval requests.
	ApprovalSourceTelegram ApprovalSource = "telegram"
	// ApprovalSourceSlack uses Slack for approval requests.
	ApprovalSourceSlack ApprovalSource = "slack"
	// ApprovalSourceGitHubReview uses GitHub PR reviews for approval.
	ApprovalSourceGitHubReview ApprovalSource = "github-review"
	// ApprovalSourceConsole stores the request for the gateway approval routes
	// (hosted console) and sends nothing.
	ApprovalSourceConsole ApprovalSource = "console"
)

// GitHubReviewConfig holds configuration for GitHub PR review approval.
type GitHubReviewConfig struct {
	// PollInterval is how often to poll for PR reviews (default: 30s).
	PollInterval time.Duration `yaml:"poll_interval"`
}

// EnvironmentConfig defines a deployment pipeline for one target environment.
type EnvironmentConfig struct {
	// Branch is the target branch for PRs (e.g., "main", "develop").
	Branch string `yaml:"branch"`

	// branchIsDefault marks Branch as the built-in "main" from
	// defaultEnvironments() rather than a user-set value. Unexported, so a YAML
	// entry for the environment never carries it. resolveMainBranch lets the
	// project's branch_from / default_branch outrank a built-in default but
	// not an explicit environments.<env>.branch (GH-5695).
	branchIsDefault bool
	// RequireApproval gates merge on human approval.
	RequireApproval bool `yaml:"require_approval"`
	// ApprovalSource specifies which channel for approvals (telegram, slack, github-review, console).
	ApprovalSource ApprovalSource `yaml:"approval_source,omitempty"`
	// ApprovalTimeout is how long to wait for human approval.
	ApprovalTimeout time.Duration `yaml:"approval_timeout,omitempty"`
	// CITimeout overrides the CI wait timeout for this environment.
	CITimeout time.Duration `yaml:"ci_timeout"`
	// SkipPostMergeCI skips post-merge CI monitoring (fast path).
	SkipPostMergeCI bool `yaml:"skip_post_merge_ci"`
	// MergeMethod overrides the default merge method for this environment.
	MergeMethod string `yaml:"merge_method,omitempty"`
	// PostMerge defines what happens after merge (deployment trigger).
	PostMerge *PostMergeConfig `yaml:"post_merge,omitempty"`
	// Release holds per-environment release configuration.
	Release *ReleaseConfig `yaml:"release,omitempty"`
}

// PostMergeConfig defines the deployment trigger action after PR merge.
type PostMergeConfig struct {
	// Action: "none", "tag", "webhook", "branch-push"
	Action string `yaml:"action"`
	// WebhookURL for action "webhook".
	WebhookURL string `yaml:"webhook_url,omitempty"`
	// WebhookHeaders for action "webhook".
	WebhookHeaders map[string]string `yaml:"webhook_headers,omitempty"`
	// WebhookSecret for action "webhook" HMAC signing.
	WebhookSecret string `yaml:"webhook_secret,omitempty"`
	// DeployBranch for action "branch-push".
	DeployBranch string `yaml:"deploy_branch,omitempty"`
}

// executionModeSequential is the one config.ExecutionConfig.Mode value the
// controller branches on directly (GH-5242/TASK-486): see Config.ExecutionMode.
// Mirrors cmd/pilot/main.go's local executionMode enum, kept as a plain
// string here since the two packages intentionally don't share that type.
const executionModeSequential = "sequential"

// Config holds autopilot configuration for automated PR handling.
type Config struct {
	// Enabled controls whether autopilot mode is active.
	Enabled bool `yaml:"enabled"`
	// Environment determines the automation level (dev/stage/prod).
	Environment Environment `yaml:"environment,omitempty"`

	// DefaultEnvironment names the config-declared default environment used
	// when no runtime --env override is active (GH-4545). ResolvedEnv()
	// consults it directly (no SetActiveEnvironment call required): it
	// resolves against the Environments map first, then the built-in
	// dev/stage/prod defaults (GH-4558), matching the same valid set
	// Validate() and SetActiveEnvironment() accept. Precedence, highest
	// first: activeEnvName (set via SetActiveEnvironment, e.g. --env) >
	// DefaultEnvironment > legacy Environment field > "stage".
	DefaultEnvironment string `yaml:"default_environment,omitempty"`
	// Environments is a map of named environment pipeline configs.
	Environments map[string]*EnvironmentConfig `yaml:"environments,omitempty"`

	// Runtime fields (not serialized to YAML).
	activeEnvName   string
	activeEnvConfig *EnvironmentConfig

	// Approval
	// ApprovalSource specifies which channel to use for approvals (telegram, slack, github-review, console).
	ApprovalSource ApprovalSource `yaml:"approval_source"`
	// GitHubReview holds configuration for GitHub PR review approval.
	GitHubReview *GitHubReviewConfig `yaml:"github_review"`

	// PR Handling
	// AutoMerge enables automatic PR merging when conditions are met.
	AutoMerge bool `yaml:"auto_merge"`
	// MergeMethod specifies how to merge PRs: merge, squash, or rebase.
	MergeMethod string `yaml:"merge_method"`
	// LifecycleNotifications opts in to PR lifecycle notices (merged, CI failed,
	// approval required, fix issue created, released) over the Telegram adapter
	// (GH-5759). Default false: turning on new Telegram traffic for every
	// existing user on upgrade would be a behavior change.
	LifecycleNotifications bool `yaml:"lifecycle_notifications"`
	// StaleBranchSweep opts in to the periodic sweep that deletes orphaned
	// pilot/* remote branches (no open PR references them). GH-5770.
	StaleBranchSweep bool `yaml:"stale_branch_sweep"`
	// StaleBranchMinAge is how old a branch with NO PR must be before the sweep
	// deletes it (guards a run that pushed but has not yet opened its PR). Default 24h.
	StaleBranchMinAge time.Duration `yaml:"stale_branch_min_age"`

	// CI Monitoring
	// CIWaitTimeout is the maximum time to wait for CI to complete.
	CIWaitTimeout time.Duration `yaml:"ci_wait_timeout"`
	// DevCITimeout is the CI timeout for dev environment (default 5m, shorter than stage/prod).
	DevCITimeout time.Duration `yaml:"dev_ci_timeout"`
	// CIPollInterval is how often to check CI status.
	CIPollInterval time.Duration `yaml:"ci_poll_interval"`
	// RequiredChecks lists CI checks that must pass before merge.
	// Deprecated: Use CIChecks.Required instead.
	RequiredChecks []string `yaml:"required_checks"`
	// CIChecks holds CI check discovery configuration.
	CIChecks *CIChecksConfig `yaml:"ci_checks"`

	// CIFailure configures how a failed CI run is classified (TASK-507). The
	// regex classifier is always the floor; ci_failure.classifier optionally
	// layers a TypeSafe (Jev) classifier on top in the retry direction only.
	CIFailure *CIFailureConfig `yaml:"ci_failure,omitempty"`
	// TypeSafe is the shared TypeSafe (Jev) connection block, populated by
	// config.Load from the top-level `typesafe:` YAML key (mem-160: an unwired
	// top-level block is silently dead). The API key comes from
	// TYPESAFE_API_KEY only.
	//
	// Decision: yaml:"-" keeps the top-level `typesafe:` block the single
	// canonical shape, exactly as executor.BackendConfig.TypeSafe does.
	TypeSafe *typesafe.Config `yaml:"-"`

	// Feedback Loop
	// AutoCreateIssues enables automatic issue creation for CI failures.
	AutoCreateIssues bool `yaml:"auto_create_issues"`
	// IssueLabels are labels applied to auto-created issues.
	IssueLabels []string `yaml:"issue_labels"`
	// NotifyOnFailure enables notifications when CI fails.
	NotifyOnFailure bool `yaml:"notify_on_failure"`

	// Review Feedback
	// ReviewFeedback configures automatic handling of PR review change requests.
	ReviewFeedback *ReviewFeedbackConfig `yaml:"review_feedback"`

	// Safety
	// MaxFailures is the circuit breaker threshold before pausing autopilot.
	MaxFailures int `yaml:"max_failures"`
	// ExecutionMode mirrors config.ExecutionConfig.Mode ("sequential",
	// "parallel", "auto", or "" for unset/default) — threaded in from
	// cmd/pilot/main.go's three NewController call sites (GH-5242/TASK-486)
	// rather than read from this struct's own YAML block, since it is really
	// orchestrator.execution.mode, a config sibling of orchestrator.autopilot.
	// The controller only branches on it in one place today: the CI-fix and
	// review-feedback iteration-limit handlers close the failed PR under
	// "sequential" (unblocking the SDK poller's per-PR MergeWaiter, which
	// would otherwise wait on a PR that will never merge) but hold it for a
	// human under any other value, including empty/unset — nothing is
	// blocked on this PR closing under parallel/auto dispatch, so closing
	// there would discard salvageable work for no benefit.
	ExecutionMode string `yaml:"-"`
	// MaxCIFixIterations limits how many CI fix issues can be chained before giving up.
	// Prevents infinite fix cascades where each fix creates a new issue that also fails CI.
	// Default: 3. Set to 0 to disable the limit.
	MaxCIFixIterations int `yaml:"max_ci_fix_iterations"`
	// MaxCIFixPRSize is the net-addition threshold above which autopilot refuses to spawn
	// a fix(ci) issue for the failing PR. A large failing PR is a cascade-contamination
	// signal — the same threshold (#2594) that gates auto-merge also gates fix-issue spawn.
	// Default: 200. Set to 0 to disable the guard.
	MaxCIFixPRSize int `yaml:"max_ci_fix_pr_size"`
	// SizeFloorThreshold is the number of added production lines above which
	// a green pull request waits for a person (the size floor gate,
	// SizeFloorReason). Default: 500 (DefaultSizeFloorThreshold). A value of
	// 0 or below works as the default — the gate cannot be turned off here.
	// GH-6980.
	SizeFloorThreshold int `yaml:"size_floor_threshold"`
	// FailureResetTimeout is how long after the last failure before the per-PR counter resets.
	// Default: 30 minutes.
	FailureResetTimeout time.Duration `yaml:"failure_reset_timeout"`
	// PlatformBreaker configures the GH-4791 cross-PR platform-outage
	// correlation breaker (TASK-458 part 1) — a signal the per-PR circuit
	// breaker above cannot see by construction, since it is deliberately
	// scoped to one PR at a time. nil (the DefaultConfig default) disables
	// it entirely.
	PlatformBreaker *PlatformBreakerConfig `yaml:"platform_breaker"`
	// MaxMergesPerHour limits merge rate to prevent runaway automation.
	MaxMergesPerHour int `yaml:"max_merges_per_hour"`
	// MaxMergeAttempts is the hard cap on non-conflict merge retries before the PR
	// is transitioned to StageFailed and escalated to a human. The circuit breaker
	// (MaxFailures) provides transient backoff; this cap makes persistent failures
	// terminal so they don't loop indefinitely. Default: 5.
	MaxMergeAttempts int `yaml:"max_merge_attempts"`
	// MaxRebaseAttempts is the hard cap on successful auto-rebases (GitHub
	// UpdatePullRequestBranch) for the same PR before autopilot stops
	// re-rebasing and escalates to StageFailed for human attention. Without
	// this cap a PR can cycle conflict -> rebase-success -> CI -> conflict
	// indefinitely, since a successful rebase consumes no other retry budget.
	// The count restarts at 0 while the PR waits for a review with no conflict
	// (GH-7328), so over its life such a PR can have more rebases than the cap.
	// Default: 3.
	MaxRebaseAttempts int `yaml:"max_rebase_attempts"`
	// MaxReleasingAttempts is the hard cap on handleReleasing retries before the PR
	// is transitioned to StageFailed. Prevents a release that can never succeed (e.g.
	// persistent GitHub API errors or a tag creation race) from looping indefinitely.
	// Default: 10.
	MaxReleasingAttempts int `yaml:"max_releasing_attempts"`
	// ApprovalTimeout is how long to wait for human approval in prod.
	ApprovalTimeout time.Duration `yaml:"approval_timeout"`

	// Release holds auto-release configuration.
	Release *ReleaseConfig `yaml:"release"`

	// MergedPRScanWindow is how far back to look for merged PRs on the
	// periodic (every-tick) scan, default 30m. This catches PRs that were
	// merged externally (e.g. via `gh pr merge`) between ticks. See
	// StartupMergedPRScanWindow for the one-time boot catch-up sweep, which
	// uses a much wider window since it needs to cover time the daemon was
	// offline.
	MergedPRScanWindow time.Duration `yaml:"merged_pr_scan_window"`

	// StartupMergedPRScanWindow is the lookback window for the one-time
	// startup catch-up sweep (ScanRecentlyMergedPRsAtStartup), distinct from
	// MergedPRScanWindow's periodic 30m. Default 72h (down from the previous
	// hardcoded 720h/30d — GH-4391): GH-4391 found the 720h default was the
	// dominant cost of a multi-repo boot, and 72h already covers any
	// plausible daemon downtime with room to spare. Widen this only if a
	// deployment is expected to stay down for multiple days between
	// restarts; StateStore-backed cursor persistence (see
	// ScanRecentlyMergedPRsAtStartup) further shrinks the *effective* window
	// on a routine restart, so this value is a ceiling, not what's actually
	// scanned on every boot.
	StartupMergedPRScanWindow time.Duration `yaml:"startup_merged_pr_scan_window"`

	// StageTimeout bounds each per-PR stage-handler call inside the active-PR
	// loop (GH-5541). One PR's handler blocking (a slow GitHub call, a wedged
	// release step) used to hold every other PR for the duration — 57 minutes
	// on 2026-09-30. On expiry the loop logs one WARN, bumps
	// autopilot_stage_timeouts_total{stage}, and moves on; the PR keeps its
	// stage and is retried next tick. Default 5m; zero or negative uses the
	// default.
	StageTimeout time.Duration `yaml:"stage_timeout"`

	// RateLimitFloorPct is the fraction of the GitHub primary rate limit
	// (X-RateLimit-Remaining / X-RateLimit-Limit) below which background
	// GitHub API consumers — merged-PR scans, orphan-PR sweeps, reconciler
	// evidence fetches — are paused until headroom recovers (GH-4391).
	// Issue pollers and active-PR CI watches are never gated by this floor.
	// Default 0.15 (ghbudget.DefaultFloorPct). Set to 0 to use the default;
	// there is no way to disable the floor entirely short of setting it
	// negative, which ghbudget.NewTracker also treats as "use the default".
	RateLimitFloorPct float64 `yaml:"rate_limit_floor_pct"`

	// ScanStaggerInterval is the average delay between per-repo startup
	// scans (GH-4391): with N configured repos, boot fires each repo's
	// ScanExistingPRs + ScanRecentlyMergedPRsAtStartup + stale-parent sweep
	// roughly ScanStaggerInterval apart (jittered) instead of bursting all N
	// back-to-back, which is what triggered GitHub secondary-rate-limit 503s
	// on an 11-repo boot. Default 3s. Set to 0 to use the default; there is
	// no way to disable staggering short of setting a very small value.
	ScanStaggerInterval time.Duration `yaml:"scan_stagger_interval"`

	// Name is a user-friendly label for this environment (e.g. "staging", "production").
	// When empty, defaults to the Environment value.
	Name string `yaml:"name"`

	// TestEvidence configures the post-CI test-evidence gate (GH-4329): escalate
	// to human approval when green CI ran zero/skipped tests on a PR that
	// touches production source. nil (the DefaultConfig default) means the gate
	// is off — enable per-project once canaried.
	TestEvidence *TestEvidenceConfig `yaml:"test_evidence"`

	// PostMergeReview configures the GH-5861 post-merge reviewer: after a Pilot
	// PR merges, a model pass reviews the merged diff against the issue and
	// posts a verdict on the PR. nil (the DefaultConfig default) disables it.
	PostMergeReview *PostMergeReviewConfig `yaml:"post_merge_review"`
}

// DefaultPostMergeReviewDailyCap is the post-merge review budget per UTC day
// when PostMergeReviewConfig.DailyCap is unset (GH-5861).
const DefaultPostMergeReviewDailyCap = 20

// PostMergeReviewConfig configures the post-merge reviewer (GH-5861). Autopilot
// merges on green CI; manual post-merge reviews on 2026-10-22 found 3
// REQUEST-CHANGES and 26 follow-ups across 10 merges, mostly PRs binding to
// wire fields their counterpart never sends while unit tests mocked the
// adapter. The review is an input to human review of tier-1 merges, never a
// substitute, and never re-opens or reverts the merged PR.
type PostMergeReviewConfig struct {
	// Enabled turns the reviewer on. Default off.
	Enabled bool `yaml:"enabled"`
	// Model is the model the review runs on. Empty uses the executor's
	// configured model.
	Model string `yaml:"model"`
	// DailyCap is the maximum number of reviews per UTC day. It is its own
	// counter: reviews never count against executor.daily_ticket_cap. Zero
	// uses DefaultPostMergeReviewDailyCap; negative is rejected by validation.
	DailyCap int `yaml:"daily_cap"`
	// Timeout bounds one review. Zero uses the reviewer default (5m).
	Timeout time.Duration `yaml:"timeout"`
	// MaxDiffChars is the reviewer's own diff budget in characters; it is
	// independent of executor.intent_judge.max_diff_chars. Zero uses
	// executor.DefaultPostMergeReviewMaxDiffChars (200000); negative is
	// rejected by validation.
	MaxDiffChars int `yaml:"max_diff_chars"`
	// Passes is the number of reviewer passes per review: 1 (default; 0 means
	// 1) or 2 — a hunk pass and an adjacent pass on one checkout, defects
	// united by location (GH-5977). Timeout is shared between the passes.
	Passes int `yaml:"passes"`
	// FileMinors files one batched follow-up issue for the [minor] defects of
	// an APPROVE-WITH-NOTES review that pass the filing filter (GH-6007).
	// Default off: minors stay in the PR comment only.
	FileMinors bool `yaml:"file_minors"`
	// MinorIssueDailyCap is the maximum number of minors issues per project
	// per UTC day. Zero uses 1; negative is rejected by validation.
	MinorIssueDailyCap int `yaml:"minor_issue_daily_cap"`
	// SampleRate reviews one merged PR in N, by PR number modulo N (GH-6232).
	// 0 or 1 reviews every PR; negative is rejected by validation. A PR whose
	// pre-PR review did not clear it is always reviewed.
	SampleRate int `yaml:"sample_rate"`
}

// PostMergeReviewEnabled reports whether the post-merge reviewer is on.
func (c *Config) PostMergeReviewEnabled() bool {
	return c != nil && c.PostMergeReview != nil && c.PostMergeReview.Enabled
}

// EffectiveDailyCap returns DailyCap, or DefaultPostMergeReviewDailyCap when unset.
func (p *PostMergeReviewConfig) EffectiveDailyCap() int {
	if p == nil || p.DailyCap <= 0 {
		return DefaultPostMergeReviewDailyCap
	}
	return p.DailyCap
}

// EffectiveSampleRate returns SampleRate, or 1 (review every PR) when unset.
func (p *PostMergeReviewConfig) EffectiveSampleRate() int {
	if p == nil || p.SampleRate <= 1 {
		return 1
	}
	return p.SampleRate
}

// DefaultPostMergeMinorIssueDailyCap is the minors-issue budget per project per
// UTC day when MinorIssueDailyCap is unset (GH-6007).
const DefaultPostMergeMinorIssueDailyCap = 1

// EffectiveMinorIssueDailyCap returns MinorIssueDailyCap, or
// DefaultPostMergeMinorIssueDailyCap when unset.
func (p *PostMergeReviewConfig) EffectiveMinorIssueDailyCap() int {
	if p == nil || p.MinorIssueDailyCap <= 0 {
		return DefaultPostMergeMinorIssueDailyCap
	}
	return p.MinorIssueDailyCap
}

// TestEvidenceConfig configures the test-evidence escalate-only gate at the
// handleCIPassed chokepoint (GH-4329), same defense-in-depth pattern as
// ScopeDriftReason/SizeFloorReason in scope_guard.go: it only forces human
// approval, it never merges silently and never relaxes an already-required
// approval.
//
// Born from qf-studio/pilot-console PR #13 (2026-07-15): autopilot auto-merged
// on green CI while the `test` job silently skipped an entire suite (gated on
// a DATABASE_URL the workflow never provided). "CI concluded success" and
// "code was tested" are not the same statement.
type TestEvidenceConfig struct {
	// Enabled controls whether the gate is active. Default off.
	Enabled bool `yaml:"enabled"`
	// MinTests is the minimum number of tests that must have run for CI's
	// signal to count as rigorous. Zero/unset falls back to 1.
	MinTests int `yaml:"min_tests"`
	// MaxSkipRatio is the skipped/(run+skipped) fraction above which the gate
	// escalates even though some tests ran. Zero/unset falls back to 0.5.
	MaxSkipRatio float64 `yaml:"max_skip_ratio"`
}

// PlatformBreakerConfig configures GH-4791's cross-PR platform-outage
// correlation breaker (TASK-458 part 1): while Enabled, a burst of
// infra-or-unknown-class CI failures (see FailureClass.IsInfra and
// FailureClassUnknown) across MinCorrelatedPRs distinct PRs within
// CorrelationWindow opens the breaker, suppressing every irreversible
// action in the CI-failure path (ClosePullRequest, fix-issue creation,
// escalateAndHold) until QuietPeriod elapses with no further infra/unknown-
// class failure. The affected PRs simply stay parked at their current stage
// and are re-examined on a later tick — polling, board sync, gauges, and
// running executions all continue untouched.
//
// nil (the DefaultConfig default) disables the breaker entirely:
// Controller.platformBreaker stays nil and PlatformBreaker.Observe's nil
// receiver makes every call a no-op, byte-identical to pre-GH-4791
// behavior. Static at boot, like every other autopilot.Config toggle
// (Config.Reload has zero callers) — a restart to change thresholds is
// acceptable and consistent.
//
// This is a separate, additive signal from the per-PR circuit breaker
// (MaxFailures/FailureResetTimeout above), which is deliberately scoped to
// one PR at a time and cannot see the correlation this exists to catch —
// see PlatformBreaker's doc comment in platform_breaker.go for the full
// incident writeup.
type PlatformBreakerConfig struct {
	// Enabled controls whether the breaker is active. Default off.
	Enabled bool `yaml:"enabled"`
	// MinCorrelatedPRs is the number of distinct PRs that must observe an
	// infra-or-unknown-class CI failure within CorrelationWindow before the
	// breaker opens. Zero/unset falls back to
	// DefaultPlatformBreakerMinCorrelatedPRs (3).
	MinCorrelatedPRs int `yaml:"min_correlated_prs"`
	// CorrelationWindow is how far back distinct-PR observations count
	// toward MinCorrelatedPRs. Zero/unset falls back to
	// DefaultPlatformBreakerCorrelationWindow (15m).
	CorrelationWindow time.Duration `yaml:"correlation_window"`
	// QuietPeriod is how long the breaker must observe no new
	// infra-or-unknown-class CI failure before it closes again — simple
	// time-based recovery only (part 2 adds a corroborating external status
	// probe). Zero/unset falls back to DefaultPlatformBreakerQuietPeriod (20m).
	QuietPeriod time.Duration `yaml:"quiet_period"`
	// ProbeInterval is how often, while the breaker is open, the periodic
	// monitor (GH-4792, TASK-458 part 2) re-checks githubstatus.com and
	// re-evaluates the time-based close condition. Also the trigger interval
	// for the advisory corroboration probe fired just before the breaker
	// opens. Zero/unset falls back to DefaultPlatformBreakerProbeInterval
	// (5m). The probe result never vetoes correlation and never gates
	// close — see ProbeGitHubStatus's doc comment. GH-5236: on the
	// CI-wait-timeout path specifically, a corroborating probe result CAN
	// accelerate open (fewer distinct PRs required), one direction only.
	ProbeInterval time.Duration `yaml:"probe_interval"`
	// PauseAdmission controls whether new executor dispatch is paused while
	// the breaker is open (GH-4792): stops burning executor spend on work
	// that cannot pass CI during a platform outage. Nil/unset defaults to
	// true (matching the *bool-inherits-true convention used elsewhere in
	// this package, e.g. ProjectApprovalOverride.RequireApproval); an
	// explicit `pause_admission: false` opts out while leaving the rest of
	// the breaker (suppression, merge-hold, re-drive) active.
	PauseAdmission *bool `yaml:"pause_admission,omitempty"`
}

// PauseAdmissionEnabled resolves cfg's PauseAdmission with its default-true
// semantics (nil/unset -> true). cfg may be nil (treated as disabled
// elsewhere; this helper is only meaningful when the breaker itself is
// enabled).
func (cfg *PlatformBreakerConfig) PauseAdmissionEnabled() bool {
	if cfg == nil || cfg.PauseAdmission == nil {
		return true
	}
	return *cfg.PauseAdmission
}

// ReviewFeedbackConfig holds configuration for handling PR review change requests.
type ReviewFeedbackConfig struct {
	// Enabled controls whether review feedback handling is active: the
	// automatic reaction to GitHub "changes requested" reviews
	// (OnReviewRequested and the polling check). It does not gate a "request
	// changes" decision from the approval console (GH-6926) — that is a direct
	// instruction of a person and starts its fix run even when Enabled is
	// false. MaxIterations applies to both.
	Enabled bool `yaml:"enabled"`
	// MaxIterations limits how many revision issues can be chained before giving up.
	// Prevents infinite review-fix cycles. Default: 3. Set to 0 to disable the limit.
	MaxIterations int `yaml:"max_iterations"`
}

// CIChecksConfig holds configuration for CI check monitoring.
type CIChecksConfig struct {
	// Mode: "auto" (discover from API) or "manual" (use Required list).
	Mode string `yaml:"mode"`

	// Exclude lists check names to ignore in auto mode (supports glob patterns).
	Exclude []string `yaml:"exclude"`

	// Required lists check names for manual mode. When non-empty, this
	// allowlist takes precedence over Mode: status/failure attribution scopes
	// to exactly these checks even in auto mode, so an always-on scheduled
	// workflow (e.g. a canary) landing a check run on the same SHA cannot
	// flip CI status or contaminate a fix-issue's failure logs (GH-4307).
	Required []string `yaml:"required"`

	// DiscoveryGracePeriod: how long to wait for checks to appear (default 60s).
	DiscoveryGracePeriod time.Duration `yaml:"discovery_grace_period"`

	// APIOutageBudget (GH-6056): how long a PR may sit held at waiting_ci
	// while CheckCI keeps erroring (five consecutive errors start the hold)
	// before it is failed. Default 30m; non-positive means the default.
	APIOutageBudget time.Duration `yaml:"api_outage_budget"`
}

// ProjectCIChecksOverride lets a per-project controller override the global
// CI-checks / required-checks allowlist (GH-4478). Nil fields inherit from
// the global Config.RequiredChecks / Config.CIChecks. Mirrors the
// ProjectReleaseConfig overlay pattern (GH-3930) — without an overlay, every
// project controller shared Config.Orchestrator.Autopilot's single global
// required_checks list (same object passed to every NewController call in
// cmd/pilot/main.go), so a repo whose check-run names differ from the
// default repo's allowlist polled waiting_ci forever: checkRequiredChecks
// only flips an entry when a live check run's name matches one of the
// allowlisted names, so a total name mismatch aggregates to CIPending
// indefinitely — never CISuccess, never CIFailure — even once every actual
// check run on the SHA is green. Confirmed live: qf-studio/pointer#108
// (checks "integration"/"go"/"web" all SUCCESS by 12:20:25Z) stayed
// waiting_ci/pending because the global required_checks: [test, lint] —
// tuned for the qf-studio/pilot repo's own CI job names — silently applied
// to the pointer controller too.
type ProjectCIChecksOverride struct {
	// RequiredChecks overrides the legacy Config.RequiredChecks allowlist for
	// this project. Nil (omitted) inherits the global list; an explicit
	// empty slice disables the legacy allowlist for this project so it falls
	// through to CIChecks/auto-discovery instead of the global manual list.
	RequiredChecks []string `yaml:"required_checks,omitempty"`

	// CIChecks overrides Config.CIChecks wholesale for this project when set.
	CIChecks *CIChecksConfig `yaml:"ci_checks,omitempty"`
}

// ProjectApprovalOverride lets a per-project controller override the
// resolved env/global RequireApproval gate and ApprovalSource channel
// (GH-4774). Mirrors the ProjectReleaseConfig/ProjectCIChecksOverride overlay
// pattern (GH-3930/GH-4478): without this, every controller shared the same
// require_approval/approval_source resolved from Config.Environments /
// Config.ApprovalSource, so a personal project could not route approval asks
// to Telegram while a work project routes to Slack, and every project was
// forced to the same gating strictness. Nil fields inherit the resolved
// env/global value — both fields are pointers (rather than the bool-zero-value
// / empty-string-inherits idiom ProjectReleaseConfig uses for some fields) so
// an explicit `require_approval: false` override can be distinguished from
// "not set" (a project intentionally disabling an env's require_approval:true
// must not be indistinguishable from silently inheriting it).
type ProjectApprovalOverride struct {
	// RequireApproval overrides the resolved env RequireApproval
	// (Config.ResolvedEnvOrDefault().RequireApproval) for this project. Nil
	// inherits.
	RequireApproval *bool `yaml:"require_approval,omitempty"`
	// ApprovalSource overrides the resolved EffectiveApprovalSource for this
	// project. Nil inherits.
	ApprovalSource *ApprovalSource `yaml:"approval_source,omitempty"`
	// Approvers overrides the stage's approver list (approval.<stage>.
	// approvers_by_channel / approvers) for this project's pre-merge asks
	// (GH-5753). Nil (or empty) inherits.
	Approvers []string `yaml:"approvers,omitempty"`
}

// defaultEnvironments returns built-in environment configs matching legacy behavior.
func defaultEnvironments() map[string]*EnvironmentConfig {
	return map[string]*EnvironmentConfig{
		"dev": {
			Branch:          "main",
			branchIsDefault: true,
			RequireApproval: false,
			CITimeout:       5 * time.Minute,
			SkipPostMergeCI: true,
			PostMerge:       &PostMergeConfig{Action: "none"},
		},
		"stage": {
			Branch:          "main",
			branchIsDefault: true,
			RequireApproval: false,
			CITimeout:       30 * time.Minute,
			SkipPostMergeCI: false,
			PostMerge:       &PostMergeConfig{Action: "none"},
		},
		"prod": {
			Branch:          "main",
			branchIsDefault: true,
			RequireApproval: true,
			ApprovalSource:  ApprovalSourceTelegram,
			ApprovalTimeout: 1 * time.Hour,
			CITimeout:       30 * time.Minute,
			SkipPostMergeCI: false,
			PostMerge:       &PostMergeConfig{Action: "tag"},
		},
	}
}

// ResolvedEnv returns the active environment config, and an error if the
// config is misconfigured in a way that must not be silently papered over.
// Resolution order:
//  1. activeEnvName — the runtime-selected environment (set via
//     SetActiveEnvironment, e.g. the --env CLI flag). Takes priority.
//  2. DefaultEnvironment — the config-declared default environment used when
//     no runtime --env override is active (GH-4545). If set, it must match a
//     key in the Environments map or one of the built-in dev/stage/prod
//     defaults (GH-4558: Validate() and SetActiveEnvironment() already treat
//     built-ins as valid; ResolvedEnv() must resolve everything Validate()
//     accepts). An unresolvable DefaultEnvironment (neither source) is a
//     config error, not a signal to silently fall through to the legacy
//     stage default. Before this, the field was read nowhere (AUDIT
//     2026-05-25 P2 finding) — setting or misspelling it had zero effect.
//  3. Legacy Environment field, matched against built-in dev/stage/prod
//     defaults (defaultEnvironments()), falling back to stage.
func (c *Config) ResolvedEnv() (*EnvironmentConfig, error) {
	// New-style: runtime-selected environment takes priority.
	if c.activeEnvName != "" {
		if c.activeEnvConfig != nil {
			return c.activeEnvConfig, nil
		}
		if c.Environments != nil {
			if env, ok := c.Environments[c.activeEnvName]; ok {
				return env, nil
			}
		}
	}

	// Config-declared default environment, when no runtime --env override is active.
	if c.DefaultEnvironment != "" {
		if c.Environments != nil {
			if env, ok := c.Environments[c.DefaultEnvironment]; ok {
				return env, nil
			}
		}
		// GH-4558: Validate() and SetActiveEnvironment() already accept the
		// built-in dev/stage/prod names even without an Environments map
		// entry; ResolvedEnv() must resolve them too, or a Validate()-clean
		// config silently runs stage semantics instead of the declared one.
		if env, ok := defaultEnvironments()[c.DefaultEnvironment]; ok {
			return env, nil
		}
		available := make([]string, 0, len(c.Environments))
		for name := range c.Environments {
			available = append(available, name)
		}
		sort.Strings(available)
		return nil, fmt.Errorf("default_environment %q does not match any key in environments config (available: %s)", c.DefaultEnvironment, strings.Join(available, ", "))
	}

	// Legacy: derive from the Environment field using built-in defaults.
	envName := string(c.Environment)
	if envName == "" {
		envName = "stage"
	}
	defaults := defaultEnvironments()
	if env, ok := defaults[envName]; ok {
		return env, nil
	}
	// Unknown legacy environment: treat as stage (safe default).
	return defaults["stage"], nil
}

// ResolvedEnvOrDefault calls ResolvedEnv and, on error (an unresolvable
// DefaultEnvironment), logs the error and falls back to the built-in stage
// default rather than propagating the error. Hot-path callers (CI timeout
// checks, approval gating, release resolution, etc.) that cannot
// meaningfully surface a config error mid-request should use this instead of
// ResolvedEnv directly.
func (c *Config) ResolvedEnvOrDefault() *EnvironmentConfig {
	env, err := c.ResolvedEnv()
	if err != nil {
		slog.Error("ResolvedEnv: falling back to stage default", "error", err)
		return defaultEnvironments()["stage"]
	}
	return env
}

// EffectiveApprovalSource returns the approval channel that actually governs
// requests submitted under the active environment: the active environment's
// ApprovalSource when set, otherwise the top-level Config.ApprovalSource
// (GH-4380). Before this existed, nothing read EnvironmentConfig.ApprovalSource
// at all — a per-env `approval_source: slack` override in the environments
// map silently had zero effect on which handler a request was routed to.
func (c *Config) EffectiveApprovalSource() ApprovalSource {
	if env := c.ResolvedEnvOrDefault(); env != nil && env.ApprovalSource != "" {
		return env.ApprovalSource
	}
	return c.ApprovalSource
}

// EnvironmentName returns the human-readable active environment name.
// Checks Name field first (user-friendly label), then activeEnvName (--env
// flag), then DefaultEnvironment (GH-4550: config-declared default, used
// when no --env override is active — mirrors ResolvedEnv's priority order
// so the name reported here always matches the environment config that
// ResolvedEnv actually resolves to), then falls back to the legacy
// Environment enum value, then "stage". An unresolvable DefaultEnvironment
// (matching neither an Environments key nor a built-in dev/stage/prod name,
// GH-4558) falls back to "stage" rather than the typo'd name, matching
// ResolvedEnvOrDefault's error-recovery behavior.
func (c *Config) EnvironmentName() string {
	if c.Name != "" {
		return c.Name
	}
	if c.activeEnvName != "" {
		return c.activeEnvName
	}
	if c.DefaultEnvironment != "" {
		if c.Environments != nil {
			if _, ok := c.Environments[c.DefaultEnvironment]; ok {
				return c.DefaultEnvironment
			}
		}
		// GH-4558: mirror ResolvedEnv's built-in fallback so the reported
		// name always names the config ResolvedEnv() actually returns.
		if _, ok := defaultEnvironments()[c.DefaultEnvironment]; ok {
			return c.DefaultEnvironment
		}
		return "stage"
	}
	if c.Environment != "" {
		return string(c.Environment)
	}
	return "stage"
}

// SetActiveEnvironment sets the runtime-resolved environment by name.
// Checks the Environments map first, then falls back to built-in defaults.
// Called during CLI flag processing.
func (c *Config) SetActiveEnvironment(name string) error {
	// New-style: check user-defined Environments map first.
	if c.Environments != nil {
		if env, ok := c.Environments[name]; ok {
			c.activeEnvName = name
			c.activeEnvConfig = env
			c.Environment = Environment(name) // keep legacy field in sync
			return nil
		}
	}

	// Fall back to built-in defaults.
	defaults := defaultEnvironments()
	if env, ok := defaults[name]; ok {
		c.activeEnvName = name
		c.activeEnvConfig = env
		c.Environment = Environment(name) // keep legacy field in sync
		return nil
	}

	return fmt.Errorf("unknown environment %q: must be one of dev, stage, prod or defined in environments config", name)
}

// Validate checks the autopilot Config for startup errors. Currently it
// verifies that DefaultEnvironment, when set, resolves to a real
// environment: either a key in the Environments map or one of the built-in
// dev/stage/prod defaults — the same set SetActiveEnvironment accepts.
// Before this, an unknown default_environment had no dedicated check at
// load time: nothing here rejected it, so a typo silently fell through to
// whatever ResolvedEnv()'s legacy/stage fallback produced instead of
// surfacing as a config error (GH-4546).
func (c *Config) Validate() error {
	if c.DefaultEnvironment == "" {
		return nil
	}

	valid := map[string]bool{"dev": true, "stage": true, "prod": true}
	for name := range c.Environments {
		valid[name] = true
	}
	if valid[c.DefaultEnvironment] {
		return nil
	}

	available := make([]string, 0, len(valid))
	for name := range valid {
		available = append(available, name)
	}
	sort.Strings(available)
	return fmt.Errorf("default_environment %q is not a known environment; available environments: %s", c.DefaultEnvironment, strings.Join(available, ", "))
}

// DefaultConfig returns sensible defaults for autopilot configuration.
func DefaultConfig() *Config {
	return &Config{
		Enabled:        false,
		Environment:    EnvStage,
		ApprovalSource: ApprovalSourceTelegram, // Default to Telegram for backward compatibility
		GitHubReview: &GitHubReviewConfig{
			PollInterval: 30 * time.Second,
		},
		AutoMerge:      true,
		MergeMethod:    "squash",
		CIWaitTimeout:  30 * time.Minute,
		DevCITimeout:   5 * time.Minute,
		CIPollInterval: 30 * time.Second,
		RequiredChecks: nil, // Deprecated, use CIChecks
		CIChecks: &CIChecksConfig{
			Mode:                 "auto",
			Exclude:              []string{},
			Required:             []string{},
			DiscoveryGracePeriod: 60 * time.Second,
			APIOutageBudget:      30 * time.Minute,
		},
		ReviewFeedback: &ReviewFeedbackConfig{
			Enabled:       true,
			MaxIterations: 3,
		},
		AutoCreateIssues:          true,
		IssueLabels:               []string{"pilot", "autopilot-fix"},
		NotifyOnFailure:           true,
		MaxFailures:               3,
		MaxCIFixIterations:        3,
		MaxCIFixPRSize:            200,
		SizeFloorThreshold:        DefaultSizeFloorThreshold,
		FailureResetTimeout:       30 * time.Minute,
		MaxMergesPerHour:          10,
		MaxMergeAttempts:          5,
		MaxRebaseAttempts:         3,
		MaxReleasingAttempts:      10,
		ApprovalTimeout:           1 * time.Hour,
		Release:                   nil, // Disabled by default
		MergedPRScanWindow:        30 * time.Minute,
		StartupMergedPRScanWindow: 72 * time.Hour, // GH-4391: down from the previous hardcoded 720h
		StaleBranchSweep:          false,          // GH-5770: opt-in
		StaleBranchMinAge:         24 * time.Hour,
		StageTimeout:              DefaultStageTimeout,
		RateLimitFloorPct:         ghbudget.DefaultFloorPct,
		ScanStaggerInterval:       3 * time.Second,
		Environments:              defaultEnvironments(),
	}
}

// DefaultStageTimeout is the per-PR stage-handler deadline when
// Config.StageTimeout is unset (GH-5541).
const DefaultStageTimeout = 5 * time.Minute

// EffectiveStageTimeout returns StageTimeout, or DefaultStageTimeout when unset.
func (c *Config) EffectiveStageTimeout() time.Duration {
	if c == nil || c.StageTimeout <= 0 {
		return DefaultStageTimeout
	}
	return c.StageTimeout
}

// EffectiveSizeFloorThreshold returns SizeFloorThreshold, or
// DefaultSizeFloorThreshold when it is 0 or below (or c is nil): no value
// turns the size floor gate off (GH-6980).
func (c *Config) EffectiveSizeFloorThreshold() int {
	if c == nil || c.SizeFloorThreshold <= 0 {
		return DefaultSizeFloorThreshold
	}
	return c.SizeFloorThreshold
}

// ReleaseConfig holds configuration for automatic release creation.
type ReleaseConfig struct {
	// Enabled controls whether auto-release is active.
	Enabled bool `yaml:"enabled"`
	// Trigger determines when to release: "on_merge" (release per merged PR,
	// the default), "manual" (never auto-release), "on_scope_close" (hold
	// members of an open epic or a shared "scope:" label until the scope
	// completes, then release once), or "on_schedule" (hold everything for a
	// cron release train — see Schedule). See internal/config Config.Validate
	// for the enum check (GH-3989).
	Trigger string `yaml:"trigger"`
	// VersionStrategy determines how to bump version: "conventional_commits" or "pr_labels".
	VersionStrategy string `yaml:"version_strategy"`
	// TagPrefix is prepended to version (default "v").
	TagPrefix string `yaml:"tag_prefix"`
	// GenerateChangelog enables changelog generation from commits.
	GenerateChangelog bool `yaml:"generate_changelog"`
	// NotifyOnRelease sends notification when release is created.
	NotifyOnRelease bool `yaml:"notify_on_release"`
	// RequireCI waits for post-merge CI before releasing.
	RequireCI bool `yaml:"require_ci"`
	// GenerateSummary enables LLM-generated release summary prepended to GoReleaser changelog.
	GenerateSummary bool `yaml:"generate_summary"`
	// Publish selects how releases are published: "workflow" (default — GoReleaser
	// via CI creates the GitHub Release), "api" (Pilot calls the GitHub Releases
	// API directly), or "tag_only" (push the tag, publish nothing). Empty
	// behaves like "workflow". See internal/config Config.Validate for the
	// enum check (GH-3930).
	Publish string `yaml:"publish,omitempty"`
	// VerifyRelease controls post-tag verification that a GitHub Release
	// actually appears (GH-3927). Nil defers to VerifyReleaseEnabled's
	// per-publish-mode default (true in "workflow" mode); explicit false
	// opts out regardless of mode.
	VerifyRelease *bool `yaml:"verify_release,omitempty"`
	// VerifyTimeout bounds how long post-tag verification polls for the
	// release to appear before firing a release_missing alert. Zero means
	// unset; DefaultReleaseConfig sets the 10m default (GH-3927).
	VerifyTimeout time.Duration `yaml:"verify_timeout,omitempty"`
	// TagHumanMerges opts ScanRecentlyMergedPRs into considering merged PRs
	// whose head branch is NOT pilot/* for release tagging. Default false —
	// zero behavior change for existing configs. Conventional-commit hygiene
	// (via DetectBumpType on the squash-merge PR title) still decides
	// whether a release is actually cut, so enabling this is safe even for
	// repos with mixed commit-message discipline (GH-3928).
	TagHumanMerges bool `yaml:"tag_human_merges,omitempty"`
	// ScopeLabelPrefix is the label prefix identifying a release scope for
	// Trigger "on_scope_close" (e.g. a "scope:checkout" label groups PRs that
	// must all land before releasing). Empty defaults to "scope:", matching
	// the label-propagation prefix in internal/executor/epic.go (GH-3989).
	ScopeLabelPrefix string `yaml:"scope_label_prefix,omitempty"`
	// ScopeLookback bounds how far back to look for scope membership signals
	// (e.g. sibling sub-issues) when Trigger is "on_scope_close". Zero
	// defaults to 24h. Not yet consumed by hold detection in this issue —
	// reserved for the scope-completion reconciler (GH-3989 Issue B).
	ScopeLookback time.Duration `yaml:"scope_lookback,omitempty"`
	// Schedule is a robfig/cron/v3 standard cron expression (5 fields:
	// minute hour dom month dow) used when Trigger is "on_schedule" to cut a
	// release train. Required when Trigger is "on_schedule"; see
	// internal/config Config.Validate for the parse check (GH-3989).
	Schedule string `yaml:"schedule,omitempty"`
	// ScheduleTimezone is the IANA timezone the Schedule cron expression is
	// evaluated in. Empty defaults to the daemon's local timezone.
	ScheduleTimezone string `yaml:"schedule_timezone,omitempty"`
	// ScopeStaleAfter bounds how long a release scope (epic or label) may sit
	// with at least one shipped member and at least one untouched open member
	// before reconcileLabelScopes fires a scope_stale alert. Zero defaults to
	// 168h (one week) via effectiveScopeStaleAfter (GH-3991).
	ScopeStaleAfter time.Duration `yaml:"scope_stale_after,omitempty"`
}

// ScopeReleaseEnabled reports whether this release config is active and
// configured to hold scope members for a single release-on-scope-close
// (Trigger "on_scope_close"). A nil receiver returns false.
func (r *ReleaseConfig) ScopeReleaseEnabled() bool {
	return r != nil && r.Enabled && r.Trigger == "on_scope_close"
}

// ScheduleReleaseEnabled reports whether this release config is active and
// configured to hold all merges for a cron release train (Trigger
// "on_schedule"). A nil receiver returns false.
func (r *ReleaseConfig) ScheduleReleaseEnabled() bool {
	return r != nil && r.Enabled && r.Trigger == "on_schedule"
}

// effectiveScopeLabelPrefix returns ScopeLabelPrefix, defaulting empty to
// "scope:".
func (r *ReleaseConfig) effectiveScopeLabelPrefix() string {
	if r.ScopeLabelPrefix == "" {
		return "scope:"
	}
	return r.ScopeLabelPrefix
}

// effectiveScopeStaleAfter returns ScopeStaleAfter, defaulting zero (or
// negative) to 168h (one week) — see the field doc (GH-3991).
func (r *ReleaseConfig) effectiveScopeStaleAfter() time.Duration {
	if r.ScopeStaleAfter <= 0 {
		return 168 * time.Hour
	}
	return r.ScopeStaleAfter
}

// Publish mode values for ReleaseConfig.Publish / ProjectReleaseConfig.Publish (GH-3926).
const (
	// ReleasePublishWorkflow leaves publishing to the repo's own tag-triggered
	// CI (e.g. GoReleaser). This is the default when Publish is empty.
	ReleasePublishWorkflow = "workflow"
	// ReleasePublishAPI has Pilot publish the GitHub Release itself via the
	// REST API immediately after tagging.
	ReleasePublishAPI = "api"
	// ReleasePublishTagOnly pushes the tag and publishes nothing.
	ReleasePublishTagOnly = "tag_only"
)

// PublishMode returns the normalized publish mode, defaulting empty to
// ReleasePublishWorkflow so callers never need to special-case "". A nil
// receiver also returns the default. See internal/config Config.Validate for
// the enum check (GH-3930).
func (r *ReleaseConfig) PublishMode() string {
	if r == nil || r.Publish == "" {
		return ReleasePublishWorkflow
	}
	return r.Publish
}

// VerifyReleaseEnabled resolves whether post-tag release verification
// (GH-3927) should run. An explicit VerifyRelease always wins; an unset
// (nil) value defaults to true only in "workflow" publish mode, since that
// is the mode where the chain can break silently after the tag (a broken
// or missing release workflow). A nil receiver returns false.
func (r *ReleaseConfig) VerifyReleaseEnabled() bool {
	if r == nil {
		return false
	}
	if r.VerifyRelease != nil {
		return *r.VerifyRelease
	}
	return r.PublishMode() == ReleasePublishWorkflow
}

// ProjectReleaseConfig overlays release settings for a single project on top
// of the global and per-environment ReleaseConfig blocks. Unset fields
// inherit the base value — e.g. a project may override Publish while leaving
// Enabled nil to inherit the global setting. VersionStrategy and RequireCI
// stay env/global-only (a project overriding how versions bump, or whether
// releases wait on CI, would make version hygiene inconsistent across repos
// sharing one autopilot config). Trigger, ScopeLabelPrefix, Schedule, and
// ScheduleTimezone ARE overlayable — as of GH-3989 release *cadence* is
// per-repo by design, since different repos in one autopilot config
// legitimately want different release trains (e.g. a fast-moving repo on
// on_merge next to a scope-gated one on on_scope_close). This reverses the
// prior exclusion of Trigger from this struct (GH-3930/GH-3931).
// See internal/config ProjectConfig.Release (GH-3930).
type ProjectReleaseConfig struct {
	// Enabled overrides ReleaseConfig.Enabled for this project. Nil inherits.
	Enabled *bool `yaml:"enabled,omitempty"`
	// Trigger overrides ReleaseConfig.Trigger for this project. Empty inherits.
	Trigger string `yaml:"trigger,omitempty"`
	// Publish overrides ReleaseConfig.Publish for this project. Empty inherits.
	Publish string `yaml:"publish,omitempty"`
	// TagPrefix overrides ReleaseConfig.TagPrefix for this project. Empty inherits.
	TagPrefix string `yaml:"tag_prefix,omitempty"`
	// GenerateChangelog overrides ReleaseConfig.GenerateChangelog for this project. Nil inherits.
	GenerateChangelog *bool `yaml:"generate_changelog,omitempty"`
	// NotifyOnRelease overrides ReleaseConfig.NotifyOnRelease for this project. Nil inherits.
	NotifyOnRelease *bool `yaml:"notify_on_release,omitempty"`
	// VerifyRelease overrides ReleaseConfig.VerifyRelease for this project. Nil inherits.
	VerifyRelease *bool `yaml:"verify_release,omitempty"`
	// VerifyTimeout overrides ReleaseConfig.VerifyTimeout for this project. Zero inherits.
	VerifyTimeout time.Duration `yaml:"verify_timeout,omitempty"`
	// TagHumanMerges overrides ReleaseConfig.TagHumanMerges for this project. Nil inherits.
	TagHumanMerges *bool `yaml:"tag_human_merges,omitempty"`
	// ScopeLabelPrefix overrides ReleaseConfig.ScopeLabelPrefix for this project. Empty inherits.
	ScopeLabelPrefix string `yaml:"scope_label_prefix,omitempty"`
	// Schedule overrides ReleaseConfig.Schedule for this project. Empty inherits.
	Schedule string `yaml:"schedule,omitempty"`
	// ScheduleTimezone overrides ReleaseConfig.ScheduleTimezone for this project. Empty inherits.
	ScheduleTimezone string `yaml:"schedule_timezone,omitempty"`
}

// Apply overlays this project-level config on top of base (the resolved
// global/environment ReleaseConfig), returning a new *ReleaseConfig with only
// the fields this overlay explicitly sets overridden. Trigger, VersionStrategy,
// and RequireCI always come from base — see the ProjectReleaseConfig doc.
//
// A nil receiver returns base unchanged (no overlay configured). When base is
// nil (no release configured at the env/global level), Apply returns nil
// unless the overlay itself turns releasing on (Enabled != nil && *Enabled),
// in which case it starts from DefaultReleaseConfig() — a project block
// consisting only of `release: { enabled: true, publish: api }` must work
// without a global release block. GH-3926/GH-3930.
func (p *ProjectReleaseConfig) Apply(base *ReleaseConfig) *ReleaseConfig {
	if p == nil {
		return base
	}

	var result ReleaseConfig
	switch {
	case base != nil:
		result = *base
	case p.Enabled != nil && *p.Enabled:
		result = *DefaultReleaseConfig()
	default:
		return nil
	}

	if p.Enabled != nil {
		result.Enabled = *p.Enabled
	}
	if p.Trigger != "" {
		result.Trigger = p.Trigger
	}
	if p.Publish != "" {
		result.Publish = p.Publish
	}
	if p.TagPrefix != "" {
		result.TagPrefix = p.TagPrefix
	}
	if p.GenerateChangelog != nil {
		result.GenerateChangelog = *p.GenerateChangelog
	}
	if p.NotifyOnRelease != nil {
		result.NotifyOnRelease = *p.NotifyOnRelease
	}
	if p.VerifyRelease != nil {
		result.VerifyRelease = p.VerifyRelease
	}
	if p.VerifyTimeout != 0 {
		result.VerifyTimeout = p.VerifyTimeout
	}
	if p.TagHumanMerges != nil {
		result.TagHumanMerges = *p.TagHumanMerges
	}
	if p.ScopeLabelPrefix != "" {
		result.ScopeLabelPrefix = p.ScopeLabelPrefix
	}
	if p.Schedule != "" {
		result.Schedule = p.Schedule
	}
	if p.ScheduleTimezone != "" {
		result.ScheduleTimezone = p.ScheduleTimezone
	}
	return &result
}

// DefaultReleaseConfig returns sensible defaults for release configuration.
func DefaultReleaseConfig() *ReleaseConfig {
	return &ReleaseConfig{
		Enabled:           false,
		Trigger:           "on_merge",
		VersionStrategy:   "conventional_commits",
		TagPrefix:         "v",
		GenerateChangelog: true,
		NotifyOnRelease:   true,
		RequireCI:         true,
		GenerateSummary:   true,
		VerifyTimeout:     10 * time.Minute,
		ScopeLabelPrefix:  "scope:",
		ScopeLookback:     24 * time.Hour,
		ScopeStaleAfter:   168 * time.Hour,
	}
}

// PRStage represents stages in the PR lifecycle.
type PRStage string

const (
	// StagePRCreated indicates a PR has been created and is ready for processing.
	StagePRCreated PRStage = "pr_created"
	// StageWaitingCI indicates the PR is waiting for CI checks to complete.
	StageWaitingCI PRStage = "waiting_ci"
	// StageCIPassed indicates all CI checks have passed.
	StageCIPassed PRStage = "ci_passed"
	// StageCIFailed indicates one or more CI checks have failed.
	StageCIFailed PRStage = "ci_failed"
	// StageAwaitApproval indicates the PR is waiting for human approval.
	StageAwaitApproval PRStage = "awaiting_approval"
	// StageMerging indicates the PR is being merged.
	StageMerging PRStage = "merging"
	// StageMerged indicates the PR has been successfully merged.
	StageMerged PRStage = "merged"
	// StagePostMergeCI indicates post-merge CI is running on main branch.
	StagePostMergeCI PRStage = "post_merge_ci"
	// StageReleasing indicates the PR is triggering an automatic release.
	StageReleasing PRStage = "releasing"
	// StageReviewRequested indicates a human reviewer requested changes on the PR.
	StageReviewRequested PRStage = "review_requested"
	// StageFailed indicates the PR pipeline has failed and requires intervention.
	StageFailed PRStage = "failed"
)

// AllPRStages returns every defined PRStage value. Used by the Prometheus exporter
// to emit zero-values for stages absent from the current snapshot, preventing
// Prometheus's 5-min lookback from holding stale non-zero values.
func AllPRStages() []PRStage {
	return []PRStage{
		StagePRCreated,
		StageWaitingCI,
		StageCIPassed,
		StageCIFailed,
		StageAwaitApproval,
		StageMerging,
		StageMerged,
		StagePostMergeCI,
		StageReleasing,
		StageReviewRequested,
		StageFailed,
	}
}

// CIStatus represents the current CI check state.
type CIStatus string

const (
	// CIPending indicates CI checks have not started yet.
	CIPending CIStatus = "pending"
	// CIRunning indicates CI checks are currently executing.
	CIRunning CIStatus = "running"
	// CISuccess indicates all CI checks have passed.
	CISuccess CIStatus = "success"
	// CIFailure indicates one or more CI checks have failed.
	CIFailure CIStatus = "failure"
	// CIConfigMismatch indicates a required-checks allowlist names a check
	// that has never posted on the SHA even though every other discovered
	// check-run on it has already reached a terminal state (GH-4646). Unlike
	// CIPending, this state can never resolve on its own — the named check
	// will never appear — so callers must treat it as terminal (fail loudly)
	// rather than keep polling.
	CIConfigMismatch CIStatus = "config_mismatch"
)

// BumpType represents semantic version bump types.
type BumpType string

const (
	// BumpNone indicates no version bump is needed.
	BumpNone BumpType = "none"
	// BumpPatch indicates a patch version bump (bug fixes).
	BumpPatch BumpType = "patch"
	// BumpMinor indicates a minor version bump (new features).
	BumpMinor BumpType = "minor"
	// BumpMajor indicates a major version bump (breaking changes).
	BumpMajor BumpType = "major"
)

// ShortSHA returns a short version of a SHA, safely handling short strings.
func ShortSHA(sha string) string {
	if len(sha) <= 7 {
		return sha
	}
	return sha[:7]
}

// PRState tracks the lifecycle state of a pull request through the autopilot pipeline.
//
// Concurrency: a live *PRState stored in Controller.activePRs is shared across the
// main processing loop and webhook goroutines. The embedded mu guards every field
// below. Holders of the live pointer MUST take mu before reading/writing fields
// (see TASK-324). The no-deadlock invariant is: always acquire PRState.mu BEFORE
// Controller.mu, never the reverse.
//
// Because PRState now contains a sync.Mutex, a populated value must never be
// copied (go vet copylocks). Use snapshot() to hand a detached, lock-free copy to
// read-only consumers. state_store.go constructs a fresh zero-value `var pr PRState`
// before populating it, which is fine.
type PRState struct {
	// mu guards all fields below for the live pointer held in Controller.activePRs.
	mu sync.Mutex
	// PRNumber is the GitHub PR number.
	PRNumber int
	// PRURL is the full URL to the PR.
	PRURL string
	// IssueNumber is the linked issue number (if any).
	IssueNumber int
	// BranchName is the head branch of the PR (e.g. "pilot/GH-123").
	BranchName string
	// HeadSHA is the commit SHA at the head of the PR.
	HeadSHA string
	// Stage is the current stage in the PR lifecycle.
	Stage PRStage
	// CIStatus is the current CI check status.
	CIStatus CIStatus
	// LastChecked is when the PR status was last polled.
	LastChecked time.Time
	// CIWaitStartedAt is when CI monitoring started (for timeout tracking).
	CIWaitStartedAt time.Time
	// MergeAttempts counts how many times merge has been attempted.
	MergeAttempts int
	// RebaseAttempts counts how many times auto-rebase (UpdatePullRequestBranch)
	// has succeeded for this PR. A successful rebase returns the PR to
	// StageWaitingCI without consuming MergeAttempts, so without this counter
	// a PR can cycle conflict -> rebase-success -> CI -> conflict indefinitely.
	// Reset to 0 on merge success, and while the PR waits for a review with no
	// conflict (GH-7328). Persisted so the cap survives restarts.
	RebaseAttempts int
	// ReviewWait is true after GitHub refused the merge because the PR needs a
	// review (GH-7328). handleMerging then holds the merge with no attempt until
	// the review is there. In-memory only, like the two fields below: after a
	// restart one refused merge sets it again.
	ReviewWait bool
	// ReviewWaitTriedAt is when the merge was last tried in the review wait; see
	// reviewWaitRetryInterval.
	ReviewWaitTriedAt time.Time
	// ReviewWaitCommented is true once the review-wait comment is known to be on
	// the PR.
	ReviewWaitCommented bool
	// Error holds the last error message if Stage is StageFailed.
	Error string
	// CreatedAt is when the PR entered the autopilot pipeline.
	CreatedAt time.Time
	// ReleaseVersion is the version that was released (if any).
	ReleaseVersion string
	// ReleaseBumpType is the detected bump type from commits.
	ReleaseBumpType BumpType
	// DiscoveredChecks holds check names found in auto mode.
	DiscoveredChecks []string
	// ConsecutiveAPIFailures counts consecutive CI check API failures.
	ConsecutiveAPIFailures int
	// NotFoundCount tracks consecutive 404s fetching this PR from c.owner/c.repo
	// in processAllPRs. In-memory only (not persisted): a foreign or stale row
	// should evict quickly regardless of restart cadence, and a restart resets
	// the counter anyway, giving a freshly-restored row a few more tries before
	// eviction (GH-3903 404-eviction guard).
	NotFoundCount int
	// ClosedReadCount tracks consecutive "closed" reads observed by
	// checkExternalMergeOrClose since the PR was last read as open.
	// In-memory only — reset to 0 the moment a poll sees the PR open again
	// (flapping protection), and naturally reset by a daemon restart.
	// Required to reach externalCloseConfirmThreshold before a "closed"
	// read inside externalCloseGraceWindow of CreatedAt is believed
	// (GH-4570: a PR read closed exactly once, 29s after it was
	// created/adopted, was destructively acted on — branch delete attempt,
	// issue relabel — while every other read that same minute showed it
	// still open).
	ClosedReadCount int
	// ReviewFilterEmptyPasses tracks consecutive handleReviewRequested calls
	// (GH-5337) that found no triggering reviewer feedback after
	// isTrustedReviewer/cutoff filtering — whether because nothing was
	// fetched at all or because everything fetched was filtered out (bot,
	// self-review, or predates the cutoff). Reset to 0 the moment a pass
	// finds triggering feedback. In-memory only: once it reaches
	// reviewFilterEmptyEscalateThreshold, handleReviewRequested escalates via
	// escalateAndHold instead of silently returning nil and leaving the PR
	// stuck in StageReviewRequested forever.
	ReviewFilterEmptyPasses int
	// PersistFailureCount tracks consecutive SavePRState errors for this PR
	// (e.g. a schema/ON CONFLICT mismatch on an adopted or otherwise
	// irregular row). Reset to 0 on a successful persist. In-memory only:
	// once it reaches persistFailureEvictThreshold, persistPRState evicts the
	// PR from tracking rather than spinning on the same error forever
	// (GH-4053).
	PersistFailureCount int
	// EnvironmentName is the user-friendly environment label (e.g. "staging").
	EnvironmentName string
	// PRTitle is the title of the pull request.
	PRTitle string
	// TargetBranch is the base branch the PR merges into (e.g. "main").
	TargetBranch string
	// IssueNodeID is the GraphQL global node ID of the linked issue, used for board sync.
	IssueNodeID string
	// MergeNotificationPosted is true once the merge-completion comment has been
	// posted to the linked issue. Prevents duplicate comments on state-machine
	// re-entry for an already-merged PR (GH-2345).
	MergeNotificationPosted bool
	// ApprovalRequestID holds the ID of the submitted async approval request (set on first tick in StageAwaitApproval).
	ApprovalRequestID string
	// ApprovalDecision holds the recorded async approval decision ("approved",
	// "rejected", "timeout", or "changes_requested" — a console "request
	// changes" that starts a fix run on the same branch, GH-6926).
	ApprovalDecision string
	// ApprovalDecisionBy records who/what produced ApprovalDecision — TASK-459
	// Phase 4 task 4b. For the real webhook/channel-tap path this is the "by"
	// value SetApprovalDecision was called with (an HTTP caller identity, a
	// Telegram/Slack username, or "system" for approval.Manager's own
	// in-process timeout). For the controller's separate wall-clock-expiry
	// "post-restart guard" (handleAwaitApproval Path 3, which synthesizes a
	// decision in memory without ever calling SetApprovalDecision — the
	// gap this field closes) it is set to
	// approvalDecisionSourceWallClockExpiryDefault. Not itself the durable
	// audit record (memoryStore's executions.approval_decision_by is,
	// wherever a memory store is wired); this is in-memory evidence for the
	// gate (applyApprovalDecision) and its logs to consume so a decision is
	// never applied with zero visibility into who/what made it.
	ApprovalDecisionBy string
	// ApprovalDecisionReason is the free-text reason given with a reject
	// (GH-6305), or the instruction given with a "changes_requested" decision
	// (GH-6926), or the reason given with an approve over the HTTP decision
	// routes (GH-7078: a record of why, read by no gate). Empty for a
	// timeout and for a channel that carries no reason. Persisted with ApprovalDecisionBy so the PR comment
	// written when the decision is applied survives a restart.
	ApprovalDecisionReason string
	// ApprovalRejectNotified is set once the reject/expiry PR comment has been
	// posted (GH-6305), so a tick that re-enters applyApprovalDecision never
	// reposts it. Persisted.
	ApprovalRejectNotified bool
	// ApprovalRequestedAt is when the async approval request was first submitted.
	ApprovalRequestedAt time.Time
	// ApprovalTimeout is the timeout approval.Manager armed for this request
	// (GH-6316), so the expiry comment quotes the duration that really
	// expired. In memory only: zero after a restart, where the comment falls
	// back to the pre-merge stage timeout.
	ApprovalTimeout time.Duration
	// PostMergeSHA is the main branch SHA captured on first entry to StagePostMergeCI.
	// Persisted so a daemon restart resumes monitoring the same commit.
	PostMergeSHA string
	// PostMergeCIStartedAt is when StagePostMergeCI monitoring began (for timeout tracking).
	PostMergeCIStartedAt time.Time
	// ReleasingAttempts counts how many times handleReleasing has been called for this PR.
	// Used to cap retries before escalating to StageFailed.
	ReleasingAttempts int
	// ReleasingFirstAt is when StageReleasing was first attempted. Set on the first call.
	ReleasingFirstAt time.Time
	// EscalationReason records why the PR entered StageAwaitApproval (size-floor
	// gate, scope-drift gate, or env require_approval) so misconfig reporting
	// names the actual trigger (GH-3569). Persisted (GH-4598): a restart-time
	// reload of an already-parked PR must see the actual gate reason rather
	// than degrading to the generic env-based fallback wording.
	EscalationReason string
	// LiveSmokeHoldAnnounced is set once the live-smoke hold comment has been
	// posted for this PR (GH-5602). In-memory only: it survives
	// rescindApprovalOnCIRegression clearing EscalationReason; across restarts
	// the persisted EscalationReason prefix (isLiveSmokeHold) covers dedupe.
	LiveSmokeHoldAnnounced bool
	// Parked is true once submitAsyncApprovalRequest has determined a gate
	// demands approval but no approval channel is wired (approvalMgr is nil,
	// or approval.pre_merge.enabled=false) — GH-4596. Before this field
	// existed, that condition transitioned the PR straight to StageFailed,
	// which is wrong: nothing about the PR itself failed, the approval
	// plumbing is simply unconfigured, and a human fixing the config later
	// (or merging manually) had no live PR left for auto-merge/board
	// write-back to pick back up. The PR now stays in StageAwaitApproval
	// ("parked") with EscalationReason recording the gate that fired;
	// Parked itself just dedupes the one-time misconfig log line/PR comment
	// across repeated ticks. Persisted (GH-4598): without this, every daemon
	// restart (or poller re-registration) rehydrated a parked PR with
	// Parked=false, so the very first post-restart tick treated the still-true
	// misconfig as brand new — re-logging the WARN and re-invoking
	// postMisconfigComment (a wasted GitHub round-trip; the comment itself was
	// already idempotent via its marker check) — instead of staying quiet.
	Parked bool
	// TerminalLabel overrides the default pilot-retry-ready label that
	// notifyExternalClose applies once it observes this PR closed on GitHub.
	// Set by a close path that already determined the issue must NOT be
	// auto-retried under its own number — either because the failure is
	// terminal (iteration/size-guard cap reached, a confirmed CI-wait
	// timeout, or 5 consecutive CI-check API failures — GH-4851/GH-4855) or
	// because a dependent follow-up issue was already created to continue
	// the work, and re-queuing the original would cause a duplicate
	// dispatch. Empty means "use the default retry-ready flow" (GH-3806).
	//
	// In-memory only; lost on restart. This is NOT restart-safe for every
	// terminal path: GH-4841 gave the fix-issue/review-feedback close paths
	// a durable fallback (StateStore.HasSpawnedFixForPR, consulted by
	// notifyExternalClose below) because CreateFailureIssue/CreateReviewIssue
	// always record a durable claim before closing anything. The CI-timeout
	// and consecutive-API-failure paths above set TerminalLabel WITHOUT ever
	// closing the PR or spawning a fix issue — the PR is left open,
	// unclosed, for a human (or a later external event) to close, sometimes
	// days and several restarts later — so they have no durable claim to
	// fall back on.
	//
	// GH-4855: RestoreState deliberately skips rehydrating StageFailed rows
	// into c.activePRs on restart (they're terminal), so a PR carrying this
	// in-memory-only label is untracked immediately after a restart. It is
	// usually "healed" by the ~60s orphan-PR reconciler sweep, which
	// rediscovers the still-open PR and re-adopts it via OnPRCreated — but
	// OnPRCreated always starts a brand-new PRState (TerminalLabel empty)
	// rather than reading back any prior terminal state, and the very act of
	// re-adopting immediately persists that fresh empty state, overwriting
	// whatever was last saved for this PR number. A close landing after that
	// re-adoption (the PR is tracked again, so checkExternalMergeOrClose can
	// see it) reaches notifyExternalClose with an empty TerminalLabel and no
	// spawned-fix claim, and defaults to pilot-retry-ready — silently
	// re-dispatching work whose fate was already decided. This is an
	// accepted residual (restart-gated, minutes-wide) rather than a fix
	// attempted here — closing it durably would mean teaching OnPRCreated's
	// adoption path to look up and carry forward a prior terminal state
	// before re-persisting, which changes re-adoption semantics broadly
	// enough to warrant its own task. See
	// TestGH4855_ReAdoptionWindow_LosesTerminalLabel_AcceptedResidual for a
	// regression test documenting the exact window.
	TerminalLabel string
	// ScopeKey marks this PRState as a scope-release CARRIER — registered by
	// startPendingScopeReleases on behalf of a completed epic ("epic:<N>") or
	// label scope ("label:<name>") once release Trigger "on_scope_close" has
	// held all its members. Empty means "not a scope carrier" (the common
	// case). Persisted, so a restart can recognize the carrier row via
	// LoadAllPRStates without re-querying the scope table (GH-3990).
	ScopeKey string
	// ScopeTitle is the human-readable scope title (epic issue title or scope
	// label name), used in carrier logging/notifications. In-memory only —
	// hydrateScopeMembers restores it from the autopilot_scope_release table
	// when empty after a restart (GH-3990).
	ScopeTitle string
	// ScopeMemberPRs lists the merged member PR numbers this scope carrier
	// releases on behalf of; their union of commits determines the carrier's
	// release content. In-memory only — restored the same way as ScopeTitle
	// (GH-3990).
	ScopeMemberPRs []int
	// ConflictRecorded is true once handleMergeConflict has incremented
	// pilot_prs_conflicting_total for this PR. handleMergeConflict can be
	// re-entered many times for the same PR (each poll tick while the
	// conflict persists, plus the pre-CI and post-CI call sites), so this
	// guards against inflating the counter beyond one increment per
	// PR-conflict event (TASK-391). In-memory only: a restart re-detects
	// the conflict via isMergeConflict and may re-record once, which is an
	// acceptable trade-off for a low-cardinality observability counter.
	ConflictRecorded bool
	// MergeFollowupPosted is true once approval.Manager.NotifyMerged has been
	// called for this PR's merge, so a state-machine re-entry (e.g. after a
	// crash between the merge succeeding and the stage transition persisting)
	// cannot post a duplicate "🔀 Merged" follow-up to the approver's chat.
	// Mirrors the MergeNotificationPosted guard above for the same race
	// (GH-4164).
	MergeFollowupPosted bool
	// JiraDoneNotified is true once notifyJiraDone (GH-4987) has attempted the
	// Jira merge-side done leg (completion comment + done-category transition)
	// for this PR. GH-4999: notifyJiraDone is now called from two sites —
	// handleMerging (autopilot's own merge) and checkExternalMergeOrClose's
	// merged branch (a human/externally merged pilot/JIRA-* PR) — and the
	// latter has no persistPRState call between detecting the merge and its
	// terminal removePR, so a crash in that window left nothing durable to
	// stop a post-restart re-entry from re-firing the Jira comment. Set (and
	// persisted immediately by notifyJiraDone itself) after the first attempt
	// regardless of NotifyTaskCompleted's outcome — mirrors MergeFollowupPosted's
	// unconditional set-after-attempt semantics, since this leg is WARN-only
	// and must never retry indefinitely against a permanently failing Jira
	// call. Persisted.
	JiraDoneNotified bool
	// LinearDoneNotified is true once notifyLinearDone (GH-5701) has attempted
	// the Linear merge-side done leg (move to the completed-type state) for
	// this PR. Same attempt-once, persisted-immediately semantics as
	// JiraDoneNotified (GH-4999). Persisted.
	LinearDoneNotified bool
	// PlaneProjectID is the Plane project UUID of the work item this PR
	// implements (GH-6739). Set by SetPlaneLink when the Plane poller
	// registers the PR: a Plane branch name holds only the sequence number,
	// so the merge step cannot recover the work item from the branch as the
	// Linear and Jira legs do. Empty for PRs of other adapters. Persisted.
	PlaneProjectID string
	// PlaneWorkItemID is the Plane work item UUID this PR implements
	// (GH-6739). Set together with PlaneProjectID. Persisted.
	PlaneWorkItemID string
	// PlaneDoneNotified is true once the Plane merge-side done leg has
	// attempted to move the work item to the completed state for this PR.
	// Same attempt-once, persisted-immediately semantics as
	// LinearDoneNotified. Stored ahead of the merge leg (GH-6739); read and
	// set by notifyPlaneDone (GH-6751). Persisted.
	PlaneDoneNotified bool
	// PostMergeReviewPosted is true once the GH-5861 post-merge reviewer has
	// been started for this PR. Set (and persisted) before the review goroutine
	// launches, so a re-entry into handleMerged or a daemon restart cannot run
	// a second review for the same PR; the review is attempt-once like the
	// Jira/Linear done legs. Persisted.
	PostMergeReviewPosted bool
	// InfraRerunCount tracks how many times handleCIFailed has auto-retried
	// this PR's failed jobs after classifying the failure as a CI
	// infrastructure outage rather than a code failure (GH-4533). Scoped to
	// InfraRerunSHA: a new HeadSHA resets the effective budget to 0 even
	// though this field is not zeroed until the next successful retry, so a
	// daemon restart cannot silently grant a fresh budget on the same SHA.
	// Persisted.
	InfraRerunCount int
	// InfraRerunSHA is the HeadSHA the InfraRerunCount budget above applies
	// to. When it no longer matches the PR's current HeadSHA, the effective
	// retry budget is treated as 0 (GH-4533). Persisted.
	InfraRerunSHA string
	// RebaseHoldActive is true while this PR is parked at StageFailed
	// specifically via escalateAndHold's "needs-manual-rebase" label (GH-4610).
	// escalateAndHold sets StageFailed for many unrelated reasons (CI-fix size
	// guard, rebase-oscillation cap, etc.); this flag narrows the re-adoption
	// scan in reAdoptHeldRebasePR to the one hold an operator's branch push
	// can actually resolve. Cleared once re-adoption fires (or a fresh
	// escalateAndHold call supersedes it with a different label set).
	// Persisted so the flag survives a daemon restart while the PR sits held.
	RebaseHoldActive bool
	// ReadoptCount tracks how many times reAdoptHeldRebasePR (GH-4610) has
	// revived this PR from a needs-manual-rebase hold back to StageWaitingCI
	// after observing a new head SHA. Capped at maxReadoptAttempts so a
	// branch that keeps re-conflicting after every push can't ping-pong
	// between held and waiting_ci forever — it eventually stays parked for a
	// human. Never reset (lifetime counter for the PR). Persisted.
	ReadoptCount int
	// PostMergeCINoWorkflowChecked is true once handlePostMergeCI has probed
	// (via CIMonitor.HasAnyCIConfigured) whether this carrier's SHA has any
	// CI signal at all (GH-4643). Set exactly once — regardless of the
	// probe's outcome — so a workflow-less repo isn't re-probed on every
	// ~30s tick for the entire post-merge CI wait. In-memory only: a restart
	// simply re-probes once more after another postMergeCINoWorkflowGrace
	// wait, which is harmless.
	PostMergeCINoWorkflowChecked bool
	// BreakerHoldActive is true while this PR is parked at StageFailed
	// specifically because handleCIFailed found the platform-outage breaker
	// (GH-4791/GH-4792, TASK-458) open — CI signal was not trustworthy, so
	// the destructive action that failure would otherwise have taken
	// (fix-issue creation, escalateAndHold, ClosePullRequest) was suppressed
	// and this PR parked instead. Mirrors RebaseHoldActive's narrowing role:
	// StageFailed has many unrelated causes, so ReDriveBreakerHeldPRs scans
	// for this specific flag rather than every StageFailed PR. Cleared once
	// re-drive fires. Persisted so the hold survives a daemon restart.
	BreakerHoldActive bool
	// BreakerReadoptCount tracks how many times ReDriveBreakerHeldPRs
	// (GH-4792) has revived this PR from a breaker hold back to
	// StageWaitingCI after the breaker closed. Capped at
	// maxBreakerReadoptAttempts so a PR whose underlying failure keeps
	// re-triggering the breaker can't ping-pong between held and waiting_ci
	// forever — it eventually stays parked for a human. Never reset
	// (lifetime counter for the PR). Persisted.
	BreakerReadoptCount int
	// APIOutageHoldActive is true while this PR sits at StageWaitingCI under a
	// CI-poll API outage hold (GH-6056): CheckCI errored
	// apiOutageFailureThreshold times in a row, which is evidence about the
	// GitHub API, not the PR. The PR is NOT failed and carries no label; the
	// poll is backed off (APIOutageNextPoll) until a CheckCI succeeds
	// (redriveAPIOutageHeldPR / handleWaitingCI clear the hold) or the
	// ci_checks.api_outage_budget elapses since APIOutageSince. Persisted so
	// the hold survives a daemon restart.
	APIOutageHoldActive bool
	// APIOutageSince is the time the hold started (the fifth consecutive
	// CheckCI error); it anchors the outage budget and the CIWaitStartedAt
	// correction. Persisted.
	APIOutageSince time.Time
	// APIOutageNextPoll is the earliest time the next CheckCI may run while the
	// hold is active; the interval doubles from 30s to a 5min cap. Persisted.
	APIOutageNextPoll time.Time
	// apiOutageBackoff is the current backoff interval. In-memory only: after a
	// restart the backoff simply restarts at its floor.
	apiOutageBackoff time.Duration
	// CIUnreadableNotified is true once the "token cannot read CI" comment was
	// posted on this PR (GH-6304), so many polls leave one comment. Persisted.
	CIUnreadableNotified bool
	// CITimeoutHoldActive is true while this PR is parked at StageFailed by the
	// confirmed CI timeout of handleWaitingCI when no check run was ever
	// discovered (GH-6327) — a dead run on the GitHub side. It is the only key of
	// redriveCITimeoutHeldPR; never infer the hold from the error text.
	// Persisted.
	CITimeoutHoldActive bool
	// CITimeoutHoldHeadSHA is the HeadSHA when the hold was set; a different live
	// head means a push landed since. Persisted.
	CITimeoutHoldHeadSHA string
	// CITimeoutRedriveCount is the lifetime count of redriveCITimeoutHeldPR
	// re-entries, capped at maxCITimeoutRedrives. Never reset. Persisted.
	CITimeoutRedriveCount int
	// ciTimeoutMissingLogged is true once the Warn line about the missing checks
	// was written for the current hold, so a PR logs it once, not once per wait
	// cycle. In-memory only.
	ciTimeoutMissingLogged bool
	// SizeGuardHoldActive and SizeGuardHoldHeadSHA are the GH-5378 size-guard
	// hold pair, superseded by HoldActive/HoldHeadSHA (GH-5643).
	//
	// Deprecated: no longer written; kept (with their columns) so old rows load.
	SizeGuardHoldActive  bool
	SizeGuardHoldHeadSHA string
	// HoldActive is true while this PR is parked at StageFailed by an
	// escalateAndHold call flagged redrivable (GH-5643): the CI-side holds a new
	// branch head can legitimately fix. redriveHeldPR scans only these rows.
	// Iteration-cap, post-merge and rebase holds leave it false. Persisted.
	HoldActive bool
	// HoldHeadSHA is the HeadSHA recorded when the hold was set; a different
	// live head means a commit landed since the hold. Persisted.
	HoldHeadSHA string
	// HoldLabels is the comma-separated label set the hold added to the linked
	// issue; redriveHeldPR removes them (plus pilot-needs-human). Persisted.
	HoldLabels string
	// HoldRedriveCount is the lifetime count of redriveHeldPR revivals, capped
	// at maxHoldRedrives. Never reset. Persisted.
	HoldRedriveCount int
	// GreenRedriveSHA is the head SHA redriveSizeGuardHoldOnGreen (GH-5801)
	// last revived a size-guard hold on; it makes that revive one-shot per SHA.
	// In-memory only.
	GreenRedriveSHA string
	// PostMergeInfraRerunCount is the post-merge analog of InfraRerunCount
	// (GH-4813): how many times handlePostMergeCI has auto-retried this
	// carrier's failed jobs after classifying a post-merge CI failure as a CI
	// infrastructure outage. Scoped to PostMergeInfraRerunSHA rather than
	// InfraRerunSHA/HeadSHA — post-merge monitoring polls the main-branch
	// commit (PostMergeSHA), not the PR's head, and the two rerun budgets
	// must not share state (a PR that already spent its pre-merge infra
	// budget must still get a fresh post-merge budget). Persisted.
	PostMergeInfraRerunCount int
	// PostMergeInfraRerunSHA is the mainSHA the PostMergeInfraRerunCount
	// budget above applies to. When it no longer matches the carrier's
	// current PostMergeSHA, the effective retry budget is treated as 0.
	// Persisted.
	PostMergeInfraRerunSHA string
	// PostMergeCodeRerunCount (GH-6125) is how many times handlePostMergeCI
	// has re-run the failed jobs of a code-class post-merge failure before
	// filing a fix issue; the budget is one re-run per PostMergeSHA. Persisted.
	PostMergeCodeRerunCount int
	// PostMergeCodeRerunSHA is the PostMergeSHA PostMergeCodeRerunCount applies
	// to; a different PostMergeSHA resets the effective count to 0. Persisted.
	PostMergeCodeRerunSHA string
	// ReleaseBackfillAbandoned is true once reconcileReleaseBackfill
	// (GH-4919) has classified this row's API failures as permanent — it
	// crossed both the consecutive-failure and minimum-wall-clock-window
	// thresholds in releaseBackfillObserveFailure, so no future sweep will
	// call the GitHub API for it again. Error carries the last failure
	// reason at the moment of the transition. Distinct from
	// RebaseHoldActive/BreakerHoldActive: those hold a PR that is expected
	// to be re-driven back to normal processing; this marks a row the sweep
	// has given up on entirely (e.g. its repo was deleted, or the incident
	// that broke it never resolved). Persisted so the skip survives a
	// daemon restart.
	ReleaseBackfillAbandoned bool
	// SelfClosedFixIssue is set by markSelfClosed (GH-5351) immediately before
	// handleCIFailed closes this PR because fix issue #SelfClosedFixIssue was
	// just spawned to continue the work. checkExternalMergeOrClose's
	// consumeSelfClosedMarker checks this field (and clears it, one-shot) the
	// next time it observes the PR closed on GitHub, so that close is treated
	// as autopilot's own internal transition rather than an external/human
	// close — no notifyExternalClose, no pilot-superseded, no branch deletion.
	// Zero means "not self-closed" (the common case).
	//
	// Persisted, unlike the map this replaced (Controller.selfClosedPRs, an
	// in-memory map with a 10-minute TTL that had zero callers wired to it —
	// the #275 incident: handleCIFailed's own close was never marked, so the
	// next poll misread it as an external close and ran the destructive
	// relabel/branch-delete path meant for a human closing the PR). Living on
	// PRState instead means the marker survives a daemon restart landing
	// between the close and the next poll, via the same SavePRState/
	// LoadAllPRStates round-trip every other persisted field uses.
	SelfClosedFixIssue int
	// RegisteredViaFixIssue is true when this PR was registered through
	// OnPRCreatedForFixIssue — i.e. BranchName encodes a different, origin
	// issue than IssueNumber (the fix issue) — rather than the plain
	// OnPRCreated path. In-memory only, set once at registration and never
	// mutated after. GH-5430: evictPersistFailedPR reads this to decide
	// whether a persist failure that evicts this PR must also re-record the
	// runner's borrowed-branch registry entry (BranchName -> IssueNumber).
	// Without that re-record, the entry is already gone — FixIssueForBranch
	// consumes it destructively at match time, before this field's PR was
	// even registered — so a later reconciler tick could never rediscover
	// the fix issue for this branch again, orphaning the PR permanently
	// (PR #5427 follow-up).
	RegisteredViaFixIssue bool
}

// snapshot returns a detached, field-by-field copy of the PRState with a fresh
// (zero-value) mutex. The caller MUST hold ps.mu while calling this so the read of
// every field is race-free; the returned *PRState is independent of the live one
// and safe to hand to read-only consumers (metrics, dashboard, gateway) without any
// lock. It deliberately does NOT use `cp := *ps`, which would copy the mutex and
// trip go vet copylocks.
func (ps *PRState) snapshot() *PRState {
	cp := &PRState{
		PRNumber:                     ps.PRNumber,
		PRURL:                        ps.PRURL,
		IssueNumber:                  ps.IssueNumber,
		BranchName:                   ps.BranchName,
		HeadSHA:                      ps.HeadSHA,
		Stage:                        ps.Stage,
		CIStatus:                     ps.CIStatus,
		LastChecked:                  ps.LastChecked,
		CIWaitStartedAt:              ps.CIWaitStartedAt,
		MergeAttempts:                ps.MergeAttempts,
		RebaseAttempts:               ps.RebaseAttempts,
		ReviewWait:                   ps.ReviewWait,
		ReviewWaitTriedAt:            ps.ReviewWaitTriedAt,
		ReviewWaitCommented:          ps.ReviewWaitCommented,
		Error:                        ps.Error,
		CreatedAt:                    ps.CreatedAt,
		ReleaseVersion:               ps.ReleaseVersion,
		ReleaseBumpType:              ps.ReleaseBumpType,
		ConsecutiveAPIFailures:       ps.ConsecutiveAPIFailures,
		NotFoundCount:                ps.NotFoundCount,
		ClosedReadCount:              ps.ClosedReadCount,
		PersistFailureCount:          ps.PersistFailureCount,
		EnvironmentName:              ps.EnvironmentName,
		PRTitle:                      ps.PRTitle,
		TargetBranch:                 ps.TargetBranch,
		IssueNodeID:                  ps.IssueNodeID,
		MergeNotificationPosted:      ps.MergeNotificationPosted,
		ApprovalRequestID:            ps.ApprovalRequestID,
		ApprovalDecision:             ps.ApprovalDecision,
		ApprovalDecisionBy:           ps.ApprovalDecisionBy,
		ApprovalDecisionReason:       ps.ApprovalDecisionReason,
		ApprovalRejectNotified:       ps.ApprovalRejectNotified,
		ApprovalRequestedAt:          ps.ApprovalRequestedAt,
		ApprovalTimeout:              ps.ApprovalTimeout,
		PostMergeSHA:                 ps.PostMergeSHA,
		PostMergeCIStartedAt:         ps.PostMergeCIStartedAt,
		ReleasingAttempts:            ps.ReleasingAttempts,
		ReleasingFirstAt:             ps.ReleasingFirstAt,
		EscalationReason:             ps.EscalationReason,
		Parked:                       ps.Parked,
		TerminalLabel:                ps.TerminalLabel,
		ScopeKey:                     ps.ScopeKey,
		ScopeTitle:                   ps.ScopeTitle,
		ConflictRecorded:             ps.ConflictRecorded,
		MergeFollowupPosted:          ps.MergeFollowupPosted,
		JiraDoneNotified:             ps.JiraDoneNotified,
		LinearDoneNotified:           ps.LinearDoneNotified,
		PlaneProjectID:               ps.PlaneProjectID,
		PlaneWorkItemID:              ps.PlaneWorkItemID,
		PlaneDoneNotified:            ps.PlaneDoneNotified,
		PostMergeReviewPosted:        ps.PostMergeReviewPosted,
		InfraRerunCount:              ps.InfraRerunCount,
		InfraRerunSHA:                ps.InfraRerunSHA,
		RebaseHoldActive:             ps.RebaseHoldActive,
		ReadoptCount:                 ps.ReadoptCount,
		PostMergeCINoWorkflowChecked: ps.PostMergeCINoWorkflowChecked,
		BreakerHoldActive:            ps.BreakerHoldActive,
		BreakerReadoptCount:          ps.BreakerReadoptCount,
		APIOutageHoldActive:          ps.APIOutageHoldActive,
		APIOutageSince:               ps.APIOutageSince,
		APIOutageNextPoll:            ps.APIOutageNextPoll,
		apiOutageBackoff:             ps.apiOutageBackoff,
		CIUnreadableNotified:         ps.CIUnreadableNotified,
		CITimeoutHoldActive:          ps.CITimeoutHoldActive,
		CITimeoutHoldHeadSHA:         ps.CITimeoutHoldHeadSHA,
		CITimeoutRedriveCount:        ps.CITimeoutRedriveCount,
		ciTimeoutMissingLogged:       ps.ciTimeoutMissingLogged,
		SizeGuardHoldActive:          ps.SizeGuardHoldActive,
		SizeGuardHoldHeadSHA:         ps.SizeGuardHoldHeadSHA,
		HoldActive:                   ps.HoldActive,
		HoldHeadSHA:                  ps.HoldHeadSHA,
		HoldLabels:                   ps.HoldLabels,
		HoldRedriveCount:             ps.HoldRedriveCount,
		GreenRedriveSHA:              ps.GreenRedriveSHA,
		PostMergeInfraRerunCount:     ps.PostMergeInfraRerunCount,
		PostMergeInfraRerunSHA:       ps.PostMergeInfraRerunSHA,
		PostMergeCodeRerunCount:      ps.PostMergeCodeRerunCount,
		PostMergeCodeRerunSHA:        ps.PostMergeCodeRerunSHA,
		ReleaseBackfillAbandoned:     ps.ReleaseBackfillAbandoned,
		SelfClosedFixIssue:           ps.SelfClosedFixIssue,
		RegisteredViaFixIssue:        ps.RegisteredViaFixIssue,
	}
	// DiscoveredChecks and ScopeMemberPRs are slices — copy the backing arrays
	// so consumers can't mutate the live PR's slice through the snapshot.
	if ps.DiscoveredChecks != nil {
		cp.DiscoveredChecks = make([]string, len(ps.DiscoveredChecks))
		copy(cp.DiscoveredChecks, ps.DiscoveredChecks)
	}
	if ps.ScopeMemberPRs != nil {
		cp.ScopeMemberPRs = make([]int, len(ps.ScopeMemberPRs))
		copy(cp.ScopeMemberPRs, ps.ScopeMemberPRs)
	}
	return cp
}

// RepoOwnerAndName extracts the repository owner and name from the PR URL.
// Falls back to the provided defaults if the URL is missing or unparseable.
func (ps *PRState) RepoOwnerAndName(fallbackOwner, fallbackRepo string) (string, string) {
	if ps.PRURL != "" {
		trimmed := strings.TrimPrefix(ps.PRURL, "https://github.com/")
		if trimmed != ps.PRURL { // prefix was actually present
			parts := strings.Split(trimmed, "/")
			if len(parts) >= 2 && parts[0] != "" && parts[1] != "" {
				return parts[0], parts[1]
			}
		}
	}
	return fallbackOwner, fallbackRepo
}
