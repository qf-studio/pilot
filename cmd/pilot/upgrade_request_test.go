package main

import (
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/gateway"
	"github.com/qf-studio/pilot/internal/upgrade"
)

// TestUpgradeRequester covers GH-7059: the control route upgrade gets the
// result word of the request at once, with the checks of the consumer of
// upgradeRequestCh.
//
// mutation pin: send to the channel with a block -> the case "full channel"
// fails on the time limit.
func TestUpgradeRequester(t *testing.T) {
	newer := &upgrade.VersionInfo{
		Current:       "v2.339.0",
		Latest:        "v2.340.0",
		LatestRelease: &upgrade.Release{TagName: "v2.340.0"},
		UpdateAvail:   true,
	}

	tests := []struct {
		name        string
		info        *upgrade.VersionInfo
		phase       upgrade.HotUpgradePhase // "" leaves the holder idle
		fullChannel bool
		want        gateway.UpgradeRequest
		wantQueued  int
	}{
		{
			name: "no version check answer",
			want: gateway.UpgradeRequest{Result: gateway.UpgradeRequestNoUpdate, CurrentVersion: "v2.339.0-dev"},
		},
		{
			name: "no new version",
			info: &upgrade.VersionInfo{Current: "v2.340.0", Latest: "v2.340.0"},
			want: gateway.UpgradeRequest{Result: gateway.UpgradeRequestNoUpdate, CurrentVersion: "v2.340.0", LatestVersion: "v2.340.0"},
		},
		{
			name: "new version with no release",
			info: &upgrade.VersionInfo{Current: "v2.339.0", Latest: "v2.340.0", UpdateAvail: true},
			want: gateway.UpgradeRequest{Result: gateway.UpgradeRequestNoUpdate, CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0"},
		},
		{
			name:  "draining",
			info:  newer,
			phase: upgrade.HotUpgradePhaseDraining,
			want:  gateway.UpgradeRequest{Result: gateway.UpgradeRequestBusy, CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0"},
		},
		{
			name:  "awaiting restart",
			info:  newer,
			phase: upgrade.HotUpgradePhaseAwaitingRestart,
			want:  gateway.UpgradeRequest{Result: gateway.UpgradeRequestBusy, CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0"},
		},
		{
			name:        "full channel",
			info:        newer,
			fullChannel: true,
			want:        gateway.UpgradeRequest{Result: gateway.UpgradeRequestBusy, CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0"},
			wantQueued:  1,
		},
		{
			name:       "free channel",
			info:       newer,
			want:       gateway.UpgradeRequest{Result: gateway.UpgradeRequestAccepted, CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0"},
			wantQueued: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			holder := upgrade.NewHotUpgradeStateHolder()
			if tt.phase != "" {
				holder.Set(upgrade.HotUpgradeState{Phase: tt.phase})
			}
			ch := make(chan struct{}, 1)
			if tt.fullChannel {
				ch <- struct{}{}
			}
			r := &upgradeRequester{
				state:    holder,
				latest:   func() *upgrade.VersionInfo { return tt.info },
				current:  "v2.339.0-dev",
				requests: ch,
			}

			done := make(chan gateway.UpgradeRequest, 1)
			go func() { done <- r.RequestUpgrade() }()
			var got gateway.UpgradeRequest
			select {
			case got = <-done:
			case <-time.After(2 * time.Second):
				t.Fatal("RequestUpgrade blocked: it must never wait on the channel")
			}

			if got != tt.want {
				t.Errorf("RequestUpgrade() = %+v, want %+v", got, tt.want)
			}
			if n := len(ch); n != tt.wantQueued {
				t.Errorf("channel holds %d value(s), want %d", n, tt.wantQueued)
			}
		})
	}
}
