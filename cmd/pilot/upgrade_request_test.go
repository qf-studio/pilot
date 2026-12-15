package main

import (
	"sync"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/executor"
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
		owners      []string                // owners of the admission pause (GH-7105)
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
			name:   "operator pause with an update",
			info:   newer,
			owners: []string{executor.AdmissionPauseOwnerOperator},
			want:   gateway.UpgradeRequest{Result: gateway.UpgradeRequestOperatorPause, CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0"},
		},
		{
			name:   "operator pause while draining",
			info:   newer,
			phase:  upgrade.HotUpgradePhaseDraining,
			owners: []string{executor.AdmissionPauseOwnerOperator, selfUpgradeAdmissionPauseOwner},
			want:   gateway.UpgradeRequest{Result: gateway.UpgradeRequestOperatorPause, CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0"},
		},
		{
			name:   "operator pause with no update",
			info:   &upgrade.VersionInfo{Current: "v2.340.0", Latest: "v2.340.0"},
			owners: []string{executor.AdmissionPauseOwnerOperator},
			want:   gateway.UpgradeRequest{Result: gateway.UpgradeRequestNoUpdate, CurrentVersion: "v2.340.0", LatestVersion: "v2.340.0"},
		},
		{
			name:       "pause of another owner",
			info:       newer,
			owners:     []string{"usage-limit"},
			want:       gateway.UpgradeRequest{Result: gateway.UpgradeRequestAccepted, CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0"},
			wantQueued: 1,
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
				state:       holder,
				latest:      func() *upgrade.VersionInfo { return tt.info },
				pauseOwners: func() []string { return tt.owners },
				current:     "v2.339.0-dev",
				requests:    ch,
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

// TestUpgradeRequesterBeforeChecker covers GH-7070: the control route source
// is set before the version checker exists. With no checker stored (or no
// function at all) the result is no_update and nothing is queued; once the
// checker is stored, the same requester accepts the request.
func TestUpgradeRequesterBeforeChecker(t *testing.T) {
	noUpdate := gateway.UpgradeRequest{Result: gateway.UpgradeRequestNoUpdate, CurrentVersion: "v2.339.0-dev"}
	newer := &upgrade.VersionInfo{
		Current:       "v2.339.0",
		Latest:        "v2.340.0",
		LatestRelease: &upgrade.Release{TagName: "v2.340.0"},
		UpdateAvail:   true,
	}

	t.Run("nil function", func(t *testing.T) {
		ch := make(chan struct{}, 1)
		r := &upgradeRequester{state: upgrade.NewHotUpgradeStateHolder(), current: "v2.339.0-dev", requests: ch}
		if got := r.RequestUpgrade(); got != noUpdate {
			t.Errorf("RequestUpgrade() = %+v, want %+v", got, noUpdate)
		}
		if n := len(ch); n != 0 {
			t.Errorf("channel holds %d value(s), want 0", n)
		}
	})

	t.Run("checker stored later", func(t *testing.T) {
		ref := &versionCheckerRef{}
		ch := make(chan struct{}, 1)
		r := &upgradeRequester{state: upgrade.NewHotUpgradeStateHolder(), latest: ref.LatestInfo, current: "v2.339.0-dev", requests: ch}
		if got := r.RequestUpgrade(); got != noUpdate {
			t.Errorf("before Store: RequestUpgrade() = %+v, want %+v", got, noUpdate)
		}
		if n := len(ch); n != 0 {
			t.Fatalf("before Store: channel holds %d value(s), want 0", n)
		}
		ref.Store(&fakeLatestInfo{info: newer})
		want := gateway.UpgradeRequest{Result: gateway.UpgradeRequestAccepted, CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0"}
		if got := r.RequestUpgrade(); got != want {
			t.Errorf("after Store: RequestUpgrade() = %+v, want %+v", got, want)
		}
		if n := len(ch); n != 1 {
			t.Errorf("after Store: channel holds %d value(s), want 1", n)
		}
	})

	// Run under -race: one goroutine stores the checker while one requests.
	t.Run("store and request in two goroutines", func(t *testing.T) {
		ref := &versionCheckerRef{}
		ch := make(chan struct{}, 1)
		r := &upgradeRequester{state: upgrade.NewHotUpgradeStateHolder(), latest: ref.LatestInfo, current: "v2.339.0-dev", requests: ch}

		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			ref.Store(&fakeLatestInfo{info: newer})
		}()
		go func() {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				switch got := r.RequestUpgrade().Result; got {
				case gateway.UpgradeRequestNoUpdate, gateway.UpgradeRequestAccepted, gateway.UpgradeRequestBusy:
				default:
					t.Errorf("Result = %q, want no_update, accepted or busy", got)
					return
				}
			}
		}()
		wg.Wait()
		select { // drain a request the reader may have queued
		case <-ch:
		default:
		}
		want := gateway.UpgradeRequest{Result: gateway.UpgradeRequestAccepted, CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0"}
		if got := r.RequestUpgrade(); got != want {
			t.Errorf("after both goroutines: RequestUpgrade() = %+v, want %+v", got, want)
		}
	})
}

// TestUpgradeHeldByOperatorPause covers GH-7105: only the operator owner of
// the admission pause holds the self-upgrade.
func TestUpgradeHeldByOperatorPause(t *testing.T) {
	tests := []struct {
		name   string
		owners []string
		want   bool
	}{
		{name: "no owners", owners: nil, want: false},
		{name: "only the upgrade owner", owners: []string{selfUpgradeAdmissionPauseOwner}, want: false},
		{name: "another owner", owners: []string{"usage-limit"}, want: false},
		{name: "the operator owner", owners: []string{executor.AdmissionPauseOwnerOperator}, want: true},
		{name: "both", owners: []string{executor.AdmissionPauseOwnerOperator, selfUpgradeAdmissionPauseOwner}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := upgradeHeldByOperatorPause(tt.owners); got != tt.want {
				t.Errorf("upgradeHeldByOperatorPause(%v) = %v, want %v", tt.owners, got, tt.want)
			}
		})
	}
}

// fakeAdmissionStatus is an admissionStatusReader with fixed owners.
type fakeAdmissionStatus struct {
	owners []string
}

func (f *fakeAdmissionStatus) AdmissionStatus() executor.AdmissionStatus {
	return executor.AdmissionStatus{Paused: len(f.owners) > 0, Owners: f.owners}
}

// TestUpgradeHeldLoopDecision covers GH-7105: the check of the upgrader goroutine
// before it pauses admission and builds the hot upgrader. The goroutine in
// runPollingMode calls decideSelfUpgrade with admissionOwnersRef.Owners, as
// this test does.
//
// mutation pin: drop the operator check from decideSelfUpgrade -> the cases
// "held" fail.
func TestUpgradeHeldLoopDecision(t *testing.T) {
	newer := &upgrade.VersionInfo{
		Current:       "v2.339.0",
		Latest:        "v2.340.0",
		LatestRelease: &upgrade.Release{TagName: "v2.340.0"},
		UpdateAvail:   true,
	}

	tests := []struct {
		name   string
		info   *upgrade.VersionInfo
		source admissionStatusReader // nil = no dispatcher stored
		nilFn  bool                  // owners function itself nil
		want   selfUpgradeDecision
	}{
		{name: "no version check answer", source: &fakeAdmissionStatus{owners: []string{executor.AdmissionPauseOwnerOperator}}, want: selfUpgradeNoUpdate},
		{name: "no new version with operator pause", info: &upgrade.VersionInfo{Current: "v2.340.0", Latest: "v2.340.0"}, source: &fakeAdmissionStatus{owners: []string{executor.AdmissionPauseOwnerOperator}}, want: selfUpgradeNoUpdate},
		{name: "held: operator pause", info: newer, source: &fakeAdmissionStatus{owners: []string{executor.AdmissionPauseOwnerOperator}}, want: selfUpgradeHeldByOperator},
		{name: "held: operator and upgrade owner", info: newer, source: &fakeAdmissionStatus{owners: []string{executor.AdmissionPauseOwnerOperator, selfUpgradeAdmissionPauseOwner}}, want: selfUpgradeHeldByOperator},
		{name: "not held: no pause", info: newer, source: &fakeAdmissionStatus{}, want: selfUpgradeProceed},
		{name: "not held: another owner", info: newer, source: &fakeAdmissionStatus{owners: []string{"usage-limit"}}, want: selfUpgradeProceed},
		{name: "not held: no dispatcher", info: newer, want: selfUpgradeProceed},
		{name: "not held: nil owners function", info: newer, nilFn: true, want: selfUpgradeProceed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ref := &admissionOwnersRef{}
			if tt.source != nil {
				ref.Store(tt.source)
			}
			owners := ref.Owners
			if tt.nilFn {
				owners = nil
			}
			if got := decideSelfUpgrade(tt.info, owners); got != tt.want {
				t.Errorf("decideSelfUpgrade() = %d, want %d", got, tt.want)
			}
		})
	}
}
