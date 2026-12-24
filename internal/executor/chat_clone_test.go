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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

// want waits for a line with s: the end of an update in the background is
// logged after its lock is free.
func (l *chatCloneLog) want(t *testing.T, s string) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); !l.contains(s); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Errorf("no log line with %q", s)
			return
		}
	}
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
	// An update that outlives its turn ends before the folders go away.
	t.Cleanup(func() { f.waitIdle(t) })
	return f
}

// waitIdle waits for the end of an update that goes on in the background.
func (f *chatCloneFixture) waitIdle(t *testing.T) {
	t.Helper()
	st := f.runner.chatClones.state(f.clone)
	select {
	case st.lock <- struct{}{}:
		<-st.lock
	case <-time.After(30 * time.Second):
		t.Error("the lock of the clone is still held")
	}
}

func (f *chatCloneFixture) head(t *testing.T) string {
	t.Helper()
	return chatCloneGit(t, f.clone, "rev-parse", "HEAD")
}

// remoteHead is the newest commit of the branch on the remote.
func (f *chatCloneFixture) remoteHead(t *testing.T) string {
	t.Helper()
	return chatCloneGit(t, f.remote, "rev-parse", "refs/heads/"+f.branch)
}

// smudge makes body the filter that git runs in the clone when a merge writes
// new.txt; it holds the merge, for which the hooks are off.
func (f *chatCloneFixture) smudge(t *testing.T, body string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the filter is a shell script")
	}
	script := filepath.Join(t.TempDir(), "smudge")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil { //nolint:gosec // script must be executable
		t.Fatal(err)
	}
	writeChatCloneFile(t, filepath.Join(f.clone, ".git", "info"), "attributes", "new.txt filter=hold\n")
	chatCloneGit(t, f.clone, "config", "filter.hold.smudge", script)
}

// wantMerged checks that the clone is at the newest commit of the remote and
// that no merge left its lock file.
func (f *chatCloneFixture) wantMerged(t *testing.T) {
	t.Helper()
	if got, want := f.head(t), f.remoteHead(t); got != want {
		t.Errorf("head of the clone = %s, want the head of the remote %s", got, want)
	}
	if _, err := os.Stat(filepath.Join(f.clone, ".git", "index.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("index.lock: %v, want no such file", err)
	}
}

// originHostCases are the origins with and without the GitHub token.
var originHostCases = map[string]struct {
	url       string // empty: the local path of the remote
	wantToken bool
}{
	"GitHub host":    {"git@github.com:acme/app.git", true},
	"different host": {"git@gitlab.example.com:acme/app.git", false},
	"local path":     {"", false},
}

// setOriginHost gives the clone the ssh origin url and puts an ssh first on
// PATH that serves the local remote for each host.
func setOriginHost(t *testing.T, clone, remote, url string) {
	t.Helper()
	if url == "" {
		return
	}
	fakeSSH(t, fmt.Sprintf("exec git-upload-pack '%s'", remote))
	chatCloneGit(t, clone, "remote", "set-url", "origin", url)
}

// fakeSSH puts an ssh with the shell script body first on PATH.
func fakeSSH(t *testing.T, body string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake ssh is a shell script")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil { //nolint:gosec // script must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GIT_SSH_COMMAND", "ssh")
}

