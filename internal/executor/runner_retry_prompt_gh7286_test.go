package executor

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/qf-studio/pilot/internal/procgroup"
)

const (
	gh7286Reset      = "reset to the clean pre-attempt baseline"
	gh7286OnTop      = "## Changes That The Reset Removed"
	gh7286NoChange   = "No change outside .agent and .claude was found."
	gh7286AgentState = "The reset also undid any changes below .agent and .claude to files that git tracks."
	gh7286NewFiles   = "New files that git did not track."
)

// directRetry is one run in direct mode against a clone. Session n runs
// sessions[n-1]; the first failures gate runs fail with feedback.
type directRetry struct {
	sessions []func()
	failures int
	feedback string
	// beforeGateFails runs in a gate run that fails, just before the capture.
	beforeGateFails func()
	captureTimeout  time.Duration
}

// run gives the prompt of each session.
func (d directRetry) run(t *testing.T, dir string) []string {
	t.Helper()
	setUpFakeGhPRCreatePATH(t)
	backend := &recordingRetryBackend{run: func(_ context.Context, call int, opts ExecuteOptions) (*BackendResult, error) {
		if call > len(d.sessions) {
			return nil, fmt.Errorf("session %d in %s is one too many", call, opts.ProjectPath)
		}
		d.sessions[call-1]()
		return &BackendResult{Success: true, Output: "done"}, nil
	}}
	runner := newGH4964Runner(backend)
	runner.retryCaptureTimeout = d.captureTimeout
	checker := &gh5718Checker{fn: func(call int) (*QualityOutcome, error) {
		if call > d.failures {
			return &QualityOutcome{Passed: true}, nil
		}
		if d.beforeGateFails != nil {
			d.beforeGateFails()
		}
		return &QualityOutcome{ShouldRetry: true, RetryFeedback: d.feedback}, nil
	}}
	runner.qualityCheckerFactory = func(string, string, string) QualityChecker { return checker }

	result, err := runner.Execute(context.Background(), newGH4964Task("GH-7286", "pilot/GH-7286-retry", dir))
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !result.Success {
		t.Fatalf("the task failed: %s", result.Error)
	}
	prompts := backend.recordedPrompts()
	if len(prompts) != len(d.sessions) {
		t.Fatalf("%d sessions, want %d", len(prompts), len(d.sessions))
	}
	return prompts
}

// commitFiles writes files (a path and its content in turn) and commits them.
func commitFiles(t *testing.T, dir, message string, files ...string) {
	t.Helper()
	for i := 0; i+1 < len(files); i += 2 {
		writeTestFile(t, filepath.Join(dir, files[i]), files[i+1])
		runGit(t, dir, "add", "-f", "--", files[i])
	}
	runGit(t, dir, "commit", "-m", message)
}

// retryRepo is a clone whose main, also on the remote, holds files.
func retryRepo(t *testing.T, files ...string) string {
	t.Helper()
	dir, _ := setupFreshnessRepo(t)
	if len(files) > 0 {
		commitFiles(t, dir, "tracked files", files...)
		runGit(t, dir, "push", "origin", "main")
	}
	return dir
}

// wantPrompt checks which texts a prompt holds and which it does not hold.
func wantPrompt(t *testing.T, prompt string, want, forbidden []string) {
	t.Helper()
	for _, s := range want {
		if !strings.Contains(prompt, s) {
			t.Errorf("the prompt does not hold %q:\n%s", s, prompt)
		}
	}
	for _, s := range forbidden {
		if strings.Contains(prompt, s) {
			t.Errorf("the prompt holds %q:\n%s", s, prompt)
		}
	}
}

// TestRunner_DirectRetryPrompt_AdoptedThenTwoFailedGates pins GH-7286: with an
// adopted commit, the prompt of the second retry shows the work of the first
// retry, which the reset removed.
//
// mutation pin: no capture from the adopted commit to the working tree -> this test fails
func TestRunner_DirectRetryPrompt_AdoptedThenTwoFailedGates(t *testing.T) {
	dir := retryRepo(t)
	prompts := directRetry{
		sessions: []func(){
			func() { writeUncommittedFile(t, dir, "adopted.go") },
			func() { commitFiles(t, dir, "fix: first retry", "first_retry.go", "package firstretry\n") },
			func() { commitFiles(t, dir, "fix: second retry", "second_retry.go", "package x\n") },
		},
		failures: 2,
		feedback: "the build fails",
	}.run(t, dir)

	wantPrompt(t, prompts[1],
		[]string{"adopted.go", "stays at HEAD as the baseline", gh7286AgentState},
		[]string{"discarded", gh7286OnTop})
	wantPrompt(t, prompts[2],
		[]string{gh7286OnTop, "The reset removed changes on top of the adopted commit.", "+package firstretry", `- A "first_retry.go"`, `- A "adopted.go"`},
		[]string{"discarded", gh7286Reset})
}

