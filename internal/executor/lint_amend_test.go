package executor

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// amendTreeFiles is the file list of HEAD in ws, read with ls-tree: no output
// that depends on the rename setting of the host.
func amendTreeFiles(t *testing.T, ws string) []string {
	t.Helper()
	return strings.Split(wsGit(t, ws, "ls-tree", "-r", "--name-only", "HEAD"), "\n")
}

// amendStatus is the line of `git status --porcelain` for rel in ws; "" when
// the file on the disk is the file of HEAD.
func amendStatus(t *testing.T, ws, rel string) string {
	t.Helper()
	return wsGit(t, ws, "status", "--porcelain", "--untracked-files=all", "--", rel)
}

// TestLintAmendStagesEachChange covers GH-7136 and GH-7147: the amend after a
// lint auto-fix stages each change of the workspace (git add -A) and then
// takes only the new files of the excluded folders out of the index. A
// deletion in the index, a rename with a space as the third character of the
// old path and a change of a tracked file of an excluded folder enter the
// commit; an untracked or force-staged new file of an excluded folder stays
// out of it and on the disk.
func TestLintAmendStagesEachChange(t *testing.T) {
	const fixedGo = "package main\n\nfunc main() {}\n"
	untrackedExcluded := []string{".agent/tasks/TASK-1.md", ".claude/notes.md", "deps.lock"}

	tests := []struct {
		name string
		// tracked are the files of the commit that the amend rewrites, next
		// to main.go.
		tracked map[string]string
		// change runs after that commit, as the lint fix.
		change       func(t *testing.T, ws string)
		wantInHead   []string
		wantNotHead  []string
		wantOnDisk   []string
		wantSameHead bool
	}{
		{
			name:    "a tracked file removed with git rm and a changed Go file",
			tracked: map[string]string{"old.go": "package main\n"},
			change: func(t *testing.T, ws string) {
				wsGit(t, ws, "rm", "-q", "old.go")
				writeTestFile(t, filepath.Join(ws, "main.go"), fixedGo)
			},
			wantInHead:  []string{"main.go"},
			wantNotHead: []string{"old.go"},
		},
		{
			name:    "a changed tracked Go file under the build folder",
			tracked: map[string]string{"build/gen.go": "package build\n"},
			change: func(t *testing.T, ws string) {
				writeTestFile(t, filepath.Join(ws, "build/gen.go"), "package build\n\nvar X = 1\n")
			},
			wantInHead: []string{"build/gen.go"},
		},
		{
			name: "untracked Navigator, Claude and lock files and a changed Go file",
			change: func(t *testing.T, ws string) {
				for _, rel := range untrackedExcluded {
					writeTestFile(t, filepath.Join(ws, rel), "x\n")
				}
				writeTestFile(t, filepath.Join(ws, "main.go"), fixedGo)
			},
			wantInHead:  []string{"main.go"},
			wantNotHead: untrackedExcluded,
			wantOnDisk:  untrackedExcluded,
		},
		{
			name: "a Navigator file staged with git add -f",
			change: func(t *testing.T, ws string) {
				writeTestFile(t, filepath.Join(ws, ".agent/forced.md"), "x\n")
				wsGit(t, ws, "add", "-f", ".agent/forced.md")
				writeTestFile(t, filepath.Join(ws, "main.go"), fixedGo)
			},
			wantInHead:  []string{"main.go"},
			wantNotHead: []string{".agent/forced.md"},
			wantOnDisk:  []string{".agent/forced.md"},
		},
		{
			name:    "a changed tracked file of a tracked Navigator folder",
			tracked: map[string]string{".agent/notes.md": "one\n"},
			change: func(t *testing.T, ws string) {
				writeTestFile(t, filepath.Join(ws, ".agent/notes.md"), "two\n")
			},
			wantInHead: []string{".agent/notes.md"},
		},
		{
			name:    "a rename with a space as the third character of the old path",
			tracked: map[string]string{"ab c/file.go": "package abc\n"},
			change: func(t *testing.T, ws string) {
				if err := os.MkdirAll(filepath.Join(ws, "internal"), 0o755); err != nil {
					t.Fatal(err)
				}
				wsGit(t, ws, "mv", "ab c/file.go", "internal/moved.go")
			},
			wantInHead:  []string{"internal/moved.go"},
			wantNotHead: []string{"ab c/file.go"},
		},
		{
			name: "only new excluded files: HEAD keeps its commit",
			change: func(t *testing.T, ws string) {
				for _, rel := range untrackedExcluded {
					writeTestFile(t, filepath.Join(ws, rel), "x\n")
				}
			},
			wantNotHead:  untrackedExcluded,
			wantOnDisk:   untrackedExcluded,
			wantSameHead: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, ws := lintWorkspace(t)
			writeTestFile(t, filepath.Join(ws, "main.go"), "package main\n")
			for rel, content := range tt.tracked {
				writeTestFile(t, filepath.Join(ws, rel), content)
			}
			wsGit(t, ws, "add", "-A")
			wsGit(t, ws, "commit", "-q", "-m", "feat: main")
			before := wsGit(t, ws, "rev-parse", "HEAD")
			tt.change(t, ws)

			if err := NewGitOperations(ws).stageAndAmendCommit(context.Background(), "unused"); err != nil {
				t.Fatalf("stageAndAmendCommit: %v", err)
			}

			after := wsGit(t, ws, "rev-parse", "HEAD")
			if tt.wantSameHead && after != before {
				t.Errorf("HEAD = %s, want the commit %s unchanged", after, before)
			}
			if !tt.wantSameHead && after == before {
				t.Error("HEAD was not amended")
			}
			files := amendTreeFiles(t, ws)
			for _, rel := range tt.wantInHead {
				if !slices.Contains(files, rel) {
					t.Errorf("files of HEAD = %q, want %s", files, rel)
				}
				if st := amendStatus(t, ws, rel); st != "" {
					t.Errorf("%s differs from HEAD after the amend: %q", rel, st)
				}
			}
			for _, rel := range tt.wantNotHead {
				if slices.Contains(files, rel) {
					t.Errorf("files of HEAD = %q, hold %s", files, rel)
				}
			}
			for _, rel := range tt.wantOnDisk {
				if _, err := os.Stat(filepath.Join(ws, rel)); err != nil {
					t.Errorf("%s is not on the disk after the amend: %v", rel, err)
				}
				if st := amendStatus(t, ws, rel); st != "?? "+rel {
					t.Errorf("status of %s = %q, want an untracked file", rel, st)
				}
			}
		})
	}
}