// countTokenCalls installs a provider of a fake GitHub token and returns the
// function that counts its calls.
func countTokenCalls(t *testing.T) func() int64 {
	t.Helper()
	var calls atomic.Int64
	SetGitCredentialProvider(func(context.Context) (string, error) {
		calls.Add(1)
		return testutil.FakeGitHubToken, nil
	})
	t.Cleanup(func() { SetGitCredentialProvider(nil) })
	return calls.Load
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

// The turn waits for a slow fetch at most for its time limit, and the time
// limit of the turn itself, which is shorter here, starts after it. The fetch
// ends at its own limit; until then a second turn says that an update runs.
func TestChatClone_BlockedFetchEndsAtItsTimeLimit(t *testing.T) {
	f := newChatCloneFixture(t, "main")
	f.push(t, "new.txt", "one")
	f.uploadPack(t, "exec sleep 20")
	f.runner.chatClones.timeout = time.Second
	f.runner.chatClones.fetchTimeout = 5 * time.Second

	started := time.Now()
	res, err := f.runner.ExecuteChatTurn(context.Background(), ChatTurn{ProjectPath: f.clone, Text: "q", Timeout: 900 * time.Millisecond}, nil)
	if err != nil || res.Partial || res.Text != "ok" {
		t.Fatalf("turn = %+v, err %v, want a full answer", res, err)
	}
	if elapsed := time.Since(started); elapsed < time.Second || elapsed > 3*time.Second {
		t.Errorf("the turn took %v, want the 1s limit of the wait", elapsed)
	}
	if f.seen[0] != "" {
		t.Errorf("the backend saw new.txt = %q, want the old files", f.seen[0])
	}
	f.wantOneWarn(t, "time limit of 1s reached")

	f.turn(t)
	lines := f.logs.aboveDebug()
	if len(lines) != 2 || !strings.Contains(lines[1], "level=WARN") || !strings.Contains(lines[1], "an earlier update of the clone still runs") {
		t.Errorf("lines above Debug = %q, want a second Warn that an update still runs", lines)
	}

	// The fetch is over: the next turn does not wait for what is left of it.
	f.waitIdle(t)
	started = time.Now()
	f.turn(t)
	if elapsed := time.Since(started); elapsed > 900*time.Millisecond {
		t.Errorf("the next turn took %v, want no wait", elapsed)
	}
	f.logs.want(t, "the fetch reached its time limit of 5s")
}

// A fetch that ends after the time limit of its turn is not lost: it moves
// nothing then, and the next turn merges it, before its own fetch when the
// interval has passed.
func TestChatClone_NextTurnMergesALateFetch(t *testing.T) {
	for name, tt := range map[string]struct {
		interval    time.Duration
		wantFetches int
	}{
		"inside the interval": {0, 1},
		"after the interval":  {time.Nanosecond, 2},
	} {
		t.Run(name, func(t *testing.T) {
			f := newChatCloneFixture(t, "main")
			fetches := f.countUpdates(t, "2")
			f.push(t, "new.txt", "one")
			f.runner.chatClones.timeout = time.Second
			f.runner.chatClones.interval = tt.interval
			before := f.head(t)

			if got := f.turn(t); got != "" {
				t.Errorf("the backend saw new.txt = %q, want the old files", got)
			}
			f.waitIdle(t)
			if got := chatCloneGit(t, f.clone, "rev-parse", "origin/main"); got != f.remoteHead(t) {
				t.Fatal("the fetch did not go on after the turn")
			}
			if got := f.head(t); got != before {
				t.Errorf("head = %s after the late fetch, want %s", got, before)
			}
			f.wantOneWarn(t, "time limit of 1s reached")

			if got := f.turn(t); got != "one" {
				t.Errorf("the backend of the next turn saw new.txt = %q, want the pushed content", got)
			}
			f.wantMerged(t)
			f.waitIdle(t)
			if got := fetches(); got != tt.wantFetches {
				t.Errorf("%d fetches, want %d", got, tt.wantFetches)
			}
		})
	}
}

// A merge that is slower than the time limit of the turn ends well: the turn
// returns at its limit, and the lock is held until the end of the merge, so
// the next turn waits for it.
// mutation pin: release the lock when refreshCloneForChat returns -> this test fails
// mutation pin: the limit of the turn for the merge -> this test fails
func TestChatClone_SlowMergeEndsWell(t *testing.T) {
	f := newChatCloneFixture(t, "main")
	f.push(t, "new.txt", "one")
	marker := filepath.Join(t.TempDir(), "merged")
	f.smudge(t, fmt.Sprintf("sleep 4\necho done > '%s'\ncat", marker))
	f.runner.chatClones.timeout = 3 * time.Second

	started := time.Now()
	f.turn(t)
	if elapsed := time.Since(started); elapsed > 4*time.Second {
		t.Errorf("the turn took %v, want the 3s limit of the wait", elapsed)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the merge ended before the time limit: the test shows nothing")
	}
	if got := f.turn(t); got != "one" {
		t.Errorf("the backend of the second turn saw new.txt = %q, want it to wait for the merge", got)
	}
	f.wantMerged(t)
	f.wantOneWarn(t, "time limit of 3s reached")
}

// A child of the merge that holds the output pipe does not hold the lock of
// the clone, whether git waits for it or not.
// mutation pin: fastForwardClone without the WaitDelay -> this test fails
func TestChatClone_ChildOfTheMergeKeepsNoLock(t *testing.T) {
	for name, tt := range map[string]struct {
		smudge  string
		merged  bool
		wantLog string
	}{
		"git waits for the child": {"sleep 20 &\ncat", false, "the merge reached its time limit of 2s"},
		"git ends before it":      {"sleep 20 >/dev/null &\ncat", true, "clone is up to date with origin"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newChatCloneFixture(t, "main")
			f.push(t, "new.txt", "one")
			f.smudge(t, tt.smudge)
			f.runner.chatClones.timeout = time.Second
			f.runner.chatClones.mergeTimeout = 2 * time.Second
			f.runner.chatClones.mergeWaitDelay = 2 * time.Second

			started := time.Now()
			f.turn(t)
			f.waitIdle(t)
			if elapsed := time.Since(started); elapsed > 10*time.Second {
				t.Errorf("the lock was free after %v, want the limit of the merge and the wait delay", elapsed)
			}
			f.logs.want(t, tt.wantLog)
			if _, err := os.Stat(filepath.Join(f.clone, ".git", "index.lock")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("index.lock: %v, want no such file", err)
			}
			if tt.merged {
				f.wantMerged(t)
			}
			started = time.Now()
			f.turn(t)
			if elapsed := time.Since(started); elapsed > 900*time.Millisecond {
				t.Errorf("the next turn took %v, want no wait", elapsed)
			}
		})
	}
}

