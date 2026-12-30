package executor

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qf-studio/pilot/internal/testutil"
)

// GH-7329: with SetDaemonCredentialsRequired on, the token of the installed
// provider is the only GitHub login of the daemon.

var errTestTokenFile = errors.New("test token file has expired")

// requireDaemonCredentials turns the switch on for the test, puts a login of
// the host into the environment that no command may use, and installs provider
// for git and gh.
func requireDaemonCredentials(t *testing.T, provider func(context.Context) (string, error)) {
	t.Helper()
	resetGitCredentialProvider(t)
	resetGhCredentialProvider(t)
	t.Setenv("GITHUB_TOKEN", "ambient-github-token")
	t.Setenv("GH_TOKEN", "ambient-gh-token")
	if provider != nil {
		SetGitCredentialProvider(provider)
		SetGhCredentialProvider(provider)
	}
	SetDaemonCredentialsRequired(true)
	t.Cleanup(func() { SetDaemonCredentialsRequired(false) })
}

func goodDaemonToken(context.Context) (string, error) { return testutil.FakeGitHubToken, nil }

// repoWithOrigin makes a repository whose origin is url, without a remote for
// an empty url.
func repoWithOrigin(t *testing.T, url string) string {
	t.Helper()
	dir := t.TempDir()
	wsGit(t, dir, "init", "-q")
	if url != "" {
		wsGit(t, dir, "remote", "add", "origin", url)
	}
	return dir
}

// daemonCredentialFailures are the providers that give no token, with the
// cause the error of the command must wrap.
var daemonCredentialFailures = []struct {
	name     string
	provider func(context.Context) (string, error)
	cause    error
}{
	{"the provider fails", func(context.Context) (string, error) { return "", errTestTokenFile }, errTestTokenFile},
	{"the token is empty", func(context.Context) (string, error) { return "", nil }, errEmptyDaemonToken},
	{"no provider", nil, errNoDaemonTokenProvider},
}

// wantCommandStopped runs cmd and fails when it starts or when its error does
// not name the credential of the daemon and wrap cause.
func wantCommandStopped(t *testing.T, cmd *exec.Cmd, cause error) {
	t.Helper()
	out, err := cmd.CombinedOutput()
	if cmd.Process != nil {
		t.Errorf("%v started, output %q", cmd.Args, out)
	}
	if !errors.Is(err, cause) || !strings.Contains(err.Error(), "GitHub credential of the daemon") {
		t.Errorf("error of %v = %v, want one that names the GitHub credential of the daemon and wraps %q", cmd.Args, err, cause)
	}
}

