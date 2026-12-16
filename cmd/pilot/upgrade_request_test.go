package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/qf-studio/pilot/internal/alerts"
	"github.com/qf-studio/pilot/internal/config"
	"github.com/qf-studio/pilot/internal/dashboard"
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
//
// mutation pin (GH-7120): decide busy from the phase and the channel only ->
// the case "the second call is busy" of the subtest claim fails.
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
		homebrew    bool                    // GH-7120
		claimed     bool                    // GH-7120: an accepted call whose pass has not ended
		fullChannel bool
		want        gateway.UpgradeRequest
		wantQueued  int
		wantClaimed bool
	}{
		{
			name: "no version check answer",
			want: gateway.UpgradeRequest{Result: gateway.UpgradeRequestNoVersionCheck, CurrentVersion: "v2.339.0-dev"},
		},
		{
			name:     "homebrew install",
			info:     newer,
			homebrew: true,
			want:     gateway.UpgradeRequest{Result: gateway.UpgradeRequestNotSupported, CurrentVersion: "v2.339.0-dev"},
		},
		{
			name:        "claimed, channel empty, phase idle",
			info:        newer,
			claimed:     true,
			want:        gateway.UpgradeRequest{Result: gateway.UpgradeRequestBusy, CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0"},
			wantClaimed: true,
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
			want:   gateway.UpgradeRequest{Result: gateway.UpgradeRequestBusy, CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0"},
		},
		{
			name:   "operator pause with no update",
			info:   &upgrade.VersionInfo{Current: "v2.340.0", Latest: "v2.340.0"},
			owners: []string{executor.AdmissionPauseOwnerOperator},
			want:   gateway.UpgradeRequest{Result: gateway.UpgradeRequestNoUpdate, CurrentVersion: "v2.340.0", LatestVersion: "v2.340.0"},
		},
		{
			name:        "pause of another owner",
			info:        newer,
			owners:      []string{"usage-limit"},
			want:        gateway.UpgradeRequest{Result: gateway.UpgradeRequestAccepted, CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0"},
			wantQueued:  1,
			wantClaimed: true,
		},
		{
			name:        "free channel",
			info:        newer,
			want:        gateway.UpgradeRequest{Result: gateway.UpgradeRequestAccepted, CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0"},
			wantQueued:  1,
			wantClaimed: true,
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
				homebrew:    func() bool { return tt.homebrew },
				current:     "v2.339.0-dev",
				requests:    ch,
			}
			r.claimed.Store(tt.claimed)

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
			if got := r.claimed.Load(); got != tt.wantClaimed {
				t.Errorf("claimed = %v, want %v", got, tt.wantClaimed)
			}
		})
	}

	t.Run("claim", testUpgradeRequesterClaim)
}

// testUpgradeRequesterClaim covers GH-7120: the claim of an accepted call
// keeps a second call busy in the window after the upgrader took the request
// from the channel and before the first phase that is not idle; Release ends
// it; a failed send leaves no claim.
//
// mutation pin: decide busy from the phase and the channel only -> the case
// "accepted, then the channel is read, the phase is idle: the second call is
// busy" fails.
func testUpgradeRequesterClaim(t *testing.T) {
	newer := &upgrade.VersionInfo{
		Current:       "v2.339.0",
		Latest:        "v2.340.0",
		LatestRelease: &upgrade.Release{TagName: "v2.340.0"},
		UpdateAvail:   true,
	}
	accepted, busy := gateway.UpgradeRequestAccepted, gateway.UpgradeRequestBusy

	// step is one action on the requester: a call with its expected result,
	// a read of the channel (the upgrader takes the request) or a Release
	// (the end of the pass).
	type step struct {
		call    gateway.UpgradeRequestResult // "" = no call
		read    bool
		release bool
		fill    bool // put a value in the channel (another sender)
	}
	tests := []struct {
		name        string
		steps       []step
		wantQueued  int
		wantClaimed bool
	}{
		{
			name:        "accepted, then the channel is read, the phase is idle: the second call is busy",
			steps:       []step{{call: accepted}, {read: true}, {call: busy}},
			wantClaimed: true,
		},
		{
			name:        "after Release the next call is accepted",
			steps:       []step{{call: accepted}, {read: true}, {release: true}, {call: accepted}},
			wantQueued:  1,
			wantClaimed: true,
		},
		{
			name:  "a failed send (full channel) does not set the claim",
			steps: []step{{fill: true}, {call: busy}, {read: true}},
		},
		{
			name:        "a failed send, then the channel is read: the next call is accepted",
			steps:       []step{{fill: true}, {call: busy}, {read: true}, {call: accepted}},
			wantQueued:  1,
			wantClaimed: true,
		},
		{
			name:  "Release with no claim does nothing",
			steps: []step{{release: true}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ch := make(chan struct{}, 1)
			r := &upgradeRequester{
				state:    upgrade.NewHotUpgradeStateHolder(),
				latest:   func() *upgrade.VersionInfo { return newer },
				current:  "v2.339.0-dev",
				requests: ch,
			}
			for i, s := range tt.steps {
				switch {
				case s.fill:
					ch <- struct{}{}
				case s.read:
					<-ch
				case s.release:
					r.Release()
				default:
					if got := r.RequestUpgrade().Result; got != s.call {
						t.Fatalf("step %d: RequestUpgrade().Result = %q, want %q", i, got, s.call)
					}
				}
			}
			if n := len(ch); n != tt.wantQueued {
				t.Errorf("channel holds %d value(s), want %d", n, tt.wantQueued)
			}
			if got := r.claimed.Load(); got != tt.wantClaimed {
				t.Errorf("claimed = %v, want %v", got, tt.wantClaimed)
			}
		})
	}

	// Run under -race: of many calls at the same moment with no read of the
	// channel, exactly one is accepted.
	t.Run("calls at the same moment", func(t *testing.T) {
		ch := make(chan struct{}, 1)
		r := &upgradeRequester{
			state:    upgrade.NewHotUpgradeStateHolder(),
			latest:   func() *upgrade.VersionInfo { return newer },
			current:  "v2.339.0-dev",
			requests: ch,
		}
		var wg sync.WaitGroup
		var mu sync.Mutex
		n := 0
		for i := 0; i < 16; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if r.RequestUpgrade().Result == accepted {
					mu.Lock()
					n++
					mu.Unlock()
				}
			}()
		}
		wg.Wait()
		if n != 1 {
			t.Errorf("accepted calls = %d, want 1", n)
		}
	})
}

