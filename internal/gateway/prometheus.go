package gateway

import (
	"fmt"
	"io"
	"log/slog"
	"regexp"
	"sort"
	"sync"
	"time"

	"github.com/qf-studio/pilot/internal/alerts"
	"github.com/qf-studio/pilot/internal/autopilot"
	"github.com/qf-studio/pilot/internal/comms"
	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/leakscan"
	"github.com/qf-studio/pilot/internal/logging"
	"github.com/qf-studio/pilot/internal/memory"
)

// commitSuffixPattern matches the trailing "-g<hash>[-dirty]" segment that
// `git describe --tags --always --dirty` appends to the version string when
// the build isn't exactly on a tag (e.g. "v2.259.1-29-g35450fea", or
// "v2.259.1-29-g35450fea-dirty"). This is the same VERSION computation the
// Makefile uses to stamp main.version via -ldflags -X (see Makefile
// LDFLAGS) — there's no separate commit ldflag, so the commit is recovered
// from the version string itself.
var commitSuffixPattern = regexp.MustCompile(`-g([0-9a-f]{7,40})(-dirty)?$`)

// commitFromVersion extracts the short VCS commit hash embedded in a
// git-describe-style version string (GH-4864). Clean tag builds (e.g.
// "v2.259.1") and non-git-describe versions (e.g. the "1.0.0" fallback for
// binaries built without ldflags) carry no embedded commit, so this returns
// "unknown" rather than guessing.
func commitFromVersion(version string) string {
	m := commitSuffixPattern.FindStringSubmatch(version)
	if m == nil {
		return "unknown"
	}
	return m[1] + m[2]
}

// goPanicCounter is the concrete PanicCounter wired into the logging package.
// It accumulates per-component panic counts and is read by WritePrometheus.
type goPanicCounter struct {
	mu     sync.Mutex
	counts map[string]int64
}

func newGoPanicCounter() *goPanicCounter {
	return &goPanicCounter{counts: make(map[string]int64)}
}

func (c *goPanicCounter) Inc(component string) {
	c.mu.Lock()
	c.counts[component]++
	c.mu.Unlock()
}

func (c *goPanicCounter) snapshot() map[string]int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]int64, len(c.counts))
	for k, v := range c.counts {
		out[k] = v
	}
	return out
}

// PrometheusExporter formats metrics for Prometheus scraping.
type PrometheusExporter struct {
	metricsSource MetricsSource
	alertsSource  AlertMetricsSource
	evalSource    EvalMetricsSource // GH-4922: optional, set via SetEvalMetricsSource
	pollerSource  PollerUpSource    // GH-5588: optional, set via SetPollerSource
	chatSource    ChatMetricsSource // GH-5677: optional, set via SetChatSource
	// dailyCapDispatched reports distinct tickets dispatched in the current
	// org-local day (GH-5808); nil leaves the gauge off. Set via
	// SetDailyCapDispatched.
	dailyCapDispatched func() (n int, ok bool, err error)
	panicCtr           *goPanicCounter
	version            string // GH-4864: running process's compiled-in version, set via SetBuildInfo
	commit             string // GH-4864: VCS commit parsed from version, set via SetBuildInfo
}

// MetricsSource provides metrics data for the exporter.
type MetricsSource interface {
	Snapshot() autopilot.MetricsSnapshot
	HistogramSnapshot() autopilot.HistogramData
}

// AlertMetricsSource provides alert metrics for the exporter.
// *alerts.Engine satisfies this interface via its AlertSnapshot method.
type AlertMetricsSource interface {
	AlertSnapshot() alerts.AlertMetricsSnapshot
}

// EvalMetricsSource provides eval pass@1 data for the exporter (GH-4922).
// *memory.Store satisfies this interface via its GetEvalTaskCounts method.
type EvalMetricsSource interface {
	GetEvalTaskCounts() (memory.EvalTaskCounts, error)
}

// ChatMetricsSource provides lifetime web chat turn totals per key source
// (GH-5677). *memory.Store satisfies it via GetChatTotalsByKeySource.
type ChatMetricsSource interface {
	GetChatTotalsByKeySource() ([]memory.ChatKeySourceTotals, error)
}

// NewPrometheusExporter creates a new Prometheus exporter and wires the panic counter.
func NewPrometheusExporter(source MetricsSource) *PrometheusExporter {
	ctr := newGoPanicCounter()
	logging.SetPanicCounter(ctr)
	return &PrometheusExporter{metricsSource: source, panicCtr: ctr}
}

// SetAlertsSource wires an alert metrics source into the exporter.
func (e *PrometheusExporter) SetAlertsSource(s AlertMetricsSource) {
	e.alertsSource = s
}

// SetEvalSource wires an eval metrics source into the exporter (GH-4922).
func (e *PrometheusExporter) SetEvalSource(s EvalMetricsSource) {
	e.evalSource = s
}

// SetChatSource wires the chat turn totals into the exporter (GH-5677).
func (e *PrometheusExporter) SetChatSource(s ChatMetricsSource) {
	e.chatSource = s
}

// SetDailyCapDispatched wires the count behind
// pilot_daily_ticket_cap_dispatched_today (GH-5808).
func (e *PrometheusExporter) SetDailyCapDispatched(fn func() (n int, ok bool, err error)) {
	e.dailyCapDispatched = fn
}

// SetPollerSource wires per-adapter poller up/down state into the exporter (GH-5588).
func (e *PrometheusExporter) SetPollerSource(s PollerUpSource) {
	e.pollerSource = s
}

// SetBuildInfo records the running process's version/commit for the
// pilot_build_info gauge (GH-4864). Called by Server.SetVersion.
func (e *PrometheusExporter) SetBuildInfo(version, commit string) {
	e.version = version
	e.commit = commit
}

