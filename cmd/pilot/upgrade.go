package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/qf-studio/pilot/internal/alerts"
	"github.com/qf-studio/pilot/internal/dashboard"
	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/gateway"
	"github.com/qf-studio/pilot/internal/memory"
	"github.com/qf-studio/pilot/internal/upgrade"
)

// latestInfoSource is the part of *upgrade.VersionChecker that the two
// gateway upgrade sources read.
type latestInfoSource interface {
	GetLatestInfo() *upgrade.VersionInfo
}

// versionCheckerRef gives the gateway upgrade sources the last version check
// before the version checker exists (GH-7070). runPollingMode sets both
// sources before the gateway listens, but creates the checker much later,
// after the adapter checks and the start-up recovery; until Store runs,
// LatestInfo returns nil, which the sources read as "no version check yet".
// Safe between goroutines: the HTTP handlers read while the start code stores.
type versionCheckerRef struct {
	mu      sync.RWMutex
	checker latestInfoSource
}

// Store sets the checker that LatestInfo reads from now on.
func (r *versionCheckerRef) Store(c latestInfoSource) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.checker = c
}

// LatestInfo returns the last version check of the stored checker, or nil
// when no checker is stored yet.
func (r *versionCheckerRef) LatestInfo() *upgrade.VersionInfo {
	r.mu.RLock()
	c := r.checker
	r.mu.RUnlock()
	if c == nil {
		return nil
	}
	return c.GetLatestInfo()
}

// IsHomebrew reports whether the stored checker runs on a Homebrew install
// (GH-7120), where it skips each version check and brew updates the binary.
// False while no checker is stored, or for a checker with no IsHomebrew.
func (r *versionCheckerRef) IsHomebrew() bool {
	r.mu.RLock()
	c := r.checker
	r.mu.RUnlock()
	h, ok := c.(interface{ IsHomebrew() bool })
	return ok && h.IsHomebrew()
}

// upgradeStatusAdapter feeds /api/v1/status the self-upgrade state (GH-7035):
// the in-memory phase of the hot upgrader joined with the last version check.
type upgradeStatusAdapter struct {
	state   *upgrade.HotUpgradeStateHolder
	latest  func() *upgrade.VersionInfo // versionCheckerRef.LatestInfo; nil info before the first check
	current string
}

func (a *upgradeStatusAdapter) UpgradeStatus() gateway.UpgradeStatus {
	snap := a.state.Snapshot()
	st := gateway.UpgradeStatus{
		Phase:          string(snap.Phase),
		CurrentVersion: a.current,
		DrainStartedAt: snap.DrainStartedAt,
		MaxWaitUntil:   snap.MaxWaitUntil,
		BlockedBy:      snap.BlockedBy,
	}
	var info *upgrade.VersionInfo
	if a.latest != nil {
		info = a.latest()
	}
	if info != nil {
		if info.Current != "" {
			st.CurrentVersion = info.Current
		}
		st.LatestVersion = info.Latest
		st.UpdateAvailable = info.UpdateAvail
		st.ReleasesBehind = info.ReleasesBehind
	}
	return st
}

// runningTaskIDsSource is the part of *executor.Dispatcher that
// runs_in_progress reads (GH-7142): the task ids in its workers.
type runningTaskIDsSource interface {
	GetRunningTaskIDs() []string
}

// runsInProgressAdapter feeds /api/v1/status the count of the runs that this
// daemon process has in flight (GH-7148): the larger of
// executor.RunsInFlight (a ticket, one for a ticket with its nested sessions
// and its automatic bootstrap; a chat task, question, research or plan run; a
// web chat turn; a review of a merged pull request) and the task ids in the
// workers of the dispatcher (a ticket between its pick-up by a worker and the
// call of Execute is in this number only). A run of a different process (a
// `pilot task` or bootstrap command of the command line) and the short
// classifier and judge calls are not in the number.
//
// Decision: the status source shares nothing with the drain checker of the
// self-upgrade (GH-7137 used it): that checker calls ReconcileDeadOwners of
// the monitor, so a GET would change state. Since GH-7148 it reads no store
// either: a chat turn writes no row, and a row of a dead process or of a
// different process on the same store is no run that a restart cuts. A nil
// dispatcher gives 0 for its part.
type runsInProgressAdapter struct {
	inFlight   func() int           // nil: executor.RunsInFlight
	dispatcher runningTaskIDsSource // nil: the dispatcher part is 0
}

// newRunsInProgressAdapter builds the status source from the dispatcher of a
// mode; it may be nil (a typed nil pointer is not stored, so the part reads 0
// and is never called).
func newRunsInProgressAdapter(dispatcher *executor.Dispatcher) *runsInProgressAdapter {
	a := &runsInProgressAdapter{inFlight: executor.RunsInFlight}
	if dispatcher != nil {
		a.dispatcher = dispatcher
	}
	return a
}

func (a *runsInProgressAdapter) RunsInProgress() int {
	workers := 0
	if a.dispatcher != nil {
		workers = len(a.dispatcher.GetRunningTaskIDs())
	}
	inFlight := a.inFlight
	if inFlight == nil {
		inFlight = executor.RunsInFlight
	}
	return max(inFlight(), workers)
}

// admissionStatusReader is the part of *executor.Dispatcher that the
// self-upgrade reads for the owners of an admission pause (GH-7105).
type admissionStatusReader interface {
	AdmissionStatus() executor.AdmissionStatus
}

// admissionOwnersRef gives the self-upgrade the owners of the admission pause
// before the dispatcher exists (GH-7105): runPollingMode builds the upgrade
// requester before the gateway listens, and the dispatcher much later. Until
// Store runs, Owners returns nil: no dispatcher means no pause of the
// operator (the admission routes answer 503 without one). Safe between
// goroutines: the HTTP handlers read while the start code stores.
type admissionOwnersRef struct {
	mu     sync.RWMutex
	source admissionStatusReader
}