// TestUpgradeRequesterBeforeChecker covers GH-7070 and GH-7120: the control
// route source is set before the version checker exists. With no checker
// stored (or no function at all) the result is no_version_check (GH-7120;
// no_update before) and nothing is queued; once the checker is stored, the
// same requester accepts the request.
//
// mutation pin: answer no_update for nil info -> this test fails.
func TestUpgradeRequesterBeforeChecker(t *testing.T) {
	noCheck := gateway.UpgradeRequest{Result: gateway.UpgradeRequestNoVersionCheck, CurrentVersion: "v2.339.0-dev"}
	newer := &upgrade.VersionInfo{
		Current:       "v2.339.0",
		Latest:        "v2.340.0",
		LatestRelease: &upgrade.Release{TagName: "v2.340.0"},
		UpdateAvail:   true,
	}

	t.Run("nil function", func(t *testing.T) {
		ch := make(chan struct{}, 1)
		r := &upgradeRequester{state: upgrade.NewHotUpgradeStateHolder(), current: "v2.339.0-dev", requests: ch}
		if got := r.RequestUpgrade(); got != noCheck {
			t.Errorf("RequestUpgrade() = %+v, want %+v", got, noCheck)
		}
		if n := len(ch); n != 0 {
			t.Errorf("channel holds %d value(s), want 0", n)
		}
	})

	t.Run("checker stored later", func(t *testing.T) {
		ref := &versionCheckerRef{}
		ch := make(chan struct{}, 1)
		r := &upgradeRequester{state: upgrade.NewHotUpgradeStateHolder(), latest: ref.LatestInfo, current: "v2.339.0-dev", requests: ch}
		if got := r.RequestUpgrade(); got != noCheck {
			t.Errorf("before Store: RequestUpgrade() = %+v, want %+v", got, noCheck)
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

	// GH-7120: the checker of a Homebrew install skips each check, so info
	// stays nil; the answer is not_supported, not no_version_check.
	t.Run("homebrew checker stored", func(t *testing.T) {
		ref := &versionCheckerRef{}
		ch := make(chan struct{}, 1)
		r := &upgradeRequester{state: upgrade.NewHotUpgradeStateHolder(), latest: ref.LatestInfo, homebrew: ref.IsHomebrew, current: "v2.339.0-dev", requests: ch}
		if got := r.RequestUpgrade(); got != noCheck {
			t.Errorf("before Store: RequestUpgrade() = %+v, want %+v", got, noCheck)
		}
		ref.Store(&fakeHomebrewChecker{})
		want := gateway.UpgradeRequest{Result: gateway.UpgradeRequestNotSupported, CurrentVersion: "v2.339.0-dev"}
		if got := r.RequestUpgrade(); got != want {
			t.Errorf("after Store: RequestUpgrade() = %+v, want %+v", got, want)
		}
		if n := len(ch); n != 0 {
			t.Errorf("channel holds %d value(s), want 0", n)
		}
		if r.claimed.Load() {
			t.Error("claimed = true, want false")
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
				case gateway.UpgradeRequestNoVersionCheck, gateway.UpgradeRequestAccepted, gateway.UpgradeRequestBusy:
				default:
					t.Errorf("Result = %q, want no_version_check, accepted or busy", got)
					return
				}
			}
		}()
		wg.Wait()
		select { // drain a request the reader may have queued
		case <-ch:
		default:
		}
		r.Release() // GH-7120: the end of the pass of that request
		want := gateway.UpgradeRequest{Result: gateway.UpgradeRequestAccepted, CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0"}
		if got := r.RequestUpgrade(); got != want {
			t.Errorf("after both goroutines: RequestUpgrade() = %+v, want %+v", got, want)
		}
	})
}

// fakeHomebrewChecker is the checker of a Homebrew install: it skips each
// version check, so it has no result.
type fakeHomebrewChecker struct{}

func (fakeHomebrewChecker) GetLatestInfo() *upgrade.VersionInfo { return nil }
func (fakeHomebrewChecker) IsHomebrew() bool                    { return true }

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

// fakeUpgradeSteps records the calls of the steps of runUpgradeRequest.
type fakeUpgradeSteps struct {
	info       *upgrade.VersionInfo
	decision   func() selfUpgradeDecision
	upgradeErr error

	upgrades  int
	resumes   int
	failures  int
	successes int
	msgs      []tea.Msg
	lines     []string
	log       bytes.Buffer
}

func (f *fakeUpgradeSteps) deps() upgradeRequestDeps {
	return upgradeRequestDeps{
		decide: func() (*upgrade.VersionInfo, selfUpgradeDecision) { return f.info, f.decision() },
		notify: func(msg tea.Msg, line string) {
			if msg != nil {
				f.msgs = append(f.msgs, msg)
			}
			if line != "" {
				f.lines = append(f.lines, line)
			}
		},
		upgrade: func(*upgrade.VersionInfo) error {
			f.upgrades++
			return f.upgradeErr
		},
		resume:         func() { f.resumes++ },
		reportFailure:  func(*upgrade.VersionInfo, error) { f.failures++ },
		observeSuccess: func() { f.successes++ },
		logger:         slog.New(slog.NewTextHandler(&f.log, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
}

// heldLines counts the log lines of the held text at level.
func (f *fakeUpgradeSteps) heldLines(level string) int {
	n := 0
	for _, l := range strings.Split(f.log.String(), "\n") {
		if strings.Contains(l, "level="+level) && strings.Contains(l, selfUpgradeHeldText) {
			n++
		}
	}
	return n
}

// countMsg counts the messages equal to want.
func (f *fakeUpgradeSteps) countMsg(want tea.Msg) int {
	n := 0
	for _, m := range f.msgs {
		if reflect.DeepEqual(m, want) {
			n++
		}
	}
	return n
}

// TestRunUpgradeRequest covers GH-7111: one pass of the upgrader goroutine for
// each arm. A held request stays pending, writes the Warn line one time, and
// sets the dashboard panel back to "available"; a hold from BeforeInstall is
// not a failure.
//
// mutation pins: remove the held arm -> the row "held" fails; call the
// failure report for ErrUpgradeHeld -> the row "upgrade step held" fails;
// clear the claim only at the end with no error (GH-7120) -> the row "no
// update" fails.
func TestRunUpgradeRequest(t *testing.T) {
	newer := &upgrade.VersionInfo{
		Current:       "v2.339.0",
		Latest:        "v2.340.0",
		LatestRelease: &upgrade.Release{TagName: "v2.340.0"},
		UpdateAvail:   true,
	}
	proceed := func() selfUpgradeDecision { return selfUpgradeProceed }
	available := dashboard.NotifyUpdateAvailable(newer.Current, newer.Latest, newer.ReleaseNotes)()

	tests := []struct {
		name          string
		info          *upgrade.VersionInfo
		decision      func() selfUpgradeDecision
		upgradeErr    error
		startPending  bool
		passes        int
		wantPending   bool
		wantUpgrades  int
		wantResumes   int
		wantFailures  int
		wantSuccesses int
		wantWarn      int
		wantDebug     int
		wantAvailable int
	}{
		{
			name:         "no update",
			info:         &upgrade.VersionInfo{Current: "v2.340.0", Latest: "v2.340.0"},
			decision:     func() selfUpgradeDecision { return selfUpgradeNoUpdate },
			startPending: true,
			passes:       1,
		},
		{
			name:          "held",
			info:          newer,
			decision:      func() selfUpgradeDecision { return selfUpgradeHeldByOperator },
			passes:        2,
			wantPending:   true,
			wantWarn:      1,
			wantDebug:     1,
			wantAvailable: 2,
		},
		{
			name:          "upgrade step held",
			info:          newer,
			decision:      proceed,
			upgradeErr:    fmt.Errorf("attempt: %w", upgrade.ErrUpgradeHeld),
			passes:        1,
			wantPending:   true,
			wantUpgrades:  1,
			wantResumes:   1,
			wantWarn:      1,
			wantAvailable: 1,
		},
		{
			name:         "another error",
			info:         newer,
			decision:     proceed,
			upgradeErr:   errors.New("download failed"),
			startPending: true,
			passes:       1,
			wantUpgrades: 1,
			wantResumes:  1,
			wantFailures: 1,
		},
		{
			name:         "upgrader not built",
			info:         newer,
			decision:     proceed,
			upgradeErr:   &upgraderInitError{err: errors.New("no binary path")},
			passes:       1,
			wantUpgrades: 1,
			wantResumes:  1,
		},
		{
			name:          "success",
			info:          newer,
			decision:      proceed,
			startPending:  true,
			passes:        1,
			wantUpgrades:  1,
			wantResumes:   1,
			wantSuccesses: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &fakeUpgradeSteps{info: tt.info, decision: tt.decision, upgradeErr: tt.upgradeErr}
			st := &upgradeRequestState{pending: tt.startPending}
			// GH-7120: each pass is the pass of an accepted control call;
			// its claim is clear after the pass.
			r := &upgradeRequester{}
			for i := 0; i < tt.passes; i++ {
				r.claimed.Store(true)
				d := f.deps()
				d.release = r.Release
				runUpgradeRequest(st, d)
				if r.claimed.Load() {
					t.Errorf("pass %d: claim still set after the pass", i+1)
				}
			}

			if st.pending != tt.wantPending {
				t.Errorf("pending = %v, want %v", st.pending, tt.wantPending)
			}
			if f.upgrades != tt.wantUpgrades {
				t.Errorf("upgrade step calls = %d, want %d", f.upgrades, tt.wantUpgrades)
			}
			if f.resumes != tt.wantResumes {
				t.Errorf("resume calls = %d, want %d", f.resumes, tt.wantResumes)
			}
			if f.failures != tt.wantFailures {
				t.Errorf("failure report calls = %d, want %d", f.failures, tt.wantFailures)
			}
			if f.successes != tt.wantSuccesses {
				t.Errorf("success calls = %d, want %d", f.successes, tt.wantSuccesses)
			}
			if got := f.heldLines("WARN"); got != tt.wantWarn {
				t.Errorf("held Warn lines = %d, want %d\n%s", got, tt.wantWarn, f.log.String())
			}
			if got := f.heldLines("DEBUG"); got != tt.wantDebug {
				t.Errorf("held Debug lines = %d, want %d\n%s", got, tt.wantDebug, f.log.String())
			}
			heldNotices := 0
			for _, l := range f.lines {
				if strings.Contains(l, selfUpgradeHeldText) {
					heldNotices++
				}
			}
			if heldNotices != tt.wantWarn {
				t.Errorf("held notice lines = %d, want %d (lines %q)", heldNotices, tt.wantWarn, f.lines)
			}
			if got := f.countMsg(available); got != tt.wantAvailable {
				t.Errorf("update available messages = %d, want %d", got, tt.wantAvailable)
			}
		})
	}
}

// TestUpgradePendingStartsAfterResume covers GH-7111: with
// upgrade.auto_hot_upgrade off no new request comes after the resume, so the
// ticker of upgradeRequestLoop runs a pending request once the operator owner
// is gone, and only then.
//
// mutation pin: remove the ticker pass -> the row "pending, operator gone"
// fails.
func TestUpgradePendingStartsAfterResume(t *testing.T) {
	newer := &upgrade.VersionInfo{
		Current:       "v2.339.0",
		Latest:        "v2.340.0",
		LatestRelease: &upgrade.Release{TagName: "v2.340.0"},
		UpdateAvail:   true,
	}
	cfg := &config.UpgradeConfig{AutoHotUpgrade: false, StaleReleaseThreshold: 3, MaxWait: upgrade.DefaultMaxWait}

	tests := []struct {
		name         string
		pending      bool
		owners       []string
		wantUpgrades int
		wantPending  bool
	}{
		{name: "pending, operator gone", pending: true, owners: []string{"usage-limit"}, wantUpgrades: 1},
		{name: "pending, operator still holds", pending: true, owners: []string{executor.AdmissionPauseOwnerOperator}, wantPending: true},
		{name: "not pending", owners: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			requests := make(chan struct{}, 1)
			// A version check with an update: auto upgrade off queues nothing.
			enqueueAutoUpgrade(cfg.AutoHotUpgrade, requests)
			if n := len(requests); n != 0 {
				t.Fatalf("auto upgrade off queued %d request(s), want 0", n)
			}

			owners := func() []string { return tt.owners }
			f := &fakeUpgradeSteps{info: newer, decision: func() selfUpgradeDecision { return decideSelfUpgrade(newer, owners) }}
			st := &upgradeRequestState{pending: tt.pending}
			tick := make(chan time.Time)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() {
				defer close(done)
				upgradeRequestLoop(ctx, requests, tick, owners, st, f.deps())
			}()

			// Two ticks on a channel with no buffer: the second send returns
			// only after the pass of the first one has ended.
			for i := 0; i < 2; i++ {
				select {
				case tick <- time.Now():
				case <-time.After(2 * time.Second):
					t.Fatal("the loop does not read the ticker")
				}
			}
			cancel()
			<-done

			if f.upgrades != tt.wantUpgrades {
				t.Errorf("upgrade step calls = %d, want %d", f.upgrades, tt.wantUpgrades)
			}
			if st.pending != tt.wantPending {
				t.Errorf("pending = %v, want %v", st.pending, tt.wantPending)
			}
		})
	}
}

// TestUpgradeHeldStaleRelease covers GH-7111: the stale release callback sends
// no alert and no notice while the operator pause holds the upgrade.
func TestUpgradeHeldStaleRelease(t *testing.T) {
	info := &upgrade.VersionInfo{Current: "v2.337.0", Latest: "v2.340.0", ReleasesBehind: 3}

	tests := []struct {
		name       string
		owners     []string
		noEngine   bool
		wantAlerts int
		wantLines  int
	}{
		{name: "held", owners: []string{executor.AdmissionPauseOwnerOperator}},
		{name: "held with the upgrade owner", owners: []string{executor.AdmissionPauseOwnerOperator, selfUpgradeAdmissionPauseOwner}},
		{name: "not held", owners: []string{"usage-limit"}, wantAlerts: 1, wantLines: 1},
		{name: "no pause", wantAlerts: 1, wantLines: 1},
		{name: "not held, no alerts engine", noEngine: true, wantLines: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var events []alerts.Event
			var lines []string
			alert := func(e alerts.Event) { events = append(events, e) }
			if tt.noEngine {
				alert = nil
			}
			handleStaleRelease(info, func() []string { return tt.owners }, func(l string) { lines = append(lines, l) }, alert)

			if len(events) != tt.wantAlerts {
				t.Errorf("alert events = %d, want %d", len(events), tt.wantAlerts)
			}
			if len(lines) != tt.wantLines {
				t.Errorf("notice lines = %d, want %d", len(lines), tt.wantLines)
			}
			for _, e := range events {
				if e.Metadata["check"] != "self_upgrade_stale" {
					t.Errorf("alert check = %q, want self_upgrade_stale", e.Metadata["check"])
				}
			}
		})
	}
}

// gh7114Newer is a version check answer with a new release.
func gh7114Newer() *upgrade.VersionInfo {
	return &upgrade.VersionInfo{
		Current:       "v2.339.0",
		Latest:        "v2.340.0",
		LatestRelease: &upgrade.Release{TagName: "v2.340.0"},
		UpdateAvail:   true,
	}
}

// gh7114Owners is a set of admission pause owners that the test changes while
// the loop goroutine reads it.
type gh7114Owners struct {
	mu     sync.Mutex
	owners []string
}

func (o *gh7114Owners) set(owners ...string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.owners = owners
}

func (o *gh7114Owners) get() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.owners...)
}

