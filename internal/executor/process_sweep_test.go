//go:build unix

package executor

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TASK-656: the sweep of the processes of a run as the agent user.

// sweepChild is a `sleep 300` in a session of its own (it is not in the group
// of its starter, as a setsid shell of the agent is not); done is closed when
// it has exited.
type sweepChild struct {
	cmd  *exec.Cmd
	done chan struct{}
}

func startSweepChild(t *testing.T, dir string) *sweepChild {
	t.Helper()
	cmd := exec.Command("sleep", "300")
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	c := &sweepChild{cmd: cmd, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(c.done)
	}()
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		<-c.done
	})
	return c
}

func (c *sweepChild) gone(wait time.Duration) bool {
	select {
	case <-c.done:
		return true
	case <-time.After(wait):
		return false
	}
}

// TestSweepAgentRunProcessesScript runs the script as the current user, with
// no sudo, against a temporary tree: a child in the workspace and one below it
// stop; one in a sibling whose name has the workspace name as a prefix (ws-1,
// ws-10) and one in another workspace live. With the workspace removed before
// the sweep the cwd link ends in " (deleted)" and the match still holds.
// Mutation pin: match by "$ws"* (no "/") and the ws-10 child is stopped.
func TestSweepAgentRunProcessesScript(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the sweep reads /proc: Linux only")
	}
	tests := []struct {
		name     string
		removeWS bool
	}{
		{"workspace present", false},
		{"workspace removed before the sweep", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			ws := filepath.Join(base, "ws-1")
			children := []struct {
				name     string
				dir      string
				wantStop bool
			}{
				{"in the workspace", ws, true},
				{"below the workspace", filepath.Join(ws, "sub", "deep"), true},
				{"sibling ws-10", filepath.Join(base, "ws-10"), false},
				{"another workspace", filepath.Join(base, "ws-2"), false},
			}
			started := make([]*sweepChild, len(children))
			for i, ch := range children {
				if err := os.MkdirAll(ch.dir, 0o755); err != nil {
					t.Fatal(err)
				}
				started[i] = startSweepChild(t, ch.dir)
			}
			if tc.removeWS {
				if err := os.RemoveAll(ws); err != nil {
					t.Fatal(err)
				}
			}

			out, err := exec.Command("sh", "-c", agentRunSweepScript, "sh", ws).CombinedOutput()
			if err != nil {
				t.Fatalf("sweep script: %v\n%s", err, out)
			}
			if got := strings.TrimSpace(string(out)); got != "2" {
				t.Errorf("sweep printed %q, want 2", got)
			}
			for i, ch := range children {
				wait := 100 * time.Millisecond
				if ch.wantStop {
					wait = 5 * time.Second
				}
				if gone := started[i].gone(wait); gone != ch.wantStop {
					t.Errorf("child %s (%s): gone=%v, want %v", ch.name, ch.dir, gone, ch.wantStop)
				}
			}
		})
	}
}

