package executor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qf-studio/pilot/internal/testutil"
)

// excludeTestGit runs git in dir (cmd.Dir) with a scrubbed environment and
// returns its trimmed output.
func excludeTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = testutil.ScrubbedGitEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return strings.TrimSpace(string(out))
}

// writeExcludeTestFile writes content to dir/rel, with its parent directories.
func writeExcludeTestFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// excludeFileOf is the info/exclude file git names for dir.
func excludeFileOf(t *testing.T, dir string) string {
	t.Helper()
	p := excludeTestGit(t, dir, "rev-parse", "--git-path", "info/exclude")
	if !filepath.IsAbs(p) {
		p = filepath.Join(dir, p)
	}
	return p
}

// excludeLineCount counts the lines of the info/exclude file of dir that are
// the Navigator line.
func excludeLineCount(t *testing.T, dir string) (int, string) {
	t.Helper()
	data, err := os.ReadFile(excludeFileOf(t, dir))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	n := 0
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) == navigatorGitExcludeLine {
			n++
		}
	}
	return n, string(data)
}

// porcelainNavigatorPaths are the paths of the Navigator folder that
// `git status --porcelain` lists in dir.
func porcelainNavigatorPaths(t *testing.T, dir string) []string {
	t.Helper()
	var paths []string
	for _, line := range strings.Split(excludeTestGit(t, dir, "status", "--porcelain", "--untracked-files=all"), "\n") {
		if strings.Contains(line, ".agent") {
			paths = append(paths, line)
		}
	}
	return paths
}

func trackNavigatorFolder(t *testing.T, repo string) {
	t.Helper()
	writeExcludeTestFile(t, repo, ".agent/DEVELOPMENT-README.md", "# Nav\n")
	excludeTestGit(t, repo, "add", ".agent")
	excludeTestGit(t, repo, "commit", "-m", "track navigator")
}

// excludeForProject runs ensureNavigatorGitExclude on ws with the answer of
// navigatorTrackedOnBase for project.
func excludeForProject(t *testing.T, project, ws string) {
	t.Helper()
	tracked, err := navigatorTrackedOnBase(context.Background(), project)
	if err != nil {
		t.Fatalf("navigatorTrackedOnBase(%s): %v", project, err)
	}
	if err := ensureNavigatorGitExclude(context.Background(), ws, tracked); err != nil {
		t.Fatalf("ensureNavigatorGitExclude: %v", err)
	}
}

// cloneExcludeTestRepo clones src into a new directory and returns it: the
// clone has origin/HEAD and the remote-tracking ref of the base branch.
func cloneExcludeTestRepo(t *testing.T, src string) string {
	t.Helper()
	parent := t.TempDir()
	excludeTestGit(t, parent, "clone", "-q", src, "clone")
	clone := filepath.Join(parent, "clone")
	excludeTestGit(t, clone, "config", "user.email", "test@example.com")
	excludeTestGit(t, clone, "config", "user.name", "Test User")
	return clone
}