// gh7114RunLoop runs upgradeRequestLoop, the code path of the daemon, with
// unbuffered request and tick channels: each send returns only after the loop
// took it, and the next send only after the pass of the one before has ended.
// steps are run in order; each one sends to requests or tick.
func gh7114RunLoop(t *testing.T, owners func() []string, st *upgradeRequestState, d upgradeRequestDeps, steps ...func(requests chan<- struct{}, tick chan<- time.Time)) {
	t.Helper()
	requests := make(chan struct{})
	tick := make(chan time.Time)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		upgradeRequestLoop(ctx, requests, tick, owners, st, d)
	}()
	for _, step := range steps {
		step(requests, tick)
	}
	// One more tick with no effect for a state that is not pending: it
	// returns once the pass of the last step has ended.
	select {
	case tick <- time.Now():
	case <-time.After(2 * time.Second):
		t.Fatal("the loop does not read the ticker")
	}
	cancel()
	<-done
}

func gh7114Request(t *testing.T) func(chan<- struct{}, chan<- time.Time) {
	return func(requests chan<- struct{}, _ chan<- time.Time) {
		select {
		case requests <- struct{}{}:
		case <-time.After(2 * time.Second):
			t.Fatal("the loop does not read the requests")
		}
	}
}

func gh7114Tick(t *testing.T) func(chan<- struct{}, chan<- time.Time) {
	return func(_ chan<- struct{}, tick chan<- time.Time) {
		select {
		case tick <- time.Now():
		case <-time.After(2 * time.Second):
			t.Fatal("the loop does not read the ticker")
		}
	}
}

