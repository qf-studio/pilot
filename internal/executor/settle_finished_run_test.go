package executor

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/memory"
)

// settleAlerts is a fakeAlertProcessor for callers that report at the same time.
type settleAlerts struct {
	mu     sync.Mutex
	events []AlertEvent
}

func (a *settleAlerts) ProcessEvent(event AlertEvent) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, event)
}

// forTask returns the alerts of one task without their time.
func (a *settleAlerts) forTask(taskID string) []AlertEvent {
	a.mu.Lock()
	defer a.mu.Unlock()
	var out []AlertEvent
	for _, ev := range a.events {
		if ev.TaskID == taskID {
			ev.Timestamp = time.Time{}
			out = append(out, ev)
		}
	}
	return out
}

// settleRow is one finished run: the status and the error text of its row.
type settleRow struct {
	status Status
	errStr string
}

// settleFinalStops are the four stops that the outcome of the runs alone
// decides (stopAfterFinalOutcome). rows are the runs, oldest first.
var settleFinalStops = []struct {
	name       string
	rows       []settleRow
	wantStatus Status
	wantReason string // prefix of the error text of the held row
	wantLabel  bool   // pilot-blocked is set
}{
	{
		name:       "refusal",
		rows:       []settleRow{{ExecStatusFailed, "refusal: policy: not allowed"}},
		wantStatus: ExecStatusDeclined, wantReason: "refusal: policy: not allowed",
	},
	{
		name:       "deterministic failure",
		rows:       []settleRow{{ExecStatusFailed, "blocked: guard rejected the diff"}},
		wantStatus: ExecStatusStalled, wantReason: deterministicFailureReasonPrefix, wantLabel: true,
	},
	{
		name:       "decline",
		rows:       []settleRow{{ExecStatusDeclined, declinedErrorPrefix + declineReasonForTest}},
		wantStatus: ExecStatusStalled, wantReason: declinedStalledReasonPrefix + declineReasonForTest, wantLabel: true,
	},
	{
		name:       "no-progress cap",
		rows:       []settleRow{{ExecStatusDeclined, ""}, {ExecStatusNoOp, noCommitErr}},
		wantStatus: ExecStatusStalled, wantReason: noProgressRepickReasonPrefix, wantLabel: true,
	},
}

// seedSettleRows writes rows as generations 0, 1, ... and returns the ID of the last.
func seedSettleRows(t *testing.T, store *memory.Store, task *Task, rows []settleRow) string {
	t.Helper()
	var execID string
	for gen, row := range rows {
		execID = seedNoProgressRow(t, store, task, gen, row.status, row.errStr)
	}
	return execID
}

// newSettleDispatcher returns a dispatcher whose alerts go to the second value.
func newSettleDispatcher(store *memory.Store) (*Dispatcher, *settleAlerts) {
	runner := NewRunner()
	alerts := &settleAlerts{}
	runner.SetAlertProcessor(alerts)
	return NewDispatcher(store, runner, nil), alerts
}

// stubOpenIssue makes every issue read as open, with no gh call.
func stubOpenIssue(t *testing.T) {
	t.Helper()
	stubFetchIssueState(t, func(_ context.Context, _ *Runner, _ *Task, _ string) (IssueState, error) {
		return IssueState{Closed: false}, nil
	})
}

// settleReport is all that a stop writes: the claimed row, its events, the
// calls of the gh CLI and the alerts.
type settleReport struct {
	Generation    int
	Status, Error string
	Events        []string
	GhCalls       string
	Alerts        []AlertEvent
}

func readSettleReport(t *testing.T, store *memory.Store, task *Task, logFile string, alerts *settleAlerts) settleReport {
	t.Helper()
	gen, exec := latestClaimStatus(t, store, task)
	r := settleReport{Generation: gen, Status: exec.Status, Error: exec.Error, Alerts: alerts.forTask(task.ID)}
	events, err := store.ListExecutionEvents(exec.ID)
	if err != nil {
		t.Fatalf("ListExecutionEvents: %v", err)
	}
	for _, ev := range events {
		r.Events = append(r.Events, string(ev.Stage)+": "+ev.Detail)
	}
	data, err := os.ReadFile(logFile)
	if err != nil && !os.IsNotExist(err) {
		t.Fatalf("read gh CLI log: %v", err)
	}
	r.GhCalls = string(data)
	return r
}

