package main

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/memory"
	"github.com/qf-studio/pilot/internal/upgrade"
)

// fakeInnerUpgradeChecker is a test double for the inner upgrade.TaskChecker
// of bootstrapAwareTaskChecker.
type fakeInnerUpgradeChecker struct {
	ids     []string
	waitErr error
}

func (f *fakeInnerUpgradeChecker) GetRunningTaskIDs() []string {
	return append([]string(nil), f.ids...)
}

func (f *fakeInnerUpgradeChecker) WaitForTasks(context.Context, time.Duration) error {
	return f.waitErr
}

// fakeActiveRows returns rows for the first liveCalls calls (all calls when
// liveCalls is negative) and no rows after, and counts the calls.
type fakeActiveRows struct {
	mu        sync.Mutex
	rows      []*memory.Execution
	err       error
	liveCalls int
	calls     int
}

func (f *fakeActiveRows) get() ([]*memory.Execution, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	if f.liveCalls >= 0 && f.calls > f.liveCalls {
		return nil, nil
	}
	return f.rows, nil
}

func (f *fakeActiveRows) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// TestBootstrapAwareTaskChecker is the GH-7121 regression: the self-upgrade
// also waits for a Navigator bootstrap session of another process, and only
// while its row is inside the session time limit plus the margin.
func TestBootstrapAwareTaskChecker(t *testing.T) {
	now := time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)
	row := func(taskID, status string, age time.Duration) *memory.Execution {
		return &memory.Execution{ID: "exec-" + taskID, TaskID: taskID, Status: status, CreatedAt: now.Add(-age)}
	}
	newChecker := func(inner *fakeInnerUpgradeChecker, rows *fakeActiveRows) *bootstrapAwareTaskChecker {
		return &bootstrapAwareTaskChecker{inner: inner, rows: rows.get, now: func() time.Time { return now }, pollInterval: 5 * time.Millisecond}
	}

	t.Run("ids", func(t *testing.T) {
		tests := []struct {
			name  string
			inner []string
			rows  []*memory.Execution
			want  []string
		}{
			{name: "inner ids only", inner: []string{"GH-1", "GH-2"}, want: []string{"GH-1", "GH-2"}},
			{name: "one live bootstrap row is added", inner: []string{"GH-1"}, rows: []*memory.Execution{row("bootstrap-2026-12-15", "running", time.Minute)}, want: []string{"GH-1", "bootstrap-2026-12-15"}},
			{name: "a bootstrap row of 13 minutes is added", inner: []string{"GH-1"}, rows: []*memory.Execution{row("bootstrap-2026-12-15", "running", 13*time.Minute)}, want: []string{"GH-1", "bootstrap-2026-12-15"}},
			{name: "a bootstrap row of 15 minutes is not added", inner: []string{"GH-1"}, rows: []*memory.Execution{row("bootstrap-2026-12-15", "running", 15*time.Minute)}, want: []string{"GH-1"}},
			{name: "a running row with a different task id is not added", inner: []string{"GH-1"}, rows: []*memory.Execution{row("GH-7121", "running", time.Minute)}, want: []string{"GH-1"}},
			{name: "a row with a start in the future is not added", inner: []string{"GH-1"}, rows: []*memory.Execution{row("bootstrap-2026-12-15", "running", -time.Minute)}, want: []string{"GH-1"}},
			{name: "the same id from both sources appears one time", inner: []string{"bootstrap-2026-12-15"}, rows: []*memory.Execution{row("bootstrap-2026-12-15", "running", time.Minute)}, want: []string{"bootstrap-2026-12-15"}},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				c := newChecker(&fakeInnerUpgradeChecker{ids: tc.inner}, &fakeActiveRows{rows: tc.rows, liveCalls: -1})
				if got := c.GetRunningTaskIDs(); !reflect.DeepEqual(got, tc.want) {
					t.Errorf("GetRunningTaskIDs() = %v, want %v", got, tc.want)
				}
			})
		}
	})

	t.Run("wait", func(t *testing.T) {
		innerErr := errors.New("inner drain failed")
		rowsErr := errors.New("store closed")
		live := []*memory.Execution{row("bootstrap-2026-12-15", "running", time.Minute)}
		tests := []struct {
			name       string
			innerErr   error
			rows       *fakeActiveRows
			timeout    time.Duration
			wantCalls  int // -1: more than one
			wantDrain  bool
			wantInner  bool
			wantNoPoll bool
		}{
			{name: "returns at once with no live row", rows: &fakeActiveRows{liveCalls: -1}, timeout: time.Second, wantCalls: 1},
			{name: "returns when the row leaves the running status during the poll", rows: &fakeActiveRows{rows: live, liveCalls: 3}, timeout: 5 * time.Second, wantCalls: 4},
			{name: "returns the time limit error when the row stays", rows: &fakeActiveRows{rows: live, liveCalls: -1}, timeout: 60 * time.Millisecond, wantCalls: -1, wantDrain: true},
			{name: "an error of the inner checker comes back with no poll", innerErr: innerErr, rows: &fakeActiveRows{rows: live, liveCalls: -1}, timeout: time.Second, wantInner: true, wantNoPoll: true},
			{name: "an error of the rows function ends the wait with no error", rows: &fakeActiveRows{err: rowsErr, liveCalls: -1}, timeout: time.Second, wantCalls: 1},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				c := newChecker(&fakeInnerUpgradeChecker{waitErr: tc.innerErr}, tc.rows)
				err := c.WaitForTasks(context.Background(), tc.timeout)
				switch {
				case tc.wantDrain:
					if !errors.Is(err, executor.ErrDrainTimeout) {
						t.Fatalf("WaitForTasks() = %v, want an error wrapping executor.ErrDrainTimeout", err)
					}
				case tc.wantInner:
					if !errors.Is(err, innerErr) {
						t.Fatalf("WaitForTasks() = %v, want the inner error", err)
					}
				default:
					if err != nil {
						t.Fatalf("WaitForTasks() = %v, want nil", err)
					}
				}
				calls := tc.rows.callCount()
				switch {
				case tc.wantNoPoll:
					if calls != 0 {
						t.Errorf("rows calls = %d, want 0", calls)
					}
				case tc.wantCalls < 0:
					if calls < 2 {
						t.Errorf("rows calls = %d, want more than one", calls)
					}
				default:
					if calls != tc.wantCalls {
						t.Errorf("rows calls = %d, want %d", calls, tc.wantCalls)
					}
				}
			})
		}
	})

	t.Run("context end returns the context error", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		c := newChecker(&fakeInnerUpgradeChecker{}, &fakeActiveRows{rows: []*memory.Execution{row("bootstrap-2026-12-15", "running", time.Minute)}, liveCalls: -1})
		if err := c.WaitForTasks(ctx, 5*time.Second); !errors.Is(err, context.Canceled) {
			t.Fatalf("WaitForTasks() = %v, want context.Canceled", err)
		}
	})

	t.Run("start code wraps each of the three choices", func(t *testing.T) {
		store, err := memory.NewStore(t.TempDir())
		if err != nil {
			t.Fatalf("NewStore: %v", err)
		}
		t.Cleanup(func() { _ = store.Close() })
		monitor := executor.NewMonitor()
		dispatcher := executor.NewDispatcher(store, nil, nil)

		tests := []struct {
			name       string
			monitor    *executor.Monitor
			dispatcher *executor.Dispatcher
			wantInner  upgrade.TaskChecker
		}{
			{name: "monitor", monitor: monitor, dispatcher: dispatcher, wantInner: &runningOnlyTaskChecker{}},
			{name: "dispatcher", dispatcher: dispatcher, wantInner: &liveWorkerTaskChecker{}},
			{name: "neither", wantInner: &upgrade.NoOpTaskChecker{}},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				got := newUpgradeTaskChecker(tc.monitor, tc.dispatcher, store)
				wrapper, ok := unwrapCloneMergeChecker(t, got).(*bootstrapAwareTaskChecker)
				if !ok {
					t.Fatalf("newUpgradeTaskChecker() = %T, want *bootstrapAwareTaskChecker inside the wrapper for the merges", got)
				}
				if reflect.TypeOf(wrapper.inner) != reflect.TypeOf(tc.wantInner) {
					t.Errorf("inner = %T, want %T", wrapper.inner, tc.wantInner)
				}
				if wrapper.pollInterval != bootstrapUpgradePollInterval {
					t.Errorf("pollInterval = %v, want %v", wrapper.pollInterval, bootstrapUpgradePollInterval)
				}
			})
		}

		for _, tc := range tests {
			t.Run(tc.name+", no store", func(t *testing.T) {
				got := unwrapCloneMergeChecker(t, newUpgradeTaskChecker(tc.monitor, tc.dispatcher, nil))
				if reflect.TypeOf(got) != reflect.TypeOf(tc.wantInner) {
					t.Errorf("inner = %T, want %T", got, tc.wantInner)
				}
			})
		}
	})
}

