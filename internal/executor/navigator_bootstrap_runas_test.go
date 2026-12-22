package executor

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/qf-studio/pilot/internal/logging"
	"github.com/qf-studio/pilot/internal/memory"
)

// GH-7096: the bootstrap with claude_code.run_as_user set runs in an agent
// workspace and copies its .agent results back into the project; its report
// lists only files whose content changed in the project. The run_as_user
// tests use the fixture of the agent workspace tests (mock sudo, no second
// user).

// runAsBootstrapBackend is a scripted bootstrap model that records the working
// directory of each session and fails when fail is set (after its script).
type runAsBootstrapBackend struct {
	mu     sync.Mutex
	dirs   []string
	script func(s *bootstrapSession)
	fail   bool
}

func (b *runAsBootstrapBackend) Name() string      { return "bootstrap-runas-fake" }
func (b *runAsBootstrapBackend) IsAvailable() bool { return true }

func (b *runAsBootstrapBackend) Execute(_ context.Context, opts ExecuteOptions) (*BackendResult, error) {
	b.mu.Lock()
	b.dirs = append(b.dirs, opts.ProjectPath)
	b.mu.Unlock()
	if b.script != nil {
		b.script(&bootstrapSession{opts: opts})
	}
	if b.fail {
		return &BackendResult{Success: false, Error: "model failed"}, nil
	}
	return &BackendResult{Success: true, Output: "done", SessionID: "boot-ra", TokensInput: 10, TokensOutput: 5}, nil
}

func (b *runAsBootstrapBackend) sessionDirs() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]string(nil), b.dirs...)
}

// emitWrite sends the tool_use event of a Write call on rel and writes
// nothing: the write of the CLI failed.
func (s *bootstrapSession) emitWrite(rel string) {
	if s.opts.EventHandler != nil {
		s.opts.EventHandler(BackendEvent{
			Type:      EventTypeToolUse,
			ToolName:  "Write",
			ToolInput: map[string]interface{}{"file_path": filepath.Join(s.opts.ProjectPath, rel)},
		})
	}
}

// scaffoldEmbedded scaffolds dir from the embedded templates (fixtureClone).
func scaffoldEmbedded(t *testing.T, dir string) {
	t.Helper()
	init := &NavigatorInitializer{templatesPath: "", log: logging.WithComponent("test")}
	if err := init.Initialize(dir); err != nil {
		t.Fatal(err)
	}
}

const (
	bootstrapArchRel   = ".agent/system/architecture.md"
	bootstrapMemoryRel = ".agent/knowledge/memories/patterns/entry-point.md"
)

// deliveringScript writes a filled README, an architecture note and one memory
// into the working directory of the session.
func deliveringScript(readme string) func(*bootstrapSession) {
	return func(s *bootstrapSession) {
		s.write(navigatorCopyBackReadme, readme)
		s.write(bootstrapArchRel, "# Architecture\n")
		s.write(bootstrapMemoryRel, "# Entry point\n")
	}
}