// countGhComments counts the comments posted to one issue.
func countGhComments(ghCalls, issue string) int {
	return strings.Count("\n"+ghCalls, "\nissue comment "+issue+" ")
}

// mustDropPickup asks for a run of task and fails the test when it gets one.
func mustDropPickup(t *testing.T, d *Dispatcher, task *Task) {
	t.Helper()
	if execID, err := d.beginWithGenerationRetry(task, ExecStatusQueued); err != nil || execID != "" {
		t.Fatalf("the pickup must be dropped, got execID=%q err=%v", execID, err)
	}
}

// TestSettleFinishedRun_ReportsWhatThePickupReports (GH-7272): for each of the
// four stops the end of the run writes the same status, event, comment, labels
// and alert as the pickup, and a later pickup starts no run and adds nothing.
func TestSettleFinishedRun_ReportsWhatThePickupReports(t *testing.T) {
	stubOpenIssue(t)
	for _, tt := range settleFinalStops {
		t.Run(tt.name, func(t *testing.T) {
			// run stops one fresh task with stop and returns what it wrote.
			projectPath := t.TempDir()
			run := func(stop func(d *Dispatcher, task *Task, execID string)) (settleReport, func() settleReport) {
				store, cleanup := setupTestStore(t)
				t.Cleanup(cleanup)
				logFile := setupFakeGhCLI(t)
				task := &Task{ID: "GH-7272", Title: "a ticket", ProjectPath: projectPath, SourceAdapter: "github"}
				execID := seedSettleRows(t, store, task, tt.rows)
				d, alerts := newSettleDispatcher(store)
				stop(d, task, execID)
				read := func() settleReport { return readSettleReport(t, store, task, logFile, alerts) }
				return read(), func() settleReport {
					d.SettleFinishedRun(task, execID)
					mustDropPickup(t, d, task)
					mustDropPickup(t, d, task)
					return read()
				}
			}

			atPickup, _ := run(func(d *Dispatcher, task *Task, _ string) { mustDropPickup(t, d, task) })
			atEnd, again := run(func(d *Dispatcher, task *Task, execID string) { d.SettleFinishedRun(task, execID) })

			if atEnd.Status != string(tt.wantStatus) || !strings.HasPrefix(atEnd.Error, tt.wantReason) {
				t.Errorf("row = %q %q, want %q %q", atEnd.Status, atEnd.Error, tt.wantStatus, tt.wantReason)
			}
			if n := countGhComments(atEnd.GhCalls, "7272"); n != 1 {
				t.Errorf("want 1 comment, got %d:\n%s", n, atEnd.GhCalls)
			}
			if got := strings.Contains(atEnd.GhCalls, "--add-label pilot-blocked"); got != tt.wantLabel {
				t.Errorf("pilot-blocked set = %v, want %v:\n%s", got, tt.wantLabel, atEnd.GhCalls)
			}
			if len(atEnd.Alerts) != 1 {
				t.Errorf("want 1 alert, got %+v", atEnd.Alerts)
			}
			if !reflect.DeepEqual(atEnd, atPickup) {
				t.Errorf("the end of the run and the pickup differ:\nend:    %+v\npickup: %+v", atEnd, atPickup)
			}
			if later := again(); !reflect.DeepEqual(later, atEnd) {
				t.Errorf("a later pickup changed the report:\nbefore: %+v\nafter:  %+v", atEnd, later)
			}
		})
	}
}

