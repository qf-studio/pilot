package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/qf-studio/pilot/internal/executor/secretpatterns"
	_ "modernc.org/sqlite"
)

// Store provides persistent storage for Pilot using SQLite.
// It manages executions, patterns, projects, and cross-project learning data.
// Store handles database migrations automatically on initialization.
type Store struct {
	db   *sql.DB
	path string

	logSubMu       sync.RWMutex
	logSubscribers map[chan *LogEntry]struct{}
}

// NewStore creates a new Store instance with a SQLite database at the given path.
// It creates the data directory if it does not exist and runs database migrations.
// Returns an error if the database cannot be opened or migrations fail.
func NewStore(dataPath string) (*Store, error) {
	// Ensure directory exists
	if err := os.MkdirAll(dataPath, 0755); err != nil {
		return nil, fmt.Errorf("failed to create data directory: %w", err)
	}

	dbPath := filepath.Join(dataPath, "pilot.db")
	// _time_format=sqlite makes modernc.org/sqlite write bound time.Time
	// parameters using a format SQLite's own date()/datetime()/strftime()
	// recognize (one of https://www.sqlite.org/lang_datefunc.html's formats).
	// Without it the driver falls back to Go's time.Time.String() ("2006-01-02
	// 15:04:05.999999999 -0700 MST"), which those functions can't parse (they
	// silently return NULL) and which also sorts inconsistently against
	// CURRENT_TIMESTAMP-populated columns in plain string comparisons
	// (GH-4332).
	db, err := sql.Open("sqlite", dbPath+"?_time_format=sqlite")
	if err != nil {
		return nil, fmt.Errorf("failed to open database: %w", err)
	}

	// Enable WAL mode, busy timeout, and foreign key enforcement.
	// Foreign keys default to OFF in SQLite; ON DELETE CASCADE on pattern_projects
	// and pattern_feedback only fires once this pragma is set.
	if _, err := db.Exec("PRAGMA journal_mode=WAL; PRAGMA busy_timeout=10000; PRAGMA foreign_keys=ON;"); err != nil {
		return nil, fmt.Errorf("failed to set database pragmas: %w", err)
	}

	// SQLite supports only one writer at a time. Limiting to 1 open connection
	// serializes all database access, eliminating SQLITE_BUSY contention.
	// WAL mode still allows the single connection to interleave reads and writes efficiently.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	db.SetConnMaxLifetime(0) // Don't close idle connections

	store := &Store{
		db:             db,
		path:           dataPath,
		logSubscribers: make(map[chan *LogEntry]struct{}),
	}

	if err := store.migrate(); err != nil {
		return nil, fmt.Errorf("failed to migrate database: %w", err)
	}

	// GH-4569: warn (stderr only, never stdout) on every open if the ledger
	// looks stale or is marked archived — every NewStore caller (CLI
	// queries, dashboard, pilot start) routes through here, so this is the
	// one place that reliably covers "any ledger-reading entry point".
	store.warnIfStale()

	return store, nil
}

// executionCount returns the number of rows in the executions table. Used by
// NewStoreGuarded (GH-4393) to tell a freshly-initialized, empty ledger
// apart from one with real history.
func (s *Store) executionCount() (int, error) {
	var count int
	err := s.db.QueryRow("SELECT COUNT(*) FROM executions").Scan(&count)
	return count, err
}

