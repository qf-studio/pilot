package github

import (
	"fmt"
	"time"
)

// Config holds GitHub adapter configuration
type Config struct {
	Enabled           bool                     `yaml:"enabled"`
	Token             string                   `yaml:"token"`          // Personal Access Token or GitHub App token
	WebhookSecret     string                   `yaml:"webhook_secret"` // For HMAC signature verification
	PilotLabel        string                   `yaml:"pilot_label"`
	Repo              string                   `yaml:"repo"`                // Default repo in "owner/repo" format
	ProjectPath       string                   `yaml:"project_path"`        // Required project path - must match repo (GH-386)
	Polling           *PollingConfig           `yaml:"polling"`             // Polling configuration
	StaleLabelCleanup *StaleLabelCleanupConfig `yaml:"stale_label_cleanup"` // Auto-cleanup stale labels
	ProjectBoard      *ProjectBoardConfig      `yaml:"project_board"`       // GitHub Projects V2 board sync
	Approval          *ApprovalConfig          `yaml:"approval"`            // GitHub PR-review approval handler
	UseSDKPoller      bool                     `yaml:"use_sdk_poller"`      // Opt into the studio-sdk GitHub poller (deprecated, GH-4171)
	// App configures GitHub App installation-token auth (GH-4743). When set
	// (and complete — see AppConfig.Validate), the daemon mints its own
	// per-installation token instead of riding the ec2-user gh-CLI OAuth
	// grant (GITHUB_TOKEN), killing the single-point-of-failure and moving
	// off the shared per-user 5000/hr rate pool onto a per-installation one.
	App *AppConfig `yaml:"app"`
	// TokenFile is the absolute path of a file that an external process
	// replaces with a fresh GitHub token (GH-7325); see FileTokenSource for
	// its format. When set it is the only token source: no fallback to App,
	// Token, GITHUB_TOKEN or the gh CLI. It needs
	// executor.claude_code.run_as_user, since an agent with the user of the
	// daemon can read the file.
	TokenFile string `yaml:"token_file"`
	// ReadTokenDir is the absolute path of the directory with the read tokens
	// for the agent user: one file for each repository, owner__name.json in
	// lower case, in the format of TokenFile (GH-7327). It needs TokenFile.
	ReadTokenDir string `yaml:"read_token_dir"`
	// BotLogin is the login that owns the token, as the REST API shows it; for
	// a GitHub App it is the name of the app with the suffix [bot] (GH-7330).
	// GitHub answers 403 to GET /user for the token of an app installation, so
	// Pilot cannot ask for this login. It works with each kind of token; empty
	// means that Pilot asks GitHub.
	//
	// It must not be the login of a person who does not own the token: Pilot
	// takes the pull requests and the reviews of this login for its own, so a
	// retry can replace the branch of this person, and the changes that this
	// person requests in a review are ignored.
	BotLogin string `yaml:"bot_login"`
}

// AppConfig holds GitHub App installation-token auth settings (GH-4743).
// When non-nil, all three fields are required — see Validate.
type AppConfig struct {
	AppID          int64  `yaml:"app_id"`           // GitHub App ID (numeric, from the App's settings page)
	InstallationID int64  `yaml:"installation_id"`  // Installation ID for the org/repos the App is installed on
	PrivateKeyPath string `yaml:"private_key_path"` // Path to the App's PEM private key file
}

// Validate checks that a configured App block has all required fields set.
// A nil receiver (App auth not configured at all) is valid — this only
// rejects a *partial* block, e.g. app_id set but private_key_path omitted,
// so a typo'd config fails eagerly at Load() time naming the missing field
// instead of surfacing as an opaque mint failure on the daemon's first
// GitHub API call.
func (c *AppConfig) Validate() error {
	if c == nil {
		return nil
	}
	if c.AppID <= 0 {
		return fmt.Errorf("app_id is required and must be > 0")
	}
	if c.InstallationID <= 0 {
		return fmt.Errorf("installation_id is required and must be > 0")
	}
	if c.PrivateKeyPath == "" {
		return fmt.Errorf("private_key_path is required")
	}
	return nil
}

