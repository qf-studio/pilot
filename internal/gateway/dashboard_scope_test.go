package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/memory"
)

// TestHandleDashboardQueue_AllProjects is GH-7004: `pilot start
// --dashboard-scope all` gives the server an empty project path, and then the
// queue, history and ticket routes serve every project of the daemon. A server
// with a project path never serves another project, whatever the caller asks.
func TestHandleDashboardQueue_AllProjects(t *testing.T) {
	const (
		projectA = "/tmp/gh7004-project-a"
		projectB = "/tmp/gh7004-project-b"
	)

	store, err := memory.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("memory.NewStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	done := time.Now().Add(-time.Minute)
	for _, exec := range []*memory.Execution{
		{ID: "exec-a", TaskID: "GH-1", TaskTitle: "a", ProjectPath: projectA, Status: "completed", CompletedAt: &done},
		{ID: "exec-b", TaskID: "GH-2", TaskTitle: "b", ProjectPath: projectB, Status: "completed", CompletedAt: &done},
	} {
		if err := store.SaveExecution(exec); err != nil {
			t.Fatalf("SaveExecution(%s): %v", exec.ID, err)
		}
	}

	tests := []struct {
		name          string
		serverPath    string
		wantIDs       []string
		wantTaskBCode int
	}{
		{name: "all projects (empty path)", serverPath: "", wantIDs: []string{"exec-a", "exec-b"}, wantTaskBCode: http.StatusOK},
		{name: "project A only", serverPath: projectA, wantIDs: []string{"exec-a"}, wantTaskBCode: http.StatusNotFound},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestServerWithDashboard(store)
			s.SetDashboardProjectPath(tt.serverPath)

			w := httptest.NewRecorder()
			s.handleDashboardQueue(w, httptest.NewRequest(http.MethodGet, "/api/v1/queue", nil))
			if w.Code != http.StatusOK {
				t.Fatalf("queue: status = %d (body=%s)", w.Code, w.Body.String())
			}
			var queue []queueTaskResponse
			if err := json.Unmarshal(w.Body.Bytes(), &queue); err != nil {
				t.Fatalf("queue: unmarshal: %v", err)
			}
			queueIDs := make([]string, 0, len(queue))
			for _, q := range queue {
				queueIDs = append(queueIDs, q.ID)
			}
			assertIDs(t, "queue", queueIDs, tt.wantIDs)

			w = httptest.NewRecorder()
			s.handleDashboardHistory(w, httptest.NewRequest(http.MethodGet, "/api/v1/history?limit=10", nil))
			if w.Code != http.StatusOK {
				t.Fatalf("history: status = %d (body=%s)", w.Code, w.Body.String())
			}
			var history []historyEntryResponse
			if err := json.Unmarshal(w.Body.Bytes(), &history); err != nil {
				t.Fatalf("history: unmarshal: %v", err)
			}
			historyIDs := make([]string, 0, len(history))
			for _, h := range history {
				historyIDs = append(historyIDs, h.ID)
			}
			assertIDs(t, "history", historyIDs, tt.wantIDs)

			req := httptest.NewRequest(http.MethodGet, "/api/v1/tasks/GH-2?project="+projectB, nil)
			req.SetPathValue("taskId", "GH-2")
			w = httptest.NewRecorder()
			s.handleTaskRead(w, req)
			if w.Code != tt.wantTaskBCode {
				t.Fatalf("task of project B: status = %d, want %d (body=%s)", w.Code, tt.wantTaskBCode, w.Body.String())
			}
			if tt.wantTaskBCode == http.StatusOK {
				var got executionReadResponse
				if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
					t.Fatalf("task: unmarshal: %v", err)
				}
				if got.ExecutionID != "exec-b" {
					t.Errorf("task: executionId = %q, want exec-b", got.ExecutionID)
				}
			}
		})
	}
}

func assertIDs(t *testing.T, route string, got, want []string) {
	t.Helper()
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Errorf("%s: ids = %v, want %v", route, got, want)
	}
}