// No hook of the clone runs for the fetch and for the merge.
// mutation pin: the merge without secretpatterns.HooksOffArgs -> this test fails
func TestChatClone_RunsNoHook(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the hooks are shell scripts")
	}
	f := newChatCloneFixture(t, "main")
	f.push(t, "new.txt", "one")
	hooks, markers := t.TempDir(), t.TempDir()
	for _, hook := range []string{"post-merge", "reference-transaction"} {
		body := fmt.Sprintf("#!/bin/sh\necho ran > '%s'\n", filepath.Join(markers, hook))
		if err := os.WriteFile(filepath.Join(hooks, hook), []byte(body), 0o755); err != nil { //nolint:gosec // hook must be executable
			t.Fatal(err)
		}
	}
	chatCloneGit(t, f.clone, "config", "core.hooksPath", hooks)

	f.turn(t)

	f.wantMerged(t)
	ran, err := os.ReadDir(markers)
	if err != nil {
		t.Fatal(err)
	}
	for _, hook := range ran {
		t.Errorf("the %s hook of the clone ran", hook.Name())
	}
}

// A locked origin/main: git updates only FETCH_HEAD, a file that each fetch
// in the clone writes. The update fetches one more time and never merges it.
// mutation pin: accept the ref FETCH_HEAD in chatCloneUpdate.fetch -> this test fails
func TestChatClone_FetchHeadIsNotMerged(t *testing.T) {
	for name, tt := range map[string]struct {
		upload string // runs before the second fetch answers
		want   string
	}{
		"locked for both fetches": {"", ""},
		"free for the second one": {"rm -f '%s'", "one"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newChatCloneFixture(t, "main")
			f.push(t, "new.txt", "one")
			lock := filepath.Join(f.clone, ".git", "refs", "remotes", "origin", "main.lock")
			writeChatCloneFile(t, filepath.Dir(lock), filepath.Base(lock), "")
			release := ":"
			if tt.upload != "" {
				release = fmt.Sprintf(tt.upload, lock)
			}
			count := filepath.Join(t.TempDir(), "fetches")
			f.uploadPack(t, fmt.Sprintf("[ -e '%s' ] && %s\necho fetch >> '%s'\nexec git-upload-pack \"$@\"", count, release, count))
			f.runner.chatClones.fetchRetryDelay = 10 * time.Millisecond
			before := f.head(t)

			if got := f.turn(t); got != tt.want {
				t.Errorf("the backend saw new.txt = %q, want %q", got, tt.want)
			}

			raw, err := os.ReadFile(count)
			if err != nil || strings.Count(string(raw), "fetch") != 2 {
				t.Errorf("fetches = %q, %v, want 2", raw, err)
			}
			if tt.want != "" {
				f.wantMerged(t)
				return
			}
			if got := f.head(t); got != before {
				t.Errorf("head = %s, want %s: FETCH_HEAD was merged", got, before)
			}
			f.wantOneWarn(t, "two fetches did not update origin/main")
		})
	}
}