// PollingConfig holds GitHub polling settings
type PollingConfig struct {
	Enabled  bool          `yaml:"enabled"`
	Interval time.Duration `yaml:"interval"` // Poll interval (default 30s)
	Label    string        `yaml:"label"`    // Label to watch for (default: pilot)
}

// StaleLabelCleanupConfig holds settings for auto-cleanup of stale pilot labels
type StaleLabelCleanupConfig struct {
	Enabled   bool          `yaml:"enabled"`
	Interval  time.Duration `yaml:"interval"`  // How often to check for stale labels (default: 30m)
	Threshold time.Duration `yaml:"threshold"` // How long before pilot-in-progress is stale (default: 1h)

	// FailedThreshold is how long before pilot-failed or pilot-blocked is stale
	// (default: 24h). pilot-blocked is kept past the threshold when the issue
	// has pilot-needs-human or the latest execution of the task is stalled.
	FailedThreshold time.Duration `yaml:"failed_threshold"`
}

// ProjectBoardConfig configures GitHub Projects V2 board sync.
// When nil or Enabled=false, board sync is skipped.
type ProjectBoardConfig struct {
	Enabled       bool            `yaml:"enabled"`
	ProjectNumber int             `yaml:"project_number"` // Project number from URL
	StatusField   string          `yaml:"status_field"`   // Field name, e.g. "Status"
	Statuses      ProjectStatuses `yaml:"statuses"`
	SourceEnabled bool            `yaml:"source_enabled"` // Pull work FROM the board instead of by label
	SourceStatus  string          `yaml:"source_status"`  // Board column to source issues from (default "Todo")
}

// ProjectStatuses maps Pilot lifecycle events to board column names.
type ProjectStatuses struct {
	InProgress string `yaml:"in_progress"` // e.g. "In Dev"
	Review     string `yaml:"review"`      // e.g. "Ready for Review"
	Done       string `yaml:"done"`        // e.g. "Done"
	Failed     string `yaml:"failed"`      // Optional — e.g. "Blocked"
}

// GetStatuses returns the statuses config, or a zero value if the receiver is nil.
// This enables nil-safe access: cfg.Adapters.GitHub.ProjectBoard.GetStatuses().InProgress
func (c *ProjectBoardConfig) GetStatuses() ProjectStatuses {
	if c == nil {
		return ProjectStatuses{}
	}
	return c.Statuses
}

// DefaultConfig returns default GitHub configuration
func DefaultConfig() *Config {
	return &Config{
		Enabled:    false,
		PilotLabel: "pilot",
		Polling: &PollingConfig{
			Enabled:  false,
			Interval: 30 * time.Second,
			Label:    "pilot",
		},
		StaleLabelCleanup: &StaleLabelCleanupConfig{
			Enabled:         true,
			Interval:        30 * time.Minute,
			Threshold:       1 * time.Hour,
			FailedThreshold: 24 * time.Hour,
		},
	}
}

// ListIssuesOptions holds options for listing issues
type ListIssuesOptions struct {
	Labels []string
	State  string // open, closed, all
	Sort   string // created, updated, comments
	Since  time.Time
}

// Issue states
const (
	StateOpen   = "open"
	StateClosed = "closed"
)

