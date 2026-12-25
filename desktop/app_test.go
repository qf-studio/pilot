package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/dashboard"
	"github.com/qf-studio/pilot/internal/memory"
	"github.com/qf-studio/pilot/internal/testutil"
)

// newGitGraphFixtureRepo creates a hermetic git repository in a t.TempDir(),
// seeded with a deterministic commit/branch topology — including a merge —
// so TestGetGitGraph_* exercise `--graph` connector lines without depending
// on the real working repo's history or network access (GH-4758).
func newGitGraphFixtureRepo(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()

	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Fixture",
			"GIT_AUTHOR_EMAIL=fixture@example.com",
			"GIT_COMMITTER_NAME=Fixture",
			"GIT_COMMITTER_EMAIL=fixture@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	writeCommit := func(name, msg string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(msg+"\n"), 0644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		runGit("add", name)
		runGit("commit", "-q", "-m", msg)
	}

	runGit("init", "-q", "-b", "main")
	writeCommit("a.txt", "initial commit")

	runGit("checkout", "-q", "-b", "feature")
	writeCommit("b.txt", "feature commit")

	runGit("checkout", "-q", "main")
	writeCommit("c.txt", "main commit")

	runGit("merge", "--no-ff", "-q", "-m", "Merge branch 'feature'", "feature")

	return dir
}

// configureFixtureProject isolates HOME to a fresh temp dir and writes a
// ~/.pilot/config.yaml whose sole project points at repoPath, so
// App.GetGitGraph (which resolves cfg.Projects[0].Path — see app.go) reads
// the same hermetic fixture repo as a direct dashboard.FetchGitGraph call.
func configureFixtureProject(t *testing.T, repoPath string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)

	cfgDir := filepath.Join(home, ".pilot")
	if err := os.MkdirAll(cfgDir, 0700); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	yamlContent := fmt.Sprintf("projects:\n  - name: fixture\n    path: %q\n", repoPath)
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(yamlContent), 0600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

// TestGetGitGraph_DefaultLimit verifies that passing limit=0 falls back to 100
// and that the returned GitGraphData mirrors dashboard.GitGraphState fields.
func TestGetGitGraph_DefaultLimit(t *testing.T) {
	repoPath := newGitGraphFixtureRepo(t)
	configureFixtureProject(t, repoPath)

	state := dashboard.FetchGitGraph(repoPath, 100)
	if state == nil {
		t.Skip("git not available in test environment")
	}

	app := &App{}
	// limit=0 should default to 100 — same result as explicit 100.
	got := app.GetGitGraph(0)
	if got.TotalCount != state.TotalCount {
		t.Errorf("TotalCount mismatch: got %d, want %d", got.TotalCount, state.TotalCount)
	}
	if len(got.Lines) != len(state.Lines) {
		t.Errorf("Lines length mismatch: got %d, want %d", len(got.Lines), len(state.Lines))
	}
}

// TestGetGitGraph_LinesMapping verifies each GitGraphLine field is copied correctly.
func TestGetGitGraph_LinesMapping(t *testing.T) {
	repoPath := newGitGraphFixtureRepo(t)
	configureFixtureProject(t, repoPath)

	state := dashboard.FetchGitGraph(repoPath, 5)
	if state == nil || len(state.Lines) == 0 {
		t.Skip("no git commits available in test environment")
	}

	app := &App{}
	got := app.GetGitGraph(5)

	for i, want := range state.Lines {
		if i >= len(got.Lines) {
			t.Fatalf("missing line at index %d", i)
		}
		gl := got.Lines[i]
		if gl.GraphChars != want.GraphChars {
			t.Errorf("line[%d].GraphChars = %q, want %q", i, gl.GraphChars, want.GraphChars)
		}
		if gl.SHA != want.SHA {
			t.Errorf("line[%d].SHA = %q, want %q", i, gl.SHA, want.SHA)
		}
		if gl.Message != want.Message {
			t.Errorf("line[%d].Message = %q, want %q", i, gl.Message, want.Message)
		}
	}
}