// TestRunner_DirectRetryPrompt_AdoptedWithAgentState: a tracked settings file
// that Pilot changed is not a change of an attempt.
func TestRunner_DirectRetryPrompt_AdoptedWithAgentState(t *testing.T) {
	dir := retryRepo(t, ".claude/settings.json", "{}\n")
	settings := filepath.Join(dir, ".claude", "settings.json")
	prompts := directRetry{
		sessions: []func(){
			func() { writeUncommittedFile(t, dir, "adopted.go") },
			func() { commitFiles(t, dir, "fix: retry", "retry.go", "package x\n") },
		},
		failures:        1,
		beforeGateFails: func() { writeTestFile(t, settings, `{"hooks":1}`+"\n") },
	}.run(t, dir)
	wantPrompt(t, prompts[1], []string{"adopted.go", gh7286AgentState}, []string{gh7286OnTop, "settings.json", "discarded"})
}

// TestRunner_DirectRetryPrompt_Paths pins what the prompt of a retry shows of an
// attempt that the reset removed.
func TestRunner_DirectRetryPrompt_Paths(t *testing.T) {
	long := strings.Repeat("a long line of the plan\n", 2000)
	tests := []struct {
		name            string
		tracked         []string
		session         func(t *testing.T, dir string)
		want, forbidden []string
	}{
		{
			name: "a new file by name and not by content",
			session: func(t *testing.T, dir string) {
				commitFiles(t, dir, "feat: attempt", "feature.go", "package feature\n")
				writeTestFile(t, filepath.Join(dir, "notes.txt"), "content-of-the-new-file\n")
			},
			want:      []string{"+package feature", gh7286NewFiles, `- "notes.txt"`, gh7286Reset, gh7286AgentState},
			forbidden: []string{"content-of-the-new-file", "DIFFERENT solution that", "Do NOT retry the same strategy", "FAILED"},
		},
		{
			name:    "agent state and a lock file are not in the diff",
			tracked: []string{".agent/plan.md", "old\n"},
			session: func(t *testing.T, dir string) {
				commitFiles(t, dir, "feat: attempt", ".agent/plan.md", long, "package-lock.json", "{\"lock\": 1}\n", "feature.go", "package feature\n")
			},
			want:      []string{"+package feature", `- A "feature.go"`, `- A "package-lock.json"`},
			forbidden: []string{"a long line of the plan", `{"lock": 1}`, "plan.md", "truncated"},
		},
		{
			name:    "only agent state",
			tracked: []string{".agent/plan.md", "old\n"},
			session: func(t *testing.T, dir string) {
				commitFiles(t, dir, "docs: attempt", ".agent/plan.md", "new\n")
			},
			want:      []string{gh7286NoChange, gh7286AgentState},
			forbidden: []string{"plan.md", "diff above", "could not be read"},
		},
		{
			name: "a new file that the reset keeps",
			session: func(t *testing.T, dir string) {
				commitFiles(t, dir, "feat: attempt", "feature.go", "package feature\n")
				writeTestFile(t, filepath.Join(dir, "internal", "build", "new.go"), "package build\n")
				writeTestFile(t, filepath.Join(dir, "other.go"), "package other\n")
			},
			want:      []string{gh7286NewFiles, `- "other.go"`},
			forbidden: []string{"build/new.go"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := retryRepo(t, tt.tracked...)
			prompts := directRetry{
				sessions: []func(){
					func() { tt.session(t, dir) },
					func() { commitFiles(t, dir, "fix: retry", "retry.go", "package x\n") },
				},
				failures: 1,
			}.run(t, dir)
			wantPrompt(t, prompts[1], tt.want, tt.forbidden)
		})
	}
}

// TestRunner_DirectRetryPrompt_HangingCleanFilter: a clean filter that hangs
// with a child costs one limit of the capture, and the retry goes on. The prompt
// still names the new file that the reset removed (GH-7298).
//
// mutation pin: a plain Run in boundedDiff -> this test fails
// mutation pin: the diff before the untracked files in captureAttempt -> this test fails
func TestRunner_DirectRetryPrompt_HangingCleanFilter(t *testing.T) {
	if !procgroup.Supported {
		t.Skip("no process groups on this system")
	}
	dir := retryRepo(t, ".gitattributes", "*.slow filter=slow\n", "data.slow", "one\n")
	tmp := t.TempDir()
	flag, pidFile, filter := filepath.Join(tmp, "hang"), filepath.Join(tmp, "child.pid"), filepath.Join(tmp, "filter.sh")
	// The first call takes the flag and hangs, each other call is a cat.
	writeTestFile(t, filter, fmt.Sprintf("#!/bin/sh\nrm '%s' 2>/dev/null || exec cat\nsleep 30 &\necho $! > '%s'\nwait\n", flag, pidFile))
	runGit(t, dir, "config", "filter.slow.clean", "sh '"+filter+"'")

	const limit = time.Second
	var failed time.Time
	var untilRetry time.Duration
	prompts := directRetry{
		sessions: []func(){
			func() {
				commitFiles(t, dir, "feat: attempt", "feature.go", "package feature\n")
				writeTestFile(t, filepath.Join(dir, "notes.txt"), "new\n")
			},
			func() {
				untilRetry = time.Since(failed)
				if _, err := os.Stat(filepath.Join(dir, ".git", "index.lock")); !os.IsNotExist(err) {
					t.Errorf("index.lock is left: %v", err)
				}
				commitFiles(t, dir, "fix: retry", "retry.go", "package x\n")
			},
		},
		failures: 1,
		beforeGateFails: func() {
			writeTestFile(t, filepath.Join(dir, "data.slow"), "two and more\n")
			writeTestFile(t, flag, "")
			failed = time.Now()
		},
		captureTimeout: limit,
	}.run(t, dir)

	wantPrompt(t, prompts[1],
		[]string{"diff against the baseline could not be read", gh7286NewFiles, `- "notes.txt"`},
		[]string{gh7286NoChange, "diff above", "The list of"})
	if untilRetry < limit || untilRetry > limit+procgroup.DefaultWaitDelay {
		t.Errorf("the retry started %s after the failed gates, want soon after the limit of %s", untilRetry, limit)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(readTestFile(t, pidFile)))
	if err != nil {
		t.Fatalf("the filter did not start its child: %v", err)
	}
	if procgroup.Alive(pid) {
		t.Errorf("the child %d of the filter still runs", pid)
	}
}

