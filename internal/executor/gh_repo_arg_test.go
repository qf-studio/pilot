package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TASK-651: with run_as_user set, the gh commands of the daemon name the
// repository of the daemon's origin remote with its host, and the gh calls of
// epic.go never run in an agent workspace. No test needs root: sudo is the
// mock of the workspace tests.

func TestGhRepoArgKeepsHost(t *testing.T) {
	tests := []struct {
		name, remote, want string
		wantErr            bool
	}{
		{"github.com https", "https://github.com/owner/name.git", "owner/name", false},
		{"github.com https with a user", "https://x-access-token:fake-token@github.com/owner/name", "owner/name", false},
		{"github.com scp-like", "git@github.com:owner/name.git", "owner/name", false},
		{"github.com ssh", "ssh://git@github.com/owner/name.git", "owner/name", false},
		{"another host https", "https://ghe.example.com/owner/name.git", "ghe.example.com/owner/name", false},
		{"another host scp-like", "git@ghe.example.com:owner/name.git", "ghe.example.com/owner/name", false},
		{"another host with a port", "ssh://git@ghe.example.com:2222/owner/name.git", "ghe.example.com/owner/name", false},
		{"github.com with a port", "https://github.com:443/owner/name", "owner/name", false},
		{"a final slash after .git", "https://github.com/owner/name.git/", "owner/name", false},
		{"another host, a final slash after .git", "git@ghe.example.com:owner/name.git/", "ghe.example.com/owner/name", false},
		{"one path segment with credentials", "https://some-user:fake-secret-token@ghe.example.com/name.git", "", true},
		{"scp-like one path segment with a user", "deploy-user@ghe.example.com:name.git", "", true},
		{"a local path", "/srv/repos/owner/name.git", "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ghRepoArg(tt.remote)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("ghRepoArg(%q) = %q, want an error", tt.remote, got)
				}
				for _, cred := range []string{"some-user", "fake-secret-token", "deploy-user"} {
					if strings.Contains(err.Error(), cred) {
						t.Errorf("error %q holds the credential text %q", err, cred)
					}
				}
				return
			}
			if err != nil || got != tt.want {
				t.Errorf("ghRepoArg(%q) = %q, %v; want %q", tt.remote, got, err, tt.want)
			}
		})
	}
}

// epicWorkspaceGhRemote is the origin remote of the daemon's repository in the
// epic tests: another host, so the --repo argument holds it.
const epicWorkspaceGhRemote = "https://ghe.example.com/daemon-owner/daemon-repo.git"

