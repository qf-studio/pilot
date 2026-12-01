package autopilot

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/testutil"
	"github.com/qf-studio/studio-sdk/sdk/integrations/github"
)

// GH-6862: a required summary job (needs: on every other job) gets its
// check-run some seconds after the last job completes. In that gap every
// check-run is complete and the required name is absent; the mismatch
// verdict must wait the grace time before it fails the pull request.

const mismatchGraceTestWait = 60 * time.Second

// mismatchGraceFixture serves per-SHA check-runs from a map the test can
// change between polls, and drives the monitor's clock by hand.
type mismatchGraceFixture struct {
	t       *testing.T
	monitor *CIMonitor

	mu   sync.Mutex
	runs map[string][]github.CheckRun
	now  time.Time
}

func newMismatchGraceFixture(t *testing.T) *mismatchGraceFixture {
	t.Helper()
	f := &mismatchGraceFixture{
		t:    t,
		runs: make(map[string][]github.CheckRun),
		now:  time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC),
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		const prefix = "/repos/owner/repo/commits/"
		if strings.HasPrefix(r.URL.Path, prefix) && strings.HasSuffix(r.URL.Path, "/check-runs") {
			sha := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, prefix), "/check-runs")
			f.mu.Lock()
			runs := f.runs[sha]
			f.mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(github.CheckRunsResponse{TotalCount: len(runs), CheckRuns: runs})
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(server.Close)

	cfg := DefaultConfig()
	cfg.CIChecks = &CIChecksConfig{
		Mode:                 "manual",
		Required:             []string{"summary"},
		DiscoveryGracePeriod: mismatchGraceTestWait,
	}
	f.monitor = NewCIMonitor(github.NewClientWithBaseURL(testutil.FakeGitHubToken, server.URL), "owner", "repo", cfg)
	f.monitor.now = func() time.Time {
		f.mu.Lock()
		defer f.mu.Unlock()
		return f.now
	}
	if f.monitor.mismatchGrace != mismatchGraceTestWait {
		t.Fatalf("mismatchGrace = %s, want the DiscoveryGracePeriod %s", f.monitor.mismatchGrace, mismatchGraceTestWait)
	}
	return f
}

