package main

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/adapters/github"
	"github.com/qf-studio/pilot/internal/alerts"
	"github.com/qf-studio/pilot/internal/config"
	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/executor/secretpatterns"
	"github.com/qf-studio/pilot/internal/health/verify"
	githubSDK "github.com/qf-studio/studio-sdk/sdk/integrations/github"
)

const (
	fileTokenOne = "test-file-token-0001"
	fileTokenTwo = "test-file-token-0002"
)

// githubFileConfig returns a config whose token file is path, with a config
// token beside it that must never be used.
func githubFileConfig(path string) *config.Config {
	return &config.Config{Adapters: &config.AdaptersConfig{GitHub: &github.Config{
		Enabled: true, Repo: "o/r", Token: "test-config-token", TokenFile: path,
	}}}
}

// resetGitHubTokenFileTest gives a clean token chain in which each fallback
// has a token, and returns a path that does not exist yet.
func resetGitHubTokenFileTest(t *testing.T) string {
	t.Helper()
	resetGitHubTokenTestState(t)
	_ = os.Setenv("GITHUB_TOKEN", "test-env-token") // restored by the reset above
	ghRunner = fakeGhRunner(t, true, "alice", "test-gh-cli-token", nil)
	origLog := ghTokenFileLog
	ghTokenFileLog = &githubTokenFileLog{cause: map[string]string{}}
	secretpatterns.ResetSecretValuesForTest()
	t.Cleanup(func() {
		ghTokenFileLog = origLog
		secretpatterns.ResetSecretValuesForTest()
		// installDaemonGitHubCredentials sets these for the process.
		executor.SetDaemonCredentialsRequired(false)
		executor.SetGitCredentialProvider(nil)
		executor.SetGhCredentialProvider(nil)
	})
	return filepath.Join(t.TempDir(), "github-token.json")
}

// replaceTokenFile renames a new file over path, as the external writer does.
func replaceTokenFile(t *testing.T, path, tok string, expiresAt time.Time) {
	t.Helper()
	next := path + ".next"
	content := fmt.Sprintf(`{"token":%q,"expires_at":%q}`, tok, expiresAt.Format(time.RFC3339))
	if err := os.WriteFile(next, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatal(err)
	}
}

// tokenServer is a GitHub API that accepts the tokens reject does not refuse
// and records the token of each request.
type tokenServer struct {
	*httptest.Server
	mu   sync.Mutex
	seen []string
}