// Store sets the source that Owners reads from now on. Call it only with a
// non-nil dispatcher.
func (r *admissionOwnersRef) Store(s admissionStatusReader) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.source = s
}

// Owners returns the owners of the admission pause, or nil when no source is
// stored yet.
func (r *admissionOwnersRef) Owners() []string {
	r.mu.RLock()
	s := r.source
	r.mu.RUnlock()
	if s == nil {
		return nil
	}
	return s.AdmissionStatus().Owners
}

// upgradeHeldByOperatorPause reports whether a pause of admission by the
// operator holds the self-upgrade (GH-7105). The pause lives only in the
// memory of the dispatcher, so an upgrade would end it with the restart: the
// new process starts with no pause owner and admits tickets with no resume
// call. Only the operator owner holds the upgrade; the self-upgrade owner,
// the usage limit, the billing pause and the breaker do not.
func upgradeHeldByOperatorPause(owners []string) bool {
	for _, o := range owners {
		if o == executor.AdmissionPauseOwnerOperator {
			return true
		}
	}
	return false
}

// selfUpgradeDecision is what the upgrader goroutine does with one request
// from upgradeRequestCh.
type selfUpgradeDecision int

const (
	selfUpgradeProceed selfUpgradeDecision = iota
	selfUpgradeNoUpdate
	selfUpgradeHeldByOperator
)

// decideSelfUpgrade is the check of the upgrader goroutine before it pauses
// admission and builds the hot upgrader (GH-7105). owners returns the owners
// of the admission pause; nil (no dispatcher) means "not held". The version
// checker sends a new request at each check while an update exists
// (upgrade.VersionChecker.evaluate), but only with upgrade.auto_hot_upgrade
// on; so runUpgradeRequest keeps a held request as pending (GH-7111) and the
// ticker of upgradeRequestLoop runs it: the upgrade starts by itself within
// one check interval (5 minutes) after the resume.
func decideSelfUpgrade(info *upgrade.VersionInfo, owners func() []string) selfUpgradeDecision {
	if info == nil || !info.UpdateAvail || info.LatestRelease == nil {
		return selfUpgradeNoUpdate
	}
	if owners != nil && upgradeHeldByOperatorPause(owners()) {
		return selfUpgradeHeldByOperator
	}
	return selfUpgradeProceed
}

// upgradeBeforeInstall is the BeforeInstall hook of the self-upgrade (GH-7111,
// GH-7114). decideSelfUpgrade reads the operator pause once, before the
// upgrade pauses admission for its own owner; the wait for the runs can last
// hours, and an operator pause set in that time must still hold the install
// and the restart, which would end that pause with no resume call. owners nil
// (no dispatcher) never holds.
func upgradeBeforeInstall(owners func() []string) func() error {
	return func() error {
		if owners != nil && upgradeHeldByOperatorPause(owners()) {
			return upgrade.ErrUpgradeHeld
		}
		return nil
	}
}

// selfUpgradeHeldText is the Warn line of a self-upgrade that an operator
// pause holds (GH-7105).
const selfUpgradeHeldText = "self-upgrade waits: an operator pause of admission is in force"

// upgradeRequestState is what one pass of the upgrader goroutine keeps for the
// next pass (GH-7111). Only the goroutine of upgradeRequestLoop touches it.
type upgradeRequestState struct {
	// pending: a request was held by the operator pause and waits for the
	// resume. The ticker of upgradeRequestLoop runs it after the resume, so a
	// held request starts with upgrade.auto_hot_upgrade off too.
	pending bool
}

// upgradeRequestDeps are the steps of one pass of the upgrader goroutine
// (GH-7111). runPollingMode wires the real ones; a test wires fakes.
type upgradeRequestDeps struct {
	// decide reads the last version check and decides with decideSelfUpgrade.
	decide func() (*upgrade.VersionInfo, selfUpgradeDecision)
	// notify sends msg to the dashboard (nil skips it) and logs line (""
	// skips it): upgradeNotify with the program.
	notify func(msg tea.Msg, line string)
	// upgrade builds the hot upgrader and calls PerformHotUpgrade. Its error
	// is upgrade.ErrUpgradeHeld when the operator pause holds the install.
	upgrade func(info *upgrade.VersionInfo) error
	// resume ends the admission pause of the upgrade owner.
	resume func()
	// reportFailure is the drain alert gate and the failure alert of a failed
	// attempt (GH-4468, GH-4609).
	reportFailure func(info *upgrade.VersionInfo, err error)
	// observeSuccess resets the drain alert gate after an attempt with no
	// error (GH-4609).
	observeSuccess func()
	// release clears the claim of the control route (GH-7120):
	// upgradeRequester.Release. nil skips it.
	release func()
	// logger writes the held lines; nil means slog.Default().
	logger *slog.Logger
}

// upgraderInitError is the error of the upgrade step when the hot upgrader
// cannot be built. Such a failure gets the notices but no failure report, as
// before GH-7111.
type upgraderInitError struct{ err error }

func (e *upgraderInitError) Error() string { return e.err.Error() }
func (e *upgraderInitError) Unwrap() error { return e.err }

// notifyLog is upgradeNotifyLog through the notify step.
func (d *upgradeRequestDeps) notifyLog(line string) {
	d.notify(dashboard.AddLog(line)(), line)
}

