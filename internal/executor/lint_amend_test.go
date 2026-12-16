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

// TestLintAmendStagesOnlyStageablePaths covers GH-7136: the amend after a lint
// auto-fix stages the paths of the commit step (stageablePaths), not each
// untracked file of the workspace (git add -A).
func TestLintAmendStagesOnlyStageablePaths(t *testing.T) {
	excluded := []string{".agent/tasks/TASK-1.md", ".claude/notes.md", "deps.lock"}

	tests := []struct {
		name      string
		changeGo  bool
		wantAmend bool
	}{
		{name: "a changed Go file and excluded files: the Go file only", changeGo: true, wantAmend: true},
		{name: "only excluded files: HEAD keeps its commit", changeGo: false, wantAmend: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, ws := lintWorkspace(t)
			writeTestFile(t, filepath.Join(ws, "main.go"), "package main\n")
			wsGit(t, ws, "add", "main.go")
			wsGit(t, ws, "commit", "-q", "-m", "feat: main")
			before := wsGit(t, ws, "rev-parse", "HEAD")

			for _, rel := range excluded {
				writeTestFile(t, filepath.Join(ws, rel), "x\n")
			}
			if tt.changeGo {
				writeTestFile(t, filepath.Join(ws, "main.go"), "package main\n\nfunc main() {}\n")
			}

			if err := NewGitOperations(ws).stageAndAmendCommit(context.Background(), "unused"); err != nil {
				t.Fatalf("stageAndAmendCommit: %v", err)
			}

			after := wsGit(t, ws, "rev-parse", "HEAD")
			if !tt.wantAmend {
				if after != before {
					t.Fatalf("HEAD = %s, want the commit %s unchanged", after, before)
				}
				return
			}
			if after == before {
				t.Fatal("HEAD was not amended")
			}
			files := strings.Fields(wsGit(t, ws, "show", "--name-only", "--format=", "HEAD"))
			if !slices.Contains(files, "main.go") {
				t.Errorf("files of HEAD = %v, want main.go", files)
			}
			for _, rel := range excluded {
				if slices.Contains(files, rel) {
					t.Errorf("files of HEAD = %v, hold the excluded path %s", files, rel)
				}
			}
			if dirty := wsGit(t, ws, "diff", "HEAD", "--", "main.go"); dirty != "" {
				t.Errorf("main.go differs from HEAD after the amend:\n%s", dirty)
			}
		})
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

// TestLintAmendStagesDeletedFile covers GH-7136 point 4: git add -- with the
// path of a deleted tracked file stages the deletion.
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