// TestSettleFinishedRun_NoProgressNeedsTheCap: one no-progress run with no
// reason is not a stop; the second one is.
func TestSettleFinishedRun_NoProgressNeedsTheCap(t *testing.T) {
	stubOpenIssue(t)
	store, cleanup := setupTestStore(t)
	defer cleanup()
	logFile := setupFakeGhCLI(t)
	task := &Task{ID: "GH-7272", ProjectPath: t.TempDir(), SourceAdapter: "github"}
	d, alerts := newSettleDispatcher(store)

	first := seedNoProgressRow(t, store, task, 0, ExecStatusDeclined, "")
	before := readSettleReport(t, store, task, logFile, alerts)
	d.SettleFinishedRun(task, first)
	if after := readSettleReport(t, store, task, logFile, alerts); !reflect.DeepEqual(after, before) {
		t.Fatalf("one no-progress run must write nothing, got %+v", after)
	}

	second, err := d.beginWithGenerationRetry(task, ExecStatusQueued)
	if err != nil || second == "" {
		t.Fatalf("the second run must be granted, got execID=%q err=%v", second, err)
	}
	if err := store.UpdateExecutionStatus(second, string(ExecStatusNoOp), noCommitErr); err != nil {
		t.Fatalf("UpdateExecutionStatus: %v", err)
	}
	d.SettleFinishedRun(task, second)
	after := readSettleReport(t, store, task, logFile, alerts)
	if after.Status != string(ExecStatusStalled) || !strings.HasPrefix(after.Error, noProgressRepickReasonPrefix) {
		t.Errorf("row = %q %q, want a no-progress stall", after.Status, after.Error)
	}
	if n := countGhComments(after.GhCalls, "7272"); n != 1 {
		t.Errorf("want 1 comment, got %d:\n%s", n, after.GhCalls)
	}
}

// TestSettleFinishedRun_WritesNothing: the ends of a run that are not a final
// stop, or that another check owns, leave the row, the issue and the alerts as
// they are.
func TestSettleFinishedRun_WritesNothing(t *testing.T) {
	stubOpenIssue(t)
	const prURL = "https://github.com/o/r/pull/77"
	declined := settleRow{ExecStatusDeclined, declinedErrorPrefix + declineReasonForTest}
	complete := func(t *testing.T, store *memory.Store, execID string) {
		t.Helper()
		if err := store.MarkExecutionCompleted(execID, prURL, "abc123", 0); err != nil {
			t.Fatalf("MarkExecutionCompleted: %v", err)
		}
	}
	tests := []struct {
		name string
		// seed writes the rows and returns the execution that ends.
		seed func(t *testing.T, store *memory.Store, task *Task) string
		stop bool // the context of the dispatcher has ended
	}{
		{name: "completed row", seed: func(t *testing.T, store *memory.Store, task *Task) string {
			execID := seedSettleRows(t, store, task, []settleRow{{ExecStatusFailed, ""}})
			complete(t, store, execID)
			return execID
		}},
		{name: "failed row that is not deterministic", seed: func(t *testing.T, store *memory.Store, task *Task) string {
			return seedSettleRows(t, store, task, []settleRow{{ExecStatusFailed, "tests failed in package x"}})
		}},
		{name: "infra row", seed: func(t *testing.T, store *memory.Store, task *Task) string {
			return seedSettleRows(t, store, task, []settleRow{{ExecStatusInfra, "CI outage"}})
		}},
		{name: "operator cancel after a no-progress run", seed: func(t *testing.T, store *memory.Store, task *Task) string {
			return seedSettleRows(t, store, task, []settleRow{{ExecStatusDeclined, ""}, {"cancelled", "cancelled by operator"}})
		}},
		{name: "newer claim of the task", seed: func(t *testing.T, store *memory.Store, task *Task) string {
			// The newer run is declined too, so only the comparison with the
			// ended execution keeps it from being stopped here.
			execID := seedSettleRows(t, store, task, []settleRow{declined})
			seedNoProgressRow(t, store, task, 1, declined.status, declined.errStr)
			return execID
		}},
		{name: "older row completed during the run", seed: func(t *testing.T, store *memory.Store, task *Task) string {
			older := seedNoProgressRow(t, store, task, 0, ExecStatusFailed, "")
			execID := seedNoProgressRow(t, store, task, 1, declined.status, declined.errStr)
			complete(t, store, older)
			return execID
		}},
		{name: "dispatcher context ended", stop: true, seed: func(t *testing.T, store *memory.Store, task *Task) string {
			return seedSettleRows(t, store, task, []settleRow{declined})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()
			logFile := setupFakeGhCLI(t)
			task := &Task{ID: "GH-7272", ProjectPath: t.TempDir(), SourceAdapter: "github"}
			execID := tt.seed(t, store, task)
			d, alerts := newSettleDispatcher(store)
			if tt.stop {
				d.Stop()
			}

			before := readSettleReport(t, store, task, logFile, alerts)
			d.SettleFinishedRun(task, execID)
			if after := readSettleReport(t, store, task, logFile, alerts); !reflect.DeepEqual(after, before) {
				t.Errorf("want nothing written:\nbefore: %+v\nafter:  %+v", before, after)
			}

			if tt.stop {
				// The next daemon reports the stop at the pickup.
				next, nextAlerts := newSettleDispatcher(store)
				mustDropPickup(t, next, task)
				r := readSettleReport(t, store, task, logFile, nextAlerts)
				if r.Status != string(ExecStatusStalled) || countGhComments(r.GhCalls, "7272") != 1 || len(r.Alerts) != 1 {
					t.Errorf("the pickup of a new dispatcher must report the stop once, got %+v", r)
				}
			}
		})
	}
}

