package executor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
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

// excludeFromProjectForTest is ensureNavigatorGitExclude for ws with the
// answer of navigatorTrackedOnBaseBranch for project and the default branch.
func excludeFromProjectForTest(ws, project string) error {
	ctx := context.Background()
	tracked, err := navigatorTrackedForWorkspace(ctx, ws, project, "")
	if err != nil {
		return err
	}
	return ensureNavigatorGitExclude(ctx, ws, tracked)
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
				if err := excludeFromProjectForTest(repo, repo); err != nil {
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
	if err := excludeFromProjectForTest(repo, repo); err != nil {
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
	if err := excludeFromProjectForTest(repo, repo); err != nil {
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

	if err := excludeFromProjectForTest(wt, repo); err != nil {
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

	if err := EnsureNavigatorInWorktree(repo, wt, ""); err != nil {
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

	if err := excludeFromProjectForTest(f.ws, f.ws); err != nil {
		t.Fatalf("ensureNavigatorGitExclude: %v", err)
	}
	got := readTestFile(t, filepath.Join(f.ws, ".git", "info", "exclude"))
	if got != "# custom\n"+navigatorGitExcludeMark+"\n"+navigatorGitExcludeLine+"\n" {
		t.Errorf("info/exclude = %q", got)
	}
	calls := f.calls(t)
	for _, want := range []string{"-- git ls-tree --full-tree --name-only HEAD -- .agent", "-- git rev-parse --git-path info/exclude"} {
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

// baseBranchFixture is a bare remote and a seed repository that pushes to it.
// The project clone is made by clone, after the setup of a case.
type baseBranchFixture struct {
	remote string
	seed   string
}

// newBaseBranchFixture makes a bare remote whose default branch is
// defaultBranch, with one commit (README.md) pushed from the seed.
func newBaseBranchFixture(t *testing.T, defaultBranch string) *baseBranchFixture {
	t.Helper()
	for _, name := range []string{"GIT_DIR", "GIT_WORK_TREE"} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unset %s: %v", name, err)
		}
	}
	f := &baseBranchFixture{remote: t.TempDir(), seed: t.TempDir()}
	excludeTestGit(t, f.remote, "init", "--bare", "-b", defaultBranch)
	excludeTestGit(t, f.seed, "init", "-b", defaultBranch)
	excludeTestGit(t, f.seed, "config", "user.email", "test@example.com")
	excludeTestGit(t, f.seed, "config", "user.name", "Test User")
	excludeTestGit(t, f.seed, "remote", "add", "origin", f.remote)
	f.commit(t, "README.md", "initial")
	f.push(t, defaultBranch)
	return f
}

// commit writes rel in the seed on its current branch and commits it.
func (f *baseBranchFixture) commit(t *testing.T, rel, msg string) {
	t.Helper()
	writeExcludeTestFile(t, f.seed, rel, msg+"\n")
	excludeTestGit(t, f.seed, "add", "--", rel)
	excludeTestGit(t, f.seed, "commit", "-m", msg)
}

// branch makes branch in the seed from the commit from and checks it out.
func (f *baseBranchFixture) branch(t *testing.T, branch, from string) {
	t.Helper()
	excludeTestGit(t, f.seed, "checkout", "-b", branch, from)
}

func (f *baseBranchFixture) push(t *testing.T, branch string) {
	t.Helper()
	excludeTestGit(t, f.seed, "push", "origin", branch+":"+branch)
}

// clone is a project clone of the remote, with origin/HEAD set.
func (f *baseBranchFixture) clone(t *testing.T) string {
	t.Helper()
	project := filepath.Join(t.TempDir(), "project")
	excludeTestGit(t, filepath.Dir(project), "clone", f.remote, project)
	excludeTestGit(t, project, "config", "user.email", "test@example.com")
	excludeTestGit(t, project, "config", "user.name", "Test User")
	return project
}

func TestNavigatorTrackedOnBaseBranch(t *testing.T) {
	const navFile = ".agent/DEVELOPMENT-README.md"
	tests := []struct {
		name          string
		defaultBranch string
		// setup returns the project clone.
		setup   func(t *testing.T, f *baseBranchFixture) string
		base    string
		want    bool
		wantErr bool
	}{
		{
			name: "the base branch has the folder",
			setup: func(t *testing.T, f *baseBranchFixture) string {
				f.commit(t, navFile, "nav")
				f.push(t, "main")
				return f.clone(t)
			},
			base: "main", want: true,
		},
		{
			name:  "the base branch has no folder",
			setup: func(t *testing.T, f *baseBranchFixture) string { return f.clone(t) },
			base:  "main", want: false,
		},
		{
			name: "a configured base branch dev has the folder, the default branch has none",
			setup: func(t *testing.T, f *baseBranchFixture) string {
				f.branch(t, "dev", "main")
				f.commit(t, navFile, "nav on dev")
				f.push(t, "dev")
				return f.clone(t)
			},
			base: "dev", want: true,
		},
		{
			name: "the default branch has the folder, a configured base branch dev has none",
			setup: func(t *testing.T, f *baseBranchFixture) string {
				f.branch(t, "dev", "main")
				f.push(t, "dev")
				excludeTestGit(t, f.seed, "checkout", "main")
				f.commit(t, navFile, "nav on main")
				f.push(t, "main")
				return f.clone(t)
			},
			base: "dev", want: false,
		},
		{
			name: "a base branch with a slash in its name",
			setup: func(t *testing.T, f *baseBranchFixture) string {
				f.branch(t, "release/1.x", "main")
				f.commit(t, navFile, "nav on release")
				f.push(t, "release/1.x")
				return f.clone(t)
			},
			base: "release/1.x", want: true,
		},
		{
			name:          "an empty name takes a default branch with a slash in its name",
			defaultBranch: "release/1.x",
			setup: func(t *testing.T, f *baseBranchFixture) string {
				f.commit(t, navFile, "nav")
				f.push(t, "release/1.x")
				return f.clone(t)
			},
			base: "", want: true,
		},
		{
			name: "an empty name takes the default branch of the remote, not HEAD of the clone",
			setup: func(t *testing.T, f *baseBranchFixture) string {
				f.commit(t, navFile, "nav")
				f.push(t, "main")
				project := f.clone(t)
				excludeTestGit(t, project, "checkout", "-b", "other", "HEAD~1")
				return project
			},
			base: "", want: true,
		},
		{
			name: "only a local branch exists",
			setup: func(t *testing.T, f *baseBranchFixture) string {
				project := setupIsolatedTestRepo(t)
				excludeTestGit(t, project, "checkout", "-b", "dev")
				trackNavigatorFolder(t, project)
				excludeTestGit(t, project, "checkout", "main")
				return project
			},
			base: "dev", want: true,
		},
		{
			name: "a repository with no commit",
			setup: func(t *testing.T, f *baseBranchFixture) string {
				project := t.TempDir()
				excludeTestGit(t, project, "init", "-b", "main")
				return project
			},
			base: "main", want: false,
		},
		{
			name: "the remote ref of the clone is old and the remote has a new commit with the folder",
			setup: func(t *testing.T, f *baseBranchFixture) string {
				project := f.clone(t)
				f.commit(t, navFile, "nav")
				f.push(t, "main")
				return project
			},
			base: "main", want: true,
		},
		{
			name: "a remote that cannot be reached: the ref as it is",
			setup: func(t *testing.T, f *baseBranchFixture) string {
				project := f.clone(t)
				f.commit(t, navFile, "nav")
				f.push(t, "main")
				// origin/main has the folder, the local main has none.
				excludeTestGit(t, project, "fetch", "origin")
				excludeTestGit(t, project, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone"))
				return project
			},
			base: "main", want: true,
		},
		{
			name:    "a path that is no repository",
			setup:   func(t *testing.T, f *baseBranchFixture) string { return t.TempDir() },
			base:    "main",
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			def := tt.defaultBranch
			if def == "" {
				def = "main"
			}
			f := newBaseBranchFixture(t, def)
			project := tt.setup(t, f)
			got, err := navigatorTrackedOnBaseBranch(context.Background(), project, tt.base, "")
			if (err != nil) != tt.wantErr {
				t.Fatalf("navigatorTrackedOnBaseBranch(%q) error = %v, want error %v", tt.base, err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("navigatorTrackedOnBaseBranch(%q) = %v, want %v", tt.base, got, tt.want)
			}
		})
	}
}

// TestNavigatorGitExclude_ContinuationOnTaskBranch: the base branch has no
// Navigator folder, the task branch of an older run has one committed
// Navigator file, the workspace is on that task branch. The line is written
// and `git add -A` stages no new path of the folder.
func TestNavigatorGitExclude_ContinuationOnTaskBranch(t *testing.T) {
	f := newBaseBranchFixture(t, "main")
	project := f.clone(t)
	ws := filepath.Join(t.TempDir(), "ws")
	excludeTestGit(t, project, "worktree", "add", "-b", "pilot/GH-1", ws, "origin/main")
	writeExcludeTestFile(t, ws, ".agent/DEVELOPMENT-README.md", "# Nav\n")
	excludeTestGit(t, ws, "add", "-A")
	excludeTestGit(t, ws, "commit", "-m", "older run committed the Navigator folder")

	// The copy of this run brings new Navigator files.
	writeExcludeTestFile(t, ws, ".agent/knowledge/memories/learnings/new.md", "learning\n")
	writeExcludeTestFile(t, ws, ".agent/tasks/TASK-1.md", "task\n")
	writeExcludeTestFile(t, ws, "main.go", "package main\n")

	excludeNavigatorFromGit(context.Background(), nil, ws, project, "main")

	if n, content := excludeLineCount(t, ws); n != 1 {
		t.Fatalf("info/exclude has %d Navigator lines, want 1:\n%s", n, content)
	}
	excludeTestGit(t, ws, "add", "-A")
	added := excludeTestGit(t, ws, "diff", "--cached", "--name-only", "--diff-filter=A")
	for _, p := range strings.Split(added, "\n") {
		if strings.HasPrefix(p, ".agent/") {
			t.Errorf("git add -A staged the new Navigator path %s (staged: %q)", p, added)
		}
	}
	if added != "main.go" {
		t.Errorf("git add -A staged %q, want main.go", added)
	}
}

// TestNavigatorExcludeInAgentWorkspace: with run_as_user set, a project clone
// that does not track the folder and has a scaffold in it, and an agent
// workspace: after EnsureNavigatorInWorktree `git add -A` in the workspace
// stages no path of the folder and stages a file outside it.
func TestNavigatorExcludeInAgentWorkspace(t *testing.T) {
	fx := newAgentFilesFixture(t, "")
	f := newBaseBranchFixture(t, "main")
	project := f.clone(t)
	writeExcludeTestFile(t, project, ".agent/DEVELOPMENT-README.md", "# Nav\n")
	writeExcludeTestFile(t, project, ".agent/knowledge/graph.json", "{}\n")

	excludeTestGit(t, filepath.Dir(fx.ws), "clone", project, fx.ws)
	excludeTestGit(t, fx.ws, "config", "user.email", "test@example.com")
	excludeTestGit(t, fx.ws, "config", "user.name", "Test User")
	fx.lock(t)

	if err := EnsureNavigatorInWorktree(project, fx.ws, "main"); err != nil {
		t.Fatalf("EnsureNavigatorInWorktree: %v", err)
	}

	fx.asAgent(t, func() {
		if _, err := os.Stat(filepath.Join(fx.ws, ".agent", "DEVELOPMENT-README.md")); err != nil {
			t.Fatalf("Navigator not copied into the workspace: %v", err)
		}
		writeExcludeTestFile(t, fx.ws, "main.go", "package main\n")
		excludeTestGit(t, fx.ws, "add", "-A")
		staged := excludeTestGit(t, fx.ws, "diff", "--cached", "--name-only")
		if strings.Contains(staged, ".agent") {
			t.Errorf("git add -A staged Navigator paths: %q", staged)
		}
		if staged != "main.go" {
			t.Errorf("git add -A staged %q, want main.go", staged)
		}
	})
}

// writeExcludeOf writes content to the info/exclude file git names for dir.
func writeExcludeOf(t *testing.T, dir, content string) {
	t.Helper()
	p := excludeFileOf(t, dir)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// readExcludeOf is the content of the info/exclude file git names for dir.
func readExcludeOf(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(excludeFileOf(t, dir))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

// TestNavigatorGitExclude_MarkAndRemoval: the line of Pilot has its mark,
// is written one time, and removeNavigatorGitExclude takes the mark and the
// folder line after it and no other line.
func TestNavigatorGitExclude_MarkAndRemoval(t *testing.T) {
	marked := navigatorGitExcludeMark + "\n" + navigatorGitExcludeLine + "\n"
	tests := []struct {
		name     string
		existing string
		// ops: "add" is ensureNavigatorGitExclude for an untracked folder,
		// "remove" is removeNavigatorGitExclude.
		ops  []string
		want string
	}{
		{name: "the line with its mark is written one time", existing: "# custom\n", ops: []string{"add", "add"}, want: "# custom\n" + marked},
		{name: "a file with no newline at the end", existing: "*.tmp", ops: []string{"add"}, want: "*.tmp\n" + marked},
		{name: "a missing file gets the line with its mark", ops: []string{"add"}, want: marked},
		{name: "the removal takes both lines and keeps each other line", existing: "# a\n" + marked + "*.tmp\n", ops: []string{"remove"}, want: "# a\n*.tmp\n"},
		{name: "add then remove gives the file back", existing: "# custom\n*.log\n", ops: []string{"add", "remove"}, want: "# custom\n*.log\n"},
		{name: "a folder line with no mark stays", existing: "# a\n" + navigatorGitExcludeLine + "\n*.tmp\n", ops: []string{"remove"}, want: "# a\n" + navigatorGitExcludeLine + "\n*.tmp\n"},
		{name: "a folder line with no mark gets no second line", existing: navigatorGitExcludeLine + "\n", ops: []string{"add"}, want: navigatorGitExcludeLine + "\n"},
		{name: "a mark before another line stays", existing: navigatorGitExcludeMark + "\n*.log\n", ops: []string{"remove"}, want: navigatorGitExcludeMark + "\n*.log\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := setupIsolatedTestRepo(t)
			if tt.existing != "" {
				writeExcludeOf(t, repo, tt.existing)
			} else if err := os.Remove(excludeFileOf(t, repo)); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			ctx := context.Background()
			for _, op := range tt.ops {
				var err error
				if op == "add" {
					err = ensureNavigatorGitExclude(ctx, repo, false)
				} else {
					err = removeNavigatorGitExclude(ctx, repo)
				}
				if err != nil {
					t.Fatalf("%s: %v", op, err)
				}
			}
			if got := readExcludeOf(t, repo); got != tt.want {
				t.Errorf("info/exclude = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestNavigatorGitExclude_TrackedLaterStagesNewMemory: a repository with the
// marked line whose base branch now tracks the folder. After the helper `git
// add -A` stages a new file of the folder.
func TestNavigatorGitExclude_TrackedLaterStagesNewMemory(t *testing.T) {
	repo := setupIsolatedTestRepo(t)
	writeExcludeOf(t, repo, "# custom\n")
	if err := excludeFromProjectForTest(repo, repo); err != nil {
		t.Fatal(err)
	}
	if n, content := excludeLineCount(t, repo); n != 1 {
		t.Fatalf("info/exclude has %d Navigator lines before the folder is tracked, want 1:\n%s", n, content)
	}
	writeExcludeTestFile(t, repo, ".agent/DEVELOPMENT-README.md", "# Nav\n")
	excludeTestGit(t, repo, "add", "-f", ".agent")
	excludeTestGit(t, repo, "commit", "-m", "track navigator")

	if err := excludeFromProjectForTest(repo, repo); err != nil {
		t.Fatal(err)
	}
	if got := readExcludeOf(t, repo); got != "# custom\n" {
		t.Errorf("info/exclude = %q, want the user line only", got)
	}
	const memory = ".agent/knowledge/memories/learnings/new.md"
	writeExcludeTestFile(t, repo, memory, "learning\n")
	excludeTestGit(t, repo, "add", "-A")
	if staged := excludeTestGit(t, repo, "diff", "--cached", "--name-only"); staged != memory {
		t.Errorf("git add -A staged %q, want %s", staged, memory)
	}
}

// TestNavigatorGitExclude_ConcurrentWorktrees: two goroutines change the
// shared info/exclude file of two worktrees of one clone 50 times each. The
// user line stays and the folder line is there one time.
func TestNavigatorGitExclude_ConcurrentWorktrees(t *testing.T) {
	repo := setupIsolatedTestRepo(t)
	writeExcludeOf(t, repo, "# user line\n")
	var wts []string
	for i, name := range []string{"wt1", "wt2"} {
		wt := filepath.Join(t.TempDir(), name)
		excludeTestGit(t, repo, "worktree", "add", "-b", "pilot/GH-"+string(rune('1'+i)), wt, "main")
		wts = append(wts, wt)
	}
	if excludeFileOf(t, wts[0]) != excludeFileOf(t, wts[1]) {
		t.Fatalf("the worktrees name two info/exclude files: %s, %s", excludeFileOf(t, wts[0]), excludeFileOf(t, wts[1]))
	}

	ctx := context.Background()
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for i, wt := range wts {
		wg.Add(1)
		go func(i int, wt string) {
			defer wg.Done()
			for n := 0; n < 50; n++ {
				// The second goroutine removes the line every other round
				// and ends with an add.
				var err error
				if i == 1 && n%2 == 0 {
					err = removeNavigatorGitExclude(ctx, wt)
				} else {
					err = ensureNavigatorGitExclude(ctx, wt, false)
				}
				if err != nil {
					errs <- err
					return
				}
			}
		}(i, wt)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	content := readExcludeOf(t, repo)
	if !strings.HasPrefix(content, "# user line\n") {
		t.Errorf("info/exclude lost the user line:\n%s", content)
	}
	if n, _ := excludeLineCount(t, repo); n != 1 {
		t.Errorf("info/exclude has %d Navigator lines, want 1:\n%s", n, content)
	}
	if n := strings.Count(content, navigatorGitExcludeMark); n != 1 {
		t.Errorf("info/exclude has %d marks, want 1:\n%s", n, content)
	}
}

// TestPreparePooledWorktree_NavigatorFolder: a pooled worktree with the
// line of Pilot and a file of the last task in the Navigator folder. After
// preparePooledWorktree the file is gone; a folder the base branch tracks
// keeps its tracked files.
func TestPreparePooledWorktree_NavigatorFolder(t *testing.T) {
	const left = ".agent/tasks/TASK-OLD.md"
	const trackedFile = ".agent/DEVELOPMENT-README.md"
	tests := []struct {
		name    string
		tracked bool
	}{
		{name: "the base branch does not track the folder"},
		{name: "the base branch tracks the folder", tracked: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := setupIsolatedTestRepoWithRemote(t, "main")
			if tt.tracked {
				trackNavigatorFolder(t, repo)
				excludeTestGit(t, repo, "push", "origin", "HEAD:main")
			}
			wt := filepath.Join(t.TempDir(), "pool-0")
			excludeTestGit(t, repo, "worktree", "add", "--detach", wt, "origin/main")

			// The last task: the line of Pilot (written before the base
			// branch tracked the folder) and a file of its own.
			writeExcludeOf(t, repo, navigatorGitExcludeMark+"\n"+navigatorGitExcludeLine+"\n")
			writeExcludeTestFile(t, wt, left, "old task\n")
			if paths := porcelainNavigatorPaths(t, wt); len(paths) > 0 {
				t.Fatalf("the left file is not ignored: %v", paths)
			}

			m := NewWorktreeManager(repo)
			if err := m.preparePooledWorktree(context.Background(), &PooledWorktree{Path: wt}, "pilot/GH-9", ""); err != nil {
				t.Fatalf("preparePooledWorktree: %v", err)
			}
			if _, err := os.Stat(filepath.Join(wt, filepath.FromSlash(left))); !os.IsNotExist(err) {
				t.Errorf("the file of the last task is still there (stat error %v)", err)
			}
			_, err := os.Stat(filepath.Join(wt, filepath.FromSlash(trackedFile)))
			if tt.tracked && err != nil {
				t.Errorf("the tracked file is gone: %v", err)
			}
			if !tt.tracked && !os.IsNotExist(err) {
				t.Errorf("the untracked folder is still there (stat error %v)", err)
			}
		})
	}
}

// TestMaybeInitNavigator_FailedScaffoldGetsExcludeLine: a scaffold that
// fails in the middle (a file where a folder of the scaffold goes). The
// exclude line exists after maybeInitNavigator returns its error.
func TestMaybeInitNavigator_FailedScaffoldGetsExcludeLine(t *testing.T) {
	repo := setupIsolatedTestRepo(t)
	writeExcludeTestFile(t, repo, ".agent/tasks", "a file, not a folder\n")
	r := newBootstrapRunner(&bootstrapFakeBackend{}, "")

	if err := r.maybeInitNavigator(context.Background(), repo, repo, ""); err == nil {
		t.Fatal("maybeInitNavigator returned no error for a scaffold that cannot be written")
	}
	if n, content := excludeLineCount(t, repo); n != 1 {
		t.Errorf("info/exclude has %d Navigator lines after the failed scaffold, want 1:\n%s", n, content)
	}
	if paths := porcelainNavigatorPaths(t, repo); len(paths) > 0 {
		t.Errorf("git status lists Navigator paths of the failed scaffold: %v", paths)
	}
}

// TestNavigatorGitExclude_GitErrorText: an error of a git command carries
// the message of git, not only the exit status.
func TestNavigatorGitExclude_GitErrorText(t *testing.T) {
	notRepo := t.TempDir()
	ctx := context.Background()
	tests := []struct {
		name string
		run  func() error
	}{
		{name: "ensureNavigatorGitExclude", run: func() error { return ensureNavigatorGitExclude(ctx, notRepo, false) }},
		{name: "removeNavigatorGitExclude", run: func() error { return removeNavigatorGitExclude(ctx, notRepo) }},
		{name: "navigatorTrackedOnBaseBranch", run: func() error {
			_, err := navigatorTrackedOnBaseBranch(ctx, notRepo, "main", "")
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(notRepo))
			err := tt.run()
			if err == nil {
				t.Fatal("no error outside a repository")
			}
			if !strings.Contains(strings.ToLower(err.Error()), "not a git repository") {
				t.Errorf("error %q holds no part of the message of git", err)
			}
		})
	}
}

// TestNavigatorGitExclude_ProjectInSubdirectory: a project in a subdirectory
// of its repository with its own Navigator folder, and a Navigator folder at
// the repository root that the base branch tracks. The folder of the project
// stays out of git status; a new file of the root folder is still staged.
func TestNavigatorGitExclude_ProjectInSubdirectory(t *testing.T) {
	repo := setupIsolatedTestRepo(t)
	trackNavigatorFolder(t, repo)
	project := filepath.Join(repo, "services", "api")
	writeExcludeTestFile(t, project, "main.go", "package main\n")
	excludeTestGit(t, repo, "add", "services")
	excludeTestGit(t, repo, "commit", "-m", "add the project")
	writeExcludeTestFile(t, project, ".agent/DEVELOPMENT-README.md", "# Nav\n")
	writeExcludeTestFile(t, project, ".agent/knowledge/graph.json", "{}\n")

	excludeNavigatorFromGit(context.Background(), nil, project, project, "")

	wantLine := "/services/api/.agent/"
	if got := readExcludeOf(t, project); !strings.Contains(got, navigatorGitExcludeMark+"\n"+wantLine+"\n") {
		t.Errorf("info/exclude has no marked line %s:\n%s", wantLine, got)
	}
	for _, line := range strings.Split(excludeTestGit(t, repo, "status", "--porcelain", "--untracked-files=all"), "\n") {
		if strings.Contains(line, "services/api/.agent") {
			t.Errorf("git status lists a path of the folder of the project: %s", line)
		}
	}
	const memory = ".agent/knowledge/memories/learnings/new.md"
	writeExcludeTestFile(t, repo, memory, "learning\n")
	excludeTestGit(t, repo, "add", "-A")
	if staged := excludeTestGit(t, repo, "diff", "--cached", "--name-only"); staged != memory {
		t.Errorf("git add -A staged %q, want %s", staged, memory)
	}
}