// The configured base branch wins over the branch of origin/HEAD.
// mutation pin: chatCloneUpdate.baseBranch without the configured branch -> this test fails
func TestChatClone_ConfiguredBaseBranch(t *testing.T) {
	for clone, want := range map[string]string{"develop": "one", "main": ""} {
		t.Run("clone on "+clone, func(t *testing.T) {
			ResetSecretGateConfigForTest()
			t.Cleanup(ResetSecretGateConfigForTest)
			f := newChatCloneFixture(t, "main")
			chatCloneGit(t, f.pusher, "push", "-q", "origin", "HEAD:develop")
			chatCloneGit(t, f.clone, "fetch", "-q", "origin")
			chatCloneGit(t, f.clone, "checkout", "-q", "-B", clone, "origin/"+clone)
			SetSecretGateProject(f.clone, SecretGateProject{DefaultBranch: "develop"})
			f.branch = clone
			f.push(t, "new.txt", "one")

			if got := f.turn(t); got != want {
				t.Errorf("the backend saw new.txt = %q, want %q", got, want)
			}
			if want == "" {
				f.wantOneWarn(t, `not on the default branch`)
				return
			}
			f.wantMerged(t)
		})
	}
}

// Only an origin on a GitHub host gets the GitHub token.
// mutation pin: the token for each host in chatCloneUpdate.fetch -> this test fails
func TestChatClone_TokenOnlyForGitHubHost(t *testing.T) {
	for name, tt := range originHostCases {
		t.Run(name, func(t *testing.T) {
			f := newChatCloneFixture(t, "main")
			f.push(t, "new.txt", "one")
			setOriginHost(t, f.clone, f.remote, tt.url)
			calls := countTokenCalls(t)

			if got := f.turn(t); got != "one" {
				t.Errorf("the backend saw new.txt = %q, want the pushed content", got)
			}
			if got := calls() > 0; got != tt.wantToken {
				t.Errorf("token provider called = %v, want %v", got, tt.wantToken)
			}
		})
	}
}

// A cancelled turn ends as before and its update is no problem to report. It
// does not count as a try: the next turn in the interval starts an update.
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

	// refreshCloneForChat and no turn: the backend blocks.
	updates := f.countUpdates(t, "0")
	f.push(t, "new.txt", "one")
	f.runner.refreshCloneForChat(context.Background(), f.clone)
	f.wantMerged(t)
	if got := updates(); got != 1 {
		t.Errorf("%d updates in the next turn, want 1", got)
	}
	if lines := f.logs.aboveDebug(); len(lines) != 0 {
		t.Errorf("lines above Debug: %q", lines)
	}
}

// lateFetch leaves the clone with a fetched commit that is not merged: the
// fetch of the turn takes longer than the turn waits for it.
func (f *chatCloneFixture) lateFetch(t *testing.T) {
	t.Helper()
	f.countUpdates(t, "1")
	f.runner.chatClones.timeout = 500 * time.Millisecond
	if got := f.turn(t); got != "" {
		t.Fatalf("the backend saw new.txt = %q, want the old files", got)
	}
	f.waitIdle(t)
	f.runner.chatClones.timeout = 0
	if got := chatCloneGit(t, f.clone, "rev-parse", "origin/main"); got != f.remoteHead(t) {
		t.Fatal("the late fetch did not update origin/main: the test shows nothing")
	}
}