func TestGetServerStatus_DaemonRunning(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "healthy"})
	})
	mux.HandleFunc("/api/v1/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"version": "1.40.1",
			"running": true,
		})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	app := &App{
		httpClient: &http.Client{Timeout: 2 * time.Second},
		gatewayURL: srv.URL,
	}

	status := app.GetServerStatus()
	if !status.Running {
		t.Fatal("expected Running=true when daemon is healthy")
	}
	if status.Version != "1.40.1" {
		t.Fatalf("expected version 1.40.1, got %q", status.Version)
	}
	if status.GatewayURL != srv.URL {
		t.Fatalf("expected GatewayURL=%q, got %q", srv.URL, status.GatewayURL)
	}
}

func TestGetServerStatus_DaemonNotRunning(t *testing.T) {
	app := &App{
		httpClient: &http.Client{Timeout: 1 * time.Second},
		gatewayURL: "http://127.0.0.1:1", // nothing listening
	}

	status := app.GetServerStatus()
	if status.Running {
		t.Fatal("expected Running=false when daemon is unreachable")
	}
}

func TestGetServerStatus_EmptyGatewayURL(t *testing.T) {
	app := &App{
		httpClient: &http.Client{Timeout: 1 * time.Second},
		gatewayURL: "",
	}

	status := app.GetServerStatus()
	if status.Running {
		t.Fatal("expected Running=false when gatewayURL is empty")
	}
}