func TestNavigatorBootstrap_RunAsUserDeliversIntoTheProject(t *testing.T) {
	tests := []struct {
		name  string
		runAs bool
		fail  bool
	}{
		{name: "run_as_user set, the session delivers into the project", runAs: true},
		{name: "run_as_user set, the model fails", runAs: true, fail: true},
		{name: "without run_as_user the session runs in the project", runAs: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var project string
			var e *agentWorkspaceEnv
			if tc.runAs {
				e = newAgentWorkspaceEnv(t)
				project = e.repo
				scaffoldEmbedded(t, project)
			} else {
				project = fixtureClone(t)
			}
			readme := filledReadme(t, project)
			b := &runAsBootstrapBackend{script: deliveringScript(readme), fail: tc.fail}
			r := newBootstrapRunner(b, "")

			res, err := r.ExecuteNavigatorBootstrap(context.Background(), project)
			if tc.fail {
				if err == nil || !strings.Contains(err.Error(), "model failed") {
					t.Fatalf("err = %v, want the model failure", err)
				}
			} else if err != nil {
				t.Fatalf("ExecuteNavigatorBootstrap: %v", err)
			}

			dirs := b.sessionDirs()
			if len(dirs) != 1 {
				t.Fatalf("sessions = %d, want 1", len(dirs))
			}
			if !tc.runAs {
				if dirs[0] != project {
					t.Errorf("the session ran in %q, want the project %q", dirs[0], project)
				}
				if want := []string{navigatorCopyBackReadme, bootstrapMemoryRel, bootstrapArchRel}; !reflect.DeepEqual(res.FilesWritten, want) {
					t.Errorf("FilesWritten = %v, want %v", res.FilesWritten, want)
				}
				return
			}

			if dirs[0] == project {
				t.Fatalf("the session ran in the project path %q with run_as_user set", project)
			}
			if filepath.Dir(dirs[0]) != e.root || !strings.HasPrefix(filepath.Base(dirs[0]), agentWorkspacePrefix) {
				t.Errorf("the session ran in %q, want an agent workspace under %s", dirs[0], e.root)
			}
			if names := e.rootEntries(t); len(names) != 0 {
				t.Errorf("the workspace root holds %q after the run, want the work place removed", names)
			}

			if tc.fail {
				for _, rel := range []string{bootstrapArchRel, bootstrapMemoryRel} {
					if fileExists(filepath.Join(project, filepath.FromSlash(rel))) {
						t.Errorf("%s is in the project after a failed session", rel)
					}
				}
				if !navigatorReadmeHasPlaceholder(project) {
					t.Error("the README of the project changed after a failed session")
				}
				if len(res.FilesWritten) != 0 {
					t.Errorf("FilesWritten = %v, want none", res.FilesWritten)
				}
				return
			}

			if got := readTestFile(t, readmePath(project)); got != readme {
				t.Errorf("project README = %q, want the filled one", got)
			}
			if got := readTestFile(t, filepath.Join(project, filepath.FromSlash(bootstrapArchRel))); got != "# Architecture\n" {
				t.Errorf("architecture note = %q", got)
			}
			if got := readTestFile(t, filepath.Join(project, filepath.FromSlash(bootstrapMemoryRel))); got != "# Entry point\n" {
				t.Errorf("memory = %q", got)
			}
			if res.PlaceholdersRemain {
				t.Error("PlaceholdersRemain = true: the check read the work place or the copy-back missed the README")
			}
			if want := []string{navigatorCopyBackReadme, bootstrapMemoryRel, bootstrapArchRel}; !reflect.DeepEqual(res.FilesWritten, want) {
				t.Errorf("FilesWritten = %v, want %v", res.FilesWritten, want)
			}
			if res.NoEffectWrites != 0 {
				t.Errorf("NoEffectWrites = %d, want 0", res.NoEffectWrites)
			}
		})
	}
}

// TASK-693: with run_as_user set and a store, Persist runs the finish
// tripwires. The agent workspace of the run is gone before that terminal
// write, so the worktree tripwire writes no violation line, for a run that
// succeeds and for a run whose backend fails. The log is the proof: after the
// return the defer of the removal already ran.
func TestNavigatorBootstrap_RunAsUserWorkspaceGoneBeforeTerminalWrite(t *testing.T) {
	tests := []struct {
		name       string
		fail       bool
		wantStatus string
	}{
		{name: "a run that succeeds", wantStatus: "completed"},
		{name: "a run whose backend fails", fail: true, wantStatus: "failed"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			e := newAgentWorkspaceEnv(t)
			project := e.repo
			scaffoldEmbedded(t, project)
			store, cleanup := setupTestStore(t)
			defer cleanup()

			logPath := filepath.Join(t.TempDir(), "pilot.log")
			prevSlog := slog.Default()
			if err := logging.Init(&logging.Config{Level: "warn", Format: "text", Output: logPath}); err != nil {
				t.Fatalf("logging.Init: %v", err)
			}
			t.Cleanup(func() {
				_ = logging.Init(nil)
				slog.SetDefault(prevSlog)
			})

			b := &runAsBootstrapBackend{script: deliveringScript(filledReadme(t, project)), fail: tc.fail}
			r := newBootstrapRunner(b, "")
			r.SetLogStore(store)

			res, err := r.ExecuteNavigatorBootstrap(context.Background(), project)
			if tc.fail != (err != nil) {
				t.Fatalf("err = %v, want an error: %v", err, tc.fail)
			}
			if res == nil || res.ExecutionID == "" {
				t.Fatalf("result = %+v, want an executions row", res)
			}
			if dirs := b.sessionDirs(); len(dirs) != 1 || dirs[0] == project {
				t.Fatalf("sessions ran in %q, want once in an agent workspace", dirs)
			}
			row, gerr := store.GetExecution(res.ExecutionID)
			if gerr != nil {
				t.Fatalf("GetExecution: %v", gerr)
			}
			// The terminal status shows that Persist, and with it the
			// tripwire sweep, ran.
			if row.Status != tc.wantStatus {
				t.Errorf("status = %q, want %q", row.Status, tc.wantStatus)
			}

			raw, rerr := os.ReadFile(logPath)
			if rerr != nil && !os.IsNotExist(rerr) {
				t.Fatalf("read the log: %v", rerr)
			}
			for _, line := range strings.Split(string(raw), "\n") {
				if strings.Contains(line, "finish tripwire violation") {
					t.Errorf("the terminal write found a leftover of the run:\n%s", line)
				}
			}
			if names := e.rootEntries(t); len(names) != 0 {
				t.Errorf("the workspace root holds %q after the run", names)
			}
		})
	}
}

