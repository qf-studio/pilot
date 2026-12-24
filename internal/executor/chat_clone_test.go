package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/testutil"
)

// chatCloneFixture is a bare remote, the project clone and a second clone that
// pushes, with a runner whose backend reads new.txt of the project path.
type chatCloneFixture struct {
	remote, clone, pusher string
	branch                string
	runner                *Runner
	logs                  *chatCloneLog

	mu   sync.Mutex
	seen []string // content of new.txt per backend call, "" when absent
}

// chatCloneLog collects the lines of the runner log and of the default log.
type chatCloneLog struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *chatCloneLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

// aboveDebug returns the lines above the level Debug.
func (l *chatCloneLog) aboveDebug() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, line := range strings.Split(strings.TrimSpace(l.buf.String()), "\n") {
		if line != "" && !strings.Contains(line, "level=DEBUG") {
			out = append(out, line)
		}
	}
	return out
}

func (l *chatCloneLog) contains(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Contains(l.buf.String(), s)
}

// chatCloneGit runs git in dir with no GIT_DIR, GIT_WORK_TREE or
// GIT_INDEX_FILE in its environment and returns the trimmed output.
func chatCloneGit(t *testing.T, dir string, args ...string) string {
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

func writeChatCloneFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil { //nolint:gosec // test file
		t.Fatal(err)
	}
}