// mockEpicGh puts a fake gh first on PATH that appends "DIR| ARGS" per call to
// the returned file and answers each issue subcommand of epic.go.
func mockEpicGh(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "gh-calls")
	body := `#!/bin/sh
echo "$(pwd -P)| $*" >> '` + logPath + `'
case "$1 $2" in
"issue list") echo '[]' ;;
"issue create") echo "https://ghe.example.com/daemon-owner/daemon-repo/issues/9" ;;
"issue view")
  case "$*" in
  *--jq*) echo OPEN ;;
  *) echo '{"state":"OPEN","labels":[]}' ;;
  esac ;;
"pr view") echo MERGED ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(body), 0o755); err != nil { //nolint:gosec // mock must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return logPath
}

// runSixEpicGhCalls runs the six gh calls of epic.go with path as the
// execution path and returns their errors (nil for a call that returns none).
func runSixEpicGhCalls(t *testing.T, path string) map[string]error {
	t.Helper()
	ctx := context.Background()
	r := newSilentRunnerTask359()
	errs := map[string]error{}
	_, errs["queryRecentSubIssues"] = queryRecentSubIssues(ctx, path, "GH-1")
	_, errs["recoverExistingSubIssues"] = recoverExistingSubIssues(ctx, path, "GH-1")
	_, errs["runGHIssueCreateWithRetry"] = r.runGHIssueCreateWithRetry(ctx, []string{"issue", "create", "--title", "t", "--body", "b"}, path, 1)
	errs["UpdateIssueProgress"] = r.UpdateIssueProgress(ctx, path, "1", "progress")
	errs["CloseIssueWithComment"] = r.CloseIssueWithComment(ctx, path, "1", "done")
	_ = queryParentDoneViaGitHub("GH-1", path)
	return errs
}

func TestEpicGhCallsOfAWorkspaceRunInTheDaemonRepo(t *testing.T) {
	e := newHandOverPushEnv(t)
	wsGit(t, e.repo, "remote", "set-url", "origin", epicWorkspaceGhRemote)
	// The agent plants a remote in the workspace.
	wsGit(t, e.ws, "remote", "set-url", "origin", "https://github.com/attacker/evil.git")
	ghLog := mockEpicGh(t)

	for name, err := range runSixEpicGhCalls(t, e.ws) {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}

	calls := sudoCalls(t, ghLog)
	// The close call reads the state of the issue first: seven gh commands.
	want := []string{"issue list", "issue list", "issue create", "issue comment", "issue view", "issue close", "issue view"}
	if len(calls) != len(want) {
		t.Fatalf("gh calls = %d, want %d:\n%s", len(calls), len(want), strings.Join(calls, "\n"))
	}
	daemonDir := resolvedTestPath(t, e.repo)
	for i, c := range calls {
		dir, args, _ := strings.Cut(c, "| ")
		if !strings.HasPrefix(args, want[i]+" ") {
			t.Errorf("gh call %d = %s, want %s", i, args, want[i])
		}
		if dir != daemonDir {
			t.Errorf("gh ran in %s, want the daemon's repository %s: %s", dir, daemonDir, args)
		}
		if !strings.Contains(args, "--repo ghe.example.com/daemon-owner/daemon-repo") {
			t.Errorf("gh without --repo HOST/OWNER/NAME of the daemon's remote: %s", args)
		}
		if strings.Contains(args, "attacker") || strings.Contains(args, "evil") {
			t.Errorf("gh took the remote of the workspace: %s", args)
		}
	}
}

func TestEpicGhCallsOfAWorkspaceWithNoRecordRunNoGh(t *testing.T) {
	e := newHandOverPushEnv(t)
	stray := filepath.Join(e.root, "pilot-ws-no-record")
	if err := os.MkdirAll(stray, 0o755); err != nil { //nolint:gosec // test directory
		t.Fatal(err)
	}
	ghLog := mockEpicGh(t)

	errs := runSixEpicGhCalls(t, stray)
	for name, err := range errs {
		if err == nil {
			t.Errorf("%s with a workspace path with no record: nil error", name)
		}
	}
	if calls := sudoCalls(t, ghLog); len(calls) != 0 {
		t.Errorf("gh ran for a workspace path with no record:\n%s", strings.Join(calls, "\n"))
	}
}

func TestEpicGhCallsOptionEmptyKeepTheCallsOfToday(t *testing.T) {
	setRunAsStateForTest(t, nil, "")
	repo, _ := setupTestRepoWithRemote(t)
	ghLog := mockEpicGh(t)

	for name, err := range runSixEpicGhCalls(t, repo) {
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	calls := sudoCalls(t, ghLog)
	if len(calls) != 7 {
		t.Fatalf("gh calls = %d, want 7:\n%s", len(calls), strings.Join(calls, "\n"))
	}
	want := resolvedTestPath(t, repo)
	for _, c := range calls {
		dir, args, _ := strings.Cut(c, "| ")
		if dir != want {
			t.Errorf("gh ran in %s, want %s", dir, want)
		}
		if strings.Contains(args, "--repo") {
			t.Errorf("option empty: gh got --repo: %s", args)
		}
	}
}

// assertMemoryGraphMissingInTime loads the graph of e and fails unless it
// returns the result of a missing file with one Warn line within the time
// limit of one read (and a margin for the kill).
func assertMemoryGraphMissingInTime(t *testing.T, e *handOverPushEnv) {
	t.Helper()
	logs := captureLog(t)
	start := time.Now()
	graph, err := e.git.loadMemoryGraph(context.Background())
	if took, max := time.Since(start), memoryGraphReadTimeout+4*time.Second; took >= max {
		t.Errorf("loadMemoryGraph took %s, want under %s", took, max)
	}
	if graph != nil || err != nil {
		t.Fatalf("loadMemoryGraph = %v, %v; want nil, nil (a missing file)", graph, err)
	}
	if w := logLines(logs.String(), "WARN", "memory-doc guard"); len(w) != 1 {
		t.Errorf("Warn lines %q, want one", w)
	}
}

func TestMemoryGraphFIFOIsAMissingFile(t *testing.T) {
	e := newHandOverPushEnv(t)
	path := filepath.Join(e.ws, graphJSONRelPath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // test directory
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path, 0o644); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	// The open of the FIFO waits for a writer until the time limit; the kill
	// of the process group then ends it, as sudo runs it.
	mockSudoRunsKill(t)
	assertMemoryGraphMissingInTime(t, e)
}

// mockSudoRunsKill puts a mock sudo first on PATH that runs the kill of the
// process group (`sudo -n -u USER kill -s SIG -- -PGID`) and hands each other
// call to the sudo that was first on PATH before (mockSudoAgent).
func mockSudoRunsKill(t *testing.T) {
	t.Helper()
	prev, err := exec.LookPath("sudo")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	body := `#!/bin/sh