// unwrapCloneMergeChecker checks that the start code built got as the wrapper
// that waits for the merges in a project clone, and returns its inner checker.
func unwrapCloneMergeChecker(t *testing.T, got upgrade.TaskChecker) upgrade.TaskChecker {
	t.Helper()
	wrapper, ok := got.(*cloneMergeAwareTaskChecker)
	if !ok {
		t.Fatalf("newUpgradeTaskChecker() = %T, want *cloneMergeAwareTaskChecker", got)
	}
	if reflect.ValueOf(wrapper.merges).Pointer() != reflect.ValueOf(executor.CloneMergesInFlight).Pointer() {
		t.Error("merges is not executor.CloneMergesInFlight")
	}
	if wrapper.pollInterval != cloneMergeUpgradePollInterval {
		t.Errorf("pollInterval = %v, want %v", wrapper.pollInterval, cloneMergeUpgradePollInterval)
	}
	return wrapper.inner
}

// TestCloneMergeAwareTaskChecker covers GH-7222: the self-upgrade also waits
// for a merge in a project clone, which can outlive its chat turn.
func TestCloneMergeAwareTaskChecker(t *testing.T) {
	newChecker := func(inner upgrade.TaskChecker, merges *atomic.Int64) *cloneMergeAwareTaskChecker {
		return &cloneMergeAwareTaskChecker{inner: inner, merges: func() int { return int(merges.Load()) }, pollInterval: 5 * time.Millisecond}
	}

	t.Run("ids hold clone-merge only while a merge runs", func(t *testing.T) {
		var merges atomic.Int64
		c := newChecker(&fakeInnerUpgradeChecker{ids: []string{"GH-1"}}, &merges)
		for _, step := range []struct {
			merges int64
			want   []string
		}{{0, []string{"GH-1"}}, {2, []string{"GH-1", "clone-merge"}}, {0, []string{"GH-1"}}} {
			merges.Store(step.merges)
			if got := c.GetRunningTaskIDs(); !reflect.DeepEqual(got, step.want) {
				t.Errorf("with %d merges: GetRunningTaskIDs() = %v, want %v", step.merges, got, step.want)
			}
		}
	})

	t.Run("waits while a merge runs and returns when it ends", func(t *testing.T) {
		var merges atomic.Int64
		merges.Store(1)
		done := make(chan error, 1)
		go func() {
			done <- newChecker(&fakeInnerUpgradeChecker{}, &merges).WaitForTasks(context.Background(), time.Minute)
		}()
		select {
		case err := <-done:
			t.Fatalf("WaitForTasks() returned %v while a merge runs", err)
		case <-time.After(100 * time.Millisecond):
		}
		merges.Store(0)
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("WaitForTasks() = %v, want nil", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("WaitForTasks() did not return after the merge")
		}
	})

	innerErr := errors.New("inner drain failed")
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct {
		name    string
		ctx     context.Context
		inner   upgrade.TaskChecker
		merges  int64
		timeout time.Duration
		want    error
	}{
		{name: "no merge", ctx: context.Background(), inner: &fakeInnerUpgradeChecker{}, timeout: time.Minute},
		{name: "time limit", ctx: context.Background(), inner: &fakeInnerUpgradeChecker{}, merges: 1, timeout: 60 * time.Millisecond, want: executor.ErrDrainTimeout},
		{name: "error of the inner checker", ctx: context.Background(), inner: &fakeInnerUpgradeChecker{waitErr: innerErr}, merges: 1, timeout: time.Minute, want: innerErr},
		{name: "context end", ctx: cancelled, inner: &fakeInnerUpgradeChecker{}, merges: 1, timeout: time.Minute, want: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var merges atomic.Int64
			merges.Store(tc.merges)
			if err := newChecker(tc.inner, &merges).WaitForTasks(tc.ctx, tc.timeout); !errors.Is(err, tc.want) {
				t.Errorf("WaitForTasks() = %v, want %v", err, tc.want)
			}
		})
	}

	t.Run("one time limit for both waits", func(t *testing.T) {
		var merges atomic.Int64
		merges.Store(1)
		started := time.Now()
		err := newChecker(slowInnerUpgradeChecker{wait: time.Second}, &merges).WaitForTasks(context.Background(), 1500*time.Millisecond)
		if !errors.Is(err, executor.ErrDrainTimeout) {
			t.Errorf("WaitForTasks() = %v, want an error wrapping executor.ErrDrainTimeout", err)
		}
		if elapsed := time.Since(started); elapsed >= 2400*time.Millisecond {
			t.Errorf("WaitForTasks() took %v, want the limit of 1.5s for both waits", elapsed)
		}
	})
}