// migrate creates necessary tables
func (s *Store) migrate() error {
	migrations := []string{
		`CREATE TABLE IF NOT EXISTS executions (
			id TEXT PRIMARY KEY,
			task_id TEXT NOT NULL,
			project_path TEXT NOT NULL,
			status TEXT NOT NULL,
			output TEXT,
			error TEXT,
			duration_ms INTEGER,
			pr_url TEXT,
			commit_sha TEXT,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			completed_at DATETIME
		)`,
		`CREATE TABLE IF NOT EXISTS patterns (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			project_path TEXT,
			pattern_type TEXT NOT NULL,
			content TEXT NOT NULL,
			confidence REAL DEFAULT 1.0,
			uses INTEGER DEFAULT 0,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS projects (
			path TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			navigator_enabled BOOLEAN DEFAULT TRUE,
			last_active DATETIME DEFAULT CURRENT_TIMESTAMP,
			settings TEXT
		)`,
		// Cross-project pattern tables (TASK-11)
		`CREATE TABLE IF NOT EXISTS cross_patterns (
			id TEXT PRIMARY KEY,
			pattern_type TEXT NOT NULL,
			title TEXT NOT NULL,
			description TEXT NOT NULL,
			context TEXT,
			examples TEXT,
			confidence REAL DEFAULT 0.5,
			occurrences INTEGER DEFAULT 1,
			is_anti_pattern BOOLEAN DEFAULT FALSE,
			scope TEXT DEFAULT 'org',
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS pattern_projects (
			pattern_id TEXT NOT NULL,
			project_path TEXT NOT NULL,
			uses INTEGER DEFAULT 1,
			success_count INTEGER DEFAULT 0,
			failure_count INTEGER DEFAULT 0,
			last_used DATETIME DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY (pattern_id, project_path),
			FOREIGN KEY (pattern_id) REFERENCES cross_patterns(id) ON DELETE CASCADE
		)`,
		`CREATE TABLE IF NOT EXISTS pattern_feedback (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			pattern_id TEXT NOT NULL,
			execution_id TEXT NOT NULL,
			project_path TEXT NOT NULL,
			outcome TEXT NOT NULL,
			confidence_delta REAL DEFAULT 0,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			FOREIGN KEY (pattern_id) REFERENCES cross_patterns(id) ON DELETE CASCADE,
			FOREIGN KEY (execution_id) REFERENCES executions(id) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS idx_executions_task ON executions(task_id)`,
		`CREATE INDEX IF NOT EXISTS idx_executions_project ON executions(project_path)`,
		`CREATE INDEX IF NOT EXISTS idx_executions_created ON executions(created_at)`,
		// Metrics columns (TASK-13)
		`ALTER TABLE executions ADD COLUMN tokens_input INTEGER DEFAULT 0`,
		`ALTER TABLE executions ADD COLUMN tokens_output INTEGER DEFAULT 0`,
		`ALTER TABLE executions ADD COLUMN tokens_total INTEGER DEFAULT 0`,
		`ALTER TABLE executions ADD COLUMN estimated_cost_usd REAL DEFAULT 0.0`,
		`ALTER TABLE executions ADD COLUMN files_changed INTEGER DEFAULT 0`,
		`ALTER TABLE executions ADD COLUMN lines_added INTEGER DEFAULT 0`,
		`ALTER TABLE executions ADD COLUMN lines_removed INTEGER DEFAULT 0`,
		// GH-3764(c): no literal default — a guessed model name is worse than an
		// honest NULL. Existing rows already backfilled with the old
		// 'claude-sonnet-4-5' default are left untouched (this is an additive
		// ALTER TABLE; SQLite can't rewrite a column's default in place).
		// Readers COALESCE(NULLIF(model_name, ''), 'unknown') instead of guessing.
		`ALTER TABLE executions ADD COLUMN model_name TEXT`,
		// Task queue columns for storing task details (GH-46)
		`ALTER TABLE executions ADD COLUMN task_title TEXT`,
		`ALTER TABLE executions ADD COLUMN task_description TEXT`,
		`ALTER TABLE executions ADD COLUMN task_branch TEXT`,
		`ALTER TABLE executions ADD COLUMN task_base_branch TEXT`,
		`ALTER TABLE executions ADD COLUMN task_create_pr BOOLEAN DEFAULT FALSE`,
		`ALTER TABLE executions ADD COLUMN task_verbose BOOLEAN DEFAULT FALSE`,
		`ALTER TABLE executions ADD COLUMN task_source_adapter TEXT DEFAULT ''`,
		`ALTER TABLE executions ADD COLUMN task_source_issue_id TEXT DEFAULT ''`,
		// GH-2326: persist Task.Labels across queue round-trip so no-decompose survives dispatch
		`ALTER TABLE executions ADD COLUMN task_labels TEXT DEFAULT ''`,
		// GH-2807: effort and complexity columns for cost-by-tier observability
		`ALTER TABLE executions ADD COLUMN effort_level TEXT`,
		`ALTER TABLE executions ADD COLUMN complexity_level TEXT`,
		// GH-5676: per-execution usage attribution for hosted-tenant metering.
		// key_source records which Anthropic key paid for the run ('platform',
		// 'own', 'unknown'); reported_cost_usd is the CLI's own total_cost_usd
		// (NULL when the backend reported none), kept next to the list-price
		// estimated_cost_usd rather than replacing it.
		`ALTER TABLE executions ADD COLUMN key_source TEXT`,
		`ALTER TABLE executions ADD COLUMN reported_cost_usd REAL`,
		// GH-6016: how the run was billed ('subscription', 'api_key',
		// 'unknown'). Orthogonal to key_source (platform vs own key). Rows
		// written before this column read back 'unknown'.
		`ALTER TABLE executions ADD COLUMN billing_mode TEXT`,
		// GH-5715: result of the needs_human branch push (1 pushed, 0 push
		// failed, NULL no push attempted), so adapters read a structured signal
		// instead of parsing the row error.
		`ALTER TABLE executions ADD COLUMN branch_pushed INTEGER`,
		// GH-5864: SHA of a stale pilot/GH-N head a previous run of the same task
		// left on origin with no PR; the re-pick may lease-push over exactly it.
		`ALTER TABLE executions ADD COLUMN inherited_head TEXT`,
		// GH-6233: head a pre-PR hold pushed to the task branch; the retry's
		// worktree is cut from it. The worker rebuilds its Task from this row, so
		// the dispatcher-set Task.ContinueBranchSHA has to ride on it.
		`ALTER TABLE executions ADD COLUMN continue_branch_sha TEXT`,
		// GH-6959: the pull request and its head commit an autopilot fix ticket
		// names in its footer. The worker rebuilds its Task from this row, so the
		// handler-set Task.FromPR and Task.FixFromSHA have to ride on it.
		// Forward-only like continue_branch_sha above (GH-6233): there is no
		// down path, a re-open skips both lines on "duplicate column" below and
		// keeps the stored values, and an older binary ignores the two columns.
		`ALTER TABLE executions ADD COLUMN from_pr INTEGER`,
		`ALTER TABLE executions ADD COLUMN fix_from_sha TEXT`,
		`CREATE INDEX IF NOT EXISTS idx_executions_status ON executions(status)`,
		`CREATE INDEX IF NOT EXISTS idx_patterns_project ON patterns(project_path)`,
		// Cross-project pattern indexes
		`CREATE INDEX IF NOT EXISTS idx_cross_patterns_type ON cross_patterns(pattern_type)`,
		`CREATE INDEX IF NOT EXISTS idx_cross_patterns_scope ON cross_patterns(scope)`,
		`CREATE INDEX IF NOT EXISTS idx_cross_patterns_confidence ON cross_patterns(confidence DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_cross_patterns_updated ON cross_patterns(updated_at)`,
		`CREATE INDEX IF NOT EXISTS idx_cross_patterns_title ON cross_patterns(title)`,
		`CREATE INDEX IF NOT EXISTS idx_pattern_projects_project ON pattern_projects(project_path)`,
		`CREATE INDEX IF NOT EXISTS idx_pattern_feedback_pattern ON pattern_feedback(pattern_id)`,
		// Usage metering tables (TASK-16)
		`CREATE TABLE IF NOT EXISTS usage_events (
			id TEXT PRIMARY KEY,
			timestamp DATETIME DEFAULT CURRENT_TIMESTAMP,
			user_id TEXT NOT NULL,
			project_id TEXT NOT NULL,
			event_type TEXT NOT NULL,
			quantity INTEGER DEFAULT 0,
			unit_cost REAL DEFAULT 0.0,
			total_cost REAL DEFAULT 0.0,
			metadata TEXT,
			execution_id TEXT
		)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_events_user ON usage_events(user_id)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_events_project ON usage_events(project_id)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_events_timestamp ON usage_events(timestamp)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_events_type ON usage_events(event_type)`,
		`CREATE INDEX IF NOT EXISTS idx_usage_events_execution ON usage_events(execution_id)`,
		// Dashboard sessions table (GH-367)
		`CREATE TABLE IF NOT EXISTS sessions (
			id TEXT PRIMARY KEY,
			date TEXT NOT NULL,
			started_at DATETIME NOT NULL,
			ended_at DATETIME,
			total_input_tokens INTEGER DEFAULT 0,
			total_output_tokens INTEGER DEFAULT 0,
			total_cost_cents INTEGER DEFAULT 0,
			tasks_completed INTEGER DEFAULT 0,
			tasks_failed INTEGER DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS idx_sessions_date ON sessions(date)`,
		// Autopilot metrics snapshots (GH-728)
		`CREATE TABLE IF NOT EXISTS autopilot_metrics (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			snapshot_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			issues_success INTEGER DEFAULT 0,
			issues_failed INTEGER DEFAULT 0,
			issues_rate_limited INTEGER DEFAULT 0,
			prs_merged INTEGER DEFAULT 0,
			prs_failed INTEGER DEFAULT 0,
			prs_conflicting INTEGER DEFAULT 0,
			circuit_breaker_trips INTEGER DEFAULT 0,
			api_errors_total INTEGER DEFAULT 0,
			api_error_rate REAL DEFAULT 0.0,
			queue_depth INTEGER DEFAULT 0,
			failed_queue_depth INTEGER DEFAULT 0,
			active_prs INTEGER DEFAULT 0,
			success_rate REAL DEFAULT 0.0,
			avg_ci_wait_ms INTEGER DEFAULT 0,
			avg_merge_time_ms INTEGER DEFAULT 0,
			avg_execution_ms INTEGER DEFAULT 0
		)`,
		`CREATE INDEX IF NOT EXISTS idx_autopilot_metrics_at ON autopilot_metrics(snapshot_at)`,
		// Brief history tracking (GH-1081)
		`CREATE TABLE IF NOT EXISTS brief_history (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			sent_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
			channel TEXT NOT NULL,
			brief_type TEXT NOT NULL DEFAULT 'daily',
			recipient TEXT
		)`,
		`CREATE INDEX IF NOT EXISTS idx_brief_history_sent_at ON brief_history(sent_at)`,
		`CREATE INDEX IF NOT EXISTS idx_brief_history_channel ON brief_history(channel)`,
		// Structured brief payloads for the console (GH-5791)
		`CREATE TABLE IF NOT EXISTS brief_payloads (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			generated_at DATETIME NOT NULL,
			schema_version INTEGER NOT NULL,
			payload TEXT NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_brief_payloads_generated_at ON brief_payloads(generated_at)`,
		// GH-5839: cadence marker so weekly and daily briefs can be listed apart.
		// Rows stored before this column existed read back as 'daily'.
		`ALTER TABLE brief_payloads ADD COLUMN kind TEXT NOT NULL DEFAULT 'daily'`,
		// Execution logs table (GH-1586)
		`CREATE TABLE IF NOT EXISTS execution_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			execution_id TEXT,
			timestamp DATETIME DEFAULT CURRENT_TIMESTAMP,
			level TEXT NOT NULL DEFAULT 'info',
			message TEXT NOT NULL,
			component TEXT DEFAULT 'executor'
		)`,
		`CREATE INDEX IF NOT EXISTS idx_execution_logs_timestamp ON execution_logs(timestamp)`,
		`CREATE TABLE IF NOT EXISTS model_outcomes (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			task_type TEXT NOT NULL,
			model TEXT NOT NULL,
			outcome TEXT NOT NULL,
			tokens_used INTEGER DEFAULT 0,
			duration_ms INTEGER DEFAULT 0,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE INDEX IF NOT EXISTS idx_model_outcomes_task_model ON model_outcomes(task_type, model)`,
		`CREATE INDEX IF NOT EXISTS idx_model_outcomes_created ON model_outcomes(created_at)`,
		// Pattern performance tracking (GH-2020)
		`CREATE TABLE IF NOT EXISTS pattern_performance (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			pattern_id TEXT NOT NULL,
			project_id TEXT NOT NULL,
			task_type TEXT NOT NULL,
			model TEXT NOT NULL DEFAULT '',
			success_count INTEGER DEFAULT 0,
			failure_count INTEGER DEFAULT 0,
			last_used DATETIME DEFAULT CURRENT_TIMESTAMP,
			UNIQUE(pattern_id, project_id, task_type)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_pattern_performance_pattern ON pattern_performance(pattern_id)`,
		`CREATE INDEX IF NOT EXISTS idx_pattern_performance_project ON pattern_performance(project_id)`,
		// Eval tasks table (GH-2058)
		`CREATE TABLE IF NOT EXISTS eval_tasks (
			id TEXT PRIMARY KEY,
			execution_id TEXT NOT NULL,
			issue_number INTEGER NOT NULL,
			issue_title TEXT NOT NULL,
			repo TEXT NOT NULL,
			success BOOLEAN NOT NULL,
			pass_criteria TEXT,
			files_changed TEXT,
			duration_ms INTEGER DEFAULT 0,
			project_path TEXT DEFAULT '',
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			UNIQUE(repo, issue_number)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_eval_tasks_repo ON eval_tasks(repo)`,
		`CREATE INDEX IF NOT EXISTS idx_eval_tasks_success ON eval_tasks(success)`,
		`CREATE INDEX IF NOT EXISTS idx_eval_tasks_created ON eval_tasks(created_at)`,
		// Eval results table (GH-2062) — stores per-run, per-model, per-task outcomes
		`CREATE TABLE IF NOT EXISTS eval_results (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			run_id TEXT NOT NULL,
			task_id TEXT NOT NULL,
			model TEXT NOT NULL,
			passed BOOLEAN NOT NULL,
			duration_ms INTEGER DEFAULT 0,
			tokens_used INTEGER DEFAULT 0,
			cost_usd REAL DEFAULT 0.0,
			error_msg TEXT,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE INDEX IF NOT EXISTS idx_eval_results_run ON eval_results(run_id)`,
		`CREATE INDEX IF NOT EXISTS idx_eval_results_task ON eval_results(task_id)`,
		`CREATE INDEX IF NOT EXISTS idx_eval_results_model ON eval_results(model)`,
		`CREATE INDEX IF NOT EXISTS idx_eval_results_created ON eval_results(created_at)`,
		// Pending approval requests awaiting human decision (GH-2657)
		`CREATE TABLE IF NOT EXISTS approval_pending (
			id TEXT PRIMARY KEY,
			task_id TEXT NOT NULL,
			stage TEXT NOT NULL,
			title TEXT NOT NULL,
			description TEXT DEFAULT '',
			metadata TEXT DEFAULT '',
			approvers TEXT DEFAULT '',
			preferred_channel TEXT DEFAULT '',
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			expires_at DATETIME NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_approval_pending_expires ON approval_pending(expires_at)`,
		// Approval decision columns on executions (GH-2667)
		`ALTER TABLE executions ADD COLUMN approval_request_id TEXT DEFAULT ''`,
		`ALTER TABLE executions ADD COLUMN approval_decision TEXT DEFAULT ''`,
		`ALTER TABLE executions ADD COLUMN approval_decision_at DATETIME`,
		`ALTER TABLE executions ADD COLUMN approval_decision_by TEXT DEFAULT ''`,
		`CREATE INDEX IF NOT EXISTS idx_executions_approval_request ON executions(approval_request_id)`,
		// Per-model token/cost/execution counters on autopilot_metrics (GH-2856)
		`ALTER TABLE autopilot_metrics ADD COLUMN tokens_consumed_json TEXT DEFAULT '{}'`,
		`ALTER TABLE autopilot_metrics ADD COLUMN execution_cost_usd_json TEXT DEFAULT '{}'`,
		`ALTER TABLE autopilot_metrics ADD COLUMN executions_by_result_json TEXT DEFAULT '{}'`,
		// GH-3028: RSS telemetry — peak and final resident set size for subprocess OOM diagnostics.
		`ALTER TABLE executions ADD COLUMN peak_rss_mb INTEGER DEFAULT 0`,
		`ALTER TABLE executions ADD COLUMN final_rss_mb INTEGER DEFAULT 0`,
		// GH-3615: prompt-caching token counts
		`ALTER TABLE executions ADD COLUMN tokens_cache_read INTEGER DEFAULT 0`,
		`ALTER TABLE executions ADD COLUMN tokens_cache_write INTEGER DEFAULT 0`,
		// GH-3536: project scoping for eval tasks
		`ALTER TABLE eval_tasks ADD COLUMN project_path TEXT DEFAULT ''`,
		// GH-3844 (TASK-379 C3): stage-transition ledger, durable across autopilot's
		// practice of deleting successful PR state rows.
		`CREATE TABLE IF NOT EXISTS execution_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			execution_id TEXT NOT NULL,
			stage TEXT NOT NULL,
			occurred_at DATETIME NOT NULL,
			detail TEXT DEFAULT '',
			FOREIGN KEY (execution_id) REFERENCES executions(id) ON DELETE CASCADE
		)`,
		`CREATE INDEX IF NOT EXISTS idx_execution_events_execution_id ON execution_events(execution_id)`,
		// GH-4033: separate "when the runner actually started this execution" from
		// created_at ("when it was queued"). A decomposed subtask's row is created at
		// decomposition time but can sit queued behind a sibling for a while before the
		// worker picks it up — the stuck-monitor must time it from started_at, not
		// created_at, or a legitimately-running subtask gets evicted as stale.
		`ALTER TABLE executions ADD COLUMN started_at DATETIME`,
		// GH-4240: marks executions from a synthetic canary sandbox project
		// (ProjectConfig.Canary) so they can be excluded from success-rate/
		// throughput metrics, the metrics hydrator, and dashboard history
		// without touching the ledger itself.
		`ALTER TABLE executions ADD COLUMN is_canary BOOLEAN DEFAULT FALSE`,
		// TASK-407/GH-4349: the atomic dispatch-admission claim. A row here
		// means one caller has already won the right to begin execution for
		// (task_id, project_path, generation); every other Begin caller for
		// the same key loses (ClaimExecution's INSERT OR IGNORE +
		// RowsAffected()==1, mirroring the ClaimSpawnedFix idiom at
		// internal/autopilot/state_store.go:1062). Rows are permanent per
		// generation — a legitimate retry claims generation+1 rather than
		// deleting/reusing this row, so the claim survives crash windows.
		`CREATE TABLE IF NOT EXISTS execution_claims (
			task_id TEXT NOT NULL,
			project_path TEXT NOT NULL,
			generation INTEGER NOT NULL,
			execution_id TEXT NOT NULL,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY (task_id, project_path, generation)
		)`,
		// GH-4394: repick backoff (#4385) was tracked purely in an
		// in-process map (cmd/pilot/repick_backoff.go) that reset to empty on
		// every daemon restart AND diverged per-process whenever a shadow DB
		// split-brain put two pilot processes on different SQLite files
		// (#4393) — evidenced by GH-85 re-picking 5x in ~15 minutes with no
		// backoff growth across a daemon restart mid-storm. Persisting the
		// cooldown to the canonical ledger (same file execution_claims lives
		// in) means whichever process instance loads this row next continues
		// the SAME growing backoff instead of starting over at zero. Keyed by
		// the same opaque "project_path|task_id" string the tracker already
		// uses (repickBackoffKey) rather than split columns, so the
		// persistence layer stays a pure key/value mirror of the in-memory
		// entries with no re-derivation logic on either side.
		`CREATE TABLE IF NOT EXISTS repick_backoff (
			key TEXT PRIMARY KEY,
			consecutive_drops INTEGER NOT NULL DEFAULT 0,
			next_allowed_at DATETIME NOT NULL,
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
		)`,
		// GH-4502: a stall-watchdog kill (execution status "stalled") is not
		// evidence a task's code is broken — it's a healthy session sitting in
		// a long silent model turn that got killed defensively — so it must
		// not grow the same consecutive_drops counter a genuine failure does
		// (incident: pilot-console GH-24, 4 stall-kills wedged a healthy task
		// at dispatcherRepickHardCap). Tracked in its own column on the same
		// row (same key, same ledger) rather than a separate table, so it
		// rides along with the existing repick_backoff persistence/migration
		// path instead of duplicating it.
		`ALTER TABLE repick_backoff ADD COLUMN stall_drops INTEGER NOT NULL DEFAULT 0`,
		// GH-4540/TASK-421: a dispatch attempt refused because the task is
		// already queued/running, or already terminally done, is not
		// evidence of a genuine failure any more than a stall-kill is (same
		// reasoning as stall_drops above) — but unlike a stall-kill, this
		// class of drop is detected at the cmd/pilot chokepoint
		// (handleIssueGeneric), not inside beginWithGenerationRetry, so it
		// needs its own column reachable from that package too. See
		// cmd/pilot/repick_backoff.go's recordClaimLostDrop.
		`ALTER TABLE repick_backoff ADD COLUMN claim_lost_drops INTEGER NOT NULL DEFAULT 0`,
		// GH-4540/TASK-421: an infra-classified failure (status "infra" —
		// e.g. a hosted git_clean preflight deadlock or a CI outage) is not
		// evidence the task's own code is broken, mirroring stall_drops'
		// reasoning exactly but for a different prior-claim status. See
		// Dispatcher.priorClaimWasInfra.
		`ALTER TABLE repick_backoff ADD COLUMN infra_drops INTEGER NOT NULL DEFAULT 0`,
		// GH-5045/GH-5052: base_presence_holds tracks consecutive claim-path
		// holds (an unmet "Depends on: #N" or referenced-path prerequisite,
		// executor/base_presence.go) toward
		// DispatcherConfig.BasePresenceHoldMaxCycles — same key shape and
		// lifecycle as stall_drops/infra_drops above, on its own column
		// since a hold is neither a stall-kill nor a failure classification,
		// just "not yet".
		`ALTER TABLE repick_backoff ADD COLUMN base_presence_holds INTEGER NOT NULL DEFAULT 0`,
		// GH-4773: project identity on approval records. The gateway approvals
		// surface (PR#4752) attributed rows only via the best-effort
		// executions.approval_request_id join and dropped unlinked rows
		// entirely in project-scoped mode; persisting the submitter's
		// canonicalized project path directly on the row lets scoped GET
		// /api/v1/approvals include those rows without depending on the join.
		// Empty-string default keeps pre-migration rows attributing via the
		// join exactly as before (no backfill — they expire within 24h).
		`ALTER TABLE approval_pending ADD COLUMN project TEXT DEFAULT ''`,
		// GH-7295: where the card of the request is (Slack channel id and message
		// ts), so a decision, expiry or cancel after a restart still changes it.
		// Rows from before the migration have ''.
		`ALTER TABLE approval_pending ADD COLUMN message_channel TEXT DEFAULT ''`,
		`ALTER TABLE approval_pending ADD COLUMN message_ts TEXT DEFAULT ''`,
		// GH-4890: currently-firing alerts, so a condition that recovers while
		// the daemon is down still emits its resolution once the daemon
		// restarts (follow-up to #4886's resolution-notifications work).
		// Delete-on-resolve keeps this bounded to alerts that are actually
		// still active — unlike approval_pending/execution_events this is not
		// a history table, so there is no expiry sweep to write. Metadata and
		// Channels are JSON-encoded TEXT columns, mirroring approval_pending's
		// metadata/approvers columns. Primary key mirrors the in-memory
		// activeAlerts map key (alerts.activeAlertKey: rule name + source).
		`CREATE TABLE IF NOT EXISTS active_alerts (
			rule_name TEXT NOT NULL,
			source TEXT NOT NULL,
			alert_id TEXT NOT NULL,
			alert_type TEXT NOT NULL,
			title TEXT NOT NULL,
			message TEXT NOT NULL,
			project_path TEXT DEFAULT '',
			metadata TEXT DEFAULT '',
			channels TEXT DEFAULT '',
			created_at DATETIME NOT NULL,
			PRIMARY KEY (rule_name, source)
		)`,
		// GH-5209: last-seen checkpoint for level-triggered stats-event alert
		// rules (e.g. circuit_breaker_trip) that must fire on an INCREASE of a
		// windowed/cumulative counter, not on the counter simply being
		// nonzero. Without a persisted checkpoint, a restart forgets the
		// pre-restart counter value and the next stats event — which still
		// carries the old, already-alerted-on count — reads as a fresh
		// increase and replays the entire backlog as new alerts. Primary key
		// mirrors active_alerts: rule name + source (alerts.activeAlertKey).
		`CREATE TABLE IF NOT EXISTS alert_counters (
			rule_name TEXT NOT NULL,
			source TEXT NOT NULL,
			last_value INTEGER NOT NULL DEFAULT 0,
			updated_at DATETIME NOT NULL,
			PRIMARY KEY (rule_name, source)
		)`,
		// GH-5494: PR review verdicts, so the bench can report defect rate per
		// model — reviewer verdicts previously lived only in GitHub review
		// bodies. review_id is GitHub's globally unique review id, so it alone
		// is the primary key (idempotent upsert); project_path + pr_number
		// scope the "which reviews do we already have" lookup, and
		// execution_id joins a review to the executions row of the PR's task
		// ('' when no execution row could be resolved).
		`CREATE TABLE IF NOT EXISTS pr_reviews (
			review_id INTEGER PRIMARY KEY,
			project_path TEXT NOT NULL DEFAULT '',
			pr_number INTEGER NOT NULL,
			execution_id TEXT NOT NULL DEFAULT '',
			reviewer TEXT NOT NULL DEFAULT '',
			state TEXT NOT NULL DEFAULT '',
			verdict TEXT NOT NULL DEFAULT '',
			submitted_at DATETIME
		)`,
		`CREATE INDEX IF NOT EXISTS idx_pr_reviews_execution ON pr_reviews(execution_id)`,
		`CREATE INDEX IF NOT EXISTS idx_pr_reviews_pr ON pr_reviews(project_path, pr_number)`,
		// GH-6052: runtime overrides of config values, set through the gateway or
		// the CLI and kept across restarts. An absent row means the config
		// decides. until is NULL for an override that stays until cleared.
		`CREATE TABLE IF NOT EXISTS runtime_overrides (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL,
			until DATETIME NULL,
			set_by TEXT NOT NULL DEFAULT '',
			set_at DATETIME NOT NULL
		)`,
		// GH-5677: one row per web chat turn (tokens, cost, which Anthropic key
		// paid), so chat spend is metered as its own unit next to executions.
		`CREATE TABLE IF NOT EXISTS chat_turns (
			id TEXT PRIMARY KEY,
			conversation_id TEXT NOT NULL DEFAULT '',
			project_path TEXT NOT NULL DEFAULT '',
			model TEXT NOT NULL DEFAULT '',
			tokens_input INTEGER NOT NULL DEFAULT 0,
			tokens_output INTEGER NOT NULL DEFAULT 0,
			tokens_cache_read INTEGER NOT NULL DEFAULT 0,
			tokens_cache_write INTEGER NOT NULL DEFAULT 0,
			estimated_cost_usd REAL NOT NULL DEFAULT 0,
			reported_cost_usd REAL,
			key_source TEXT NOT NULL DEFAULT 'unknown',
			status TEXT NOT NULL DEFAULT 'completed',
			error TEXT NOT NULL DEFAULT '',
			duration_ms INTEGER NOT NULL DEFAULT 0,
			tool_calls INTEGER NOT NULL DEFAULT 0,
			partial BOOLEAN NOT NULL DEFAULT FALSE,
			started_at DATETIME NOT NULL,
			completed_at DATETIME NOT NULL
		)`,
		`CREATE INDEX IF NOT EXISTS idx_chat_turns_completed ON chat_turns(completed_at)`,
		// GH-6016: billing_mode on the two tables created above (the ALTER
		// must follow their CREATE; the column is added to fresh and existing databases alike).
		`ALTER TABLE chat_turns ADD COLUMN billing_mode TEXT`,
		`ALTER TABLE usage_events ADD COLUMN billing_mode TEXT`,
		// GH-5992: the full NOT-VERIFIED set of a post-merge review, as a JSON
		// array ('' for a review that carries none).
		`ALTER TABLE pr_reviews ADD COLUMN not_verified TEXT NOT NULL DEFAULT ''`,
		// GH-7014: the Claude session of a web chat conversation, so a
		// follow-up after a daemon restart resumes the earlier context. A
		// session is valid only in the checkout it was made in, hence
		// project_path. updated_at is RFC 3339 UTC text written by Go (not
		// CURRENT_TIMESTAMP) so the expiry compare is text against text.
		`CREATE TABLE IF NOT EXISTS chat_sessions (
			context_id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL,
			project_path TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
	}

	for _, migration := range migrations {
		_, err := s.db.Exec(migration)
		if err != nil {
			// Ignore "duplicate column" errors from ALTER TABLE migrations
			// SQLite returns "duplicate column name" when column already exists
			errStr := err.Error()
			if strings.Contains(errStr, "duplicate column") {
				continue
			}
			return fmt.Errorf("migration failed: %w", err)
		}
	}

	// TASK-358: correct historically-misclassified outcomes (declined/no-op/stalled
	// that were collapsed into status='failed' before the dispatcher classified them).
	if err := s.reclassifyLegacyOutcomes(); err != nil {
		return fmt.Errorf("reclassify legacy outcomes: %w", err)
	}

	return nil
}

// reclassifyLegacyOutcomes corrects executions that the dispatcher previously
// recorded as status='failed' when they were actually non-failure terminal
// outcomes — no-op (work already on base / no edits), rate-limited, skipped
// (never ran / cancelled), stalled/budget, or infra/plumbing (resource kill,
// push/PR/worktree/branch). Before TASK-358 every !Success result collapsed into
// "failed", inflating the dashboard's QUEUE "failed" count.
//
// Each UPDATE is guarded by status='failed' and the statements run in the same
// precedence order as TerminalStatus (no-op first, infra last) so a row matching
// more than one signature lands in the most "this isn't a failure" bucket.
// Classification uses the deterministic error signatures the runner writes, so it
// only touches rows it can positively identify; genuine failures (quality gates,
// planning, unknown exit-1) carry none of these signatures and are left as
// "failed". Idempotent: after the first pass no 'failed' row matches, so running
// on every startup is a cheap, indexed no-op. Declined rows cannot be recovered
// here because the decline reason was never persisted to executions.error.
//
// Keep the LIKE patterns in sync with the signature lists in executor/runner.go.
//
// GH-6281: the infra statement skips a non-fast-forward rejection against the
// task branch (executor.nonFastForwardTaskBranchMarker). Its error still reads
// "push failed", but it is deterministic and TerminalStatus keeps it "failed" so
// the dispatcher escalates instead of re-picking. Without the exclusion a daemon
// restart turned such a row into "infra" (re-pickable) while an escalated row
// stayed "failed"/"stalled", so the same error ended in two statuses.
func (s *Store) reclassifyLegacyOutcomes() error {
	stmts := []string{
		`UPDATE executions SET status = 'no_op'
		 WHERE status = 'failed' AND (
			error LIKE '%no new commit produced%' OR
			error LIKE '%no commits relative to base%' OR
			error LIKE '%no_changes%' OR
			error LIKE '%made no code changes%'
		 )`,
		`UPDATE executions SET status = 'rate_limited'
		 WHERE status = 'failed' AND (
			error LIKE '%hit your limit%' OR
			error LIKE '%rate limit%' OR
			error LIKE '%usage limit%'
		 )`,
		`UPDATE executions SET status = 'skipped'
		 WHERE status = 'failed' AND (
			error LIKE '%stale queued task recovered%' OR
			error LIKE '%context canceled%' OR
			error LIKE '%context cancelled%' OR
			error LIKE '%parent task is already done%'
		 )`,
		`UPDATE executions SET status = 'stalled'
		 WHERE status = 'failed' AND (
			error LIKE '%session stalled%' OR
			error LIKE '%budget limit exceeded%'
		 )`,
		`UPDATE executions SET status = 'infra'
		 WHERE status = 'failed' AND (
			error LIKE '%oom_killed%' OR
			error LIKE '%exit code 137%' OR
			error LIKE '%SIGKILL%' OR
			error LIKE '%signal: killed%' OR
			error LIKE '%push failed%' OR
			error LIKE '%PR creation failed%' OR
			error LIKE '%worktree creation failed%' OR
			error LIKE '%create/switch branch%' OR
			error LIKE '%branch switch failed%'
		 ) AND error NOT LIKE '%non-fast-forward against task branch%'`,
	}
	for _, stmt := range stmts {
		if _, err := s.db.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

// DB returns the underlying *sql.DB for sharing with other packages (e.g., teams store).
func (s *Store) DB() *sql.DB {
	return s.db
}

// Close closes the database connection and releases resources.
func (s *Store) Close() error {
	return s.db.Close()
}

// withRetry executes a database operation with exponential backoff on transient errors.
// Retries up to 5 times with 100ms, 200ms, 400ms, 800ms, 1600ms delays.
func (s *Store) withRetry(operation string, fn func() error) error {
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		err = fn()
		if err == nil {
			return nil
		}
		// Only retry on SQLITE_BUSY/SQLITE_LOCKED
		errStr := strings.ToLower(err.Error())
		if !strings.Contains(errStr, "database is locked") &&
			!strings.Contains(errStr, "sqlite_busy") &&
			!strings.Contains(errStr, "sqlite_locked") {
			return err // Non-retryable error
		}
		delay := time.Duration(100<<uint(attempt)) * time.Millisecond
		slog.Warn("Database locked, retrying",
			slog.String("operation", operation),
			slog.Int("attempt", attempt+1),
			slog.Duration("delay", delay),
		)
		time.Sleep(delay)
	}
	return fmt.Errorf("%s failed after 5 retries: %w", operation, err)
}

// Execution represents a task execution record stored in the database.
// It captures the complete execution history including status, output, metrics, and PR information.
type Execution struct {
	ID          string
	TaskID      string
	ProjectPath string
	// UserID identifies the user/tenant that owns this execution.
	// Empty in single-tenant deployments; populated when multi-user mode is enabled.
	// Used as the pivot for `usage_events` aggregation (GH-2429).
	UserID     string
	Status     string
	Output     string
	Error      string
	DurationMs int64
	PRUrl      string
	CommitSHA  string
	CreatedAt  time.Time
	// StartedAt is when the row actually transitioned to "running" (the runner
	// began execution), as opposed to CreatedAt (when it was queued/decomposed).
	// Nil until the worker picks it up. GH-4033.
	StartedAt   *time.Time
	CompletedAt *time.Time
	// Metrics fields (TASK-13)
	TokensInput      int64
	TokensOutput     int64
	TokensTotal      int64
	TokensCacheRead  int64
	TokensCacheWrite int64
	EstimatedCostUSD float64
	// ReportedCostUSD is the cost the Claude Code CLI reported in its result
	// event (total_cost_usd). Nil when the backend reported none. GH-5676.
	ReportedCostUSD *float64
	// KeySource is which Anthropic key paid for this execution: "platform",
	// "own" or "unknown". Stamped when the execution row is created. GH-5676.
	KeySource string
	// BillingMode is how this execution was billed: "subscription", "api_key"
	// or "unknown". Stamped when the execution row is created. GH-6016.
	BillingMode string
	// BranchPushed is holdPushedBranch's push result: true pushed, false the
	// push failed, nil no push was attempted. GH-5715.
	BranchPushed *bool
	// InheritedHead is the SHA of a stale task-branch head a previous run left
	// on origin with no open PR, recorded by the dispatcher on a re-pick so the
	// final push may lease on exactly that SHA. Empty when there was none.
	// GH-5864.
	InheritedHead string
	// ContinueBranchSHA is the head a pre-PR hold pushed to TaskBranch, set when
	// the dispatcher admits the re-armed issue so the worker's rebuilt task
	// continues that branch. Empty for every other task. GH-6233.
	ContinueBranchSHA string
	// FromPR is the pull request an autopilot fix ticket names in its footer,
	// so the worker's rebuilt task fixes that pull request. 0 for every other
	// task. GH-6959.
	FromPR int
	// FixFromSHA is the head commit of FromPR the fix ticket names, so the
	// worker's rebuilt task starts from it. Empty for every other task. GH-6959.
	FixFromSHA   string
	FilesChanged int
	LinesAdded   int
	LinesRemoved int
	ModelName    string
	// GH-2807: effort and complexity for cost-by-tier observability
	EffortLevel     string `json:"effort_level,omitempty"`
	ComplexityLevel string `json:"complexity_level,omitempty"`
	// Task queue fields (GH-46) - store task details for deferred execution
	TaskTitle         string
	TaskDescription   string
	TaskBranch        string
	TaskBaseBranch    string
	TaskCreatePR      bool
	TaskVerbose       bool
	TaskSourceAdapter string // Source adapter (e.g., "github", "gitlab", "linear")
	TaskSourceIssueID string // Issue ID in the source adapter
	// GH-2326: persisted Task.Labels so label-driven gates (no-decompose, autopilot-fix, etc.)
	// survive the dispatcher queue → worker round-trip.
	TaskLabels []string
	// Approval decision fields (GH-2667)
	ApprovalRequestID  string
	ApprovalDecision   string
	ApprovalDecisionAt *time.Time
	ApprovalDecisionBy string
	// GH-3028: RSS telemetry
	PeakRSSMB  int
	FinalRSSMB int
	// IsCanary marks this execution as belonging to a synthetic canary
	// sandbox project (GH-4240). Excluded from success-rate/throughput
	// metrics, the metrics hydrator, and dashboard history; the ledger row
	// itself is written identically regardless of this flag.
	IsCanary bool
}

// SaveExecution saves an execution record to the database.
// The execution ID must be unique; duplicate IDs will cause an error.
func (s *Store) SaveExecution(exec *Execution) error {
	labelsJSON, err := marshalLabels(exec.TaskLabels)
	if err != nil {
		return fmt.Errorf("failed to marshal task labels: %w", err)
	}
	// createdAt is stamped in Go (rather than left to the column's
	// DEFAULT CURRENT_TIMESTAMP) so callers that pre-set exec.CreatedAt
	// (tests seeding a fixed time window) get exactly that value persisted,
	// instead of the real insertion wall-clock time silently overriding it.
	// The period queries (GetExecutionsInPeriod, GetBriefMetrics) filter on
	// this column against Go time.Time bounds — letting SQLite pick the
	// timestamp raced the caller's bounds under load (GH-4332).
	//
	// GH-5310: both createdAt and completedAt are normalized to UTC before
	// binding. completed_at is already only ever written via SQL
	// `CURRENT_TIMESTAMP` elsewhere (UTC, offset-less text) — see
	// GetExecutionsForReceipts's GH-5308 note — but callers that hand
	// SaveExecution a pre-set exec.CompletedAt (tests, migrations) must match
	// that same on-disk layout, or the two timestamp columns on one row end
	// up in different zones and any future query joining them is off by the
	// host's UTC offset.
	createdAt := exec.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now()
	}
	createdAt = createdAt.UTC()
	var completedAt *time.Time
	if exec.CompletedAt != nil {
		ca := exec.CompletedAt.UTC()
		completedAt = &ca
	}
	// GH-6249: agent output and error text can carry a configured secret.
	output := secretpatterns.Redact(exec.Output)
	execError := secretpatterns.Redact(exec.Error)
	return s.withRetry("SaveExecution", func() error {
		_, err := s.db.Exec(`
			INSERT INTO executions (id, task_id, project_path, status, output, error, duration_ms, pr_url, commit_sha, created_at, completed_at,
				tokens_input, tokens_output, tokens_total, tokens_cache_read, tokens_cache_write,
				estimated_cost_usd, files_changed, lines_added, lines_removed, model_name,
				task_title, task_description, task_branch, task_base_branch, task_create_pr, task_verbose,
				task_source_adapter, task_source_issue_id, task_labels,
				approval_request_id, effort_level, complexity_level, is_canary,
				key_source, reported_cost_usd, billing_mode, continue_branch_sha,
				from_pr, fix_from_sha)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`, exec.ID, exec.TaskID, exec.ProjectPath, exec.Status, output, execError, exec.DurationMs, exec.PRUrl, exec.CommitSHA, createdAt, completedAt,
			exec.TokensInput, exec.TokensOutput, exec.TokensTotal, exec.TokensCacheRead, exec.TokensCacheWrite,
			exec.EstimatedCostUSD, exec.FilesChanged, exec.LinesAdded, exec.LinesRemoved, exec.ModelName,
			exec.TaskTitle, exec.TaskDescription, exec.TaskBranch, exec.TaskBaseBranch, exec.TaskCreatePR, exec.TaskVerbose,
			exec.TaskSourceAdapter, exec.TaskSourceIssueID, labelsJSON,
			exec.ApprovalRequestID, exec.EffortLevel, exec.ComplexityLevel, exec.IsCanary,
			NormalizeKeySource(exec.KeySource), exec.ReportedCostUSD, NormalizeBillingMode(exec.BillingMode), exec.ContinueBranchSHA,
			exec.FromPR, exec.FixFromSHA)
		return err
	})
}

// marshalLabels serializes labels to JSON; returns "" when the slice is empty
// so the DB column stays compatible with pre-migration rows and default "".
func marshalLabels(labels []string) (string, error) {
	if len(labels) == 0 {
		return "", nil
	}
	b, err := json.Marshal(labels)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// unmarshalLabels parses JSON-encoded labels; empty/whitespace → nil slice.
func unmarshalLabels(s string) []string {
	s = strings.TrimSpace(s)
	if s == "" {
		return nil
	}
	var labels []string
	if err := json.Unmarshal([]byte(s), &labels); err != nil {
		// Legacy / malformed rows: return nil rather than failing the read.
		return nil
	}
	return labels
}

// executionDetailColumns is the full column set for a single Execution row,
// shared by GetExecution and GetLatestExecutionByTaskID.
const executionDetailColumns = `
	id, task_id, project_path, status, output, error, duration_ms, COALESCE(pr_url, ''), commit_sha, created_at, started_at, completed_at,
	COALESCE(tokens_input, 0), COALESCE(tokens_output, 0), COALESCE(tokens_total, 0),
	COALESCE(tokens_cache_read, 0), COALESCE(tokens_cache_write, 0),
	COALESCE(estimated_cost_usd, 0), COALESCE(files_changed, 0), COALESCE(lines_added, 0),
	COALESCE(lines_removed, 0), COALESCE(NULLIF(model_name, ''), 'unknown'),
	COALESCE(task_title, ''), COALESCE(task_description, ''), COALESCE(task_branch, ''),
	COALESCE(task_base_branch, ''), COALESCE(task_create_pr, 0), COALESCE(task_verbose, 0),
	COALESCE(task_source_adapter, ''), COALESCE(task_source_issue_id, ''),
	COALESCE(task_labels, ''),
	COALESCE(approval_request_id, ''), COALESCE(approval_decision, ''),
	approval_decision_at,
	COALESCE(approval_decision_by, ''),
	COALESCE(effort_level, ''), COALESCE(complexity_level, ''),
	COALESCE(is_canary, 0),
	COALESCE(NULLIF(key_source, ''), 'unknown'), reported_cost_usd, branch_pushed,
	COALESCE(inherited_head, ''), COALESCE(NULLIF(billing_mode, ''), 'unknown'),
	COALESCE(continue_branch_sha, ''),
	COALESCE(from_pr, 0), COALESCE(fix_from_sha, '')`

// rowScanner abstracts *sql.Row and *sql.Rows so scanExecutionDetail serves both
// a single QueryRow result and a Query loop (used by ListExecutionsForTask).
type rowScanner interface {
	Scan(dest ...any) error
}

// scanExecutionDetail scans a row selected via executionDetailColumns into an Execution.
func scanExecutionDetail(row rowScanner) (*Execution, error) {
	var exec Execution
	var startedAt sql.NullTime
	var completedAt sql.NullTime
	var approvalDecisionAt sql.NullTime
	var labelsJSON string
	var reportedCost sql.NullFloat64
	var branchPushed sql.NullInt64
	err := row.Scan(&exec.ID, &exec.TaskID, &exec.ProjectPath, &exec.Status, &exec.Output, &exec.Error, &exec.DurationMs, &exec.PRUrl, &exec.CommitSHA, &exec.CreatedAt, &startedAt, &completedAt,
		&exec.TokensInput, &exec.TokensOutput, &exec.TokensTotal, &exec.TokensCacheRead, &exec.TokensCacheWrite,
		&exec.EstimatedCostUSD, &exec.FilesChanged, &exec.LinesAdded, &exec.LinesRemoved, &exec.ModelName,
		&exec.TaskTitle, &exec.TaskDescription, &exec.TaskBranch, &exec.TaskBaseBranch, &exec.TaskCreatePR, &exec.TaskVerbose,
		&exec.TaskSourceAdapter, &exec.TaskSourceIssueID, &labelsJSON,
		&exec.ApprovalRequestID, &exec.ApprovalDecision, &approvalDecisionAt, &exec.ApprovalDecisionBy,
		&exec.EffortLevel, &exec.ComplexityLevel, &exec.IsCanary,
		&exec.KeySource, &reportedCost, &branchPushed, &exec.InheritedHead, &exec.BillingMode, &exec.ContinueBranchSHA,
		&exec.FromPR, &exec.FixFromSHA)
	if err != nil {
		return nil, err
	}
	if branchPushed.Valid {
		v := branchPushed.Int64 != 0
		exec.BranchPushed = &v
	}
	if reportedCost.Valid {
		v := reportedCost.Float64
		exec.ReportedCostUSD = &v
	}
	exec.TaskLabels = unmarshalLabels(labelsJSON)
	if startedAt.Valid {
		exec.StartedAt = &startedAt.Time
	}
	if approvalDecisionAt.Valid {
		exec.ApprovalDecisionAt = &approvalDecisionAt.Time
	}

	if completedAt.Valid {
		exec.CompletedAt = &completedAt.Time
	}

	return &exec, nil
}

// GetExecution retrieves an execution by its unique ID.
// Returns sql.ErrNoRows if the execution is not found.
func (s *Store) GetExecution(id string) (*Execution, error) {
	row := s.db.QueryRow(`SELECT `+executionDetailColumns+` FROM executions WHERE id = ?`, id)
	return scanExecutionDetail(row)
}

// GetLatestExecutionByTaskID returns the most recent execution for a task, matched by
// exact task_id first and falling back to a substring match (e.g. "GH-15" matching
// "GH-15"), scoped to projectPath the same way GetExecutionStatusByTaskID is (empty
// projectPath skips the filter, preserving pre-GH-4352 behavior for callers with no
// project context, e.g. the CLI). Returns sql.ErrNoRows if no execution matches.
func (s *Store) GetLatestExecutionByTaskID(taskID, projectPath string) (*Execution, error) {
	row := s.db.QueryRow(`
		SELECT `+executionDetailColumns+`
		FROM executions
		WHERE (task_id = ? OR task_id LIKE ?) AND (? = '' OR project_path = ?)
		ORDER BY (task_id = ?) DESC, created_at DESC, rowid DESC
		LIMIT 1
	`, taskID, "%"+taskID+"%", projectPath, projectPath, taskID)
	return scanExecutionDetail(row)
}

// GetLatestExecutionByExactTaskID is GetLatestExecutionByTaskID without the
// substring fallback: only rows whose task_id equals taskID match, so "GH-15"
// never returns a "GH-150" row (GH-5996). projectPath scopes the same way (empty
// skips the filter). Returns sql.ErrNoRows if no execution matches.
func (s *Store) GetLatestExecutionByExactTaskID(taskID, projectPath string) (*Execution, error) {
	row := s.db.QueryRow(`
		SELECT `+executionDetailColumns+`
		FROM executions
		WHERE task_id = ? AND (? = '' OR project_path = ?)
		ORDER BY created_at DESC, rowid DESC
		LIMIT 1
	`, taskID, projectPath, projectPath)
	return scanExecutionDetail(row)
}

// ExecutionProjectsByExactTaskID returns the distinct project paths of the
// rows whose task_id equals taskID, sorted (GH-7072). The retry route reads
// it with no project given: issue numbers repeat between repositories, so a
// task id with rows in more than one project needs the caller to name one.
func (s *Store) ExecutionProjectsByExactTaskID(taskID string) ([]string, error) {
	rows, err := s.db.Query(`
		SELECT DISTINCT project_path FROM executions
		WHERE task_id = ?
		ORDER BY project_path
	`, taskID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// GetLatestExecutionByTaskIDExcluding mirrors GetLatestExecutionByTaskID but
// ignores the row identified by excludeID. GH-4141: an epic sub-issue now
// carries its own "running" executions row for the full run duration
// (internal/executor/epic.go finalizeSubIssueExecution), so a caller
// reconciling against a genuinely separate, concurrently-tracked row for the
// same task (GH-3786) must look past its own row to find it.
//
// GH-4352: projectPath scopes the same way GetExecutionStatusByTaskIDExcluding
// does — without it, a task_id collision across projects (e.g. sandbox canary
// reusing a low GH-N also live in another repo) let this adopt the wrong
// project's PR/commit as reconciliation evidence.
func (s *Store) GetLatestExecutionByTaskIDExcluding(taskID, projectPath, excludeID string) (*Execution, error) {
	row := s.db.QueryRow(`
		SELECT `+executionDetailColumns+`
		FROM executions
		WHERE (task_id = ? OR task_id LIKE ?) AND (? = '' OR project_path = ?) AND id != ?
		ORDER BY (task_id = ?) DESC, created_at DESC, rowid DESC
		LIMIT 1
	`, taskID, "%"+taskID+"%", projectPath, projectPath, excludeID, taskID)
	return scanExecutionDetail(row)
}

// ListExecutionsByTaskIDExcluding returns every execution row for taskID
// (exact match, scoped to projectPath), excluding excludeID, newest first —
// the full history, unlike GetLatestExecutionByTaskIDExcluding's single
// "latest by created_at" row.
//
// GH-4381: a caller reconciling a child's outcome must scan every row for a
// terminal one, not just the most recent — a fresh "queued" duplicate row
// can be written after an older terminal "no_op" row and would sort first,
// hiding it from any check that only looks at the latest row (the same
// latest-row-ordering trap HasTerminalCompletion was built to avoid for
// admission gates, GH-4347).
func (s *Store) ListExecutionsByTaskIDExcluding(taskID, projectPath, excludeID string) ([]*Execution, error) {
	rows, err := s.db.Query(`
		SELECT `+executionDetailColumns+`
		FROM executions
		WHERE task_id = ? AND (? = '' OR project_path = ?) AND id != ?
		ORDER BY created_at DESC, rowid DESC
	`, taskID, projectPath, projectPath, excludeID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var executions []*Execution
	for rows.Next() {
		exec, err := scanExecutionDetail(rows)
		if err != nil {
			return nil, err
		}
		executions = append(executions, exec)
	}
	return executions, rows.Err()
}

// ListExecutionsForTask returns every execution recorded for taskID (exact match),
// newest first. Unlike GetLatestExecutionByTaskID (single row, exact-or-substring
// match), this returns the full history so the CLI can render a per-execution
// stage timeline across retries (TASK-379 C4).
//
// GH-4378: task_id is not unique across projects (every freshly onboarded
// repo starts issue numbering at #1 — same collision class as GH-4276), so
// an unscoped lookup interleaves unrelated repos' executions into one
// timeline. projectPath scopes the same way GetLatestExecutionByTaskID does:
// empty projectPath skips the filter (cross-project, for callers that have
// already resolved ambiguity another way, e.g. via ListProjectsForTask).
func (s *Store) ListExecutionsForTask(taskID, projectPath string) ([]*Execution, error) {
	rows, err := s.db.Query(`
		SELECT `+executionDetailColumns+`
		FROM executions
		WHERE task_id = ? AND (? = '' OR project_path = ?)
		ORDER BY created_at DESC, rowid DESC
	`, taskID, projectPath, projectPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var executions []*Execution
	for rows.Next() {
		exec, err := scanExecutionDetail(rows)
		if err != nil {
			return nil, err
		}
		executions = append(executions, exec)
	}
	return executions, rows.Err()
}

// TaskProjectSummary identifies one project's most recent execution for a
// given task_id. Used by `pilot trace` to detect when a task_id collides
// across multiple projects (GH-4378) so it can list candidates instead of
// silently merging their executions into one timeline.
type TaskProjectSummary struct {
	ProjectPath string
	LatestAt    time.Time
}

// ListProjectsForTask returns, for every distinct project_path with a
// recorded execution for taskID, that project's most recent execution
// timestamp — newest first. Scans every row rather than GROUP BY
// MAX(created_at) because the sqlite driver can't map an aggregate
// expression back to time.Time (only declared-typed columns get that
// treatment) — reading created_at directly newest-first and keeping the
// first occurrence per project_path sidesteps that.
func (s *Store) ListProjectsForTask(taskID string) ([]TaskProjectSummary, error) {
	rows, err := s.db.Query(`
		SELECT project_path, created_at
		FROM executions
		WHERE task_id = ?
		ORDER BY created_at DESC, rowid DESC
	`, taskID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	seen := make(map[string]bool)
	var summaries []TaskProjectSummary
	for rows.Next() {
		var projectPath string
		var createdAt time.Time
		if err := rows.Scan(&projectPath, &createdAt); err != nil {
			return nil, err
		}
		if seen[projectPath] {
			continue
		}
		seen[projectPath] = true
		summaries = append(summaries, TaskProjectSummary{ProjectPath: projectPath, LatestAt: createdAt})
	}
	return summaries, rows.Err()
}

// Stage identifies a discrete milestone in an execution's lifecycle. Stage events
// accumulate in execution_events to build an append-only timeline for `pilot trace`
// (TASK-379 C3/C4) — unlike executions.status, a single mutable field, this
// timeline survives autopilot's practice of deleting successful PR state rows.
// Values match the enum in GH-3840.
type Stage string

const (
	StageQueued        Stage = "queued"
	StageSpecValidated Stage = "spec_validated"
	StageRunning       Stage = "running"
	StageClaudeStarted Stage = "claude_started"
	StageDecomposed    Stage = "decomposed"
	// StageImplementationStarted marks a direct (non-epic) task handing off to
	// Claude for real implementation work. GH-3938 wired claude_started/
	// decomposed/completed on the epic-parent path only; GH-4129 wires this
	// value on the direct path so the enum matches the full lifecycle
	// described in GH-3840.
	StageImplementationStarted Stage = "implementation_started"
	StageCommit                Stage = "commit"
	StagePRCreated             Stage = "pr_created"
	// StageWaitingCI mirrors autopilot.StageWaitingCI (types.go) — the PR is
	// waiting for CI checks to complete. GH-4128.
	StageWaitingCI        Stage = "waiting_ci"
	StageCIPassed         Stage = "ci_passed"
	StageCIFailed         Stage = "ci_failed"
	StageAwaitingApproval Stage = "awaiting_approval"
	StageMerged           Stage = "merged"
	StageReleased         Stage = "released"
	StageCompleted        Stage = "completed"
	StageFailed           Stage = "failed"
	StageNoOp             Stage = "no_op"
	StageSkipped          Stage = "skipped"
	StageStalled          Stage = "stalled"
	// StageSuperseded records that an execution was finalized without running
	// (pickup-time) or without opening a PR (pre-PR-create) because its
	// GitHub issue was found closed — GH-4656, closing the 2026-07-31
	// GH-4649 incident window (a retry finished after its issue had already
	// been closed as superseded by a sibling/parent run and opened PR#4653
	// against the closed issue anyway). Detail carries the observed issue
	// state and whether a pilot-superseded label was present.
	StageSuperseded Stage = "superseded"
	// StageResearchPhase records the parallel-research phase's duration and
	// token spend once per direct-path execution (GH-4129). Detail is a JSON
	// object: {"duration_ms","total_tokens","findings"}.
	StageResearchPhase Stage = "research_phase"
	// StageQualityGate records quality.CheckResults timing: one event per
	// gate (detail: {"gate","duration_ms","passed","retry_count"}) plus a
	// trailing summary event (detail: {"total_duration_ms","gate_count"})
	// (GH-4129).
	StageQualityGate Stage = "quality_gate"
	// StageRetryAttempt tags a retried backend invocation with the loop that
	// triggered it (smart_retry, quality_gate_retry, intent_judge_retry) so
	// retry wall-clock share is queryable (GH-4129). Detail is a JSON object:
	// {"loop","attempt"}.
	StageRetryAttempt Stage = "retry_attempt"
	// StageContractEvidence records the Contract Evidence gate's outcome for
	// tasks touching a configured contract_dependencies file (TASK-460
	// doc-vs-wire leg, GH-5009/GH-5012): one event per evaluated field
	// (detail: {"field","cited","verified","rejection_reason"}) plus a
	// trailing summary event (detail: {"required","passed","field_count"}).
	// This is the hard-block gate that fetches and verifies producer source
	// for a diff's wire-contract field citations — distinct from
	// StageQualityGate (build/test/lint) and purely advisory self-review.
	StageContractEvidence Stage = "contract_evidence"
	// StageDecompositionSkipped records that a task classified epic (or at/
	// above decompose.min_complexity) did NOT enter decomposition — the gate
	// and concrete threshold/observed values are carried in Detail as a
	// single-line machine-readable message (GH-4271). Distinct from
	// StageSkipped/StageNoOp, which classify the whole execution's terminal
	// outcome: this stage fires mid-execution while the task still proceeds
	// to direct execution, closing the silent-epic-bypass gap that made a
	// canary run (sandbox#6, 275 words vs min 300) indistinguishable from the
	// TASK-401 defect class without hand-querying execution_events.
	StageDecompositionSkipped Stage = "decomposition_skipped"
	// StageSubIssuesIncomplete records a sub-issue creation coverage gap
	// (GH-4300): fewer sub-issues exist for a decomposed epic than its plan
	// called for, even after retrying transient creation failures. Detail
	// carries "planned=N created=M missing=<titles>". A gap fires this stage
	// instead of StageFailed because the epic parent is deliberately left
	// open (labeled pilot-needs-clarification) rather than terminated —
	// incident 2026-07-14 (pilot-console#1) closed a parent with 1 of 2
	// planned subtasks never dispatched after a transient sub-issue-creation
	// failure went unnoticed.
	StageSubIssuesIncomplete Stage = "sub_issues_incomplete"
	// StageDispatchClaimLost records that a Begin call site (epic sub-issue
	// loop, dispatcher queue path, CLI) lost the execution_claims race for
	// (task_id, project_path, generation) to another dispatch channel —
	// evidence that the atomic claim (TASK-407/GH-4349) did its job instead
	// of a second execution starting silently. Detail carries a short
	// human-readable note naming which sub-issue/task lost the claim.
	StageDispatchClaimLost Stage = "dispatch_claim_lost"
	// StageMemoryGuardRestore records that the GH-4387 protected-memory guard
	// fail-safe-restored a .agent/knowledge/memories/**.md file the execution
	// had deleted while it was still referenced by a .agent/knowledge/graph.json
	// node (GH-4398). One event per restored file; Detail is a JSON object:
	// {"path","node_id"}. Without this, a guard that silently rewrites the
	// branch would be invisible to anyone reviewing the PR or `pilot trace`.
	StageMemoryGuardRestore Stage = "memory_guard_restore"
	// StageWorkPreserved records the GH-4517 harvester backstop firing: the
	// worktree was about to be classified no_op (and deleted by the runner's
	// deferred worktree cleanup) but still had uncommitted changes, so the
	// executor auto-committed them to the task branch as a wip(<task-id>)
	// commit and pushed instead of silently discarding the work. Detail
	// carries the same human-readable message as result.Error (short SHA,
	// branch, "needs manual review" note). Distinct from StageCommit (a
	// normal, agent-authored commit) and StageNoOp (a genuine no-op with
	// nothing to preserve) — this is a rescue path for a session that did
	// real work but never ran `git commit` itself. Incident: pilot-console#26
	// (B8), 2026-07-23 — 44 minutes of completed, test-passing work destroyed
	// before this backstop existed.
	StageWorkPreserved Stage = "work_preserved"
	// StageWorkAdopted records the GH-5709 rescue: the commit
	// StageWorkPreserved auto-committed was green under the project's quality
	// gates, so the executor adopted it as the deliverable and continued the
	// normal push/PR finalisation instead of failing the task. Always paired
	// with a preceding StageWorkPreserved on the same execution. Detail is a
	// human-readable line naming the short SHA, branch and gate result.
	StageWorkAdopted Stage = "work_adopted"
	// StagePrePRReview records the pre-PR review (TASK-620): one event per
	// run of the reviewer or per skip. Detail is a JSON object: {"mode",
	// "verdict","blocking","minor","files_read","duration_ms"} plus "skipped"
	// or "error" when no verdict came back.
	StagePrePRReview Stage = "pre_pr_review"
	// StagePrePRFix records a fix round started on a pre-PR REQUEST-CHANGES
	// (enforce mode only; shadow mode never writes it). Detail is a JSON object:
	// {"status","pre_fix_sha","post_fix_sha","fixed","elapsed_ms"}.
	StagePrePRFix Stage = "pre_pr_fix"
	// StageGithubSideEffect records a GH-4670 post-run audit hit: a GitHub
	// issue in the task's own repo was closed or reopened during the run
	// window OTHER than the issue the session was dispatched to fix — the
	// GH-4649 incident class (an executor session improvised `gh issue
	// close` + a label on a SIBLING issue mid-run). Detail is a JSON object:
	// {"repo","number","title","state","url","task_issue","run_start_at"}.
	// Detective only — no auto-revert; paired with an alert-engine warning
	// (executor/sideeffect_audit.go) for a human operator to judge.
	StageGithubSideEffect Stage = "executor.github_sideeffect"
	// StageCanceled records that an operator ran `pilot task cancel`
	// (GH-4678) against this execution — a deliberate terminal decision,
	// distinct from StageStalled (dead-owner recovery signal, retry-worthy)
	// and StageFailed (an unplanned outcome). Detail carries the operator's
	// reason string. See executor.ExecutionLifecycle.Cancel.
	StageCanceled Stage = "canceled"
	// StageGhGuardDenied records a GH-4671 gh-guard shim denial: the
	// executor session attempted a `gh` CLI call (via its Bash tool) that
	// the policy in executor/ghguard rejected before it reached GitHub —
	// the preventive counterpart to StageGithubSideEffect, which can only
	// see a bad call after the fact. Detail is a JSON object:
	// {"args","reason","task_issue","task_repo"}. Paired with an
	// alert-engine warning (AlertEventTypeGhGuardDenied) for a human
	// operator to judge whether the attempted call indicates a prompt/task
	// problem worth investigating.
	StageGhGuardDenied Stage = "executor.gh_guard_denied"
	// StageGhGuardTestDenialsSuppressed records (GH-5542) how many gh-guard
	// denials in one execution came from Go test binaries (the repo's own
	// unit tests run by the quality gates) and were therefore not journaled
	// individually or alerted. Detail: {"count":N}.
	StageGhGuardTestDenialsSuppressed Stage = "executor.gh_guard_test_denials_suppressed"
	// StageBasePresenceHeld records a GH-5045/GH-5052 claim-path hold: the
	// task's issue body referenced a prerequisite (an explicit "Depends on:
	// #N" ref that is either an open PR or an issue whose attached PR is
	// still open-unmerged, or a backtick-quoted file path missing from the
	// target repo's default branch) that hasn't landed yet, so the
	// dispatcher declined to claim/execute it this cycle. Detail is a
	// human-readable reason string (e.g. "held: prerequisite not on main
	// (referenced PR #123 is still open (not merged))"). Not a terminal
	// status — the task stays queued and is re-checked the next time its
	// project worker is signalled; see ProjectWorker.processQueue and
	// executor/base_presence.go.
	StageBasePresenceHeld Stage = "executor.base_presence_held"
	// StagePreflightSelfHeal records (GH-5901) that the git_clean pre-flight
	// found a direct-mode clone dirty, proved the dirt belonged to a finished
	// Pilot run (pilot/ branch, HEAD pushed, no other running/queued row for
	// the project) and discarded it with a hard reset so the task could
	// proceed. Detail is a JSON object: {"branch","files"}. Lets the finish
	// tripwire and the dashboard attribute a clean clone to the heal.
	StagePreflightSelfHeal Stage = "executor.preflight_self_heal"
	// StageBootstrapStarted records (GH-7097) that a Navigator bootstrap
	// session began: the first event of the bootstrap row (task id
	// "bootstrap-<date>-<8 hex>", one per run; "bootstrap-<date>" before
	// TASK-693), its heartbeat for the orphan-running sweep and the
	// start of its run story. Detail names the project path.
	StageBootstrapStarted Stage = "bootstrap_started"

	// StageMergedElsewhere records that a pull request that is not of a Pilot
	// branch merged and closed the ticket (GH-7305): a person did the work.
	// Written by RecordMergeFromOtherBranch and read by GetWindowedStats. It
	// is not StageMerged, so the merge counters and the run story don't see
	// it, and it is not in terminalEventStages: it says nothing about how the
	// run itself ended.
	StageMergedElsewhere Stage = "merged_elsewhere"
)

// Event represents a single stage-transition record for an execution.
type Event struct {
	ID          int64
	ExecutionID string
	Stage       Stage
	OccurredAt  time.Time
	Detail      string
}

// ErrExecutionNotFound is returned by RecordExecutionEvent when executionID
// has no matching executions row. Callers treat it as a warn-and-skip signal,
// never as a reason to fail the caller's own operation (GH-4244).
var ErrExecutionNotFound = errors.New("execution not found")

// RecordExecutionEvent is the validate-first entry point for writing to the
// execution_events audit trail (GH-4244). It replaces the pattern of calling
// InsertExecutionEvent directly and letting a missing parent row surface as a
// SQLite foreign-key constraint error (FK-787) — instead it confirms the
// executions row exists first and returns ErrExecutionNotFound so the caller
// can log a clean warning and skip the write. This is now the single place
// that guards the executions/execution_events FK; every recordExecutionEvent
// wrapper across the executor and autopilot packages delegates here.
func (s *Store) RecordExecutionEvent(executionID string, stage Stage, detail string) error {
	return recordExecutionEventOn(s.db, executionID, stage, detail)
}

// HasExecutionEventStage reports whether executionID's execution_events
// ledger already carries an entry for stage. Used by heal/backfill passes
// (e.g. GH-4370's release-tag-ancestry reconciliation) so a repeat sweep — or
// a crash between writing the event and draining the row it healed — never
// double-stamps the ladder.
func (s *Store) HasExecutionEventStage(executionID string, stage Stage) (bool, error) {
	var exists bool
	err := s.db.QueryRow(`
		SELECT EXISTS(SELECT 1 FROM execution_events WHERE execution_id = ? AND stage = ?)
	`, executionID, string(stage)).Scan(&exists)
	return exists, err
}

// dbExecer is satisfied by both *sql.DB and *sql.Tx. recordExecutionEventOn is
// generalized over it so the GH-4292 heal paths can run the same validate-first
// check and insert inside their own transaction, atomically with the status
// UPDATE they commit alongside it, instead of hand-rolling a second INSERT.
type dbExecer interface {
	Exec(query string, args ...interface{}) (sql.Result, error)
	QueryRow(query string, args ...interface{}) *sql.Row
}

// recordExecutionEventOn is RecordExecutionEvent's validate-first logic,
// generalized to run against any dbExecer rather than always the Store's own
// s.db connection — see dbExecer's doc comment.
func recordExecutionEventOn(db dbExecer, executionID string, stage Stage, detail string) error {
	row := db.QueryRow(`SELECT `+executionDetailColumns+` FROM executions WHERE id = ?`, executionID)
	if _, err := scanExecutionDetail(row); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: execution_id=%s", ErrExecutionNotFound, executionID)
		}
		return fmt.Errorf("failed to verify execution %s exists: %w", executionID, err)
	}
	_, err := db.Exec(`
		INSERT INTO execution_events (execution_id, stage, occurred_at, detail)
		VALUES (?, ?, ?, ?)
	`, executionID, string(stage), time.Now().UTC(), secretpatterns.Redact(detail))
	return err
}

