package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	githubSDK "github.com/qf-studio/studio-sdk/sdk/integrations/github"

	"github.com/qf-studio/pilot/internal/adapters/github"
	"github.com/qf-studio/pilot/internal/config"
	"github.com/qf-studio/pilot/internal/testutil"
)

const testAppLogin = "my-pilot-app[bot]"

// TestBotLogin_Rearm: a ticket that a restart of the daemon stalled is started
// again with the login of the config, although GitHub answers 403 to GET /user.
func TestBotLogin_Rearm(t *testing.T) {
	const base = "/repos/owner/repo/issues/7330"
	tests := []struct {
		name          string
		botLogin      string
		wantStatus    string
		wantUserCalls int
	}{
		{"login in the config", "My-Pilot-App[bot]", "failed", 0},
		{"no login in the config: GitHub is asked", "", "stalled", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newTerminalCompletionCheckerTestStore(t)
			stallTime := time.Now().Add(-time.Hour)
			issue := &github.Issue{
				Number: 7330, State: "open",
				Labels: []github.Label{{Name: "pilot"}, {Name: github.LabelRetryReady}},
			}
			var userCalls int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/owner/repo/issues":
					_ = json.NewEncoder(w).Encode([]*github.Issue{issue})
				case base:
					_ = json.NewEncoder(w).Encode(issue)
				case base + "/events":
					_ = json.NewEncoder(w).Encode([]*github.IssueEvent{{
						Event: "labeled", CreatedAt: stallTime.Add(-time.Hour),
						Label: &github.Label{Name: github.LabelRetryReady}, Actor: &github.User{Login: testAppLogin},
					}})
				case "/user":
					userCalls++
					w.WriteHeader(http.StatusForbidden)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(srv.Close)

			checker := terminalCompletionChecker{
				store: store, ghClient: github.NewClientWithBaseURL(testutil.FakeGitHubToken, srv.URL),
				repoOwner: "owner", repoName: "repo", triggerLabel: "pilot", botLogin: tt.botLogin,
			}
			const taskID, projectPath = "GH-7330", "/project-gh7330"
			seedRestartStalledRow(t, store, "exec-gh7330", taskID, projectPath, stallTime)
			key := repickBackoffKey(projectPath, taskID)
			t.Cleanup(func() { repickBackoff.recordSuccess(key) })
			t.Cleanup(func() { stalledRearmNoEvidenceStreaks.reset(key) })

			checker.sweepStalledRearm(context.Background(), projectPath)

			exec, err := store.GetExecution("exec-gh7330")
			if err != nil {
				t.Fatalf("GetExecution: %v", err)
			}
			if exec.Status != tt.wantStatus {
				t.Errorf("status = %q after one sweep, want %q", exec.Status, tt.wantStatus)
			}
			if userCalls != tt.wantUserCalls {
				t.Errorf("%d requests to /user, want %d", userCalls, tt.wantUserCalls)
			}
		})
	}
}