// TestGH7114HeldArmInDaemonLoop covers item 1 of GH-7114: a request that the
// daemon loop takes from upgradeRequestCh while the operator pause is in force
// never reaches the upgrade step (the hot upgrader). It drives
// upgradeRequestLoop, not only decideSelfUpgrade.
//
// mutation pin: delete the case selfUpgradeHeldByOperator arm of runUpgradeRequest -> this test fails
func TestGH7114HeldArmInDaemonLoop(t *testing.T) {
	newer := gh7114Newer()
	owners := &gh7114Owners{}
	owners.set(executor.AdmissionPauseOwnerOperator)
	f := &fakeUpgradeSteps{info: newer, decision: func() selfUpgradeDecision { return decideSelfUpgrade(newer, owners.get) }}
	st := &upgradeRequestState{}

	gh7114RunLoop(t, owners.get, st, f.deps(), gh7114Request(t))

	if f.upgrades != 0 {
		t.Errorf("upgrade step calls = %d, want 0: the held request reached the hot upgrader", f.upgrades)
	}
	if f.resumes != 0 {
		t.Errorf("resume calls = %d, want 0", f.resumes)
	}
	if !st.pending {
		t.Error("pending = false, want true: the held request must wait for the resume")
	}
}

// TestGH7114KeyURequestStartsAfterResumeWithAutoOff covers item 2 of GH-7114:
// with upgrade.auto_hot_upgrade off the version checker sends no request
// again, so a request of the dashboard key u that the loop holds must start
// after the resume with no new request.
//
// mutation pin: a held request with auto_hot_upgrade off is never sent again after the resume -> this test fails
func TestGH7114KeyURequestStartsAfterResumeWithAutoOff(t *testing.T) {
	newer := gh7114Newer()
	owners := &gh7114Owners{}
	owners.set(executor.AdmissionPauseOwnerOperator)
	f := &fakeUpgradeSteps{info: newer, decision: func() selfUpgradeDecision { return decideSelfUpgrade(newer, owners.get) }}
	st := &upgradeRequestState{}

	resume := func(chan<- struct{}, chan<- time.Time) {
		// The version checker with auto_hot_upgrade off queues nothing.
		ch := make(chan struct{}, 1)
		enqueueAutoUpgrade(false, ch)
		if n := len(ch); n != 0 {
			t.Fatalf("auto upgrade off queued %d request(s), want 0", n)
		}
		owners.set() // pilot_admission_resume
	}
	gh7114RunLoop(t, owners.get, st, f.deps(),
		gh7114Request(t), // key u while held
		gh7114Tick(t),    // still held: no start
		func(r chan<- struct{}, tk chan<- time.Time) {
			if f.upgrades != 0 {
				t.Fatalf("upgrade step calls before the resume = %d, want 0", f.upgrades)
			}
			resume(r, tk)
		},
		gh7114Tick(t), // the first check after the resume
	)

	if f.upgrades != 1 {
		t.Errorf("upgrade step calls after the resume = %d, want 1", f.upgrades)
	}
	if st.pending {
		t.Error("pending = true after the upgrade ran, want false")
	}
}