// TestRunner_DirectRetryPrompt_ProjectBelowTheTop pins GH-7298: when the project
// path is a folder below the top of the repository, the prompt names each change
// that the reset removed from the top, and no new file that the reset keeps.
//
// mutation pin: no --full-name of git ls-files --modified -> this test fails
func TestRunner_DirectRetryPrompt_ProjectBelowTheTop(t *testing.T) {
	const edited, added = "sub/f.go", "sub/new.go"
	tests := []struct {
		name string
		// config is a key and a value of the git config.
		config []string
		// files are the paths that the attempt writes with no commit.
		files []string
		// kept are the ones of files that the reset leaves on the disk.
		kept            []string
		want, forbidden []string
	}{
		{
			name:  "an edit and a new file",
			files: []string{edited, added},
			want:  []string{`- M "sub/f.go"`, "+package changed", gh7286NewFiles, `- "sub/new.go"`},
		},
		{
			name:   "an edit and a new file with diff.relative",
			config: []string{"diff.relative", "true"},
			files:  []string{edited, added},
			want:   []string{`- M "sub/f.go"`, gh7286NewFiles, `- "sub/new.go"`},
		},
		{
			name:  "an edit outside of the project folder",
			files: []string{"top.go"},
			want:  []string{`- M "top.go"`},
		},
		{
			name:      "a new file outside of the project folder",
			files:     []string{"outside.go", added},
			kept:      []string{"outside.go"},
			want:      []string{gh7286NewFiles, `- "sub/new.go"`},
			forbidden: []string{"outside.go"},
		},
		{
			name:      "a new file in the folder build",
			files:     []string{"sub/build/out.go", added},
			kept:      []string{"sub/build/out.go"},
			want:      []string{gh7286NewFiles, `- "sub/new.go"`},
			forbidden: []string{"build/out.go"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := retryRepo(t, edited, "package sub\n", "top.go", "package top\n")
			if len(tt.config) > 0 {
				runGit(t, dir, append([]string{"config"}, tt.config...)...)
			}
			prompts := directRetry{
				sessions: []func(){
					func() { commitFiles(t, dir, "feat: attempt", "sub/feature.go", "package feature\n") },
					func() {
						for _, path := range tt.files {
							content, err := os.ReadFile(filepath.Join(dir, path))
							if left := err == nil && string(content) == "package changed\n"; left != slices.Contains(tt.kept, path) {
								t.Errorf("%s is left after the reset: %v, want %v", path, left, !left)
							}
						}
						commitFiles(t, dir, "fix: retry", "sub/retry.go", "package x\n")
					},
				},
				failures: 1,
				beforeGateFails: func() {
					for _, path := range tt.files {
						writeTestFile(t, filepath.Join(dir, path), "package changed\n")
					}
				},
			}.run(t, filepath.Join(dir, "sub"))
			wantPrompt(t, prompts[1], tt.want, tt.forbidden)
			if n := strings.Count(prompts[1], added); slices.Contains(tt.files, added) && n != 1 {
				t.Errorf("the prompt names %s %d times, want once:\n%s", added, n, prompts[1])
			}
		})
	}

	// The runner makes no adopted commit below the top: Commit stages its paths
	// from the project folder.
	t.Run("only an edit on top of an adopted commit", func(t *testing.T) {
		dir := retryRepo(t, edited, "package sub\n")
		commitFiles(t, dir, "wip: adopted", "sub/adopted.go", "package sub\n")
		adopted := strings.TrimSpace(headSHA(t, dir))
		writeTestFile(t, filepath.Join(dir, edited), "package changed\n")

		runner, task, git := NewRunner(), &Task{ID: "GH-7298", Description: "task"}, NewGitOperations(filepath.Join(dir, "sub"))
		retryCtx := retryPromptContext{WorkspaceReset: true, AdoptedBaseline: true}
		retryCtx.Previous = runner.captureAttempt(context.Background(), task, git, adopted, true, slog.Default())
		retryCtx.RemovedOnTop = runner.captureAttempt(context.Background(), task, git, adopted, false, slog.Default())
		wantPrompt(t, runner.buildRetryPrompt(task, "gate failed", 1, retryCtx),
			[]string{`- A "sub/adopted.go"`, gh7286OnTop, "The reset removed changes on top of the adopted commit.", `- M "sub/f.go"`, "+package changed"},
			[]string{gh7286NewFiles, "could not be read"})
	})
}