// A due merge that fails one time is not lost: inside the interval the next
// turn tries it again, and after the interval the same turn goes on with its
// own fetch.
// mutation pin: a failed due merge clears mergeDue or ends the update before its due fetch -> this test fails
func TestChatClone_FailedDueMergeIsNotLost(t *testing.T) {
	for name, tt := range map[string]struct {
		interval time.Duration
		// want is new.txt in the turn of the failed merge and in the next one.
		want [2]string
	}{
		"inside the interval": {time.Hour, [2]string{"", "one"}},
		"after the interval":  {time.Nanosecond, [2]string{"two", "two"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newChatCloneFixture(t, "main")
			f.runner.chatClones.interval = tt.interval
			f.push(t, "new.txt", "one")
			f.lateFetch(t)

			// The untracked file is in the way of the first merge only: the
			// fetch after it removes it, or else the test.
			blocker := filepath.Join(f.clone, "new.txt")
			writeChatCloneFile(t, f.clone, "new.txt", "in the way")
			f.uploadPack(t, fmt.Sprintf("grep -q 'in the way' '%[1]s' && rm '%[1]s'\nexec git-upload-pack \"$@\"", blocker))
			if tt.want[0] != "" {
				f.push(t, "new.txt", tt.want[0])
			}
			got := f.turn(t)
			if tt.want[0] == "" {
				if got != "in the way" {
					t.Errorf("the backend saw new.txt = %q, want the file in the way", got)
				}
				if err := os.Remove(blocker); err != nil {
					t.Fatal(err)
				}
			} else if got != tt.want[0] {
				t.Errorf("the backend saw new.txt = %q, want %q from the fetch of the same turn", got, tt.want[0])
			}
			f.logs.want(t, "fast-forward to origin/main not possible")

			if got := f.turn(t); got != tt.want[1] {
				t.Errorf("the backend of the next turn saw new.txt = %q, want %q", got, tt.want[1])
			}
			f.wantMerged(t)
		})
	}
}

// slowMergeTurn starts a turn whose merge runs until the returned function is
// called, and returns when the merge runs. end is closed when the turn is over.
func (f *chatCloneFixture) slowMergeTurn(t *testing.T, ctx context.Context) (release func(), end <-chan struct{}) {
	t.Helper()
	return f.slowMerge(t, func() {
		_, _ = f.runner.ExecuteChatTurn(ctx, ChatTurn{ProjectPath: f.clone, Text: "q"}, nil)
	})
}

// slowMerge is slowMergeTurn for each caller of the merge.
func (f *chatCloneFixture) slowMerge(t *testing.T, call func()) (release func(), end <-chan struct{}) {
	t.Helper()
	dir := t.TempDir()
	started, free := filepath.Join(dir, "started"), filepath.Join(dir, "free")
	f.smudge(t, fmt.Sprintf("echo x > '%s'\nwhile [ ! -e '%s' ]; do sleep 0.05; done\ncat", started, free))
	over := make(chan struct{})
	go func() {
		defer close(over)
		call()
	}()
	release = func() { writeChatCloneFile(t, dir, "free", "") }
	for limit := time.Now().Add(20 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(started); err == nil {
			return release, over
		}
		if time.Now().After(limit) {
			release()
			t.Fatal("the merge did not start")
		}
	}
}

// A merge that outlives its turn counts in RunsInFlight until it has ended,
// after the time limit of the wait and after a cancel.
// mutation pin: refreshCloneForChat without beginRunInFlight for the update in the background -> this test fails
func TestChatClone_UpdateInTheBackgroundIsInFlight(t *testing.T) {
	for name, cancelled := range map[string]bool{"time limit of the wait": false, "cancelled turn": true} {
		t.Run(name, func(t *testing.T) {
			f := newChatCloneFixture(t, "main")
			f.push(t, "new.txt", "one")
			if !cancelled {
				f.runner.chatClones.timeout = 2 * time.Second
			}
			before := RunsInFlight()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			release, end := f.slowMergeTurn(t, ctx)
			if got := RunsInFlight() - before; got != 1 {
				t.Errorf("while the turn waits: RunsInFlight() - before = %d, want 1", got)
			}
			if cancelled {
				cancel()
			}
			<-end
			if got := RunsInFlight() - before; got != 1 {
				t.Errorf("after the turn, with the merge open: RunsInFlight() - before = %d, want 1", got)
			}
			release()
			f.waitIdle(t)
			for limit := time.Now().Add(5 * time.Second); RunsInFlight() != before; time.Sleep(10 * time.Millisecond) {
				if time.Now().After(limit) {
					t.Fatalf("after the merge: RunsInFlight() - before = %d, want 0", RunsInFlight()-before)
				}
			}
			f.wantMerged(t)
		})
	}
}

