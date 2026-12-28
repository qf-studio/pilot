package memory

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestRecordMergeFromOtherBranch (GH-7305): one merged_elsewhere event on the
// latest row of exactly this task and project, and no change of any row.
func TestRecordMergeFromOtherBranch(t *testing.T) {
	const prURL = "https://github.com/o/r/pull/700"
	base := time.Now().UTC().Add(-time.Hour)
	row := func(id, taskID, projectPath, status string, minute int) Execution {
		return Execution{ID: id, TaskID: taskID, ProjectPath: projectPath, Status: status, Error: "text of " + id, CreatedAt: base.Add(time.Duration(minute) * time.Minute)}
	}

	tests := []struct {
		name        string
		rows        []Execution
		seeded      []string // rows that have the event before the call
		taskID      string
		projectPath string
		prURL       string
		wantRow     string // the row that gets the event, "" for none
	}{
		{name: "newest row failed", rows: []Execution{row("a", "GH-582", "/p", "failed", 0)}, taskID: "GH-582", projectPath: "/p", prURL: prURL, wantRow: "a"},
		{name: "newest row stalled", rows: []Execution{row("a", "GH-582", "/p", "stalled", 0)}, taskID: "GH-582", projectPath: "/p", prURL: prURL, wantRow: "a"},
		{name: "newest row needs_human", rows: []Execution{row("a", "GH-582", "/p", "needs_human", 0)}, taskID: "GH-582", projectPath: "/p", prURL: prURL, wantRow: "a"},
		{name: "newest row completed", rows: []Execution{row("a", "GH-582", "/p", "completed", 0)}, taskID: "GH-582", projectPath: "/p", prURL: prURL, wantRow: "a"},
		{name: "empty project path drops the scope", rows: []Execution{row("a", "GH-582", "/p", "failed", 0)}, taskID: "GH-582", prURL: prURL, wantRow: "a"},
		{name: "newest row running", rows: []Execution{row("a", "GH-582", "/p", "failed", 0), row("b", "GH-582", "/p", "running", 1)}, taskID: "GH-582", projectPath: "/p", prURL: prURL},
		{name: "newest row queued", rows: []Execution{row("a", "GH-582", "/p", "queued", 0)}, taskID: "GH-582", projectPath: "/p", prURL: prURL},
		{name: "newest row pending", rows: []Execution{row("a", "GH-582", "/p", "pending", 0)}, taskID: "GH-582", projectPath: "/p", prURL: prURL},
		{name: "no row", taskID: "GH-582", projectPath: "/p", prURL: prURL},
		{name: "row of another project", rows: []Execution{row("a", "GH-582", "/q", "failed", 0)}, taskID: "GH-582", projectPath: "/p", prURL: prURL},
		{name: "GH-58 does not touch GH-582", rows: []Execution{row("a", "GH-582", "/p", "failed", 0)}, taskID: "GH-58", projectPath: "/p", prURL: prURL},
		{name: "empty URL", rows: []Execution{row("a", "GH-582", "/p", "failed", 0)}, taskID: "GH-582", projectPath: "/p"},
		{
			name:   "older row has the event, newer failed row has none",
			rows:   []Execution{row("a", "GH-582", "/p", "failed", 0), row("b", "GH-582", "/p", "failed", 1)},
			seeded: []string{"a"}, taskID: "GH-582", projectPath: "/p", prURL: prURL, wantRow: "b",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, err := NewStore(t.TempDir())
			if err != nil {
				t.Fatalf("NewStore: %v", err)
			}
			defer func() { _ = store.Close() }()

			wantEvents := map[string]int{}
			before := map[string]*Execution{}
			for i := range tt.rows {
				if err := store.SaveExecution(&tt.rows[i]); err != nil {
					t.Fatalf("SaveExecution: %v", err)
				}
				id := tt.rows[i].ID
				if before[id], err = store.GetExecution(id); err != nil {
					t.Fatalf("GetExecution %s: %v", id, err)
				}
			}
			for _, id := range tt.seeded {
				if err := store.RecordExecutionEvent(id, StageMergedElsewhere, "seeded"); err != nil {
					t.Fatalf("RecordExecutionEvent %s: %v", id, err)
				}
				wantEvents[id]++
			}
			if tt.wantRow != "" {
				wantEvents[tt.wantRow]++
			}

			written, err := store.RecordMergeFromOtherBranch(tt.taskID, tt.projectPath, tt.prURL)
			if err != nil {
				t.Fatalf("RecordMergeFromOtherBranch: %v", err)
			}
			if want := tt.wantRow != ""; written != want {
				t.Errorf("written = %v, want %v", written, want)
			}
			again, err := store.RecordMergeFromOtherBranch(tt.taskID, tt.projectPath, tt.prURL)
			if err != nil {
				t.Fatalf("second RecordMergeFromOtherBranch: %v", err)
			}
			if again {
				t.Error("second call written = true, want false")
			}

			for id, want := range before {
				got, err := store.GetExecution(id)
				if err != nil {
					t.Fatalf("GetExecution %s: %v", id, err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("row %s changed:\n got %+v\nwant %+v", id, got, want)
				}
				events, err := store.ListExecutionEvents(id)
				if err != nil {
					t.Fatalf("ListExecutionEvents %s: %v", id, err)
				}
				if len(events) != wantEvents[id] {
					t.Errorf("row %s has %d events, want %d", id, len(events), wantEvents[id])
				}
				if id == tt.wantRow && len(events) > 0 {
					if last := events[len(events)-1]; last.Stage != StageMergedElsewhere || !strings.Contains(last.Detail, tt.prURL) {
						t.Errorf("event = %+v, want stage %q with the URL", last, StageMergedElsewhere)
					}
				}
			}
		})
	}

	// The pull request of Pilot closes later with no merge: the row becomes
	// failed, and the ticket still counts as delivered.
	t.Run("completed row that fails later stays delivered", func(t *testing.T) {
		store, err := NewStore(t.TempDir())
		if err != nil {
			t.Fatalf("NewStore: %v", err)
		}
		defer func() { _ = store.Close() }()

		exec := row("a", "GH-582", "/p", "completed", 0)
		exec.Error, exec.PRUrl = "", "https://github.com/o/r/pull/699"
		if err := store.SaveExecution(&exec); err != nil {
			t.Fatalf("SaveExecution: %v", err)
		}
		if written, err := store.RecordMergeFromOtherBranch("GH-582", "/p", prURL); err != nil || !written {
			t.Fatalf("RecordMergeFromOtherBranch = %v, %v, want true, nil", written, err)
		}
		if err := store.ReclassifyCompletionAsFailed("GH-582", "/p", "closed with no merge"); err != nil {
			t.Fatalf("ReclassifyCompletionAsFailed: %v", err)
		}
		if got, err := store.GetExecution("a"); err != nil || got.Status != "failed" {
			t.Fatalf("GetExecution = %+v, %v, want status failed", got, err)
		}
		ws, err := store.GetWindowedStats("", base.Add(-time.Hour))
		if err != nil {
			t.Fatalf("GetWindowedStats: %v", err)
		}
		if ws.IssuesAttempted != 1 || ws.IssuesDelivered != 1 {
			t.Errorf("attempted/delivered = %d/%d, want 1/1", ws.IssuesAttempted, ws.IssuesDelivered)
		}
	})
}

