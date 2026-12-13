package upgrade

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// steppedTaskChecker is a TaskChecker whose running set the test changes by
// hand; WaitForTasks returns once the set is empty.
type steppedTaskChecker struct {
	mu  sync.Mutex
	ids []string
}

func (c *steppedTaskChecker) set(ids ...string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ids = ids
}

func (c *steppedTaskChecker) GetRunningTaskIDs() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.ids...)
}

func (c *steppedTaskChecker) WaitForTasks(ctx context.Context, _ time.Duration) error {
	for {
		if len(c.GetRunningTaskIDs()) == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Millisecond):
		}
	}
}

func TestHotUpgradeState_DrainWindowReportsEachBlockingSet(t *testing.T) {
	tc := &steppedTaskChecker{}
	tc.set("task-b", "task-a")
	h, _ := newTestHotUpgrader(t, tc)
	h.stateWatchInterval = time.Millisecond

	states := make(chan HotUpgradeState, 16)
	cfg := &HotUpgradeConfig{
		WaitForTasks:  true,
		TaskTimeout:   time.Minute,
		OnStateChange: func(st HotUpgradeState) { states <- st },
	}
	errCh := make(chan error, 1)
	go func() { errCh <- h.PerformHotUpgrade(context.Background(), &Release{TagName: "v2.0.0"}, cfg) }()

	next := func(t *testing.T) HotUpgradeState {
		t.Helper()
		select {
		case st := <-states:
			return st
		case <-time.After(5 * time.Second):
			t.Fatal("no state change within 5s")
		}
		return HotUpgradeState{}
	}

	steps := []struct {
		name      string
		before    func()
		wantPhase HotUpgradePhase
		wantIDs   []string
	}{
		{name: "drain starts with two runs", before: func() {}, wantPhase: HotUpgradePhaseDraining, wantIDs: []string{"task-a", "task-b"}},
		{name: "one run ends", before: func() { tc.set("task-a") }, wantPhase: HotUpgradePhaseDraining, wantIDs: []string{"task-a"}},
		{name: "the last run ends", before: func() { tc.set() }, wantPhase: HotUpgradePhaseInstalling, wantIDs: []string{}},
		{name: "install fails", before: func() {}, wantPhase: HotUpgradePhaseIdle, wantIDs: []string{}},
	}

	var drainStart time.Time
	for _, step := range steps {
		step.before()
		st := next(t)
		if st.Phase != step.wantPhase || !reflect.DeepEqual(st.BlockedBy, step.wantIDs) {
			t.Fatalf("%s: state = %s %v, want %s %v", step.name, st.Phase, st.BlockedBy, step.wantPhase, step.wantIDs)
		}
		switch st.Phase {
		case HotUpgradePhaseDraining:
			if st.DrainStartedAt.IsZero() {
				t.Errorf("%s: DrainStartedAt is zero", step.name)
			}
			if drainStart.IsZero() {
				drainStart = st.DrainStartedAt
			} else if !st.DrainStartedAt.Equal(drainStart) {
				t.Errorf("%s: DrainStartedAt moved from %v to %v", step.name, drainStart, st.DrainStartedAt)
			}
			if want := st.DrainStartedAt.Add(time.Minute + DefaultMaxWait); !st.MaxWaitUntil.Equal(want) {
				t.Errorf("%s: MaxWaitUntil = %v, want %v", step.name, st.MaxWaitUntil, want)
			}
		default:
			if !st.DrainStartedAt.IsZero() || !st.MaxWaitUntil.IsZero() {
				t.Errorf("%s: times = %v / %v, want zero with no drain", step.name, st.DrainStartedAt, st.MaxWaitUntil)
			}
		}
	}

	if err := <-errCh; err == nil || !strings.Contains(err.Error(), "upgrade failed") {
		t.Fatalf("PerformHotUpgrade() error = %v, want the install step to fail on a release with no assets", err)
	}
	select {
	case st := <-states:
		t.Errorf("unexpected extra state %s %v", st.Phase, st.BlockedBy)
	default:
	}
}

