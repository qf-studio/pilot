package main

import (
	"reflect"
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