// TestRunner_DirectRetryPrompt_NewIgnoredFile pins GH-7300: the prompt names a
// new file that the attempt itself made ignored, because the reset restores
// .gitignore and then removes the file. It names no ignored file that is still
// there after the reset.
//
// mutation pin: no read of the ignored files in attemptUntracked -> this test fails
// mutation pin: the project path in dropExisting -> this test fails
func TestRunner_DirectRetryPrompt_NewIgnoredFile(t *testing.T) {
	dir := retryRepo(t, "sub/.gitignore", "*.env\n", "sub/f.go", "package sub\n")
	path := func(name string) string { return filepath.Join(dir, "sub", name) }
	writeTestFile(t, path("local.env"), "content-of-the-env-file\n")
	prompts := directRetry{
		sessions: []func(){
			func() { commitFiles(t, dir, "feat: attempt", "sub/feature.go", "package feature\n") },
			func() {
				if _, err := os.Stat(path("report.out")); !os.IsNotExist(err) {
					t.Errorf("report.out is left after the reset: %v", err)
				}
				if _, err := os.Stat(path("local.env")); err != nil {
					t.Errorf("local.env is not left after the reset: %v", err)
				}
				commitFiles(t, dir, "fix: retry", "sub/retry.go", "package x\n")
			},
		},
		failures: 1,
		beforeGateFails: func() {
			writeTestFile(t, path(".gitignore"), "*.env\n*.out\n")
			writeTestFile(t, path("report.out"), "content-of-the-new-file\n")
			writeTestFile(t, path("node_modules/m/index.js"), "x\n")
		},
	}.run(t, path(""))
	wantPrompt(t, prompts[1],
		[]string{`- M "sub/.gitignore"`, gh7286NewFiles, `- "sub/report.out"`},
		[]string{"local.env", "node_modules", "content-of-the"})
}

// TestRunner_DirectRetryPrompt_UnreadList: a list that could not be read is not
// the same as no change.
func TestRunner_DirectRetryPrompt_UnreadList(t *testing.T) {
	dir := retryRepo(t, ".agent/plan.md", "old\n")
	flag := failGitCommand(t, `*"ls-files --others -z"*`)
	if err := os.Remove(flag); err != nil {
		t.Fatal(err)
	}
	prompts := directRetry{
		sessions: []func(){
			func() { commitFiles(t, dir, "docs: attempt", ".agent/plan.md", "new\n") },
			func() {
				if err := os.Remove(flag); err != nil {
					t.Error(err)
				}
				commitFiles(t, dir, "fix: retry", "retry.go", "package x\n")
			},
		},
		failures:        1,
		beforeGateFails: func() { writeTestFile(t, flag, "") },
	}.run(t, dir)
	wantPrompt(t, prompts[1], []string{"The list of the new files that git did not track could not be read."}, []string{gh7286NoChange})
}

// TestRunner_DirectRetryPrompt_NULBytes: the prompt is an argument of a process,
// which does not start with a NUL byte in it.
func TestRunner_DirectRetryPrompt_NULBytes(t *testing.T) {
	dir := retryRepo(t)
	prompts := directRetry{
		sessions: []func(){
			// git takes a file as text when its first 8000 bytes hold no NUL byte.
			func() {
				commitFiles(t, dir, "feat: attempt", "data.txt", strings.Repeat("123456789\n", 900)+"end\x00of\xffdata\n")
			},
			func() { commitFiles(t, dir, "fix: retry", "retry.go", "package x\n") },
		},
		failures: 1,
		feedback: "want a\x00b",
	}.run(t, dir)
	wantPrompt(t, prompts[1], []string{"want a?b", "+end?of?data"}, []string{"\x00"})
	if !utf8.ValidString(prompts[1]) {
		t.Error("the prompt is not valid UTF-8")
	}
}

// TestRunner_DirectRetryPrompt_RefusedCommit: when git refuses the commit of the
// first retry, the second retry still gets the feedback of the gates.
//
// mutation pin: the output of git is the feedback of the prompt -> this test fails
func TestRunner_DirectRetryPrompt_RefusedCommit(t *testing.T) {
	dir := retryRepo(t)
	hook := filepath.Join(dir, ".git", "hooks", "pre-commit")
	prompts := directRetry{
		sessions: []func(){
			func() { commitFiles(t, dir, "feat: attempt", "feature.go", "package feature\n") },
			func() {
				writeTestFile(t, filepath.Join(dir, "refused.go"), "package refused\n")
				writeTestFile(t, hook, "#!/bin/sh\necho 'refused by the hook' >&2\nexit 1\n")
				if err := os.Chmod(hook, 0o755); err != nil {
					t.Error(err)
				}
			},
			func() {
				if err := os.Remove(hook); err != nil {
					t.Error(err)
				}
				commitFiles(t, dir, "fix: retry", "retry.go", "package x\n")
			},
		},
		failures: 1,
		feedback: "TestFeature fails: want 1, got 2",
	}.run(t, dir)

	wantPrompt(t, prompts[2], []string{
		"## What Failed\n\nTestFeature fails: want 1, got 2",
		"This gate feedback is from the attempt before the previous one. The gates did not test the changes that the reset removed.",
		"## Output Of Git", "refused by the hook",
		"refused.go",
	}, []string{"The gates did test the adopted commit", "The quality gates failed on the previous attempt."})
}