// mutation pin: return the command unchanged after a failed provider with the
// switch on -> this test fails
func TestDaemonCredentialsRequired_Git(t *testing.T) {
	ctx := context.Background()
	// The command contacts no remote, so a mutated rule makes no request.
	local := []string{"rev-parse", "--git-dir"}

	for _, tt := range daemonCredentialFailures {
		t.Run(tt.name, func(t *testing.T) {
			requireDaemonCredentials(t, tt.provider)
			for name, url := range map[string]string{
				"GitHub origin":             "https://github.com/acme/app.git",
				"GitHub Enterprise":         "https://github.example.com/acme/app.git",
				"no origin":                 "",
				"origin without a host":     "https:///acme/app.git",
				"origin of a remote helper": "ext::sh -c true",
			} {
				t.Run(name, func(t *testing.T) {
					wantCommandStopped(t, withGitCredentials(ctx, gitCommandIn(ctx, repoWithOrigin(t, url), local...)), tt.cause)
				})
			}
		})
	}

	t.Run("a GitHub origin gets the token", func(t *testing.T) {
		requireDaemonCredentials(t, goodDaemonToken)
		cmd := withGitCredentials(ctx, gitCommandIn(ctx, repoWithOrigin(t, "https://github.com/acme/app.git"), local...))
		if got := envValue(cmd.Env, "PILOT_GIT_TOKEN"); got != testutil.FakeGitHubToken {
			t.Errorf("PILOT_GIT_TOKEN = %q, want the token of the provider", got)
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("run: %v: %s", err, out)
		}
	})

	for _, provider := range []struct {
		name string
		fn   func(context.Context) (string, error)
	}{
		{"a good token", goodDaemonToken},
		{"a failed provider", daemonCredentialFailures[0].provider},
	} {
		for name, url := range map[string]string{
			"GitLab origin":              "https://gitlab.com/acme/app.git",
			"GitLab origin with a login": "https://oauth2:fake-gitlab-token@gitlab.example.com:8443/acme/app.git",
			"local path":                 "/srv/git/github/app.git",
			"relative path":              "../app.git",
			"file URL":                   "file:///srv/git/app.git",
			"SSH address of GitHub":      "git@github.com:acme/app.git",
			"SSH URL of GitHub":          "ssh://git@github.com/acme/app.git",
			"SSH address without a user": "github-alias:acme/app.git",
			"SSH address of GitLab":      "git@gitlab.com:acme/app.git",
			"SSH address of an IPv6":     "[::1]:acme/app.git",
		} {
			t.Run(name+" keeps its login with "+provider.name, func(t *testing.T) {
				requireDaemonCredentials(t, provider.fn)
				dir := repoWithOrigin(t, url)
				for form, cmd := range map[string]*exec.Cmd{
					"cmd.Dir": gitCommandIn(ctx, dir, local...),
					"-C":      gitCommand(ctx, dir, append([]string{"-c", "gc.auto=0", "-C", dir}, local...)...),
				} {
					before := strings.Join(cmd.Args, " ")
					withGitCredentials(ctx, cmd)
					if cmd.Err != nil || cmd.Env != nil || strings.Join(cmd.Args, " ") != before {
						t.Errorf("%s: Err = %v, Env set = %v, Args = %v; want the command unchanged", form, cmd.Err, cmd.Env != nil, cmd.Args)
					}
				}
			})
		}
	}

	t.Run("the origin after insteadOf decides", func(t *testing.T) {
		requireDaemonCredentials(t, daemonCredentialFailures[0].provider)
		dir := repoWithOrigin(t, "https://github.com/acme/app.git")
		wsGit(t, dir, "config", "url.git@github.com:.insteadOf", "https://github.com/")
		if cmd := withGitCredentials(ctx, gitCommandIn(ctx, dir, local...)); cmd.Err != nil {
			t.Errorf("Err = %v, want the command unchanged: git connects over SSH", cmd.Err)
		}
	})

	t.Run("a command of the agent user never gets the token", func(t *testing.T) {
		requireDaemonCredentials(t, goodDaemonToken)
		stubRunAsGOOS(t)
		mockSudo(t, 0)
		root := t.TempDir()
		setRunAsStateForTest(t, &runAsSettings{user: "pilot-agent", workspaceRoot: root}, "")
		cmd := withGitCredentials(ctx, gitCommandIn(ctx, root, local...))
		if !errors.Is(cmd.Err, errGitCredentialsAgentRoute) {
			t.Errorf("Err = %v, want %v", cmd.Err, errGitCredentialsAgentRoute)
		}
		if strings.Contains(strings.Join(cmd.Env, "\n"), testutil.FakeGitHubToken) {
			t.Error("the environment of the agent command holds the token")
		}
	})
}

func TestDaemonCredentialsRequired_Gh(t *testing.T) {
	ctx := context.Background()
	marker := filepath.Join(t.TempDir(), "started")
	ghDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(ghDir, "gh"), []byte("#!/bin/sh\n: > '"+marker+"'\n"), 0o755); err != nil { //nolint:gosec // mock must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", ghDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	for _, tt := range daemonCredentialFailures {
		t.Run(tt.name, func(t *testing.T) {
			requireDaemonCredentials(t, tt.provider)
			wantCommandStopped(t, withGhCredentials(ctx, exec.CommandContext(ctx, "gh", "issue", "view", "1")), tt.cause)
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Errorf("gh started (stat %v)", err)
			}
		})
	}

	// A search that never ran is no empty answer: the sub-issues would be made
	// a second time when the token file is good again.
	t.Run("the searches of sub-issues return the error", func(t *testing.T) {
		requireDaemonCredentials(t, daemonCredentialFailures[0].provider)
		if _, err := queryRecentSubIssues(ctx, "", "GH-1"); !errors.Is(err, errTestTokenFile) {
			t.Errorf("queryRecentSubIssues error = %v, want the cause", err)
		}
		if _, err := recoverExistingSubIssues(ctx, "", "GH-1"); !errors.Is(err, errTestTokenFile) {
			t.Errorf("recoverExistingSubIssues error = %v, want the cause", err)
		}
		if _, _, err := ghCLIViewState(ctx, "pr", "acme", "app", 1); !errors.Is(err, errTestTokenFile) {
			t.Errorf("ghCLIViewState error = %v, want the cause", err)
		}
		plan := &EpicPlan{
			ParentTask: &Task{ID: "GH-1", Title: "feat(scope): some epic", State: "open"},
			Subtasks:   []PlannedSubtask{{Order: 1, Title: "feat(scope): sub-task one", Description: "one"}},
		}
		if _, err := newSilentRunnerTask359().CreateSubIssues(ctx, plan, ""); !errors.Is(err, errTestTokenFile) {
			t.Errorf("CreateSubIssues error = %v, want the cause", err)
		}
	})

	t.Run("a good token", func(t *testing.T) {
		requireDaemonCredentials(t, goodDaemonToken)
		cmd := withGhCredentials(ctx, exec.CommandContext(ctx, "gh", "issue", "view", "1"))
		for _, name := range []string{"GITHUB_TOKEN", "GH_TOKEN"} {
			if got := envValue(cmd.Env, name); got != testutil.FakeGitHubToken {
				t.Errorf("%s = %q, want the token of the provider", name, got)
			}
		}
	})
}