func newTokenServer(t *testing.T, reject func(tok string) bool) *tokenServer {
	t.Helper()
	s := &tokenServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), "token ")
		s.mu.Lock()
		s.seen = append(s.seen, tok)
		s.mu.Unlock()
		if reject != nil && reject(tok) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"Bad credentials"}`))
			return
		}
		_, _ = w.Write([]byte(`{"login":"pilot-test"}`))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *tokenServer) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := s.seen
	s.seen = nil
	return seen
}

// roundTripFunc sends requests of the default transport to a test server.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// routeGitHubAPITo sends api.github.com to srv: newGitHubClient has no option
// for the base URL.
func routeGitHubAPITo(t *testing.T, srv *tokenServer) {
	t.Helper()
	target, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	orig := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.github.com" {
			r = r.Clone(r.Context())
			r.URL.Scheme, r.URL.Host, r.Host = target.Scheme, target.Host, target.Host
		}
		return orig.RoundTrip(r)
	})
	t.Cleanup(func() { http.DefaultTransport = orig })
}

// githubFileClients returns one authenticated call for each GitHub client.
func githubFileClients(cfg *config.Config, srv *tokenServer) map[string]func() error {
	inTree := newGitHubClient(cfg)
	sdk := newGitHubSDKClient(cfg, githubSDK.WithClientBaseURL(srv.URL))
	return map[string]func() error{
		"in-tree client": func() error { _, err := inTree.GetAuthenticatedUser(context.Background()); return err },
		"sdk client":     func() error { _, err := sdk.GetAuthenticatedUser(context.Background()); return err },
	}
}

func TestGitHubTokenFile(t *testing.T) {
	hour := func() time.Time { return time.Now().Add(time.Hour) }

	// mutation pin: resolveGitHubToken goes on to GITHUB_TOKEN after a failed
	// read -> this test fails
	t.Run("a bad file never falls back", func(t *testing.T) {
		path := resetGitHubTokenFileTest(t)
		cfg := githubFileConfig(path)
		check := func(state, want string) {
			t.Helper()
			tok, source := resolveGitHubToken(cfg)
			if tok != want || source != githubTokenSourceFile {
				t.Errorf("%s: resolveGitHubToken = %q, %q, want %q, %q", state, tok, source, want, githubTokenSourceFile)
			}
			tok, err := githubTokenFunc(cfg)(context.Background())
			if tok != want || (want == "") != errors.Is(err, github.ErrTokenFile) {
				t.Errorf("%s: githubTokenFunc = %q, %v, want %q", state, tok, err, want)
			}
		}
		check("missing", "")
		replaceTokenFile(t, path, fileTokenOne, time.Now().Add(-time.Minute))
		check("expired", "")
		replaceTokenFile(t, path, fileTokenOne, hour())
		check("good", fileTokenOne)
	})

	t.Run("one log line for each change of the cause", func(t *testing.T) {
		path := resetGitHubTokenFileTest(t)
		cfg := githubFileConfig(path)
		logs := captureLogs(t)
		readThrice := func() {
			for range 3 {
				resolveGitHubToken(cfg)
			}
		}
		check := func(state string, wantErrors, wantInfos int) {
			t.Helper()
			got := logs()
			if n := strings.Count(got, "github token file cannot be used"); n != wantErrors {
				t.Errorf("%s: %d error lines, want %d\n%s", state, n, wantErrors, got)
			}
			if n := strings.Count(got, "github token file is good again"); n != wantInfos {
				t.Errorf("%s: %d info lines, want %d\n%s", state, n, wantInfos, got)
			}
		}
		readThrice()
		check("missing", 1, 0)
		replaceTokenFile(t, path, fileTokenOne, time.Now().Add(-time.Minute))
		readThrice()
		check("expired", 2, 0)
		replaceTokenFile(t, path, fileTokenOne, hour())
		readThrice()
		check("good", 2, 1)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		readThrice()
		check("missing again", 3, 1)
		if !strings.Contains(logs(), path) {
			t.Errorf("the log does not name the path %s", path)
		}
	})

	t.Run("the features exist although the file is missing", func(t *testing.T) {
		path := resetGitHubTokenFileTest(t)
		cfg := githubFileConfig(path)
		cfg.Adapters.GitHub.ProjectPath = t.TempDir()
		if !githubTokenConfigured(cfg) {
			t.Error("githubTokenConfigured = false")
		}
		if buildCommsIssueCreator(cfg) == nil {
			t.Error("buildCommsIssueCreator gave nil")
		}
		if n := len(buildAdapterVerifiers(cfg)); n != 1 {
			t.Errorf("buildAdapterVerifiers gave %d verifiers, want 1", n)
		}
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if !startSecretAlertWatchWith(ctx, cfg, alerts.NewEngine(&alerts.AlertConfig{Enabled: true}), slog.Default()) {
			t.Error("the secret alert watch did not start")
		}

		cfgPath := filepath.Join(t.TempDir(), "config.yaml")
		yaml := fmt.Sprintf(`adapters:
  github:
    enabled: true
    token_file: %q
executor:
  claude_code:
    run_as_user: pilot-agent
projects:
  - name: r
    path: %q
    github: {owner: o, repo: r}
