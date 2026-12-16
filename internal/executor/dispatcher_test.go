package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/memory"
)

// setupTestStore creates a temporary store for testing
func setupTestStore(t *testing.T) (*memory.Store, func()) {
	t.Helper()
	tempDir, err := os.MkdirTemp("", "pilot-dispatcher-test")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}

	store, err := memory.NewStore(tempDir)
	if err != nil {
		_ = os.RemoveAll(tempDir)
		t.Fatalf("failed to create store: %v", err)
	}

	cleanup := func() {
		_ = store.Close()
		_ = os.RemoveAll(tempDir)
	}

	return store, cleanup
}

func TestDispatcher_QueueTask(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	runner := NewRunner()
	dispatcher := NewDispatcher(store, runner, nil)

	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	ctx := context.Background()

	// Create test task
	task := &Task{
		ID:          "TEST-001",
		Title:       "Test Task",
		Description: "Test description",
		ProjectPath: "/tmp/test-project",
		Branch:      "test-branch",
		CreatePR:    true,
	}

	// Queue the task
	execID, err := dispatcher.QueueTask(ctx, task)
	if err != nil {
		t.Fatalf("failed to queue task: %v", err)
	}

	if execID == "" {
		t.Error("expected execution ID, got empty string")
	}

	// Verify task is in database
	exec, err := store.GetExecution(execID)
	if err != nil {
		t.Fatalf("failed to get execution: %v", err)
	}

	if exec.Status != "queued" && exec.Status != "running" {
		t.Errorf("expected status queued or running, got %s", exec.Status)
	}

	if exec.TaskID != task.ID {
		t.Errorf("expected task ID %s, got %s", task.ID, exec.TaskID)
	}

	if exec.TaskTitle != task.Title {
		t.Errorf("expected task title %s, got %s", task.Title, exec.TaskTitle)
	}

	if exec.TaskDescription != task.Description {
		t.Errorf("expected task description %s, got %s", task.Description, exec.TaskDescription)
	}

	if exec.TaskBranch != task.Branch {
		t.Errorf("expected task branch %s, got %s", task.Branch, exec.TaskBranch)
	}

	if exec.TaskCreatePR != task.CreatePR {
		t.Errorf("expected task create PR %v, got %v", task.CreatePR, exec.TaskCreatePR)
	}
}

func TestDispatcher_DuplicateTask(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	runner := NewRunner()
	dispatcher := NewDispatcher(store, runner, nil)

	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	ctx := context.Background()

	// Create test task
	task := &Task{
		ID:          "TEST-DUP",
		Title:       "Duplicate Test",
		Description: "Test description",
		ProjectPath: "/tmp/test-project",
	}

	// Queue first time
	_, err := dispatcher.QueueTask(ctx, task)
	if err != nil {
		t.Fatalf("failed to queue task: %v", err)
	}

	// Queue second time - should fail
	_, err = dispatcher.QueueTask(ctx, task)
	if err == nil {
		t.Error("expected error for duplicate task, got nil")
	}
	if !errors.Is(err, ErrTaskAlreadyActive) {
		t.Errorf("expected err to wrap ErrTaskAlreadyActive, got: %v", err)
	}
}

// TestDispatcher_DuplicateTask_CrossProjectCollision is the GH-4276
// regression: task_id is not unique across projects (every freshly onboarded
// repo starts issue numbering at #1), so the same task_id already queued in
// one project must not block dispatch of the identical task_id in a
// different project.
func TestDispatcher_DuplicateTask_CrossProjectCollision(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	runner := NewRunner()
	dispatcher := NewDispatcher(store, runner, nil)

	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	ctx := context.Background()

	taskA := &Task{
		ID:          "GH-10",
		Title:       "Project A task",
		Description: "Test description",
		ProjectPath: "/tmp/project-a",
	}
	if _, err := dispatcher.QueueTask(ctx, taskA); err != nil {
		t.Fatalf("failed to queue task in project A: %v", err)
	}

	taskB := &Task{
		ID:          "GH-10",
		Title:       "Project B task",
		Description: "Test description",
		ProjectPath: "/tmp/project-b",
	}
	if _, err := dispatcher.QueueTask(ctx, taskB); err != nil {
		t.Fatalf("expected same task_id in a different project to dispatch cleanly, got error: %v", err)
	}
}

// TestDispatcher_IsActive verifies IsActive uses the same source of truth as
// QueueTask's duplicate check (GH-4008), so pollers can pre-check before
// announcing a dispatch attempt.
func TestDispatcher_IsActive(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	runner := NewRunner()
	dispatcher := NewDispatcher(store, runner, nil)

	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	ctx := context.Background()

	if dispatcher.IsActive("TEST-ACTIVE", "/tmp/test-project") {
		t.Error("expected IsActive=false before task is queued")
	}

	task := &Task{
		ID:          "TEST-ACTIVE",
		Title:       "Active Test",
		Description: "Test description",
		ProjectPath: "/tmp/test-project",
	}
	if _, err := dispatcher.QueueTask(ctx, task); err != nil {
		t.Fatalf("failed to queue task: %v", err)
	}

	if !dispatcher.IsActive("TEST-ACTIVE", "/tmp/test-project") {
		t.Error("expected IsActive=true once task is queued")
	}

	// GH-4276: the same task_id active in a DIFFERENT project must not
	// report as active here.
	if dispatcher.IsActive("TEST-ACTIVE", "/tmp/other-project") {
		t.Error("expected IsActive=false for a different project with the same task_id (cross-project collision)")
	}
}

func TestDispatcher_GetWorkerStatus(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	runner := NewRunner()
	dispatcher := NewDispatcher(store, runner, nil)

	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	ctx := context.Background()

	// Initially no workers
	status := dispatcher.GetWorkerStatus()
	if len(status) != 0 {
		t.Errorf("expected 0 workers initially, got %d", len(status))
	}

	// Queue a task to create a worker
	task := &Task{
		ID:          "TEST-WORKER",
		Title:       "Worker Test",
		Description: "Test description",
		ProjectPath: "/tmp/test-project-1",
	}

	_, err := dispatcher.QueueTask(ctx, task)
	if err != nil {
		t.Fatalf("failed to queue task: %v", err)
	}

	// Wait for the worker to start (GH-5924: poll instead of a fixed sleep).
	pollUntil(t, 2*time.Second, "worker to start", func() bool { return len(dispatcher.GetWorkerStatus()) == 1 })

	// Check worker exists
	status = dispatcher.GetWorkerStatus()
	if len(status) != 1 {
		t.Errorf("expected 1 worker, got %d", len(status))
	}

	if _, ok := status["/tmp/test-project-1"]; !ok {
		t.Error("expected worker for /tmp/test-project-1")
	}
}

// TestDispatcher_GetRunningTaskIDs verifies the GH-4412 always-on liveness
// signal: it must report exactly the task IDs of workers currently marked
// processing, and must not report idle workers or workers with no current
// task. This is what the autopilot orphan-running sweep unions with the
// (dashboard-only) Monitor's set so a live worker is never mistaken for an
// orphan when the daemon runs headless (no --dashboard, no Monitor wired).
func TestDispatcher_GetRunningTaskIDs(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	runner := NewRunner()
	dispatcher := NewDispatcher(store, runner, nil)

	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	// No workers yet.
	if ids := dispatcher.GetRunningTaskIDs(); len(ids) != 0 {
		t.Errorf("expected 0 running task IDs with no workers, got %v", ids)
	}

	log := slog.Default()
	idleWorker := NewProjectWorker("/proj-idle", store, runner, log)
	dispatcher.mu.Lock()
	dispatcher.workers["/proj-idle"] = idleWorker
	dispatcher.mu.Unlock()

	// Idle worker (processing=false) must not be reported live.
	if ids := dispatcher.GetRunningTaskIDs(); len(ids) != 0 {
		t.Errorf("expected 0 running task IDs with only an idle worker, got %v", ids)
	}

	liveWorker := NewProjectWorker("/proj-live", store, runner, log)
	liveWorker.processing.Store(true)
	liveWorker.running.add("GH-4412")
	dispatcher.mu.Lock()
	dispatcher.workers["/proj-live"] = liveWorker
	dispatcher.mu.Unlock()

	ids := dispatcher.GetRunningTaskIDs()
	if len(ids) != 1 || ids[0] != "GH-4412" {
		t.Errorf("expected [GH-4412], got %v", ids)
	}

	// Once the worker goes idle again, it must drop out of the live set.
	liveWorker.processing.Store(false)
	if ids := dispatcher.GetRunningTaskIDs(); len(ids) != 0 {
		t.Errorf("expected 0 running task IDs after worker goes idle, got %v", ids)
	}
}

// TestDispatcher_QueuedOrRunningCount verifies the GH-4454 lane-starvation
// signal: 0 for a project with no worker at all, the raw queued count for an
// idle worker sitting on a backlog, +1 while a worker is actively processing,
// and the sum of both when a worker is processing with more still queued.
func TestDispatcher_QueuedOrRunningCount(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	runner := NewRunner()
	dispatcher := NewDispatcher(store, runner, nil)

	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	// No worker for this project path at all.
	if got := dispatcher.QueuedOrRunningCount("/proj-none"); got != 0 {
		t.Errorf("expected 0 for a project with no worker, got %d", got)
	}

	log := slog.Default()

	// Idle worker, no queued tasks in the store: 0.
	idleWorker := NewProjectWorker("/proj-idle", store, runner, log)
	dispatcher.mu.Lock()
	dispatcher.workers["/proj-idle"] = idleWorker
	dispatcher.mu.Unlock()

	if got := dispatcher.QueuedOrRunningCount("/proj-idle"); got != 0 {
		t.Errorf("expected 0 for an idle worker with no queued tasks, got %d", got)
	}

	// Worker actively processing, still no queued tasks: 1.
	liveWorker := NewProjectWorker("/proj-live", store, runner, log)
	liveWorker.processing.Store(true)
	liveWorker.running.add("GH-4454")
	dispatcher.mu.Lock()
	dispatcher.workers["/proj-live"] = liveWorker
	dispatcher.mu.Unlock()

	if got := dispatcher.QueuedOrRunningCount("/proj-live"); got != 1 {
		t.Errorf("expected 1 for a processing worker with no queued tasks, got %d", got)
	}

	// Worker with real queued rows backing it in the store, not processing:
	// count matches the queue depth. Rows are written directly via
	// SaveExecution (status "queued") rather than QueueTask, so no worker
	// goroutine races this assertion by actually picking the task up.
	for i := 0; i < 2; i++ {
		exec := &memory.Execution{
			ID:          fmt.Sprintf("TEST-QUEUED-%d", i),
			TaskID:      fmt.Sprintf("TEST-QUEUED-%d", i),
			ProjectPath: "/proj-queued",
			Status:      "queued",
			CreatedAt:   time.Now(),
		}
		if err := store.SaveExecution(exec); err != nil {
			t.Fatalf("failed to save queued execution %d: %v", i, err)
		}
	}
	queuedWorker := NewProjectWorker("/proj-queued", store, runner, log)
	dispatcher.mu.Lock()
	dispatcher.workers["/proj-queued"] = queuedWorker
	dispatcher.mu.Unlock()

	got := dispatcher.QueuedOrRunningCount("/proj-queued")
	if got != 2 {
		t.Errorf("expected 2 for a worker with 2 queued tasks and not processing, got %d", got)
	}

	// Same worker now also marked processing: queued count + 1.
	queuedWorker.processing.Store(true)
	if got := dispatcher.QueuedOrRunningCount("/proj-queued"); got != 3 {
		t.Errorf("expected 3 for a worker with 2 queued tasks and processing, got %d", got)
	}
}

// TestRunningSet_AddRemoveSnapshot pins the storage of a worker's running
// tasks (GH-6807): insertion order, a double add, a remove of an absent ID,
// and a snapshot that is a copy. Run with -race: several goroutines use the
// set at once.
func TestRunningSet_AddRemoveSnapshot(t *testing.T) {
	var s runningSet
	if got := s.snapshot(); got != nil {
		t.Errorf("empty snapshot = %v, want nil", got)
	}
	if got := s.first(); got != "" {
		t.Errorf("empty first = %q, want \"\"", got)
	}

	s.add("GH-1")
	s.add("GH-2")
	s.add("GH-1") // double add keeps one entry in its first place
	s.add("")     // empty ID is ignored
	if got, want := s.snapshot(), []string{"GH-1", "GH-2"}; !slices.Equal(got, want) {
		t.Errorf("snapshot = %v, want %v", got, want)
	}
	if got := s.len(); got != 2 {
		t.Errorf("len = %d, want 2", got)
	}
	if got := s.first(); got != "GH-1" {
		t.Errorf("first = %q, want GH-1", got)
	}

	s.remove("GH-404") // absent: no change
	if got := s.len(); got != 2 {
		t.Errorf("len after absent remove = %d, want 2", got)
	}

	snap := s.snapshot()
	snap[0] = "MUTATED"
	if got := s.first(); got != "GH-1" {
		t.Errorf("first after snapshot write = %q, want GH-1 (snapshot must be a copy)", got)
	}

	s.remove("GH-1")
	if got, want := s.snapshot(), []string{"GH-2"}; !slices.Equal(got, want) {
		t.Errorf("snapshot after remove = %v, want %v", got, want)
	}
	if got := s.first(); got != "GH-2" {
		t.Errorf("first after remove = %q, want GH-2", got)
	}
	s.remove("GH-2")
	if got := s.len(); got != 0 {
		t.Errorf("len after removing all = %d, want 0", got)
	}

	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			id := fmt.Sprintf("GH-%d", g)
			for i := 0; i < 100; i++ {
				s.add(id)
				_ = s.snapshot()
				_ = s.first()
				_ = s.len()
				s.remove(id)
			}
		}(g)
	}
	wg.Wait()
	if got := s.len(); got != 0 {
		t.Errorf("len after concurrent add/remove pairs = %d, want 0 (%v)", got, s.snapshot())
	}
}

// TestWorkerStatus_CurrentTaskIDFirstOfSet pins that Status keeps
// CurrentTaskID as the oldest running task and lists every running task in
// RunningTaskIDs (GH-6807).
func TestWorkerStatus_CurrentTaskIDFirstOfSet(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	w := NewProjectWorker("/proj-status", store, NewRunner(), slog.Default())
	if st := w.Status(); st.CurrentTaskID != "" || st.RunningTaskIDs != nil {
		t.Errorf("idle status = %q / %v, want \"\" / nil", st.CurrentTaskID, st.RunningTaskIDs)
	}

	w.running.add("GH-10")
	st := w.Status()
	if st.CurrentTaskID != "GH-10" || !slices.Equal(st.RunningTaskIDs, []string{"GH-10"}) {
		t.Errorf("one run: status = %q / %v, want GH-10 / [GH-10]", st.CurrentTaskID, st.RunningTaskIDs)
	}

	w.running.add("GH-11")
	st = w.Status()
	if st.CurrentTaskID != "GH-10" || !slices.Equal(st.RunningTaskIDs, []string{"GH-10", "GH-11"}) {
		t.Errorf("two runs: status = %q / %v, want GH-10 / [GH-10 GH-11]", st.CurrentTaskID, st.RunningTaskIDs)
	}

	w.running.remove("GH-10")
	if st = w.Status(); st.CurrentTaskID != "GH-11" {
		t.Errorf("after the oldest ends: CurrentTaskID = %q, want GH-11", st.CurrentTaskID)
	}
}

// TestDispatcher_GetRunningTaskIDs_TwoOfOneProject pins that every running
// task of one worker is reported, in the order of its set (GH-6807).
func TestDispatcher_GetRunningTaskIDs_TwoOfOneProject(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	dispatcher := NewDispatcher(store, NewRunner(), nil)
	w := NewProjectWorker("/proj-two", store, NewRunner(), slog.Default())
	w.processing.Store(true)
	w.running.add("GH-20")
	w.running.add("GH-21")
	dispatcher.mu.Lock()
	dispatcher.workers["/proj-two"] = w
	dispatcher.mu.Unlock()

	if got, want := dispatcher.GetRunningTaskIDs(), []string{"GH-20", "GH-21"}; !slices.Equal(got, want) {
		t.Errorf("GetRunningTaskIDs = %v, want %v", got, want)
	}

	// The guard of today: a worker that is not processing reports nothing.
	w.processing.Store(false)
	if got := dispatcher.GetRunningTaskIDs(); len(got) != 0 {
		t.Errorf("GetRunningTaskIDs of an idle worker = %v, want none", got)
	}
}

// TestQueuedOrRunningCount_CountsEveryRunning pins that each running task of
// a worker counts, not one for a busy worker (GH-6807): two running and one
// queued give three.
func TestQueuedOrRunningCount_CountsEveryRunning(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	const projectPath = "/proj-count-two"
	if err := store.SaveExecution(&memory.Execution{
		ID:          "TEST-COUNT-QUEUED",
		TaskID:      "TEST-COUNT-QUEUED",
		ProjectPath: projectPath,
		Status:      "queued",
		CreatedAt:   time.Now(),
	}); err != nil {
		t.Fatalf("save queued execution: %v", err)
	}

	dispatcher := NewDispatcher(store, NewRunner(), nil)
	w := NewProjectWorker(projectPath, store, NewRunner(), slog.Default())
	w.processing.Store(true)
	w.running.add("GH-30")
	w.running.add("GH-31")
	dispatcher.mu.Lock()
	dispatcher.workers[projectPath] = w
	dispatcher.mu.Unlock()

	if got := dispatcher.QueuedOrRunningCount(projectPath); got != 3 {
		t.Errorf("QueuedOrRunningCount = %d, want 3 (two running, one queued)", got)
	}
}

func TestDispatcher_MultipleProjects(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	runner := NewRunner()
	dispatcher := NewDispatcher(store, runner, nil)

	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	ctx := context.Background()

	// Queue tasks for different projects
	// Add small delays between queuing to avoid SQLite BUSY errors under race detector
	projects := []string{"/tmp/project-a", "/tmp/project-b", "/tmp/project-c"}
	for i, proj := range projects {
		task := &Task{
			ID:          "TEST-" + proj[len("/tmp/"):],
			Title:       "Test " + proj,
			Description: "Test description",
			ProjectPath: proj,
		}

		_, err := dispatcher.QueueTask(ctx, task)
		if err != nil {
			t.Fatalf("failed to queue task %d: %v", i, err)
		}
		// Small delay to let SQLite WAL settle between rapid queue operations
		shortSleep(50 * time.Millisecond)
	}

	// Wait for the workers to start (GH-5924: poll instead of a fixed sleep).
	pollUntil(t, 2*time.Second, "workers to start", func() bool { return len(dispatcher.GetWorkerStatus()) == 3 })

	// Check workers for each project
	status := dispatcher.GetWorkerStatus()
	if len(status) != 3 {
		t.Errorf("expected 3 workers, got %d", len(status))
	}

	for _, proj := range projects {
		if _, ok := status[proj]; !ok {
			t.Errorf("expected worker for %s", proj)
		}
	}
}

func TestStore_GetQueuedTasksForProject(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	// Insert test executions
	executions := []*memory.Execution{
		{ID: "exec-1", TaskID: "TASK-1", ProjectPath: "/project-a", Status: "queued"},
		{ID: "exec-2", TaskID: "TASK-2", ProjectPath: "/project-a", Status: "queued"},
		{ID: "exec-3", TaskID: "TASK-3", ProjectPath: "/project-b", Status: "queued"},
		{ID: "exec-4", TaskID: "TASK-4", ProjectPath: "/project-a", Status: "completed"}, // Not queued
		{ID: "exec-5", TaskID: "TASK-5", ProjectPath: "/project-a", Status: "running"},   // Not queued
		// GH-4240: a canary sandbox row must still be dequeued for execution
		// (metrics/dashboard exclusion, never ledger/dispatch exclusion), and
		// the flag must round-trip through the queued-task read path.
		{ID: "exec-6", TaskID: "TASK-6", ProjectPath: "/project-a", Status: "queued", IsCanary: true},
	}

	for _, exec := range executions {
		if err := store.SaveExecution(exec); err != nil {
			t.Fatalf("failed to save execution: %v", err)
		}
	}

	// Query project-a queued tasks
	tasks, err := store.GetQueuedTasksForProject("/project-a", 10)
	if err != nil {
		t.Fatalf("failed to get queued tasks: %v", err)
	}

	if len(tasks) != 3 {
		t.Errorf("expected 3 queued tasks for project-a, got %d", len(tasks))
	}
	var sawCanary bool
	for _, task := range tasks {
		if task.ID == "exec-6" {
			sawCanary = true
			if !task.IsCanary {
				t.Error("exec-6 IsCanary = false, want true")
			}
		}
	}
	if !sawCanary {
		t.Error("expected canary row exec-6 to be included in queued tasks")
	}

	// Query project-b queued tasks
	tasks, err = store.GetQueuedTasksForProject("/project-b", 10)
	if err != nil {
		t.Fatalf("failed to get queued tasks: %v", err)
	}

	if len(tasks) != 1 {
		t.Errorf("expected 1 queued task for project-b, got %d", len(tasks))
	}

	// Query with limit
	tasks, err = store.GetQueuedTasksForProject("/project-a", 1)
	if err != nil {
		t.Fatalf("failed to get queued tasks: %v", err)
	}

	if len(tasks) != 1 {
		t.Errorf("expected 1 task with limit, got %d", len(tasks))
	}
}

func TestStore_UpdateExecutionStatus(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	// Insert test execution
	exec := &memory.Execution{
		ID:          "exec-status",
		TaskID:      "TASK-STATUS",
		ProjectPath: "/project",
		Status:      "queued",
	}
	if err := store.SaveExecution(exec); err != nil {
		t.Fatalf("failed to save execution: %v", err)
	}

	// Update to running
	if err := store.UpdateExecutionStatus("exec-status", "running"); err != nil {
		t.Fatalf("failed to update status: %v", err)
	}

	updated, err := store.GetExecution("exec-status")
	if err != nil {
		t.Fatalf("failed to get execution: %v", err)
	}
	if updated.Status != "running" {
		t.Errorf("expected status running, got %s", updated.Status)
	}

	// Update to failed with error
	if err := store.UpdateExecutionStatus("exec-status", "failed", "test error"); err != nil {
		t.Fatalf("failed to update status: %v", err)
	}

	updated, err = store.GetExecution("exec-status")
	if err != nil {
		t.Fatalf("failed to get execution: %v", err)
	}
	if updated.Status != "failed" {
		t.Errorf("expected status failed, got %s", updated.Status)
	}
	if updated.Error != "test error" {
		t.Errorf("expected error 'test error', got %s", updated.Error)
	}
	if updated.CompletedAt == nil {
		t.Error("expected completed_at to be set for failed status")
	}
}

func TestStore_IsTaskQueued(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	// Insert test executions
	executions := []*memory.Execution{
		{ID: "exec-q1", TaskID: "TASK-QUEUED", ProjectPath: "/project", Status: "queued"},
		{ID: "exec-q2", TaskID: "TASK-RUNNING", ProjectPath: "/project", Status: "running"},
		{ID: "exec-q3", TaskID: "TASK-DONE", ProjectPath: "/project", Status: "completed"},
	}

	for _, exec := range executions {
		if err := store.SaveExecution(exec); err != nil {
			t.Fatalf("failed to save execution: %v", err)
		}
	}

	// Check queued task
	queued, err := store.IsTaskQueued("TASK-QUEUED", "/project")
	if err != nil {
		t.Fatalf("failed to check: %v", err)
	}
	if !queued {
		t.Error("expected TASK-QUEUED to be queued")
	}

	// Check running task
	queued, err = store.IsTaskQueued("TASK-RUNNING", "/project")
	if err != nil {
		t.Fatalf("failed to check: %v", err)
	}
	if !queued {
		t.Error("expected TASK-RUNNING to be queued (in queue = queued or running)")
	}

	// Check completed task
	queued, err = store.IsTaskQueued("TASK-DONE", "/project")
	if err != nil {
		t.Fatalf("failed to check: %v", err)
	}
	if queued {
		t.Error("expected TASK-DONE to NOT be queued")
	}

	// Check non-existent task
	queued, err = store.IsTaskQueued("TASK-NONEXISTENT", "/project")
	if err != nil {
		t.Fatalf("failed to check: %v", err)
	}
	if queued {
		t.Error("expected TASK-NONEXISTENT to NOT be queued")
	}

	// GH-4276: same task_id queued in a DIFFERENT project must not report
	// as queued here — task_id is not unique across projects (fresh repos
	// all start numbering at #1).
	queued, err = store.IsTaskQueued("TASK-QUEUED", "/other-project")
	if err != nil {
		t.Fatalf("failed to check: %v", err)
	}
	if queued {
		t.Error("expected TASK-QUEUED in /other-project to NOT be queued (cross-project collision)")
	}
}

func TestStore_GetStaleRunningExecutions(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	// We need to insert executions with specific created_at times
	// Since SaveExecution uses CURRENT_TIMESTAMP, we'll test with a very short duration

	exec := &memory.Execution{
		ID:          "exec-stale",
		TaskID:      "TASK-STALE",
		ProjectPath: "/project",
		Status:      "running",
	}
	if err := store.SaveExecution(exec); err != nil {
		t.Fatalf("failed to save execution: %v", err)
	}

	// With 0 duration, even a just-created task is stale
	stale, err := store.GetStaleRunningExecutions(0)
	if err != nil {
		t.Fatalf("failed to get stale: %v", err)
	}
	if len(stale) != 1 {
		t.Errorf("expected 1 stale execution, got %d", len(stale))
	}

	// With very long duration, nothing is stale
	stale, err = store.GetStaleRunningExecutions(24 * time.Hour)
	if err != nil {
		t.Fatalf("failed to get stale: %v", err)
	}
	if len(stale) != 0 {
		t.Errorf("expected 0 stale executions with long duration, got %d", len(stale))
	}
}

func TestDispatcher_RecoverStaleTasks(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	// Insert a "stale" running task (we use 0 duration to make it immediately stale)
	exec := &memory.Execution{
		ID:          "exec-recover",
		TaskID:      "TASK-RECOVER",
		ProjectPath: "/project",
		Status:      "running",
	}
	if err := store.SaveExecution(exec); err != nil {
		t.Fatalf("failed to save execution: %v", err)
	}

	// Create dispatcher with 0 stale duration
	config := &DispatcherConfig{
		StaleTaskDuration: 0, // Everything is stale
	}
	runner := NewRunner()
	dispatcher := NewDispatcher(store, runner, config)

	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	// Check that the task was marked stalled (not re-queued — re-queuing
	// without a worker just recreates the orphan; not failed — a stale
	// running row is liveness-loss, not a genuine failure, GH-4817).
	updated, err := store.GetExecution("exec-recover")
	if err != nil {
		t.Fatalf("failed to get execution: %v", err)
	}

	if updated.Status != "stalled" {
		t.Errorf("expected recovered task to have status 'stalled', got '%s'", updated.Status)
	}
}

func TestProjectWorker_Status(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	runner := NewRunner()
	// Use logging.WithComponent to get a proper logger
	log := slog.Default()
	worker := NewProjectWorker("/test/project", store, runner, log)

	status := worker.Status()

	if status.ProjectPath != "/test/project" {
		t.Errorf("expected project path /test/project, got %s", status.ProjectPath)
	}

	if status.IsProcessing {
		t.Error("expected worker to not be processing initially")
	}

	if status.CurrentTaskID != "" {
		t.Errorf("expected no current task, got %s", status.CurrentTaskID)
	}
}

func TestDispatcher_ExecutionStatusPath(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	runner := NewRunner()
	dispatcher := NewDispatcher(store, runner, nil)

	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	ctx := context.Background()

	// Queue a task
	task := &Task{
		ID:          "TEST-STATUS-PATH",
		Title:       "Status Path Test",
		Description: "Test description",
		ProjectPath: filepath.Join(os.TempDir(), "test-status-path"),
	}

	execID, err := dispatcher.QueueTask(ctx, task)
	if err != nil {
		t.Fatalf("failed to queue task: %v", err)
	}

	// Check execution status
	exec, err := dispatcher.GetExecutionStatus(execID)
	if err != nil {
		t.Fatalf("failed to get execution status: %v", err)
	}

	// Status should be queued or running (worker might have picked it up)
	if exec.Status != "queued" && exec.Status != "running" && exec.Status != "failed" {
		t.Errorf("unexpected execution status: %s", exec.Status)
	}
}

func TestRecoverStaleTasks_QueuedAndRunning(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	// Insert a stale running task and a stale queued task for the same
	// project — mirrors the GH-3714/3715/3716 restart incident: a crashed
	// worker leaves a "running" orphan while its FIFO siblings sit "queued".
	executions := []*memory.Execution{
		{ID: "exec-stale-run", TaskID: "TASK-RUN", ProjectPath: "/project", Status: "running"},
		{ID: "exec-stale-q", TaskID: "TASK-Q", ProjectPath: "/project", Status: "queued"},
		{ID: "exec-ok", TaskID: "TASK-OK", ProjectPath: "/project", Status: "completed"},
	}
	for _, exec := range executions {
		if err := store.SaveExecution(exec); err != nil {
			t.Fatalf("failed to save execution: %v", err)
		}
	}

	// Use 0 thresholds so everything is stale immediately.
	config := &DispatcherConfig{
		StaleRunningThreshold: 0,
		StaleQueuedThreshold:  0,
		StaleRecoveryInterval: time.Hour, // won't tick in this test
	}
	runner := NewRunner()
	dispatcher := NewDispatcher(store, runner, config)

	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	// The orphaned RUNNING task (crashed worker) is still reaped — unaffected
	// by GH-3732, since recoverStaleRunningTasks runs before queue adoption
	// creates any workers.
	exec, err := store.GetExecution("exec-stale-run")
	if err != nil {
		t.Fatalf("failed to get execution: %v", err)
	}
	if exec.Status != "stalled" {
		t.Errorf("expected exec-stale-run to be 'stalled', got '%s'", exec.Status)
	}

	// GH-3732: the queued sibling must NOT be reaped as an orphan — its
	// project gets re-adopted at Start, so a real worker should pick it up
	// instead of the stale-queued reap wrongly canceling it.
	exec, err = store.GetExecution("exec-stale-q")
	if err != nil {
		t.Fatalf("failed to get execution: %v", err)
	}
	if exec.Status == "canceled" && exec.Error == "queued task orphaned by restart; project no longer configured" {
		t.Errorf("expected exec-stale-q to be adopted, not reaped as an orphan (error=%q)", exec.Error)
	}

	status := dispatcher.GetWorkerStatus()
	if _, ok := status["/project"]; !ok {
		t.Errorf("expected a re-adopted worker for /project, got workers: %v", status)
	}

	// Completed task should be untouched.
	exec, err = store.GetExecution("exec-ok")
	if err != nil {
		t.Fatalf("failed to get execution: %v", err)
	}
	if exec.Status != "completed" {
		t.Errorf("expected completed task to remain 'completed', got '%s'", exec.Status)
	}
}

func TestRecoverStaleTasks_RunningSkipsWhenLiveWorker(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	exec := &memory.Execution{ID: "exec-live-run", TaskID: "TASK-LR", ProjectPath: "/project-live", Status: "running"}
	if err := store.SaveExecution(exec); err != nil {
		t.Fatalf("failed to save execution: %v", err)
	}

	config := &DispatcherConfig{
		StaleRunningThreshold: 0,
		StaleQueuedThreshold:  0,
		StaleRecoveryInterval: time.Hour,
	}
	runner := NewRunner()
	dispatcher := NewDispatcher(store, runner, config)

	// Inject a live worker for the project so the reaper should skip it.
	dispatcher.mu.Lock()
	dispatcher.workers["/project-live"] = &ProjectWorker{projectPath: "/project-live"}
	dispatcher.mu.Unlock()

	dispatcher.recoverStaleTasks()

	got, err := store.GetExecution("exec-live-run")
	if err != nil {
		t.Fatalf("failed to get execution: %v", err)
	}
	if got.Status != "running" {
		t.Errorf("expected running task with live worker to remain 'running', got '%s'", got.Status)
	}
}

func TestRecoverStaleTasks_QueuedSkipsWhenLiveWorker(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	exec := &memory.Execution{ID: "exec-live-q", TaskID: "TASK-LQ", ProjectPath: "/project-live", Status: "queued"}
	if err := store.SaveExecution(exec); err != nil {
		t.Fatalf("failed to save execution: %v", err)
	}

	config := &DispatcherConfig{
		StaleRunningThreshold: 0,
		StaleQueuedThreshold:  0,
		StaleRecoveryInterval: time.Hour,
	}
	runner := NewRunner()
	dispatcher := NewDispatcher(store, runner, config)

	dispatcher.mu.Lock()
	dispatcher.workers["/project-live"] = &ProjectWorker{projectPath: "/project-live"}
	dispatcher.mu.Unlock()

	dispatcher.recoverStaleTasks()

	got, err := store.GetExecution("exec-live-q")
	if err != nil {
		t.Fatalf("failed to get execution: %v", err)
	}
	if got.Status != "queued" {
		t.Errorf("expected queued task with live worker to remain 'queued', got '%s'", got.Status)
	}
}

// TestRecoverStaleRunningTasks_HealsToCompletedWhenBranchMerged is the GH-4092
// regression guard: a stale "running" row whose own branch already has a
// merged PR (autopilot shipped the work; only the row's own status update
// raced the reap) must heal to "completed" with the PR URL recorded — not
// "failed". Live incident: GH-4084 was marked failed 3 seconds after its PR
// #4089 merged.
func TestRecoverStaleRunningTasks_HealsToCompletedWhenBranchMerged(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	exec := &memory.Execution{ID: "exec-merged-run", TaskID: "GH-4092", ProjectPath: "/project-merged", Status: "running"}
	if err := store.SaveExecution(exec); err != nil {
		t.Fatalf("failed to save execution: %v", err)
	}

	const mergedPRURL = "https://github.com/qf-studio/pilot/pull/4089"
	origCheck := staleRunningMergedPRCheck
	staleRunningMergedPRCheck = func(_ context.Context, projectPath, branch string) (string, error) {
		if projectPath == "/project-merged" && branch == "pilot/GH-4092" {
			return mergedPRURL, nil
		}
		return "", nil
	}
	defer func() { staleRunningMergedPRCheck = origCheck }()

	config := &DispatcherConfig{
		StaleRunningThreshold: 0,
		StaleQueuedThreshold:  0,
		StaleRecoveryInterval: time.Hour,
	}
	runner := NewRunner()
	dispatcher := NewDispatcher(store, runner, config)

	dispatcher.recoverStaleRunningTasks()

	got, err := store.GetExecution("exec-merged-run")
	if err != nil {
		t.Fatalf("failed to get execution: %v", err)
	}
	if got.Status != "completed" {
		t.Errorf("expected stale running task with merged branch PR to heal to 'completed', got %q (error=%q)", got.Status, got.Error)
	}
	if got.PRUrl != mergedPRURL {
		t.Errorf("expected pr_url = %q, got %q", mergedPRURL, got.PRUrl)
	}
}

// TestRecoverStaleRunningTasks_HealsUsingRecordedBranchNotTaskID is the
// GH-4409 regression guard for finding #2 in the #4403 review: a decomposed
// subtask's real work lands on its PARENT's branch (decompose.go stamps
// subtask.Branch = parent.Branch before the subtask ever runs), not a branch
// reconstructed from the subtask's own task ID. A stale "running" row for a
// subtask (e.g. GH-4393-5) whose recorded TaskBranch is the parent's branch
// (pilot/GH-4393) must probe THAT branch for a merged PR — probing the
// reconstructed "pilot/GH-4393-5" finds nothing, since nothing ever pushes
// there, so the heal is missed and the child re-runs already-shipped work.
func TestRecoverStaleRunningTasks_HealsUsingRecordedBranchNotTaskID(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	exec := &memory.Execution{
		ID: "exec-subtask-run", TaskID: "GH-4393-5", ProjectPath: "/project-epic",
		Status: "running", TaskBranch: "pilot/GH-4393",
	}
	if err := store.SaveExecution(exec); err != nil {
		t.Fatalf("failed to save execution: %v", err)
	}

	const mergedPRURL = "https://github.com/qf-studio/pilot/pull/4393"
	origCheck := staleRunningMergedPRCheck
	staleRunningMergedPRCheck = func(_ context.Context, projectPath, branch string) (string, error) {
		if branch == "pilot/GH-4393-5" {
			t.Errorf("staleRunningMergedPRCheck probed the reconstructed subtask branch %q instead of the recorded parent branch", branch)
		}
		if projectPath == "/project-epic" && branch == "pilot/GH-4393" {
			return mergedPRURL, nil
		}
		return "", nil
	}
	defer func() { staleRunningMergedPRCheck = origCheck }()

	config := &DispatcherConfig{
		StaleRunningThreshold: 0,
		StaleQueuedThreshold:  0,
		StaleRecoveryInterval: time.Hour,
	}
	dispatcher := NewDispatcher(store, NewRunner(), config)
	dispatcher.recoverStaleRunningTasks()

	got, err := store.GetExecution("exec-subtask-run")
	if err != nil {
		t.Fatalf("failed to get execution: %v", err)
	}
	if got.Status != "completed" {
		t.Errorf("expected subtask row with merged parent branch to heal to 'completed', got %q (error=%q)", got.Status, got.Error)
	}
	if got.PRUrl != mergedPRURL {
		t.Errorf("expected pr_url = %q, got %q", mergedPRURL, got.PRUrl)
	}
}

// TestRecoverStaleRunningTasks_MarksStalledWhenNoMergedPR guards the negative
// case: a genuinely orphaned running row (no live worker, no merged PR on its
// branch) must still be marked "stalled" — the GH-4092 healing path must not
// swallow real orphans.
func TestRecoverStaleRunningTasks_MarksStalledWhenNoMergedPR(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	exec := &memory.Execution{ID: "exec-orphan-run", TaskID: "GH-9999", ProjectPath: "/project-orphan", Status: "running"}
	if err := store.SaveExecution(exec); err != nil {
		t.Fatalf("failed to save execution: %v", err)
	}

	origCheck := staleRunningMergedPRCheck
	staleRunningMergedPRCheck = func(_ context.Context, _, _ string) (string, error) {
		return "", nil
	}
	defer func() { staleRunningMergedPRCheck = origCheck }()

	config := &DispatcherConfig{
		StaleRunningThreshold: 0,
		StaleQueuedThreshold:  0,
		StaleRecoveryInterval: time.Hour,
	}
	runner := NewRunner()
	dispatcher := NewDispatcher(store, runner, config)

	dispatcher.recoverStaleRunningTasks()

	got, err := store.GetExecution("exec-orphan-run")
	if err != nil {
		t.Fatalf("failed to get execution: %v", err)
	}
	if got.Status != "stalled" {
		t.Errorf("expected genuinely orphaned running task to be marked 'stalled', got %q", got.Status)
	}
}

// TestRecoverStaleRunningTasks_SkipsWhenOpenPRExists is the GH-4423 regression
// test for finding 1's second half: an OPEN PR on the task's branch — the
// normal state for minutes-to-hours while CI/review runs — must be treated as
// liveness evidence exactly like a merged PR, not "no evidence" that gets the
// row marked failed. Before this fix, staleRunningMergedPRCheck alone
// couldn't see this and any task whose review outlasted StaleRunningThreshold
// got marked failed on the next reap tick despite already having shipped a PR.
func TestRecoverStaleRunningTasks_SkipsWhenOpenPRExists(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	exec := &memory.Execution{ID: "exec-open-pr-run", TaskID: "GH-4423-E", ProjectPath: "/project-open-pr", Status: "running"}
	if err := store.SaveExecution(exec); err != nil {
		t.Fatalf("failed to save execution: %v", err)
	}

	origMergedCheck := staleRunningMergedPRCheck
	staleRunningMergedPRCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
	defer func() { staleRunningMergedPRCheck = origMergedCheck }()

	const openPRURL = "https://github.com/qf-studio/pilot/pull/4422"
	origOpenCheck := staleRunningOpenPRCheck
	staleRunningOpenPRCheck = func(_ context.Context, projectPath, branch string) (string, error) {
		if projectPath == "/project-open-pr" && branch == "pilot/GH-4423-E" {
			return openPRURL, nil
		}
		return "", nil
	}
	defer func() { staleRunningOpenPRCheck = origOpenCheck }()

	config := &DispatcherConfig{StaleRunningThreshold: 0, StaleQueuedThreshold: 0, StaleRecoveryInterval: time.Hour}
	dispatcher := NewDispatcher(store, NewRunner(), config)

	resetCount := dispatcher.recoverStaleRunningTasks()
	if resetCount != 0 {
		t.Errorf("expected resetCount=0 (open PR is liveness, not a reap), got %d", resetCount)
	}

	got, err := store.GetExecution("exec-open-pr-run")
	if err != nil {
		t.Fatalf("failed to get execution: %v", err)
	}
	if got.Status != "running" {
		t.Errorf("expected row with an open PR to remain 'running' (not failed/completed), got %q", got.Status)
	}

	events, err := store.ListExecutionEvents("exec-open-pr-run")
	if err != nil {
		t.Fatalf("ListExecutionEvents failed: %v", err)
	}
	if len(events) != 0 {
		t.Errorf("expected no execution events for a skipped (still-live) row, got %d: %+v", len(events), events)
	}
}

// TestRecoverStaleRunningTasks_CASRejectsRaceWithCompletion is the GH-4423
// regression test for finding 1's TOCTOU: if the row's own worker completes
// it for real in the gap between the reaper's evidence-gathering
// (staleRunningMergedPRCheck's GitHub round trip here) and the reaper's final
// "mark failed" write, that final write must be rejected instead of
// silently stamping the completed row failed. The merged-PR-check override
// below simulates the race by completing the row as a side effect, mirroring
// a concurrent writer finishing the task mid-reap.
func TestRecoverStaleRunningTasks_CASRejectsRaceWithCompletion(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	exec := &memory.Execution{ID: "exec-race-run", TaskID: "GH-4423-F", ProjectPath: "/project-race", Status: "running"}
	if err := store.SaveExecution(exec); err != nil {
		t.Fatalf("failed to save execution: %v", err)
	}

	const racingPRURL = "https://github.com/qf-studio/pilot/pull/4424"

	origMergedCheck := staleRunningMergedPRCheck
	staleRunningMergedPRCheck = func(_ context.Context, _, _ string) (string, error) {
		// Simulate the real worker completing this exact row for real,
		// concurrently with this reap tick's evidence-gathering — the row is
		// now genuinely 'completed' by the time the reaper reaches its final
		// write below, but this check itself reports "no merge evidence"
		// (mirroring the check having run before the race landed).
		if err := store.MarkExecutionCompleted("exec-race-run", racingPRURL, "cafefeed", 1234); err != nil {
			t.Fatalf("failed to simulate racing completion: %v", err)
		}
		return "", nil
	}
	defer func() { staleRunningMergedPRCheck = origMergedCheck }()

	origOpenCheck := staleRunningOpenPRCheck
	staleRunningOpenPRCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
	defer func() { staleRunningOpenPRCheck = origOpenCheck }()

	config := &DispatcherConfig{StaleRunningThreshold: 0, StaleQueuedThreshold: 0, StaleRecoveryInterval: time.Hour}
	dispatcher := NewDispatcher(store, NewRunner(), config)

	resetCount := dispatcher.recoverStaleRunningTasks()
	if resetCount != 0 {
		t.Errorf("expected resetCount=0 — the CAS guard must reject the failed-write, got %d", resetCount)
	}

	got, err := store.GetExecution("exec-race-run")
	if err != nil {
		t.Fatalf("failed to get execution: %v", err)
	}
	if got.Status != "completed" {
		t.Errorf("expected the racing completion to survive the reap ('completed'), got %q (error=%q)", got.Status, got.Error)
	}
	if got.PRUrl != racingPRURL {
		t.Errorf("expected pr_url from the racing completion to survive, got %q", got.PRUrl)
	}

	// The reaper must not have recorded a stale_running-failed audit event
	// over the real completion — only evidence of the reap's own outcome
	// (none, since the write was rejected) may exist.
	events, err := store.ListExecutionEvents("exec-race-run")
	if err != nil {
		t.Fatalf("ListExecutionEvents failed: %v", err)
	}
	for _, e := range events {
		if e.Stage == memory.StageFailed {
			t.Errorf("expected no stale_running-failed event over a racing completion, got %+v", e)
		}
	}
}

// TestRecoverStaleRunningTasks_WritesExecutionEvent verifies GH-4101: marking
// a stale running task failed also writes an execution_events row, closing
// the gap where a restart/orphan-driven terminal transition was invisible in
// the audit trail (the root-causing gap in the 2026-07-08 GH-4050
// duplicate-execution incident, where execution_events for 5ce9bc2c simply
// stopped with no terminal entry).
func TestRecoverStaleRunningTasks_WritesExecutionEvent(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	exec := &memory.Execution{ID: "exec-event-run", TaskID: "GH-4101-A", ProjectPath: "/project-event", Status: "running"}
	if err := store.SaveExecution(exec); err != nil {
		t.Fatalf("failed to save execution: %v", err)
	}

	origCheck := staleRunningMergedPRCheck
	staleRunningMergedPRCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
	defer func() { staleRunningMergedPRCheck = origCheck }()

	config := &DispatcherConfig{StaleRunningThreshold: 0, StaleQueuedThreshold: 0, StaleRecoveryInterval: time.Hour}
	dispatcher := NewDispatcher(store, NewRunner(), config)

	dispatcher.recoverStaleRunningTasks()

	events, err := store.ListExecutionEvents("exec-event-run")
	if err != nil {
		t.Fatalf("ListExecutionEvents failed: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("expected 1 execution event, got %d: %+v", len(events), events)
	}
	if events[0].Stage != memory.StageStalled {
		t.Errorf("expected stage %q, got %q", memory.StageStalled, events[0].Stage)
	}
	if !strings.Contains(events[0].Detail, "stale_running recovered after restart") {
		t.Errorf("expected detail to explain the stale_running recovery reason, got %q", events[0].Detail)
	}
}

// TestRecoverStaleRunningTasks_HealToCompleted_WritesExecutionEvent verifies
// the GH-4092 heal-to-completed branch (a stale "running" row whose branch PR
// already merged) also writes an execution_events row (GH-4101) — not just
// the fail branch.
func TestRecoverStaleRunningTasks_HealToCompleted_WritesExecutionEvent(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	exec := &memory.Execution{ID: "exec-event-heal", TaskID: "GH-4101-B", ProjectPath: "/project-event-heal", Status: "running"}
	if err := store.SaveExecution(exec); err != nil {
		t.Fatalf("failed to save execution: %v", err)
	}

	const mergedPRURL = "https://github.com/qf-studio/pilot/pull/9001"
	origCheck := staleRunningMergedPRCheck
	staleRunningMergedPRCheck = func(_ context.Context, projectPath, branch string) (string, error) {
		if projectPath == "/project-event-heal" && branch == "pilot/GH-4101-B" {
			return mergedPRURL, nil
		}
		return "", nil
	}
	defer func() { staleRunningMergedPRCheck = origCheck }()

	config := &DispatcherConfig{StaleRunningThreshold: 0, StaleQueuedThreshold: 0, StaleRecoveryInterval: time.Hour}
	dispatcher := NewDispatcher(store, NewRunner(), config)

	dispatcher.recoverStaleRunningTasks()

	events, err := store.ListExecutionEvents("exec-event-heal")
	if err != nil {
		t.Fatalf("ListExecutionEvents failed: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("expected 1 execution event, got %d: %+v", len(events), events)
	}
	if events[0].Stage != memory.StageCompleted {
		t.Errorf("expected stage %q, got %q", memory.StageCompleted, events[0].Stage)
	}
	if !strings.Contains(events[0].Detail, mergedPRURL) {
		t.Errorf("expected detail to mention the merged PR URL, got %q", events[0].Detail)
	}
}

// TestRecoverStaleRunningTasks_FateReconstructableFromEventsAlone is the
// GH-4101 acceptance test mirroring the GH-4050 incident: reconstruct a
// restart-orphaned execution's fate using ONLY execution_events (never
// consulting executions.status), the same investigative path that was
// unavailable during the incident because the timeline simply stopped.
func TestRecoverStaleRunningTasks_FateReconstructableFromEventsAlone(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	const execID = "exec-fate-run"
	exec := &memory.Execution{ID: execID, TaskID: "GH-4101-D", ProjectPath: "/project-fate", Status: "running"}
	if err := store.SaveExecution(exec); err != nil {
		t.Fatalf("failed to save execution: %v", err)
	}

	origCheck := staleRunningMergedPRCheck
	staleRunningMergedPRCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
	defer func() { staleRunningMergedPRCheck = origCheck }()

	config := &DispatcherConfig{StaleRunningThreshold: 0, StaleQueuedThreshold: 0, StaleRecoveryInterval: time.Hour}
	dispatcher := NewDispatcher(store, NewRunner(), config)
	dispatcher.recoverStaleRunningTasks()

	// Reconstruct fate from execution_events alone — deliberately never call
	// store.GetExecution here.
	events, err := store.ListExecutionEvents(execID)
	if err != nil {
		t.Fatalf("ListExecutionEvents failed: %v", err)
	}
	if len(events) == 0 {
		t.Fatal("execution_events timeline is empty — fate is unrecoverable from events alone (the GH-4050 gap)")
	}
	last := events[len(events)-1]
	if last.Stage != memory.StageStalled {
		t.Fatalf("reconstructed fate from events: last stage = %q, want %q (liveness-loss, not a genuine failure)", last.Stage, memory.StageStalled)
	}
	if !strings.Contains(last.Detail, "recovered after restart") {
		t.Errorf("reconstructed fate from events: detail %q does not explain the restart-driven recovery", last.Detail)
	}
}

// TestProcessQueue_MergedPRPreflight_SkipsBackend is the GH-4141 Phase 3
// regression test: a queued task whose branch already has a merged PR (e.g.
// a poller-retry duplicate of a sub-issue the epic already shipped, TASK-394)
// must complete from the pre-flight check alone — zero backend invocations —
// instead of burning a full Claude run to rediscover "no new commit" as a
// no_op.
func TestProcessQueue_MergedPRPreflight_SkipsBackend(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	const projectPath = "/project-merged-preflight"
	const branch = "pilot/GH-8001"
	const mergedPRURL = "https://github.com/qf-studio/pilot/pull/8001"

	exec := &memory.Execution{
		ID:           "exec-preflight-merged",
		TaskID:       "GH-8001",
		ProjectPath:  projectPath,
		Status:       "queued",
		TaskBranch:   branch,
		TaskCreatePR: true,
	}
	if err := store.SaveExecution(exec); err != nil {
		t.Fatalf("failed to save execution: %v", err)
	}

	origCheck := mergedPRPreflightCheck
	mergedPRPreflightCheck = func(_ context.Context, gotProjectPath, gotBranch string) (string, error) {
		if gotProjectPath == projectPath && gotBranch == branch {
			return mergedPRURL, nil
		}
		return "", nil
	}
	defer func() { mergedPRPreflightCheck = origCheck }()

	backend := &mockFixedBackend{result: &BackendResult{Success: true, Output: "should never run"}}
	runner := NewRunnerWithBackend(backend)
	worker := NewProjectWorker(projectPath, store, runner, slog.Default())

	worker.processQueue(context.Background())

	backend.mu.Lock()
	count := backend.execCount
	backend.mu.Unlock()
	if count != 0 {
		t.Errorf("expected zero backend invocations (pre-flight short-circuit), got %d", count)
	}

	got, err := store.GetExecution(exec.ID)
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	if got.Status != "completed" {
		t.Errorf("expected status 'completed', got %q", got.Status)
	}
	if got.PRUrl != mergedPRURL {
		t.Errorf("expected pr_url %q, got %q", mergedPRURL, got.PRUrl)
	}
}

// TestProcessQueue_MergedPRPreflight_UnmergedBranchProceedsNormally is the
// GH-4141 Phase 3 negative case: a queued task whose branch has no merged PR
// (e.g. still open, or no PR at all) must proceed through the normal
// execution path unchanged — the backend is still invoked.
func TestProcessQueue_MergedPRPreflight_UnmergedBranchProceedsNormally(t *testing.T) {
	const branch = "pilot/GH-8002"
	dir := setupPRGuardRepo(t, branch, false) // no additional commits

	store, cleanup := setupTestStore(t)
	defer cleanup()

	exec := &memory.Execution{
		ID:           "exec-preflight-unmerged",
		TaskID:       "GH-8002",
		ProjectPath:  dir,
		Status:       "queued",
		TaskBranch:   branch,
		TaskCreatePR: true,
	}
	if err := store.SaveExecution(exec); err != nil {
		t.Fatalf("failed to save execution: %v", err)
	}

	origCheck := mergedPRPreflightCheck
	mergedPRPreflightCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
	defer func() { mergedPRPreflightCheck = origCheck }()

	// Backend always succeeds but makes no git commits (mirrors
	// TestRunner_PRCreate_EmptyBranch_TriggersRetry's no-commit guard setup).
	backend := &mockFixedBackend{result: &BackendResult{Success: true, Output: "analysis complete"}}
	runner := NewRunnerWithBackend(backend)
	runner.skipPreflightChecks = true
	runner.config = &BackendConfig{UseWorktree: boolPtr(false), SkipSelfReview: true}
	worker := NewProjectWorker(dir, store, runner, slog.Default())

	worker.processQueue(context.Background())

	backend.mu.Lock()
	count := backend.execCount
	backend.mu.Unlock()
	if count == 0 {
		t.Error("expected the backend to be invoked (no merged PR found) — pre-flight must not have short-circuited")
	}

	got, err := store.GetExecution(exec.ID)
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	if got.PRUrl != "" {
		t.Errorf("expected no pr_url recorded (no merged PR short-circuit should have fired), got %q", got.PRUrl)
	}
}

// TestProcessQueue_NoCommitFailure_CardBecomesNoOp is the GH-4490 subtask 2
// regression test: a queued task whose backend succeeds but produces no git
// commits classifies to the "no_op" executions status (TerminalStatus's
// no_changes signature). Before this fix, the dispatcher's terminal-outcome
// branch only called EmitProgress — which drives phase/progress but never
// the Monitor's Status field — so the dashboard card stayed at
// running/100% until the periodic reconciler's next tick (subtask 1's
// backstop) caught up. The card must now transition to a terminal,
// non-failure state (StatusNoOp, not StatusFailed) on this same event path.
func TestProcessQueue_NoCommitFailure_CardBecomesNoOp(t *testing.T) {
	const branch = "pilot/GH-8003"
	dir := setupPRGuardRepo(t, branch, false) // no additional commits

	store, cleanup := setupTestStore(t)
	defer cleanup()

	exec := &memory.Execution{
		ID:           "exec-no-commit-card",
		TaskID:       "GH-8003",
		ProjectPath:  dir,
		Status:       "queued",
		TaskBranch:   branch,
		TaskCreatePR: true,
	}
	if err := store.SaveExecution(exec); err != nil {
		t.Fatalf("failed to save execution: %v", err)
	}

	origCheck := mergedPRPreflightCheck
	mergedPRPreflightCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
	defer func() { mergedPRPreflightCheck = origCheck }()

	// Backend always succeeds but makes no git commits — the same no-commit
	// setup TestRunner_PRCreate_EmptyBranch_TriggersRetry uses, which
	// classifies to TerminalStatus "no_op" via the no_changes signature.
	backend := &mockFixedBackend{result: &BackendResult{Success: true, Output: "analysis complete"}}
	runner := NewRunnerWithBackend(backend)
	runner.skipPreflightChecks = true
	runner.config = &BackendConfig{UseWorktree: boolPtr(false), SkipSelfReview: true}

	monitor := NewMonitor()
	monitor.Register(exec.TaskID, "no-commit test task", "")
	monitor.Queue(exec.TaskID)
	runner.SetMonitor(monitor)

	worker := NewProjectWorker(dir, store, runner, slog.Default())

	worker.processQueue(context.Background())

	got, err := store.GetExecution(exec.ID)
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	if got.Status != "no_op" {
		t.Fatalf("expected execution status 'no_op', got %q (test setup drifted from TerminalStatus classification)", got.Status)
	}

	state, ok := monitor.Get(exec.TaskID)
	if !ok {
		t.Fatal("task not found in monitor after processQueue")
	}
	if state.Status != StatusNoOp {
		t.Errorf("card Status = %s, want %s (card must not stay running or read as a generic failure)", state.Status, StatusNoOp)
	}
	if state.CompletedAt == nil {
		t.Error("expected CompletedAt to be set — card must be terminal, not stuck at running")
	}
}

// TestProcessQueue_TerminalSuccessLedger_SkipsBackend is the GH-4184
// regression test for the 17:48->18:12 race: the poller's re-arm guard
// decided "not yet completed" at poll time and let a retry queue; the
// genuine completion landed in the TASK-394 execution ledger before the
// dispatcher picked the duplicate row up, with no GitHub-side signal (no
// status labels, no merged PR yet visible) to catch it. Seed the ledger
// directly with a completed row and force the merged-PR preflight to report
// nothing found — mimicking labels/state that were mutated away between poll
// and pickup — so only the ledger guard itself can explain a skip.
func TestProcessQueue_TerminalSuccessLedger_SkipsBackend(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	const projectPath = "/project-terminal-ledger"
	const taskID = "GH-9001"
	const priorPRURL = "https://github.com/qf-studio/pilot/pull/9001"

	// Seed the ledger: a prior execution row for this task already completed
	// with a real deliverable (the TASK-394 "running"->"completed" row).
	priorExec := &memory.Execution{
		ID:          "exec-terminal-success-prior",
		TaskID:      taskID,
		ProjectPath: projectPath,
		Status:      "running",
	}
	if err := store.SaveExecution(priorExec); err != nil {
		t.Fatalf("failed to save prior execution: %v", err)
	}
	if err := store.MarkExecutionCompleted(priorExec.ID, priorPRURL, "deadbeef", 1000); err != nil {
		t.Fatalf("failed to mark prior execution completed: %v", err)
	}

	// A second, freshly queued row for the SAME task — the duplicate that
	// reached dispatcher pickup after the poller's poll-time check missed
	// the completion above.
	dupExec := &memory.Execution{
		ID:          "exec-terminal-success-dup",
		TaskID:      taskID,
		ProjectPath: projectPath,
		Status:      "queued",
		TaskBranch:  "pilot/GH-9001",
	}
	if err := store.SaveExecution(dupExec); err != nil {
		t.Fatalf("failed to save duplicate execution: %v", err)
	}

	// Force the pre-existing merged-PR preflight to report nothing — even
	// with that signal absent (mutated labels/state), the ledger guard alone
	// must refuse to dispatch.
	origCheck := mergedPRPreflightCheck
	mergedPRPreflightCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
	defer func() { mergedPRPreflightCheck = origCheck }()

	backend := &mockFixedBackend{result: &BackendResult{Success: true, Output: "should never run"}}
	runner := NewRunnerWithBackend(backend)
	worker := NewProjectWorker(projectPath, store, runner, slog.Default())

	worker.processQueue(context.Background())

	backend.mu.Lock()
	count := backend.execCount
	backend.mu.Unlock()
	if count != 0 {
		t.Errorf("expected zero backend invocations (terminal-success ledger guard), got %d", count)
	}

	got, err := store.GetExecution(dupExec.ID)
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	if got.Status != "completed" {
		t.Errorf("expected duplicate row status 'completed' (ledger-guarded), got %q", got.Status)
	}
	if got.PRUrl != priorPRURL {
		t.Errorf("expected duplicate row to carry prior pr_url %q, got %q", priorPRURL, got.PRUrl)
	}
}

// TestProcessQueue_CrossTaskIDGuard is the GH-4216 (Defect A, fix 3) table
// test for the cross-task-id dispatch guard: an epic parent task_id that
// recorded a StageDecomposed ledger event must not be re-dispatched as a
// fresh top-level task (re-implementing already-shipped work, the GH-4211
// repro) once every child it decomposed into has a genuine completed
// execution — but must still run normally when any child is incomplete
// (existing epic-resume behavior).
func TestProcessQueue_CrossTaskIDGuard(t *testing.T) {
	tests := []struct {
		name             string
		childStatuses    []string // one completed execution row per child, "" = no row at all
		wantBackendCalls int
		wantStatus       string
	}{
		{
			name:             "all children completed skips re-implementation",
			childStatuses:    []string{"completed", "completed"},
			wantBackendCalls: 0,
			wantStatus:       "completed",
		},
		{
			name:             "one child incomplete falls through to normal dispatch",
			childStatuses:    []string{"completed", "running"},
			wantBackendCalls: 1,
			wantStatus:       "completed", // mockFixedBackend succeeds; runner marks it completed
		},
		{
			name:             "no completed rows for either child falls through to normal dispatch",
			childStatuses:    []string{"", ""},
			wantBackendCalls: 1,
			wantStatus:       "completed",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()

			const parentTaskID = "GH-4211"
			projectPath := setupPRGuardRepo(t, "pilot/GH-4211", false)

			parentExec := &memory.Execution{
				ID:          "exec-4211-failed",
				TaskID:      parentTaskID,
				ProjectPath: projectPath,
				Status:      "failed",
				TaskBranch:  "pilot/GH-4211",
			}
			if err := store.SaveExecution(parentExec); err != nil {
				t.Fatalf("failed to save parent execution: %v", err)
			}
			if err := store.InsertExecutionEvent(parentExec.ID, memory.StageDecomposed,
				"decomposed into 2 children: #4212, #4213"); err != nil {
				t.Fatalf("failed to insert decomposed event: %v", err)
			}

			children := []string{"GH-4212", "GH-4213"}
			for i, status := range tc.childStatuses {
				if status == "" {
					continue
				}
				childExec := &memory.Execution{
					ID:          fmt.Sprintf("exec-%s", children[i]),
					TaskID:      children[i],
					ProjectPath: projectPath,
					Status:      status,
				}
				if status == "completed" {
					childExec.PRUrl = fmt.Sprintf("https://github.com/qf-studio/pilot/pull/%s", strings.TrimPrefix(children[i], "GH-"))
				}
				if err := store.SaveExecution(childExec); err != nil {
					t.Fatalf("failed to save child execution: %v", err)
				}
			}

			// A freshly re-queued row for the parent task_id — the GH-4211 repro's
			// re-poll re-dispatch.
			requeued := &memory.Execution{
				ID:          "exec-4211-requeued",
				TaskID:      parentTaskID,
				ProjectPath: projectPath,
				Status:      "queued",
				TaskBranch:  "pilot/GH-4211",
			}
			if err := store.SaveExecution(requeued); err != nil {
				t.Fatalf("failed to save requeued execution: %v", err)
			}

			origCheck := mergedPRPreflightCheck
			mergedPRPreflightCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
			defer func() { mergedPRPreflightCheck = origCheck }()

			backend := &mockFixedBackend{result: &BackendResult{Success: true, Output: "ok"}}
			runner := NewRunnerWithBackend(backend)
			runner.skipPreflightChecks = true
			runner.config = &BackendConfig{UseWorktree: boolPtr(false), SkipSelfReview: true}
			worker := NewProjectWorker(projectPath, store, runner, slog.Default())

			worker.processQueue(context.Background())

			backend.mu.Lock()
			count := backend.execCount
			backend.mu.Unlock()
			if count != tc.wantBackendCalls {
				t.Errorf("backend invocations = %d, want %d", count, tc.wantBackendCalls)
			}

			got, err := store.GetExecution(requeued.ID)
			if err != nil {
				t.Fatalf("GetExecution: %v", err)
			}
			if got.Status != tc.wantStatus {
				t.Errorf("requeued row status = %q, want %q", got.Status, tc.wantStatus)
			}
			if tc.wantBackendCalls == 0 && got.PRUrl == "" {
				t.Error("expected the cross-task-id guard to carry a child pr_url as completion evidence")
			}
		})
	}
}

// TestDecomposedChildrenAllComplete is the GH-4227 table test for the shared
// decomposed-parent guard helper backing every dispatcher.go call site that
// consults HasCompletedExecution(taskID) for a task_id that might itself be a
// decomposed epic parent: processQueue's pickup guard, stale-running/queued
// recovery, and WaitForExecution's row-vanished resolution.
func TestDecomposedChildrenAllComplete(t *testing.T) {
	const projectPath = "/project-decomposed-guard"

	t.Run("all children complete short-circuits", func(t *testing.T) {
		store, cleanup := setupTestStore(t)
		defer cleanup()

		parentExec := &memory.Execution{ID: "exec-parent-a", TaskID: "GH-5001", ProjectPath: projectPath, Status: "failed"}
		if err := store.SaveExecution(parentExec); err != nil {
			t.Fatalf("SaveExecution(parent): %v", err)
		}
		if err := store.InsertExecutionEvent(parentExec.ID, memory.StageDecomposed, "decomposed into 2 children: #5002, #5003"); err != nil {
			t.Fatalf("InsertExecutionEvent: %v", err)
		}
		for _, child := range []string{"GH-5002", "GH-5003"} {
			childExec := &memory.Execution{
				ID: "exec-" + child, TaskID: child, ProjectPath: projectPath,
				Status: "completed", PRUrl: "https://github.com/qf-studio/pilot/pull/" + strings.TrimPrefix(child, "GH-"),
			}
			if err := store.SaveExecution(childExec); err != nil {
				t.Fatalf("SaveExecution(child): %v", err)
			}
		}

		allComplete, childIDs, evidence, err := decomposedChildrenAllComplete(store, "GH-5001", projectPath, slog.Default())
		if err != nil {
			t.Fatalf("decomposedChildrenAllComplete: %v", err)
		}
		if !allComplete {
			t.Error("expected allComplete=true when every decomposed child has a genuine completed row")
		}
		if !reflect.DeepEqual(childIDs, []string{"GH-5002", "GH-5003"}) {
			t.Errorf("childIDs = %v, want [GH-5002 GH-5003]", childIDs)
		}
		if len(evidence) != 2 {
			t.Errorf("expected per-child evidence for both children, got %v", evidence)
		}
	})

	t.Run("one child incomplete falls through", func(t *testing.T) {
		store, cleanup := setupTestStore(t)
		defer cleanup()

		parentExec := &memory.Execution{ID: "exec-parent-b", TaskID: "GH-5011", ProjectPath: projectPath, Status: "failed"}
		if err := store.SaveExecution(parentExec); err != nil {
			t.Fatalf("SaveExecution(parent): %v", err)
		}
		if err := store.InsertExecutionEvent(parentExec.ID, memory.StageDecomposed, "decomposed into 2 children: #5012, #5013"); err != nil {
			t.Fatalf("InsertExecutionEvent: %v", err)
		}
		if err := store.SaveExecution(&memory.Execution{
			ID: "exec-GH-5012", TaskID: "GH-5012", ProjectPath: projectPath,
			Status: "completed", PRUrl: "https://github.com/qf-studio/pilot/pull/5012",
		}); err != nil {
			t.Fatalf("SaveExecution(child1): %v", err)
		}
		if err := store.SaveExecution(&memory.Execution{
			ID: "exec-GH-5013", TaskID: "GH-5013", ProjectPath: projectPath, Status: "running",
		}); err != nil {
			t.Fatalf("SaveExecution(child2): %v", err)
		}

		allComplete, _, _, err := decomposedChildrenAllComplete(store, "GH-5011", projectPath, slog.Default())
		if err != nil {
			t.Fatalf("decomposedChildrenAllComplete: %v", err)
		}
		if allComplete {
			t.Error("expected allComplete=false when a decomposed child is still incomplete (normal epic-resume path)")
		}
	})

	t.Run("no decomposed event uses normal path", func(t *testing.T) {
		store, cleanup := setupTestStore(t)
		defer cleanup()

		if err := store.SaveExecution(&memory.Execution{
			ID: "exec-direct", TaskID: "GH-5021", ProjectPath: projectPath, Status: "running",
		}); err != nil {
			t.Fatalf("SaveExecution: %v", err)
		}

		allComplete, childIDs, _, err := decomposedChildrenAllComplete(store, "GH-5021", projectPath, slog.Default())
		if err != nil {
			t.Fatalf("decomposedChildrenAllComplete: %v", err)
		}
		if allComplete {
			t.Error("expected allComplete=false for a task that never decomposed")
		}
		if len(childIDs) != 0 {
			t.Errorf("expected no child IDs, got %v", childIDs)
		}
	})

	t.Run("malformed detail string falls through safely with a warning log", func(t *testing.T) {
		store, cleanup := setupTestStore(t)
		defer cleanup()

		parentExec := &memory.Execution{ID: "exec-parent-malformed", TaskID: "GH-5031", ProjectPath: projectPath, Status: "failed"}
		if err := store.SaveExecution(parentExec); err != nil {
			t.Fatalf("SaveExecution(parent): %v", err)
		}
		// No "#NNN" issue refs in the detail string — a malformed/legacy format
		// that decomposedChildRefRegex cannot parse into child task IDs.
		if err := store.InsertExecutionEvent(parentExec.ID, memory.StageDecomposed, "decomposed into subtasks"); err != nil {
			t.Fatalf("InsertExecutionEvent: %v", err)
		}

		var logBuf bytes.Buffer
		log := slog.New(slog.NewTextHandler(&logBuf, nil))

		allComplete, childIDs, evidence, err := decomposedChildrenAllComplete(store, "GH-5031", projectPath, log)
		if err != nil {
			t.Fatalf("decomposedChildrenAllComplete: %v", err)
		}
		if allComplete {
			t.Error("expected allComplete=false for a malformed decomposed detail string")
		}
		if len(childIDs) != 0 || len(evidence) != 0 {
			t.Errorf("expected no child IDs or evidence for a malformed detail string, got childIDs=%v evidence=%v", childIDs, evidence)
		}
		if !strings.Contains(logBuf.String(), "no child refs parsed") {
			t.Errorf("expected a warning log about the unparseable decomposed detail, got: %s", logBuf.String())
		}
	})
}

// TestHasTerminalCompletion is the GH-4347 table test for the exported
// "is this task done" definition shared by the SDK poller's
// ExecutionChecker (cmd/pilot/main.go's terminalCompletionChecker) and
// dispatcher.go's own pickup guard (hasTerminalSuccessLedger). A no_op
// outcome with no error must count as terminal (matching
// childCompletionEvidence's existing "nothing to change is itself a
// legitimate completion" definition) even though it never satisfies the
// stricter Store.HasCompletedExecution.
func TestHasTerminalCompletion(t *testing.T) {
	const projectPath = "/project-terminal-completion"

	tests := []struct {
		name string
		exec *memory.Execution
		want bool
	}{
		{
			name: "genuine completed row with deliverable",
			exec: &memory.Execution{ID: "exec-htc-completed", TaskID: "GH-100", ProjectPath: projectPath, Status: "completed", PRUrl: "https://github.com/qf-studio/pilot/pull/100"},
			want: true,
		},
		{
			name: "no_op with no error is terminal",
			exec: &memory.Execution{ID: "exec-htc-noop", TaskID: "GH-101", ProjectPath: projectPath, Status: "no_op"},
			want: true,
		},
		{
			name: "no_op with an error is NOT terminal",
			exec: &memory.Execution{ID: "exec-htc-noop-err", TaskID: "GH-102", ProjectPath: projectPath, Status: "no_op", Error: "claude subprocess crashed"},
			want: false,
		},
		{
			name: "still running is not terminal",
			exec: &memory.Execution{ID: "exec-htc-running", TaskID: "GH-103", ProjectPath: projectPath, Status: "running"},
			want: false,
		},
		{
			name: "infra failure is not terminal (should still retry)",
			exec: &memory.Execution{ID: "exec-htc-infra", TaskID: "GH-104", ProjectPath: projectPath, Status: "infra"},
			want: false,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()

			if err := store.SaveExecution(tc.exec); err != nil {
				t.Fatalf("SaveExecution: %v", err)
			}

			got, err := HasTerminalCompletion(store, tc.exec.TaskID, projectPath)
			if err != nil {
				t.Fatalf("HasTerminalCompletion: %v", err)
			}
			if got != tc.want {
				t.Errorf("HasTerminalCompletion(%q, %q) = %v, want %v", tc.exec.TaskID, projectPath, got, tc.want)
			}
		})
	}
}

// TestDispatcher_HasTerminalCompletion is the GH-4376 regression test for the
// exported Dispatcher method: it must delegate to the same
// package-level HasTerminalCompletion definition of "done" the poller's
// ExecutionChecker and this package's own hasTerminalSuccessLedger use, so
// admission gates outside this package (cmd/pilot/handler_common.go) agree
// with everything inside it.
func TestDispatcher_HasTerminalCompletion(t *testing.T) {
	const projectPath = "/project-dispatcher-terminal-completion"

	store, cleanup := setupTestStore(t)
	defer cleanup()

	d := NewDispatcher(store, NewRunner(), nil)

	completedExec := &memory.Execution{
		ID: "exec-d-htc-completed", TaskID: "GH-91", ProjectPath: projectPath,
		Status: "completed", PRUrl: "https://github.com/qf-studio/pilot/pull/91",
	}
	if err := store.SaveExecution(completedExec); err != nil {
		t.Fatalf("SaveExecution: %v", err)
	}

	done, err := d.HasTerminalCompletion("GH-91", projectPath)
	if err != nil {
		t.Fatalf("HasTerminalCompletion: %v", err)
	}
	if !done {
		t.Error("expected HasTerminalCompletion=true for a task with a genuine completed row")
	}

	done, err = d.HasTerminalCompletion("GH-92-never-dispatched", projectPath)
	if err != nil {
		t.Fatalf("HasTerminalCompletion: %v", err)
	}
	if done {
		t.Error("expected HasTerminalCompletion=false for a task with no ledger evidence")
	}
}

// TestProcessQueue_NoOpTerminalLedger_SkipsBackend is the GH-4347 regression
// for the pilot-canary-sandbox incident: GH-82 (a decomposed epic sub-issue)
// legitimately resolved to no_op ("nothing to change") and was re-dispatched
// on every subsequent poll tick — six live executions in one canary cycle —
// because neither the dispatcher's pickup guard nor the SDK poller's
// pre-dispatch check recognized a no_op row as terminal. Table-driven across
// a pilot-repo-style path and a canary-sandbox-style path (the task's
// acceptance criterion (a)) since the defect was reported as sandbox-only.
func TestProcessQueue_NoOpTerminalLedger_SkipsBackend(t *testing.T) {
	tests := []struct {
		name        string
		projectPath string
	}{
		{"pilot-repo-style path", "/Users/pilot-op/Projects/startups/pilot"},
		{"canary-sandbox-style path", "/Users/pilot-op/Projects/startups/pilot-canary-sandbox"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()

			const taskID = "GH-82"

			// Seed the ledger with the prior no_op outcome — GH-82's actual
			// terminal state on the canary sandbox ("greeter farewell; no
			// surviving PR").
			priorExec := &memory.Execution{
				ID:          "exec-noop-prior",
				TaskID:      taskID,
				ProjectPath: tc.projectPath,
				Status:      "no_op",
			}
			if err := store.SaveExecution(priorExec); err != nil {
				t.Fatalf("failed to save prior no_op execution: %v", err)
			}

			// A second, freshly queued row for the SAME task — the
			// re-dispatch that must be refused now that no_op is recognized
			// as terminal.
			dupExec := &memory.Execution{
				ID:          "exec-noop-dup",
				TaskID:      taskID,
				ProjectPath: tc.projectPath,
				Status:      "queued",
				TaskBranch:  "pilot/GH-82",
			}
			if err := store.SaveExecution(dupExec); err != nil {
				t.Fatalf("failed to save duplicate execution: %v", err)
			}

			origCheck := mergedPRPreflightCheck
			mergedPRPreflightCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
			defer func() { mergedPRPreflightCheck = origCheck }()

			backend := &mockFixedBackend{result: &BackendResult{Success: true, Output: "should never run"}}
			runner := NewRunnerWithBackend(backend)
			worker := NewProjectWorker(tc.projectPath, store, runner, slog.Default())

			worker.processQueue(context.Background())

			backend.mu.Lock()
			count := backend.execCount
			backend.mu.Unlock()
			if count != 0 {
				t.Errorf("expected zero backend invocations (no_op terminal-ledger guard), got %d", count)
			}

			got, err := store.GetExecution(dupExec.ID)
			if err != nil {
				t.Fatalf("GetExecution: %v", err)
			}
			if got.Status != "completed" {
				t.Errorf("expected duplicate row status 'completed' (ledger-guarded), got %q", got.Status)
			}
		})
	}
}

// blockingBackend blocks every Execute call until the passed-in context is
// canceled. GH-4513: TestQueueTask_ConcurrentDuplicate_DispatchesOnce used to
// run its dispatcher against NewRunner()'s real ClaudeCodeBackend, whose
// preflight check fails fast (~0.5-1s, chdir into the test's non-existent
// project path) — see that test's doc comment for why this raced the
// concurrent QueueTask calls it was supposed to be testing. Blocking here
// instead of racing a real backend keeps the winning dispatch's execution row
// pinned at status "running" for the entire test, deterministically.
type blockingBackend struct{}

func (b *blockingBackend) Name() string      { return "mock-blocking" }
func (b *blockingBackend) IsAvailable() bool { return true }
func (b *blockingBackend) Execute(ctx context.Context, _ ExecuteOptions) (*BackendResult, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// TestQueueTask_ConcurrentDuplicate_DispatchesOnce is the GH-4347 race test
// for the dispatchMu fix: QueueTask's duplicate check (IsTaskQueued) and its
// executions-row insert used to be two unlocked store calls, so concurrent
// callers racing the same task_id/project_path — e.g. the SDK poller's
// per-issue goroutines, or a poll tick landing while an epic is still
// creating sub-issues — could both observe "not queued" before either row
// landed. Table-driven across a pilot-repo-style and a sandbox-style project
// path reusing the SAME small issue number (acceptance criteria (b) and (c):
// concurrent poll ticks still dispatch once, and small-issue-number reuse
// across projects/cycles never cross-collides).
//
// GH-4513: this used to wire up NewRunner() — the REAL ClaudeCodeBackend —
// as the dispatcher's runner. The winning QueueTask call's ensureWorker()
// starts a background ProjectWorker goroutine that immediately picks up the
// freshly-queued row, transitions it to "running", and calls runner.Execute,
// which is NOT covered by dispatchMu — only QueueTask's own duplicate check +
// insert are. Against a real backend, Execute's preflight check fails fast
// (chdir into the test's non-existent /Users/pilot-op/... project path,
// observed ~0.5-1s locally, plausibly faster or slower under CI load/-race
// scheduling) and marks the row terminal ("failed"). If that terminal
// transition lands before all `concurrency` goroutines have made it through
// dispatchMu's serialized IsTaskQueued check, a "loser" goroutine that checks
// afterward no longer sees the row as queued/running (IsTaskQueued only
// matches those two statuses) and falls through to
// beginWithGenerationRetry's legitimate repick-a-dead-claim path — which
// mints a second real dispatch and a second nil-error QueueTask return,
// inflating `successes` past 1. This is exactly the class of bug the test is
// meant to catch, just misfired at the test's own instrumentation instead of
// at dispatchMu: the real backend's completion latency is not something this
// test can control, so the assertion window's length was never guaranteed to
// outlast it. Swapping in blockingBackend (which never lets Execute return
// until the test tears the dispatcher down) removes that timing dependency
// entirely — the row is now guaranteed to stay non-terminal for as long as
// the test needs it to, regardless of scheduler/CI load.
func TestQueueTask_ConcurrentDuplicate_DispatchesOnce(t *testing.T) {
	const concurrency = 8

	tests := []struct {
		name        string
		projectPath string
	}{
		{"pilot-repo-style path", "/Users/pilot-op/Projects/startups/pilot"},
		{"canary-sandbox-style path", "/Users/pilot-op/Projects/startups/pilot-canary-sandbox"},
	}

	store, cleanup := setupTestStore(t)
	defer cleanup()

	runner := NewRunnerWithBackend(&blockingBackend{})
	runner.skipPreflightChecks = true
	runner.config = &BackendConfig{UseWorktree: boolPtr(false), SkipSelfReview: true}
	dispatcher := NewDispatcher(store, runner, nil)
	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			const taskID = "GH-60"

			var wg sync.WaitGroup
			var mu sync.Mutex
			var successes int
			var alreadyActive int
			var otherErrs []error

			for i := 0; i < concurrency; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					task := &Task{
						ID:          taskID,
						Title:       "Concurrent dispatch race",
						Description: "GH-4347 regression",
						ProjectPath: tc.projectPath,
					}
					_, err := dispatcher.QueueTask(context.Background(), task)
					mu.Lock()
					defer mu.Unlock()
					switch {
					case err == nil:
						successes++
					case errors.Is(err, ErrTaskAlreadyActive):
						alreadyActive++
					default:
						otherErrs = append(otherErrs, err)
					}
				}()
			}
			wg.Wait()

			if len(otherErrs) != 0 {
				t.Fatalf("unexpected QueueTask errors: %v", otherErrs)
			}
			if successes != 1 {
				t.Errorf("expected exactly 1 successful dispatch out of %d concurrent QueueTask calls, got %d (already-active: %d)", concurrency, successes, alreadyActive)
			}
			if alreadyActive != concurrency-1 {
				t.Errorf("expected %d ErrTaskAlreadyActive rejections, got %d", concurrency-1, alreadyActive)
			}

			queued, err := store.IsTaskQueued(taskID, tc.projectPath)
			if err != nil {
				t.Fatalf("IsTaskQueued: %v", err)
			}
			if !queued {
				t.Error("expected the single successful dispatch to leave the task queued")
			}
		})
	}
}

// releasableBackend blocks Execute until release is closed (or ctx is
// cancelled), then returns success. Unlike blockingBackend (which never
// returns until the whole dispatcher context is cancelled), this lets a test
// choose exactly when a single in-flight task completes — needed to assert
// that admission-pause only gates the NEXT pickup, not a task already
// running. GH-4683.
type releasableBackend struct {
	release chan struct{}
}

func (b *releasableBackend) Name() string      { return "mock-releasable" }
func (b *releasableBackend) IsAvailable() bool { return true }
func (b *releasableBackend) Execute(ctx context.Context, _ ExecuteOptions) (*BackendResult, error) {
	select {
	case <-b.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return &BackendResult{Success: true, Output: "releasable success"}, nil
}

// shortSleep sleeps for d, or a third of d (floor 10ms) under -short. It is for
// sleeps that model a settle window or a negative "nothing happens" check, which
// have no condition to poll for (GH-5924). Sleeps whose duration is a
// correctness input (e.g. SQLite's 1 s created_at resolution) must not use it.
func shortSleep(d time.Duration) {
	if testing.Short() {
		d /= 3
		if d < 10*time.Millisecond {
			d = 10 * time.Millisecond
		}
	}
	time.Sleep(d)
}

// pollUntil polls cond every 10ms until it returns true, or fails the test
// fatally once timeout elapses so later assertions never run on unready state
// (GH-5924: replaces fixed "give it a beat" sleeps).
func pollUntil(t *testing.T, timeout time.Duration, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out after %v waiting for %s", timeout, what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// waitForExecStatus polls until execID's stored status equals want or
// timeout elapses.
func waitForExecStatus(t *testing.T, store *memory.Store, execID, want string, timeout time.Duration) *memory.Execution {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		exec, err := store.GetExecution(execID)
		if err != nil {
			t.Fatalf("failed to get execution: %v", err)
		}
		if exec.Status == want {
			return exec
		}
		if time.Now().After(deadline) {
			t.Fatalf("execution %s did not reach status %q within %v (last status: %s)", execID, want, timeout, exec.Status)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestDispatcher_PauseAdmission_BlocksNewPickupButNotRunningTask is the
// GH-4683 regression test for the self-upgrade drain deadlock: while
// admission is paused, a task that is already running keeps running to
// completion, but a second task queued for the very same project must stay
// queued — never picked up — until ResumeAdmission is called.
func TestDispatcher_PauseAdmission_BlocksNewPickupButNotRunningTask(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	release := make(chan struct{})
	runner := NewRunnerWithBackend(&releasableBackend{release: release})
	runner.skipPreflightChecks = true
	runner.config = &BackendConfig{UseWorktree: boolPtr(false), SkipSelfReview: true}

	dispatcher := NewDispatcher(store, runner, nil)
	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	const projectPath = "/tmp/pilot-gh4683-test-project"
	ctx := context.Background()

	taskA := &Task{ID: "GH-9001", Title: "Task A", ProjectPath: projectPath}
	execIDA, err := dispatcher.QueueTask(ctx, taskA)
	if err != nil {
		t.Fatalf("failed to queue task A: %v", err)
	}

	// Wait for the worker to pick up task A — it will now block inside
	// Execute until release is closed.
	waitForExecStatus(t, store, execIDA, "running", 2*time.Second)

	// Pause admission (what the self-upgrade drain does before waiting).
	dispatcher.PauseAdmission()
	if !dispatcher.IsAdmissionPaused() {
		t.Fatal("expected IsAdmissionPaused to report true after PauseAdmission")
	}

	taskB := &Task{ID: "GH-9002", Title: "Task B", ProjectPath: projectPath}
	execIDB, err := dispatcher.QueueTask(ctx, taskB)
	if err != nil {
		t.Fatalf("failed to queue task B: %v", err)
	}

	// Give the worker a beat in case a bug lets it wrongly pick up task B
	// while task A is still running.
	shortSleep(150 * time.Millisecond)
	if exec, gErr := store.GetExecution(execIDB); gErr != nil {
		t.Fatalf("failed to get execution B: %v", gErr)
	} else if exec.Status != "queued" {
		t.Fatalf("expected task B to remain queued while task A is running, got status %q", exec.Status)
	}

	// Let task A finish.
	close(release)
	waitForExecStatus(t, store, execIDA, "completed", 2*time.Second)

	// Admission is still paused — task B must stay queued even though the
	// worker is now idle (this is the exact deadlock-avoidance behavior: the
	// worker's loop returns instead of picking up the next queued row).
	shortSleep(150 * time.Millisecond)
	if exec, gErr := store.GetExecution(execIDB); gErr != nil {
		t.Fatalf("failed to get execution B: %v", gErr)
	} else if exec.Status != "queued" {
		t.Fatalf("expected task B to remain queued while admission is paused, got status %q", exec.Status)
	}

	// Resume admission — task B should now be picked up and complete
	// (releasableBackend returns immediately once release is closed).
	dispatcher.ResumeAdmission()
	if dispatcher.IsAdmissionPaused() {
		t.Fatal("expected IsAdmissionPaused to report false after ResumeAdmission")
	}
	waitForExecStatus(t, store, execIDB, "completed", 2*time.Second)
}

// TestDispatcher_PauseAdmissionFor_OwnerInterleaving_SelfUpgradeAndPlatformBreaker
// is the GH-4792 regression test for the shared-owner safety requirement: the
// GH-4683 self-upgrade drain and the GH-4792 platform-outage breaker both
// call PauseAdmissionFor/ResumeAdmissionFor on the same Dispatcher with
// distinct owner keys. One owner's resume must never undo the other's
// still-active pause — admission only actually resumes once every owner that
// paused it has also resumed it, regardless of interleaving order.
// TestDispatcher_PauseAdmissionFor_OwnerAddedLine: a new owner beside a pause
// in force writes one Info line "owner added"; the same owner again writes no
// Info line (GH-7125).
func TestDispatcher_PauseAdmissionFor_OwnerAddedLine(t *testing.T) {
	const added = "dispatcher admission pause: owner added"
	tests := []struct {
		name      string
		second    string
		wantAdded int
		wantDebug int
	}{
		{name: "second owner", second: "platform-breaker", wantAdded: 1, wantDebug: 0},
		{name: "same owner again", second: "self-upgrade", wantAdded: 0, wantDebug: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf syncBuffer
			d := NewDispatcher(nil, nil, nil)
			d.log = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))

			d.PauseAdmissionFor("self-upgrade")
			mark := len(buf.String())
			d.PauseAdmissionFor(tt.second)
			log := buf.String()[mark:]

			var addedLines, infoLines, debugLines int
			for _, l := range strings.Split(log, "\n") {
				if strings.Contains(l, added) {
					addedLines++
					if !strings.Contains(l, "owner="+tt.second) || !strings.Contains(l, "owners=\"[platform-breaker self-upgrade]\"") {
						t.Fatalf("owner added line lacks the owner or owners:\n%s", l)
					}
				}
				if strings.Contains(l, "level=INFO") {
					infoLines++
				}
				if strings.Contains(l, "level=DEBUG") && strings.Contains(l, "re-asserted") {
					debugLines++
				}
			}
			if addedLines != tt.wantAdded || infoLines != tt.wantAdded || debugLines != tt.wantDebug {
				t.Fatalf("added=%d info=%d debug=%d, want added=%d info=%d debug=%d:\n%s",
					addedLines, infoLines, debugLines, tt.wantAdded, tt.wantAdded, tt.wantDebug, log)
			}
		})
	}
}

func TestDispatcher_PauseAdmissionFor_OwnerInterleaving_SelfUpgradeAndPlatformBreaker(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	release := make(chan struct{})
	runner := NewRunnerWithBackend(&releasableBackend{release: release})
	runner.skipPreflightChecks = true
	runner.config = &BackendConfig{UseWorktree: boolPtr(false), SkipSelfReview: true}

	dispatcher := NewDispatcher(store, runner, nil)
	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	const projectPath = "/tmp/pilot-gh4792-owner-interleave-project"
	ctx := context.Background()
	const selfUpgradeOwner = "self-upgrade"
	const platformBreakerOwner = "platform-breaker"

	taskA := &Task{ID: "GH-9101", Title: "Task A", ProjectPath: projectPath}
	execIDA, err := dispatcher.QueueTask(ctx, taskA)
	if err != nil {
		t.Fatalf("failed to queue task A: %v", err)
	}
	waitForExecStatus(t, store, execIDA, "running", 2*time.Second)

	// Both owners pause independently — mirrors a self-upgrade drain
	// starting while the platform breaker is already open, or vice versa.
	dispatcher.PauseAdmissionFor(selfUpgradeOwner)
	dispatcher.PauseAdmissionFor(platformBreakerOwner)
	if !dispatcher.IsAdmissionPaused() {
		t.Fatal("expected IsAdmissionPaused to report true with two owners paused")
	}

	taskB := &Task{ID: "GH-9102", Title: "Task B", ProjectPath: projectPath}
	execIDB, err := dispatcher.QueueTask(ctx, taskB)
	if err != nil {
		t.Fatalf("failed to queue task B: %v", err)
	}

	close(release)
	waitForExecStatus(t, store, execIDA, "completed", 2*time.Second)

	// One owner resumes — the OTHER owner (platform-breaker) still holds the
	// pause, so admission must stay paused and task B must stay queued.
	dispatcher.ResumeAdmissionFor(selfUpgradeOwner)
	if !dispatcher.IsAdmissionPaused() {
		t.Fatal("expected IsAdmissionPaused to still report true — platform-breaker owner has not resumed yet")
	}
	shortSleep(150 * time.Millisecond)
	if exec, gErr := store.GetExecution(execIDB); gErr != nil {
		t.Fatalf("failed to get execution B: %v", gErr)
	} else if exec.Status != "queued" {
		t.Fatalf("expected task B to remain queued while platform-breaker owner still holds the pause, got status %q", exec.Status)
	}

	// Resuming the self-upgrade owner again (e.g. a second drain cycle
	// re-asserting resume) must not error or double-release anything —
	// idempotent no-op since it's no longer in the owner set.
	dispatcher.ResumeAdmissionFor(selfUpgradeOwner)
	if !dispatcher.IsAdmissionPaused() {
		t.Fatal("expected IsAdmissionPaused to still report true after redundant self-upgrade resume")
	}

	// The last owner resumes — admission must now actually resume and the
	// worker must pick up and complete task B.
	dispatcher.ResumeAdmissionFor(platformBreakerOwner)
	if dispatcher.IsAdmissionPaused() {
		t.Fatal("expected IsAdmissionPaused to report false once every owner has resumed")
	}
	waitForExecStatus(t, store, execIDB, "completed", 2*time.Second)
}

// TestProcessQueue_CrossTaskIDGuard_MalformedDetailFallsThrough covers the
// GH-4227 case (iv) at the processQueue call site specifically: a
// StageDecomposed event whose detail string has no parseable child refs must
// not block dispatch — the task falls through to the normal epic-resume path
// (backend invoked) rather than the guard silently skipping execution.
func TestProcessQueue_CrossTaskIDGuard_MalformedDetailFallsThrough(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	const parentTaskID = "GH-5041"
	projectPath := setupPRGuardRepo(t, "pilot/GH-5041", false)

	parentExec := &memory.Execution{
		ID: "exec-5041-failed", TaskID: parentTaskID, ProjectPath: projectPath,
		Status: "failed", TaskBranch: "pilot/GH-5041",
	}
	if err := store.SaveExecution(parentExec); err != nil {
		t.Fatalf("failed to save parent execution: %v", err)
	}
	if err := store.InsertExecutionEvent(parentExec.ID, memory.StageDecomposed, "decomposed into subtasks"); err != nil {
		t.Fatalf("failed to insert decomposed event: %v", err)
	}

	requeued := &memory.Execution{
		ID: "exec-5041-requeued", TaskID: parentTaskID, ProjectPath: projectPath,
		Status: "queued", TaskBranch: "pilot/GH-5041",
	}
	if err := store.SaveExecution(requeued); err != nil {
		t.Fatalf("failed to save requeued execution: %v", err)
	}

	origCheck := mergedPRPreflightCheck
	mergedPRPreflightCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
	defer func() { mergedPRPreflightCheck = origCheck }()

	backend := &mockFixedBackend{result: &BackendResult{Success: true, Output: "ok"}}
	runner := NewRunnerWithBackend(backend)
	runner.skipPreflightChecks = true
	runner.config = &BackendConfig{UseWorktree: boolPtr(false), SkipSelfReview: true}
	worker := NewProjectWorker(projectPath, store, runner, slog.Default())

	worker.processQueue(context.Background())

	backend.mu.Lock()
	count := backend.execCount
	backend.mu.Unlock()
	if count != 1 {
		t.Errorf("backend invocations = %d, want 1 (malformed decomposed detail must fall through, not block dispatch)", count)
	}
}

// TestRecoverStaleRunningTasks_DecomposedParentGuard is the GH-4227 table
// test for the decomposed-parent guard at the stale-running reap site: a
// decomposed epic parent stuck in "running" must be deleted (not marked
// failed) once every child it decomposed into has shipped, since its own row
// carries no deliverable (TASK-296) and would otherwise never satisfy
// HasCompletedExecution.
func TestRecoverStaleRunningTasks_DecomposedParentGuard(t *testing.T) {
	tests := []struct {
		name          string
		childStatuses []string // "" = no row at all
		wantDeleted   bool
		wantStatus    string // checked only when !wantDeleted
	}{
		{name: "all children completed guard fires", childStatuses: []string{"completed", "completed"}, wantDeleted: true},
		{name: "one child incomplete falls through to stalled", childStatuses: []string{"completed", "running"}, wantDeleted: false, wantStatus: "stalled"},
		{name: "no completed rows falls through to stalled", childStatuses: []string{"", ""}, wantDeleted: false, wantStatus: "stalled"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()

			const parentTaskID = "GH-5051"
			const projectPath = "/project-decomposed-running"

			parentExec := &memory.Execution{ID: "exec-5051-running", TaskID: parentTaskID, ProjectPath: projectPath, Status: "running"}
			if err := store.SaveExecution(parentExec); err != nil {
				t.Fatalf("failed to save parent execution: %v", err)
			}
			if err := store.InsertExecutionEvent(parentExec.ID, memory.StageDecomposed, "decomposed into 2 children: #5052, #5053"); err != nil {
				t.Fatalf("failed to insert decomposed event: %v", err)
			}

			children := []string{"GH-5052", "GH-5053"}
			for i, status := range tc.childStatuses {
				if status == "" {
					continue
				}
				childExec := &memory.Execution{ID: "exec-" + children[i], TaskID: children[i], ProjectPath: projectPath, Status: status}
				if status == "completed" {
					childExec.PRUrl = "https://github.com/qf-studio/pilot/pull/" + strings.TrimPrefix(children[i], "GH-")
				}
				if err := store.SaveExecution(childExec); err != nil {
					t.Fatalf("failed to save child execution: %v", err)
				}
			}

			origCheck := staleRunningMergedPRCheck
			staleRunningMergedPRCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
			defer func() { staleRunningMergedPRCheck = origCheck }()

			config := &DispatcherConfig{StaleRunningThreshold: 0, StaleQueuedThreshold: 0, StaleRecoveryInterval: time.Hour}
			dispatcher := NewDispatcher(store, NewRunner(), config)

			dispatcher.recoverStaleRunningTasks()

			got, err := store.GetExecution(parentExec.ID)
			if tc.wantDeleted {
				if err == nil {
					t.Errorf("expected the decomposed-parent-guarded row to be deleted, but it still exists with status %q", got.Status)
				}
				return
			}
			if err != nil {
				t.Fatalf("GetExecution: %v", err)
			}
			if got.Status != tc.wantStatus {
				t.Errorf("status = %q, want %q", got.Status, tc.wantStatus)
			}
		})
	}
}

// TestRecoverStaleQueuedTasks_DecomposedParentGuard mirrors
// TestRecoverStaleRunningTasks_DecomposedParentGuard for the stale-queued
// reap site (GH-4227).
func TestRecoverStaleQueuedTasks_DecomposedParentGuard(t *testing.T) {
	tests := []struct {
		name          string
		childStatuses []string
		wantDeleted   bool
		wantStatus    string
	}{
		{name: "all children completed guard fires", childStatuses: []string{"completed", "completed"}, wantDeleted: true},
		{name: "one child incomplete falls through to canceled", childStatuses: []string{"completed", "running"}, wantDeleted: false, wantStatus: "canceled"},
		{name: "no completed rows falls through to canceled", childStatuses: []string{"", ""}, wantDeleted: false, wantStatus: "canceled"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()

			const parentTaskID = "GH-5061"
			const projectPath = "/project-decomposed-queued"

			parentExec := &memory.Execution{ID: "exec-5061-queued", TaskID: parentTaskID, ProjectPath: projectPath, Status: "queued"}
			if err := store.SaveExecution(parentExec); err != nil {
				t.Fatalf("failed to save parent execution: %v", err)
			}
			if err := store.InsertExecutionEvent(parentExec.ID, memory.StageDecomposed, "decomposed into 2 children: #5062, #5063"); err != nil {
				t.Fatalf("failed to insert decomposed event: %v", err)
			}

			children := []string{"GH-5062", "GH-5063"}
			for i, status := range tc.childStatuses {
				if status == "" {
					continue
				}
				childExec := &memory.Execution{ID: "exec-" + children[i], TaskID: children[i], ProjectPath: projectPath, Status: status}
				if status == "completed" {
					childExec.PRUrl = "https://github.com/qf-studio/pilot/pull/" + strings.TrimPrefix(children[i], "GH-")
				}
				if err := store.SaveExecution(childExec); err != nil {
					t.Fatalf("failed to save child execution: %v", err)
				}
			}

			config := &DispatcherConfig{StaleQueuedThreshold: 0}
			dispatcher := NewDispatcher(store, NewRunner(), config)

			dispatcher.recoverStaleQueuedTasks()

			got, err := store.GetExecution(parentExec.ID)
			if tc.wantDeleted {
				if err == nil {
					t.Errorf("expected the decomposed-parent-guarded row to be deleted, but it still exists with status %q", got.Status)
				}
				return
			}
			if err != nil {
				t.Fatalf("GetExecution: %v", err)
			}
			if got.Status != tc.wantStatus {
				t.Errorf("status = %q, want %q", got.Status, tc.wantStatus)
			}
		})
	}
}

// TestWaitForExecution_DecomposedParentGuard_ResolvesAsSuccess covers GH-4227
// at the WaitForExecution row-vanished site: when the waited-on row
// disappears (e.g. deleted by the stale-running reap's decomposed-parent
// guard branch) and its task_id is a decomposed parent whose children all
// shipped, the wait must resolve as success instead of surfacing a
// "failed to get execution" error.
func TestWaitForExecution_DecomposedParentGuard_ResolvesAsSuccess(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()
	dispatcher := NewDispatcher(store, NewRunner(), nil)

	const parentTaskID = "GH-5071"
	const projectPath = "/project-decomposed-wait"
	const orphanID = "exec-5071-running"

	// The original decomposed-parent row (never deleted) carries the
	// StageDecomposed ledger event, mirroring the real shape: a duplicate
	// "orphan" row for the same task_id (below) is the one actually being
	// waited on and reaped, while the decompose-time row it originated from
	// stays put — GetDecomposedChildTaskIDs's INNER JOIN needs a live
	// executions row to hang the event off of.
	if err := store.SaveExecution(&memory.Execution{
		ID: "exec-5071-decompose-origin", TaskID: parentTaskID, ProjectPath: projectPath, Status: "failed",
	}); err != nil {
		t.Fatalf("SaveExecution(decompose origin): %v", err)
	}
	if err := store.InsertExecutionEvent("exec-5071-decompose-origin", memory.StageDecomposed, "decomposed into 1 children: #5072"); err != nil {
		t.Fatalf("InsertExecutionEvent: %v", err)
	}

	if err := store.SaveExecution(&memory.Execution{
		ID: orphanID, TaskID: parentTaskID, ProjectPath: projectPath, Status: "running",
	}); err != nil {
		t.Fatalf("SaveExecution(orphan): %v", err)
	}
	const childPRURL = "https://github.com/qf-studio/pilot/pull/5072"
	if err := store.SaveExecution(&memory.Execution{
		ID: "exec-GH-5072", TaskID: "GH-5072", ProjectPath: projectPath, Status: "completed", PRUrl: childPRURL,
	}); err != nil {
		t.Fatalf("SaveExecution(child): %v", err)
	}

	type result struct {
		exec *memory.Execution
		err  error
	}
	resultCh := make(chan result, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() {
		exec, err := dispatcher.WaitForExecution(ctx, orphanID, 10*time.Millisecond)
		resultCh <- result{exec, err}
	}()

	// Let the waiter observe the "running" row at least once before it's
	// deleted out from under it, mirroring the real race (recoverStaleRunningTasks'
	// decomposed-parent guard branch deletes the row once children are seen complete).
	// The sleep spans many poll ticks so a loaded CI box that delays goroutine
	// scheduling still lets the waiter record the row before it vanishes.
	shortSleep(300 * time.Millisecond)
	if err := store.DeleteExecution(orphanID); err != nil {
		t.Fatalf("DeleteExecution: %v", err)
	}

	select {
	case res := <-resultCh:
		if res.err != nil {
			t.Fatalf("WaitForExecution returned error, want success: %v", res.err)
		}
		if res.exec.Status != "completed" {
			t.Errorf("Status = %q, want %q", res.exec.Status, "completed")
		}
		if res.exec.PRUrl != childPRURL {
			t.Errorf("PRUrl = %q, want %q (evidence from the last decomposed child)", res.exec.PRUrl, childPRURL)
		}
	case <-ctx.Done():
		t.Fatal("WaitForExecution did not return before timeout")
	}
}

func TestRecoverStaleTasks_RespectsThresholds(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	// Insert running and queued tasks that were just created.
	executions := []*memory.Execution{
		{ID: "exec-fresh-run", TaskID: "TASK-FR", ProjectPath: "/project", Status: "running"},
		{ID: "exec-fresh-q", TaskID: "TASK-FQ", ProjectPath: "/project", Status: "queued"},
	}
	for _, exec := range executions {
		if err := store.SaveExecution(exec); err != nil {
			t.Fatalf("failed to save execution: %v", err)
		}
	}

	// Use very long thresholds so nothing is "stale" by age.
	config := &DispatcherConfig{
		StaleRunningThreshold: 24 * time.Hour,
		StaleQueuedThreshold:  24 * time.Hour,
		StaleRecoveryInterval: time.Hour,
	}
	runner := NewRunner()
	dispatcher := NewDispatcher(store, runner, config)

	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	// The running task's threshold is respected — it isn't old enough to be
	// considered a crash orphan, so it's left untouched.
	exec, err := store.GetExecution("exec-fresh-run")
	if err != nil {
		t.Fatalf("failed to get execution: %v", err)
	}
	if exec.Status != "running" {
		t.Errorf("expected exec-fresh-run to remain 'running', got '%s'", exec.Status)
	}

	// GH-3732: restart adoption is NOT threshold-gated — every project with a
	// queued row gets a worker at Start regardless of how fresh the row is.
	status := dispatcher.GetWorkerStatus()
	if _, ok := status["/project"]; !ok {
		t.Errorf("expected exec-fresh-q's project to be adopted with a worker regardless of threshold, got workers: %v", status)
	}
}

func TestRunStaleRecoveryLoop_Periodic(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	// Use a very short interval so the loop ticks quickly.
	config := &DispatcherConfig{
		StaleRunningThreshold: 0,
		StaleQueuedThreshold:  0,
		StaleRecoveryInterval: 50 * time.Millisecond,
	}
	runner := NewRunner()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dispatcher := NewDispatcher(store, runner, config)
	if err := dispatcher.Start(ctx); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	// Insert a stale task AFTER Start() (so the initial pass doesn't see it).
	time.Sleep(20 * time.Millisecond)
	exec := &memory.Execution{
		ID:          "exec-periodic",
		TaskID:      "TASK-PERIODIC",
		ProjectPath: "/project",
		Status:      "running",
	}
	if err := store.SaveExecution(exec); err != nil {
		t.Fatalf("failed to save execution: %v", err)
	}

	// Wait for the loop to tick and recover it.
	pollUntil(t, 2*time.Second, "periodic recovery to mark exec-periodic stalled", func() bool {
		e, gErr := store.GetExecution("exec-periodic")
		return gErr == nil && e.Status == "stalled"
	})

	updated, err := store.GetExecution("exec-periodic")
	if err != nil {
		t.Fatalf("failed to get execution: %v", err)
	}
	if updated.Status != "stalled" {
		t.Errorf("expected periodic recovery to mark task 'stalled', got '%s'", updated.Status)
	}
}

// TestRunStaleRecoveryLoop_ReapsOrphanedClaimPeriodically is GH-5301's core
// acceptance case: the row-less-claim reaper (GH-5273/#5274) must fire on
// the periodic tick, not only at Dispatcher.Start — an orphaned claim
// created *after* boot must be reaped within one grace window + one tick,
// with no daemon restart involved. Before this fix's test coverage existed,
// every ReapOrphanedClaims test called dispatcher.reapOrphanedClaims()
// directly, which exercises the query but never proves the ticker
// (runStaleRecoveryLoop) actually drives it end to end — this test starts
// the real dispatcher, waits for it to be running, only then creates the
// orphaned claim, and asserts it disappears without ever calling Stop/Start
// again. Mirrors TestRunStaleRecoveryLoop_Periodic's structure exactly.
func TestRunStaleRecoveryLoop_ReapsOrphanedClaimPeriodically(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	// Very short interval and grace window so the loop ticks quickly and the
	// claim is already past its grace window by the time it does.
	config := &DispatcherConfig{
		StaleRunningThreshold:    0,
		StaleQueuedThreshold:     0,
		StaleRecoveryInterval:    50 * time.Millisecond,
		OrphanedClaimGraceWindow: 5 * time.Millisecond,
	}
	runner := NewRunner()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dispatcher := NewDispatcher(store, runner, config)
	if err := dispatcher.Start(ctx); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	// Create the orphaned claim AFTER Start() — simulating GH-257's shape,
	// where the claim is created while the daemon is already running, long
	// after any boot-time sweep has come and gone.
	time.Sleep(20 * time.Millisecond)
	claimed, err := store.ClaimExecution("GH-257", "/project", 0, "exec-gh257-orphan")
	if err != nil || !claimed {
		t.Fatalf("expected orphan claim to win, claimed=%v err=%v", claimed, err)
	}

	// Wait for the periodic loop to tick past the grace window and reap it —
	// no restart, no direct reapOrphanedClaims() call.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, _, found, err := store.LatestClaimGeneration("GH-257", "/project"); err != nil {
			t.Fatalf("LatestClaimGeneration failed: %v", err)
		} else if !found {
			return // reaped
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("expected the periodic stale-recovery loop to reap the orphaned claim created after Start(), but it was never reaped")
}

func TestRecoverStaleTasks_DeletesOrphanWhenCompleted(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	// Scenario: same TaskID has a completed row AND an orphan running/queued row.
	executions := []*memory.Execution{
		{ID: "exec-completed", TaskID: "TASK-ORPHAN", ProjectPath: "/project", Status: "completed", CommitSHA: "abc"},
		{ID: "exec-orphan-run", TaskID: "TASK-ORPHAN", ProjectPath: "/project", Status: "running"},
		{ID: "exec-orphan-q", TaskID: "TASK-ORPHAN", ProjectPath: "/project", Status: "queued"},
	}
	for _, exec := range executions {
		if err := store.SaveExecution(exec); err != nil {
			t.Fatalf("failed to save execution: %v", err)
		}
	}

	config := &DispatcherConfig{
		StaleRunningThreshold: 0,
		StaleQueuedThreshold:  0,
		StaleRecoveryInterval: time.Hour,
	}
	runner := NewRunner()
	dispatcher := NewDispatcher(store, runner, config)

	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	// Orphan rows should be deleted, not marked failed.
	for _, id := range []string{"exec-orphan-run", "exec-orphan-q"} {
		exec, err := store.GetExecution(id)
		if err == nil && exec != nil {
			t.Errorf("expected orphan %s to be deleted, but it still exists with status '%s'", id, exec.Status)
		}
	}

	// Completed row should remain untouched.
	exec, err := store.GetExecution("exec-completed")
	if err != nil {
		t.Fatalf("failed to get completed execution: %v", err)
	}
	if exec.Status != "completed" {
		t.Errorf("expected completed execution to remain 'completed', got '%s'", exec.Status)
	}
}

func TestRecoverStaleTasks_MarksStalledOrCanceledWhenNoCompleted(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	// Scenario: orphan rows with no completed execution for the same TaskID.
	executions := []*memory.Execution{
		{ID: "exec-only-run", TaskID: "TASK-NOCOMPLETE", ProjectPath: "/project", Status: "running"},
		{ID: "exec-only-q", TaskID: "TASK-NOCOMPLETE-Q", ProjectPath: "/project", Status: "queued"},
	}
	for _, exec := range executions {
		if err := store.SaveExecution(exec); err != nil {
			t.Fatalf("failed to save execution: %v", err)
		}
	}

	config := &DispatcherConfig{
		StaleRunningThreshold: 0,
		StaleQueuedThreshold:  0,
		StaleRecoveryInterval: time.Hour,
	}
	runner := NewRunner()
	dispatcher := NewDispatcher(store, runner, config)

	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	// The running orphan has no worker (recoverStaleRunningTasks runs before
	// adoption) and no completed sibling, so it's genuinely reaped as stalled
	// (liveness-loss, not a genuine failure — GH-4817).
	exec, err := store.GetExecution("exec-only-run")
	if err != nil {
		t.Fatalf("failed to get execution: %v", err)
	}
	if exec.Status != "stalled" {
		t.Errorf("expected exec-only-run to be 'stalled', got '%s'", exec.Status)
	}

	// GH-3732: the queued task's project gets re-adopted at Start, so it must
	// NOT be reaped via the stale-queued orphan path — it may still end up
	// "failed" if the real worker attempts (and fails) execution against a
	// nonexistent project path, but that's a distinct, legitimate outcome
	// from the orphan-reap message.
	exec, err = store.GetExecution("exec-only-q")
	if err != nil {
		t.Fatalf("failed to get execution: %v", err)
	}
	if exec.Status == "canceled" && exec.Error == "queued task orphaned by restart; project no longer configured" {
		t.Errorf("expected exec-only-q to be adopted, not reaped as an orphan (error=%q)", exec.Error)
	}
}

func TestRecoverStaleTasks_DifferentProjectPath(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	// Scenario: completed execution exists for a DIFFERENT project path.
	// The orphan should still be marked stalled (HasCompletedExecution checks both fields).
	executions := []*memory.Execution{
		{ID: "exec-diff-completed", TaskID: "TASK-DIFF", ProjectPath: "/project-a", Status: "completed"},
		{ID: "exec-diff-orphan", TaskID: "TASK-DIFF", ProjectPath: "/project-b", Status: "running"},
	}
	for _, exec := range executions {
		if err := store.SaveExecution(exec); err != nil {
			t.Fatalf("failed to save execution: %v", err)
		}
	}

	config := &DispatcherConfig{
		StaleRunningThreshold: 0,
		StaleQueuedThreshold:  0,
		StaleRecoveryInterval: time.Hour,
	}
	runner := NewRunner()
	dispatcher := NewDispatcher(store, runner, config)

	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	// Different project path → no match → should be marked stalled, not deleted.
	exec, err := store.GetExecution("exec-diff-orphan")
	if err != nil {
		t.Fatalf("failed to get execution: %v", err)
	}
	if exec.Status != "stalled" {
		t.Errorf("expected orphan with different project to be 'stalled', got '%s'", exec.Status)
	}
}

func TestStore_HasCompletedExecution(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	executions := []*memory.Execution{
		{ID: "exec-hce-1", TaskID: "TASK-HCE", ProjectPath: "/project-a", Status: "completed", CommitSHA: "abc"},
		{ID: "exec-hce-2", TaskID: "TASK-HCE", ProjectPath: "/project-b", Status: "running"},
		{ID: "exec-hce-3", TaskID: "TASK-HCE-NONE", ProjectPath: "/project-a", Status: "failed"},
	}
	for _, exec := range executions {
		if err := store.SaveExecution(exec); err != nil {
			t.Fatalf("failed to save execution: %v", err)
		}
	}

	tests := []struct {
		name        string
		taskID      string
		projectPath string
		want        bool
	}{
		{"completed exists", "TASK-HCE", "/project-a", true},
		{"different project", "TASK-HCE", "/project-b", false},
		{"only failed", "TASK-HCE-NONE", "/project-a", false},
		{"nonexistent task", "TASK-NOPE", "/project-a", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := store.HasCompletedExecution(tc.taskID, tc.projectPath)
			if err != nil {
				t.Fatalf("HasCompletedExecution error: %v", err)
			}
			if got != tc.want {
				t.Errorf("HasCompletedExecution(%q, %q) = %v, want %v", tc.taskID, tc.projectPath, got, tc.want)
			}
		})
	}
}

func TestStore_DeleteExecution(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	exec := &memory.Execution{
		ID:          "exec-del",
		TaskID:      "TASK-DEL",
		ProjectPath: "/project",
		Status:      "running",
	}
	if err := store.SaveExecution(exec); err != nil {
		t.Fatalf("failed to save execution: %v", err)
	}

	if err := store.DeleteExecution("exec-del"); err != nil {
		t.Fatalf("DeleteExecution error: %v", err)
	}

	got, err := store.GetExecution("exec-del")
	if err == nil && got != nil {
		t.Errorf("expected execution to be deleted, but found status '%s'", got.Status)
	}
}

func TestQueueTask_AfterRecovery(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	// Insert a stale task for the same task ID we'll try to queue.
	exec := &memory.Execution{
		ID:          "exec-old",
		TaskID:      "TASK-REQUEUE",
		ProjectPath: "/project",
		Status:      "running",
	}
	if err := store.SaveExecution(exec); err != nil {
		t.Fatalf("failed to save execution: %v", err)
	}

	// Start dispatcher with 0 threshold so it recovers immediately.
	config := &DispatcherConfig{
		StaleRunningThreshold: 0,
		StaleQueuedThreshold:  0,
		StaleRecoveryInterval: time.Hour,
	}
	runner := NewRunner()
	dispatcher := NewDispatcher(store, runner, config)

	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	// The old task should now be failed, so re-queuing the same task ID should succeed.
	task := &Task{
		ID:          "TASK-REQUEUE",
		Title:       "Re-queued after recovery",
		Description: "Should succeed since old execution is failed",
		ProjectPath: "/project",
	}

	execID, err := dispatcher.QueueTask(context.Background(), task)
	if err != nil {
		t.Fatalf("expected re-queue to succeed after recovery, got error: %v", err)
	}
	if execID == "" {
		t.Error("expected non-empty execution ID")
	}
}

// GH-3513 wave 2: every TASK-358 classified worker outcome must be terminal for
// WaitForExecution. Treating them as in-flight left the handler hanging until a
// later self-heal mutated the row — in the GH-3530 incident a child PR merge
// promoted the PARENT's row to completed with the child's PR URL, and the woken
// handler reported a false "✅ Pilot completed!".
func TestWaitForExecution_ClassifiedOutcomesAreTerminal(t *testing.T) {
	statuses := []string{"completed", "failed", "cancelled", "declined", "no_op", "rate_limited", "skipped", "stalled", "infra"}

	store, cleanup := setupTestStore(t)
	defer cleanup()
	dispatcher := NewDispatcher(store, NewRunner(), nil)

	for _, status := range statuses {
		t.Run(status, func(t *testing.T) {
			execID := "exec-" + status
			if err := store.SaveExecution(&memory.Execution{
				ID:          execID,
				TaskID:      "GH-1",
				ProjectPath: "/tmp/p",
				Status:      status,
			}); err != nil {
				t.Fatalf("SaveExecution: %v", err)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			exec, err := dispatcher.WaitForExecution(ctx, execID, 10*time.Millisecond)
			if err != nil {
				t.Fatalf("WaitForExecution(%s) returned error (hang→timeout?): %v", status, err)
			}
			if exec.Status != status {
				t.Errorf("WaitForExecution(%s) returned status %q", status, exec.Status)
			}
		})
	}
}

// GH-4021: recoverStaleRunningTasks deletes a task's orphaned "running" row
// once it observes the task actually completed under a different execution
// ID (cleanup after a redundant re-dispatch). A waiter still polling that
// exact execID must resolve the vanished row as success — not surface
// "sql: no rows" as a failure. GH-3992: this raced a false task_failed alert
// for work that had already shipped.
func TestWaitForExecution_RowDeletedAfterCompletion_ResolvesAsSuccess(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()
	dispatcher := NewDispatcher(store, NewRunner(), nil)

	const orphanID = "exec-orphan"
	if err := store.SaveExecution(&memory.Execution{
		ID:          orphanID,
		TaskID:      "GH-99",
		ProjectPath: "/tmp/p",
		Status:      "running",
	}); err != nil {
		t.Fatalf("SaveExecution(orphan): %v", err)
	}

	const completedID = "exec-completed"
	if err := store.SaveExecution(&memory.Execution{
		ID:          completedID,
		TaskID:      "GH-99",
		ProjectPath: "/tmp/p",
		Status:      "completed",
		PRUrl:       "https://github.com/owner/repo/pull/1",
	}); err != nil {
		t.Fatalf("SaveExecution(completed): %v", err)
	}

	type result struct {
		exec *memory.Execution
		err  error
	}
	resultCh := make(chan result, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	go func() {
		exec, err := dispatcher.WaitForExecution(ctx, orphanID, 10*time.Millisecond)
		resultCh <- result{exec, err}
	}()

	// Let the waiter observe the "running" row at least once (capturing its
	// task/project identity) before it's deleted out from under it — this
	// mirrors the real race, where the row exists when the wait starts.
	shortSleep(300 * time.Millisecond)
	if err := store.DeleteExecution(orphanID); err != nil {
		t.Fatalf("DeleteExecution: %v", err)
	}

	select {
	case res := <-resultCh:
		if res.err != nil {
			t.Fatalf("WaitForExecution returned error, want success: %v", res.err)
		}
		if res.exec.Status != "completed" {
			t.Errorf("Status = %q, want %q", res.exec.Status, "completed")
		}
		if res.exec.ID != completedID {
			t.Errorf("resolved execution ID = %q, want %q (the genuinely completed row)", res.exec.ID, completedID)
		}
	case <-ctx.Done():
		t.Fatal("WaitForExecution did not return before timeout")
	}
}

// GH-3732: restart adoption. A fresh Dispatcher (empty in-memory workers map)
// must recreate a worker for every project that still has queued rows in
// SQLite, so a daemon restart resumes FIFO processing instead of stranding
// tasks that look idle from the outside.
func TestDispatcher_AdoptQueuedProjectsOnRestart(t *testing.T) {
	tests := []struct {
		name     string
		projects []string
	}{
		{name: "single project", projects: []string{"/project-adopt-a"}},
		{name: "multiple projects", projects: []string{"/project-adopt-b", "/project-adopt-c", "/project-adopt-d"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()

			// Simulate tasks left queued from before a restart: rows exist in
			// SQLite, but this is a fresh Dispatcher with an empty workers map.
			for i, proj := range tc.projects {
				exec := &memory.Execution{
					ID:          fmt.Sprintf("exec-adopt-%s-%d", tc.name, i),
					TaskID:      fmt.Sprintf("TASK-ADOPT-%s-%d", tc.name, i),
					ProjectPath: proj,
					Status:      "queued",
				}
				if err := store.SaveExecution(exec); err != nil {
					t.Fatalf("failed to save execution: %v", err)
				}
			}

			runner := NewRunner()
			dispatcher := NewDispatcher(store, runner, nil)

			if len(dispatcher.GetWorkerStatus()) != 0 {
				t.Fatalf("expected empty workers map before Start")
			}

			if err := dispatcher.Start(context.Background()); err != nil {
				t.Fatalf("failed to start dispatcher: %v", err)
			}
			defer dispatcher.Stop()

			// Wait for the adoption + worker goroutines to spin up (GH-5924:
			// poll instead of a fixed sleep).
			pollUntil(t, 2*time.Second, "re-adopted workers to start", func() bool {
				return len(dispatcher.GetWorkerStatus()) >= len(tc.projects)
			})

			status := dispatcher.GetWorkerStatus()
			for _, proj := range tc.projects {
				if _, ok := status[proj]; !ok {
					t.Errorf("expected re-adopted worker for %s, got workers: %v", proj, status)
				}
			}
		})
	}
}

// stubBootPRChecks makes the boot-time merged/open PR heals report "no PR" so a
// running row falls through to the stalled path without calling gh.
func stubBootPRChecks(t *testing.T) {
	t.Helper()
	origMerged := staleRunningMergedPRCheck
	origOpen := staleRunningOpenPRCheck
	staleRunningMergedPRCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
	staleRunningOpenPRCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
	t.Cleanup(func() {
		staleRunningMergedPRCheck = origMerged
		staleRunningOpenPRCheck = origOpen
	})
}

// TestReconcileOrphanedExecutions_QueuedRowStaysQueued is the GH-6177
// regression: a claimed queued row at boot has no process that can have died,
// so it keeps its status and claim and its project worker is signalled; a
// running row beside it still stalls.
func TestReconcileOrphanedExecutions_QueuedRowStaysQueued(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()
	stubBootPRChecks(t)

	const queuedProject = "/project-6177-queued"
	queuedTask := &Task{ID: "GH-6177-Q", ProjectPath: queuedProject}
	queuedID, err := NewExecutionLifecycle(store).Begin(queuedTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("setup Begin(queued): %v", err)
	}
	runningTask := &Task{ID: "GH-6177-R", ProjectPath: "/project-6177-running"}
	runningID, err := NewExecutionLifecycle(store).Begin(runningTask, ExecStatusRunning)
	if err != nil {
		t.Fatalf("setup Begin(running): %v", err)
	}

	dispatcher := NewDispatcher(store, NewRunner(), nil)
	// Not started: a bare worker lets the test observe the wake-up signal.
	worker := NewProjectWorker(queuedProject, store, dispatcher.runner, dispatcher.log)
	dispatcher.workers[queuedProject] = worker

	if reconciled := dispatcher.reconcileOrphanedExecutions(); reconciled != 1 {
		t.Fatalf("expected 1 stalled execution (the running row), got %d", reconciled)
	}

	queued, err := store.GetExecution(queuedID)
	if err != nil {
		t.Fatalf("GetExecution(queued): %v", err)
	}
	if queued.Status != "queued" {
		t.Errorf("queued row status = %q, want queued", queued.Status)
	}
	claimed, err := store.GetClaimedNonTerminalExecutions()
	if err != nil {
		t.Fatalf("GetClaimedNonTerminalExecutions: %v", err)
	}
	if len(claimed) != 1 || claimed[0].ID != queuedID {
		t.Errorf("expected only the queued row to keep its claim and non-terminal status, got %+v", claimed)
	}

	running, err := store.GetExecution(runningID)
	if err != nil {
		t.Fatalf("GetExecution(running): %v", err)
	}
	if running.Status != "stalled" {
		t.Errorf("running row status = %q, want stalled", running.Status)
	}

	dispatcher.signalBootRequeued()
	select {
	case <-worker.signal:
	default:
		t.Error("expected the queued row's project worker to receive a signal")
	}
}

// TestReconcileOrphanedExecutions_RunningRowStillStalled pins the unchanged
// GH-4392 path: a claimed running row with no PR is stalled, with the
// daemon-restart reason the re-arm sweep keys on, and its project worker is
// not woken.
func TestReconcileOrphanedExecutions_RunningRowStillStalled(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()
	stubBootPRChecks(t)

	const project = "/project-6177-pin"
	execID, err := NewExecutionLifecycle(store).Begin(&Task{ID: "GH-6177-PIN", ProjectPath: project}, ExecStatusRunning)
	if err != nil {
		t.Fatalf("setup Begin: %v", err)
	}

	dispatcher := NewDispatcher(store, NewRunner(), nil)
	worker := NewProjectWorker(project, store, dispatcher.runner, dispatcher.log)
	dispatcher.workers[project] = worker

	if reconciled := dispatcher.reconcileOrphanedExecutions(); reconciled != 1 {
		t.Fatalf("expected 1 reconciled execution, got %d", reconciled)
	}
	exec, err := store.GetExecution(execID)
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	if exec.Status != "stalled" {
		t.Errorf("status = %q, want stalled", exec.Status)
	}
	if !strings.HasPrefix(exec.Error, "orphaned by daemon restart") {
		t.Errorf("error = %q, want the 'orphaned by daemon restart' reason", exec.Error)
	}

	dispatcher.signalBootRequeued()
	select {
	case <-worker.signal:
		t.Error("a stalled running row must not wake its worker")
	default:
	}
}

// TestDispatcher_ReconcileOrphanedExecutions is the GH-4392 regression suite
// for Dispatcher.Start's boot-time orphan reconciliation: a claimed
// queued/running row found before this process has created any worker can
// only have been left behind by a dead prior daemon (single-daemon
// invariant, H7/#4311) — nextRetryGeneration (GH-4372) otherwise treats such
// a row as a live owner forever, wedging the task (the TASK-409 AWS cutover
// incident this issue tracks). Mirrors the guard ordering
// recoverStaleRunningTasks already uses (decomposed-parent guard, then
// HasCompletedExecution, then the GH-4092 merged-PR heal) so a boot orphan
// whose real work already shipped heals or is deleted instead of being
// marked stalled.
func TestDispatcher_ReconcileOrphanedExecutions(t *testing.T) {
	t.Run("claimed running row becomes stalled and journaled", func(t *testing.T) {
		store, cleanup := setupTestStore(t)
		defer cleanup()

		// GH-6177: only a running row has a process that can have died; a
		// queued row is left queued (TestReconcileOrphanedExecutions_QueuedRowStaysQueued).
		task := &Task{ID: "GH-4392-Q1", ProjectPath: "/project-orphan-q"}
		execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
		if err != nil {
			t.Fatalf("setup Begin: %v", err)
		}

		stubBootPRChecks(t)

		dispatcher := NewDispatcher(store, NewRunner(), nil)
		if reconciled := dispatcher.reconcileOrphanedExecutions(); reconciled != 1 {
			t.Fatalf("expected 1 reconciled execution, got %d", reconciled)
		}

		exec, err := store.GetExecution(execID)
		if err != nil {
			t.Fatalf("GetExecution: %v", err)
		}
		if exec.Status != "stalled" {
			t.Errorf("expected status 'stalled', got %q", exec.Status)
		}

		events, err := store.ListExecutionEvents(execID)
		if err != nil {
			t.Fatalf("ListExecutionEvents: %v", err)
		}
		if len(events) != 1 {
			t.Fatalf("expected 1 execution event, got %d: %+v", len(events), events)
		}
		if events[0].Stage != memory.StageStalled {
			t.Errorf("expected stage %q, got %q", memory.StageStalled, events[0].Stage)
		}
		if !strings.Contains(events[0].Detail, "GH-4392") {
			t.Errorf("expected detail to reference GH-4392, got %q", events[0].Detail)
		}
	})

	t.Run("young running bootstrap row becomes stalled", func(t *testing.T) {
		// GH-7121: the boot reconcile has no bootstrap exemption — a running
		// row of a bootstrap session is a row of a dead owner like any other;
		// the self-upgrade waits for a live session instead.
		store, cleanup := setupTestStore(t)
		defer cleanup()
		stubBootPRChecks(t)

		execID, err := NewExecutionLifecycle(store).Begin(&Task{ID: "bootstrap-2026-12-15", ProjectPath: "/project-7121"}, ExecStatusRunning)
		if err != nil {
			t.Fatalf("setup Begin: %v", err)
		}
		start := time.Now().Add(-time.Minute).UTC()
		if _, err := store.DB().Exec(`UPDATE executions SET created_at = ?, started_at = ? WHERE id = ?`, start, start, execID); err != nil {
			t.Fatalf("backdate start: %v", err)
		}

		dispatcher := NewDispatcher(store, NewRunner(), nil)
		if reconciled := dispatcher.reconcileOrphanedExecutions(); reconciled != 1 {
			t.Errorf("reconciled = %d, want 1", reconciled)
		}

		exec, err := store.GetExecution(execID)
		if err != nil {
			t.Fatalf("GetExecution: %v", err)
		}
		if exec.Status != "stalled" {
			t.Errorf("status = %q, want %q", exec.Status, "stalled")
		}
	})

	t.Run("claimed running row becomes stalled when branch not merged", func(t *testing.T) {
		store, cleanup := setupTestStore(t)
		defer cleanup()

		task := &Task{ID: "GH-4392-R1", ProjectPath: "/project-orphan-r"}
		execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
		if err != nil {
			t.Fatalf("setup Begin: %v", err)
		}

		origCheck := staleRunningMergedPRCheck
		staleRunningMergedPRCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
		defer func() { staleRunningMergedPRCheck = origCheck }()

		dispatcher := NewDispatcher(store, NewRunner(), nil)
		if reconciled := dispatcher.reconcileOrphanedExecutions(); reconciled != 1 {
			t.Fatalf("expected 1 reconciled execution, got %d", reconciled)
		}

		exec, err := store.GetExecution(execID)
		if err != nil {
			t.Fatalf("GetExecution: %v", err)
		}
		if exec.Status != "stalled" {
			t.Errorf("expected status 'stalled', got %q", exec.Status)
		}
	})

	t.Run("claimed running row heals to completed when branch already merged", func(t *testing.T) {
		store, cleanup := setupTestStore(t)
		defer cleanup()

		task := &Task{ID: "GH-4392-R2", ProjectPath: "/project-orphan-merged"}
		execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
		if err != nil {
			t.Fatalf("setup Begin: %v", err)
		}

		const mergedPRURL = "https://github.com/qf-studio/pilot/pull/9101"
		origCheck := staleRunningMergedPRCheck
		staleRunningMergedPRCheck = func(_ context.Context, projectPath, branch string) (string, error) {
			if projectPath == "/project-orphan-merged" && branch == "pilot/GH-4392-R2" {
				return mergedPRURL, nil
			}
			return "", nil
		}
		defer func() { staleRunningMergedPRCheck = origCheck }()

		dispatcher := NewDispatcher(store, NewRunner(), nil)
		dispatcher.reconcileOrphanedExecutions()

		exec, err := store.GetExecution(execID)
		if err != nil {
			t.Fatalf("GetExecution: %v", err)
		}
		if exec.Status != "completed" {
			t.Errorf("expected status 'completed', got %q", exec.Status)
		}
		if exec.PRUrl != mergedPRURL {
			t.Errorf("expected pr_url %q, got %q", mergedPRURL, exec.PRUrl)
		}

		events, err := store.ListExecutionEvents(execID)
		if err != nil {
			t.Fatalf("ListExecutionEvents: %v", err)
		}
		if len(events) != 1 || events[0].Stage != memory.StageCompleted {
			t.Fatalf("expected 1 StageCompleted event, got %+v", events)
		}
	})

	t.Run("claimed running row heals using recorded branch, not reconstructed task-id branch", func(t *testing.T) {
		// GH-4409: boot reconciliation's own merged-PR heal check must use the
		// same branch-derivation fix as recoverStaleRunningTasks — a claimed
		// decomposed-subtask row found at boot recorded its PARENT's branch,
		// not one reconstructed from its own task ID.
		store, cleanup := setupTestStore(t)
		defer cleanup()

		subtask := &Task{ID: "GH-4409-5", ProjectPath: "/project-epic-boot", Branch: "pilot/GH-4409"}
		execID, err := NewExecutionLifecycle(store).Begin(subtask, ExecStatusRunning)
		if err != nil {
			t.Fatalf("setup Begin: %v", err)
		}

		const mergedPRURL = "https://github.com/qf-studio/pilot/pull/9202"
		origCheck := staleRunningMergedPRCheck
		staleRunningMergedPRCheck = func(_ context.Context, projectPath, branch string) (string, error) {
			if branch == "pilot/GH-4409-5" {
				t.Errorf("staleRunningMergedPRCheck probed the reconstructed subtask branch %q instead of the recorded parent branch", branch)
			}
			if projectPath == "/project-epic-boot" && branch == "pilot/GH-4409" {
				return mergedPRURL, nil
			}
			return "", nil
		}
		defer func() { staleRunningMergedPRCheck = origCheck }()

		dispatcher := NewDispatcher(store, NewRunner(), nil)
		dispatcher.reconcileOrphanedExecutions()

		exec, err := store.GetExecution(execID)
		if err != nil {
			t.Fatalf("GetExecution: %v", err)
		}
		if exec.Status != "completed" {
			t.Errorf("expected status 'completed', got %q", exec.Status)
		}
		if exec.PRUrl != mergedPRURL {
			t.Errorf("expected pr_url %q, got %q", mergedPRURL, exec.PRUrl)
		}
	})

	t.Run("unclaimed queued row (bare SaveExecution) is left untouched", func(t *testing.T) {
		store, cleanup := setupTestStore(t)
		defer cleanup()

		// GH-3732 restart-adoption fixtures use bare SaveExecution — no
		// execution_claims row. Boot reconciliation must not touch these, or
		// TestDispatcher_AdoptQueuedProjectsOnRestart's FIFO drain breaks.
		if err := store.SaveExecution(&memory.Execution{
			ID: "exec-unclaimed", TaskID: "GH-4392-UNCLAIMED", ProjectPath: "/project-unclaimed", Status: "queued",
		}); err != nil {
			t.Fatalf("SaveExecution: %v", err)
		}

		dispatcher := NewDispatcher(store, NewRunner(), nil)
		if reconciled := dispatcher.reconcileOrphanedExecutions(); reconciled != 0 {
			t.Fatalf("expected 0 reconciled (unclaimed row), got %d", reconciled)
		}

		exec, err := store.GetExecution("exec-unclaimed")
		if err != nil {
			t.Fatalf("GetExecution: %v", err)
		}
		if exec.Status != "queued" {
			t.Errorf("expected unclaimed row to remain 'queued', got %q", exec.Status)
		}
	})

	t.Run("claimed queued row already completed elsewhere is deleted", func(t *testing.T) {
		store, cleanup := setupTestStore(t)
		defer cleanup()

		const taskID = "GH-4392-DUP"
		const projectPath = "/project-orphan-dup"

		if err := store.SaveExecution(&memory.Execution{
			ID: "exec-dup-completed", TaskID: taskID, ProjectPath: projectPath, Status: "completed",
			PRUrl: "https://github.com/qf-studio/pilot/pull/9102",
		}); err != nil {
			t.Fatalf("SaveExecution(completed): %v", err)
		}

		task := &Task{ID: taskID, ProjectPath: projectPath}
		execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusQueued)
		if err != nil {
			t.Fatalf("setup Begin: %v", err)
		}

		dispatcher := NewDispatcher(store, NewRunner(), nil)
		dispatcher.reconcileOrphanedExecutions()

		exec, err := store.GetExecution(execID)
		if err == nil && exec != nil {
			t.Errorf("expected orphaned duplicate row %s to be deleted, but it still exists with status %q", execID, exec.Status)
		}
	})
}

// TestDispatcher_ReconcileOrphanedExecutions_Idempotent verifies boot
// reconciliation only ever fires once per row (GH-4392 acceptance
// criterion): once a dead-owner row has been transitioned to 'stalled', a
// second restart's boot pass must find nothing left to reconcile —
// GetClaimedNonTerminalExecutions no longer returns a terminal row — and
// must not write a second execution_events entry for it.
func TestDispatcher_ReconcileOrphanedExecutions_Idempotent(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-4392-IDEMPOTENT", ProjectPath: "/project-idempotent"}
	execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
	if err != nil {
		t.Fatalf("setup Begin: %v", err)
	}
	stubBootPRChecks(t)

	first := NewDispatcher(store, NewRunner(), nil).reconcileOrphanedExecutions()
	if first != 1 {
		t.Fatalf("expected 1 reconciled on first pass, got %d", first)
	}

	// Simulate a second restart: a brand new Dispatcher against the same
	// store.
	second := NewDispatcher(store, NewRunner(), nil).reconcileOrphanedExecutions()
	if second != 0 {
		t.Fatalf("expected 0 reconciled on second pass (idempotent), got %d", second)
	}

	events, err := store.ListExecutionEvents(execID)
	if err != nil {
		t.Fatalf("ListExecutionEvents: %v", err)
	}
	if len(events) != 1 {
		t.Errorf("expected exactly 1 stalled event across both boot passes, got %d: %+v", len(events), events)
	}
}

// TestDispatcher_ReconcileOrphanedExecutions_ClearsRepickBackoff is the
// GH-4454 subtask 1 regression test: a daemon restart is not evidence a task
// can't succeed, so boot reconciliation stalling a dead-owner row must clear
// any repick_backoff state already accumulated for that task — otherwise the
// generation+1 retry this stall enables inherits a consecutive-drop count
// inflated by restart churn instead of genuine failures, pushing the task
// toward dispatcherRepickHardCap for reasons unrelated to the task itself.
func TestDispatcher_ReconcileOrphanedExecutions_ClearsRepickBackoff(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-4454-BACKOFF", ProjectPath: "/project-boot-backoff"}
	execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
	if err != nil {
		t.Fatalf("setup Begin: %v", err)
	}
	stubBootPRChecks(t)

	dispatcher := NewDispatcher(store, NewRunner(), nil)
	key := repickBackoffKey(task.ProjectPath, task.ID)

	// Simulate consecutive drops already accumulated BEFORE the restart (e.g.
	// real repicks from a prior daemon lifetime), sitting one shy of the hard
	// cap.
	const preExistingDrops = dispatcherRepickHardCap - 1
	if err := dispatcher.SetRepickBackoffState(key, preExistingDrops, time.Now().Add(-time.Minute)); err != nil {
		t.Fatalf("setup SetRepickBackoffState: %v", err)
	}

	if reconciled := dispatcher.reconcileOrphanedExecutions(); reconciled != 1 {
		t.Fatalf("expected 1 reconciled execution, got %d", reconciled)
	}

	exec, err := store.GetExecution(execID)
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	if exec.Status != "stalled" {
		t.Errorf("expected status 'stalled', got %q", exec.Status)
	}

	if _, _, found, err := dispatcher.RepickBackoffState(key); err != nil {
		t.Fatalf("RepickBackoffState: %v", err)
	} else if found {
		t.Fatal("expected boot reconciliation to clear repick backoff state for the row it stalled, but state still exists")
	}
}

// TestDispatcher_BootOrphanReconciliation_EnablesGenerationRetry is the
// GH-4392 acceptance test: a dead daemon's claimed 'queued' row must not
// wedge the task forever. After Dispatcher.Start's boot reconciliation
// transitions it to 'stalled' (a terminal status), nextRetryGeneration's
// dead-owner path (GH-4372) sees the claim is dead and hands out a
// generation+1 retry on the very next dispatch attempt — closing the
// "dispatch claim lost" loop that TASK-409's AWS cutover incident hit.
func TestDispatcher_BootOrphanReconciliation_EnablesGenerationRetry(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-4392-RETRY", ProjectPath: "/project-retry"}

	// Simulate the dead pre-restart daemon: it claimed generation 0 and left
	// the row 'running' (e.g. TASK-409's AWS cutover kill). GH-6177: a
	// 'queued' row now stays queued at boot, so only a running row exercises
	// the stalled-claim retry path.
	if _, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning); err != nil {
		t.Fatalf("setup Begin: %v", err)
	}
	stubBootPRChecks(t)

	// Fresh process, fresh Dispatcher — Start() runs boot reconciliation
	// before anything else, including before any worker exists.
	dispatcher := NewDispatcher(store, NewRunner(), nil)
	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer dispatcher.Stop()

	gen, retry, err := dispatcher.nextRetryGeneration(task.ID, task.ProjectPath)
	if err != nil {
		t.Fatalf("nextRetryGeneration: %v", err)
	}
	if !retry {
		t.Fatalf("expected retry=true after boot reconciliation stalled the dead claim, got retry=false")
	}
	if gen != 1 {
		t.Errorf("expected generation 1, got %d", gen)
	}

	// The actual dispatch path: a fresh Task struct simulating the next
	// poller pickup for the same (task.ID, task.ProjectPath).
	freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath}
	execID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry: %v", err)
	}
	if execID == "" {
		t.Fatal("expected a fresh execID claiming generation 1, got empty (pickup dropped)")
	}

	exec, err := store.GetExecution(execID)
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	if exec.Status != "queued" {
		t.Errorf("expected fresh generation-1 execution to be 'queued', got %q", exec.Status)
	}

	genCheck, _, found, err := store.LatestClaimGeneration(task.ID, task.ProjectPath)
	if err != nil {
		t.Fatalf("LatestClaimGeneration: %v", err)
	}
	if !found || genCheck != 1 {
		t.Errorf("expected latest claim generation 1, found=%v got=%d", found, genCheck)
	}
}

// TestDispatcher_ReconcileOrphanedExecutions_OpenPRHealsToCompleted is the
// GH-5984 regression test: a claimed running row left by a dead daemon whose
// task branch already has an open PR heals to completed with that pr_url, so
// nextRetryGeneration grants no generation+1 retry. A row with no PR evidence
// at all still stalls (GH-4392).
func TestDispatcher_ReconcileOrphanedExecutions_OpenPRHealsToCompleted(t *testing.T) {
	const prURL = "https://github.com/qf-studio/pilot/pull/5984"

	tests := []struct {
		name       string
		openPR     bool
		eventStage memory.Stage
		eventText  string
		wantStatus string
		wantPRURL  string
		wantRetry  bool
	}{
		{name: "open PR on task branch", openPR: true, wantStatus: "completed", wantPRURL: prURL},
		{name: "no PR evidence stalls", wantStatus: "stalled", wantRetry: true},
		{name: "unrelated event stalls", eventStage: memory.StageStalled, eventText: "x", wantStatus: "stalled", wantRetry: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()

			task := &Task{ID: "GH-5984-OPEN", ProjectPath: "/project-open-pr-boot"}
			execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
			if err != nil {
				t.Fatalf("setup Begin: %v", err)
			}
			if tt.eventStage != "" {
				if err := store.RecordExecutionEvent(execID, tt.eventStage, tt.eventText); err != nil {
					t.Fatalf("RecordExecutionEvent: %v", err)
				}
			}

			origOpenCheck := staleRunningOpenPRCheck
			staleRunningOpenPRCheck = func(_ context.Context, projectPath, branch string) (string, error) {
				if tt.openPR && projectPath == task.ProjectPath && branch == "pilot/GH-5984-OPEN" {
					return prURL, nil
				}
				return "", nil
			}
			defer func() { staleRunningOpenPRCheck = origOpenCheck }()

			dispatcher := NewDispatcher(store, NewRunner(), nil)
			dispatcher.reconcileOrphanedExecutions()

			got, err := store.GetExecution(execID)
			if err != nil {
				t.Fatalf("GetExecution: %v", err)
			}
			if got.Status != tt.wantStatus {
				t.Errorf("status = %q, want %q", got.Status, tt.wantStatus)
			}
			if got.PRUrl != tt.wantPRURL {
				t.Errorf("pr_url = %q, want %q", got.PRUrl, tt.wantPRURL)
			}

			_, retry, err := dispatcher.nextRetryGeneration(task.ID, task.ProjectPath)
			if err != nil {
				t.Fatalf("nextRetryGeneration: %v", err)
			}
			if retry != tt.wantRetry {
				t.Errorf("nextRetryGeneration retry = %v, want %v", retry, tt.wantRetry)
			}
		})
	}
}

// TestDispatcher_ReconcileOrphanedExecutions_PRCreatedEventHealsToCompleted
// covers the restart window after the runner records pr_created but before
// ProjectWorker persists pr_url: the open-PR check is unreachable (no PR
// found), yet the pr_created event carries the URL, so the row completes.
func TestDispatcher_ReconcileOrphanedExecutions_PRCreatedEventHealsToCompleted(t *testing.T) {
	tests := []struct {
		name       string
		detail     string
		wantStatus string
		wantPRURL  string
	}{
		{name: "pr created event", detail: "pr created: https://github.com/qf-studio/pilot/pull/5990", wantStatus: "completed", wantPRURL: "https://github.com/qf-studio/pilot/pull/5990"},
		{name: "adopted open pr event", detail: "adopted existing open pr: https://github.com/qf-studio/pilot/pull/5991", wantStatus: "completed", wantPRURL: "https://github.com/qf-studio/pilot/pull/5991"},
		{name: "event without url stalls", detail: "pr created", wantStatus: "stalled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()

			task := &Task{ID: "GH-5984-EVT", ProjectPath: "/project-pr-event-boot"}
			execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
			if err != nil {
				t.Fatalf("setup Begin: %v", err)
			}
			if err := store.RecordExecutionEvent(execID, memory.StagePRCreated, tt.detail); err != nil {
				t.Fatalf("RecordExecutionEvent: %v", err)
			}

			origOpenCheck := staleRunningOpenPRCheck
			staleRunningOpenPRCheck = func(_ context.Context, _, _ string) (string, error) {
				return "", errors.New("gh unreachable")
			}
			defer func() { staleRunningOpenPRCheck = origOpenCheck }()

			dispatcher := NewDispatcher(store, NewRunner(), nil)
			dispatcher.reconcileOrphanedExecutions()

			got, err := store.GetExecution(execID)
			if err != nil {
				t.Fatalf("GetExecution: %v", err)
			}
			if got.Status != tt.wantStatus {
				t.Errorf("status = %q, want %q", got.Status, tt.wantStatus)
			}
			if got.PRUrl != tt.wantPRURL {
				t.Errorf("pr_url = %q, want %q", got.PRUrl, tt.wantPRURL)
			}

			_, retry, err := dispatcher.nextRetryGeneration(task.ID, task.ProjectPath)
			if err != nil {
				t.Fatalf("nextRetryGeneration: %v", err)
			}
			if wantRetry := tt.wantStatus == "stalled"; retry != wantRetry {
				t.Errorf("nextRetryGeneration retry = %v, want %v", retry, wantRetry)
			}
		})
	}
}

// TestDispatcher_ReconcileOrphanedExecutions_ClosedPRFromEventDoesNotHeal
// covers GH-5991: a pr_created event outlives its PR, so when the open-PR check
// finds nothing the event URL heals the row only if that PR is open or merged.
func TestDispatcher_ReconcileOrphanedExecutions_ClosedPRFromEventDoesNotHeal(t *testing.T) {
	const prURL = "https://github.com/qf-studio/pilot/pull/5991"
	tests := []struct {
		name       string
		state      string
		stateErr   error
		wantStatus string
		wantPRURL  string
	}{
		{name: "closed unmerged stalls", state: "CLOSED", wantStatus: "stalled"},
		{name: "unreadable state stalls", stateErr: errors.New("gh unreachable"), wantStatus: "stalled"},
		{name: "open heals", state: "OPEN", wantStatus: "completed", wantPRURL: prURL},
		{name: "merged heals", state: "MERGED", wantStatus: "completed", wantPRURL: prURL},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()

			task := &Task{ID: "GH-5991-EVT", ProjectPath: "/project-closed-pr-event"}
			execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
			if err != nil {
				t.Fatalf("setup Begin: %v", err)
			}
			if err := store.RecordExecutionEvent(execID, memory.StagePRCreated, "pr created: "+prURL); err != nil {
				t.Fatalf("RecordExecutionEvent: %v", err)
			}

			origOpenCheck := staleRunningOpenPRCheck
			staleRunningOpenPRCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
			defer func() { staleRunningOpenPRCheck = origOpenCheck }()
			origStateCheck := staleRunningPRStateCheck
			staleRunningPRStateCheck = func(_ context.Context, projectPath, url string) (string, error) {
				if projectPath != task.ProjectPath || url != prURL {
					t.Errorf("state check got (%q, %q), want (%q, %q)", projectPath, url, task.ProjectPath, prURL)
				}
				return tt.state, tt.stateErr
			}
			defer func() { staleRunningPRStateCheck = origStateCheck }()

			dispatcher := NewDispatcher(store, NewRunner(), nil)
			dispatcher.reconcileOrphanedExecutions()

			got, err := store.GetExecution(execID)
			if err != nil {
				t.Fatalf("GetExecution: %v", err)
			}
			if got.Status != tt.wantStatus {
				t.Errorf("status = %q, want %q", got.Status, tt.wantStatus)
			}
			if got.PRUrl != tt.wantPRURL {
				t.Errorf("pr_url = %q, want %q", got.PRUrl, tt.wantPRURL)
			}
			_, retry, err := dispatcher.nextRetryGeneration(task.ID, task.ProjectPath)
			if err != nil {
				t.Fatalf("nextRetryGeneration: %v", err)
			}
			if wantRetry := tt.wantStatus == "stalled"; retry != wantRetry {
				t.Errorf("nextRetryGeneration retry = %v, want %v", retry, wantRetry)
			}
		})
	}
}

// TestDispatcher_BeginWithGenerationRetry_ArmsRepickBackoff is the GH-4394
// subtask 2 regression test: a successful terminal-claim re-pick (the
// "dispatch re-pick: prior claim was terminal but task is not done" path)
// must extend the SAME repick_backoff row the poller-originated throttle
// (#4385) reads/writes, not leave it untouched the way it did before this
// fix — which was the actual mechanism behind GH-85 re-picking 5x in ~15 min
// with no backoff growth.
func TestDispatcher_BeginWithGenerationRetry_ArmsRepickBackoff(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-4394-ARM", ProjectPath: "/project-arm"}
	execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
	if err != nil {
		t.Fatalf("setup Begin: %v", err)
	}
	if err := store.UpdateExecutionStatus(execID, "failed"); err != nil {
		t.Fatalf("setup: failed to mark generation 0 as failed: %v", err)
	}

	dispatcher := NewDispatcher(store, NewRunner(), nil)
	key := repickBackoffKey(task.ProjectPath, task.ID)

	if _, _, found, err := dispatcher.RepickBackoffState(key); err != nil {
		t.Fatalf("RepickBackoffState: %v", err)
	} else if found {
		t.Fatal("expected no repick backoff state before the first re-pick")
	}

	before := time.Now()
	freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath}
	retryExecID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry: %v", err)
	}
	if retryExecID == "" {
		t.Fatal("expected the first re-pick to succeed with a fresh execID")
	}

	consecutive, nextAllowedAt, found, err := dispatcher.RepickBackoffState(key)
	if err != nil {
		t.Fatalf("RepickBackoffState after re-pick: %v", err)
	}
	if !found {
		t.Fatal("expected the re-pick to persist repick backoff state")
	}
	if consecutive != 1 {
		t.Errorf("expected consecutive_drops=1 after one re-pick, got %d", consecutive)
	}
	if !nextAllowedAt.After(before) {
		t.Errorf("expected next_allowed_at (%v) to be after the re-pick (%v)", nextAllowedAt, before)
	}
}

// TestDispatcher_BeginWithGenerationRetry_ThrottledWithinBackoffWindow is the
// GH-4394 subtask 2 core regression test: once a re-pick has armed the
// backoff, a SECOND re-pick attempt for the same task within the cooldown
// window must be dropped — not silently re-armed on every poll tick the way
// GH-85 was (5 repicks in ~15 min, no growth).
func TestDispatcher_BeginWithGenerationRetry_ThrottledWithinBackoffWindow(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-4394-THROTTLE", ProjectPath: "/project-throttle"}
	dispatcher := NewDispatcher(store, NewRunner(), nil)
	key := repickBackoffKey(task.ProjectPath, task.ID)

	// Simulate an already-armed backoff window from a prior re-pick, well in
	// the future so this test isn't timing-sensitive.
	if err := dispatcher.SetRepickBackoffState(key, 3, time.Now().Add(5*time.Minute)); err != nil {
		t.Fatalf("SetRepickBackoffState: %v", err)
	}

	// A prior claim that IS eligible for retry (terminal, not done) —
	// otherwise nextRetryGeneration itself would short-circuit before the
	// backoff gate is ever reached, and this test wouldn't prove anything.
	execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
	if err != nil {
		t.Fatalf("setup Begin: %v", err)
	}
	if err := store.UpdateExecutionStatus(execID, "failed"); err != nil {
		t.Fatalf("setup: failed to mark generation 0 as failed: %v", err)
	}

	gen, retry, err := dispatcher.nextRetryGeneration(task.ID, task.ProjectPath)
	if err != nil {
		t.Fatalf("nextRetryGeneration: %v", err)
	}
	if !retry || gen != 1 {
		t.Fatalf("expected retry=true generation=1 as the precondition for this test, got retry=%v gen=%d", retry, gen)
	}

	freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath}
	retryExecID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry: %v", err)
	}
	if retryExecID != "" {
		t.Fatal("expected the re-pick to be dropped while the backoff window is active, got a fresh execID")
	}

	if genCheck, _, found, err := store.LatestClaimGeneration(task.ID, task.ProjectPath); err != nil {
		t.Fatalf("LatestClaimGeneration: %v", err)
	} else if found && genCheck != 0 {
		t.Errorf("expected no generation-1 claim to have been made while throttled, latest generation=%d", genCheck)
	}

	consecutive, _, found, err := dispatcher.RepickBackoffState(key)
	if err != nil {
		t.Fatalf("RepickBackoffState: %v", err)
	}
	if !found || consecutive != 3 {
		t.Errorf("expected the throttled attempt to leave backoff state untouched (consecutive_drops=3), got found=%v consecutive=%d", found, consecutive)
	}
}

// TestDispatcher_BeginWithGenerationRetry_OperatorCancelBypassesHardCap is
// the GH-4454 subtask 2 acceptance test: an operator-cancelled claim
// (status="cancelled", the manual-intervention value used to unblock a
// wedged head-of-queue task — see priorClaimWasOperatorCancelled) must not
// be treated as a failure by the hard-cap accounting. Even with the
// persisted consecutive-drop count already AT dispatcherRepickHardCap,
// beginWithGenerationRetry must still grant the retry (not stall the task
// or raise an alert) and must clear the backoff state instead of growing
// it — otherwise an operator's own cancel-to-unblock attempts permanently
// stall the very task they were trying to save.
func TestDispatcher_BeginWithGenerationRetry_OperatorCancelBypassesHardCap(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-4454-CANCEL", ProjectPath: "/project-cancel", Title: "Operator-cancelled task"}
	runner := NewRunner()
	processor := &fakeAlertProcessor{}
	runner.SetAlertProcessor(processor)
	dispatcher := NewDispatcher(store, runner, nil)
	key := repickBackoffKey(task.ProjectPath, task.ID)

	// Already at the hard cap — if this repick were treated like an ordinary
	// failure-driven retry, it would trip stallTaskAfterRepickHardCap.
	if err := dispatcher.SetRepickBackoffState(key, dispatcherRepickHardCap, time.Now().Add(-time.Minute)); err != nil {
		t.Fatalf("SetRepickBackoffState: %v", err)
	}

	execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
	if err != nil {
		t.Fatalf("setup Begin: %v", err)
	}
	// Operator-cancelled, not failed — the manual-intervention value that
	// must be exempted from the hard-cap counter.
	if err := store.UpdateExecutionStatus(execID, "cancelled"); err != nil {
		t.Fatalf("setup: failed to mark generation 0 as cancelled: %v", err)
	}

	freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath, Title: task.Title}
	retryExecID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry: %v", err)
	}
	if retryExecID == "" {
		t.Fatal("expected the operator-cancelled repick to succeed despite the hard cap being reached")
	}

	if genCheck, _, found, err := store.LatestClaimGeneration(task.ID, task.ProjectPath); err != nil {
		t.Fatalf("LatestClaimGeneration: %v", err)
	} else if !found || genCheck != 1 {
		t.Errorf("expected a generation-1 claim after the operator-cancelled repick, found=%v generation=%d", found, genCheck)
	}

	if len(processor.events) != 0 {
		t.Fatalf("expected no hard-cap alert for an operator-cancelled repick, got %d: %+v", len(processor.events), processor.events)
	}

	if stalledExec, err := store.GetExecution(execID); err != nil {
		t.Fatalf("GetExecution: %v", err)
	} else if stalledExec.Status == "stalled" {
		t.Error("expected the operator-cancelled execution to be left alone, not marked stalled")
	}

	if _, _, found, err := dispatcher.RepickBackoffState(key); err != nil {
		t.Fatalf("RepickBackoffState: %v", err)
	} else if found {
		t.Error("expected the operator-cancelled repick to clear backoff state instead of growing it")
	}
}

// TestDispatcher_BeginWithGenerationRetry_HardCapStallsInsteadOfRetrying is
// the GH-4394 subtask 5 acceptance test: exponential backoff alone (subtask
// 2/3) never stops a doomed task from retrying — it only slows the interval
// down, capping at ~16 min forever. Once consecutive repicks reach
// dispatcherRepickHardCap, beginWithGenerationRetry must stop granting new
// generations altogether, mark the claimed execution "stalled", and raise an
// alert — instead of retrying yet again once the backoff window (already
// elapsed here) permits it.
func TestDispatcher_BeginWithGenerationRetry_HardCapStallsInsteadOfRetrying(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-4394-HARDCAP", ProjectPath: "/project-hardcap", Title: "Hard cap task"}
	runner := NewRunner()
	processor := &fakeAlertProcessor{}
	runner.SetAlertProcessor(processor)
	dispatcher := NewDispatcher(store, runner, nil)
	key := repickBackoffKey(task.ProjectPath, task.ID)

	// Already at the hard cap, and the backoff window has already elapsed —
	// proving the hard cap itself (not the window) is what stops the retry.
	if err := dispatcher.SetRepickBackoffState(key, dispatcherRepickHardCap, time.Now().Add(-time.Minute)); err != nil {
		t.Fatalf("SetRepickBackoffState: %v", err)
	}

	// A prior claim that IS eligible for retry (terminal, not done) —
	// otherwise nextRetryGeneration itself would short-circuit before the
	// hard cap gate is ever reached.
	execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
	if err != nil {
		t.Fatalf("setup Begin: %v", err)
	}
	if err := store.UpdateExecutionStatus(execID, "failed"); err != nil {
		t.Fatalf("setup: failed to mark generation 0 as failed: %v", err)
	}

	gen, retry, err := dispatcher.nextRetryGeneration(task.ID, task.ProjectPath)
	if err != nil {
		t.Fatalf("nextRetryGeneration: %v", err)
	}
	if !retry || gen != 1 {
		t.Fatalf("expected retry=true generation=1 as the precondition for this test, got retry=%v gen=%d", retry, gen)
	}

	freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath, Title: task.Title}
	retryExecID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry: %v", err)
	}
	if retryExecID != "" {
		t.Fatal("expected the re-pick to be dropped once the hard cap is reached, got a fresh execID")
	}

	if genCheck, _, found, err := store.LatestClaimGeneration(task.ID, task.ProjectPath); err != nil {
		t.Fatalf("LatestClaimGeneration: %v", err)
	} else if found && genCheck != 0 {
		t.Errorf("expected no generation-1 claim once the hard cap tripped, latest generation=%d", genCheck)
	}

	stalledExec, err := store.GetExecution(execID)
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	if stalledExec.Status != "stalled" {
		t.Errorf("expected the claimed execution to be marked stalled, got status=%q", stalledExec.Status)
	}

	if len(processor.events) != 1 {
		t.Fatalf("expected exactly 1 alert event, got %d: %+v", len(processor.events), processor.events)
	}
	if processor.events[0].TaskID != task.ID {
		t.Errorf("expected alert for task %q, got %q", task.ID, processor.events[0].TaskID)
	}
	if processor.events[0].Metadata["reason"] != "repick_hard_cap_stalled" {
		t.Errorf("expected alert metadata reason=repick_hard_cap_stalled, got %q", processor.events[0].Metadata["reason"])
	}
}

// TestDispatcher_StallTaskAfterRepickHardCap_SurfacesStalledIssue is the
// GH-4454 subtask 3 regression test: reaching the repick hard cap must label
// the task's GitHub issue pilot-blocked (dropping pilot-failed/
// pilot-in-progress) instead of leaving it eligible to keep winning
// studio-sdk's scope-overlap dispatch grouping — a stalled head issue that
// keeps winning its scope cluster silently starves every sibling issue that
// touches the same files (the "7h silent idle" in GH-4454's title).
func TestDispatcher_StallTaskAfterRepickHardCap_SurfacesStalledIssue(t *testing.T) {
	fakeBin := t.TempDir()
	logFile := filepath.Join(t.TempDir(), "gh-calls.log")
	script := filepath.Join(fakeBin, "gh")
	content := "#!/bin/sh\n" + `echo "$@" >> "` + logFile + `"` + "\nexit 0\n"
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	origPATH := os.Getenv("PATH")
	t.Setenv("PATH", fakeBin+string(filepath.ListSeparator)+origPATH)

	store, cleanup := setupTestStore(t)
	defer cleanup()

	projectDir := t.TempDir()
	task := &Task{ID: "GH-9001", ProjectPath: projectDir, Title: "Wedged head issue", SourceAdapter: "github"}
	runner := NewRunner()
	dispatcher := NewDispatcher(store, runner, nil)

	execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
	if err != nil {
		t.Fatalf("setup Begin: %v", err)
	}
	if err := store.UpdateExecutionStatus(execID, "failed"); err != nil {
		t.Fatalf("setup: failed to mark generation 0 as failed: %v", err)
	}

	dispatcher.stallTaskAfterRepickHardCap(task, 0, dispatcherRepickHardCap)

	stalledExec, err := store.GetExecution(execID)
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	if stalledExec.Status != "stalled" {
		t.Fatalf("expected execution stalled, got %q", stalledExec.Status)
	}

	logBytes, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("expected gh CLI to be invoked, but log file missing: %v", err)
	}
	calls := string(logBytes)
	if !strings.Contains(calls, "issue comment 9001") {
		t.Errorf("expected a comment posted to issue 9001, got calls:\n%s", calls)
	}
	if !strings.Contains(calls, "issue edit 9001") {
		t.Errorf("expected a label edit on issue 9001, got calls:\n%s", calls)
	}
	if !strings.Contains(calls, "--add-label pilot-blocked") {
		t.Errorf("expected pilot-blocked to be added, got calls:\n%s", calls)
	}
	if !strings.Contains(calls, "--remove-label pilot-failed") {
		t.Errorf("expected pilot-failed to be removed, got calls:\n%s", calls)
	}
	if !strings.Contains(calls, "--remove-label pilot-in-progress") {
		t.Errorf("expected pilot-in-progress to be removed, got calls:\n%s", calls)
	}
}

// TestDispatcher_StallTaskAfterRepickHardCap_NonGitHubTaskSkipsGHCLI ensures
// the GH-4454 subtask 3 surfacing logic only shells out for GitHub-sourced
// tasks — mirrors postTitleRejectionEscalation's existing adapter guard so a
// Linear/GitLab/Jira task never triggers a `gh` CLI call it can't act on.
func TestDispatcher_StallTaskAfterRepickHardCap_NonGitHubTaskSkipsGHCLI(t *testing.T) {
	fakeBin := t.TempDir()
	logFile := filepath.Join(t.TempDir(), "gh-calls.log")
	script := filepath.Join(fakeBin, "gh")
	content := "#!/bin/sh\n" + `echo "$@" >> "` + logFile + `"` + "\nexit 0\n"
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatalf("write fake gh: %v", err)
	}
	origPATH := os.Getenv("PATH")
	t.Setenv("PATH", fakeBin+string(filepath.ListSeparator)+origPATH)

	store, cleanup := setupTestStore(t)
	defer cleanup()

	projectDir := t.TempDir()
	task := &Task{ID: "GL-42", ProjectPath: projectDir, Title: "Non-GitHub task", SourceAdapter: "gitlab"}
	runner := NewRunner()
	dispatcher := NewDispatcher(store, runner, nil)

	execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
	if err != nil {
		t.Fatalf("setup Begin: %v", err)
	}
	if err := store.UpdateExecutionStatus(execID, "failed"); err != nil {
		t.Fatalf("setup: failed to mark generation 0 as failed: %v", err)
	}

	dispatcher.stallTaskAfterRepickHardCap(task, 0, dispatcherRepickHardCap)

	if _, err := os.ReadFile(logFile); err == nil {
		t.Error("expected no gh CLI invocation for a non-GitHub task")
	}
}

// TestDispatcher_BeginWithGenerationRetry_HardCapIsIdempotent covers the
// GH-4394 subtask 5 quiet-repeat requirement: once a task has been stalled by
// the hard cap, subsequent poll ticks that reach the same gate (e.g. after
// the backoff window elapses again) must not re-alert or write a duplicate
// execution event — the task stays quiet until a human re-arms it.
func TestDispatcher_BeginWithGenerationRetry_HardCapIsIdempotent(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-4394-HARDCAP-IDEMPOTENT", ProjectPath: "/project-hardcap-idempotent"}
	runner := NewRunner()
	processor := &fakeAlertProcessor{}
	runner.SetAlertProcessor(processor)
	dispatcher := NewDispatcher(store, runner, nil)
	key := repickBackoffKey(task.ProjectPath, task.ID)

	if err := dispatcher.SetRepickBackoffState(key, dispatcherRepickHardCap, time.Now().Add(-time.Minute)); err != nil {
		t.Fatalf("SetRepickBackoffState: %v", err)
	}

	execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
	if err != nil {
		t.Fatalf("setup Begin: %v", err)
	}
	if err := store.UpdateExecutionStatus(execID, "failed"); err != nil {
		t.Fatalf("setup: failed to mark generation 0 as failed: %v", err)
	}

	freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath}
	for i := 0; i < 2; i++ {
		if execID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued); err != nil {
			t.Fatalf("beginWithGenerationRetry call %d: %v", i, err)
		} else if execID != "" {
			t.Fatalf("beginWithGenerationRetry call %d: expected dropped retry, got execID %q", i, execID)
		}
	}

	if len(processor.events) != 1 {
		t.Fatalf("expected exactly 1 alert event across both calls, got %d: %+v", len(processor.events), processor.events)
	}

	events, err := store.ListExecutionEvents(execID)
	if err != nil {
		t.Fatalf("ListExecutionEvents: %v", err)
	}
	stalledEvents := 0
	for _, e := range events {
		if e.Stage == memory.StageStalled {
			stalledEvents++
		}
	}
	if stalledEvents != 1 {
		t.Errorf("expected exactly 1 stalled execution event across both calls, got %d: %+v", stalledEvents, events)
	}
}

// TestDispatcher_BeginWithGenerationRetry_ThrottlesCanaryProjectSameAsRegular
// is the GH-4394 subtask 3 regression test. One of three hypotheses filed
// against the GH-85 incident (which happened to fire against the registered
// pilot-canary-sandbox project, GH-4240/TASK-379) was that IsCanary/
// ProjectConfig.Canary might short-circuit the repick backoff the same way it
// intentionally short-circuits metrics recording (runner.go's
// `if r.metricsRecorder != nil && !task.IsCanary` guards). Investigation found
// no such branch: beginWithGenerationRetry's backoff gate (dispatcher.go
// ~L913-930) never inspects task.IsCanary, and repickBackoffKey is keyed only
// on ProjectPath+TaskID, both of which are stable, config-registered values
// for a canary project just like any other. This test pins that: a
// canary-flagged task must be throttled by an already-armed backoff window
// exactly like a non-canary task (mirrors
// TestDispatcher_BeginWithGenerationRetry_ThrottledWithinBackoffWindow above,
// with IsCanary: true added) — if a future change adds an IsCanary
// short-circuit to this gate, this test fails.
func TestDispatcher_BeginWithGenerationRetry_ThrottlesCanaryProjectSameAsRegular(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-85", ProjectPath: "/canary-sandbox", IsCanary: true}
	dispatcher := NewDispatcher(store, NewRunner(), nil)
	key := repickBackoffKey(task.ProjectPath, task.ID)

	// Simulate an already-armed backoff window from a prior re-pick, well in
	// the future so this test isn't timing-sensitive.
	if err := dispatcher.SetRepickBackoffState(key, 3, time.Now().Add(5*time.Minute)); err != nil {
		t.Fatalf("SetRepickBackoffState: %v", err)
	}

	// A prior claim that IS eligible for retry (terminal, not done) —
	// otherwise nextRetryGeneration itself would short-circuit before the
	// backoff gate is ever reached, and this test wouldn't prove anything.
	execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
	if err != nil {
		t.Fatalf("setup Begin: %v", err)
	}
	if err := store.UpdateExecutionStatus(execID, "failed"); err != nil {
		t.Fatalf("setup: failed to mark generation 0 as failed: %v", err)
	}

	gen, retry, err := dispatcher.nextRetryGeneration(task.ID, task.ProjectPath)
	if err != nil {
		t.Fatalf("nextRetryGeneration: %v", err)
	}
	if !retry || gen != 1 {
		t.Fatalf("expected retry=true generation=1 as the precondition for this test, got retry=%v gen=%d", retry, gen)
	}

	freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath, IsCanary: true}
	retryExecID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry: %v", err)
	}
	if retryExecID != "" {
		t.Fatal("expected the canary task's re-pick to be dropped while the backoff window is active, got a fresh execID — IsCanary must not bypass the repick backoff gate")
	}

	consecutive, _, found, err := dispatcher.RepickBackoffState(key)
	if err != nil {
		t.Fatalf("RepickBackoffState: %v", err)
	}
	if !found || consecutive != 3 {
		t.Errorf("expected the throttled canary attempt to leave backoff state untouched (consecutive_drops=3), got found=%v consecutive=%d", found, consecutive)
	}
}

// markLatestClaimedExecution sets the status of (taskID, projectPath)'s
// currently claimed execution to status — a small test helper used to
// simulate a drop of a given class (e.g. "stalled" or "failed") before
// calling beginWithGenerationRetry to observe how the dispatcher accounts
// for it (GH-4502).
func markLatestClaimedExecution(t *testing.T, store *memory.Store, taskID, projectPath, status string) string {
	t.Helper()
	_, execID, found, err := store.LatestClaimGeneration(taskID, projectPath)
	if err != nil {
		t.Fatalf("LatestClaimGeneration: %v", err)
	}
	if !found {
		t.Fatal("expected a claimed execution to exist")
	}
	if err := store.UpdateExecutionStatus(execID, status); err != nil {
		t.Fatalf("UpdateExecutionStatus(%q): %v", status, err)
	}
	return execID
}

// TestDispatcher_BeginWithGenerationRetry_StallDropsDoNotCountTowardHardCap
// is the GH-4502 core acceptance test: pilot-console GH-24 saw 4 consecutive
// stall-watchdog kills wedge a healthy task, because each stall-kill grew
// the same consecutiveDrops counter a genuine failure does, tripping
// dispatcherRepickHardCap (5) on stalls alone. Four stalled drops followed
// by one genuine failed drop must leave the shared consecutiveDrops counter
// at 1 (only the failure counts) — not wedge the task — while the stall
// counter independently reflects the 4 stall-kills.
func TestDispatcher_BeginWithGenerationRetry_StallDropsDoNotCountTowardHardCap(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-4502-STALL4", ProjectPath: "/project-stall4"}
	dispatcher := NewDispatcher(store, NewRunner(), nil)
	key := repickBackoffKey(task.ProjectPath, task.ID)
	freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath}

	if _, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning); err != nil {
		t.Fatalf("setup Begin: %v", err)
	}

	// Four consecutive stall-kills: each repick must be granted (not wedged)
	// and must NOT grow consecutive_drops.
	for i := 0; i < 4; i++ {
		markLatestClaimedExecution(t, store, task.ID, task.ProjectPath, "stalled")
		execID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
		if err != nil {
			t.Fatalf("beginWithGenerationRetry (stall %d): %v", i+1, err)
		}
		if execID == "" {
			t.Fatalf("expected stall drop %d to be granted a retry, got dropped", i+1)
		}
	}

	stallDrops, found, err := dispatcher.StallDropCount(key)
	if err != nil {
		t.Fatalf("StallDropCount: %v", err)
	}
	if !found || stallDrops != 4 {
		t.Errorf("expected stall_drops=4 after 4 stall-kills, got found=%v count=%d", found, stallDrops)
	}
	if consecutive, _, found, err := dispatcher.RepickBackoffState(key); err != nil {
		t.Fatalf("RepickBackoffState: %v", err)
	} else if found && consecutive != 0 {
		t.Errorf("expected consecutive_drops=0 after only stall-kills, got found=%v consecutive=%d", found, consecutive)
	}

	// A fifth, genuine failure must grow consecutive_drops — and must still
	// be granted, since only 1 genuine failure has happened so far, nowhere
	// near dispatcherRepickHardCap.
	markLatestClaimedExecution(t, store, task.ID, task.ProjectPath, "failed")
	execID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry (failed): %v", err)
	}
	if execID == "" {
		t.Fatal("expected the task to NOT be wedged after 4 stalls + 1 failure — hard cap must not have tripped")
	}

	consecutive, _, found, err := dispatcher.RepickBackoffState(key)
	if err != nil {
		t.Fatalf("RepickBackoffState after failure: %v", err)
	}
	if !found || consecutive != 1 {
		t.Errorf("expected consecutive_drops=1 reflecting only the genuine failure, got found=%v consecutive=%d", found, consecutive)
	}

	if stallDrops, _, err := dispatcher.StallDropCount(key); err != nil {
		t.Fatalf("StallDropCount after failure: %v", err)
	} else if stallDrops != 4 {
		t.Errorf("expected stall_drops to remain 4 (untouched by the genuine failure), got %d", stallDrops)
	}
}

// TestDispatcher_BeginWithGenerationRetry_StallRetryReleasesPriorMonitorEntry
// is the GH-4609 subtask 2 acceptance test: granting a retry for a stalled
// claim must release/finish the prior attempt's in-memory active-registry
// (Monitor) entry itself, rather than depending solely on runner.go's own
// Stall() call having already landed. Simulates the GH-72 incident shape —
// the executions row reads "stalled" (the watchdog's own detection ran) but
// the Monitor entry was never transitioned off StatusRunning (e.g. the
// worker process died before reaching monitor.Stall()) — and asserts the
// stalled->retry path finalizes it anyway, so the retried task is counted
// once under its fresh generation instead of leaving a zombie Running entry
// that would otherwise block drain until the periodic ReconcileDeadOwners
// backstop (subtask 1) eventually catches up.
func TestDispatcher_BeginWithGenerationRetry_StallRetryReleasesPriorMonitorEntry(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-72", ProjectPath: "/pilot-console"}
	runner := NewRunner()
	monitor := NewMonitor()
	runner.SetMonitor(monitor)
	dispatcher := NewDispatcher(store, runner, nil)
	freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath}

	if _, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning); err != nil {
		t.Fatalf("setup Begin: %v", err)
	}

	// The executions row reflects the genuine stall the watchdog detected...
	markLatestClaimedExecution(t, store, task.ID, task.ProjectPath, "stalled")

	// ...but the Monitor entry never got moved off Running — the exact GH-72
	// zombie shape (worker process gone before its own monitor.Stall() call).
	monitor.Register(task.ID, "Zombie task", "")
	monitor.Start(task.ID)

	execID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry: %v", err)
	}
	if execID == "" {
		t.Fatal("expected the stalled claim to be granted a retry")
	}

	state, ok := monitor.Get(task.ID)
	if !ok {
		t.Fatal("GH-72 missing from monitor after stall-retry")
	}
	if state.Status == StatusRunning || state.Status == StatusQueued {
		t.Errorf("expected prior attempt's monitor entry released (not Running/Queued), got %s", state.Status)
	}

	ids := monitor.GetRunningTaskIDs()
	for _, id := range ids {
		if id == task.ID {
			t.Fatalf("expected GH-72's prior entry excluded from drain-blocking set, got %v", ids)
		}
	}
}

// TestDispatcher_BeginWithGenerationRetry_StallCapEscalatesWithDistinctReason
// is the GH-4502 stall-cap acceptance test: unlike the operator-cancel carve
// out, stall-kills must NOT bypass accounting entirely — until the
// silent-turn stall root cause ships, a complex-lane task could stall
// deterministically forever, and an unlimited bypass would retry it forever,
// burning tokens. Once dispatcherStallRepickCap consecutive stall-kills have
// accumulated, the next stall-killed repick must escalate/hold the task with
// a distinct, truthful reason string identifying the stall class — not the
// generic hard-cap message a genuine failure would produce.
func TestDispatcher_BeginWithGenerationRetry_StallCapEscalatesWithDistinctReason(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-4502-STALLCAP", ProjectPath: "/project-stallcap", Title: "Stall-capped task"}
	runner := NewRunner()
	processor := &fakeAlertProcessor{}
	runner.SetAlertProcessor(processor)
	dispatcher := NewDispatcher(store, runner, nil)
	key := repickBackoffKey(task.ProjectPath, task.ID)

	// Already at the stall cap.
	if err := dispatcher.SetStallDropCount(key, dispatcherStallRepickCap); err != nil {
		t.Fatalf("SetStallDropCount: %v", err)
	}

	execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
	if err != nil {
		t.Fatalf("setup Begin: %v", err)
	}
	if err := store.UpdateExecutionStatus(execID, "stalled"); err != nil {
		t.Fatalf("setup: failed to mark generation 0 as stalled: %v", err)
	}

	freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath, Title: task.Title}
	retryExecID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry: %v", err)
	}
	if retryExecID != "" {
		t.Fatal("expected the re-pick to be dropped once the stall cap is reached, got a fresh execID")
	}

	stalledExec, err := store.GetExecution(execID)
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	if stalledExec.Status != "stalled" {
		t.Errorf("expected the claimed execution to be marked stalled, got status=%q", stalledExec.Status)
	}
	if !strings.Contains(stalledExec.Error, "stall") {
		t.Errorf("expected a stall-class reason string, got %q", stalledExec.Error)
	}
	if strings.Contains(stalledExec.Error, "consecutive failed re-picks") {
		t.Errorf("expected the stall-class reason to be distinct from the generic hard-cap message, got %q", stalledExec.Error)
	}

	if len(processor.events) != 1 {
		t.Fatalf("expected exactly 1 alert event, got %d: %+v", len(processor.events), processor.events)
	}
	if processor.events[0].Metadata["reason"] != "stall_repick_cap_stalled" {
		t.Errorf("expected alert metadata reason=stall_repick_cap_stalled, got %q", processor.events[0].Metadata["reason"])
	}
}

// TestDispatcher_BeginWithGenerationRetry_OperatorCancelAndStallCarveOutsAreIndependent
// is the GH-4502 regression guard: adding the stall carve-out must not
// disturb the existing operator-cancel carve-out (priorClaimWasOperatorCancelled,
// consulted at the top of beginWithGenerationRetry) — an operator-cancelled
// claim must still bypass the hard cap entirely and clear backoff state,
// exactly as TestDispatcher_BeginWithGenerationRetry_OperatorCancelBypassesHardCap
// already pins, even with a nonzero stall_drops count sitting on the same
// repick_backoff row.
func TestDispatcher_BeginWithGenerationRetry_OperatorCancelAndStallCarveOutsAreIndependent(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-4502-CANCEL-INDEP", ProjectPath: "/project-cancel-indep", Title: "Operator-cancelled task"}
	runner := NewRunner()
	processor := &fakeAlertProcessor{}
	runner.SetAlertProcessor(processor)
	dispatcher := NewDispatcher(store, runner, nil)
	key := repickBackoffKey(task.ProjectPath, task.ID)

	// Already at the hard cap AND carrying a stall-drop count on the same
	// row — proving the operator-cancel carve-out still bypasses everything.
	if err := dispatcher.SetRepickBackoffState(key, dispatcherRepickHardCap, time.Now().Add(-time.Minute)); err != nil {
		t.Fatalf("SetRepickBackoffState: %v", err)
	}
	if err := dispatcher.SetStallDropCount(key, dispatcherStallRepickCap-1); err != nil {
		t.Fatalf("SetStallDropCount: %v", err)
	}

	execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
	if err != nil {
		t.Fatalf("setup Begin: %v", err)
	}
	if err := store.UpdateExecutionStatus(execID, "cancelled"); err != nil {
		t.Fatalf("setup: failed to mark generation 0 as cancelled: %v", err)
	}

	freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath, Title: task.Title}
	retryExecID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry: %v", err)
	}
	if retryExecID == "" {
		t.Fatal("expected the operator-cancelled repick to succeed despite the hard cap and stall-drop count")
	}

	if len(processor.events) != 0 {
		t.Fatalf("expected no alert for an operator-cancelled repick, got %d: %+v", len(processor.events), processor.events)
	}

	if _, _, found, err := dispatcher.RepickBackoffState(key); err != nil {
		t.Fatalf("RepickBackoffState: %v", err)
	} else if found {
		t.Error("expected the operator-cancelled repick to clear all backoff state (including stall_drops), instead of granting a stall carve-out")
	}
}

// TestDispatcher_BeginWithGenerationRetry_MixedStallAndFailedDropsHardCapAtFive
// is the GH-4502 mixed-sequence acceptance test: stalled drops interleaved
// with failed drops must advance independent counters, and the shared
// consecutiveDrops counter must still trip dispatcherRepickHardCap at
// exactly 5 GENUINE failures, regardless of how many stall-kills were
// interleaved between them.
func TestDispatcher_BeginWithGenerationRetry_MixedStallAndFailedDropsHardCapAtFive(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-4502-MIXED", ProjectPath: "/project-mixed", Title: "Mixed drop-class task"}
	runner := NewRunner()
	processor := &fakeAlertProcessor{}
	runner.SetAlertProcessor(processor)
	dispatcher := NewDispatcher(store, runner, nil)
	key := repickBackoffKey(task.ProjectPath, task.ID)
	freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath, Title: task.Title}

	if _, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning); err != nil {
		t.Fatalf("setup Begin: %v", err)
	}

	// stalled, failed, stalled, failed, stalled, failed, stalled, failed —
	// 4 genuine failures and 4 stall-kills interleaved, each independently
	// granted. The hard-cap check consults the counter as it stood BEFORE
	// this call's grant, so this loop leaves consecutive_drops at 4 (not yet
	// tripped) and stall_drops at 4; a 5th genuine failure after the loop is
	// what actually trips the cap.
	sequence := []string{"stalled", "failed", "stalled", "failed", "stalled", "failed", "stalled", "failed"}
	wantConsecutive, wantStallDrops := 0, 0
	for i, status := range sequence {
		markLatestClaimedExecution(t, store, task.ID, task.ProjectPath, status)
		execID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
		if err != nil {
			t.Fatalf("beginWithGenerationRetry (drop %d, %s): %v", i+1, status, err)
		}
		if execID == "" {
			t.Fatalf("drop %d (%s): expected the retry to be granted before the hard cap trips, got dropped", i+1, status)
		}

		if status == "stalled" {
			wantStallDrops++
		} else {
			wantConsecutive++
		}

		// This test is about drop-CLASS accounting, not the exponential
		// backoff-window timing a genuine failure also arms — re-arm the
		// window into the past after every granted retry so the next
		// iteration's decision is governed only by the cap, not by whether
		// wall-clock time has crossed the (up to ~16-minute) cooldown yet.
		if consecutive, _, found, err := dispatcher.RepickBackoffState(key); err != nil {
			t.Fatalf("RepickBackoffState (drop %d): %v", i+1, err)
		} else if found {
			if err := dispatcher.SetRepickBackoffState(key, consecutive, time.Now().Add(-time.Minute)); err != nil {
				t.Fatalf("SetRepickBackoffState (drop %d): %v", i+1, err)
			}
		}
	}

	if wantConsecutive != dispatcherRepickHardCap-1 {
		t.Fatalf("test setup error: expected the sequence to accumulate exactly %d genuine failures, got %d", dispatcherRepickHardCap-1, wantConsecutive)
	}

	consecutive, _, found, err := dispatcher.RepickBackoffState(key)
	if err != nil {
		t.Fatalf("RepickBackoffState: %v", err)
	}
	if !found || consecutive != dispatcherRepickHardCap-1 {
		t.Errorf("expected consecutive_drops=%d just short of the hard cap, got found=%v consecutive=%d", dispatcherRepickHardCap-1, found, consecutive)
	}

	stallDrops, _, err := dispatcher.StallDropCount(key)
	if err != nil {
		t.Fatalf("StallDropCount: %v", err)
	}
	if stallDrops != wantStallDrops {
		t.Errorf("expected stall_drops=%d (unaffected by interleaved genuine failures), got %d", wantStallDrops, stallDrops)
	}

	// The hard-cap check consults the counter as it stood BEFORE the current
	// call, so it takes one more granted genuine failure (bringing the
	// stored count up to dispatcherRepickHardCap) before the NEXT one is the
	// first to see consecutive_drops >= cap and actually trip it.
	markLatestClaimedExecution(t, store, task.ID, task.ProjectPath, "failed")
	fifthExecID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry (5th failure): %v", err)
	}
	if fifthExecID == "" {
		t.Fatal("expected the 5th genuine failure to still be granted (consecutive_drops was 4 going in)")
	}
	if consecutive, _, found, err := dispatcher.RepickBackoffState(key); err != nil {
		t.Fatalf("RepickBackoffState after 5th failure: %v", err)
	} else if !found || consecutive != dispatcherRepickHardCap {
		t.Fatalf("expected consecutive_drops=%d after the 5th failure, got found=%v consecutive=%d", dispatcherRepickHardCap, found, consecutive)
	} else if err := dispatcher.SetRepickBackoffState(key, consecutive, time.Now().Add(-time.Minute)); err != nil {
		t.Fatalf("SetRepickBackoffState after 5th failure: %v", err)
	}

	// The 6th genuine failure must trip the hard cap: dropped, task marked
	// stalled, exactly one hard-cap alert fired.
	markLatestClaimedExecution(t, store, task.ID, task.ProjectPath, "failed")
	finalExecID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry (6th failure): %v", err)
	}
	if finalExecID != "" {
		t.Fatalf("expected the 6th genuine failure to trip the hard cap and be dropped, got execID %q", finalExecID)
	}

	consecutive, _, found, err = dispatcher.RepickBackoffState(key)
	if err != nil {
		t.Fatalf("RepickBackoffState after final failure: %v", err)
	}
	if !found || consecutive != dispatcherRepickHardCap {
		t.Errorf("expected consecutive_drops=%d at the hard cap, got found=%v consecutive=%d", dispatcherRepickHardCap, found, consecutive)
	}

	if stallDrops, _, err := dispatcher.StallDropCount(key); err != nil {
		t.Fatalf("StallDropCount after final failure: %v", err)
	} else if stallDrops != wantStallDrops {
		t.Errorf("expected stall_drops to remain %d (untouched by the hard-cap trip), got %d", wantStallDrops, stallDrops)
	}

	if len(processor.events) != 1 {
		t.Fatalf("expected exactly 1 hard-cap alert event, got %d: %+v", len(processor.events), processor.events)
	}
	if processor.events[0].Metadata["reason"] != "repick_hard_cap_stalled" {
		t.Errorf("expected alert metadata reason=repick_hard_cap_stalled, got %q", processor.events[0].Metadata["reason"])
	}
}

// TestDispatcher_IsActive_TreatsDecomposedAsActive is the GH-4540/TASK-421
// regression test for the actual GH-4537 mechanism: IsTaskQueued's SQL
// allowlist was missing 'decomposed', so a decomposed epic-parent's claim was
// invisible to IsActive() even though nextRetryGeneration (via
// isTerminalExecutionStatus) correctly treats "decomposed" as a live,
// non-terminal owner. That blind spot let a stream of redundant dispatch
// attempts slip past handler_common.go's IsActive precheck straight into the
// claim-lost drop path. Seeding a decomposed-status execution and asserting
// IsActive reports true pins the fix directly at the source.
func TestDispatcher_IsActive_TreatsDecomposedAsActive(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-4537-DECOMPOSED", ProjectPath: "/project-decomposed"}
	dispatcher := NewDispatcher(store, NewRunner(), nil)

	if _, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning); err != nil {
		t.Fatalf("setup Begin: %v", err)
	}
	markLatestClaimedExecution(t, store, task.ID, task.ProjectPath, "decomposed")

	if !dispatcher.IsActive(task.ID, task.ProjectPath) {
		t.Error("expected IsActive to report true for a decomposed (non-terminal) claim, got false")
	}
}

// TestDispatcher_BeginWithGenerationRetry_InfraDropsDoNotCountTowardHardCap
// is the GH-4540/TASK-421 infra-carve-out acceptance test, mirroring
// TestDispatcher_BeginWithGenerationRetry_StallDropsDoNotCountTowardHardCap:
// incident GH-4526 wedged a healthy task at dispatcherRepickHardCap on
// environment/infra failures alone (hosted git_clean preflight deadlocks, CI
// outages) — each infra-classified drop grew the same consecutiveDrops
// counter a genuine code failure does. Four consecutive infra drops followed
// by one genuine failed drop must leave the shared consecutive_drops counter
// at 1 (only the failure counts), while infra_drops independently reflects
// the 4 infra-classified drops.
func TestDispatcher_BeginWithGenerationRetry_InfraDropsDoNotCountTowardHardCap(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-4540-INFRA4", ProjectPath: "/project-infra4"}
	dispatcher := NewDispatcher(store, NewRunner(), nil)
	key := repickBackoffKey(task.ProjectPath, task.ID)
	freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath}

	if _, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning); err != nil {
		t.Fatalf("setup Begin: %v", err)
	}

	// Four consecutive infra-classified drops: each repick must be granted
	// (not wedged) and must NOT grow consecutive_drops.
	for i := 0; i < 4; i++ {
		markLatestClaimedExecution(t, store, task.ID, task.ProjectPath, "infra")
		execID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
		if err != nil {
			t.Fatalf("beginWithGenerationRetry (infra %d): %v", i+1, err)
		}
		if execID == "" {
			t.Fatalf("expected infra drop %d to be granted a retry, got dropped", i+1)
		}
	}

	infraDrops, found, err := dispatcher.InfraDropCount(key)
	if err != nil {
		t.Fatalf("InfraDropCount: %v", err)
	}
	if !found || infraDrops != 4 {
		t.Errorf("expected infra_drops=4 after 4 infra-classified drops, got found=%v count=%d", found, infraDrops)
	}
	if consecutive, _, found, err := dispatcher.RepickBackoffState(key); err != nil {
		t.Fatalf("RepickBackoffState: %v", err)
	} else if found && consecutive != 0 {
		t.Errorf("expected consecutive_drops=0 after only infra drops, got found=%v consecutive=%d", found, consecutive)
	}

	// A fifth, genuine failure must grow consecutive_drops — and must still
	// be granted, since only 1 genuine failure has happened so far, nowhere
	// near dispatcherRepickHardCap.
	markLatestClaimedExecution(t, store, task.ID, task.ProjectPath, "failed")
	execID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry (failed): %v", err)
	}
	if execID == "" {
		t.Fatal("expected the task to NOT be wedged after 4 infra drops + 1 failure — hard cap must not have tripped")
	}

	consecutive, _, found, err := dispatcher.RepickBackoffState(key)
	if err != nil {
		t.Fatalf("RepickBackoffState after failure: %v", err)
	}
	if !found || consecutive != 1 {
		t.Errorf("expected consecutive_drops=1 reflecting only the genuine failure, got found=%v consecutive=%d", found, consecutive)
	}

	if infraDrops, _, err := dispatcher.InfraDropCount(key); err != nil {
		t.Fatalf("InfraDropCount after failure: %v", err)
	} else if infraDrops != 4 {
		t.Errorf("expected infra_drops to remain 4 (untouched by the genuine failure), got %d", infraDrops)
	}
}

// TestDispatcher_BeginWithGenerationRetry_InfraCapEscalatesWithDistinctReason
// is the GH-4540/TASK-421 infra-cap acceptance test, mirroring
// TestDispatcher_BeginWithGenerationRetry_StallCapEscalatesWithDistinctReason:
// once dispatcherInfraRepickCap consecutive infra-classified drops have
// accumulated, the next infra-classified repick must escalate/hold the task
// with a distinct, truthful reason string identifying the infra class — not
// the generic hard-cap message a genuine code failure would produce.
func TestDispatcher_BeginWithGenerationRetry_InfraCapEscalatesWithDistinctReason(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-4540-INFRACAP", ProjectPath: "/project-infracap", Title: "Infra-capped task"}
	runner := NewRunner()
	processor := &fakeAlertProcessor{}
	runner.SetAlertProcessor(processor)
	dispatcher := NewDispatcher(store, runner, nil)
	key := repickBackoffKey(task.ProjectPath, task.ID)

	// Already at the infra cap.
	if err := dispatcher.SetInfraDropCount(key, dispatcherInfraRepickCap); err != nil {
		t.Fatalf("SetInfraDropCount: %v", err)
	}

	execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
	if err != nil {
		t.Fatalf("setup Begin: %v", err)
	}
	if err := store.UpdateExecutionStatus(execID, "infra"); err != nil {
		t.Fatalf("setup: failed to mark generation 0 as infra: %v", err)
	}

	freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath, Title: task.Title}
	retryExecID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry: %v", err)
	}
	if retryExecID != "" {
		t.Fatal("expected the re-pick to be dropped once the infra cap is reached, got a fresh execID")
	}

	infraExec, err := store.GetExecution(execID)
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	if infraExec.Status != "stalled" {
		t.Errorf("expected the claimed execution to be marked stalled, got status=%q", infraExec.Status)
	}
	if !strings.Contains(infraExec.Error, "infra") {
		t.Errorf("expected an infra-class reason string, got %q", infraExec.Error)
	}
	if strings.Contains(infraExec.Error, "consecutive failed re-picks") {
		t.Errorf("expected the infra-class reason to be distinct from the generic hard-cap message, got %q", infraExec.Error)
	}

	if len(processor.events) != 1 {
		t.Fatalf("expected exactly 1 alert event, got %d: %+v", len(processor.events), processor.events)
	}
	if processor.events[0].Metadata["reason"] != "infra_repick_cap_stalled" {
		t.Errorf("expected alert metadata reason=infra_repick_cap_stalled, got %q", processor.events[0].Metadata["reason"])
	}
}

// TestDispatcher_BeginWithGenerationRetry_DeterministicAndTransientFailures
// is the GH-4586 table-driven acceptance test covering the two prior-claim
// error-class outcomes beginWithGenerationRetry must distinguish: a
// deterministic failure (a "blocked:" hard-guard veto, or any
// IsPermanentFailure-flagged pattern) must be routed straight to the
// operator-attention path (escalateStalledTask) WITHOUT granting a fresh
// generation, while an ordinary transient failure must still be re-picked
// exactly as before this change.
func TestDispatcher_BeginWithGenerationRetry_DeterministicAndTransientFailures(t *testing.T) {
	tests := []struct {
		name           string
		priorError     string
		wantRePicked   bool
		wantAlertCount int
		wantReasonHas  string
	}{
		{
			name:           "deterministic blocked: veto is not re-picked",
			priorError:     "blocked: execution deleted memory doc(s) outside its lane: [foo.md]",
			wantRePicked:   false,
			wantAlertCount: 1,
			wantReasonHas:  "deterministic failure",
		},
		{
			name:           "deterministic IsPermanentFailure pattern is not re-picked",
			priorError:     "PR creation refused: title is not a conventional commit: 'foo'",
			wantRePicked:   false,
			wantAlertCount: 1,
			wantReasonHas:  "deterministic failure",
		},
		// GH-5445: an auto-preserved worktree (either producer) must escalate
		// straight to the operator-attention path — a repick can neither see
		// nor land over the already-pushed preserved commit.
		{
			name:           "auto-preserved (no-op classification) is not re-picked",
			priorError:     "worktree had uncommitted work at no-op classification — auto-preserved as 0e704c0 on branch pilot/GH-308; needs manual review, not a genuine no-op",
			wantRePicked:   false,
			wantAlertCount: 1,
			wantReasonHas:  "deterministic failure",
		},
		{
			name:           "auto-preserved (dirty worktree) is not re-picked",
			priorError:     "worktree had uncommitted work post-retry — auto-preserved as abcdef1 on branch pilot/GH-1234; needs manual review, not a genuine no-op",
			wantRePicked:   false,
			wantAlertCount: 1,
			wantReasonHas:  "deterministic failure",
		},
		// GH-5762: a push rejected non-fast-forward against a remote head the
		// run did not push is deterministic — a re-pick from origin/main hits
		// the identical rejection. It must escalate on the first retry.
		{
			name:           "non-fast-forward against task branch is not re-picked",
			priorError:     "push failed after 3 attempt(s): push rejected, " + nonFastForwardTaskBranchMarker + " pilot/GH-5756: remote head 3d1fb36 is not a SHA this run pushed (local HEAD 67b1ffd); re-running from origin/main cannot fast-forward it — recovery: branch=pilot/GH-5756 sha=67b1ffd recovery_ref=refs/pilot-recovery/GH-5756",
			wantRePicked:   false,
			wantAlertCount: 1,
			wantReasonHas:  "3d1fb36",
		},
		{
			name:           "transient failure IS re-picked",
			priorError:     "connection reset by peer while cloning repo",
			wantRePicked:   true,
			wantAlertCount: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()

			task := &Task{ID: "GH-4586-CASE", ProjectPath: "/project-4586", Title: "GH-4586 case task"}
			runner := NewRunner()
			processor := &fakeAlertProcessor{}
			runner.SetAlertProcessor(processor)
			dispatcher := NewDispatcher(store, runner, nil)

			execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
			if err != nil {
				t.Fatalf("setup Begin: %v", err)
			}
			if err := store.UpdateExecutionStatus(execID, "failed", tt.priorError); err != nil {
				t.Fatalf("setup: failed to mark generation 0 as failed: %v", err)
			}

			freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath, Title: task.Title}
			retryExecID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
			if err != nil {
				t.Fatalf("beginWithGenerationRetry: %v", err)
			}

			if tt.wantRePicked && retryExecID == "" {
				t.Fatal("expected the transient failure to be re-picked with a fresh execID, got none")
			}
			if !tt.wantRePicked && retryExecID != "" {
				t.Fatalf("expected the deterministic failure NOT to be re-picked, got fresh execID %q", retryExecID)
			}

			if len(processor.events) != tt.wantAlertCount {
				t.Fatalf("expected %d alert event(s), got %d: %+v", tt.wantAlertCount, len(processor.events), processor.events)
			}

			if !tt.wantRePicked {
				stalledExec, err := store.GetExecution(execID)
				if err != nil {
					t.Fatalf("GetExecution: %v", err)
				}
				if stalledExec.Status != "stalled" {
					t.Errorf("expected the claimed execution to be marked stalled, got status=%q", stalledExec.Status)
				}
				if !strings.Contains(stalledExec.Error, tt.wantReasonHas) {
					t.Errorf("expected reason to contain %q, got %q", tt.wantReasonHas, stalledExec.Error)
				}
				if processor.events[0].Metadata["reason"] != "deterministic_failure_stalled" {
					t.Errorf("expected alert metadata reason=deterministic_failure_stalled, got %q", processor.events[0].Metadata["reason"])
				}
				if genCheck, _, found, err := store.LatestClaimGeneration(task.ID, task.ProjectPath); err != nil {
					t.Fatalf("LatestClaimGeneration: %v", err)
				} else if !found || genCheck != 0 {
					t.Errorf("expected no generation-1 claim for a deterministic failure, found=%v generation=%d", found, genCheck)
				}
			} else {
				if genCheck, _, found, err := store.LatestClaimGeneration(task.ID, task.ProjectPath); err != nil {
					t.Fatalf("LatestClaimGeneration: %v", err)
				} else if !found || genCheck != 1 {
					t.Errorf("expected a generation-1 claim after the transient-failure repick, found=%v generation=%d", found, genCheck)
				}
			}
		})
	}
}

// TestDispatcher_BeginWithGenerationRetry_IdenticalFailureStreakStopsRetrying
// is the GH-4586 acceptance test for the second trigger: independent of
// error class, once the last consecutiveIdenticalFailureThreshold (2)
// generations for the same (task_id, project_path) failed with the exact
// same error string, beginWithGenerationRetry must stop granting fresh
// generations and route to the operator-attention path instead — even
// though neither individual failure matches a known deterministic pattern.
func TestDispatcher_BeginWithGenerationRetry_IdenticalFailureStreakStopsRetrying(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-4586-STREAK", ProjectPath: "/project-4586-streak", Title: "Identical-failure-streak task"}
	runner := NewRunner()
	processor := &fakeAlertProcessor{}
	runner.SetAlertProcessor(processor)
	dispatcher := NewDispatcher(store, runner, nil)

	const repeatedErr = "flaky compile error: undefined symbol xyz"

	// Generation 0: a transient-looking failure that does NOT match any
	// deterministic pattern on its own.
	lifecycle := NewExecutionLifecycle(store)
	gen0ExecID, err := lifecycle.Begin(task, ExecStatusRunning)
	if err != nil {
		t.Fatalf("setup Begin gen0: %v", err)
	}
	if err := store.UpdateExecutionStatus(gen0ExecID, "failed", repeatedErr); err != nil {
		t.Fatalf("setup: failed to mark generation 0 as failed: %v", err)
	}

	// Generation 1: claimed directly (simulating a prior successful repick),
	// failing with the EXACT SAME error string.
	gen1ExecID, err := lifecycle.Begin(task, ExecStatusRunning, 1)
	if err != nil {
		t.Fatalf("setup Begin gen1: %v", err)
	}
	if err := store.UpdateExecutionStatus(gen1ExecID, "failed", repeatedErr); err != nil {
		t.Fatalf("setup: failed to mark generation 1 as failed: %v", err)
	}

	// A third dispatch attempt loses the claim (generation 1 already
	// occupied) and falls into beginWithGenerationRetry, exactly as any
	// re-pick attempt does.
	freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath, Title: task.Title}
	retryExecID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry: %v", err)
	}
	if retryExecID != "" {
		t.Fatalf("expected the identical-failure streak to stop retrying, got fresh execID %q", retryExecID)
	}

	if genCheck, _, found, err := store.LatestClaimGeneration(task.ID, task.ProjectPath); err != nil {
		t.Fatalf("LatestClaimGeneration: %v", err)
	} else if !found || genCheck != 1 {
		t.Errorf("expected no generation-2 claim once the streak fired, found=%v generation=%d", found, genCheck)
	}

	stalledExec, err := store.GetExecution(gen1ExecID)
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	if stalledExec.Status != "stalled" {
		t.Errorf("expected the claimed generation-1 execution to be marked stalled, got status=%q", stalledExec.Status)
	}
	if !strings.Contains(stalledExec.Error, "consecutive identical failures") {
		t.Errorf("expected an identical-failure-streak reason string, got %q", stalledExec.Error)
	}
	if !strings.Contains(stalledExec.Error, repeatedErr) {
		t.Errorf("expected the reason to surface the repeated error text, got %q", stalledExec.Error)
	}

	if len(processor.events) != 1 {
		t.Fatalf("expected exactly 1 alert event, got %d: %+v", len(processor.events), processor.events)
	}
	if processor.events[0].Metadata["reason"] != "identical_failure_streak_stalled" {
		t.Errorf("expected alert metadata reason=identical_failure_streak_stalled, got %q", processor.events[0].Metadata["reason"])
	}

	// A subsequent poll tick re-entering beginWithGenerationRetry for the
	// same now-"stalled" claim must stay pinned to the operator-attention
	// path (priorClaimWasEscalatedForOperatorAttention) instead of falling
	// through to the ordinary stall carve-out and minting a free retry.
	retryExecID2, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry (second tick): %v", err)
	}
	if retryExecID2 != "" {
		t.Fatalf("expected the second poll tick to stay pinned to the operator-attention path, got fresh execID %q", retryExecID2)
	}
	if len(processor.events) != 1 {
		t.Fatalf("expected the second poll tick to be idempotent (no new alert), got %d: %+v", len(processor.events), processor.events)
	}
}

// TestDispatcher_BeginWithGenerationRetry_RefusalDoesNotEscalateToStalled is
// the GH-5232 acceptance test: a model refusal — the SAME refusal error
// string twice in a row, exactly the shape that trips
// priorClaimsHadIdenticalFailureStreak for an ordinary code failure at
// consecutiveIdenticalFailureThreshold — must never be marked "stalled" and
// must never receive the pilot-blocked label. Retrying cannot fix a
// deliberate model decision, so it terminates cleanly (status "declined")
// on the very first occurrence instead of waiting for a second identical
// failure, and stays idempotent (no re-escalation, no duplicate alert) on
// every later poll tick.
func TestDispatcher_BeginWithGenerationRetry_RefusalDoesNotEscalateToStalled(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-5232-REFUSAL", ProjectPath: "/project-5232-refusal", Title: "Refused task"}
	runner := NewRunner()
	processor := &fakeAlertProcessor{}
	runner.SetAlertProcessor(processor)
	dispatcher := NewDispatcher(store, runner, nil)
	lifecycle := NewExecutionLifecycle(store)

	const refusalErr = "refusal: model declined to continue (category: cyber): appears to violate our Usage Policy"

	// Generation 0 and 1: the SAME refusal, twice in a row.
	gen0ExecID, err := lifecycle.Begin(task, ExecStatusRunning)
	if err != nil {
		t.Fatalf("setup Begin gen0: %v", err)
	}
	if err := store.UpdateExecutionStatus(gen0ExecID, "failed", refusalErr); err != nil {
		t.Fatalf("setup: failed to mark generation 0 as failed: %v", err)
	}

	gen1ExecID, err := lifecycle.Begin(task, ExecStatusRunning, 1)
	if err != nil {
		t.Fatalf("setup Begin gen1: %v", err)
	}
	if err := store.UpdateExecutionStatus(gen1ExecID, "failed", refusalErr); err != nil {
		t.Fatalf("setup: failed to mark generation 1 as failed: %v", err)
	}

	freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath, Title: task.Title}
	retryExecID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry: %v", err)
	}
	if retryExecID != "" {
		t.Fatalf("expected a refusal to terminate cleanly without granting a fresh generation, got execID %q", retryExecID)
	}

	// No new generation was claimed.
	if genCheck, _, found, err := store.LatestClaimGeneration(task.ID, task.ProjectPath); err != nil {
		t.Fatalf("LatestClaimGeneration: %v", err)
	} else if !found || genCheck != 1 {
		t.Errorf("expected no generation-2 claim, found=%v generation=%d", found, genCheck)
	}

	declinedExec, err := store.GetExecution(gen1ExecID)
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	if declinedExec.Status == "stalled" {
		t.Fatal("a refusal must never be marked stalled")
	}
	if declinedExec.Status != "declined" {
		t.Errorf("expected the claimed generation-1 execution to be marked declined, got status=%q", declinedExec.Status)
	}
	if declinedExec.Error != refusalErr {
		t.Errorf("expected the original refusal error text (category+explanation) to be preserved unchanged, got %q", declinedExec.Error)
	}

	if len(processor.events) != 1 {
		t.Fatalf("expected exactly 1 alert event, got %d: %+v", len(processor.events), processor.events)
	}
	if processor.events[0].Metadata["reason"] != "model_refusal" {
		t.Errorf("expected alert metadata reason=model_refusal, got %q", processor.events[0].Metadata["reason"])
	}

	// A subsequent poll tick must stay pinned to the "already escalated"
	// refusal path — idempotent, no new alert, still never stalled.
	retryExecID2, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry (second tick): %v", err)
	}
	if retryExecID2 != "" {
		t.Fatalf("expected the second poll tick to stay pinned to the refusal escalation, got execID %q", retryExecID2)
	}
	if len(processor.events) != 1 {
		t.Fatalf("expected the second poll tick to be idempotent (no new alert), got %d: %+v", len(processor.events), processor.events)
	}

	declinedExecAfter, err := store.GetExecution(gen1ExecID)
	if err != nil {
		t.Fatalf("GetExecution (after second tick): %v", err)
	}
	if declinedExecAfter.Status == "stalled" {
		t.Fatal("a refusal must never be marked stalled, even after a later poll tick")
	}
}

// TestDispatcher_BeginWithGenerationRetry_EnvClassFailureExemptFromStreakEscalation
// is the GH-5211 acceptance test: an execution that fails repeatedly with an
// env-class (credential/environment) signature — identical error text, 0
// tokens, no deliverable, near-instant duration — must never be marked
// stalled and must never trip the identical-failure streak escalation,
// regardless of how many consecutive attempts reproduce it. It retries
// ordinarily via nextRetryGeneration instead. Live repro: a missing
// ANTHROPIC_API_KEY failed in ~4s with 0 tokens on every retry and was
// wrongly escalated to stalled + pilot-blocked after just
// consecutiveIdenticalFailureThreshold (2) attempts.
func TestDispatcher_BeginWithGenerationRetry_EnvClassFailureExemptFromStreakEscalation(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-5211-ENV", ProjectPath: "/project-5211-env", Title: "Env-class exempt task"}
	runner := NewRunner()
	processor := &fakeAlertProcessor{}
	runner.SetAlertProcessor(processor)
	dispatcher := NewDispatcher(store, runner, nil)
	lifecycle := NewExecutionLifecycle(store)

	const envErr = "no API key configured for anthropic-api backend"

	// markEnvClassFailed writes a failed execution row that is BOTH a
	// text-signature match AND structurally corroborated (0 tokens, no
	// commit, no PR, well under EnvClassFailureDurationThreshold).
	markEnvClassFailed := func(execID string) {
		if err := store.UpdateExecutionStatus(execID, "failed", envErr); err != nil {
			t.Fatalf("setup: failed to mark %s as failed: %v", execID, err)
		}
		if err := store.UpdateExecutionResult(execID, "", "", 4000); err != nil {
			t.Fatalf("setup: failed to set duration for %s: %v", execID, err)
		}
		if err := store.SaveExecutionMetrics(&memory.ExecutionMetrics{ExecutionID: execID, TokensTotal: 0}); err != nil {
			t.Fatalf("setup: failed to zero tokens for %s: %v", execID, err)
		}
	}

	// Generation 0 and 1: identical env-class failure, twice in a row —
	// exactly the shape that trips priorClaimsHadIdenticalFailureStreak for
	// an ordinary code failure at consecutiveIdenticalFailureThreshold.
	gen0ExecID, err := lifecycle.Begin(task, ExecStatusRunning)
	if err != nil {
		t.Fatalf("setup Begin gen0: %v", err)
	}
	markEnvClassFailed(gen0ExecID)

	gen1ExecID, err := lifecycle.Begin(task, ExecStatusRunning, 1)
	if err != nil {
		t.Fatalf("setup Begin gen1: %v", err)
	}
	markEnvClassFailed(gen1ExecID)

	freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath, Title: task.Title}
	retryExecID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry (after 2 identical env-class failures): %v", err)
	}
	if retryExecID == "" {
		t.Fatal("expected a fresh generation to be granted — env-class failures must be exempt from the identical-failure streak escalation")
	}

	gen1Exec, err := store.GetExecution(gen1ExecID)
	if err != nil {
		t.Fatalf("GetExecution gen1: %v", err)
	}
	if gen1Exec.Status != "failed" {
		t.Errorf("expected generation 1's execution to stay 'failed' (not stalled), got status=%q", gen1Exec.Status)
	}
	if len(processor.events) != 0 {
		t.Fatalf("expected no alert events for an env-class streak, got %d: %+v", len(processor.events), processor.events)
	}

	// Push a THIRD consecutive identical env-class failure — "regardless of
	// attempt count" means the exemption must keep holding, not just for the
	// first repick past the threshold. Clear the ordinary repick backoff
	// window first so this assertion isolates the streak-exemption behavior
	// from the (separately tested) backoff pacing itself.
	markEnvClassFailed(retryExecID)
	if err := dispatcher.ClearRepickBackoffState(repickBackoffKey(task.ProjectPath, task.ID)); err != nil {
		t.Fatalf("setup: failed to clear repick backoff state: %v", err)
	}

	retryExecID2, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry (after 3 identical env-class failures): %v", err)
	}
	if retryExecID2 == "" {
		t.Fatal("expected another fresh generation to be granted on a third consecutive env-class failure")
	}
	if genCheck, _, found, err := store.LatestClaimGeneration(task.ID, task.ProjectPath); err != nil {
		t.Fatalf("LatestClaimGeneration: %v", err)
	} else if !found || genCheck != 3 {
		t.Errorf("expected generation 3 to be claimed, found=%v generation=%d", found, genCheck)
	}
	if len(processor.events) != 0 {
		t.Fatalf("expected still no alert events after a third env-class failure, got %d: %+v", len(processor.events), processor.events)
	}
}

// TestDispatcher_BeginWithGenerationRetry_EnvClassTextMatchAloneStillEscalates
// is the GH-5211 negative-case acceptance test: matching an env-class
// signature in the error text is NOT sufficient on its own. When the
// execution record shows tokens were produced (structural corroboration
// fails), the failure is an ordinary one and the identical-failure streak
// escalation must still fire at the existing threshold — proving the
// structural check, not just the text match, gates the carve-out.
func TestDispatcher_BeginWithGenerationRetry_EnvClassTextMatchAloneStillEscalates(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-5211-TEXT-ONLY", ProjectPath: "/project-5211-text-only", Title: "Env-class text-only task"}
	runner := NewRunner()
	processor := &fakeAlertProcessor{}
	runner.SetAlertProcessor(processor)
	dispatcher := NewDispatcher(store, runner, nil)
	lifecycle := NewExecutionLifecycle(store)

	// Error text matches an env-class signature, but tokens > 0 — a genuine
	// code failure whose output happened to mention the env var name (e.g.
	// while inspecting config), not a credential/env failure.
	const textOnlyErr = "quality gate failed: config test references ANTHROPIC_API_KEY incorrectly"

	markTextOnlyFailed := func(execID string) {
		if err := store.UpdateExecutionStatus(execID, "failed", textOnlyErr); err != nil {
			t.Fatalf("setup: failed to mark %s as failed: %v", execID, err)
		}
		if err := store.SaveExecutionMetrics(&memory.ExecutionMetrics{ExecutionID: execID, TokensTotal: 15000}); err != nil {
			t.Fatalf("setup: failed to set tokens for %s: %v", execID, err)
		}
	}

	gen0ExecID, err := lifecycle.Begin(task, ExecStatusRunning)
	if err != nil {
		t.Fatalf("setup Begin gen0: %v", err)
	}
	markTextOnlyFailed(gen0ExecID)

	gen1ExecID, err := lifecycle.Begin(task, ExecStatusRunning, 1)
	if err != nil {
		t.Fatalf("setup Begin gen1: %v", err)
	}
	markTextOnlyFailed(gen1ExecID)

	freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath, Title: task.Title}
	retryExecID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry: %v", err)
	}
	if retryExecID != "" {
		t.Fatalf("expected the identical-failure streak to still stop retrying (text match alone is not env-class), got fresh execID %q", retryExecID)
	}

	gen1Exec, err := store.GetExecution(gen1ExecID)
	if err != nil {
		t.Fatalf("GetExecution gen1: %v", err)
	}
	if gen1Exec.Status != "stalled" {
		t.Errorf("expected generation 1's execution to be escalated to stalled, got status=%q", gen1Exec.Status)
	}
	if len(processor.events) != 1 {
		t.Fatalf("expected exactly 1 alert event for the ordinary identical-failure streak, got %d: %+v", len(processor.events), processor.events)
	}
}

// TestDispatcher_BeginWithGenerationRetry_EnvClassFailureStreakAlert is the
// GH-5217 acceptance test: once a task accumulates
// envClassFailureStreakThreshold consecutive env-class (credential/
// environment) failures, beginWithGenerationRetry must emit exactly one
// AlertEventTypeEnvClassFailureStreak alert naming the task, the
// consecutive count, and the matched credential signature — purely
// additive: retry admission is unaffected (mirrors the GH-5211 exemption
// test above, which asserts the SAME streak never trips
// escalateIdenticalFailureStreak).
func TestDispatcher_BeginWithGenerationRetry_EnvClassFailureStreakAlert(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-5217-STREAK", ProjectPath: "/project-5217-streak", Title: "Env-class streak task"}
	runner := NewRunner()
	processor := &fakeAlertProcessor{}
	runner.SetAlertProcessor(processor)
	dispatcher := NewDispatcher(store, runner, nil)
	lifecycle := NewExecutionLifecycle(store)

	const envErr = "no API key configured for anthropic-api backend"

	markEnvClassFailed := func(execID string) {
		if err := store.UpdateExecutionStatus(execID, "failed", envErr); err != nil {
			t.Fatalf("setup: failed to mark %s as failed: %v", execID, err)
		}
		if err := store.UpdateExecutionResult(execID, "", "", 4000); err != nil {
			t.Fatalf("setup: failed to set duration for %s: %v", execID, err)
		}
		if err := store.SaveExecutionMetrics(&memory.ExecutionMetrics{ExecutionID: execID, TokensTotal: 0}); err != nil {
			t.Fatalf("setup: failed to zero tokens for %s: %v", execID, err)
		}
	}

	// envClassFailureStreakThreshold consecutive env-class failures
	// (generations 0..threshold-1).
	for gen := 0; gen < envClassFailureStreakThreshold; gen++ {
		var execID string
		var err error
		if gen == 0 {
			execID, err = lifecycle.Begin(task, ExecStatusRunning)
		} else {
			execID, err = lifecycle.Begin(task, ExecStatusRunning, gen)
		}
		if err != nil {
			t.Fatalf("setup Begin gen%d: %v", gen, err)
		}
		markEnvClassFailed(execID)
	}

	freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath, Title: task.Title}
	retryExecID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry: %v", err)
	}
	if retryExecID == "" {
		t.Fatal("expected a fresh generation to still be granted — the alert is purely additive to retry admission")
	}

	var streakEvents []AlertEvent
	for _, ev := range processor.events {
		if ev.Type == AlertEventTypeEnvClassFailureStreak {
			streakEvents = append(streakEvents, ev)
		}
	}
	if len(streakEvents) != 1 {
		t.Fatalf("expected exactly 1 env-class-failure-streak alert at the threshold, got %d: %+v", len(streakEvents), processor.events)
	}

	ev := streakEvents[0]
	if ev.TaskID != task.ID {
		t.Errorf("expected alert TaskID %q, got %q", task.ID, ev.TaskID)
	}
	if got := ev.Metadata["consecutive_failures"]; got != fmt.Sprintf("%d", envClassFailureStreakThreshold) {
		t.Errorf("expected consecutive_failures metadata %d, got %q", envClassFailureStreakThreshold, got)
	}
	if got := ev.Metadata["credential_signature"]; got == "" {
		t.Errorf("expected a non-empty matched credential signature, got %q", got)
	}
}

// TestDispatcher_BeginWithGenerationRetry_EnvClassFailureStreakBelowThresholdNoAlert
// covers GH-5217 acceptance bullet 2 (the "N-1" half): one short of
// envClassFailureStreakThreshold consecutive env-class failures must not
// fire the streak alert yet, even though the carve-out branch runs and
// retry is still granted.
func TestDispatcher_BeginWithGenerationRetry_EnvClassFailureStreakBelowThresholdNoAlert(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-5217-BELOW", ProjectPath: "/project-5217-below", Title: "Env-class below-threshold task"}
	runner := NewRunner()
	processor := &fakeAlertProcessor{}
	runner.SetAlertProcessor(processor)
	dispatcher := NewDispatcher(store, runner, nil)
	lifecycle := NewExecutionLifecycle(store)

	const envErr = "no API key configured for anthropic-api backend"

	markEnvClassFailed := func(execID string) {
		if err := store.UpdateExecutionStatus(execID, "failed", envErr); err != nil {
			t.Fatalf("setup: failed to mark %s as failed: %v", execID, err)
		}
		if err := store.UpdateExecutionResult(execID, "", "", 4000); err != nil {
			t.Fatalf("setup: failed to set duration for %s: %v", execID, err)
		}
		if err := store.SaveExecutionMetrics(&memory.ExecutionMetrics{ExecutionID: execID, TokensTotal: 0}); err != nil {
			t.Fatalf("setup: failed to zero tokens for %s: %v", execID, err)
		}
	}

	for gen := 0; gen < envClassFailureStreakThreshold-1; gen++ {
		var execID string
		var err error
		if gen == 0 {
			execID, err = lifecycle.Begin(task, ExecStatusRunning)
		} else {
			execID, err = lifecycle.Begin(task, ExecStatusRunning, gen)
		}
		if err != nil {
			t.Fatalf("setup Begin gen%d: %v", gen, err)
		}
		markEnvClassFailed(execID)
	}

	freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath, Title: task.Title}
	retryExecID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry: %v", err)
	}
	if retryExecID == "" {
		t.Fatal("expected a fresh generation to be granted below the streak threshold")
	}

	if len(processor.events) != 0 {
		t.Fatalf("expected no alert events below the streak threshold, got %d: %+v", len(processor.events), processor.events)
	}
}

// TestDispatcher_BeginWithGenerationRetry_EnvClassFailureStreakResetsOnNonEnvClassOutcome
// covers GH-5217 acceptance bullet 2 (the "then a non-env-class outcome"
// half): envClassFailureStreakThreshold-1 consecutive env-class failures
// followed by a genuine code failure (tokens produced, so IsEnvClassFailure's
// structural check fails) as the LATEST generation must not fire the
// env-class-failure-streak alert — priorClaimWasEnvClassFailure gates on the
// latest claim only, so a non-env-class outcome breaks the run before
// consecutiveEnvClassFailures is ever consulted, exactly as spec item 3
// describes ("a successful (or non-env-class) generation resets the count
// naturally since the scan is over most-recent consecutive rows").
func TestDispatcher_BeginWithGenerationRetry_EnvClassFailureStreakResetsOnNonEnvClassOutcome(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-5217-RESET", ProjectPath: "/project-5217-reset", Title: "Env-class streak reset task"}
	runner := NewRunner()
	processor := &fakeAlertProcessor{}
	runner.SetAlertProcessor(processor)
	dispatcher := NewDispatcher(store, runner, nil)
	lifecycle := NewExecutionLifecycle(store)

	const envErr = "no API key configured for anthropic-api backend"
	markEnvClassFailed := func(execID string) {
		if err := store.UpdateExecutionStatus(execID, "failed", envErr); err != nil {
			t.Fatalf("setup: failed to mark %s as failed: %v", execID, err)
		}
		if err := store.UpdateExecutionResult(execID, "", "", 4000); err != nil {
			t.Fatalf("setup: failed to set duration for %s: %v", execID, err)
		}
		if err := store.SaveExecutionMetrics(&memory.ExecutionMetrics{ExecutionID: execID, TokensTotal: 0}); err != nil {
			t.Fatalf("setup: failed to zero tokens for %s: %v", execID, err)
		}
	}

	for gen := 0; gen < envClassFailureStreakThreshold-1; gen++ {
		var execID string
		var err error
		if gen == 0 {
			execID, err = lifecycle.Begin(task, ExecStatusRunning)
		} else {
			execID, err = lifecycle.Begin(task, ExecStatusRunning, gen)
		}
		if err != nil {
			t.Fatalf("setup Begin gen%d: %v", gen, err)
		}
		markEnvClassFailed(execID)
	}

	// The most recent generation is a genuine code failure: tokens were
	// produced, so the structural check fails even though nothing here
	// matches an env-class signature at all.
	const codeErr = "quality gate failed: nil pointer dereference in handler.go"
	lastGen := envClassFailureStreakThreshold - 1
	lastExecID, err := lifecycle.Begin(task, ExecStatusRunning, lastGen)
	if err != nil {
		t.Fatalf("setup Begin gen%d: %v", lastGen, err)
	}
	if err := store.UpdateExecutionStatus(lastExecID, "failed", codeErr); err != nil {
		t.Fatalf("setup: failed to mark %s as failed: %v", lastExecID, err)
	}
	if err := store.SaveExecutionMetrics(&memory.ExecutionMetrics{ExecutionID: lastExecID, TokensTotal: 8000}); err != nil {
		t.Fatalf("setup: failed to set tokens for %s: %v", lastExecID, err)
	}

	freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath, Title: task.Title}
	retryExecID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry: %v", err)
	}
	if retryExecID == "" {
		t.Fatal("expected a fresh generation to be granted — a single non-env-class failure is not (yet) an identical-failure streak")
	}

	if len(processor.events) != 0 {
		t.Fatalf("expected no alert events once the latest generation is non-env-class, got %d: %+v", len(processor.events), processor.events)
	}
}

// TestRepickBackoffKey_FormatMatchesCmdPilotPackage is the GH-4394 subtask 4
// counterpart to cmd/pilot's TestRepickBackoffKey_FormatMatchesDispatcherPackage.
// cmd/pilot cannot import internal/executor's unexported repickBackoffKey (and
// internal/executor cannot import cmd/pilot without a cycle), so the format is
// duplicated by hand on both sides — see this package's repickBackoffKey doc
// comment. Both pins assert the identical literal "projectPath|taskID"
// format; a future edit to either side alone, without updating the other,
// fails whichever pin didn't move — catching a silent split of the "one
// shared per-task backoff" the poller's outer gate and this package's
// beginWithGenerationRetry both read/write.
func TestRepickBackoffKey_FormatMatchesCmdPilotPackage(t *testing.T) {
	got := repickBackoffKey("/repo/a", "GH-85")
	want := "/repo/a|GH-85"
	if got != want {
		t.Errorf("repickBackoffKey format changed: got %q, want %q — cmd/pilot's repickBackoffKey must be updated identically or the shared backoff store silently splits into two divergent keys", got, want)
	}
}

// TestDispatcher_ExecutionGeneration verifies ExecutionGeneration reports 0
// for an ordinary first attempt and the retry generation once
// beginWithGenerationRetry has claimed one — the signal cmd/pilot's
// handleIssueGeneric uses (GH-4394 subtask 2) to tell a genuine fresh
// dispatch apart from a repick before deciding whether to clear the repick
// backoff.
func TestDispatcher_ExecutionGeneration(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-4394-GEN", ProjectPath: "/project-gen"}
	dispatcher := NewDispatcher(store, NewRunner(), nil)

	if gen, err := dispatcher.ExecutionGeneration(task.ID, task.ProjectPath); err != nil {
		t.Fatalf("ExecutionGeneration (no claim yet): %v", err)
	} else if gen != 0 {
		t.Errorf("expected generation 0 with no claim at all, got %d", gen)
	}

	execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
	if err != nil {
		t.Fatalf("setup Begin: %v", err)
	}
	if gen, err := dispatcher.ExecutionGeneration(task.ID, task.ProjectPath); err != nil {
		t.Fatalf("ExecutionGeneration (generation 0 claimed): %v", err)
	} else if gen != 0 {
		t.Errorf("expected generation 0 for a fresh first attempt, got %d", gen)
	}

	if err := store.UpdateExecutionStatus(execID, "failed"); err != nil {
		t.Fatalf("setup: failed to mark generation 0 as failed: %v", err)
	}
	freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath}
	if _, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued); err != nil {
		t.Fatalf("beginWithGenerationRetry: %v", err)
	}

	if gen, err := dispatcher.ExecutionGeneration(task.ID, task.ProjectPath); err != nil {
		t.Fatalf("ExecutionGeneration (after re-pick): %v", err)
	} else if gen != 1 {
		t.Errorf("expected generation 1 after a re-pick claimed it, got %d", gen)
	}
}

// TestNextRetryGeneration_DanglingClaimFallsThroughToDoneCheck is the GH-4409
// regression guard for finding #1 in the #4403 review: nextRetryGeneration's
// GetExecution(execID) call can return sql.ErrNoRows for a claim row whose
// executions row was deleted out from under it (Begin's own save-failure
// case, or a future path that deletes a claimed row — mirroring
// deleteOrphanRunningRow — without pruning execution_claims). The old code
// treated ErrNoRows as "still owned" unconditionally, short-circuiting
// before HasTerminalCompletion ever ran — a not-done task behind such a
// dangling claim could never retry, silently, forever. The fix falls
// through to the done-check instead: retry only when the task genuinely
// isn't done yet, preserving GH-4350's "never re-arm a done task" invariant
// for the case where it IS done.
func TestNextRetryGeneration_DanglingClaimFallsThroughToDoneCheck(t *testing.T) {
	t.Run("not done: dangling claim yields a generation+1 retry instead of wedging", func(t *testing.T) {
		store, cleanup := setupTestStore(t)
		defer cleanup()

		task := &Task{ID: "GH-4409-DANGLE-1", ProjectPath: "/project-dangle-1"}
		execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
		if err != nil {
			t.Fatalf("setup Begin: %v", err)
		}
		// Simulate a future row-delete path (mirroring deleteOrphanRunningRow)
		// deleting the execution row without pruning its execution_claims
		// entry, for a task that is NOT actually done — unlike today's real
		// call sites, which only ever delete after confirming completion.
		if err := store.DeleteExecution(execID); err != nil {
			t.Fatalf("DeleteExecution: %v", err)
		}

		dispatcher := NewDispatcher(store, NewRunner(), nil)
		gen, retry, err := dispatcher.nextRetryGeneration(task.ID, task.ProjectPath)
		if err != nil {
			t.Fatalf("nextRetryGeneration: %v", err)
		}
		if !retry {
			t.Fatalf("expected retry=true for a dangling claim on a not-done task, got retry=false (task permanently wedged)")
		}
		if gen != 1 {
			t.Errorf("expected generation 1, got %d", gen)
		}
	})

	t.Run("done: dangling claim must not re-arm an already-completed task", func(t *testing.T) {
		store, cleanup := setupTestStore(t)
		defer cleanup()

		task := &Task{ID: "GH-4409-DANGLE-2", ProjectPath: "/project-dangle-2"}
		execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
		if err != nil {
			t.Fatalf("setup Begin: %v", err)
		}
		// A separate execution row proves the task's real deliverable already
		// shipped (HasCompletedExecution's own-task-id definition of "done")
		// before the claimed row is deleted out from under it.
		if err := store.SaveExecution(&memory.Execution{
			ID: "exec-done-elsewhere", TaskID: task.ID, ProjectPath: task.ProjectPath,
			Status: "completed", PRUrl: "https://github.com/qf-studio/pilot/pull/1",
		}); err != nil {
			t.Fatalf("SaveExecution(done): %v", err)
		}
		if err := store.DeleteExecution(execID); err != nil {
			t.Fatalf("DeleteExecution: %v", err)
		}

		dispatcher := NewDispatcher(store, NewRunner(), nil)
		_, retry, err := dispatcher.nextRetryGeneration(task.ID, task.ProjectPath)
		if err != nil {
			t.Fatalf("nextRetryGeneration: %v", err)
		}
		if retry {
			t.Fatalf("expected retry=false — GH-4350's no_op/done invariant must not be reopened by a dangling claim, got retry=true")
		}
	})
}

// TestNextRetryGeneration_CanceledVsStalled is the GH-4678 claim-admission
// matrix regression test (AC2/AC5): an operator-canceled execution must never
// be handed a fresh generation — no re-pick, ever, across repeated poll
// cycles — while a stalled execution (the legitimate "dead owner, retry me"
// recovery signal) must keep retrying exactly as before. The two are tested
// side by side deliberately: GH-4655 was an operator mistaking one status for
// the other (hand-writing 'stalled' to try to cancel a task, which the
// dispatcher instead re-armed forever).
func TestNextRetryGeneration_CanceledVsStalled(t *testing.T) {
	t.Run("canceled: never retries, generation stays 0, across repeated poll cycles", func(t *testing.T) {
		store, cleanup := setupTestStore(t)
		defer cleanup()

		task := &Task{ID: "GH-4678-CANCELED", ProjectPath: "/project-canceled"}
		execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusQueued)
		if err != nil {
			t.Fatalf("setup Begin: %v", err)
		}
		if _, err := NewExecutionLifecycle(store).Cancel(task.ID, task.ProjectPath, "test cancel"); err != nil {
			t.Fatalf("Cancel: %v", err)
		}

		dispatcher := NewDispatcher(store, NewRunner(), nil)
		for i := 0; i < 5; i++ {
			gen, retry, err := dispatcher.nextRetryGeneration(task.ID, task.ProjectPath)
			if err != nil {
				t.Fatalf("nextRetryGeneration (cycle %d): %v", i, err)
			}
			if retry {
				t.Fatalf("cycle %d: expected retry=false for a canceled execution, got retry=true (generation %d)", i, gen)
			}
			if gen != 0 {
				t.Errorf("cycle %d: expected generation 0 (no growth) for a canceled execution, got %d", i, gen)
			}
		}

		exec, err := store.GetExecution(execID)
		if err != nil {
			t.Fatalf("GetExecution: %v", err)
		}
		if exec.Status != "canceled" {
			t.Fatalf("expected status 'canceled', got %q", exec.Status)
		}
	})

	t.Run("stalled: still retries at generation+1, unchanged (regression guard)", func(t *testing.T) {
		store, cleanup := setupTestStore(t)
		defer cleanup()

		task := &Task{ID: "GH-4678-STALLED", ProjectPath: "/project-stalled"}
		execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusQueued)
		if err != nil {
			t.Fatalf("setup Begin: %v", err)
		}
		if _, err := store.UpdateExecutionStatusIfNotTerminal(execID, "stalled", "dead owner"); err != nil {
			t.Fatalf("setup stall: %v", err)
		}

		dispatcher := NewDispatcher(store, NewRunner(), nil)
		gen, retry, err := dispatcher.nextRetryGeneration(task.ID, task.ProjectPath)
		if err != nil {
			t.Fatalf("nextRetryGeneration: %v", err)
		}
		if !retry {
			t.Fatalf("expected retry=true for a stalled execution (unchanged recovery semantics), got retry=false")
		}
		if gen != 1 {
			t.Errorf("expected generation 1, got %d", gen)
		}
	})
}

// TestNextRetryGeneration_SelfClosedHandOff is the GH-5741 regression guard:
// when autopilot closes a PR to hand its work to a CI fix issue, the original
// task's claim row ends terminal-but-not-done (failed, pr_url set) unless the
// hand-off also records it superseded. HasTerminalCompletion counts
// superseded as done, so nextRetryGeneration must grant no retry — the
// GH-5731 loop re-ran the original from scratch into the fix run's branch.
func TestNextRetryGeneration_SelfClosedHandOff(t *testing.T) {
	setup := func(t *testing.T, id, project string, superseded bool) *Dispatcher {
		t.Helper()
		store, cleanup := setupTestStore(t)
		t.Cleanup(cleanup)

		task := &Task{ID: id, ProjectPath: project}
		execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
		if err != nil {
			t.Fatalf("setup Begin: %v", err)
		}
		if _, err := store.UpdateExecutionStatusIfNotTerminal(execID, "failed", "pr #1: ci_failed -> failed"); err != nil {
			t.Fatalf("setup failed: %v", err)
		}
		if err := store.SaveExecution(&memory.Execution{
			ID: id + "-pr", TaskID: id, ProjectPath: project,
			Status: "failed", PRUrl: "https://github.com/qf-studio/pilot/pull/1",
		}); err != nil {
			t.Fatalf("SaveExecution(failed): %v", err)
		}
		if superseded {
			if err := store.SaveExecution(&memory.Execution{
				ID: id + "-sup", TaskID: id, ProjectPath: project,
				Status: "superseded", Error: "continued by fix issue #2",
			}); err != nil {
				t.Fatalf("SaveExecution(superseded): %v", err)
			}
		}
		return NewDispatcher(store, NewRunner(), nil)
	}

	t.Run("failed with pr_url and no superseded row: retried (the pre-fix loop)", func(t *testing.T) {
		d := setup(t, "GH-5741-FAILED", "/project-5741-failed", false)
		gen, retry, err := d.nextRetryGeneration("GH-5741-FAILED", "/project-5741-failed")
		if err != nil {
			t.Fatalf("nextRetryGeneration: %v", err)
		}
		if !retry || gen != 1 {
			t.Fatalf("got gen=%d retry=%v, want gen=1 retry=true", gen, retry)
		}
	})

	t.Run("failed with pr_url plus superseded row: no retry across repeated cycles", func(t *testing.T) {
		d := setup(t, "GH-5741-SUPERSEDED", "/project-5741-superseded", true)
		for i := 0; i < 3; i++ {
			gen, retry, err := d.nextRetryGeneration("GH-5741-SUPERSEDED", "/project-5741-superseded")
			if err != nil {
				t.Fatalf("nextRetryGeneration (cycle %d): %v", i, err)
			}
			if retry || gen != 0 {
				t.Fatalf("cycle %d: got gen=%d retry=%v, want gen=0 retry=false", i, gen, retry)
			}
		}
	})
}

// TestNextRetryGeneration_NeedsHuman is the GH-5399 regression guard for Fix
// 2: a needs_human row (holdPushedBranch's hand-off — salvaged work already
// pushed and parked for manual review) must never be handed a fresh retry
// generation, exactly like canceled/superseded. Before terminalExecutionStatuses
// and HasTerminalCompletion both learned about needs_human, this status fell
// through to the "not terminal" default: a live owner check that (once the
// claim's own execution row aged out) would eventually treat it as a dead,
// not-done owner and re-arm a fresh generation on top of a branch a human is
// already supposed to be reviewing.
func TestNextRetryGeneration_NeedsHuman(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-5399-NEEDS-HUMAN", ProjectPath: "/project-needs-human"}
	execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusQueued)
	if err != nil {
		t.Fatalf("setup Begin: %v", err)
	}
	if _, err := store.UpdateExecutionStatusIfNotTerminal(execID, "needs_human", "quality gates failed after the task deadline passed"); err != nil {
		t.Fatalf("setup needs_human: %v", err)
	}

	dispatcher := NewDispatcher(store, NewRunner(), nil)
	for i := 0; i < 5; i++ {
		gen, retry, err := dispatcher.nextRetryGeneration(task.ID, task.ProjectPath)
		if err != nil {
			t.Fatalf("nextRetryGeneration (cycle %d): %v", i, err)
		}
		if retry {
			t.Fatalf("cycle %d: expected retry=false for a needs_human execution, got retry=true (generation %d)", i, gen)
		}
		if gen != 0 {
			t.Errorf("cycle %d: expected generation 0 (no growth) for a needs_human execution, got %d", i, gen)
		}
	}

	exec, err := store.GetExecution(execID)
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	if exec.Status != "needs_human" {
		t.Fatalf("expected status 'needs_human', got %q", exec.Status)
	}
}

// TestIsTerminalByDesignStatus_NeedsHuman verifies the GH-5399 labeling
// invariant directly at its source: a needs_human outcome must be classified
// terminal-by-design so per-adapter handlers apply only pilot-needs-human and
// never stack pilot-failed on top of it (mirroring canceled/superseded, which
// this same map already protected before GH-5399).
func TestIsTerminalByDesignStatus_NeedsHuman(t *testing.T) {
	if !IsTerminalByDesignStatus("needs_human") {
		t.Error("expected needs_human to be terminal-by-design (no pilot-failed stacking, no duplicate TaskFailed alert)")
	}
	if IsTerminalByDesignStatus("failed") {
		t.Error("a genuine 'failed' status must NOT be terminal-by-design — it still needs the ordinary pilot-failed/retry-ladder path")
	}
}

// TestStore_GetQueuedProjectPaths verifies the distinct-project query backing
// restart adoption: only queued/pending rows count, duplicates collapse, and
// completed/running rows are excluded. GH-3732.
func TestStore_GetQueuedProjectPaths(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	executions := []*memory.Execution{
		{ID: "exec-gp-1", TaskID: "TASK-GP-1", ProjectPath: "/project-gp-a", Status: "queued"},
		{ID: "exec-gp-2", TaskID: "TASK-GP-2", ProjectPath: "/project-gp-a", Status: "queued"}, // duplicate project
		{ID: "exec-gp-3", TaskID: "TASK-GP-3", ProjectPath: "/project-gp-b", Status: "pending"},
		{ID: "exec-gp-4", TaskID: "TASK-GP-4", ProjectPath: "/project-gp-c", Status: "completed"}, // not queued
		{ID: "exec-gp-5", TaskID: "TASK-GP-5", ProjectPath: "/project-gp-d", Status: "running"},   // not queued
	}
	for _, exec := range executions {
		if err := store.SaveExecution(exec); err != nil {
			t.Fatalf("failed to save execution: %v", err)
		}
	}

	paths, err := store.GetQueuedProjectPaths()
	if err != nil {
		t.Fatalf("GetQueuedProjectPaths error: %v", err)
	}

	got := make(map[string]bool, len(paths))
	for _, p := range paths {
		got[p] = true
	}

	for _, want := range []string{"/project-gp-a", "/project-gp-b"} {
		if !got[want] {
			t.Errorf("expected %s in queued project paths, got %v", want, paths)
		}
	}
	for _, notWant := range []string{"/project-gp-c", "/project-gp-d"} {
		if got[notWant] {
			t.Errorf("did not expect %s in queued project paths, got %v", notWant, paths)
		}
	}
	if len(paths) != 2 {
		t.Errorf("expected 2 distinct queued project paths (dedup), got %d: %v", len(paths), paths)
	}
}

// GH-3732: queueing a task behind a busy worker must log the blocking task ID
// and the new task's FIFO position, instead of leaving it invisible until its
// turn comes up (the GH-3725 incident: queued 70+ minutes with no signal why).
func TestDispatcher_QueueSingleTask_BlockLogging(t *testing.T) {
	tests := []struct {
		name          string
		busy          bool
		blockedTaskID string
	}{
		{name: "idle_project_no_block", busy: false},
		{name: "busy_project_logs_blocker_and_position", busy: true, blockedTaskID: "GH-1000"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()
			runner := NewRunner()
			dispatcher := NewDispatcher(store, runner, nil)

			projectPath := "/project-block-" + tc.name
			if tc.busy {
				// Manually register a "busy" worker without starting its Run()
				// goroutine, so the busy-check is deterministic instead of
				// racing a real worker.
				worker := NewProjectWorker(projectPath, store, runner, dispatcher.log)
				worker.processing.Store(true)
				worker.running.add(tc.blockedTaskID)
				dispatcher.mu.Lock()
				dispatcher.workers[projectPath] = worker
				dispatcher.mu.Unlock()
			}

			var buf bytes.Buffer
			dispatcher.log = slog.New(slog.NewTextHandler(&buf, nil))

			task := &Task{ID: "GH-NEW", ProjectPath: projectPath}
			if _, err := dispatcher.queueSingleTask(context.Background(), task); err != nil {
				t.Fatalf("queueSingleTask error: %v", err)
			}

			logOutput := buf.String()
			if !tc.busy {
				if strings.Contains(logOutput, "blocked_by") {
					t.Errorf("expected no blocked_by annotation for idle project, got: %s", logOutput)
				}
				return
			}

			if !strings.Contains(logOutput, "blocked_by="+tc.blockedTaskID) {
				t.Errorf("expected blocked_by=%s in log, got: %s", tc.blockedTaskID, logOutput)
			}
			if !strings.Contains(logOutput, "position=1") {
				t.Errorf("expected position=1 in log, got: %s", logOutput)
			}
			if !strings.Contains(logOutput, tc.blockedTaskID) {
				t.Errorf("expected log message to name the blocking task %s, got: %s", tc.blockedTaskID, logOutput)
			}
		})
	}
}

// TestRecoverStaleQueuedTasks_MessageAccuracy verifies the reworded orphan
// message only fires for genuine orphans (no live worker), and that a
// project with a live worker is left untouched. GH-3732.
func TestRecoverStaleQueuedTasks_MessageAccuracy(t *testing.T) {
	tests := []struct {
		name          string
		injectWorker  bool
		wantStatus    string
		wantErrSubstr string
	}{
		{
			name:          "genuine orphan gets reworded message",
			injectWorker:  false,
			wantStatus:    "canceled",
			wantErrSubstr: "queued task orphaned by restart; project no longer configured",
		},
		{
			name:         "live worker protects queued row from reap",
			injectWorker: true,
			wantStatus:   "queued",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()

			exec := &memory.Execution{ID: "exec-msg", TaskID: "TASK-MSG", ProjectPath: "/project-msg", Status: "queued"}
			if err := store.SaveExecution(exec); err != nil {
				t.Fatalf("failed to save execution: %v", err)
			}

			config := &DispatcherConfig{StaleQueuedThreshold: 0}
			dispatcher := NewDispatcher(store, NewRunner(), config)

			if tc.injectWorker {
				dispatcher.mu.Lock()
				dispatcher.workers["/project-msg"] = &ProjectWorker{projectPath: "/project-msg"}
				dispatcher.mu.Unlock()
			}

			// Call the queued-reap directly (no Start(), no adoption) to
			// exercise the message logic in isolation.
			dispatcher.recoverStaleQueuedTasks()

			got, err := store.GetExecution("exec-msg")
			if err != nil {
				t.Fatalf("failed to get execution: %v", err)
			}
			if got.Status != tc.wantStatus {
				t.Errorf("expected status %q, got %q", tc.wantStatus, got.Status)
			}
			if tc.wantErrSubstr != "" && got.Error != tc.wantErrSubstr {
				t.Errorf("expected error %q, got %q", tc.wantErrSubstr, got.Error)
			}
		})
	}
}

// TestRecoverStaleQueuedTasks_WritesExecutionEvent verifies GH-4101: marking
// an orphaned queued task canceled also writes an execution_events row, so
// its terminal transition is visible in the audit trail instead of the
// event stream simply stopping.
func TestRecoverStaleQueuedTasks_WritesExecutionEvent(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	exec := &memory.Execution{ID: "exec-event-queued", TaskID: "GH-4101-C", ProjectPath: "/project-event-queued", Status: "queued"}
	if err := store.SaveExecution(exec); err != nil {
		t.Fatalf("failed to save execution: %v", err)
	}

	config := &DispatcherConfig{StaleQueuedThreshold: 0}
	dispatcher := NewDispatcher(store, NewRunner(), config)

	dispatcher.recoverStaleQueuedTasks()

	events, err := store.ListExecutionEvents("exec-event-queued")
	if err != nil {
		t.Fatalf("ListExecutionEvents failed: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("expected 1 execution event, got %d: %+v", len(events), events)
	}
	if events[0].Stage != memory.StageCanceled {
		t.Errorf("expected stage %q, got %q", memory.StageCanceled, events[0].Stage)
	}
	if !strings.Contains(events[0].Detail, "stale_queued recovered after restart") {
		t.Errorf("expected detail to explain the stale_queued recovery reason, got %q", events[0].Detail)
	}
}

// TestBuildTaskFromExecution_ThreadsExecutionUUID verifies GH-3764: the Task
// handed to the runner carries the execution row's UUID (exec.ID) separately
// from the human-readable task ID (exec.TaskID), so downstream log/diagnostic
// writes can join against executions.id while WS live-tail filters (which key
// on task.ID) keep working unchanged.
func TestBuildTaskFromExecution_ThreadsExecutionUUID(t *testing.T) {
	exec := &memory.Execution{
		ID:                "11111111-1111-1111-1111-111111111111",
		TaskID:            "GH-3764",
		ProjectPath:       "/tmp/project",
		TaskTitle:         "Test title",
		TaskDescription:   "Test description",
		TaskBranch:        "pilot/GH-3764",
		TaskBaseBranch:    "main",
		TaskCreatePR:      true,
		TaskVerbose:       true,
		TaskSourceAdapter: "github",
		TaskSourceIssueID: "3764",
		TaskLabels:        []string{"pilot"},
		IsCanary:          true,
	}

	task := buildTaskFromExecution(exec)

	if task.ExecutionID != exec.ID {
		t.Errorf("expected ExecutionID %q, got %q", exec.ID, task.ExecutionID)
	}
	if task.ID != exec.TaskID {
		t.Errorf("expected ID (task label) %q, got %q", exec.TaskID, task.ID)
	}
	if task.ExecutionID == task.ID {
		t.Errorf("ExecutionID and ID must stay distinct fields, both were %q", task.ID)
	}
	if task.Title != exec.TaskTitle || task.Description != exec.TaskDescription {
		t.Errorf("task title/description not carried over from execution")
	}
	if task.ProjectPath != exec.ProjectPath || task.Branch != exec.TaskBranch || task.BaseBranch != exec.TaskBaseBranch {
		t.Errorf("task project/branch fields not carried over from execution")
	}
	if task.CreatePR != exec.TaskCreatePR || task.Verbose != exec.TaskVerbose {
		t.Errorf("task CreatePR/Verbose flags not carried over from execution")
	}
	if task.SourceAdapter != exec.TaskSourceAdapter || task.SourceIssueID != exec.TaskSourceIssueID {
		t.Errorf("task source adapter/issue ID not carried over from execution")
	}
	if len(task.Labels) != 1 || task.Labels[0] != "pilot" {
		t.Errorf("expected labels [pilot], got %v", task.Labels)
	}
	// GH-4240: the canary marker must survive the queue round-trip too, or
	// it silently disappears between "task queued" and "task executed".
	if !task.IsCanary {
		t.Error("expected IsCanary to be carried over from execution")
	}
}

// TestDispatcher_BootWithQueuedRows_FIFODrainNoStaleReap simulates the
// GH-3788 incident: a daemon restart finds N queued rows, already older
// than StaleQueuedThreshold (as any row left over from real downtime would
// be), spread across multiple projects. Start()'s adoption pass must give
// every one of those projects a worker before recoverStaleQueuedTasks runs,
// so none of them are reaped as "queued task orphaned by restart" — they
// should instead drain FIFO through the real worker.
func TestDispatcher_BootWithQueuedRows_FIFODrainNoStaleReap(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	// Two rows on one project (to exercise FIFO ordering) plus one row each
	// on two more projects — mirrors the four queued tasks (GH-3759/3764/
	// 3765/3726) reaped in the incident.
	executions := []*memory.Execution{
		{ID: "exec-boot-1", TaskID: "GH-BOOT-1", ProjectPath: "/project-boot-a", Status: "queued"},
		{ID: "exec-boot-2", TaskID: "GH-BOOT-2", ProjectPath: "/project-boot-a", Status: "queued"},
		{ID: "exec-boot-3", TaskID: "GH-BOOT-3", ProjectPath: "/project-boot-b", Status: "queued"},
		{ID: "exec-boot-4", TaskID: "GH-BOOT-4", ProjectPath: "/project-boot-c", Status: "queued"},
	}
	for _, exec := range executions {
		if err := store.SaveExecution(exec); err != nil {
			t.Fatalf("failed to save execution: %v", err)
		}
	}

	// Zero threshold: every row above is immediately "stale" by age, exactly
	// like rows that sat queued through real daemon downtime.
	config := &DispatcherConfig{
		StaleQueuedThreshold:  0,
		StaleRunningThreshold: 0,
		StaleRecoveryInterval: time.Hour, // won't tick during this test
	}
	dispatcher := NewDispatcher(store, NewRunner(), config)

	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	// Every project with a queued row must have been adopted at Start.
	status := dispatcher.GetWorkerStatus()
	for _, proj := range []string{"/project-boot-a", "/project-boot-b", "/project-boot-c"} {
		if _, ok := status[proj]; !ok {
			t.Errorf("expected %s to be adopted with a worker, got workers: %v", proj, status)
		}
	}

	// Give the adopted workers time to drain the queue (their preflight
	// checks fail fast since these project paths don't exist on disk).
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		allDone := true
		for _, exec := range executions {
			got, err := store.GetExecution(exec.ID)
			if err != nil {
				t.Fatalf("failed to get execution: %v", err)
			}
			if got.Status == "queued" {
				allDone = false
				break
			}
		}
		if allDone {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	for _, exec := range executions {
		got, err := store.GetExecution(exec.ID)
		if err != nil {
			t.Fatalf("failed to get execution: %v", err)
		}
		if got.Status == "queued" {
			t.Errorf("expected %s to be drained by its adopted worker, still queued", exec.ID)
		}
		if got.Error == "queued task orphaned by restart; project no longer configured" {
			t.Errorf("expected %s to be adopted and drained, but stale-queued reap fired instead (error=%q)", exec.ID, got.Error)
		}
	}
}

// TestDispatcher_AdoptQueuedProjects_ReportsFailureWithoutAdopting covers the
// other way GH-3788's mass-reap can happen: adoptQueuedProjects can't tell
// "no queued projects" apart from "failed to ask the store" unless it
// reports its own success/failure to the caller. Start() relies on that
// signal to skip the boot-time stale-queued reap when adoption couldn't run
// — otherwise every queued row would look orphaned since no project got
// adopted, reproducing the exact "no worker picked up" mass-reap this issue
// tracks. This test pins the signal itself: on a store error, adoption must
// report false and must not claim any workers.
func TestDispatcher_AdoptQueuedProjects_ReportsFailureWithoutAdopting(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	exec := &memory.Execution{ID: "exec-adopt-fail", TaskID: "GH-ADOPTFAIL", ProjectPath: "/project-adopt-fail", Status: "queued"}
	if err := store.SaveExecution(exec); err != nil {
		t.Fatalf("failed to save execution: %v", err)
	}

	// Close the underlying DB so GetQueuedProjectPaths fails, simulating a
	// store that isn't ready yet at boot.
	if err := store.Close(); err != nil {
		t.Fatalf("failed to close store: %v", err)
	}

	config := DefaultDispatcherConfig()
	dispatcher := NewDispatcher(store, NewRunner(), config)

	if ok := dispatcher.adoptQueuedProjects(); ok {
		t.Error("expected adoptQueuedProjects to report failure when the store query errors")
	}
	if status := dispatcher.GetWorkerStatus(); len(status) != 0 {
		t.Errorf("expected no workers adopted when the store query fails, got: %v", status)
	}
}

// TestDispatchSuccessStage covers the dispatcher's terminal-success mapping:
// a PR produces a pr_created event, a PR-less completion (direct-commit mode)
// has no matching Stage yet and is intentionally left uninstrumented (GH-3846).
func TestDispatchSuccessStage(t *testing.T) {
	tests := []struct {
		name      string
		prURL     string
		wantStage memory.Stage
		wantOK    bool
	}{
		{"pr url present", "https://github.com/test/repo/pull/1", memory.StagePRCreated, true},
		{"no pr url", "", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stage, ok := dispatchSuccessStage(tt.prURL)
			if ok != tt.wantOK {
				t.Errorf("dispatchSuccessStage(%q) ok = %v, want %v", tt.prURL, ok, tt.wantOK)
			}
			if stage != tt.wantStage {
				t.Errorf("dispatchSuccessStage(%q) stage = %q, want %q", tt.prURL, stage, tt.wantStage)
			}
		})
	}
}

// TestDispatchTerminalStage covers the classified-status → execution_events
// Stage mapping used at the dispatcher's no_op/skipped/infra instrumentation
// site (GH-3846, GH-4101). Stalled is instrumented at its detection site in
// runner.go instead, and declined/rate_limited still have no Stage enum
// equivalent — both must report ok=false rather than a made-up mapping.
func TestDispatchTerminalStage(t *testing.T) {
	tests := []struct {
		status    string
		wantStage memory.Stage
		wantOK    bool
	}{
		{"no_op", memory.StageNoOp, true},
		{"skipped", memory.StageSkipped, true},
		{"stalled", "", false},
		{"declined", "", false},
		{"rate_limited", "", false},
		{"infra", memory.StageFailed, true},
		{"failed", "", false},
		{"completed", "", false},
	}

	for _, tt := range tests {
		t.Run(tt.status, func(t *testing.T) {
			stage, ok := dispatchTerminalStage(tt.status)
			if ok != tt.wantOK {
				t.Errorf("dispatchTerminalStage(%q) ok = %v, want %v", tt.status, ok, tt.wantOK)
			}
			if stage != tt.wantStage {
				t.Errorf("dispatchTerminalStage(%q) stage = %q, want %q", tt.status, stage, tt.wantStage)
			}
		})
	}
}

// TestProjectWorker_recordExecutionEvent_NilStore verifies recordExecutionEvent
// is a no-op when the worker's store is nil, mirroring the Runner-side guard
// (GH-3846).
func TestProjectWorker_recordExecutionEvent_NilStore(t *testing.T) {
	w := &ProjectWorker{log: slog.New(slog.NewTextHandler(os.Stdout, nil))}
	// Should not panic with nil store
	w.recordExecutionEvent("exec-1", memory.StageRunning, "test detail")
}

// TestProjectWorker_recordExecutionEvent_UnknownExecution verifies the
// GH-4244 validate-first guard: writing an event against an execution ID that
// was never saved logs a warning and writes nothing, instead of surfacing a
// SQLite foreign-key error (FK-787).
func TestProjectWorker_recordExecutionEvent_UnknownExecution(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	w := &ProjectWorker{store: store, log: slog.New(slog.NewTextHandler(os.Stdout, nil))}
	w.recordExecutionEvent("exec-ghost", memory.StageCommit, "commit created: abc1234")

	events, err := store.ListExecutionEvents("exec-ghost")
	if err != nil {
		t.Fatalf("ListExecutionEvents failed: %v", err)
	}
	if len(events) != 0 {
		t.Errorf("expected 0 events for an execution row that was never saved, got %d", len(events))
	}
}

// TestDispatcher_recordExecutionEvent_UnknownExecution mirrors the
// ProjectWorker/Runner regression test for the Dispatcher-owned wrapper
// (GH-4244): a stale/unknown execution ID must warn-and-skip, never FK-fail.
func TestDispatcher_recordExecutionEvent_UnknownExecution(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	d := &Dispatcher{store: store, log: slog.New(slog.NewTextHandler(os.Stdout, nil))}
	d.recordExecutionEvent("exec-ghost", memory.StageFailed, "stale_queued recovered after restart")

	events, err := store.ListExecutionEvents("exec-ghost")
	if err != nil {
		t.Fatalf("ListExecutionEvents failed: %v", err)
	}
	if len(events) != 0 {
		t.Errorf("expected 0 events for an execution row that was never saved, got %d", len(events))
	}
}

// syntheticDispatchBackend is a minimal Backend that always succeeds, used to
// drive a full dispatcher→worker→runner pass without real git/Claude Code
// tooling (GH-3846).
type syntheticDispatchBackend struct{}

func (syntheticDispatchBackend) Name() string      { return "synthetic" }
func (syntheticDispatchBackend) IsAvailable() bool { return true }
func (syntheticDispatchBackend) Execute(_ context.Context, _ ExecuteOptions) (*BackendResult, error) {
	return &BackendResult{Success: true, Output: "synthetic success"}, nil
}

// waitForTerminalStatus polls until the execution leaves "queued"/"running",
// mirroring the polling pattern in TestDispatcher_BootWithQueuedRows_FIFODrainNoStaleReap.
func waitForTerminalStatus(t *testing.T, store *memory.Store, execID string, timeout time.Duration) *memory.Execution {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		exec, err := store.GetExecution(execID)
		if err != nil {
			t.Fatalf("failed to get execution: %v", err)
		}
		if exec.Status != "queued" && exec.Status != "running" {
			return exec
		}
		if time.Now().After(deadline) {
			t.Fatalf("execution %s did not reach a terminal status within %v (last status: %s)", execID, timeout, exec.Status)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestDispatcher_SyntheticDispatch_SuccessEventSequence drives a full
// synthetic dispatch (queue → worker pickup → runner execution → completion)
// through the real dispatcher and runner, and asserts the execution_events
// timeline records the expected cross-file sequence: dispatcher's
// queued→running transition, runner's spec-validated milestone, and (GH-4129)
// the direct-path claude_started/implementation_started pair emitted right
// before the backend invocation. This task has no PR (CreatePR: false), so
// the dispatcher's terminal-success write is a no-op by design (see the
// recordExecutionEvent call site in processQueue) — TestRunner_
// recordExecutionEvent_WritesEvent covers the pr_created write directly.
// GH-3846.
func TestDispatcher_SyntheticDispatch_SuccessEventSequence(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	runner := NewRunnerWithBackend(syntheticDispatchBackend{})
	runner.skipPreflightChecks = true
	runner.SetLogStore(store)
	runner.SetRecordingEnabled(false)

	dispatcher := NewDispatcher(store, runner, nil)
	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	task := &Task{
		ID:          "GH-SYNTH-OK",
		Title:       "Synthetic dispatch success",
		Description: "GH-3846 synthetic dispatch coverage",
		ProjectPath: t.TempDir(),
	}

	execID, err := dispatcher.QueueTask(context.Background(), task)
	if err != nil {
		t.Fatalf("failed to queue task: %v", err)
	}

	exec := waitForTerminalStatus(t, store, execID, 10*time.Second)
	if exec.Status != "completed" {
		t.Fatalf("expected status completed, got %q (error: %s)", exec.Status, exec.Error)
	}

	events, err := store.ListExecutionEvents(execID)
	if err != nil {
		t.Fatalf("ListExecutionEvents failed: %v", err)
	}

	wantStages := []memory.Stage{
		memory.StageRunning,
		memory.StageSpecValidated,
		memory.StageClaudeStarted,
		memory.StageImplementationStarted,
	}
	if len(events) != len(wantStages) {
		var gotStages []memory.Stage
		for _, e := range events {
			gotStages = append(gotStages, e.Stage)
		}
		t.Fatalf("got %d events %v, want %d %v", len(events), gotStages, len(wantStages), wantStages)
	}
	for i, want := range wantStages {
		if events[i].Stage != want {
			t.Errorf("event[%d].Stage = %q, want %q", i, events[i].Stage, want)
		}
	}
}

// TestDispatcher_SyntheticDispatch_FailureEventSequence drives a synthetic
// dispatch that fails preflight checks (real Runner, nonexistent project
// path — same fast-fail mechanism TestDispatcher_BootWithQueuedRows_
// FIFODrainNoStaleReap relies on) and asserts the execution_events timeline
// records dispatcher's queued→running transition, runner's spec-validated
// milestone, and dispatcher's terminal-failure transition (GH-3846).
func TestDispatcher_SyntheticDispatch_FailureEventSequence(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	runner := NewRunner()
	runner.SetLogStore(store)

	dispatcher := NewDispatcher(store, runner, nil)
	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	task := &Task{
		ID:          "GH-SYNTH-FAIL",
		Title:       "Synthetic dispatch failure",
		Description: "GH-3846 synthetic dispatch coverage",
		ProjectPath: "/nonexistent/synthetic-dispatch-path",
	}

	execID, err := dispatcher.QueueTask(context.Background(), task)
	if err != nil {
		t.Fatalf("failed to queue task: %v", err)
	}

	exec := waitForTerminalStatus(t, store, execID, 10*time.Second)
	if exec.Status != "failed" {
		t.Fatalf("expected status failed, got %q", exec.Status)
	}

	events, err := store.ListExecutionEvents(execID)
	if err != nil {
		t.Fatalf("ListExecutionEvents failed: %v", err)
	}

	wantStages := []memory.Stage{memory.StageRunning, memory.StageSpecValidated, memory.StageFailed}
	if len(events) != len(wantStages) {
		var gotStages []memory.Stage
		for _, e := range events {
			gotStages = append(gotStages, e.Stage)
		}
		t.Fatalf("got %d events %v, want %d %v", len(events), gotStages, len(wantStages), wantStages)
	}
	for i, want := range wantStages {
		if events[i].Stage != want {
			t.Errorf("event[%d].Stage = %q, want %q", i, events[i].Stage, want)
		}
	}
}

// syntheticInfraBackend always fails with an infra-classified error signature
// ("push failed" — see infraErrorSignatures in runner.go), used to drive
// TerminalStatus to classify the outcome as "infra" without a real git/push
// failure.
type syntheticInfraBackend struct{}

func (syntheticInfraBackend) Name() string      { return "synthetic-infra" }
func (syntheticInfraBackend) IsAvailable() bool { return true }
func (syntheticInfraBackend) Execute(_ context.Context, _ ExecuteOptions) (*BackendResult, error) {
	return &BackendResult{Success: false, Error: "push failed: synthetic infra glitch"}, nil
}

// TestDispatcher_SyntheticDispatch_InfraEventSequence verifies GH-4101: an
// infra-classified terminal result (TerminalStatus -> "infra") now writes a
// terminal execution_events row via dispatchTerminalStage. Before this fix,
// infra was the only classified terminal outcome besides declined/rate_limited
// with no Stage mapping, so infra-classified runs produced no terminal event —
// exactly the gap that made the GH-4050 incident's execution_events timeline
// for 5ce9bc2c simply stop with no terminal entry.
func TestDispatcher_SyntheticDispatch_InfraEventSequence(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	runner := NewRunnerWithBackend(syntheticInfraBackend{})
	runner.skipPreflightChecks = true
	runner.SetLogStore(store)
	runner.SetRecordingEnabled(false)

	dispatcher := NewDispatcher(store, runner, nil)
	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	task := &Task{
		ID:          "GH-SYNTH-INFRA",
		Title:       "Synthetic dispatch infra failure",
		Description: "GH-4101 synthetic infra classification coverage",
		ProjectPath: t.TempDir(),
	}

	execID, err := dispatcher.QueueTask(context.Background(), task)
	if err != nil {
		t.Fatalf("failed to queue task: %v", err)
	}

	exec := waitForTerminalStatus(t, store, execID, 10*time.Second)
	if exec.Status != "infra" {
		t.Fatalf("expected status infra, got %q (error: %s)", exec.Status, exec.Error)
	}

	events, err := store.ListExecutionEvents(execID)
	if err != nil {
		t.Fatalf("ListExecutionEvents failed: %v", err)
	}

	var gotTerminal bool
	for _, e := range events {
		if e.Stage == memory.StageFailed && strings.Contains(e.Detail, "infra") {
			gotTerminal = true
		}
	}
	if !gotTerminal {
		var gotStages []memory.Stage
		for _, e := range events {
			gotStages = append(gotStages, e.Stage)
		}
		t.Fatalf("expected a terminal StageFailed event mentioning 'infra', got events %v", gotStages)
	}
}

// TestDispatcher_QueueSingleTask_ClaimLostDropsSilently is the dispatcher
// half of GH-4359 (TASK-407 follow-up): when another dispatch channel has
// already claimed (task.ID, task.ProjectPath, generation 0) — e.g. the epic
// sub-issue loop racing the normal dispatch queue for the same task_id —
// queueSingleTask must not surface ErrClaimLost as a queueing failure. It
// drops the duplicate pickup silently: nil error, empty execID, no
// executions row created here (the winning channel already owns one).
func TestDispatcher_QueueSingleTask_ClaimLostDropsSilently(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	task := &Task{ID: "GH-CLAIM-1", ProjectPath: "/project-claim-lost"}

	// Simulate another dispatch channel already winning the claim before
	// this dispatcher's queueSingleTask reaches Begin.
	winnerExecID, err := NewExecutionLifecycle(store).Begin(&Task{ID: task.ID, ProjectPath: task.ProjectPath}, ExecStatusRunning)
	if err != nil {
		t.Fatalf("setup: winning Begin failed: %v", err)
	}

	runner := NewRunner()
	dispatcher := NewDispatcher(store, runner, nil)

	var buf bytes.Buffer
	dispatcher.log = slog.New(slog.NewTextHandler(&buf, nil))

	execID, err := dispatcher.queueSingleTask(context.Background(), task)
	if err != nil {
		t.Fatalf("expected queueSingleTask to drop ErrClaimLost silently (nil error), got: %v", err)
	}
	if execID != "" {
		t.Errorf("expected empty execID on dropped claim, got %q", execID)
	}
	if task.ExecutionID != "" {
		t.Errorf("expected task.ExecutionID to remain unstamped on dropped claim, got %q", task.ExecutionID)
	}
	if !strings.Contains(buf.String(), "dispatch claim lost") {
		t.Errorf("expected an info log noting the dropped claim, got: %s", buf.String())
	}

	// The winning channel's row must remain the sole executions row for this
	// task — queueSingleTask must not have created a second one.
	exec, err := store.GetExecution(winnerExecID)
	if err != nil {
		t.Fatalf("failed to load winning execution: %v", err)
	}
	if exec.TaskID != task.ID {
		t.Errorf("expected winning execution to belong to %q, got %q", task.ID, exec.TaskID)
	}
}

// TestDispatcher_QueueDecomposedTask_ClaimLostDropsSilently mirrors
// TestDispatcher_QueueSingleTask_ClaimLostDropsSilently for the decomposed
// parent's own Begin call (GH-4359): losing the claim on the parent task
// must not surface as a queueing error, and must not proceed to queue any
// subtasks.
func TestDispatcher_QueueDecomposedTask_ClaimLostDropsSilently(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	parent := &Task{ID: "GH-CLAIM-PARENT", ProjectPath: "/project-claim-lost-parent"}

	winnerExecID, err := NewExecutionLifecycle(store).Begin(&Task{ID: parent.ID, ProjectPath: parent.ProjectPath}, ExecStatusRunning)
	if err != nil {
		t.Fatalf("setup: winning Begin failed: %v", err)
	}

	runner := NewRunner()
	dispatcher := NewDispatcher(store, runner, nil)

	var buf bytes.Buffer
	dispatcher.log = slog.New(slog.NewTextHandler(&buf, nil))

	subtask := &Task{ID: "GH-CLAIM-PARENT-1", ProjectPath: parent.ProjectPath}
	result := &DecomposeResult{Decomposed: true, Subtasks: []*Task{subtask}, Reason: "test"}

	out, err := dispatcher.queueDecomposedTask(context.Background(), parent, result)
	execID := out.ExecutionID
	if err != nil {
		t.Fatalf("expected queueDecomposedTask to drop ErrClaimLost silently (nil error), got: %v", err)
	}
	if execID != "" {
		t.Errorf("expected empty execID on dropped parent claim, got %q", execID)
	}
	if !strings.Contains(buf.String(), "dispatch claim lost") {
		t.Errorf("expected an info log noting the dropped parent claim, got: %s", buf.String())
	}

	// The subtask must not have been queued — its own execution row must
	// not exist.
	if _, err := store.GetExecutionStatusByTaskIDExcluding(subtask.ID, subtask.ProjectPath, ""); err == nil {
		t.Errorf("expected no execution row for subtask %q after parent claim loss, but one exists", subtask.ID)
	}

	exec, err := store.GetExecution(winnerExecID)
	if err != nil {
		t.Fatalf("failed to load winning execution: %v", err)
	}
	if exec.TaskID != parent.ID {
		t.Errorf("expected winning execution to belong to %q, got %q", parent.ID, exec.TaskID)
	}
}

// TestDispatcher_ReapOrphanedClaims_UnwedgesDispatch is the dispatcher-level
// acceptance test for GH-5273: a claim whose owner died before ever writing
// the executions row (ExecutionLifecycle.Begin's ClaimExecution-then-
// SaveExecution window) must not wedge dispatch forever. It uses a
// deliberately tiny OrphanedClaimGraceWindow plus a short sleep instead of
// backdating the claim's created_at directly — the SQL-level backdating
// helper (backdateClaim) lives in internal/memory's test file and is
// unexported, so it isn't reachable from this package; aging the claim in
// real time sidesteps that boundary entirely.
//
// Claiming generation 0 again (not generation 1) after the reap is the part
// that actually proves the row was removed rather than merely bypassed —
// nextRetryGeneration's existing dangling-claim fallthrough (GH-4409) can
// independently grant a fresh generation for a dead claim, so a naive
// "dispatch eventually succeeds" assertion alone wouldn't isolate the
// reaper's own effect from that pre-existing path.
func TestDispatcher_ReapOrphanedClaims_UnwedgesDispatch(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	runner := NewRunner()
	config := DefaultDispatcherConfig()
	config.OrphanedClaimGraceWindow = 10 * time.Millisecond
	dispatcher := NewDispatcher(store, runner, config)

	var buf bytes.Buffer
	dispatcher.log = slog.New(slog.NewTextHandler(&buf, nil))

	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	ctx := context.Background()
	task := &Task{
		ID:          "GH-249",
		Title:       "orphaned claim regression",
		ProjectPath: "/tmp/pilot-console-test-project",
	}

	// Simulate the incident: a claim wins generation 0 but its owner dies
	// before ever calling SaveExecution — no executions row is ever created.
	claimed, err := store.ClaimExecution(task.ID, task.ProjectPath, 0, "exec-dead-owner")
	if err != nil || !claimed {
		t.Fatalf("expected to seed the orphan claim, claimed=%v err=%v", claimed, err)
	}

	// Let the claim age past the (deliberately tiny, for this test) grace
	// window without needing to touch created_at directly.
	time.Sleep(20 * time.Millisecond)

	// Run the reaper — this is exactly what the periodic stale-recovery tick
	// calls (recoverStaleTasks -> reapOrphanedClaims).
	dispatcher.reapOrphanedClaims()

	if !strings.Contains(buf.String(), "GH-5273") || !strings.Contains(buf.String(), "reaped orphaned execution claim") {
		t.Errorf("expected an info log reporting the reaped claim, got: %s", buf.String())
	}
	if !strings.Contains(buf.String(), "task_id=GH-249") {
		t.Errorf("expected the reap log to include the claim's task_id, got: %s", buf.String())
	}
	if !strings.Contains(buf.String(), "generation=0") {
		t.Errorf("expected the reap log to include the claim's generation, got: %s", buf.String())
	}
	if !strings.Contains(buf.String(), "claim_lost_drops=") {
		t.Errorf("expected the reap log to include the claim_lost_drops count, got: %s", buf.String())
	}

	// Dispatch must now succeed — the reap removed the row that was
	// colliding with every retry.
	execID, err := dispatcher.QueueTask(ctx, task)
	if err != nil {
		t.Fatalf("expected dispatch to succeed after the orphan was reaped, got error: %v", err)
	}
	if execID == "" {
		t.Fatal("expected a non-empty execution ID after the orphan was reaped")
	}

	exec, err := store.GetExecution(execID)
	if err != nil {
		t.Fatalf("failed to get execution: %v", err)
	}
	if exec.TaskID != task.ID {
		t.Errorf("expected task ID %s, got %s", task.ID, exec.TaskID)
	}

	gen, _, found, err := store.LatestClaimGeneration(task.ID, task.ProjectPath)
	if err != nil {
		t.Fatalf("LatestClaimGeneration failed: %v", err)
	}
	if !found || gen != 0 {
		t.Errorf("expected the fresh dispatch to claim generation 0 (proving the orphan row was removed, not just bypassed via generation-bump), got gen=%d found=%v", gen, found)
	}
}

// TestDispatcher_ReapOrphanedClaims_LeavesFreshClaimWedgedForDuplicatePickup
// pins the other side of the same acceptance criteria at the dispatcher
// level: a claim inside the grace window must survive the reap untouched,
// so an in-flight (not-yet-crashed) owner's duplicate-pickup drop path is
// unaffected by GH-5273's reaper.
func TestDispatcher_ReapOrphanedClaims_LeavesFreshClaimWedgedForDuplicatePickup(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	runner := NewRunner()
	config := DefaultDispatcherConfig()
	config.OrphanedClaimGraceWindow = 10 * time.Minute
	dispatcher := NewDispatcher(store, runner, config)

	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	task := &Task{
		ID:          "GH-250",
		Title:       "fresh claim must not be reaped",
		ProjectPath: "/tmp/pilot-console-test-project-fresh",
	}

	claimed, err := store.ClaimExecution(task.ID, task.ProjectPath, 0, "exec-fresh-owner")
	if err != nil || !claimed {
		t.Fatalf("expected to seed the fresh claim, claimed=%v err=%v", claimed, err)
	}

	dispatcher.reapOrphanedClaims()

	gen, execID, found, err := store.LatestClaimGeneration(task.ID, task.ProjectPath)
	if err != nil {
		t.Fatalf("LatestClaimGeneration failed: %v", err)
	}
	if !found || gen != 0 || execID != "exec-fresh-owner" {
		t.Fatalf("expected the fresh claim to survive the reap untouched, got gen=%d execID=%q found=%v", gen, execID, found)
	}
}

// withFixedLocalOffset temporarily replaces the process-wide time.Local with
// a fixed positive UTC offset for the duration of the test, restoring it on
// cleanup. GH-5308: CI and the founder box both run in UTC, so this test's
// UTC-only sibling above can't distinguish a correctly-UTC-normalized reap
// cutoff from a buggy local one — the two formats coincide when the host's
// own zone already is UTC. Forcing a positive offset here reproduces the
// host class the bug was actually found on (a CEST/+0200 laptop).
func withFixedLocalOffset(t *testing.T, offsetHours int) {
	t.Helper()
	orig := time.Local
	time.Local = time.FixedZone("test-fixed-offset", offsetHours*3600)
	t.Cleanup(func() { time.Local = orig })
}

// TestDispatcher_ReapOrphanedClaims_LeavesFreshClaimWedgedForDuplicatePickup_NonUTCHost
// is TestDispatcher_ReapOrphanedClaims_LeavesFreshClaimWedgedForDuplicatePickup
// re-run under a fixed non-UTC time.Local (GH-5308). ReapOrphanedClaims used
// to bind its grace-window cutoff as `time.Now().Add(-graceWindow)` without
// normalizing to UTC; execution_claims.created_at is DB-stamped via DEFAULT
// CURRENT_TIMESTAMP, always UTC text with no offset. On a UTC+ host that
// mismatch makes a claim created moments ago compare as hours old, so it
// gets reaped well inside the 10-minute grace window meant to protect a
// still-live owner from a duplicate dispatch pickup — reproduced here
// deterministically instead of depending on the test runner's own timezone.
func TestDispatcher_ReapOrphanedClaims_LeavesFreshClaimWedgedForDuplicatePickup_NonUTCHost(t *testing.T) {
	withFixedLocalOffset(t, 2)

	store, cleanup := setupTestStore(t)
	defer cleanup()

	runner := NewRunner()
	config := DefaultDispatcherConfig()
	config.OrphanedClaimGraceWindow = 10 * time.Minute
	dispatcher := NewDispatcher(store, runner, config)

	if err := dispatcher.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	defer dispatcher.Stop()

	task := &Task{
		ID:          "GH-250",
		Title:       "fresh claim must not be reaped under a non-UTC host clock",
		ProjectPath: "/tmp/pilot-console-test-project-fresh-nonutc",
	}

	claimed, err := store.ClaimExecution(task.ID, task.ProjectPath, 0, "exec-fresh-owner")
	if err != nil || !claimed {
		t.Fatalf("expected to seed the fresh claim, claimed=%v err=%v", claimed, err)
	}

	dispatcher.reapOrphanedClaims()

	gen, execID, found, err := store.LatestClaimGeneration(task.ID, task.ProjectPath)
	if err != nil {
		t.Fatalf("LatestClaimGeneration failed: %v", err)
	}
	if !found || gen != 0 || execID != "exec-fresh-owner" {
		t.Fatalf("expected the fresh claim to survive the reap untouched under a non-UTC time.Local, got gen=%d execID=%q found=%v", gen, execID, found)
	}
}

// TestParseAutoPreservedSHABranch covers both GH-4517 auto-preserve error
// producers (git_freshness.go's no-op-classification path and runner.go's
// preserveDirtyOrFail dirty-worktree path) plus negative cases — GH-5445.
func TestParseAutoPreservedSHABranch(t *testing.T) {
	tests := []struct {
		name       string
		errStr     string
		wantSHA    string
		wantBranch string
		wantOK     bool
	}{
		{
			name:       "no-op classification producer (git_freshness.go)",
			errStr:     "worktree had uncommitted work at no-op classification — auto-preserved as 0e704c0 on branch pilot/GH-308; needs manual review, not a genuine no-op",
			wantSHA:    "0e704c0",
			wantBranch: "pilot/GH-308",
			wantOK:     true,
		},
		{
			name:       "dirty worktree producer (runner.go preserveDirtyOrFail)",
			errStr:     "worktree had uncommitted work post-retry — auto-preserved as abcdef1 on branch pilot/GH-1234; needs manual review, not a genuine no-op",
			wantSHA:    "abcdef1",
			wantBranch: "pilot/GH-1234",
			wantOK:     true,
		},
		{
			name:   "unrelated failure carries no marker",
			errStr: "task timed out",
			wantOK: false,
		},
		{
			name:   "empty string",
			errStr: "",
			wantOK: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sha, branch, ok := parseAutoPreservedSHABranch(tt.errStr)
			if ok != tt.wantOK {
				t.Fatalf("parseAutoPreservedSHABranch(%q) ok = %v, want %v", tt.errStr, ok, tt.wantOK)
			}
			if !tt.wantOK {
				return
			}
			if sha != tt.wantSHA || branch != tt.wantBranch {
				t.Errorf("parseAutoPreservedSHABranch(%q) = (%q, %q), want (%q, %q)",
					tt.errStr, sha, branch, tt.wantSHA, tt.wantBranch)
			}
		})
	}
}

// TestStalledIssueComment_AutoPreservedNamesSHABranch is the GH-5445
// acceptance test for the escalation comment: when the stalled reason
// carries a GH-4517 auto-preserve error, the comment body surfaceStalledIssue
// posts must name the preserved sha and branch and tell the operator what to
// do next, instead of leaving that only in the daemon log.
func TestStalledIssueComment_AutoPreservedNamesSHABranch(t *testing.T) {
	reason := deterministicFailureReasonPrefix +
		"worktree had uncommitted work at no-op classification — auto-preserved as 0e704c0 on branch pilot/GH-308; needs manual review, not a genuine no-op"

	comment := stalledIssueComment(reason, 308)

	if !strings.Contains(comment, "0e704c0") {
		t.Errorf("expected comment to name the preserved sha 0e704c0, got: %s", comment)
	}
	if !strings.Contains(comment, "pilot/GH-308") {
		t.Errorf("expected comment to name the preserved branch pilot/GH-308, got: %s", comment)
	}
	if !strings.Contains(comment, "fetch the branch") {
		t.Errorf("expected comment to instruct fetching the branch, got: %s", comment)
	}
	if !strings.Contains(comment, "cherry-pick") {
		t.Errorf("expected comment to mention a cherry-pick continuation option, got: %s", comment)
	}
}

// TestStalledIssueComment_NonAutoPreservedOmitsGuidance guards against the
// GH-5445 guidance block firing on ordinary stalled reasons that never
// mention an auto-preserve outcome (e.g. the plain repick-hard-cap path).
func TestStalledIssueComment_NonAutoPreservedOmitsGuidance(t *testing.T) {
	comment := stalledIssueComment("consecutive failed re-picks: 3 (cap=3)", 999)

	if strings.Contains(comment, "Preserved work found") {
		t.Errorf("expected no auto-preserve guidance for a non-auto-preserve reason, got: %s", comment)
	}
}

// TestBuildTaskFromExecution_RecoversAcceptanceCriteria pins GH-5491: the
// executions row carries no acceptance criteria, so buildTaskFromExecution
// must re-extract them from the stored description (the issue body headings
// survive in it). Before the fix the runner always saw an empty list.
func TestBuildTaskFromExecution_RecoversAcceptanceCriteria(t *testing.T) {
	tests := []struct {
		name string
		desc string
		want []string
	}{
		{
			name: "house-style Acceptance section with three bullets",
			desc: "GitHub Issue GH-5491: title\n\n## Context\n\nsome text\n\n## Acceptance\n\n- first item\n- second item\n- third item\n\n## Refs\n\n- #1\n",
			want: []string{"first item", "second item", "third item"},
		},
		{
			name: "Acceptance Criteria checkbox section",
			desc: "GitHub Issue GH-1: t\n\n## Acceptance Criteria\n\n- [ ] a\n- [x] b\n- [ ] c\n",
			want: []string{"a", "b", "c"},
		},
		{
			name: "no acceptance section",
			desc: "GitHub Issue GH-2: t\n\n## Context\n\n- just a bullet\n",
			want: nil,
		},
		{
			name: "empty description",
			desc: "",
			want: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			task := buildTaskFromExecution(&memory.Execution{ID: "e1", TaskID: "GH-1", TaskDescription: tt.desc})
			if len(task.AcceptanceCriteria) != len(tt.want) {
				t.Fatalf("AcceptanceCriteria = %v, want %v", task.AcceptanceCriteria, tt.want)
			}
			for i := range tt.want {
				if task.AcceptanceCriteria[i] != tt.want[i] {
					t.Errorf("criteria[%d] = %q, want %q", i, task.AcceptanceCriteria[i], tt.want[i])
				}
			}
		})
	}
}

// TestProcessQueue_HeldTaskDoesNotStarveRunnableTasks pins GH-5572: a task
// held by the base-presence gate is a wait, not work. Before the fix the
// held row stayed the queue head and processQueue returned after holding it,
// so on every poll it was re-picked and the runnable tasks queued behind it
// were never started (54 minutes on the founder box, 2026-10-01).
func TestProcessQueue_HeldTaskDoesNotStarveRunnableTasks(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	const projectPath = "/project-gh5572-held-starvation"
	const heldID, runnableB, runnableC = "GH-9501", "GH-9502", "GH-9503"

	// Queue order: held A first, then runnable B and C.
	for i, spec := range []struct{ id, desc string }{
		{heldID, "Depends on: #1"},
		{runnableB, "No dependency markers here."},
		{runnableC, "No dependency markers here."},
	} {
		exec := &memory.Execution{
			ID:              "exec-gh5572-" + spec.id,
			TaskID:          spec.id,
			ProjectPath:     projectPath,
			Status:          "queued",
			TaskDescription: spec.desc,
		}
		if err := store.SaveExecution(exec); err != nil {
			t.Fatalf("SaveExecution(%s): %v", spec.id, err)
		}
		if i < 2 {
			time.Sleep(1100 * time.Millisecond) // keep created_at ordering deterministic
		}
	}

	stubFetchIssueState(t, func(_ context.Context, _ *Runner, _ *Task, _ string) (IssueState, error) {
		return IssueState{Closed: false}, nil
	})
	origMergedPR := mergedPRPreflightCheck
	mergedPRPreflightCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
	t.Cleanup(func() { mergedPRPreflightCheck = origMergedPR })

	var mu sync.Mutex
	heldChecks := 0
	stubCheckBasePresence(t, func(_ context.Context, _ *Runner, task *Task, _ string, _ []int, _ []string) (BasePresenceHold, error) {
		if task.ID != heldID {
			t.Errorf("checkBasePresence unexpectedly called for runnable task %q", task.ID)
			return BasePresenceHold{}, nil
		}
		mu.Lock()
		heldChecks++
		mu.Unlock()
		return BasePresenceHold{Held: true, Reason: "referenced issue #1's attached PR is still open (not merged)"}, nil
	})

	backend := &mockFixedBackend{result: &BackendResult{Success: true, Output: "done"}}
	runner := NewRunnerWithBackend(backend)
	runner.skipPreflightChecks = true
	runner.config = &BackendConfig{UseWorktree: boolPtr(false), SkipSelfReview: true}
	worker := NewProjectWorker(projectPath, store, runner, slog.Default())

	// One cycle: A is held, then B and C (runnable) are processed in the same
	// cycle instead of being starved behind A.
	worker.processQueue(context.Background())

	status := func(execID string) string {
		t.Helper()
		got, err := store.GetExecution(execID)
		if err != nil {
			t.Fatalf("GetExecution(%s): %v", execID, err)
		}
		return got.Status
	}

	if got := status("exec-gh5572-" + heldID); got != "queued" {
		t.Errorf("held task status = %q, want it still queued (held)", got)
	}
	for _, id := range []string{runnableB, runnableC} {
		if got := status("exec-gh5572-" + id); got == "queued" || got == "pending" || got == "running" {
			t.Errorf("runnable task %s status = %q, want it processed past the held head", id, got)
		}
	}
	backend.mu.Lock()
	execCount := backend.execCount
	backend.mu.Unlock()
	if execCount != 2 {
		t.Errorf("backend invocations = %d, want 2 (B and C)", execCount)
	}
	// GH-6326: A is checked at the head and once again after each completed
	// run (B, C) — never twice in a row, so no busy loop on the held row.
	mu.Lock()
	if heldChecks != 3 {
		t.Errorf("held task checked %d times in one cycle, want 3 (head, after B, after C)", heldChecks)
	}
	mu.Unlock()

	// Next cycle: B and C are done, so only A remains and it is re-checked.
	worker.processQueue(context.Background())
	mu.Lock()
	if heldChecks != 4 {
		t.Errorf("held task checked %d times after second cycle, want 4 (re-checked every poll)", heldChecks)
	}
	mu.Unlock()
	if got := status("exec-gh5572-" + heldID); got != "queued" {
		t.Errorf("held task status after re-check = %q, want still queued", got)
	}
}

// seedGH6326Queue saves queued rows in the given order, one second apart so the
// created_at ordering is deterministic. Only the first row carries a dependency
// marker; the others have none.
func seedGH6326Queue(t *testing.T, store *memory.Store, projectPath string, taskIDs ...string) {
	t.Helper()
	for i, id := range taskIDs {
		exec := &memory.Execution{
			ID:              "exec-gh6326-" + id,
			TaskID:          id,
			ProjectPath:     projectPath,
			Status:          "queued",
			TaskDescription: "No dependency markers here.",
		}
		if i == 0 {
			exec.TaskDescription = "Depends on: #1"
		}
		if err := store.SaveExecution(exec); err != nil {
			t.Fatalf("SaveExecution(%s): %v", id, err)
		}
		if i < len(taskIDs)-1 {
			time.Sleep(1100 * time.Millisecond)
		}
	}
}

// TestProcessQueue_HeldRowRunsBeforeQueueIsEmpty pins GH-6326: the hold cause
// of A is removed while B runs, so A must be checked again and run between B
// and C, not after the whole queue is empty.
func TestProcessQueue_HeldRowRunsBeforeQueueIsEmpty(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	const projectPath = "/project-gh6326-held-runs-early"
	const heldID, runnableB, runnableC = "GH-9601", "GH-9602", "GH-9603"
	seedGH6326Queue(t, store, projectPath, heldID, runnableB, runnableC)

	stubFetchIssueState(t, func(_ context.Context, _ *Runner, _ *Task, _ string) (IssueState, error) {
		return IssueState{Closed: false}, nil
	})
	origMergedPR := mergedPRPreflightCheck
	mergedPRPreflightCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
	t.Cleanup(func() { mergedPRPreflightCheck = origMergedPR })

	backend := &mockFixedBackend{result: &BackendResult{Success: true, Output: "done"}}

	var mu sync.Mutex
	var cStatusWhenHeldReleased string
	stubCheckBasePresence(t, func(_ context.Context, _ *Runner, task *Task, _ string, _ []int, _ []string) (BasePresenceHold, error) {
		if task.ID != heldID {
			return BasePresenceHold{}, nil
		}
		backend.mu.Lock()
		runs := backend.execCount
		backend.mu.Unlock()
		if runs == 0 {
			return BasePresenceHold{Held: true, Reason: "referenced issue #1's attached PR is still open (not merged)"}, nil
		}
		// The hold cause is gone (B has run): record where C is right now.
		got, err := store.GetExecution("exec-gh6326-" + runnableC)
		if err != nil {
			t.Errorf("GetExecution(C): %v", err)
			return BasePresenceHold{}, nil
		}
		mu.Lock()
		cStatusWhenHeldReleased = got.Status
		mu.Unlock()
		return BasePresenceHold{}, nil
	})

	runner := NewRunnerWithBackend(backend)
	runner.skipPreflightChecks = true
	runner.config = &BackendConfig{UseWorktree: boolPtr(false), SkipSelfReview: true}
	worker := NewProjectWorker(projectPath, store, runner, slog.Default())

	worker.processQueue(context.Background())

	mu.Lock()
	defer mu.Unlock()
	if cStatusWhenHeldReleased != "queued" {
		t.Errorf("task C status when A was released = %q, want %q (A must run before the queue is empty)", cStatusWhenHeldReleased, "queued")
	}
	backend.mu.Lock()
	execCount := backend.execCount
	backend.mu.Unlock()
	if execCount != 3 {
		t.Errorf("backend invocations = %d, want 3 (B, A, C)", execCount)
	}
	got, err := store.GetExecution("exec-gh6326-" + heldID)
	if err != nil {
		t.Fatalf("GetExecution(A): %v", err)
	}
	if got.Status == "queued" || got.Status == "pending" {
		t.Errorf("held task status = %q, want it run once its hold cause was removed", got.Status)
	}
}

// TestProcessQueue_ReplacedHeldRowNotInHeldTaskIDs pins GH-6326: a held row
// that leaves the queue (replaced, finished elsewhere) must not be named in
// the "Held task skipped in favour of runnable task" log line.
func TestProcessQueue_ReplacedHeldRowNotInHeldTaskIDs(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	const projectPath = "/project-gh6326-replaced-held"
	const heldID, supersededB, runnableC = "GH-9611", "GH-9612", "GH-9613"
	seedGH6326Queue(t, store, projectPath, heldID, supersededB, runnableC)

	// B's issue is closed (superseded, a continue path that keeps the held
	// map); while B is examined, A's row is replaced: it leaves the queue.
	stubFetchIssueState(t, func(_ context.Context, _ *Runner, task *Task, _ string) (IssueState, error) {
		if task.ID == supersededB {
			if err := store.MarkExecutionCompleted("exec-gh6326-"+heldID, "", "", 0); err != nil {
				t.Errorf("MarkExecutionCompleted(A): %v", err)
			}
			return IssueState{Closed: true}, nil
		}
		return IssueState{Closed: false}, nil
	})
	origMergedPR := mergedPRPreflightCheck
	mergedPRPreflightCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
	t.Cleanup(func() { mergedPRPreflightCheck = origMergedPR })
	stubCheckBasePresence(t, func(_ context.Context, _ *Runner, task *Task, _ string, _ []int, _ []string) (BasePresenceHold, error) {
		if task.ID == heldID {
			return BasePresenceHold{Held: true, Reason: "referenced issue #1's attached PR is still open (not merged)"}, nil
		}
		return BasePresenceHold{}, nil
	})

	backend := &mockFixedBackend{result: &BackendResult{Success: true, Output: "done"}}
	runner := NewRunnerWithBackend(backend)
	runner.skipPreflightChecks = true
	runner.config = &BackendConfig{UseWorktree: boolPtr(false), SkipSelfReview: true}
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	worker := NewProjectWorker(projectPath, store, runner, logger)

	worker.processQueue(context.Background())

	var sawB bool
	for _, line := range strings.Split(strings.TrimSpace(logBuf.String()), "\n") {
		var rec struct {
			Msg      string   `json:"msg"`
			Runnable string   `json:"runnable_task_id"`
			Held     []string `json:"held_task_ids"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil || rec.Msg != "Held task skipped in favour of runnable task" {
			continue
		}
		switch rec.Runnable {
		case supersededB:
			sawB = true
			if len(rec.Held) != 1 || rec.Held[0] != heldID {
				t.Errorf("held_task_ids at B = %v, want [%s] (A still queued)", rec.Held, heldID)
			}
		case runnableC:
			t.Errorf("held_task_ids at C = %v, want no held line once A left the queue", rec.Held)
		}
	}
	if !sawB {
		t.Error("expected the held-skipped log line when B was picked")
	}
}

// fakeLiveRegistry is a liveExecutionRegistry whose live set is fixed by the test.
type fakeLiveRegistry map[string]bool

func (f fakeLiveRegistry) IsRunning(taskID string) bool { return f[taskID] }

// seedStaleRunningWithCompletedSibling saves a running row plus a genuinely
// completed sibling row for the same task and an on-disk fake worktree dir
// matching PruneOrphanedWorktreeForTask's naming, returning the worktree path.
func seedStaleRunningWithCompletedSibling(t *testing.T, store *memory.Store, taskID, projectPath string, withSibling bool) string {
	t.Helper()
	running := &memory.Execution{ID: "exec-" + taskID + "-running", TaskID: taskID, ProjectPath: projectPath, Status: "running"}
	if err := store.SaveExecution(running); err != nil {
		t.Fatalf("save running row: %v", err)
	}
	if withSibling {
		sibling := &memory.Execution{ID: "exec-" + taskID + "-done", TaskID: taskID, ProjectPath: projectPath, Status: "completed", PRUrl: "https://github.com/qf-studio/pilot/pull/1"}
		if err := store.SaveExecution(sibling); err != nil {
			t.Fatalf("save completed sibling: %v", err)
		}
	}
	wt, err := os.MkdirTemp("", "pilot-worktree-"+taskID+"-")
	if err != nil {
		t.Fatalf("create fake worktree: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(wt) })
	return wt
}

// TestRecoverStaleRunning_SkipsLiveExecution is the GH-5878 regression guard:
// a running row older than the threshold whose task the runner reports as
// live in this process is neither deleted nor marked failed/stalled and its
// worktree is not pruned, even when a completed sibling row exists (the
// GH-5862 incident: an agent-opened PR merged mid-run).
func TestRecoverStaleRunning_SkipsLiveExecution(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	const taskID = "GH-98781"
	const projectPath = "/project-live-exec"
	wt := seedStaleRunningWithCompletedSibling(t, store, taskID, projectPath, true)

	origCheck := staleRunningMergedPRCheck
	staleRunningMergedPRCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
	defer func() { staleRunningMergedPRCheck = origCheck }()

	d := NewDispatcher(store, NewRunner(), &DispatcherConfig{StaleRunningThreshold: 0, StaleQueuedThreshold: 0, StaleRecoveryInterval: time.Hour})
	d.liveness = fakeLiveRegistry{taskID: true}

	if n := d.recoverStaleRunningTasks(); n != 0 {
		t.Errorf("reset count = %d, want 0", n)
	}

	got, err := store.GetExecution("exec-" + taskID + "-running")
	if err != nil {
		t.Fatalf("live running row must not be deleted: %v", err)
	}
	if got.Status != "running" {
		t.Errorf("live row status = %q, want running", got.Status)
	}
	if _, err := os.Stat(wt); err != nil {
		t.Errorf("live execution's worktree must not be pruned: %v", err)
	}
}

// TestRecoverStaleRunning_RealRunnerWiring pins the runner-to-dispatcher
// liveness wiring (GH-5883): the Dispatcher is built through NewDispatcher with
// a real Runner and no fake registry, so dropping the line that installs the
// runner as the liveness registry makes the live row get reaped. The skip line
// must be visible at the daemon's default Info level.
func TestRecoverStaleRunning_RealRunnerWiring(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	const taskID = "GH-98784"
	const projectPath = "/project-real-runner"
	wt := seedStaleRunningWithCompletedSibling(t, store, taskID, projectPath, true)

	origCheck := staleRunningMergedPRCheck
	staleRunningMergedPRCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
	defer func() { staleRunningMergedPRCheck = origCheck }()

	runner := NewRunner()
	d := NewDispatcher(store, runner, &DispatcherConfig{StaleRunningThreshold: 0, StaleQueuedThreshold: 0, StaleRecoveryInterval: time.Hour})
	var logs bytes.Buffer
	d.log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))

	runner.registerExecCancel(taskID, func() {})

	d.recoverStaleRunningTasks()

	if _, err := store.GetExecution("exec-" + taskID + "-running"); err != nil {
		t.Fatalf("live running row must survive the reap: %v", err)
	}
	if _, err := os.Stat(wt); err != nil {
		t.Errorf("live execution's worktree must not be pruned: %v", err)
	}
	if !strings.Contains(logs.String(), "stale-running reap skipped: execution is live in this process, not stale") {
		t.Errorf("skip line not logged at Info; captured log: %q", logs.String())
	}

	runner.unregisterExecCancel(taskID)

	d.recoverStaleRunningTasks()

	if got, err := store.GetExecution("exec-" + taskID + "-running"); err == nil {
		t.Errorf("row must be deleted once the run is no longer live, still has status %q", got.Status)
	}
	if _, err := os.Stat(wt); err == nil {
		t.Errorf("worktree must be pruned once the run is no longer live")
	}
}

// TestRecoverStaleRunning_NotLiveStillReaped pins the unchanged non-live
// paths: a completed sibling deletes the row (and prunes its worktree); with
// no completed row and no live worker the row is marked stalled.
func TestRecoverStaleRunning_NotLiveStillReaped(t *testing.T) {
	origCheck := staleRunningMergedPRCheck
	staleRunningMergedPRCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
	defer func() { staleRunningMergedPRCheck = origCheck }()

	tests := []struct {
		name        string
		taskID      string
		sibling     bool
		wantDeleted bool
	}{
		{name: "completed sibling deletes row", taskID: "GH-98782", sibling: true, wantDeleted: true},
		{name: "no completed row marks stalled", taskID: "GH-98783", sibling: false, wantDeleted: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()
			wt := seedStaleRunningWithCompletedSibling(t, store, tc.taskID, "/project-not-live", tc.sibling)

			d := NewDispatcher(store, NewRunner(), &DispatcherConfig{StaleRunningThreshold: 0, StaleQueuedThreshold: 0, StaleRecoveryInterval: time.Hour})
			d.liveness = fakeLiveRegistry{} // nothing live

			d.recoverStaleRunningTasks()

			got, err := store.GetExecution("exec-" + tc.taskID + "-running")
			if tc.wantDeleted {
				if err == nil {
					t.Errorf("expected row deleted, still has status %q", got.Status)
				}
				if _, statErr := os.Stat(wt); statErr == nil {
					t.Errorf("expected worktree pruned, still exists")
				}
				return
			}
			if err != nil {
				t.Fatalf("GetExecution: %v", err)
			}
			if got.Status != string(ExecStatusStalled) {
				t.Errorf("status = %q, want %q", got.Status, ExecStatusStalled)
			}
		})
	}
}

// TestReapOrphanedClaims_SkipsLiveExecution is the GH-5878 claim-reaper guard:
// a row-less claim whose task is live in this process must survive the reap,
// while the same claim is reaped once the runner no longer holds the task.
func TestReapOrphanedClaims_SkipsLiveExecution(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	config := DefaultDispatcherConfig()
	config.OrphanedClaimGraceWindow = 10 * time.Millisecond
	d := NewDispatcher(store, NewRunner(), config)

	const taskID, projectPath = "GH-98784", "/project-live-claim"
	if claimed, err := store.ClaimExecution(taskID, projectPath, 0, "exec-live-owner"); err != nil || !claimed {
		t.Fatalf("seed claim: claimed=%v err=%v", claimed, err)
	}
	time.Sleep(20 * time.Millisecond)

	d.liveness = fakeLiveRegistry{taskID: true}
	d.reapOrphanedClaims()
	if _, _, found, err := store.LatestClaimGeneration(taskID, projectPath); err != nil || !found {
		t.Fatalf("live execution's claim must not be reaped: found=%v err=%v", found, err)
	}

	d.liveness = fakeLiveRegistry{}
	d.reapOrphanedClaims()
	if _, _, found, err := store.LatestClaimGeneration(taskID, projectPath); err != nil || found {
		t.Errorf("non-live orphan claim should be reaped: found=%v err=%v", found, err)
	}
}

// TestQueueSingleTask_ClaimLostReportsOwnerStatus covers GH-6171: a pickup
// dropped on a lost claim reports the status of the blocking execution row,
// so the caller can tell a queued/running owner from a terminal one.
func TestQueueSingleTask_ClaimLostReportsOwnerStatus(t *testing.T) {
	tests := []struct {
		name   string
		begin  Status
		finish string // optional terminal status written after Begin
		want   string
	}{
		{name: "queued owner", begin: ExecStatusQueued, want: "queued"},
		{name: "running owner", begin: ExecStatusRunning, want: "running"},
		{name: "no_op owner (terminal, never re-armed)", begin: ExecStatusRunning, finish: "no_op", want: "no_op"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()

			taskID, projectPath := "GH-6171-OWNER", "/project-gh-6171"
			ownerID, err := NewExecutionLifecycle(store).Begin(&Task{ID: taskID, ProjectPath: projectPath}, tt.begin, 0)
			if err != nil {
				t.Fatalf("setup: owner Begin failed: %v", err)
			}
			if tt.finish != "" {
				if err := store.UpdateExecutionStatus(ownerID, tt.finish, ""); err != nil {
					t.Fatalf("setup: status update failed: %v", err)
				}
			}

			dispatcher := NewDispatcher(store, NewRunner(), nil)
			out, err := dispatcher.queueSingleTaskOutcome(context.Background(), &Task{ID: taskID, ProjectPath: projectPath})
			if err != nil {
				t.Fatalf("expected a silent drop, got error: %v", err)
			}
			if out.ExecutionID != "" {
				t.Errorf("expected empty ExecutionID on a lost claim, got %q", out.ExecutionID)
			}
			if out.ClaimLostOwnerStatus != tt.want {
				t.Errorf("ClaimLostOwnerStatus = %q, want %q", out.ClaimLostOwnerStatus, tt.want)
			}
		})
	}
}

// orderRecordingBackend records, for each backend call, its start and end
// and the store status of every watched row at the start (GH-6816).
// GH-6821: start and end are recorded under separate locks with a hold of
// orderRecordingHold between them, so a second run that overlaps the first
// records its start before the first records its end — the call order then
// shows the overlap instead of always coming in start/end pairs.
type orderRecordingBackend struct {
	mu          sync.Mutex
	store       *memory.Store
	watch       []string // execution IDs, in queue order
	calls       []string
	starts      map[string]map[string]string // task ID -> execution ID -> status at call start
	inFlight    int
	maxInFlight int
}

// orderRecordingHold is how long each orderRecordingBackend call stays open
// between its start and its end.
const orderRecordingHold = 200 * time.Millisecond

func (b *orderRecordingBackend) Name() string      { return "order-recording" }
func (b *orderRecordingBackend) IsAvailable() bool { return true }
func (b *orderRecordingBackend) Execute(_ context.Context, opts ExecuteOptions) (*BackendResult, error) {
	statuses := make(map[string]string, len(b.watch))
	for _, id := range b.watch {
		if got, err := b.store.GetExecution(id); err == nil {
			statuses[id] = got.Status
		}
	}
	b.mu.Lock()
	b.calls = append(b.calls, "start:"+opts.TaskID)
	b.starts[opts.TaskID] = statuses
	b.inFlight++
	if b.inFlight > b.maxInFlight {
		b.maxInFlight = b.inFlight
	}
	b.mu.Unlock()

	time.Sleep(orderRecordingHold)

	b.mu.Lock()
	b.calls = append(b.calls, "end:"+opts.TaskID)
	b.inFlight--
	b.mu.Unlock()
	return &BackendResult{Success: true, Output: "done"}, nil
}

// TestProcessQueue_RunOneKeepsEventOrder pins GH-6816: with the run part of
// processQueue moved into runOne, two queued rows still run one after the
// other in the same goroutine — row one to its stored end, then row two —
// each ends completed, and the running set is empty afterwards.
func TestProcessQueue_RunOneKeepsEventOrder(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	projectPath := t.TempDir()
	const taskOne, taskTwo = "GH-9681", "GH-9682"
	const execOne, execTwo = "exec-gh6816-" + taskOne, "exec-gh6816-" + taskTwo
	for i, spec := range []struct{ execID, taskID string }{{execOne, taskOne}, {execTwo, taskTwo}} {
		exec := &memory.Execution{
			ID:              spec.execID,
			TaskID:          spec.taskID,
			ProjectPath:     projectPath,
			Status:          "queued",
			TaskDescription: "No dependency markers here.",
		}
		if err := store.SaveExecution(exec); err != nil {
			t.Fatalf("SaveExecution(%s): %v", spec.taskID, err)
		}
		if i == 0 {
			time.Sleep(1100 * time.Millisecond) // keep created_at ordering deterministic
		}
	}

	stubFetchIssueState(t, func(_ context.Context, _ *Runner, _ *Task, _ string) (IssueState, error) {
		return IssueState{Closed: false}, nil
	})
	origMergedPR := mergedPRPreflightCheck
	mergedPRPreflightCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
	t.Cleanup(func() { mergedPRPreflightCheck = origMergedPR })

	backend := &orderRecordingBackend{
		store:  store,
		watch:  []string{execOne, execTwo},
		starts: make(map[string]map[string]string),
	}
	runner := NewRunnerWithBackend(backend)
	runner.skipPreflightChecks = true
	runner.config = &BackendConfig{UseWorktree: boolPtr(false), SkipSelfReview: true}
	worker := NewProjectWorker(projectPath, store, runner, slog.Default())

	worker.processQueue(context.Background())

	backend.mu.Lock()
	calls := append([]string(nil), backend.calls...)
	startOne, startTwo := backend.starts[taskOne], backend.starts[taskTwo]
	backend.mu.Unlock()

	wantCalls := []string{"start:" + taskOne, "end:" + taskOne, "start:" + taskTwo, "end:" + taskTwo}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Fatalf("backend calls = %v, want %v", calls, wantCalls)
	}
	// Row one runs while row two waits in the queue.
	if startOne[execOne] != "running" || startOne[execTwo] != "queued" {
		t.Errorf("statuses at start of row one = %v, want row one running and row two queued", startOne)
	}
	// Row two starts only after row one's result is stored.
	if startTwo[execOne] != "completed" || startTwo[execTwo] != "running" {
		t.Errorf("statuses at start of row two = %v, want row one completed and row two running", startTwo)
	}
	for _, id := range []string{execOne, execTwo} {
		got, err := store.GetExecution(id)
		if err != nil {
			t.Fatalf("GetExecution(%s): %v", id, err)
		}
		if got.Status != "completed" {
			t.Errorf("%s status = %q, want completed (error: %s)", id, got.Status, got.Error)
		}
	}
	if running := worker.running.snapshot(); len(running) != 0 {
		t.Errorf("running set = %v after processQueue, want empty", running)
	}
}

// mutation pin: the call order check passes even when two runs overlap -> this test fails
//
// TestProcessQueue_RunOneRunsDoNotOverlap pins GH-6821: the call order alone
// proves the runs of processQueue never overlap. orderRecordingBackend keeps
// each call open between its start and its end, so a run of row two that
// starts while row one runs records "start:" before row one's "end:". The
// test checks only the call order and the peak of calls in flight — no store
// status — so the order check stands on its own.
func TestProcessQueue_RunOneRunsDoNotOverlap(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	projectPath := t.TempDir()
	const taskOne, taskTwo = "GH-9683", "GH-9684"
	for i, taskID := range []string{taskOne, taskTwo} {
		exec := &memory.Execution{
			ID:              "exec-gh6821-" + taskID,
			TaskID:          taskID,
			ProjectPath:     projectPath,
			Status:          "queued",
			TaskDescription: "No dependency markers here.",
		}
		if err := store.SaveExecution(exec); err != nil {
			t.Fatalf("SaveExecution(%s): %v", taskID, err)
		}
		if i == 0 {
			time.Sleep(1100 * time.Millisecond) // keep created_at ordering deterministic
		}
	}

	stubFetchIssueState(t, func(_ context.Context, _ *Runner, _ *Task, _ string) (IssueState, error) {
		return IssueState{Closed: false}, nil
	})
	origMergedPR := mergedPRPreflightCheck
	mergedPRPreflightCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
	t.Cleanup(func() { mergedPRPreflightCheck = origMergedPR })

	backend := &orderRecordingBackend{store: store, starts: make(map[string]map[string]string)}
	runner := NewRunnerWithBackend(backend)
	runner.skipPreflightChecks = true
	runner.config = &BackendConfig{UseWorktree: boolPtr(false), SkipSelfReview: true}
	worker := NewProjectWorker(projectPath, store, runner, slog.Default())

	worker.processQueue(context.Background())

	backend.mu.Lock()
	calls := append([]string(nil), backend.calls...)
	maxInFlight := backend.maxInFlight
	backend.mu.Unlock()

	wantCalls := []string{"start:" + taskOne, "end:" + taskOne, "start:" + taskTwo, "end:" + taskTwo}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Errorf("backend calls = %v, want %v (one run to its end, then the next)", calls, wantCalls)
	}
	if maxInFlight != 1 {
		t.Errorf("backend calls in flight at once = %d, want 1", maxInFlight)
	}
}

// mutation pin: processQueue forgets held rows and failed transitions after a runOne that returns false -> this test fails
//
// TestProcessQueue_RunOneFalseKeepsHeldRows pins GH-6821: runOne returns false
// on the merged-PR short-circuit and on a billing key that cannot be resolved.
// Neither is a completed run, so processQueue must keep the rows it held this
// cycle: A is held at the head, B ends on a merged PR, C ends on a missing
// billing key, and A is checked exactly once. Clearing the held rows on a
// false return checks A again after B and after C.
func TestProcessQueue_RunOneFalseKeepsHeldRows(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	const projectPath = "/project-gh6821-runone-false"
	const heldID, mergedID, noKeyID = "GH-9685", "GH-9686", "GH-9687"
	const mergedBranch = "pilot/" + mergedID
	const mergedURL = "https://github.com/example/repo/pull/9686"
	for i, spec := range []struct{ id, desc, branch string }{
		{heldID, "Depends on: #1", ""},
		{mergedID, "No dependency markers here.", mergedBranch},
		{noKeyID, "No dependency markers here.", ""},
	} {
		exec := &memory.Execution{
			ID:              "exec-gh6821-" + spec.id,
			TaskID:          spec.id,
			ProjectPath:     projectPath,
			Status:          "queued",
			TaskDescription: spec.desc,
			TaskBranch:      spec.branch,
		}
		if err := store.SaveExecution(exec); err != nil {
			t.Fatalf("SaveExecution(%s): %v", spec.id, err)
		}
		if i < 2 {
			time.Sleep(1100 * time.Millisecond) // keep created_at ordering deterministic
		}
	}

	stubFetchIssueState(t, func(_ context.Context, _ *Runner, _ *Task, _ string) (IssueState, error) {
		return IssueState{Closed: false}, nil
	})
	origMergedPR := mergedPRPreflightCheck
	mergedPRPreflightCheck = func(_ context.Context, _, branch string) (string, error) {
		if branch == mergedBranch {
			return mergedURL, nil
		}
		return "", nil
	}
	t.Cleanup(func() { mergedPRPreflightCheck = origMergedPR })

	var mu sync.Mutex
	heldChecks := 0
	stubCheckBasePresence(t, func(_ context.Context, _ *Runner, task *Task, _ string, _ []int, _ []string) (BasePresenceHold, error) {
		if task.ID != heldID {
			t.Errorf("checkBasePresence unexpectedly called for task %q", task.ID)
			return BasePresenceHold{}, nil
		}
		mu.Lock()
		heldChecks++
		mu.Unlock()
		return BasePresenceHold{Held: true, Reason: "referenced issue #1's attached PR is still open (not merged)"}, nil
	})

	backend := &mockFixedBackend{result: &BackendResult{Success: true, Output: "done"}}
	runner := NewRunnerWithBackend(backend)
	runner.skipPreflightChecks = true
	runner.config = &BackendConfig{UseWorktree: boolPtr(false), SkipSelfReview: true}
	worker := NewProjectWorker(projectPath, store, runner, slog.Default())
	worker.billingCredentialFor = func(_, taskID, _ string) (*BillingCredential, error) {
		if taskID == noKeyID {
			return nil, errors.New("billing key unavailable")
		}
		return nil, nil
	}

	worker.processQueue(context.Background())

	mu.Lock()
	if heldChecks != 1 {
		t.Errorf("held task checked %d times, want 1 (no completed run in this cycle)", heldChecks)
	}
	mu.Unlock()
	backend.mu.Lock()
	execCount := backend.execCount
	backend.mu.Unlock()
	if execCount != 0 {
		t.Errorf("backend invocations = %d, want 0 (both runnable rows end before the backend)", execCount)
	}
	for id, want := range map[string]string{
		heldID:   "queued",
		mergedID: "completed",
		noKeyID:  string(ExecStatusInfra),
	} {
		got, err := store.GetExecution("exec-gh6821-" + id)
		if err != nil {
			t.Fatalf("GetExecution(%s): %v", id, err)
		}
		if got.Status != want {
			t.Errorf("%s status = %q, want %q", id, got.Status, want)
		}
	}
	if running := worker.running.snapshot(); len(running) != 0 {
		t.Errorf("running set = %v after processQueue, want empty", running)
	}
}

// TestProcessQueue_ClaimLostRowIsSkipped pins GH-6823: a row that another
// taker moves to running between the read of the queue and the claim is not
// run by this worker; the claim gives false, the row is skipped like a failed
// transition, and the next queued row runs.
func TestProcessQueue_ClaimLostRowIsSkipped(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	projectPath := t.TempDir()
	const lostID, nextID = "GH-9691", "GH-9692"
	const lostExec, nextExec = "exec-gh6823-" + lostID, "exec-gh6823-" + nextID
	for i, spec := range []struct{ execID, taskID string }{{lostExec, lostID}, {nextExec, nextID}} {
		exec := &memory.Execution{
			ID:              spec.execID,
			TaskID:          spec.taskID,
			ProjectPath:     projectPath,
			Status:          "queued",
			TaskDescription: "No dependency markers here.",
		}
		if err := store.SaveExecution(exec); err != nil {
			t.Fatalf("SaveExecution(%s): %v", spec.taskID, err)
		}
		if i == 0 {
			time.Sleep(1100 * time.Millisecond) // keep created_at ordering deterministic
		}
	}

	// The pickup-time revalidation runs after the read of the queue and before
	// the claim: another taker moves the first row to running there.
	stubFetchIssueState(t, func(_ context.Context, _ *Runner, task *Task, _ string) (IssueState, error) {
		if task.ID == lostID {
			if err := store.UpdateExecutionStatus(lostExec, "running"); err != nil {
				t.Errorf("UpdateExecutionStatus(%s): %v", lostExec, err)
			}
		}
		return IssueState{Closed: false}, nil
	})
	origMergedPR := mergedPRPreflightCheck
	mergedPRPreflightCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
	t.Cleanup(func() { mergedPRPreflightCheck = origMergedPR })

	backend := &orderRecordingBackend{store: store, starts: make(map[string]map[string]string)}
	runner := NewRunnerWithBackend(backend)
	runner.skipPreflightChecks = true
	runner.config = &BackendConfig{UseWorktree: boolPtr(false), SkipSelfReview: true}
	worker := NewProjectWorker(projectPath, store, runner, slog.Default())

	worker.processQueue(context.Background())

	backend.mu.Lock()
	calls := append([]string(nil), backend.calls...)
	backend.mu.Unlock()
	wantCalls := []string{"start:" + nextID, "end:" + nextID}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Errorf("backend calls = %v, want %v (only the next row runs)", calls, wantCalls)
	}
	for id, want := range map[string]string{lostExec: "running", nextExec: "completed"} {
		got, err := store.GetExecution(id)
		if err != nil {
			t.Fatalf("GetExecution(%s): %v", id, err)
		}
		if got.Status != want {
			t.Errorf("%s status = %q, want %q (error: %s)", id, got.Status, want, got.Error)
		}
	}
	if has, err := store.HasExecutionEventStage(lostExec, memory.StageRunning); err != nil {
		t.Fatalf("HasExecutionEventStage(%s): %v", lostExec, err)
	} else if has {
		t.Error("lost row got a running event from this worker")
	}
	if running := worker.running.snapshot(); len(running) != 0 {
		t.Errorf("running set = %v after processQueue, want empty", running)
	}
}

// mutation pin: processQueue clears its held rows and failed transitions also when runOne returns false -> this test fails
//
// TestProcessQueue_EarlyReturnOfRunOneKeepsHeldRows pins the gap the review of
// PR #6820 found (GH-6823): the loop forgets its held rows and failed
// transitions only after runOne returns true. A is held at the head and B
// ends early in runOne on its already merged PR, so A is checked exactly once
// in this call of processQueue.
func TestProcessQueue_EarlyReturnOfRunOneKeepsHeldRows(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	const projectPath = "/project-gh6823-early-return"
	const heldID, mergedID = "GH-9693", "GH-9694"
	const mergedBranch = "pilot/" + mergedID
	const mergedURL = "https://github.com/example/repo/pull/9694"
	for i, spec := range []struct{ id, desc, branch string }{
		{heldID, "Depends on: #1", ""},
		{mergedID, "No dependency markers here.", mergedBranch},
	} {
		exec := &memory.Execution{
			ID:              "exec-gh6823-" + spec.id,
			TaskID:          spec.id,
			ProjectPath:     projectPath,
			Status:          "queued",
			TaskDescription: spec.desc,
			TaskBranch:      spec.branch,
		}
		if err := store.SaveExecution(exec); err != nil {
			t.Fatalf("SaveExecution(%s): %v", spec.id, err)
		}
		if i == 0 {
			time.Sleep(1100 * time.Millisecond) // keep created_at ordering deterministic
		}
	}

	stubFetchIssueState(t, func(_ context.Context, _ *Runner, _ *Task, _ string) (IssueState, error) {
		return IssueState{Closed: false}, nil
	})
	origMergedPR := mergedPRPreflightCheck
	mergedPRPreflightCheck = func(_ context.Context, _, branch string) (string, error) {
		if branch == mergedBranch {
			return mergedURL, nil
		}
		return "", nil
	}
	t.Cleanup(func() { mergedPRPreflightCheck = origMergedPR })

	var mu sync.Mutex
	heldChecks := 0
	stubCheckBasePresence(t, func(_ context.Context, _ *Runner, task *Task, _ string, _ []int, _ []string) (BasePresenceHold, error) {
		if task.ID != heldID {
			t.Errorf("checkBasePresence unexpectedly called for task %q", task.ID)
			return BasePresenceHold{}, nil
		}
		mu.Lock()
		heldChecks++
		mu.Unlock()
		return BasePresenceHold{Held: true, Reason: "referenced issue #1's attached PR is still open (not merged)"}, nil
	})

	backend := &mockFixedBackend{result: &BackendResult{Success: true, Output: "done"}}
	runner := NewRunnerWithBackend(backend)
	runner.skipPreflightChecks = true
	runner.config = &BackendConfig{UseWorktree: boolPtr(false), SkipSelfReview: true}
	worker := NewProjectWorker(projectPath, store, runner, slog.Default())

	worker.processQueue(context.Background())

	mu.Lock()
	if heldChecks != 1 {
		t.Errorf("held task checked %d times, want 1 (runOne ended early, no completed run)", heldChecks)
	}
	mu.Unlock()
	backend.mu.Lock()
	execCount := backend.execCount
	backend.mu.Unlock()
	if execCount != 0 {
		t.Errorf("backend invocations = %d, want 0 (the merged row ends before the backend)", execCount)
	}
	for id, want := range map[string]string{heldID: "queued", mergedID: "completed"} {
		got, err := store.GetExecution("exec-gh6823-" + id)
		if err != nil {
			t.Fatalf("GetExecution(%s): %v", id, err)
		}
		if got.Status != want {
			t.Errorf("%s status = %q, want %q", id, got.Status, want)
		}
	}
	if running := worker.running.snapshot(); len(running) != 0 {
		t.Errorf("running set = %v after processQueue, want empty", running)
	}
}

// maxRunsOf creates the worker of each path through ensureWorker and returns
// the run limit of each, read from the worker and from GetWorkerStatus
// (GH-6824). The dispatcher is not started: ensureWorker alone builds the
// worker.
func maxRunsOf(t *testing.T, fn func(projectPath string) int, paths ...string) map[string]int {
	t.Helper()
	store, cleanup := setupTestStore(t)
	defer cleanup()

	d := NewDispatcher(store, NewRunner(), nil)
	defer d.Stop()
	if fn != nil {
		d.SetMaxConcurrentRunsFn(fn)
	}

	got := make(map[string]int, len(paths))
	for _, p := range paths {
		d.ensureWorker(p)
		d.mu.RLock()
		w := d.workers[p]
		d.mu.RUnlock()
		if w == nil {
			t.Fatalf("no worker for %s after ensureWorker", p)
		}
		got[p] = w.runLimit()
	}
	for p, st := range d.GetWorkerStatus() {
		if st.MaxRuns != got[p] {
			t.Errorf("GetWorkerStatus()[%s].MaxRuns = %d, want %d (runLimit)", p, st.MaxRuns, got[p])
		}
	}
	return got
}

func TestDispatcher_MaxRunsDefaultIsOne(t *testing.T) {
	got := maxRunsOf(t, nil, "/tmp/gh6824-default")
	if got["/tmp/gh6824-default"] != 1 {
		t.Errorf("runLimit with no function = %d, want 1", got["/tmp/gh6824-default"])
	}
}

func TestDispatcher_MaxRunsFromFn(t *testing.T) {
	const two, one = "/tmp/gh6824-two", "/tmp/gh6824-one"
	got := maxRunsOf(t, func(p string) int {
		if p == two {
			return 2
		}
		return 1
	}, two, one)
	if got[two] != 2 {
		t.Errorf("runLimit(%s) = %d, want 2", two, got[two])
	}
	if got[one] != 1 {
		t.Errorf("runLimit(%s) = %d, want 1", one, got[one])
	}
}

func TestDispatcher_MaxRunsIsClamped(t *testing.T) {
	values := map[string]int{"/tmp/gh6824-zero": 0, "/tmp/gh6824-neg": -3, "/tmp/gh6824-seven": 7}
	want := map[string]int{"/tmp/gh6824-zero": 1, "/tmp/gh6824-neg": 1, "/tmp/gh6824-seven": 3}
	got := maxRunsOf(t, func(p string) int { return values[p] }, "/tmp/gh6824-zero", "/tmp/gh6824-neg", "/tmp/gh6824-seven")
	for p, w := range want {
		if got[p] != w {
			t.Errorf("runLimit(%s) with fn = %d: got %d, want %d", p, values[p], got[p], w)
		}
	}
}

// TestClampRunLimit pins the bounds of a run limit: 1..3 since GH-6941.
func TestClampRunLimit(t *testing.T) {
	tests := []struct {
		in, want int
	}{
		{in: -3, want: 1},
		{in: 0, want: 1},
		{in: 1, want: 1},
		{in: 2, want: 2},
		{in: 3, want: 3},
		{in: 4, want: 3},
		{in: 7, want: 3},
	}
	for _, tt := range tests {
		if got := clampRunLimit(tt.in); got != tt.want {
			t.Errorf("clampRunLimit(%d) = %d, want %d", tt.in, got, tt.want)
		}
	}
}

// gatedBackend holds each call until the test releases the task ID of the
// call (GH-6835). It records the starts and ends, and the largest number of
// calls in progress at the same time. A call for panicTaskID panics at once.
type gatedBackend struct {
	mu          sync.Mutex
	starts      []string
	ends        []string
	inFlight    int
	maxInFlight int
	release     map[string]chan struct{}
	panicTaskID string
	started     chan string
}

func newGatedBackend(taskIDs ...string) *gatedBackend {
	b := &gatedBackend{
		release: make(map[string]chan struct{}, len(taskIDs)),
		started: make(chan string, len(taskIDs)+1),
	}
	for _, id := range taskIDs {
		b.release[id] = make(chan struct{})
	}
	return b
}

func (b *gatedBackend) Name() string      { return "gated" }
func (b *gatedBackend) IsAvailable() bool { return true }
func (b *gatedBackend) Execute(ctx context.Context, opts ExecuteOptions) (*BackendResult, error) {
	b.mu.Lock()
	b.starts = append(b.starts, opts.TaskID)
	b.inFlight++
	b.maxInFlight = max(b.maxInFlight, b.inFlight)
	gate := b.release[opts.TaskID]
	b.mu.Unlock()
	b.started <- opts.TaskID

	defer func() {
		b.mu.Lock()
		b.inFlight--
		b.ends = append(b.ends, opts.TaskID)
		b.mu.Unlock()
	}()
	if opts.TaskID == b.panicTaskID {
		panic("gated backend: panic for " + opts.TaskID)
	}
	select {
	case <-gate:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return &BackendResult{Success: true, Output: "gated success"}, nil
}

// open releases the call of taskID.
func (b *gatedBackend) open(taskID string) { close(b.release[taskID]) }

// snapshot returns a copy of the starts and ends and the largest number of
// calls in progress at the same time.
func (b *gatedBackend) snapshot() (starts, ends []string, maxInFlight int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.starts), slices.Clone(b.ends), b.maxInFlight
}

// waitStart waits for the next backend call to start and returns its task ID.
func (b *gatedBackend) waitStart(t *testing.T) string {
	t.Helper()
	select {
	case id := <-b.started:
		return id
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for a backend call to start")
		return ""
	}
}

// noStart fails the test when a backend call starts within a short window.
func (b *gatedBackend) noStart(t *testing.T, why string) {
	t.Helper()
	select {
	case id := <-b.started:
		t.Fatalf("backend call for %s started; %s", id, why)
	case <-time.After(300 * time.Millisecond):
	}
}

// parallelQueue seeds one queued row per entry of rows (oldest first) and
// returns a worker for their project with the given run limit (GH-6835),
// bounded by clampRunLimit as ensureWorker bounds it (GH-6941). Each row gets
// the execution ID "exec-<task ID>".
func parallelQueue(t *testing.T, limit int, backend Backend, rows ...*memory.Execution) (*ProjectWorker, *memory.Store) {
	t.Helper()
	store, cleanup := setupTestStore(t)
	t.Cleanup(cleanup)

	projectPath := t.TempDir()
	base := time.Now().Add(-time.Hour)
	for i, row := range rows {
		row.ID = "exec-" + row.TaskID
		row.ProjectPath = projectPath
		row.Status = "queued"
		row.CreatedAt = base.Add(time.Duration(i) * time.Second)
		if err := store.SaveExecution(row); err != nil {
			t.Fatalf("SaveExecution(%s): %v", row.TaskID, err)
		}
	}

	stubFetchIssueState(t, func(_ context.Context, _ *Runner, _ *Task, _ string) (IssueState, error) {
		return IssueState{Closed: false}, nil
	})
	origMergedPR := mergedPRPreflightCheck
	mergedPRPreflightCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
	t.Cleanup(func() { mergedPRPreflightCheck = origMergedPR })

	runner := NewRunnerWithBackend(backend)
	runner.skipPreflightChecks = true
	// GH-7131: worktree isolation on, as the production default: a run with
	// a task branch gets its own worktree, so two runs never create a branch
	// in the one clone at the same time. A row with no task branch runs in
	// the clone as before.
	runner.config = &BackendConfig{UseWorktree: boolPtr(true), SkipSelfReview: true}
	worker := NewProjectWorker(projectPath, store, runner, slog.Default())
	worker.maxRuns = clampRunLimit(limit)
	return worker, store
}

// startProcessQueue runs processQueue in a goroutine; the channel closes when
// it returns.
func startProcessQueue(worker *ProjectWorker) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		worker.processQueue(context.Background())
	}()
	return done
}

func waitReturn(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("processQueue did not return")
	}
}

func assertNotReturned(t *testing.T, done <-chan struct{}, why string) {
	t.Helper()
	select {
	case <-done:
		t.Fatalf("processQueue returned; %s", why)
	case <-time.After(300 * time.Millisecond):
	}
}

func assertExecStatus(t *testing.T, store *memory.Store, execID, want string) {
	t.Helper()
	got, err := store.GetExecution(execID)
	if err != nil {
		t.Fatalf("GetExecution(%s): %v", execID, err)
	}
	if got.Status != want {
		t.Errorf("%s status = %q, want %q (error: %s)", execID, got.Status, want, got.Error)
	}
}

// TestProcessQueue_LimitOneStaysSerial pins GH-6835: with the limit 1 two
// rows that could run together still run one after the other.
func TestProcessQueue_LimitOneStaysSerial(t *testing.T) {
	const a, b = "GH-9701", "GH-9702"
	backend := newGatedBackend(a, b)
	worker, store := parallelQueue(t, 1, backend, safeRunRow(a, "internal/alpha"), safeRunRow(b, "internal/beta"))

	done := startProcessQueue(worker)
	if got := backend.waitStart(t); got != a {
		t.Fatalf("first call = %s, want %s", got, a)
	}
	backend.noStart(t, "with the limit 1 the second row must wait for the first")
	backend.open(a)
	if got := backend.waitStart(t); got != b {
		t.Fatalf("second call = %s, want %s", got, b)
	}
	backend.open(b)
	waitReturn(t, done)

	starts, ends, maxInFlight := backend.snapshot()
	if maxInFlight != 1 {
		t.Errorf("max calls in progress = %d, want 1", maxInFlight)
	}
	if want := []string{a, b}; !reflect.DeepEqual(starts, want) || !reflect.DeepEqual(ends, want) {
		t.Errorf("starts = %v, ends = %v, want both %v", starts, ends, want)
	}
	assertExecStatus(t, store, "exec-"+a, "completed")
	assertExecStatus(t, store, "exec-"+b, "completed")
}

// TestProcessQueue_TwoSlots_RunsTwoAtTheSameTime pins GH-6835: with the
// limit 2 two rows that can run together are in progress at the same time.
func TestProcessQueue_TwoSlots_RunsTwoAtTheSameTime(t *testing.T) {
	const a, b = "GH-9711", "GH-9712"
	backend := newGatedBackend(a, b)
	worker, store := parallelQueue(t, 2, backend, safeRunRow(a, "internal/alpha"), safeRunRow(b, "internal/beta"))

	done := startProcessQueue(worker)
	first, second := backend.waitStart(t), backend.waitStart(t)
	if got := []string{first, second}; !slices.Contains(got, a) || !slices.Contains(got, b) {
		t.Fatalf("calls in progress = %v, want %s and %s", got, a, b)
	}
	if running := worker.running.snapshot(); len(running) != 2 {
		t.Errorf("running set = %v, want two IDs", running)
	}
	backend.open(a)
	backend.open(b)
	waitReturn(t, done)

	if _, _, maxInFlight := backend.snapshot(); maxInFlight != 2 {
		t.Errorf("max calls in progress = %d, want 2", maxInFlight)
	}
	assertExecStatus(t, store, "exec-"+a, "completed")
	assertExecStatus(t, store, "exec-"+b, "completed")
	if running := worker.running.snapshot(); len(running) != 0 {
		t.Errorf("running set = %v after processQueue, want empty", running)
	}
}

// TestProcessQueue_TwoSlots_ConflictingRowWaits pins GH-6835: a row that
// conflictsWithRunning refuses stays queued while the first runs, and starts
// in the same processQueue call once the first ended.
func TestProcessQueue_TwoSlots_ConflictingRowWaits(t *testing.T) {
	const a, b = "GH-9721", "GH-9722"
	backend := newGatedBackend(a, b)
	// Both texts name internal/alpha: a scope conflict.
	worker, store := parallelQueue(t, 2, backend, safeRunRow(a, "internal/alpha"), safeRunRow(b, "internal/alpha"))

	done := startProcessQueue(worker)
	if got := backend.waitStart(t); got != a {
		t.Fatalf("first call = %s, want %s", got, a)
	}
	backend.noStart(t, "the second row conflicts with the run in flight")
	assertExecStatus(t, store, "exec-"+b, "queued")

	backend.open(a)
	if got := backend.waitStart(t); got != b {
		t.Fatalf("second call = %s, want %s", got, b)
	}
	backend.open(b)
	waitReturn(t, done)

	starts, ends, maxInFlight := backend.snapshot()
	if maxInFlight != 1 {
		t.Errorf("max calls in progress = %d, want 1", maxInFlight)
	}
	if want := []string{a, b}; !reflect.DeepEqual(starts, want) || !reflect.DeepEqual(ends, want) {
		t.Errorf("starts = %v, ends = %v, want both %v", starts, ends, want)
	}
	assertExecStatus(t, store, "exec-"+a, "completed")
	assertExecStatus(t, store, "exec-"+b, "completed")
}

// TestProcessQueue_TwoSlots_ThirdRowStartsWhenASlotIsFree pins GH-6835:
// three rows that can run together never have more than two calls in
// progress, the third starts when a slot is free, and each runs once.
func TestProcessQueue_TwoSlots_ThirdRowStartsWhenASlotIsFree(t *testing.T) {
	const a, b, c = "GH-9731", "GH-9732", "GH-9733"
	backend := newGatedBackend(a, b, c)
	worker, store := parallelQueue(t, 2, backend,
		safeRunRow(a, "internal/alpha"), safeRunRow(b, "internal/beta"), safeRunRow(c, "internal/gamma"))

	done := startProcessQueue(worker)
	first, second := backend.waitStart(t), backend.waitStart(t)
	if got := []string{first, second}; !slices.Contains(got, a) || !slices.Contains(got, b) {
		t.Fatalf("first two calls = %v, want %s and %s", got, a, b)
	}
	backend.noStart(t, "both slots are taken")
	assertExecStatus(t, store, "exec-"+c, "queued")

	backend.open(a)
	if got := backend.waitStart(t); got != c {
		t.Fatalf("third call = %s, want %s", got, c)
	}
	backend.open(b)
	backend.open(c)
	waitReturn(t, done)

	starts, _, maxInFlight := backend.snapshot()
	if maxInFlight != 2 {
		t.Errorf("max calls in progress = %d, want 2", maxInFlight)
	}
	slices.Sort(starts)
	if want := []string{a, b, c}; !reflect.DeepEqual(starts, want) {
		t.Errorf("starts = %v, want each of %v once", starts, want)
	}
	for _, id := range []string{a, b, c} {
		assertExecStatus(t, store, "exec-"+id, "completed")
	}
}

// TestProcessQueue_TwoSlots_ReturnsOnlyWhenNoRunIsInFlight pins GH-6835:
// after the stop signal processQueue starts no run and returns only after
// both runs in flight ended.
func TestProcessQueue_TwoSlots_ReturnsOnlyWhenNoRunIsInFlight(t *testing.T) {
	const a, b, c = "GH-9741", "GH-9742", "GH-9743"
	backend := newGatedBackend(a, b, c)
	worker, store := parallelQueue(t, 2, backend,
		safeRunRow(a, "internal/alpha"), safeRunRow(b, "internal/beta"), safeRunRow(c, "internal/gamma"))

	done := startProcessQueue(worker)
	backend.waitStart(t)
	backend.waitStart(t)

	worker.Stop()
	assertNotReturned(t, done, "two runs are in flight")
	backend.open(a)
	assertNotReturned(t, done, "a run is in flight")
	backend.open(b)
	waitReturn(t, done)

	if starts, _, _ := backend.snapshot(); len(starts) != 2 {
		t.Errorf("starts = %v, want only the two started before the stop", starts)
	}
	assertExecStatus(t, store, "exec-"+a, "completed")
	assertExecStatus(t, store, "exec-"+b, "completed")
	assertExecStatus(t, store, "exec-"+c, "queued")
}

// TestProcessQueue_TwoSlots_AdmissionPauseBlocksTheSecondStart pins GH-6835:
// the admission pause is checked before the second start too, and
// processQueue waits for the run in flight before it returns.
func TestProcessQueue_TwoSlots_AdmissionPauseBlocksTheSecondStart(t *testing.T) {
	const a, b = "GH-9751", "GH-9752"
	backend := newGatedBackend(a, b)
	worker, store := parallelQueue(t, 2, backend, safeRunRow(a, "internal/alpha"), safeRunRow(b, "internal/beta"))

	// The pause is set during the pickup of the first row, after the check
	// for that row: the first run starts, the second must not.
	paused := &atomic.Bool{}
	worker.setAdmissionPaused(paused)
	stubFetchIssueState(t, func(_ context.Context, _ *Runner, task *Task, _ string) (IssueState, error) {
		if task.ID == a {
			paused.Store(true)
		}
		return IssueState{Closed: false}, nil
	})

	done := startProcessQueue(worker)
	if got := backend.waitStart(t); got != a {
		t.Fatalf("first call = %s, want %s", got, a)
	}
	backend.noStart(t, "admission is paused")
	assertNotReturned(t, done, "a run is in flight")
	assertExecStatus(t, store, "exec-"+b, "queued")

	backend.open(a)
	waitReturn(t, done)

	assertExecStatus(t, store, "exec-"+a, "completed")
	assertExecStatus(t, store, "exec-"+b, "queued")
	if starts, _, _ := backend.snapshot(); !reflect.DeepEqual(starts, []string{a}) {
		t.Errorf("starts = %v, want only %s", starts, a)
	}
}

// TestProcessQueue_TwoSlots_PanicFreesTheSlot pins GH-6835: a panic of a run
// does not end the process; the ticket leaves the running set and its slot
// is free for the next row. The second row conflicts with the first, so it
// can start only once the panicked run gave its slot back.
func TestProcessQueue_TwoSlots_PanicFreesTheSlot(t *testing.T) {
	const a, b = "GH-9761", "GH-9762"
	backend := newGatedBackend(a, b)
	backend.panicTaskID = a
	worker, store := parallelQueue(t, 2, backend, safeRunRow(a, "internal/alpha"), safeRunRow(b, "internal/alpha"))

	done := startProcessQueue(worker)
	if got := backend.waitStart(t); got != a {
		t.Fatalf("first call = %s, want %s", got, a)
	}
	if got := backend.waitStart(t); got != b {
		t.Fatalf("second call = %s, want %s", got, b)
	}
	pollUntil(t, 5*time.Second, "the panicked task to leave the running set", func() bool {
		return !slices.Contains(worker.running.snapshot(), a)
	})
	backend.open(b)
	waitReturn(t, done)

	// The panicked row stays running for the stale-row recovery.
	assertExecStatus(t, store, "exec-"+a, "running")
	assertExecStatus(t, store, "exec-"+b, "completed")
	if running := worker.running.snapshot(); len(running) != 0 {
		t.Errorf("running set = %v after processQueue, want empty", running)
	}

	// GH-6841: the worker survived the panic and stays registered, yet the
	// stale-running reap must take the panicked row. A running row of the
	// same project that did not panic is still left to the live worker.
	const other = "GH-9763"
	if err := store.SaveExecution(&memory.Execution{
		ID: "exec-" + other, TaskID: other, ProjectPath: worker.projectPath, Status: "running",
	}); err != nil {
		t.Fatalf("SaveExecution(%s): %v", other, err)
	}
	stubBootPRChecks(t)
	dispatcher := NewDispatcher(store, worker.runner, &DispatcherConfig{
		StaleRunningThreshold: 0,
		StaleQueuedThreshold:  0,
		StaleRecoveryInterval: time.Hour,
	})
	dispatcher.mu.Lock()
	dispatcher.workers[worker.projectPath] = worker
	dispatcher.mu.Unlock()

	if n := dispatcher.recoverStaleRunningTasks(); n != 1 {
		t.Errorf("recoverStaleRunningTasks reset %d rows, want 1", n)
	}
	assertExecStatus(t, store, "exec-"+a, "stalled")
	assertExecStatus(t, store, "exec-"+other, "running")
}

// TestProcessQueue_TwoSlots_FreeRowBehindAConflictStarts pins GH-6843: a row
// that can run beside the run in flight starts even when rows that conflict
// with that run sit before it in the queue; the conflicting rows wait and
// run after the first ended, and each row runs once. With one conflicting
// row the rows in flight in the row limit already reach the free row (a row
// in flight is no longer queued); the case with two needs the rows left for
// a conflict in the limit.
func TestProcessQueue_TwoSlots_FreeRowBehindAConflictStarts(t *testing.T) {
	tests := []struct {
		name      string
		conflicts []string // task IDs whose text names internal/alpha, as A
	}{
		{name: "one conflicting row", conflicts: []string{"GH-9771"}},
		{name: "two conflicting rows", conflicts: []string{"GH-9781", "GH-9782"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			const a, c = "GH-9770", "GH-9779"
			ids := append(append([]string{a}, tt.conflicts...), c)
			backend := newGatedBackend(ids...)
			rows := []*memory.Execution{branchedRunRow(a, "internal/alpha")}
			for _, id := range tt.conflicts {
				rows = append(rows, branchedRunRow(id, "internal/alpha"))
			}
			rows = append(rows, branchedRunRow(c, "internal/beta"))
			worker, store := parallelQueue(t, 2, backend, rows...)
			initMainBranchRepo(t, worker.projectPath)

			done := startProcessQueue(worker)
			// Each run has its own goroutine, so the two calls reach the
			// backend in either order (GH-6854).
			first, second := backend.waitStart(t), backend.waitStart(t)
			if got := []string{first, second}; !slices.Contains(got, a) || !slices.Contains(got, c) {
				t.Fatalf("first two calls = %v, want %s and %s: %s can run beside %s", got, a, c, c, a)
			}
			backend.noStart(t, "the rows left conflict with the run in flight")
			for _, id := range tt.conflicts {
				assertExecStatus(t, store, "exec-"+id, "queued")
			}

			backend.open(a)
			for range tt.conflicts {
				got := backend.waitStart(t)
				if !slices.Contains(tt.conflicts, got) {
					t.Fatalf("call after %s ended = %s, want one of %v", a, got, tt.conflicts)
				}
				backend.open(got)
			}
			backend.open(c)
			waitReturn(t, done)

			starts, _, maxInFlight := backend.snapshot()
			if maxInFlight != 2 {
				t.Errorf("max calls in progress = %d, want 2", maxInFlight)
			}
			slices.Sort(starts)
			want := slices.Clone(ids)
			slices.Sort(want)
			if !reflect.DeepEqual(starts, want) {
				t.Errorf("starts = %v, want each of %v once", starts, want)
			}
			for _, id := range ids {
				assertExecStatus(t, store, "exec-"+id, "completed")
			}
			assertCloneOnMain(t, worker.projectPath)
		})
	}
}

// TestProcessQueue_ThreeSlots_RunsThreeAtTheSameTime pins GH-6941: with the
// limit 3 three rows that can run together are in progress at the same time.
func TestProcessQueue_ThreeSlots_RunsThreeAtTheSameTime(t *testing.T) {
	const a, b, c = "GH-9911", "GH-9912", "GH-9913"
	backend := newGatedBackend(a, b, c)
	worker, store := parallelQueue(t, 3, backend,
		safeRunRow(a, "internal/alpha"), safeRunRow(b, "internal/beta"), safeRunRow(c, "internal/gamma"))

	done := startProcessQueue(worker)
	got := []string{backend.waitStart(t), backend.waitStart(t), backend.waitStart(t)}
	slices.Sort(got)
	if want := []string{a, b, c}; !reflect.DeepEqual(got, want) {
		t.Fatalf("calls in progress = %v, want %v", got, want)
	}
	if running := worker.running.snapshot(); len(running) != 3 {
		t.Errorf("running set = %v, want three IDs", running)
	}
	backend.open(a)
	backend.open(b)
	backend.open(c)
	waitReturn(t, done)

	if _, _, maxInFlight := backend.snapshot(); maxInFlight != 3 {
		t.Errorf("max calls in progress = %d, want 3", maxInFlight)
	}
	for _, id := range []string{a, b, c} {
		assertExecStatus(t, store, "exec-"+id, "completed")
	}
	if running := worker.running.snapshot(); len(running) != 0 {
		t.Errorf("running set = %v after processQueue, want empty", running)
	}
}

// TestProcessQueue_ThreeSlots_FourthRowWaitsForAFreeSlot pins GH-6941: four
// rows that can run together never have more than three calls in progress,
// the fourth starts when a slot is free, and each runs once.
func TestProcessQueue_ThreeSlots_FourthRowWaitsForAFreeSlot(t *testing.T) {
	const a, b, c, d = "GH-9921", "GH-9922", "GH-9923", "GH-9924"
	backend := newGatedBackend(a, b, c, d)
	worker, store := parallelQueue(t, 3, backend,
		safeRunRow(a, "internal/alpha"), safeRunRow(b, "internal/beta"),
		safeRunRow(c, "internal/gamma"), safeRunRow(d, "internal/delta"))

	done := startProcessQueue(worker)
	first := []string{backend.waitStart(t), backend.waitStart(t), backend.waitStart(t)}
	slices.Sort(first)
	if want := []string{a, b, c}; !reflect.DeepEqual(first, want) {
		t.Fatalf("first three calls = %v, want %v", first, want)
	}
	backend.noStart(t, "all three slots are taken")
	assertExecStatus(t, store, "exec-"+d, "queued")

	backend.open(a)
	if got := backend.waitStart(t); got != d {
		t.Fatalf("fourth call = %s, want %s", got, d)
	}
	backend.open(b)
	backend.open(c)
	backend.open(d)
	waitReturn(t, done)

	starts, _, maxInFlight := backend.snapshot()
	if maxInFlight != 3 {
		t.Errorf("max calls in progress = %d, want 3", maxInFlight)
	}
	slices.Sort(starts)
	if want := []string{a, b, c, d}; !reflect.DeepEqual(starts, want) {
		t.Errorf("starts = %v, want each of %v once", starts, want)
	}
	for _, id := range []string{a, b, c, d} {
		assertExecStatus(t, store, "exec-"+id, "completed")
	}
}

// TestProcessQueue_ThreeSlots_RowThatConflictsWithOneOfTwoRunsWaits pins
// GH-6941: with two runs in flight and a free slot, a row that shares a
// directory with the second run stays queued; it starts once that run ended.
func TestProcessQueue_ThreeSlots_RowThatConflictsWithOneOfTwoRunsWaits(t *testing.T) {
	const a, b, c = "GH-9931", "GH-9932", "GH-9933"
	backend := newGatedBackend(a, b, c)
	// C names internal/beta, as B: a scope conflict with the second run only.
	worker, store := parallelQueue(t, 3, backend,
		safeRunRow(a, "internal/alpha"), safeRunRow(b, "internal/beta"), safeRunRow(c, "internal/beta"))

	done := startProcessQueue(worker)
	first, second := backend.waitStart(t), backend.waitStart(t)
	if got := []string{first, second}; !slices.Contains(got, a) || !slices.Contains(got, b) {
		t.Fatalf("first two calls = %v, want %s and %s", got, a, b)
	}
	backend.noStart(t, "the third row conflicts with the second run in flight")
	assertExecStatus(t, store, "exec-"+c, "queued")

	backend.open(b)
	if got := backend.waitStart(t); got != c {
		t.Fatalf("third call = %s, want %s", got, c)
	}
	backend.open(a)
	backend.open(c)
	waitReturn(t, done)

	starts, _, maxInFlight := backend.snapshot()
	if maxInFlight != 2 {
		t.Errorf("max calls in progress = %d, want 2", maxInFlight)
	}
	slices.Sort(starts)
	if want := []string{a, b, c}; !reflect.DeepEqual(starts, want) {
		t.Errorf("starts = %v, want each of %v once", starts, want)
	}
	for _, id := range []string{a, b, c} {
		assertExecStatus(t, store, "exec-"+id, "completed")
	}
}

// twoRunBackend holds each call until the test sends the result text of its
// task ID (GH-6843): "" ends the call with success, any other text with a
// failure of that text. It does not watch ctx, so a call ends only when the
// test releases it, also after a cancel.
type twoRunBackend struct {
	mu      sync.Mutex
	gate    map[string]chan string
	ends    []string
	started chan string
}

func newTwoRunBackend(taskIDs ...string) *twoRunBackend {
	b := &twoRunBackend{
		gate:    make(map[string]chan string, len(taskIDs)),
		started: make(chan string, len(taskIDs)+1),
	}
	for _, id := range taskIDs {
		b.gate[id] = make(chan string, 1)
	}
	return b
}

func (b *twoRunBackend) Name() string      { return "two-run" }
func (b *twoRunBackend) IsAvailable() bool { return true }
func (b *twoRunBackend) Execute(_ context.Context, opts ExecuteOptions) (*BackendResult, error) {
	b.mu.Lock()
	gate := b.gate[opts.TaskID]
	b.mu.Unlock()
	b.started <- opts.TaskID

	msg := <-gate
	b.mu.Lock()
	b.ends = append(b.ends, opts.TaskID)
	b.mu.Unlock()
	if msg == "" {
		return &BackendResult{Success: true, Output: "two-run success"}, nil
	}
	return &BackendResult{Success: false, Error: msg}, nil
}

// finish ends the call of taskID with msg.
func (b *twoRunBackend) finish(taskID, msg string) { b.gate[taskID] <- msg }

// endsSnapshot returns a copy of the task IDs whose calls ended.
func (b *twoRunBackend) endsSnapshot() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.ends)
}

func (b *twoRunBackend) waitStart(t *testing.T) string {
	t.Helper()
	select {
	case id := <-b.started:
		return id
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for a backend call to start")
		return ""
	}
}

// noStart fails the test when a backend call starts within a short window.
func (b *twoRunBackend) noStart(t *testing.T, why string) {
	t.Helper()
	select {
	case id := <-b.started:
		t.Fatalf("backend call for %s started; %s", id, why)
	case <-time.After(300 * time.Millisecond):
	}
}

// startTwoRunDispatcher starts a Dispatcher whose limit function gives 2 for
// every project and returns it with a project path (GH-6843). The issue
// state and merged-PR probes are stubbed off. The dispatcher stops at the
// end of the test; Stop may run before that too.
func startTwoRunDispatcher(t *testing.T, backend Backend, clock pauseClock) (*Dispatcher, string) {
	t.Helper()
	store, cleanup := setupTestStore(t)
	t.Cleanup(cleanup)

	stubFetchIssueState(t, func(_ context.Context, _ *Runner, _ *Task, _ string) (IssueState, error) {
		return IssueState{Closed: false}, nil
	})
	origMergedPR := mergedPRPreflightCheck
	mergedPRPreflightCheck = func(_ context.Context, _, _ string) (string, error) { return "", nil }
	t.Cleanup(func() { mergedPRPreflightCheck = origMergedPR })

	runner := NewRunnerWithBackend(backend)
	runner.skipPreflightChecks = true
	// GH-7131: worktree isolation on, as the production default: a run with
	// a task branch gets its own worktree, so two runs never create a branch
	// in the one clone at the same time. A row with no task branch runs in
	// the clone as before.
	runner.config = &BackendConfig{UseWorktree: boolPtr(true), SkipSelfReview: true}

	d := NewDispatcher(store, runner, nil)
	d.SetMaxConcurrentRunsFn(func(string) int { return 2 })
	if clock != nil {
		d.clock = clock
	}
	if err := d.Start(context.Background()); err != nil {
		t.Fatalf("failed to start dispatcher: %v", err)
	}
	// Registered after the store cleanup, so it runs before it.
	t.Cleanup(d.Stop)

	projectPath := t.TempDir()
	initMainBranchRepo(t, projectPath)
	return d, projectPath
}

// initMainBranchRepo makes dir a git repository with one commit on main and
// a local bare remote origin, in a second temporary directory, with main
// pushed: the runner creates the worktree and branch pilot/<task ID> of a row
// from origin/main (GH-6843, GH-7131).
func initMainBranchRepo(t *testing.T, dir string) {
	t.Helper()
	remote := t.TempDir()
	for _, step := range []struct {
		dir  string
		args []string
	}{
		{remote, []string{"init", "-q", "--bare", "-b", "main"}},
		{dir, []string{"init", "-q", "-b", "main"}},
		{dir, []string{"-c", "user.email=test@example.com", "-c", "user.name=test", "commit", "-q", "--allow-empty", "-m", "initial"}},
		{dir, []string{"remote", "add", "origin", remote}},
		{dir, []string{"push", "-q", "-u", "origin", "main"}},
	} {
		cmd := exec.Command("git", step.args...)
		cmd.Dir = step.dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", step.args, err, out)
		}
	}
}

// assertCloneOnMain fails the test when the clone at projectPath is not on
// main: with worktree isolation a run works in its own worktree and never
// moves the clone to its task branch (GH-7131).
func assertCloneOnMain(t *testing.T, projectPath string) {
	t.Helper()
	cmd := exec.Command("git", "rev-parse", "--abbrev-ref", "HEAD")
	cmd.Dir = projectPath
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git rev-parse --abbrev-ref HEAD: %v\n%s", err, out)
	}
	if got := strings.TrimSpace(string(out)); got != "main" {
		t.Errorf("clone %s is on %q, want main", projectPath, got)
	}
}

// queueTwoRunTask queues taskID through QueueTask as production makes the
// row: its default branch pilot/<task ID>, the no-decompose label, the source
// github, and a text that names dir. It returns the execution ID.
func queueTwoRunTask(t *testing.T, d *Dispatcher, projectPath, taskID, dir string) string {
	t.Helper()
	execID, err := d.QueueTask(context.Background(), &Task{
		ID:            taskID,
		Title:         "feat: change " + dir,
		Description:   "Edit " + dir + "/file.go only.",
		ProjectPath:   projectPath,
		Branch:        "pilot/" + taskID,
		SourceAdapter: "github",
		Labels:        []string{"pilot", NoDecomposeLabel},
	})
	if err != nil {
		t.Fatalf("QueueTask(%s): %v", taskID, err)
	}
	if execID == "" {
		t.Fatalf("QueueTask(%s) returned no execution ID", taskID)
	}
	return execID
}

// startTwoRuns queues a and b with texts that name different directories and
// waits until both backend calls are in progress. It returns their
// execution IDs.
func startTwoRuns(t *testing.T, d *Dispatcher, backend *twoRunBackend, projectPath, a, b string) (string, string) {
	t.Helper()
	execA := queueTwoRunTask(t, d, projectPath, a, "internal/alpha")
	if got := backend.waitStart(t); got != a {
		t.Fatalf("first call = %s, want %s", got, a)
	}
	execB := queueTwoRunTask(t, d, projectPath, b, "internal/beta")
	if got := backend.waitStart(t); got != b {
		t.Fatalf("second call = %s, want %s", got, b)
	}
	return execA, execB
}

func sortedRunningTaskIDs(d *Dispatcher) []string {
	ids := d.GetRunningTaskIDs()
	slices.Sort(ids)
	return ids
}

// TestDispatcher_TwoRuns_StopWaitsForBoth pins GH-6843: Stop returns only
// after both runs of a worker with the limit 2 ended.
func TestDispatcher_TwoRuns_StopWaitsForBoth(t *testing.T) {
	const a, b = "GH-9801", "GH-9802"
	backend := newTwoRunBackend(a, b)
	d, projectPath := startTwoRunDispatcher(t, backend, nil)
	execA, execB := startTwoRuns(t, d, backend, projectPath, a, b)

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		d.Stop()
	}()
	assertNotStopped := func(why string) {
		t.Helper()
		select {
		case <-stopped:
			t.Fatalf("Stop returned; %s", why)
		case <-time.After(300 * time.Millisecond):
		}
	}

	assertNotStopped("two runs are in flight")
	backend.finish(a, "")
	assertNotStopped("a run is in flight")
	backend.finish(b, "")
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("Stop did not return after both runs ended")
	}

	ends := backend.endsSnapshot()
	slices.Sort(ends)
	if want := []string{a, b}; !reflect.DeepEqual(ends, want) {
		t.Errorf("ended calls when Stop returned = %v, want %v", ends, want)
	}
	for _, id := range []string{execA, execB} {
		if exec, err := d.store.GetExecution(id); err != nil {
			t.Fatalf("GetExecution(%s): %v", id, err)
		} else if !isTerminalExecutionStatus(exec.Status) {
			t.Errorf("%s status = %q when Stop returned, want a terminal status", id, exec.Status)
		}
	}
	if ids := d.GetRunningTaskIDs(); len(ids) != 0 {
		t.Errorf("GetRunningTaskIDs() = %v after Stop, want none", ids)
	}
	assertCloneOnMain(t, projectPath)
}

// TestDispatcher_TwoRuns_GetRunningTaskIDsGivesBothThenOneThenNone pins
// GH-6843: the signal the upgrade drain polls gives both tickets while both
// run, the second after the first ended, and none after both ended.
func TestDispatcher_TwoRuns_GetRunningTaskIDsGivesBothThenOneThenNone(t *testing.T) {
	const a, b = "GH-9811", "GH-9812"
	backend := newTwoRunBackend(a, b)
	d, projectPath := startTwoRunDispatcher(t, backend, nil)
	execA, execB := startTwoRuns(t, d, backend, projectPath, a, b)

	if got, want := sortedRunningTaskIDs(d), []string{a, b}; !reflect.DeepEqual(got, want) {
		t.Fatalf("GetRunningTaskIDs() while both run = %v, want %v", got, want)
	}

	backend.finish(a, "")
	waitForExecStatus(t, d.store, execA, "completed", 5*time.Second)
	pollUntil(t, 5*time.Second, "GetRunningTaskIDs to give only "+b, func() bool {
		return reflect.DeepEqual(d.GetRunningTaskIDs(), []string{b})
	})

	backend.finish(b, "")
	waitForExecStatus(t, d.store, execB, "completed", 5*time.Second)
	pollUntil(t, 5*time.Second, "GetRunningTaskIDs to give none", func() bool {
		return len(d.GetRunningTaskIDs()) == 0
	})
}

// TestDispatcher_TwoRuns_AdmissionPauseBlocksTheSecondStartAndKeepsTheFirst
// pins GH-6843: with one run in flight the admission pause (each pause and
// resume function) holds the start of a second run that could run beside it;
// the run in flight goes on and ends; the second starts on the last resume.
func TestDispatcher_TwoRuns_AdmissionPauseBlocksTheSecondStartAndKeepsTheFirst(t *testing.T) {
	const a, b = "GH-9821", "GH-9822"
	const owner = "self-upgrade"
	backend := newTwoRunBackend(a, b)
	d, projectPath := startTwoRunDispatcher(t, backend, nil)

	execA := queueTwoRunTask(t, d, projectPath, a, "internal/alpha")
	if got := backend.waitStart(t); got != a {
		t.Fatalf("first call = %s, want %s", got, a)
	}

	d.PauseAdmission()
	d.PauseAdmissionFor(owner)
	execB := queueTwoRunTask(t, d, projectPath, b, "internal/beta")
	backend.noStart(t, "admission is paused")
	assertExecStatus(t, d.store, execB, "queued")
	assertExecStatus(t, d.store, execA, "running")
	if got := d.GetRunningTaskIDs(); !reflect.DeepEqual(got, []string{a}) {
		t.Errorf("GetRunningTaskIDs() = %v, want [%s]: the run in flight goes on", got, a)
	}

	// One owner resumes; the other still holds the pause.
	d.ResumeAdmissionFor(owner)
	backend.noStart(t, "admission is still paused by the default owner")

	backend.finish(a, "")
	waitForExecStatus(t, d.store, execA, "completed", 5*time.Second)
	backend.noStart(t, "admission is paused after the run in flight ended")
	assertExecStatus(t, d.store, execB, "queued")

	d.ResumeAdmission()
	if got := backend.waitStart(t); got != b {
		t.Fatalf("call after the resume = %s, want %s", got, b)
	}
	backend.finish(b, "")
	waitForExecStatus(t, d.store, execB, "completed", 5*time.Second)
}

// TestDispatcher_TwoRuns_QueuedOrRunningCountAndStatus pins GH-6843:
// QueuedOrRunningCount and GetWorkerStatus count both runs of a worker with
// the limit 2 and the row that waits for a slot.
func TestDispatcher_TwoRuns_QueuedOrRunningCountAndStatus(t *testing.T) {
	const a, b, c = "GH-9831", "GH-9832", "GH-9833"
	backend := newTwoRunBackend(a, b, c)
	d, projectPath := startTwoRunDispatcher(t, backend, nil)
	startTwoRuns(t, d, backend, projectPath, a, b)
	execC := queueTwoRunTask(t, d, projectPath, c, "internal/gamma")
	backend.noStart(t, "both slots are taken")

	if got := d.QueuedOrRunningCount(projectPath); got != 3 {
		t.Errorf("QueuedOrRunningCount = %d, want 3 (two running, one queued)", got)
	}
	st, ok := d.GetWorkerStatus()[projectPath]
	if !ok {
		t.Fatalf("GetWorkerStatus has no worker for %s", projectPath)
	}
	if !st.IsProcessing || st.CurrentTaskID != a || !reflect.DeepEqual(st.RunningTaskIDs, []string{a, b}) ||
		st.QueuedCount != 1 || st.MaxRuns != 2 {
		t.Errorf("status = %+v, want processing, current %s, running [%s %s], queued 1, max runs 2", st, a, a, b)
	}

	backend.finish(a, "")
	if got := backend.waitStart(t); got != c {
		t.Fatalf("call after %s ended = %s, want %s", a, got, c)
	}
	pollUntil(t, 5*time.Second, "the status to give the runs of "+b+" and "+c, func() bool {
		st := d.GetWorkerStatus()[projectPath]
		return st.CurrentTaskID == b && reflect.DeepEqual(st.RunningTaskIDs, []string{b, c}) && st.QueuedCount == 0
	})
	if got := d.QueuedOrRunningCount(projectPath); got != 2 {
		t.Errorf("QueuedOrRunningCount = %d, want 2 (two running)", got)
	}

	backend.finish(b, "")
	backend.finish(c, "")
	waitForExecStatus(t, d.store, execC, "completed", 5*time.Second)
	pollUntil(t, 5*time.Second, "QueuedOrRunningCount to reach 0", func() bool {
		return d.QueuedOrRunningCount(projectPath) == 0
	})
}

// TestDispatcher_TwoRuns_TwoRateLimitSignalsArmOnePause pins GH-6843: two
// runs of one worker that end rate_limited close together arm the usage-limit
// pause once (one timer, one alert) and release it once; the row waiting for
// a slot starts only after the release.
func TestDispatcher_TwoRuns_TwoRateLimitSignalsArmOnePause(t *testing.T) {
	const a, b, c = "GH-9841", "GH-9842", "GH-9843"
	const limitText = "You've hit your limit · resets 2pm (UTC)"
	backend := newTwoRunBackend(a, b, c)
	clock := newFakePauseClock(usageLimitTestNow)
	d, projectPath := startTwoRunDispatcher(t, backend, clock)
	alertSink := &usageLimitAlerts{}
	d.runner.SetAlertProcessor(alertSink)

	execA, execB := startTwoRuns(t, d, backend, projectPath, a, b)
	execC := queueTwoRunTask(t, d, projectPath, c, "internal/gamma")
	backend.noStart(t, "both slots are taken")

	backend.finish(a, limitText)
	backend.finish(b, limitText)
	waitForExecStatus(t, d.store, execA, "rate_limited", 5*time.Second)
	waitForExecStatus(t, d.store, execB, "rate_limited", 5*time.Second)

	st := d.AdmissionStatus()
	wantResume := time.Date(2026, 10, 26, 14, 5, 0, 0, time.UTC) // reset + RetryBuffer
	if !st.Paused || !reflect.DeepEqual(st.Owners, []string{AdmissionPauseOwnerUsageLimit}) || !st.UsageLimitResumesAt.Equal(wantResume) {
		t.Fatalf("status = %+v, want paused by [%s] until %v", st, AdmissionPauseOwnerUsageLimit, wantResume)
	}
	if got := alertSink.pauseEvents(); len(got) != 1 {
		t.Errorf("usage_limit_pause alerts = %d, want 1", len(got))
	}
	clock.mu.Lock()
	timers := len(clock.timers)
	clock.mu.Unlock()
	if timers != 1 {
		t.Errorf("resume timers armed = %d, want 1", timers)
	}
	backend.noStart(t, "admission is paused by the usage limit")
	assertExecStatus(t, d.store, execC, "queued")

	clock.Advance(4*time.Hour + 5*time.Minute)
	if d.IsAdmissionPaused() {
		t.Fatal("admission still paused at reset + RetryBuffer")
	}
	clock.mu.Lock()
	fired := 0
	for _, tm := range clock.timers {
		if tm.fired {
			fired++
		}
	}
	clock.mu.Unlock()
	if fired != 1 {
		t.Errorf("resume timers fired = %d, want 1", fired)
	}

	if got := backend.waitStart(t); got != c {
		t.Fatalf("call after the release = %s, want %s", got, c)
	}
	backend.finish(c, "")
	waitForExecStatus(t, d.store, execC, "completed", 5*time.Second)
	if st := d.AdmissionStatus(); st.Paused || !st.UsageLimitResumesAt.IsZero() {
		t.Errorf("status after the release = %+v, want cleared", st)
	}
}

// TestDispatcher_IdenticalFailureStreak_GateTimeoutIsNotCounted pins GH-6889:
// two prior failures with the same quality gate time-limit text form no
// identical-failure streak (a loaded host, not the code), while two prior
// failures with the same "exited with code 1" text still do.
func TestDispatcher_IdenticalFailureStreak_GateTimeoutIsNotCounted(t *testing.T) {
	tests := []struct {
		name       string
		errText    string
		wantStreak bool
	}{
		{
			name:       "gate time limit",
			errText:    "quality gates failed after 2 auto-retries\n\n- gate `test`: `make test-changed` timed out after 10m0s (time limit of the gate: not a code failure)",
			wantStreak: false,
		},
		{
			name:       "gate exit code 1",
			errText:    "quality gates failed after 2 auto-retries\n\n- gate `test`: `make test-changed` exited with code 1",
			wantStreak: true,
		},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()
			dispatcher := NewDispatcher(store, NewRunner(), nil)
			task := &Task{ID: fmt.Sprintf("GH-6889-%d", i), ProjectPath: "/project-6889", Title: "gate time limit"}

			lifecycle := NewExecutionLifecycle(store)
			for gen := 0; gen < consecutiveIdenticalFailureThreshold; gen++ {
				execID, err := lifecycle.Begin(task, ExecStatusRunning, gen)
				if err != nil {
					t.Fatalf("Begin gen%d: %v", gen, err)
				}
				if err := store.UpdateExecutionStatus(execID, "failed", tt.errText); err != nil {
					t.Fatalf("mark gen%d failed: %v", gen, err)
				}
			}

			streak, _ := dispatcher.priorClaimsHadIdenticalFailureStreak(task.ID, task.ProjectPath)
			if streak != tt.wantStreak {
				t.Errorf("streak = %v, want %v", streak, tt.wantStreak)
			}
			if got := isGateTimeoutFailure(tt.errText); got == tt.wantStreak {
				t.Errorf("isGateTimeoutFailure = %v for %q", got, tt.errText)
			}
		})
	}
}

// TestDispatcher_GateEnvironmentStopsAtFirstFailure pins GH-6924: one failed
// row whose quality gate cannot run in this environment stops the ticket as a
// deterministic failure at the next pick, and the reason and the issue
// comment name the gate command, the matched line and the repair. An ordinary
// gate failure and a gate time-limit failure (GH-6889) are picked again.
func TestDispatcher_GateEnvironmentStopsAtFirstFailure(t *testing.T) {
	envLine := "- gate `build`: `make build` cannot run in this environment (make: bun: Permission denied): not a code failure"
	tests := []struct {
		name         string
		priorError   string
		wantRePicked bool
	}{
		{
			name: "gate cannot run in this environment",
			priorError: "quality gates could not run in this environment (not a code failure)\n\n" + envLine +
				"\n- gate `lint`: `make lint` exited with code 1\n\n<details>\n<summary>build gate output</summary>\n\n```\nmake: bun: Permission denied\n```\n\n</details>",
			wantRePicked: false,
		},
		{
			name:         "ordinary gate failure",
			priorError:   "quality gates failed after 2 auto-retries\n\n- gate `test`: `make test` exited with code 2\n\n<details>\nopen /tmp/x: Permission denied\n</details>",
			wantRePicked: true,
		},
		{
			name:         "gate time limit",
			priorError:   "quality gates failed after 2 auto-retries\n\n- gate `test`: `make test-changed` timed out after 10m0s (time limit of the gate: not a code failure)",
			wantRePicked: true,
		},
	}
	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store, cleanup := setupTestStore(t)
			defer cleanup()

			task := &Task{ID: fmt.Sprintf("GH-6924-%d", i), ProjectPath: "/project-6924", Title: "gate environment"}
			runner := NewRunner()
			processor := &fakeAlertProcessor{}
			runner.SetAlertProcessor(processor)
			dispatcher := NewDispatcher(store, runner, nil)

			execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
			if err != nil {
				t.Fatalf("setup Begin: %v", err)
			}
			if err := store.UpdateExecutionStatus(execID, "failed", tt.priorError); err != nil {
				t.Fatalf("mark gen0 failed: %v", err)
			}

			if got := isGateEnvironmentFailure(tt.priorError); got == tt.wantRePicked {
				t.Errorf("isGateEnvironmentFailure = %v", got)
			}

			freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath, Title: task.Title}
			retryExecID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
			if err != nil {
				t.Fatalf("beginWithGenerationRetry: %v", err)
			}
			if tt.wantRePicked {
				if retryExecID == "" {
					t.Fatal("expected a re-pick with a fresh execID, got none")
				}
				if len(processor.events) != 0 {
					t.Errorf("expected no alert, got %+v", processor.events)
				}
				return
			}
			if retryExecID != "" {
				t.Fatalf("expected no re-pick, got fresh execID %q", retryExecID)
			}
			stalled, err := store.GetExecution(execID)
			if err != nil {
				t.Fatalf("GetExecution: %v", err)
			}
			if stalled.Status != "stalled" {
				t.Errorf("status = %q, want stalled", stalled.Status)
			}
			for _, w := range []string{deterministicFailureReasonPrefix, "`make build`", "make: bun: Permission denied", gateEnvironmentRepairHint} {
				if !strings.Contains(stalled.Error, w) {
					t.Errorf("reason missing %q:\n%s", w, stalled.Error)
				}
			}
			if strings.Contains(stalled.Error, "<details>") {
				t.Errorf("reason should hold the gate lines, not the gate output:\n%s", stalled.Error)
			}
			if len(processor.events) != 1 || processor.events[0].Metadata["reason"] != "deterministic_failure_stalled" {
				t.Errorf("alerts = %+v, want one deterministic_failure_stalled", processor.events)
			}
			comment := stalledIssueComment(stalled.Error, 6924)
			for _, w := range []string{"first failure", "`make build`", "make: bun: Permission denied", gateEnvironmentRepairHint, "gh issue edit 6924"} {
				if !strings.Contains(comment, w) {
					t.Errorf("comment missing %q:\n%s", w, comment)
				}
			}
			if strings.Contains(comment, "repick hard cap") {
				t.Errorf("comment should not name the repick hard cap:\n%s", comment)
			}
		})
	}
}

// TestDispatcher_GateEnvironmentAdoptionReasonHasRepair pins GH-6929: a gate
// environment failure whose text is also a deterministic failure (the GH-5709
// adoption text of an auto-preserved commit) gets the gate lines and the
// repair sentence in its stop reason, and keeps the preserved sha and branch.
// mutation pin: the stop reason drops gateEnvironmentRepairHint for a deterministic gate environment failure -> this test fails
func TestDispatcher_GateEnvironmentAdoptionReasonHasRepair(t *testing.T) {
	envLine := "- gate `build`: `make build` cannot run in this environment (make: bun: Permission denied): not a code failure"
	_, gateFullErr := formatQualityGateFailure("quality gates could not run in this environment (not a code failure)",
		&QualityOutcome{GateDetails: []QualityGateDetail{{Name: "build", Command: "make build", ExitCode: 2,
			EnvironmentFailure: true, EnvironmentCause: "make: bun: Permission denied",
			Output: "make: bun: Permission denied"}}})
	adoption := &preservedAdoption{sha: "abc1234def5678", branch: "pilot/GH-6929", stage: "before no-commit retry"}
	priorError := adoption.failureText(gateFullErr)
	if !IsDeterministicFailure(priorError) || !isGateEnvironmentFailure(priorError) {
		t.Fatalf("setup: deterministic=%v environment=%v", IsDeterministicFailure(priorError), isGateEnvironmentFailure(priorError))
	}

	store, cleanup := setupTestStore(t)
	defer cleanup()
	task := &Task{ID: "GH-6929-ADOPT", ProjectPath: "/project-6929", Title: "gate environment on adoption"}
	runner := NewRunner()
	processor := &fakeAlertProcessor{}
	runner.SetAlertProcessor(processor)
	dispatcher := NewDispatcher(store, runner, nil)

	execID, err := NewExecutionLifecycle(store).Begin(task, ExecStatusRunning)
	if err != nil {
		t.Fatalf("setup Begin: %v", err)
	}
	if err := store.UpdateExecutionStatus(execID, "failed", priorError); err != nil {
		t.Fatalf("mark gen0 failed: %v", err)
	}
	freshTask := &Task{ID: task.ID, ProjectPath: task.ProjectPath, Title: task.Title}
	retryExecID, err := dispatcher.beginWithGenerationRetry(freshTask, ExecStatusQueued)
	if err != nil {
		t.Fatalf("beginWithGenerationRetry: %v", err)
	}
	if retryExecID != "" {
		t.Fatalf("expected no re-pick, got fresh execID %q", retryExecID)
	}
	stalled, err := store.GetExecution(execID)
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	for _, w := range []string{deterministicFailureReasonPrefix, envLine, gateEnvironmentRepairHint, "auto-preserved as abc1234 on branch pilot/GH-6929;"} {
		if !strings.Contains(stalled.Error, w) {
			t.Errorf("reason missing %q:\n%s", w, stalled.Error)
		}
	}
	if strings.Contains(stalled.Error, "<details>") {
		t.Errorf("reason should hold the gate lines, not the gate output:\n%s", stalled.Error)
	}
	comment := stalledIssueComment(stalled.Error, 6929)
	for _, w := range []string{"first failure", gateEnvironmentRepairHint, "**Preserved work found**", "`abc1234` on branch `pilot/GH-6929`"} {
		if !strings.Contains(comment, w) {
			t.Errorf("comment missing %q:\n%s", w, comment)
		}
	}
}

// TestDispatcher_AdmissionOwnerReturnValues pins GH-7112: PauseAdmissionFor
// reports a new owner and ResumeAdmissionFor a held owner; a resume of an
// owner that held no pause writes no log line and signals no worker.
func TestDispatcher_AdmissionOwnerReturnValues(t *testing.T) {
	const owner = AdmissionPauseOwnerOperator
	d := NewDispatcher(nil, nil, nil)
	var logs bytes.Buffer
	d.log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	w := &ProjectWorker{signal: make(chan struct{}, 1)}
	d.workers["/tmp/pilot-gh7112-project"] = w

	steps := []struct {
		name       string
		call       func() bool
		want       bool
		wantPaused bool
		wantSignal bool
		wantLog    string // "" means the step writes no log line
	}{
		{name: "pause new", call: func() bool { return d.PauseAdmissionFor(owner) }, want: true, wantPaused: true, wantLog: "dispatcher admission paused"},
		{name: "pause again", call: func() bool { return d.PauseAdmissionFor(owner) }, want: false, wantPaused: true},
		{name: "resume held", call: func() bool { return d.ResumeAdmissionFor(owner) }, want: true, wantSignal: true, wantLog: "dispatcher admission resumed"},
		{name: "resume not held", call: func() bool { return d.ResumeAdmissionFor(owner) }, want: false},
	}
	for _, st := range steps {
		logs.Reset()
		if got := st.call(); got != st.want {
			t.Fatalf("%s: result = %v, want %v", st.name, got, st.want)
		}
		if got := d.IsAdmissionPaused(); got != st.wantPaused {
			t.Fatalf("%s: IsAdmissionPaused = %v, want %v", st.name, got, st.wantPaused)
		}
		signaled := false
		select {
		case <-w.signal:
			signaled = true
		default:
		}
		if signaled != st.wantSignal {
			t.Fatalf("%s: worker signaled = %v, want %v", st.name, signaled, st.wantSignal)
		}
		got := strings.TrimSpace(logs.String())
		if st.wantLog == "" && got != "" || !strings.Contains(got, st.wantLog) {
			t.Fatalf("%s: log = %q, want %q", st.name, got, st.wantLog)
		}
	}
}
