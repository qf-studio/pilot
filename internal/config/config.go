package config

import (
	"fmt"
	"log"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
	"gopkg.in/yaml.v3"

	"github.com/qf-studio/pilot/internal/adapters/asana"
	"github.com/qf-studio/pilot/internal/adapters/azuredevops"
	"github.com/qf-studio/pilot/internal/adapters/discord"
	"github.com/qf-studio/pilot/internal/adapters/github"
	"github.com/qf-studio/pilot/internal/adapters/gitlab"
	"github.com/qf-studio/pilot/internal/adapters/jira"
	"github.com/qf-studio/pilot/internal/adapters/linear"
	"github.com/qf-studio/pilot/internal/adapters/plane"
	"github.com/qf-studio/pilot/internal/adapters/slack"
	"github.com/qf-studio/pilot/internal/adapters/telegram"
	"github.com/qf-studio/pilot/internal/adapters/web"
	"github.com/qf-studio/pilot/internal/alerts"
	"github.com/qf-studio/pilot/internal/approval"
	"github.com/qf-studio/pilot/internal/autopilot"
	"github.com/qf-studio/pilot/internal/budget"
	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/gateway"
	"github.com/qf-studio/pilot/internal/logging"
	"github.com/qf-studio/pilot/internal/memory"
	"github.com/qf-studio/pilot/internal/quality"
	"github.com/qf-studio/pilot/internal/tunnel"
	"github.com/qf-studio/pilot/internal/typesafe"
	"github.com/qf-studio/pilot/internal/webhooks"
)

// Config represents the main Pilot configuration loaded from YAML.
// It includes settings for the gateway, adapters, orchestrator, memory, projects, and more.
// Use Load to read from a file or DefaultConfig for sensible defaults.
type Config struct {
	Version        string                  `yaml:"version"`
	Gateway        *gateway.Config         `yaml:"gateway"`
	Auth           *gateway.AuthConfig     `yaml:"auth"`
	Adapters       *AdaptersConfig         `yaml:"adapters"`
	Orchestrator   *OrchestratorConfig     `yaml:"orchestrator"`
	Executor       *executor.BackendConfig `yaml:"executor"`
	TypeSafe       *typesafe.Config        `yaml:"typesafe,omitempty"` // Shared Jev connection; Load copies it to Executor.TypeSafe and Orchestrator.Autopilot.TypeSafe. Key: TYPESAFE_API_KEY env only
	Memory         *MemoryConfig           `yaml:"memory"`
	Projects       []*ProjectConfig        `yaml:"projects"`
	DefaultProject string                  `yaml:"default_project"`
	Dashboard      *DashboardConfig        `yaml:"dashboard"`
	Alerts         *AlertsConfig           `yaml:"alerts"`
	Budget         *budget.Config          `yaml:"budget"`
	Logging        *logging.Config         `yaml:"logging"`
	Approval       *approval.Config        `yaml:"approval"`
	Quality        *quality.Config         `yaml:"quality"`
	Tunnel         *tunnel.Config          `yaml:"tunnel"`
	Webhooks       *webhooks.Config        `yaml:"webhooks"`
	TeamID         string                  `yaml:"team_id"` // Optional team ID for scoping execution
	Team           *TeamConfig             `yaml:"team"`
	Bot            *BotConfig              `yaml:"bot"`
	Upgrade        *UpgradeConfig          `yaml:"upgrade"`
	Ledger         *LedgerConfig           `yaml:"ledger"`
	Security       *SecurityConfig         `yaml:"security"`
}

// SecurityConfig groups the security hardening settings.
type SecurityConfig struct {
	LeakScan         *LeakScanConfig         `yaml:"leak_scan"`
	GitHubAlertWatch *GitHubAlertWatchConfig `yaml:"github_alert_watch"`
	SecretGate       *SecretGateConfig       `yaml:"secret_gate"`
}

// SecretGateConfig tunes the push secret gate (GH-6263, GH-6272). It is read
// under security.secret_gate (every project) and projects[].security.secret_gate
// (that project only); the two lists add up.
type SecretGateConfig struct {
	// AllowPaths are globs ("docs/**/*.md", "fixtures/*.txt", "tokens.go") of
	// files that show secret shapes on purpose. They come on top of the built-in
	// list; a registered secret value is still refused in them.
	AllowPaths []string `yaml:"allow_paths,omitempty"`
}

// ProjectSecurityConfig is the per-project security block.
type ProjectSecurityConfig struct {
	SecretGate *SecretGateConfig `yaml:"secret_gate,omitempty"`
}

// GitHubAlertWatchConfig controls the GitHub secret-scanning alert watcher
// (GH-6264): every Interval it lists the open secret-scanning alerts of each
// configured GitHub repo and raises a security_event alert per alert number
// not seen before.
type GitHubAlertWatchConfig struct {
	// Enabled defaults to true.
	Enabled bool `yaml:"enabled"`
	// Interval between polls; zero means 1h.
	Interval time.Duration `yaml:"interval"`
}

// DefaultGitHubAlertWatchInterval is the poll period when
// security.github_alert_watch.interval is unset. It mirrors
// secretalerts.DefaultInterval.
const DefaultGitHubAlertWatchInterval = time.Hour

// GitHubAlertWatchEnabled reports whether the secret-scanning alert watcher
// runs. It is on unless security.github_alert_watch.enabled is explicitly false.
func (c *Config) GitHubAlertWatchEnabled() bool {
	if c == nil || c.Security == nil || c.Security.GitHubAlertWatch == nil {
		return true
	}
	return c.Security.GitHubAlertWatch.Enabled
}

// GitHubAlertWatchInterval returns the configured poll period or the 1h default.
func (c *Config) GitHubAlertWatchInterval() time.Duration {
	if c == nil || c.Security == nil || c.Security.GitHubAlertWatch == nil || c.Security.GitHubAlertWatch.Interval <= 0 {
		return DefaultGitHubAlertWatchInterval
	}
	return c.Security.GitHubAlertWatch.Interval
}

// LeakScanConfig controls the runtime leak scanner (GH-6250): every Interval
// it scans the bytes appended to the daemon log and the recordings modified
// since the last tick for secret patterns and registered secret values, and
// raises a security_event alert per hit with a masked sample.
type LeakScanConfig struct {
	// Enabled defaults to true.
	Enabled bool `yaml:"enabled"`
	// Interval between scans; zero means 5m.
	Interval time.Duration `yaml:"interval"`
}

// DefaultLeakScanInterval is the scan period when security.leak_scan.interval
// is unset. It mirrors leakscan.DefaultInterval.
const DefaultLeakScanInterval = 5 * time.Minute

// LeakScanEnabled reports whether the leak scanner runs. It is on unless
// security.leak_scan.enabled is explicitly false.
func (c *Config) LeakScanEnabled() bool {
	if c == nil || c.Security == nil || c.Security.LeakScan == nil {
		return true
	}
	return c.Security.LeakScan.Enabled
}

// LeakScanInterval returns the configured scan period or the 5m default.
func (c *Config) LeakScanInterval() time.Duration {
	if c == nil || c.Security == nil || c.Security.LeakScan == nil || c.Security.LeakScan.Interval <= 0 {
		return DefaultLeakScanInterval
	}
	return c.Security.LeakScan.Interval
}

// LedgerConfig controls staleness detection for the executions ledger
// (GH-4569): a ledger DB that silently stops being written to (wrong path,
// stale copy, retired archive) answers every query successfully with wrong
// data — the worst failure shape. StalenessWarnAfter sets how old the
// newest execution row must be before ledger-reading commands print a loud
// stderr/dashboard warning.
type LedgerConfig struct {
	StalenessWarnAfter time.Duration `yaml:"staleness_warn_after"`
}

// UpgradeConfig controls self-upgrade behavior (GH-3790). Self-upgrade
// previously only ran when a human pressed 'u' in the TUI dashboard — the
// background checker kept detecting releases forever but nothing ever
// enqueued the upgrade, so the daemon silently drifted for 8+ releases.
type UpgradeConfig struct {
	// AutoHotUpgrade enqueues a hot upgrade automatically as soon as the
	// background checker detects a new release, instead of relying solely on
	// the TUI keypress. Defaults to true.
	AutoHotUpgrade bool `yaml:"auto_hot_upgrade"`
	// StaleReleaseThreshold is how many releases behind triggers a WARN log
	// + alert that self-upgrade may not be firing. 0 disables the check.
	StaleReleaseThreshold int `yaml:"stale_release_threshold"`
	// MaxWait is how long the self-upgrade waits passively (admission open)
	// for a long task to finish before it alerts once and keeps waiting
	// (GH-6187). Zero means the 6h default; a task is never killed for an
	// upgrade.
	MaxWait time.Duration `yaml:"max_wait"`
}

// TeamConfig holds settings for team-based project access control (GH-635).
// When configured, task execution is scoped to the member's allowed projects.
type TeamConfig struct {
	Enabled     bool   `yaml:"enabled"`
	TeamID      string `yaml:"team_id"`      // Team ID or name to scope execution
	MemberEmail string `yaml:"member_email"` // Email of the member executing tasks
}

// BotConfig holds configuration for the conversational bot module (GH-3665+).
// When enabled, chat and greeting intents bypass the Claude Code executor and are
// answered directly via the Anthropic API (~1–2s vs 15–30s for the executor path).
type BotConfig struct {
	Enabled     bool   `yaml:"enabled"`
	Model       string `yaml:"model"`        // Default: claude-haiku-4-5-20251001
	AnswerModel string `yaml:"answer_model"` // Defaults to Model when empty
	APIKey      string `yaml:"api_key"`
	Persona     string `yaml:"persona"` // Injected into the system prompt

	// Bounded file-retrieval for answering codebase questions (TASK-375).
	Retrieval BotRetrievalConfig `yaml:"retrieval,omitempty"`
	// Conversational issue intake (TASK-376 / GH-3672).
	IssueIntake BotIssueIntakeConfig `yaml:"issue_intake,omitempty"`
	// Voice scaffold: when enabled, transcribed VoiceText flows through the
	// same intent→responder path as text messages (TASK-377).
	// Actual call/audio transport is deferred to a future phase.
	Voice BotVoiceConfig `yaml:"voice,omitempty"`
}

// BotRetrievalConfig controls bounded file-retrieval for grounded Q&A (TASK-375).
// When enabled, code questions are answered in ~2-4s via retrieval+LLM instead of
// the 90s executor path. Too-broad questions fall back to the executor automatically.
type BotRetrievalConfig struct {
	Enabled  bool `yaml:"enabled"`
	MaxFiles int  `yaml:"max_files"` // default 8
	MaxBytes int  `yaml:"max_bytes"` // default 24000
}

// BotIssueIntakeConfig controls conversational issue intake (TASK-376).
// When AutoLabelPilot is true (default), drafted issues are tagged "pilot"
// so the daemon picks them up automatically.
type BotIssueIntakeConfig struct {
	AutoLabelPilot bool `yaml:"auto_label_pilot"`
}

// BotVoiceConfig scaffolds future voice/call transport for the bot module (TASK-377).
// When Enabled is true, messages with an empty Text but populated VoiceText
// (i.e. transcribed voice) are routed through the same intent→responder path
// as regular text messages. Actual call/audio wiring is deferred.
type BotVoiceConfig struct {
	Enabled bool `yaml:"enabled"`
}

// AdaptersConfig holds configuration for external service adapters.
// Each adapter connects Pilot to a different service (Linear, Slack, GitHub, GitLab, etc.).
type AdaptersConfig struct {
	Linear      *linear.Config      `yaml:"linear"`
	Slack       *slack.Config       `yaml:"slack"`
	Telegram    *telegram.Config    `yaml:"telegram"`
	GitHub      *github.Config      `yaml:"github"`
	GitLab      *gitlab.Config      `yaml:"gitlab"`
	AzureDevOps *azuredevops.Config `yaml:"azure_devops"`
	Jira        *jira.Config        `yaml:"jira"`
	Asana       *asana.Config       `yaml:"asana"`
	Plane       *plane.Config       `yaml:"plane"`
	Discord     *discord.Config     `yaml:"discord"`
	// Chat configures the web transport for the console Operator chat panel
	// (GH-4835). Disabled by default; when absent/disabled the gateway
	// chat routes are not registered at all.
	Chat *web.Config `yaml:"chat"`
}