// TestSweepAgentRunProcessesCommand pins the command: sudo as the agent user,
// sh -c, the script, and the workspace path as its own argument (never in the
// script text). With no settings, a path that is empty or not absolute, or off
// Linux no command is built.
func TestSweepAgentRunProcessesCommand(t *testing.T) {
	type call struct {
		name string
		args []string
	}
	tests := []struct {
		name    string
		noS     bool
		ws      string
		goos    string
		wantCmd bool
	}{
		{"linux, absolute path", false, "/srv/pilot-ws/pilot-ws-abc-GH-1-1", "linux", true},
		{"no settings", true, "/srv/pilot-ws/pilot-ws-abc-GH-1-1", "linux", false},
		{"empty path", false, "", "linux", false},
		{"relative path", false, "pilot-ws-abc-GH-1-1", "linux", false},
		{"not linux", false, "/srv/pilot-ws/pilot-ws-abc-GH-1-1", "darwin", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			prevGOOS := runAsGOOS
			runAsGOOS = tc.goos
			t.Cleanup(func() { runAsGOOS = prevGOOS })
			var mu sync.Mutex
			var calls []call
			prev := execCommandContext
			execCommandContext = func(ctx context.Context, name string, args ...string) *exec.Cmd {
				mu.Lock()
				calls = append(calls, call{name, append([]string(nil), args...)})
				mu.Unlock()
				return prev(ctx, "sh", "-c", "echo 3")
			}
			t.Cleanup(func() { execCommandContext = prev })

			var s *runAsSettings
			if !tc.noS {
				s = testRunAsSettings(t)
			}
			n, err := sweepAgentRunProcesses(s, tc.ws)
			if err != nil {
				t.Fatalf("err = %v", err)
			}
			if !tc.wantCmd {
				if len(calls) != 0 || n != 0 {
					t.Fatalf("n=%d calls=%q, want 0 and no command", n, calls)
				}
				return
			}
			if n != 3 {
				t.Errorf("stopped = %d, want 3 (the printed count)", n)
			}
			if len(calls) != 1 {
				t.Fatalf("calls = %q, want one", calls)
			}
			c := calls[0]
			if c.name != "sudo" || len(c.args) < 3 || c.args[0] != "-n" || c.args[1] != "-u" || c.args[2] != s.user {
				t.Fatalf("command %s %q, want sudo -n -u %s ...", c.name, c.args, s.user)
			}
			dd := slices.Index(c.args, "--")
			if dd < 0 {
				t.Fatalf("no -- in %q", c.args)
			}
			want := []string{"sh", "-c", agentRunSweepScript, "sh", tc.ws}
			if got := c.args[dd+1:]; !slices.Equal(got, want) {
				t.Errorf("command after -- = %q, want %q", got, want)
			}
			if strings.Contains(agentRunSweepScript, tc.ws) {
				t.Error("the workspace path is in the script text")
			}
		})
	}
}

// TestSweepAgentRunProcessesCalledByRun: a run with run_as_user calls the
// sweep once, with the workspace the backend ran in; a run with no
// run_as_user makes no call. Mutation pin: remove the call in
// finishAgentWorkspace and the first case fails.
func TestSweepAgentRunProcessesCalledByRun(t *testing.T) {
	for _, runAs := range []bool{true, false} {
		name := "run_as_user set"
		if !runAs {
			name = "no run_as_user"
		}
		t.Run(name, func(t *testing.T) {
			var repo string
			if runAs {
				repo = newAgentWorkspaceEnv(t).repo
			} else {
				var remote string
				repo, remote = setupTestRepoWithRemote(t)
				t.Cleanup(func() { _ = os.RemoveAll(repo); _ = os.RemoveAll(remote) })
				setRunAsStateForTest(t, nil, "")
			}
			var mu sync.Mutex
			var sweeps []string
			prev := sweepAgentRunProcessesFunc
			sweepAgentRunProcessesFunc = func(s *runAsSettings, wsPath string) (int, error) {
				mu.Lock()
				sweeps = append(sweeps, wsPath)
				mu.Unlock()
				if s == nil {
					t.Error("the sweep got no settings")
				}
				return 0, nil
			}
			t.Cleanup(func() { sweepAgentRunProcessesFunc = prev })

			backend := &retryPathRecordingBackend{}
			runner := NewRunnerWithBackend(backend)
			runner.config = &BackendConfig{UseWorktree: boolPtr(true)}
			runner.SetSkipPreflightChecks(true)
			runner.SetRecordingEnabled(false)
			task := &Task{ID: "GH-6943", Title: "t", Description: "d", ProjectPath: repo, Branch: "pilot/GH-6943", CreatePR: true, BaseBranch: "main"}
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			_, _ = runner.Execute(ctx, task)

			paths := backend.paths()
			if len(paths) == 0 {
				t.Fatal("the backend never ran")
			}
			mu.Lock()
			got := append([]string(nil), sweeps...)
			mu.Unlock()
			if !runAs {
				if len(got) != 0 {
					t.Errorf("sweep calls %q with no run_as_user, want none", got)
				}
				return
			}
			if len(got) != 1 || got[0] != paths[0] {
				t.Errorf("sweep calls %q, want one with the workspace of the run %q", got, paths[0])
			}
			if !strings.HasPrefix(filepath.Base(paths[0]), agentWorkspacePrefix) {
				t.Errorf("the backend ran in %q, want an agent workspace", paths[0])
			}
		})
	}
}
