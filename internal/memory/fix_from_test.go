package memory

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

// fixFromSHA is a 40-character head commit of the pull request a fix ticket names.
const fixFromSHA = "4c1e5f0a9b8d7c6e5f4a3b2c1d0e9f8a7b6c5d4e"

// TestExecutionFixFrom_RoundTrip pins GH-6959: the pull request and the head
// commit of a fix ticket are saved with the execution row and come back from
// each reader that returns an Execution; a row with neither reads 0 and "".
func TestExecutionFixFrom_RoundTrip(t *testing.T) {
	readers := []struct {
		name string
		read func(t *testing.T, s *Store, id string) *Execution
	}{
		{"GetExecution", func(t *testing.T, s *Store, id string) *Execution {
			e, err := s.GetExecution(id)
			if err != nil {
				t.Fatalf("GetExecution(%s): %v", id, err)
			}
			return e
		}},
		{"GetQueuedTasksForProject", func(t *testing.T, s *Store, id string) *Execution {
			got, err := s.GetQueuedTasksForProject("/p", 10)
			if err != nil {
				t.Fatalf("GetQueuedTasksForProject: %v", err)
			}
			for _, e := range got {
				if e.ID == id {
					return e
				}
			}
			t.Fatalf("GetQueuedTasksForProject: row %s missing", id)
			return nil
		}},
	}
	rows := []struct {
		name       string
		fromPR     int
		fixFromSHA string
	}{
		{"fix ticket", 6953, fixFromSHA},
		{"plain task", 0, ""},
	}
	for _, rd := range readers {
		for _, r := range rows {
			t.Run(rd.name+"/"+r.name, func(t *testing.T) {
				store, cleanup := newTestStore(t)
				defer cleanup()

				exec := &Execution{ID: "x-1", TaskID: "GH-6954", ProjectPath: "/p", Status: "queued",
					CreatedAt: time.Now(), FromPR: r.fromPR, FixFromSHA: r.fixFromSHA}
				if err := store.SaveExecution(exec); err != nil {
					t.Fatalf("SaveExecution: %v", err)
				}
				got := rd.read(t, store, exec.ID)
				if got.FromPR != r.fromPR || got.FixFromSHA != r.fixFromSHA {
					t.Errorf("(FromPR %d, FixFromSHA %q), want (%d, %q)",
						got.FromPR, got.FixFromSHA, r.fromPR, r.fixFromSHA)
				}
			})
		}
	}
}

// TestExecutionFixFrom_LegacyDatabase pins GH-6959: a database made before the
// from_pr and fix_from_sha columns gets them on open, and its old rows read
// back with 0 and "" and no error.
func TestExecutionFixFrom_LegacyDatabase(t *testing.T) {
	dir := t.TempDir()

	// A pre-GH-6959 database: executions with the original columns only.
	db, err := sql.Open("sqlite", filepath.Join(dir, "pilot.db"))
	if err != nil {
		t.Fatalf("open legacy db: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE executions (
		id TEXT PRIMARY KEY,
		task_id TEXT NOT NULL,
		project_path TEXT NOT NULL,
		status TEXT NOT NULL,
		output TEXT,
		error TEXT,
		duration_ms INTEGER,
		pr_url TEXT,
		commit_sha TEXT,
		created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
		completed_at DATETIME
	)`); err != nil {
		t.Fatalf("create legacy table: %v", err)
	}
	if _, err := db.Exec(`INSERT INTO executions (id, task_id, project_path, status, output, error, duration_ms, pr_url, commit_sha)
		VALUES ('old-1', 'GH-1', '/p', 'queued', '', '', 0, '', '')`); err != nil {
		t.Fatalf("insert legacy row: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close legacy db: %v", err)
	}

	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore on legacy db: %v", err)
	}
	defer func() { _ = store.Close() }()

	for _, col := range []string{"from_pr", "fix_from_sha"} {
		var n int
		if err := store.db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('executions') WHERE name = ?`, col).Scan(&n); err != nil {
			t.Fatalf("table_info(%s): %v", col, err)
		}
		if n != 1 {
			t.Errorf("column %s missing after migration", col)
		}
	}

	byID, err := store.GetExecution("old-1")
	if err != nil {
		t.Fatalf("GetExecution(old-1): %v", err)
	}
	queued, err := store.GetQueuedTasksForProject("/p", 10)
	if err != nil {
		t.Fatalf("GetQueuedTasksForProject: %v", err)
	}
	if len(queued) != 1 {
		t.Fatalf("GetQueuedTasksForProject: got %d rows, want 1", len(queued))
	}
	for name, e := range map[string]*Execution{"GetExecution": byID, "GetQueuedTasksForProject": queued[0]} {
		if e.FromPR != 0 || e.FixFromSHA != "" {
			t.Errorf("%s: (FromPR %d, FixFromSHA %q), want (0, \"\")", name, e.FromPR, e.FixFromSHA)
		}
	}
}