// Point 3: a work place that cannot be made stops the run before the model.
func TestNavigatorBootstrap_RunAsUserNoWorkspaceNoSpawn(t *testing.T) {
	e := newAgentWorkspaceEnv(t)
	project := t.TempDir() // not a git repository: no agent workspace
	scaffoldEmbedded(t, project)
	b := &runAsBootstrapBackend{}

	res, err := newBootstrapRunner(b, "").ExecuteNavigatorBootstrap(context.Background(), project)
	if err == nil || !strings.Contains(err.Error(), "agent workspace could not be made") {
		t.Fatalf("err = %v, want one naming the agent workspace", err)
	}
	if res != nil {
		t.Errorf("result = %+v, want nil", res)
	}
	if dirs := b.sessionDirs(); len(dirs) != 0 {
		t.Errorf("the model ran in %q", dirs)
	}
	if names := e.rootEntries(t); len(names) != 0 {
		t.Errorf("the workspace root holds %q", names)
	}
}

// A tracked README of the project is never written by the copy-back of the
// bootstrap (GH-7076 rules).
func TestNavigatorBootstrap_RunAsUserTrackedReadmeKept(t *testing.T) {
	e := newAgentWorkspaceEnv(t)
	project := e.repo
	scaffoldEmbedded(t, project)
	wsGit(t, project, "add", ".agent/DEVELOPMENT-README.md")
	if err := gitTestCommitIn(project, "-q", "-m", "track readme"); err != nil {
		t.Fatal(err)
	}
	tracked := readTestFile(t, readmePath(project))
	b := &runAsBootstrapBackend{script: deliveringScript(filledReadme(t, project))}

	res, err := newBootstrapRunner(b, "").ExecuteNavigatorBootstrap(context.Background(), project)
	if err != nil {
		t.Fatalf("ExecuteNavigatorBootstrap: %v", err)
	}
	if got := readTestFile(t, readmePath(project)); got != tracked {
		t.Errorf("the tracked README was written by the copy-back:\n%s", got)
	}
	if want := []string{bootstrapMemoryRel, bootstrapArchRel}; !reflect.DeepEqual(res.FilesWritten, want) {
		t.Errorf("FilesWritten = %v, want %v", res.FilesWritten, want)
	}
	if res.NoEffectWrites != 1 {
		t.Errorf("NoEffectWrites = %d, want 1 (the README write)", res.NoEffectWrites)
	}
	if !res.PlaceholdersRemain {
		t.Error("PlaceholdersRemain = false, want true: the project README is still the tracked placeholder one")
	}
	if names := e.rootEntries(t); len(names) != 0 {
		t.Errorf("the workspace root holds %q", names)
	}
}

// Point 5: the report lists a file only when its content changed.
func TestNavigatorBootstrap_ReportListsChangedFilesOnly(t *testing.T) {
	tests := []struct {
		name         string
		script       func(t *testing.T, dir string) func(*bootstrapSession)
		wantFiles    []string
		wantNoEffect int
	}{
		{
			name: "a write call whose write fails",
			script: func(*testing.T, string) func(*bootstrapSession) {
				return func(s *bootstrapSession) { s.emitWrite(navigatorCopyBackReadme) }
			},
			wantNoEffect: 1,
		},
		{
			name: "one file changed, one rewritten with its own content",
			script: func(t *testing.T, dir string) func(*bootstrapSession) {
				same := readTestFile(t, readmePath(dir))
				return func(s *bootstrapSession) {
					s.write(navigatorCopyBackReadme, same)
					s.write(bootstrapArchRel, "# Architecture\n")
				}
			},
			wantFiles:    []string{bootstrapArchRel},
			wantNoEffect: 1,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := fixtureClone(t)
			b := &runAsBootstrapBackend{script: tc.script(t, dir)}
			res, err := newBootstrapRunner(b, "").ExecuteNavigatorBootstrap(context.Background(), dir)
			if err != nil {
				t.Fatalf("ExecuteNavigatorBootstrap: %v", err)
			}
			if !reflect.DeepEqual(res.FilesWritten, tc.wantFiles) {
				t.Errorf("FilesWritten = %v, want %v", res.FilesWritten, tc.wantFiles)
			}
			if res.NoEffectWrites != tc.wantNoEffect {
				t.Errorf("NoEffectWrites = %d, want %d", res.NoEffectWrites, tc.wantNoEffect)
			}
		})
	}
}

