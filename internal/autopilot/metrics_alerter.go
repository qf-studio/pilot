package autopilot

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/qf-studio/pilot/internal/alerts"
)

// tripTracker tracks circuit breaker trips over time for escalation detection.
// Escalates to PagerDuty after 3+ trips within 1 hour.
type tripTracker struct {
	trips                []time.Time
	mu                   sync.Mutex
	escalationThreshold  int
	escalationWindow     time.Duration
	lastEscalationSentAt time.Time
	escalationCooldown   time.Duration
}

// newTripTracker creates a trip tracker with default settings (3 trips in 1 hour).
func newTripTracker() *tripTracker {
	return &tripTracker{
		trips:               make([]time.Time, 0),
		escalationThreshold: 3,
		escalationWindow:    1 * time.Hour,
		escalationCooldown:  1 * time.Hour,
	}
}

// recordTrip records a circuit breaker trip and returns the count of trips
// within the escalation window. Also cleans up old trips.
func (t *tripTracker) recordTrip() int {
	t.mu.Lock()
	defer t.mu.Unlock()

	now := time.Now()
	t.trips = append(t.trips, now)

	// Remove trips older than the escalation window
	cutoff := now.Add(-t.escalationWindow)
	filtered := make([]time.Time, 0, len(t.trips))
	for _, trip := range t.trips {
		if trip.After(cutoff) {
			filtered = append(filtered, trip)
		}
	}
	t.trips = filtered

	return len(t.trips)
}

// shouldEscalate returns true if escalation should be triggered based on
// the current trip count and cooldown period.
func (t *tripTracker) shouldEscalate() bool {
	t.mu.Lock()
	defer t.mu.Unlock()

	if len(t.trips) < t.escalationThreshold {
		return false
	}

	// Check if we're still in cooldown from last escalation
	if time.Since(t.lastEscalationSentAt) < t.escalationCooldown {
		return false
	}

	return true
}

// markEscalationSent records that an escalation was sent.
func (t *tripTracker) markEscalationSent() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.lastEscalationSentAt = time.Now()
}

// recentTripCount returns the count of trips within the window (thread-safe read).
func (t *tripTracker) recentTripCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.trips)
}

// MetricsAlerter periodically evaluates autopilot metrics and sends events
// to the alerts engine for rule evaluation.
type MetricsAlerter struct {
	controller    *Controller
	engine        *alerts.Engine
	interval      time.Duration
	log           *slog.Logger
	tripTracker   *tripTracker
	metricsSource SnapshotSource
	// startedAt anchors the epic-pass start window: a controller that has not
	// finished its first pass is only stale once the limit has elapsed since here.
	startedAt time.Time
}

// NewMetricsAlerter creates a new MetricsAlerter. Deadlock/stuck-PR detection
// stays scoped to controller (those concepts — active PRs, last-progress
// timestamp — are inherently per-repo), but the metrics snapshot used for the
// success_rate/total_active_prs/queue_depth alert metadata defaults to
// controller.Metrics() and can be widened to a fleet-wide view via
// SetMetricsSource (GH-4068).
func NewMetricsAlerter(controller *Controller, engine *alerts.Engine) *MetricsAlerter {
	return &MetricsAlerter{
		controller:    controller,
		engine:        engine,
		interval:      30 * time.Second,
		log:           slog.Default().With("component", "metrics-alerter"),
		tripTracker:   newTripTracker(),
		metricsSource: controller.Metrics(),
		startedAt:     time.Now(),
	}
}

// SetMetricsSource overrides the metrics snapshot used for alert metadata
// (GH-4068). Pass an *AggregateMetrics to report fleet-wide totals instead
// of just this alerter's controller.
func (ma *MetricsAlerter) SetMetricsSource(source SnapshotSource) {
	ma.metricsSource = source
}

// Run starts the metrics alerter loop.
func (ma *MetricsAlerter) Run(ctx context.Context) {
	if ma.engine == nil {
		ma.log.Warn("alerts engine not configured, metrics alerter disabled")
		return
	}

	ticker := time.NewTicker(ma.interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ma.evaluate()
		}
	}
}