// mutation pin: stageAndAmendCommit without the call of unstageHookSettings -> this test fails
//
// TestLintAmendLeavesOutStagedHookSettings (GH-6676, GH-7147): a project that
// tracks the settings file, and a change of the file that the session staged
// before the amend. While the file holds the entries of the daemon, the amend
// commits the lint fix and HEAD keeps the tracked settings file; the change
// stays on the disk. A tracked file is never a new excluded path, so only
// unstageHookSettings takes it out.
func TestLintAmendLeavesOutStagedHookSettings(t *testing.T) {
	_, ws := lintWorkspace(t)
	writeTestFile(t, filepath.Join(ws, ".claude", "settings.json"), trackedHookSettings)
	writeTestFile(t, filepath.Join(ws, "main.go"), "package main\n")
	wsGit(t, ws, "add", "-A")
	wsGit(t, ws, "commit", "-q", "-m", "feat: main")

	const hooked = `{"hooks":{"Stop":[]}}`
	writeTestFile(t, filepath.Join(ws, ".claude", "settings.json"), hooked)
	wsGit(t, ws, "add", ".claude/settings.json")
	writeTestFile(t, filepath.Join(ws, "main.go"), "package main\n\nfunc main() {}\n")
	g := NewGitOperations(ws)
	g.hookSettingsLeftChanged = func() bool { return true }

	if err := g.stageAndAmendCommit(context.Background(), "unused"); err != nil {
		t.Fatalf("stageAndAmendCommit: %v", err)
	}
	if st := amendStatus(t, ws, "main.go"); st != "" {
		t.Errorf("main.go differs from HEAD after the amend: %q", st)
	}
	if got := wsGit(t, ws, "show", "HEAD:.claude/settings.json"); got+"\n" != trackedHookSettings {
		t.Errorf("settings file of HEAD = %q, want the tracked content %q", got, trackedHookSettings)
	}
	if staged := wsGit(t, ws, "diff", "--cached", "--name-only"); staged != "" {
		t.Errorf("staged leftover after the amend: %q", staged)
	}
	if got := readTestFile(t, filepath.Join(ws, ".claude", "settings.json")); got != hooked {
		t.Errorf("settings file on the disk = %q, want %q", got, hooked)
	}
}