func newChatCloneFixture(t *testing.T, branch string) *chatCloneFixture {
	t.Helper()
	root := t.TempDir()
	f := &chatCloneFixture{
		remote: filepath.Join(root, "remote.git"),
		clone:  filepath.Join(root, "clone"),
		pusher: filepath.Join(root, "pusher"),
		branch: branch,
		logs:   &chatCloneLog{},
	}
	chatCloneGit(t, root, "init", "-q", "--bare", "-b", branch, f.remote)
	chatCloneGit(t, root, "init", "-q", "-b", branch, f.pusher)
	chatCloneGit(t, f.pusher, "remote", "add", "origin", f.remote)
	f.identity(t, f.pusher)
	f.push(t, "base.txt", "base")
	// The clone comes after the first push, so it has origin/HEAD.
	chatCloneGit(t, root, "clone", "-q", f.remote, f.clone)
	f.identity(t, f.clone)

	log := slog.New(slog.NewTextHandler(f.logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	prev := slog.Default()
	slog.SetDefault(log)
	t.Cleanup(func() { slog.SetDefault(prev) })

	f.runner = newChatRunner(&chatFakeBackend{output: "ok", onExecute: func(opts ExecuteOptions) {
		raw, _ := os.ReadFile(filepath.Join(opts.ProjectPath, "new.txt"))
		f.mu.Lock()
		defer f.mu.Unlock()
		f.seen = append(f.seen, string(raw))
	}})
	f.runner.log = log
	return f
}

func (f *chatCloneFixture) identity(t *testing.T, dir string) {
	t.Helper()
	chatCloneGit(t, dir, "config", "user.email", "test@example.com")
	chatCloneGit(t, dir, "config", "user.name", "Test User")
}

// push commits a file in the second clone and pushes it to the remote.
func (f *chatCloneFixture) push(t *testing.T, name, content string) {
	t.Helper()
	writeChatCloneFile(t, f.pusher, name, content)
	chatCloneGit(t, f.pusher, "add", name)
	chatCloneGit(t, f.pusher, "commit", "-q", "-m", "change "+name)
	chatCloneGit(t, f.pusher, "push", "-q", "origin", "HEAD:"+f.branch)
}

// uploadPack makes body the program that a fetch of the clone runs on the
// side of the remote; "$@" holds the path of the remote.
func (f *chatCloneFixture) uploadPack(t *testing.T, body string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake upload-pack is a shell script")
	}
	script := filepath.Join(t.TempDir(), "upload-pack")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil { //nolint:gosec // script must be executable
		t.Fatal(err)
	}
	chatCloneGit(t, f.clone, "config", "remote.origin.uploadpack", script)
}

// countUpdates logs each fetch of the clone, which then takes delay seconds,
// and returns the function that counts them.
func (f *chatCloneFixture) countUpdates(t *testing.T, delay string) func() int {
	t.Helper()
	file := filepath.Join(t.TempDir(), "fetches")
	f.uploadPack(t, fmt.Sprintf("echo fetch >> '%s'\nsleep %s\nexec git-upload-pack \"$@\"", file, delay))
	return func() int {
		raw, err := os.ReadFile(file)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		return strings.Count(string(raw), "fetch")
	}
}

// turn runs one chat turn, which must succeed, and returns the content of
// new.txt that the backend saw.
func (f *chatCloneFixture) turn(t *testing.T) string {
	t.Helper()
	res, err := f.runner.ExecuteChatTurn(context.Background(), ChatTurn{ProjectPath: f.clone, Text: "q"}, nil)
	if err != nil || res.Partial || res.Text != "ok" {
		t.Fatalf("turn = %+v, err %v, want a full answer", res, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.seen[len(f.seen)-1]
}

// wantOneWarn checks that the turn wrote one line above Debug: a Warn with the
// project path and reason.
func (f *chatCloneFixture) wantOneWarn(t *testing.T, reason string) {
	t.Helper()
	lines := f.logs.aboveDebug()
	if len(lines) != 1 {
		t.Fatalf("%d lines above Debug, want 1:\n%s", len(lines), strings.Join(lines, "\n"))
	}
	for _, want := range []string{"level=WARN", f.clone, reason} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("line %q lacks %q", lines[0], want)
		}
	}
}

// mutation pin: remove the call of refreshCloneForChat from ExecuteChatTurn -> this test fails
func TestChatClone_TurnSeesNewestCommit(t *testing.T) {
	for _, branch := range []string{"main", "develop"} {
		t.Run(branch, func(t *testing.T) {
			f := newChatCloneFixture(t, branch)
			f.push(t, "new.txt", "one")
			if got := f.turn(t); got != "one" {
				t.Errorf("the backend saw new.txt = %q, want the pushed content", got)
			}
			if lines := f.logs.aboveDebug(); len(lines) != 0 {
				t.Errorf("lines above Debug: %q", lines)
			}
		})
	}
}

// With no origin/HEAD only main and master are taken as the default branch.
func TestChatClone_NoOriginHead(t *testing.T) {
	for branch, want := range map[string]string{"master": "one", "develop": ""} {
		t.Run(branch, func(t *testing.T) {
			f := newChatCloneFixture(t, branch)
			chatCloneGit(t, f.clone, "remote", "set-head", "origin", "--delete")
			f.push(t, "new.txt", "one")
			if got := f.turn(t); got != want {
				t.Errorf("the backend saw new.txt = %q, want %q", got, want)
			}
			if want == "" {
				f.wantOneWarn(t, "default branch of origin is not known")
			}
		})
	}
}

func TestChatClone_UpToDateWritesNoLineAboveDebug(t *testing.T) {
	f := newChatCloneFixture(t, "main")
	f.turn(t)
	if lines := f.logs.aboveDebug(); len(lines) != 0 {
		t.Errorf("lines above Debug: %q", lines)
	}
	if !f.logs.contains("clone is up to date with origin") {
		t.Error("no Debug line of the update: it did not run")
	}
}

// mutation pin: git reset --hard in place of git merge --ff-only -> the case of the local commit fails
func TestChatClone_LocalStateIsKept(t *testing.T) {
	tests := []struct {
		name   string
		local  func(t *testing.T, f *chatCloneFixture)
		file   string // file of the clone that holds the local change
		reason string
	}{
		{"different branch", func(t *testing.T, f *chatCloneFixture) {
			chatCloneGit(t, f.clone, "checkout", "-q", "-b", "feat/x")
			writeChatCloneFile(t, f.clone, "local.txt", "local")
		}, "local.txt", "not on the default branch"},
		{"local commit", func(t *testing.T, f *chatCloneFixture) {
			writeChatCloneFile(t, f.clone, "local.txt", "local")
			chatCloneGit(t, f.clone, "add", "local.txt")
			chatCloneGit(t, f.clone, "commit", "-q", "-m", "local only")
		}, "local.txt", "fast-forward to origin/main not possible"},
		{"changed tracked file", func(t *testing.T, f *chatCloneFixture) {
			writeChatCloneFile(t, f.clone, "base.txt", "local")
		}, "base.txt", "fast-forward to origin/main not possible"},
		{"ignored file that the remote starts to track", func(t *testing.T, f *chatCloneFixture) {
			writeChatCloneFile(t, filepath.Join(f.clone, ".git", "info"), "exclude", "/notes.txt\n")
			writeChatCloneFile(t, f.clone, "notes.txt", "local")
			f.push(t, "notes.txt", "from the remote")
		}, "notes.txt", "fast-forward to origin/main not possible"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newChatCloneFixture(t, "main")
			tt.local(t, f)
			f.push(t, "base.txt", "changed on the remote")
			head := chatCloneGit(t, f.clone, "rev-parse", "HEAD")
			branch := chatCloneGit(t, f.clone, "branch", "--show-current")

			f.turn(t)

			if got := chatCloneGit(t, f.clone, "rev-parse", "HEAD"); got != head {
				t.Errorf("head = %s after the turn, want %s", got, head)
			}
			if got := chatCloneGit(t, f.clone, "branch", "--show-current"); got != branch {
				t.Errorf("branch = %s after the turn, want %s", got, branch)
			}
			if raw, err := os.ReadFile(filepath.Join(f.clone, tt.file)); err != nil || string(raw) != "local" {
				t.Errorf("%s = %q, %v, want the local change", tt.file, raw, err)
			}
			f.wantOneWarn(t, tt.reason)
		})
	}
}

