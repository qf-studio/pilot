package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/logging"
)

const copyBackMemoryRel = ".agent/knowledge/memories/patterns/copy-back.md"

func writeCopyBackFile(t *testing.T, root, rel, content string, mtime time.Time) string {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(full, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	return full
}

func readCopyBackFile(t *testing.T, root, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(b)
}

// newCopyBackRepos returns a git clone (the "source repo") and a separate
// directory standing in for the task worktree.
func newCopyBackRepos(t *testing.T) (clone, worktree string) {
	t.Helper()
	clone = t.TempDir()
	runGit(t, clone, "init", "-b", "main")
	runGit(t, clone, "config", "user.email", "test@test.com")
	runGit(t, clone, "config", "user.name", "Test User")
	runGit(t, clone, "commit", "--allow-empty", "-m", "initial")
	return clone, t.TempDir()
}

// TestRunner_CopiesNavigatorLearningsBackOnFinalisation drives a full Execute
// in an isolated worktree: the backend writes a memory file in the worktree
// and the file must be on the project clone once the task has finished and the
// worktree is gone. The task fails to produce a commit, so this also covers
// the not-successful outcome.
func TestRunner_CopiesNavigatorLearningsBackOnFinalisation(t *testing.T) {
	const branch = "pilot/GH-5680-copy-back"
	dir, _ := setupFreshnessRepo(t)

	var worktreePath string
	backend := &ctxRespectingBackend{
		run: func(_ context.Context, _ int, opts ExecuteOptions) (*BackendResult, error) {
			worktreePath = opts.ProjectPath
			writeCopyBackFile(t, opts.ProjectPath, copyBackMemoryRel, "learned in the worktree\n", time.Now())
			return &BackendResult{Success: true, Output: "done"}, nil
		},
	}
	runner := newGH4964Runner(backend)
	runner.config.UseWorktree = boolPtr(true)
	task := newGH4964Task("GH-5680", branch, dir)
	task.CreatePR = false

	if _, err := runner.Execute(context.Background(), task); err != nil {
		t.Fatalf("Execute() returned error: %v", err)
	}
	if worktreePath == "" || worktreePath == dir {
		t.Fatalf("backend did not run in an isolated worktree (path %q)", worktreePath)
	}

	if got := readCopyBackFile(t, dir, copyBackMemoryRel); got != "learned in the worktree\n" {
		t.Errorf("clone memory = %q, want the worktree's content", got)
	}
}

func TestRunner_NavigatorCopyBackDisabledByConfig(t *testing.T) {
	const branch = "pilot/GH-5680-copy-back-off"
	dir, _ := setupFreshnessRepo(t)

	backend := &ctxRespectingBackend{
		run: func(_ context.Context, _ int, opts ExecuteOptions) (*BackendResult, error) {
			writeCopyBackFile(t, opts.ProjectPath, copyBackMemoryRel, "should stay in the worktree\n", time.Now())
			return &BackendResult{Success: true, Output: "done"}, nil
		},
	}
	runner := newGH4964Runner(backend)
	runner.config.UseWorktree = boolPtr(true)
	off := false
	runner.config.Navigator = &NavigatorConfig{CopyBack: &off}
	task := newGH4964Task("GH-5680-off", branch, dir)
	task.CreatePR = false

	if _, err := runner.Execute(context.Background(), task); err != nil {
		t.Fatalf("Execute() returned error: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(copyBackMemoryRel))); err == nil {
		t.Error("navigator.copy_back=false must not copy the memory file to the clone")
	}
}

func TestNavigatorConfig_CopyBackDefaultsToTrue(t *testing.T) {
	off, on := false, true
	tests := []struct {
		name string
		cfg  *NavigatorConfig
		want bool
	}{
		{"nil config", nil, true},
		{"unset", &NavigatorConfig{}, true},
		{"default config", DefaultNavigatorConfig(), true},
		{"explicit true", &NavigatorConfig{CopyBack: &on}, true},
		{"explicit false", &NavigatorConfig{CopyBack: &off}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.cfg.CopyBackEnabled(); got != tt.want {
				t.Errorf("CopyBackEnabled() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCopyNavigatorBackFromWorktree_NewFiles(t *testing.T) {
	clone, wt := newCopyBackRepos(t)
	now := time.Now()
	writeCopyBackFile(t, wt, copyBackMemoryRel, "memory", now)
	writeCopyBackFile(t, wt, ".agent/sops/deploy/ship.md", "sop", now)
	writeCopyBackFile(t, wt, ".agent/system/arch.md", "system", now)
	// Outside the copy-back scope: never copied.
	writeCopyBackFile(t, wt, ".agent/tasks/TASK-1.md", "task", now)
	writeCopyBackFile(t, wt, ".agent/.context-markers/m.md", "marker", now)

	n, err := CopyNavigatorBackFromWorktree(wt, clone)
	if err != nil {
		t.Fatalf("CopyNavigatorBackFromWorktree: %v", err)
	}
	if n != 3 {
		t.Errorf("merged = %d, want 3", n)
	}
	for rel, want := range map[string]string{
		copyBackMemoryRel:            "memory",
		".agent/sops/deploy/ship.md": "sop",
		".agent/system/arch.md":      "system",
	} {
		if got := readCopyBackFile(t, clone, rel); got != want {
			t.Errorf("%s = %q, want %q", rel, got, want)
		}
	}
	for _, rel := range []string{".agent/tasks/TASK-1.md", ".agent/.context-markers/m.md"} {
		if _, err := os.Stat(filepath.Join(clone, filepath.FromSlash(rel))); err == nil {
			t.Errorf("%s is outside the copy-back scope but was copied", rel)
		}
	}
}

func TestCopyNavigatorBackFromWorktree_NewerModTimeWins(t *testing.T) {
	older := time.Now().Add(-2 * time.Hour)
	newer := time.Now().Add(-1 * time.Hour)
	const rel = ".agent/sops/shared.md"

	t.Run("worktree newer overwrites the clone", func(t *testing.T) {
		clone, wt := newCopyBackRepos(t)
		writeCopyBackFile(t, clone, rel, "clone old", older)
		writeCopyBackFile(t, wt, rel, "worktree new", newer)

		n, err := CopyNavigatorBackFromWorktree(wt, clone)
		if err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Errorf("merged = %d, want 1", n)
		}
		if got := readCopyBackFile(t, clone, rel); got != "worktree new" {
			t.Errorf("clone = %q, want the newer worktree copy", got)
		}
	})

	t.Run("clone newer is kept", func(t *testing.T) {
		clone, wt := newCopyBackRepos(t)
		writeCopyBackFile(t, clone, rel, "clone new", newer)
		writeCopyBackFile(t, wt, rel, "worktree old", older)

		n, err := CopyNavigatorBackFromWorktree(wt, clone)
		if err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("merged = %d, want 0", n)
		}
		if got := readCopyBackFile(t, clone, rel); got != "clone new" {
			t.Errorf("clone = %q, want the clone's newer copy kept", got)
		}
	})
}

func TestCopyNavigatorBackFromWorktree_RefusesGitTrackedPaths(t *testing.T) {
	clone, wt := newCopyBackRepos(t)
	const rel = ".agent/sops/tracked.md"
	older := time.Now().Add(-2 * time.Hour)
	writeCopyBackFile(t, clone, rel, "tracked content", older)
	runGit(t, clone, "add", rel)
	runGit(t, clone, "commit", "-m", "track sop")
	// The worktree copy is newer and different: only the tracked check stops it.
	writeCopyBackFile(t, wt, rel, "worktree rewrite", time.Now())
	writeCopyBackFile(t, wt, ".agent/sops/untracked.md", "fresh", time.Now())
	// TASK-549: a tracked placeholder README on the clone; the README rule
	// alone would replace it with the filled one of the worktree.
	writeCopyBackFile(t, clone, navigatorCopyBackReadme, placeholderReadme, older)
	runGit(t, clone, "add", navigatorCopyBackReadme)
	runGit(t, clone, "commit", "-m", "track readme")
	writeCopyBackFile(t, wt, navigatorCopyBackReadme, copyBackFilledReadme("worktree"), time.Now())

	n, err := CopyNavigatorBackFromWorktree(wt, clone)
	if err != nil {
		t.Fatal(err)
	}
	if got := readCopyBackFile(t, clone, rel); got != "tracked content" {
		t.Errorf("tracked file = %q, copy-back must never write a git-tracked path", got)
	}
	if got := readCopyBackFile(t, clone, navigatorCopyBackReadme); got != placeholderReadme {
		t.Errorf("tracked README = %q, copy-back must never write a git-tracked path", got)
	}
	if n != 1 || readCopyBackFile(t, clone, ".agent/sops/untracked.md") != "fresh" {
		t.Errorf("untracked sibling should still be copied (merged=%d)", n)
	}
}

func TestCopyNavigatorBackFromWorktree_NonGitSourceWritesNothing(t *testing.T) {
	clone, wt := t.TempDir(), t.TempDir()
	writeCopyBackFile(t, wt, copyBackMemoryRel, "memory", time.Now())

	if _, err := CopyNavigatorBackFromWorktree(wt, clone); err == nil {
		t.Error("expected an error when git cannot say what is tracked")
	}
	if _, err := os.Stat(filepath.Join(clone, ".agent")); err == nil {
		t.Error("nothing may be written when tracked paths are unknown")
	}
}

func TestCopyNavigatorBackFromWorktree_NeverDeletes(t *testing.T) {
	clone, wt := newCopyBackRepos(t)
	writeCopyBackFile(t, clone, ".agent/sops/only-on-clone.md", "keep me", time.Now())
	writeCopyBackFile(t, wt, ".agent/sops/other.md", "other", time.Now())

	if _, err := CopyNavigatorBackFromWorktree(wt, clone); err != nil {
		t.Fatal(err)
	}
	if got := readCopyBackFile(t, clone, ".agent/sops/only-on-clone.md"); got != "keep me" {
		t.Errorf("clone-only file changed: %q", got)
	}
}

func TestCopyNavigatorBackFromWorktree_SkipsUnmodifiedTrackedWorktreeFiles(t *testing.T) {
	clone, _ := newCopyBackRepos(t)
	// A worktree on a branch whose base carries a SOP the clone has not pulled.
	wt := t.TempDir()
	runGit(t, wt, "init", "-b", "main")
	runGit(t, wt, "config", "user.email", "test@test.com")
	runGit(t, wt, "config", "user.name", "Test User")
	writeCopyBackFile(t, wt, ".agent/sops/from-base.md", "base", time.Now())
	writeCopyBackFile(t, wt, ".agent/sops/edited.md", "v1", time.Now())
	runGit(t, wt, "add", ".")
	runGit(t, wt, "commit", "-m", "base")
	writeCopyBackFile(t, wt, ".agent/sops/edited.md", "v2", time.Now().Add(time.Minute))
	writeCopyBackFile(t, wt, ".agent/sops/new.md", "new", time.Now())

	if _, err := CopyNavigatorBackFromWorktree(wt, clone); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(clone, ".agent/sops/from-base.md")); err == nil {
		t.Error("unmodified tracked worktree file travels with the PR and must not be copied")
	}
	if got := readCopyBackFile(t, clone, ".agent/sops/edited.md"); got != "v2" {
		t.Errorf("modified tracked worktree file = %q, want v2", got)
	}
	if got := readCopyBackFile(t, clone, ".agent/sops/new.md"); got != "new" {
		t.Errorf("new file = %q", got)
	}
}

func TestCopyNavigatorBackFromWorktree_NoAgentDirIsNoOp(t *testing.T) {
	clone, wt := newCopyBackRepos(t)
	n, err := CopyNavigatorBackFromWorktree(wt, clone)
	if err != nil || n != 0 {
		t.Errorf("got (%d, %v), want (0, nil)", n, err)
	}
}

func TestCopyNavigatorBackFromWorktree_MergesGraphByID(t *testing.T) {
	clone, wt := newCopyBackRepos(t)
	const rel = ".agent/knowledge/graph.json"
	older := time.Now().Add(-time.Hour)

	// Two tasks forked from the same graph; the first already copied back.
	writeCopyBackFile(t, clone, rel, `{
  "version": "1.0.0",
  "nodes": {"memories": {"mem-base": {"label": "base"}, "mem-a": {"label": "from task A"}}},
  "edges": [{"from": "mem-base", "to": "mem-a", "type": "related"}],
  "concept_index": {"copy": ["mem-base", "mem-a"]}
}`, older)
	writeCopyBackFile(t, wt, rel, `{
  "version": "1.0.0",
  "nodes": {"memories": {"mem-base": {"label": "base"}, "mem-b": {"label": "from task B"}}, "pitfalls": {"pit-b": {"label": "p"}}},
  "edges": [{"from": "mem-base", "to": "mem-a", "type": "related"}, {"from": "mem-base", "to": "mem-b", "type": "related"}],
  "concept_index": {"copy": ["mem-base", "mem-b"]}
}`, time.Now())

	n, err := CopyNavigatorBackFromWorktree(wt, clone)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("merged = %d, want 1 (the graph)", n)
	}

	var graph struct {
		Nodes        map[string]map[string]json.RawMessage `json:"nodes"`
		Edges        []map[string]string                   `json:"edges"`
		ConceptIndex map[string][]string                   `json:"concept_index"`
	}
	if err := json.Unmarshal([]byte(readCopyBackFile(t, clone, rel)), &graph); err != nil {
		t.Fatalf("merged graph is not valid JSON: %v", err)
	}
	for _, id := range []string{"mem-base", "mem-a", "mem-b"} {
		if _, ok := graph.Nodes["memories"][id]; !ok {
			t.Errorf("node %s lost in merge", id)
		}
	}
	if _, ok := graph.Nodes["pitfalls"]["pit-b"]; !ok {
		t.Error("worktree-only category lost in merge")
	}
	if len(graph.Edges) != 2 {
		t.Errorf("edges = %v, want 2 distinct edges", graph.Edges)
	}
	if got := graph.ConceptIndex["copy"]; len(got) != 3 {
		t.Errorf("concept_index[copy] = %v, want 3 ids", got)
	}

	// A second copy-back of the same worktree changes nothing.
	n, err = CopyNavigatorBackFromWorktree(wt, clone)
	if err != nil || n != 0 {
		t.Errorf("repeat copy-back = (%d, %v), want (0, nil)", n, err)
	}
}

func TestCopyNavigatorBackFromWorktree_GraphListNodesAndNewerWins(t *testing.T) {
	clone, wt := newCopyBackRepos(t)
	const rel = ".agent/knowledge/graph.json"
	writeCopyBackFile(t, clone, rel, `{"nodes":[{"id":"n1","label":"clone"},{"id":"n2"}],"edges":[]}`, time.Now().Add(-time.Hour))
	writeCopyBackFile(t, wt, rel, `{"nodes":[{"id":"n1","label":"worktree"},{"id":"n3"}],"edges":[]}`, time.Now())

	if _, err := CopyNavigatorBackFromWorktree(wt, clone); err != nil {
		t.Fatal(err)
	}
	var graph struct {
		Nodes []map[string]string `json:"nodes"`
	}
	if err := json.Unmarshal([]byte(readCopyBackFile(t, clone, rel)), &graph); err != nil {
		t.Fatal(err)
	}
	if len(graph.Nodes) != 3 {
		t.Fatalf("nodes = %v, want n1 n2 n3", graph.Nodes)
	}
	if graph.Nodes[0]["id"] != "n1" || graph.Nodes[0]["label"] != "worktree" {
		t.Errorf("n1 = %v, want the newer worktree version in place", graph.Nodes[0])
	}
}

func TestCopyNavigatorBackFromWorktree_GraphNewFileAndInvalidJSON(t *testing.T) {
	const rel = ".agent/knowledge/graph.json"

	t.Run("no clone graph copies the worktree graph", func(t *testing.T) {
		clone, wt := newCopyBackRepos(t)
		writeCopyBackFile(t, wt, rel, `{"nodes":{}}`, time.Now())
		if _, err := CopyNavigatorBackFromWorktree(wt, clone); err != nil {
			t.Fatal(err)
		}
		if got := readCopyBackFile(t, clone, rel); got != `{"nodes":{}}` {
			t.Errorf("graph = %q", got)
		}
	})

	t.Run("invalid worktree graph leaves the clone untouched", func(t *testing.T) {
		clone, wt := newCopyBackRepos(t)
		writeCopyBackFile(t, clone, rel, `{"nodes":{}}`, time.Now().Add(-time.Hour))
		writeCopyBackFile(t, wt, rel, `not json`, time.Now())
		if _, err := CopyNavigatorBackFromWorktree(wt, clone); err == nil {
			t.Error("expected an error for an unparseable graph")
		}
		if got := readCopyBackFile(t, clone, rel); got != `{"nodes":{}}` {
			t.Errorf("clone graph = %q, want untouched", got)
		}
	})

	t.Run("tracked graph is never written", func(t *testing.T) {
		clone, wt := newCopyBackRepos(t)
		writeCopyBackFile(t, clone, rel, `{"nodes":{"c":{"a":{}}}}`, time.Now().Add(-time.Hour))
		runGit(t, clone, "add", rel)
		runGit(t, clone, "commit", "-m", "track graph")
		writeCopyBackFile(t, wt, rel, `{"nodes":{"c":{"b":{}}}}`, time.Now())
		if _, err := CopyNavigatorBackFromWorktree(wt, clone); err != nil {
			t.Fatal(err)
		}
		if got := readCopyBackFile(t, clone, rel); got != `{"nodes":{"c":{"a":{}}}}` {
			t.Errorf("tracked graph = %q, want untouched", got)
		}
	})
}

// TestCopyFile_PreservesModTime pins the forward copy's mtime handling that
// the newer-wins rule depends on.
func TestCopyFile_PreservesModTime(t *testing.T) {
	src := writeCopyBackFile(t, t.TempDir(), "a.md", "x", time.Now().Add(-48*time.Hour))
	dst := filepath.Join(t.TempDir(), "a.md")
	if err := copyFile(src, dst); err != nil {
		t.Fatal(err)
	}
	si, _ := os.Stat(src)
	di, _ := os.Stat(dst)
	if !si.ModTime().Equal(di.ModTime()) {
		t.Errorf("dst mtime %v != src mtime %v", di.ModTime(), si.ModTime())
	}
}

// GH-5710: a project with `navigator: false` gets no copy-back and no INFO line.
func TestRunner_CopyNavigatorBack_SkippedWhenProjectNavigatorDisabled(t *testing.T) {
	tests := []struct {
		name        string
		lookup      NavigatorEnabledLookup
		wantWritten bool
	}{
		{"navigator false", func(string) bool { return false }, false},
		{"navigator true", func(string) bool { return true }, true},
		{"no lookup wired", nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clone, wt := newCopyBackRepos(t)
			writeCopyBackFile(t, wt, copyBackMemoryRel, "learned", time.Now())

			var logs bytes.Buffer
			runner := NewRunnerWithBackend(&ctxRespectingBackend{})
			runner.log = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
			runner.SetNavigatorEnabledLookup(tt.lookup)

			runner.copyNavigatorBack("GH-5710", wt, clone)

			_, err := os.Stat(filepath.Join(clone, filepath.FromSlash(copyBackMemoryRel)))
			if written := err == nil; written != tt.wantWritten {
				t.Errorf("memory file written = %v, want %v", written, tt.wantWritten)
			}
			hasInfo := strings.Contains(logs.String(), "level=INFO")
			if hasInfo == !tt.wantWritten {
				t.Errorf("INFO line present = %v, want %v; logs:\n%s", hasInfo, tt.wantWritten, logs.String())
			}
		})
	}
}

// TASK-549: the README of the Navigator docs flows back to the clone.

// placeholderReadme is a README as the scaffold writes it: a context section
// with skeleton text (navigatorReadmeTextHasPlaceholder is true).
const placeholderReadme = "# Development\n\n## Key Files\n\n_List the files a new session should read first — fill in as the project grows._\n"

// copyBackFilledReadme is a README whose context section has real text.
func copyBackFilledReadme(name string) string {
	return "# Development\n\n## Key Files\n\n- `" + name + "/main.go` — the entry point\n"
}

// copyBackVariant is one of the two copy-back functions: the plain copy and
// the copy of the run_as_user option that follows no link.
type copyBackVariant struct {
	name string
	// worktree returns an empty git worktree for the variant and the
	// function that runs the copy-back from it to clone. Files are written
	// into the worktree before run.
	worktree func(t *testing.T) (wt string, run func(t *testing.T, clone string) (navigatorCopyBack, error))
}

func copyBackVariants() []copyBackVariant {
	return []copyBackVariant{
		{
			name: "CopyNavigatorBackFromWorktree",
			worktree: func(t *testing.T) (string, func(*testing.T, string) (navigatorCopyBack, error)) {
				setRunAsStateForTest(t, nil, "")
				wt := t.TempDir()
				runGit(t, wt, "init", "-q", "-b", "main")
				return wt, func(_ *testing.T, clone string) (navigatorCopyBack, error) {
					return copyNavigatorBackFromWorktree(wt, clone)
				}
			},
		},
		{
			name: "copyNavigatorBackNoFollow",
			worktree: func(t *testing.T) (string, func(*testing.T, string) (navigatorCopyBack, error)) {
				f := newAgentFilesFixture(t, "")
				runGit(t, f.ws, "init", "-q", "-b", "main")
				return f.ws, func(t *testing.T, clone string) (navigatorCopyBack, error) {
					f.lock(t)
					return copyNavigatorBackNoFollow(f.ws, clone)
				}
			},
		},
	}
}

// TestCopyNavigatorBack_ReadmeReachesTheClone is the README rule of the
// copy-back (mergeNavigatorReadmeBack), each case for both functions.
func TestCopyNavigatorBack_ReadmeReachesTheClone(t *testing.T) {
	older := time.Now().Add(-2 * time.Hour)
	newer := time.Now().Add(-1 * time.Hour)
	tests := []struct {
		name string
		// clone is the README on the clone; "" is none and no .agent at all.
		clone       string
		cloneTime   time.Time
		trackClone  bool
		worktree    string
		wtTime      time.Time
		want        string
		wantWritten bool
	}{
		{
			name:        "the clone has no .agent: the README is copied",
			worktree:    placeholderReadme,
			wtTime:      newer,
			want:        placeholderReadme,
			wantWritten: true,
		},
		{
			name:        "a placeholder on the clone is replaced by a filled README",
			clone:       placeholderReadme,
			cloneTime:   newer, // the clone is newer: the README rule does not look at the time
			worktree:    copyBackFilledReadme("wt"),
			wtTime:      older,
			want:        copyBackFilledReadme("wt"),
			wantWritten: true,
		},
		{
			name:      "a filled README on the clone is kept against a placeholder",
			clone:     copyBackFilledReadme("clone"),
			cloneTime: older,
			worktree:  placeholderReadme,
			wtTime:    newer,
			want:      copyBackFilledReadme("clone"),
		},
		{
			name:      "a filled README on the clone is kept against a different filled README",
			clone:     copyBackFilledReadme("clone"),
			cloneTime: older,
			worktree:  copyBackFilledReadme("wt"),
			wtTime:    newer,
			want:      copyBackFilledReadme("clone"),
		},
		{
			name:      "a placeholder on the clone is kept against a placeholder",
			clone:     placeholderReadme + "\n",
			cloneTime: older,
			worktree:  placeholderReadme,
			wtTime:    newer,
			want:      placeholderReadme + "\n",
		},
		{
			name:       "a README git tracks on the clone is never written",
			clone:      placeholderReadme,
			cloneTime:  older,
			trackClone: true,
			worktree:   copyBackFilledReadme("wt"),
			wtTime:     newer,
			want:       placeholderReadme,
		},
	}
	for _, v := range copyBackVariants() {
		for _, tc := range tests {
			t.Run(v.name+"/"+tc.name, func(t *testing.T) {
				clone, _ := newCopyBackRepos(t)
				if tc.clone != "" {
					writeCopyBackFile(t, clone, navigatorCopyBackReadme, tc.clone, tc.cloneTime)
				}
				if tc.trackClone {
					runGit(t, clone, "add", navigatorCopyBackReadme)
					runGit(t, clone, "commit", "-q", "-m", "track readme")
				}
				wt, run := v.worktree(t)
				writeCopyBackFile(t, wt, navigatorCopyBackReadme, tc.worktree, tc.wtTime)
				// Outside the copy-back: never copied, README or not.
				writeCopyBackFile(t, wt, ".agent/.nav-config.json", "{}", tc.wtTime)
				writeCopyBackFile(t, wt, ".agent/tasks/TASK-1.md", "task", tc.wtTime)

				res, err := run(t, clone)
				if err != nil {
					t.Fatalf("copy-back: %v", err)
				}
				if got := readCopyBackFile(t, clone, navigatorCopyBackReadme); got != tc.want {
					t.Errorf("clone README = %q, want %q", got, tc.want)
				}
				wantMerged := 0
				if tc.wantWritten {
					wantMerged = 1
				}
				if res.readme != tc.wantWritten || res.merged != wantMerged {
					t.Errorf("result = %+v, want readme %v and merged %d", res, tc.wantWritten, wantMerged)
				}
				for _, rel := range []string{".agent/.nav-config.json", ".agent/tasks/TASK-1.md"} {
					assertNoPath(t, filepath.Join(clone, filepath.FromSlash(rel)))
				}
			})
		}
	}
}

// TestCopyNavigatorBack_ScaffoldInitializesTheClone runs the real functions:
// the scaffold in a worktree, then the copy-back; the clone is initialized,
// so the next run does not scaffold again.
func TestCopyNavigatorBack_ScaffoldInitializesTheClone(t *testing.T) {
	for _, v := range copyBackVariants() {
		t.Run(v.name, func(t *testing.T) {
			clone, _ := newCopyBackRepos(t)
			wt, run := v.worktree(t)
			// The embedded templates only (see fixtureClone).
			init := &NavigatorInitializer{templatesPath: "", log: logging.WithComponent("test")}
			if err := init.Initialize(wt); err != nil {
				t.Fatal(err)
			}
			if init.IsInitialized(clone) {
				t.Fatal("clone initialized before the copy-back")
			}

			res, err := run(t, clone)
			if err != nil {
				t.Fatalf("copy-back: %v", err)
			}
			if !res.readme {
				t.Errorf("result = %+v, want the README written", res)
			}
			if !init.IsInitialized(clone) {
				t.Error("IsInitialized(clone) = false after the copy-back, want true")
			}
			if !navigatorReadmeHasPlaceholder(clone) {
				t.Error("the clone README is not the scaffold's placeholder README")
			}
		})
	}
}

// TestRunner_CopyNavigatorBack_LogNamesReadme: the INFO line of the copy-back
// names the README when it was written, and only then.
func TestRunner_CopyNavigatorBack_LogNamesReadme(t *testing.T) {
	tests := []struct {
		name      string
		clone     string
		wantNamed bool
	}{
		{"README written", "", true},
		{"README kept", copyBackFilledReadme("clone"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clone, wt := newCopyBackRepos(t)
			if tt.clone != "" {
				writeCopyBackFile(t, clone, navigatorCopyBackReadme, tt.clone, time.Now().Add(-time.Hour))
			}
			writeCopyBackFile(t, wt, navigatorCopyBackReadme, placeholderReadme, time.Now())

			var logs bytes.Buffer
			runner := NewRunnerWithBackend(&ctxRespectingBackend{})
			runner.log = slog.New(slog.NewTextHandler(&logs, nil))
			runner.copyNavigatorBack("TASK-549", wt, clone)

			named := strings.Contains(logs.String(), "readme="+navigatorCopyBackReadme)
			if named != tt.wantNamed {
				t.Errorf("log names the README = %v, want %v; logs:\n%s", named, tt.wantNamed, logs.String())
			}
			wantMerged := "files_merged=0"
			if tt.wantNamed {
				wantMerged = "files_merged=1"
			}
			if !strings.Contains(logs.String(), wantMerged) {
				t.Errorf("logs lack %s:\n%s", wantMerged, logs.String())
			}
		})
	}
}
