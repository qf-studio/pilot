package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	sdkcore "github.com/qf-studio/studio-sdk/sdk/core"
	githubSDK "github.com/qf-studio/studio-sdk/sdk/integrations/github"

	"github.com/qf-studio/pilot/internal/adapters/github"
	"github.com/qf-studio/pilot/internal/config"
	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/memory"
	"github.com/qf-studio/pilot/internal/testutil"
)

// GH-5072 (PR#5064 residual): the GH-5056 needs-human admission backstop
// holds the park, but the parked issue stays a hot candidate on the SDK
// poller's side — the studio-sdk bridge drops Skipped/SkipReason converting
// core.IssueResult -> github.IssueResult, so the vendor poller reads the
// skip as "failed without PR" and unmarks the issue, re-entering
// handleGithubIssueEventSDK every poll tick. This file covers the host-side
// fix: arming the shared repick backoff on the needs-human skip so a
// same-window re-pick is caught before repeating the GH-4050 issue fetch,
// spec-guard, and pilot-in-progress label/comment writes.

// TestHandleGithubIssueEventSDK_NeedsHumanArmsAndSuppressesRepickBackoff is
// the primary GH-5072 regression: two consecutive dispatches of a
// needs-human-labeled issue must (1) skip on both calls with the same
// Skipped/SkipReason contract GH-5056 established, and (2) arm the shared
// repick backoff on the first call so the second call is caught by the
// allow() gate. GH-7188: the park sets the wait and leaves the claim-lost
// count at 0.
func TestHandleGithubIssueEventSDK_NeedsHumanArmsAndSuppressesRepickBackoff(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "pilot-test-gh5072-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	store, err := memory.NewStore(tmpDir)
	if err != nil {
		t.Fatalf("memory.NewStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	dispatcher := executor.NewDispatcher(store, executor.NewRunner(), nil)
	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("dispatcher.Start: %v", err)
	}
	t.Cleanup(dispatcher.Stop)

	const taskID = "GH-5072"
	const projectPath = "/nonexistent-gh5072-project"
	backoffKey := repickBackoffKey(projectPath, taskID)
	t.Cleanup(func() { repickBackoff.recordSuccess(backoffKey) })

	ev := sdkcore.IssueEvent{
		SequenceID: taskID,
		IssueID:    "5072",
		Title:      "needs-human parked issue",
		Labels:     []string{"pilot", "pilot-needs-human"},
	}

	// First dispatch: not yet gated by backoff (fresh key) — falls through to
	// the GH-5056 needs-human check, skips, and arms the backoff.
	if !repickBackoff.allow(backoffKey) {
		t.Fatal("precondition: backoff must be unarmed before the first dispatch")
	}
	result1, err := handleGithubIssueEventSDK(context.Background(), nil, ev, projectPath, "", dispatcher, nil, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("first call: handleGithubIssueEventSDK() error = %v, want nil", err)
	}
	if result1 == nil || !result1.Skipped {
		t.Fatalf("first call: handleGithubIssueEventSDK() = %+v, want Skipped=true", result1)
	}
	if result1.SkipReason != "needs_human" {
		t.Errorf("first call: SkipReason = %q, want %q", result1.SkipReason, "needs_human")
	}
	if repickBackoff.allow(backoffKey) {
		t.Fatal("expected the repick backoff to be armed after the first needs-human skip")
	}
	claimLostDrops, found, err := dispatcher.ClaimLostDropCount(backoffKey)
	if err != nil {
		t.Fatalf("ClaimLostDropCount: %v", err)
	}
	if !found || claimLostDrops != 0 {
		t.Errorf("after first call: claim-lost drops = %d (found=%v), want 0 in a persisted row", claimLostDrops, found)
	}
	remaining, _, _, _ := repickBackoff.gateDetail(backoffKey)
	if remaining < repickBackoffTopWait-time.Minute || remaining > repickBackoffTopWait {
		t.Errorf("after first call: wait = %v, want the top wait %v", remaining, repickBackoffTopWait)
	}

	// Second dispatch (simulating the next ~30s poll tick, still labeled
	// needs-human): must be thrown out by the backoff pre-check before it
	// even re-evaluates the needs-human label.
	result2, err := handleGithubIssueEventSDK(context.Background(), nil, ev, projectPath, "", dispatcher, nil, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("second call: handleGithubIssueEventSDK() error = %v, want nil", err)
	}
	if result2 == nil || !result2.Skipped {
		t.Fatalf("second call: handleGithubIssueEventSDK() = %+v, want Skipped=true", result2)
	}
	if result2.SkipReason != "needs_human" {
		t.Errorf("second call: SkipReason = %q, want %q", result2.SkipReason, "needs_human")
	}
	claimLostDrops2, found2, err := dispatcher.ClaimLostDropCount(backoffKey)
	if err != nil {
		t.Fatalf("ClaimLostDropCount (after second call): %v", err)
	}
	if !found2 || claimLostDrops2 != 0 {
		t.Errorf("after second call: claim-lost drops = %d (found=%v), want still 0", claimLostDrops2, found2)
	}

	// Neither call may have created an execution row or an active dispatch —
	// the needs-human skip itself is unchanged (GH-5056 contract).
	exec, err := store.GetLatestExecutionByTaskID(taskID, projectPath)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("GetLatestExecutionByTaskID: %v", err)
	}
	if exec != nil {
		t.Errorf("expected no task row created for a pilot-needs-human labeled issue, got %+v", exec)
	}
	if dispatcher.IsActive(taskID, projectPath) {
		t.Error("expected the needs-human labeled issue to never become an active dispatch")
	}
}