// The merge of a cancelled turn goes on, and its failure gives a Warn line.
// mutation pin: no reader of done after a cancelled turn -> this test fails
func TestChatClone_FailedMergeOfACancelledTurnIsLogged(t *testing.T) {
	f := newChatCloneFixture(t, "main")
	f.push(t, "new.txt", "one")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	release, end := f.slowMergeTurn(t, ctx)
	cancel()
	<-end
	if lines := f.logs.aboveDebug(); len(lines) != 0 {
		t.Errorf("lines above Debug before the end of the merge: %q", lines)
	}
	// A lock of the branch: git cannot write the new head at the end.
	lock := filepath.Join(f.clone, ".git", "refs", "heads", "main.lock")
	writeChatCloneFile(t, filepath.Dir(lock), filepath.Base(lock), "")
	release()
	f.waitIdle(t)
	f.logs.want(t, "the clone update in the background failed")
	f.wantOneWarn(t, "fast-forward to origin/main not possible")
}

// cloneMergeCallers are the two callers of fastForwardClone.
var cloneMergeCallers = map[string]func(ctx context.Context, f *chatCloneFixture){
	"chat turn": func(ctx context.Context, f *chatCloneFixture) {
		_, _ = f.runner.ExecuteChatTurn(ctx, ChatTurn{ProjectPath: f.clone, Text: "q"}, nil)
	},
	"syncMainBranch": func(ctx context.Context, f *chatCloneFixture) {
		_ = f.runner.syncMainBranch(ctx, f.clone)
	},
}

// The issue GH-7222 sets the limit: 30 minutes, and never none.
func TestChatClone_MergeTimeoutValue(t *testing.T) {
	if chatCloneMergeTimeout != 30*time.Minute {
		t.Errorf("chatCloneMergeTimeout = %s, want 30m", chatCloneMergeTimeout)
	}
	if got := new(chatCloneUpdates).mergeLimits().timeout; got != chatCloneMergeTimeout {
		t.Errorf("limit of the merge = %s, want chatCloneMergeTimeout", got)
	}
}

// A merge that its limit ends leaves the files that it already wrote, and the
// Warn line of each caller says so.
// mutation pin: the error of the limit without the half-written files -> this test fails
func TestCloneMerge_LimitNamesTheHalfWrittenFiles(t *testing.T) {
	for name, call := range cloneMergeCallers {
		t.Run(name, func(t *testing.T) {
			f := newChatCloneFixture(t, "main")
			f.push(t, "a.txt", "first") // git writes it before new.txt
			f.push(t, "new.txt", "one")
			f.smudge(t, "exec sleep 10")
			f.runner.chatClones.mergeTimeout = time.Second
			f.runner.chatClones.mergeWaitDelay = time.Second
			before := f.head(t)

			call(context.Background(), f)

			f.wantOneWarn(t, "the merge reached its time limit of 1s, the clone can hold half-written files and a person must clean it")
			if got := f.head(t); got != before {
				t.Errorf("head = %s, want the old commit %s", got, before)
			}
			if _, err := os.Stat(filepath.Join(f.clone, "a.txt")); err != nil {
				t.Errorf("a.txt: %v, want the file that the merge wrote before its limit", err)
			}
		})
	}
}

