package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/adapters/github"
	"github.com/qf-studio/pilot/internal/config"
	"github.com/qf-studio/pilot/internal/executor/secretpatterns"
)

// TestAgentReadTokenFileName: the name is in lower case, and a part that could
// leave the directory is refused.
func TestAgentReadTokenFileName(t *testing.T) {
	for _, tc := range []struct{ owner, name, want string }{
		{"qf-studio", "pilot", "qf-studio__pilot.json"},
		{"QF-Studio", "Pilot.Docs", "qf-studio__pilot.docs.json"},
		{"acme", ".github", "acme__.github.json"},
	} {
		got, err := agentReadTokenFileName(tc.owner, tc.name)
		if err != nil || got != tc.want {
			t.Errorf("agentReadTokenFileName(%q, %q) = (%q, %v), want %q", tc.owner, tc.name, got, err, tc.want)
		}
	}
	for _, part := range []string{"", ".", "..", "a/b", "../a", `a\b`, "a\x00b", "a\nb", "a\x7fb"} {
		if got, err := agentReadTokenFileName(part, "pilot"); err == nil || got != "" {
			t.Errorf("agentReadTokenFileName(%q, pilot) = (%q, %v), want an error", part, got, err)
		}
		if got, err := agentReadTokenFileName("acme", part); err == nil || got != "" {
			t.Errorf("agentReadTokenFileName(acme, %q) = (%q, %v), want an error", part, got, err)
		}
	}
}

// TestAgentReadTokenProvider_File: with read_token_dir set the provider reads
// the file of the config entry that matched, and no other credential takes the
// place of a file that cannot be used.
func TestAgentReadTokenProvider_File(t *testing.T) {
	const readToken = "test-agent-read-token-0001"
	ctx := context.Background()
	hour := func() time.Time { return time.Now().Add(time.Hour) }

	// setup returns a config with two repositories and its read token
	// directory. The App block beside the files must never be used.
	setup := func(t *testing.T) (*config.Config, string) {
		t.Helper()
		cfg := githubFileConfig(resetGitHubTokenFileTest(t))
		dir := t.TempDir()
		cfg.Adapters.GitHub.Repo = "QF-Studio/Pilot"
		cfg.Adapters.GitHub.ReadTokenDir = dir
		cfg.Adapters.GitHub.App = &github.AppConfig{AppID: 1, InstallationID: 2, PrivateKeyPath: "/nonexistent/github-app.pem"}
		cfg.Projects = []*config.ProjectConfig{
			{Name: "service", GitHub: &config.ProjectGitHubConfig{Owner: "acme", Repo: "service"}},
		}
		return cfg, dir
	}
	provide := func(t *testing.T, cfg *config.Config, repo string) (string, time.Time, error) {
		t.Helper()
		provider := agentReadTokenProvider(cfg)
		if provider == nil {
			t.Fatal("agentReadTokenProvider() = nil, want a provider with read_token_dir set")
		}
		return provider(ctx, repo)
	}

	t.Run("good file", func(t *testing.T) {
		cfg, dir := setup(t)
		replaceTokenFile(t, filepath.Join(dir, "qf-studio__pilot.json"), readToken, hour())
		replaceTokenFile(t, filepath.Join(dir, "acme__service.json"), "test-agent-read-token-0002", hour())
		for repo, want := range map[string]string{
			"QF-Studio/Pilot": readToken,
			"qf-studio/pilot": readToken,
			"acme/service":    "test-agent-read-token-0002",
		} {
			before := time.Now()
			got, expires, err := provide(t, cfg, repo)
			if err != nil || got != want {
				t.Fatalf("provider(%q) = (%q, %v), want %q", repo, got, err, want)
			}
			if expires.Before(before.Add(15*time.Minute)) || expires.After(time.Now().Add(16*time.Minute)) {
				t.Errorf("provider(%q) expires in %v, want 16m", repo, time.Until(expires))
			}
			if secretpatterns.Redact("x "+want) == "x "+want {
				t.Errorf("the token of %q is not masked", repo)
			}
		}
	})

	// The long s (U+017F) equals "s" with the letter case ignored and stays as
	// it is in lower case, so only the name of the config entry finds the file.
	t.Run("name of the config entry", func(t *testing.T) {
		cfg, dir := setup(t)
		replaceTokenFile(t, filepath.Join(dir, "acme__service.json"), readToken, hour())
		if got, _, err := provide(t, cfg, "acme/ſervice"); err != nil || got != readToken {
			t.Errorf("provider() = (%q, %v), want the token of the file of the config entry", got, err)
		}
	})

	t.Run("earlier expiry of the file", func(t *testing.T) {
		cfg, dir := setup(t)
		want := time.Now().Add(5 * time.Minute).Truncate(time.Second)
		replaceTokenFile(t, filepath.Join(dir, "acme__service.json"), readToken, want)
		if _, expires, err := provide(t, cfg, "acme/service"); err != nil || !expires.Equal(want) {
			t.Errorf("provider() expires = (%v, %v), want %v", expires, err, want)
		}
	})

	t.Run("new file", func(t *testing.T) {
		cfg, dir := setup(t)
		path := filepath.Join(dir, "acme__service.json")
		provider := agentReadTokenProvider(cfg)
		for _, want := range []string{fileTokenOne, fileTokenTwo} {
			replaceTokenFile(t, path, want, hour())
			if got, _, err := provider(ctx, "acme/service"); err != nil || got != want {
				t.Errorf("provider() = (%q, %v), want %q", got, err, want)
			}
		}
	})

	t.Run("missing or expired file", func(t *testing.T) {
		cfg, dir := setup(t)
		replaceTokenFile(t, filepath.Join(dir, "acme__service.json"), readToken, time.Now().Add(-time.Minute))
		for repo, cause := range map[string]error{"QF-Studio/Pilot": os.ErrNotExist, "acme/service": github.ErrTokenFile} {
			got, expires, err := provide(t, cfg, repo)
			if !errors.Is(err, github.ErrTokenFile) || !errors.Is(err, cause) {
				t.Errorf("provider(%q) error = %v, want the error of the file", repo, err)
			}
			if got != "" || !expires.IsZero() {
				t.Errorf("provider(%q) = (%q, %v), want no token", repo, got, expires)
			}
		}
	})

	// A read registers the token for masking, so a token that is not masked was
	// not read.
	t.Run("repository not in the config", func(t *testing.T) {
		cfg, dir := setup(t)
		replaceTokenFile(t, filepath.Join(dir, "evil__service.json"), readToken, hour())
		got, _, err := provide(t, cfg, "evil/service")
		if err == nil || got != "" {
			t.Errorf("provider() = (%q, %v), want a refusal", got, err)
		}
		if secretpatterns.Redact(readToken) != readToken {
			t.Error("the file of a repository that is not in the config was read")
		}
	})

	t.Run("token file with no read token directory", func(t *testing.T) {
		cfg, _ := setup(t)
		cfg.Adapters.GitHub.ReadTokenDir = ""
		if agentReadTokenProvider(cfg) != nil {
			t.Error("agentReadTokenProvider() != nil, want nil: the App never takes the place of the files")
		}
	})
}