// held records a request that the operator pause holds (GH-7105, GH-7111):
// the Warn line and the notice line only for the first held pass, a Debug line
// for each later one, so a long pause does not write two lines each check.
// The dashboard panel goes back to "available": the key u set it to "in
// progress" before it sent the request.
func (d *upgradeRequestDeps) held(st *upgradeRequestState, info *upgrade.VersionInfo) {
	logger := d.logger
	if logger == nil {
		logger = slog.Default()
	}
	attrs := []any{
		slog.String("component", "self-upgrade"),
		slog.String("current_version", version),
		slog.String("target_version", info.Latest),
	}
	if st.pending {
		logger.Debug(selfUpgradeHeldText, attrs...)
	} else {
		logger.Warn(selfUpgradeHeldText, attrs...)
		d.notifyLog(fmt.Sprintf("%s (%s waits)", selfUpgradeHeldText, info.Latest))
	}
	st.pending = true
	d.notify(dashboard.NotifyUpdateAvailable(info.Current, info.Latest, info.ReleaseNotes)(), "")
}

// runUpgradeRequest is one pass of the upgrader goroutine (GH-7111): one
// request from upgradeRequestCh, or the ticker pass of a pending request.
func runUpgradeRequest(st *upgradeRequestState, d upgradeRequestDeps) {
	// GH-7120: the pass ends the claim of an accepted control call on each
	// way out, so a new way out cannot miss it. A request of the version
	// checker, the ticker or the dashboard has no claim: the clear is a no-op.
	if d.release != nil {
		defer d.release()
	}
	info, decision := d.decide()
	switch decision {
	case selfUpgradeNoUpdate:
		st.pending = false
		d.notify(dashboard.NotifyUpgradeComplete(false, "No update available")(), "self-upgrade: no update available")
		return
	case selfUpgradeHeldByOperator:
		// GH-7105: the operator pause lives only in memory; the restart of
		// the upgrade would end it with no resume call. No pause of the
		// upgrade owner, no upgrader: keep the request as pending.
		d.held(st, info)
		return
	}

	err := d.upgrade(info)
	switch {
	case err == nil:
		// On Unix, process is replaced via exec and this line is never
		// reached, so the resume below is moot — a brand new process starts
		// unpaused. On Windows, hot restart is not supported: the OLD process
		// keeps running (the new binary is only installed on disk), so
		// admission must resume here or the daemon would stay paused
		// indefinitely until a manual restart. GH-4683.
		st.pending = false
		d.resume()
		d.observeSuccess()
		d.notify(dashboard.NotifyUpgradeComplete(true, "")(), "")
		d.notifyLog("✓ upgrade installed — restart pilot to apply")
	case errors.Is(err, upgrade.ErrUpgradeHeld):
		// GH-7111: an operator paused while the upgrade waited for the
		// runs; BeforeInstall stopped the install. A hold on purpose, not a
		// failure: no failure report, no drain alert gate.
		d.resume()
		d.held(st, info)
	default:
		st.pending = false
		d.resume()
		d.notify(dashboard.NotifyUpgradeComplete(false, err.Error())(), "")
		d.notifyLog(fmt.Sprintf("✗ upgrade failed: %v", err))
		var initErr *upgraderInitError
		if !errors.As(err, &initErr) {
			d.reportFailure(info, err)
		}
	}
}

// upgradeRequestLoop is the upgrader goroutine (GH-369, GH-5651, GH-7111). It
// runs one pass for each request from requests, and at each tick one pass for
// a pending request once the operator pause has ended. The tick pass does not
// depend on upgrade.auto_hot_upgrade: with it off nothing else sends a new
// request after the resume.
func upgradeRequestLoop(ctx context.Context, requests <-chan struct{}, tick <-chan time.Time, owners func() []string, st *upgradeRequestState, d upgradeRequestDeps) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-requests:
			runUpgradeRequest(st, d)
		case <-tick:
			if st.pending && (owners == nil || !upgradeHeldByOperatorPause(owners())) {
				runUpgradeRequest(st, d)
			}
		}
	}
}

// enqueueAutoUpgrade is the auto-enqueue of the update callback of the version
// checker (GH-3790): with auto set, queue the request the key u sends, never
// blocking on a full channel (an upgrade is already queued or running).
func enqueueAutoUpgrade(auto bool, requests chan<- struct{}) {
	if !auto {
		return
	}
	select {
	case requests <- struct{}{}:
	default:
	}
}

// staleReleaseNotice is the notice line of the stale release callback.
const staleReleaseNotice = "! %d releases behind (running %s, latest %s) — check ~/.pilot/logs/daemon.log"

// handleStaleRelease is the stale release callback of the version checker
// (GH-3790). While the operator pause holds the self-upgrade (GH-7111) the
// daemon is behind on purpose: one Debug line, no notice and no alert.
// alert is nil when no alerts engine is wired.
func handleStaleRelease(info *upgrade.VersionInfo, owners func() []string, logLine func(string), alert func(alerts.Event)) {
	if owners != nil && upgradeHeldByOperatorPause(owners()) {
		slog.Debug("self-upgrade: stale release while an operator pause holds the upgrade",
			slog.String("component", "self-upgrade"),
			slog.String("current_version", info.Current),
			slog.String("latest_version", info.Latest),
			slog.Int("releases_behind", info.ReleasesBehind),
		)
		return
	}
	logLine(fmt.Sprintf(staleReleaseNotice, info.ReleasesBehind, info.Current, info.Latest))
	if alert == nil {
		return
	}
	alert(alerts.Event{
		Type:      alerts.EventTypeConfigError,
		TaskID:    "self-upgrade",
		TaskTitle: "Self-upgrade staleness check",
		Error: fmt.Sprintf("daemon is %d releases behind (running %s, latest %s)",
			info.ReleasesBehind, info.Current, info.Latest),
		Metadata: map[string]string{
			"check":           "self_upgrade_stale",
			"current_version": info.Current,
			"latest_version":  info.Latest,
			"releases_behind": fmt.Sprintf("%d", info.ReleasesBehind),
		},
		Timestamp: time.Now(),
	})
}