// TestHandleGithubIssueEventSDK_NeedsHumanBackoffExpiresAndReadmits covers
// the GH-5072 acceptance criterion that the park is not permanent: once the
// label is removed AND the backoff window has elapsed, the issue must be
// re-evaluated on its own merits rather than shadow-parked forever by the
// backoff this fix introduces.
func TestHandleGithubIssueEventSDK_NeedsHumanBackoffExpiresAndReadmits(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "pilot-test-gh5072-expiry-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })

	store, err := memory.NewStore(tmpDir)
	if err != nil {
		t.Fatalf("memory.NewStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	dispatcher := executor.NewDispatcher(store, executor.NewRunner(), nil)
	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("dispatcher.Start: %v", err)
	}
	t.Cleanup(dispatcher.Stop)

	const taskID = "GH-5072-EXPIRY"
	const projectPath = "/nonexistent-gh5072-expiry-project"
	backoffKey := repickBackoffKey(projectPath, taskID)
	t.Cleanup(func() { repickBackoff.recordSuccess(backoffKey) })

	needsHumanEv := sdkcore.IssueEvent{
		SequenceID: taskID,
		IssueID:    "50720",
		Title:      "needs-human parked issue",
		Labels:     []string{"pilot", "pilot-needs-human"},
	}

	// Park it: arms the backoff.
	result, err := handleGithubIssueEventSDK(context.Background(), nil, needsHumanEv, projectPath, "", dispatcher, nil, nil, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("park call: handleGithubIssueEventSDK() error = %v, want nil", err)
	}
	if result == nil || !result.Skipped || result.SkipReason != "needs_human" {
		t.Fatalf("park call: handleGithubIssueEventSDK() = %+v, want Skipped=true SkipReason=needs_human", result)
	}
	if repickBackoff.allow(backoffKey) {
		t.Fatal("expected the backoff to be armed immediately after the needs-human skip")
	}

	// Simulate the backoff window elapsing (mirrors the existing repick
	// backoff test idiom — handler_common_test.go directly manipulates
	// repickBackoff.entries for the same reason: waiting out a real 30s
	// window would make this test slow and flaky).
	repickBackoff.mu.Lock()
	if e, ok := repickBackoff.entries[backoffKey]; ok {
		e.nextAllowedAt = time.Now().Add(-time.Second)
	} else {
		t.Fatal("expected an in-memory backoff entry for the armed key")
	}
	repickBackoff.mu.Unlock()

	if !repickBackoff.allow(backoffKey) {
		t.Fatal("expected the backoff window to have elapsed")
	}

	// Label removed + window elapsed: the needs-human check no longer fires,
	// and the backoff pre-check no longer gates — the issue proceeds past
	// both GH-5072 checks into normal admission. With no real project
	// directory behind projectPath, the dispatcher genuinely attempts and
	// fails the dispatch (preflight git_clean check) rather than being
	// declined at an admission gate — that failure mode is exactly the
	// proof this test wants: a non-ErrDispatchGated error means the task
	// was NOT shadow-parked by the GH-5072 backoff, it was actually admitted
	// and picked up (mirrors TestHandleIssueGeneric_RepickDoesNotClearBackoff's
	// use of a nonexistent projectPath to exercise real admission cheaply).
	admittedEv := sdkcore.IssueEvent{
		SequenceID: taskID,
		IssueID:    "50720",
		Title:      "no longer needs a human",
		Labels:     []string{"pilot"},
	}
	result2, err := handleGithubIssueEventSDK(context.Background(), &config.Config{}, admittedEv, projectPath, "", dispatcher, nil, nil, nil, nil, nil, nil)
	if result2 != nil && result2.Skipped && result2.SkipReason == "needs_human" {
		t.Errorf("readmit call: still shadow-parked as needs_human after label removal + backoff expiry: %+v", result2)
	}
	if errors.Is(err, executor.ErrDispatchGated) {
		t.Errorf("readmit call: still dispatch-gated after label removal + backoff expiry: %v", err)
	}
	if repickBackoff.allow(backoffKey) == false {
		t.Error("readmit call: expected the backoff pre-check itself to have allowed this attempt (window had elapsed)")
	}
}

// GH-5849: the SDK poller blocks on its concurrency semaphore AFTER it marks an
// issue processed, so the pre-wait ev snapshot can be minutes stale by the time
// handleGithubIssueEventSDK runs. The handler re-checks the live issue and
// skips (arming the same backoff as the needs-human park, since the
// bridge drops Skipped and the poller unmarks for retry) instead of running it.
func TestHandleGithubIssueEventSDK_LiveLabelsGate(t *testing.T) {
	const (
		owner = "acme"
		repo  = "widgets"
	)
	cases := []struct {
		name       string
		liveState  string
		liveLabels []string
		cfgLabel   string // config pilot_label; "" => "pilot"
		fetchErr   bool
		wantReason string // "" => must not be skipped by the live gate
	}{
		{name: "live issue closed", liveState: "closed", liveLabels: []string{"pilot"}, wantReason: skipReasonIssueClosed},
		{name: "trigger label removed", liveState: "open", liveLabels: []string{"bug"}, wantReason: skipReasonTriggerLabelRemoved},
		{name: "pilot-blocked added", liveState: "open", liveLabels: []string{"pilot", "pilot-blocked"}, wantReason: skipReasonPilotBlocked},
		{name: "pilot-needs-clarification added", liveState: "open", liveLabels: []string{"pilot", "pilot-needs-clarification"}, wantReason: skipReasonNeedsClarification},
		{name: "pilot-needs-human added", liveState: "open", liveLabels: []string{"pilot", "pilot-needs-human"}, wantReason: skipReasonNeedsHuman},
		{name: "trigger label case differs from config is admitted", liveState: "open", liveLabels: []string{"pilot"}, cfgLabel: "Pilot"},
		{name: "needs-human label case differs is still skipped", liveState: "open", liveLabels: []string{"pilot", "Pilot-Needs-Human"}, wantReason: skipReasonNeedsHuman},
		{name: "fetch error proceeds with ev.Labels", fetchErr: true},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var writes []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					mu.Lock()
					writes = append(writes, r.Method+" "+r.URL.Path)
					mu.Unlock()
					_, _ = w.Write([]byte(`{}`))
					return
				}
				if tc.fetchErr {
					http.Error(w, `{"message":"boom"}`, http.StatusInternalServerError)
					return
				}
				type label struct {
					Name string `json:"name"`
				}
				labels := make([]label, 0, len(tc.liveLabels))
				for _, l := range tc.liveLabels {
					labels = append(labels, label{Name: l})
				}
				if err := json.NewEncoder(w).Encode(map[string]any{
					"number": 58490 + i,
					"title":  "stale snapshot",
					"body":   "body",
					"state":  tc.liveState,
					"labels": labels,
					"user":   map[string]string{"login": "someone"},
				}); err != nil {
					t.Errorf("encode issue: %v", err)
				}
			}))
			t.Cleanup(srv.Close)

			prev := githubTaskClientOpts
			githubTaskClientOpts = []githubSDK.ClientOption{githubSDK.WithClientBaseURL(srv.URL)}
			t.Cleanup(func() { githubTaskClientOpts = prev })

			tmpDir := t.TempDir()
			store, err := memory.NewStore(tmpDir)
			if err != nil {
				t.Fatalf("memory.NewStore: %v", err)
			}
			t.Cleanup(func() { _ = store.Close() })
			dispatcher := executor.NewDispatcher(store, executor.NewRunner(), nil)
			if err := dispatcher.Start(context.Background()); err != nil {
				t.Fatalf("dispatcher.Start: %v", err)
			}
			t.Cleanup(dispatcher.Stop)

			taskID := fmt.Sprintf("GH-%d", 58490+i)
			projectPath := "/nonexistent-gh5849-project"
			backoffKey := repickBackoffKey(projectPath, taskID)
			t.Cleanup(func() { repickBackoff.recordSuccess(backoffKey) })

			pilotLabel := tc.cfgLabel
			if pilotLabel == "" {
				pilotLabel = "pilot"
			}
			cfg := &config.Config{Adapters: &config.AdaptersConfig{GitHub: &github.Config{
				Token:      testutil.FakeGitHubToken,
				PilotLabel: pilotLabel,
			}}}
			// ev is the pre-wait snapshot: still carries the trigger label.
			// pilot-skip-spec-check keeps the fetch-error case past the spec
			// guard so it reaches dispatch.
			ev := sdkcore.IssueEvent{
				SequenceID: taskID,
				IssueID:    strconv.Itoa(58490 + i),
				Title:      "stale snapshot",
				Labels:     []string{"pilot", "pilot-skip-spec-check"},
			}

			result, err := handleGithubIssueEventSDK(context.Background(), cfg, ev, projectPath, owner+"/"+repo, dispatcher, nil, nil, nil, nil, nil, nil)

			if tc.wantReason == "" {
				if result != nil && result.Skipped {
					switch result.SkipReason {
					case skipReasonIssueClosed, skipReasonTriggerLabelRemoved, skipReasonPilotBlocked, skipReasonNeedsClarification, skipReasonNeedsHuman:
						t.Fatalf("case must pass the live gate, got live-gate skip: %+v (err=%v)", result, err)
					}
				}
				return
			}

			if err != nil {
				t.Fatalf("handleGithubIssueEventSDK() error = %v, want nil", err)
			}
			if result == nil || result.Success || !result.Skipped || result.SkipReason != tc.wantReason {
				t.Fatalf("result = %+v, want Success=false Skipped=true SkipReason=%q", result, tc.wantReason)
			}
			mu.Lock()
			gotWrites := append([]string(nil), writes...)
			mu.Unlock()
			if len(gotWrites) != 0 {
				t.Errorf("skip must write no label and no comment, got %v", gotWrites)
			}
			if repickBackoff.allow(backoffKey) {
				t.Error("expected the repick backoff to be armed by the skip")
			}
			drops, found, err := dispatcher.ClaimLostDropCount(backoffKey)
			if err != nil {
				t.Fatalf("ClaimLostDropCount: %v", err)
			}
			if !found || drops != 0 {
				t.Errorf("claim-lost drops = %d (found=%v), want 0 in a persisted row", drops, found)
			}
		})
	}
}