// CloneMergesInFlight counts a merge until git has returned, also after the
// chat turn has ended and for a merge that fails.
// mutation pin: fastForwardClone without the count -> this test fails
func TestCloneMergesInFlight(t *testing.T) {
	for name, call := range cloneMergeCallers {
		for _, fails := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, merge fails %v", name, fails), func(t *testing.T) {
				f := newChatCloneFixture(t, "main")
				f.push(t, "new.txt", "one")
				before := CloneMergesInFlight()
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				release, end := f.slowMerge(t, func() { call(ctx, f) })
				cancel()
				if name == "chat turn" {
					<-end // syncMainBranch returns only after the merge
				}
				if got := CloneMergesInFlight() - before; got != 1 {
					t.Errorf("while the merge runs: CloneMergesInFlight() - before = %d, want 1", got)
				}
				if fails {
					// A lock of the branch: git cannot write the new head at the end.
					lock := filepath.Join(f.clone, ".git", "refs", "heads", "main.lock")
					writeChatCloneFile(t, filepath.Dir(lock), filepath.Base(lock), "")
				}
				release()
				<-end
				f.waitIdle(t)
				if got := CloneMergesInFlight() - before; got != 0 {
					t.Errorf("after the merge: CloneMergesInFlight() - before = %d, want 0", got)
				}
				if fails {
					f.logs.want(t, "level=WARN")
					return
				}
				f.wantMerged(t)
			})
		}
	}
}

// The checkout of a merge can contact the remote, so the merge never prompts
// on the terminal either.
// mutation pin: fastForwardClone without gitNoPromptEnv -> this test fails
func TestCloneMerge_NeverPrompts(t *testing.T) {
	for name, call := range cloneMergeCallers {
		t.Run(name, func(t *testing.T) {
			f := newChatCloneFixture(t, "main")
			f.push(t, "new.txt", "one")
			t.Setenv("GIT_TERMINAL_PROMPT", "1")
			seen := filepath.Join(t.TempDir(), "env")
			// Only the one variable: the environment can hold credentials.
			f.smudge(t, fmt.Sprintf("env | grep '^GIT_TERMINAL_PROMPT=' > '%s'\ncat", seen))

			call(context.Background(), f)

			f.wantMerged(t)
			raw, err := os.ReadFile(seen)
			if got := strings.TrimSpace(string(raw)); err != nil || got != "GIT_TERMINAL_PROMPT=0" {
				t.Errorf("environment of the merge has %q, %v, want GIT_TERMINAL_PROMPT=0", got, err)
			}
		})
	}
}

// A fetch from a GitHub host never prompts on the terminal: with a token, with
// no token provider and after a failed token.
// mutation pin: chatCloneUpdate.fetch without noPrompt -> this test fails
func TestChatClone_FetchNeverPrompts(t *testing.T) {
	for name, provider := range map[string]GitTokenProvider{
		"token":        func(context.Context) (string, error) { return testutil.FakeGitHubToken, nil },
		"no provider":  nil,
		"failed token": func(context.Context) (string, error) { return "", errors.New("no token") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newChatCloneFixture(t, "main")
			f.push(t, "new.txt", "one")
			SetGitCredentialProvider(provider)
			t.Cleanup(func() { SetGitCredentialProvider(nil) })
			t.Setenv("GIT_TERMINAL_PROMPT", "1")
			seen := filepath.Join(t.TempDir(), "prompt")
			chatCloneGit(t, f.clone, "remote", "set-url", "origin", "git@github.com:acme/app.git")
			fakeSSH(t, fmt.Sprintf("printf '%%s' \"$GIT_TERMINAL_PROMPT\" > '%s'\nexec git-upload-pack '%s'", seen, f.remote))

			if got := f.turn(t); got != "one" {
				t.Errorf("the backend saw new.txt = %q, want the pushed content", got)
			}
			if raw, err := os.ReadFile(seen); err != nil || string(raw) != "0" {
				t.Errorf("GIT_TERMINAL_PROMPT of the fetch = %q, %v, want 0", raw, err)
			}
		})
	}
}

