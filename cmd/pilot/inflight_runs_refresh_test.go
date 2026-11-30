package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/autopilot"
	"github.com/qf-studio/pilot/internal/executor"
)

// fakeWorkerStatus is a Dispatcher.GetWorkerStatus stand-in whose answer
// the test can swap while the refresh loop reads it.
type fakeWorkerStatus struct {
	mu       sync.Mutex
	statuses map[string]executor.WorkerStatus
}

func (f *fakeWorkerStatus) set(statuses map[string]executor.WorkerStatus) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.statuses = statuses
}

func (f *fakeWorkerStatus) get() map[string]executor.WorkerStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]executor.WorkerStatus, len(f.statuses))
	for k, v := range f.statuses {
		out[k] = v
	}
	return out
}

// TestInflightRunsRefresh_CountsRunsByProject verifies GH-6830: the initial
// refresh counts the RunningTaskIDs of each worker under the last element of
// its project path; a worker with no run reports 0.
func TestInflightRunsRefresh_CountsRunsByProject(t *testing.T) {
	fake := &fakeWorkerStatus{}
	fake.set(map[string]executor.WorkerStatus{
		"/home/pilot/repos/busy": {ProjectPath: "/home/pilot/repos/busy", RunningTaskIDs: []string{"GH-1", "GH-2"}},
		"/home/pilot/repos/idle": {ProjectPath: "/home/pilot/repos/idle"},
	})
	metrics := autopilot.NewMetrics()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startInflightRunsRefresh(ctx, fake.get, metrics, time.Hour)

	got := metrics.Snapshot().ProjectInflightRuns
	if got["busy"] != 2 {
		t.Errorf("busy: expected 2 runs in flight, got %d (map %v)", got["busy"], got)
	}
	if n, ok := got["idle"]; ok && n != 0 {
		t.Errorf("idle: expected 0 or absent, got %d", n)
	}
	for label := range got {
		if label != "busy" && label != "idle" {
			t.Errorf("unexpected label %q (full path leaked?)", label)
		}
	}
}

// TestInflightRunsRefresh_SameLastElementIsSummed verifies that two project
// paths sharing a last element are summed under one label.
func TestInflightRunsRefresh_SameLastElementIsSummed(t *testing.T) {
	fake := &fakeWorkerStatus{}
	fake.set(map[string]executor.WorkerStatus{
		"/srv/a/pilot": {RunningTaskIDs: []string{"GH-1", "GH-2"}},
		"/srv/b/pilot": {RunningTaskIDs: []string{"GH-3"}},
	})
	metrics := autopilot.NewMetrics()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startInflightRunsRefresh(ctx, fake.get, metrics, time.Hour)

	got := metrics.Snapshot().ProjectInflightRuns
	if len(got) != 1 || got["pilot"] != 3 {
		t.Errorf("expected {pilot: 3}, got %v", got)
	}
}

// TestInflightRunsRefresh_ProjectGoesBackToZero verifies that a later tick
// replaces the whole map: a project whose worker drained and exited does not
// keep its old number.
func TestInflightRunsRefresh_ProjectGoesBackToZero(t *testing.T) {
	fake := &fakeWorkerStatus{}
	fake.set(map[string]executor.WorkerStatus{
		"/repos/alpha": {RunningTaskIDs: []string{"GH-1", "GH-2"}},
	})
	metrics := autopilot.NewMetrics()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	const tick = 10 * time.Millisecond
	startInflightRunsRefresh(ctx, fake.get, metrics, tick)

	if got := metrics.Snapshot().ProjectInflightRuns["alpha"]; got != 2 {
		t.Fatalf("expected alpha 2 right after start, got %d", got)
	}

	// The runs ended and the worker exited: GetWorkerStatus no longer
	// lists the project at all.
	fake.set(map[string]executor.WorkerStatus{})

	deadline := time.After(2 * time.Second)
	for {
		if metrics.Snapshot().ProjectInflightRuns["alpha"] == 0 {
			return
		}
		select {
		case <-deadline:
			t.Fatalf("timed out waiting for alpha to go back to 0, last map %v", metrics.Snapshot().ProjectInflightRuns)
		case <-time.After(tick):
		}
	}
}