// WritePrometheus writes metrics in Prometheus text format to the writer.
func (e *PrometheusExporter) WritePrometheus(w io.Writer) error {
	snap := e.metricsSource.Snapshot()
	hist := e.metricsSource.HistogramSnapshot()

	// --- Counters ---

	// pilot_issues_processed_total
	writeHelp(w, "pilot_issues_processed_total", "Total issues processed by result type")
	writeType(w, "pilot_issues_processed_total", "counter")
	for result, count := range snap.IssuesProcessed {
		writeCounter(w, "pilot_issues_processed_total", count, "result", result)
	}
	// Ensure standard results always appear (even if 0)
	for _, result := range []string{"success", "failed", "rate_limited"} {
		if _, exists := snap.IssuesProcessed[result]; !exists {
			writeCounter(w, "pilot_issues_processed_total", 0, "result", result)
		}
	}

	// pilot_prs_merged_total (GH-4511): session-scoped only — starts at 0 on
	// every process restart and is never hydrated with a store baseline. A
	// hydrated baseline previously caused Prometheus counter-reset artifacts:
	// when the baseline landed below the pre-restart live value,
	// increase()/rate() treated it as a reset and replayed the whole
	// baseline as fabricated new activity. Use pilot_prs_merged_lifetime for
	// the all-time total instead.
	writeHelp(w, "pilot_prs_merged_total", "PRs successfully merged since this process started, one per shipped issue (task_id) regardless of retries. Resets to 0 on restart — see pilot_prs_merged_lifetime for the all-time total")
	writeType(w, "pilot_prs_merged_total", "counter")
	writeCounter(w, "pilot_prs_merged_total", snap.PRsMerged)

	// pilot_prs_failed_total (GH-4511): session-scoped only, see
	// pilot_prs_merged_total above.
	writeHelp(w, "pilot_prs_failed_total", "Genuine PR-family failures since this process started (a PR was created but failed CI/merge/release; excludes coding-stage failures with no PR and issues that later shipped). Resets to 0 on restart — see pilot_prs_failed_lifetime for the all-time total")
	writeType(w, "pilot_prs_failed_total", "counter")
	writeCounter(w, "pilot_prs_failed_total", snap.PRsFailed)

	// pilot_prs_merged_lifetime / pilot_prs_failed_lifetime (GH-4511): gauges
	// hydrated once at boot from the store's durable lifetime baseline
	// (GetLifetimePRCountersFromExecutions) and bumped alongside the session
	// counters above on every live merge/failure. Gauges are immune to the
	// counter-reset misinterpretation that affected the old hydrated
	// counters, so this is the correct series for all-time/dashboard totals
	// across restarts.
	writeHelp(w, "pilot_prs_merged_lifetime", "Total PRs successfully merged, all-time across restarts, one per shipped issue (task_id) regardless of retries")
	writeType(w, "pilot_prs_merged_lifetime", "gauge")
	writeGauge(w, "pilot_prs_merged_lifetime", float64(snap.PRsMergedLifetime))

	writeHelp(w, "pilot_prs_failed_lifetime", "Total genuine PR-family failures, all-time across restarts (a PR was created but failed CI/merge/release; excludes coding-stage failures with no PR and issues that later shipped)")
	writeType(w, "pilot_prs_failed_lifetime", "gauge")
	writeGauge(w, "pilot_prs_failed_lifetime", float64(snap.PRsFailedLifetime))

	// pilot_ci_runs_total (GH-4134): true CI pass/fail counter, distinct from
	// the pilot_prs_failed_total proxy — that counter also folds in approval
	// rejections, merge escalations, and size-guard failures (see
	// RecordPRFailed call sites), so it overcounts as a CI health signal.
	// Lifetime baseline comes from the execution_events ledger (see
	// GetLifetimeCIRunCounters); verdicts predating the ledger are not
	// recoverable, unlike pilot_prs_merged_total/pilot_prs_failed_total which
	// backfill from the executions table.
	writeHelp(w, "pilot_ci_runs_total", "Total CI verdicts by result (pass, fail), one per distinct CI run — not per fix-iteration retry. CI pass rate = sum(result=\"pass\") / sum(all). Lifetime baseline hydrated from the execution_events ledger only (no pre-ledger source), so restarts before the ledger's introduction are not reflected")
	writeType(w, "pilot_ci_runs_total", "counter")
	for result, count := range snap.CIRuns {
		writeCounter(w, "pilot_ci_runs_total", count, "result", result)
	}
	for _, result := range []string{"pass", "fail"} {
		if _, exists := snap.CIRuns[result]; !exists {
			writeCounter(w, "pilot_ci_runs_total", 0, "result", result)
		}
	}

	// pilot_prs_conflicting_total
	writeHelp(w, "pilot_prs_conflicting_total", "Total PRs with merge conflicts")
	writeType(w, "pilot_prs_conflicting_total", "counter")
	writeCounter(w, "pilot_prs_conflicting_total", snap.PRsConflicting)

	// pilot_circuit_breaker_trips_total
	writeHelp(w, "pilot_circuit_breaker_trips_total", "Total circuit breaker trips")
	writeType(w, "pilot_circuit_breaker_trips_total", "counter")
	writeCounter(w, "pilot_circuit_breaker_trips_total", snap.CircuitBreakerTrips)

	// pilot_platform_breaker_trips_total (GH-4791): destructive CI-failure
	// actions suppressed because the shared cross-PR platform-outage breaker
	// was open, distinct from the per-PR pilot_circuit_breaker_trips_total
	// above.
	writeHelp(w, "pilot_platform_breaker_trips_total", "Total destructive CI-failure actions suppressed by the shared platform-outage breaker")
	writeType(w, "pilot_platform_breaker_trips_total", "counter")
	writeCounter(w, "pilot_platform_breaker_trips_total", snap.PlatformBreakerTrips)

	// pilot_platform_breaker_open (GH-4791): 1 while the shared platform-outage
	// breaker is open (destructive CI-failure actions suppressed), 0 otherwise.
	writeHelp(w, "pilot_platform_breaker_open", "Whether the shared platform-outage breaker is currently open (1) or closed (0)")
	writeType(w, "pilot_platform_breaker_open", "gauge")
	platformBreakerOpenValue := 0.0
	if snap.PlatformBreakerOpen {
		platformBreakerOpenValue = 1.0
	}
	writeGauge(w, "pilot_platform_breaker_open", platformBreakerOpenValue)

	// pilot_rate_limit_floor_engaged_total (GH-4391): counts distinct
	// episodes where the shared GitHub rate-limit budget dropped below the
	// reserved floor and background scans (merged-PR scans, orphan-PR
	// sweeps, reconciler evidence fetches) were paused. Pollers and
	// active-PR CI watches are never gated, so this metric being nonzero
	// does not imply degraded polling.
	writeHelp(w, "pilot_rate_limit_floor_engaged_total", "Total GitHub rate-limit budget-floor engagement episodes (background scans paused; pollers/active-PR CI watches unaffected)")
	writeType(w, "pilot_rate_limit_floor_engaged_total", "counter")
	writeCounter(w, "pilot_rate_limit_floor_engaged_total", snap.RateLimitFloorEngagements)

	// autopilot_stage_timeouts_total (GH-5541): per-PR stage-handler calls
	// abandoned by the per-stage deadline. Any nonzero rate means one PR's
	// stage was blocking the shared PR loop.
	writeHelp(w, "autopilot_stage_timeouts_total", "Total per-PR stage handler calls abandoned by the per-stage deadline (orchestrator.autopilot.stage_timeout), by stage")
	writeType(w, "autopilot_stage_timeouts_total", "counter")
	for stage, count := range snap.StageTimeouts {
		writeCounter(w, "autopilot_stage_timeouts_total", count, "stage", stage)
	}

	// autopilot_stage_panics_total (GH-5547): panics recovered from per-PR stage
	// handlers that were running in the background goroutine.
	writeHelp(w, "autopilot_stage_panics_total", "Total panics recovered from per-PR autopilot stage handlers, by stage")
	writeType(w, "autopilot_stage_panics_total", "counter")
	for stage, count := range snap.StagePanics {
		writeCounter(w, "autopilot_stage_panics_total", count, "stage", stage)
	}

	// autopilot_last_tick_timestamp_seconds (GH-5541): unix time of the PR loop's
	// last progress. time() minus this value growing past ~3x the poll interval
	// means the loop is wedged. Omitted until the first tick.
	writeHelp(w, "autopilot_last_tick_timestamp_seconds", "Unix timestamp of the autopilot PR-processing loop's last progress (tick start or a PR finishing); stalest controller when several run")
	writeType(w, "autopilot_last_tick_timestamp_seconds", "gauge")
	if !snap.LastTickAt.IsZero() {
		writeGauge(w, "autopilot_last_tick_timestamp_seconds", float64(snap.LastTickAt.UnixNano())/1e9)
	}

	// autopilot_epic_parent_pass_timeouts_total (GH-5657): epic-parent reconciler
	// passes that exceeded the per-pass deadline (they run off the PR loop).
	writeHelp(w, "autopilot_epic_parent_pass_timeouts_total", "Total epic-parent reconciler passes that exceeded the per-pass deadline (orchestrator.autopilot.stage_timeout)")
	writeType(w, "autopilot_epic_parent_pass_timeouts_total", "counter")
	writeCounter(w, "autopilot_epic_parent_pass_timeouts_total", snap.EpicParentPassTimeouts)

	// autopilot_stale_branches_deleted_total (GH-5770): orphaned pilot/* remote
	// branches deleted by the opt-in stale-branch sweep.
	writeHelp(w, "autopilot_stale_branches_deleted_total", "Total orphaned pilot/* remote branches deleted by the stale-branch sweep (orchestrator.autopilot.stale_branch_sweep)")
	writeType(w, "autopilot_stale_branches_deleted_total", "counter")
	writeCounter(w, "autopilot_stale_branches_deleted_total", snap.StaleBranchesDeleted)

	// autopilot_last_epic_parent_pass_timestamp_seconds (GH-5657): unix time the
	// epic-parent reconciler pass last finished. Omitted until the first pass.
	writeHelp(w, "autopilot_last_epic_parent_pass_timestamp_seconds", "Unix timestamp of the autopilot epic-parent reconciler pass's last completion; stalest controller when several run")
	writeType(w, "autopilot_last_epic_parent_pass_timestamp_seconds", "gauge")
	if !snap.LastEpicParentPassAt.IsZero() {
		writeGauge(w, "autopilot_last_epic_parent_pass_timestamp_seconds", float64(snap.LastEpicParentPassAt.UnixNano())/1e9)
	}

	// pilot_api_errors_total
	writeHelp(w, "pilot_api_errors_total", "Total API errors by endpoint")
	writeType(w, "pilot_api_errors_total", "counter")
	for endpoint, count := range snap.APIErrors {
		writeCounter(w, "pilot_api_errors_total", count, "endpoint", endpoint)
	}

	// pilot_intent_judge_failures_total (GH-4377): pre-flight intent-judge
	// subprocess failures by cause — makes a fully-dead judge visible instead
	// of silently failing open on every issue (previously only a WARN log
	// line with no counter).
	writeHelp(w, "pilot_intent_judge_failures_total", "Total pre-flight intent-judge subprocess failures by cause (context_deadline, external_sigkill, other)")
	writeType(w, "pilot_intent_judge_failures_total", "counter")
	for cause, count := range snap.IntentJudgeFailures {
		writeCounter(w, "pilot_intent_judge_failures_total", count, "cause", cause)
	}

	// pilot_post_merge_reviews_total (GH-5861): post-merge reviews by verdict.
	writeHelp(w, "pilot_post_merge_reviews_total", "Total post-merge reviews by verdict (APPROVE, APPROVE-WITH-NOTES, REQUEST-CHANGES, unknown, exhausted, error; sampled_out = skipped by post_merge_review.sample_rate, no review ran)")
	writeType(w, "pilot_post_merge_reviews_total", "counter")
	for verdict, count := range snap.PostMergeReviewVerdicts {
		writeCounter(w, "pilot_post_merge_reviews_total", count, "verdict", verdict)
	}
	// GH-5996: reviews that read no file are counted apart from the verdicts, so
	// the verdict series sums to the number of reviews.
	writeHelp(w, "pilot_post_merge_reviews_no_files_read_total", "Total post-merge checkout reviews that read no file (also counted under their verdict)")
	writeType(w, "pilot_post_merge_reviews_no_files_read_total", "counter")
	writeCounter(w, "pilot_post_merge_reviews_no_files_read_total", snap.PostMergeReviewNoFilesRead)
	// GH-7157: reviews with no checkout, which read the diff only, by kind.
	writeHelp(w, "pilot_reviews_diff_only_total", "Total pre-PR (pre-merge) and post-merge reviews that had no checkout and read the diff only, by kind (also counted under their verdict). Resets to 0 on restart")
	writeType(w, "pilot_reviews_diff_only_total", "counter")
	diffOnly := executor.ReviewsDiffOnlyTotal()
	for _, k := range []string{executor.ReviewKindPreMerge, executor.ReviewKindPostMerge} {
		writeCounter(w, "pilot_reviews_diff_only_total", diffOnly[k], "kind", k)
	}

	// pilot_label_cleanups_total
	writeHelp(w, "pilot_label_cleanups_total", "Total label cleanup operations")
	writeType(w, "pilot_label_cleanups_total", "counter")
	for label, count := range snap.LabelCleanups {
		writeCounter(w, "pilot_label_cleanups_total", count, "label", label)
	}

	// pilot_approval_persist_misses_total
	writeHelp(w, "pilot_approval_persist_misses_total", "Total zero-row approval UPDATE misses by kind (request_id, decision)")
	writeType(w, "pilot_approval_persist_misses_total", "counter")
	for kind, count := range snap.ApprovalPersistMisses {
		writeCounter(w, "pilot_approval_persist_misses_total", count, "kind", kind)
	}
	for _, kind := range []string{"request_id", "decision"} {
		if _, exists := snap.ApprovalPersistMisses[kind]; !exists {
			writeCounter(w, "pilot_approval_persist_misses_total", 0, "kind", kind)
		}
	}

	// pilot_approval_submit_failures_total (GH-4380)
	writeHelp(w, "pilot_approval_submit_failures_total", "Total SubmitApprovalRequest errors (unregistered/misrouted approval channel)")
	writeType(w, "pilot_approval_submit_failures_total", "counter")
	writeCounter(w, "pilot_approval_submit_failures_total", snap.ApprovalSubmitFailures)

	// pilot_tokens_consumed_total
	writeHelp(w, "pilot_tokens_consumed_total", "Total tokens consumed by model and direction")
	writeType(w, "pilot_tokens_consumed_total", "counter")
	for k, v := range snap.TokensConsumed {
		writeCounter(w, "pilot_tokens_consumed_total", v, "model", k.Model, "direction", k.Direction)
	}

	// pilot_execution_cost_usd_total
	writeHelp(w, "pilot_execution_cost_usd_total", "Total execution cost in USD by model, Anthropic key source (platform, own, unknown) and billing mode (subscription, api_key, unknown)")
	writeType(w, "pilot_execution_cost_usd_total", "counter")
	for k, cost := range snap.ExecutionCostByKeySource {
		writeFloatCounter(w, "pilot_execution_cost_usd_total", cost, "model", k.Model, "key_source", k.KeySource, "billing_mode", k.BillingMode)
	}

	// pilot_executions_total
	writeHelp(w, "pilot_executions_total", "Total executions by model and result")
	writeType(w, "pilot_executions_total", "counter")
	for k, v := range snap.ExecutionsByResult {
		writeCounter(w, "pilot_executions_total", v, "model", k.Model, "result", k.Result)
	}

	// pilot_poller_skipped_total
	writeHelp(w, "pilot_poller_skipped_total", "Issues/work-items skipped by the poller before dispatch, by repo and reason")
	writeType(w, "pilot_poller_skipped_total", "counter")
	for k, count := range snap.PollerSkipped {
		writeCounter(w, "pilot_poller_skipped_total", count, "repo", k.Repo, "reason", k.Reason)
	}

	// pilot_poller_dispatched_total
	writeHelp(w, "pilot_poller_dispatched_total", "Issues/work-items dispatched by the poller for execution, by repo")
	writeType(w, "pilot_poller_dispatched_total", "counter")
	for repo, count := range snap.PollerDispatched {
		writeCounter(w, "pilot_poller_dispatched_total", count, "repo", repo)
	}

	// pilot_poller_deferred_scope_overlap_total
	writeHelp(w, "pilot_poller_deferred_scope_overlap_total", "Issues deferred due to overlapping scope with an older issue, by repo")
	writeType(w, "pilot_poller_deferred_scope_overlap_total", "counter")
	for repo, count := range snap.PollerDeferredScopeOverlap {
		writeCounter(w, "pilot_poller_deferred_scope_overlap_total", count, "repo", repo)
	}

	// --- Gauges ---

	// pilot_build_info (GH-4864): standard build-info idiom — value is
	// always 1, version/commit ride as labels. Sourced from the running
	// process's compiled-in version var (SetBuildInfo/Server.SetVersion),
	// so this changes across a hot restart (syscall.Exec) even though the
	// PID and disk binary don't — the signal every other status surface
	// (ps uptime, disk `pilot version`, doctor's pre-fix staleness check)
	// was blind to.
	writeHelp(w, "pilot_build_info", "Build information for the running Pilot process (value is always 1; version/commit are labels)")
	writeType(w, "pilot_build_info", "gauge")
	writeGaugeLabeled(w, "pilot_build_info", 1, "version", e.version, "commit", e.commit)

	// pilot_queue_depth
	writeHelp(w, "pilot_queue_depth", "Number of issues waiting in queue")
	writeType(w, "pilot_queue_depth", "gauge")
	writeGauge(w, "pilot_queue_depth", float64(snap.QueueDepth))

	// pilot_failed_queue_depth
	writeHelp(w, "pilot_failed_queue_depth", "Number of failed issues in queue")
	writeType(w, "pilot_failed_queue_depth", "gauge")
	writeGauge(w, "pilot_failed_queue_depth", float64(snap.FailedQueueDepth))

	// pilot_project_inflight_runs (GH-6830): runs in flight of each project,
	// labeled by the last element of the project path. Sorted for a stable
	// exposition.
	writeHelp(w, "pilot_project_inflight_runs", "Number of runs in flight, by project")
	writeType(w, "pilot_project_inflight_runs", "gauge")
	inflightProjects := make([]string, 0, len(snap.ProjectInflightRuns))
	for project := range snap.ProjectInflightRuns {
		inflightProjects = append(inflightProjects, project)
	}
	sort.Strings(inflightProjects)
	for _, project := range inflightProjects {
		writeGaugeLabeled(w, "pilot_project_inflight_runs", float64(snap.ProjectInflightRuns[project]), "project", project)
	}

	// pilot_daily_ticket_cap_dispatched_today (GH-5808): distinct tickets
	// dispatched in the current org-local day (executor.daily_ticket_cap_timezone),
	// the numerator of the daily ticket cap. Read from the executions table at
	// scrape time, so it survives a daemon restart.
	if e.dailyCapDispatched != nil {
		n, ok, err := e.dailyCapDispatched()
		if err != nil {
			logging.WithComponent("gateway").Warn("failed to read daily ticket count for /metrics", slog.Any("error", err))
		} else if ok {
			writeHelp(w, "pilot_daily_ticket_cap_dispatched_today", "Distinct tickets dispatched in the current org-local day (the numerator of executor.daily_ticket_cap)")
			writeType(w, "pilot_daily_ticket_cap_dispatched_today", "gauge")
			writeGauge(w, "pilot_daily_ticket_cap_dispatched_today", float64(n))
		}
	}

	// pilot_poller_unsourced_labeled_issues (GH-4488)
	writeHelp(w, "pilot_poller_unsourced_labeled_issues", "Open issues carrying the dispatch label that project board sourcing is not covering (absent from the board, or in a status other than source_status), by repo — nonzero means a board-sourced repo is silently ignoring labeled work")
	writeType(w, "pilot_poller_unsourced_labeled_issues", "gauge")
	for repo, count := range snap.UnsourcedLabeledIssues {
		writeGaugeLabeled(w, "pilot_poller_unsourced_labeled_issues", float64(count), "repo", repo)
	}

	// pilot_active_prs
	writeHelp(w, "pilot_active_prs", "Number of active PRs by stage")
	writeType(w, "pilot_active_prs", "gauge")
	for stage, count := range snap.ActivePRsByStage {
		writeGaugeLabeled(w, "pilot_active_prs", float64(count), "stage", string(stage))
	}
	// Emit zero for every defined stage not present in the snapshot so that
	// Prometheus's 5-min lookback does not hold stale non-zero values after a
	// stage transition. Mirrors the pattern at lines 41-46 (pilot_issues_processed_total)
	// and lines 88-92 (pilot_approval_persist_misses_total).
	for _, stage := range autopilot.AllPRStages() {
		if _, exists := snap.ActivePRsByStage[stage]; !exists {
			writeGaugeLabeled(w, "pilot_active_prs", 0, "stage", string(stage))
		}
	}

	// pilot_active_prs_total
	writeHelp(w, "pilot_active_prs_total", "Total number of active PRs")
	writeType(w, "pilot_active_prs_total", "gauge")
	writeGauge(w, "pilot_active_prs_total", float64(snap.TotalActivePRs))

	// pilot_api_error_rate
	writeHelp(w, "pilot_api_error_rate", "API errors per minute (5m window)")
	writeType(w, "pilot_api_error_rate", "gauge")
	writeGauge(w, "pilot_api_error_rate", snap.APIErrorRate)

	// pilot_success_rate
	writeHelp(w, "pilot_success_rate", "Per-attempt issue processing success rate (0-1), excluding rate_limited attempts. Retries inflate the denominator — prefer pilot_issue_level_success_rate for eventual-delivery health")
	writeType(w, "pilot_success_rate", "gauge")
	writeGauge(w, "pilot_success_rate", snap.SuccessRate)

	// pilot_issues_shipped_total / pilot_issues_attempted_total (TASK-392)
	writeHelp(w, "pilot_issues_shipped_total", "Number of unique issues that reached completed status, deduped by task_id across retry attempts")
	writeType(w, "pilot_issues_shipped_total", "gauge")
	writeGauge(w, "pilot_issues_shipped_total", float64(snap.IssuesShipped))

	writeHelp(w, "pilot_issues_attempted_total", "Number of unique issues attempted, deduped by task_id across retry attempts")
	writeType(w, "pilot_issues_attempted_total", "gauge")
	writeGauge(w, "pilot_issues_attempted_total", float64(snap.IssuesAttempted))

	// pilot_issue_level_success_rate
	writeHelp(w, "pilot_issue_level_success_rate", "Unique-issue success rate (0-1): pilot_issues_shipped_total / pilot_issues_attempted_total, deduped across retries")
	writeType(w, "pilot_issue_level_success_rate", "gauge")
	writeGauge(w, "pilot_issue_level_success_rate", snap.IssueLevelSuccessRate)

	// pilot_issues_shipped_by_model_total / pilot_issues_attempted_by_model_total
	// (GH-4483): per-model counterpart to pilot_issues_shipped_total /
	// pilot_issues_attempted_total above — deduped by task_id within each
	// model, so a task retried on the same model before shipping counts once,
	// not once per attempt. Pairs with pilot_executions_total{model,result},
	// which is per-attempt and dominated by mid-flight retries/rate-limit
	// deaths, to show eventual delivery per model.
	writeHelp(w, "pilot_issues_shipped_by_model_total", "Number of unique issues that reached completed status on a given model, deduped by task_id across retry attempts on that model")
	writeType(w, "pilot_issues_shipped_by_model_total", "gauge")
	for model, count := range snap.IssuesShippedByModel {
		writeGaugeLabeled(w, "pilot_issues_shipped_by_model_total", float64(count), "model", model)
	}

	writeHelp(w, "pilot_issues_attempted_by_model_total", "Number of unique issues attempted on a given model, deduped by task_id across retry attempts on that model")
	writeType(w, "pilot_issues_attempted_by_model_total", "gauge")
	for model, count := range snap.IssuesAttemptedByModel {
		writeGaugeLabeled(w, "pilot_issues_attempted_by_model_total", float64(count), "model", model)
	}

	// pilot_window_* (GH-4735): rolling-window headline cost/success gauges.
	// windowLabel carries the same day-count used to compute snap.Window* on
	// every one of the 4 gauges below, so they're always self-consistent even
	// if the configured window changes between refreshes. Values are refreshed
	// on a periodic ticker (StartWindowStatsRefresher), not per-scrape — see
	// that function's doc comment.
	windowLabel := fmt.Sprintf("%dd", snap.WindowDays)

	writeHelp(w, "pilot_window_cost_usd", "Total execution cost (USD) in the rolling window, canary-excluded, all executions including retries. Refreshed periodically (see window label for length), not per-scrape")
	writeType(w, "pilot_window_cost_usd", "gauge")
	writeGaugeLabeled(w, "pilot_window_cost_usd", snap.WindowCostUSD, "window", windowLabel)

	writeHelp(w, "pilot_window_cost_per_delivered_usd", "Rolling-window cost per delivered issue (window cost / distinct issues delivered in the window). An issue is delivered when its work merged or its execution completed, also when the row is held or superseded or a pull request from another branch closed it; 0 when no issues delivered")
	writeType(w, "pilot_window_cost_per_delivered_usd", "gauge")
	writeGaugeLabeled(w, "pilot_window_cost_per_delivered_usd", snap.WindowCostPerDeliveredUSD, "window", windowLabel)

	writeHelp(w, "pilot_window_delivery_rate", "Rolling-window delivery rate (0-1): distinct issues delivered / distinct issues attempted in the window, canary-excluded. An issue is delivered when its work merged or its execution completed, also when the row is held or superseded or a pull request from another branch closed it; 0 when no issues attempted")
	writeType(w, "pilot_window_delivery_rate", "gauge")
	writeGaugeLabeled(w, "pilot_window_delivery_rate", snap.WindowDeliveryRate, "window", windowLabel)

	writeHelp(w, "pilot_window_attempt_success_rate", "Rolling-window per-attempt success rate (0-1): completed / (completed + failed) executions in the window. Neutral statuses (no_op, infra, skipped, declined, stalled, rate_limited) are excluded from both numerator and denominator; 0 when no completed/failed attempts")
	writeType(w, "pilot_window_attempt_success_rate", "gauge")
	writeGaugeLabeled(w, "pilot_window_attempt_success_rate", snap.WindowAttemptSuccessRate, "window", windowLabel)

	// --- Histograms ---

	// pilot_pr_time_to_merge_seconds
	writeHistogram(w, "pilot_pr_time_to_merge_seconds",
		"Time from PR creation to merge",
		hist.PRTimeToMerge,
		[]float64{60, 300, 600, 1800, 3600, 7200, 14400, 28800, 86400}) // 1m, 5m, 10m, 30m, 1h, 2h, 4h, 8h, 24h

	// pilot_execution_duration_seconds
	writeHistogram(w, "pilot_execution_duration_seconds",
		"Task execution duration",
		hist.ExecutionDurations,
		[]float64{10, 30, 60, 120, 300, 600, 1200, 1800, 3600}) // 10s, 30s, 1m, 2m, 5m, 10m, 20m, 30m, 1h

	// pilot_ci_wait_duration_seconds
	writeHistogram(w, "pilot_ci_wait_duration_seconds",
		"CI wait duration",
		hist.CIWaitDurations,
		[]float64{30, 60, 120, 300, 600, 900, 1200, 1800, 3600}) // 30s, 1m, 2m, 5m, 10m, 15m, 20m, 30m, 1h

	// pilot_time_to_pr_seconds (GH-4128 registered the histogram; GH-4130
	// observes it in autopilot.Controller.OnPRCreated)
	writeHistogram(w, "pilot_time_to_pr_seconds",
		"Time from issue pickup to PR creation",
		hist.TimeToPRDurations,
		[]float64{60, 300, 600, 1200, 1800, 3600, 7200, 14400, 28800}) // 1m, 5m, 10m, 20m, 30m, 1h, 2h, 4h, 8h

	// pilot_queue_wait_seconds (GH-4128 registered the histogram; GH-4130
	// observes it in autopilot.Controller.OnPRCreated)
	writeHistogram(w, "pilot_queue_wait_seconds",
		"Time an issue spent queued before pickup",
		hist.QueueWaitDurations,
		[]float64{60, 300, 600, 1800, 3600, 7200, 14400, 28800, 86400}) // 1m, 5m, 10m, 30m, 1h, 2h, 4h, 8h, 24h

	// pilot_approval_wait_seconds (GH-4128 registered the histogram; GH-4130
	// observes it in autopilot.Controller.applyApprovalDecision)
	writeHistogram(w, "pilot_approval_wait_seconds",
		"Time a PR spent awaiting human approval",
		hist.ApprovalWaitDurations,
		[]float64{60, 300, 600, 1800, 3600, 7200, 14400, 28800, 86400}) // 1m, 5m, 10m, 30m, 1h, 2h, 4h, 8h, 24h

	// pilot_panics_total — goroutine panics recovered by SafeGo, per component
	writeHelp(w, "pilot_panics_total", "Total goroutine panics recovered by SafeGo, by component")
	writeType(w, "pilot_panics_total", "counter")
	if e.panicCtr != nil {
		for component, count := range e.panicCtr.snapshot() {
			writeCounter(w, "pilot_panics_total", count, "component", component)
		}
	}

	// pilot_leak_scan_hits_total (GH-6250): secrets the runtime leak scanner
	// found in the daemon log or a recording, by pattern kind. The value never
	// appears: kind is a pattern prefix or "configured_value".
	writeHelp(w, "pilot_leak_scan_hits_total", "Total secrets found by the runtime leak scanner in the daemon log or recordings, by kind")
	writeType(w, "pilot_leak_scan_hits_total", "counter")
	leakHits := leakscan.Hits()
	leakKinds := make([]string, 0, len(leakHits))
	for kind := range leakHits {
		leakKinds = append(leakKinds, kind)
	}
	sort.Strings(leakKinds)
	for _, kind := range leakKinds {
		writeCounter(w, "pilot_leak_scan_hits_total", leakHits[kind], "kind", kind)
	}

	// pilot_poller_up (GH-5588): 1 while an adapter's poller Start is running,
	// 0 while it is failing/retrying. A poller that failed once at startup
	// otherwise leaves intake dead with nothing on the board.
	if e.pollerSource != nil {
		writeHelp(w, "pilot_poller_up", "Whether an adapter poller is running (1) or failing/retrying its Start (0)")
		writeType(w, "pilot_poller_up", "gauge")
		pollers := e.pollerSource.PollerUpSnapshot()
		adapters := make([]string, 0, len(pollers))
		for a := range pollers {
			adapters = append(adapters, a)
		}
		sort.Strings(adapters)
		for _, a := range adapters {
			v := 0.0
			if pollers[a] {
				v = 1
			}
			writeGaugeLabeled(w, "pilot_poller_up", v, "adapter", a)
		}
	}

	// pilot_executor_result_exit_grace_kills_total (GH-5530): process-group kills
	// issued because the Claude Code subprocess outlived its grace after a
	// successful result event (orphaned tool shell holding the pipes).
	writeHelp(w, "pilot_executor_result_exit_grace_kills_total", "Total Claude Code process-group kills issued because the process outlived executor.claude_code.result_exit_grace after a successful result event. Resets to 0 on restart")
	writeType(w, "pilot_executor_result_exit_grace_kills_total", "counter")
	writeCounter(w, "pilot_executor_result_exit_grace_kills_total", executor.ResultExitGraceKillsTotal())

	// pilot_pre_pr_reviews_total / pilot_pre_pr_fixes_total (TASK-620): pre-PR
	// review verdicts and fix-round outcomes. The verdict labels are always
	// emitted; fix outcome labels are reserved for the fix round.
	writeHelp(w, "pilot_pre_pr_reviews_total", "Total pre-PR reviews that ended with a verdict, by verdict. Resets to 0 on restart")
	writeType(w, "pilot_pre_pr_reviews_total", "counter")
	reviews := executor.PrePRReviewsTotal()
	for _, v := range []string{"APPROVE", "APPROVE-WITH-NOTES", "REQUEST-CHANGES"} {
		writeCounter(w, "pilot_pre_pr_reviews_total", reviews[v], "verdict", v)
		delete(reviews, v)
	}
	for _, v := range sortedKeys(reviews) {
		writeCounter(w, "pilot_pre_pr_reviews_total", reviews[v], "verdict", v)
	}
	writeHelp(w, "pilot_pre_pr_fixes_total", "Total pre-PR fix rounds, by outcome. Resets to 0 on restart")
	writeType(w, "pilot_pre_pr_fixes_total", "counter")
	fixes := executor.PrePRFixesTotal()
	for _, o := range sortedKeys(fixes) {
		writeCounter(w, "pilot_pre_pr_fixes_total", fixes[o], "outcome", o)
	}
	// pilot_pre_pr_holds_total (GH-6148): runs the pre-PR review parked
	// needs_human with unfixed blocking defects, by project.
	writeHelp(w, "pilot_pre_pr_holds_total", "Total pre-PR review holds (run ended needs_human with unfixed blocking defects), by project. Resets to 0 on restart")
	writeType(w, "pilot_pre_pr_holds_total", "counter")
	holds := executor.PrePRHoldsTotal()
	for _, p := range sortedKeys(holds) {
		writeCounter(w, "pilot_pre_pr_holds_total", holds[p], "project", p)
	}

	// pilot_chat_turns_rejected_total: web chat turns refused by the org-wide
	// daily turn cap (adapters.chat.daily_turn_cap).
	writeHelp(w, "pilot_chat_turns_rejected_total", "Total web chat turns rejected because the org-wide daily chat-turn cap was reached. Resets to 0 on restart")
	writeType(w, "pilot_chat_turns_rejected_total", "counter")
	writeCounter(w, "pilot_chat_turns_rejected_total", comms.ChatTurnsRejectedTotal())

	// pilot_chat_turns_total / pilot_chat_cost_usd_total (GH-5677): web chat
	// turns and their list-price estimated cost by Anthropic key source. Read
	// from the chat_turns table, so they survive a daemon restart.
	if e.chatSource != nil {
		totals, err := e.chatSource.GetChatTotalsByKeySource()
		if err != nil {
			logging.WithComponent("gateway").Warn("failed to read chat totals for /metrics", slog.Any("error", err))
		} else {
			byKey := map[string]memory.ChatKeySourceTotals{"platform": {}, "own": {}, "unknown": {}}
			for _, t := range totals {
				byKey[t.KeySource] = t
			}
			keys := make([]string, 0, len(byKey))
			for k := range byKey {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			writeHelp(w, "pilot_chat_turns_total", "Total web chat turns by Anthropic key source (platform, own, unknown)")
			writeType(w, "pilot_chat_turns_total", "counter")
			for _, k := range keys {
				writeCounter(w, "pilot_chat_turns_total", byKey[k].Turns, "key_source", k)
			}
			writeHelp(w, "pilot_chat_cost_usd_total", "Total estimated web chat cost in USD by Anthropic key source (platform, own, unknown)")
			writeType(w, "pilot_chat_cost_usd_total", "counter")
			for _, k := range keys {
				writeFloatCounter(w, "pilot_chat_cost_usd_total", byKey[k].CostUSD, "key_source", k)
			}
		}
	}

	// --- Eval metrics (optional; only emitted when an EvalMetricsSource is wired) ---
	// pilot_eval_tasks_total / pilot_eval_pass_ratio (GH-4922): replaces the
	// TUI eval stats panel (renderEvalStats, removed) — pass@1 now lives in
	// the same metrics surface as the rest of the pipeline instead of a
	// bespoke dashboard card. Fleet-wide (all projects), matching the
	// GH-4830 default scope.
	if e.evalSource != nil {
		counts, err := e.evalSource.GetEvalTaskCounts()
		if err != nil {
			logging.WithComponent("gateway").Warn("failed to read eval task counts for /metrics", slog.Any("error", err))
		} else {
			writeHelp(w, "pilot_eval_tasks_total", "Total eval_tasks rows by outcome, fleet-wide across all projects. 0 for both labels when the table is empty")
			writeType(w, "pilot_eval_tasks_total", "gauge")
			writeGaugeLabeled(w, "pilot_eval_tasks_total", float64(counts.Passed), "success", "true")
			writeGaugeLabeled(w, "pilot_eval_tasks_total", float64(counts.Failed), "success", "false")

			writeHelp(w, "pilot_eval_pass_ratio", "Fraction of eval_tasks rows with success=1 (0-1), fleet-wide across all projects. 0 when the table is empty")
			writeType(w, "pilot_eval_pass_ratio", "gauge")
			total := counts.Passed + counts.Failed
			ratio := 0.0
			if total > 0 {
				ratio = float64(counts.Passed) / float64(total)
			}
			writeGauge(w, "pilot_eval_pass_ratio", ratio)
		}
	}

	// --- Alert metrics (optional; only emitted when an AlertMetricsSource is wired) ---
	if e.alertsSource != nil {
		asnap := e.alertsSource.AlertSnapshot()

		// alerts_fired_total{rule, severity}
		writeHelp(w, "alerts_fired_total", "Total alerts fired by rule and severity")
		writeType(w, "alerts_fired_total", "counter")
		for k, v := range asnap.FiredTotal {
			writeCounter(w, "alerts_fired_total", v, "rule", k.Rule, "severity", k.Severity)
		}

		// alert_delivery_total{channel, type, result}
		writeHelp(w, "alert_delivery_total", "Total alert delivery attempts by channel, type, and result")
		writeType(w, "alert_delivery_total", "counter")
		for k, v := range asnap.DeliveryTotal {
			writeCounter(w, "alert_delivery_total", v, "channel", k.Channel, "type", k.Type, "result", k.Result)
		}

		// alert_events_dropped_total
		writeHelp(w, "alert_events_dropped_total", "Total alert events dropped due to a full event queue")
		writeType(w, "alert_events_dropped_total", "counter")
		writeCounter(w, "alert_events_dropped_total", asnap.DroppedTotal)

		// alert_queue_depth
		writeHelp(w, "alert_queue_depth", "Current number of events waiting in the alert event queue")
		writeType(w, "alert_queue_depth", "gauge")
		writeGauge(w, "alert_queue_depth", float64(asnap.QueueDepth))
	}

	return nil
}

// writeHelp writes a HELP line for a metric.
// sortedKeys returns the keys of m in ascending order.
func sortedKeys(m map[string]int64) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func writeHelp(w io.Writer, name, help string) {
	_, _ = fmt.Fprintf(w, "# HELP %s %s\n", name, help)
}

// writeType writes a TYPE line for a metric.
func writeType(w io.Writer, name, metricType string) {
	_, _ = fmt.Fprintf(w, "# TYPE %s %s\n", name, metricType)
}

// writeCounter writes a counter metric line.
func writeCounter(w io.Writer, name string, value int64, labelPairs ...string) {
	if len(labelPairs) == 0 {
		_, _ = fmt.Fprintf(w, "%s %d\n", name, value)
		return
	}
	labels := formatLabels(labelPairs)
	_, _ = fmt.Fprintf(w, "%s{%s} %d\n", name, labels, value)
}

// writeFloatCounter writes a counter metric line with a float64 value.
func writeFloatCounter(w io.Writer, name string, value float64, labelPairs ...string) {
	if len(labelPairs) == 0 {
		_, _ = fmt.Fprintf(w, "%s %g\n", name, value)
		return
	}
	labels := formatLabels(labelPairs)
	_, _ = fmt.Fprintf(w, "%s{%s} %g\n", name, labels, value)
}

// writeGauge writes a gauge metric line.
func writeGauge(w io.Writer, name string, value float64) {
	_, _ = fmt.Fprintf(w, "%s %g\n", name, value)
}

// writeGaugeLabeled writes a gauge metric with labels.
func writeGaugeLabeled(w io.Writer, name string, value float64, labelPairs ...string) {
	labels := formatLabels(labelPairs)
	_, _ = fmt.Fprintf(w, "%s{%s} %g\n", name, labels, value)
}

// writeHistogram writes a histogram metric with buckets.
func writeHistogram(w io.Writer, name, help string, samples []time.Duration, buckets []float64) {
	writeHelp(w, name, help)
	writeType(w, name, "histogram")

	// Convert samples to seconds
	seconds := make([]float64, len(samples))
	var sum float64
	for i, d := range samples {
		s := d.Seconds()
		seconds[i] = s
		sum += s
	}

	// Sort for bucket counting
	sort.Float64s(seconds)

	// Write bucket lines
	count := len(seconds)
	for _, bucket := range buckets {
		// Count samples <= bucket
		bucketCount := 0
		for _, s := range seconds {
			if s <= bucket {
				bucketCount++
			}
		}
		_, _ = fmt.Fprintf(w, "%s_bucket{le=\"%g\"} %d\n", name, bucket, bucketCount)
	}
	// +Inf bucket
	_, _ = fmt.Fprintf(w, "%s_bucket{le=\"+Inf\"} %d\n", name, count)

	// Sum and count
	_, _ = fmt.Fprintf(w, "%s_sum %g\n", name, sum)
	_, _ = fmt.Fprintf(w, "%s_count %d\n", name, count)
}

// formatLabels formats label key-value pairs for Prometheus output.
func formatLabels(pairs []string) string {
	if len(pairs) == 0 {
		return ""
	}
	result := ""
	for i := 0; i < len(pairs); i += 2 {
		if i > 0 {
			result += ","
		}
		key := pairs[i]
		value := ""
		if i+1 < len(pairs) {
			value = pairs[i+1]
		}
		result += fmt.Sprintf("%s=\"%s\"", key, escapeLabel(value))
	}
	return result
}

// escapeLabel escapes special characters in label values.
func escapeLabel(s string) string {
	result := ""
	for _, c := range s {
		switch c {
		case '\\':
			result += "\\\\"
		case '"':
			result += "\\\""
		case '\n':
			result += "\\n"
		default:
			result += string(c)
		}
	}
	return result
}