// Label names used by Pilot
const (
	LabelPilot              = "pilot"
	LabelInProgress         = "pilot-in-progress"
	LabelDone               = "pilot-done"
	LabelFailed             = "pilot-failed"
	LabelRetryReady         = "pilot-retry-ready"         // PR closed without merge, issue ready for retry
	LabelTitleRejected      = "pilot-title-rejected"      // GH-2363: title guard escalation; blocks auto-retry until human edits title
	LabelSuperseded         = "pilot-superseded"          // GH-2402: sub-issue auto-closed because parent epic already shipped the work
	LabelBlocked            = "pilot-blocked"             // GH-2402: deterministic failure that won't change between retries (e.g. non-conventional title)
	LabelNeedsClarification = "pilot-needs-clarification" // GH-2768: executor declined task as unactionable; blocks dispatch until label removed
	LabelSpecIncomplete     = "pilot-spec-incomplete"     // GH-2619: issue body too thin to dispatch; first-strike warning
	LabelSkipSpecCheck      = "pilot-skip-spec-check"     // GH-2619: opt-out from spec quality gate (trivial micro-issues)

	// GH-2432: Retry-counter labels persist retry state across `pilot start`
	// restarts (the in-memory retryReadyCount map was lost on restart, letting
	// broken issues consume Opus indefinitely).
	LabelRetry1         = "pilot-retry-1"
	LabelRetry2         = "pilot-retry-2"
	LabelRetryExhausted = "pilot-retry-exhausted"

	// GH-3715: Failed-retry counter labels persist pilot-failed retry state
	// across `pilot start` restarts (the in-memory failedRetryCount map was
	// lost on restart, letting a persistently failing issue retry indefinitely).
	LabelFailedRetry1         = "pilot-failed-retry-1"
	LabelFailedRetry2         = "pilot-failed-retry-2"
	LabelFailedRetryExhausted = "pilot-failed-retry-exhausted"
)

// RetryStateLabels lists the retry-counter labels in escalation order. GH-2432.
var RetryStateLabels = []string{LabelRetry1, LabelRetry2, LabelRetryExhausted}

// FailedRetryStateLabels lists the pilot-failed retry-counter labels in
// escalation order. GH-3715.
var FailedRetryStateLabels = []string{LabelFailedRetry1, LabelFailedRetry2, LabelFailedRetryExhausted}

// Priority mapping from GitHub labels
type Priority int

const (
	PriorityNone   Priority = 0
	PriorityUrgent Priority = 1
	PriorityHigh   Priority = 2
	PriorityMedium Priority = 3
	PriorityLow    Priority = 4
)

// PriorityFromLabel converts a GitHub label to priority
func PriorityFromLabel(label string) Priority {
	switch label {
	case "priority:urgent", "P0":
		return PriorityUrgent
	case "priority:high", "P1":
		return PriorityHigh
	case "priority:medium", "P2":
		return PriorityMedium
	case "priority:low", "P3":
		return PriorityLow
	default:
		return PriorityNone
	}
}

// PriorityName returns the human-readable priority name
func PriorityName(priority Priority) string {
	switch priority {
	case PriorityUrgent:
		return "Urgent"
	case PriorityHigh:
		return "High"
	case PriorityMedium:
		return "Medium"
	case PriorityLow:
		return "Low"
	default:
		return "No Priority"
	}
}

// CommitStatus states
const (
	StatusPending = "pending"
	StatusSuccess = "success"
	StatusFailure = "failure"
	StatusError   = "error"
)

// CommitStatus represents a GitHub commit status
type CommitStatus struct {
	ID          int64  `json:"id,omitempty"`
	State       string `json:"state"`                 // pending, success, failure, error
	TargetURL   string `json:"target_url,omitempty"`  // URL to link to from the status
	Description string `json:"description,omitempty"` // Short description (140 chars max)
	Context     string `json:"context,omitempty"`     // Unique identifier for the status
	CreatedAt   string `json:"created_at,omitempty"`
	UpdatedAt   string `json:"updated_at,omitempty"`
}

// CheckRun conclusion values
const (
	ConclusionSuccess        = "success"
	ConclusionFailure        = "failure"
	ConclusionNeutral        = "neutral"
	ConclusionCancelled      = "cancelled"
	ConclusionTimedOut       = "timed_out"
	ConclusionActionRequired = "action_required"
	ConclusionSkipped        = "skipped"
)

// CheckRun status values
const (
	CheckRunQueued     = "queued"
	CheckRunInProgress = "in_progress"
	CheckRunCompleted  = "completed"
)