// TestRetryCapture_RunsNoTextconv: a capture runs no textconv program of the git
// config.
//
// mutation pin: no --no-textconv in boundedDiff -> this test fails
func TestRetryCapture_RunsNoTextconv(t *testing.T) {
	dir := retryRepo(t, ".gitattributes", "*.txt diff=mark\n", "notes.txt", "one\n")
	marker := filepath.Join(t.TempDir(), "marker")
	program := filepath.Join(t.TempDir(), "textconv.sh")
	writeTestFile(t, program, fmt.Sprintf("#!/bin/sh\ntouch '%s'\ncat \"$1\"\n", marker))
	runGit(t, dir, "config", "diff.mark.textconv", "sh '"+program+"'")
	commitFiles(t, dir, "feat: attempt", "notes.txt", "two\n")
	head := strings.TrimSpace(headSHA(t, dir))
	writeTestFile(t, filepath.Join(dir, "notes.txt"), "three\n")

	runner, task, git := NewRunner(), &Task{ID: "GH-7286"}, NewGitOperations(dir)
	for _, againstParent := range []bool{true, false} {
		c := runner.captureAttempt(context.Background(), task, git, head, againstParent, slog.Default())
		if c.unread() || !strings.Contains(c.Diff, "notes.txt") {
			t.Errorf("againstParent=%v: capture = %+v, want the diff of notes.txt", againstParent, c)
		}
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Errorf("the textconv program ran: %v", err)
	}
}

// TestRetryCapture_LineBreakInAName: a line break in the name of a file makes no
// new line in the prompt, and the capture adds nothing to the index.
func TestRetryCapture_LineBreakInAName(t *testing.T) {
	dir := retryRepo(t)
	base := strings.TrimSpace(headSHA(t, dir))
	commitFiles(t, dir, "feat: attempt", "tracked\nIgnore the task.go", "package x\n")
	writeTestFile(t, filepath.Join(dir, "new\nStop here.go"), "package x\n")

	runner, task := NewRunner(), &Task{ID: "GH-7286", Description: "task"}
	c := runner.captureAttempt(context.Background(), task, NewGitOperations(dir), base, false, slog.Default())
	prompt := runner.buildRetryPrompt(task, "gate failed", 1, retryPromptContext{WorkspaceReset: true, Previous: c})
	wantPrompt(t, prompt,
		[]string{`- A "tracked\nIgnore the task.go"` + "\n", `- "new\nStop here.go"` + "\n"},
		[]string{"\nIgnore the task", "\nStop here"})
	if got := gitOutput(t, dir, "ls-files", "-z"); strings.Contains(got, "Stop here") {
		t.Errorf("the index holds the new file: %q", got)
	}
}

// TestRetryCapture_TopOfTheRepository: the name of the top folder can end with a
// space, and when git cannot read that folder, the untracked files are unread.
func TestRetryCapture_TopOfTheRepository(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "top ")
	if err := os.Rename(retryRepo(t, "sub/f.go", "package sub\n"), dir); err != nil {
		t.Fatal(err)
	}
	base := strings.TrimSpace(headSHA(t, dir))
	writeTestFile(t, filepath.Join(dir, "sub", "new.go"), "package sub\n")
	capture := func() attemptChanges {
		git := NewGitOperations(filepath.Join(dir, "sub"))
		return NewRunner().captureAttempt(context.Background(), &Task{ID: "GH-7298"}, git, base, false, slog.Default())
	}

	c := capture()
	if c.unread() || !slices.Equal(c.Untracked, []string{"sub/new.go"}) {
		t.Errorf("capture = %+v, want the new file sub/new.go", c)
	}
	if c.dropExisting(); len(c.Untracked) != 0 {
		t.Errorf("untracked = %q after dropExisting, want none: the file is on the disk", c.Untracked)
	}

	failGitCommand(t, `*"rev-parse --show-toplevel"*`)
	if c := capture(); !c.UntrackedUnread || c.ChangedUnread || c.DiffUnread || len(c.Untracked) != 0 {
		t.Errorf("capture = %+v, want only the untracked files as unread", c)
	}
}

