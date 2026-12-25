package memory

import (
	"sync"
	"testing"
)

// TestUpdateExecutionStatusIfUnchanged pins GH-7272: the write lands only while
// both the status and the error text are still the ones the caller read.
func TestUpdateExecutionStatusIfUnchanged(t *testing.T) {
	tests := []struct {
		name                  string
		rowStatus, rowError   string // "" error stays NULL
		readStatus, readError string
		newError              string
		wantApplied           bool
		wantStatus, wantError string
	}{
		{"unchanged row", "declined", "declined: no", "declined", "declined: no", "held", true, "stalled", "held"},
		{"unchanged row with no error", "no_op", "", "no_op", "", "held", true, "stalled", "held"},
		{"empty new error keeps the text", "failed", "boom", "failed", "boom", "", true, "stalled", "boom"},
		{"status changed", "stalled", "declined: no", "declined", "declined: no", "held", false, "stalled", "declined: no"},
		{"error changed", "failed", "re-armed", "failed", "boom", "held", false, "failed", "re-armed"},
		{"error was added", "failed", "boom", "failed", "", "held", false, "failed", "boom"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, err := NewStore(t.TempDir())
			if err != nil {
				t.Fatalf("NewStore: %v", err)
			}
			defer func() { _ = store.Close() }()
			if err := store.SaveExecution(&Execution{ID: "row", TaskID: "GH-7272", ProjectPath: "/proj", Status: "running"}); err != nil {
				t.Fatalf("SaveExecution: %v", err)
			}
			if _, err := store.DB().Exec(`UPDATE executions SET status = ?, error = NULLIF(?, '') WHERE id = 'row'`, tt.rowStatus, tt.rowError); err != nil {
				t.Fatalf("seed row: %v", err)
			}

			applied, err := store.UpdateExecutionStatusIfUnchanged("row", tt.readStatus, tt.readError, "stalled", tt.newError)
			if err != nil || applied != tt.wantApplied {
				t.Fatalf("applied = %v, err = %v, want applied = %v", applied, err, tt.wantApplied)
			}
			exec, err := store.GetExecution("row")
			if err != nil {
				t.Fatalf("GetExecution: %v", err)
			}
			if exec.Status != tt.wantStatus || exec.Error != tt.wantError {
				t.Errorf("row = %q %q, want %q %q", exec.Status, exec.Error, tt.wantStatus, tt.wantError)
			}
			if (exec.CompletedAt != nil) != tt.wantApplied {
				t.Errorf("completed_at = %v, want it set only by an applied write", exec.CompletedAt)
			}
		})
	}

	t.Run("missing row", func(t *testing.T) {
		store, err := NewStore(t.TempDir())
		if err != nil {
			t.Fatalf("NewStore: %v", err)
		}
		defer func() { _ = store.Close() }()
		if applied, err := store.UpdateExecutionStatusIfUnchanged("none", "failed", "", "stalled", "held"); err != nil || applied {
			t.Errorf("applied = %v, err = %v, want false and nil", applied, err)
		}
	})
}

// TestUpdateExecutionStatusIfUnchanged_OnlyOneWinner pins GH-7272: of many
// callers that read the same row exactly one is told that it changed it.
func TestUpdateExecutionStatusIfUnchanged_OnlyOneWinner(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer func() { _ = store.Close() }()
	if err := store.SaveExecution(&Execution{ID: "row", TaskID: "GH-7272", ProjectPath: "/proj", Status: "declined", Error: "declined: no"}); err != nil {
		t.Fatalf("SaveExecution: %v", err)
	}

	const callers = 50
	var wg sync.WaitGroup
	start := make(chan struct{})
	won := make(chan bool, callers)
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			applied, err := store.UpdateExecutionStatusIfUnchanged("row", "declined", "declined: no", "stalled", "held")
			if err != nil {
				t.Errorf("UpdateExecutionStatusIfUnchanged: %v", err)
			}
			won <- applied
		}()
	}
	close(start)
	wg.Wait()
	close(won)

	winners := 0
	for applied := range won {
		if applied {
			winners++
		}
	}
	if winners != 1 {
		t.Errorf("winners = %d, want exactly 1", winners)
	}
}