// TestGH7114OperatorPauseDuringDrainHoldsInstall covers item 3 of GH-7114: the
// loop reads the operator pause before the upgrade pauses admission; a pause
// that lands during the drain must still stop the install through the
// BeforeInstall hook, and the request stays pending with no failure report.
//
// mutation pin: an operator pause that lands during the drain does not stop the install -> this test fails
func TestGH7114OperatorPauseDuringDrainHoldsInstall(t *testing.T) {
	newer := gh7114Newer()
	owners := &gh7114Owners{}
	f := &fakeUpgradeSteps{info: newer, decision: func() selfUpgradeDecision { return decideSelfUpgrade(newer, owners.get) }}
	installs := 0
	d := f.deps()
	d.upgrade = func(*upgrade.VersionInfo) error {
		f.upgrades++
		// The drain: an operator pauses while the upgrade waits for the runs.
		owners.set(executor.AdmissionPauseOwnerOperator, selfUpgradeAdmissionPauseOwner)
		if err := upgradeBeforeInstall(owners.get)(); err != nil {
			return err
		}
		installs++
		return nil
	}
	st := &upgradeRequestState{}

	gh7114RunLoop(t, owners.get, st, d, gh7114Request(t))

	if f.upgrades != 1 {
		t.Fatalf("upgrade step calls = %d, want 1: the pause was not in force at the decision", f.upgrades)
	}
	if installs != 0 {
		t.Errorf("installs = %d, want 0: the pause set during the drain must hold the install", installs)
	}
	if !st.pending {
		t.Error("pending = false, want true")
	}
	if f.failures != 0 || f.successes != 0 {
		t.Errorf("failure reports = %d, successes = %d, want 0 and 0", f.failures, f.successes)
	}
	if got := f.heldLines("WARN"); got != 1 {
		t.Errorf("held Warn lines = %d, want 1\n%s", got, f.log.String())
	}

	// The hook itself: no owners function, another owner or no pause pass.
	for _, tt := range []struct {
		name   string
		owners func() []string
		want   error
	}{
		{name: "operator", owners: func() []string { return []string{executor.AdmissionPauseOwnerOperator} }, want: upgrade.ErrUpgradeHeld},
		{name: "upgrade owner only", owners: func() []string { return []string{selfUpgradeAdmissionPauseOwner} }},
		{name: "no pause", owners: func() []string { return nil }},
		{name: "no dispatcher", owners: nil},
	} {
		if err := upgradeBeforeInstall(tt.owners)(); !errors.Is(err, tt.want) || (tt.want == nil && err != nil) {
			t.Errorf("%s: upgradeBeforeInstall() = %v, want %v", tt.name, err, tt.want)
		}
	}
}

