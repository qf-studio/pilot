package main

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/adapters/github"
	"github.com/qf-studio/pilot/internal/config"
	"github.com/qf-studio/pilot/internal/executor"
)

// daemonGitToken is the token a git command of the daemon in dir gets, and the
// error of the credential.
func daemonGitToken(dir string) (string, error) {
	cmd := exec.Command("git", "remote", "get-url", "origin")
	cmd.Dir = dir
	executor.WithDaemonGitCredentials(context.Background(), cmd)
	for _, kv := range cmd.Env {
		if tok, ok := strings.CutPrefix(kv, "PILOT_GIT_TOKEN="); ok {
			return tok, cmd.Err
		}
	}
	return "", cmd.Err
}

// daemonGhToken is the token a gh command of the daemon gets, "" for a command
// that did not start, and the error of the command.
func daemonGhToken(t *testing.T) (string, error) {
	t.Helper()
	dir := t.TempDir()
	seen := filepath.Join(dir, "seen")
	body := "#!/bin/sh\nprintf '%s' \"$GH_TOKEN\" > '" + seen + "'\necho '[]'\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(body), 0o755); err != nil { //nolint:gosec // mock must be executable
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	_, err := executor.NewGithubSideEffectSearcher().SearchClosedOrReopenedSince(context.Background(), "o", "r", time.Now())
	tok, readErr := os.ReadFile(seen)
	if readErr != nil && !os.IsNotExist(readErr) {
		t.Fatal(readErr)
	}
	return string(tok), err
}

// GH-7329: with a token file the git and gh commands of the daemon read the
// file for each command and stop without it.
func TestInstallDaemonGitHubCredentials(t *testing.T) {
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "https://github.com/o/r.git"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}

	t.Run("token file", func(t *testing.T) {
		path := resetGitHubTokenFileTest(t)
		installDaemonGitHubCredentials(githubFileConfig(path))

		if tok, err := daemonGitToken(repo); tok != "" || err == nil || !strings.Contains(err.Error(), "GitHub credential of the daemon") {
			t.Errorf("without the file: token %q, error %v; want no token and an error that names the credential", tok, err)
		}
		if tok, err := daemonGhToken(t); tok != "" || err == nil || !strings.Contains(err.Error(), "GitHub credential of the daemon") {
			t.Errorf("gh without the file: token %q, error %v; want no start and an error that names the credential", tok, err)
		}
		for _, want := range []string{fileTokenOne, fileTokenTwo} {
			replaceTokenFile(t, path, want, time.Now().Add(time.Hour))
			if tok, err := daemonGitToken(repo); err != nil || tok != want {
				t.Errorf("token of the next command = %q, %v; want %q", tok, err, want)
			}
			if tok, err := daemonGhToken(t); err != nil || tok != want {
				t.Errorf("token of the next gh command = %q, %v; want %q", tok, err, want)
			}
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if tok, err := daemonGitToken(repo); tok != "" || err == nil {
			t.Errorf("after the file is gone: token %q, error %v; want an error and no older token", tok, err)
		}
	})

	for name, cfg := range map[string]*config.Config{
		"GitHub App": {Adapters: &config.AdaptersConfig{GitHub: &github.Config{Enabled: true, App: &github.AppConfig{}}}},
		"neither":    {Adapters: &config.AdaptersConfig{GitHub: &github.Config{Enabled: true, Token: "test-config-token"}}},
		"no GitHub":  {Adapters: &config.AdaptersConfig{}},
	} {
		t.Run(name, func(t *testing.T) {
			resetGitHubTokenFileTest(t)
			// The rule of an earlier config goes off, and the providers that
			// runPollingMode installed for the App stay.
			executor.SetDaemonCredentialsRequired(true)
			calls := 0
			executor.SetGitCredentialProvider(func(context.Context) (string, error) { calls++; return fileTokenOne, nil })
			installDaemonGitHubCredentials(cfg)
			if tok, err := daemonGitToken(repo); tok != "" || err != nil || calls != 0 {
				t.Errorf("token %q, error %v, %d provider calls; want the switch off", tok, err, calls)
			}
			executor.SetDaemonCredentialsRequired(true)
			if tok, err := daemonGitToken(repo); tok != fileTokenOne || err != nil {
				t.Errorf("token %q, error %v; want the provider installed before the call", tok, err)
			}
		})
	}
}

// Each start path that installs the read token of the agent installs the
// credential of the daemon with it, and only runPollingMode installs the one
// of the GitHub App: elsewhere a GitLab project of such a host loses its login.
func TestInstallDaemonGitHubCredentialsOnEachStartPath(t *testing.T) {
	const (
		agent  = "installAgentReadTokenProvider(cfg)"
		daemon = "installDaemonGitHubCredentials(cfg)"
		app    = "installGitHubAppCredentials(cfg)"
	)
	paths, appCalls := 0, 0
	for _, file := range cmdPilotSourceFiles(t) {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(string(raw), "\n")
		for i, line := range lines {
			switch strings.TrimSpace(line) {
			case agent:
				paths++
				if i+1 >= len(lines) || strings.TrimSpace(lines[i+1]) != daemon {
					t.Errorf("%s:%d: %s is not followed by %s", file, i+1, agent, daemon)
				}
			case app:
				appCalls++
			}
		}
	}
	if paths == 0 {
		t.Errorf("no call of %s found", agent)
	}
	if appCalls != 1 || !strings.Contains(githubFuncBody(t, "main.go", "func runPollingMode("), "\t"+app+"\n") {
		t.Errorf("%s is called %d times, want one call, in runPollingMode", app, appCalls)
	}
	body := githubFuncBody(t, "review_merge.go", "func newReviewMergeEnv(")
	call, reviewer := strings.Index(body, daemon), strings.Index(body, "newPostMergeReviewer(")
	if call < 0 || call > reviewer {
		t.Errorf("newReviewMergeEnv does not call %s before it builds the reviewer", daemon)
	}
}
