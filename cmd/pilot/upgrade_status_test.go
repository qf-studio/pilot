package main

import (
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/gateway"
	"github.com/qf-studio/pilot/internal/upgrade"
)

// TestUpgradeStatusAdapter covers GH-7035: the gateway source joins the
// in-memory upgrade state with the last version check.
func TestUpgradeStatusAdapter(t *testing.T) {
	drainStart := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)

	tests := []struct {
		name  string
		state *upgrade.HotUpgradeState
		info  *upgrade.VersionInfo
		want  gateway.UpgradeStatus
	}{
		{
			name: "no version check yet",
			want: gateway.UpgradeStatus{Phase: "idle", CurrentVersion: "v2.339.0", BlockedBy: []string{}},
		},
		{
			name: "update waits",
			info: &upgrade.VersionInfo{Current: "v2.339.0", Latest: "v2.340.0", UpdateAvail: true, ReleasesBehind: 1},
			want: gateway.UpgradeStatus{Phase: "idle", CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0",
				UpdateAvailable: true, ReleasesBehind: 1, BlockedBy: []string{}},
		},
		{
			name: "drain runs",
			state: &upgrade.HotUpgradeState{Phase: upgrade.HotUpgradePhaseDraining, DrainStartedAt: drainStart,
				MaxWaitUntil: drainStart.Add(time.Hour), BlockedBy: []string{"GH-1"}},
			info: &upgrade.VersionInfo{Current: "v2.339.0", Latest: "v2.340.0", UpdateAvail: true, ReleasesBehind: 1},
			want: gateway.UpgradeStatus{Phase: "draining", CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0",
				UpdateAvailable: true, ReleasesBehind: 1, DrainStartedAt: drainStart,
				MaxWaitUntil: drainStart.Add(time.Hour), BlockedBy: []string{"GH-1"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			holder := upgrade.NewHotUpgradeStateHolder()
			if tt.state != nil {
				holder.Set(*tt.state)
			}
			a := &upgradeStatusAdapter{
				state:   holder,
				latest:  func() *upgrade.VersionInfo { return tt.info },
				current: "v2.339.0",
			}
			if got := a.UpgradeStatus(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("UpgradeStatus() = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// fakeLatestInfo is a version checker with a fixed last version check.
type fakeLatestInfo struct{ info *upgrade.VersionInfo }

func (f *fakeLatestInfo) GetLatestInfo() *upgrade.VersionInfo { return f.info }

// TestUpgradeStatusAdapterBeforeChecker covers GH-7070: the source is set
// before the version checker exists. With no checker stored (or no function
// at all) the state is idle with an empty latest version; once the checker is
// stored, the same adapter returns its values.
func TestUpgradeStatusAdapterBeforeChecker(t *testing.T) {
	idle := gateway.UpgradeStatus{Phase: "idle", CurrentVersion: "v2.339.0", BlockedBy: []string{}}

	t.Run("nil function", func(t *testing.T) {
		a := &upgradeStatusAdapter{state: upgrade.NewHotUpgradeStateHolder(), current: "v2.339.0"}
		if got := a.UpgradeStatus(); !reflect.DeepEqual(got, idle) {
			t.Errorf("UpgradeStatus() = %+v, want %+v", got, idle)
		}
	})

	t.Run("checker stored later", func(t *testing.T) {
		ref := &versionCheckerRef{}
		a := &upgradeStatusAdapter{state: upgrade.NewHotUpgradeStateHolder(), latest: ref.LatestInfo, current: "v2.339.0"}
		if got := a.UpgradeStatus(); !reflect.DeepEqual(got, idle) {
			t.Errorf("before Store: UpgradeStatus() = %+v, want %+v", got, idle)
		}
		ref.Store(&fakeLatestInfo{info: &upgrade.VersionInfo{Current: "v2.339.0", Latest: "v2.340.0", UpdateAvail: true, ReleasesBehind: 1}})
		want := gateway.UpgradeStatus{Phase: "idle", CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0",
			UpdateAvailable: true, ReleasesBehind: 1, BlockedBy: []string{}}
		if got := a.UpgradeStatus(); !reflect.DeepEqual(got, want) {
			t.Errorf("after Store: UpgradeStatus() = %+v, want %+v", got, want)
		}
	})

	// Run under -race: one goroutine stores the checker while one reads.
	t.Run("store and read in two goroutines", func(t *testing.T) {
		ref := &versionCheckerRef{}
		a := &upgradeStatusAdapter{state: upgrade.NewHotUpgradeStateHolder(), latest: ref.LatestInfo, current: "v2.339.0"}
		checker := &fakeLatestInfo{info: &upgrade.VersionInfo{Current: "v2.339.0", Latest: "v2.340.0"}}

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			ref.Store(checker)
		}()
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				if got := a.UpgradeStatus().LatestVersion; got != "" && got != "v2.340.0" {
					t.Errorf("LatestVersion = %q, want empty or v2.340.0", got)
					return
				}
			}
		}()
		wg.Wait()
		if got := a.UpgradeStatus().LatestVersion; got != "v2.340.0" {
			t.Errorf("after both goroutines: LatestVersion = %q, want v2.340.0", got)
		}
	})
}

// fakeWorkerIDs is the dispatcher part of runsInProgressAdapter: fixed ids.
type fakeWorkerIDs struct{ ids []string }

func (f *fakeWorkerIDs) GetRunningTaskIDs() []string { return f.ids }

// TestRunsInProgressAdapter covers GH-7148: the source of runs_in_progress
// is the larger of the runs in flight of this process and the ids in the
// workers of the dispatcher; a nil dispatcher gives 0 for its part.
func TestRunsInProgressAdapter(t *testing.T) {
	tests := []struct {
		name     string
		inFlight int
		workers  []string // nil with noWork: no dispatcher part
		noWork   bool
		want     int
	}{
		{name: "a chat turn in flight and no worker id", inFlight: 1, want: 1},
		{name: "no run in flight and two worker ids", workers: []string{"GH-1", "GH-2"}, want: 2},
		{name: "three runs in flight and one worker id", inFlight: 3, workers: []string{"GH-1"}, want: 3},
		{name: "no run in flight and no worker id", want: 0},
		{name: "a nil dispatcher with one run in flight", inFlight: 1, noWork: true, want: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The type holds no store and no monitor: the adapter is built
			// from the counter and the dispatcher alone.
			a := &runsInProgressAdapter{inFlight: func() int { return tt.inFlight }}
			if !tt.noWork {
				a.dispatcher = &fakeWorkerIDs{ids: tt.workers}
			}
			if got := a.RunsInProgress(); got != tt.want {
				t.Fatalf("RunsInProgress() = %d, want %d", got, tt.want)
			}
		})
	}
}

// TestNewRunsInProgressAdapter_NilDispatcher covers GH-7142 and GH-7148: a nil
// dispatcher of a mode is not stored as a typed nil, so it gives 0 and is
// never called; the counter is executor.RunsInFlight.
func TestNewRunsInProgressAdapter_NilDispatcher(t *testing.T) {
	a := newRunsInProgressAdapter(nil)
	if a.dispatcher != nil {
		t.Fatalf("newRunsInProgressAdapter(nil) stored a dispatcher: %v", a.dispatcher)
	}
	if a.inFlight == nil {
		t.Fatal("newRunsInProgressAdapter(nil) has no counter")
	}
	if got, want := a.RunsInProgress(), executor.RunsInFlight(); got != want {
		t.Fatalf("RunsInProgress() = %d, want executor.RunsInFlight() = %d", got, want)
	}
}