// TestStageablePaths covers GH-7136: the second entry of a rename (the old
// path with no status prefix) is not in the list and gives no cut text, a
// deleted tracked file is, an excluded path is not.
func TestStageablePaths(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, ws string)
		want  []string
	}{
		{
			name: "a rename gives the new path one time",
			setup: func(t *testing.T, ws string) {
				wsGit(t, ws, "mv", "internal/oldname.go", "internal/newname.go")
			},
			want: []string{"internal/newname.go"},
		},
		{
			name: "a deleted tracked file is in the list",
			setup: func(t *testing.T, ws string) {
				if err := os.Remove(filepath.Join(ws, "internal/oldname.go")); err != nil {
					t.Fatal(err)
				}
			},
			want: []string{"internal/oldname.go"},
		},
		{
			name: "an excluded path is not in the list",
			setup: func(t *testing.T, ws string) {
				writeTestFile(t, filepath.Join(ws, ".agent/tasks/TASK-1.md"), "x\n")
				writeTestFile(t, filepath.Join(ws, "internal/oldname.go"), "package internal\n\nvar X = 1\n")
			},
			want: []string{"internal/oldname.go"},
		},
		{
			name:  "a clean tree gives no path",
			setup: func(t *testing.T, ws string) {},
			want:  nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, ws := lintWorkspace(t)
			writeTestFile(t, filepath.Join(ws, "internal/oldname.go"), "package internal\n")
			wsGit(t, ws, "add", "internal/oldname.go")
			wsGit(t, ws, "commit", "-q", "-m", "feat: oldname")
			tt.setup(t, ws)

			got, err := NewGitOperations(ws).stageablePaths(context.Background())
			if err != nil {
				t.Fatalf("stageablePaths: %v", err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("stageablePaths = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestLintAmendStagesDeletedFile covers GH-7136 point 4: the amend stages the
// deletion of a tracked file that is gone from the disk.
func TestLintAmendStagesDeletedFile(t *testing.T) {
	_, ws := lintWorkspace(t)
	// go.mod is in the first commit; the last commit (the one the amend
	// rewrites) adds main.go, so the amend is not empty.
	writeTestFile(t, filepath.Join(ws, "main.go"), "package main\n")
	wsGit(t, ws, "add", "main.go")
	wsGit(t, ws, "commit", "-q", "-m", "feat: main")
	if err := os.Remove(filepath.Join(ws, "go.mod")); err != nil {
		t.Fatal(err)
	}

	if err := NewGitOperations(ws).stageAndAmendCommit(context.Background(), "unused"); err != nil {
		t.Fatalf("stageAndAmendCommit: %v", err)
	}
	if tracked := wsGit(t, ws, "ls-tree", "--name-only", "HEAD", "go.mod"); tracked != "" {
		t.Errorf("HEAD still holds go.mod (%q); the deletion was not staged", tracked)
	}
	if status := wsGit(t, ws, "status", "--porcelain"); status != "" {
		t.Errorf("status after the amend = %q, want a clean tree", status)
	}
}