// OrchestratorConfig holds settings for the task orchestrator including
// the AI model to use, concurrency limits, and daily brief scheduling.
type OrchestratorConfig struct {
	Model string `yaml:"model"`
	// MaxConcurrent is the size of each poller's semaphore — how many poller
	// goroutines may wait for a run at once, across all projects — and the
	// worker count of the legacy orchestrator. It does not limit the runs of
	// one project; that is projects[].max_concurrent_runs (GH-6806).
	MaxConcurrent int `yaml:"max_concurrent"`
	// DefaultMaxConcurrentRuns is the run limit of a project that sets no
	// projects[].max_concurrent_runs, and of a path that matches no project
	// (GH-6958). 0 means unset, which is 3; at most 3 — see
	// EffectiveMaxConcurrentRuns. Set it to 1 for serial runs.
	DefaultMaxConcurrentRuns int               `yaml:"default_max_concurrent_runs,omitempty"`
	DailyBrief               *DailyBriefConfig `yaml:"daily_brief"`
	// ReceiptsDigest configures the end-of-day per-run cost receipts digest
	// (GH-5257) — a second, independently-scheduled Telegram brief listing one
	// line per terminal execution (issue ref, diff size, duration, cost) plus
	// a day total. Sibling to DailyBrief rather than a generalization of it:
	// the digest's flat per-execution shape doesn't match Brief's
	// Completed/InProgress/Blocked sections.
	ReceiptsDigest *ReceiptsDigestConfig `yaml:"receipts_digest"`
	Execution      *ExecutionConfig      `yaml:"execution"`
	Autopilot      *autopilot.Config     `yaml:"autopilot"`
}

// ExecutionConfig holds settings for task execution mode.
// Sequential mode executes one task at a time, waiting for PR merge before the next.
// Parallel mode (legacy) processes multiple tasks concurrently.
// Auto mode (default) uses parallel dispatch with scope-overlap guard.
type ExecutionConfig struct {
	Mode         string        `yaml:"mode"`           // "sequential", "parallel", or "auto"
	WaitForMerge bool          `yaml:"wait_for_merge"` // Wait for PR merge before next task
	PollInterval time.Duration `yaml:"poll_interval"`  // How often to check PR status (default: 30s)
	PRTimeout    time.Duration `yaml:"pr_timeout"`     // Max wait time for PR merge (default: 1h)
	// FinalizeTimeout bounds the fresh context granted to post-backend
	// finalization (quality gates, pre-PR review, contract
	// evidence, push/PR create) once the task's own timeout ctx has already
	// expired. Copied into executor.BackendConfig.FinalizeTimeout at
	// startup. Default: 15m. GH-5346.
	FinalizeTimeout time.Duration `yaml:"finalize_timeout"`
}

// DefaultExecutionConfig returns sensible defaults for execution config
func DefaultExecutionConfig() *ExecutionConfig {
	return &ExecutionConfig{
		Mode:            "auto",
		WaitForMerge:    true,
		PollInterval:    30 * time.Second,
		PRTimeout:       1 * time.Hour,
		FinalizeTimeout: 15 * time.Minute,
	}
}

// DailyBriefConfig holds settings for automated daily summary reports
// including schedule, delivery channels, and content filters.
type DailyBriefConfig struct {
	Enabled  bool   `yaml:"enabled"`
	Schedule string `yaml:"schedule"` // Cron syntax: "0 9 * * 1-5"
	Time     string `yaml:"time"`     // Deprecated: use schedule
	Timezone string `yaml:"timezone"`
	// WeeklyDay is the weekday the weekly brief is sent, at the schedule's
	// hour and minute in Timezone (GH-5792). Default: monday.
	WeeklyDay string               `yaml:"weekly_day"`
	Channels  []BriefChannelConfig `yaml:"channels"`
	Content   BriefContentConfig   `yaml:"content"`
	Filters   BriefFilterConfig    `yaml:"filters"`
}

// ReceiptsDigestConfig holds settings for the daily receipts digest (GH-5257):
// an end-of-day Telegram-only summary of per-execution cost receipts, on its
// own schedule independent of DailyBriefConfig. No Time field (that's a
// deprecated leftover on DailyBriefConfig) and no Content/Filters — the
// digest has no content toggles in v1.
type ReceiptsDigestConfig struct {
	Enabled  bool                 `yaml:"enabled"`
	Schedule string               `yaml:"schedule"` // Cron syntax: "0 18 * * *"
	Timezone string               `yaml:"timezone"`
	Channels []BriefChannelConfig `yaml:"channels"`
}

// BriefChannelConfig defines a delivery channel for daily briefs (Slack or email).
type BriefChannelConfig struct {
	Type       string   `yaml:"type"`       // "slack", "email"
	Channel    string   `yaml:"channel"`    // For Slack: "#channel-name"
	Recipients []string `yaml:"recipients"` // For email
}

// BriefContentConfig controls what content is included in daily briefs.
type BriefContentConfig struct {
	IncludeMetrics     bool `yaml:"include_metrics"`
	IncludeErrors      bool `yaml:"include_errors"`
	MaxItemsPerSection int  `yaml:"max_items_per_section"`
}

// BriefFilterConfig filters which tasks to include in daily briefs.
type BriefFilterConfig struct {
	Projects []string `yaml:"projects"` // Empty = all projects
}

// LearningConfig holds settings for the pattern learning system.
type LearningConfig struct {
	Enabled       bool    `yaml:"enabled"`        // Enable learning system (default: true)
	MinConfidence float64 `yaml:"min_confidence"` // Min confidence for prompt injection (default: 0.6)
	MaxPatterns   int     `yaml:"max_patterns"`   // Max patterns injected per task (default: 5)
	IncludeAnti   bool    `yaml:"include_anti"`   // Include anti-patterns (default: true)
}

// DefaultLearningConfig returns sensible defaults for the learning system.
func DefaultLearningConfig() *LearningConfig {
	return &LearningConfig{
		Enabled:       true,
		MinConfidence: 0.6,
		MaxPatterns:   5,
		IncludeAnti:   true,
	}
}

// MemoryConfig holds settings for the persistent memory/storage system.
type MemoryConfig struct {
	Path         string          `yaml:"path"`
	CrossProject bool            `yaml:"cross_project"`
	Learning     *LearningConfig `yaml:"learning"`
}

// ProjectConfig holds configuration for a registered project.
type ProjectConfig struct {
	Name          string `yaml:"name"`
	Path          string `yaml:"path"`
	Navigator     bool   `yaml:"navigator"`
	DefaultBranch string `yaml:"default_branch"`
	// MaxConcurrentRuns is the number of runs of this project at the same
	// time (GH-6806). 0 means unset, which takes
	// orchestrator.default_max_concurrent_runs (GH-6958); at most 3 — see
	// EffectiveMaxConcurrentRuns. Not the same as orchestrator.max_concurrent:
	// that sizes the poller semaphore across all projects, this limits the
	// runs of one project.
	MaxConcurrentRuns int `yaml:"max_concurrent_runs,omitempty"`
	// Security holds the project's security settings, e.g.
	// security.secret_gate.allow_paths (GH-6272).
	Security *ProjectSecurityConfig `yaml:"security,omitempty"`
	// BranchFrom is an alias for DefaultBranch. When both are set, BranchFrom wins.
	// Lets users express "branch from (and PR target) this branch" more intuitively
	// in workflows like main → dev → feature, where dev is the integration branch (GH-2290).
	BranchFrom    string               `yaml:"branch_from,omitempty"`
	Reviewers     []string             `yaml:"reviewers,omitempty"`
	TeamReviewers []string             `yaml:"team_reviewers,omitempty"`
	GitHub        *ProjectGitHubConfig `yaml:"github,omitempty"`
	// GitLab marks this project's repository as GitLab-hosted (GH-5583).
	// Startup registers a project-keyed MR creator for it so a task from any
	// source adapter (e.g. Linear) opens a GitLab MR instead of falling through
	// to `gh pr create`. Mutually exclusive with GitHub.
	GitLab *ProjectGitLabConfig `yaml:"gitlab,omitempty"`
	Linear *ProjectLinearConfig `yaml:"linear,omitempty"`
	// Plane pairs this project with one Plane project (GH-6707): the Plane
	// poller routes a work item whose Plane project UUID equals
	// plane.project_id to this project's path. Without any plane block every
	// work item goes to the default project.
	Plane *ProjectPlaneConfig `yaml:"plane,omitempty"`
	// Quality overrides the global quality gate config for this project
	// (GH-3716). Takes precedence over the top-level Config.Quality — lets a
	// pnpm/yarn/bun or other non-Go project define its own build/test/lint
	// gates instead of inheriting commands tuned for a different stack.
	Quality *quality.Config `yaml:"quality,omitempty"`
	// Release overlays the global/environment release publish mode for this
	// project (GH-3930). Unset fields inherit from
	// Config.Orchestrator.Autopilot's global and per-environment release
	// blocks.
	Release *autopilot.ProjectReleaseConfig `yaml:"release,omitempty"`
	// CIChecks overlays the global required-checks / CI-checks allowlist for
	// this project (GH-4478). Without it, every project controller shares
	// Config.Orchestrator.Autopilot's single global RequiredChecks/CIChecks —
	// fine for the default repo those names are tuned for, but a project
	// whose check-run names differ polls waiting_ci forever (checkRequiredChecks
	// only flips CISuccess when a live run's name matches an allowlisted name).
	// Unset fields inherit from the global config.
	CIChecks *autopilot.ProjectCIChecksOverride `yaml:"ci_checks,omitempty"`
	// Approval overlays the resolved env/global RequireApproval gate and
	// ApprovalSource channel for this project (GH-4774). Without it, every
	// project controller shares the single resolved
	// Config.Orchestrator.Autopilot RequireApproval/ApprovalSource — fine for
	// a single operator's default repo, but a multi-project setup (e.g. a
	// personal project routed to Telegram alongside a work project routed to
	// Slack, or projects with different gating strictness) needs independent
	// resolution. Unset fields inherit from the resolved env/global config.
	Approval *autopilot.ProjectApprovalOverride `yaml:"approval,omitempty"`
	// Canary marks this project as a synthetic sandbox (e.g. the TASK-379 V8
	// canary workflow) rather than real work (GH-4240). Executions dispatched
	// for a canary project are still fully persisted and event-logged — the
	// flag only excludes them from success-rate/throughput metrics, the
	// metrics hydrator, and dashboard history, so re-enabling the canary cron
	// cannot contaminate production telemetry.
	Canary bool `yaml:"canary,omitempty"`
	// ContractDependencies declares other repos' contract files this
	// project depends on (GH-5010). Gives the executor and wiring layers a
	// stable type to consume for contract-drift checks before dispatch.
	ContractDependencies []ContractDependency `yaml:"contract_dependencies,omitempty"`
}

// ResolveBaseBranch returns the branch that Pilot should branch from and
// target for PRs/MRs. BranchFrom takes precedence over DefaultBranch; both
// may be empty (caller must fall back to git's default branch).
func (p *ProjectConfig) ResolveBaseBranch() string {
	if p == nil {
		return ""
	}
	if p.BranchFrom != "" {
		return p.BranchFrom
	}
	return p.DefaultBranch
}

// ProjectGitHubConfig holds GitHub-specific project configuration for PR creation and issue tracking.
type ProjectGitHubConfig struct {
	Owner string `yaml:"owner"`
	Repo  string `yaml:"repo"`
	// ProjectBoard configures GitHub Projects V2 board sync/source for this
	// project's repo (GH-4472). Unbinds board wiring from the single
	// adapters.github.repo default — each project repo can carry its own
	// board. Nil means this project gets no board wiring of its own; the
	// default repo still falls back to adapters.github.project_board.
	ProjectBoard *github.ProjectBoardConfig `yaml:"project_board,omitempty"`
}

// ProjectGitLabConfig holds GitLab-specific project configuration for MR
// creation (GH-5583). The access token stays global (adapters.gitlab.token),
// mirroring how adapters.github.token is shared by every projects[].github.
type ProjectGitLabConfig struct {
	// Project is the GitLab project path in "namespace/path" form (required).
	Project string `yaml:"project"`
	// BaseURL is the GitLab instance URL. Optional: defaults to
	// adapters.gitlab.base_url, then https://gitlab.com.
	BaseURL string `yaml:"base_url,omitempty"`
}