// stateCall is one OnStateChange call with the admission state at that moment.
type stateCall struct {
	phase  HotUpgradePhase
	ids    []string
	paused bool
}

func TestHotUpgradeState_Phases(t *testing.T) {
	t0 := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)

	tests := []struct {
		name       string
		ends       map[string]time.Duration
		cancelPoll int // cancel the context on this poll of the passive wait; 0 = never
		want       []stateCall
		wantDrain  bool
	}{
		{
			name: "drain window times out, then the run ends",
			ends: map[string]time.Duration{"task-1": 45 * time.Minute},
			want: []stateCall{
				{HotUpgradePhaseDraining, []string{"task-1"}, true},
				{HotUpgradePhaseWaiting, []string{"task-1"}, false},
				{HotUpgradePhaseInstalling, []string{}, true},
				{HotUpgradePhaseIdle, []string{}, true},
			},
			wantDrain: true,
		},
		{
			name: "runs end one by one in the passive wait",
			ends: map[string]time.Duration{"task-1": 40 * time.Minute, "task-2": 50 * time.Minute},
			want: []stateCall{
				{HotUpgradePhaseDraining, []string{"task-1", "task-2"}, true},
				{HotUpgradePhaseWaiting, []string{"task-1", "task-2"}, false},
				{HotUpgradePhaseWaiting, []string{"task-2"}, false},
				{HotUpgradePhaseInstalling, []string{}, true},
				{HotUpgradePhaseIdle, []string{}, true},
			},
			wantDrain: true,
		},
		{
			name:       "cancelled context ends in idle",
			ends:       map[string]time.Duration{"task-1": 10 * time.Hour},
			cancelPoll: 3,
			want: []stateCall{
				{HotUpgradePhaseDraining, []string{"task-1"}, true},
				{HotUpgradePhaseWaiting, []string{"task-1"}, false},
				{HotUpgradePhaseIdle, []string{}, false},
			},
			wantDrain: true,
		},
		{
			name: "no running tasks goes straight to the install",
			ends: map[string]time.Duration{},
			want: []stateCall{
				{HotUpgradePhaseInstalling, []string{}, true},
				{HotUpgradePhaseIdle, []string{}, true},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newDrainScript(t0, tt.ends)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.cancelPoll > 0 {
				s.onPoll = func(_ *drainScript, nth int) {
					if nth == tt.cancelPoll {
						cancel()
					}
				}
			}

			var got []stateCall
			var snaps []HotUpgradeState
			h, _ := newTestHotUpgrader(t, s)
			h.clock = s.clk
			h.stateWatchInterval = time.Hour // the fake clock drives the drain; keep the watcher quiet
			_ = h.PerformHotUpgrade(ctx, &Release{TagName: "v2.0.0"}, &HotUpgradeConfig{
				WaitForTasks:    true,
				TaskTimeout:     30 * time.Minute,
				PollInterval:    5 * time.Minute,
				MaxWait:         time.Hour,
				PauseAdmission:  s.pause,
				ResumeAdmission: s.resume,
				OnStateChange: func(st HotUpgradeState) {
					got = append(got, stateCall{st.Phase, st.BlockedBy, s.paused})
					snaps = append(snaps, st)
				},
			})

			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("state calls = %v, want %v", got, tt.want)
			}
			if !tt.wantDrain {
				return
			}
			// The drain started at t0 and the window ran its full 30 minutes,
			// so the estimate of draining and the value of waiting agree.
			wantMaxWait := t0.Add(30*time.Minute + time.Hour)
			for i, st := range snaps {
				switch st.Phase {
				case HotUpgradePhaseDraining, HotUpgradePhaseWaiting:
					if !st.DrainStartedAt.Equal(t0) || !st.MaxWaitUntil.Equal(wantMaxWait) {
						t.Errorf("call %d (%s): times = %v / %v, want %v / %v", i, st.Phase, st.DrainStartedAt, st.MaxWaitUntil, t0, wantMaxWait)
					}
				default:
					if !st.DrainStartedAt.IsZero() || !st.MaxWaitUntil.IsZero() {
						t.Errorf("call %d (%s): times = %v / %v, want zero", i, st.Phase, st.DrainStartedAt, st.MaxWaitUntil)
					}
				}
			}
		})
	}
}