func TestChatClone_RemoteGone(t *testing.T) {
	f := newChatCloneFixture(t, "main")
	f.push(t, "new.txt", "one")
	f.turn(t)
	f.runner.chatClones.interval = time.Nanosecond
	if err := os.RemoveAll(f.remote); err != nil {
		t.Fatal(err)
	}
	if got := f.turn(t); got != "one" {
		t.Errorf("the backend saw new.txt = %q, want the old files", got)
	}
	f.wantOneWarn(t, "fetch failed")
}

// mutation pin: remove the limit of one update per interval -> this test fails
func TestChatClone_OneUpdatePerInterval(t *testing.T) {
	f := newChatCloneFixture(t, "main")
	updates := f.countUpdates(t, "0")
	clock := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	f.runner.chatClones.now = func() time.Time { return clock }

	steps := []struct {
		advance     time.Duration
		push        string
		wantSeen    string
		wantUpdates int
	}{
		{0, "one", "one", 1},
		{59 * time.Second, "two", "one", 1},
		{time.Second, "three", "three", 2},
	}
	for i, s := range steps {
		clock = clock.Add(s.advance)
		f.push(t, "new.txt", s.push)
		if got := f.turn(t); got != s.wantSeen {
			t.Errorf("turn %d saw new.txt = %q, want %q", i, got, s.wantSeen)
		}
		if got := updates(); got != s.wantUpdates {
			t.Errorf("%d updates after turn %d, want %d", got, i, s.wantUpdates)
		}
	}
}

// A failed try counts: the next turn in the interval starts no update.
func TestChatClone_FailedTryCounts(t *testing.T) {
	f := newChatCloneFixture(t, "main")
	chatCloneGit(t, f.clone, "remote", "set-url", "origin", f.remote+".gone")
	f.turn(t)
	chatCloneGit(t, f.clone, "remote", "set-url", "origin", f.remote)
	f.push(t, "new.txt", "one")
	if got := f.turn(t); got != "" {
		t.Errorf("the backend saw new.txt = %q, want no update in the interval", got)
	}
	f.wantOneWarn(t, "fetch failed")
}

// Two turns at the same time start one update, and both wait for it.
func TestChatClone_ConcurrentTurnsShareOneUpdate(t *testing.T) {
	f := newChatCloneFixture(t, "main")
	updates := f.countUpdates(t, "0.5")
	f.push(t, "new.txt", "one")

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = f.runner.ExecuteChatTurn(context.Background(), ChatTurn{ProjectPath: f.clone, Text: "q"}, nil)
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
	if got := updates(); got != 1 {
		t.Errorf("%d updates, want 1", got)
	}
	if len(f.seen) != 2 || f.seen[0] != "one" || f.seen[1] != "one" {
		t.Errorf("the turns saw new.txt = %q, want the pushed content in both", f.seen)
	}
}

func TestChatClone_NoUpdateInDirectMode(t *testing.T) {
	f := newChatCloneFixture(t, "main")
	updates := f.countUpdates(t, "0")
	direct := false
	f.runner.config = &BackendConfig{Type: BackendTypeClaudeCode, UseWorktree: &direct}
	f.push(t, "new.txt", "one")
	if got := f.turn(t); got != "" {
		t.Errorf("the backend saw new.txt = %q, want the clone untouched", got)
	}
	if got := updates(); got != 0 {
		t.Errorf("%d updates, want none", got)
	}
	if !f.logs.contains("use_worktree is false") {
		t.Error("no Debug line with the reason of the skip")
	}
}