// TestGetWindowedStats_ShippedWork (GH-7305): the delivery rate counts each
// ticket whose work merged, whatever the status of its row. The fields per
// attempt do not see the events.
func TestGetWindowedStats_ShippedWork(t *testing.T) {
	type event struct {
		stage  Stage
		detail string
	}
	const url = "https://github.com/o/r/pull/9"
	realMerge := &event{StageMerged, "self-heal by PR URL: " + url}
	elsewhere := &event{StageMergedElsewhere, "merged by a pull request from another branch: " + url}
	// The text that the heal wrote before GH-7304.
	oldHeal := &event{StageMerged, "historical archaeology heal (GH-4368): merged " + url}

	tests := []struct {
		name          string
		statuses      []string // one row of the same ticket for each
		event         *event   // on the first row
		wantAttempted int
		wantDelivered int
	}{
		{name: "needs_human with a real merge", statuses: []string{"needs_human"}, event: realMerge, wantAttempted: 1, wantDelivered: 1},
		{name: "superseded with a real merge", statuses: []string{"superseded"}, event: realMerge, wantAttempted: 1, wantDelivered: 1},
		{name: "failed with merged_elsewhere", statuses: []string{"failed"}, event: elsewhere, wantAttempted: 1, wantDelivered: 1},
		{name: "needs_human with merged_elsewhere", statuses: []string{"needs_human"}, event: elsewhere, wantAttempted: 1, wantDelivered: 1},
		{name: "failed with only a heal event", statuses: []string{"failed"}, event: oldHeal, wantAttempted: 1, wantDelivered: 0},
		{name: "needs_human with no event", statuses: []string{"needs_human"}},
		{name: "failed row and completed row count one time", statuses: []string{"failed", "completed"}, wantAttempted: 1, wantDelivered: 1},
		{name: "shipped failed row and completed row count one time", statuses: []string{"failed", "completed"}, event: elsewhere, wantAttempted: 1, wantDelivered: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, err := NewStore(t.TempDir())
			if err != nil {
				t.Fatalf("NewStore: %v", err)
			}
			defer func() { _ = store.Close() }()

			now := time.Now().UTC()
			since := now.AddDate(0, 0, -30)
			for i, status := range tt.statuses {
				if err := store.SaveExecution(&Execution{
					ID: fmt.Sprintf("row-%d", i), TaskID: "GH-1", ProjectPath: "/p", Status: status,
					CreatedAt: now.Add(-time.Hour), EstimatedCostUSD: 1.50,
				}); err != nil {
					t.Fatalf("SaveExecution: %v", err)
				}
			}
			before, err := store.GetWindowedStats("", since)
			if err != nil {
				t.Fatalf("GetWindowedStats before the event: %v", err)
			}
			if tt.event != nil {
				if err := store.RecordExecutionEvent("row-0", tt.event.stage, tt.event.detail); err != nil {
					t.Fatalf("RecordExecutionEvent: %v", err)
				}
			}
			got, err := store.GetWindowedStats("", since)
			if err != nil {
				t.Fatalf("GetWindowedStats: %v", err)
			}

			if got.IssuesAttempted != tt.wantAttempted || got.IssuesDelivered != tt.wantDelivered {
				t.Errorf("attempted/delivered = %d/%d, want %d/%d", got.IssuesAttempted, got.IssuesDelivered, tt.wantAttempted, tt.wantDelivered)
			}
			wantRate, wantCost := 0.0, 0.0
			if tt.wantDelivered > 0 {
				wantRate = float64(tt.wantDelivered) / float64(tt.wantAttempted)
				wantCost = got.TotalCostUSD / float64(tt.wantDelivered)
			}
			if got.DeliveryRate != wantRate || got.CostPerDelivered != wantCost {
				t.Errorf("rate/cost = %v/%v, want %v/%v", got.DeliveryRate, got.CostPerDelivered, wantRate, wantCost)
			}

			// Every other field keeps its rule, so the event does not move it.
			for _, ws := range []*WindowedStats{&before, &got} {
				ws.IssuesAttempted, ws.IssuesDelivered, ws.DeliveryRate, ws.CostPerDelivered = 0, 0, 0, 0
			}
			if got != before {
				t.Errorf("fields per attempt changed with the event:\n got %+v\nwant %+v", got, before)
			}
		})
	}
}