// evaluate takes a metrics snapshot and emits an autopilot_metrics event.
func (ma *MetricsAlerter) evaluate() {
	snap := ma.metricsSource.Snapshot()

	// Calculate stuck PRs (in waiting_ci)
	var prStuckCount int
	var prMaxWaitMin float64
	var lastStuckPR *PRState

	activePRs := ma.controller.GetActivePRs()
	// GH-7328: a PR that waits for a required review waits for a person. It is
	// no deadlock, so the stall clock and the alert context leave it out.
	progressPRs := make([]*PRState, 0, len(activePRs))
	for _, pr := range activePRs {
		if pr.Stage != StageMerging || !pr.ReviewWait {
			progressPRs = append(progressPRs, pr)
		}
		if pr.Stage == StageWaitingCI && !pr.CIWaitStartedAt.IsZero() {
			waitMin := time.Since(pr.CIWaitStartedAt).Minutes()
			prStuckCount++
			if waitMin > prMaxWaitMin {
				prMaxWaitMin = waitMin
				lastStuckPR = pr
			}
		}
	}

	// GH-849: Deadlock detection - time since last progress
	lastProgressAt := ma.controller.GetLastProgressAt()
	noProgressMin := time.Since(lastProgressAt).Minutes()
	if len(progressPRs) == 0 {
		// GH-5448: an idle autopilot makes no state transitions, so the stall
		// clock would grow without bound. With nothing in flight it is not a
		// deadlock, and restarting the clock keeps the next PR from inheriting
		// the idle time as its stall.
		ma.controller.ResetProgressClock()
		noProgressMin = 0
	}
	deadlockAlertSent := ma.controller.IsDeadlockAlertSent()

	// Find the last known state for deadlock context
	lastKnownState := ""
	lastKnownPR := 0
	if lastStuckPR != nil {
		lastKnownState = string(lastStuckPR.Stage)
		lastKnownPR = lastStuckPR.PRNumber
	} else if len(progressPRs) > 0 {
		// Pick any active PR for context
		lastKnownState = string(progressPRs[0].Stage)
		lastKnownPR = progressPRs[0].PRNumber
	}

	// GH-5541: tick liveness. LastTickAt is zero until the first tick, so a
	// controller that hasn't started its loop yet never reads as stale.
	var lastTick time.Time
	if m := ma.controller.Metrics(); m != nil {
		lastTick = m.Snapshot().LastTickAt
	}
	var pollInterval time.Duration
	if ma.controller.config != nil {
		pollInterval = ma.controller.config.CIPollInterval
	}
	tickAgeSec, tickLimitSec, tickStale := tickStaleness(lastTick, pollInterval, ma.controller.config.EffectiveStageTimeout(), time.Now())

	// GH-5664: epic-parent pass liveness. The pass runs off the PR loop, so a
	// hung reconciler never moves LastTickAt and tickStaleness cannot see it.
	var lastEpicPass time.Time
	if m := ma.controller.Metrics(); m != nil {
		lastEpicPass = m.Snapshot().LastEpicParentPassAt
	}
	epicAgeSec, epicLimitSec, epicStale := epicPassStaleness(lastEpicPass, ma.startedAt, pollInterval, ma.controller.config.EffectiveStageTimeout(), time.Now())

	event := alerts.Event{
		Type:      alerts.EventTypeAutopilotMetrics,
		TaskID:    "autopilot",
		TaskTitle: "Autopilot Health Check",
		Project:   fmt.Sprintf("%s/%s", ma.controller.owner, ma.controller.repo),
		Metadata: map[string]string{
			"failed_queue_depth":    fmt.Sprintf("%d", snap.FailedQueueDepth),
			"circuit_breaker_trips": fmt.Sprintf("%d", snap.CircuitBreakerTrips),
			"api_error_rate":        fmt.Sprintf("%.2f", snap.APIErrorRate),
			"pr_stuck_count":        fmt.Sprintf("%d", prStuckCount),
			"pr_max_wait_minutes":   fmt.Sprintf("%.1f", prMaxWaitMin),
			"success_rate":          fmt.Sprintf("%.2f", snap.SuccessRate),
			"total_active_prs":      fmt.Sprintf("%d", snap.TotalActivePRs),
			"queue_depth":           fmt.Sprintf("%d", snap.QueueDepth),
			// GH-849: Deadlock detection metadata
			"no_progress_minutes": fmt.Sprintf("%.1f", noProgressMin),
			"deadlock_alert_sent": fmt.Sprintf("%t", deadlockAlertSent),
			"last_known_state":    lastKnownState,
			"last_known_pr":       fmt.Sprintf("%d", lastKnownPR),
			// GH-5541: tick liveness
			"tick_age_seconds":             fmt.Sprintf("%.0f", tickAgeSec),
			"tick_stale_threshold_seconds": fmt.Sprintf("%.0f", tickLimitSec),
			"tick_stale":                   fmt.Sprintf("%t", tickStale),
			// GH-5664: epic-parent pass liveness
			"epic_pass_age_sec":   fmt.Sprintf("%.0f", epicAgeSec),
			"epic_pass_limit_sec": fmt.Sprintf("%.0f", epicLimitSec),
			"epic_pass_stale":     fmt.Sprintf("%t", epicStale),
		},
		Timestamp: time.Now(),
	}

	ma.engine.ProcessEvent(event)

	// GH-849: Mark deadlock alert as sent if we're in deadlock state.
	// This prevents repeated alerts until progress resumes.
	// Default threshold is 1 hour (60 minutes).
	if noProgressMin >= 60 && !deadlockAlertSent && len(progressPRs) > 0 {
		ma.controller.MarkDeadlockAlertSent()
	}
}

