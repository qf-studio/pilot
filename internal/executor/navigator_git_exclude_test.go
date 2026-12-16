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
				if err := ensureNavigatorGitExclude(context.Background(), repo); err != nil {
					t.Fatalf("call %d: %v", i+1, err)
				}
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
	if err := ensureNavigatorGitExclude(context.Background(), repo); err != nil {
		t.Fatal(err)
	}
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
	if err := ensureNavigatorGitExclude(context.Background(), repo); err != nil {
		t.Fatal(err)
	}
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

	if err := ensureNavigatorGitExclude(context.Background(), wt); err != nil {
		t.Fatal(err)
	}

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

	if err := ensureNavigatorGitExclude(context.Background(), f.ws); err != nil {
		t.Fatalf("ensureNavigatorGitExclude: %v", err)
	}
	got := readTestFile(t, filepath.Join(f.ws, ".git", "info", "exclude"))
	if got != "# custom\n"+navigatorGitExcludeLine+"\n" {
		t.Errorf("info/exclude = %q", got)
	}
	calls := f.calls(t)
	for _, want := range []string{"-- git ls-tree --name-only HEAD -- .agent", "-- git rev-parse --git-path info/exclude"} {
		found := false
		for _, c := range calls {
			if strings.HasSuffix(c, want) {
				found = true
			}
		}
		if !found {
			t.Errorf("no sudo call %q in %q", want, calls)
		}
	}
	writes := 0
	for _, c := range calls {
		if strings.Contains(c, " -- sh -c ") && strings.Contains(c, filepath.Join(f.ws, ".git", "info", "exclude")) {
			writes++
		}
	}
	if writes == 0 {
		t.Errorf("info/exclude was not read or written as the agent user: %q", calls)
	}
}