// TestGH7114DocsUpgradeResultsComma covers item 4 of GH-7114: in the docs row
// of pilot_upgrade_start each result entry is set off from the next one by a
// comma or by "or".
//
// mutation pin: drop the comma between the busy (409, …) entry and the no_update (409, …) entry -> this test fails
func TestGH7114DocsUpgradeResultsComma(t *testing.T) {
	body, err := os.ReadFile(filepath.Join("..", "..", "docs", "content", "features", "mcp-server.mdx"))
	if err != nil {
		t.Fatalf("read docs: %v", err)
	}
	var row string
	for _, l := range strings.Split(string(body), "\n") {
		if strings.HasPrefix(l, "| `pilot_upgrade_start` |") {
			row = l
			break
		}
	}
	if row == "" {
		t.Fatal("no table row for pilot_upgrade_start in mcp-server.mdx")
	}
	results := []string{"accepted", "busy", "no_update", "operator_pause", "no_version_check"} // GH-7120: no_version_check
	for i, r := range results[:len(results)-1] {
		open := "`" + r + "` ("
		start := strings.Index(row, open)
		if start < 0 {
			t.Fatalf("result %q not in the row", r)
		}
		// Find the closing parenthesis of the entry; its text has nested ones.
		depth, end := 0, -1
		for j := start + len(open) - 1; j < len(row); j++ {
			switch row[j] {
			case '(':
				depth++
			case ')':
				depth--
			}
			if depth == 0 {
				end = j
				break
			}
		}
		if end < 0 {
			t.Fatalf("entry %q has no closing parenthesis", r)
		}
		next := "`" + results[i+1] + "` ("
		rest := row[end+1:]
		if !strings.HasPrefix(rest, ", "+next) && !strings.HasPrefix(rest, " or "+next) {
			t.Errorf("after the %q entry: %q, want \", %s\" or \" or %s\"", r, rest[:min(len(rest), 40)], next, next)
		}
	}
}