// slowInnerUpgradeChecker is an inner checker whose wait takes a fixed time.
type slowInnerUpgradeChecker struct{ wait time.Duration }

func (slowInnerUpgradeChecker) GetRunningTaskIDs() []string { return nil }

func (s slowInnerUpgradeChecker) WaitForTasks(context.Context, time.Duration) error {
	time.Sleep(s.wait)
	return nil
}

// mutation pin: the comment of cloneMergeAwareTaskChecker gives the limit of the merge as the longest hold of the upgrade -> this test fails
func TestCloneMergeCheckerCommentNamesThePoll(t *testing.T) {
	src, err := os.ReadFile("upgrade.go")
	if err != nil {
		t.Fatalf("read upgrade.go: %v", err)
	}
	before, _, ok := strings.Cut(string(src), "\ntype cloneMergeAwareTaskChecker struct")
	if !ok {
		t.Fatal("upgrade.go has no type cloneMergeAwareTaskChecker")
	}
	comment := before[strings.LastIndex(before, "\n\n")+1:]
	comment = strings.Join(strings.Fields(strings.ReplaceAll(comment, "//", " ")), " ")
	if stale := "holds an upgrade for 30 minutes and its wait delay at most"; strings.Contains(comment, stale) {
		t.Errorf("the comment still says %q", stale)
	}
	if want := "up to one upgrade.DefaultCheckInterval (5 minutes) more"; !strings.Contains(comment, want) {
		t.Errorf("the comment does not say %q:\n%s", want, comment)
	}
	if upgrade.DefaultCheckInterval != 5*time.Minute {
		t.Errorf("DefaultCheckInterval = %v, the comment says 5 minutes", upgrade.DefaultCheckInterval)
	}
}

// mutation pin: the row "Hot upgrade" of FEATURE-MATRIX.md defines blocked_by as task ids only and names no wait for a merge -> this test fails
func TestFeatureMatrixHotUpgradeRowNamesCloneMerge(t *testing.T) {
	row := featureMatrixRow(t, "Hot upgrade")
	if stale := "`blocked_by` (task ids, never null)"; strings.Contains(row, stale) {
		t.Errorf("the row still says %q", stale)
	}
	for _, want := range []string{"`" + cloneMergeTaskID + "`, which is no task id", "it also waits for a merge in a project clone"} {
		if !strings.Contains(row, want) {
			t.Errorf("the row does not say %q", want)
		}
	}
}