func TestNavigatorTrackedOnBase(t *testing.T) {
	tests := []struct {
		name string
		// setup returns the project clone to ask.
		setup func(t *testing.T) string
		want  bool
	}{
		{
			name: "the base branch has the folder",
			setup: func(t *testing.T) string {
				upstream := setupIsolatedTestRepo(t)
				trackNavigatorFolder(t, upstream)
				return cloneExcludeTestRepo(t, upstream)
			},
			want: true,
		},
		{
			name: "the base branch has no folder",
			setup: func(t *testing.T) string {
				return cloneExcludeTestRepo(t, setupIsolatedTestRepo(t))
			},
		},
		{
			name: "the base branch has no folder, the checked-out branch of the clone has it",
			setup: func(t *testing.T) string {
				clone := cloneExcludeTestRepo(t, setupIsolatedTestRepo(t))
				excludeTestGit(t, clone, "checkout", "-q", "-b", "pilot/GH-1")
				trackNavigatorFolder(t, clone)
				return clone
			},
		},
		{
			name: "the remote base ref has no folder, the local base branch is ahead with it",
			setup: func(t *testing.T) string {
				clone := cloneExcludeTestRepo(t, setupIsolatedTestRepo(t))
				trackNavigatorFolder(t, clone)
				return clone
			},
		},
		{
			name: "only a local base branch exists, with the folder",
			setup: func(t *testing.T) string {
				repo := setupIsolatedTestRepo(t)
				trackNavigatorFolder(t, repo)
				excludeTestGit(t, repo, "checkout", "-q", "-b", "pilot/GH-2")
				excludeTestGit(t, repo, "rm", "-q", "-r", ".agent")
				excludeTestGit(t, repo, "commit", "-q", "-m", "drop navigator on the task branch")
				return repo
			},
			want: true,
		},
		{
			name: "only a local base branch exists, without the folder",
			setup: func(t *testing.T) string {
				return setupIsolatedTestRepo(t)
			},
		},
		{
			name: "no branch resolves: HEAD of the clone",
			setup: func(t *testing.T) string {
				repo := setupIsolatedTestRepo(t)
				excludeTestGit(t, repo, "branch", "-q", "-m", "main", "trunk")
				trackNavigatorFolder(t, repo)
				return repo
			},
			want: true,
		},
		{
			name: "a repository with no commit",
			setup: func(t *testing.T) string {
				repo := t.TempDir()
				excludeTestGit(t, repo, "init", "-q", "-b", "main")
				writeExcludeTestFile(t, repo, ".agent/DEVELOPMENT-README.md", "# Nav\n")
				return repo
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			project := tt.setup(t)
			got, err := navigatorTrackedOnBase(context.Background(), project)
			if err != nil {
				t.Fatalf("navigatorTrackedOnBase: %v", err)
			}
			if got != tt.want {
				t.Errorf("navigatorTrackedOnBase = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestNavigatorTrackedOnBase_NotARepository(t *testing.T) {
	if _, err := navigatorTrackedOnBase(context.Background(), t.TempDir()); err == nil {
		t.Fatal("navigatorTrackedOnBase of a directory with no repository: no error")
	}
}

// TestEnsureNavigatorGitExclude_ContinuationBranch: the workspace of a
// continuation run is on a task branch that already has one committed
// Navigator file; the base branch of the project has no folder. The line is
// written and `git add -A` stages no new path of the folder.
func TestEnsureNavigatorGitExclude_ContinuationBranch(t *testing.T) {
	project := setupIsolatedTestRepo(t)
	ws := cloneExcludeTestRepo(t, project)
	excludeTestGit(t, ws, "checkout", "-q", "-b", "pilot/GH-1")
	trackNavigatorFolder(t, ws)
	writeExcludeTestFile(t, ws, ".agent/knowledge/graph.json", "{}\n")
	writeExcludeTestFile(t, ws, ".agent/knowledge/memories/learnings/x.md", "learning\n")
	writeExcludeTestFile(t, ws, "main.go", "package main\n")

	if tracked, err := navigatorTrackedOnBase(context.Background(), project); err != nil || tracked {
		t.Fatalf("navigatorTrackedOnBase = %v, %v; want false, nil", tracked, err)
	}
	excludeNavigatorFromGit(context.Background(), nil, project, ws)

	if n, content := excludeLineCount(t, ws); n != 1 {
		t.Errorf("info/exclude has %d Navigator lines, want 1:\n%s", n, content)
	}
	excludeTestGit(t, ws, "add", "-A")
	staged := excludeTestGit(t, ws, "diff", "--cached", "--name-status")
	if staged != "A\tmain.go" {
		t.Errorf("git add -A staged %q, want only the new main.go", staged)
	}
}

func TestEnsureNavigatorGitExclude(t *testing.T) {
	tests := []struct {
		name      string
		tracked   bool
		noInfoDir bool
		existing  string
		calls     int
		wantLines int
		wantKeep  []string
	}{
		{name: "untracked folder gets the line", calls: 1, wantLines: 1},
		{name: "a second call adds no second line", calls: 2, wantLines: 1},
		{name: "a file with other lines keeps them", existing: "# custom\n*.tmp", calls: 1, wantLines: 1, wantKeep: []string{"# custom", "*.tmp"}},
		{name: "an absent info directory is created", noInfoDir: true, calls: 1, wantLines: 1},
		{name: "a repository that tracks the folder", tracked: true, existing: "# custom\n", calls: 2, wantLines: 0, wantKeep: []string{"# custom"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := setupIsolatedTestRepo(t)
			if tt.tracked {
				trackNavigatorFolder(t, repo)
			}
			excludePath := excludeFileOf(t, repo)
			if tt.noInfoDir {
				if err := os.RemoveAll(filepath.Dir(excludePath)); err != nil {
					t.Fatal(err)
				}
			}
			if tt.existing != "" {
				if err := os.MkdirAll(filepath.Dir(excludePath), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(excludePath, []byte(tt.existing), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			for i := 0; i < tt.calls; i++ {
				excludeForProject(t, repo, repo)
			}
			n, content := excludeLineCount(t, repo)
			if n != tt.wantLines {
				t.Errorf("info/exclude has %d Navigator lines, want %d:\n%s", n, tt.wantLines, content)
			}
			lines := strings.Split(content, "\n")
			for _, keep := range tt.wantKeep {
				found := false
				for _, l := range lines {
					if l == keep {
						found = true
					}
				}
				if !found {
					t.Errorf("info/exclude lost the line %q:\n%s", keep, content)
				}
			}
		})
	}
}

func TestEnsureNavigatorGitExclude_AddAllStagesOnlyOutside(t *testing.T) {
	repo := setupIsolatedTestRepo(t)
	excludeForProject(t, repo, repo)
	writeExcludeTestFile(t, repo, ".agent/DEVELOPMENT-README.md", "# Nav\n")
	writeExcludeTestFile(t, repo, ".agent/knowledge/memories/learnings/x.md", "learning\n")
	writeExcludeTestFile(t, repo, "main.go", "package main\n")

	excludeTestGit(t, repo, "add", "-A")
	staged := excludeTestGit(t, repo, "diff", "--cached", "--name-only")
	if staged != "main.go" {
		t.Errorf("git add -A staged %q, want only main.go", staged)
	}
}

func TestEnsureNavigatorGitExclude_TrackedFolderStagesMemory(t *testing.T) {
	repo := setupIsolatedTestRepo(t)
	trackNavigatorFolder(t, repo)
	excludeForProject(t, repo, repo)
	const memory = ".agent/knowledge/memories/learnings/new.md"
	writeExcludeTestFile(t, repo, memory, "learning\n")

	excludeTestGit(t, repo, "add", "-A")
	staged := excludeTestGit(t, repo, "diff", "--cached", "--name-only")
	if staged != memory {
		t.Errorf("git add -A staged %q, want %s", staged, memory)
	}
}

func TestEnsureNavigatorGitExclude_Worktree(t *testing.T) {
	repo := setupIsolatedTestRepo(t)
	wt := filepath.Join(t.TempDir(), "wt")
	excludeTestGit(t, repo, "worktree", "add", "-b", "pilot/GH-1", wt, "main")
	writeExcludeTestFile(t, wt, ".agent/DEVELOPMENT-README.md", "# Nav\n")

	excludeForProject(t, repo, wt)

	data, err := os.ReadFile(excludeFileOf(t, wt))
	if err != nil {
		t.Fatalf("read the info/exclude git names for the worktree: %v", err)
	}
	if !strings.Contains(string(data), navigatorGitExcludeLine+"\n") {
		t.Errorf("info/exclude of the worktree has no Navigator line:\n%s", data)
	}
	if paths := porcelainNavigatorPaths(t, wt); len(paths) > 0 {
		t.Errorf("git status in the worktree lists Navigator paths: %v", paths)
	}
}

func TestEnsureNavigatorInWorktree_UntrackedFolderStaysOutOfGitStatus(t *testing.T) {
	repo := setupIsolatedTestRepo(t)
	writeExcludeTestFile(t, repo, ".agent/DEVELOPMENT-README.md", "# Nav\n")
	writeExcludeTestFile(t, repo, ".agent/knowledge/graph.json", "{}\n")
	wt := filepath.Join(t.TempDir(), "wt")
	excludeTestGit(t, repo, "worktree", "add", "-b", "pilot/GH-2", wt, "main")

	if err := EnsureNavigatorInWorktree(repo, wt); err != nil {
		t.Fatalf("EnsureNavigatorInWorktree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(wt, ".agent", "DEVELOPMENT-README.md")); err != nil {
		t.Fatalf("Navigator not copied to the worktree: %v", err)
	}
	if paths := porcelainNavigatorPaths(t, wt); len(paths) > 0 {
		t.Errorf("git status in the worktree lists Navigator paths: %v", paths)
	}
}

// TestEnsureNavigatorGitExclude_RunAsUser: with run_as_user set the git
// commands and the write of info/exclude in an agent workspace run as the
// agent user. The fixture workspace is read-only for the test process, so a
// direct file call of the daemon would fail.
func TestEnsureNavigatorGitExclude_RunAsUser(t *testing.T) {
	f := newAgentFilesFixture(t, "")
	excludeTestGit(t, f.ws, "init", "-b", "main")
	excludeTestGit(t, f.ws, "config", "user.email", "test@example.com")
	excludeTestGit(t, f.ws, "config", "user.name", "Test User")
	writeExcludeTestFile(t, f.ws, "README.md", "# Test\n")
	excludeTestGit(t, f.ws, "add", ".")
	excludeTestGit(t, f.ws, "commit", "-m", "Initial commit")
	writeExcludeTestFile(t, f.ws, ".git/info/exclude", "# custom\n")
	f.lock(t)

	if err := ensureNavigatorGitExclude(context.Background(), f.ws, false); err != nil {
		t.Fatalf("ensureNavigatorGitExclude: %v", err)
	}
	excludePath := filepath.Join(f.ws, ".git", "info", "exclude")
	got := readTestFile(t, excludePath)
	if got != "# custom\n"+navigatorGitExcludeLine+"\n" {
		t.Errorf("info/exclude = %q", got)
	}
	calls := f.calls(t)
	found := false
	for _, c := range calls {
		if strings.HasSuffix(c, "-- git rev-parse --git-path info/exclude") {
			found = true
		}
		// The helper reads no tree of the workspace: the base branch of the
		// project decides (navigatorTrackedOnBase).
		if strings.Contains(c, " ls-tree ") {
			t.Errorf("sudo call %q reads a tree of the workspace", c)
		}
	}
	if !found {
		t.Errorf("no sudo call of git rev-parse --git-path info/exclude in %q", calls)
	}
	// The write is counted by the write script of the agent route
	// (agentWriteScript), not by each call that names the path: the read
	// script names the path too.
	writes := 0
	for _, c := range calls {
		if strings.Contains(c, " -- sh -c "+agentWriteScript+" sh "+excludePath+" ") {
			writes++
		}
	}
	if writes != 1 {
		t.Errorf("info/exclude written %d times as the agent user, want 1: %q", writes, calls)
	}
}

// TestNavigatorExcludeInAgentWorkspace: the whole path with run_as_user set.
// A project clone that does not track the folder holds a scaffold;
// EnsureNavigatorInWorktree copies it into an agent workspace (a clone of the
// project on a task branch) and writes the line as the agent user; then
// `git add -A` in the workspace stages no path of the folder and stages a
// file outside it.
func TestNavigatorExcludeInAgentWorkspace(t *testing.T) {
	f := newAgentFilesFixture(t, "")
	project := setupIsolatedTestRepo(t)
	writeExcludeTestFile(t, project, ".agent/DEVELOPMENT-README.md", "# Nav\n")
	writeExcludeTestFile(t, project, ".agent/knowledge/graph.json", "{}\n")
	writeExcludeTestFile(t, project, ".agent/knowledge/memories/learnings/x.md", "learning\n")
	excludeTestGit(t, f.root, "clone", "-q", project, f.ws)
	excludeTestGit(t, f.ws, "checkout", "-q", "-b", "pilot/GH-1")
	f.lock(t)

	if err := EnsureNavigatorInWorktree(project, f.ws); err != nil {
		t.Fatalf("EnsureNavigatorInWorktree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.ws, ".agent", "knowledge", "graph.json")); err != nil {
		t.Fatalf("Navigator not copied into the agent workspace: %v", err)
	}
	if n, content := excludeLineCount(t, f.ws); n != 1 {
		t.Errorf("info/exclude of the agent workspace has %d Navigator lines, want 1:\n%s", n, content)
	}

	var staged string
	f.asAgent(t, func() {
		writeExcludeTestFile(t, f.ws, "main.go", "package main\n")
		excludeTestGit(t, f.ws, "add", "-A")
		staged = excludeTestGit(t, f.ws, "diff", "--cached", "--name-only")
	})
	if staged != "main.go" {
		t.Errorf("git add -A in the agent workspace staged %q, want only main.go", staged)
	}
}