// TestSettleFinishedRun_WithPickupAtTheSameTime: the end of the run and the
// pickup stop the same task at the same time. One of them reports, and the
// pickup never gets a run, whatever the order of their reads and writes.
func TestSettleFinishedRun_WithPickupAtTheSameTime(t *testing.T) {
	const rounds = 40
	stubOpenIssue(t)
	for i, tt := range settleFinalStops {
		t.Run(tt.name, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()
			logFile := setupFakeGhCLI(t)
			projectPath := t.TempDir()
			d, alerts := newSettleDispatcher(store)

			for round := 0; round < rounds; round++ {
				issue := strconv.Itoa(1000*(i+1) + round)
				task := &Task{ID: "GH-" + issue, ProjectPath: projectPath, SourceAdapter: "github"}
				execID := seedSettleRows(t, store, task, tt.rows)

				var wg sync.WaitGroup
				start := make(chan struct{})
				var pickedID string
				var pickErr error
				wg.Add(2)
				go func() {
					defer wg.Done()
					<-start
					d.SettleFinishedRun(task, execID)
				}()
				go func() {
					defer wg.Done()
					<-start
					pickedID, pickErr = d.beginWithGenerationRetry(task, ExecStatusQueued)
				}()
				close(start)
				wg.Wait()

				if pickErr != nil || pickedID != "" {
					t.Fatalf("round %d: the pickup must be dropped, got execID=%q err=%v", round, pickedID, pickErr)
				}
				r := readSettleReport(t, store, task, logFile, alerts)
				if r.Generation != len(tt.rows)-1 {
					t.Fatalf("round %d: a new generation %d was claimed", round, r.Generation)
				}
				if r.Status != string(tt.wantStatus) || !strings.HasPrefix(r.Error, tt.wantReason) {
					t.Fatalf("round %d: row = %q %q, want %q %q", round, r.Status, r.Error, tt.wantStatus, tt.wantReason)
				}
				if n := countGhComments(r.GhCalls, issue); n != 1 || len(r.Events) != 1 || len(r.Alerts) != 1 {
					t.Fatalf("round %d: want one comment, one event and one alert, got %d, %d and %d", round, n, len(r.Events), len(r.Alerts))
				}
			}
		})
	}
}