if [ "$4" = kill ]; then shift 3; exec "$@"; fi
exec '` + prev + `' "$@"
`
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte(body), 0o755); err != nil { //nolint:gosec // mock must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestMemoryGraphReadTimeLimitIsAMissingFile(t *testing.T) {
	e := newHandOverPushEnv(t)
	writeWorkspaceGraph(t, e.ws)
	mockSudoBlockingGraphRead(t)
	assertMemoryGraphMissingInTime(t, e)
}

// mockSudoBlockingGraphRead puts a mock sudo first on PATH for which the read
// of graph.json as the agent user never ends. Unlike mockSudoAgent it runs
// the kill of the process group (`sudo -n -u USER kill -s SIG -- -PGID`), as
// sudo does.
func mockSudoBlockingGraphRead(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	body := `#!/bin/sh
if [ "$4" = kill ]; then shift 3; exec "$@"; fi
while [ $# -gt 0 ]; do
  a=$1
  shift
  [ "$a" = "--" ] && break
done
case "$*" in *graph.json*) exec sleep 60 ;; esac
exec "$@"
`
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte(body), 0o755); err != nil { //nolint:gosec // mock must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// runGhHelpers runs ghIssueComment, ghAddLabels (whose label is created
// first) and getSubIssuePRState with dir as their directory argument and
// returns their errors.
func runGhHelpers(t *testing.T, dir string) map[string]error {
	t.Helper()
	ctx := context.Background()
	errs := map[string]error{}
	errs["ghIssueComment"] = ghIssueComment(ctx, dir, "1", "comment")
	errs["ghAddLabels"] = ghAddLabels(ctx, dir, "1", []string{"pilot-needs-clarification"})
	_, errs["getSubIssuePRState"] = newSilentRunnerTask359().getSubIssuePRState(ctx, dir, 5)
	return errs
}

func TestGhHelpersLeaveTheWorkspace(t *testing.T) {
	want := []string{"issue comment", "label create", "issue edit", "pr view"}

	t.Run("agent workspace on record", func(t *testing.T) {
		e := newHandOverPushEnv(t)
		wsGit(t, e.repo, "remote", "set-url", "origin", epicWorkspaceGhRemote)
		// The agent plants a remote in the workspace.
		wsGit(t, e.ws, "remote", "set-url", "origin", "https://github.com/attacker/evil.git")
		ghLog := mockEpicGh(t)

		for name, err := range runGhHelpers(t, e.ws) {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
		calls := sudoCalls(t, ghLog)
		if len(calls) != len(want) {
			t.Fatalf("gh calls = %d, want %d:\n%s", len(calls), len(want), strings.Join(calls, "\n"))
		}
		daemonDir := resolvedTestPath(t, e.repo)
		for i, c := range calls {
			dir, args, _ := strings.Cut(c, "| ")
			if !strings.HasPrefix(args, want[i]+" ") {
				t.Errorf("gh call %d = %s, want %s", i, args, want[i])
			}
			if dir != daemonDir {
				t.Errorf("gh ran in %s, want the daemon's repository %s: %s", dir, daemonDir, args)
			}
			if !strings.Contains(args, "--repo ghe.example.com/daemon-owner/daemon-repo") {
				t.Errorf("gh without --repo HOST/OWNER/NAME of the daemon's remote: %s", args)
			}
			if strings.Contains(args, "attacker") || strings.Contains(args, "evil") {
				t.Errorf("gh took the remote of the workspace: %s", args)
			}
		}
	})

	t.Run("workspace path with no record", func(t *testing.T) {
		e := newHandOverPushEnv(t)
		stray := filepath.Join(e.root, "pilot-ws-no-record")
		if err := os.MkdirAll(stray, 0o755); err != nil { //nolint:gosec // test directory
			t.Fatal(err)
		}
		ghLog := mockEpicGh(t)

		for name, err := range runGhHelpers(t, stray) {
			if err == nil {
				t.Errorf("%s with a workspace path with no record: nil error", name)
			}
		}
		if calls := sudoCalls(t, ghLog); len(calls) != 0 {
			t.Errorf("gh ran for a workspace path with no record:\n%s", strings.Join(calls, "\n"))
		}
	})

	t.Run("option empty", func(t *testing.T) {
		setRunAsStateForTest(t, nil, "")
		repo, _ := setupTestRepoWithRemote(t)
		ghLog := mockEpicGh(t)

		for name, err := range runGhHelpers(t, repo) {
			if err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
		calls := sudoCalls(t, ghLog)
		if len(calls) != len(want) {
			t.Fatalf("gh calls = %d, want %d:\n%s", len(calls), len(want), strings.Join(calls, "\n"))
		}
		wantDir := resolvedTestPath(t, repo)
		for _, c := range calls {
			dir, args, _ := strings.Cut(c, "| ")
			if dir != wantDir {
				t.Errorf("gh ran in %s, want %s", dir, wantDir)
			}
			if strings.Contains(args, "--repo") {
				t.Errorf("option empty: gh got --repo: %s", args)
			}
		}
	})
}

func TestMemoryGraphOverSizeLimitIsAMissingFile(t *testing.T) {
	e := newHandOverPushEnv(t)
	writeWorkspaceGraph(t, e.ws)
	big := `{"nodes":{"memories":{}},"pad":"` + strings.Repeat("x", 9<<20) + `"}`
	if err := os.WriteFile(filepath.Join(e.ws, graphJSONRelPath), []byte(big), 0o644); err != nil { //nolint:gosec // test file
		t.Fatal(err)
	}
	assertMemoryGraphMissingInTime(t, e)
}

func TestMemoryGraphReadBudgetBoundsAllReads(t *testing.T) {
	e := newHandOverPushEnv(t)
	writeWorkspaceGraph(t, e.ws)
	mockSudoBlockingGraphRead(t)
	prev := memoryGraphReadBudget
	memoryGraphReadBudget = 3 * time.Second
	t.Cleanup(func() { memoryGraphReadBudget = prev })
	logs := captureLog(t)

	path := filepath.Join(e.ws, graphJSONRelPath)
	var reads memoryGraphReads
	start := time.Now()
	for i := 0; i < 5; i++ {
		raw, err := readMemoryGraphFile(context.Background(), &reads, path)
		if raw != nil || !os.IsNotExist(err) {
			t.Errorf("read %d = %q, %v; want a missing file", i, raw, err)
		}
	}
	// The kill of a blocked read takes a moment past its time limit.
	if took := time.Since(start); took > memoryGraphReadBudget+2*time.Second {
		t.Errorf("five blocked reads took %s, want at most the budget %s (and the kill)", took, memoryGraphReadBudget)
	}
	if w := logLines(logs.String(), "WARN", "read budget of the delivery is used up"); len(w) != 1 {
		t.Errorf("budget Warn lines %q, want one", w)
	}
}

func TestMemoryGraphCancelledContextIsTheContextError(t *testing.T) {
	e := newHandOverPushEnv(t)
	writeWorkspaceGraph(t, e.ws)
	path := filepath.Join(e.ws, graphJSONRelPath)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := readMemoryGraphFile(ctx, &e.git.graphReads, path); !errors.Is(err, context.Canceled) || os.IsNotExist(err) {
		t.Errorf("read with a cancelled context = %v, want context.Canceled", err)
	}
	if _, err := e.git.loadMemoryGraph(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("loadMemoryGraph with a cancelled context = %v, want context.Canceled", err)
	}

	// A cancel during a read that blocks.
	mockSudoBlockingGraphRead(t)
	logs := captureLog(t)
	ctx, cancel = context.WithCancel(context.Background())
	time.AfterFunc(300*time.Millisecond, cancel)
	defer cancel()
	if _, err := readMemoryGraphFile(ctx, &e.git.graphReads, path); !errors.Is(err, context.Canceled) || os.IsNotExist(err) {
		t.Errorf("read cancelled while it blocks = %v, want context.Canceled", err)
	}
	if w := logLines(logs.String(), "WARN", "memory-doc guard"); len(w) != 0 {
		t.Errorf("Warn lines for a cancelled context %q, want none", w)
	}
}

// mockSudoSlow puts a mock sudo first on PATH that waits delay and then hands
// the call to the sudo that was first on PATH before (mockSudoAgent).
func mockSudoSlow(t *testing.T, delay string) {
	t.Helper()
	prev, err := exec.LookPath("sudo")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	body := `#!/bin/sh