// tickStaleFactor is how many poll intervals the PR loop may go without
// progress before the tick-liveness alert fires (GH-5541).
const tickStaleFactor = 3

// epicPassStaleFactor is how many epic-parent intervals the reconciler pass may
// go without completing before the epic-pass-stale alert fires (GH-5664).
const epicPassStaleFactor = 3

// idlePollIntervalFloor is the slowest interval Controller.Run's ticker uses
// (idle backoff), so it is the floor for the staleness threshold — otherwise an
// idle controller polling every 60s would read as stale against a 10s config.
const idlePollIntervalFloor = 60 * time.Second

// tickStaleness reports the age of the last PR-loop tick, the staleness
// threshold, and whether the tick is stale. A zero lastTick (loop not started)
// is never stale.
//
// Decision (GH-5547): the threshold is the larger of 3x the longest interval
// the loop legitimately uses and stageTimeout + one interval. A PR stage may
// legitimately hold the loop for a full stageTimeout before the deadline
// abandons it; with the default 5m stage_timeout against a 180s threshold every
// ordinary stage timeout also raised autopilot_tick_stale. The alert now fires
// only when the loop is stuck beyond what the stage deadline can explain.
func tickStaleness(lastTick time.Time, pollInterval, stageTimeout time.Duration, now time.Time) (ageSec, limitSec float64, stale bool) {
	interval := pollInterval
	if interval < idlePollIntervalFloor {
		interval = idlePollIntervalFloor
	}
	limit := tickStaleFactor * interval
	if withStage := stageTimeout + interval; withStage > limit {
		limit = withStage
	}
	if lastTick.IsZero() {
		return 0, limit.Seconds(), false
	}
	age := now.Sub(lastTick)
	return age.Seconds(), limit.Seconds(), age > limit
}

// epicPassStaleness reports the age of the last epic-parent reconciler pass, the
// staleness limit, and whether the pass is stale (GH-5664).
//
// The limit is epicPassStaleFactor x the epic-parent interval (CIPollInterval,
// the ticker runEpicParentPass is started from) plus the stage timeout: one pass
// may legitimately run for a full stageTimeout before its deadline fires, and
// the ticks that skip behind the inflight guard add nothing.
//
// A controller that has never finished a pass (zero lastPass) is measured from
// started instead, so it is not stale during the first limit window after start
// but is once that window passes with no pass ever completing. A zero started is
// never stale. lastPass is stamped only by a pass that finished inside its
// deadline, so a timed-out pass keeps the age growing.
func epicPassStaleness(lastPass, started time.Time, interval, stageTimeout time.Duration, now time.Time) (ageSec, limitSec float64, stale bool) {
	limit := epicPassStaleFactor*interval + stageTimeout
	ref := lastPass
	if ref.IsZero() {
		ref = started
	}
	if ref.IsZero() {
		return 0, limit.Seconds(), false
	}
	age := now.Sub(ref)
	return age.Seconds(), limit.Seconds(), age > limit
}

// RecordCircuitBreakerTrip records a circuit breaker trip and checks if escalation is needed.
// If 3+ trips occur within 1 hour, emits an escalation alert for PagerDuty.
func (ma *MetricsAlerter) RecordCircuitBreakerTrip(prNumber int, reason string) {
	if ma.engine == nil {
		return
	}

	// Record the trip and get the count within the window
	tripCount := ma.tripTracker.recordTrip()

	ma.log.Info("circuit breaker trip recorded",
		"pr", prNumber,
		"reason", reason,
		"trips_in_window", tripCount,
		"threshold", ma.tripTracker.escalationThreshold,
	)

	// Check if we should escalate to PagerDuty
	if ma.tripTracker.shouldEscalate() {
		ma.emitEscalationAlert(tripCount, prNumber, reason)
		ma.tripTracker.markEscalationSent()
	}
}

// emitEscalationAlert sends a critical escalation event for PagerDuty routing.
func (ma *MetricsAlerter) emitEscalationAlert(tripCount int, lastPR int, lastReason string) {
	ma.log.Warn("escalating to PagerDuty",
		"trips_in_window", tripCount,
		"last_pr", lastPR,
		"last_reason", lastReason,
	)

	event := alerts.Event{
		Type:      alerts.EventTypeEscalation,
		TaskID:    "autopilot-circuit-breaker",
		TaskTitle: "Autopilot Circuit Breaker Escalation",
		Project:   fmt.Sprintf("%s/%s", ma.controller.owner, ma.controller.repo),
		Metadata: map[string]string{
			"trips_in_hour":        fmt.Sprintf("%d", tripCount),
			"escalation_threshold": fmt.Sprintf("%d", ma.tripTracker.escalationThreshold),
			"last_pr":              fmt.Sprintf("%d", lastPR),
			"last_reason":          lastReason,
			"severity":             string(alerts.SeverityCritical),
		},
		Timestamp: time.Now(),
	}

	ma.engine.ProcessEvent(event)
}