`, path, t.TempDir())
		if err := os.WriteFile(cfgPath, []byte(yaml), 0o600); err != nil {
			t.Fatal(err)
		}
		origCfgFile := cfgFile
		cfgFile = cfgPath
		t.Cleanup(func() { cfgFile = origCfgFile })
		// The reviewer looks for claude in PATH; the CI runner does not have it.
		binDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(binDir, "claude"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
		if _, err := newReviewMergeEnv("o/r"); err != nil {
			t.Errorf("newReviewMergeEnv: %v", err)
		}
	})

	t.Run("without any token no feature exists", func(t *testing.T) {
		resetGitHubTokenTestState(t)
		ghRunner = fakeGhRunner(t, false, "", "", nil)
		cfg := &config.Config{Adapters: &config.AdaptersConfig{GitHub: &github.Config{Enabled: true}}}
		if githubTokenConfigured(cfg) || githubTokenConfigured(nil) {
			t.Error("githubTokenConfigured = true without a token")
		}
		cfg.Adapters.GitHub.Token = "test-config-token"
		if !githubTokenConfigured(cfg) {
			t.Error("githubTokenConfigured = false with a config token")
		}
	})

	t.Run("the clients send the new token after a rename", func(t *testing.T) {
		path := resetGitHubTokenFileTest(t)
		srv := newTokenServer(t, nil)
		routeGitHubAPITo(t, srv)
		for name, call := range githubFileClients(githubFileConfig(path), srv) {
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if err := call(); !errors.Is(err, github.ErrTokenFile) {
				t.Errorf("%s: error with a missing file = %v, want ErrTokenFile", name, err)
			}
			if seen := srv.take(); len(seen) != 0 {
				t.Errorf("%s: sent %v with a missing file", name, seen)
			}
			for _, want := range []string{fileTokenOne, fileTokenTwo} {
				replaceTokenFile(t, path, want, hour())
				if err := call(); err != nil {
					t.Errorf("%s: %v", name, err)
				}
				if seen := srv.take(); !slices.Equal(seen, []string{want}) {
					t.Errorf("%s: sent %v, want only %s", name, seen, want)
				}
				if got := secretpatterns.Redact(want); strings.Contains(got, want) {
					t.Errorf("%s: token %s is not masked", name, want)
				}
			}
		}
	})

	t.Run("one retry after a 401 with a new file", func(t *testing.T) {
		path := resetGitHubTokenFileTest(t)
		srv := newTokenServer(t, func(tok string) bool {
			if tok != fileTokenOne {
				return false
			}
			replaceTokenFile(t, path, fileTokenTwo, hour())
			return true
		})
		routeGitHubAPITo(t, srv)
		for name, call := range githubFileClients(githubFileConfig(path), srv) {
			replaceTokenFile(t, path, fileTokenOne, hour())
			if err := call(); err != nil {
				t.Errorf("%s: %v", name, err)
			}
			if seen := srv.take(); !slices.Equal(seen, []string{fileTokenOne, fileTokenTwo}) {
				t.Errorf("%s: sent %v, want the old token and then the new one", name, seen)
			}
		}
	})

	t.Run("the poller stays on after a 401", func(t *testing.T) {
		path := resetGitHubTokenFileTest(t)
		replaceTokenFile(t, path, fileTokenOne, hour())
		srv := newTokenServer(t, func(string) bool { return true })
		cfg := githubFileConfig(path)
		client := newGitHubSDKClient(cfg, githubSDK.WithClientBaseURL(srv.URL))
		logs := captureLogs(t)
		engine, ch := newTestAlertsEngine(t)

		if !verifySDKGithubToken(context.Background(), client, githubTokenSourceFile, engine) {
			t.Error("the token file must keep the poller on after a 401")
		}
		if seen := srv.take(); len(seen) != 2 {
			t.Errorf("sent %d requests, want one and one retry", len(seen))
		}
		deadline := time.Now().Add(2 * time.Second)
		for ch.count() == 0 && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		if ch.count() == 0 {
			t.Error("no alert after the 401")
		}
		got := logs()
		if !strings.Contains(got, "level=ERROR") || !strings.Contains(got, "no restart is needed") || strings.Contains(got, "restart pilot") {
			t.Errorf("want one error line that says the next file ends the fault:\n%s", got)
		}
		if verifySDKGithubToken(context.Background(), client, githubTokenSourceConfig, nil) {
			t.Error("another source must switch the poller off after a 401")
		}
	})

	t.Run("the start check says that the next file ends the fault", func(t *testing.T) {
		path := resetGitHubTokenFileTest(t)
		replaceTokenFile(t, path, fileTokenOne, hour())
		srv := newTokenServer(t, func(string) bool { return true })
		routeGitHubAPITo(t, srv)
		logs := captureLogs(t)
		validateGitHubToken(context.Background(), newGitHubClient(githubFileConfig(path)), githubTokenSourceFile, nil)
		if got := logs(); !strings.Contains(got, "no restart is needed") || strings.Contains(got, "restart pilot") {
			t.Errorf("want the fix text of the token file:\n%s", got)
		}
	})

	t.Run("the verifier goes from false to true", func(t *testing.T) {
		path := resetGitHubTokenFileTest(t)
		routeGitHubAPITo(t, newTokenServer(t, nil))
		verifiers := buildAdapterVerifiers(githubFileConfig(path))
		if len(verifiers) != 1 {
			t.Fatalf("got %d verifiers, want 1", len(verifiers))
		}
		ready := verify.NewReadinessAdapter(verifiers[0], 5*time.Second)
		if ready.Ready() {
			t.Error("ready with a missing file")
		}
		replaceTokenFile(t, path, fileTokenOne, time.Now().Add(-time.Minute))
		if ready.Ready() {
			t.Error("ready with an expired file")
		}
		replaceTokenFile(t, path, fileTokenOne, hour())
		if !ready.Ready() {
			t.Error("not ready with a good file")
		}
	})
}

// TestGitHubTokenFile_NoGateReadsTheToken: the blocks of gateway mode and
// polling mode sit inside the start functions and cannot run in a test, so this
// pins their form. A check that decides if a feature exists asks
// githubTokenConfigured; other callers of resolveGitHubToken take the source
// only.
func TestGitHubTokenFile_NoGateReadsTheToken(t *testing.T) {
	mayReadToken := []string{"githubTokenConfigured", "githubTokenFunc"}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	calls := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || slices.Contains(mayReadToken, fn.Name.Name) {
				continue
			}
			ast.Inspect(fn, func(n ast.Node) bool {
				as, ok := n.(*ast.AssignStmt)
				if !ok || len(as.Rhs) != 1 {
					return true
				}
				call, ok := as.Rhs[0].(*ast.CallExpr)
				if !ok || calleeName(call) != "resolveGitHubToken" {
					return true
				}
				calls++
				if id, ok := as.Lhs[0].(*ast.Ident); !ok || id.Name != "_" {
					t.Errorf("%s: %s reads the token of resolveGitHubToken; use githubTokenConfigured for a check", fset.Position(as.Pos()), fn.Name.Name)
				}
				return true
			})
		}
	}
	if calls == 0 {
		t.Error("found no call of resolveGitHubToken: this test checks nothing")
	}
}

// TestGitHubTokenFile_PathIsNoSecret: both keys hold a path, and a masked path
// would hide the cause in the error that must name it.
func TestGitHubTokenFile_PathIsNoSecret(t *testing.T) {
	path := resetGitHubTokenFileTest(t)
	cfg := config.DefaultConfig()
	cfg.Adapters.GitHub.Token = "test-config-token"
	cfg.Adapters.GitHub.TokenFile = path
	cfg.Adapters.GitHub.ReadTokenDir = "/run/pilot/read-tokens"

	values := collectSecretValues(cfg, nil)
	if !slices.Contains(values, "test-config-token") {
		t.Fatalf("the config token is not collected: %v", values)
	}
	for _, p := range []string{cfg.Adapters.GitHub.TokenFile, cfg.Adapters.GitHub.ReadTokenDir} {
		if slices.Contains(values, p) {
			t.Errorf("the path %s is collected as a secret", p)
		}
	}
	registerSecretValues(cfg)
	_, err := githubTokenFunc(cfg)(context.Background())
	if err == nil || !strings.Contains(secretpatterns.Redact(err.Error()), path) {
		t.Errorf("the redacted error does not name the path: %v", err)
	}
}