// InsertExecutionEvent records a stage transition for executionID. occurred_at is
// always the write-time UTC clock, not a caller-supplied value, so the ledger
// can't be back-dated or skewed by local timezone (TASK-379 C2/C3). Most
// callers should use RecordExecutionEvent instead, which validates the parent
// row exists first; this method is exposed for call sites (e.g. tests,
// RecordExecutionEvent itself) that already hold a known-good execution ID.
func (s *Store) InsertExecutionEvent(executionID string, stage Stage, detail string) error {
	detail = secretpatterns.Redact(detail)
	return s.withRetry("InsertExecutionEvent", func() error {
		_, err := s.db.Exec(`
			INSERT INTO execution_events (execution_id, stage, occurred_at, detail)
			VALUES (?, ?, ?, ?)
		`, executionID, string(stage), time.Now().UTC(), detail)
		return err
	})
}

// ListExecutionEvents returns the stage timeline for executionID in chronological
// (occurred_at ASC) order. Returns an empty slice, not an error, for an unknown
// execution ID.
func (s *Store) ListExecutionEvents(executionID string) ([]*Event, error) {
	rows, err := s.db.Query(`
		SELECT id, execution_id, stage, occurred_at, COALESCE(detail, '')
		FROM execution_events
		WHERE execution_id = ?
		ORDER BY occurred_at ASC, id ASC
	`, executionID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var events []*Event
	for rows.Next() {
		var e Event
		var stage string
		if err := rows.Scan(&e.ID, &e.ExecutionID, &stage, &e.OccurredAt, &e.Detail); err != nil {
			return nil, err
		}
		e.Stage = Stage(stage)
		events = append(events, &e)
	}
	return events, rows.Err()
}

// HasCompletedExecution checks whether a genuine completed execution exists for the given task
// and project. "Genuine" means: status=completed, no error, AND at least one deliverable
// (commit_sha or pr_url is set). This mirrors IsTaskShipped in the executor package.
//
// Rows excluded from the count:
//   - status != "completed" (still running/queued/failed)
//   - non-empty error field (orphan recovery, GH-2315)
//   - no commit_sha AND no pr_url (epic-parent rows that produced no real work, TASK-296)
//
// The cross-site invariant — HasCompletedExecution and IsTaskShipped always agree — is enforced
// by internal/integration/task_completion_invariant_test.go.
func (s *Store) HasCompletedExecution(taskID, projectPath string) (bool, error) {
	var count int
	err := s.db.QueryRow(`
		SELECT COUNT(*) FROM executions
		WHERE task_id = ? AND project_path = ? AND status = 'completed'
			AND (error IS NULL OR error = '')
			AND (commit_sha != '' OR pr_url != '')
	`, taskID, projectPath).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// CompletedExecutionID returns the id of a genuine completed execution row
// (same definition as HasCompletedExecution) for taskID in projectPath,
// excluding the row excludeID. found is false when no such row exists. GH-5878:
// the stale-running reaper uses this to compare against rows other than the one
// it is about to delete and to log which row satisfied the shortcut.
func (s *Store) CompletedExecutionID(taskID, projectPath, excludeID string) (id string, found bool, err error) {
	err = s.db.QueryRow(`
		SELECT id FROM executions
		WHERE task_id = ? AND project_path = ? AND id != ? AND status = 'completed'
			AND (error IS NULL OR error = '')
			AND (commit_sha != '' OR pr_url != '')
		ORDER BY created_at DESC LIMIT 1
	`, taskID, projectPath, excludeID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return id, true, nil
}

// HasTerminalCompletion reports whether taskID has ANY row in projectPath
// that is terminal in the sense that no further dispatch is warranted:
// either a genuine HasCompletedExecution row (completed with a commit/PR
// deliverable), a no_op row with no error ("nothing to change" is itself
// a legitimate completion — the same definition childCompletionEvidence
// uses in internal/executor/dispatcher.go for decomposed-child evidence),
// a canceled row (GH-4678: an operator ran `pilot task cancel` — that is
// a deliberate "stop dispatching this" decision, not a failure to retry;
// unlike the no_op branch this one does NOT require an empty error, since
// Cancel always records the operator's reason in the error column), or a
// superseded row (GH-5249: see below).
//
// GH-5249: a 'superseded' row is written by notifyExternalClose's
// supersededClose branch (controller.go, GH-5247/PR#5248) when a healthy
// continuation hand-off closes a PR without merging — a fix/revision issue
// now owns the work, and the source is left OPEN carrying pilot-superseded
// rather than being retried under its own number ("this issue will not be
// retried automatically under its own number", per the hand-off comment).
// Before this branch existed, that OPEN+pilot-superseded issue had no
// terminal ledger evidence at all: the SDK poller's label-rung skip list has
// no entry for pilot-superseded on the issue itself (only pilot-failed
// routes to a bounded retry budget), so once the ~5min processed-grace
// window expired the poller re-dispatched the source — concurrently with
// the fix issue that already continues the work (the #4818 dual-arm class),
// unbounded, since spawn dedup is keyed per-PR and the source body carries
// no iteration meta for the cascade limit to read. Counting 'superseded' as
// terminal here closes that gap; the hand-off comment's promise and the
// ledger now agree.
//
// GH-5139/GH-5249: "canceled"/"superseded" here are defaults, not an
// unconditional forever — the GitHub admission path (cmd/pilot's
// terminalCompletionChecker) independently probes for genuine re-arm
// evidence (issue relabeled/reopened after the cancel/supersede) and, when
// found, calls ReclassifyCanceledForRearm/ReclassifySupersededForRearm to
// demote the row to 'failed' BEFORE this ever runs again, so a re-armed
// task_id naturally stops counting as terminal here too — this function
// itself never consults GitHub state and keeps treating a still-canceled or
// still-superseded row as done, which is the correct default for every
// caller that has no re-arm evidence of its own.
//
// GH-4347: deliberately an ANY-row check, unlike childCompletionEvidence's
// no_op fallback (which inspects only GetLatestExecutionByTaskID's most
// recent row — correct for that call site, where "latest" is the child's
// only prior attempt). Here the caller is specifically re-checking
// admission for a task_id that may already have a fresh "queued" duplicate
// row alongside an earlier no_op row — the fresh row would be "latest" and
// would wrongly hide the terminal no_op if this used the same latest-only
// definition. Scanning every row for the task avoids that ordering trap.
//
// GH-5399: 'needs_human' counts as terminal here too. A holdPushedBranch
// row means salvaged work was pushed and handed off for manual review —
// there is nothing left for a fresh retry generation to redo, and
// nextRetryGeneration consults this function precisely to decide that.
// Without this, a needs_human row (which TerminalStatus/terminalExecutionStatuses
// now also treat as terminal) would still look "not done" here and could be
// handed a brand new generation on top of the held branch.
//
// GH-5414: like 'canceled'/'superseded' above, 'needs_human' here is a
// default, not an unconditional forever — cmd/pilot's terminalCompletionChecker
// independently probes for genuine re-arm evidence (issue open + trigger
// label present + pilot-needs-human label removed + a qualifying event after
// the hold) and, when found, calls ReclassifyNeedsHumanForRearm to demote the
// row to 'failed' BEFORE this ever runs again — restoring the re-admission
// path that counting needs_human as terminal here removed. This function
// itself never consults GitHub state and keeps treating a still-held row as
// done, which is the correct default for every caller with no re-arm
// evidence of its own.
func (s *Store) HasTerminalCompletion(taskID, projectPath string) (bool, error) {
	completed, err := s.HasCompletedExecution(taskID, projectPath)
	if err != nil {
		return false, err
	}
	if completed {
		return true, nil
	}

	var count int
	err = s.db.QueryRow(`
		SELECT COUNT(*) FROM executions
		WHERE task_id = ? AND project_path = ? AND (
			(status = 'no_op' AND (error IS NULL OR error = ''))
			OR status = 'canceled'
			OR status = 'superseded'
			OR status = 'needs_human'
		)
	`, taskID, projectPath).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// LatestCanceledExecution returns the most recent status='canceled' row for
// taskID/projectPath — exact task_id match, mirroring HasTerminalCompletion's
// own query rather than GetLatestExecutionByTaskID's fuzzy LIKE fallback,
// since a caller uses this to act on precisely the row that query counted.
// found=false when no canceled row exists — e.g. the caller's terminal
// evidence came from a genuine completed/no_op row instead, which GH-5139's
// re-arm path must never touch.
//
// completed_at on the returned row is the cancel timestamp
// (UpdateExecutionStatusIfNotTerminal stamps it CURRENT_TIMESTAMP on every
// terminal transition, cancel included) — the reference point GH-5139 compares
// GitHub issue-event timestamps against to decide whether a relabel/reopen
// happened AFTER the cancel, not before it.
func (s *Store) LatestCanceledExecution(taskID, projectPath string) (exec *Execution, found bool, err error) {
	row := s.db.QueryRow(`
		SELECT `+executionDetailColumns+`
		FROM executions
		WHERE task_id = ? AND project_path = ? AND status = 'canceled'
		ORDER BY completed_at DESC, rowid DESC
		LIMIT 1
	`, taskID, projectPath)
	exec, err = scanExecutionDetail(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return exec, true, nil
}

// ReclassifyCanceledForRearm demotes every status='canceled' row for
// taskID/projectPath to 'failed' with reason recorded, GH-5139's re-arm
// counterpart to ReclassifyCompletionAsFailed's "demote, don't delete" idiom
// — the row (and its history) stays visible to `pilot trace`, but a 'failed'
// row is not terminal per HasTerminalCompletion, so the ordinary
// nextRetryGeneration retry-with-backoff/hard-cap path (internal/executor/
// dispatcher.go) grants the next generation exactly the way it would for any
// other post-failure retry — no bespoke bypass of those invariants.
//
// Callers must independently confirm GitHub-side re-arm evidence (issue
// open + carries the trigger label + a labeled/reopened event after the
// cancel timestamp LatestCanceledExecution returned) before calling this —
// it does not itself decide re-arm eligibility.
func (s *Store) ReclassifyCanceledForRearm(taskID, projectPath, reason string) error {
	reason = secretpatterns.Redact(reason) // GH-6266
	return s.withRetry("ReclassifyCanceledForRearm", func() error {
		_, err := s.db.Exec(`
			UPDATE executions
			SET status = 'failed', error = ?, completed_at = CURRENT_TIMESTAMP
			WHERE task_id = ? AND project_path = ? AND status = 'canceled'
		`, reason, taskID, projectPath)
		return err
	})
}

// LatestStalledExecution returns the most recent status='stalled' row for
// taskID/projectPath — GH-5212's counterpart to LatestCanceledExecution,
// extending GH-5139's re-arm pattern from operator-canceled rows to
// escalate-and-hold stalls (repick hard cap / identical-failure streak,
// internal/executor/dispatcher.go's escalateStalledTask). Exact task_id +
// status match, same as LatestCanceledExecution: filtering on the literal
// status='stalled' column is what keeps this safe against the GH-4347
// ordering trap (a fresh 'queued' row for the same task_id sitting alongside
// the old stalled one) — a queued row simply never matches this WHERE
// clause, so it can never be mistaken for the stalled row callers act on.
// found=false when no stalled row exists.
//
// completed_at on the returned row is the stall timestamp
// (escalateStalledTask's UpdateExecutionStatus stamps it CURRENT_TIMESTAMP,
// same as every other terminal transition) — the reference point the GH-5212
// re-arm probe compares GitHub issue-event timestamps against to decide
// whether a relabel/reopen happened AFTER the stall, not before it.
func (s *Store) LatestStalledExecution(taskID, projectPath string) (exec *Execution, found bool, err error) {
	row := s.db.QueryRow(`
		SELECT `+executionDetailColumns+`
		FROM executions
		WHERE task_id = ? AND project_path = ? AND status = 'stalled'
		ORDER BY completed_at DESC, rowid DESC
		LIMIT 1
	`, taskID, projectPath)
	exec, err = scanExecutionDetail(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return exec, true, nil
}

// ReclassifyStalledForRearm demotes every status='stalled' row for
// taskID/projectPath to 'failed' with reason recorded — GH-5212's
// counterpart to ReclassifyCanceledForRearm, same "demote, don't delete"
// idiom: the row (and its history) stays visible to `pilot trace`, but a
// 'failed' row is not terminal per HasTerminalCompletion, so the ordinary
// nextRetryGeneration retry-with-backoff/hard-cap path
// (internal/executor/dispatcher.go) grants the next generation exactly the
// way it would for any other post-failure retry — no bespoke bypass of
// those invariants. The UPDATE's own `status = 'stalled'` filter is what
// protects against the GH-4347 ordering trap (see LatestStalledExecution):
// a fresh 'queued' row for the same task_id is never touched by this call.
//
// Callers must independently confirm GitHub-side re-arm evidence (issue
// open + carries the trigger label + a labeled/reopened event after the
// stall timestamp LatestStalledExecution returned) before calling this, AND
// must remove the pilot-blocked label from the issue themselves — this
// method only ever touches the store side. A surviving pilot-blocked label
// keeps the poller excluding the issue from candidacy regardless of this
// row's status.
func (s *Store) ReclassifyStalledForRearm(taskID, projectPath, reason string) error {
	reason = secretpatterns.Redact(reason) // GH-6266
	return s.withRetry("ReclassifyStalledForRearm", func() error {
		_, err := s.db.Exec(`
			UPDATE executions
			SET status = 'failed', error = ?, completed_at = CURRENT_TIMESTAMP
			WHERE task_id = ? AND project_path = ? AND status = 'stalled'
		`, reason, taskID, projectPath)
		return err
	})
}

// LatestSupersededExecution returns the most recent status='superseded' row
// for taskID/projectPath — GH-5249's counterpart to LatestCanceledExecution,
// extending the GH-5139 re-arm pattern from operator-canceled rows to
// hand-off supersede closes (notifyExternalClose's supersededClose branch,
// controller.go, GH-5247/PR#5248). Exact task_id + status match, same as
// LatestCanceledExecution: filtering on the literal status='superseded'
// column is what keeps this safe against the GH-4347 ordering trap (a fresh
// 'queued' row for the same task_id sitting alongside the old superseded
// one). found=false when no superseded row exists.
//
// completed_at on the returned row is the supersede timestamp
// (UpdateExecutionStatusIfNotTerminal stamps it CURRENT_TIMESTAMP on every
// terminal transition, supersede included) — the reference point a GH-5249
// re-arm probe compares GitHub issue-event timestamps against to decide
// whether a relabel/reopen happened AFTER the supersede, not before it.
func (s *Store) LatestSupersededExecution(taskID, projectPath string) (exec *Execution, found bool, err error) {
	row := s.db.QueryRow(`
		SELECT `+executionDetailColumns+`
		FROM executions
		WHERE task_id = ? AND project_path = ? AND status = 'superseded'
		ORDER BY completed_at DESC, rowid DESC
		LIMIT 1
	`, taskID, projectPath)
	exec, err = scanExecutionDetail(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return exec, true, nil
}

// ReclassifySupersededForRearm demotes every status='superseded' row for
// taskID/projectPath to 'failed' with reason recorded — GH-5249's
// counterpart to ReclassifyCanceledForRearm, same "demote, don't delete"
// idiom: the row (and its history) stays visible to `pilot trace`, but a
// 'failed' row is not terminal per HasTerminalCompletion, so the ordinary
// nextRetryGeneration retry-with-backoff/hard-cap path
// (internal/executor/dispatcher.go) grants the next generation exactly the
// way it would for any other post-failure retry — no bespoke bypass of
// those invariants. The UPDATE's own `status = 'superseded'` filter is what
// protects against the GH-4347 ordering trap (see LatestSupersededExecution):
// a fresh 'queued' row for the same task_id is never touched by this call.
//
// Callers must independently confirm GitHub-side re-arm evidence (issue
// open + carries the trigger label + a labeled/reopened event after the
// supersede timestamp LatestSupersededExecution returned) before calling
// this — it does not itself decide re-arm eligibility. Unlike
// ReclassifyStalledForRearm's pilot-blocked label, a surviving
// pilot-superseded label does not exclude the issue from poller candidacy
// (that is the root defect GH-5249 fixes), so removing it is a hygiene step
// for the caller, not a correctness requirement of this method.
func (s *Store) ReclassifySupersededForRearm(taskID, projectPath, reason string) error {
	reason = secretpatterns.Redact(reason) // GH-6266
	return s.withRetry("ReclassifySupersededForRearm", func() error {
		_, err := s.db.Exec(`
			UPDATE executions
			SET status = 'failed', error = ?, completed_at = CURRENT_TIMESTAMP
			WHERE task_id = ? AND project_path = ? AND status = 'superseded'
		`, reason, taskID, projectPath)
		return err
	})
}

// LatestNeedsHumanExecution returns the most recent status='needs_human' row
// for taskID/projectPath — GH-5414's counterpart to LatestCanceledExecution,
// extending the GH-5139 re-arm pattern to holdPushedBranch's hand-off status
// (GH-5399/PR#5402). Exact task_id + status match, same as
// LatestCanceledExecution: filtering on the literal status='needs_human'
// column is what keeps this safe against the GH-4347 ordering trap (a fresh
// 'queued' row for the same task_id sitting alongside the old needs_human
// one). found=false when no needs_human row exists.
//
// completed_at on the returned row is the hold timestamp
// (UpdateExecutionStatusIfNotTerminal stamps it CURRENT_TIMESTAMP on every
// terminal transition, needs_human included) — the reference point GH-5414's
// re-arm probe compares GitHub issue-event timestamps against to decide
// whether a label-clear/relabel/reopen happened AFTER the hold, not before
// it.
func (s *Store) LatestNeedsHumanExecution(taskID, projectPath string) (exec *Execution, found bool, err error) {
	row := s.db.QueryRow(`
		SELECT `+executionDetailColumns+`
		FROM executions
		WHERE task_id = ? AND project_path = ? AND status = 'needs_human'
		ORDER BY completed_at DESC, rowid DESC
		LIMIT 1
	`, taskID, projectPath)
	exec, err = scanExecutionDetail(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, false, nil
		}
		return nil, false, err
	}
	return exec, true, nil
}

// ReclassifyNeedsHumanForRearm demotes every status='needs_human' row for
// taskID/projectPath to 'failed' with reason recorded — GH-5414's
// counterpart to ReclassifyCanceledForRearm, same "demote, don't delete"
// idiom: the row (and its history) stays visible to `pilot trace`, but a
// 'failed' row is not terminal per HasTerminalCompletion, so the ordinary
// nextRetryGeneration retry-with-backoff/hard-cap path
// (internal/executor/dispatcher.go) grants the next generation exactly the
// way it would for any other post-failure retry — no bespoke bypass of those
// invariants. The UPDATE's own `status = 'needs_human'` filter is what
// protects against the GH-4347 ordering trap (see LatestNeedsHumanExecution):
// a fresh 'queued' row for the same task_id is never touched by this call.
//
// Callers must independently confirm GitHub-side re-arm evidence (issue open
// + carries the trigger label + does NOT carry pilot-needs-human + a
// labeled/reopened/unlabeled(pilot-needs-human) event after the hold
// timestamp LatestNeedsHumanExecution returned) before calling this — it
// does not itself decide re-arm eligibility.
func (s *Store) ReclassifyNeedsHumanForRearm(taskID, projectPath, reason string) error {
	reason = secretpatterns.Redact(reason) // GH-6266
	return s.withRetry("ReclassifyNeedsHumanForRearm", func() error {
		_, err := s.db.Exec(`
			UPDATE executions
			SET status = 'failed', error = ?, completed_at = CURRENT_TIMESTAMP
			WHERE task_id = ? AND project_path = ? AND status = 'needs_human'
		`, reason, taskID, projectPath)
		return err
	})
}

// decomposedChildRefRegex extracts "#123"-style issue references from a
// StageDecomposed execution_events detail string, e.g. "decomposed into 2
// children: #4212, #4213" (see executor.formatDecomposedChildrenSummary).
var decomposedChildRefRegex = regexp.MustCompile(`#(\d+)`)

// GetDecomposedChildTaskIDs returns the child task IDs (formatted "GH-<n>",
// matching the task_id convention sub-issue dispatch uses) parsed from the
// most recent StageDecomposed execution_events entry recorded for
// taskID/projectPath, and whether any decomposed event was found at all.
//
// GH-4216 (Defect A, fix 3): backs the cross-task-id dispatch guard, which
// tells a genuinely-fresh task apart from an epic parent whose children
// already shipped. HasCompletedExecution(taskID, ...) alone can never see
// this — an epic parent that produced no direct deliverable of its own
// (TASK-296, epic-parent no-deliverable rows excluded there) never satisfies
// it, no matter how done its children are.
func (s *Store) GetDecomposedChildTaskIDs(taskID, projectPath string) ([]string, bool, error) {
	var detail string
	err := s.db.QueryRow(`
		SELECT COALESCE(e.detail, '')
		FROM execution_events e
		JOIN executions x ON x.id = e.execution_id
		WHERE x.task_id = ? AND x.project_path = ? AND e.stage = ?
		ORDER BY e.occurred_at DESC, e.id DESC
		LIMIT 1
	`, taskID, projectPath, string(StageDecomposed)).Scan(&detail)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}

	matches := decomposedChildRefRegex.FindAllStringSubmatch(detail, -1)
	if len(matches) == 0 {
		return nil, true, nil
	}
	seen := make(map[string]bool, len(matches))
	childIDs := make([]string, 0, len(matches))
	for _, m := range matches {
		id := "GH-" + m[1]
		if !seen[id] {
			seen[id] = true
			childIDs = append(childIDs, id)
		}
	}
	return childIDs, true, nil
}

// decomposedDetailRegex matches the well-formed "decomposed into N children:
// #a, #b, #c" detail string emitted by executor.formatDecomposedChildrenSummary
// (internal/executor/epic.go). Group 1 captures the raw child-ref list.
var decomposedDetailRegex = regexp.MustCompile(`^decomposed into \d+ children:\s*(.*)$`)

// childIssueNumberRegex matches a single "#123" child reference within the
// list captured by decomposedDetailRegex.
var childIssueNumberRegex = regexp.MustCompile(`^#(\d+)$`)

// GetDecomposedChildren returns the child issue numbers parsed from the most
// recent StageDecomposed execution_events entry recorded for taskID (across
// all projects — unlike GetDecomposedChildTaskIDs, this is not project-path
// scoped), and whether a well-formed decomposed event was found.
//
// Returns (childIssueNumbers, true) when the latest StageDecomposed detail
// matches the "decomposed into N children: #a, #b, #c" format. Returns
// (nil, false) when no StageDecomposed event exists for taskID, and
// (nil, false) with a warning log when a StageDecomposed event exists but
// its detail string is malformed (missing colon, non-numeric child ref, or
// an empty child list) — a shape the trusted emitter should never produce,
// but one that must not be silently treated as "absent".
func (s *Store) GetDecomposedChildren(taskID string) ([]string, bool) {
	var detail string
	err := s.db.QueryRow(`
		SELECT COALESCE(e.detail, '')
		FROM execution_events e
		JOIN executions x ON x.id = e.execution_id
		WHERE x.task_id = ? AND e.stage = ?
		ORDER BY e.occurred_at DESC, e.id DESC
		LIMIT 1
	`, taskID, string(StageDecomposed)).Scan(&detail)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false
	}
	if err != nil {
		slog.Warn("GetDecomposedChildren: query failed", "task_id", taskID, "error", err)
		return nil, false
	}

	m := decomposedDetailRegex.FindStringSubmatch(detail)
	if m == nil {
		slog.Warn("GetDecomposedChildren: malformed decomposed detail string", "task_id", taskID, "detail", detail)
		return nil, false
	}

	childList := strings.TrimSpace(m[1])
	if childList == "" {
		slog.Warn("GetDecomposedChildren: decomposed detail has empty child list", "task_id", taskID, "detail", detail)
		return nil, false
	}

	tokens := strings.Split(childList, ",")
	children := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		tok = strings.TrimSpace(tok)
		cm := childIssueNumberRegex.FindStringSubmatch(tok)
		if cm == nil {
			slog.Warn("GetDecomposedChildren: malformed child reference in decomposed detail", "task_id", taskID, "detail", detail, "token", tok)
			return nil, false
		}
		children = append(children, cm[1])
	}

	return children, true
}

// InvalidateCompletion deletes genuine completed execution records for the given task and
// project, allowing re-dispatch. Targets only rows that HasCompletedExecution would count
// (status='completed', no error, at least one deliverable), leaving orphan-recovered rows
// and epic-parent no-deliverable rows untouched.
func (s *Store) InvalidateCompletion(taskID, projectPath string) error {
	_, err := s.db.Exec(`
		DELETE FROM executions
		WHERE task_id = ? AND project_path = ? AND status = 'completed'
			AND (error IS NULL OR error = '')
			AND (commit_sha != '' OR pr_url != '')
	`, taskID, projectPath)
	if err != nil {
		return fmt.Errorf("invalidate completion for %s at %s: %w", taskID, projectPath, err)
	}
	return nil
}

// ReclassifyCompletionAsFailed demotes genuine completed execution records (the
// same rows HasCompletedExecution would count: status='completed', no error, at
// least one deliverable) to status='failed' with reason recorded in the error
// column. GH-3818/D10: called by autopilot the moment it observes a PR closed
// without merging, so a "completed" row can never outlive the PR it was built
// on — without this, HasCompletedExecution keeps trusting the stale row forever
// and the poller re-marks the issue pilot-done on every subsequent poll even
// though the deliverable was discarded.
//
// projectPath follows SelfHealExecutionAfterMerge's scoping convention: empty
// drops the scope and matches by task_id alone (legacy single-repo callers).
// A later merge (human recovery PR, retried issue) heals the row back to
// "completed" via SelfHealExecutionAfterMerge, so this is not a one-way trip.
func (s *Store) ReclassifyCompletionAsFailed(taskID, projectPath, reason string) error {
	reason = secretpatterns.Redact(reason)
	return s.withRetry("ReclassifyCompletionAsFailed", func() error {
		_, err := s.db.Exec(`
			UPDATE executions
			SET status = 'failed',
				error = ?,
				completed_at = CURRENT_TIMESTAMP
			WHERE task_id = ? AND (? = '' OR project_path = ?) AND status = 'completed'
				AND (error IS NULL OR error = '')
				AND (commit_sha != '' OR pr_url != '')
		`, reason, taskID, projectPath, projectPath)
		return err
	})
}

// ReclassifyCompletionAsSuperseded is ReclassifyCompletionAsFailed's sibling
// for the GH-4701 case: a completed execution row whose PR was closed
// because an operator deliberately closed the issue as not-planned (or a
// prior stage already tagged the close pilot-superseded — e.g. a
// sibling/duplicate execution delivered the same scope first), not because
// anything actually failed. Demoting to "failed" here would render the row
// as a pipeline failure in HISTORY (the 2026-08-03 #4655 cluster: 6 of 43
// rows misread that way); "superseded" is a muted, distinct outcome instead
// (see internal/dashboard/stage_strip.go's mutedOutcomes).
func (s *Store) ReclassifyCompletionAsSuperseded(taskID, projectPath, reason string) error {
	reason = secretpatterns.Redact(reason)
	return s.withRetry("ReclassifyCompletionAsSuperseded", func() error {
		_, err := s.db.Exec(`
			UPDATE executions
			SET status = 'superseded',
				error = ?,
				completed_at = CURRENT_TIMESTAMP
			WHERE task_id = ? AND (? = '' OR project_path = ?) AND status = 'completed'
				AND (error IS NULL OR error = '')
				AND (commit_sha != '' OR pr_url != '')
		`, reason, taskID, projectPath, projectPath)
		return err
	})
}

// TerminateNonTerminalExecution flips the latest execution row for taskID
// (same created_at DESC, rowid DESC selection as GetExecutionStatusByTaskID)
// to status='failed' when it is still queued/pending/running. GH-4499: covers
// the gap ReclassifyCompletionAsFailed intentionally leaves open — that method
// only ever demotes a genuine "completed" row, so a PR closed externally while
// its execution row was still non-terminal (e.g. the poller never got to mark
// it completed, or it was killed mid-flight) left the row stuck forever. On
// the next daemon restart HydrateFromStore re-seeds that row into the Monitor
// as a running card, and Monitor.ReconcileWithStore (GH-4490) can't rescue it
// because the reconciler trusts the executions row as source of truth.
//
// Only the latest row is eligible — selecting it via the subquery before
// applying the status filter means a newer row from a live retry (which
// would sort first) shields any older non-terminal row from being touched.
//
// projectPath follows ReclassifyCompletionAsFailed's scoping convention:
// empty drops the scope and matches by task_id alone.
func (s *Store) TerminateNonTerminalExecution(taskID, projectPath, reason string) error {
	reason = secretpatterns.Redact(reason)
	return s.withRetry("TerminateNonTerminalExecution", func() error {
		_, err := s.db.Exec(`
			UPDATE executions
			SET status = 'failed',
				error = ?,
				completed_at = CURRENT_TIMESTAMP
			WHERE id = (
				SELECT id FROM executions
				WHERE task_id = ? AND (? = '' OR project_path = ?)
				ORDER BY created_at DESC, rowid DESC
				LIMIT 1
			) AND status IN ('queued', 'pending', 'running')
		`, reason, taskID, projectPath, projectPath)
		return err
	})
}

// TerminateNonTerminalExecutionAsSuperseded is TerminateNonTerminalExecution's
// sibling for the GH-4701 case: see ReclassifyCompletionAsSuperseded's doc
// comment for when this applies over the "failed" variant.
func (s *Store) TerminateNonTerminalExecutionAsSuperseded(taskID, projectPath, reason string) error {
	reason = secretpatterns.Redact(reason)
	return s.withRetry("TerminateNonTerminalExecutionAsSuperseded", func() error {
		_, err := s.db.Exec(`
			UPDATE executions
			SET status = 'superseded',
				error = ?,
				completed_at = CURRENT_TIMESTAMP
			WHERE id = (
				SELECT id FROM executions
				WHERE task_id = ? AND (? = '' OR project_path = ?)
				ORDER BY created_at DESC, rowid DESC
				LIMIT 1
			) AND status IN ('queued', 'pending', 'running')
		`, reason, taskID, projectPath, projectPath)
		return err
	})
}

// ErrApprovalAlreadyDecided is returned by SetApprovalDecision when the
// execution row linked to requestID already carries a non-empty
// approval_decision. Distinguished from sql.ErrNoRows (no linked row at
// all — an unlinked/unknown request) so callers can tell "already decided"
// (409) apart from "nothing to decide" (GH-4757 / PR#4752 review).
var ErrApprovalAlreadyDecided = errors.New("approval already decided")

// SetApprovalDecision records an approval decision on the execution linked to requestID.
// It sets approval_decision, approval_decision_at, and approval_decision_by on the row
// whose approval_request_id matches. The UPDATE is guarded by
// `AND approval_decision = ”` so two racing callers (e.g. a POST racing a
// Telegram/Slack button tap, or two concurrent POSTs) can never both win: only
// the first writer's UPDATE matches a row, the second affects zero rows and
// gets ErrApprovalAlreadyDecided rather than silently overwriting the first
// decision (GH-4757 / PR#4752 review — previously unguarded, last writer won).
// Returns sql.ErrNoRows if no row is linked to requestID at all (unlinked
// request — SetApprovalRequestID is best-effort and may never have run).
func (s *Store) SetApprovalDecision(ctx context.Context, requestID string, decision string, by string) error {
	if requestID == "" {
		return sql.ErrNoRows
	}
	return s.withRetry("SetApprovalDecision", func() error {
		result, err := s.db.ExecContext(ctx, `
			UPDATE executions
			SET approval_decision    = ?,
			    approval_decision_at = CURRENT_TIMESTAMP,
			    approval_decision_by = ?
			WHERE approval_request_id = ? AND COALESCE(approval_decision, '') = ''
		`, decision, by, requestID)
		if err != nil {
			return fmt.Errorf("SetApprovalDecision: %w", err)
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("SetApprovalDecision rows affected: %w", err)
		}
		if rows > 0 {
			return nil
		}

		// Zero rows: either no row is linked to requestID (unlinked request),
		// or a row is linked but the guard just rejected it because it's
		// already decided. Distinguish with a follow-up read.
		var existingDecision string
		checkErr := s.db.QueryRowContext(ctx, `
			SELECT COALESCE(approval_decision, '') FROM executions
			WHERE approval_request_id = ?
			ORDER BY created_at DESC LIMIT 1
		`, requestID).Scan(&existingDecision)
		if checkErr != nil {
			if errors.Is(checkErr, sql.ErrNoRows) {
				return sql.ErrNoRows
			}
			return fmt.Errorf("SetApprovalDecision existence check: %w", checkErr)
		}
		if existingDecision != "" {
			return ErrApprovalAlreadyDecided
		}
		return sql.ErrNoRows
	})
}

// SetApprovalRequestID records the approval request ID on the most-recent execution
// row for the given task. Must be called after SubmitApprovalRequest succeeds so
// that SetApprovalDecision's WHERE clause can later match the row.
// Returns sql.ErrNoRows when no execution row exists for taskID yet.
//
// GH-5599: a NEW request ID clears any decision left on the row by a previous
// request. A PR can be re-escalated (rebase / infra retry → CI re-pass → hold
// again) and the same execution row then carries the second request; without
// the reset, SetApprovalDecision's empty-decision guard would reject
// the fresh decision as already-decided. Re-recording the same ID keeps the row.
func (s *Store) SetApprovalRequestID(ctx context.Context, taskID, requestID string) error {
	if taskID == "" || requestID == "" {
		return nil
	}
	return s.withRetry("SetApprovalRequestID", func() error {
		result, err := s.db.ExecContext(ctx, `
			UPDATE executions
			SET approval_decision    = CASE WHEN COALESCE(approval_request_id, '') = ? THEN approval_decision ELSE '' END,
			    approval_decision_at = CASE WHEN COALESCE(approval_request_id, '') = ? THEN approval_decision_at ELSE NULL END,
			    approval_decision_by = CASE WHEN COALESCE(approval_request_id, '') = ? THEN approval_decision_by ELSE '' END,
			    approval_request_id  = ?
			WHERE id = (
				SELECT id FROM executions
				WHERE task_id = ?
				ORDER BY created_at DESC
				LIMIT 1
			)
		`, requestID, requestID, requestID, requestID, taskID)
		if err != nil {
			return fmt.Errorf("SetApprovalRequestID: %w", err)
		}
		rows, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("SetApprovalRequestID rows affected: %w", err)
		}
		if rows == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
}

// GetExecutionByApprovalRequestID returns the execution row whose approval_request_id
// matches requestID (populated by SetApprovalRequestID after SubmitApprovalRequest
// succeeds). Used by the gateway approvals API (GH-4748) to join a pending
// approval_pending row to its execution/PR context. Returns sql.ErrNoRows if
// requestID is empty (the column defaults to ” for every non-approval execution,
// so an empty requestID must never be allowed to match) or no execution matches.
func (s *Store) GetExecutionByApprovalRequestID(requestID string) (*Execution, error) {
	if requestID == "" {
		return nil, sql.ErrNoRows
	}
	row := s.db.QueryRow(`SELECT `+executionDetailColumns+` FROM executions WHERE approval_request_id = ? ORDER BY created_at DESC LIMIT 1`, requestID)
	return scanExecutionDetail(row)
}

// GetRecentExecutions returns the most recent executions ordered by creation time.
// The limit parameter specifies the maximum number of executions to return.
// If projectPath is non-empty, only executions for that project are returned.
func (s *Store) GetRecentExecutions(limit int, projectPath string) ([]*Execution, error) {
	// GH-4240: is_canary = 0 excludes the synthetic canary sandbox from
	// dashboard queue/history — its executions are still fully persisted,
	// just not surfaced here.
	const base = `
		SELECT id, task_id, project_path, status, output, error, duration_ms, pr_url, commit_sha, created_at, completed_at,
			COALESCE(task_title, ''), COALESCE(task_description, ''), COALESCE(task_branch, ''),
			COALESCE(task_base_branch, ''), COALESCE(task_create_pr, 0), COALESCE(task_verbose, 0),
			COALESCE(peak_rss_mb, 0), COALESCE(final_rss_mb, 0)
		FROM executions
		WHERE COALESCE(is_canary, 0) = 0`
	var rows *sql.Rows
	var err error
	if projectPath != "" {
		rows, err = s.db.Query(base+` AND project_path = ? ORDER BY created_at DESC LIMIT ?`, projectPath, limit)
	} else {
		rows, err = s.db.Query(base+` ORDER BY created_at DESC LIMIT ?`, limit)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var executions []*Execution
	for rows.Next() {
		var exec Execution
		var completedAt sql.NullTime
		if err := rows.Scan(&exec.ID, &exec.TaskID, &exec.ProjectPath, &exec.Status, &exec.Output, &exec.Error, &exec.DurationMs, &exec.PRUrl, &exec.CommitSHA, &exec.CreatedAt, &completedAt,
			&exec.TaskTitle, &exec.TaskDescription, &exec.TaskBranch, &exec.TaskBaseBranch, &exec.TaskCreatePR, &exec.TaskVerbose,
			&exec.PeakRSSMB, &exec.FinalRSSMB); err != nil {
			return nil, err
		}
		if completedAt.Valid {
			exec.CompletedAt = &completedAt.Time
		}
		executions = append(executions, &exec)
	}

	return executions, rows.Err()
}

// GetNonTerminalExecutions returns every execution whose status is not in
// terminalExecutionStatuses (i.e. still queued/pending/running), with no
// LIMIT and regardless of age — the active-only counterpart to
// GetRecentExecutions's most-recent-N window (GH-5426). A long-running
// execution can otherwise be hidden behind 50 newer terminal rows, which is
// invisible to a consumer (e.g. an idle-sleep reader) that needs to know
// "is anything still running or queued" rather than "what happened recently".
// If projectPath is non-empty, only executions for that project are
// returned; empty scopes across all projects, matching GetRecentExecutions.
// Canary sandbox executions are excluded (GH-4240), also matching
// GetRecentExecutions.
func (s *Store) GetNonTerminalExecutions(projectPath string) ([]*Execution, error) {
	notTerminal, notTerminalArgs := notTerminalClause()

	base := `
		SELECT id, task_id, project_path, status, output, error, duration_ms, pr_url, commit_sha, created_at, completed_at,
			COALESCE(task_title, ''), COALESCE(task_description, ''), COALESCE(task_branch, ''),
			COALESCE(task_base_branch, ''), COALESCE(task_create_pr, 0), COALESCE(task_verbose, 0),
			COALESCE(peak_rss_mb, 0), COALESCE(final_rss_mb, 0)
		FROM executions
		WHERE COALESCE(is_canary, 0) = 0 AND status NOT IN (` + notTerminal + `)`

	var rows *sql.Rows
	var err error
	if projectPath != "" {
		args := append(append([]interface{}{}, notTerminalArgs...), projectPath)
		rows, err = s.db.Query(base+` AND project_path = ? ORDER BY created_at DESC`, args...)
	} else {
		rows, err = s.db.Query(base+` ORDER BY created_at DESC`, notTerminalArgs...)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var executions []*Execution
	for rows.Next() {
		var exec Execution
		var completedAt sql.NullTime
		if err := rows.Scan(&exec.ID, &exec.TaskID, &exec.ProjectPath, &exec.Status, &exec.Output, &exec.Error, &exec.DurationMs, &exec.PRUrl, &exec.CommitSHA, &exec.CreatedAt, &completedAt,
			&exec.TaskTitle, &exec.TaskDescription, &exec.TaskBranch, &exec.TaskBaseBranch, &exec.TaskCreatePR, &exec.TaskVerbose,
			&exec.PeakRSSMB, &exec.FinalRSSMB); err != nil {
			return nil, err
		}
		if completedAt.Valid {
			exec.CompletedAt = &completedAt.Time
		}
		executions = append(executions, &exec)
	}

	return executions, rows.Err()
}

// Pattern represents a learned pattern from project executions.
// Patterns capture recurring code structures, workflows, or solutions
// that can be applied to future similar tasks.
type Pattern struct {
	ID          int64
	ProjectPath string
	Type        string
	Content     string
	Confidence  float64
	Uses        int
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// SavePattern saves a new pattern or updates an existing one.
// If pattern.ID is zero, a new pattern is inserted; otherwise the existing pattern is updated.
func (s *Store) SavePattern(pattern *Pattern) error {
	if pattern.ID == 0 {
		return s.withRetry("SavePattern", func() error {
			result, err := s.db.Exec(`
				INSERT INTO patterns (project_path, pattern_type, content, confidence)
				VALUES (?, ?, ?, ?)
			`, pattern.ProjectPath, pattern.Type, pattern.Content, pattern.Confidence)
			if err != nil {
				return err
			}
			id, _ := result.LastInsertId()
			pattern.ID = id
			return nil
		})
	}
	return s.withRetry("SavePattern", func() error {
		_, err := s.db.Exec(`
			UPDATE patterns SET content = ?, confidence = ?, uses = uses + 1, updated_at = CURRENT_TIMESTAMP
			WHERE id = ?
		`, pattern.Content, pattern.Confidence, pattern.ID)
		return err
	})
}

// GetPatterns retrieves patterns applicable to a project.
// Returns both project-specific patterns and global patterns (those with no project path).
// Results are ordered by confidence and usage count descending.
func (s *Store) GetPatterns(projectPath string) ([]*Pattern, error) {
	rows, err := s.db.Query(`
		SELECT id, project_path, pattern_type, content, confidence, uses, created_at, updated_at
		FROM patterns WHERE project_path = ? OR project_path IS NULL
		ORDER BY confidence DESC, uses DESC
	`, projectPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var patterns []*Pattern
	for rows.Next() {
		var p Pattern
		var projectPath sql.NullString
		if err := rows.Scan(&p.ID, &projectPath, &p.Type, &p.Content, &p.Confidence, &p.Uses, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		if projectPath.Valid {
			p.ProjectPath = projectPath.String
		}
		patterns = append(patterns, &p)
	}

	return patterns, rows.Err()
}

// Project represents a registered project in Pilot.
// It stores project metadata, Navigator settings, and custom configuration.
type Project struct {
	Path             string
	Name             string
	NavigatorEnabled bool
	LastActive       time.Time
	Settings         map[string]interface{}
}

// SaveProject saves or updates a project in the database.
// If a project with the same path exists, it is updated; otherwise a new record is created.
func (s *Store) SaveProject(project *Project) error {
	settings, _ := json.Marshal(project.Settings)
	return s.withRetry("SaveProject", func() error {
		_, err := s.db.Exec(`
			INSERT INTO projects (path, name, navigator_enabled, settings)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(path) DO UPDATE SET
				name = excluded.name,
				navigator_enabled = excluded.navigator_enabled,
				last_active = CURRENT_TIMESTAMP,
				settings = excluded.settings
		`, project.Path, project.Name, project.NavigatorEnabled, string(settings))
		return err
	})
}

// GetProject retrieves a project by its filesystem path.
// Returns sql.ErrNoRows if the project is not found.
func (s *Store) GetProject(path string) (*Project, error) {
	row := s.db.QueryRow(`
		SELECT path, name, navigator_enabled, last_active, settings
		FROM projects WHERE path = ?
	`, path)

	var p Project
	var settingsStr string
	if err := row.Scan(&p.Path, &p.Name, &p.NavigatorEnabled, &p.LastActive, &settingsStr); err != nil {
		return nil, err
	}

	if settingsStr != "" {
		if err := json.Unmarshal([]byte(settingsStr), &p.Settings); err != nil {
			slog.Warn("failed to unmarshal project settings",
				slog.String("project_path", p.Path),
				slog.Any("error", err))
		}
	}

	return &p, nil
}

// GetAllProjects retrieves all registered projects ordered by last activity time.
func (s *Store) GetAllProjects() ([]*Project, error) {
	rows, err := s.db.Query(`
		SELECT path, name, navigator_enabled, last_active, settings
		FROM projects ORDER BY last_active DESC
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var projects []*Project
	for rows.Next() {
		var p Project
		var settingsStr string
		if err := rows.Scan(&p.Path, &p.Name, &p.NavigatorEnabled, &p.LastActive, &settingsStr); err != nil {
			return nil, err
		}
		if settingsStr != "" {
			if err := json.Unmarshal([]byte(settingsStr), &p.Settings); err != nil {
				slog.Warn("failed to unmarshal project settings",
					slog.String("project_path", p.Path),
					slog.Any("error", err))
			}
		}
		projects = append(projects, &p)
	}

	return projects, rows.Err()
}

// BriefQuery holds parameters for querying execution data within a time period.
// Used for generating daily briefs and reports.
type BriefQuery struct {
	Start    time.Time
	End      time.Time
	Projects []string // Empty = all projects
}

// GetExecutionsInPeriod retrieves executions within the specified time range.
// If query.Projects is non-empty, results are filtered to those projects only.
//
// GH-5310: query.Start/End are normalized to UTC before binding — created_at
// is now always written in UTC (SaveExecution), so an un-normalized local
// bound would carry a different on-disk text layout than the rows it's being
// compared against, silently skewing the window by the host's UTC offset.
func (s *Store) GetExecutionsInPeriod(query BriefQuery) ([]*Execution, error) {
	var rows *sql.Rows
	var err error
	start, end := query.Start.UTC(), query.End.UTC()

	if len(query.Projects) > 0 {
		// Build placeholders for IN clause
		placeholders := ""
		args := make([]interface{}, 0, len(query.Projects)+2)
		args = append(args, start, end)
		for i, p := range query.Projects {
			if i > 0 {
				placeholders += ","
			}
			placeholders += "?"
			args = append(args, p)
		}
		rows, err = s.db.Query(`
			SELECT id, task_id, project_path, status, output, error, duration_ms, pr_url, commit_sha, created_at, completed_at, COALESCE(task_title, '')
			FROM executions
			WHERE created_at >= ? AND created_at < ?
			AND project_path IN (`+placeholders+`)
			ORDER BY created_at DESC
		`, args...)
	} else {
		rows, err = s.db.Query(`
			SELECT id, task_id, project_path, status, output, error, duration_ms, pr_url, commit_sha, created_at, completed_at, COALESCE(task_title, '')
			FROM executions
			WHERE created_at >= ? AND created_at < ?
			ORDER BY created_at DESC
		`, start, end)
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var executions []*Execution
	for rows.Next() {
		var exec Execution
		var completedAt sql.NullTime
		if err := rows.Scan(&exec.ID, &exec.TaskID, &exec.ProjectPath, &exec.Status, &exec.Output, &exec.Error, &exec.DurationMs, &exec.PRUrl, &exec.CommitSHA, &exec.CreatedAt, &completedAt, &exec.TaskTitle); err != nil {
			return nil, err
		}
		if completedAt.Valid {
			exec.CompletedAt = &completedAt.Time
		}
		executions = append(executions, &exec)
	}

	return executions, rows.Err()
}

// GetExecutionsForReceipts retrieves terminal (completed or failed) executions
// whose completed_at falls within the specified time period, for the daily
// receipts digest (GH-5257 / GH-5261). It windows on completed_at rather than
// created_at deliberately: a run's cost is only knowable once it finishes, and
// windowing on created_at let a run started before a digest boundary but
// finishing after it (still "running" at digest time) fall permanently outside
// every digest's window (GH-5261 / PR#5258 review). Unlike GetExecutionsInPeriod,
// it selects the full executionDetailColumns set so callers can read
// cost/diff-size/source-issue fields, and it excludes canary rows
// (COALESCE(is_canary,0)=0, matching GetBriefMetrics) so synthetic sandbox runs
// never contaminate the digest or its totals. Failed rows are included
// deliberately — a failed run still spent money and the digest marks it as such
// rather than hiding its cost from the total.
func (s *Store) GetExecutionsForReceipts(query BriefQuery) ([]*Execution, error) {
	var args []interface{}
	whereClause := "WHERE completed_at >= ? AND completed_at < ? AND status IN ('completed', 'failed') AND COALESCE(is_canary, 0) = 0"
	// GH-5308: completed_at is only ever written as `completed_at =
	// CURRENT_TIMESTAMP` (grep confirms no UPDATE binds it as a Go param) —
	// SQLite's own UTC, offset-less text layout. ReceiptsScheduler.runDigest
	// builds query.Start/End via time.Now().In(loc) using the digest's
	// configured, non-UTC Timezone (default "America/New_York"), so the same
	// local-vs-UTC text mismatch ReapOrphanedClaims had applies here too: on
	// that default config the window silently excludes rows a UTC host would
	// include (or vice versa, depending on the offset's sign). .UTC() aligns
	// the bound text layout with completed_at's.
	args = append(args, query.Start.UTC(), query.End.UTC())

	if len(query.Projects) > 0 {
		placeholders := ""
		for i, p := range query.Projects {
			if i > 0 {
				placeholders += ","
			}
			placeholders += "?"
			args = append(args, p)
		}
		whereClause += " AND project_path IN (" + placeholders + ")"
	}

	rows, err := s.db.Query(`
		SELECT `+executionDetailColumns+`
		FROM executions
		`+whereClause+`
		ORDER BY completed_at ASC
	`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var executions []*Execution
	for rows.Next() {
		exec, err := scanExecutionDetail(rows)
		if err != nil {
			return nil, err
		}
		executions = append(executions, exec)
	}
	return executions, rows.Err()
}

// Anthropic key sources recorded on executions.key_source (GH-5676).
const (
	KeySourcePlatform = "platform"
	KeySourceOwn      = "own"
	KeySourceUnknown  = "unknown"
)

// NormalizeKeySource maps any value to one of platform, own or unknown, so the
// column (and the Prometheus label derived from it) can never carry free text.
func NormalizeKeySource(v string) string {
	switch v {
	case KeySourcePlatform, KeySourceOwn:
		return v
	default:
		return KeySourceUnknown
	}
}

// Billing modes recorded on executions.billing_mode, chat_turns.billing_mode
// and usage_events.billing_mode (GH-6016). They mirror executor.BillingMode.
const (
	BillingModeSubscription = "subscription"
	BillingModeAPIKey       = "api_key"
	BillingModeUnknown      = "unknown"
)

// NormalizeBillingMode maps any value to one of subscription, api_key or
// unknown, so the columns (and the Prometheus label derived from them) can
// never carry free text.
func NormalizeBillingMode(v string) string {
	switch v {
	case BillingModeSubscription, BillingModeAPIKey:
		return v
	default:
		return BillingModeUnknown
	}
}

// MaxExecutionUsageRows caps one GetExecutionUsageSince / GetUsageSince page
// (GH-5676). A var only so tests can lower it; production never assigns it.
var MaxExecutionUsageRows = 1000

// ExecutionUsage is one attributable per-execution usage row (GH-5676).
type ExecutionUsage struct {
	ExecutionID      string
	TaskID           string
	ProjectPath      string
	Status           string
	Model            string
	TokensInput      int64
	TokensOutput     int64
	TokensCacheRead  int64
	TokensCacheWrite int64
	EstimatedCostUSD float64
	ReportedCostUSD  *float64
	KeySource        string
	BillingMode      string // subscription | api_key | unknown (GH-6016)
	StartedAt        *time.Time
	CompletedAt      time.Time
	PRUrl            string
}

// GetExecutionUsageSince returns executions (canary excluded) whose
// completed_at is at or after since (optionally scoped to projectPath), newest first, capped at
// MaxExecutionUsageRows. hasMore reports that more rows exist beyond the cap.
//
// Decision: when the cap bites, the page is the OLDEST MaxExecutionUsageRows
// rows at or after since (returned newest-first), not the newest. A consumer
// that resumes from the page's newest completed_at (the nextSince cursor) then
// walks forward with no gap; keeping the newest rows instead would silently
// drop the older ones between since and the page, and a metering consumer
// cannot recover them. The boundary row is returned again on the next page
// (inclusive since), so consumers dedupe on ExecutionID.
func (s *Store) GetExecutionUsageSince(since time.Time, projectPath string) (rows []ExecutionUsage, hasMore bool, err error) {
	// GH-5308: completed_at is UTC offset-less text; bind since in UTC so the
	// text comparison lines up.
	r, err := s.db.Query(`
		SELECT id, task_id, project_path, status,
			COALESCE(NULLIF(model_name, ''), 'unknown'),
			COALESCE(tokens_input, 0), COALESCE(tokens_output, 0),
			COALESCE(tokens_cache_read, 0), COALESCE(tokens_cache_write, 0),
			COALESCE(estimated_cost_usd, 0), reported_cost_usd,
			COALESCE(NULLIF(key_source, ''), 'unknown'),
			COALESCE(NULLIF(billing_mode, ''), 'unknown'),
			started_at, completed_at, COALESCE(pr_url, '')
		FROM (
			SELECT * FROM executions
			WHERE completed_at >= ? AND COALESCE(is_canary, 0) = 0 AND (? = '' OR project_path = ?)
			ORDER BY completed_at ASC, id ASC
			LIMIT ?
		)
		ORDER BY completed_at DESC, id DESC
	`, since.UTC(), projectPath, projectPath, MaxExecutionUsageRows+1)
	if err != nil {
		return nil, false, fmt.Errorf("failed to query execution usage: %w", err)
	}
	defer func() { _ = r.Close() }()

	for r.Next() {
		var u ExecutionUsage
		var reported sql.NullFloat64
		var started, completed sql.NullTime
		if err := r.Scan(&u.ExecutionID, &u.TaskID, &u.ProjectPath, &u.Status, &u.Model,
			&u.TokensInput, &u.TokensOutput, &u.TokensCacheRead, &u.TokensCacheWrite,
			&u.EstimatedCostUSD, &reported, &u.KeySource, &u.BillingMode, &started, &completed, &u.PRUrl); err != nil {
			return nil, false, fmt.Errorf("failed to scan execution usage: %w", err)
		}
		if reported.Valid {
			v := reported.Float64
			u.ReportedCostUSD = &v
		}
		if started.Valid {
			t := started.Time.UTC()
			u.StartedAt = &t
		}
		u.CompletedAt = completed.Time.UTC()
		rows = append(rows, u)
	}
	if err := r.Err(); err != nil {
		return nil, false, err
	}
	if len(rows) > MaxExecutionUsageRows {
		// The extra row sorts first (newest-first); drop it, it belongs to the next page.
		rows = rows[1:]
		hasMore = true
	}
	return rows, hasMore, nil
}

// Usage row kinds (GH-5690).
const (
	UsageKindExecution = "execution"
	UsageKindChatTurn  = "chat_turn"
)

// UsageRow is one row of the merged executions + chat turns usage feed. A chat
// row carries its chat_turns id in both ExecutionID and TaskID (consumers skip
// rows with an empty TaskID) and its web conversation in ConversationID.
type UsageRow struct {
	ExecutionUsage
	Kind           string
	ConversationID string
}

// GetUsageSince merges GetExecutionUsageSince and the chat_turns rows into one
// page: completed_at at or after since (optionally scoped to projectPath),
// OLDEST first, at most MaxExecutionUsageRows rows in total. hasMore is true
// when either source held more rows than the page returned.
//
// Decision: the merge orders on the parsed UTC completed_at (ties by id), and
// both sources filter with the same UTC-bound `completed_at >= since`, so one
// ordering key covers both tables. Each source is read at its own cap, which is
// enough: any row a source truncated sorts after that source's cap-many
// returned rows, so it cannot belong to the oldest cap rows of the union.
func (s *Store) GetUsageSince(since time.Time, projectPath string) (rows []UsageRow, hasMore bool, err error) {
	limit := MaxExecutionUsageRows
	execs, execMore, err := s.GetExecutionUsageSince(since, projectPath)
	if err != nil {
		return nil, false, err
	}
	chats, err := s.ListChatTurnsSince(since, projectPath, limit+1)
	if err != nil {
		return nil, false, err
	}
	chatMore := len(chats) > limit
	if chatMore {
		chats = chats[:limit]
	}

	all := make([]UsageRow, 0, len(execs)+len(chats))
	// GetExecutionUsageSince returns newest first; walk it backwards.
	for i := len(execs) - 1; i >= 0; i-- {
		all = append(all, UsageRow{ExecutionUsage: execs[i], Kind: UsageKindExecution})
	}
	for _, c := range chats {
		started := c.StartedAt.UTC()
		model := c.Model
		if model == "" {
			model = "unknown" // same fallback as execution rows
		}
		all = append(all, UsageRow{
			ExecutionUsage: ExecutionUsage{
				ExecutionID: c.ID, TaskID: c.ID, ProjectPath: c.ProjectPath, Status: c.Status,
				Model:       model,
				TokensInput: c.TokensInput, TokensOutput: c.TokensOutput,
				TokensCacheRead: c.TokensCacheRead, TokensCacheWrite: c.TokensCacheWrite,
				EstimatedCostUSD: c.EstimatedCostUSD, ReportedCostUSD: c.ReportedCostUSD,
				KeySource: NormalizeKeySource(c.KeySource), BillingMode: NormalizeBillingMode(c.BillingMode),
				StartedAt: &started, CompletedAt: c.CompletedAt.UTC(),
			},
			Kind:           UsageKindChatTurn,
			ConversationID: c.ConversationID,
		})
	}
	sort.SliceStable(all, func(i, j int) bool {
		if !all[i].CompletedAt.Equal(all[j].CompletedAt) {
			return all[i].CompletedAt.Before(all[j].CompletedAt)
		}
		return all[i].ExecutionID < all[j].ExecutionID
	})
	if len(all) > limit {
		all = all[:limit]
		hasMore = true
	}
	return all, hasMore || execMore || chatMore, nil
}

// TaskSourceAdapterChat is the executions.task_source_adapter value of a task
// filed from a chat surface (internal/comms). Chat-filed tasks are not tickets
// and do not count toward the daily ticket cap (GH-5808).
const TaskSourceAdapterChat = "chat"

// BootstrapTaskIDPrefix starts the task id of each Navigator bootstrap row
// (executor.IsBootstrapTaskID). A bootstrap run is not a ticket and does not
// count toward the daily ticket cap (TASK-693). It must equal the prefix of
// the executor package; a test there compares the two.
const BootstrapTaskIDPrefix = "bootstrap-"

// CountDistinctTasksInWindow returns how many distinct task ids have at least
// one execution row created in [start, end) (canary, chat-filed and Navigator
// bootstrap rows excluded). The store is the org scope: there is no per-org column, one
// ledger belongs to one org.
//
// Decision: the window is an instant range, not a calendar day. The caller
// derives start/end from its configured location (a Europe/Berlin day is 23 or
// 25 hours long across a DST change), so this method never does zone math.
// Counting DISTINCT task_id means retry generations of one task count once.
// Web chat turns live in chat_turns, not executions, so they are excluded by
// construction; chat-filed tasks do write executions rows and are excluded by
// their task_source_adapter (GH-5808). created_at is UTC offset-less text, so
// both bounds bind in UTC (GH-5308).
func (s *Store) CountDistinctTasksInWindow(start, end time.Time) (int, error) {
	var n int
	err := s.db.QueryRow(`
		SELECT COUNT(DISTINCT task_id) FROM executions
		WHERE created_at >= ? AND created_at < ? AND COALESCE(is_canary, 0) = 0
		  AND COALESCE(task_source_adapter, '') <> ?
		  AND substr(task_id, 1, ?) <> ?
	`, start.UTC(), end.UTC(), TaskSourceAdapterChat, len(BootstrapTaskIDPrefix), BootstrapTaskIDPrefix).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("failed to count distinct tasks in window: %w", err)
	}
	return n, nil
}

// TaskHasExecutionInWindow reports whether taskID already has an execution row
// created in [start, end) — i.e. it was already counted by
// CountDistinctTasksInWindow for that window, so a retry generation of it is
// not a new ticket (GH-5808). Unlike the count it does not exclude canary or
// chat rows: the caller only asks about a task it is about to count.
func (s *Store) TaskHasExecutionInWindow(taskID string, start, end time.Time) (bool, error) {
	var n int
	err := s.db.QueryRow(`
		SELECT COUNT(1) FROM executions
		WHERE task_id = ? AND created_at >= ? AND created_at < ?
	`, taskID, start.UTC(), end.UTC()).Scan(&n)
	if err != nil {
		return false, fmt.Errorf("failed to check task execution in window: %w", err)
	}
	return n > 0, nil
}

// GetActiveExecutions retrieves all executions with status "running".
func (s *Store) GetActiveExecutions() ([]*Execution, error) {
	rows, err := s.db.Query(`
		SELECT id, task_id, project_path, status, output, error, duration_ms, pr_url, commit_sha, created_at, completed_at
		FROM executions
		WHERE status = 'running'
		ORDER BY created_at DESC
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var executions []*Execution
	for rows.Next() {
		var exec Execution
		var completedAt sql.NullTime
		if err := rows.Scan(&exec.ID, &exec.TaskID, &exec.ProjectPath, &exec.Status, &exec.Output, &exec.Error, &exec.DurationMs, &exec.PRUrl, &exec.CommitSHA, &exec.CreatedAt, &completedAt); err != nil {
			return nil, err
		}
		if completedAt.Valid {
			exec.CompletedAt = &completedAt.Time
		}
		executions = append(executions, &exec)
	}

	return executions, rows.Err()
}

// GetLiveExecutions retrieves all executions that still hold a task: status
// queued, pending, running or decomposed. The stale-label cleaner uses it so a
// queued row (admitted, waiting behind a serial lane or a paused admission) is
// never mistaken for an abandoned task (GH-6171). GetActiveExecutions stays
// running-only for its other callers.
func (s *Store) GetLiveExecutions() ([]*Execution, error) {
	rows, err := s.db.Query(`
		SELECT id, task_id, project_path, status, output, error, duration_ms, pr_url, commit_sha, created_at, completed_at
		FROM executions
		WHERE status IN ('queued', 'pending', 'running', 'decomposed')
		ORDER BY created_at DESC
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var executions []*Execution
	for rows.Next() {
		var exec Execution
		var completedAt sql.NullTime
		if err := rows.Scan(&exec.ID, &exec.TaskID, &exec.ProjectPath, &exec.Status, &exec.Output, &exec.Error, &exec.DurationMs, &exec.PRUrl, &exec.CommitSHA, &exec.CreatedAt, &completedAt); err != nil {
			return nil, err
		}
		if completedAt.Valid {
			exec.CompletedAt = &completedAt.Time
		}
		executions = append(executions, &exec)
	}

	return executions, rows.Err()
}

// FindOrphanedRunningExecutions returns status='running' rows whose task_id is
// NOT in excludeTaskIDs — candidates for the autopilot orphan-running sweep
// (TASK-399/GH-4209). excludeTaskIDs is the caller's in-flight set (e.g. the
// live executor.Monitor's running/queued task IDs), so a genuinely executing
// task is never returned as a candidate for reconciliation.
//
// GH-7097: started_at is read too, so the sweep can measure the age of a row
// that has no execution event yet.
func (s *Store) FindOrphanedRunningExecutions(excludeTaskIDs []string) ([]*Execution, error) {
	query := `
		SELECT id, task_id, project_path, status, output, error, duration_ms, pr_url, commit_sha, created_at, started_at, completed_at, COALESCE(task_branch, '')
		FROM executions
		WHERE status = 'running'`
	args := make([]interface{}, 0, len(excludeTaskIDs))
	if len(excludeTaskIDs) > 0 {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(excludeTaskIDs)), ",")
		query += fmt.Sprintf(" AND task_id NOT IN (%s)", placeholders)
		for _, id := range excludeTaskIDs {
			args = append(args, id)
		}
	}
	query += " ORDER BY created_at ASC"

	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var executions []*Execution
	for rows.Next() {
		var exec Execution
		var startedAt sql.NullTime
		var completedAt sql.NullTime
		if err := rows.Scan(&exec.ID, &exec.TaskID, &exec.ProjectPath, &exec.Status, &exec.Output, &exec.Error, &exec.DurationMs, &exec.PRUrl, &exec.CommitSHA, &exec.CreatedAt, &startedAt, &completedAt, &exec.TaskBranch); err != nil {
			return nil, err
		}
		if startedAt.Valid {
			exec.StartedAt = &startedAt.Time
		}
		if completedAt.Valid {
			exec.CompletedAt = &completedAt.Time
		}
		executions = append(executions, &exec)
	}

	return executions, rows.Err()
}

// orphanedRunningNoEvidenceError is the error stamped on an orphaned running
// row that resolves to 'failed' (no merged PR found). TASK-399/GH-4209.
const orphanedRunningNoEvidenceError = "orphaned running execution: no live process and no merged PR found on pr_url/branch"

// ResolveOrphanedRunningExecution flips one orphan-running candidate (a row
// the caller has already confirmed is not in flight — see
// FindOrphanedRunningExecutions) to a terminal status. prURL non-empty means
// the caller found a merged PR on this row's pr_url or branch, so the row
// heals to 'completed' and prURL is stamped; empty means no merge evidence
// exists, so the row is marked 'failed' — which keeps it eligible for the
// ordinary SelfHealExecutionAfterMerge path if a merge surfaces later, since
// 'failed' is already in that method's non-success IN(...) set.
//
// Guarded by `AND status = 'running'`: a no-op (and therefore idempotent) once
// the row has transitioned through the normal completion path, and safe to
// call repeatedly across sweep ticks. TASK-399/GH-4209.
//
// GH-4292: the status UPDATE and its terminal execution_events row (StageMerged
// when prURL is known, else StageFailed) commit in one transaction — either
// both land or neither does — via recordExecutionEventOn, never a hand-rolled
// INSERT. The UPDATE's `AND status = 'running'` guard makes RowsAffected == 0
// on a second call against an already-healed row, so the event write is skipped
// on repeat calls (idempotent, matching the doc comment above).
func (s *Store) ResolveOrphanedRunningExecution(id, prURL string) error {
	return s.withRetry("ResolveOrphanedRunningExecution", func() error {
		tx, err := s.db.BeginTx(context.Background(), nil)
		if err != nil {
			return fmt.Errorf("begin tx: %w", err)
		}
		defer func() { _ = tx.Rollback() }()

		var result sql.Result
		if prURL != "" {
			result, err = tx.Exec(`
				UPDATE executions
				SET status = 'completed', error = '', completed_at = CURRENT_TIMESTAMP, pr_url = ?
				WHERE id = ? AND status = 'running'
			`, secretpatterns.Redact(prURL), id)
		} else {
			result, err = tx.Exec(`
				UPDATE executions
				SET status = 'failed', error = ?, completed_at = CURRENT_TIMESTAMP
				WHERE id = ? AND status = 'running'
			`, orphanedRunningNoEvidenceError, id)
		}
		if err != nil {
			return err
		}

		affected, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if affected == 0 {
			return tx.Commit()
		}

		stage, detail := StageFailed, orphanedRunningNoEvidenceError
		if prURL != "" {
			stage, detail = StageMerged, secretpatterns.Redact("orphaned running execution resolved: merged "+prURL)
		}
		if err := recordExecutionEventOn(tx, id, stage, detail); err != nil {
			return err
		}

		return tx.Commit()
	})
}

// GetBriefMetrics calculates aggregate metrics for a time period including
// task counts, success rates, average duration, and PR creation statistics.
//
// GH-4742: the canary tenant is excluded from every aggregate below (see
// GetWindowedStats/GetLifetimeTaskCounts for the same COALESCE(is_canary, 0)
// = 0 predicate), and SuccessRate is computed over completed+failed only —
// queued/running rows and neutral terminals (no_op, skipped, declined,
// stalled, rate_limited, infra, superseded, decomposed, canceled) are
// excluded from the rate denominator. TotalTasks remains COUNT(*) as a
// volume stat and is NOT the SuccessRate denominator.
//
// GH-5310: query.Start/End are normalized to UTC before binding — see
// GetExecutionsInPeriod's note on why an un-normalized bound skews the
// window against UTC-written created_at rows.
func (s *Store) GetBriefMetrics(query BriefQuery) (*BriefMetricsData, error) {
	var result BriefMetricsData

	var args []interface{}
	whereClause := "WHERE created_at >= ? AND created_at < ? AND COALESCE(is_canary, 0) = 0"
	args = append(args, query.Start.UTC(), query.End.UTC())

	if len(query.Projects) > 0 {
		placeholders := ""
		for i, p := range query.Projects {
			if i > 0 {
				placeholders += ","
			}
			placeholders += "?"
			args = append(args, p)
		}
		whereClause += " AND project_path IN (" + placeholders + ")"
	}

	// Get counts and averages
	row := s.db.QueryRow(`
		SELECT
			COUNT(*) as total,
			COALESCE(SUM(CASE WHEN status = 'completed' THEN 1 ELSE 0 END), 0) as completed,
			COALESCE(SUM(CASE WHEN status = 'failed' THEN 1 ELSE 0 END), 0) as failed,
			CAST(COALESCE(AVG(CASE WHEN status = 'completed' THEN duration_ms END), 0) AS INTEGER) as avg_duration,
			COALESCE(SUM(CASE WHEN pr_url != '' THEN 1 ELSE 0 END), 0) as prs_created,
			COALESCE(SUM(tokens_total), 0) as total_tokens,
			COALESCE(SUM(estimated_cost_usd), 0) as total_cost
		FROM executions
	`+whereClause, args...)

	if err := row.Scan(&result.TotalTasks, &result.CompletedCount, &result.FailedCount, &result.AvgDurationMs, &result.PRsCreated, &result.TotalTokensUsed, &result.EstimatedCostUSD); err != nil {
		return nil, fmt.Errorf("failed to get metrics: %w", err)
	}

	if attempted := result.CompletedCount + result.FailedCount; attempted > 0 {
		result.SuccessRate = float64(result.CompletedCount) / float64(attempted)
	}

	return &result, nil
}

// BriefMetricsData holds aggregate metrics calculated from execution data.
type BriefMetricsData struct {
	// TotalTasks is COUNT(*) over the canary-excluded period population — a
	// volume stat. It includes queued/running rows and neutral terminals and
	// is NOT the SuccessRate denominator (see SuccessRate).
	TotalTasks     int
	CompletedCount int
	FailedCount    int
	// SuccessRate is CompletedCount / (CompletedCount + FailedCount): the
	// GH-4735 attempt-success rate. In-flight (queued/running) rows and
	// neutral terminals (no_op, skipped, declined, stalled, rate_limited,
	// infra, superseded, decomposed, canceled) are excluded from both the
	// numerator and denominator.
	SuccessRate      float64
	AvgDurationMs    int64
	PRsCreated       int
	TotalTokensUsed  int64
	EstimatedCostUSD float64
}

// GetQueuedTasks returns tasks with status "queued" or "pending" waiting to be executed.
// Results are ordered by creation time ascending (oldest first) up to the specified limit.
// GH-6967: like every select that fills an Execution, it reads from_pr and fix_from_sha.
func (s *Store) GetQueuedTasks(limit int) ([]*Execution, error) {
	rows, err := s.db.Query(`
		SELECT id, task_id, project_path, status, output, error, duration_ms, pr_url, commit_sha, created_at, completed_at,
			COALESCE(from_pr, 0), COALESCE(fix_from_sha, '')
		FROM executions
		WHERE status = 'queued' OR status = 'pending'
		ORDER BY created_at ASC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var executions []*Execution
	for rows.Next() {
		var exec Execution
		var completedAt sql.NullTime
		if err := rows.Scan(&exec.ID, &exec.TaskID, &exec.ProjectPath, &exec.Status, &exec.Output, &exec.Error, &exec.DurationMs, &exec.PRUrl, &exec.CommitSHA, &exec.CreatedAt, &completedAt,
			&exec.FromPR, &exec.FixFromSHA); err != nil {
			return nil, err
		}
		if completedAt.Valid {
			exec.CompletedAt = &completedAt.Time
		}
		executions = append(executions, &exec)
	}

	return executions, rows.Err()
}

// GetQueuedTasksForProject returns queued/pending tasks for a specific project.
// Results are ordered by creation time ascending (oldest first) up to the specified limit.
// This is used by the per-project worker to get the next task to execute.
//
// GH-6281: the worker rebuilds the Task from these rows (buildTaskFromExecution),
// so every column that Begin persists for the runner must be selected here.
// continue_branch_sha and inherited_head were missing, so a task that waited in
// the queue lost its pre-PR hold continuation and was cut from the default branch.
// GH-6959: from_pr and fix_from_sha of a fix ticket ride the same way.
func (s *Store) GetQueuedTasksForProject(projectPath string, limit int) ([]*Execution, error) {
	rows, err := s.db.Query(`
		SELECT id, task_id, project_path, status, output, error, duration_ms, pr_url, commit_sha, created_at, completed_at,
			COALESCE(task_title, ''), COALESCE(task_description, ''), COALESCE(task_branch, ''),
			COALESCE(task_base_branch, ''), COALESCE(task_create_pr, 0), COALESCE(task_verbose, 0),
			COALESCE(task_source_adapter, ''), COALESCE(task_source_issue_id, ''),
			COALESCE(task_labels, ''), COALESCE(is_canary, 0),
			COALESCE(inherited_head, ''), COALESCE(continue_branch_sha, ''),
			COALESCE(from_pr, 0), COALESCE(fix_from_sha, '')
		FROM executions
		WHERE (status = 'queued' OR status = 'pending') AND project_path = ?
		ORDER BY created_at ASC
		LIMIT ?
	`, projectPath, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var executions []*Execution
	for rows.Next() {
		var exec Execution
		var completedAt sql.NullTime
		var labelsJSON string
		if err := rows.Scan(&exec.ID, &exec.TaskID, &exec.ProjectPath, &exec.Status, &exec.Output, &exec.Error, &exec.DurationMs, &exec.PRUrl, &exec.CommitSHA, &exec.CreatedAt, &completedAt,
			&exec.TaskTitle, &exec.TaskDescription, &exec.TaskBranch, &exec.TaskBaseBranch, &exec.TaskCreatePR, &exec.TaskVerbose,
			&exec.TaskSourceAdapter, &exec.TaskSourceIssueID, &labelsJSON, &exec.IsCanary,
			&exec.InheritedHead, &exec.ContinueBranchSHA,
			&exec.FromPR, &exec.FixFromSHA); err != nil {
			return nil, err
		}
		if completedAt.Valid {
			exec.CompletedAt = &completedAt.Time
		}
		exec.TaskLabels = unmarshalLabels(labelsJSON)
		executions = append(executions, &exec)
	}

	return executions, rows.Err()
}

// terminalExecutionStatuses are the statuses that make an executions row's
// outcome final. Shared by UpdateExecutionStatus (which stamps completed_at
// for any of these) and the CAS-guarded writes below (GH-4423): a guarded
// write is rejected once the row's CURRENT status is already one of these,
// so a terminal row can never be silently clobbered by a second terminal
// write racing in after the first one landed.
//
// GH-4243 dead-API audit: "cancelled" (double-L) is confirmed dead as a
// write value — no production call site ever passes it to
// UpdateExecutionStatus, MarkExecutionCompleted, or Begin/Transition/Finish
// (executor.Status has no ExecStatusCancelled constant). It's kept in this
// terminal-state list only defensively — matching monitor.go's separate
// in-memory TaskStatus enum, which does have a StatusCancelled, and matching
// dispatcher.go's WaitForExecution terminal-status switch, which reads
// "cancelled" as a possible historical/manually-written value. Not removed
// since dropping it would silently stop setting completed_at on that
// historical value.
//
// GH-4678: "canceled" (single-L) is the LIVE operator-cancel value written
// by executor.ExecutionLifecycle.Cancel (pilot task cancel). Deliberately
// spelled differently from the dead "cancelled" above so the two never
// collide — "canceled" means "operator terminated this on purpose, never
// re-pick", the opposite intent of "cancelled"'s historical retry-worthy
// connotation.
//
// GH-5408: "needs_human" (holdPushedBranch's hand-off status, GH-5399) was
// added to executor/dispatcher.go's terminalExecutionStatuses and
// adapters/github/cleanup.go's pilotTerminalExecutionStatuses but never
// landed here, so UpdateExecutionStatusIfNotTerminal(id, "needs_human", ...)
// left completed_at NULL and a later terminal write (e.g. "failed") could
// still overwrite the row through this package's own CAS guard — the exact
// clobber GH-4423 built that guard to prevent. "superseded" had the same gap
// (present in dispatcher.go's set, absent here) — it happened not to bite in
// practice because every production writer of status='superseded' uses the
// raw UPDATE queries in ReclassifyCompletionAsSuperseded /
// TerminateNonTerminalExecutionAsSuperseded rather than the CAS-guarded
// UpdateExecutionStatusIfNotTerminal, but closing it keeps this list an
// honest superset instead of relying on every future superseded-writer
// remembering to bypass the guard too. executor's
// TestTerminalExecutionStatusSets_Match parses this list, dispatcher.go's,
// and cleanup.go's out of their source and asserts they stay identical so
// the three copies can't drift apart again.
var terminalExecutionStatuses = []string{
	"completed", "failed", "cancelled", "canceled", "declined", "stalled", "no_op", "rate_limited", "infra", "skipped", "needs_human", "superseded",
}

func isTerminalExecutionStatus(status string) bool {
	for _, t := range terminalExecutionStatuses {
		if status == t {
			return true
		}
	}
	return false
}

// notTerminalClause returns a "status NOT IN (?, ?, ...)" SQL fragment sized
// to terminalExecutionStatuses, plus its matching bind args — the CAS guard
// every UpdateExecutionStatusIfNotTerminal / MarkExecutionCompletedIfNotTerminal
// write appends to its WHERE clause (GH-4423).
func notTerminalClause() (string, []interface{}) {
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(terminalExecutionStatuses)), ",")
	args := make([]interface{}, len(terminalExecutionStatuses))
	for i, st := range terminalExecutionStatuses {
		args[i] = st
	}
	return placeholders, args
}

// UpdateExecutionStatus updates the status of an execution record.
// Optionally sets the error message if provided. Also sets completed_at for terminal states.
func (s *Store) UpdateExecutionStatus(id, status string, errorMsg ...string) error {
	var errStr *string
	if len(errorMsg) > 0 && errorMsg[0] != "" {
		redacted := secretpatterns.Redact(errorMsg[0])
		errStr = &redacted
	}

	// Set completed_at for terminal states.
	if isTerminalExecutionStatus(status) {
		return s.withRetry("UpdateExecutionStatus", func() error {
			_, err := s.db.Exec(`
				UPDATE executions
				SET status = ?, error = COALESCE(?, error), completed_at = CURRENT_TIMESTAMP
				WHERE id = ?
			`, status, errStr, id)
			return err
		})
	}

	// GH-4033: stamp started_at when the worker actually begins running this
	// execution, so the stuck-monitor's clock reference isn't the row's
	// created_at (queue/decomposition time) — a decomposed subtask can sit
	// queued behind a sibling for a while before this fires.
	if status == "running" {
		return s.withRetry("UpdateExecutionStatus", func() error {
			_, err := s.db.Exec(`
				UPDATE executions
				SET status = ?, error = COALESCE(?, error), started_at = CURRENT_TIMESTAMP
				WHERE id = ?
			`, status, errStr, id)
			return err
		})
	}

	return s.withRetry("UpdateExecutionStatus", func() error {
		_, err := s.db.Exec(`
			UPDATE executions
			SET status = ?, error = COALESCE(?, error)
			WHERE id = ?
		`, status, errStr, id)
		return err
	})
}

// UpdateExecutionStatusIfNotTerminal is UpdateExecutionStatus's CAS-guarded
// counterpart (GH-4423). It appends "AND status NOT IN (<terminalExecutionStatuses>)"
// to the WHERE clause, so the write only lands while the row is still
// non-terminal — once a row reaches a terminal status, this method can never
// silently overwrite it with another write.
//
// This closes the TOCTOU in the stale-running/stale-queued reapers
// (dispatcher.go): both gather evidence across several steps
// (HasCompletedExecution, live-worker check, merged-PR check for the running
// reap) and then used to write UpdateExecutionStatus(id, "failed", ...)
// blind — if the row reached a terminal status (e.g. completed) in the gap
// between evidence-gathering and that write, the completed row silently got
// stamped failed. Routed through this guard instead, that write is now
// rejected — logged at ERROR with both the attempted and actual status, so
// the #4404/#4457-class debugging trail has evidence instead of a vanished
// completion.
//
// Returns applied=false with err=nil when the guard rejected the write: this
// is not a failure for the caller to retry or escalate — the row already
// reached its true terminal state through another writer, and the rejection
// itself has already been logged here.
func (s *Store) UpdateExecutionStatusIfNotTerminal(id, status string, errorMsg ...string) (applied bool, err error) {
	var errStr *string
	if len(errorMsg) > 0 && errorMsg[0] != "" {
		redacted := secretpatterns.Redact(errorMsg[0]) // GH-7279
		errStr = &redacted
	}

	var setClause string
	switch {
	case isTerminalExecutionStatus(status):
		setClause = "status = ?, error = COALESCE(?, error), completed_at = CURRENT_TIMESTAMP"
	case status == "running":
		setClause = "status = ?, error = COALESCE(?, error), started_at = CURRENT_TIMESTAMP"
	default:
		setClause = "status = ?, error = COALESCE(?, error)"
	}

	notTerminal, notTerminalArgs := notTerminalClause()

	err = s.withRetry("UpdateExecutionStatusIfNotTerminal", func() error {
		args := append([]interface{}{status, errStr, id}, notTerminalArgs...)
		result, execErr := s.db.Exec(`
			UPDATE executions
			SET `+setClause+`
			WHERE id = ? AND status NOT IN (`+notTerminal+`)
		`, args...)
		if execErr != nil {
			return execErr
		}
		affected, raErr := result.RowsAffected()
		if raErr != nil {
			return raErr
		}
		applied = affected > 0
		return nil
	})
	if err == nil && !applied {
		s.logRejectedTerminalWrite("UpdateExecutionStatusIfNotTerminal", id, status)
	}
	return applied, err
}

// UpdateExecutionStatusIfUnchanged is UpdateExecutionStatus for a caller that
// decided on the row's status and error text (GH-7272): one conditional UPDATE
// that writes only while both are still readStatus and readError, and reports
// whether it did. A NULL error reads as "". Of two callers that decided on the
// same row exactly one gets true, unless the write leaves both columns as they
// were. A row that changed or is missing gives false with a nil error.
func (s *Store) UpdateExecutionStatusIfUnchanged(id, readStatus, readError, status, errorMsg string) (applied bool, err error) {
	var errStr *string
	if errorMsg != "" {
		redacted := secretpatterns.Redact(errorMsg)
		errStr = &redacted
	}

	setClause := "status = ?, error = COALESCE(?, error)"
	switch {
	case isTerminalExecutionStatus(status):
		setClause += ", completed_at = CURRENT_TIMESTAMP"
	case status == "running":
		setClause += ", started_at = CURRENT_TIMESTAMP"
	}

	err = s.withRetry("UpdateExecutionStatusIfUnchanged", func() error {
		result, execErr := s.db.Exec(`
			UPDATE executions
			SET `+setClause+`
			WHERE id = ? AND status = ? AND COALESCE(error, '') = ?
		`, status, errStr, id, readStatus, readError)
		if execErr != nil {
			return execErr
		}
		affected, raErr := result.RowsAffected()
		if raErr != nil {
			return raErr
		}
		applied = affected > 0
		return nil
	})
	return applied, err
}

// ClaimQueuedExecution moves a queued or pending row to running in one
// conditional UPDATE and reports whether this caller won it (GH-6823). It
// writes the same columns as UpdateExecutionStatusIfNotTerminal(id, "running"):
// status and started_at. Unlike that guard, whose "not terminal" condition a
// row already running also meets, the condition here is "queued or pending",
// so of two callers that claim one row exactly one gets true. A row that is
// running, terminal or missing gives false with a nil error.
func (s *Store) ClaimQueuedExecution(id string) (claimed bool, err error) {
	err = s.withRetry("ClaimQueuedExecution", func() error {
		result, execErr := s.db.Exec(`
			UPDATE executions
			SET status = 'running', started_at = CURRENT_TIMESTAMP
			WHERE id = ? AND status IN ('queued', 'pending')
		`, id)
		if execErr != nil {
			return execErr
		}
		affected, raErr := result.RowsAffected()
		if raErr != nil {
			return raErr
		}
		claimed = affected == 1
		return nil
	})
	return claimed, err
}

// logRejectedTerminalWrite logs the ERROR evidence trail for a CAS write
// rejected by UpdateExecutionStatusIfNotTerminal / MarkExecutionCompletedIfNotTerminal
// (GH-4423): both the attempted status and the row's actual current status,
// so a terminal->terminal collision leaves a trace instead of disappearing
// silently.
func (s *Store) logRejectedTerminalWrite(method, id, attemptedStatus string) {
	var current string
	if scanErr := s.db.QueryRow(`SELECT status FROM executions WHERE id = ?`, id).Scan(&current); scanErr != nil {
		slog.Error("CAS-guarded write rejected but failed to read current status for evidence (GH-4423)",
			slog.String("method", method), slog.String("execution_id", id),
			slog.String("attempted_status", attemptedStatus), slog.Any("error", scanErr))
		return
	}
	slog.Error("CAS-guarded write rejected: row already terminal (GH-4423)",
		slog.String("method", method), slog.String("execution_id", id),
		slog.String("attempted_status", attemptedStatus), slog.String("current_status", current))
}

// UpdateExecutionStatusByTaskID updates the status of the most recent execution
// for a given task ID and project path.
//
// GH-4243 dead-API audit: confirmed zero production call sites. It predates
// SelfHealExecutionAfterMerge, which replaced it as autopilot's merge-heal
// path (see internal/autopilot/controller.go's TestSelfHeal* suite, which
// asserts zero calls through the EvalStore.UpdateExecutionStatusByTaskID mock
// on the modern path). Kept — not removed — only because it's still part of
// the EvalStore interface contract; if that interface method is ever dropped,
// this can go with it.
//
// TASK-358: the source scope is the non-success set ('failed', 'no_op', 'stalled')
// rather than 'failed' alone, so an execution the dispatcher now classifies as a
// no-op/stalled outcome still heals to the merged status when its PR lands.
func (s *Store) UpdateExecutionStatusByTaskID(taskID, projectPath, status string) error {
	return s.withRetry("UpdateExecutionStatusByTaskID", func() error {
		_, err := s.db.Exec(`
			UPDATE executions
			SET status = ?, completed_at = CURRENT_TIMESTAMP
			WHERE task_id = ? AND project_path = ? AND status IN ('failed', 'no_op', 'stalled', 'rate_limited', 'infra', 'skipped')
		`, status, taskID, projectPath)
		return err
	})
}

// SelfHealExecutionAfterMerge promotes any non-success row ("failed", "no_op",
// "stalled" — TASK-358) for the given task ID (scoped to projectPath) to
// "completed" and stamps the PR URL so the dashboard reflects the merged outcome.
// Used when autopilot observes a merge for an issue whose previous execution row
// was recorded as a non-success (e.g. user-pushed commits, sub-issue shipped via
// parent epic, or a phantom no-op whose work was already on base). GH-2402.
//
// projectPath MUST be the same value the executor stored in executions.project_path
// — an absolute filesystem path (e.g. /Users/me/proj), NOT an owner/repo slug. The
// scope prevents cross-project clobbering when the same task ID (GH-N is only unique
// per repo) appears in multiple repos. When projectPath is empty the scope is
// dropped and rows match by task_id alone (legacy single-repo behavior); this also
// guards against a caller passing the wrong discriminator silently healing nothing.
// TASK-352.
//
// GH-3818: also clears the error column. Without this, a row healed from
// "failed" (which always carries a non-empty error — every writer of that
// status passes a message) stayed invisible to HasCompletedExecution, which
// excludes rows with a non-empty error even once status flips back to "completed".
//
// GH-4292: the status UPDATE and a terminal execution_events row per healed
// row (StageMerged when prURL is known, else StageFailed) commit in one
// transaction — candidates are selected first, then each is updated and
// logged via recordExecutionEventOn (never a hand-rolled INSERT) before the
// commit. The WHERE clause's status IN(...) set already excludes rows this
// method previously healed, so a repeat call against an already-healed row
// selects zero candidates and writes zero events (idempotent).
//
// GH-4292/GH-4277 backfill: also picks up rows already sitting at "completed"
// (healed by the pre-GH-4292 code, which flipped status but never wrote an
// event) whose execution_events ledger has no terminal entry — these render
// with a frozen HISTORY label (e.g. "running", "ci_passed") because the
// dashboard derives that text from the ledger, not executions.status. Such a
// row gets only the terminal event appended (its status/pr_url/completed_at
// are already correct and are left untouched); the "already terminal-status
// AND already has a terminal event" case remains excluded, so this is still
// idempotent across the periodic/startup catch-up sweeps that call this
// method unconditionally for every recently-merged PR.
func (s *Store) SelfHealExecutionAfterMerge(taskID, projectPath, prURL string) error {
	return s.withRetry("SelfHealExecutionAfterMerge", func() error {
		return healAndBackfillRows(s.db, `task_id = ? AND (? = '' OR project_path = ?) AND `+healOrBackfillCandidateClause,
			[]interface{}{taskID, projectPath, projectPath}, prURL,
			"self-heal after merge: "+orDefault(prURL, "no PR URL known"))
	})
}

// SelfHealExecutionByPRURL is the pr_url-keyed fallback for selfHealForPR
// (TASK-399/GH-4209): used when a merged PR's issue number can't be resolved
// from its branch name or body markers ('Closes #N' / 'Parent: GH-N'). It
// promotes any non-success row (same set as SelfHealExecutionAfterMerge)
// whose own already-stamped pr_url column equals prURL — covering a PR on a
// non-standard branch whose execution row still carries the PR URL from
// UpdateExecutionResult at creation time. No-op when prURL is empty.
//
// GH-4292: see SelfHealExecutionAfterMerge's doc comment — same transactional
// status UPDATE + terminal execution_events write, same completed-row ledger
// backfill, same idempotency argument.
func (s *Store) SelfHealExecutionByPRURL(prURL string) error {
	if prURL == "" {
		return nil
	}
	return s.withRetry("SelfHealExecutionByPRURL", func() error {
		return healAndBackfillRows(s.db, `pr_url = ? AND `+healOrBackfillCandidateClause,
			[]interface{}{prURL}, prURL, "self-heal by PR URL: "+prURL)
	})
}

// ReconcileFailedExecutionAfterMerge promotes the LATEST execution row for
// taskID (same created_at DESC, rowid DESC selection as
// TerminateNonTerminalExecution) from 'failed' to 'completed', clears its
// error and stamps prURL. GH-6276: this is the one reason a 'failed' row may
// become 'completed' outside the executor — autopilot closed the issue after
// observing the PR merge (its own merge, or one a human pushed through after a
// failed auto-rebase), so the queue history must not keep showing a failure
// for work that is on the default branch.
//
// Narrower than SelfHealExecutionAfterMerge on purpose: only the latest row of
// this task and project is eligible, so an older generation's failure stays as
// the record it is, and a newer queued/running row (a live retry) shields it.
// projectPath follows the other task-keyed methods' convention: empty drops
// the scope. Returns whether a row was changed, so the caller can log once.
func (s *Store) ReconcileFailedExecutionAfterMerge(taskID, projectPath, prURL string) (bool, error) {
	var changed bool
	err := s.withRetry("ReconcileFailedExecutionAfterMerge", func() error {
		tx, err := s.db.BeginTx(context.Background(), nil)
		if err != nil {
			return fmt.Errorf("begin tx: %w", err)
		}
		defer func() { _ = tx.Rollback() }()

		var id string
		err = tx.QueryRow(`
			SELECT id FROM executions
			WHERE task_id = ? AND (? = '' OR project_path = ?)
			ORDER BY created_at DESC, rowid DESC
			LIMIT 1
		`, taskID, projectPath, projectPath).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			changed = false
			return nil
		}
		if err != nil {
			return err
		}

		res, err := tx.Exec(`
			UPDATE executions
			SET status = 'completed',
				error = '',
				completed_at = CURRENT_TIMESTAMP,
				pr_url = CASE WHEN ? <> '' THEN ? ELSE pr_url END
			WHERE id = ? AND status = 'failed'
		`, prURL, prURL, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			changed = false
			return nil
		}
		if err := recordExecutionEventOn(tx, id, StageMerged, "reconciled after merge: "+orDefault(prURL, "no PR URL known")); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		changed = true
		return nil
	})
	return changed, err
}

// CompleteHeldExecutionAfterMerge promotes the LATEST execution row for taskID
// (same selection and projectPath rule as ReconcileFailedExecutionAfterMerge)
// from 'needs_human' to 'completed' and stamps prURL and completed_at. GH-6989:
// a pre-PR review hold pushes pilot/GH-N without a PR; when a person opens the
// PR from that branch and it merges, the held ticket is done and must leave the
// "Needs human" view. The caller guarantees the merged PR's head branch is the
// task branch itself — a PR from another branch that merely closes the issue
// must not reach this method. The error column is kept: the hold text is the
// row's history. An empty prURL changes nothing. Returns whether a row was
// changed, so the caller can log once; a repeat call returns false.
func (s *Store) CompleteHeldExecutionAfterMerge(taskID, projectPath, prURL string) (bool, error) {
	if prURL == "" {
		return false, nil
	}
	var changed bool
	err := s.withRetry("CompleteHeldExecutionAfterMerge", func() error {
		tx, err := s.db.BeginTx(context.Background(), nil)
		if err != nil {
			return fmt.Errorf("begin tx: %w", err)
		}
		defer func() { _ = tx.Rollback() }()

		var id string
		err = tx.QueryRow(`
			SELECT id FROM executions
			WHERE task_id = ? AND (? = '' OR project_path = ?)
			ORDER BY created_at DESC, rowid DESC
			LIMIT 1
		`, taskID, projectPath, projectPath).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			changed = false
			return nil
		}
		if err != nil {
			return err
		}

		res, err := tx.Exec(`
			UPDATE executions
			SET status = 'completed',
				completed_at = CURRENT_TIMESTAMP,
				pr_url = ?
			WHERE id = ? AND status = 'needs_human'
		`, prURL, id)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			changed = false
			return nil
		}
		if err := recordExecutionEventOn(tx, id, StageMerged, "held, then merged by a pull request of the task branch: "+prURL); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		changed = true
		return nil
	})
	return changed, err
}

// RecordMergeFromOtherBranch writes one StageMergedElsewhere event with prURL
// on the LATEST execution row for taskID (same selection and projectPath rule
// as ReconcileFailedExecutionAfterMerge). GH-7305: a person merged the work of
// the ticket from a branch that is not of Pilot, so the ticket is delivered,
// but the run is not: no column of executions changes, and a held row stays
// held (GH-6989). It writes nothing when there is no row, when the latest row
// is queued, pending or running, when that row already has the event, or when
// prURL is empty. A completed row does not stop it: the pull request of Pilot
// can still close later with no merge, which sets the row to failed. Returns
// whether an event was written, so the caller can log once.
func (s *Store) RecordMergeFromOtherBranch(taskID, projectPath, prURL string) (bool, error) {
	if prURL == "" {
		return false, nil
	}
	var written bool
	err := s.withRetry("RecordMergeFromOtherBranch", func() error {
		written = false
		tx, err := s.db.BeginTx(context.Background(), nil)
		if err != nil {
			return fmt.Errorf("begin tx: %w", err)
		}
		defer func() { _ = tx.Rollback() }()

		var id, status string
		var recorded bool
		err = tx.QueryRow(`
			SELECT id, status, EXISTS (
				SELECT 1 FROM execution_events ee
				WHERE ee.execution_id = executions.id AND ee.stage = ?
			)
			FROM executions
			WHERE task_id = ? AND (? = '' OR project_path = ?)
			ORDER BY created_at DESC, rowid DESC
			LIMIT 1
		`, string(StageMergedElsewhere), taskID, projectPath, projectPath).Scan(&id, &status, &recorded)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if recorded || status == "queued" || status == "pending" || status == "running" {
			return nil
		}

		if err := recordExecutionEventOn(tx, id, StageMergedElsewhere, "merged by a pull request from another branch: "+prURL); err != nil {
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
		written = true
		return nil
	})
	return written, err
}

// orDefault returns s unless it's empty, in which case it returns def — used
// to build a human-readable execution_events detail string for the no-PR-URL
// branch without a multi-line if/else at each call site.
func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// terminalEventStages is the set of execution_events stages that count as a
// "terminal" ledger entry for GH-4292's completed-row backfill check below —
// any of these already tells the dashboard the row reached an end state, so
// no backfill event is needed on top of it.
const terminalEventStages = `'merged', 'completed', 'failed', 'no_op', 'skipped', 'stalled'`

// healOrBackfillCandidateClause is shared by SelfHealExecutionAfterMerge and
// SelfHealExecutionByPRURL's WHERE clauses (GH-4292). It selects two disjoint
// groups, both scoped by the caller's own task_id/pr_url predicate:
//
//   - the original non-success set ("failed", "no_op", "stalled",
//     "rate_limited", "infra", "skipped") — genuine heal candidates, handled
//     unconditionally (unchanged from the pre-GH-4292 behavior).
//   - status = 'completed' rows with no terminal execution_events row yet —
//     the GH-4277 backfill-only case: status/pr_url are already correct, only
//     the ledger is missing its terminal entry.
//
// Deliberately excludes 'running'/'queued'/'pending' (in-flight — must never
// be force-completed here; see TestSelfHealExecutionAfterMerge_ExcludesRunningQueuedPending)
// and 'declined'/'cancelled' (an intentional non-outcome, not something a
// coincidental later merge should silently resolve). A held 'needs_human' row
// is repaired only by CompleteHeldExecutionAfterMerge, when the task branch
// itself merged (GH-6989).
const healOrBackfillCandidateClause = `(
	status IN ('failed', 'no_op', 'stalled', 'rate_limited', 'infra', 'skipped')
	OR (
		status = 'completed'
		AND NOT EXISTS (
			SELECT 1 FROM execution_events ee
			WHERE ee.execution_id = executions.id AND ee.stage IN (` + terminalEventStages + `)
		)
	)
)`

// healAndBackfillRows is the shared transaction body for SelfHealExecutionAfterMerge
// and SelfHealExecutionByPRURL (GH-4292/GH-4277): it selects every candidate execution
// row matching whereClause/args (healOrBackfillCandidateClause above), promotes each
// non-success row to "completed" (stamping pr_url when prURL is non-empty, matching
// the pre-GH-4292 UPDATE) — leaving already-'completed' rows' status/pr_url/completed_at
// untouched — and, in the same transaction, records one terminal execution_events row
// per row via recordExecutionEventOn: StageMerged when prURL is known, else StageFailed.
// Selecting candidates first (rather than a single bulk UPDATE) is what makes a per-row
// event possible.
func healAndBackfillRows(db *sql.DB, whereClause string, whereArgs []interface{}, prURL, detail string) error {
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.Query(`SELECT id, status FROM executions WHERE `+whereClause, whereArgs...)
	if err != nil {
		return err
	}
	type candidate struct {
		id     string
		status string
	}
	var candidates []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.id, &c.status); err != nil {
			_ = rows.Close()
			return err
		}
		candidates = append(candidates, c)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}

	stage := StageFailed
	if prURL != "" {
		stage = StageMerged
	}

	for _, c := range candidates {
		switch {
		case c.status != "completed":
			if _, err := tx.Exec(`
				UPDATE executions
				SET status = 'completed',
					error = '',
					completed_at = CURRENT_TIMESTAMP,
					pr_url = CASE WHEN ? <> '' THEN ? ELSE pr_url END
				WHERE id = ?
			`, prURL, prURL, c.id); err != nil {
				return err
			}
		case prURL != "":
			// GH-4511: the row is already 'completed' (GH-4277 backfill-only
			// case — only the ledger's terminal event is missing), but if its
			// own pr_url column is still empty, backfill it from the caller's
			// known prURL now rather than leaving it permanently blank. A
			// blank pr_url here excludes the row from
			// GetLifetimePRCountersFromExecutions's non-empty-pr_url filter
			// forever, silently desyncing the lifetime PR-merged baseline
			// from the live session counter that already counted this merge.
			if _, err := tx.Exec(`
				UPDATE executions
				SET pr_url = ?
				WHERE id = ? AND pr_url = ''
			`, prURL, c.id); err != nil {
				return err
			}
		}
		if err := recordExecutionEventOn(tx, c.id, stage, detail); err != nil {
			return err
		}
	}

	return tx.Commit()
}

// archaeologyHealDetail starts the detail of each event that
// HealFrozenHistoryLadders writes. Before GH-7304 that heal also wrote guessed
// 'merged' events with this text, so shippedRowClause does not read them as
// proof of a merge.
const archaeologyHealDetail = "historical archaeology heal"

// HealFrozenHistoryLadders is GH-4368's one-shot dashboard-hydration heal. It
// scans the whole executions table once for every row already sitting at
// status='completed' with no pull request URL (NULL or empty) whose
// execution_events ledger has no terminal entry — a subset of the target of
// GH-4277's per-task backfill inside
// SelfHealExecutionAfterMerge/SelfHealExecutionByPRURL, except those two are
// keyed to one task_id or pr_url at a time and only ever get called for PRs
// still inside autopilot's bounded merged_pr_scan_window catch-up sweep. A row
// whose event stream died mid-incident (daemon killed before the terminal
// event was recorded) long before that window opened is otherwise
// permanently unreachable, so its HISTORY row stays frozen forever.
//
// GH-7304: a row WITH a pull request URL gets no event here. A run is
// 'completed' as soon as its pull request is open, so the row says nothing
// about a merge, and a guessed 'merged' event would also hide the row from
// the self-heal that records the real one. Only autopilot, which reads
// GitHub, writes 'merged' for such a row (Controller.recordMergesInLedger).
//
// Each candidate is stamped StageCompleted — deliberately never StageFailed.
// Every candidate here is already a genuine 'completed' success;
// healAndBackfillRows' StageFailed-when-no-prURL branch exists for a
// different case (a non-success row with no merge evidence), and reusing it
// here would mislabel a real success red in buildStageInfo's reducer even
// though the row's icon (driven independently by executions.status via
// displayStatus) would still show ✓.
//
// completed_at/status/pr_url are left untouched, matching GH-4277. Idempotent:
// once a row has a terminal execution_events entry it drops out of the
// NOT EXISTS clause, so a second call selects zero candidates.
func (s *Store) HealFrozenHistoryLadders() (int, error) {
	var healed int
	err := s.withRetry("HealFrozenHistoryLadders", func() error {
		healed = 0
		tx, err := s.db.BeginTx(context.Background(), nil)
		if err != nil {
			return fmt.Errorf("begin tx: %w", err)
		}
		defer func() { _ = tx.Rollback() }()

		rows, err := tx.Query(`
			SELECT id FROM executions
			WHERE status = 'completed' AND (pr_url IS NULL OR pr_url = '') AND NOT EXISTS (
				SELECT 1 FROM execution_events ee
				WHERE ee.execution_id = executions.id AND ee.stage IN (` + terminalEventStages + `)
			)
		`)
		if err != nil {
			return err
		}
		var candidates []string
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return err
			}
			candidates = append(candidates, id)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}

		for _, id := range candidates {
			if err := recordExecutionEventOn(tx, id, StageCompleted, archaeologyHealDetail+" (GH-4368): no PR URL on record"); err != nil {
				return err
			}
			healed++
		}

		return tx.Commit()
	})
	return healed, err
}

// GetExecutionStatusByTaskID returns the status of the most recent execution row
// exactly matching taskID (scoped to projectPath, mirroring SelfHealExecutionAfterMerge:
// empty projectPath drops the scope for legacy single-repo callers) — no substring
// fallback, unlike GetLatestExecutionByTaskID, so a no_op verdict can't be borrowed
// from an unrelated task or repo. Returns sql.ErrNoRows when no row matches. GH-3780.
func (s *Store) GetExecutionStatusByTaskID(taskID, projectPath string) (string, error) {
	var status string
	err := s.db.QueryRow(`
		SELECT status FROM executions
		WHERE task_id = ? AND (? = '' OR project_path = ?)
		ORDER BY created_at DESC, rowid DESC
		LIMIT 1
	`, taskID, projectPath, projectPath).Scan(&status)
	return status, err
}

// GetExecutionStatusByTaskIDExcluding mirrors GetExecutionStatusByTaskID but
// ignores the row identified by excludeID (GH-4141, see
// GetLatestExecutionByTaskIDExcluding).
func (s *Store) GetExecutionStatusByTaskIDExcluding(taskID, projectPath, excludeID string) (string, error) {
	var status string
	err := s.db.QueryRow(`
		SELECT status FROM executions
		WHERE task_id = ? AND (? = '' OR project_path = ?) AND id != ?
		ORDER BY created_at DESC, rowid DESC
		LIMIT 1
	`, taskID, projectPath, projectPath, excludeID).Scan(&status)
	return status, err
}

// UpdateExecutionResult updates the result fields of an execution record.
// Called when task execution completes successfully with PR/commit info.
func (s *Store) UpdateExecutionResult(id string, prURL, commitSHA string, durationMs int64) error {
	return s.withRetry("UpdateExecutionResult", func() error {
		_, err := s.db.Exec(`
			UPDATE executions
			SET pr_url = ?, commit_sha = ?, duration_ms = ?
			WHERE id = ?
		`, prURL, commitSHA, durationMs, id)
		return err
	})
}

// MarkExecutionCompleted atomically marks an execution completed with its result
// fields in a single UPDATE. TASK-359 Layer 1: replaces the prior two-call
// sequence (UpdateExecutionStatus("completed") then UpdateExecutionResult) whose
// non-atomic gap could leave a 'completed' row with an empty pr_url if the
// process died between the writes — a row HasCompletedExecution then accepted via
// its OR-clause, stranding the issue. A single SQLite UPDATE is atomic.
func (s *Store) MarkExecutionCompleted(id, prURL, commitSHA string, durationMs int64) error {
	return s.withRetry("MarkExecutionCompleted", func() error {
		_, err := s.db.Exec(`
			UPDATE executions
			SET status = 'completed',
				pr_url = ?,
				commit_sha = ?,
				duration_ms = ?,
				completed_at = CURRENT_TIMESTAMP
			WHERE id = ?
		`, prURL, commitSHA, durationMs, id)
		return err
	})
}

// MarkExecutionCompletedIfNotTerminal is MarkExecutionCompleted's CAS-guarded
// counterpart (GH-4423), scoped to the same "AND status NOT IN
// (<terminalExecutionStatuses>)" guard as UpdateExecutionStatusIfNotTerminal.
// ExecutionLifecycle.Persist's success branch routes through this so a
// duplicate Finish call on an execution that already reached a terminal
// status (e.g. a racing writer already recorded "failed") cannot silently
// resurrect and overwrite it as "completed". Returns applied=false with
// err=nil when the guard rejected the write — the rejection is already
// logged (both attempted and actual status) by the time this returns.
func (s *Store) MarkExecutionCompletedIfNotTerminal(id, prURL, commitSHA string, durationMs int64) (applied bool, err error) {
	notTerminal, notTerminalArgs := notTerminalClause()

	err = s.withRetry("MarkExecutionCompletedIfNotTerminal", func() error {
		args := append([]interface{}{prURL, commitSHA, durationMs, id}, notTerminalArgs...)
		result, execErr := s.db.Exec(`
			UPDATE executions
			SET status = 'completed',
				pr_url = ?,
				commit_sha = ?,
				duration_ms = ?,
				completed_at = CURRENT_TIMESTAMP
			WHERE id = ? AND status NOT IN (`+notTerminal+`)
		`, args...)
		if execErr != nil {
			return execErr
		}
		affected, raErr := result.RowsAffected()
		if raErr != nil {
			return raErr
		}
		applied = affected > 0
		return nil
	})
	if err == nil && !applied {
		s.logRejectedTerminalWrite("MarkExecutionCompletedIfNotTerminal", id, "completed")
	}
	return applied, err
}

// SetExecutionBranchPushed records holdPushedBranch's push result on the row
// (1 pushed, 0 push failed). GH-5715. It is guarded like the status CAS
// (status NOT IN terminal): callers write it BEFORE the terminal status so a
// poller that sees the terminal row also sees the push result, and a row some
// other writer already finished is not stamped by a later, rejected finisher.
// GH-5720.
func (s *Store) SetExecutionBranchPushed(id string, pushed bool) error {
	v := 0
	if pushed {
		v = 1
	}
	notTerminal, notTerminalArgs := notTerminalClause()
	return s.withRetry("SetExecutionBranchPushed", func() error {
		args := append([]interface{}{v, id}, notTerminalArgs...)
		_, err := s.db.Exec(`UPDATE executions SET branch_pushed = ? WHERE id = ? AND status NOT IN (`+notTerminal+`)`, args...)
		return err
	})
}

// SetExecutionCommitSHA records the HEAD sha of a non-completed terminal
// outcome (GH-6152: a needs_human hold's Run Story card reads it; only the
// completed path writes commit_sha through MarkExecutionCompleted). Guarded
// like SetExecutionBranchPushed so a row some other writer already finished is
// not stamped, and a no-op for an empty sha.
func (s *Store) SetExecutionCommitSHA(id, sha string) error {
	if sha == "" {
		return nil
	}
	notTerminal, notTerminalArgs := notTerminalClause()
	return s.withRetry("SetExecutionCommitSHA", func() error {
		args := append([]interface{}{sha, id}, notTerminalArgs...)
		_, err := s.db.Exec(`UPDATE executions SET commit_sha = ? WHERE id = ? AND status NOT IN (`+notTerminal+`)`, args...)
		return err
	})
}

// SetExecutionInheritedHead records the stale task-branch head sha a re-pick
// inherited from a previous run (GH-5864). Guarded like SetExecutionBranchPushed
// so a row some other writer already finished is not stamped.
func (s *Store) SetExecutionInheritedHead(id, sha string) error {
	notTerminal, notTerminalArgs := notTerminalClause()
	return s.withRetry("SetExecutionInheritedHead", func() error {
		args := append([]interface{}{sha, id}, notTerminalArgs...)
		_, err := s.db.Exec(`UPDATE executions SET inherited_head = ? WHERE id = ? AND status NOT IN (`+notTerminal+`)`, args...)
		return err
	})
}

// UpdateExecutionEffort records the resolved effort and complexity levels for a completed execution.
// Called after execution finishes so cost-by-tier queries can group rows by tier.
func (s *Store) UpdateExecutionEffort(id, effortLevel, complexityLevel string) error {
	return s.withRetry("UpdateExecutionEffort", func() error {
		_, err := s.db.Exec(`
			UPDATE executions
			SET effort_level = ?, complexity_level = ?
			WHERE id = ?
		`, effortLevel, complexityLevel, id)
		return err
	})
}

// UpdateExecutionTitle backfills task_title for an execution row (GH-4280,
// mirroring the pr_title persistence pattern from GH-4080). No-op when title
// is empty so a caller that hasn't resolved a title yet can't clobber one
// already persisted by an earlier write.
func (s *Store) UpdateExecutionTitle(executionID, title string) error {
	if title == "" {
		return nil
	}
	return s.withRetry("UpdateExecutionTitle", func() error {
		_, err := s.db.Exec(`
			UPDATE executions
			SET task_title = ?
			WHERE id = ?
		`, title, executionID)
		return err
	})
}

// GetStaleRunningExecutions returns executions that have been in "running" status
// for longer than the specified duration. Used to detect crashed workers on restart.
//
// GH-4033: staleness is measured from started_at (when the worker actually began
// running this execution), NOT created_at (when the row was queued/decomposed).
// A decomposed subtask's row is created at decomposition time but can legitimately
// sit queued behind a sibling for a while before the worker picks it up; timing
// from created_at evicted such subtasks as "stuck" while they were still actively
// running. COALESCE falls back to created_at for rows written before this column
// existed (started_at is NULL) or rows inserted directly with status='running'
// (bypassing UpdateExecutionStatus, e.g. in tests).
func (s *Store) GetStaleRunningExecutions(staleDuration time.Duration) ([]*Execution, error) {
	rows, err := s.db.Query(`
		SELECT id, task_id, project_path, status, output, error, duration_ms, pr_url, commit_sha, created_at, started_at, completed_at, COALESCE(task_branch, '')
		FROM executions
		WHERE status = 'running'
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var executions []*Execution
	for rows.Next() {
		var exec Execution
		var startedAt sql.NullTime
		var completedAt sql.NullTime
		if err := rows.Scan(&exec.ID, &exec.TaskID, &exec.ProjectPath, &exec.Status, &exec.Output, &exec.Error, &exec.DurationMs, &exec.PRUrl, &exec.CommitSHA, &exec.CreatedAt, &startedAt, &completedAt, &exec.TaskBranch); err != nil {
			return nil, err
		}
		if startedAt.Valid {
			exec.StartedAt = &startedAt.Time
		}
		if completedAt.Valid {
			exec.CompletedAt = &completedAt.Time
		}
		executions = append(executions, &exec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return filterAndSortStale(executions, staleDuration), nil
}

// GetStaleQueuedExecutions returns executions that have been in "queued" status
// for longer than the specified duration. Used to detect stuck queue entries.
func (s *Store) GetStaleQueuedExecutions(staleDuration time.Duration) ([]*Execution, error) {
	rows, err := s.db.Query(`
		SELECT id, task_id, project_path, status, output, error, duration_ms, pr_url, commit_sha, created_at, completed_at
		FROM executions
		WHERE status = 'queued'
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var executions []*Execution
	for rows.Next() {
		var exec Execution
		var completedAt sql.NullTime
		if err := rows.Scan(&exec.ID, &exec.TaskID, &exec.ProjectPath, &exec.Status, &exec.Output, &exec.Error, &exec.DurationMs, &exec.PRUrl, &exec.CommitSHA, &exec.CreatedAt, &completedAt); err != nil {
			return nil, err
		}
		if completedAt.Valid {
			exec.CompletedAt = &completedAt.Time
		}
		executions = append(executions, &exec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return filterAndSortStale(executions, staleDuration), nil
}

// StartReference returns the time the age of the row counts from: started_at
// when the row has one, else created_at. GetStaleRunningExecutions and
// GetStaleQueuedExecutions measure staleness from it (GH-4033 — a decomposed
// subtask can sit queued behind a sibling legitimately before a worker picks
// it up; queued rows, or running rows written before started_at existed, fall
// back to created_at), and the autopilot orphan-running sweep measures the age
// of a candidate from it (GH-7103).
func (exec *Execution) StartReference() time.Time {
	if exec.StartedAt != nil {
		return *exec.StartedAt
	}
	return exec.CreatedAt
}

// filterAndSortStale filters execs to those older than staleDuration and
// sorts the result oldest-first, matching the callers' prior `ORDER BY ...
// ASC` SQL clause.
//
// GH-4392: staleness is decided by comparing driver-parsed time.Time values
// in Go, not by a `created_at < ?` SQL string-range predicate. Every row's
// created_at is scanned into a time.Time above regardless of the on-disk
// text layout, but rows written before the DSN's `_time_format=sqlite` fix
// (GH-4332/#4345) can carry a different text layout than rows written after
// it. Lexicographic SQL comparison across those two layouts is not
// guaranteed to match chronological order, so a `WHERE created_at < ?`
// predicate can silently drop legacy-format rows from the result set (no
// error — they just never come back). That is exactly how the stale
// recovery sweep logged "reset 0 tasks" straight through the GH-4392
// incident while 5 dead-owner queued rows sat unrecovered. Comparing already
// -parsed time.Time values sidesteps the on-disk format entirely.
func filterAndSortStale(execs []*Execution, staleDuration time.Duration) []*Execution {
	cutoff := time.Now().Add(-staleDuration)
	stale := make([]*Execution, 0, len(execs))
	for _, exec := range execs {
		if exec.StartReference().Before(cutoff) {
			stale = append(stale, exec)
		}
	}
	sort.Slice(stale, func(i, j int) bool {
		return stale[i].StartReference().Before(stale[j].StartReference())
	})
	return stale
}

// GetClaimedNonTerminalExecutions returns every execution currently in a
// non-terminal, in-flight status ("queued" or "running") that also holds at
// least one execution_claims row naming it — i.e. every row created through
// the real ExecutionLifecycle.Begin/ClaimExecution path, as opposed to a
// direct executions-table insert. No time filter applies.
//
// Used exclusively by the dispatcher's boot-time orphan reconciliation
// (GH-4392): Dispatcher.Start calls this before any worker exists for this
// process, so under the single-daemon invariant (H7/#4311) every row it
// returns necessarily predates — and was left behind by — a prior, now-dead
// daemon process. No duration threshold applies because none is needed: at
// boot, "non-terminal and claimed" already implies "orphaned, holding a dead
// claim."
//
// Scoped to claimed rows specifically (the JOIN) rather than every
// non-terminal row: nextRetryGeneration's dead-claim blind spot is what
// GH-4392 fixes, and only a row with an execution_claims entry can be
// blocking a future dispatch attempt that way. A non-terminal row with no
// claim was never inserted through the claim path — GH-3732's queued-project
// restart adoption still owns getting it a worker, unchanged by this fix.
func (s *Store) GetClaimedNonTerminalExecutions() ([]*Execution, error) {
	rows, err := s.db.Query(`
		SELECT DISTINCT e.id, e.task_id, e.project_path, e.status, e.output, e.error, e.duration_ms, e.pr_url, e.commit_sha, e.created_at, e.started_at, e.completed_at, COALESCE(e.task_branch, '')
		FROM executions e
		JOIN execution_claims c ON c.execution_id = e.id
		WHERE e.status IN ('queued', 'running')
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var executions []*Execution
	for rows.Next() {
		var exec Execution
		var startedAt sql.NullTime
		var completedAt sql.NullTime
		if err := rows.Scan(&exec.ID, &exec.TaskID, &exec.ProjectPath, &exec.Status, &exec.Output, &exec.Error, &exec.DurationMs, &exec.PRUrl, &exec.CommitSHA, &exec.CreatedAt, &startedAt, &completedAt, &exec.TaskBranch); err != nil {
			return nil, err
		}
		if startedAt.Valid {
			exec.StartedAt = &startedAt.Time
		}
		if completedAt.Valid {
			exec.CompletedAt = &completedAt.Time
		}
		executions = append(executions, &exec)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Sort in Go (not SQL ORDER BY created_at) for the same reason
	// filterAndSortStale does — legacy-format rows must not be misordered by
	// a raw string comparison.
	sort.Slice(executions, func(i, j int) bool {
		return executions[i].StartReference().Before(executions[j].StartReference())
	})

	return executions, nil
}

// GetQueuedProjectPaths returns the distinct project paths that currently
// have at least one queued or pending execution. Used by the dispatcher at
// startup to re-adopt tasks left behind when the in-memory workers map is
// lost on restart — the rows themselves survive in SQLite. GH-3732.
func (s *Store) GetQueuedProjectPaths() ([]string, error) {
	rows, err := s.db.Query(`
		SELECT DISTINCT project_path
		FROM executions
		WHERE status = 'queued' OR status = 'pending'
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var paths []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return nil, err
		}
		paths = append(paths, path)
	}
	return paths, rows.Err()
}

// HydrationTask is a minimal projection of a non-terminal executions row,
// just enough to reconstruct executor.Monitor state after a daemon restart
// (GH-4246). See GetTasksForMonitorHydration.
type HydrationTask struct {
	TaskID   string
	Status   string // "queued" | "pending" | "running"
	Title    string
	IssueURL string
	// ProjectPath is the row's project_path ("" when unset); hydrated cards
	// need it so the dashboard groups them under their project and
	// reconcile lookups stay project-scoped.
	ProjectPath string
	StartedAt   *time.Time
}

// GetTasksForMonitorHydration returns queued/pending/running executions
// across all projects, ordered oldest-first. The executor.Monitor is
// otherwise populated only at dispatch-intake time (the sole Register
// caller is cmd/pilot/handler_common.go), so a daemon restart wipes it even
// though these rows are still active in the DB — this backs the startup
// hydration that rebuilds the monitor from persisted state (GH-4246).
func (s *Store) GetTasksForMonitorHydration() ([]*HydrationTask, error) {
	rows, err := s.db.Query(`
		SELECT task_id, status, COALESCE(task_title, ''), COALESCE(task_source_issue_id, ''), COALESCE(project_path, ''), started_at
		FROM executions
		WHERE status IN ('queued', 'pending', 'running')
		ORDER BY created_at ASC
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var tasks []*HydrationTask
	for rows.Next() {
		var t HydrationTask
		var startedAt sql.NullTime
		if err := rows.Scan(&t.TaskID, &t.Status, &t.Title, &t.IssueURL, &t.ProjectPath, &startedAt); err != nil {
			return nil, err
		}
		if startedAt.Valid {
			t.StartedAt = &startedAt.Time
		}
		tasks = append(tasks, &t)
	}
	return tasks, rows.Err()
}

// CountQueuedTasks returns the number of queued/pending execution rows — the
// DB-backed source for the pilot_queue_depth gauge (GH-4246). A cheap COUNT
// query, safe to call from a frequent (e.g. 2s) dashboard refresh loop.
func (s *Store) CountQueuedTasks() (int, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM executions WHERE status = 'queued' OR status = 'pending'`).Scan(&n)
	return n, err
}

// DeleteExecution removes an execution row by ID. Used to clean up orphan rows
// when the same task already has a completed execution.
func (s *Store) DeleteExecution(id string) error {
	_, err := s.db.Exec("DELETE FROM executions WHERE id = ?", id)
	return err
}

// IsTaskQueued checks if a task with the given ID is already queued or running
// in projectPath. Used to prevent duplicate task submissions.
//
// GH-4276: scoped by project_path — task_id is not unique across projects
// (e.g. every freshly onboarded repo starts issue numbering at #1), so an
// unscoped lookup could see a same-numbered task actively queued/running in
// a different project and wrongly treat this project's dispatch as a
// duplicate.
func (s *Store) IsTaskQueued(taskID, projectPath string) (bool, error) {
	var count int
	// GH-4540/TASK-421: 'decomposed' was missing from this allowlist even
	// though it is a non-terminal status (see executor.terminalExecutionStatuses)
	// — an epic parent sitting "decomposed" was invisible to this check (and
	// thus to Dispatcher.IsActive's pre-dispatch admission gate) while still
	// being a live, non-terminal claim owner from nextRetryGeneration's point
	// of view, letting the poller re-offer it on every tick and generate an
	// unbounded run of claim-lost drops.
	err := s.db.QueryRow(`
		SELECT COUNT(*) FROM executions
		WHERE task_id = ? AND project_path = ? AND status IN ('queued', 'pending', 'running', 'decomposed')
	`, taskID, canonicalizeProjectPath(projectPath)).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// canonicalizeProjectPath normalizes projectPath for use as a discriminator
// key (execution_claims, IsTaskQueued's active-task lookup), resolving
// symlinks and collapsing a trailing separator / "."/".." segments so two
// textually-different-but-equivalent paths for the same project
// (mem-019/GH-4297's discriminator-mismatch class) resolve to the same key
// instead of silently splitting it. filepath.Clean runs first so
// EvalSymlinks sees a normalized input; if EvalSymlinks fails (path doesn't
// exist yet, e.g. a project directory not yet checked out), it falls back to
// the cleaned form rather than erroring, mirroring worktree.go's
// resolvedRepoPath tolerance for the same OS-level symlink quirk (macOS
// /var vs /private/var).
func canonicalizeProjectPath(projectPath string) string {
	if projectPath == "" {
		return projectPath
	}
	cleaned := filepath.Clean(projectPath)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return resolved
	}
	return cleaned
}

// CanonicalizeProjectPath is the exported form of canonicalizeProjectPath,
// for callers outside this package that need to key on the same
// canonicalized project path this store uses internally — e.g.
// approval.Request.Project, set by autopilot.Controller at approval-submit
// time so the persisted row and this store's own scoping keys agree
// (GH-4773).
func CanonicalizeProjectPath(projectPath string) string {
	return canonicalizeProjectPath(projectPath)
}

// ClaimExecution atomically claims (task_id, project_path, generation) for
// executionID via INSERT OR IGNORE + RowsAffected()==1 — the ClaimSpawnedFix
// idiom (internal/autopilot/state_store.go:1062) generalized to dispatch
// admission (TASK-407/GH-4349). Returns claimed=true only when THIS call
// performed the insert; a second caller racing the same key (any goroutine,
// any process — SQLite serializes it) loses and must not begin its own
// execution. Rows are permanent per generation: a legitimate retry claims
// generation+1 rather than reusing this one.
func (s *Store) ClaimExecution(taskID, projectPath string, generation int, executionID string) (bool, error) {
	result, err := s.db.Exec(`
		INSERT OR IGNORE INTO execution_claims (task_id, project_path, generation, execution_id)
		VALUES (?, ?, ?, ?)
	`, taskID, canonicalizeProjectPath(projectPath), generation, executionID)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return false, err
	}
	return n == 1, nil
}

// LatestClaimGeneration returns the highest generation currently claimed for
// (taskID, projectPath) in execution_claims, and the execution_id that
// generation claimed. found is false when no claim row exists at all — the
// normal state for a task that has never been dispatched.
//
// GH-4372: the poller's re-pick path uses this to distinguish a claim held by
// a still-live execution (queued/running — the ErrClaimLost duplicate-pickup
// case, must keep dropping silently) from one held by a dead, terminal
// execution (failed/stalled/etc. — a legitimate retry candidate that should
// claim generation+1) instead of retrying generation 0 forever.
func (s *Store) LatestClaimGeneration(taskID, projectPath string) (generation int, executionID string, found bool, err error) {
	err = s.db.QueryRow(`
		SELECT generation, execution_id FROM execution_claims
		WHERE task_id = ? AND project_path = ?
		ORDER BY generation DESC
		LIMIT 1
	`, taskID, canonicalizeProjectPath(projectPath)).Scan(&generation, &executionID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, "", false, nil
		}
		return 0, "", false, err
	}
	return generation, executionID, true, nil
}

// OrphanedClaim describes one execution_claims row reaped by
// ReapOrphanedClaims (GH-5273): a claim whose owner died before ever writing
// the executions row Begin normally saves immediately after winning the
// claim (ExecutionLifecycle.Begin in internal/executor/lifecycle.go). Unlike
// GH-4409's dangling-claim fallthrough in nextRetryGeneration — which only
// helps once a NEW dispatch attempt loses ErrClaimLost against the row —
// this is the row itself being removed, so a future admission attempt for
// (TaskID, ProjectPath) claims generation 0 fresh rather than colliding with
// a permanently row-less claim forever.
type OrphanedClaim struct {
	TaskID      string
	ProjectPath string
	Generation  int
	ExecutionID string
	Age         time.Duration
}

// ReapOrphanedClaims deletes every execution_claims row older than
// graceWindow whose claimed execution_id has no matching row in the
// executions table at all — a claim whose owner crashed between winning
// ClaimExecution and the immediately-following SaveExecution (GH-5273 live
// incident: a generation-0 claim survived with no execution row behind it,
// so every subsequent dispatch attempt's INSERT OR IGNORE collided with it
// and dropped as "dispatch claim lost", 67 times over ~18 hours, with no
// existing recovery mechanism able to see it — the stalled re-arm sweep
// (GH-5212) and nextRetryGeneration's dangling-claim fallthrough (GH-4409)
// both key off ledger/execution-row evidence that, by construction, does not
// exist for this class).
//
// The grace window guards the legitimate claim-then-write race
// (ClaimExecution succeeds, SaveExecution follows within the same call —
// normally microseconds): a claim younger than graceWindow may simply be
// mid-write, not orphaned, so it is left alone regardless of whether its
// execution row exists yet. A claim whose (task_id, generation) DOES have a
// matching executions row — running, queued, or any terminal status — is
// never selected here regardless of age; only a claim with literally no
// execution row is a candidate, matching Begin's own claim-then-immediately-
// save contract (see ExecutionLifecycle.Begin's doc comment).
//
// GH-5301: the match uses a correlated NOT EXISTS rather than
// `execution_id NOT IN (SELECT id FROM executions)` deliberately. SQL's
// three-valued logic makes NOT IN poison itself the moment the subquery
// produces even one NULL: `x NOT IN (a, NULL)` evaluates to NULL (not true)
// for every x that doesn't literally equal a, so a single NULL id anywhere
// in the executions table would silently turn this reap into a permanent
// no-op for every claim, forever, with no error surfaced (executions.id is
// TEXT PRIMARY KEY, which SQLite does not implicitly enforce NOT NULL on
// for non-INTEGER primary keys — a NULL row there is not the schema's
// design intent, but nothing today would reject one on insert). NOT EXISTS
// is immune to this: it is a per-row correlated check, so it correctly
// reaps a claim regardless of what is or isn't in other rows of the
// executions table, and independently covers a claim whose own
// execution_id is empty — that also never matches, so it reaps exactly the
// same as before. GH-257 (pilot-console): a claim created at admission with
// no execution row ever written sat unreaped for 27+ hours despite the
// periodic sweep ticking every StaleRecoveryInterval; this closes any
// codepath through which that could reproduce.
//
// Returns the reaped claims (possibly empty) for the caller to log —
// deletion already happened by the time this returns.
func (s *Store) ReapOrphanedClaims(graceWindow time.Duration) ([]OrphanedClaim, error) {
	return s.ReapOrphanedClaimsUnless(graceWindow, nil)
}

// ReapOrphanedClaimsUnless is ReapOrphanedClaims with a liveness veto: claims
// for which isLive(taskID, projectPath) reports true are neither deleted nor
// returned. GH-5878: a claim whose execution is still running in this process
// can lack an executions row (the stale-running reaper deleted it), and
// reaping the claim would let a duplicate dispatch start under a live run. A
// nil isLive keeps ReapOrphanedClaims' behaviour.
func (s *Store) ReapOrphanedClaimsUnless(graceWindow time.Duration, isLive func(taskID, projectPath string) bool) ([]OrphanedClaim, error) {
	// GH-5308: execution_claims.created_at is DATETIME DEFAULT CURRENT_TIMESTAMP
	// (ClaimExecution never stamps it itself — see backdateClaim's comment in
	// store_test.go), which SQLite/the DSN's _time_format=sqlite driver write
	// as a UTC, offset-less text value ("2026-09-03 15:32:50"). A bare
	// time.Now() cutoff is bound in the *local* zone with its offset appended
	// ("2026-09-03 17:32:50+02:00" on a UTC+2 host), and `WHERE created_at <
	// ?` is a plain SQLite TEXT/BINARY-collation comparison, not a
	// timezone-aware one. On a host east of UTC that comparison makes every
	// claim look hours older than it is, so a claim created moments ago reaps
	// as soon as this runs, inside the grace window meant to protect it (the
	// live class of bug this method exists to close, just misapplied to a
	// still-live owner instead of a dead one). .UTC() makes the bound value's
	// text layout match CURRENT_TIMESTAMP's own, restoring correct
	// chronological ordering. See store.go's filterAndSortStale for the
	// sibling pattern (GH-4392) of a Go-time-vs-driver-text mismatch, and this
	// package's TestReapOrphanedClaims_LeavesFreshClaimAlone /
	// internal/executor's TestDispatcher_ReapOrphanedClaims_LeavesFreshClaimWedgedForDuplicatePickup
	// for the regression coverage under a fixed non-UTC time.Local.
	cutoff := time.Now().Add(-graceWindow).UTC()

	rows, err := s.db.Query(`
		SELECT task_id, project_path, generation, execution_id, created_at
		FROM execution_claims ec
		WHERE created_at < ?
		AND NOT EXISTS (SELECT 1 FROM executions e WHERE e.id = ec.execution_id)
	`, cutoff)
	if err != nil {
		return nil, fmt.Errorf("querying orphaned claims: %w", err)
	}

	type claimKey struct {
		taskID      string
		projectPath string
		generation  int
	}
	var orphans []OrphanedClaim
	var keys []claimKey
	for rows.Next() {
		var taskID, projectPath, executionID string
		var generation int
		var createdAt time.Time
		if err := rows.Scan(&taskID, &projectPath, &generation, &executionID, &createdAt); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scanning orphaned claim: %w", err)
		}
		if isLive != nil && isLive(taskID, projectPath) {
			continue
		}
		orphans = append(orphans, OrphanedClaim{
			TaskID:      taskID,
			ProjectPath: projectPath,
			Generation:  generation,
			ExecutionID: executionID,
			Age:         time.Since(createdAt),
		})
		keys = append(keys, claimKey{taskID: taskID, projectPath: projectPath, generation: generation})
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("iterating orphaned claims: %w", err)
	}
	_ = rows.Close()

	for _, k := range keys {
		if _, err := s.db.Exec(`
			DELETE FROM execution_claims
			WHERE task_id = ? AND project_path = ? AND generation = ?
		`, k.taskID, k.projectPath, k.generation); err != nil {
			return orphans, fmt.Errorf("deleting orphaned claim (task=%s, project=%s, generation=%d): %w", k.taskID, k.projectPath, k.generation, err)
		}
	}

	return orphans, nil
}

// GetRepickBackoff returns the persisted repick-backoff cooldown state for
// key (a "project_path|task_id" string minted by cmd/pilot's
// repickBackoffKey). found is false when no drop has ever been recorded for
// key, or its state was cleared by ClearRepickBackoff after a successful
// dispatch — the normal "not throttled" case (GH-4394).
func (s *Store) GetRepickBackoff(key string) (consecutiveDrops int, nextAllowedAt time.Time, found bool, err error) {
	err = s.db.QueryRow(`
		SELECT consecutive_drops, next_allowed_at FROM repick_backoff WHERE key = ?
	`, key).Scan(&consecutiveDrops, &nextAllowedAt)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, time.Time{}, false, nil
		}
		return 0, time.Time{}, false, err
	}
	return consecutiveDrops, nextAllowedAt, true, nil
}

// SetRepickBackoff persists a consecutive-drop count and cooldown deadline
// for key, replacing whatever was stored before (GH-4394). The caller (the
// in-process repickBackoffTracker) owns the exponential-growth policy; this
// is a plain upsert of whatever it computed.
func (s *Store) SetRepickBackoff(key string, consecutiveDrops int, nextAllowedAt time.Time) error {
	_, err := s.db.Exec(`
		INSERT INTO repick_backoff (key, consecutive_drops, next_allowed_at, updated_at)
		VALUES (?, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT (key) DO UPDATE SET
			consecutive_drops = excluded.consecutive_drops,
			next_allowed_at = excluded.next_allowed_at,
			updated_at = CURRENT_TIMESTAMP
	`, key, consecutiveDrops, nextAllowedAt)
	return err
}

// ClearRepickBackoff removes any cooldown state for key (GH-4394) — called
// once a dispatch for the task actually proceeds, so the next drop, if any,
// starts a fresh backoff sequence rather than continuing to escalate.
func (s *Store) ClearRepickBackoff(key string) error {
	_, err := s.db.Exec(`DELETE FROM repick_backoff WHERE key = ?`, key)
	return err
}

// GetStallDropCount returns the persisted count of consecutive stall-kill
// drops for key (same "project_path|task_id" string repickBackoffKey mints).
// found is false when no stall drop has ever been recorded for key — the
// normal case for a task that has never had a stall-watchdog kill (GH-4502).
// Distinct from consecutive_drops on the same row: that counter tracks
// genuine (non-stall) drops toward dispatcherRepickHardCap, this one tracks
// stall-kills toward the separate, higher dispatcherStallRepickCap.
func (s *Store) GetStallDropCount(key string) (count int, found bool, err error) {
	err = s.db.QueryRow(`
		SELECT stall_drops FROM repick_backoff WHERE key = ?
	`, key).Scan(&count)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, false, nil
		}
		return 0, false, err
	}
	return count, true, nil
}

// SetStallDropCount persists count as the stall-kill drop count for key
// (GH-4502), creating the repick_backoff row if key has no prior state.
// consecutive_drops/next_allowed_at are only supplied for a brand-new row
// (both effectively "never throttled") — an existing row's genuine-failure
// counter and backoff window are left untouched by the ON CONFLICT clause,
// since a stall-kill must not perturb genuine-failure accounting.
func (s *Store) SetStallDropCount(key string, count int) error {
	_, err := s.db.Exec(`
		INSERT INTO repick_backoff (key, consecutive_drops, next_allowed_at, stall_drops, updated_at)
		VALUES (?, 0, CURRENT_TIMESTAMP, ?, CURRENT_TIMESTAMP)
		ON CONFLICT (key) DO UPDATE SET
			stall_drops = excluded.stall_drops,
			updated_at = CURRENT_TIMESTAMP
	`, key, count)
	return err
}

// GetInfraDropCount returns the persisted count of consecutive
// infra-classified repick drops for key (GH-4540/TASK-421) — the same
// "project_path|task_id" string repickBackoffKey mints. found is false when
// no infra drop has ever been recorded for key. Distinct from
// consecutive_drops on the same row: that counter tracks genuine (non-infra,
// non-stall) drops toward dispatcherRepickHardCap; this one tracks
// infra-classified repicks toward the separate dispatcherInfraRepickCap.
func (s *Store) GetInfraDropCount(key string) (count int, found bool, err error) {
	err = s.db.QueryRow(`
		SELECT infra_drops FROM repick_backoff WHERE key = ?
	`, key).Scan(&count)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, false, nil
		}
		return 0, false, err
	}
	return count, true, nil
}

// SetInfraDropCount persists count as the infra-classified drop count for
// key (GH-4540/TASK-421), creating the repick_backoff row if key has no
// prior state. consecutive_drops/next_allowed_at are only supplied for a
// brand-new row — an existing row's genuine-failure counter and backoff
// window are left untouched by the ON CONFLICT clause, since an
// infra-classified repick must not perturb genuine-failure accounting.
func (s *Store) SetInfraDropCount(key string, count int) error {
	_, err := s.db.Exec(`
		INSERT INTO repick_backoff (key, consecutive_drops, next_allowed_at, infra_drops, updated_at)
		VALUES (?, 0, CURRENT_TIMESTAMP, ?, CURRENT_TIMESTAMP)
		ON CONFLICT (key) DO UPDATE SET
			infra_drops = excluded.infra_drops,
			updated_at = CURRENT_TIMESTAMP
	`, key, count)
	return err
}

// GetClaimLostDropCount returns the persisted count of consecutive
// claim-lost/already-done drops for key (GH-4540/TASK-421) — dropped pickups
// that cmd/pilot's handleIssueGeneric chokepoint refused because the task
// was already active or already terminally done, not because anything
// failed. Distinct from consecutive_drops: that counter only grows for a
// genuine failed re-pick (see Dispatcher.beginWithGenerationRetry); this one
// exists purely for backoff-window growth and observability (WARN
// escalation, loop-breaker alert) so a task queued behind another task
// indefinitely is never pushed toward dispatcherRepickHardCap.
func (s *Store) GetClaimLostDropCount(key string) (count int, found bool, err error) {
	err = s.db.QueryRow(`
		SELECT claim_lost_drops FROM repick_backoff WHERE key = ?
	`, key).Scan(&count)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, false, nil
		}
		return 0, false, err
	}
	return count, true, nil
}

// SetClaimLostBackoff persists claimLostDrops and the backoff cooldown
// deadline for key (GH-4540/TASK-421), creating the repick_backoff row if
// key has no prior state. Unlike SetRepickBackoff, this intentionally never
// touches consecutive_drops — growing the shared cooldown window (so a
// repeatedly-re-offered task still gets throttled the way TASK-413 intends)
// must not also push the task toward the genuine-failure hard cap.
func (s *Store) SetClaimLostBackoff(key string, claimLostDrops int, nextAllowedAt time.Time) error {
	_, err := s.db.Exec(`
		INSERT INTO repick_backoff (key, consecutive_drops, next_allowed_at, claim_lost_drops, updated_at)
		VALUES (?, 0, ?, ?, CURRENT_TIMESTAMP)
		ON CONFLICT (key) DO UPDATE SET
			next_allowed_at = excluded.next_allowed_at,
			claim_lost_drops = excluded.claim_lost_drops,
			updated_at = CURRENT_TIMESTAMP
	`, key, nextAllowedAt, claimLostDrops)
	return err
}

// GetBasePresenceHoldCount returns the persisted count of consecutive
// claim-path base-presence holds for key (GH-5045/GH-5052) — the same
// "project_path|task_id" string repickBackoffKey mints. found is false when
// no hold has ever been recorded for key. Distinct from consecutive_drops
// on the same row: a hold is never a failure (the task simply hasn't
// claimed yet), so it must not count toward dispatcherRepickHardCap.
func (s *Store) GetBasePresenceHoldCount(key string) (count int, found bool, err error) {
	err = s.db.QueryRow(`
		SELECT base_presence_holds FROM repick_backoff WHERE key = ?
	`, key).Scan(&count)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, false, nil
		}
		return 0, false, err
	}
	return count, true, nil
}