// DefaultGitLabBaseURL is the GitLab instance used when neither
// projects[].gitlab.base_url nor adapters.gitlab.base_url is set.
const DefaultGitLabBaseURL = "https://gitlab.com"

// ResolveGitLabBaseURL returns the effective GitLab base URL for a project's
// gitlab block: its own base_url, else adapters.gitlab.base_url, else
// DefaultGitLabBaseURL (GH-5583).
func (c *Config) ResolveGitLabBaseURL(p *ProjectGitLabConfig) string {
	if p != nil && p.BaseURL != "" {
		return p.BaseURL
	}
	if c != nil && c.Adapters != nil && c.Adapters.GitLab != nil && c.Adapters.GitLab.BaseURL != "" {
		return c.Adapters.GitLab.BaseURL
	}
	return DefaultGitLabBaseURL
}

// validGitLabProjectPath reports whether s is a "namespace/path" GitLab
// project path: at least two non-empty, whitespace-free segments (subgroups
// allowed), no leading/trailing slash.
func validGitLabProjectPath(s string) bool {
	parts := strings.Split(s, "/")
	if len(parts) < 2 {
		return false
	}
	for _, part := range parts {
		if part == "" || strings.ContainsAny(part, " \t\r\n") {
			return false
		}
	}
	return true
}

// validateProjectGitLab checks every projects[].gitlab block (GH-5583):
// project must be namespace/path, a project may not declare both github: and
// gitlab:, and a gitlab: project needs the global adapters.gitlab.token (fail
// loud at startup, naming the project, rather than at MR-create time after the
// branch is already pushed).
func (c *Config) validateProjectGitLab() error {
	for i, p := range c.Projects {
		if p == nil || p.GitLab == nil {
			continue
		}
		name := p.Name
		if name == "" {
			name = fmt.Sprintf("#%d", i)
		}
		if !validGitLabProjectPath(p.GitLab.Project) {
			return fmt.Errorf("projects[%d] (%s): gitlab.project must be namespace/path, got %q", i, name, p.GitLab.Project)
		}
		if p.GitHub != nil {
			return fmt.Errorf("projects[%d] (%s): a project may not declare both a github and a gitlab block", i, name)
		}
		if c.Adapters == nil || c.Adapters.GitLab == nil || c.Adapters.GitLab.Token == "" {
			return fmt.Errorf("projects[%d] (%s): gitlab: block requires adapters.gitlab.token to be set", i, name)
		}
	}
	return nil
}

// ProjectLinearConfig holds Linear-specific project configuration for project pairing.
type ProjectLinearConfig struct {
	ProjectID string `yaml:"project_id"`
}

// ProjectPlaneConfig holds Plane-specific project configuration for project pairing (GH-6707).
type ProjectPlaneConfig struct {
	ProjectID string `yaml:"project_id"`
}

// validateProjectPlane checks every projects[].plane block (GH-6707):
// plane.project_id must be set, and no two projects may claim the same
// Plane project — the poller could only route the work item to one of them.
func (c *Config) validateProjectPlane() error {
	seen := make(map[string]string, len(c.Projects))
	for i, p := range c.Projects {
		if p == nil || p.Plane == nil {
			continue
		}
		name := p.Name
		if name == "" {
			name = fmt.Sprintf("#%d", i)
		}
		id := strings.TrimSpace(p.Plane.ProjectID)
		if id == "" {
			return fmt.Errorf("projects[%d] (%s): plane.project_id must not be empty", i, name)
		}
		entry := fmt.Sprintf("projects[%d] (%s)", i, name)
		if other, ok := seen[id]; ok {
			return fmt.Errorf("%s and %s: both set plane.project_id %q; a Plane project maps to one project entry", other, entry, id)
		}
		seen[id] = entry
	}
	return nil
}

// maxProjectConcurrentRuns is the upper bound of projects[].max_concurrent_runs
// (GH-6806). 3 since 2026-12-08 (GH-6941): the founder's call after a week
// on a production host with 2 and no conflicting PR.
const maxProjectConcurrentRuns = 3

// defaultProjectConcurrentRuns is the run limit of a project when neither
// projects[].max_concurrent_runs nor orchestrator.default_max_concurrent_runs
// is set (GH-6958). The founder's call on 2026-12-08: parallel runs are the
// normal behaviour and the limit is 3.
//
// Decision: a default above 1 is safe because a second run starts only for a
// ticket that the collision function allows; every other ticket runs alone.
const defaultProjectConcurrentRuns = 3

// validateProjectMaxConcurrentRuns checks every projects[].max_concurrent_runs
// (GH-6806): 0 (unset), 1, 2 and 3 pass; any other value is an error.
func (c *Config) validateProjectMaxConcurrentRuns() error {
	for i, p := range c.Projects {
		if p == nil {
			continue
		}
		if p.MaxConcurrentRuns >= 0 && p.MaxConcurrentRuns <= maxProjectConcurrentRuns {
			continue
		}
		name := p.Name
		if name == "" {
			name = fmt.Sprintf("#%d", i)
		}
		return fmt.Errorf("projects[%d] (%s): max_concurrent_runs must be 0 (unset), 1, 2 or 3, got %d", i, name, p.MaxConcurrentRuns)
	}
	return nil
}

// FindProjectByRepo returns the ProjectConfig whose GitHub owner/repo matches
// the given "owner/repo" string, or nil if no match is found.
func (c *Config) FindProjectByRepo(ownerRepo string) *ProjectConfig {
	for _, p := range c.Projects {
		if p.GitHub != nil {
			if fmt.Sprintf("%s/%s", p.GitHub.Owner, p.GitHub.Repo) == ownerRepo {
				return p
			}
		}
	}
	return nil
}

// ResolveProjectBoard returns the effective GitHub Projects V2 board config
// for a repo (GH-4472). Precedence:
//  1. A projects[] entry matching ownerRepo with its own github.project_board
//     wins — every project repo can carry its own board.
//  2. isDefaultRepo (ownerRepo == adapters.github.repo) with no project-level
//     override falls back to adapters.github.project_board, preserving
//     today's single-board behavior byte-for-byte.
//  3. Any other repo with no project-level config gets no board wiring.
func (c *Config) ResolveProjectBoard(ownerRepo string, isDefaultRepo bool) *github.ProjectBoardConfig {
	if proj := c.FindProjectByRepo(ownerRepo); proj != nil && proj.GitHub != nil && proj.GitHub.ProjectBoard != nil {
		return proj.GitHub.ProjectBoard
	}
	if isDefaultRepo && c.Adapters != nil && c.Adapters.GitHub != nil {
		return c.Adapters.GitHub.ProjectBoard
	}
	return nil
}

// FindProjectByPath returns the ProjectConfig whose Path matches the given
// absolute path, or nil if no match is found. Used by adapters that don't
// know the source repo (e.g. GitLab) to look up per-project settings like
// the configured default branch (GH-2290).
func (c *Config) FindProjectByPath(path string) *ProjectConfig {
	if path == "" {
		return nil
	}
	for _, p := range c.Projects {
		if p.Path == path {
			return p
		}
	}
	return nil
}

// EffectiveMaxConcurrentRuns returns the number of runs at the same time of
// the project at projectPath (GH-6806): its max_concurrent_runs when set.
// A project with no value, and a path that matches no project, take
// orchestrator.default_max_concurrent_runs, which is 3 when unset (GH-6958).
// A nil config gives 1. A value above 3 (a config that was not validated)
// gives 3 (GH-6824, GH-6941).
func (c *Config) EffectiveMaxConcurrentRuns(projectPath string) int {
	if c == nil {
		return 1
	}
	if p := c.FindProjectByPath(projectPath); p != nil && p.MaxConcurrentRuns >= 1 {
		return min(p.MaxConcurrentRuns, maxProjectConcurrentRuns)
	}
	if c.Orchestrator != nil && c.Orchestrator.DefaultMaxConcurrentRuns >= 1 {
		return min(c.Orchestrator.DefaultMaxConcurrentRuns, maxProjectConcurrentRuns)
	}
	return defaultProjectConcurrentRuns
}

// FindProjectByCanonicalPath returns the ProjectConfig whose Path, canonicalized
// with memory.CanonicalizeProjectPath, equals canonicalPath (itself expected to
// be canonicalized, e.g. approval.Request.Project). Returns nil when canonicalPath
// is empty or nothing matches (GH-5716).
func (c *Config) FindProjectByCanonicalPath(canonicalPath string) *ProjectConfig {
	if canonicalPath == "" {
		return nil
	}
	for _, p := range c.Projects {
		if p.Path != "" && memory.CanonicalizeProjectPath(p.Path) == canonicalPath {
			return p
		}
	}
	return nil
}

// DefaultDashboardStatsWindowDays is DashboardConfig.StatsWindowDays' default
// (GH-4735), exported so callers with a nil *DashboardConfig (or that build
// gauges/refreshers before config is loaded) can fall back to the same value
// DefaultConfig() sets, instead of duplicating the literal.
const DefaultDashboardStatsWindowDays = 30

// DashboardConfig holds settings for the terminal UI dashboard.
type DashboardConfig struct {
	RefreshInterval int  `yaml:"refresh_interval"`
	ShowLogs        bool `yaml:"show_logs"`
	// StatsWindowDays sets the rolling window (in days) used for the headline
	// cost/success numbers (TUI cards, dashboard JSON, Prometheus gauges).
	// GH-4735: lifetime aggregates blend model eras and are misleading;
	// history is not deleted, only the headline surfaces are windowed.
	StatsWindowDays int `yaml:"stats_window_days"`
	// MetricsScopePath filters the TUI's store-backed metrics panels (cost
	// card, task breakdown, recent executions, lifetime tokens, sparklines)
	// to one project path. Empty (default) = fleet-wide, matching the
	// pilot_window_* Prometheus gauges. The git-graph panel is unaffected —
	// it follows the daemon's project path. GH-4829.
	MetricsScopePath string `yaml:"metrics_scope_path"`
}

// AlertsConfig holds configuration for the alerting system including
// channels, rules, and default settings.
type AlertsConfig struct {
	Enabled             bool                 `yaml:"enabled"`
	Channels            []AlertChannelConfig `yaml:"channels"`
	Rules               []AlertRuleConfig    `yaml:"rules"`
	Defaults            AlertDefaultsConfig  `yaml:"defaults"`
	HealthCheckInterval time.Duration        `yaml:"health_check_interval"`
}

const defaultAlertHealthCheckInterval = 15 * time.Minute

func (a *AlertsConfig) ResolvedHealthCheckInterval() time.Duration {
	if a == nil || a.HealthCheckInterval < 0 {
		return 0
	}
	if a.HealthCheckInterval == 0 {
		return defaultAlertHealthCheckInterval
	}
	return a.HealthCheckInterval
}

// AlertChannelConfig configures a destination channel for alerts.
// Supports Slack, Telegram, email, webhooks, and PagerDuty.
// Channel-specific configs use types from the alerts package (single source of truth).
type AlertChannelConfig struct {
	Name       string   `yaml:"name"` // Unique identifier
	Type       string   `yaml:"type"` // "slack", "telegram", "email", "webhook", "pagerduty"
	Enabled    bool     `yaml:"enabled"`
	Severities []string `yaml:"severities"` // Which severities to receive

	// Channel-specific config (types from alerts package)
	Slack     *alerts.SlackChannelConfig     `yaml:"slack,omitempty"`
	Telegram  *alerts.TelegramChannelConfig  `yaml:"telegram,omitempty"`
	Email     *alerts.EmailChannelConfig     `yaml:"email,omitempty"`
	Webhook   *alerts.WebhookChannelConfig   `yaml:"webhook,omitempty"`
	PagerDuty *alerts.PagerDutyChannelConfig `yaml:"pagerduty,omitempty"`
}

// AlertRuleConfig defines a rule that triggers alerts based on specific conditions.
type AlertRuleConfig struct {
	Name        string               `yaml:"name"`
	Type        string               `yaml:"type"` // "task_stuck", "task_failed", etc.
	Enabled     bool                 `yaml:"enabled"`
	Condition   AlertConditionConfig `yaml:"condition"`
	Severity    string               `yaml:"severity"` // "info", "warning", "critical"
	Channels    []string             `yaml:"channels"` // Channel names to send to
	Cooldown    time.Duration        `yaml:"cooldown"` // Min time between alerts
	Description string               `yaml:"description"`
}