// upgradeRequester starts the self-upgrade for the control route upgrade
// (GH-7059). It applies the same checks as the consumer of requests, so the
// caller learns at once what the daemon does with the request.
type upgradeRequester struct {
	state       *upgrade.HotUpgradeStateHolder // the holder the status source reads
	latest      func() *upgrade.VersionInfo    // versionCheckerRef.LatestInfo; nil info before the first check
	pauseOwners func() []string                // admissionOwnersRef.Owners (GH-7105); nil = never held
	homebrew    func() bool                    // versionCheckerRef.IsHomebrew (GH-7120); nil = false
	current     string
	requests    chan<- struct{} // upgradeRequestCh of the upgrader goroutine

	// claimed is set from an accepted call until the end of the pass of the
	// upgrader goroutine that took its request (GH-7120). Between the take
	// from the channel and the first phase that is not idle, the channel is
	// empty and the phase idle: with no claim a second call is accepted, and
	// after a failed first attempt its request starts a second one.
	claimed atomic.Bool
}

// Release clears the claim of an accepted call (GH-7120). runUpgradeRequest
// calls it at the end of each pass; with no claim it does nothing.
func (r *upgradeRequester) Release() {
	r.claimed.Store(false)
}

func (r *upgradeRequester) RequestUpgrade() gateway.UpgradeRequest {
	req := gateway.UpgradeRequest{CurrentVersion: r.current}
	// GH-7120: the version checker skips each check on a Homebrew install
	// and brew updates the binary: the body of a daemon with no upgrade
	// source.
	if r.homebrew != nil && r.homebrew() {
		req.Result = gateway.UpgradeRequestNotSupported
		return req
	}
	var info *upgrade.VersionInfo
	if r.latest != nil {
		info = r.latest()
	}
	if info != nil {
		if info.Current != "" {
			req.CurrentVersion = info.Current
		}
		req.LatestVersion = info.Latest
	}
	// GH-7120: no result of a version check (before the first check, or
	// after failed checks only) is not "no update": the daemon cannot tell.
	if info == nil {
		req.Result = gateway.UpgradeRequestNoVersionCheck
		return req
	}
	// The same conditions as the consumer of upgradeRequestCh, which drops
	// such a request with only a notice.
	if !info.UpdateAvail || info.LatestRelease == nil {
		req.Result = gateway.UpgradeRequestNoUpdate
		return req
	}
	// GH-7114: busy comes before the operator check. An attempt in progress
	// does not wait for pilot_admission_resume: it drains, and BeforeInstall
	// decides at the end of the drain whether it installs. operator_pause
	// would promise a start after the resume that this attempt does not need.
	// GH-7120: an accepted call is busy until the end of its pass, also in
	// the window where the channel is empty and the phase still idle.
	if r.claimed.Load() || r.state.Snapshot().Phase != upgrade.HotUpgradePhaseIdle {
		req.Result = gateway.UpgradeRequestBusy
		return req
	}
	// GH-7105: the consumer holds the request while the operator pause is in
	// force; say so, and queue nothing.
	if r.pauseOwners != nil && upgradeHeldByOperatorPause(r.pauseOwners()) {
		req.Result = gateway.UpgradeRequestOperatorPause
		return req
	}
	// Decision (GH-7120): take the claim before the send and give it back
	// when the send fails, so the claim stands only for a sent request. A
	// claim set after the send could come after the whole pass of that
	// request and its Release, and would then answer busy for good.
	if !r.claimed.CompareAndSwap(false, true) {
		req.Result = gateway.UpgradeRequestBusy
		return req
	}
	// Decision: never block on the channel. A full channel means a request
	// already waits for the upgrader; an HTTP handler must not wait for it.
	select {
	case r.requests <- struct{}{}:
		req.Result = gateway.UpgradeRequestAccepted
	default:
		r.claimed.Store(false)
		req.Result = gateway.UpgradeRequestBusy
	}
	return req
}

// reportUpgradeFailure makes a self-upgrade failure loud (GH-4468): before
// this, the auto-upgrade path only logged progress at INFO and a failure
// left no ERROR line and no alert — an operator found out from the TUI hours
// after the fact. Logs at ERROR with the full error, then raises a
// service_unhealthy alert (severity WARNING — a failed self-upgrade is not
// itself availability-affecting) through the alerts engine if one is wired,
// mirroring the existing self-upgrade-staleness alert (GH-3790).
func reportUpgradeFailure(alertsEngine *alerts.Engine, currentVersion, targetVersion string, err error) {
	slog.Error("self-upgrade failed",
		slog.String("current_version", currentVersion),
		slog.String("target_version", targetVersion),
		slog.Any("error", err),
	)

	if alertsEngine == nil {
		return
	}

	alertsEngine.ProcessEvent(alerts.Event{
		Type:      alerts.EventTypeConfigError,
		TaskID:    "self-upgrade",
		TaskTitle: "Self-upgrade failed",
		Error:     err.Error(),
		Metadata: map[string]string{
			"check":           "self_upgrade_failed",
			"current_version": currentVersion,
			"target_version":  targetVersion,
		},
		Timestamp: time.Now(),
	})
}

