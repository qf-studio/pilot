package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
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
// failure report for ErrUpgradeHeld -> the row "upgrade step held" fails.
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
			for i := 0; i < tt.passes; i++ {
				runUpgradeRequest(st, f.deps())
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