// AlertConditionConfig defines the conditions that trigger an alert rule.
type AlertConditionConfig struct {
	ProgressUnchangedFor time.Duration `yaml:"progress_unchanged_for"`
	ConsecutiveFailures  int           `yaml:"consecutive_failures"`
	DailySpendThreshold  float64       `yaml:"daily_spend_threshold"`
	BudgetLimit          float64       `yaml:"budget_limit"`
	UsageSpikePercent    float64       `yaml:"usage_spike_percent"`
	Pattern              string        `yaml:"pattern"`
	FilePattern          string        `yaml:"file_pattern"`
	Paths                []string      `yaml:"paths"`
}

// AlertDefaultsConfig contains default settings applied to all alert rules.
type AlertDefaultsConfig struct {
	Cooldown           time.Duration `yaml:"cooldown"`
	DefaultSeverity    string        `yaml:"default_severity"`
	SuppressDuplicates bool          `yaml:"suppress_duplicates"`
	NotifyOnResolve    *bool         `yaml:"notify_on_resolve"`
}

// ToAlertConfig converts the YAML-facing AlertsConfig into the alerts
// package's runtime AlertConfig, routing through alerts.FromConfigAlerts so
// the union-with-defaultRules() logic (GH-4866) always applies here too.
// This is the single conversion cmd/pilot's daemon start path
// (getAlertsConfig) and internal/health's doctor coverage check both need —
// internal/health cannot import cmd/pilot (reverse import direction), and
// internal/alerts cannot import internal/config (config already imports
// alerts for the channel-config types above), so this method is the only
// place both callers can reach without a cycle. Returns nil if a is nil,
// mirroring the pre-existing nil-config handling in getAlertsConfig.
func (a *AlertsConfig) ToAlertConfig() *alerts.AlertConfig {
	if a == nil {
		return nil
	}

	channels := make([]alerts.ChannelConfigInput, 0, len(a.Channels))
	for _, ch := range a.Channels {
		channels = append(channels, alerts.ChannelConfigInput{
			Name:       ch.Name,
			Type:       ch.Type,
			Enabled:    ch.Enabled,
			Severities: ch.Severities,
			Slack:      ch.Slack,
			Telegram:   ch.Telegram,
			Email:      ch.Email,
			Webhook:    ch.Webhook,
			PagerDuty:  ch.PagerDuty,
		})
	}

	rules := make([]alerts.RuleConfigInput, 0, len(a.Rules))
	for _, r := range a.Rules {
		rules = append(rules, alerts.RuleConfigInput{
			Name:        r.Name,
			Type:        r.Type,
			Enabled:     r.Enabled,
			Severity:    r.Severity,
			Channels:    r.Channels,
			Cooldown:    r.Cooldown,
			Description: r.Description,
			Condition: alerts.ConditionConfigInput{
				ProgressUnchangedFor: r.Condition.ProgressUnchangedFor,
				ConsecutiveFailures:  r.Condition.ConsecutiveFailures,
				DailySpendThreshold:  r.Condition.DailySpendThreshold,
				BudgetLimit:          r.Condition.BudgetLimit,
				UsageSpikePercent:    r.Condition.UsageSpikePercent,
				Pattern:              r.Condition.Pattern,
				FilePattern:          r.Condition.FilePattern,
				Paths:                r.Condition.Paths,
			},
		})
	}

	defaults := alerts.DefaultsConfigInput{
		Cooldown:           a.Defaults.Cooldown,
		DefaultSeverity:    a.Defaults.DefaultSeverity,
		SuppressDuplicates: a.Defaults.SuppressDuplicates,
		NotifyOnResolve:    a.Defaults.NotifyOnResolve,
	}

	return alerts.FromConfigAlerts(a.Enabled, channels, rules, defaults)
}

// DefaultConfig returns a new Config instance with sensible default values.
// The gateway binds to localhost:9090, recording is enabled, and common
// alert rules are pre-configured but disabled.
func DefaultConfig() *Config {
	homeDir, _ := os.UserHomeDir()
	return &Config{
		Version: "1.0",
		Gateway: &gateway.Config{
			Host: "127.0.0.1",
			Port: 9090,
		},
		Auth: &gateway.AuthConfig{
			Type: gateway.AuthTypeClaudeCode,
		},
		Adapters: &AdaptersConfig{
			Linear:      linear.DefaultConfig(),
			Slack:       slack.DefaultConfig(),
			Telegram:    telegram.DefaultConfig(),
			GitHub:      github.DefaultConfig(),
			GitLab:      gitlab.DefaultConfig(),
			AzureDevOps: azuredevops.DefaultConfig(),
			Jira:        jira.DefaultConfig(),
			Asana:       asana.DefaultConfig(),
			Plane:       plane.DefaultConfig(),
			Discord:     discord.DefaultConfig(),
			Chat:        web.DefaultConfig(),
		},
		Orchestrator: &OrchestratorConfig{
			Model:         executor.DefaultSonnetModel,
			MaxConcurrent: 3, // GH-6958: room for three runs of one project
			DailyBrief: &DailyBriefConfig{
				Enabled:   false,
				Schedule:  "0 9 * * 1-5", // 9 AM weekdays
				Timezone:  "America/New_York",
				WeeklyDay: "monday",
				Channels:  []BriefChannelConfig{},
				Content: BriefContentConfig{
					IncludeMetrics:     true,
					IncludeErrors:      true,
					MaxItemsPerSection: 10,
				},
				Filters: BriefFilterConfig{
					Projects: []string{},
				},
			},
			ReceiptsDigest: &ReceiptsDigestConfig{
				Enabled:  false,
				Schedule: "0 18 * * *", // 6 PM daily
				Timezone: "America/New_York",
				Channels: []BriefChannelConfig{},
			},
			Execution: DefaultExecutionConfig(),
			Autopilot: autopilot.DefaultConfig(),
		},
		Executor: executor.DefaultBackendConfig(),
		Memory: &MemoryConfig{
			Path:         filepath.Join(homeDir, ".pilot", "data"),
			CrossProject: true,
			Learning:     DefaultLearningConfig(),
		},
		Ledger: &LedgerConfig{
			StalenessWarnAfter: memory.DefaultStalenessWarnAfter,
		},
		Projects: []*ProjectConfig{},
		Dashboard: &DashboardConfig{
			RefreshInterval: 1000,
			ShowLogs:        true,
			StatsWindowDays: DefaultDashboardStatsWindowDays,
		},
		Alerts: &AlertsConfig{
			Enabled:  false,
			Channels: []AlertChannelConfig{},
			Rules:    defaultAlertRules(),
			Defaults: AlertDefaultsConfig{
				Cooldown:           5 * time.Minute,
				DefaultSeverity:    "warning",
				SuppressDuplicates: true,
			},
		},
		Budget:   budget.DefaultConfig(),
		Logging:  logging.DefaultConfig(),
		Approval: approval.DefaultConfig(),
		Quality:  quality.DefaultConfig(),
		Tunnel:   tunnel.DefaultConfig(),
		Webhooks: webhooks.DefaultConfig(),
		Security: &SecurityConfig{
			LeakScan:         &LeakScanConfig{Enabled: true, Interval: DefaultLeakScanInterval},
			GitHubAlertWatch: &GitHubAlertWatchConfig{Enabled: true, Interval: DefaultGitHubAlertWatchInterval},
		},
		Upgrade: &UpgradeConfig{
			AutoHotUpgrade:        true,
			StaleReleaseThreshold: 3,
			MaxWait:               6 * time.Hour, // mirrors upgrade.DefaultMaxWait
		},
	}
}

// defaultAlertRules returns the default alert rules for a fresh config.
// This list is intentionally NOT fully delegated to alerts.DefaultConfig()
// (GH-4866 considered it): "service_unhealthy" exists only here (no
// alerts.defaultRules() entry), and several autopilot-health rules there
// (failed_queue_high, api_error_rate_high, pr_stuck_waiting_ci) key off
// RuleCondition fields (FailedQueueThreshold, APIErrorRatePerMin,
// PRStuckTimeout) that AlertConditionConfig below has no field for and
// whose handlers (engine.go's handleAutopilotMetrics) have no zero-value
// fallback — round-tripping those through this narrower struct would
// silently zero the threshold and permanently disable the rule. This list
// is deliberately kept small and self-contained instead.
//
// The actual GH-4866 fix (the daemon rule set omitting every dead-man
// rule) lives one layer down: alerts.FromConfigAlerts unions in any
// alerts.defaultRules() Type absent from the caller's list — including
// every type this list doesn't carry (the four dead-man streaks, the
// intent-judge/lane-starvation/dispatch-loop-breaker/deadlock/escalation/
// release-monitoring rules, etc.) — using the RICH alerts.AlertRule value
// directly (no truncation), so those rules' extra Condition fields survive
// intact regardless of what's authored here. This function only needs to
// keep covering the handful of types (documented in the original list)
// that predate or fall outside that union's default set.
func defaultAlertRules() []AlertRuleConfig {
	return []AlertRuleConfig{
		{
			Name:    "task_stuck",
			Type:    "task_stuck",
			Enabled: true,
			Condition: AlertConditionConfig{
				ProgressUnchangedFor: 10 * time.Minute,
			},
			Severity:    "warning",
			Channels:    []string{},
			Cooldown:    15 * time.Minute,
			Description: "Alert when a task has no progress for 10 minutes",
		},
		{
			Name:        "task_failed",
			Type:        "task_failed",
			Enabled:     true,
			Condition:   AlertConditionConfig{},
			Severity:    "warning",
			Channels:    []string{},
			Cooldown:    0,
			Description: "Alert when a task fails",
		},
		{
			Name:    "consecutive_failures",
			Type:    "consecutive_failures",
			Enabled: true,
			Condition: AlertConditionConfig{
				ConsecutiveFailures: 3,
			},
			Severity:    "critical",
			Channels:    []string{},
			Cooldown:    30 * time.Minute,
			Description: "Alert when 3 or more consecutive tasks fail",
		},
		{
			Name:    "daily_spend",
			Type:    "daily_spend_exceeded",
			Enabled: false,
			Condition: AlertConditionConfig{
				DailySpendThreshold: 50.0,
			},
			Severity:    "warning",
			Channels:    []string{},
			Cooldown:    1 * time.Hour,
			Description: "Alert when daily spend exceeds threshold",
		},
		{
			Name:    "budget_depleted",
			Type:    "budget_depleted",
			Enabled: false,
			Condition: AlertConditionConfig{
				BudgetLimit: 500.0,
			},
			Severity:    "critical",
			Channels:    []string{},
			Cooldown:    4 * time.Hour,
			Description: "Alert when budget limit is exceeded",
		},
		{
			Name:        "service_unhealthy",
			Type:        "service_unhealthy",
			Enabled:     true,
			Condition:   AlertConditionConfig{},
			Severity:    "warning",
			Channels:    []string{},
			Cooldown:    1 * time.Hour,
			Description: "Alert on daemon health degradations (dead credentials, stale self-upgrade, etc.)",
		},
		{
			Name:        "github_sideeffect",
			Type:        "github_sideeffect",
			Enabled:     true,
			Condition:   AlertConditionConfig{},
			Severity:    "warning",
			Channels:    []string{},
			Cooldown:    30 * time.Minute,
			Description: "Alert when a session mutates a GitHub issue other than the one it was dispatched to fix (GH-4670)",
		},
	}
}

