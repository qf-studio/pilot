package executor

import (
	"context"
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