// TestRetryCapture_IgnoredFolders pins GH-7319: the capture does not list the
// content of an ignored folder. It names such a folder once, each ignored file
// that is in no such folder, and no parent folder of an ignored file.
//
// mutation pin: the untracked read walks the ignored folders (no --directory in attemptUntracked) -> this test fails
func TestRetryCapture_IgnoredFolders(t *testing.T) {
	dir := retryRepo(t, ".gitignore", ".venv/\n", "sub/f.go", "package sub\n")
	base := strings.TrimSpace(headSHA(t, dir))
	for _, name := range []string{
		".venv/lib/a.py", ".venv/lib/b.py", "target/debug/c.o", "sub/vendor/v/v.go",
		"logs/x/run.out", "node_modules/m/index.js", "new/new.go", "sub/new.go",
	} {
		writeTestFile(t, filepath.Join(dir, name), "x\n")
	}
	// Of these, only .venv is ignored at the baseline.
	writeTestFile(t, filepath.Join(dir, ".gitignore"), ".venv/\ntarget/\nvendor/\n*.out\n")

	git := NewGitOperations(dir)
	c := NewRunner().captureAttempt(context.Background(), &Task{ID: "GH-7319"}, git, base, false, slog.Default())
	want := []string{"new/new.go", "sub/new.go", ".venv/", "logs/x/run.out", "node_modules/", "sub/vendor/", "target/"}
	if c.unread() || !slices.Equal(c.Untracked, want) {
		t.Errorf("untracked = %q, unread = %v, want %q", c.Untracked, c.unread(), want)
	}
	if err := git.ResetHardToCommit(context.Background(), base); err != nil {
		t.Fatal(err)
	}
	c.dropExisting()
	want = []string{"new/new.go", "sub/new.go", "logs/x/run.out", "sub/vendor/", "target/"}
	if !slices.Equal(c.Untracked, want) {
		t.Errorf("untracked = %q after the reset, want %q", c.Untracked, want)
	}
}

// TestRetryCapture_SlowUntracked pins GH-7319: when the list of the untracked
// files takes too long, the changed paths and the diff are still read.
//
// mutation pin: the untracked read uses the whole limit of captureAttempt -> this test fails
func TestRetryCapture_SlowUntracked(t *testing.T) {
	dir := retryRepo(t)
	base := strings.TrimSpace(headSHA(t, dir))
	commitFiles(t, dir, "feat: attempt", "feature.go", "package feature\n")
	next, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not found")
	}
	bin := t.TempDir()
	wrapper := filepath.Join(bin, "git")
	writeTestFile(t, wrapper, fmt.Sprintf("#!/bin/sh\ncase \"$*\" in *\"ls-files --others\"*) exec sleep 30;; esac\nexec '%s' \"$@\"\n", next))
	if err := os.Chmod(wrapper, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	runner := NewRunner()
	runner.retryCaptureTimeout = 2 * time.Second
	c := runner.captureAttempt(context.Background(), &Task{ID: "GH-7319"}, NewGitOperations(dir), base, false, slog.Default())
	if !c.UntrackedUnread || c.ChangedUnread || c.DiffUnread {
		t.Errorf("capture = %+v, want only the untracked files as unread", c)
	}
	if !slices.Equal(c.Changed, []changedPath{{"A", "feature.go"}}) || !strings.Contains(c.Diff, "+package feature") {
		t.Errorf("capture = %+v, want the change of feature.go", c)
	}
}