// jobsDone: every job completed green, the summary check-run not yet created.
func (f *mismatchGraceFixture) jobsDone(sha string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[sha] = []github.CheckRun{
		{Name: "build", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
		{Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
	}
}

// summaryPassed: the summary check-run arrived and passed.
func (f *mismatchGraceFixture) summaryPassed(sha string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[sha] = []github.CheckRun{
		{Name: "build", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
		{Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
		{Name: "summary", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
	}
}

// jobRerunning: a re-run put one job back in progress, the summary
// check-run still not created.
func (f *mismatchGraceFixture) jobRerunning(sha string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[sha] = []github.CheckRun{
		{Name: "build", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
		{Name: "test", Status: github.CheckRunInProgress},
	}
}

// unlistedFailed: a job outside the required list completed red, the
// summary check-run not yet created.
func (f *mismatchGraceFixture) unlistedFailed(sha string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.runs[sha] = []github.CheckRun{
		{Name: "build", Status: github.CheckRunCompleted, Conclusion: github.ConclusionSuccess},
		{Name: "test", Status: github.CheckRunCompleted, Conclusion: github.ConclusionFailure},
	}
}

func (f *mismatchGraceFixture) advance(d time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.now = f.now.Add(d)
}

func (f *mismatchGraceFixture) check(sha string, want CIStatus) {
	f.t.Helper()
	got, err := f.monitor.CheckCI(context.Background(), sha)
	if err != nil {
		f.t.Fatalf("CheckCI(%s) error = %v", sha, err)
	}
	if got != want {
		f.t.Fatalf("CheckCI(%s) = %s, want %s", sha, got, want)
	}
}

func (f *mismatchGraceFixture) hasRecord(sha string) bool {
	f.monitor.mu.RLock()
	defer f.monitor.mu.RUnlock()
	_, ok := f.monitor.mismatchFirstSeen[sha]
	return ok
}

func TestCIMonitor_MismatchGrace_FirstMismatchIsPending(t *testing.T) {
	f := newMismatchGraceFixture(t)
	f.jobsDone("sha1")

	f.check("sha1", CIPending)
	if !f.hasRecord("sha1") {
		t.Error("the first mismatch must record its time for the SHA")
	}
}

func TestCIMonitor_MismatchGrace_InsideWaitIsPending(t *testing.T) {
	f := newMismatchGraceFixture(t)
	f.jobsDone("sha1")

	f.check("sha1", CIPending)
	f.advance(mismatchGraceTestWait - time.Second)
	f.check("sha1", CIPending)
}

func TestCIMonitor_MismatchGrace_AfterWaitIsConfigMismatch(t *testing.T) {
	f := newMismatchGraceFixture(t)
	f.jobsDone("sha1")

	f.check("sha1", CIPending)
	f.advance(mismatchGraceTestWait)
	f.check("sha1", CIConfigMismatch)
}

func TestCIMonitor_MismatchGrace_LateSummaryPassesAndDropsRecord(t *testing.T) {
	f := newMismatchGraceFixture(t)
	f.jobsDone("sha1")

	f.check("sha1", CIPending)
	f.advance(5 * time.Second)
	f.summaryPassed("sha1")
	f.check("sha1", CISuccess)
	if f.hasRecord("sha1") {
		t.Error("the record of the SHA must be gone once the mismatch went away")
	}

	// A mismatch that comes back starts a new wait.
	f.jobsDone("sha1")
	f.advance(mismatchGraceTestWait)
	f.check("sha1", CIPending)
}

func TestCIMonitor_MismatchGrace_SecondSHAStartsItsOwnWait(t *testing.T) {
	f := newMismatchGraceFixture(t)
	f.jobsDone("sha1")

	f.check("sha1", CIPending)
	f.advance(mismatchGraceTestWait)
	f.check("sha1", CIConfigMismatch)

	f.jobsDone("sha2")
	f.check("sha2", CIPending)
}

func TestCIMonitor_MismatchGrace_ClearDiscoveryDropsRecord(t *testing.T) {
	f := newMismatchGraceFixture(t)
	f.jobsDone("sha1")

	f.check("sha1", CIPending)
	f.advance(mismatchGraceTestWait / 2)
	f.monitor.ClearDiscovery("sha1")
	if f.hasRecord("sha1") {
		t.Error("ClearDiscovery must remove the mismatch record of the SHA")
	}
	f.advance(mismatchGraceTestWait)
	f.check("sha1", CIPending)
}

func TestCIMonitor_MismatchGrace_ZeroWaitFailsAtOnce(t *testing.T) {
	f := newMismatchGraceFixture(t)
	f.monitor.mismatchGrace = 0
	f.jobsDone("sha1")

	f.check("sha1", CIConfigMismatch)
}

// mutation pin: the mismatch verdict Warn line carries no sha field -> this test fails
func TestCIMonitor_MismatchGrace_VerdictWarnCarriesSHA(t *testing.T) {
	f := newMismatchGraceFixture(t)
	var buf bytes.Buffer
	f.monitor.log = slog.New(slog.NewTextHandler(&buf, nil))
	const sha = "abcdef0123456789"
	f.jobsDone(sha)

	f.check(sha, CIPending)
	f.advance(mismatchGraceTestWait)
	f.check(sha, CIConfigMismatch)

	var waitLine, verdictLine string
	for _, line := range strings.Split(buf.String(), "\n") {
		switch {
		case strings.Contains(line, "waiting before the config mismatch verdict"):
			waitLine = line
		case strings.Contains(line, "required-checks config mismatch"):
			verdictLine = line
		}
	}
	want := "sha=" + ShortSHA(sha)
	if !strings.Contains(waitLine, want) {
		t.Fatalf("wait Info line = %q, want it to contain %q", waitLine, want)
	}
	if !strings.Contains(verdictLine, want) {
		t.Errorf("verdict Warn line = %q, want it to contain %q so it joins the wait line", verdictLine, want)
	}
}

// mutation pin: a SHA that reached CIConfigMismatch keeps its mismatchFirstSeen entry -> this test fails
func TestCIMonitor_MismatchGrace_VerdictDropsRecord(t *testing.T) {
	f := newMismatchGraceFixture(t)
	f.jobsDone("sha1")

	f.check("sha1", CIPending)
	f.advance(mismatchGraceTestWait)
	f.check("sha1", CIConfigMismatch)
	if f.hasRecord("sha1") {
		t.Error("the verdict must drop the mismatch record of the SHA; a failed head that never reaches ClearDiscovery would leak it")
	}
}

// mutation pin: the "no mismatch" branch keeps the mismatchFirstSeen entry -> this test fails
func TestCIMonitor_MismatchGrace_RerunStartsNewWait(t *testing.T) {
	f := newMismatchGraceFixture(t)
	f.jobsDone("sha1")

	f.check("sha1", CIPending)
	f.advance(mismatchGraceTestWait / 3)

	// A re-run puts a job back in progress: no mismatch on this poll.
	f.jobRerunning("sha1")
	f.check("sha1", CIPending)
	if f.hasRecord("sha1") {
		t.Fatal("a poll without a mismatch must drop the mismatch record of the SHA")
	}

	// The mismatch comes back: the wait starts again from here.
	f.jobsDone("sha1")
	f.check("sha1", CIPending)
	f.advance(mismatchGraceTestWait - time.Second)
	// More than the wait since the first mismatch, less since the second.
	f.check("sha1", CIPending)
}

// mutation pin: the unlisted-failure return keeps the mismatchFirstSeen entry -> this test fails
func TestCIMonitor_MismatchGrace_UnlistedFailureDropsRecord(t *testing.T) {
	f := newMismatchGraceFixture(t)
	f.jobsDone("sha1")

	f.check("sha1", CIPending)
	if !f.hasRecord("sha1") {
		t.Fatal("the first mismatch must record its time for the SHA")
	}

	f.advance(5 * time.Second)
	f.unlistedFailed("sha1")
	f.check("sha1", CIFailure)
	if f.hasRecord("sha1") {
		t.Error("a failed check outside the required list must drop the mismatch record of the SHA")
	}
}