// TestBotLogin_StartChecks covers validateGitHubToken and verifySDKGithubToken
// for each answer of GitHub to GET /user.
func TestBotLogin_StartChecks(t *testing.T) {
	const rateLimit = `{"message":"API rate limit exceeded"}`
	tests := []struct {
		name          string
		botLogin      string
		userStatus    int
		userBody      string
		installStatus int // answer to GET /installation/repositories
		// Number of Info, Warn and Error lines of each check.
		wantInTree [3]int
		wantSDK    [3]int
		sdkOff     bool
	}{
		{"app token", testAppLogin, 403, `{}`, 200, [3]int{1, 0, 0}, [3]int{1, 0, 0}, false},
		{"403 and no app token", testAppLogin, 403, `{}`, 403, [3]int{0, 1, 0}, [3]int{1, 0, 0}, false},
		{"app token without the key", "", 403, `{}`, 200, [3]int{0, 1, 0}, [3]int{0, 1, 0}, false},
		{"bad token", testAppLogin, 401, `{}`, 401, [3]int{0, 0, 1}, [3]int{0, 0, 1}, true},
		{"login of the token", "Pilot-SVC", 200, `{"login":"pilot-svc"}`, 403, [3]int{1, 0, 0}, [3]int{1, 0, 0}, false},
		{"another login", "alice", 200, `{"login":"pilot-svc"}`, 403, [3]int{1, 0, 1}, [3]int{1, 0, 0}, false},
	}
	countLevels := func(logs string) [3]int {
		return [3]int{
			strings.Count(logs, "level=INFO"), strings.Count(logs, "level=WARN"), strings.Count(logs, "level=ERROR"),
		}
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/user" {
					w.WriteHeader(tt.userStatus)
					_, _ = w.Write([]byte(tt.userBody))
					return
				}
				w.WriteHeader(tt.installStatus)
				_, _ = w.Write([]byte(`{}`))
			}))
			defer srv.Close()

			logs := captureLogs(t)
			validateGitHubToken(context.Background(), github.NewClientWithBaseURL(testutil.FakeGitHubToken, srv.URL), githubTokenSourceConfig, tt.botLogin, nil)
			inTree := logs()
			if got := countLevels(inTree); got != tt.wantInTree {
				t.Errorf("validateGitHubToken: info, warn, error lines = %v, want %v:\n%s", got, tt.wantInTree, inTree)
			}
			if tt.name == "another login" && (!strings.Contains(inTree, "bot_login=alice") || !strings.Contains(inTree, "token_login=pilot-svc")) {
				t.Errorf("the error line must name both logins:\n%s", inTree)
			}
			if tt.userStatus == 401 && !strings.Contains(inTree, "GitHub token rejected by API (401)") {
				t.Errorf("the text for a 401 is gone:\n%s", inTree)
			}

			logs = captureLogs(t)
			on := verifySDKGithubToken(context.Background(), githubSDK.NewClientWithBaseURL(testutil.FakeGitHubToken, srv.URL), githubTokenSourceConfig, tt.botLogin, nil)
			if on == tt.sdkOff {
				t.Errorf("verifySDKGithubToken() = %v, want %v", on, !tt.sdkOff)
			}
			if got := countLevels(logs()); got != tt.wantSDK {
				t.Errorf("verifySDKGithubToken: info, warn, error lines = %v, want %v:\n%s", got, tt.wantSDK, logs())
			}
		})
	}

	t.Run("a rate limit is not the answer to an app token", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(rateLimit))
		}))
		defer srv.Close()
		// The deadline ends the retries of the client.
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		logs := captureLogs(t)
		if !verifySDKGithubToken(ctx, githubSDK.NewClientWithBaseURL(testutil.FakeGitHubToken, srv.URL), githubTokenSourceConfig, testAppLogin, nil) {
			t.Error("a rate limit must not switch the poller off")
		}
		if got := countLevels(logs()); got != [3]int{0, 1, 0} {
			t.Errorf("info, warn, error lines = %v, want one warning:\n%s", got, logs())
		}
	})
}

// TestBotLogin_Wiring: the key gets from the YAML file to each controller and
// to the re-arm check of the poller.
func TestBotLogin_Wiring(t *testing.T) {
	path := t.TempDir() + "/config.yaml"
	if err := os.WriteFile(path, []byte("adapters:\n  github:\n    bot_login: \" my-pilot-app[bot] \"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if got := githubBotLogin(cfg); got != testAppLogin {
		t.Errorf("githubBotLogin() = %q, want %q", got, testAppLogin)
	}

	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	built := strings.Count(string(src), "autopilot.NewController(")
	if set := strings.Count(string(src), ".SetBotLogin(githubBotLogin(cfg))"); built == 0 || set != built {
		t.Errorf("main.go builds %d controllers and sets the login on %d", built, set)
	}
	src, err = os.ReadFile("poller_github.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "githubBotLogin(deps.Cfg),\n") {
		t.Error("the execution checker of the poller does not get the login of the config")
	}
}