// reportUpgradeMaxWait raises the one alert for a passive wait that outlasted
// upgrade.max_wait (GH-6187): a long task blocks the drain. The wait keeps
// going afterwards — a task is never killed for an upgrade.
func reportUpgradeMaxWait(alertsEngine *alerts.Engine, currentVersion, targetVersion string, waited time.Duration, blockedBy []string) {
	msg := fmt.Sprintf("self-upgrade waited %.0f h; a long task blocks the drain", waited.Hours())
	slog.Warn(msg,
		slog.String("current_version", currentVersion),
		slog.String("target_version", targetVersion),
		slog.Any("drainBlockedBy", blockedBy),
	)

	if alertsEngine == nil {
		return
	}

	alertsEngine.ProcessEvent(alerts.Event{
		Type:      alerts.EventTypeConfigError,
		TaskID:    "self-upgrade",
		TaskTitle: "Self-upgrade waiting on a long task",
		Error:     fmt.Sprintf("%s (blocked by %v)", msg, blockedBy),
		Metadata: map[string]string{
			"check":           "self_upgrade_max_wait",
			"current_version": currentVersion,
			"target_version":  targetVersion,
		},
		Timestamp: time.Now(),
	})
}

// runningOnlyTaskChecker adapts *executor.Monitor to upgrade.TaskChecker,
// counting only tasks that are actually RUNNING right now — never queued
// ones. GH-4683: passing the Monitor directly made PerformHotUpgrade's drain
// wait for queued work too (Monitor.GetRunningTaskIDs/WaitForTasks
// deliberately include StatusQueued for their other caller, the
// orphan-running sweep's exclusion set — see monitor.go). Nothing stopped
// the dispatcher from admitting new queued work during the drain, so on a
// busy box the queue never emptied and the drain timed out twice during the
// v2.252.0 rollout incident. This adapter is paired with a
// Dispatcher.PauseAdmission()/ResumeAdmission() call around the drain (see
// runPollingMode's hot-upgrade goroutine) so only currently-running work is
// ever waited on.
type runningOnlyTaskChecker struct {
	monitor *executor.Monitor
}

func (c *runningOnlyTaskChecker) GetRunningTaskIDs() []string {
	return c.monitor.GetActiveRunningTaskIDs()
}

func (c *runningOnlyTaskChecker) WaitForTasks(ctx context.Context, timeout time.Duration) error {
	return c.monitor.WaitForRunningTasks(ctx, timeout)
}

// liveWorkerTaskChecker adapts an executor.LiveWorkerChecker (in production
// *executor.Dispatcher) to upgrade.TaskChecker for headless daemons, which
// have no dashboard Monitor (GH-5651). It counts only tasks a live worker is
// processing right now, matching runningOnlyTaskChecker's running-only
// semantics; pair it with Dispatcher.PauseAdmissionFor so nothing new starts
// during the drain.
type liveWorkerTaskChecker struct {
	workers executor.LiveWorkerChecker
}

func (c *liveWorkerTaskChecker) GetRunningTaskIDs() []string {
	return c.workers.GetRunningTaskIDs()
}

// WaitForTasks polls every 2 seconds until no live worker holds a task. On
// deadline it returns an error wrapping executor.ErrDrainTimeout so
// drainTimeoutAlertGate (GH-4609) classifies it the same as the Monitor path.
func (c *liveWorkerTaskChecker) WaitForTasks(ctx context.Context, timeout time.Duration) error {
	deadline := time.After(timeout)
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		ids := c.workers.GetRunningTaskIDs()
		if len(ids) == 0 {
			return nil
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline:
			return fmt.Errorf("%w: %d running task(s) still in flight: %v", executor.ErrDrainTimeout, len(ids), ids)
		case <-ticker.C:
		}
	}
}

// bootstrapUpgradeMargin is added to executor.NavigatorBootstrapTimeLimit()
// before the self-upgrade stops counting a running bootstrap row as live: the
// session time limit starts after the row is written, and after the session
// returns the bootstrap still copies the files back into the project, writes
// its end event and removes its agent workspace (a process sweep and a remove
// command, each with its own time limit) before the terminal write of the row
// (GH-7176). With the 10-minute limit, a row of a dead bootstrap process holds
// an upgrade for 14 minutes at most (GH-7121).
const bootstrapUpgradeMargin = 4 * time.Minute

// bootstrapUpgradePollInterval is how often bootstrapAwareTaskChecker re-reads
// the running rows while it waits for a bootstrap session.
const bootstrapUpgradePollInterval = 5 * time.Second

// bootstrapAwareTaskChecker wraps the drain adapter of the self-upgrade so it
// also waits for a Navigator bootstrap session in progress (GH-7121). The
// inner checker sees only runs this daemon holds in memory; the row of
// `pilot navigator bootstrap` belongs to a different process, so without this
// wrapper a release restarted the daemon in the middle of a bootstrap session.
type bootstrapAwareTaskChecker struct {
	inner upgrade.TaskChecker
	// rows returns the running executions rows (memory.Store.GetActiveExecutions).
	rows func() ([]*memory.Execution, error)
	now  func() time.Time
	// pollInterval is bootstrapUpgradePollInterval; a field so a test can set it.
	pollInterval time.Duration
}

func newBootstrapAwareTaskChecker(inner upgrade.TaskChecker, store *memory.Store) *bootstrapAwareTaskChecker {
	return &bootstrapAwareTaskChecker{
		inner:        inner,
		rows:         store.GetActiveExecutions,
		now:          time.Now,
		pollInterval: bootstrapUpgradePollInterval,
	}
}

// liveBootstrapIDs returns the task ids of the running bootstrap rows younger
// than the session time limit plus bootstrapUpgradeMargin. The age counts from
// StartReference; GetActiveExecutions does not read started_at, so that is
// created_at, which a bootstrap row writes at its start. A rows error counts
// as no live bootstrap row (one Warn line), so a store error cannot hang the
// upgrade.
func (c *bootstrapAwareTaskChecker) liveBootstrapIDs() []string {
	rows, err := c.rows()
	if err != nil {
		slog.Warn("self-upgrade: cannot read running rows for a bootstrap session; not waiting for one",
			slog.String("component", "self-upgrade"), slog.Any("error", err))
		return nil
	}
	limit := executor.NavigatorBootstrapTimeLimit() + bootstrapUpgradeMargin
	now := c.now()
	var ids []string
	for _, row := range rows {
		if row == nil || row.Status != string(executor.ExecStatusRunning) || !executor.IsBootstrapTaskID(row.TaskID) {
			continue
		}
		if age := now.Sub(row.StartReference()); age < 0 || age >= limit {
			continue
		}
		ids = append(ids, row.TaskID)
	}
	return ids
}