// Point 8: the automatic bootstrap of a task runs in the place of the task
// (with run_as_user its agent workspace) and makes no second workspace; the
// report is read there as the agent user.
func TestNavigatorBootstrap_AutoRunsInTheTaskWorkspace(t *testing.T) {
	e := newAgentWorkspaceEnv(t)
	ws := filepath.Join(e.root, agentWorkspacePrefix+"auto")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	scaffoldEmbedded(t, ws)
	b := &runAsBootstrapBackend{script: func(s *bootstrapSession) { s.write(bootstrapArchRel, "# Architecture\n") }}
	r := newBootstrapRunner(b, "auto")

	if err := r.maybeInitNavigator(context.Background(), ws, e.repo, ""); err != nil {
		t.Fatalf("maybeInitNavigator: %v", err)
	}
	if dirs := b.sessionDirs(); len(dirs) != 1 || dirs[0] != ws {
		t.Fatalf("sessions ran in %q, want once in the task workspace %q", dirs, ws)
	}
	if names := e.rootEntries(t); !reflect.DeepEqual(names, []string{filepath.Base(ws)}) {
		t.Errorf("workspace root holds %q, want only the task workspace", names)
	}
}

func TestNavigatorBootstrap_SnapshotAsAgentUser(t *testing.T) {
	e := newAgentWorkspaceEnv(t)
	ws := filepath.Join(e.root, agentWorkspacePrefix+"snap")
	writeTestFile(t, filepath.Join(ws, ".agent", "system", "a b.md"), "one\n")
	writeTestFile(t, filepath.Join(ws, ".agent", "DEVELOPMENT-README.md"), "readme\n")
	writeTestFile(t, filepath.Join(ws, "outside.txt"), "x\n")

	before := snapshotNavigatorFiles(context.Background(), ws)
	if len(before) != 2 {
		t.Fatalf("snapshot = %v, want the two files under .agent", before)
	}
	if !strings.Contains(strings.Join(sudoCalls(t, e.sudoLog), "\n"), "cksum") {
		t.Error("the snapshot inside the workspace root did not run as the agent user")
	}
	writeTestFile(t, filepath.Join(ws, ".agent", "system", "a b.md"), "two\n")
	writeTestFile(t, filepath.Join(ws, ".agent", "system", "new.md"), "new\n")
	got := navigatorFilesChanged(before, snapshotNavigatorFiles(context.Background(), ws))
	if want := []string{".agent/system/a b.md", ".agent/system/new.md"}; !reflect.DeepEqual(got, want) {
		t.Errorf("changed = %v, want %v", got, want)
	}
}

// Point 7: the files of a fresh scaffold do not trip the root-clean check; any
// other untracked file at the top of .agent does.
func TestCheckRootClean_FreshNavigatorScaffold(t *testing.T) {
	tests := []struct {
		name      string
		extra     string
		violation bool
	}{
		{name: "a fresh scaffold"},
		{name: "a fresh scaffold plus an untracked file at the top of .agent", extra: ".agent/notes.txt", violation: true},
		{name: "a fresh scaffold plus a .gitkeep outside the scaffold directories", extra: ".agent/other/.gitkeep", violation: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			initGitRepo(t, dir)
			scaffoldEmbedded(t, dir)
			for _, rel := range []string{".agent/.nav-config.json", ".agent/.gitignore", ".agent/tasks/.gitkeep"} {
				if !fileExists(filepath.Join(dir, filepath.FromSlash(rel))) {
					t.Fatalf("the scaffold made no %s", rel)
				}
			}
			if tc.extra != "" {
				writeTestFile(t, filepath.Join(dir, filepath.FromSlash(tc.extra)), "x\n")
			}
			res := checkRootClean(&memory.Execution{ID: "exec-7096", ProjectPath: dir})
			if res.violated != tc.violation {
				t.Errorf("violated = %v, want %v (reason %q)", res.violated, tc.violation, res.reason)
			}
		})
	}
}
