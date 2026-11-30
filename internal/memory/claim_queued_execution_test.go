package memory

import (
	"sync"
	"testing"
)

// mutation pin: drop the status condition from ClaimQueuedExecution's UPDATE -> this test fails
//
// TestClaimQueuedExecution_OnlyOneWinner pins GH-6823: fifty callers claim one
// queued row at the same time; exactly one is told it won, and the row ends
// running with started_at stamped.
func TestClaimQueuedExecution_OnlyOneWinner(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	if err := store.SaveExecution(&Execution{ID: "claim-race", TaskID: "GH-6823-A", ProjectPath: "/proj", Status: "queued"}); err != nil {
		t.Fatalf("SaveExecution: %v", err)
	}

	const takers = 50
	var (
		wg      sync.WaitGroup
		mu      sync.Mutex
		winners int
		start   = make(chan struct{})
	)
	for i := 0; i < takers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			claimed, err := store.ClaimQueuedExecution("claim-race")
			if err != nil {
				t.Errorf("ClaimQueuedExecution: %v", err)
				return
			}
			if claimed {
				mu.Lock()
				winners++
				mu.Unlock()
			}
		}()
	}
	close(start)
	wg.Wait()

	if winners != 1 {
		t.Errorf("winners = %d, want exactly 1", winners)
	}
	exec, err := store.GetExecution("claim-race")
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	if exec.Status != "running" {
		t.Errorf("status = %q, want running", exec.Status)
	}
	if exec.StartedAt == nil {
		t.Error("expected started_at to be set by the claim")
	}
}

// TestClaimQueuedExecution_NotQueuedIsFalse pins GH-6823: a row that is
// running or terminal, and an unknown id, are not claimed, and the rows stay
// as they are.
func TestClaimQueuedExecution_NotQueuedIsFalse(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	for _, e := range []*Execution{
		{ID: "claim-running", TaskID: "GH-6823-B", ProjectPath: "/proj", Status: "running"},
		{ID: "claim-completed", TaskID: "GH-6823-C", ProjectPath: "/proj", Status: "completed", PRUrl: "https://github.com/org/repo/pull/6823"},
	} {
		if err := store.SaveExecution(e); err != nil {
			t.Fatalf("SaveExecution(%s): %v", e.ID, err)
		}
	}

	for _, tt := range []struct {
		id, wantStatus string
	}{
		{"claim-running", "running"},
		{"claim-completed", "completed"},
		{"claim-unknown", ""},
	} {
		t.Run(tt.id, func(t *testing.T) {
			claimed, err := store.ClaimQueuedExecution(tt.id)
			if err != nil {
				t.Fatalf("ClaimQueuedExecution: %v", err)
			}
			if claimed {
				t.Error("claimed = true, want false")
			}
			exec, err := store.GetExecution(tt.id)
			if tt.wantStatus == "" {
				if err == nil {
					t.Errorf("GetExecution(%s) found a row (status %q), want none", tt.id, exec.Status)
				}
				return
			}
			if err != nil {
				t.Fatalf("GetExecution: %v", err)
			}
			if exec.Status != tt.wantStatus {
				t.Errorf("status = %q, want %q", exec.Status, tt.wantStatus)
			}
			if tt.wantStatus == "running" && exec.StartedAt != nil {
				t.Error("started_at was stamped on a row the claim did not win")
			}
			if tt.wantStatus == "completed" && exec.PRUrl != "https://github.com/org/repo/pull/6823" {
				t.Errorf("pr_url = %q, want it unchanged", exec.PRUrl)
			}
		})
	}
}

// TestClaimQueuedExecution_PendingIsClaimed pins GH-6823: a pending row is
// picked by the queue like a queued one, so the claim takes it too.
func TestClaimQueuedExecution_PendingIsClaimed(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	if err := store.SaveExecution(&Execution{ID: "claim-pending", TaskID: "GH-6823-D", ProjectPath: "/proj", Status: "pending"}); err != nil {
		t.Fatalf("SaveExecution: %v", err)
	}

	claimed, err := store.ClaimQueuedExecution("claim-pending")
	if err != nil {
		t.Fatalf("ClaimQueuedExecution: %v", err)
	}
	if !claimed {
		t.Fatal("claimed = false, want true for a pending row")
	}
	exec, err := store.GetExecution("claim-pending")
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	if exec.Status != "running" {
		t.Errorf("status = %q, want running", exec.Status)
	}
	if exec.StartedAt == nil {
		t.Error("expected started_at to be set by the claim")
	}
}