// GetRunningTaskIDs returns the ids of the inner checker plus the task id of
// each live bootstrap row, each id once.
func (c *bootstrapAwareTaskChecker) GetRunningTaskIDs() []string {
	ids := c.inner.GetRunningTaskIDs()
	seen := make(map[string]bool, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range append(ids, c.liveBootstrapIDs()...) {
		if seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// WaitForTasks waits for the inner checker first, then polls until no live
// bootstrap row is left. timeout bounds both waits together. On the deadline
// it returns an error wrapping executor.ErrDrainTimeout, so
// drainTimeoutAlertGate (GH-4609) classifies it as the inner checkers do.
func (c *bootstrapAwareTaskChecker) WaitForTasks(ctx context.Context, timeout time.Duration) error {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()

	if err := c.inner.WaitForTasks(ctx, timeout); err != nil {
		return err
	}

	ticker := time.NewTicker(c.pollInterval)
	defer ticker.Stop()
	for {
		ids := c.liveBootstrapIDs()
		if len(ids) == 0 {
			return nil
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("%w: bootstrap session(s) still in progress: %v", executor.ErrDrainTimeout, ids)
		case <-ticker.C:
		}
	}
}

// cloneMergeUpgradePollInterval is how often cloneMergeAwareTaskChecker
// re-reads the count of the merges while it waits for one.
const cloneMergeUpgradePollInterval = time.Second

// cloneMergeTaskID is the id that stands for the merges in a project clone in
// the list of what blocks the self-upgrade.
const cloneMergeTaskID = "clone-merge"

// cloneMergeAwareTaskChecker wraps the drain adapter of the self-upgrade so it
// also waits for a merge in a project clone (GH-7222). A merge can outlive its
// chat turn and is no task of the inner checker; a restart in the middle of
// one leaves half-written files, and each later update of the clone fails. The
// time limit of the merge bounds the wait: one that hangs ends after 30 minutes
// and its wait delay. The upgrade can be held longer than that: a merge that
// outlasts the first drain window is read only once per poll of the passive
// wait, so up to one upgrade.DefaultCheckInterval (5 minutes) more passes after
// the merge has ended.
type cloneMergeAwareTaskChecker struct {
	inner upgrade.TaskChecker
	// merges returns the count of the merges that run now (executor.CloneMergesInFlight).
	merges func() int
	// pollInterval is cloneMergeUpgradePollInterval; a field so a test can set it.
	pollInterval time.Duration
}

func newCloneMergeAwareTaskChecker(inner upgrade.TaskChecker) *cloneMergeAwareTaskChecker {
	return &cloneMergeAwareTaskChecker{
		inner:        inner,
		merges:       executor.CloneMergesInFlight,
		pollInterval: cloneMergeUpgradePollInterval,
	}
}

// GetRunningTaskIDs returns the ids of the inner checker, plus
// cloneMergeTaskID while a merge runs.
func (c *cloneMergeAwareTaskChecker) GetRunningTaskIDs() []string {
	ids := c.inner.GetRunningTaskIDs()
	if c.merges() > 0 {
		ids = append(ids, cloneMergeTaskID)
	}
	return ids
}

// WaitForTasks waits for the inner checker first, then polls until no merge
// runs. timeout bounds both waits together. On the deadline it returns an
// error wrapping executor.ErrDrainTimeout, so drainTimeoutAlertGate (GH-4609)
// classifies it as the inner checkers do.
func (c *cloneMergeAwareTaskChecker) WaitForTasks(ctx context.Context, timeout time.Duration) error {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()

	if err := c.inner.WaitForTasks(ctx, timeout); err != nil {
		return err
	}

	ticker := time.NewTicker(c.pollInterval)
	defer ticker.Stop()
	for {
		merges := c.merges()
		if merges == 0 {
			return nil
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("%w: %d merge(s) in a project clone still in progress", executor.ErrDrainTimeout, merges)
		case <-ticker.C:
		}
	}
}

// upgradeNotify delivers a self-upgrade event to the TUI (only when a
// dashboard program exists) and always logs line through slog, so headless
// daemons keep a trail (GH-5651). An empty line skips the log; a nil msg
// skips the TUI send.
func upgradeNotify(program *tea.Program, msg tea.Msg, line string) {
	if program != nil && msg != nil {
		program.Send(msg)
	}
	if line != "" {
		slog.Info(line, slog.String("component", "self-upgrade"))
	}
}

// upgradeNotifyLog is upgradeNotify for a plain dashboard log line.
func upgradeNotifyLog(program *tea.Program, line string) {
	upgradeNotify(program, dashboard.AddLog(line)(), line)
}

// drainTimeoutAlertGate gates self-upgrade alerting so a drain-timeout
// failure (executor.ErrDrainTimeout) only pages an operator starting on the
// second consecutive occurrence (GH-4609): a single drain timeout can be a
// legitimately long-running task crossing the wait window, which usually
// clears on the next automatic retry a few minutes later — alerting on that
// first occurrence would just be noise. Two in a row means the drain is
// genuinely stuck, the pattern behind the GH-72 incident this closes: a
// zombie active-registry entry looped "drain timeout" every 5 minutes for
// ~55 minutes with no alert ever firing. Any other upgrade failure (bad
// download, unwritable binary dir, restart failure, ...) is not naturally
// transient the same way, so it keeps alerting immediately and resets the
// streak — unchanged from GH-4468.
type drainTimeoutAlertGate struct {
	mu     sync.Mutex
	streak int
}

// observe records the outcome of one self-upgrade attempt (nil err on
// success) and reports whether reportUpgradeFailure should fire for it.
func (g *drainTimeoutAlertGate) observe(err error) bool {
	g.mu.Lock()
	defer g.mu.Unlock()

	if err == nil || !errors.Is(err, executor.ErrDrainTimeout) {
		g.streak = 0
		return err != nil
	}

	g.streak++
	return g.streak >= 2
}

// confirmPromptTimeout bounds how long the upgrade confirmation prompt waits
// for input before giving up, so an unattended/non-interactive invocation
// can't hang forever.
const confirmPromptTimeout = 60 * time.Second

// errPromptTimeout and errPromptCancelled distinguish why the confirmation
// prompt did not receive a "yes" so the caller can report a precise message.
var (
	errPromptTimeout   = errors.New("timeout")
	errPromptCancelled = errors.New("cancelled")
)

// confirmUpgrade prompts the user to confirm the upgrade. It fails fast if
// stdin is not a TTY (e.g. `pilot upgrade </dev/null`, or piped/scripted
// invocations), rather than blocking on a read nobody will ever answer.
func confirmUpgrade(ctx context.Context) (bool, error) {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return false, fmt.Errorf("non-interactive stdin — use --yes")
	}
	return readConfirmation(ctx, os.Stdin, confirmPromptTimeout)
}

// readConfirmation races a "y/N" line read against ctx cancellation (e.g.
// SIGTERM) and timeout, so an attended TTY session that never answers, or a
// process whose signal handler cancels ctx, terminates promptly instead of
// hanging forever on a blocking bufio read.
func readConfirmation(ctx context.Context, in io.Reader, timeout time.Duration) (bool, error) {
	fmt.Print("Proceed with upgrade? [y/N]: ")

	lineCh := make(chan string, 1)
	errCh := make(chan error, 1)
	go func() {
		reader := bufio.NewReader(in)
		line, err := reader.ReadString('\n')
		if err != nil {
			errCh <- err
			return
		}
		lineCh <- line
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case line := <-lineCh:
		input := strings.TrimSpace(line)
		return input == "y" || input == "Y", nil
	case err := <-errCh:
		return false, fmt.Errorf("input error: %w", err)
	case <-ctx.Done():
		return false, errPromptCancelled
	case <-timer.C:
		return false, errPromptTimeout
	}
}

func newUpgradeCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "upgrade",
		Short: "Upgrade Pilot to the latest version",
		Long: `Check for and install Pilot updates.

The upgrade process:
1. Checks GitHub for the latest release
2. Waits for any running tasks to complete
3. Downloads the new version
4. Creates a backup of the current version
5. Installs the update

Your next command will use the new version automatically.
On failure, the previous version is automatically restored.

Examples:
  pilot upgrade                    # Check and upgrade
  pilot upgrade --check            # Only check for updates
  pilot upgrade --force            # Skip task completion wait
  pilot upgrade rollback           # Restore previous version`,
	}

	cmd.AddCommand(
		newUpgradeCheckCmd(),
		newUpgradeRunCmd(),
		newUpgradeRollbackCmd(),
		newUpgradeCleanupCmd(),
	)

	// Default subcommand is "run"
	cmd.RunE = func(cmd *cobra.Command, args []string) error {
		return runUpgradeRun(cmd, args, false, false)
	}

	return cmd
}