// CheckRun represents a GitHub Check Run (Checks API)
type CheckRun struct {
	ID          int64        `json:"id,omitempty"`
	HeadSHA     string       `json:"head_sha"`
	Name        string       `json:"name"`
	Status      string       `json:"status,omitempty"`      // queued, in_progress, completed
	Conclusion  string       `json:"conclusion,omitempty"`  // success, failure, neutral, cancelled, timed_out, action_required, skipped
	DetailsURL  string       `json:"details_url,omitempty"` // URL for more details
	ExternalID  string       `json:"external_id,omitempty"` // Reference for external system
	StartedAt   string       `json:"started_at,omitempty"`
	CompletedAt string       `json:"completed_at,omitempty"`
	Output      *CheckOutput `json:"output,omitempty"` // Rich output for the check
}

// CheckOutput represents the output of a check run
type CheckOutput struct {
	Title   string `json:"title"`
	Summary string `json:"summary"`
	Text    string `json:"text,omitempty"`
}

// PRRef represents a branch reference with SHA (matches GitHub API response for head/base)
type PRRef struct {
	Ref string `json:"ref"` // branch name
	SHA string `json:"sha"` // commit sha
}

// PullRequest represents a GitHub pull request
type PullRequest struct {
	ID             int64  `json:"id,omitempty"`
	Number         int    `json:"number,omitempty"`
	Title          string `json:"title"`
	Body           string `json:"body,omitempty"`
	State          string `json:"state,omitempty"` // open, closed
	Head           PRRef  `json:"head"`            // Head reference with branch name and SHA
	Base           PRRef  `json:"base"`            // Base reference with branch name and SHA
	HTMLURL        string `json:"html_url,omitempty"`
	Draft          bool   `json:"draft,omitempty"`
	Merged         bool   `json:"merged,omitempty"`
	MergeCommitSHA string `json:"merge_commit_sha,omitempty"`
	Mergeable      *bool  `json:"mergeable,omitempty"`
	MergeableState string `json:"mergeable_state,omitempty"` // clean, dirty, unstable, blocked, unknown
	CreatedAt      string `json:"created_at,omitempty"`
	UpdatedAt      string `json:"updated_at,omitempty"`
	MergedAt       string `json:"merged_at,omitempty"`
	User           *User  `json:"user,omitempty"` // PR author (populated by search results and GetPullRequest)
}

// PullRequestInput is used for creating pull requests
type PullRequestInput struct {
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	Head  string `json:"head"` // Branch to merge from
	Base  string `json:"base"` // Branch to merge into
	Draft bool   `json:"draft,omitempty"`
}