// A project folder that is no repository, below one that is: the outer
// repository does not move.
func TestChatClone_FolderInsideAnotherRepository(t *testing.T) {
	f := newChatCloneFixture(t, "main")
	f.push(t, "new.txt", "one")
	head := chatCloneGit(t, f.clone, "rev-parse", "HEAD")
	sub := filepath.Join(f.clone, "notes")
	if err := os.Mkdir(sub, 0o755); err != nil { //nolint:gosec // test dir
		t.Fatal(err)
	}
	for _, path := range []string{sub, ""} {
		f.runner.refreshCloneForChat(context.Background(), path)
	}
	if got := chatCloneGit(t, f.clone, "rev-parse", "HEAD"); got != head {
		t.Errorf("head of the outer repository = %s, want %s", got, head)
	}
	if lines := f.logs.aboveDebug(); len(lines) != 0 {
		t.Errorf("lines above Debug: %q", lines)
	}
}

// The update ends at its own time limit, and the time limit of the turn, which
// is shorter here, starts after it.
func TestChatClone_BlockedUpdateEndsAtItsTimeLimit(t *testing.T) {
	f := newChatCloneFixture(t, "main")
	f.push(t, "new.txt", "one")
	f.uploadPack(t, "exec sleep 10")
	f.runner.chatClones.timeout = time.Second

	started := time.Now()
	res, err := f.runner.ExecuteChatTurn(context.Background(), ChatTurn{ProjectPath: f.clone, Text: "q", Timeout: 900 * time.Millisecond}, nil)
	if err != nil || res.Partial || res.Text != "ok" {
		t.Fatalf("turn = %+v, err %v, want a full answer", res, err)
	}
	if elapsed := time.Since(started); elapsed < time.Second || elapsed > 6*time.Second {
		t.Errorf("the turn took %v, want the 1s limit of the update", elapsed)
	}
	if f.seen[0] != "" {
		t.Errorf("the backend saw new.txt = %q, want the old files", f.seen[0])
	}
	f.wantOneWarn(t, "time limit of 1s reached")

	// The update is over: the next turn does not wait for what is left of it.
	started = time.Now()
	f.turn(t)
	if elapsed := time.Since(started); elapsed > 900*time.Millisecond {
		t.Errorf("the next turn took %v, want no wait", elapsed)
	}
}

// A merge that outlives the time limit keeps the lock: the next turn waits
// for its end. The post-merge hook holds the merge and marks its end.
// mutation pin: release the lock when refreshCloneForChat returns -> this test fails
func TestChatClone_NextTurnWaitsForRunningMerge(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the hook is a shell script")
	}
	f := newChatCloneFixture(t, "main")
	f.push(t, "new.txt", "one")
	marker := filepath.Join(t.TempDir(), "merged")
	hooks := t.TempDir()
	hook := fmt.Sprintf("#!/bin/sh\nsleep 3\necho done > '%s'\n", marker)
	if err := os.WriteFile(filepath.Join(hooks, "post-merge"), []byte(hook), 0o755); err != nil { //nolint:gosec // hook must be executable
		t.Fatal(err)
	}
	chatCloneGit(t, f.clone, "config", "core.hooksPath", hooks)
	f.runner.chatClones.timeout = 2 * time.Second

	f.turn(t)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the merge ended before the time limit: the test shows nothing")
	}
	f.turn(t)
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("the second turn did not wait for the merge: %v", err)
	}
	f.wantOneWarn(t, "time limit of 2s reached")
}

// A cancelled turn ends as before and its update is no problem to report.
func TestChatClone_CancelledTurn(t *testing.T) {
	f := newChatCloneFixture(t, "main")
	f.uploadPack(t, "exec sleep 10")
	f.runner.SetBackend(&chatFakeBackend{block: true})
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	started := time.Now()
	if _, err := f.runner.ExecuteChatTurn(ctx, ChatTurn{ProjectPath: f.clone, Text: "q"}, nil); !errors.Is(err, ctx.Err()) {
		t.Errorf("err = %v, want the error of the context", err)
	}
	if elapsed := time.Since(started); elapsed > 5*time.Second {
		t.Errorf("the cancelled turn took %v", elapsed)
	}
	if lines := f.logs.aboveDebug(); len(lines) != 0 {
		t.Errorf("lines above Debug: %q", lines)
	}
}