// envVarRefPattern matches ${VAR} and $VAR references the way os.ExpandEnv does.
var envVarRefPattern = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}|\$([A-Za-z_][A-Za-z0-9_]*)`)

// sensitiveConfigKeyPattern flags config keys that should never silently
// resolve to an empty string (GH-3755): a dead/typo'd env var here means
// auth silently fails instead of erroring at load time.
var sensitiveConfigKeyPattern = regexp.MustCompile(`(?i)(token|key|secret|password)`)

// optionalSecretConfigKeys are sensitive keys whose empty value means "off",
// so an unset reference gets the warning, not the error (GH-7083): a config
// with write_token can meet an environment file that has no value yet, and
// the release must change nothing there.
var optionalSecretConfigKeys = map[string]bool{"write_token": true}

// checkEnvVarReferences pre-scans raw config YAML for ${VAR}/$VAR references
// before os.ExpandEnv runs, and reports any that resolve to an empty value.
// If the reference sits on a line whose key looks sensitive (token, key,
// secret, password — case-insensitive substring match), it returns an error
// naming both the variable and the offending config key/line so the failure
// is loud instead of silently expanding to "". For non-sensitive keys it
// logs a warning and lets expansion proceed unchanged. A line whose first
// character that is not a space is "#" is a comment and is skipped.
func checkEnvVarReferences(raw string) error {
	for i, line := range strings.Split(raw, "\n") {
		// GH-7082: a comment line is no reference; the example config has
		// commented keys such as `# token: "${PILOT_GATEWAY_TOKEN}"`.
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		for _, m := range envVarRefPattern.FindAllStringSubmatch(line, -1) {
			varName := m[1]
			if varName == "" {
				varName = m[2]
			}
			if value, ok := os.LookupEnv(varName); ok && value != "" {
				continue
			}

			key := configKeyFromLine(line)
			if sensitiveConfigKeyPattern.MatchString(key) && !optionalSecretConfigKeys[key] {
				return fmt.Errorf("config: environment variable %q referenced by sensitive key %q at line %d is unset or empty: %s", varName, key, i+1, strings.TrimSpace(line))
			}
			log.Printf("WARN: config: environment variable %q at line %d is unset or empty: %s", varName, i+1, strings.TrimSpace(line))
		}
	}
	return nil
}

// configKeyFromLine extracts the YAML key (if any) from a single line, e.g.
// `  token: ${VAR}` -> "token", `- name: ${VAR}` -> "name".
func configKeyFromLine(line string) string {
	trimmed := strings.TrimSpace(line)
	trimmed = strings.TrimPrefix(trimmed, "- ")
	if idx := strings.Index(trimmed, ":"); idx != -1 {
		return strings.TrimSpace(trimmed[:idx])
	}
	return trimmed
}

// Load reads and parses configuration from a YAML file at the given path.
// Environment variables in the file are expanded using os.ExpandEnv syntax.
// If the file does not exist, default configuration is returned.
// Returns an error if the file cannot be read or parsed.
func Load(path string) (*Config, error) {
	config := DefaultConfig()

	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			// PILOT_HOSTED=1: even the defaults must satisfy hosted
			// invariants — DefaultConfig() enables auto_hot_upgrade, which a
			// hosted instance running without an explicit config would
			// otherwise silently violate.
			if err := config.AssertHostedInvariants(); err != nil {
				return nil, err
			}
			applyLedgerStalenessThreshold(config)
			return config, nil // Return defaults if no config file
		}
		return nil, fmt.Errorf("failed to read config: %w", err)
	}

	// Pre-scan for env var references that would silently expand to "" (GH-3755).
	if err := checkEnvVarReferences(string(data)); err != nil {
		return nil, err
	}

	// Expand environment variables
	expanded := os.ExpandEnv(string(data))

	if err := yaml.Unmarshal([]byte(expanded), config); err != nil {
		return nil, fmt.Errorf("failed to parse config: %w", err)
	}

	// GH-5251: every documented autopilot YAML example nests the block
	// under orchestrator.autopilot, but yaml.v3 silently drops unknown
	// top-level keys — a config with a top-level `autopilot:` block (an
	// easy copy-paste mistake, and the same footgun that once bound
	// platform_breaker.enabled to nothing) loads with no error and no
	// effect. Detect it and either lift it into orchestrator.autopilot
	// or warn loudly that it's being ignored in favor of the nested block.
	if err := liftTopLevelAutopilot(expanded, config); err != nil {
		return nil, fmt.Errorf("failed to parse config: %w", err)
	}

	warnNestedExecutorTypeSafe(expanded)

	// Expand paths
	if config.Memory != nil {
		config.Memory.Path = expandPath(config.Memory.Path)
	}
	for _, project := range config.Projects {
		project.Path = expandPath(project.Path)
	}
	if config.Dashboard != nil && config.Dashboard.MetricsScopePath != "" {
		// GH-4832: filepath.Clean closes the trailing-slash class of mismatch
		// against the uncanonicalized executions.project_path values it's
		// matched against (store.go's GetRecentExecutions/GetLifetimeTokens/
		// GetWindowedStats do an exact string match, not CanonicalizeProjectPath) —
		// a full fix needs both sides canonicalized, tracked separately.
		config.Dashboard.MetricsScopePath = filepath.Clean(expandPath(config.Dashboard.MetricsScopePath))
	}

	// Apply bot model default when bot is configured without an explicit model.
	if config.Bot != nil && config.Bot.Model == "" {
		config.Bot.Model = "claude-haiku-4-5-20251001"
	}

	// Log deprecation warnings
	config.CheckDeprecations()

	// Validate configuration (GH-914)
	if err := config.Validate(); err != nil {
		return nil, err
	}

	// PILOT_HOSTED=1: hard invariants of the hosted profile (GH-4274).
	if err := config.AssertHostedInvariants(); err != nil {
		return nil, err
	}

	applyLedgerStalenessThreshold(config)

	// Decision: a top-level `typesafe:` block binds to Config.TypeSafe, but the
	// runner only sees BackendConfig. Copy the pointer explicitly (mem-160:
	// an unwired top-level block is silently dead).
	if config.Executor != nil {
		config.Executor.TypeSafe = config.TypeSafe
	}
	// TASK-507: the autopilot CI-failure classifier is the second consumer of
	// the shared block and needs the same explicit copy.
	if config.Orchestrator != nil && config.Orchestrator.Autopilot != nil {
		config.Orchestrator.Autopilot.TypeSafe = config.TypeSafe
	}

	return config, nil
}

// warnNestedExecutorTypeSafe warns when the raw YAML carries an
// `executor.typesafe:` block (GH-5525). BackendConfig.TypeSafe is tagged
// yaml:"-", so the nested shape is never bound; the top-level `typesafe:` key
// is the only canonical placement. Probe failures are ignored — the main
// Unmarshal already reported any syntax error.
func warnNestedExecutorTypeSafe(expanded string) {
	var probe struct {
		Executor struct {
			TypeSafe yaml.Node `yaml:"typesafe"`
		} `yaml:"executor"`
	}
	if err := yaml.Unmarshal([]byte(expanded), &probe); err != nil {
		return
	}
	if !probe.Executor.TypeSafe.IsZero() {
		log.Printf("WARNING: config: `executor.typesafe:` block is ignored — move it to the top-level `typesafe:` key")
	}
}

// liftTopLevelAutopilot detects a documented-but-misplaced top-level
// `autopilot:` block (GH-5251). yaml.Unmarshal into Config silently drops
// it because Config has no top-level Autopilot field — the only field that
// binds is orchestrator.autopilot. A probe-decode into a throwaway struct
// with both shapes tells us whether a top-level block is present and
// whether orchestrator.autopilot was also explicitly set in the same file.
//
// The top-level block is probed as a raw yaml.Node rather than decoded
// straight into *autopilot.Config: decoding into a fresh pointer produces a
// zero-value struct populated only with the keys the file happens to set,
// discarding every default DefaultConfig() would otherwise seed (GH-5255).
// Instead, once presence is confirmed, node.Decode is applied directly onto
// config.Orchestrator.Autopilot — already populated by DefaultConfig() and,
// in the nested-only case, further merged by the main Unmarshal above — so
// yaml.v3 merges just the keys present in the top-level block onto that
// struct and leaves every unset key at its default, matching the nested
// path byte-for-byte.
//
//   - Top-level only: lift it into orchestrator.autopilot so the documented
//     snippets (configs/pilot.example.yaml, docs/content/features/autopilot.mdx)
//     work when copy-pasted verbatim, and warn so the user fixes the nesting.
//   - Both present: the main Unmarshal above already merged the nested block
//     into config.Orchestrator.Autopilot correctly; warn that the top-level
//     duplicate is being ignored rather than silently overwriting it.
//   - Neither/nested-only: nothing to do.
func liftTopLevelAutopilot(expanded string, config *Config) error {
	var probe struct {
		Autopilot    yaml.Node `yaml:"autopilot"`
		Orchestrator struct {
			Autopilot *autopilot.Config `yaml:"autopilot"`
		} `yaml:"orchestrator"`
	}
	if err := yaml.Unmarshal([]byte(expanded), &probe); err != nil {
		return err
	}
	if probe.Autopilot.IsZero() {
		return nil
	}
	if probe.Orchestrator.Autopilot != nil {
		log.Printf("WARNING: config: top-level `autopilot:` block is ignored because orchestrator.autopilot is also set in this file — remove the top-level block or merge its keys into orchestrator.autopilot")
		return nil
	}
	log.Printf("DEPRECATED: config: top-level `autopilot:` block found — nest it under orchestrator.autopilot instead (see configs/pilot.example.yaml); loading it for now")
	if config.Orchestrator == nil {
		config.Orchestrator = &OrchestratorConfig{}
	}
	if config.Orchestrator.Autopilot == nil {
		config.Orchestrator.Autopilot = autopilot.DefaultConfig()
	}
	if err := probe.Autopilot.Decode(config.Orchestrator.Autopilot); err != nil {
		return err
	}
	return nil
}

// applyLedgerStalenessThreshold wires config.Ledger.StalenessWarnAfter
// (ledger.staleness_warn_after in YAML) into the memory package's
// staleness-banner check (GH-4569). A non-positive value is ignored by
// SetStalenessThreshold, leaving memory.DefaultStalenessWarnAfter in
// effect.
func applyLedgerStalenessThreshold(config *Config) {
	if config.Ledger != nil {
		memory.SetStalenessThreshold(config.Ledger.StalenessWarnAfter)
	}
}

// hostedEnvVar gates hosted mode (SaaS S0.7, GH-4274): a control-plane-
// managed instance where config.yaml is rendered externally (secrets are
// ${VAR} references resolved from a tmpfs env file) and must never be
// overwritten by this binary. See pilot-console .agent/system/saas-fleet-design.md §4.
const hostedEnvVar = "PILOT_HOSTED"

// IsHosted reports whether Pilot is running in hosted mode (PILOT_HOSTED=1).
// Re-read from the environment on every call rather than cached at process
// init, so tests can toggle it with t.Setenv; in production the env var is
// fixed for the life of the process, so this is effectively "read once at
// startup" in practice.
func IsHosted() bool {
	return os.Getenv(hostedEnvVar) == "1"
}

// AssertHostedInvariants enforces the hard invariants of the hosted profile
// (PILOT_HOSTED=1, SaaS S0.7). Hosted ingress is terminated by the platform,
// so a config that enables a local tunnel is a misconfiguration and fails
// loud at boot. upgrade.auto_hot_upgrade is deliberately NOT an invariant
// (GH-5651): no control-plane rollout exists, so the daemon self-upgrades to
// track the release train. No-op when hosted mode is off.
func (c *Config) AssertHostedInvariants() error {
	if !IsHosted() {
		return nil
	}
	if c.Tunnel != nil && c.Tunnel.Enabled {
		return fmt.Errorf("config: PILOT_HOSTED=1 requires tunnel.enabled=false (hosted ingress is terminated by the platform, not a tunnel running inside the instance)")
	}
	return nil
}