// SetBasePresenceHoldCount persists count as the base-presence hold count
// for key (GH-5045/GH-5052), creating the repick_backoff row if key has no
// prior state. consecutive_drops/next_allowed_at are only supplied for a
// brand-new row — an existing row's genuine-failure counter and backoff
// window are left untouched by the ON CONFLICT clause, since a hold must
// not perturb genuine-failure accounting.
func (s *Store) SetBasePresenceHoldCount(key string, count int) error {
	_, err := s.db.Exec(`
		INSERT INTO repick_backoff (key, consecutive_drops, next_allowed_at, base_presence_holds, updated_at)
		VALUES (?, 0, CURRENT_TIMESTAMP, ?, CURRENT_TIMESTAMP)
		ON CONFLICT (key) DO UPDATE SET
			base_presence_holds = excluded.base_presence_holds,
			updated_at = CURRENT_TIMESTAMP
	`, key, count)
	return err
}

// CrossPattern represents a pattern that applies across multiple projects.
// It enables knowledge sharing between projects within an organization,
// tracking confidence based on usage outcomes.
type CrossPattern struct {
	ID            string
	Type          string
	Title         string
	Description   string
	Context       string
	Examples      []string
	Confidence    float64
	Occurrences   int
	IsAntiPattern bool
	Scope         string // "project", "org", "global"
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// PatternProjectLink represents the relationship between a cross-project pattern and a specific project.
// It tracks usage statistics and success/failure counts for the pattern within that project.
type PatternProjectLink struct {
	PatternID    string
	ProjectPath  string
	Uses         int
	SuccessCount int
	FailureCount int
	LastUsed     time.Time
}

// PatternFeedback records the outcome when a pattern was applied during an execution.
// It is used to adjust pattern confidence based on real-world results.
type PatternFeedback struct {
	ID              int64
	PatternID       string
	ExecutionID     string
	ProjectPath     string
	Outcome         string // "success", "failure", "neutral"
	ConfidenceDelta float64
	CreatedAt       time.Time
}

// SaveCrossPattern saves a new cross-project pattern or updates an existing one.
// On conflict, the pattern is updated and its occurrence count is incremented.
func (s *Store) SaveCrossPattern(pattern *CrossPattern) error {
	examples, _ := json.Marshal(pattern.Examples)

	return s.withRetry("SaveCrossPattern", func() error {
		_, err := s.db.Exec(`
			INSERT INTO cross_patterns (id, pattern_type, title, description, context, examples, confidence, occurrences, is_anti_pattern, scope, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, CURRENT_TIMESTAMP)
			ON CONFLICT(id) DO UPDATE SET
				title = excluded.title,
				description = excluded.description,
				context = excluded.context,
				examples = excluded.examples,
				confidence = excluded.confidence,
				occurrences = cross_patterns.occurrences + 1,
				updated_at = CURRENT_TIMESTAMP
		`, pattern.ID, pattern.Type, pattern.Title, pattern.Description, pattern.Context, string(examples), pattern.Confidence, pattern.Occurrences, pattern.IsAntiPattern, pattern.Scope)
		return err
	})
}

// GetCrossPattern retrieves a cross-project pattern by its unique ID.
// Returns sql.ErrNoRows if the pattern is not found.
func (s *Store) GetCrossPattern(id string) (*CrossPattern, error) {
	row := s.db.QueryRow(`
		SELECT id, pattern_type, title, description, context, examples, confidence, occurrences, is_anti_pattern, scope, created_at, updated_at
		FROM cross_patterns WHERE id = ?
	`, id)

	var p CrossPattern
	var examplesStr string
	if err := row.Scan(&p.ID, &p.Type, &p.Title, &p.Description, &p.Context, &examplesStr, &p.Confidence, &p.Occurrences, &p.IsAntiPattern, &p.Scope, &p.CreatedAt, &p.UpdatedAt); err != nil {
		return nil, err
	}

	if examplesStr != "" {
		if err := json.Unmarshal([]byte(examplesStr), &p.Examples); err != nil {
			slog.Warn("failed to unmarshal cross pattern examples",
				slog.String("pattern_id", p.ID),
				slog.Any("error", err))
		}
	}

	return &p, nil
}

// GetCrossPatternsByType retrieves all cross-project patterns of a specific type.
// Results are ordered by confidence and occurrence count descending.
func (s *Store) GetCrossPatternsByType(patternType string) ([]*CrossPattern, error) {
	rows, err := s.db.Query(`
		SELECT id, pattern_type, title, description, context, examples, confidence, occurrences, is_anti_pattern, scope, created_at, updated_at
		FROM cross_patterns
		WHERE pattern_type = ?
		ORDER BY confidence DESC, occurrences DESC
	`, patternType)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	return s.scanCrossPatterns(rows)
}

// GetCrossPatternsForProject retrieves cross-project patterns relevant to a specific project.
// This includes patterns directly linked to the project and organization-scoped patterns.
// If includeGlobal is true, globally-scoped patterns are also included.
func (s *Store) GetCrossPatternsForProject(projectPath string, includeGlobal bool) ([]*CrossPattern, error) {
	query := `
		SELECT DISTINCT cp.id, cp.pattern_type, cp.title, cp.description, cp.context, cp.examples,
		       cp.confidence, cp.occurrences, cp.is_anti_pattern, cp.scope, cp.created_at, cp.updated_at
		FROM cross_patterns cp
		LEFT JOIN pattern_projects pp ON cp.id = pp.pattern_id
		WHERE pp.project_path = ?
		   OR cp.scope = 'org'
	`
	if includeGlobal {
		query += ` OR cp.scope = 'global'`
	}
	query += ` ORDER BY cp.confidence DESC, cp.occurrences DESC`

	rows, err := s.db.Query(query, projectPath)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	return s.scanCrossPatterns(rows)
}

// GetTopCrossPatterns retrieves the highest-confidence cross-project patterns.
// Only patterns with confidence at or above minConfidence are returned, up to the specified limit.
func (s *Store) GetTopCrossPatterns(limit int, minConfidence float64) ([]*CrossPattern, error) {
	rows, err := s.db.Query(`
		SELECT id, pattern_type, title, description, context, examples, confidence, occurrences, is_anti_pattern, scope, created_at, updated_at
		FROM cross_patterns
		WHERE confidence >= ?
		ORDER BY confidence DESC, occurrences DESC
		LIMIT ?
	`, minConfidence, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	return s.scanCrossPatterns(rows)
}

// scanCrossPatterns scans rows into CrossPattern slice
func (s *Store) scanCrossPatterns(rows *sql.Rows) ([]*CrossPattern, error) {
	var patterns []*CrossPattern
	for rows.Next() {
		var p CrossPattern
		var examplesStr string
		if err := rows.Scan(&p.ID, &p.Type, &p.Title, &p.Description, &p.Context, &examplesStr, &p.Confidence, &p.Occurrences, &p.IsAntiPattern, &p.Scope, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		if examplesStr != "" {
			if err := json.Unmarshal([]byte(examplesStr), &p.Examples); err != nil {
				slog.Warn("failed to unmarshal cross pattern examples",
					slog.String("pattern_id", p.ID),
					slog.Any("error", err))
			}
		}
		patterns = append(patterns, &p)
	}
	return patterns, rows.Err()
}

// LinkPatternToProject creates or updates a relationship between a pattern and a project.
// If the link exists, the usage count is incremented; otherwise a new link is created.
func (s *Store) LinkPatternToProject(patternID, projectPath string) error {
	return s.withRetry("LinkPatternToProject", func() error {
		_, err := s.db.Exec(`
			INSERT INTO pattern_projects (pattern_id, project_path, uses, last_used)
			VALUES (?, ?, 1, CURRENT_TIMESTAMP)
			ON CONFLICT(pattern_id, project_path) DO UPDATE SET
				uses = pattern_projects.uses + 1,
				last_used = CURRENT_TIMESTAMP
		`, patternID, projectPath)
		return err
	})
}

// GetProjectsForPattern retrieves all projects that use a specific pattern.
// Results are ordered by usage count descending.
func (s *Store) GetProjectsForPattern(patternID string) ([]*PatternProjectLink, error) {
	rows, err := s.db.Query(`
		SELECT pattern_id, project_path, uses, success_count, failure_count, last_used
		FROM pattern_projects
		WHERE pattern_id = ?
		ORDER BY uses DESC
	`, patternID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var links []*PatternProjectLink
	for rows.Next() {
		var link PatternProjectLink
		if err := rows.Scan(&link.PatternID, &link.ProjectPath, &link.Uses, &link.SuccessCount, &link.FailureCount, &link.LastUsed); err != nil {
			return nil, err
		}
		links = append(links, &link)
	}
	return links, rows.Err()
}

// RecordPatternFeedback records feedback when a pattern is applied during an execution.
// Based on the outcome ("success", "failure", or "neutral"), it adjusts the pattern's
// confidence score and updates project-level success/failure counts.
// All three writes (insert feedback, update confidence, update project link) run
// in a single transaction so a partial failure cannot leave the tables inconsistent.
func (s *Store) RecordPatternFeedback(feedback *PatternFeedback) error {
	return s.withRetry("RecordPatternFeedback", func() error {
		tx, err := s.db.BeginTx(context.Background(), nil)
		if err != nil {
			return fmt.Errorf("begin tx: %w", err)
		}
		defer func() { _ = tx.Rollback() }()

		result, err := tx.Exec(`
			INSERT INTO pattern_feedback (pattern_id, execution_id, project_path, outcome, confidence_delta)
			VALUES (?, ?, ?, ?, ?)
		`, feedback.PatternID, feedback.ExecutionID, feedback.ProjectPath, feedback.Outcome, feedback.ConfidenceDelta)
		if err != nil {
			return err
		}
		id, _ := result.LastInsertId()
		feedback.ID = id

		switch feedback.Outcome {
		case "success":
			if _, err := tx.Exec(`
				UPDATE cross_patterns SET confidence = min(0.95, max(0.1, confidence + ?)) WHERE id = ?
			`, feedback.ConfidenceDelta, feedback.PatternID); err != nil {
				return err
			}
			if _, err := tx.Exec(`
				UPDATE pattern_projects SET success_count = success_count + 1 WHERE pattern_id = ? AND project_path = ?
			`, feedback.PatternID, feedback.ProjectPath); err != nil {
				return err
			}
		case "failure":
			if _, err := tx.Exec(`
				UPDATE cross_patterns SET confidence = max(0.1, min(0.95, confidence - ?)) WHERE id = ?
			`, feedback.ConfidenceDelta, feedback.PatternID); err != nil {
				return err
			}
			if _, err := tx.Exec(`
				UPDATE pattern_projects SET failure_count = failure_count + 1 WHERE pattern_id = ? AND project_path = ?
			`, feedback.PatternID, feedback.ProjectPath); err != nil {
				return err
			}
		}

		return tx.Commit()
	})
}

// SearchCrossPatterns searches patterns by title, description, or context using substring matching.
// Results are ordered by confidence and occurrence count descending, up to the specified limit.
func (s *Store) SearchCrossPatterns(query string, limit int) ([]*CrossPattern, error) {
	searchTerm := "%" + query + "%"
	rows, err := s.db.Query(`
		SELECT id, pattern_type, title, description, context, examples, confidence, occurrences, is_anti_pattern, scope, created_at, updated_at
		FROM cross_patterns
		WHERE title LIKE ? OR description LIKE ? OR context LIKE ?
		ORDER BY confidence DESC, occurrences DESC
		LIMIT ?
	`, searchTerm, searchTerm, searchTerm, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	return s.scanCrossPatterns(rows)
}

// DeleteCrossPattern deletes a cross-project pattern by ID.
// Related pattern_projects and pattern_feedback records are deleted via foreign key cascade.
func (s *Store) DeleteCrossPattern(id string) error {
	return s.withRetry("DeleteCrossPattern", func() error {
		_, err := s.db.Exec(`DELETE FROM cross_patterns WHERE id = ?`, id)
		return err
	})
}

// GetCrossPatternStats returns aggregate statistics about cross-project patterns
// including counts, average confidence, and breakdown by pattern type.
func (s *Store) GetCrossPatternStats() (*CrossPatternStats, error) {
	var stats CrossPatternStats

	// Get total counts
	row := s.db.QueryRow(`
		SELECT
			COUNT(*) as total,
			COALESCE(SUM(CASE WHEN is_anti_pattern = 0 THEN 1 ELSE 0 END), 0) as patterns,
			COALESCE(SUM(CASE WHEN is_anti_pattern = 1 THEN 1 ELSE 0 END), 0) as anti_patterns,
			COALESCE(AVG(confidence), 0) as avg_confidence,
			COALESCE(SUM(occurrences), 0) as total_occurrences
		FROM cross_patterns
	`)
	if err := row.Scan(&stats.TotalPatterns, &stats.Patterns, &stats.AntiPatterns, &stats.AvgConfidence, &stats.TotalOccurrences); err != nil {
		return nil, err
	}

	// Get type breakdown
	rows, err := s.db.Query(`
		SELECT pattern_type, COUNT(*) as count
		FROM cross_patterns
		GROUP BY pattern_type
	`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	stats.ByType = make(map[string]int)
	for rows.Next() {
		var pType string
		var count int
		if err := rows.Scan(&pType, &count); err != nil {
			return nil, err
		}
		stats.ByType[pType] = count
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Get project count
	row = s.db.QueryRow(`SELECT COUNT(DISTINCT project_path) FROM pattern_projects`)
	_ = row.Scan(&stats.ProjectCount)

	return &stats, nil
}

// CrossPatternStats holds aggregate statistics about cross-project patterns.
type CrossPatternStats struct {
	TotalPatterns    int
	Patterns         int
	AntiPatterns     int
	AvgConfidence    float64
	TotalOccurrences int
	ByType           map[string]int
	ProjectCount     int
}

// Session represents a dashboard session with token usage and task counts.
// Sessions are keyed by date (YYYY-MM-DD) for daily aggregation.
type Session struct {
	ID                string
	Date              string // YYYY-MM-DD format
	StartedAt         time.Time
	EndedAt           *time.Time
	TotalInputTokens  int
	TotalOutputTokens int
	TotalCostCents    int
	TasksCompleted    int
	TasksFailed       int
}

// GetOrCreateDailySession retrieves today's session or creates a new one.
// Sessions are keyed by date to aggregate daily metrics.
func (s *Store) GetOrCreateDailySession() (*Session, error) {
	today := time.Now().Format("2006-01-02")

	// Try to get existing session for today
	row := s.db.QueryRow(`
		SELECT id, date, started_at, ended_at, total_input_tokens, total_output_tokens,
		       total_cost_cents, tasks_completed, tasks_failed
		FROM sessions WHERE date = ?
	`, today)

	var session Session
	var endedAt sql.NullTime
	err := row.Scan(&session.ID, &session.Date, &session.StartedAt, &endedAt,
		&session.TotalInputTokens, &session.TotalOutputTokens,
		&session.TotalCostCents, &session.TasksCompleted, &session.TasksFailed)

	if err == sql.ErrNoRows {
		// Create new session for today
		// GH-5310: StartedAt is stamped in UTC — EndSession writes ended_at via
		// SQL CURRENT_TIMESTAMP (UTC), so a local-zone StartedAt would leave
		// this row in the same mixed-zone state the executions table had
		// before this fix (started_at/ended_at differing by the host offset).
		session = Session{
			ID:        fmt.Sprintf("session-%s-%d", today, time.Now().UnixNano()),
			Date:      today,
			StartedAt: time.Now().UTC(),
		}
		err = s.withRetry("GetOrCreateDailySession", func() error {
			_, err := s.db.Exec(`
				INSERT INTO sessions (id, date, started_at)
				VALUES (?, ?, ?)
			`, session.ID, session.Date, session.StartedAt)
			return err
		})
		if err != nil {
			return nil, fmt.Errorf("failed to create session: %w", err)
		}
		return &session, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get session: %w", err)
	}

	if endedAt.Valid {
		session.EndedAt = &endedAt.Time
	}

	return &session, nil
}

// UpdateSessionTokens updates token counts for a session.
func (s *Store) UpdateSessionTokens(sessionID string, inputTokens, outputTokens int) error {
	return s.withRetry("UpdateSessionTokens", func() error {
		_, err := s.db.Exec(`
			UPDATE sessions
			SET total_input_tokens = total_input_tokens + ?,
			    total_output_tokens = total_output_tokens + ?
			WHERE id = ?
		`, inputTokens, outputTokens, sessionID)
		return err
	})
}

// UpdateSessionTaskCount updates task completion/failure counts.
func (s *Store) UpdateSessionTaskCount(sessionID string, completed, failed int) error {
	return s.withRetry("UpdateSessionTaskCount", func() error {
		_, err := s.db.Exec(`
			UPDATE sessions
			SET tasks_completed = tasks_completed + ?,
			    tasks_failed = tasks_failed + ?
			WHERE id = ?
		`, completed, failed, sessionID)
		return err
	})
}

// LifetimeTokens holds cumulative token and cost totals from all executions.
type LifetimeTokens struct {
	InputTokens      int64
	OutputTokens     int64
	TotalTokens      int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	TotalCostUSD     float64
}

// GetLifetimeTokens returns cumulative token usage and cost across all executions.
// Unlike session-scoped data, this survives restarts by querying the executions table directly.
// Rows with zero tokens (dispatcher queue rows, early-failure rows) are excluded so they
// don't dilute per-task averages.
// If projectPath is non-empty, only executions for that project are counted.
// GH-4735: canary sandbox executions are excluded, matching every other
// lifetime aggregate (GetLifetimeTaskCounts, GetIssueLevelCounts, etc.) —
// this was the only lifetime aggregate the GH-4240/TASK-436 canary-filter
// wave missed.
func (s *Store) GetLifetimeTokens(projectPath string) (*LifetimeTokens, error) {
	q := `
		SELECT
			COALESCE(SUM(tokens_input), 0),
			COALESCE(SUM(tokens_output), 0),
			COALESCE(SUM(tokens_total), 0),
			COALESCE(SUM(tokens_cache_read), 0),
			COALESCE(SUM(tokens_cache_write), 0),
			COALESCE(SUM(estimated_cost_usd), 0)
		FROM executions
		WHERE tokens_total > 0 AND COALESCE(is_canary, 0) = 0`
	var row *sql.Row
	if projectPath != "" {
		row = s.db.QueryRow(q+` AND project_path = ?`, projectPath)
	} else {
		row = s.db.QueryRow(q)
	}

	var lt LifetimeTokens
	if err := row.Scan(&lt.InputTokens, &lt.OutputTokens, &lt.TotalTokens,
		&lt.CacheReadTokens, &lt.CacheWriteTokens, &lt.TotalCostUSD); err != nil {
		return nil, fmt.Errorf("failed to get lifetime tokens: %w", err)
	}
	return &lt, nil
}

// LifetimeTaskCounts holds cumulative outcome counts from all executions.
// TASK-358: Failed counts genuine task failures only; non-failure terminal
// outcomes (no-op, stalled, declined, rate-limited, infra, skipped) are broken
// out separately so the dashboard does not inflate the failed count.
type LifetimeTaskCounts struct {
	Total     int
	Succeeded int
	Failed    int
	// Declined counts both dispatched-then-declined rows (status='declined')
	// and pre-flight-declined rows (status='declined-preflight', GH-4845
	// fold-in) — a decline is a decline for volume/fleet purposes regardless
	// of which stage caught it, and folding it into the existing bucket
	// avoids a 10th column just for a rarer sub-case.
	Declined    int
	NoOp        int
	Stalled     int
	RateLimited int
	Infra       int
	Skipped     int
	// NeedsHuman counts status='needs_human' rows (holdPushedBranch and the
	// pre-PR review hold): terminal, neither an attempt success nor a failure.
	NeedsHuman int
}

// NonFailure returns the total of all non-failure terminal outcomes (everything
// that is neither succeeded nor a genuine failure). TASK-358. A needs_human
// hold is a non-failure outcome (GH-6148).
func (c LifetimeTaskCounts) NonFailure() int {
	return c.NoOp + c.Stalled + c.Declined + c.RateLimited + c.Infra + c.Skipped + c.NeedsHuman
}

// GetLifetimeTaskCounts returns cumulative task counts across all executions.
// Parallels GetLifetimeTokens — survives restarts by querying executions table directly.
// If projectPath is non-empty, only executions for that project are counted.
func (s *Store) GetLifetimeTaskCounts(projectPath string) (*LifetimeTaskCounts, error) {
	const cols = `
		SELECT
			COUNT(*),
			COALESCE(SUM(CASE WHEN status = 'completed' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'failed' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status IN ('declined', 'declined-preflight') THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'no_op' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'stalled' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'rate_limited' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'infra' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'skipped' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'needs_human' THEN 1 ELSE 0 END), 0)
		FROM executions`
	var row *sql.Row
	// GH-4240: canary sandbox executions never count toward these lifetime
	// baselines, project-scoped or not.
	if projectPath != "" {
		row = s.db.QueryRow(cols+` WHERE COALESCE(is_canary, 0) = 0 AND project_path = ?`, projectPath)
	} else {
		row = s.db.QueryRow(cols + ` WHERE COALESCE(is_canary, 0) = 0`)
	}

	var tc LifetimeTaskCounts
	if err := row.Scan(&tc.Total, &tc.Succeeded, &tc.Failed, &tc.Declined, &tc.NoOp, &tc.Stalled,
		&tc.RateLimited, &tc.Infra, &tc.Skipped, &tc.NeedsHuman); err != nil {
		return nil, fmt.Errorf("failed to get lifetime task counts: %w", err)
	}
	return &tc, nil
}

// WindowedStats holds cost/success stats over a rolling time window
// (GH-4735), replacing the lifetime-flavored headline numbers that blend
// model eras. All fields are computed from a single population — every
// execution row with created_at >= since, COALESCE(is_canary, 0) = 0, and
// (if projectPath is non-empty) project_path = projectPath — so unlike
// GetLifetimeTokens/GetLifetimeTaskCounts (mismatched populations: one
// filters tokens_total, the other doesn't) there is no cross-aggregate
// population drift.
//
// "Issue" below means one distinct (task_id, project_path) pair, deduped
// across retry attempts (mirrors IssueLevelCounts). IssuesAttempted counts
// distinct issues having >= 1 execution with status IN ('completed',
// 'failed') in the window — this is a deliberate simplification: an issue
// whose only window activity is a neutral terminal status (no_op, infra,
// skipped, declined, stalled, rate_limited) counts nowhere (not attempted,
// not delivered), since none of those outcomes represent a real attempt at
// shipping. GH-7305: an issue whose work merged is attempted and delivered
// whatever the status of its row — also a held or superseded one, and one that
// a pull request from another branch closed (see shippedRowClause). TotalCostUSD sums estimated_cost_usd across ALL executions in
// the window regardless of status — a failed retry that burned tokens is
// real spend and must not be dropped from the cost total.
type WindowedStats struct {
	WindowDays int

	TotalCostUSD     float64 // SUM(estimated_cost_usd), all executions in window (canary-excluded)
	IssuesAttempted  int     // distinct issues with >= 1 completed, failed or shipped execution in window
	IssuesDelivered  int     // distinct issues with >= 1 shipped execution in window
	CostPerDelivered float64 // TotalCostUSD / IssuesDelivered, 0 when IssuesDelivered == 0

	AttemptCompleted   int     // executions with status = 'completed' in window
	AttemptFailed      int     // executions with status = 'failed' in window
	AttemptSuccessRate float64 // AttemptCompleted / (AttemptCompleted + AttemptFailed), 0 when both are 0
	DeliveryRate       float64 // IssuesDelivered / IssuesAttempted, 0 when IssuesAttempted == 0

	// AttemptTotal and the neutral-status buckets below give the TUI queue
	// card's windowed 9-way breakdown (mirrors LifetimeTaskCounts), computed
	// in the same query/population as everything above. These are per-attempt
	// row counts, not deduped-by-issue like IssuesAttempted/IssuesDelivered.
	AttemptTotal       int // all executions in window (canary-excluded), any status
	AttemptDeclined    int // status IN ('declined', 'declined-preflight') — GH-4845 fold-in, see GetLifetimeTaskCounts.Declined
	AttemptNoOp        int
	AttemptStalled     int
	AttemptRateLimited int
	AttemptInfra       int
	AttemptSkipped     int
	AttemptNeedsHuman  int // status = 'needs_human' (GH-6148): a hold is neither an attempt success nor a failure
}

// shippedRowClause selects the executions rows whose work shipped (GH-7305):
// the row is completed, or a pull request from another branch merged and
// closed the ticket, or the ledger has a real merged event. The merged events
// of the old archaeology heal were guesses and don't count.
const shippedRowClause = `(
	status = 'completed'
	OR EXISTS (
		SELECT 1 FROM execution_events ee
		WHERE ee.execution_id = executions.id AND (
			ee.stage = '` + string(StageMergedElsewhere) + `'
			OR (
				ee.stage = '` + string(StageMerged) + `'
				AND COALESCE(ee.detail, '') NOT LIKE '` + archaeologyHealDetail + `%'
			)
		)
	)
)`

// GetWindowedStats returns cost/success stats for executions with
// created_at >= since. If projectPath is non-empty, only executions for
// that project are counted. See WindowedStats for the exact population and
// neutral-status handling. GH-4735: replaces lifetime headline numbers,
// which blend model eras and mismatch aggregate populations.
//
// GH-5310: since is normalized to UTC before binding — see
// GetExecutionsInPeriod's note on why an un-normalized bound skews the
// window against UTC-written created_at rows.
func (s *Store) GetWindowedStats(projectPath string, since time.Time) (WindowedStats, error) {
	since = since.UTC()
	const cols = `
		SELECT
			COALESCE(SUM(estimated_cost_usd), 0),
			COUNT(DISTINCT CASE WHEN status = 'failed' OR ` + shippedRowClause + ` THEN task_id || '|' || project_path END),
			COUNT(DISTINCT CASE WHEN ` + shippedRowClause + ` THEN task_id || '|' || project_path END),
			COUNT(*),
			COALESCE(SUM(CASE WHEN status = 'completed' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'failed' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status IN ('declined', 'declined-preflight') THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'no_op' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'stalled' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'rate_limited' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'infra' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'skipped' THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN status = 'needs_human' THEN 1 ELSE 0 END), 0)
		FROM executions
		WHERE created_at >= ? AND COALESCE(is_canary, 0) = 0`

	var row *sql.Row
	if projectPath != "" {
		row = s.db.QueryRow(cols+` AND project_path = ?`, since, projectPath)
	} else {
		row = s.db.QueryRow(cols, since)
	}

	var ws WindowedStats
	if err := row.Scan(&ws.TotalCostUSD, &ws.IssuesAttempted, &ws.IssuesDelivered, &ws.AttemptTotal,
		&ws.AttemptCompleted, &ws.AttemptFailed, &ws.AttemptDeclined, &ws.AttemptNoOp,
		&ws.AttemptStalled, &ws.AttemptRateLimited, &ws.AttemptInfra, &ws.AttemptSkipped,
		&ws.AttemptNeedsHuman); err != nil {
		return WindowedStats{}, fmt.Errorf("failed to get windowed stats: %w", err)
	}

	if ws.IssuesDelivered > 0 {
		ws.CostPerDelivered = ws.TotalCostUSD / float64(ws.IssuesDelivered)
	}
	if ws.IssuesAttempted > 0 {
		ws.DeliveryRate = float64(ws.IssuesDelivered) / float64(ws.IssuesAttempted)
	}
	if attemptTotal := ws.AttemptCompleted + ws.AttemptFailed; attemptTotal > 0 {
		ws.AttemptSuccessRate = float64(ws.AttemptCompleted) / float64(attemptTotal)
	}

	return ws, nil
}

// IssueLevelCounts holds unique-issue outcome counts, deduped by task_id
// across retry attempts. Contrast with LifetimeTaskCounts, which counts every
// executions row (one row per attempt) — a task retried twice before
// shipping contributes 1 to IssueLevelCounts.Shipped but 3 rows (2 failed +
// 1 completed) to LifetimeTaskCounts. TASK-392: this is what "did the issue
// eventually ship" should be measured against, not per-attempt totals.
type IssueLevelCounts struct {
	Attempted int // distinct task_id with at least one execution row
	Shipped   int // distinct task_id with at least one 'completed' execution row
}

// GetIssueLevelCounts returns unique-issue attempt/ship counts, deduped by
// task_id. If projectPath is non-empty, only executions for that project are
// counted. TASK-392.
func (s *Store) GetIssueLevelCounts(projectPath string) (*IssueLevelCounts, error) {
	const cols = `
		SELECT
			COUNT(DISTINCT task_id),
			COUNT(DISTINCT CASE WHEN status = 'completed' THEN task_id END)
		FROM executions`
	var row *sql.Row
	// GH-4240: canary sandbox executions never count toward issue-level
	// attempted/shipped baselines, project-scoped or not.
	if projectPath != "" {
		row = s.db.QueryRow(cols+` WHERE COALESCE(is_canary, 0) = 0 AND project_path = ?`, projectPath)
	} else {
		row = s.db.QueryRow(cols + ` WHERE COALESCE(is_canary, 0) = 0`)
	}

	var c IssueLevelCounts
	if err := row.Scan(&c.Attempted, &c.Shipped); err != nil {
		return nil, fmt.Errorf("failed to get issue-level counts: %w", err)
	}
	return &c, nil
}

// IssueLevelModelCounts holds unique-issue attempt/ship counts for one model,
// deduped by task_id within that model — the per-model counterpart to
// IssueLevelCounts. GH-4483: the attempt-level pilot_executions_total{model,
// result} counter charges every retry/rate-limit death to its model, so a
// task that failed twice on claude-sonnet-5 before shipping on the third
// attempt reads as 1 success / 2 failures (33%) even though the issue
// eventually shipped. This pairs with GetIssueLevelCounts to answer "did
// issues on this model eventually ship" instead of "how many attempts on
// this model succeeded".
type IssueLevelModelCounts struct {
	Model     string
	Attempted int // distinct task_id with at least one execution row on this model
	Shipped   int // distinct task_id with at least one 'completed' execution row on this model
}

// GetIssueLevelCountsByModel returns unique-issue attempt/ship counts broken
// out by model_name, deduped by task_id within each model bucket. If
// projectPath is non-empty, only executions for that project are counted.
// Rows with an empty model_name are excluded rather than bucketed under
// "unknown" — see GetLifetimeCounterBaselines for why. GH-4483.
func (s *Store) GetIssueLevelCountsByModel(projectPath string) ([]IssueLevelModelCounts, error) {
	const cols = `
		SELECT
			model_name,
			COUNT(DISTINCT task_id),
			COUNT(DISTINCT CASE WHEN status = 'completed' THEN task_id END)
		FROM executions
		WHERE COALESCE(is_canary, 0) = 0 AND model_name IS NOT NULL AND model_name != ''`

	var rows *sql.Rows
	var err error
	// GH-4240: canary sandbox executions never count toward issue-level
	// attempted/shipped baselines, project-scoped or not.
	if projectPath != "" {
		rows, err = s.db.Query(cols+` AND project_path = ? GROUP BY model_name`, projectPath)
	} else {
		rows, err = s.db.Query(cols + ` GROUP BY model_name`)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get issue-level counts by model: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []IssueLevelModelCounts
	for rows.Next() {
		var c IssueLevelModelCounts
		if err := rows.Scan(&c.Model, &c.Attempted, &c.Shipped); err != nil {
			return nil, fmt.Errorf("failed to scan issue-level model count row: %w", err)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate issue-level model counts: %w", err)
	}
	return out, nil
}

// ModelDirectionKey identifies a token bucket by model and direction, mirroring
// autopilot's internal tokenKey so lifetime baselines line up with the
// in-memory Prometheus counter they hydrate (GH-4041).
type ModelDirectionKey struct {
	Model     string
	Direction string
}

// ModelResultKey identifies an execution bucket by model and outcome, mirroring
// autopilot's internal execKey (GH-4041).
type ModelResultKey struct {
	Model  string
	Result string
}

// LifetimeCounterBaselines holds per-label lifetime totals aggregated from the
// executions table, used to restore Prometheus counter baselines on daemon
// startup so external dashboards match the store's lifetime totals across
// restarts instead of resetting to zero (GH-4041). Read-only — computed from
// existing columns, no schema changes.
type LifetimeCounterBaselines struct {
	TokensByModelDirection  map[ModelDirectionKey]int64
	CostByModel             map[string]float64
	CostByModelKeySource    map[ModelKeySourceKey]float64 // GH-5676; GH-6016 adds billing mode
	ExecutionsByModelResult map[ModelResultKey]int64
}

// ModelKeySourceKey keys the per-model, per-Anthropic-key-source, per-billing-mode
// cost baseline (GH-5676, GH-6016).
type ModelKeySourceKey struct {
	Model       string
	KeySource   string
	BillingMode string
}

// GetLifetimeCounterBaselines aggregates lifetime token, cost, and execution
// totals from the executions table, broken down the same way the live
// Prometheus counters are keyed (model+direction for tokens, model for cost,
// model+result for executions). GH-4041.
//
// GH-4483: the execution "result" label used to collapse the executions
// table's richer status vocabulary (completed/failed/declined/no_op/stalled/
// rate_limited/infra/skipped) down to just "success"/"stalled"/"failed" —
// mirroring what the live RecordExecution() call sites happened to emit at
// the time. That made every non-failure terminal outcome (declined, no_op,
// rate_limited, infra, skipped) read as a genuine "failed" in the per-model
// panel, the same defect TASK-392/#4070 fixed for the headline
// pilot_success_rate. This now preserves the full taxonomy instead, mirroring
// that fix: each status gets its own result label. The live per-event
// counter still only ever emits a narrower set of labels between restarts
// (see runner.go), but the store-hydrated baseline — which is what dashboards
// and this daemon's own restarts read — is now accurate, and the label set
// widens over time as the daemon restarts and re-hydrates.
//
// Rows with an empty model_name are excluded entirely rather than bucketed
// under "unknown": they are pre-GH-4041 rows or executions that died before
// invoking Claude, and carry zero tokens (verified: SUM(tokens_input+
// tokens_output)=0 for every such row), so they are not a real "model" and
// only pollute the per-model panel.
func (s *Store) GetLifetimeCounterBaselines() (*LifetimeCounterBaselines, error) {
	baselines := &LifetimeCounterBaselines{
		TokensByModelDirection:  make(map[ModelDirectionKey]int64),
		CostByModel:             make(map[string]float64),
		CostByModelKeySource:    make(map[ModelKeySourceKey]float64),
		ExecutionsByModelResult: make(map[ModelResultKey]int64),
	}

	// Rows with zero tokens (dispatcher queue rows, early-failure rows) are
	// excluded so they don't dilute the baseline, mirroring GetLifetimeTokens.
	tokRows, err := s.db.Query(`
		SELECT
			COALESCE(NULLIF(model_name, ''), 'unknown'),
			COALESCE(SUM(tokens_input), 0),
			COALESCE(SUM(tokens_output), 0),
			COALESCE(SUM(tokens_cache_write), 0),
			COALESCE(SUM(tokens_cache_read), 0),
			COALESCE(SUM(estimated_cost_usd), 0)
		FROM executions
		WHERE tokens_total > 0 AND COALESCE(is_canary, 0) = 0
		GROUP BY model_name
	`)
	if err != nil {
		return nil, fmt.Errorf("failed to get lifetime token/cost baselines: %w", err)
	}
	defer func() { _ = tokRows.Close() }()

	for tokRows.Next() {
		var model string
		var input, output, cacheWrite, cacheRead int64
		var cost float64
		if err := tokRows.Scan(&model, &input, &output, &cacheWrite, &cacheRead, &cost); err != nil {
			return nil, fmt.Errorf("failed to scan lifetime token/cost baseline row: %w", err)
		}
		if input > 0 {
			baselines.TokensByModelDirection[ModelDirectionKey{Model: model, Direction: "input"}] = input
		}
		if output > 0 {
			baselines.TokensByModelDirection[ModelDirectionKey{Model: model, Direction: "output"}] = output
		}
		if cacheWrite > 0 {
			baselines.TokensByModelDirection[ModelDirectionKey{Model: model, Direction: "cache_creation"}] = cacheWrite
		}
		if cacheRead > 0 {
			baselines.TokensByModelDirection[ModelDirectionKey{Model: model, Direction: "cache_read"}] = cacheRead
		}
		if cost != 0 {
			baselines.CostByModel[model] += cost
		}
	}
	if err := tokRows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate lifetime token/cost baselines: %w", err)
	}

	// GH-5676: the same cost population split by key_source, so the
	// key_source label on pilot_execution_cost_usd_total survives a restart.
	// Same WHERE as the query above; rows without a recorded key_source
	// (pre-GH-5676) bucket as 'unknown'.
	costRows, err := s.db.Query(`
		SELECT
			COALESCE(NULLIF(model_name, ''), 'unknown'),
			COALESCE(NULLIF(key_source, ''), 'unknown'),
			COALESCE(NULLIF(billing_mode, ''), 'unknown'),
			COALESCE(SUM(estimated_cost_usd), 0)
		FROM executions
		WHERE tokens_total > 0 AND COALESCE(is_canary, 0) = 0
		GROUP BY 1, 2, 3
	`)
	if err != nil {
		return nil, fmt.Errorf("failed to get lifetime cost-by-key-source baselines: %w", err)
	}
	defer func() { _ = costRows.Close() }()
	for costRows.Next() {
		var model, keySource, billingMode string
		var cost float64
		if err := costRows.Scan(&model, &keySource, &billingMode, &cost); err != nil {
			return nil, fmt.Errorf("failed to scan lifetime cost-by-key-source row: %w", err)
		}
		if cost != 0 {
			baselines.CostByModelKeySource[ModelKeySourceKey{Model: model, KeySource: NormalizeKeySource(keySource), BillingMode: NormalizeBillingMode(billingMode)}] += cost
		}
	}
	if err := costRows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate lifetime cost-by-key-source baselines: %w", err)
	}

	execRows, err := s.db.Query(`
		SELECT
			model_name,
			CASE
				WHEN status = 'completed' THEN 'success'
				WHEN status = 'declined' THEN 'declined'
				WHEN status = 'no_op' THEN 'no_op'
				WHEN status = 'stalled' THEN 'stalled'
				WHEN status = 'rate_limited' THEN 'rate_limited'
				WHEN status = 'infra' THEN 'infra'
				WHEN status = 'skipped' THEN 'skipped'
				ELSE 'failed'
			END AS result,
			COUNT(*)
		FROM executions
		WHERE status NOT IN ('queued', 'pending', 'running')
			AND COALESCE(is_canary, 0) = 0
			AND model_name IS NOT NULL AND model_name != ''
		GROUP BY model_name, result
	`)
	if err != nil {
		return nil, fmt.Errorf("failed to get lifetime execution baselines: %w", err)
	}
	defer func() { _ = execRows.Close() }()

	for execRows.Next() {
		var model, result string
		var count int64
		if err := execRows.Scan(&model, &result, &count); err != nil {
			return nil, fmt.Errorf("failed to scan lifetime execution baseline row: %w", err)
		}
		baselines.ExecutionsByModelResult[ModelResultKey{Model: model, Result: result}] += count
	}
	if err := execRows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate lifetime execution baselines: %w", err)
	}

	return baselines, nil
}

// LifetimePRCounters holds lifetime PR-family counter baselines derived from
// the durable execution_events ledger (GH-4093, follow-up to GH-4029/GH-4041).
// PR #4043 deliberately skipped hydrating pilot_prs_merged_total/
// pilot_prs_failed_total on the premise that no persisted state survives a
// restart — that premise was wrong for these two: autopilot_pr_state rows are
// deleted on PR completion (controller.go persistRemovePR), but every
// merged/failed transition is also durably logged to execution_events
// (GH-3844/TASK-379 C3), which is append-only and never pruned.
type LifetimePRCounters struct {
	Merged int64
	Failed int64
}

// GetLifetimePRCounters queries execution_events for lifetime pilot_prs_merged_total
// / pilot_prs_failed_total baselines, deduped per execution_id (COUNT(DISTINCT),
// not COUNT(*)) so a stage logged more than once for the same execution is not
// double counted.
//
// GH-4121: no longer the metrics_hydrator source for these two counters — the
// ledger only goes back to its TASK-379/GH-3844 introduction and undercounts
// against every other lifetime counter, which all hydrate all-time from the
// executions table. See GetLifetimePRCountersFromExecutions, the current
// hydration source. Kept here (still covered by TestGetLifetimePRCounters)
// as the more precise event-level source, available if a future caller needs
// per-execution rather than per-task granularity.
//
// "failed" is ambiguous in the raw ledger: the executor writes stage='failed'
// for executions that never produced a PR (Claude Code failed before any PR
// existed — internal/executor/runner.go, dispatcher.go), while the autopilot
// controller writes stage='failed' for PRs that failed after being created
// (CI failure, merge failure, release failure — controller.go
// executionEventStageFor). Both share the same execution_events.stage value,
// so counting all 'failed' rows would conflate "task never shipped a PR" with
// "PR-family failure" and wildly overcount pilot_prs_failed_total (most
// executions fail during coding, not PR review). Restricting to execution_ids
// that also have a 'pr_created' row scopes both merged and failed to genuine
// PR outcomes, matching what RecordPRMerged/RecordPRFailed count live.
func (s *Store) GetLifetimePRCounters() (*LifetimePRCounters, error) {
	counters := &LifetimePRCounters{}

	rows, err := s.db.Query(`
		SELECT stage, COUNT(DISTINCT execution_id)
		FROM execution_events
		WHERE stage IN (?, ?)
			AND execution_id IN (
				SELECT execution_id FROM execution_events WHERE stage = ?
			)
		GROUP BY stage
	`, string(StageMerged), string(StageFailed), string(StagePRCreated))
	if err != nil {
		return nil, fmt.Errorf("failed to get lifetime PR counters: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var stage string
		var count int64
		if err := rows.Scan(&stage, &count); err != nil {
			return nil, fmt.Errorf("failed to scan lifetime PR counter row: %w", err)
		}
		switch Stage(stage) {
		case StageMerged:
			counters.Merged = count
		case StageFailed:
			counters.Failed = count
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate lifetime PR counters: %w", err)
	}

	return counters, nil
}

// GetLifetimePRCountersFromExecutions computes lifetime pilot_prs_merged_total /
// pilot_prs_failed_total baselines from the executions table instead of the
// execution_events ledger (GH-4121, follow-up to GH-4093). The ledger only
// goes back to its TASK-379/GH-3844 introduction, so it undercounts merged/
// failed PRs by ~20x against every other lifetime counter — all of which
// (pilot_issues_shipped_total, pilot_execution_cost_usd_total, token totals)
// hydrate all-time from executions. This gives the PR-outcome counters the
// same all-time population.
//
// Both counts dedupe by task_id (a task retried across several execution rows
// contributes at most once), mirroring GetIssueLevelCounts.Shipped:
//   - Merged: distinct task_id with a 'completed' row carrying a PR URL — the
//     same "shipped-with-PR" population issues_shipped already treats as
//     honest.
//   - Failed: distinct task_id with a 'failed' row carrying a PR URL (a
//     genuine PR-family failure — CI/merge/release failed after a PR
//     existed), EXCLUDING any task_id that also has a merged row. Without
//     that exclusion a task that failed once and then shipped on retry would
//     count in both buckets, double counting the same task_id across the two
//     metrics.
//
// If projectPath is non-empty, only executions for that project are counted
// (matches GetIssueLevelCounts).
func (s *Store) GetLifetimePRCountersFromExecutions(projectPath string) (*LifetimePRCounters, error) {
	// GH-4240: is_canary = 0 excludes the canary sandbox from both the outer
	// count and the "already merged elsewhere" exclusion subquery — otherwise
	// a canary task_id colliding with the subquery's scope could leak in.
	const cols = `
		SELECT
			COUNT(DISTINCT CASE WHEN status = 'completed' AND pr_url <> '' THEN task_id END),
			COUNT(DISTINCT CASE
				WHEN status = 'failed' AND pr_url <> '' AND task_id NOT IN (
					SELECT task_id FROM executions
					WHERE status = 'completed' AND pr_url <> '' AND COALESCE(is_canary, 0) = 0 AND (? = '' OR project_path = ?)
				) THEN task_id
			END)
		FROM executions
		WHERE COALESCE(is_canary, 0) = 0 AND (? = '' OR project_path = ?)`

	row := s.db.QueryRow(cols, projectPath, projectPath, projectPath, projectPath)

	counters := &LifetimePRCounters{}
	if err := row.Scan(&counters.Merged, &counters.Failed); err != nil {
		return nil, fmt.Errorf("failed to get lifetime PR counters from executions: %w", err)
	}
	return counters, nil
}

// LifetimeCIRunCounters holds lifetime pilot_ci_runs_total{result} baselines
// derived from the durable execution_events ledger (GH-4134). Unlike
// pilot_prs_merged_total/pilot_prs_failed_total, CI pass/fail verdicts have
// no pre-ledger equivalent in the executions table — the executor never
// persisted a per-verdict CI outcome before TASK-379/GH-3844 introduced this
// ledger, so this is genuinely the only historical source (reset-on-restart
// for any verdict older than the ledger, documented in FEATURE-MATRIX.md).
type LifetimeCIRunCounters struct {
	Pass int64
	Fail int64
}

// GetLifetimeCIRunCounters queries execution_events for lifetime
// pilot_ci_runs_total{result} baselines, deduped per execution_id (COUNT(
// DISTINCT), not COUNT(*)) so a stage logged more than once for the same
// execution is not double counted — mirrors GetLifetimePRCounters. Live
// recording (controller.go handleWaitingCI/handleCIFailed) only ever
// transitions a given execution to ci_passed or ci_failed once (both are
// terminal for that stage), so this dedupe is defensive, not load-bearing.
func (s *Store) GetLifetimeCIRunCounters() (*LifetimeCIRunCounters, error) {
	counters := &LifetimeCIRunCounters{}

	// GH-4240: join back to executions so a canary sandbox run's CI verdicts
	// don't inflate this lifetime baseline (execution_events has no
	// project/canary info of its own).
	rows, err := s.db.Query(`
		SELECT ee.stage, COUNT(DISTINCT ee.execution_id)
		FROM execution_events ee
		JOIN executions e ON e.id = ee.execution_id
		WHERE ee.stage IN (?, ?) AND COALESCE(e.is_canary, 0) = 0
		GROUP BY ee.stage
	`, string(StageCIPassed), string(StageCIFailed))
	if err != nil {
		return nil, fmt.Errorf("failed to get lifetime CI run counters: %w", err)
	}
	defer func() { _ = rows.Close() }()

	for rows.Next() {
		var stage string
		var count int64
		if err := rows.Scan(&stage, &count); err != nil {
			return nil, fmt.Errorf("failed to scan lifetime CI run counter row: %w", err)
		}
		switch Stage(stage) {
		case StageCIPassed:
			counters.Pass = count
		case StageCIFailed:
			counters.Fail = count
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate lifetime CI run counters: %w", err)
	}

	return counters, nil
}

// earliestStageOccurrences returns, per execution_id, the earliest occurred_at
// for the given stage. Selects the raw column directly (not through a
// GROUP BY/MIN() aggregate) — the sqlite driver only recovers the DATETIME
// declared-type for direct column reads; scanning an aggregate result into
// time.Time fails, so ORDER BY + first-write-wins in Go stands in for MIN().
// GH-4240: joins back to executions to drop canary-sandbox rows — every
// caller feeds a throughput histogram that must stay canary-blind.
func (s *Store) earliestStageOccurrences(stage Stage) (map[string]time.Time, error) {
	rows, err := s.db.Query(`
		SELECT ee.execution_id, ee.occurred_at
		FROM execution_events ee
		JOIN executions e ON e.id = ee.execution_id
		WHERE ee.stage = ? AND COALESCE(e.is_canary, 0) = 0
		ORDER BY ee.occurred_at ASC, ee.id ASC
	`, string(stage))
	if err != nil {
		return nil, fmt.Errorf("failed to query %s stage occurrences: %w", stage, err)
	}
	defer func() { _ = rows.Close() }()

	out := make(map[string]time.Time)
	for rows.Next() {
		var execID string
		var occurredAt time.Time
		if err := rows.Scan(&execID, &occurredAt); err != nil {
			return nil, fmt.Errorf("failed to scan %s stage occurrence: %w", stage, err)
		}
		if _, exists := out[execID]; !exists {
			out[execID] = occurredAt
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate %s stage occurrences: %w", stage, err)
	}
	return out, nil
}

// GetLifetimePRTimeToMerge derives pilot_pr_time_to_merge_seconds histogram
// samples from execution_events timestamps: for every execution_id that has
// both a 'pr_created' and a 'merged' row, the sample is the earliest 'merged'
// occurred_at minus the earliest 'pr_created' occurred_at (GH-4093). Samples
// with a non-positive duration are dropped defensively — they should not
// occur (occurred_at is a monotonic write-time clock per InsertExecutionEvent)
// but a negative bucket observation would corrupt the histogram.
func (s *Store) GetLifetimePRTimeToMerge() ([]time.Duration, error) {
	created, err := s.earliestStageOccurrences(StagePRCreated)
	if err != nil {
		return nil, err
	}
	merged, err := s.earliestStageOccurrences(StageMerged)
	if err != nil {
		return nil, err
	}

	var samples []time.Duration
	for execID, mergedAt := range merged {
		createdAt, ok := created[execID]
		if !ok {
			continue
		}
		if d := mergedAt.Sub(createdAt); d > 0 {
			samples = append(samples, d)
		}
	}
	return samples, nil
}

// timedSample pairs a histogram observation with the wall-clock time it
// occurred, so callers can sort chronologically before applying a
// most-recent-N cap (Metrics.maxSamples) — execution_events queries return
// results keyed by a Go map, which has no stable iteration order.
type timedSample struct {
	at time.Time
	d  time.Duration
}

func sortedDurations(samples []timedSample) []time.Duration {
	sort.Slice(samples, func(i, j int) bool { return samples[i].at.Before(samples[j].at) })
	out := make([]time.Duration, len(samples))
	for i, sm := range samples {
		out[i] = sm.d
	}
	return out
}

// GetLifetimeTimeToPR derives pilot_time_to_pr_seconds histogram samples from
// execution_events timestamps: for every execution_id that has both a
// 'running' and a 'pr_created' row, the sample is the earliest 'pr_created'
// occurred_at minus the earliest 'running' occurred_at (GH-4211, mirrors
// GetLifetimePRTimeToMerge). Samples are returned oldest-first so a caller
// capping to the most recent N keeps the right tail.
func (s *Store) GetLifetimeTimeToPR() ([]time.Duration, error) {
	running, err := s.earliestStageOccurrences(StageRunning)
	if err != nil {
		return nil, err
	}
	created, err := s.earliestStageOccurrences(StagePRCreated)
	if err != nil {
		return nil, err
	}

	var samples []timedSample
	for execID, createdAt := range created {
		startedAt, ok := running[execID]
		if !ok {
			continue
		}
		if d := createdAt.Sub(startedAt); d > 0 {
			samples = append(samples, timedSample{at: createdAt, d: d})
		}
	}
	return sortedDurations(samples), nil
}

// GetLifetimeQueueWait derives pilot_queue_wait_seconds histogram samples
// directly from the executions table: for every row with a non-null
// started_at, the sample is started_at minus created_at (GH-4211). Unlike
// GetLifetimeTimeToPR/GetLifetimePRTimeToMerge this reads executions, not
// execution_events — queue wait is a property of the execution row itself,
// not a ledger transition. Samples are returned oldest-first.
func (s *Store) GetLifetimeQueueWait() ([]time.Duration, error) {
	rows, err := s.db.Query(`
		SELECT created_at, started_at
		FROM executions
		WHERE started_at IS NOT NULL AND COALESCE(is_canary, 0) = 0
		ORDER BY started_at ASC
	`)
	if err != nil {
		return nil, fmt.Errorf("failed to query queue wait samples: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var samples []time.Duration
	for rows.Next() {
		var createdAt, startedAt time.Time
		if err := rows.Scan(&createdAt, &startedAt); err != nil {
			return nil, fmt.Errorf("failed to scan queue wait row: %w", err)
		}
		if d := startedAt.Sub(createdAt); d > 0 {
			samples = append(samples, d)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate queue wait rows: %w", err)
	}
	return samples, nil
}

// GetLifetimeApprovalWait derives pilot_approval_wait_seconds histogram
// samples from execution_events timestamps: for every execution_id that has
// both an 'awaiting_approval' and a 'merged' row, the sample is the earliest
// 'merged' occurred_at minus the earliest 'awaiting_approval' occurred_at
// (GH-4211). The live path (Controller.applyApprovalDecision) also observes
// a sample when approval is rejected/times out, but that decision itself is
// never durably persisted as a distinct ledger stage — only the terminal
// 'merged' transition is — so a rejected/timed-out approval has no
// ledger-derivable pair and is not represented here (reset-on-restart for
// that subset, same as the operational counters documented below). Samples
// are returned oldest-first.
func (s *Store) GetLifetimeApprovalWait() ([]time.Duration, error) {
	awaiting, err := s.earliestStageOccurrences(StageAwaitingApproval)
	if err != nil {
		return nil, err
	}
	merged, err := s.earliestStageOccurrences(StageMerged)
	if err != nil {
		return nil, err
	}

	var samples []timedSample
	for execID, mergedAt := range merged {
		awaitingAt, ok := awaiting[execID]
		if !ok {
			continue
		}
		if d := mergedAt.Sub(awaitingAt); d > 0 {
			samples = append(samples, timedSample{at: mergedAt, d: d})
		}
	}
	return sortedDurations(samples), nil
}

// EndSession marks a session as ended.
func (s *Store) EndSession(sessionID string) error {
	return s.withRetry("EndSession", func() error {
		_, err := s.db.Exec(`
			UPDATE sessions SET ended_at = CURRENT_TIMESTAMP WHERE id = ?
		`, sessionID)
		return err
	})
}

// AutopilotMetricsRow represents a persisted autopilot metrics snapshot.
type AutopilotMetricsRow struct {
	ID                  int64
	SnapshotAt          time.Time
	IssuesSuccess       int
	IssuesFailed        int
	IssuesRateLimited   int
	PRsMerged           int
	PRsFailed           int
	PRsConflicting      int
	CircuitBreakerTrips int
	APIErrorsTotal      int
	APIErrorRate        float64
	QueueDepth          int
	FailedQueueDepth    int
	ActivePRs           int
	SuccessRate         float64
	AvgCIWaitMs         int64
	AvgMergeTimeMs      int64
	AvgExecutionMs      int64
	// Per-model/direction counters added in GH-2856. Keys use "model|direction"
	// (TokensConsumed, ExecutionsByResult) or plain model string (ExecutionCostUSD).
	TokensConsumed     map[string]int64   // "model|direction" → token count
	ExecutionCostUSD   map[string]float64 // model → cumulative USD cost
	ExecutionsByResult map[string]int64   // "model|result" → execution count
}

// SaveAutopilotMetrics persists an autopilot metrics snapshot to SQLite.
//
// GH-5310: row.SnapshotAt is normalized to UTC at bind time so callers don't
// each have to remember to do it — PruneAutopilotMetrics's cutoff and
// GetLatestAutopilotMetrics's ORDER BY snapshot_at both assume the column is
// uniformly UTC on disk.
func (s *Store) SaveAutopilotMetrics(row *AutopilotMetricsRow) error {
	tokensJSON := marshalMapJSON(row.TokensConsumed)
	costJSON := marshalMapJSON(row.ExecutionCostUSD)
	execsJSON := marshalMapJSON(row.ExecutionsByResult)
	snapshotAt := row.SnapshotAt.UTC()

	return s.withRetry("SaveAutopilotMetrics", func() error {
		_, err := s.db.Exec(`
			INSERT INTO autopilot_metrics (
				snapshot_at, issues_success, issues_failed, issues_rate_limited,
				prs_merged, prs_failed, prs_conflicting, circuit_breaker_trips,
				api_errors_total, api_error_rate, queue_depth, failed_queue_depth,
				active_prs, success_rate, avg_ci_wait_ms, avg_merge_time_ms, avg_execution_ms,
				tokens_consumed_json, execution_cost_usd_json, executions_by_result_json
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		`,
			snapshotAt,
			row.IssuesSuccess, row.IssuesFailed, row.IssuesRateLimited,
			row.PRsMerged, row.PRsFailed, row.PRsConflicting,
			row.CircuitBreakerTrips, row.APIErrorsTotal, row.APIErrorRate,
			row.QueueDepth, row.FailedQueueDepth, row.ActivePRs,
			row.SuccessRate, row.AvgCIWaitMs, row.AvgMergeTimeMs, row.AvgExecutionMs,
			tokensJSON, costJSON, execsJSON,
		)
		return err
	})
}

// GetRecentAutopilotMetrics returns the most recent metrics snapshots.
func (s *Store) GetRecentAutopilotMetrics(limit int) ([]*AutopilotMetricsRow, error) {
	rows, err := s.db.Query(`
		SELECT id, snapshot_at, issues_success, issues_failed, issues_rate_limited,
			prs_merged, prs_failed, prs_conflicting, circuit_breaker_trips,
			api_errors_total, api_error_rate, queue_depth, failed_queue_depth,
			active_prs, success_rate, avg_ci_wait_ms, avg_merge_time_ms, avg_execution_ms,
			tokens_consumed_json, execution_cost_usd_json, executions_by_result_json
		FROM autopilot_metrics
		ORDER BY snapshot_at DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, fmt.Errorf("failed to query autopilot metrics: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var result []*AutopilotMetricsRow
	for rows.Next() {
		r := &AutopilotMetricsRow{}
		var tokensJSON, costJSON, execsJSON sql.NullString
		if err := rows.Scan(
			&r.ID, &r.SnapshotAt, &r.IssuesSuccess, &r.IssuesFailed, &r.IssuesRateLimited,
			&r.PRsMerged, &r.PRsFailed, &r.PRsConflicting, &r.CircuitBreakerTrips,
			&r.APIErrorsTotal, &r.APIErrorRate, &r.QueueDepth, &r.FailedQueueDepth,
			&r.ActivePRs, &r.SuccessRate, &r.AvgCIWaitMs, &r.AvgMergeTimeMs, &r.AvgExecutionMs,
			&tokensJSON, &costJSON, &execsJSON,
		); err != nil {
			return nil, fmt.Errorf("failed to scan autopilot metrics: %w", err)
		}
		r.TokensConsumed = unmarshalStringIntMap(tokensJSON.String)
		r.ExecutionCostUSD = unmarshalStringFloatMap(costJSON.String)
		r.ExecutionsByResult = unmarshalStringIntMap(execsJSON.String)
		result = append(result, r)
	}
	return result, rows.Err()
}

// LatestAutopilotMetrics returns the most recent persisted snapshot, or (nil, nil) if none.
func (s *Store) LatestAutopilotMetrics() (*AutopilotMetricsRow, error) {
	row := s.db.QueryRow(`
		SELECT id, snapshot_at, issues_success, issues_failed, issues_rate_limited,
			prs_merged, prs_failed, prs_conflicting, circuit_breaker_trips,
			api_errors_total, api_error_rate, queue_depth, failed_queue_depth,
			active_prs, success_rate, avg_ci_wait_ms, avg_merge_time_ms, avg_execution_ms,
			tokens_consumed_json, execution_cost_usd_json, executions_by_result_json
		FROM autopilot_metrics
		ORDER BY snapshot_at DESC
		LIMIT 1
	`)
	r := &AutopilotMetricsRow{}
	var tokensJSON, costJSON, execsJSON sql.NullString
	err := row.Scan(
		&r.ID, &r.SnapshotAt, &r.IssuesSuccess, &r.IssuesFailed, &r.IssuesRateLimited,
		&r.PRsMerged, &r.PRsFailed, &r.PRsConflicting, &r.CircuitBreakerTrips,
		&r.APIErrorsTotal, &r.APIErrorRate, &r.QueueDepth, &r.FailedQueueDepth,
		&r.ActivePRs, &r.SuccessRate, &r.AvgCIWaitMs, &r.AvgMergeTimeMs, &r.AvgExecutionMs,
		&tokensJSON, &costJSON, &execsJSON,
	)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to scan latest autopilot metrics: %w", err)
	}
	r.TokensConsumed = unmarshalStringIntMap(tokensJSON.String)
	r.ExecutionCostUSD = unmarshalStringFloatMap(costJSON.String)
	r.ExecutionsByResult = unmarshalStringIntMap(execsJSON.String)
	return r, nil
}

// PruneExecutionLogs deletes execution log entries older than the given duration.
// Returns the number of rows deleted. Runs a WAL checkpoint after a large
// prune (>1000 rows) to reclaim disk space promptly.
//
// GH-5310: cutoff is stamped in UTC — execution_logs.timestamp is now always
// written in UTC (SaveLogEntry), so a local-zone cutoff would carry a
// different on-disk text layout and skew which rows compare as "older than".
func (s *Store) PruneExecutionLogs(olderThan time.Duration) (int64, error) {
	cutoff := time.Now().UTC().Add(-olderThan)
	var result sql.Result
	err := s.withRetry("PruneExecutionLogs", func() error {
		var execErr error
		result, execErr = s.db.Exec(`DELETE FROM execution_logs WHERE timestamp < ?`, cutoff)
		return execErr
	})
	if err != nil {
		return 0, err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	if n > 1000 {
		_, _ = s.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	}
	return n, nil
}

// PruneAutopilotMetrics deletes snapshots older than the given duration.
//
// GH-5310: cutoff is stamped in UTC — autopilot_metrics.snapshot_at is now
// always written in UTC (SaveAutopilotMetrics), so a local-zone cutoff would
// carry a different on-disk text layout and skew which rows compare as
// "older than".
func (s *Store) PruneAutopilotMetrics(olderThan time.Duration) (int64, error) {
	cutoff := time.Now().UTC().Add(-olderThan)
	var result sql.Result
	err := s.withRetry("PruneAutopilotMetrics", func() error {
		var execErr error
		result, execErr = s.db.Exec(`DELETE FROM autopilot_metrics WHERE snapshot_at < ?`, cutoff)
		return execErr
	})
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

// marshalMapJSON serializes any JSON-serializable value to a string.
// Returns "{}" on nil input, nil map, or marshal error (safe default for DB storage).
func marshalMapJSON(v any) string {
	if v == nil {
		return "{}"
	}
	b, err := json.Marshal(v)
	if err != nil || string(b) == "null" {
		return "{}"
	}
	return string(b)
}

// unmarshalStringIntMap deserializes a JSON string into map[string]int64.
// Returns an empty map on empty or invalid JSON.
func unmarshalStringIntMap(s string) map[string]int64 {
	m := make(map[string]int64)
	if s == "" || s == "{}" {
		return m
	}
	_ = json.Unmarshal([]byte(s), &m)
	return m
}

// unmarshalStringFloatMap deserializes a JSON string into map[string]float64.
// Returns an empty map on empty or invalid JSON.
func unmarshalStringFloatMap(s string) map[string]float64 {
	m := make(map[string]float64)
	if s == "" || s == "{}" {
		return m
	}
	_ = json.Unmarshal([]byte(s), &m)
	return m
}

// BriefRecord represents a record of a brief that was sent.
type BriefRecord struct {
	ID        int64
	SentAt    time.Time
	Channel   string // e.g., "telegram", "slack", "email"
	BriefType string // e.g., "daily", "weekly"
	Recipient string // optional recipient identifier
}

// RecordBriefSent records that a brief was sent to a channel.
func (s *Store) RecordBriefSent(record *BriefRecord) error {
	return s.withRetry("RecordBriefSent", func() error {
		result, err := s.db.Exec(`
			INSERT INTO brief_history (sent_at, channel, brief_type, recipient)
			VALUES (?, ?, ?, ?)
		`, record.SentAt, record.Channel, record.BriefType, record.Recipient)
		if err != nil {
			return err
		}
		id, _ := result.LastInsertId()
		record.ID = id
		return nil
	})
}

// LogEntry represents a structured execution log entry.
type LogEntry struct {
	ID          int64     `json:"id"`
	ExecutionID string    `json:"executionId,omitempty"`
	Timestamp   time.Time `json:"ts"`
	Level       string    `json:"level"`
	Message     string    `json:"message"`
	Component   string    `json:"component"`
}

// SaveLogEntry persists an execution log entry and notifies all subscribers.
//
// GH-5310: entry.Timestamp is normalized to UTC before binding (and the
// caller's struct is updated in place, so subscribers fanned out below see
// the same value that was persisted). PruneExecutionLogs's cutoff assumes
// the column is uniformly UTC on disk.
func (s *Store) SaveLogEntry(entry *LogEntry) error {
	entry.Timestamp = entry.Timestamp.UTC()
	// GH-6249: mask before the row is written and before subscribers see it.
	entry.Message = secretpatterns.Redact(entry.Message)
	err := s.withRetry("SaveLogEntry", func() error {
		result, err := s.db.Exec(`
			INSERT INTO execution_logs (execution_id, timestamp, level, message, component)
			VALUES (?, ?, ?, ?, ?)
		`, entry.ExecutionID, entry.Timestamp, entry.Level, entry.Message, entry.Component)
		if err != nil {
			return err
		}
		id, _ := result.LastInsertId()
		entry.ID = id
		return nil
	})
	if err != nil {
		return err
	}

	// Fan out to subscribers (non-blocking)
	s.logSubMu.RLock()
	for ch := range s.logSubscribers {
		select {
		case ch <- entry:
		default:
			// Slow consumer, drop entry
		}
	}
	s.logSubMu.RUnlock()

	return nil
}

// SubscribeLogs returns a channel that receives new log entries as they are saved.
// The channel is buffered to avoid blocking the writer. Call UnsubscribeLogs to clean up.
func (s *Store) SubscribeLogs() chan *LogEntry {
	ch := make(chan *LogEntry, 64)
	s.logSubMu.Lock()
	s.logSubscribers[ch] = struct{}{}
	s.logSubMu.Unlock()
	return ch
}

// UnsubscribeLogs removes a subscriber channel and closes it.
func (s *Store) UnsubscribeLogs(ch chan *LogEntry) {
	s.logSubMu.Lock()
	delete(s.logSubscribers, ch)
	s.logSubMu.Unlock()
	close(ch)
}

// GetRecentLogs returns the most recent log entries ordered by timestamp descending.
func (s *Store) GetRecentLogs(limit int) ([]*LogEntry, error) {
	rows, err := s.db.Query(`
		SELECT id, COALESCE(execution_id, ''), timestamp, level, message, COALESCE(component, 'executor')
		FROM execution_logs
		ORDER BY timestamp DESC
		LIMIT ?
	`, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var entries []*LogEntry
	for rows.Next() {
		var e LogEntry
		if err := rows.Scan(&e.ID, &e.ExecutionID, &e.Timestamp, &e.Level, &e.Message, &e.Component); err != nil {
			return nil, err
		}
		entries = append(entries, &e)
	}
	return entries, rows.Err()
}

// GetLogsByExecutionID returns log entries matching executionID against execution_logs.execution_id.
// Since GH-3764-2, that column is written via Task.LogExecutionID(), which prefers the
// dispatcher-assigned executions.id UUID over the human-readable task ID (e.g. "GH-3714") —
// callers should pass the UUID for dispatcher-executed tasks and fall back to the task ID only
// for executions that never got a dispatcher-assigned ID. Returned in chronological order
// (oldest first), keeping the most recent limit entries if there are more matches than limit.
func (s *Store) GetLogsByExecutionID(executionID string, limit int) ([]*LogEntry, error) {
	rows, err := s.db.Query(`
		SELECT id, COALESCE(execution_id, ''), timestamp, level, message, COALESCE(component, 'executor')
		FROM execution_logs
		WHERE execution_id = ?
		ORDER BY timestamp DESC
		LIMIT ?
	`, executionID, limit)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var entries []*LogEntry
	for rows.Next() {
		var e LogEntry
		if err := rows.Scan(&e.ID, &e.ExecutionID, &e.Timestamp, &e.Level, &e.Message, &e.Component); err != nil {
			return nil, err
		}
		entries = append(entries, &e)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Reverse to chronological (oldest first) order for readable tail output.
	for i, j := 0, len(entries)-1; i < j; i, j = i+1, j-1 {
		entries[i], entries[j] = entries[j], entries[i]
	}

	return entries, nil
}

// GetLastBriefSentAny returns the most recent brief record of briefType on any
// channel, or nil when none has been sent. The daily brief's period starts at
// this time (GH-5813).
func (s *Store) GetLastBriefSentAny(briefType string) (*BriefRecord, error) {
	row := s.db.QueryRow(`
		SELECT id, sent_at, channel, brief_type, COALESCE(recipient, '')
		FROM brief_history
		WHERE brief_type = ?
		ORDER BY sent_at DESC
		LIMIT 1
	`, briefType)

	var record BriefRecord
	err := row.Scan(&record.ID, &record.SentAt, &record.Channel, &record.BriefType, &record.Recipient)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &record, nil
}

// GetLastBriefSent returns the most recent brief record for a given channel
// and brief type. Returns nil if no matching brief has been sent.
//
// GH-5257: briefType is a required filter, not just channel — brief_history
// rows from a second scheduled brief type (e.g. "receipts") on the same
// Telegram channel would otherwise satisfy a channel-only lookup and corrupt
// the other brief type's catch-up logic (false catch-up fires / false skips).
func (s *Store) GetLastBriefSent(channel, briefType string) (*BriefRecord, error) {
	row := s.db.QueryRow(`
		SELECT id, sent_at, channel, brief_type, COALESCE(recipient, '')
		FROM brief_history
		WHERE channel = ? AND brief_type = ?
		ORDER BY sent_at DESC
		LIMIT 1
	`, channel, briefType)

	var record BriefRecord
	err := row.Scan(&record.ID, &record.SentAt, &record.Channel, &record.BriefType, &record.Recipient)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &record, nil
}