// mutation pin: the from_pr / fix_from_sha ALTER TABLE lines are forward-only and a re-open skips them on "duplicate column" -> this test fails
// TestExecutionFixFrom_ReopenKeepsColumns pins GH-6967: the GH-6959 migration
// has no down path, so a second open of the same database runs both ALTER
// lines again; that must not fail, and the stored values must survive it.
func TestExecutionFixFrom_ReopenKeepsColumns(t *testing.T) {
	dir := t.TempDir()

	store, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	exec := &Execution{ID: "x-1", TaskID: "GH-6954", ProjectPath: "/p", Status: "queued",
		CreatedAt: time.Now(), FromPR: 6953, FixFromSHA: fixFromSHA}
	if err := store.SaveExecution(exec); err != nil {
		t.Fatalf("SaveExecution: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	reopened, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore on migrated db: %v", err)
	}
	defer func() { _ = reopened.Close() }()

	got, err := reopened.GetExecution(exec.ID)
	if err != nil {
		t.Fatalf("GetExecution(%s): %v", exec.ID, err)
	}
	if got.FromPR != 6953 || got.FixFromSHA != fixFromSHA {
		t.Errorf("(FromPR %d, FixFromSHA %q), want (6953, %q)", got.FromPR, got.FixFromSHA, fixFromSHA)
	}
}

// mutation pin: GetQueuedTasks reads from_pr and fix_from_sha -> this test fails
// TestGetQueuedTasks_FixFrom pins GH-6967: GetQueuedTasks fills an Execution,
// so it reads both columns like the other readers; a plain task reads 0 and "".
func TestGetQueuedTasks_FixFrom(t *testing.T) {
	store, cleanup := newTestStore(t)
	defer cleanup()

	want := map[string]struct {
		fromPR     int
		fixFromSHA string
	}{
		"fix-1":   {6953, fixFromSHA},
		"plain-1": {0, ""},
	}
	base := time.Now()
	for i, id := range []string{"fix-1", "plain-1"} {
		w := want[id]
		exec := &Execution{ID: id, TaskID: "GH-" + id, ProjectPath: "/p", Status: "queued",
			CreatedAt: base.Add(time.Duration(i) * time.Second), FromPR: w.fromPR, FixFromSHA: w.fixFromSHA}
		if err := store.SaveExecution(exec); err != nil {
			t.Fatalf("SaveExecution(%s): %v", id, err)
		}
	}

	got, err := store.GetQueuedTasks(10)
	if err != nil {
		t.Fatalf("GetQueuedTasks: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("GetQueuedTasks: got %d rows, want %d", len(got), len(want))
	}
	for _, e := range got {
		w, ok := want[e.ID]
		if !ok {
			t.Fatalf("GetQueuedTasks: unexpected row %s", e.ID)
		}
		if e.FromPR != w.fromPR || e.FixFromSHA != w.fixFromSHA {
			t.Errorf("%s: (FromPR %d, FixFromSHA %q), want (%d, %q)", e.ID, e.FromPR, e.FixFromSHA, w.fromPR, w.fixFromSHA)
		}
	}
}