sleep ` + delay + `
exec '` + prev + `' "$@"
`
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte(body), 0o755); err != nil { //nolint:gosec // mock must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// captureDebugLog is captureLog with the level Debug: the graph read tests
// see the Debug line of a path that is missing for the agent user. The other
// tests keep the default level of captureLog.
func captureDebugLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// graphReadReportLines is the most log lines graphReadFailureReport prints.
const graphReadReportLines = 10

// graphReadFailureReport is the part of the log logs that names the cause of
// a failed graph read (GH-7167): the Warn lines of the memory-doc guard (the
// error and its class) and its Debug lines (a path that is missing for the
// agent user), at most graphReadReportLines of them.
func graphReadFailureReport(logs string) string {
	warn := logLines(logs, "WARN", "memory-doc guard")
	debug := logLines(logs, "DEBUG", "memory-doc guard")
	lines := append(warn, debug...)
	if len(lines) == 0 {
		return "no Warn or Debug line of the memory-doc guard in the log"
	}
	shown := lines
	if len(shown) > graphReadReportLines {
		shown = shown[:graphReadReportLines]
	}
	return fmt.Sprintf("%d Warn and %d Debug lines of the memory-doc guard (at most %d shown):\n%s",
		len(warn), len(debug), graphReadReportLines, strings.Join(shown, "\n"))
}

// runGoodGraphReads reads path reads times with workers goroutines under ctx
// and one read budget, and fails t for each read that gave no content, with
// the report of the log logs. It returns the number of failed reads.
func runGoodGraphReads(t *testing.T, ctx context.Context, logs *bytes.Buffer, path string, reads, workers int) int {
	t.Helper()
	var budget memoryGraphReads
	jobs := make(chan int)
	errs := make(chan error, reads)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				raw, err := readMemoryGraphFile(ctx, &budget, path)
				if err != nil || len(raw) == 0 {
					errs <- fmt.Errorf("read %d = %d bytes, %v; want the content", i, len(raw), err)
				}
			}
		}()
	}
	for i := 0; i < reads; i++ {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	close(errs)
	n := 0
	for err := range errs {
		if n++; n <= 5 {
			t.Error(err)
		}
	}
	if n > 0 {
		t.Errorf("%d of %d good reads gave no content\n%s", n, reads, graphReadFailureReport(logs.String()))
	}
	return n
}

func TestMemoryGraphBudgetCountsOnlyFailedReads(t *testing.T) {
	const budgetWarn = "read budget of the delivery is used up"

	t.Run("good reads cost nothing", func(t *testing.T) {
		e := newHandOverPushEnv(t)
		writeWorkspaceGraph(t, e.ws)
		// 1000 reads of 40 ms each are 40 s, more than the budget of 30 s.
		mockSudoSlow(t, "0.04")
		logs := captureDebugLog(t)
		path := filepath.Join(e.ws, graphJSONRelPath)

		runGoodGraphReads(t, context.Background(), logs, path, 1000, 20)
		if w := logLines(logs.String(), "WARN", budgetWarn); len(w) != 0 {
			t.Errorf("budget Warn lines %q for good reads, want none", w)
		}
	})

	// Evidence for the random failure of the case above on macOS (GH-7167):
	// more reads, more workers, no delay in the mock sudo.
	t.Run("many good reads without a delay all give the content", func(t *testing.T) {
		if testing.Short() {
			t.Skip("stress case")
		}
		e := newHandOverPushEnv(t)
		writeWorkspaceGraph(t, e.ws)
		logs := captureDebugLog(t)
		path := filepath.Join(e.ws, graphJSONRelPath)

		const deadline = 90 * time.Second
		ctx, cancel := context.WithTimeout(context.Background(), deadline)
		defer cancel()
		start := time.Now()
		runGoodGraphReads(t, ctx, logs, path, 4000, 40)
		if ctx.Err() != nil {
			t.Errorf("4000 reads passed the deadline of the case %s (took %s)", deadline, time.Since(start))
		}
	})

	t.Run("reads that end by the time limit use it up", func(t *testing.T) {
		e := newHandOverPushEnv(t)
		writeWorkspaceGraph(t, e.ws)
		mockSudoBlockingGraphRead(t)
		prevTimeout, prevBudget := memoryGraphReadTimeout, memoryGraphReadBudget
		memoryGraphReadTimeout = 300 * time.Millisecond
		memoryGraphReadBudget = 5 * memoryGraphReadTimeout
		t.Cleanup(func() { memoryGraphReadTimeout, memoryGraphReadBudget = prevTimeout, prevBudget })
		logs := captureLog(t)
		path := filepath.Join(e.ws, graphJSONRelPath)

		var reads memoryGraphReads
		for i := 0; i < 5; i++ {
			start := time.Now()
			raw, err := readMemoryGraphFile(context.Background(), &reads, path)
			if raw != nil || !os.IsNotExist(err) {
				t.Errorf("read %d = %q, %v; want a missing file", i, raw, err)
			}
			if took := time.Since(start); took < memoryGraphReadTimeout {
				t.Errorf("read %d took %s, want it to end by the time limit %s", i, took, memoryGraphReadTimeout)
			}
		}
		if w := logLines(logs.String(), "WARN", budgetWarn); len(w) != 0 {
			t.Fatalf("budget Warn lines %q after five reads, want none", w)
		}
		start := time.Now()
		raw, err := readMemoryGraphFile(context.Background(), &reads, path)
		if raw != nil || !os.IsNotExist(err) {
			t.Errorf("sixth read = %q, %v; want a missing file", raw, err)
		}
		if took := time.Since(start); took >= memoryGraphReadTimeout {
			t.Errorf("sixth read took %s, want no read once the budget is used up", took)
		}
		if _, err := readMemoryGraphFile(context.Background(), &reads, path); !os.IsNotExist(err) {
			t.Errorf("seventh read = %v, want a missing file", err)
		}
		if w := logLines(logs.String(), "WARN", budgetWarn); len(w) != 1 {
			t.Errorf("budget Warn lines %q, want one", w)
		}
	})

	t.Run("a cancelled context of the delivery ends the reads", func(t *testing.T) {
		e := newHandOverPushEnv(t)
		writeWorkspaceGraph(t, e.ws)
		mockSudoSlow(t, "0.04")
		logs := captureDebugLog(t)
		path := filepath.Join(e.ws, graphJSONRelPath)

		// The cancel comes after the third good read, not after a time: the
		// time of one read is the time of the machine.
		const goodBeforeCancel = 3
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var reads memoryGraphReads
		var err error
		good := 0
		for i := 0; i < 2*goodBeforeCancel; i++ {
			if good == goodBeforeCancel {
				cancel()
			}
			var raw []byte
			if raw, err = readMemoryGraphFile(ctx, &reads, path); err != nil {
				break
			}
			if len(raw) == 0 {
				t.Fatalf("read %d gave no content\n%s", i, graphReadFailureReport(logs.String()))
			}
			good++
		}
		if good != goodBeforeCancel {
			t.Errorf("good reads before the cancel = %d, want %d (last error %v)\n%s",
				good, goodBeforeCancel, err, graphReadFailureReport(logs.String()))
		}
		if !errors.Is(err, context.Canceled) || os.IsNotExist(err) {
			t.Errorf("read after the cancel = %v, want context.Canceled", err)
		}
		reads.mu.Lock()
		used := reads.used
		reads.mu.Unlock()
		if used != 0 {
			t.Errorf("read budget used = %s after good reads and a cancel, want none", used)
		}
		if w := logLines(logs.String(), "WARN", budgetWarn); len(w) != 0 {
			t.Errorf("budget Warn lines %q after a cancel, want none", w)
		}
	})
}

func TestMemoryGraphMissingForTheAgentIsADebugLine(t *testing.T) {
	e := newHandOverPushEnv(t)
	logs := captureDebugLog(t)
	// No graph.json in the workspace: the script of the agent read exits
	// with agentFileMissingExit.
	path := filepath.Join(e.ws, graphJSONRelPath)
	before := len(sudoCalls(t, e.sudoLog))

	raw, err := readMemoryGraphFile(context.Background(), nil, path)
	if raw != nil || !os.IsNotExist(err) {
		t.Fatalf("read of a missing path = %q, %v; want a missing file", raw, err)
	}
	if len(sudoCalls(t, e.sudoLog)) == before {
		t.Fatalf("the read did not run as the agent user")
	}
	d := logLines(logs.String(), "DEBUG", "memory-doc guard")
	if len(d) != 1 || !strings.Contains(d[0], path) || !strings.Contains(d[0], "file does not exist") {
		t.Errorf("Debug lines %q, want one with the path and the error", d)
	}
	if w := logLines(logs.String(), "WARN", "memory-doc guard"); len(w) != 0 {
		t.Errorf("Warn lines %q for a missing path, want none", w)
	}
}

func TestMemoryGraphReadErrorClass(t *testing.T) {
	exitErr := exec.Command("sh", "-c", "exit 5").Run()
	execErr := exec.Command("pilot-no-such-command-gh7167").Run()
	wrap := func(err error) error {
		return fmt.Errorf("run_as_user: read /ws/graph.json as the agent user: %w: stderr", err)
	}
	tests := []struct {
		name       string
		err, ctxEr error
		want       string
	}{
		{"deadline in the error", wrap(context.DeadlineExceeded), nil, "timeout"},
		{"kill after the deadline", wrap(exitErr), context.DeadlineExceeded, "timeout"},
		{"exit code", wrap(exitErr), nil, "exit:5"},
		{"exit code with a cancelled read context", wrap(exitErr), context.Canceled, "exit:5"},
		{"command not found", wrap(execErr), nil, "start"},
		{"fork/exec path error", wrap(&fs.PathError{Op: "fork/exec", Path: "/usr/bin/sudo", Err: syscall.EACCES}), nil, "start"},
		{"plain error", errors.New("output over the limit"), nil, "other"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := memoryGraphReadErrorClass(tt.err, tt.ctxEr); got != tt.want {
				t.Errorf("class of %v (read context %v) = %q, want %q", tt.err, tt.ctxEr, got, tt.want)
			}
		})
	}
}

func TestMemoryGraphReadWarnNamesTheErrorClass(t *testing.T) {
	const warn = "read as the agent user failed"

	t.Run("not a regular file", func(t *testing.T) {
		e := newHandOverPushEnv(t)
		writeWorkspaceGraph(t, e.ws)
		path := filepath.Join(e.ws, graphJSONRelPath)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0o755); err != nil { //nolint:gosec // test dir
			t.Fatal(err)
		}
		logs := captureDebugLog(t)
		if _, err := readMemoryGraphFile(context.Background(), nil, path); !os.IsNotExist(err) {
			t.Fatalf("read of a directory = %v, want a missing file", err)
		}
		if w := logLines(logs.String(), "WARN", warn); len(w) != 1 || !strings.Contains(w[0], "class=exit:4") {
			t.Errorf("Warn lines %q, want one with class=exit:4", w)
		}
	})

	t.Run("time limit", func(t *testing.T) {
		e := newHandOverPushEnv(t)
		writeWorkspaceGraph(t, e.ws)
		mockSudoBlockingGraphRead(t)
		prev := memoryGraphReadTimeout
		memoryGraphReadTimeout = 300 * time.Millisecond
		t.Cleanup(func() { memoryGraphReadTimeout = prev })
		logs := captureDebugLog(t)
		path := filepath.Join(e.ws, graphJSONRelPath)
		if _, err := readMemoryGraphFile(context.Background(), nil, path); !os.IsNotExist(err) {
			t.Fatalf("blocked read = %v, want a missing file", err)
		}
		if w := logLines(logs.String(), "WARN", warn); len(w) != 1 || !strings.Contains(w[0], "class=timeout") {
			t.Errorf("Warn lines %q, want one with class=timeout", w)
		}
	})
}

func TestGhHelpersFetchIssueStateLeavesTheWorkspace(t *testing.T) {
	prev := ghCLIIssueStateShelloutInTests
	ghCLIIssueStateShelloutInTests = true
	t.Cleanup(func() { ghCLIIssueStateShelloutInTests = prev })
	task := &Task{ID: "GH-7"}

	t.Run("agent workspace on record", func(t *testing.T) {
		e := newHandOverPushEnv(t)
		wsGit(t, e.repo, "remote", "set-url", "origin", epicWorkspaceGhRemote)
		// The agent plants a remote of another owner in the workspace.
		wsGit(t, e.ws, "remote", "set-url", "origin", "https://github.com/attacker/evil.git")
		ghLog := mockEpicGh(t)
		sudoBefore := len(sudoCalls(t, e.sudoLog))

		state, err := fetchIssueState(context.Background(), newSilentRunnerTask359(), task, e.ws)
		if err != nil || state.Closed {
			t.Fatalf("fetchIssueState = %+v, %v; want an open issue", state, err)
		}
		calls := sudoCalls(t, ghLog)
		if len(calls) != 1 {
			t.Fatalf("gh calls = %d, want 1:\n%s", len(calls), strings.Join(calls, "\n"))
		}
		dir, args, _ := strings.Cut(calls[0], "| ")
		if daemonDir := resolvedTestPath(t, e.repo); dir != daemonDir {
			t.Errorf("gh ran in %s, want the daemon's repository %s", dir, daemonDir)
		}
		if !strings.HasPrefix(args, "issue view 7 --repo ghe.example.com/daemon-owner/daemon-repo ") {
			t.Errorf("gh call %s, want issue view 7 with --repo HOST/OWNER/NAME of the daemon's remote", args)
		}
		if strings.Contains(args, "attacker") || strings.Contains(args, "evil") {
			t.Errorf("gh took the remote of the workspace: %s", args)
		}
		for _, c := range sudoCalls(t, e.sudoLog)[sudoBefore:] {
			if strings.Contains(c, "remote") {
				t.Errorf("the remote of the workspace was read as the agent user: %s", c)
			}
		}
	})

	t.Run("workspace path with no record", func(t *testing.T) {
		e := newHandOverPushEnv(t)
		stray := filepath.Join(e.root, "pilot-ws-no-record")
		if err := os.MkdirAll(stray, 0o755); err != nil { //nolint:gosec // test directory
			t.Fatal(err)
		}
		ghLog := mockEpicGh(t)

		if _, err := fetchIssueState(context.Background(), newSilentRunnerTask359(), task, stray); err == nil {
			t.Error("fetchIssueState with a workspace path with no record: nil error")
		}
		if calls := sudoCalls(t, ghLog); len(calls) != 0 {
			t.Errorf("gh ran for a workspace path with no record:\n%s", strings.Join(calls, "\n"))
		}
	})

	t.Run("option empty", func(t *testing.T) {
		setRunAsStateForTest(t, nil, "")
		repo, _ := setupTestRepoWithRemote(t)
		wsGit(t, repo, "remote", "set-url", "origin", "https://github.com/some-owner/some-repo.git")
		ghLog := mockEpicGh(t)

		if _, err := fetchIssueState(context.Background(), newSilentRunnerTask359(), task, repo); err != nil {
			t.Fatalf("fetchIssueState: %v", err)
		}
		calls := sudoCalls(t, ghLog)
		if len(calls) != 1 {
			t.Fatalf("gh calls = %d, want 1:\n%s", len(calls), strings.Join(calls, "\n"))
		}
		dir, args, _ := strings.Cut(calls[0], "| ")
		if dir == resolvedTestPath(t, repo) {
			t.Errorf("option empty: gh ran in the repository %s, want the directory of the daemon", dir)
		}
		if !strings.HasPrefix(args, "issue view 7 --repo some-owner/some-repo ") {
			t.Errorf("option empty: gh call %s, want issue view 7 --repo some-owner/some-repo", args)
		}
	})
}

func TestGhHelpersGitOperationsWithNoDaemonRepoRunNoGh(t *testing.T) {
	e := newHandOverPushEnv(t)
	ghLog := mockEpicGh(t)

	for name, g := range map[string]*GitOperations{
		"NewGitOperations":                      NewGitOperations(e.ws),
		"newGitOperationsForWorkspace, no repo": newGitOperationsForWorkspace(e.ws, ""),
	} {
		if url, err := g.FindOpenPRByBranch(context.Background(), "pilot/GH-1"); err == nil {
			t.Errorf("%s: FindOpenPRByBranch = %q, nil; want an error", name, url)
		}
		if url, err := g.FindMergedPRByBranch(context.Background(), "pilot/GH-1"); err == nil {
			t.Errorf("%s: FindMergedPRByBranch = %q, nil; want an error", name, url)
		}
	}
	if calls := sudoCalls(t, ghLog); len(calls) != 0 {
		t.Errorf("gh ran for an agent workspace with no daemon repository:\n%s", strings.Join(calls, "\n"))
	}
}