// TestGH7114RealDispatcherOwnersHoldUpgrade covers item 5 of GH-7114: with a
// real executor.Dispatcher as the source of admissionOwnersRef, an operator
// pause holds the self-upgrade and its resume ends the hold.
//
// mutation pin: the real Dispatcher does not list operator in AdmissionStatus().Owners after PauseAdmissionFor(operator) -> this test fails
func TestGH7114RealDispatcherOwnersHoldUpgrade(t *testing.T) {
	newer := gh7114Newer()
	dispatcher := executor.NewDispatcher(nil, nil, nil)
	ref := &admissionOwnersRef{}
	ref.Store(dispatcher)

	if got := decideSelfUpgrade(newer, ref.Owners); got != selfUpgradeProceed {
		t.Fatalf("no pause: decideSelfUpgrade() = %d, want %d", got, selfUpgradeProceed)
	}
	dispatcher.PauseAdmissionFor(selfUpgradeAdmissionPauseOwner)
	if got := decideSelfUpgrade(newer, ref.Owners); got != selfUpgradeProceed {
		t.Errorf("upgrade owner only: decideSelfUpgrade() = %d, want %d", got, selfUpgradeProceed)
	}
	dispatcher.PauseAdmissionFor(executor.AdmissionPauseOwnerOperator)
	if got := ref.Owners(); !upgradeHeldByOperatorPause(got) {
		t.Errorf("owners after the operator pause = %v, want operator listed", got)
	}
	if got := decideSelfUpgrade(newer, ref.Owners); got != selfUpgradeHeldByOperator {
		t.Errorf("operator pause: decideSelfUpgrade() = %d, want %d", got, selfUpgradeHeldByOperator)
	}
	if err := upgradeBeforeInstall(ref.Owners)(); !errors.Is(err, upgrade.ErrUpgradeHeld) {
		t.Errorf("operator pause: upgradeBeforeInstall() = %v, want ErrUpgradeHeld", err)
	}
	dispatcher.ResumeAdmissionFor(executor.AdmissionPauseOwnerOperator)
	if got := decideSelfUpgrade(newer, ref.Owners); got != selfUpgradeProceed {
		t.Errorf("after the resume: decideSelfUpgrade() = %d, want %d", got, selfUpgradeProceed)
	}
}