// TestHandleGithubIssueEventSDK_NeedsHumanParkNeverReachesStop is the GH-7188
// regression: a ticket parked with pilot-needs-human for many windows must
// stay at a claim-lost count of 0, so that one refused dispatch after a person
// starts it again does not fire the stop.
func TestHandleGithubIssueEventSDK_NeedsHumanParkNeverReachesStop(t *testing.T) {
	dispatcher, _ := newOpenPRTestDispatcher(t)

	const taskID = "GH-71880"
	const projectPath = "/nonexistent-gh7188-project"
	backoffKey := repickBackoffKey(projectPath, taskID)
	t.Cleanup(func() { repickBackoff.recordSuccess(backoffKey) })

	ev := sdkcore.IssueEvent{
		SequenceID: taskID,
		IssueID:    "71880",
		Title:      "needs-human parked issue",
		Labels:     []string{"pilot", "pilot-needs-human"},
	}
	for i := 0; i <= terminalDropPilotStripThreshold; i++ {
		result, err := handleGithubIssueEventSDK(context.Background(), nil, ev, projectPath, "", dispatcher, nil, nil, nil, nil, nil, nil)
		if err != nil {
			t.Fatalf("park %d: error = %v, want nil", i+1, err)
		}
		if result == nil || !result.Skipped || result.SkipReason != skipReasonNeedsHuman {
			t.Fatalf("park %d: result = %+v, want Skipped needs_human", i+1, result)
		}
		if repickBackoff.allow(backoffKey) {
			t.Fatalf("park %d: expected a wait after the skip", i+1)
		}
		// End the window, so the next pass reaches the needs-human check again.
		repickBackoff.mu.Lock()
		repickBackoff.entries[backoffKey].nextAllowedAt = time.Now().Add(-time.Second)
		repickBackoff.mu.Unlock()
	}

	drops, _, err := dispatcher.ClaimLostDropCount(backoffKey)
	if err != nil {
		t.Fatalf("ClaimLostDropCount: %v", err)
	}
	if drops != 0 {
		t.Errorf("claim-lost drops = %d, want 0", drops)
	}
}