// TestSettleFinishedRun_LabelCycleRearms: a person restarts the ticket after
// the early report (stalled row demoted to failed, backoff cleared, as
// tryRearmStalled in cmd/pilot does) and the next pickup starts a run.
func TestSettleFinishedRun_LabelCycleRearms(t *testing.T) {
	stubOpenIssue(t)
	store, cleanup := setupTestStore(t)
	defer cleanup()
	setupFakeGhCLI(t)
	task := &Task{ID: "GH-7272", ProjectPath: t.TempDir(), SourceAdapter: "github"}
	execID := seedNoProgressRow(t, store, task, 0, ExecStatusDeclined, declinedErrorPrefix+declineReasonForTest)
	d, _ := newSettleDispatcher(store)

	d.SettleFinishedRun(task, execID)
	if _, exec := latestClaimStatus(t, store, task); exec.Status != string(ExecStatusStalled) {
		t.Fatalf("row status = %q, want stalled", exec.Status)
	}
	key := repickBackoffKey(task.ProjectPath, task.ID)
	if drops, _, found, err := d.RepickBackoffState(key); err != nil || found || drops != 0 {
		t.Errorf("the early report must not grow the backoff, got drops=%d found=%v err=%v", drops, found, err)
	}

	if err := store.ReclassifyStalledForRearm(task.ID, task.ProjectPath, "GH-5212: re-armed by label cycle"); err != nil {
		t.Fatalf("ReclassifyStalledForRearm: %v", err)
	}
	if err := d.ClearRepickBackoffState(key); err != nil {
		t.Fatalf("ClearRepickBackoffState: %v", err)
	}
	next, err := d.beginWithGenerationRetry(task, ExecStatusQueued)
	if err != nil || next == "" {
		t.Fatalf("the restarted ticket must be picked, got execID=%q err=%v", next, err)
	}
	if gen, _ := latestClaimStatus(t, store, task); gen != 1 {
		t.Errorf("the restart should claim generation 1, got %d", gen)
	}
}

// rejectedTitleErrForTest is the error text of a run whose title the guard refused.
const rejectedTitleErrForTest = titleRejectedErrorPrefix + ": title \"a ticket\" is not a conventional commit"

// stubIssueLabels makes the issue read as open with the labels of *labels.
func stubIssueLabels(t *testing.T, labels *[]string) {
	t.Helper()
	stubFetchIssueState(t, func(_ context.Context, _ *Runner, _ *Task, _ string) (IssueState, error) {
		return IssueState{Labels: *labels}, nil
	})
}

// wantStopReport checks one stop: a stalled row, one event and one alert, and
// one comment with pilot-blocked, or no gh call when the ticket has its report.
func wantStopReport(t *testing.T, r settleReport, issue string, onIssue bool) {
	t.Helper()
	if r.Status != string(ExecStatusStalled) || len(r.Events) != 1 || len(r.Alerts) != 1 {
		t.Errorf("want a stalled row with one event and one alert, got %+v", r)
	}
	if !onIssue {
		if r.GhCalls != "" {
			t.Errorf("want no comment and no label change, got:\n%s", r.GhCalls)
		}
		return
	}
	if n := countGhComments(r.GhCalls, issue); n != 1 || !strings.Contains(r.GhCalls, "--add-label pilot-blocked") {
		t.Errorf("want one comment and pilot-blocked, got %d comments:\n%s", n, r.GhCalls)
	}
}