// TestGH7114BusyBeforeOperatorPause covers item 6 of GH-7114: while an upgrade
// attempt is in progress the route answers busy, also with an operator pause
// in force; operator_pause would tell the caller the upgrade waits for
// pilot_admission_resume while the attempt goes on.
//
// mutation pin: check the operator pause before the busy phase check in RequestUpgrade -> this test fails
func TestGH7114BusyBeforeOperatorPause(t *testing.T) {
	newer := gh7114Newer()
	for _, phase := range []upgrade.HotUpgradePhase{
		upgrade.HotUpgradePhaseDraining,
		upgrade.HotUpgradePhaseWaiting,
		upgrade.HotUpgradePhaseInstalling,
		upgrade.HotUpgradePhaseAwaitingRestart,
	} {
		t.Run(string(phase), func(t *testing.T) {
			holder := upgrade.NewHotUpgradeStateHolder()
			holder.Set(upgrade.HotUpgradeState{Phase: phase})
			ch := make(chan struct{}, 1)
			r := &upgradeRequester{
				state:       holder,
				latest:      func() *upgrade.VersionInfo { return newer },
				pauseOwners: func() []string { return []string{executor.AdmissionPauseOwnerOperator, selfUpgradeAdmissionPauseOwner} },
				current:     "v2.339.0-dev",
				requests:    ch,
			}
			if got := r.RequestUpgrade().Result; got != gateway.UpgradeRequestBusy {
				t.Errorf("Result = %q, want %q", got, gateway.UpgradeRequestBusy)
			}
			if n := len(ch); n != 0 {
				t.Errorf("channel holds %d value(s), want 0", n)
			}
		})
	}
}

// TestGH7114HeldResetsDashboardPanel covers item 7 of GH-7114: the key u sets
// the panel to "upgrading"; a held request must set it back to "available"
// (NotifyUpdateAvailable as the last message), with no "upgrade complete"
// message, so the panel is not stuck until the next version check.
//
// mutation pin: the held branch sends no message that resets the dashboard panel -> this test fails
func TestGH7114HeldResetsDashboardPanel(t *testing.T) {
	newer := gh7114Newer()
	owners := &gh7114Owners{}
	owners.set(executor.AdmissionPauseOwnerOperator)
	f := &fakeUpgradeSteps{info: newer, decision: func() selfUpgradeDecision { return decideSelfUpgrade(newer, owners.get) }}
	st := &upgradeRequestState{}

	gh7114RunLoop(t, owners.get, st, f.deps(), gh7114Request(t))

	available := dashboard.NotifyUpdateAvailable(newer.Current, newer.Latest, newer.ReleaseNotes)()
	if len(f.msgs) == 0 {
		t.Fatal("the held request sent no dashboard message")
	}
	if last := f.msgs[len(f.msgs)-1]; !reflect.DeepEqual(last, available) {
		t.Errorf("last dashboard message = %#v, want the update available message %#v", last, available)
	}
	for _, m := range f.msgs {
		if reflect.TypeOf(m) == reflect.TypeOf(dashboard.NotifyUpgradeComplete(false, "")()) {
			t.Errorf("held request sent an upgrade complete message: %#v", m)
		}
	}
}