// Save writes the configuration to a YAML file at the given path.
// It creates the parent directory if it does not exist.
//
// PILOT_HOSTED=1 (SaaS S0.7): hosted instances run against a config.yaml
// rendered by a control plane, where secrets are ${VAR} references resolved
// from a tmpfs env file at Load time. Round-tripping the expanded in-memory
// Config back to config.yaml would write live secrets onto the mounted
// volume — see pilot-console .agent/system/saas-fleet-design.md §4. In hosted mode Save
// becomes a no-op, logged at WARN with the calling file:line so any flow
// that still attempts a write is visible.
//
// TASK-290: file mode is 0600 and parent dir is 0700 because the config
// contains GitHub PAT, Linear API key, Slack bot token, and (optionally)
// Anthropic API key — none of which should be world- or group-readable.
// If a config already exists on disk with looser perms, this Save call will
// tighten them on the next write (existing 0644 files are rewritten 0600).
func Save(config *Config, path string) error {
	if IsHosted() {
		caller := "unknown"
		if _, file, line, ok := runtime.Caller(1); ok {
			caller = fmt.Sprintf("%s:%d", file, line)
		}
		log.Printf("WARN: config: PILOT_HOSTED=1 — Save(%s) suppressed, called from %s", path, caller)
		return nil
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return fmt.Errorf("failed to create config directory: %w", err)
	}

	// If the directory already existed with looser perms (e.g. an older
	// install left ~/.pilot at 0755), tighten it. Ignore errors — best effort.
	_ = os.Chmod(dir, 0700)

	data, err := yaml.Marshal(config)
	if err != nil {
		return fmt.Errorf("failed to marshal config: %w", err)
	}

	if err := os.WriteFile(path, data, 0600); err != nil {
		return fmt.Errorf("failed to write config: %w", err)
	}

	// os.WriteFile does NOT change permissions of an existing file — it only
	// applies the mode on create. Explicit Chmod ensures we tighten perms even
	// when a previous version of Pilot left the file at 0644 on disk.
	if err := os.Chmod(path, 0600); err != nil {
		return fmt.Errorf("failed to chmod config to 0600: %w", err)
	}

	return nil
}

// DefaultConfigPath returns the default configuration file path (~/.pilot/config.yaml).
func DefaultConfigPath() string {
	homeDir, _ := os.UserHomeDir()
	return filepath.Join(homeDir, ".pilot", "config.yaml")
}

// Reload re-reads configuration from the given path and updates the receiver in-place.
// This is useful for hot-reloading config without process restart (e.g., on SIGHUP).
// GH-879: Added to support config reload after hot upgrade.
func (c *Config) Reload(path string) error {
	newCfg, err := Load(path)
	if err != nil {
		return fmt.Errorf("failed to reload config: %w", err)
	}

	// Update all fields in-place
	*c = *newCfg

	return nil
}

// expandPath expands ~ to home directory
func expandPath(path string) string {
	if strings.HasPrefix(path, "~") {
		homeDir, _ := os.UserHomeDir()
		return filepath.Join(homeDir, path[1:])
	}
	return path
}

// validEffortLevels are the effort levels supported by Claude Code CLI.
var validEffortLevels = map[string]bool{
	"low":    true,
	"medium": true,
	"high":   true,
	"max":    true,
	"":       true, // Empty uses default
}

// validReleasePublishValues are the accepted values for release.publish,
// checked at the global, per-environment, and per-project overlay levels
// (GH-3930).
var validReleasePublishValues = map[string]bool{
	"workflow": true,
	"api":      true,
	"tag_only": true,
	"":         true, // Empty inherits the default (workflow)
}

// validReleaseTriggerValues are the accepted values for release.trigger,
// checked at the global, per-environment, and per-project overlay levels
// (GH-3989).
var validReleaseTriggerValues = map[string]bool{
	"":               true, // Empty inherits the default (on_merge)
	"on_merge":       true,
	"manual":         true,
	"on_scope_close": true,
	"on_schedule":    true,
}

// validateReleaseTriggerFields validates the trigger enum and, when trigger
// is "on_schedule", that schedule is present and parses as a robfig/cron/v3
// standard (5-field: minute hour dom month dow) cron expression; when
// schedule_timezone is set, it must be a loadable IANA location. pathPrefix
// identifies the release block in the returned error (e.g.
// "orchestrator.autopilot.release"). Shared by the global, per-environment,
// and per-project-overlay release blocks (GH-3989).
func validateReleaseTriggerFields(pathPrefix, trigger, schedule, timezone string) error {
	if !validReleaseTriggerValues[trigger] {
		return fmt.Errorf("%s.trigger must be \"\", \"on_merge\", \"manual\", \"on_scope_close\", or \"on_schedule\", got %q", pathPrefix, trigger)
	}
	if trigger == "on_schedule" {
		if schedule == "" {
			return fmt.Errorf("%s.schedule is required when trigger is \"on_schedule\"", pathPrefix)
		}
		if _, err := cron.ParseStandard(schedule); err != nil {
			return fmt.Errorf("%s.schedule %q is not a valid cron expression: %w", pathPrefix, schedule, err)
		}
	}
	if timezone != "" {
		if _, err := time.LoadLocation(timezone); err != nil {
			return fmt.Errorf("%s.schedule_timezone %q is invalid: %w", pathPrefix, timezone, err)
		}
	}
	return nil
}

// validateUsageLimitPause checks executor.usage_limit_pause (GH-5862): durations
// must not be negative, the fallback pause cannot exceed the max pause that
// caps it, and fallback is pause or api_key (the latter needs a billing key
// source to switch to).
func validateUsageLimitPause(p *executor.UsageLimitPauseConfig, b *executor.BillingConfig) error {
	if p == nil {
		return nil
	}
	if p.MaxPause < 0 {
		return fmt.Errorf("invalid executor.usage_limit_pause.max_pause: %s (must be >= 0; 0 = default %s)", p.MaxPause, executor.DefaultUsageLimitMaxPause)
	}
	if p.FallbackPause < 0 {
		return fmt.Errorf("invalid executor.usage_limit_pause.fallback_pause: %s (must be >= 0; 0 = default %s)", p.FallbackPause, executor.DefaultUsageLimitFallbackPause)
	}
	if p.EffectiveFallbackPause() > p.EffectiveMaxPause() {
		return fmt.Errorf("invalid executor.usage_limit_pause: fallback_pause %s exceeds max_pause %s", p.EffectiveFallbackPause(), p.EffectiveMaxPause())
	}
	switch p.Fallback {
	case "", executor.UsageLimitFallbackPause:
	case executor.UsageLimitFallbackAPIKey:
		if b == nil || (b.APIKeyCommand == "" && b.APIKeyEnv == "") {
			return fmt.Errorf("invalid executor.usage_limit_pause.fallback: api_key needs api_key_command or api_key_env in executor.claude_code.billing")
		}
	default:
		return fmt.Errorf("invalid executor.usage_limit_pause.fallback: %q (accepted values: %s, %s)", p.Fallback, executor.UsageLimitFallbackPause, executor.UsageLimitFallbackAPIKey)
	}
	return nil
}

// validateBilling checks executor.claude_code.billing (GH-6016): the mode must
// be subscription, api_key or empty (empty = inherit the daemon environment), and api_key mode needs
// exactly one of api_key_command and api_key_env.
func validateBilling(b *executor.BillingConfig) error {
	if b == nil {
		return nil
	}
	switch b.Mode {
	case "", executor.BillingModeSubscription:
		return nil
	case executor.BillingModeAPIKey:
	default:
		return fmt.Errorf("invalid executor.claude_code.billing.mode: %q (must be subscription, api_key or empty)", b.Mode)
	}
	switch {
	case b.APIKeyCommand != "" && b.APIKeyEnv != "":
		return fmt.Errorf("invalid executor.claude_code.billing: set exactly one of api_key_command and api_key_env, not both")
	case b.APIKeyCommand == "" && b.APIKeyEnv == "":
		return fmt.Errorf("invalid executor.claude_code.billing: mode api_key requires one of api_key_command or api_key_env")
	}
	return nil
}

// validatePrePRReview checks executor.pre_pr_review (TASK-620): the mode must
// be one of off, shadow, enforce (empty = off), on_unfixed one of hold, open_pr
// (empty = hold) and the durations and counts
// must not be negative (0 = default).
func validatePrePRReview(p *executor.PrePRReviewConfig) error {
	if p == nil {
		return nil
	}
	switch p.Mode {
	case "", executor.PrePRReviewModeOff, executor.PrePRReviewModeShadow, executor.PrePRReviewModeEnforce:
	default:
		return fmt.Errorf("invalid executor.pre_pr_review.mode: %q (must be off, shadow or enforce)", p.Mode)
	}
	switch p.OnUnfixed {
	case "", executor.PrePRReviewOnUnfixedHold, executor.PrePRReviewOnUnfixedOpenPR:
	default:
		return fmt.Errorf("invalid executor.pre_pr_review.on_unfixed: %q (must be %s or %s)", p.OnUnfixed, executor.PrePRReviewOnUnfixedHold, executor.PrePRReviewOnUnfixedOpenPR)
	}
	if p.Timeout < 0 {
		return fmt.Errorf("invalid executor.pre_pr_review.timeout: %s (must be >= 0; 0 = default)", p.Timeout)
	}
	if p.FixTimeout < 0 {
		return fmt.Errorf("invalid executor.pre_pr_review.fix_timeout: %s (must be >= 0; 0 = default)", p.FixTimeout)
	}
	if p.RegateTimeout != 0 && p.RegateTimeout < time.Minute {
		return fmt.Errorf("invalid executor.pre_pr_review.regate_timeout: %s (must be >= 1m; 0 = default of 20m)", p.RegateTimeout)
	}
	if p.MaxFixRounds < 0 {
		return fmt.Errorf("invalid executor.pre_pr_review.max_fix_rounds: %d (must be >= 0; 0 = default)", p.MaxFixRounds)
	}
	if p.MaxDiffChars < 0 {
		return fmt.Errorf("invalid executor.pre_pr_review.max_diff_chars: %d (must be >= 0; 0 = reviewer default)", p.MaxDiffChars)
	}
	if p.Passes < 0 || p.Passes > 2 {
		return fmt.Errorf("invalid executor.pre_pr_review.passes: %d (must be 1 or 2; 0 = default of 1)", p.Passes)
	}
	return nil
}

// validateDailyTicketCapTimezone checks executor.daily_ticket_cap_timezone.
// Empty means UTC. "Local" is rejected even though time.LoadLocation accepts
// it: the cap's day boundary must not depend on the host's timezone.
func validateDailyTicketCapTimezone(name string) error {
	if name == "" {
		return nil
	}
	if strings.EqualFold(name, "local") {
		return fmt.Errorf("invalid executor.daily_ticket_cap_timezone: %q (use an explicit IANA name such as \"UTC\" or \"Europe/Berlin\")", name)
	}
	if _, err := time.LoadLocation(name); err != nil {
		return fmt.Errorf("invalid executor.daily_ticket_cap_timezone: %q (%w)", name, err)
	}
	return nil
}

// validateWeeklyDay checks orchestrator.daily_brief.weekly_day: empty or a
// weekday name.
func validateWeeklyDay(day string) error {
	switch strings.ToLower(strings.TrimSpace(day)) {
	case "", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday":
		return nil
	}
	return fmt.Errorf("invalid orchestrator.daily_brief.weekly_day: %q (use a weekday name such as \"monday\")", day)
}