// PRComment represents a comment on a pull request
type PRComment struct {
	ID        int64  `json:"id,omitempty"`
	Body      string `json:"body"`
	Path      string `json:"path,omitempty"`      // File path for review comments
	Position  int    `json:"position,omitempty"`  // Line position for review comments
	CommitID  string `json:"commit_id,omitempty"` // Commit SHA for review comments
	HTMLURL   string `json:"html_url,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// CombinedStatus represents the combined status for a commit SHA
// See: https://docs.github.com/en/rest/commits/statuses#get-the-combined-status-for-a-specific-reference
type CombinedStatus struct {
	State      string         `json:"state"` // pending, success, failure, error
	Statuses   []CommitStatus `json:"statuses"`
	SHA        string         `json:"sha"`
	TotalCount int            `json:"total_count"`
}

// CheckRunsResponse contains check run list from GitHub Checks API
// See: https://docs.github.com/en/rest/checks/runs#list-check-runs-for-a-git-reference
type CheckRunsResponse struct {
	TotalCount int        `json:"total_count"`
	CheckRuns  []CheckRun `json:"check_runs"`
}

// Merge methods for MergePullRequest
const (
	MergeMethodMerge  = "merge"
	MergeMethodSquash = "squash"
	MergeMethodRebase = "rebase"
)

// Review events for PR reviews
const (
	ReviewEventApprove        = "APPROVE"
	ReviewEventRequestChanges = "REQUEST_CHANGES"
	ReviewEventComment        = "COMMENT"
)

// Review states returned by GitHub API
const (
	ReviewStateApproved         = "APPROVED"
	ReviewStateChangesRequested = "CHANGES_REQUESTED"
	ReviewStateCommented        = "COMMENTED"
	ReviewStateDismissed        = "DISMISSED"
	ReviewStatePending          = "PENDING"
)

// PullRequestReview represents a GitHub PR review
type PullRequestReview struct {
	ID          int64  `json:"id"`
	User        User   `json:"user"`
	Body        string `json:"body,omitempty"`
	State       string `json:"state"`               // APPROVED, CHANGES_REQUESTED, COMMENTED, DISMISSED, PENDING
	CommitID    string `json:"commit_id,omitempty"` // SHA of the commit the review was submitted on
	HTMLURL     string `json:"html_url,omitempty"`
	SubmittedAt string `json:"submitted_at,omitempty"`
}

// PRReviewComment represents a line-level review comment on a pull request.
// These are inline annotations on specific code lines, distinct from top-level review bodies.
// See: https://docs.github.com/en/rest/pulls/comments#list-review-comments-on-a-pull-request
type PRReviewComment struct {
	ID        int64  `json:"id"`
	Body      string `json:"body"` // Comment text — primary learning source
	Path      string `json:"path"` // File path commented on
	Line      int    `json:"line"` // Line number (may be 0 if null in API)
	Side      string `json:"side"` // "LEFT" or "RIGHT"
	User      User   `json:"user"` // Commenter
	CreatedAt string `json:"created_at"`
	HTMLURL   string `json:"html_url"`
}

// Branch represents a GitHub branch
type Branch struct {
	Name      string       `json:"name"`
	Commit    BranchCommit `json:"commit"`
	Protected bool         `json:"protected"`
}

// BranchCommit contains commit info for a branch
type BranchCommit struct {
	SHA string `json:"sha"`
	URL string `json:"url"`
	// Detail carries the git commit metadata nested under commit.commit in the
	// GET /branches/{branch} response; Committer.Date is the tip's age signal.
	Detail struct {
		Committer struct {
			Date time.Time `json:"date"`
		} `json:"committer"`
	} `json:"commit"`
}

// CommitDate returns the tip commit's committer date, or the zero time when
// the API response did not include it.
func (b *Branch) CommitDate() time.Time {
	return b.Commit.Detail.Committer.Date
}

// BranchRef is a branch name and its tip SHA, as returned by ListBranches.
type BranchRef struct {
	Name string
	SHA  string
}

// SHA returns the commit SHA for the branch
func (b *Branch) SHA() string {
	return b.Commit.SHA
}

// Release represents a GitHub release
type Release struct {
	ID              int64     `json:"id"`
	TagName         string    `json:"tag_name"`
	TargetCommitish string    `json:"target_commitish"`
	Name            string    `json:"name"`
	Body            string    `json:"body"`
	Draft           bool      `json:"draft"`
	Prerelease      bool      `json:"prerelease"`
	HTMLURL         string    `json:"html_url"`
	CreatedAt       time.Time `json:"created_at"`
	PublishedAt     time.Time `json:"published_at"`
}

// ReleaseInput is the input for creating a release
type ReleaseInput struct {
	TagName         string `json:"tag_name"`
	TargetCommitish string `json:"target_commitish,omitempty"`
	Name            string `json:"name,omitempty"`
	Body            string `json:"body,omitempty"`
	Draft           bool   `json:"draft,omitempty"`
	Prerelease      bool   `json:"prerelease,omitempty"`
	GenerateNotes   bool   `json:"generate_release_notes,omitempty"`
}

// Tag represents a GitHub tag
type Tag struct {
	Name   string `json:"name"`
	Commit struct {
		SHA string `json:"sha"`
	} `json:"commit"`
}

// Commit represents a GitHub commit (for PR commit listing)
type Commit struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string `json:"message"`
		Author  struct {
			Name  string    `json:"name"`
			Email string    `json:"email"`
			Date  time.Time `json:"date"`
		} `json:"author"`
	} `json:"commit"`
}
