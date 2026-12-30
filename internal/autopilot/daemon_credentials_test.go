package autopilot

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"testing"

	"github.com/qf-studio/pilot/internal/executor"
)

// GH-7329: with a required credential of the daemon, the git commands of the
// conflict steps and of the post-merge review that contact the remote stop
// when no token exists; the local ones still run.
func TestGitCommandsUseTheDaemonCredential(t *testing.T) {
	cause := errors.New("test token file has expired")
	executor.SetGitCredentialProvider(func(context.Context) (string, error) { return "", cause })
	executor.SetDaemonCredentialsRequired(true)
	t.Cleanup(func() {
		executor.SetDaemonCredentialsRequired(false)
		executor.SetGitCredentialProvider(nil)
	})
	ctx := context.Background()
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://github.com/acme/app.git"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}

	for _, args := range [][]string{
		{"fetch", "origin", "main"},
		{"pull", "origin", "main"},
		{"ls-remote", "origin"},
		executor.PushArgs("origin", "HEAD:refs/heads/pilot/GH-1"),
	} {
		if err := runGitCmd(ctx, dir, args...); !errors.Is(err, cause) {
			t.Errorf("git %s: error = %v, want the cause of the missing token", strings.Join(args, " "), err)
		}
	}
	if _, err := gitOutput(ctx, dir, "rev-parse", "--git-dir"); err != nil {
		t.Errorf("a local command failed: %v", err)
	}
	if _, err := localMergedDiff(ctx, dir, strings.Repeat("a", 40)); !errors.Is(err, cause) {
		t.Errorf("localMergedDiff error = %v, want the cause of the missing token", err)
	}
}

func TestGitContactsRemote(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want bool
	}{
		{"fetch", []string{"fetch", "origin"}, true},
		{"pull", []string{"pull"}, true},
		{"ls-remote", []string{"ls-remote", "origin"}, true},
		{"push after -c options", executor.PushArgs("origin", "HEAD:refs/heads/b"), true},
		{"-C", []string{"-C", "fetch", "status"}, false},
		{"a value named push", []string{"-c", "push", "log"}, false},
		{"commit with the message fetch", []string{"commit", "-m", "fetch"}, false},
		{"worktree add", []string{"worktree", "add", "x"}, false},
		{"no arguments", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := gitContactsRemote(tt.args); got != tt.want {
				t.Errorf("gitContactsRemote(%q) = %v, want %v", tt.args, got, tt.want)
			}
		})
	}
}