// Validate checks the configuration for errors and returns an error if invalid.
// It validates required fields, port ranges, authentication settings, and routing config.
func (c *Config) Validate() error {
	if c.Gateway == nil {
		return fmt.Errorf("gateway configuration is required")
	}
	if c.Gateway.Port < 1 || c.Gateway.Port > 65535 {
		return fmt.Errorf("invalid gateway port: %d", c.Gateway.Port)
	}
	// GH-7052: a control token needs the type api-token and a read token,
	// and must differ from the read token. Checked before the empty-token
	// check below so a control token with no token names its own key. No
	// error text holds a token value.
	if c.Auth != nil && c.Auth.ControlToken != "" {
		switch {
		case c.Auth.Type != gateway.AuthTypeAPIToken:
			return fmt.Errorf("auth.control_token needs auth.type %s, got %q", gateway.AuthTypeAPIToken, c.Auth.Type)
		case c.Auth.Token == "":
			return fmt.Errorf("auth.control_token needs auth.token to be set")
		case c.Auth.ControlToken == c.Auth.Token:
			return fmt.Errorf("auth.control_token must differ from auth.token")
		case strings.TrimSpace(c.Auth.ControlToken) != c.Auth.ControlToken:
			// GH-7082: a client trims the value it sends, so such a token
			// opens routes that no client can pass.
			return fmt.Errorf("auth.control_token has a space at its start or end")
		}
	}
	// GH-7083: a write token needs the type api-token and a read token, and
	// must differ from the read token and the control token. Empty, or
	// spaces only, is valid and means off: an unset ${NAME} expands to "".
	// No error text holds a token value.
	if c.Auth != nil && strings.TrimSpace(c.Auth.WriteToken) != "" {
		switch {
		case c.Auth.Type != gateway.AuthTypeAPIToken:
			return fmt.Errorf("auth.write_token needs auth.type %s, got %q", gateway.AuthTypeAPIToken, c.Auth.Type)
		case c.Auth.Token == "":
			return fmt.Errorf("auth.write_token needs auth.token to be set")
		case c.Auth.WriteToken == c.Auth.Token:
			return fmt.Errorf("auth.write_token must differ from auth.token")
		case c.Auth.ControlToken != "" && c.Auth.WriteToken == c.Auth.ControlToken:
			return fmt.Errorf("auth.write_token must differ from auth.control_token")
		case strings.TrimSpace(c.Auth.WriteToken) != c.Auth.WriteToken:
			// A client trims the value it sends, so such a token closes
			// routes that no client can pass.
			return fmt.Errorf("auth.write_token has a space at its start or end")
		}
	}
	if c.Auth != nil && c.Auth.Type == gateway.AuthTypeAPIToken && c.Auth.Token == "" {
		return fmt.Errorf("API token is required when auth type is api-token")
	}

	// GH-914: Validate effort routing if enabled
	if c.Executor != nil && c.Executor.EffortRouting != nil && c.Executor.EffortRouting.Enabled {
		levels := map[string]string{
			"trivial": c.Executor.EffortRouting.Trivial,
			"simple":  c.Executor.EffortRouting.Simple,
			"medium":  c.Executor.EffortRouting.Medium,
			"complex": c.Executor.EffortRouting.Complex,
		}
		for name, value := range levels {
			normalized := strings.ToLower(strings.TrimSpace(value))
			if !validEffortLevels[normalized] {
				return fmt.Errorf("invalid effort_routing.%s: %q (must be low, medium, high, or max)", name, value)
			}
		}
	}

	// GH-5806: daily ticket cap — negative caps and unusable timezones fail at load.
	if c.Executor != nil {
		if c.Executor.DailyTicketCap < 0 {
			return fmt.Errorf("invalid executor.daily_ticket_cap: %d (must be >= 0; 0 = unlimited)", c.Executor.DailyTicketCap)
		}
		if err := validateDailyTicketCapTimezone(c.Executor.DailyTicketCapTimezone); err != nil {
			return err
		}
		var billing *executor.BillingConfig
		if c.Executor.ClaudeCode != nil {
			billing = c.Executor.ClaudeCode.Billing
		}
		if err := validateUsageLimitPause(c.Executor.UsageLimitPause, billing); err != nil {
			return err
		}
		if err := validatePrePRReview(c.Executor.PrePRReview); err != nil {
			return err
		}
		if c.Executor.ClaudeCode != nil {
			if err := validateBilling(c.Executor.ClaudeCode.Billing); err != nil {
				return err
			}
		}
		// GH-5867: 0 = default (15m); negative is a config mistake.
		if c.Executor.AcceptanceEvidenceBudget < 0 {
			return fmt.Errorf("invalid executor.acceptance_evidence_budget: %s (must be >= 0; 0 = default %s)", c.Executor.AcceptanceEvidenceBudget, c.Executor.EffectiveAcceptanceEvidenceBudget())
		}
	}

	if c.Orchestrator != nil && c.Orchestrator.DailyBrief != nil {
		if err := validateWeeklyDay(c.Orchestrator.DailyBrief.WeeklyDay); err != nil {
			return err
		}
	}

	// Validate default project exists if specified
	if c.DefaultProject != "" && len(c.Projects) > 0 {
		found := false
		for _, p := range c.Projects {
			if p.Name == c.DefaultProject {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("default_project %q not found in projects list", c.DefaultProject)
		}
	}

	// GH-1124: Validate bounds and orchestrator configuration
	if c.Orchestrator != nil {
		// Validate max_concurrent >= 1
		if c.Orchestrator.MaxConcurrent < 1 {
			return fmt.Errorf("orchestrator.max_concurrent must be >= 1, got %d", c.Orchestrator.MaxConcurrent)
		}

		// GH-6958: default_max_concurrent_runs is 0 (unset), 1, 2 or 3.
		if n := c.Orchestrator.DefaultMaxConcurrentRuns; n < 0 || n > maxProjectConcurrentRuns {
			return fmt.Errorf("orchestrator.default_max_concurrent_runs must be 0 (unset), 1, 2 or 3, got %d", n)
		}

		// Validate execution mode
		if c.Orchestrator.Execution != nil {
			validModes := map[string]bool{"sequential": true, "parallel": true, "auto": true}
			if !validModes[c.Orchestrator.Execution.Mode] {
				return fmt.Errorf("orchestrator.execution.mode must be 'sequential', 'parallel', or 'auto', got %q", c.Orchestrator.Execution.Mode)
			}
		}

		// GH-3930: Validate release.publish enum on the global release block
		// and on every per-environment release block.
		// GH-3989: Validate release.trigger + schedule/schedule_timezone
		// alongside publish, at the same three levels.
		if c.Orchestrator.Autopilot != nil {
			// GH-4546: Validate default_environment resolves to a real
			// environment instead of silently falling back at runtime.
			if err := c.Orchestrator.Autopilot.Validate(); err != nil {
				return fmt.Errorf("orchestrator.autopilot: %w", err)
			}

			// GH-5861: post-merge reviewer knobs.
			if pmr := c.Orchestrator.Autopilot.PostMergeReview; pmr != nil {
				if pmr.DailyCap < 0 {
					return fmt.Errorf("orchestrator.autopilot.post_merge_review.daily_cap must be >= 0 (0 uses the default of %d), got %d", autopilot.DefaultPostMergeReviewDailyCap, pmr.DailyCap)
				}
				if pmr.Timeout < 0 {
					return fmt.Errorf("orchestrator.autopilot.post_merge_review.timeout must be >= 0, got %s", pmr.Timeout)
				}
				if pmr.MaxDiffChars < 0 {
					return fmt.Errorf("orchestrator.autopilot.post_merge_review.max_diff_chars must be >= 0 (0 uses the default of %d), got %d", executor.DefaultPostMergeReviewMaxDiffChars, pmr.MaxDiffChars)
				}
				if pmr.MinorIssueDailyCap < 0 {
					return fmt.Errorf("orchestrator.autopilot.post_merge_review.minor_issue_daily_cap must be >= 0 (0 uses the default of %d), got %d", autopilot.DefaultPostMergeMinorIssueDailyCap, pmr.MinorIssueDailyCap)
				}
				if pmr.SampleRate < 0 {
					return fmt.Errorf("orchestrator.autopilot.post_merge_review.sample_rate must be >= 0 (0 or 1 reviews every PR), got %d", pmr.SampleRate)
				}
				if pmr.Passes < 0 || pmr.Passes > 2 {
					return fmt.Errorf("orchestrator.autopilot.post_merge_review.passes must be 1 or 2 (0 uses the default of 1), got %d", pmr.Passes)
				}
			}

			if release := c.Orchestrator.Autopilot.Release; release != nil {
				if !validReleasePublishValues[release.Publish] {
					return fmt.Errorf("orchestrator.autopilot.release.publish must be \"workflow\", \"api\", or \"tag_only\", got %q", release.Publish)
				}
				if err := validateReleaseTriggerFields("orchestrator.autopilot.release", release.Trigger, release.Schedule, release.ScheduleTimezone); err != nil {
					return err
				}
			}
			for envName, env := range c.Orchestrator.Autopilot.Environments {
				if env == nil || env.Release == nil {
					continue
				}
				if !validReleasePublishValues[env.Release.Publish] {
					return fmt.Errorf("orchestrator.autopilot.environments[%s].release.publish must be \"workflow\", \"api\", or \"tag_only\", got %q", envName, env.Release.Publish)
				}
				envPath := fmt.Sprintf("orchestrator.autopilot.environments[%s].release", envName)
				if err := validateReleaseTriggerFields(envPath, env.Release.Trigger, env.Release.Schedule, env.Release.ScheduleTimezone); err != nil {
					return err
				}
			}
		}
	}

	// GH-3930: Validate release.publish enum on each project's release overlay.
	// GH-3989: Validate release.trigger + schedule/schedule_timezone alongside.
	for i, p := range c.Projects {
		if p == nil || p.Release == nil {
			continue
		}
		if !validReleasePublishValues[p.Release.Publish] {
			return fmt.Errorf("projects[%d].release.publish must be \"workflow\", \"api\", or \"tag_only\", got %q", i, p.Release.Publish)
		}
		projectPath := fmt.Sprintf("projects[%d].release", i)
		if err := validateReleaseTriggerFields(projectPath, p.Release.Trigger, p.Release.Schedule, p.Release.ScheduleTimezone); err != nil {
			return err
		}
	}

	// GH-4774: Validate approval.approval_source on each project's approval
	// overlay against the canonical vocabulary exported by the approval
	// package (TASK-459 Phase 4 task 2 — approval.ApprovalSourceValues is
	// the single source of truth, no longer duplicated here).
	for i, p := range c.Projects {
		if p == nil || p.Approval == nil || p.Approval.ApprovalSource == nil {
			continue
		}
		source := string(*p.Approval.ApprovalSource)
		if !approval.ApprovalSourceValues[source] {
			return fmt.Errorf("projects[%d].approval.approval_source must be \"telegram\", \"slack\", \"github-review\", or \"console\", got %q", i, source)
		}
	}

	// GH-5753: per-channel / per-project approver lists.
	if err := c.validateApprovers(); err != nil {
		return err
	}

	// GH-5010: Validate each project's contract_dependencies entries.
	for i, p := range c.Projects {
		if p == nil {
			continue
		}
		for j := range p.ContractDependencies {
			if err := p.ContractDependencies[j].Validate(); err != nil {
				return fmt.Errorf("projects[%d].contract_dependencies[%d]: %w", i, j, err)
			}
		}
	}

	// GH-5583: Validate each project's gitlab block.
	if err := c.validateProjectGitLab(); err != nil {
		return err
	}

	// GH-6707: Validate each project's plane block.
	if err := c.validateProjectPlane(); err != nil {
		return err
	}

	// GH-6806: Validate each project's max_concurrent_runs.
	if err := c.validateProjectMaxConcurrentRuns(); err != nil {
		return err
	}

	// Validate quality on_failure max_retries in [0, 10]
	if c.Quality != nil && (c.Quality.OnFailure.MaxRetries < 0 || c.Quality.OnFailure.MaxRetries > 10) {
		return fmt.Errorf("quality.on_failure.max_retries must be in range [0, 10], got %d", c.Quality.OnFailure.MaxRetries)
	}

	// Validate budget daily_limit > 0 when budget is enabled
	if c.Budget != nil && c.Budget.Enabled && c.Budget.DailyLimit <= 0 {
		return fmt.Errorf("budget.daily_limit must be > 0 when budget is enabled, got %g", c.Budget.DailyLimit)
	}

	// Validate budget.scope (empty means all)
	if c.Budget != nil {
		switch c.Budget.Scope {
		case "", budget.ScopeAll, budget.ScopeAPIKey:
		default:
			return fmt.Errorf("budget.scope must be %q or %q, got %q", budget.ScopeAll, budget.ScopeAPIKey, c.Budget.Scope)
		}
	}

	// GH-4735: Validate dashboard.stats_window_days >= 1
	if c.Dashboard != nil && c.Dashboard.StatsWindowDays < 1 {
		return fmt.Errorf("dashboard.stats_window_days must be >= 1, got %d", c.Dashboard.StatsWindowDays)
	}

	// GH-4743: Validate adapters.github.app eagerly — a partial GitHub App
	// block (e.g. app_id set but private_key_path omitted) must fail at
	// Load() time naming the missing field.
	if c.Adapters != nil && c.Adapters.GitHub != nil {
		if err := c.Adapters.GitHub.App.Validate(); err != nil {
			return fmt.Errorf("adapters.github.app: %w", err)
		}
		if err := c.validateGitHubTokenFile(); err != nil {
			return err
		}
	}

	return nil
}

// validateGitHubTokenFile checks adapters.github.token_file and
// adapters.github.read_token_dir (GH-7325). A token beside token_file is no
// error: the file wins, because the example config sets token from
// GITHUB_TOKEN. The caller checks that the GitHub block is not nil.
func (c *Config) validateGitHubTokenFile() error {
	gh := c.Adapters.GitHub
	if gh.TokenFile != "" && !filepath.IsAbs(gh.TokenFile) {
		return fmt.Errorf("adapters.github.token_file must be an absolute path, got %q", gh.TokenFile)
	}
	if gh.ReadTokenDir != "" && !filepath.IsAbs(gh.ReadTokenDir) {
		return fmt.Errorf("adapters.github.read_token_dir must be an absolute path, got %q", gh.ReadTokenDir)
	}
	if gh.TokenFile == "" {
		if gh.ReadTokenDir != "" {
			return fmt.Errorf("adapters.github.read_token_dir needs adapters.github.token_file to be set")
		}
		return nil
	}
	if gh.App != nil {
		return fmt.Errorf("adapters.github.token_file and adapters.github.app are both set: use one of them")
	}
	// Only the claude-code backend starts the agent as run_as_user, so with
	// another backend the key protects nothing.
	if c.Executor == nil || c.Executor.ClaudeCode == nil || strings.TrimSpace(c.Executor.ClaudeCode.RunAsUser) == "" ||
		(c.Executor.Type != "" && c.Executor.Type != executor.BackendTypeClaudeCode) {
		return fmt.Errorf("adapters.github.token_file needs executor.claude_code.run_as_user to be set and executor.type %q: an agent with the user of the daemon can read the file", executor.BackendTypeClaudeCode)
	}
	return nil
}

// GatewayURL is the address at which a program on this machine calls the
// gateway of the config: pilot mcp, pilot billing-mode, pilot status and the
// desktop app. A host that is an unspecified address (0.0.0.0, ::, or empty)
// is a bind address of the daemon, not an address to call: it is replaced by
// 127.0.0.1, the daemon on this machine (GH-7082). With no gateway block it is
// the default address.
func (c *Config) GatewayURL() string {
	if c.Gateway == nil {
		return "http://127.0.0.1:9090"
	}
	host := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(c.Gateway.Host), "["), "]")
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	return "http://" + net.JoinHostPort(host, strconv.Itoa(c.Gateway.Port))
}

