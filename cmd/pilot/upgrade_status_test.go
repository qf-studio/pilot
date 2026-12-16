package main

import (
	"bytes"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/gateway"
	"github.com/qf-studio/pilot/internal/memory"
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

// TestRunsInProgressAdapter covers GH-7142: the source of runs_in_progress
// is the larger of the running rows of the store (each row, each project) and
// the ids in the workers of the dispatcher; a nil part gives 0.
func TestRunsInProgressAdapter(t *testing.T) {
	tests := []struct {
		name    string
		rows    []*memory.Execution // nil with noStore: no store part
		noStore bool
		workers []string // nil with noWorkers: no dispatcher part
		noWork  bool
		want    int
	}{
		{name: "nil parts", noStore: true, noWork: true, want: 0},
		{name: "no row and no worker", want: 0},
		{
			name: "a running row that no worker has (chat)",
			rows: []*memory.Execution{{ID: "e1", TaskID: "chat-1", ProjectPath: "/p", Status: "running"}},
			want: 1,
		},
		{
			name: "two rows with one task id",
			rows: []*memory.Execution{
				{ID: "e1", TaskID: "GH-1", ProjectPath: "/p1", Status: "running"},
				{ID: "e2", TaskID: "GH-1", ProjectPath: "/p2", Status: "running"},
			},
			workers: []string{"GH-1"},
			want:    2,
		},
		{
			name:    "a store count of 1 with three worker ids",
			rows:    []*memory.Execution{{ID: "e1", TaskID: "GH-1", ProjectPath: "/p", Status: "running"}},
			workers: []string{"GH-1", "GH-2", "GH-3"},
			want:    3,
		},
		{name: "a nil store with two worker ids", noStore: true, workers: []string{"GH-1", "GH-2"}, want: 2},
		{
			name:   "a nil dispatcher with a running row",
			rows:   []*memory.Execution{{ID: "e1", TaskID: "GH-1", ProjectPath: "/p", Status: "running"}},
			noWork: true,
			want:   1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// The type holds no monitor: the adapter is built from the two
			// parts alone, so it cannot call ReconcileDeadOwners.
			a := &runsInProgressAdapter{}
			if !tt.noStore {
				store, err := memory.NewStore(t.TempDir())
				if err != nil {
					t.Fatalf("NewStore: %v", err)
				}
				t.Cleanup(func() { _ = store.Close() })
				for _, e := range tt.rows {
					if err := store.SaveExecution(e); err != nil {
						t.Fatalf("SaveExecution(%s): %v", e.ID, err)
					}
				}
				a.store = store
			}
			if !tt.noWork {
				a.dispatcher = &fakeWorkerIDs{ids: tt.workers}
			}
			if got := a.RunsInProgress(); got != tt.want {
				t.Fatalf("RunsInProgress() = %d, want %d", got, tt.want)
			}
		})
	}
}

// TestRunsInProgressAdapter_StoreReadError covers GH-7142: a closed store
// gives the worker number, and two calls within a minute write one Warn line.
func TestRunsInProgressAdapter_StoreReadError(t *testing.T) {
	store, err := memory.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	var buf bytes.Buffer
	a := &runsInProgressAdapter{
		store:      store,
		dispatcher: &fakeWorkerIDs{ids: []string{"GH-1", "GH-2"}},
		logger:     slog.New(slog.NewTextHandler(&buf, nil)),
	}
	for i := 0; i < 2; i++ {
		if got := a.RunsInProgress(); got != 2 {
			t.Fatalf("call %d: RunsInProgress() = %d, want 2", i+1, got)
		}
	}
	if n := strings.Count(buf.String(), "status: cannot count the running rows"); n != 1 {
		t.Fatalf("Warn lines = %d, want 1; log:\n%s", n, buf.String())
	}
	if !strings.Contains(buf.String(), "level=WARN") {
		t.Fatalf("log line is not Warn: %s", buf.String())
	}
}

// TestRunsInProgressAdapter_WarnOncePerMinute covers GH-7142: the Warn line
// of a read error comes again only after a minute, also for calls at the same
// moment.
func TestRunsInProgressAdapter_WarnOncePerMinute(t *testing.T) {
	store, err := memory.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	var (
		buf    syncBuffer
		clock  = time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
		clockM sync.Mutex
	)
	a := &runsInProgressAdapter{
		store:  store,
		logger: slog.New(slog.NewTextHandler(&buf, nil)),
		now: func() time.Time {
			clockM.Lock()
			defer clockM.Unlock()
			return clock
		},
	}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = a.RunsInProgress()
		}()
	}
	wg.Wait()
	if n := strings.Count(buf.String(), "status: cannot count the running rows"); n != 1 {
		t.Fatalf("after calls at one moment: Warn lines = %d, want 1", n)
	}
	clockM.Lock()
	clock = clock.Add(time.Minute)
	clockM.Unlock()
	_ = a.RunsInProgress()
	if n := strings.Count(buf.String(), "status: cannot count the running rows"); n != 2 {
		t.Fatalf("after one minute: Warn lines = %d, want 2", n)
	}
}

// syncBuffer is a bytes.Buffer safe for writes from many goroutines.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestNewRunsInProgressAdapter_NilParts covers GH-7142: a nil store or a nil
// dispatcher of a mode is not stored as a typed nil, so it gives 0 and is
// never called.
func TestNewRunsInProgressAdapter_NilParts(t *testing.T) {
	a := newRunsInProgressAdapter(nil, nil)
	if a.store != nil || a.dispatcher != nil {
		t.Fatalf("newRunsInProgressAdapter(nil, nil) stored a part: store=%v dispatcher=%v", a.store, a.dispatcher)
	}
	if got := a.RunsInProgress(); got != 0 {
		t.Fatalf("RunsInProgress() = %d, want 0", got)
	}
}