// TestSettleFinishedRun_ParkedIssue (GH-7279): the end of a run writes nothing
// on a ticket that has the report of its rejected title, and only then.
func TestSettleFinishedRun_ParkedIssue(t *testing.T) {
	rejected := settleRow{ExecStatusFailed, rejectedTitleErrForTest}
	parked := []string{labelPilotTitleRejected, labelPilotFailed}
	tests := []struct {
		name    string
		row     settleRow
		labels  []string
		readErr error
		onIssue bool // the stop writes its comment and labels
	}{
		{name: "rejected title with both labels", row: rejected, labels: parked},
		{name: "rejected title with no such label", row: rejected, labels: []string{"pilot"}, onIssue: true},
		{name: "rejected title with pilot-title-rejected alone", row: rejected, labels: []string{labelPilotTitleRejected}, onIssue: true},
		{name: "rejected title with pilot-failed alone", row: rejected, labels: []string{labelPilotFailed}, onIssue: true},
		{name: "rejected title, issue not readable", row: rejected, labels: parked, readErr: fmt.Errorf("fake read error"), onIssue: true},
		{name: "other deterministic failure with both labels", row: settleRow{ExecStatusFailed, "blocked: guard rejected the diff"}, labels: parked, onIssue: true},
		{name: "decline with pilot-needs-clarification", row: settleRow{ExecStatusDeclined, declinedErrorPrefix + declineReasonForTest}, labels: []string{"pilot-needs-clarification"}, onIssue: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			reads := 0
			stubFetchIssueState(t, func(_ context.Context, _ *Runner, _ *Task, _ string) (IssueState, error) {
				reads++
				return IssueState{Labels: tt.labels}, tt.readErr
			})
			store, cleanup := setupTestStore(t)
			defer cleanup()
			logFile := setupFakeGhCLI(t)
			task := &Task{ID: "GH-7279", Title: "a ticket", ProjectPath: t.TempDir(), SourceAdapter: "github"}
			execID := seedSettleRows(t, store, task, []settleRow{tt.row})
			d, alerts := newSettleDispatcher(store)

			d.SettleFinishedRun(task, execID)
			atEnd := readSettleReport(t, store, task, logFile, alerts)
			wantStopReport(t, atEnd, "7279", tt.onIssue)
			if reads != 1 {
				t.Errorf("the issue was read %d times, want 1", reads)
			}

			mustDropPickup(t, d, task)
			if later := readSettleReport(t, store, task, logFile, alerts); !reflect.DeepEqual(later, atEnd) {
				t.Errorf("a later pickup changed the report:\nbefore: %+v\nafter:  %+v", atEnd, later)
			}
		})
	}
}

// TestSettleFinishedRun_PickupReportsRejectedTitle (GH-7279): the pickup writes
// its comment and labels for a rejected title, whatever labels the ticket has.
func TestSettleFinishedRun_PickupReportsRejectedTitle(t *testing.T) {
	labels := []string{labelPilotTitleRejected, labelPilotFailed}
	stubIssueLabels(t, &labels)
	store, cleanup := setupTestStore(t)
	defer cleanup()
	logFile := setupFakeGhCLI(t)
	task := &Task{ID: "GH-7279", Title: "a ticket", ProjectPath: t.TempDir(), SourceAdapter: "github"}
	seedSettleRows(t, store, task, []settleRow{{ExecStatusFailed, rejectedTitleErrForTest}})
	d, alerts := newSettleDispatcher(store)

	mustDropPickup(t, d, task)
	wantStopReport(t, readSettleReport(t, store, task, logFile, alerts), "7279", true)
}