// GatewayAuthConfig returns the *gateway.AuthConfig to enforce on the gateway's
// /api/v1 routes, or nil when bearer auth should stay disabled.
//
// GH-4784: c.Auth is bound from YAML (`auth:`) and DefaultConfig seeds it with
// AuthTypeClaudeCode so Validate's api-token check has something to inspect,
// but that default must NOT itself start gatekeeping /api/v1 — only an
// explicitly configured api-token with a non-empty token does. Production
// construction sites (gateway mode in internal/pilot/pilot.go, polling mode
// in cmd/pilot/main.go) MUST call this — and only this — to decide whether to
// build via gateway.NewServerWithAuth, so an empty/default token reproduces
// today's fully-open behavior (loopback bind is the only mitigant) exactly.
func (c *Config) GatewayAuthConfig() *gateway.AuthConfig {
	if c.Auth == nil || c.Auth.Type != gateway.AuthTypeAPIToken || c.Auth.Token == "" {
		return nil
	}
	return c.Auth
}

// GatewayControlToken returns the token that opens the control routes of
// the gateway under /api/v1/control/ (GH-7052), or "" and the reason for the
// log when the routes must stay off. The reason never holds a token.
//
// The token is returned only when all hold: GatewayAuthConfig is not nil
// (type api-token with a token), auth.control_token is set, differs from
// auth.token and has no space at its start or end (GH-7082), and
// executor.claude_code.run_as_user is set. Without run_as_user the agent runs with the
// uid of the daemon, can read the config file with each token, and no
// firewall rule closes the gateway port for it — so no control route may
// exist. Like GatewayAuthConfig, this is the only gate both start sites use
// (through NewGatewayServer); a Validate check alone opens nothing.
func (c *Config) GatewayControlToken() (token, reason string) {
	switch {
	case c.Auth == nil || c.Auth.ControlToken == "":
		return "", "no control token"
	case c.Auth.Type != gateway.AuthTypeAPIToken:
		return "", "auth type is not " + string(gateway.AuthTypeAPIToken)
	case c.Auth.Token == "":
		return "", gateway.ControlOffNoReadToken
	// GH-7082: the rules of Validate hold here too, as this is the gate that
	// opens the routes.
	case c.Auth.ControlToken == c.Auth.Token:
		return "", gateway.ControlOffEqualsReadToken
	case strings.TrimSpace(c.Auth.ControlToken) != c.Auth.ControlToken:
		return "", gateway.ControlOffSpace
	case c.Executor == nil || c.Executor.ClaudeCode == nil || strings.TrimSpace(c.Executor.ClaudeCode.RunAsUser) == "":
		return "", "no run_as_user"
	}
	return c.Auth.ControlToken, ""
}

// GatewayWriteToken returns the write token that guards the routes of
// /api/v1/ that change state (GH-7083), or "" when the gate stays off.
//
// The token is returned only when GatewayAuthConfig is not nil (type
// api-token with a token) and auth.write_token is not empty after a trim:
// an empty value is "not set", as the loader expands an unset ${NAME} to
// "". Like GatewayControlToken, this is the gate both start sites use
// (through NewGatewayServer), so the rules of Validate hold here too: a
// write token equal to the read token or to the control token gives "" and
// one Warn line with no token value.
func (c *Config) GatewayWriteToken() string {
	auth := c.GatewayAuthConfig()
	if auth == nil || strings.TrimSpace(auth.WriteToken) == "" {
		return ""
	}
	switch {
	case auth.WriteToken == auth.Token:
		slog.Warn("write token is off: auth.write_token equals auth.token")
		return ""
	case auth.ControlToken != "" && auth.WriteToken == auth.ControlToken:
		slog.Warn("write token is off: auth.write_token equals auth.control_token")
		return ""
	}
	return auth.WriteToken
}

// NewGatewayServer builds the gateway server of the daemon from gwCfg: the
// read auth of GatewayAuthConfig, the control token of GatewayControlToken
// and the write token of GatewayWriteToken, set before any route is
// registered. Both start sites (gateway mode in internal/pilot/pilot.go,
// polling mode in cmd/pilot/main.go) call it, so the two cannot drift.
func (c *Config) NewGatewayServer(gwCfg *gateway.Config) *gateway.Server {
	server := gateway.NewServerWithAuth(gwCfg, c.GatewayAuthConfig())
	server.SetControlToken(c.GatewayControlToken())
	server.SetWriteToken(c.GatewayWriteToken())
	return server
}

// CheckDeprecations logs warnings for deprecated configuration fields.
// Call this after loading configuration to inform users of deprecated settings.
// Returns a slice of deprecation warnings for testing purposes.
func (c *Config) CheckDeprecations() []string {
	var warnings []string

	// Check DailyBrief.Time (deprecated in favor of Schedule)
	if c.Orchestrator != nil && c.Orchestrator.DailyBrief != nil {
		if c.Orchestrator.DailyBrief.Time != "" {
			msg := "config: orchestrator.daily_brief.time is deprecated, use schedule (cron syntax) instead"
			log.Printf("DEPRECATED: %s", msg)
			warnings = append(warnings, msg)
		}
	}

	// Check GitHub.UseSDKPoller (M7 4d.6, GH-4171): the in-tree GitHub poller
	// fallback is gone (GH-4170) — the SDK poller now runs unconditionally
	// whenever the GitHub adapter is enabled, so this flag is parsed for
	// backward compatibility only and has no effect either way.
	// Decision (GH-4206): only warn when the field is explicitly set to true —
	// the YAML type is a plain bool so false is indistinguishable from absent,
	// and warning unconditionally on Enabled nagged every GitHub deployment
	// forever, even configs that never set the field.
	if c.Adapters != nil && c.Adapters.GitHub != nil && c.Adapters.GitHub.Enabled && c.Adapters.GitHub.UseSDKPoller {
		msg := "config: adapters.github.use_sdk_poller is deprecated and ignored — the GitHub adapter always uses the studio-sdk poller now; remove this field from your config"
		log.Printf("DEPRECATED: %s", msg)
		warnings = append(warnings, msg)
	}

	return warnings
}

// GetProject returns the project configuration for a given filesystem path.
// Returns nil if no project is configured for that path.
func (c *Config) GetProject(path string) *ProjectConfig {
	for _, project := range c.Projects {
		if project.Path == path {
			return project
		}
	}
	return nil
}

// GetProjectByName returns the project configuration matching the given name.
// The comparison is case-insensitive. Returns nil if no matching project is found.
func (c *Config) GetProjectByName(name string) *ProjectConfig {
	nameLower := strings.ToLower(name)
	for _, project := range c.Projects {
		if strings.ToLower(project.Name) == nameLower {
			return project
		}
	}
	return nil
}

// GetProjectByLinearID returns the project matching a Linear project UUID.
// Returns nil if no project has a matching linear.project_id configured.
func (c *Config) GetProjectByLinearID(linearProjectID string) *ProjectConfig {
	for _, project := range c.Projects {
		if project.Linear != nil && project.Linear.ProjectID == linearProjectID {
			return project
		}
	}
	return nil
}

// GetProjectByPlaneID returns the project matching a Plane project UUID (GH-6707).
// Returns nil if no project has a matching plane.project_id configured.
func (c *Config) GetProjectByPlaneID(planeProjectID string) *ProjectConfig {
	if planeProjectID == "" {
		return nil
	}
	for _, project := range c.Projects {
		if project != nil && project.Plane != nil && strings.TrimSpace(project.Plane.ProjectID) == planeProjectID {
			return project
		}
	}
	return nil
}

// GetDefaultProject returns the default project configuration.
// It first checks the DefaultProject setting by name, then falls back to the first project.
// Returns nil if no projects are configured.
func (c *Config) GetDefaultProject() *ProjectConfig {
	if c.DefaultProject != "" {
		if proj := c.GetProjectByName(c.DefaultProject); proj != nil {
			return proj
		}
	}
	if len(c.Projects) > 0 {
		return c.Projects[0]
	}
	return nil
}

var (
	telegramApproverRe = regexp.MustCompile(`^(-?[0-9]+|@[A-Za-z0-9_]{3,})$`)
	slackApproverRe    = regexp.MustCompile(`^[UW][A-Z0-9]+$`)
)

// approverLooksValid reports whether id has the shape of a user ID for the
// (normalized) channel. Channels without a known shape always pass.
func approverLooksValid(channel, id string) bool {
	switch approval.NormalizeChannelName(channel) {
	case "telegram":
		return telegramApproverRe.MatchString(id)
	case "slack":
		return slackApproverRe.MatchString(id)
	}
	return true
}

// validateApprovers rejects unknown approvers_by_channel keys (GH-5753) and
// logs a warning for entries whose shape does not match their channel.
func (c *Config) validateApprovers() error {
	warn := func(path, channel string, ids []string) {
		for _, id := range ids {
			if !approverLooksValid(channel, id) {
				log.Printf("config warning: %s entry %q does not look like a %s user ID", path, id, channel)
			}
		}
	}

	if c.Approval != nil {
		stages := map[string]*approval.StageConfig{
			"pre_execution": c.Approval.PreExecution,
			"pre_merge":     c.Approval.PreMerge,
			"post_failure":  c.Approval.PostFailure,
		}
		for name, sc := range stages {
			if sc == nil {
				continue
			}
			for key, ids := range sc.ApproversByChannel {
				if key == "" || !approval.ApprovalSourceValues[key] {
					return fmt.Errorf("approval.%s.approvers_by_channel key must be \"telegram\", \"slack\", \"github-review\", or \"console\", got %q", name, key)
				}
				warn(fmt.Sprintf("approval.%s.approvers_by_channel.%s", name, key), key, ids)
			}
		}
	}

	for i, p := range c.Projects {
		if p == nil || p.Approval == nil || len(p.Approval.Approvers) == 0 {
			continue
		}
		var source autopilot.ApprovalSource
		if p.Approval.ApprovalSource != nil && *p.Approval.ApprovalSource != "" {
			source = *p.Approval.ApprovalSource
		} else if c.Orchestrator != nil && c.Orchestrator.Autopilot != nil {
			source = c.Orchestrator.Autopilot.EffectiveApprovalSource()
		}
		warn(fmt.Sprintf("projects[%d].approval.approvers", i), string(source), p.Approval.Approvers)
	}
	return nil
}