func TestQueueTaskBetter(t *testing.T) {
	now := time.Now()
	earlier := now.Add(-time.Hour)

	tests := []struct {
		name      string
		candidate QueueTask
		existing  QueueTask
		want      bool
	}{
		{
			name:      "running beats done",
			candidate: QueueTask{Status: "running", CreatedAt: earlier},
			existing:  QueueTask{Status: "done", CreatedAt: now},
			want:      true,
		},
		{
			name:      "done beats failed",
			candidate: QueueTask{Status: "done", CreatedAt: earlier},
			existing:  QueueTask{Status: "failed", CreatedAt: now},
			want:      true,
		},
		{
			name:      "failed does not beat done",
			candidate: QueueTask{Status: "failed", CreatedAt: now},
			existing:  QueueTask{Status: "done", CreatedAt: earlier},
			want:      false,
		},
		{
			name:      "same status newer wins",
			candidate: QueueTask{Status: "done", CreatedAt: now},
			existing:  QueueTask{Status: "done", CreatedAt: earlier},
			want:      true,
		},
		{
			name:      "same status older loses",
			candidate: QueueTask{Status: "done", CreatedAt: earlier},
			existing:  QueueTask{Status: "done", CreatedAt: now},
			want:      false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := queueTaskBetter(tt.candidate, tt.existing)
			if got != tt.want {
				t.Errorf("queueTaskBetter() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestHistoryEntryBetter(t *testing.T) {
	now := time.Now()
	earlier := now.Add(-time.Hour)

	tests := []struct {
		name      string
		candidate HistoryEntry
		existing  HistoryEntry
		want      bool
	}{
		{
			name:      "completed beats failed",
			candidate: HistoryEntry{Status: "completed", CompletedAt: earlier},
			existing:  HistoryEntry{Status: "failed", CompletedAt: now},
			want:      true,
		},
		{
			name:      "failed does not beat completed",
			candidate: HistoryEntry{Status: "failed", CompletedAt: now},
			existing:  HistoryEntry{Status: "completed", CompletedAt: earlier},
			want:      false,
		},
		{
			name:      "with PR URL beats without",
			candidate: HistoryEntry{Status: "completed", PRURL: "https://pr/1", CompletedAt: earlier},
			existing:  HistoryEntry{Status: "completed", CompletedAt: now},
			want:      true,
		},
		{
			name:      "without PR URL does not beat with",
			candidate: HistoryEntry{Status: "completed", CompletedAt: now},
			existing:  HistoryEntry{Status: "completed", PRURL: "https://pr/1", CompletedAt: earlier},
			want:      false,
		},
		{
			name:      "same status same PR newer wins",
			candidate: HistoryEntry{Status: "failed", CompletedAt: now},
			existing:  HistoryEntry{Status: "failed", CompletedAt: earlier},
			want:      true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := historyEntryBetter(tt.candidate, tt.existing)
			if got != tt.want {
				t.Errorf("historyEntryBetter() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestGetServerStatus_HealthOK_StatusUnauthorized(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "healthy"})
	})
	mux.HandleFunc("/api/v1/status", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	app := &App{
		httpClient: &http.Client{Timeout: 2 * time.Second},
		gatewayURL: srv.URL,
	}

	status := app.GetServerStatus()
	if !status.Running {
		t.Fatal("expected Running=true even when /api/v1/status returns 401")
	}
	if status.Version != "" {
		t.Fatalf("expected empty version when status is unauthorized, got %q", status.Version)
	}
}

// TestGetGitGraphForProject_SecondProject verifies a named project resolves
// to its own repo, an unknown name is reported in Error (never treated as a
// path), and ListGitGraphProjects returns config order with the first as default.
func TestGetGitGraphForProject_SecondProject(t *testing.T) {
	first := newGitGraphFixtureRepo(t)
	second := newGitGraphFixtureRepo(t)
	configureFixtureProject(t, first)

	// Make the second repo distinguishable by one extra commit.
	cmd := exec.Command("git", "-C", second, "-c", "user.name=t", "-c", "user.email=t@example.com",
		"commit", "--allow-empty", "-q", "-m", "second-only commit")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Skipf("git not available in test environment: %v (%s)", err, out)
	}

	cfgPath := filepath.Join(os.Getenv("HOME"), ".pilot", "config.yaml")
	yamlContent := fmt.Sprintf("projects:\n  - name: fixture\n    path: %q\n  - name: second\n    path: %q\n  - name: \"\"\n    path: %q\n", first, second, first)
	if err := os.WriteFile(cfgPath, []byte(yamlContent), 0600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	wantFirst := dashboard.FetchGitGraph(first, 100)
	wantSecond := dashboard.FetchGitGraph(second, 100)
	if wantFirst == nil || wantSecond == nil {
		t.Skip("git not available in test environment")
	}
	if wantSecond.TotalCount == wantFirst.TotalCount {
		t.Fatalf("fixture repos are not distinguishable (both %d commits)", wantFirst.TotalCount)
	}

	app := &App{}
	tests := []struct {
		name      string
		project   string
		wantCount int
		wantError string
	}{
		{"empty project is the first project", "", wantFirst.TotalCount, ""},
		{"named first project", "fixture", wantFirst.TotalCount, ""},
		{"second project reads the second repo", "second", wantSecond.TotalCount, ""},
		{"lookup is case-insensitive", "SECOND", wantSecond.TotalCount, ""},
		{"unknown name sets Error", "nope", 0, "unknown project: nope"},
		{"path is not a project", second, 0, "unknown project: " + second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := app.GetGitGraphForProject(tt.project, 100)
			if got.Error != tt.wantError {
				t.Fatalf("Error = %q, want %q", got.Error, tt.wantError)
			}
			if got.TotalCount != tt.wantCount {
				t.Errorf("TotalCount = %d, want %d", got.TotalCount, tt.wantCount)
			}
		})
	}

	listed := app.ListGitGraphProjects()
	want := []GitGraphProject{{Name: "fixture", Default: true}, {Name: "second"}}
	if len(listed) != len(want) {
		t.Fatalf("ListGitGraphProjects() = %+v, want %+v", listed, want)
	}
	for i := range want {
		if listed[i] != want[i] {
			t.Errorf("projects[%d] = %+v, want %+v", i, listed[i], want[i])
		}
	}
}

// fakeDaemon is an httptest server with the three routes the app asks. It
// records the Authorization header of each route; a code other than 200 is the
// answer of both routes under /api/v1/.
type fakeDaemon struct {
	*httptest.Server
	auth map[string][]string
}

func newFakeDaemon(t *testing.T, code int) *fakeDaemon {
	t.Helper()
	d := &fakeDaemon{auth: map[string][]string{}}
	d.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.auth[r.URL.Path] = r.Header.Values("Authorization")
		if r.URL.Path != "/health" && code != http.StatusOK {
			w.WriteHeader(code)
			return
		}
		switch r.URL.Path {
		case "/health":
			_, _ = w.Write([]byte(`{"status":"healthy"}`))
		case "/api/v1/status":
			_, _ = w.Write([]byte(`{"version":"1.2.3"}`))
		case "/api/v1/autopilot":
			_, _ = w.Write([]byte(`{"enabled":true,"environment":"stage","activePRs":[{"number":7,"stage":"merging"}]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(d.Close)
	return d
}

// writeGatewayConfig points HOME to a temporary folder with a config file that
// names the address of the daemon and holds the given auth block.
func writeGatewayConfig(t *testing.T, daemonURL, auth string) string {
	t.Helper()
	host, port, ok := strings.Cut(strings.TrimPrefix(daemonURL, "http://"), ":")
	if !ok {
		t.Fatalf("no port in %q", daemonURL)
	}
	return writeConfig(t, host, port, auth)
}

// writeConfig is writeGatewayConfig for a host that needs no daemon.
func writeConfig(t *testing.T, host, port, auth string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)

	cfgDir := filepath.Join(home, ".pilot")
	if err := os.MkdirAll(cfgDir, 0700); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	yamlContent := fmt.Sprintf("gateway:\n  host: %q\n  port: %s\n%s", host, port, auth)
	if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte(yamlContent), 0600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return home
}

func authBlock(authType, token string) string {
	return fmt.Sprintf("auth:\n  type: %s\n  token: %q\n", authType, token)
}

// newMetricsStore returns a store with one row of autopilot metrics, which the
// fallback of GetAutopilotStatus reads as enabled with 3 failures.
func newMetricsStore(t *testing.T) *memory.Store {
	t.Helper()
	store, err := memory.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.SaveAutopilotMetrics(&memory.AutopilotMetricsRow{SnapshotAt: time.Now(), ActivePRs: 2, PRsFailed: 3}); err != nil {
		t.Fatalf("SaveAutopilotMetrics: %v", err)
	}
	return store
}

// assertNoToken fails when a value that goes to the frontend holds the token.
func assertNoToken(t *testing.T, token string, values ...any) {
	t.Helper()
	for _, v := range values {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		if strings.Contains(string(b), token) {
			t.Errorf("%T holds the token: %s", v, b)
		}
	}
}

// TestGateway_AuthorizationHeader: the token goes to both routes under
// /api/v1/, never to /health, and only with the auth type api-token (GH-7260).
func TestGateway_AuthorizationHeader(t *testing.T) {
	bearer := []string{"Bearer " + testutil.FakeBearerToken}
	tests := []struct {
		name string
		auth string
		want []string
	}{
		{"api-token", authBlock("api-token", testutil.FakeBearerToken), bearer},
		{"api-token with spaces around it", authBlock("api-token", "  "+testutil.FakeBearerToken+" "), bearer},
		{"default type with a token", fmt.Sprintf("auth:\n  token: %q\n", testutil.FakeBearerToken), nil},
		{"claude-code with a token", authBlock("claude-code", testutil.FakeBearerToken), nil},
		{"no auth block", "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			daemon := newFakeDaemon(t, http.StatusOK)
			writeGatewayConfig(t, daemon.URL, tt.auth)

			app := NewApp()
			app.loadGateway()
			server := app.GetServerStatus()
			autopilot := app.GetAutopilotStatus()

			for _, route := range []string{"/api/v1/status", "/api/v1/autopilot"} {
				got, asked := daemon.auth[route]
				if !asked {
					t.Errorf("%s was not asked", route)
				}
				if !reflect.DeepEqual(got, tt.want) {
					t.Errorf("%s: Authorization = %q, want %q", route, got, tt.want)
				}
			}
			if got, asked := daemon.auth["/health"]; !asked || len(got) != 0 {
				t.Errorf("/health: asked = %v, Authorization = %q, want none", asked, got)
			}

			if !server.Running || server.Version != "1.2.3" {
				t.Errorf("server status = %+v, want running with version 1.2.3", server)
			}
			want := AutopilotStatus{Enabled: true, Environment: "stage", ActivePRs: []ActivePR{{Number: 7, Stage: "merging"}}}
			if !reflect.DeepEqual(autopilot, want) {
				t.Errorf("autopilot status = %+v, want %+v", autopilot, want)
			}
			assertNoToken(t, testutil.FakeBearerToken, server, autopilot)
		})
	}
}

// TestGetAutopilotStatus_AccessDenied: only the text is set, and the row of
// metrics in the local database stays out of the answer.
func TestGetAutopilotStatus_AccessDenied(t *testing.T) {
	tests := []struct {
		name string
		code int
		auth string
		want string
	}{
		{"401 with no token", http.StatusUnauthorized, "", "no access: the daemon needs a token (auth.type: api-token and auth.token in the config); start the app again after a change"},
		{"403 with no token", http.StatusForbidden, "", "no access: the daemon needs a token (auth.type: api-token and auth.token in the config); start the app again after a change"},
		{"401 with a token of the type claude-code", http.StatusUnauthorized, authBlock("claude-code", testutil.FakeBearerToken), "no access: the daemon needs a token (auth.type: api-token and auth.token in the config); start the app again after a change"},
		{"401 with a token", http.StatusUnauthorized, authBlock("api-token", testutil.FakeBearerToken), "no access: the daemon refused the token of the config; start the app again after a change"},
		{"403 with a token", http.StatusForbidden, authBlock("api-token", testutil.FakeBearerToken), "no access: the daemon refused the token of the config; start the app again after a change"},
	}
	for _, tt := range tests {
		for _, withRow := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, row of metrics %v", tt.name, withRow), func(t *testing.T) {
				daemon := newFakeDaemon(t, tt.code)
				writeGatewayConfig(t, daemon.URL, tt.auth)

				app := NewApp()
				app.loadGateway()
				if withRow {
					app.store = newMetricsStore(t)
				}

				got := app.GetAutopilotStatus()
				want := AutopilotStatus{ActivePRs: []ActivePR{}, Error: tt.want}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("status = %+v, want %+v", got, want)
				}
				assertNoToken(t, testutil.FakeBearerToken, got, app.GetServerStatus())
			})
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestGetAutopilotStatus_ConfigUnreadable uses a config that names a variable
// that is not set. The app then asks the default address, so a transport stands
// in for the network: a daemon on the test computer must not answer.
func TestGetAutopilotStatus_ConfigUnreadable(t *testing.T) {
	const unset = "PILOT_TEST_GH7260_UNSET"
	if _, ok := os.LookupEnv(unset); ok {
		t.Fatalf("%s is set", unset)
	}
	configError := AutopilotStatus{
		ActivePRs: []ActivePR{},
		Error:     "the config could not be read; run pilot config validate in a terminal to see the cause, and start the app again after a change (an app that starts from the Finder does not see the variables of the shell)",
	}

	tests := []struct {
		name string
		code int // answer of the daemon, 0 = no daemon
		want AutopilotStatus
	}{
		{"no daemon", 0, configError},
		{"401", http.StatusUnauthorized, configError},
		{"valid answer", http.StatusOK, AutopilotStatus{Enabled: true, Environment: "stage", ActivePRs: []ActivePR{{Number: 7, Stage: "merging"}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			daemon := newFakeDaemon(t, tt.code)
			// The write token is a value that the error of config.Load must not bring into the text.
			writeGatewayConfig(t, daemon.URL, authBlock("api-token", "${"+unset+"}")+
				fmt.Sprintf("  write_token: %q\n", testutil.FakeBearerToken))

			app := NewApp()
			app.loadGateway()
			app.store = newMetricsStore(t)
			if app.gatewayURL != "http://127.0.0.1:9090" {
				t.Fatalf("gatewayURL = %q, want the default address", app.gatewayURL)
			}
			app.httpClient.Transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if tt.code == 0 {
					return nil, errors.New("connection refused")
				}
				r = r.Clone(r.Context())
				r.URL.Host = strings.TrimPrefix(daemon.URL, "http://")
				return http.DefaultTransport.RoundTrip(r)
			})

			got := app.GetAutopilotStatus()
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("status = %+v, want %+v", got, tt.want)
			}
			if strings.Contains(got.Error, unset) {
				t.Errorf("Error names the variable: %q", got.Error)
			}
			assertNoToken(t, testutil.FakeBearerToken, got)
		})
	}
}

// TestGetAutopilotStatus_NoDaemonFallback: with a good config and no daemon the
// local database is still the fallback.
func TestGetAutopilotStatus_NoDaemonFallback(t *testing.T) {
	daemon := newFakeDaemon(t, http.StatusOK)
	writeGatewayConfig(t, daemon.URL, authBlock("api-token", testutil.FakeBearerToken))
	daemon.Close()

	app := NewApp()
	app.loadGateway()
	app.store = newMetricsStore(t)

	got := app.GetAutopilotStatus()
	want := AutopilotStatus{Enabled: true, FailureCount: 3, ActivePRs: []ActivePR{}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("status = %+v, want %+v", got, want)
	}
	assertNoToken(t, testutil.FakeBearerToken, got)
}

// TestLoadGateway_NoConfigFile: a config file that does not exist is no error.
func TestLoadGateway_NoConfigFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	app := NewApp()
	app.loadGateway()
	if app.gatewayURL != "http://127.0.0.1:9090" || app.gatewayToken != "" || app.configUnreadable {
		t.Errorf("gatewayURL = %q, token set = %v, configUnreadable = %v, want the defaults",
			app.gatewayURL, app.gatewayToken != "", app.configUnreadable)
	}
}

// TestLoadGateway_Host: a bind-all host of the daemon is not an address to
// call (GH-7266).
func TestLoadGateway_Host(t *testing.T) {
	tests := []struct {
		name string
		host string
		want string
	}{
		{"0.0.0.0", "0.0.0.0", "http://127.0.0.1:9345"},
		{"::", "::", "http://127.0.0.1:9345"},
		{"empty host", "", "http://127.0.0.1:9345"},
		{"loopback IPv6", "::1", "http://[::1]:9345"},
		{"a host name stays", "daemon.example.test", "http://daemon.example.test:9345"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			writeConfig(t, tt.host, "9345", "")

			app := NewApp()
			app.loadGateway()
			if app.configUnreadable {
				t.Fatal("the config could not be read")
			}
			if app.gatewayURL != tt.want {
				t.Errorf("gatewayURL = %q, want %q", app.gatewayURL, tt.want)
			}
		})
	}
}

// TestStartup_NoDatabaseReadsConfig: the config is read also when the database
// cannot be opened.
func TestStartup_NoDatabaseReadsConfig(t *testing.T) {
	daemon := newFakeDaemon(t, http.StatusOK)
	home := writeGatewayConfig(t, daemon.URL, authBlock("api-token", testutil.FakeBearerToken))
	// A file in the place of the data folder makes NewStore fail.
	if err := os.WriteFile(filepath.Join(home, ".pilot", "data"), nil, 0600); err != nil {
		t.Fatalf("write data file: %v", err)
	}

	app := NewApp()
	app.startup(context.Background())
	t.Cleanup(func() { app.shutdown(context.Background()) })
	if app.store != nil {
		t.Fatal("the database was opened; the test needs it to fail")
	}
	if got := app.GetAutopilotStatus(); !got.Enabled || got.Error != "" {
		t.Errorf("status = %+v, want the answer of the daemon", got)
	}
}