// TestSettleFinishedRun_TitleRejectedTwiceRearms (GH-7279): the second rejection
// of a title has one comment, the one with the repair, and its steps start a run.
func TestSettleFinishedRun_TitleRejectedTwiceRearms(t *testing.T) {
	var labels []string
	stubIssueLabels(t, &labels)
	store, cleanup := setupTestStore(t)
	defer cleanup()
	logFile := setupFakeGhCLI(t)
	task := &Task{ID: "GH-7279", Title: "a ticket", ProjectPath: t.TempDir(), SourceAdapter: "github"}
	d, alerts := newSettleDispatcher(store)
	d.runner.titleRejections = newTitleRejectionTracker()

	// reject ends one run as executeWithOptions does.
	reject := func(execID string) {
		t.Helper()
		result := &ExecutionResult{TaskID: task.ID, Error: rejectedTitleErrForTest}
		d.runner.recordTitleRejection(context.Background(), task, result)
		if result.TitleRejected {
			labels = []string{labelPilotTitleRejected, labelPilotFailed}
		}
		if err := store.UpdateExecutionStatus(execID, string(ExecStatusFailed), result.Error); err != nil {
			t.Fatalf("UpdateExecutionStatus: %v", err)
		}
		d.SettleFinishedRun(task, execID)
	}
	// restart does what tryRearmStalled in cmd/pilot does and picks the ticket up.
	restart := func() string {
		t.Helper()
		if escalated, _ := ClaimedRowIsEscalatedStall(store, task.ID, task.ProjectPath); !escalated {
			t.Fatal("the restart check must find the stopped row")
		}
		stalled, found, err := store.LatestStalledExecution(task.ID, task.ProjectPath)
		if err != nil || !found {
			t.Fatalf("LatestStalledExecution: found=%v err=%v", found, err)
		}
		// tryRearmStalled names the times of the restart; two restarts never
		// have the same text, which would count as an identical failure.
		reason := "GH-5212: re-armed by label cycle after the stop of " + stalled.ID
		if err := store.ReclassifyStalledForRearm(task.ID, task.ProjectPath, reason); err != nil {
			t.Fatalf("ReclassifyStalledForRearm: %v", err)
		}
		if err := d.ClearRepickBackoffState(repickBackoffKey(task.ProjectPath, task.ID)); err != nil {
			t.Fatalf("ClearRepickBackoffState: %v", err)
		}
		execID, err := d.beginWithGenerationRetry(task, ExecStatusQueued)
		if err != nil || execID == "" {
			t.Fatalf("the restarted ticket must be picked, got execID=%q err=%v", execID, err)
		}
		return execID
	}

	first, err := d.beginWithGenerationRetry(task, ExecStatusQueued)
	if err != nil || first == "" {
		t.Fatalf("the first run must be granted, got execID=%q err=%v", first, err)
	}
	reject(first)
	wantStopReport(t, readSettleReport(t, store, task, logFile, alerts), "7279", true)

	// The title stays as it is, so the next run is rejected for it again.
	second := restart()
	if err := os.Remove(logFile); err != nil {
		t.Fatalf("remove gh CLI log: %v", err)
	}
	reject(second)
	r := readSettleReport(t, store, task, logFile, alerts)
	if r.Status != string(ExecStatusStalled) {
		t.Errorf("row = %q %q, want stalled", r.Status, r.Error)
	}
	if n := countGhComments(r.GhCalls, "7279"); n != 1 || !strings.Contains(r.GhCalls, "isn't a conventional commit") {
		t.Errorf("want only the comment with the repair, got %d comments:\n%s", n, r.GhCalls)
	}
	if strings.Contains(r.GhCalls, "pilot-blocked") {
		t.Errorf("the ticket must not get pilot-blocked:\n%s", r.GhCalls)
	}

	task.Title = "fix(api): a ticket"
	labels = []string{"pilot", "pilot-retry-ready"}
	restart()
	if gen, _ := latestClaimStatus(t, store, task); gen != 2 {
		t.Errorf("the second restart should claim generation 2, got %d", gen)
	}
}

// TestSettleFinishedRun_OtherTrackerStaysFailed (GH-7279): a failed run of
// another tracker stays failed, so the daily receipts have it.
func TestSettleFinishedRun_OtherTrackerStaysFailed(t *testing.T) {
	stubOpenIssue(t)
	for _, tt := range []struct{ adapter, taskID string }{{"jira", "PROJ-7279"}, {"linear", "LIN-7279"}} {
		t.Run(tt.adapter, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()
			logFile := setupFakeGhCLI(t)
			task := &Task{ID: tt.taskID, ProjectPath: t.TempDir(), SourceAdapter: tt.adapter}
			execID := seedSettleRows(t, store, task, []settleRow{{ExecStatusFailed, "blocked: guard rejected the diff"}})
			d, alerts := newSettleDispatcher(store)

			before := readSettleReport(t, store, task, logFile, alerts)
			d.SettleFinishedRun(task, execID)
			after := readSettleReport(t, store, task, logFile, alerts)
			if after.Status != string(ExecStatusFailed) || !reflect.DeepEqual(after, before) {
				t.Errorf("want the row failed and nothing written:\nbefore: %+v\nafter:  %+v", before, after)
			}
			now := time.Now()
			receipts, err := store.GetExecutionsForReceipts(memory.BriefQuery{Start: now.Add(-time.Hour), End: now.Add(time.Hour)})
			if err != nil {
				t.Fatalf("GetExecutionsForReceipts: %v", err)
			}
			if len(receipts) != 1 || receipts[0].ID != execID {
				t.Errorf("the receipts must have the run, got %+v", receipts)
			}
		})
	}
}