func newUpgradeCheckCmd() *cobra.Command {
	var jsonOutput bool

	cmd := &cobra.Command{
		Use:   "check",
		Short: "Check for available updates",
		RunE: func(cmd *cobra.Command, args []string) error {
			upgrader, err := upgrade.NewUpgrader(version)
			if err != nil {
				return fmt.Errorf("failed to initialize upgrader: %w", err)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()

			info, err := upgrader.CheckVersion(ctx)
			if err != nil {
				return fmt.Errorf("failed to check version: %w", err)
			}

			if jsonOutput {
				fmt.Printf(`{"current":"%s","latest":"%s","update_available":%t}`,
					info.Current, info.Latest, info.UpdateAvail)
				fmt.Println()
				return nil
			}

			fmt.Println("Version Check")
			fmt.Println("───────────────────────────────────────")
			fmt.Printf("   Current:  %s\n", info.Current)
			fmt.Printf("   Latest:   %s\n", info.Latest)
			fmt.Println()

			if info.UpdateAvail {
				fmt.Println("↑ A new version is available!")
				fmt.Println()
				if info.ReleaseNotes != "" {
					fmt.Println("Release Notes:")
					fmt.Println("───────────────────────────────────────")
					// Truncate long release notes
					notes := info.ReleaseNotes
					if len(notes) > 500 {
						notes = notes[:497] + "..."
					}
					fmt.Println(notes)
					fmt.Println("───────────────────────────────────────")
					fmt.Println()
				}
				fmt.Println("Run 'pilot upgrade' to install the update.")
			} else {
				fmt.Println("✓ You're running the latest version!")
			}

			return nil
		},
	}

	cmd.Flags().BoolVar(&jsonOutput, "json", false, "Output as JSON")

	return cmd
}

func newUpgradeRunCmd() *cobra.Command {
	var (
		force bool
		yes   bool
	)

	cmd := &cobra.Command{
		Use:   "run",
		Short: "Download and install the latest version",
		RunE: func(cmd *cobra.Command, args []string) error {
			return runUpgradeRun(cmd, args, force, yes)
		},
	}

	cmd.Flags().BoolVarP(&force, "force", "f", false, "Skip waiting for running tasks")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Skip confirmation prompt")

	return cmd
}

func runUpgradeRun(cmd *cobra.Command, args []string, force, skipConfirm bool) error {
	// Create graceful upgrader (no task checker for CLI mode)
	gracefulUpgrader, err := upgrade.NewGracefulUpgrader(version, &upgrade.NoOpTaskChecker{})
	if err != nil {
		return fmt.Errorf("failed to initialize upgrader: %w", err)
	}

	upgrader := gracefulUpgrader.GetUpgrader()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Handle Ctrl+C / SIGTERM. Cancelling ctx here only helps if every
	// blocking operation downstream (confirmUpgrade, CheckVersion,
	// PerformUpgrade) actually selects on ctx.Done() — a bare signal
	// handler without a context-aware read just swallows the signal.
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		<-sigCh
		cancel()
	}()

	// Check for updates
	fmt.Println("Checking for updates...")

	info, err := upgrader.CheckVersion(ctx)
	if err != nil {
		return fmt.Errorf("failed to check version: %w", err)
	}

	if !info.UpdateAvail {
		fmt.Println()
		fmt.Printf("✓ Already running the latest version (%s)\n", info.Current)
		return nil
	}

	fmt.Println()
	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	fmt.Println("Pilot Upgrade")
	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	fmt.Printf("   Current:  %s\n", info.Current)
	fmt.Printf("   New:      %s\n", info.Latest)
	fmt.Println()

	if info.ReleaseNotes != "" {
		fmt.Println("Release Notes:")
		fmt.Println("───────────────────────────────────────")
		notes := info.ReleaseNotes
		if len(notes) > 300 {
			notes = notes[:297] + "..."
		}
		fmt.Println(notes)
		fmt.Println("───────────────────────────────────────")
		fmt.Println()
	}

	// Confirm unless -y flag
	if !skipConfirm {
		confirmed, err := confirmUpgrade(ctx)
		if err != nil {
			switch {
			case errors.Is(err, errPromptTimeout):
				fmt.Println("\n!  Upgrade cancelled (timeout).")
				return fmt.Errorf("upgrade cancelled: %w", err)
			case errors.Is(err, errPromptCancelled):
				fmt.Println("\n!  Upgrade cancelled.")
				return fmt.Errorf("upgrade cancelled: %w", err)
			default:
				fmt.Printf("\nUpgrade cancelled (%v).\n", err)
				return fmt.Errorf("upgrade cancelled: %w", err)
			}
		}
		if !confirmed {
			fmt.Println("Upgrade cancelled.")
			return nil
		}
		fmt.Println()
	}

	// Perform upgrade with progress
	opts := &upgrade.UpgradeOptions{
		WaitForTasks: !force,
		TaskTimeout:  5 * time.Minute,
		Force:        force,
		OnProgress: func(pct int, msg string) {
			bar := progressBar(pct, 30)
			fmt.Printf("\r   %s %3d%% %s", bar, pct, msg)
			if pct >= 100 {
				fmt.Println()
			}
		},
	}

	if err := gracefulUpgrader.PerformUpgrade(ctx, info.LatestRelease, opts); err != nil {
		fmt.Println()
		fmt.Printf("✗ Upgrade failed: %v\n", err)

		if upgrader.HasBackup() {
			fmt.Println()
			fmt.Println("A backup of the previous version exists.")
			fmt.Println("   Run 'pilot upgrade rollback' to restore it.")
		}

		return err
	}

	fmt.Println()
	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	fmt.Printf("✓ Upgrade complete! (%s → %s)\n", info.Current, info.Latest)
	fmt.Println("━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━━")
	fmt.Println()
	fmt.Println("Run any pilot command to use the new version.")

	return nil
}

func newUpgradeRollbackCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "rollback",
		Short: "Restore the previous version",
		Long:  `Restore the previous Pilot version from backup created during upgrade.`,
		RunE: func(cmd *cobra.Command, args []string) error {
			upgrader, err := upgrade.NewUpgrader(version)
			if err != nil {
				return fmt.Errorf("failed to initialize upgrader: %w", err)
			}

			if !upgrader.HasBackup() {
				fmt.Println("✗ No backup found.")
				fmt.Println()
				fmt.Println("   A backup is created automatically during upgrade")
				fmt.Println("   and removed after successful verification.")
				return nil
			}

			fmt.Println("⟲ Rolling back to previous version...")

			if err := upgrader.Rollback(); err != nil {
				return fmt.Errorf("rollback failed: %w", err)
			}

			fmt.Println("✓ Rollback complete!")
			fmt.Println()
			fmt.Println("   Restart Pilot to use the previous version:")
			fmt.Println("   pilot start")

			return nil
		},
	}
}

func newUpgradeCleanupCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "cleanup",
		Short:  "Clean up upgrade state and backup",
		Hidden: true, // Internal command
		RunE: func(cmd *cobra.Command, args []string) error {
			gracefulUpgrader, err := upgrade.NewGracefulUpgrader(version, &upgrade.NoOpTaskChecker{})
			if err != nil {
				return err
			}

			if err := gracefulUpgrader.CleanupState(); err != nil {
				return fmt.Errorf("cleanup failed: %w", err)
			}

			fmt.Println("✓ Cleanup complete")
			return nil
		},
	}
}

// progressBar generates an ASCII progress bar
func progressBar(pct, width int) string {
	filled := pct * width / 100
	empty := width - filled

	bar := "["
	for i := 0; i < filled; i++ {
		bar += "█"
	}
	for i := 0; i < empty; i++ {
		bar += "░"
	}
	bar += "]"

	return bar
}