func TestHotUpgradeState_AwaitingRestartAfterInstallWithNoExec(t *testing.T) {
	h, _ := newTestHotUpgrader(t, &NoOpTaskChecker{})
	newBinary := []byte("hot-upgraded-binary")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(newBinary)
	}))
	defer server.Close()
	h.graceful.upgrader.httpClient = server.Client()

	origCan := canHotRestart
	canHotRestart = func() bool { return false }
	defer func() { canHotRestart = origCan }()

	var phases []HotUpgradePhase
	err := h.PerformHotUpgrade(context.Background(), &Release{
		TagName: "v2.0.0",
		Assets: []Asset{{
			Name:               fmt.Sprintf("pilot-%s-%s", runtime.GOOS, runtime.GOARCH),
			BrowserDownloadURL: server.URL + "/pilot",
			Size:               int64(len(newBinary)),
		}},
	}, &HotUpgradeConfig{
		WaitForTasks:  true,
		TaskTimeout:   time.Second,
		OnStateChange: func(st HotUpgradeState) { phases = append(phases, st.Phase) },
	})
	if err != nil {
		t.Fatalf("PerformHotUpgrade() error = %v", err)
	}
	want := []HotUpgradePhase{HotUpgradePhaseInstalling, HotUpgradePhaseAwaitingRestart}
	if !reflect.DeepEqual(phases, want) {
		t.Errorf("phases = %v, want %v", phases, want)
	}
}

func TestHotUpgradeState_NilCallbackDoesNotPanic(t *testing.T) {
	tests := []struct {
		name string
		ends map[string]time.Duration
	}{
		{name: "drain window times out", ends: map[string]time.Duration{"task-1": 45 * time.Minute}},
		{name: "no running tasks", ends: map[string]time.Duration{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newDrainScript(time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC), tt.ends)
			err := s.run(t, &HotUpgradeConfig{TaskTimeout: 30 * time.Minute, PollInterval: 5 * time.Minute})
			if err == nil || !strings.Contains(err.Error(), "upgrade failed") {
				t.Fatalf("PerformHotUpgrade() error = %v, want the install step to be reached", err)
			}
		})
	}
}

func TestHotUpgradeState_HolderSnapshot(t *testing.T) {
	tests := []struct {
		name   string
		holder *HotUpgradeStateHolder
		set    *HotUpgradeState
		want   HotUpgradeState
	}{
		{name: "new holder is idle", holder: NewHotUpgradeStateHolder(),
			want: HotUpgradeState{Phase: HotUpgradePhaseIdle, BlockedBy: []string{}}},
		{name: "zero holder is idle", holder: &HotUpgradeStateHolder{},
			want: HotUpgradeState{Phase: HotUpgradePhaseIdle, BlockedBy: []string{}}},
		{name: "set state reads back", holder: NewHotUpgradeStateHolder(),
			set:  &HotUpgradeState{Phase: HotUpgradePhaseWaiting, BlockedBy: []string{"task-1"}},
			want: HotUpgradeState{Phase: HotUpgradePhaseWaiting, BlockedBy: []string{"task-1"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.set != nil {
				tt.holder.Set(*tt.set)
				tt.set.BlockedBy = append(tt.set.BlockedBy[:0], "changed-after-set")
			}
			got := tt.holder.Snapshot()
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("Snapshot() = %+v, want %+v", got, tt.want)
			}
			if len(got.BlockedBy) > 0 {
				got.BlockedBy[0] = "changed-after-snapshot"
				if again := tt.holder.Snapshot(); !reflect.DeepEqual(again, tt.want) {
					t.Errorf("Snapshot() shares memory: %+v after a change of the copy", again)
				}
			}
		})
	}
}
