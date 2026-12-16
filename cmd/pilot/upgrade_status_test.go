package main

import (
	"context"
	"reflect"
	"sync"
	"testing"
	"time"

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

// fakeIDsTaskChecker is an upgrade.TaskChecker that gives fixed ids.
type fakeIDsTaskChecker struct{ ids []string }

func (f *fakeIDsTaskChecker) GetRunningTaskIDs() []string { return f.ids }

func (f *fakeIDsTaskChecker) WaitForTasks(context.Context, time.Duration) error { return nil }

// TestRunsInProgressAdapter covers GH-7137: the source of runs_in_progress
// counts the ids of the drain checker of the self-upgrade, each id one time;
// a nil checker gives 0.
func TestRunsInProgressAdapter(t *testing.T) {
	tests := []struct {
		name    string
		checker upgrade.TaskChecker
		want    int
	}{
		{"no ids", &fakeIDsTaskChecker{}, 0},
		{"two ids", &fakeIDsTaskChecker{ids: []string{"GH-1", "bootstrap-pilot-1"}}, 2},
		{"one id two times", &fakeIDsTaskChecker{ids: []string{"GH-1", "GH-1"}}, 1},
		{"a nil checker", nil, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a := &runsInProgressAdapter{checker: tt.checker}
			if got := a.RunsInProgress(); got != tt.want {
				t.Fatalf("RunsInProgress() = %d, want %d", got, tt.want)
			}
		})
	}
}