// The host that git connects to decides about the token, not the configured
// URL.
// mutation pin: originOnGitHub reads the raw URL of originURL -> this test fails
func TestOriginOnGitHub_ReadsTheRewrittenURL(t *testing.T) {
	for name, tt := range map[string]struct {
		url, base, insteadOf string
		want                 bool
	}{
		"GitHub host, no rewrite":        {"https://github.com/acme/app.git", "", "", true},
		"different host, no rewrite":     {"https://gitlab.example.com/acme/app.git", "", "", false},
		"GitHub host to a different one": {"https://github.com/acme/app.git", "https://mirror.example.com/", "https://github.com/", false},
		"GitHub host to a local path":    {"https://github.com/acme/app.git", "/srv/mirror/", "https://github.com/", false},
		"shorthand of GitHub":            {"gh:acme/app", "https://github.com/", "gh:", true},
		"shorthand of a different host":  {"gl:acme/app", "https://gitlab.example.com/", "gl:", false},
		"no origin":                      {"", "", "", false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			chatCloneGit(t, dir, "init", "-q")
			if tt.url != "" {
				chatCloneGit(t, dir, "remote", "add", "origin", tt.url)
			}
			if tt.base != "" {
				chatCloneGit(t, dir, "config", "url."+tt.base+".insteadOf", tt.insteadOf)
			}
			if got := originOnGitHub(context.Background(), dir); got != tt.want {
				t.Errorf("originOnGitHub = %v, want %v", got, tt.want)
			}
		})
	}
}

// On the agent route the limit of a merge stops git through sudo: the daemon
// may signal neither sudo nor git. SIGTERM first, on which git removes its
// lock file, and SIGKILL for a group that does not end on it.
// mutation pin: cmd.Cancel of fastForwardClone signals only cmd.Process -> this test fails
func TestFastForwardClone_AgentRouteStopsTheGroup(t *testing.T) {
	for name, tt := range map[string]struct {
		run         string // how the fake sudo, which never ends on TERM, runs git
		wantSignals []string
	}{
		"git ends on SIGTERM":  {`"$@"`, []string{"TERM"}},
		"the group ignores it": {`(trap '' TERM; "$@"; sleep 20)`, []string{"TERM", "KILL"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newChatCloneFixture(t, "main")
			f.push(t, "new.txt", "one")
			chatCloneGit(t, f.clone, "fetch", "-q", "origin")
			f.smudge(t, "exec sleep 20")
			signals := filepath.Join(t.TempDir(), "signals")
			fakeSudo := t.TempDir()
			body := fmt.Sprintf(`#!/bin/sh
shift 3
if [ "$1" = kill ]; then
  echo "$3" >> '%s'
  shift
  kill "$@"
  exit
fi
while [ "$1" != -- ]; do shift; done
shift
trap : TERM
%s &
while kill -0 $! 2>/dev/null; do wait $!; done
`, signals, tt.run)
			if err := os.WriteFile(filepath.Join(fakeSudo, "sudo"), []byte(body), 0o755); err != nil { //nolint:gosec // mock must be executable
				t.Fatal(err)
			}
			t.Setenv("PATH", fakeSudo+string(os.PathListSeparator)+os.Getenv("PATH"))
			stubRunAsGOOS(t)
			setRunAsStateForTest(t, gitRouteSettings(t, filepath.Dir(f.clone)), "")

			started := time.Now()
			_, err := fastForwardClone(context.Background(), f.clone, "origin/main", cloneMergeOptions{timeout: 2 * time.Second, waitDelay: 3 * time.Second})
			if err == nil || !strings.Contains(err.Error(), "the merge reached its time limit of 2s") {
				t.Errorf("err = %v, want the time limit of the merge", err)
			}
			if elapsed := time.Since(started); elapsed > 12*time.Second {
				t.Errorf("the merge ended after %v, want its limit and the wait delay", elapsed)
			}
			raw, err := os.ReadFile(signals)
			if err != nil || !slices.Equal(strings.Fields(string(raw)), tt.wantSignals) {
				t.Errorf("signals through sudo = %q, %v, want %v", raw, err, tt.wantSignals)
			}
			if len(tt.wantSignals) == 1 {
				if _, err := os.Stat(filepath.Join(f.clone, ".git", "index.lock")); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("index.lock: %v, want no such file", err)
				}
			}
		})
	}
}