// TestSettleFinishedRun_ErrorWithToken (GH-7279): a token in the error of a run
// is in no text of the stop, and the stop is reported once. A row can hold the
// raw text from before the store redacted every write; the redacted reason of
// its stop must still be known as a repeat.
func TestSettleFinishedRun_ErrorWithToken(t *testing.T) {
	const rounds = 20
	stubOpenIssue(t)
	token := "ghp" + "_" + strings.Repeat("fake", 9)
	errStr := "blocked: push to https://" + token + "@host refused"

	wantOneCleanReport := func(t *testing.T, r settleReport, issue string) {
		t.Helper()
		if strings.Contains(fmt.Sprintf("%+v", r), token) {
			t.Fatalf("the stop holds the token: %+v", r)
		}
		if want := deterministicFailureReasonPrefix + strings.Replace(errStr, token, "<redacted>", 1); r.Status != string(ExecStatusStalled) || r.Error != want {
			t.Fatalf("row = %q %q, want stalled %q", r.Status, r.Error, want)
		}
		if n := countGhComments(r.GhCalls, issue); n != 1 || len(r.Events) != 1 || len(r.Alerts) != 1 {
			t.Fatalf("want one comment, one event and one alert, got %d, %d and %d", n, len(r.Events), len(r.Alerts))
		}
	}

	for _, tt := range []struct {
		name  string
		write func(store *memory.Store, execID string) error
	}{
		{"written by the lifecycle", func(store *memory.Store, execID string) error {
			_, err := store.UpdateExecutionStatusIfNotTerminal(execID, string(ExecStatusFailed), errStr)
			return err
		}},
		{"raw row", func(store *memory.Store, execID string) error {
			_, err := store.DB().Exec(`UPDATE executions SET status = 'failed', error = ? WHERE id = ?`, errStr, execID)
			return err
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()
			logFile := setupFakeGhCLI(t)
			projectPath := t.TempDir()
			d, alerts := newSettleDispatcher(store)
			for round := 0; round < rounds; round++ {
				issue := strconv.Itoa(1000 + round)
				task := &Task{ID: "GH-" + issue, ProjectPath: projectPath, SourceAdapter: "github"}
				execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning, 0)
				if err != nil {
					t.Fatalf("Begin: %v", err)
				}
				if err := tt.write(store, execID); err != nil {
					t.Fatalf("write the failed row: %v", err)
				}

				var wg sync.WaitGroup
				var pickedID string
				var pickErr error
				wg.Add(2)
				go func() {
					defer wg.Done()
					d.SettleFinishedRun(task, execID)
				}()
				go func() {
					defer wg.Done()
					pickedID, pickErr = d.beginWithGenerationRetry(task, ExecStatusQueued)
				}()
				wg.Wait()
				if pickErr != nil || pickedID != "" {
					t.Fatalf("round %d: the pickup must be dropped, got execID=%q err=%v", round, pickedID, pickErr)
				}
				wantOneCleanReport(t, readSettleReport(t, store, task, logFile, alerts), issue)
			}
		})
	}

	t.Run("second stop with the raw text", func(t *testing.T) {
		store, cleanup := setupTestStore(t)
		defer cleanup()
		logFile := setupFakeGhCLI(t)
		task := &Task{ID: "GH-7279", ProjectPath: t.TempDir(), SourceAdapter: "github"}
		seedSettleRows(t, store, task, []settleRow{{ExecStatusFailed, errStr}})
		d, alerts := newSettleDispatcher(store)

		// Two callers that both read the row before the first one stopped it.
		d.escalateDeterministicFailure(task, 1, errStr, true)
		d.escalateDeterministicFailure(task, 1, errStr, false)
		wantOneCleanReport(t, readSettleReport(t, store, task, logFile, alerts), "7279")
	})
}