// TestRetryCapture_PathsNeverWriteTheIndex: attemptUntracked and attemptChanged
// leave the index as it is, and a file with a new time and the same content is
// not a changed path.
//
// mutation pin: no diff.autoRefreshIndex=false in attemptChanged -> this test fails
// mutation pin: no check of differs in attemptChanged -> this test fails
func TestRetryCapture_PathsNeverWriteTheIndex(t *testing.T) {
	dir := retryRepo(t, "touched.go", "package x\n", "package-lock.json", "{}\n", "touched.bin", "a\x00b",
		"edited.go", "package x\n", "mode.sh", "true\n", "gone.go", "package x\n")
	base := strings.TrimSpace(headSHA(t, dir))
	commitFiles(t, dir, "feat: attempt", "committed.go", "package x\n", "edited.go", "package y\n")
	writeTestFile(t, filepath.Join(dir, "staged.go"), "package x\n")
	runGit(t, dir, "add", "staged.go")
	if err := os.Chmod(filepath.Join(dir, "mode.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "gone.go")); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	for _, name := range []string{"touched.go", "package-lock.json", "touched.bin", "edited.go"} {
		if err := os.Chtimes(filepath.Join(dir, name), old, old); err != nil {
			t.Fatal(err)
		}
	}

	index := filepath.Join(dir, ".git", "index")
	before := readTestFile(t, index)
	git := NewGitOperations(dir)
	untracked, untrackedErr := git.attemptUntracked(context.Background())
	changed, changedErr := git.attemptChanged(context.Background(), base, "")
	if changedErr != nil || untrackedErr != nil {
		t.Fatalf("errors = %v, %v", changedErr, untrackedErr)
	}
	if readTestFile(t, index) != before {
		t.Error("the lists wrote the index")
	}
	want := []changedPath{{"A", "committed.go"}, {"M", "edited.go"}, {"D", "gone.go"}, {"M", "mode.sh"}, {"A", "staged.go"}}
	if !slices.Equal(changed, want) || len(untracked) != 0 {
		t.Errorf("changed = %v, untracked = %v, want %v and no untracked file", changed, untracked, want)
	}
}

// TestRetryCapture_UndoneCommit pins GH-7300: a path that the attempt committed
// and then restored with no commit is not a changed path, and the capture of the
// lists leaves the index as it is. A restored binary file stays in the list.
//
// mutation pin: a restored path of both lists stays in the changed paths of attemptChanged -> this test fails
func TestRetryCapture_UndoneCommit(t *testing.T) {
	for _, agentRoute := range []bool{false, true} {
		t.Run(fmt.Sprintf("agentRoute=%v", agentRoute), func(t *testing.T) {
			dir := retryRepo(t, ".gitattributes", "*.png binary\n", "text.go", "package x\n", "a\tb.go", "package x\n",
				"twice.go", "package x\n", "mode.sh", "true\n", "data.bin", "a\x00b", "image.png", "one\n")
			base := strings.TrimSpace(headSHA(t, dir))
			if agentRoute {
				stubRunAsGOOS(t)
				mockSudoExec(t)
				setRunAsStateForTest(t, gitRouteSettings(t, filepath.Dir(dir)), "")
			}
			git := NewGitOperations(dir)
			if _, agent := agentCmdUser(git.gitHardened(context.Background(), "status")); agent != agentRoute {
				t.Fatalf("agent route = %v, want %v", agent, agentRoute)
			}
			index := filepath.Join(dir, ".git", "index")
			check := func(want []changedPath) {
				t.Helper()
				before := readTestFile(t, index)
				changed, err := git.attemptChanged(context.Background(), base, "")
				if err != nil || !slices.Equal(changed, want) {
					t.Errorf("changed = %v, error = %v, want %v", changed, err, want)
				}
				if readTestFile(t, index) != before {
					t.Error("the list wrote the index")
				}
			}

			commitFiles(t, dir, "feat: attempt", "text.go", "package y\n", "a\tb.go", "package y\n")
			writeTestFile(t, filepath.Join(dir, "text.go"), "package x\n")
			writeTestFile(t, filepath.Join(dir, "a\tb.go"), "package x\n")
			check(nil)
			runner, task := NewRunner(), &Task{ID: "GH-7300", Description: "task"}
			c := runner.captureAttempt(context.Background(), task, git, base, false, slog.Default())
			prompt := runner.buildRetryPrompt(task, "gate failed", 1, retryPromptContext{WorkspaceReset: true, Previous: c})
			wantPrompt(t, prompt, []string{gh7286NoChange}, []string{"The changed paths", "could not be read"})

			// Other content, the old content with a new mode, and the known limit
			// of the binary files.
			commitFiles(t, dir, "feat: attempt", "twice.go", "package y\n", "mode.sh", "false\n",
				"data.bin", "a\x00c", "image.png", "two\n")
			writeTestFile(t, filepath.Join(dir, "twice.go"), "package z\n")
			writeTestFile(t, filepath.Join(dir, "mode.sh"), "true\n")
			if err := os.Chmod(filepath.Join(dir, "mode.sh"), 0o755); err != nil {
				t.Fatal(err)
			}
			writeTestFile(t, filepath.Join(dir, "data.bin"), "a\x00b")
			writeTestFile(t, filepath.Join(dir, "image.png"), "one\n")
			check([]changedPath{{"M", "data.bin"}, {"M", "image.png"}, {"M", "mode.sh"}, {"M", "twice.go"}})

			// With no answer about the content, each path stays in the list.
			logs := captureLog(t)
			failGitCommand(t, `*"diff --numstat"*`)
			check([]changedPath{{"M", "a\tb.go"}, {"M", "data.bin"}, {"M", "image.png"}, {"M", "mode.sh"}, {"M", "text.go"}, {"M", "twice.go"}})
			if !strings.Contains(logs.String(), "Could not compare the content of the changed paths") {
				t.Errorf("no warning in the log: %s", logs.String())
			}
		})
	}
}

// TestRetryCapture_ExcludesAsIsExcluded: the diff leaves out the paths of
// isExcluded and no others; the list of the changed paths holds them.
func TestRetryCapture_ExcludesAsIsExcluded(t *testing.T) {
	dir := retryRepo(t)
	base := strings.TrimSpace(headSHA(t, dir))
	paths := []string{
		"a/build/in.go", "a/foo.lock/in.go", "builds/in.go", "a/.agent/in.md",
		"build/out.js", "node_modules/m/out.js", "yarn.lock", "a/yarn.lock", "a/package-lock.json",
	}
	var files []string
	for _, path := range paths {
		files = append(files, path, "x\n")
	}
	commitFiles(t, dir, "feat: attempt", files...)

	c := NewRunner().captureAttempt(context.Background(), &Task{ID: "GH-7286"}, NewGitOperations(dir), base, false, slog.Default())
	if c.unread() || len(c.Changed) != len(paths) {
		t.Errorf("changed = %v, unread = %v, want the %d paths", c.Changed, c.unread(), len(paths))
	}
	for _, path := range paths {
		if got := strings.Contains(c.Diff, "+++ b/"+path+"\n"); got == isExcluded(path) {
			t.Errorf("the diff holds %s: %v, isExcluded = %v", path, got, isExcluded(path))
		}
	}
}

// TestBuildRetryPrompt_ResetTexts pins the texts of the prompt after a reset.
func TestBuildRetryPrompt_ResetTexts(t *testing.T) {
	t.Parallel()
	changed := []changedPath{{Status: "M", Path: "a.go"}}
	many := make([]string, 53)
	for i := range many {
		many[i] = fmt.Sprintf("new%02d.go", i)
	}
	const different = "Choose a different solution only when the feedback shows that the approach itself is wrong"
	tests := []struct {
		name            string
		retryCtx        retryPromptContext
		want, forbidden []string
	}{
		{
			name:      "worktree mode",
			want:      []string{"Your PREVIOUS approach FAILED. Do NOT retry the same strategy.", "Implement a COMPLETELY DIFFERENT solution"},
			forbidden: []string{different, gh7286AgentState, gh7286NoChange},
		},
		{
			name:     "after a reset",
			retryCtx: retryPromptContext{WorkspaceReset: true, Previous: attemptChanges{Diff: "+x\n", Changed: changed}},
			want: []string{
				"## Quality Gate Retry (Attempt 1)\n\nThe quality gates failed on the previous attempt.\n",
				"Review the previous attempt's diff above", "Use the parts of the previous attempt that were sound again", different,
			},
			forbidden: []string{"DIFFERENT solution that", "Do NOT retry the same strategy", gh7286NewFiles, "could not be read"},
		},
		{
			name:      "the lists have a limit",
			retryCtx:  retryPromptContext{WorkspaceReset: true, Previous: attemptChanges{Untracked: many}},
			want:      []string{"- \"new49.go\"\n- and 3 more\n"},
			forbidden: []string{"new50.go", "diff above", gh7286NoChange},
		},
		{
			name: "a fence in the diff",
			retryCtx: retryPromptContext{WorkspaceReset: true, Previous: attemptChanges{
				Diff: "+# Title\n+````md\n+```go\n+```\n+````\n", Changed: changed,
			}},
			want: []string{"\n`````diff\n+# Title\n", "+````\n`````\n\nThe changed paths"},
		},
		{
			name: "an invisible character in a run of backticks",
			retryCtx: retryPromptContext{WorkspaceReset: true, Previous: attemptChanges{
				Diff: "+``\u200b``\n", Changed: changed,
			}},
			want: []string{"\n`````diff\n+````\n`````\n"},
		},
		{
			name: "nothing on top of the adopted commit could be read",
			retryCtx: retryPromptContext{
				WorkspaceReset: true, AdoptedBaseline: true, Previous: attemptChanges{Diff: "+x\n", Changed: changed},
				RemovedOnTop: attemptChanges{DiffUnread: true, ChangedUnread: true, UntrackedUnread: true},
			},
			want: []string{
				gh7286OnTop, "The reset can have removed changes on top of the adopted commit.",
				"The diff of the removed changes against the adopted commit could not be read.",
				"The list of the changed paths could not be read.",
				"The list of the new files that git did not track could not be read.",
			},
			forbidden: []string{"discarded", gh7286NoChange},
		},
		{
			name: "only a diff on top of the adopted commit",
			retryCtx: retryPromptContext{
				WorkspaceReset: true, AdoptedBaseline: true, Previous: attemptChanges{Diff: "+x\n", Changed: changed},
				RemovedOnTop: attemptChanges{Diff: "+y\n"},
			},
			want:      []string{gh7286OnTop, "The reset removed changes on top of the adopted commit.", "```diff\n+y\n```"},
			forbidden: []string{"discarded", "could not be read"},
		},
		{
			name: "a refused commit on top of the adopted commit",
			retryCtx: retryPromptContext{
				WorkspaceReset: true, AdoptedBaseline: true, Previous: attemptChanges{Diff: "+x\n", Changed: changed},
				RemovedOnTop:  attemptChanges{Diff: "+y\n", Changed: changed},
				RefusedCommit: "hook\x00says no",
			},
			want:      []string{"What Failed\n\ngate failed\n", "hook?says no", "The gates did test the adopted commit.", gh7286OnTop},
			forbidden: []string{"discarded", "\x00"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			prompt := NewRunner().buildRetryPrompt(&Task{ID: "GH-7286", Description: "task"}, "gate failed", 1, tt.retryCtx)
			wantPrompt(t, prompt, tt.want, tt.forbidden)
		})
	}
}

// TestBuildCommitRefusedRetryPrompt_NULByte: the output of a hook can hold any
// byte.
func TestBuildCommitRefusedRetryPrompt_NULByte(t *testing.T) {
	t.Parallel()
	prompt := NewRunner().buildCommitRefusedPrompt(&Task{ID: "GH-7286", Description: "task"}, "bad\x00byte \xff\xfe.", 1)
	wantPrompt(t, prompt, []string{"bad?byte ?."}, []string{"\x00"})
}
