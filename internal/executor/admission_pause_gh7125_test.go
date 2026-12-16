package executor

import (
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
)

// newAdmissionLogDispatcher returns a dispatcher with a fake pause clock whose
// log, Debug and up, goes to the returned buffer.
func newAdmissionLogDispatcher() (*Dispatcher, *syncBuffer) {
	d := NewDispatcher(nil, nil, nil)
	d.clock = newFakePauseClock(usageLimitTestNow)
	buf := &syncBuffer{}
	d.log = slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return d, buf
}

// logLinesWith returns the lines of log that hold text.
func logLinesWith(log, text string) []string {
	var lines []string
	for _, l := range strings.Split(log, "\n") {
		if strings.Contains(l, text) {
			lines = append(lines, l)
		}
	}
	return lines
}

// TestDispatcher_UsageLimitPauseReleaseLogLine: the release of the usage-limit
// pause says "resumed" only when no other owner holds admission (GH-7125).
func TestDispatcher_UsageLimitPauseReleaseLogLine(t *testing.T) {
	const resumed = "usage-limit admission pause elapsed, task admission resumed"
	const staysPaused = "usage-limit admission pause elapsed, admission stays paused"
	tests := []struct {
		name   string
		others []string
		want   string
		absent string
	}{
		{name: "alone", want: resumed, absent: staysPaused},
		{name: "with the operator owner", others: []string{AdmissionPauseOwnerOperator}, want: staysPaused, absent: resumed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, buf := newAdmissionLogDispatcher()
			for _, o := range tt.others {
				d.PauseAdmissionFor(o)
			}
			d.armUsageLimitPauseForTest()
			d.releaseUsageLimitPause(d.usageLimitGen)

			log := buf.String()
			lines := logLinesWith(log, tt.want)
			if len(lines) != 1 {
				t.Fatalf("lines with %q = %d, want 1:\n%s", tt.want, len(lines), log)
			}
			if !strings.Contains(lines[0], "level=INFO") {
				t.Fatalf("line is not an Info line:\n%s", lines[0])
			}
			if len(tt.others) > 0 && !strings.Contains(lines[0], "owners=") {
				t.Fatalf("stays-paused line has no owners:\n%s", lines[0])
			}
			if got := logLinesWith(log, tt.absent); len(got) != 0 {
				t.Fatalf("unexpected line %q:\n%s", tt.absent, log)
			}
		})
	}
}

// armUsageLimitPauseForTest arms the usage-limit owner as applyUsageLimit does,
// without a runner config.
func (d *Dispatcher) armUsageLimitPauseForTest() {
	d.usageLimitMu.Lock()
	defer d.usageLimitMu.Unlock()
	d.usageLimitGen++
	d.usageLimitResumeAt = usageLimitTestNow.Add(DefaultUsageLimitFallbackPause)
	d.PauseAdmissionFor(AdmissionPauseOwnerUsageLimit)
}

// TestDispatcher_BillingKeyReleaseLogLine: the two billing-key resume paths say
// "resumed" only when no other owner holds admission (GH-7125).
func TestDispatcher_BillingKeyReleaseLogLine(t *testing.T) {
	const resumed = "billing mode no longer api_key, task admission resumed"
	const staysPaused = "billing mode no longer api_key, admission stays paused"
	tests := []struct {
		name   string
		others []string
		want   string
		absent string
	}{
		{name: "alone", want: resumed, absent: staysPaused},
		{name: "with the operator owner", others: []string{AdmissionPauseOwnerOperator}, want: staysPaused, absent: resumed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d, buf := newAdmissionLogDispatcher()
			for _, o := range tt.others {
				d.PauseAdmissionFor(o)
			}
			d.armBillingKeyPause("GH-1", "/p", errors.New("no key"))
			d.releaseBillingKeyHold()

			log := buf.String()
			if got := logLinesWith(log, tt.want); len(got) != 1 {
				t.Fatalf("lines with %q = %d, want 1:\n%s", tt.want, len(got), log)
			}
			if got := logLinesWith(log, tt.absent); len(got) != 0 {
				t.Fatalf("unexpected line %q:\n%s", tt.absent, log)
			}
		})
	}
}

// TestDispatcher_BillingKeyArmReleaseRace: an arm and a release of the
// billing-key pause at the same moment never leave the owner in the set with
// the held flag false (GH-7125). Before the fix the release could run between
// the held flag and the pause call of the arm, and the late pause stuck.
func TestDispatcher_BillingKeyArmReleaseRace(t *testing.T) {
	d, _ := newAdmissionLogDispatcher()
	keyErr := errors.New("no key")
	for round := 0; round < 200; round++ {
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			d.armBillingKeyPause("GH-1", "/p", keyErr)
		}()
		go func() {
			defer wg.Done()
			<-start
			d.releaseBillingKeyHold()
		}()
		close(start)
		wg.Wait()

		d.billingMu.Lock()
		held := d.billingHeld
		d.billingMu.Unlock()
		owners := d.admissionPauseOwnerList()
		if !held && slices.Contains(owners, AdmissionPauseOwnerBillingKey) {
			t.Fatalf("round %d: held flag false but owners = %v", round, owners)
		}
	}
}