func TestDaemonCredentialsRequired_Askpass(t *testing.T) {
	ctx := context.Background()
	requireDaemonCredentials(t, goodDaemonToken)
	resetGitAskpassHelper(t)
	repo := repoWithOrigin(t, "https://github.com/acme/app.git")

	tmp := filepath.Join(t.TempDir(), "missing")
	t.Setenv("TMPDIR", tmp)
	wantCommandStopped(t, withGitCredentials(ctx, gitCommandIn(ctx, repo, "rev-parse", "--git-dir")), os.ErrNotExist)

	if err := os.Mkdir(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := withGitCredentials(ctx, gitCommandIn(ctx, repo, "rev-parse", "--git-dir"))
	if cmd.Err != nil {
		t.Fatalf("Err of the second command = %v, want none: the helper can be made now", cmd.Err)
	}
	if got := envValue(cmd.Env, "PILOT_GIT_TOKEN"); got != testutil.FakeGitHubToken {
		t.Errorf("PILOT_GIT_TOKEN of the second command = %q, want the token", got)
	}
	if _, err := os.Stat(envValue(cmd.Env, "GIT_ASKPASS")); err != nil {
		t.Errorf("askpass helper of the second command: %v", err)
	}
}

// The two callers that ask the remote never take a stopped command as an
// answer.
func TestDaemonCredentialsRequired_RemoteAnswers(t *testing.T) {
	ctx := context.Background()
	requireDaemonCredentials(t, daemonCredentialFailures[0].provider)
	repo := repoWithOrigin(t, "https://github.com/acme/app.git")
	if err := gitTestCommitIn(repo, "--allow-empty", "-q", "-m", "one"); err != nil {
		t.Fatal(err)
	}

	if missing, err := PathsMissingOnDefaultBranch(ctx, repo, []string{"a.go"}); !errors.Is(err, errTestTokenFile) || missing != nil {
		t.Errorf("PathsMissingOnDefaultBranch = %v, %v; want no path and the cause", missing, err)
	}
	if NewGitOperations(repo).headOnRemote(ctx, "pilot/GH-1") {
		t.Error("headOnRemote = true without an answer of the remote")
	}
}

func TestWithDaemonGitCredentials(t *testing.T) {
	ctx := context.Background()
	repo := repoWithOrigin(t, "https://github.com/acme/app.git")

	t.Run("the switch is off: unchanged, also with a provider", func(t *testing.T) {
		requireDaemonCredentials(t, goodDaemonToken)
		SetDaemonCredentialsRequired(false)
		cmd := gitCommandIn(ctx, repo, "rev-parse", "--git-dir")
		before := strings.Join(cmd.Args, " ")
		if got := WithDaemonGitCredentials(ctx, cmd); got != cmd || cmd.Err != nil || cmd.Env != nil || strings.Join(cmd.Args, " ") != before {
			t.Errorf("Err = %v, Env set = %v, Args = %v; want the command unchanged", cmd.Err, cmd.Env != nil, cmd.Args)
		}
	})
	t.Run("the switch is on: the token", func(t *testing.T) {
		requireDaemonCredentials(t, goodDaemonToken)
		cmd := WithDaemonGitCredentials(ctx, gitCommandIn(ctx, repo, "rev-parse", "--git-dir"))
		if got := envValue(cmd.Env, "PILOT_GIT_TOKEN"); got != testutil.FakeGitHubToken {
			t.Errorf("PILOT_GIT_TOKEN = %q, want the token", got)
		}
	})
	t.Run("the switch is on and the provider fails: no start", func(t *testing.T) {
		requireDaemonCredentials(t, daemonCredentialFailures[0].provider)
		wantCommandStopped(t, WithDaemonGitCredentials(ctx, gitCommandIn(ctx, repo, "rev-parse", "--git-dir")), errTestTokenFile)
	})
}

func TestGitCommandDir(t *testing.T) {
	tests := []struct {
		name, dir string
		args      []string
		want      string
	}{
		{"cmd.Dir", "/a", []string{"fetch", "origin"}, "/a"},
		{"-C absolute", "/a", []string{"-C", "/b", "fetch"}, "/b"},
		{"-C adds up", "/a", []string{"-C", "b", "-C", "c", "fetch"}, "/a/b/c"},
		{"-C after -c", "", []string{"-c", "x=y", "--no-pager", "-C", "/b", "fetch"}, "/b"},
		{"an option of the subcommand", "/a", []string{"commit", "-C", "HEAD"}, "/a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := gitCommandDir(&exec.Cmd{Dir: tt.dir, Args: append([]string{"git"}, tt.args...)}); got != tt.want {
				t.Errorf("gitCommandDir = %q, want %q", got, tt.want)
			}
		})
	}
}
