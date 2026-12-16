package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/autopilot"
	"github.com/qf-studio/pilot/internal/executor"
)

func TestNewServer(t *testing.T) {
	config := &Config{
		Host: "127.0.0.1",
		Port: 9090,
	}

	server := NewServer(config)

	if server == nil {
		t.Fatal("NewServer returned nil")
	}
	if server.config != config {
		t.Error("Server config not set correctly")
	}
	if server.sessions == nil {
		t.Error("Sessions manager not initialized")
	}
	if server.router == nil {
		t.Error("Router not initialized")
	}
	if server.liveness == nil {
		t.Error("Liveness state not initialized")
	}
	if server.readinessCheckers == nil {
		t.Error("Readiness checkers not initialized")
	}
}

func TestPingEndpoint(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)

	req := httptest.NewRequest(http.MethodGet, "/ping", nil)
	w := httptest.NewRecorder()

	server.handlePing(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("Expected status 200, got %d", w.Code)
	}

	body := w.Body.String()
	if body != "pong" {
		t.Errorf("Expected body 'pong', got '%s'", body)
	}

	ct := w.Header().Get("Content-Type")
	if !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("Expected Content-Type text/plain, got '%s'", ct)
	}
}

func TestHealthEndpoint(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)
	server.SetVersion("v2.259.1-29-g35450fea")

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	w := httptest.NewRecorder()

	server.handleHealth(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("Expected status 200, got %d", w.Code)
	}

	var response map[string]string
	if err := json.NewDecoder(w.Body).Decode(&response); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	if response["status"] != "healthy" {
		t.Errorf("Expected status 'healthy', got '%s'", response["status"])
	}

	// GH-4864: /health must report the running process's real version, not
	// a hardcoded placeholder — this is the surface pilot doctor's
	// running-vs-disk check reads to detect a hot restart.
	if response["version"] != "v2.259.1-29-g35450fea" {
		t.Errorf("Expected version 'v2.259.1-29-g35450fea', got '%s'", response["version"])
	}
}

func TestHealthEndpoint_VersionUnset(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)

	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	w := httptest.NewRecorder()

	server.handleHealth(w, req)

	var response map[string]string
	if err := json.NewDecoder(w.Body).Decode(&response); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	if response["version"] != "" {
		t.Errorf("Expected empty version when SetVersion was never called, got '%s'", response["version"])
	}
}

// mockReadinessChecker is a test double for ReadinessChecker
type mockReadinessChecker struct {
	name  string
	ready bool
}

func (m *mockReadinessChecker) Name() string { return m.name }
func (m *mockReadinessChecker) Ready() bool  { return m.ready }

func TestReadyEndpointNoCheckers(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)

	req := httptest.NewRequest(http.MethodGet, "/ready", nil)
	w := httptest.NewRecorder()

	server.handleReady(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("Expected status 200, got %d", w.Code)
	}

	var response map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&response); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	if response["ready"] != true {
		t.Errorf("Expected ready=true with no checkers, got %v", response["ready"])
	}
}

func TestReadyEndpointTableDriven(t *testing.T) {
	tests := []struct {
		name           string
		checkers       []ReadinessChecker
		expectedStatus int
		expectedReady  bool
	}{
		{
			name:           "no checkers returns ready",
			checkers:       nil,
			expectedStatus: http.StatusOK,
			expectedReady:  true,
		},
		{
			name: "all checkers pass",
			checkers: []ReadinessChecker{
				&mockReadinessChecker{name: "github", ready: true},
				&mockReadinessChecker{name: "database", ready: true},
			},
			expectedStatus: http.StatusOK,
			expectedReady:  true,
		},
		{
			name: "one checker fails",
			checkers: []ReadinessChecker{
				&mockReadinessChecker{name: "github", ready: true},
				&mockReadinessChecker{name: "database", ready: false},
			},
			expectedStatus: http.StatusServiceUnavailable,
			expectedReady:  false,
		},
		{
			name: "all checkers fail",
			checkers: []ReadinessChecker{
				&mockReadinessChecker{name: "github", ready: false},
				&mockReadinessChecker{name: "database", ready: false},
			},
			expectedStatus: http.StatusServiceUnavailable,
			expectedReady:  false,
		},
		{
			name: "single checker passes",
			checkers: []ReadinessChecker{
				&mockReadinessChecker{name: "poller", ready: true},
			},
			expectedStatus: http.StatusOK,
			expectedReady:  true,
		},
		{
			name: "single checker fails",
			checkers: []ReadinessChecker{
				&mockReadinessChecker{name: "poller", ready: false},
			},
			expectedStatus: http.StatusServiceUnavailable,
			expectedReady:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config := &Config{Host: "127.0.0.1", Port: 9090}
			server := NewServer(config)

			for _, checker := range tt.checkers {
				server.RegisterReadinessChecker(checker)
			}

			req := httptest.NewRequest(http.MethodGet, "/ready", nil)
			w := httptest.NewRecorder()

			server.handleReady(w, req)

			if w.Code != tt.expectedStatus {
				t.Errorf("Expected status %d, got %d", tt.expectedStatus, w.Code)
			}

			var response map[string]interface{}
			if err := json.NewDecoder(w.Body).Decode(&response); err != nil {
				t.Fatalf("Failed to decode response: %v", err)
			}

			if response["ready"] != tt.expectedReady {
				t.Errorf("Expected ready=%v, got %v", tt.expectedReady, response["ready"])
			}

			if w.Header().Get("Content-Type") != "application/json" {
				t.Error("Expected Content-Type application/json")
			}

			// Verify checks map exists
			if _, ok := response["checks"]; !ok {
				t.Error("Response should include 'checks' field")
			}
		})
	}
}

func TestLiveEndpointHealthy(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)

	req := httptest.NewRequest(http.MethodGet, "/live", nil)
	w := httptest.NewRecorder()

	server.handleLive(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("Expected status 200, got %d", w.Code)
	}

	var response map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&response); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	if response["alive"] != true {
		t.Errorf("Expected alive=true, got %v", response["alive"])
	}

	checks, ok := response["checks"].(map[string]interface{})
	if !ok {
		t.Fatal("Expected checks to be a map")
	}

	// Verify goroutines check
	goroutines, ok := checks["goroutines"].(map[string]interface{})
	if !ok {
		t.Fatal("Expected goroutines check")
	}
	if goroutines["ok"] != true {
		t.Error("Expected goroutines check to pass")
	}

	// Verify panics check
	panics, ok := checks["panics"].(map[string]interface{})
	if !ok {
		t.Fatal("Expected panics check")
	}
	if panics["ok"] != true {
		t.Error("Expected panics check to pass")
	}

	// Verify heartbeat check
	heartbeat, ok := checks["heartbeat"].(map[string]interface{})
	if !ok {
		t.Fatal("Expected heartbeat check")
	}
	if heartbeat["ok"] != true {
		t.Error("Expected heartbeat check to pass")
	}
}

func TestLiveEndpointAfterPanic(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)

	// Record a panic
	server.RecordPanic()

	req := httptest.NewRequest(http.MethodGet, "/live", nil)
	w := httptest.NewRecorder()

	server.handleLive(w, req)

	// Should return 503 after recent panic
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("Expected status 503 after panic, got %d", w.Code)
	}

	var response map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&response); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	if response["alive"] != false {
		t.Errorf("Expected alive=false after panic, got %v", response["alive"])
	}

	checks := response["checks"].(map[string]interface{})
	panics := checks["panics"].(map[string]interface{})
	if panics["ok"] != false {
		t.Error("Expected panics check to fail after recent panic")
	}
	if panics["count"].(float64) != 1 {
		t.Errorf("Expected panic count=1, got %v", panics["count"])
	}
}

func TestLiveEndpointStaleHeartbeat(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)

	// Set heartbeat to 120 seconds ago (older than 60s threshold)
	server.liveness.lastHeartbeat.Store(time.Now().Unix() - 120)

	req := httptest.NewRequest(http.MethodGet, "/live", nil)
	w := httptest.NewRecorder()

	server.handleLive(w, req)

	// Should return 503 with stale heartbeat
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("Expected status 503 with stale heartbeat, got %d", w.Code)
	}

	var response map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&response); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	if response["alive"] != false {
		t.Errorf("Expected alive=false with stale heartbeat, got %v", response["alive"])
	}
}

func TestHeartbeatMethod(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)

	// Set heartbeat to old value
	server.liveness.lastHeartbeat.Store(time.Now().Unix() - 120)

	// Call heartbeat
	server.Heartbeat()

	// Verify heartbeat is fresh
	age := time.Now().Unix() - server.liveness.lastHeartbeat.Load()
	if age > 2 {
		t.Errorf("Expected fresh heartbeat, got age=%d seconds", age)
	}
}

func TestRecordPanicMethod(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)

	// Initial state
	if server.liveness.panicCount.Load() != 0 {
		t.Error("Expected initial panic count of 0")
	}

	// Record multiple panics
	server.RecordPanic()
	server.RecordPanic()
	server.RecordPanic()

	if server.liveness.panicCount.Load() != 3 {
		t.Errorf("Expected panic count=3, got %d", server.liveness.panicCount.Load())
	}

	// Verify last panic time is recent
	age := time.Now().Unix() - server.liveness.lastPanicTime.Load()
	if age > 2 {
		t.Errorf("Expected recent last panic time, got age=%d seconds", age)
	}
}

func TestRegisterReadinessChecker(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)

	if len(server.readinessCheckers) != 0 {
		t.Error("Expected empty readiness checkers initially")
	}

	checker1 := &mockReadinessChecker{name: "checker1", ready: true}
	checker2 := &mockReadinessChecker{name: "checker2", ready: false}

	server.RegisterReadinessChecker(checker1)
	server.RegisterReadinessChecker(checker2)

	if len(server.readinessCheckers) != 2 {
		t.Errorf("Expected 2 readiness checkers, got %d", len(server.readinessCheckers))
	}
}

func TestStatusEndpoint(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)
	server.SetVersion("v2.259.1-29-g35450fea")

	req := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
	w := httptest.NewRecorder()

	server.handleStatus(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("Expected status 200, got %d", w.Code)
	}

	var response map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&response); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	// GH-4864: real running version, not the hardcoded "0.1.0" placeholder.
	if response["version"] != "v2.259.1-29-g35450fea" {
		t.Errorf("Expected version 'v2.259.1-29-g35450fea', got '%v'", response["version"])
	}
	if _, ok := response["adapters"]; ok {
		t.Error("Expected no 'adapters' key when no AdapterHealthSource is wired")
	}
}

// TestSetVersion_PropagatesToMetricsSourceSetBeforeOrAfter verifies GH-4864's
// pilot_build_info gauge picks up the version/commit regardless of whether
// SetVersion or SetMetricsSource is called first — production call sites
// don't guarantee an order (SetMetricsSource is conditional on autopilot
// controllers existing).
func TestSetVersion_PropagatesToMetricsSourceSetBeforeOrAfter(t *testing.T) {
	newMetricsSource := func() *mockMetricsSource {
		return &mockMetricsSource{
			snapshot: autopilot.MetricsSnapshot{
				IssuesProcessed:  make(map[string]int64),
				APIErrors:        make(map[string]int64),
				LabelCleanups:    make(map[string]int64),
				ActivePRsByStage: make(map[autopilot.PRStage]int),
			},
		}
	}

	t.Run("SetVersion before SetMetricsSource", func(t *testing.T) {
		server := NewServer(&Config{Host: "127.0.0.1", Port: 9090})
		server.SetVersion("v2.259.1-29-g35450fea")
		server.SetMetricsSource(newMetricsSource())

		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		w := httptest.NewRecorder()
		server.handleMetrics(w, req)

		body := w.Body.String()
		if !strings.Contains(body, `pilot_build_info{version="v2.259.1-29-g35450fea",commit="35450fea"} 1`) {
			t.Errorf("expected pilot_build_info with version+commit labels, got body:\n%s", body)
		}
	})

	t.Run("SetVersion after SetMetricsSource", func(t *testing.T) {
		server := NewServer(&Config{Host: "127.0.0.1", Port: 9090})
		server.SetMetricsSource(newMetricsSource())
		server.SetVersion("v2.259.1-29-g35450fea")

		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		w := httptest.NewRecorder()
		server.handleMetrics(w, req)

		body := w.Body.String()
		if !strings.Contains(body, `pilot_build_info{version="v2.259.1-29-g35450fea",commit="35450fea"} 1`) {
			t.Errorf("expected pilot_build_info with version+commit labels, got body:\n%s", body)
		}
	})
}

// mockAdapterHealthSource implements AdapterHealthSource for tests.
type mockAdapterHealthSource struct {
	statuses []AdapterHealthStatus
}

func (m *mockAdapterHealthSource) AdapterHealthSnapshot() []AdapterHealthStatus {
	return m.statuses
}

func TestStatusEndpoint_IncludesAdapterHealth(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)
	server.SetAdapterHealthSource(&mockAdapterHealthSource{
		statuses: []AdapterHealthStatus{
			{Name: "discord", Healthy: false, Disabled: true, LastError: "nil-conn deref", RestartCount: 5},
			{Name: "github", Healthy: true},
		},
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/status", nil)
	w := httptest.NewRecorder()
	server.handleStatus(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("Expected status 200, got %d", w.Code)
	}

	var response struct {
		Adapters []AdapterHealthStatus `json:"adapters"`
	}
	if err := json.NewDecoder(w.Body).Decode(&response); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	if len(response.Adapters) != 2 {
		t.Fatalf("Expected 2 adapter statuses, got %d", len(response.Adapters))
	}
	if response.Adapters[0].Name != "discord" || !response.Adapters[0].Disabled || response.Adapters[0].LastError != "nil-conn deref" {
		t.Errorf("Unexpected discord status: %+v", response.Adapters[0])
	}
	if response.Adapters[1].Name != "github" || !response.Adapters[1].Healthy {
		t.Errorf("Unexpected github status: %+v", response.Adapters[1])
	}
}

// mockAdmissionSource implements AdmissionStatusSource for tests.
type mockAdmissionSource struct{ status executor.AdmissionStatus }

func (m *mockAdmissionSource) AdmissionStatus() executor.AdmissionStatus { return m.status }

// TestStatusEndpoint_AdmissionPause covers GH-5862: /api/v1/status reports the
// admission pause, its owners and the usage-limit resume time, and clears them
// after resume.
func TestStatusEndpoint_AdmissionPause(t *testing.T) {
	server := NewServer(&Config{Host: "127.0.0.1", Port: 9090})
	src := &mockAdmissionSource{}
	server.SetAdmissionStatusSource(src)

	type admissionResp struct {
		Paused    bool       `json:"admission_paused"`
		Owners    []string   `json:"admission_pause_owners"`
		ResumesAt *time.Time `json:"admission_resumes_at"`
	}
	get := func(t *testing.T) admissionResp {
		t.Helper()
		w := httptest.NewRecorder()
		server.handleStatus(w, httptest.NewRequest(http.MethodGet, "/api/v1/status", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("status = %d", w.Code)
		}
		var r admissionResp
		if err := json.NewDecoder(w.Body).Decode(&r); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return r
	}

	resumeAt := time.Date(2026, 10, 26, 14, 5, 0, 0, time.UTC)
	src.status = executor.AdmissionStatus{
		Paused:              true,
		Owners:              []string{executor.AdmissionPauseOwnerUsageLimit},
		UsageLimitResumesAt: resumeAt,
	}
	r := get(t)
	if !r.Paused || len(r.Owners) != 1 || r.Owners[0] != "usage-limit" {
		t.Fatalf("paused response = %+v", r)
	}
	if r.ResumesAt == nil || !r.ResumesAt.Equal(resumeAt) {
		t.Fatalf("admission_resumes_at = %v, want %v", r.ResumesAt, resumeAt)
	}

	src.status = executor.AdmissionStatus{}
	r = get(t)
	if r.Paused || len(r.Owners) != 0 || r.ResumesAt != nil {
		t.Fatalf("resumed response = %+v, want cleared", r)
	}
}

// fakeRunsInProgressSource implements RunsInProgressSource for tests.
type fakeRunsInProgressSource struct{ n int }

func (f fakeRunsInProgressSource) RunsInProgress() int { return f.n }

// TestStatusEndpoint_RunsInProgress covers GH-7137: /api/v1/status has the
// key runs_in_progress in each answer, 0 with no source, also while the
// daemon starts and with the dashboard scope project.
func TestStatusEndpoint_RunsInProgress(t *testing.T) {
	tests := []struct {
		name        string
		source      RunsInProgressSource // nil = no source set
		ready       bool
		projectPath string // the dashboard scope project when not ""
		want        float64
	}{
		{name: "no source gives the key with 0", ready: true, want: 0},
		{name: "a source with 2 gives 2", source: fakeRunsInProgressSource{n: 2}, ready: true, want: 2},
		{name: "the key is in the answer while starting", source: fakeRunsInProgressSource{n: 2}, want: 2},
		{name: "the dashboard scope project gives the same value", source: fakeRunsInProgressSource{n: 2}, ready: true, projectPath: "/srv/projects/one", want: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := NewServer(&Config{Host: "127.0.0.1", Port: 9090})
			if tt.source != nil {
				server.SetRunsInProgressSource(tt.source)
			}
			if tt.ready {
				server.MarkReady()
			}
			if tt.projectPath != "" {
				server.SetDashboardProjectPath(tt.projectPath)
			}

			w := httptest.NewRecorder()
			server.handleStatus(w, httptest.NewRequest(http.MethodGet, "/api/v1/status", nil))
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d", w.Code)
			}
			var resp map[string]interface{}
			if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
				t.Fatalf("decode: %v", err)
			}
			got, ok := resp["runs_in_progress"]
			if !ok {
				t.Fatalf("no key runs_in_progress in %v", resp)
			}
			if got != tt.want {
				t.Fatalf("runs_in_progress = %v, want %v", got, tt.want)
			}
			if starting := resp["starting"]; starting != !tt.ready {
				t.Fatalf("starting = %v, want %v", starting, !tt.ready)
			}
		})
	}
}

func TestLinearWebhook(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)

	// Test invalid method
	req := httptest.NewRequest(http.MethodGet, "/webhooks/linear", nil)
	w := httptest.NewRecorder()
	server.handleLinearWebhook(w, req)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("Expected 405 for GET, got %d", w.Code)
	}

	// Test valid POST
	payload := `{"action": "create", "type": "Issue", "data": {}}`
	req = httptest.NewRequest(http.MethodPost, "/webhooks/linear", strings.NewReader(payload))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	server.handleLinearWebhook(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("Expected 200 for POST, got %d", w.Code)
	}

	// Test invalid JSON
	req = httptest.NewRequest(http.MethodPost, "/webhooks/linear", strings.NewReader("invalid"))
	w = httptest.NewRecorder()
	server.handleLinearWebhook(w, req)
	if w.Code != http.StatusBadRequest {
		t.Errorf("Expected 400 for invalid JSON, got %d", w.Code)
	}
}

func TestServerStartStop(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 19090} // Use different port for test
	server := NewServer(config)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- server.Start(ctx)
	}()

	// Wait for context cancellation
	<-ctx.Done()

	// Server should shutdown gracefully
	select {
	case err := <-errCh:
		if err != nil {
			t.Logf("Server returned: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Error("Server did not shut down in time")
	}
}

func TestRouter(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)

	router := server.Router()
	if router == nil {
		t.Error("Router() returned nil")
	}
}

func TestCheckOrigin(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)

	tests := []struct {
		name     string
		origin   string
		expected bool
	}{
		{
			name:     "empty origin (same-origin request)",
			origin:   "",
			expected: true,
		},
		{
			name:     "localhost HTTP",
			origin:   "http://localhost",
			expected: true,
		},
		{
			name:     "localhost with port HTTP",
			origin:   "http://localhost:3000",
			expected: true,
		},
		{
			name:     "localhost HTTPS",
			origin:   "https://localhost",
			expected: true,
		},
		{
			name:     "localhost with port HTTPS",
			origin:   "https://localhost:8080",
			expected: true,
		},
		{
			name:     "127.0.0.1 HTTP",
			origin:   "http://127.0.0.1",
			expected: true,
		},
		{
			name:     "127.0.0.1 with port HTTP",
			origin:   "http://127.0.0.1:9000",
			expected: true,
		},
		{
			name:     "127.0.0.1 HTTPS",
			origin:   "https://127.0.0.1",
			expected: true,
		},
		{
			name:     "127.0.0.1 with port HTTPS",
			origin:   "https://127.0.0.1:443",
			expected: true,
		},
		{
			name:     "external origin rejected",
			origin:   "https://example.com",
			expected: false,
		},
		{
			name:     "malicious site rejected",
			origin:   "https://evil-site.com",
			expected: false,
		},
		{
			name:     "HTTP external origin rejected",
			origin:   "http://attacker.com",
			expected: false,
		},
		{
			name:     "localhost subdomain rejected",
			origin:   "https://localhost.evil.com",
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/ws", nil)
			if tt.origin != "" {
				req.Header.Set("Origin", tt.origin)
			}

			result := server.upgrader.CheckOrigin(req)
			if result != tt.expected {
				t.Errorf("CheckOrigin(%q) = %v, want %v", tt.origin, result, tt.expected)
			}
		})
	}
}

func TestIsLocalhost(t *testing.T) {
	tests := []struct {
		name     string
		origin   string
		expected bool
	}{
		// Valid localhost origins
		{"http localhost", "http://localhost", true},
		{"http localhost with port", "http://localhost:3000", true},
		{"http localhost with standard port", "http://localhost:80", true},
		{"https localhost", "https://localhost", true},
		{"https localhost with port", "https://localhost:443", true},
		{"http 127.0.0.1", "http://127.0.0.1", true},
		{"http 127.0.0.1 with port", "http://127.0.0.1:8080", true},
		{"https 127.0.0.1", "https://127.0.0.1", true},
		{"https 127.0.0.1 with port", "https://127.0.0.1:9000", true},

		// Invalid/malicious origins
		{"localhost subdomain attack", "https://localhost.evil.com", false},
		{"localhost path attack", "http://localhostevil.com", false},
		{"127.0.0.1 subdomain attack", "https://127.0.0.1.evil.com", false},
		{"external https", "https://example.com", false},
		{"external http", "http://attacker.com", false},
		{"empty string", "", false},
		{"just localhost word", "localhost", false},
		{"localhost with path no protocol", "localhost:3000", false},
		{"file protocol", "file://localhost", false},
		{"ftp protocol", "ftp://localhost", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := isLocalhost(tt.origin)
			if result != tt.expected {
				t.Errorf("isLocalhost(%q) = %v, want %v", tt.origin, result, tt.expected)
			}
		})
	}
}

func TestHandleHealthTableDriven(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)

	tests := []struct {
		name           string
		method         string
		expectedStatus int
		checkBody      bool
	}{
		{
			name:           "GET request",
			method:         http.MethodGet,
			expectedStatus: http.StatusOK,
			checkBody:      true,
		},
		{
			name:           "POST request",
			method:         http.MethodPost,
			expectedStatus: http.StatusOK,
			checkBody:      true,
		},
		{
			name:           "HEAD request",
			method:         http.MethodHead,
			expectedStatus: http.StatusOK,
			checkBody:      false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, "/health", nil)
			w := httptest.NewRecorder()

			server.handleHealth(w, req)

			if w.Code != tt.expectedStatus {
				t.Errorf("Expected status %d, got %d", tt.expectedStatus, w.Code)
			}

			if w.Header().Get("Content-Type") != "application/json" {
				t.Error("Expected Content-Type application/json")
			}

			if tt.checkBody {
				var response map[string]string
				if err := json.NewDecoder(w.Body).Decode(&response); err != nil {
					t.Fatalf("Failed to decode response: %v", err)
				}
				if response["status"] != "healthy" {
					t.Errorf("Expected status 'healthy', got '%s'", response["status"])
				}
			}
		})
	}
}

func TestHandleStatusTableDriven(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)
	server.SetVersion("v2.259.1-29-g35450fea")

	tests := []struct {
		name           string
		method         string
		expectedStatus int
	}{
		{
			name:           "GET request",
			method:         http.MethodGet,
			expectedStatus: http.StatusOK,
		},
		{
			name:           "POST request",
			method:         http.MethodPost,
			expectedStatus: http.StatusOK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, "/api/v1/status", nil)
			w := httptest.NewRecorder()

			server.handleStatus(w, req)

			if w.Code != tt.expectedStatus {
				t.Errorf("Expected status %d, got %d", tt.expectedStatus, w.Code)
			}

			if w.Header().Get("Content-Type") != "application/json" {
				t.Error("Expected Content-Type application/json")
			}

			var response map[string]interface{}
			if err := json.NewDecoder(w.Body).Decode(&response); err != nil {
				t.Fatalf("Failed to decode response: %v", err)
			}

			if response["version"] != "v2.259.1-29-g35450fea" {
				t.Errorf("Expected version 'v2.259.1-29-g35450fea', got '%v'", response["version"])
			}

			if _, ok := response["running"]; !ok {
				t.Error("Response should include 'running' field")
			}

			if _, ok := response["sessions"]; !ok {
				t.Error("Response should include 'sessions' field")
			}
		})
	}
}

func TestHandleTasksTableDriven(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)

	tests := []struct {
		name           string
		method         string
		expectedStatus int
	}{
		{
			name:           "GET request returns empty tasks",
			method:         http.MethodGet,
			expectedStatus: http.StatusOK,
		},
		{
			name:           "POST request",
			method:         http.MethodPost,
			expectedStatus: http.StatusOK,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, "/api/v1/tasks", nil)
			w := httptest.NewRecorder()

			server.handleTasks(w, req)

			if w.Code != tt.expectedStatus {
				t.Errorf("Expected status %d, got %d", tt.expectedStatus, w.Code)
			}

			if w.Header().Get("Content-Type") != "application/json" {
				t.Error("Expected Content-Type application/json")
			}

			var response map[string]interface{}
			if err := json.NewDecoder(w.Body).Decode(&response); err != nil {
				t.Fatalf("Failed to decode response: %v", err)
			}

			tasks, ok := response["tasks"]
			if !ok {
				t.Error("Response should include 'tasks' field")
			}

			taskArray, ok := tasks.([]interface{})
			if !ok {
				t.Error("Tasks should be an array")
			}

			if len(taskArray) != 0 {
				t.Errorf("Expected empty tasks array, got %d items", len(taskArray))
			}
		})
	}
}

func TestGithubWebhookTableDriven(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)

	tests := []struct {
		name           string
		method         string
		payload        string
		eventType      string
		signature      string
		expectedStatus int
	}{
		{
			name:           "GET method not allowed",
			method:         http.MethodGet,
			payload:        "",
			eventType:      "",
			signature:      "",
			expectedStatus: http.StatusMethodNotAllowed,
		},
		{
			name:           "PUT method not allowed",
			method:         http.MethodPut,
			payload:        "",
			eventType:      "",
			signature:      "",
			expectedStatus: http.StatusMethodNotAllowed,
		},
		{
			name:           "DELETE method not allowed",
			method:         http.MethodDelete,
			payload:        "",
			eventType:      "",
			signature:      "",
			expectedStatus: http.StatusMethodNotAllowed,
		},
		{
			name:           "valid POST with issue event",
			method:         http.MethodPost,
			payload:        `{"action": "opened", "issue": {"number": 1}}`,
			eventType:      "issues",
			signature:      "sha256=abc123",
			expectedStatus: http.StatusOK,
		},
		{
			name:           "valid POST with push event",
			method:         http.MethodPost,
			payload:        `{"ref": "refs/heads/main", "commits": []}`,
			eventType:      "push",
			signature:      "",
			expectedStatus: http.StatusOK,
		},
		{
			name:           "valid POST with pull_request event",
			method:         http.MethodPost,
			payload:        `{"action": "opened", "pull_request": {"number": 42}}`,
			eventType:      "pull_request",
			signature:      "sha256=def456",
			expectedStatus: http.StatusOK,
		},
		{
			name:           "invalid JSON",
			method:         http.MethodPost,
			payload:        "not valid json",
			eventType:      "issues",
			signature:      "",
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "empty payload",
			method:         http.MethodPost,
			payload:        "",
			eventType:      "ping",
			signature:      "",
			expectedStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, "/webhooks/github", strings.NewReader(tt.payload))
			if tt.eventType != "" {
				req.Header.Set("X-GitHub-Event", tt.eventType)
			}
			if tt.signature != "" {
				req.Header.Set("X-Hub-Signature-256", tt.signature)
			}
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()

			server.handleGithubWebhook(w, req)

			if w.Code != tt.expectedStatus {
				t.Errorf("Expected status %d, got %d", tt.expectedStatus, w.Code)
			}
		})
	}
}

func TestJiraWebhookTableDriven(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)

	tests := []struct {
		name           string
		method         string
		payload        string
		signature      string
		expectedStatus int
	}{
		{
			name:           "GET method not allowed",
			method:         http.MethodGet,
			payload:        "",
			signature:      "",
			expectedStatus: http.StatusMethodNotAllowed,
		},
		{
			name:           "PUT method not allowed",
			method:         http.MethodPut,
			payload:        "",
			signature:      "",
			expectedStatus: http.StatusMethodNotAllowed,
		},
		{
			name:           "DELETE method not allowed",
			method:         http.MethodDelete,
			payload:        "",
			signature:      "",
			expectedStatus: http.StatusMethodNotAllowed,
		},
		{
			name:           "valid POST with issue_created event",
			method:         http.MethodPost,
			payload:        `{"webhookEvent": "jira:issue_created", "issue": {"key": "PROJ-123"}}`,
			signature:      "",
			expectedStatus: http.StatusOK,
		},
		{
			name:           "valid POST with issue_updated event",
			method:         http.MethodPost,
			payload:        `{"webhookEvent": "jira:issue_updated", "issue": {"key": "PROJ-456"}}`,
			signature:      "sha1=signature123",
			expectedStatus: http.StatusOK,
		},
		{
			name:           "valid POST with comment_created event",
			method:         http.MethodPost,
			payload:        `{"webhookEvent": "comment_created", "comment": {"body": "test"}}`,
			signature:      "",
			expectedStatus: http.StatusOK,
		},
		{
			name:           "invalid JSON",
			method:         http.MethodPost,
			payload:        "{invalid json",
			signature:      "",
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "empty payload",
			method:         http.MethodPost,
			payload:        "",
			signature:      "",
			expectedStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, "/webhooks/jira", strings.NewReader(tt.payload))
			if tt.signature != "" {
				req.Header.Set("X-Hub-Signature", tt.signature)
			}
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()

			server.handleJiraWebhook(w, req)

			if w.Code != tt.expectedStatus {
				t.Errorf("Expected status %d, got %d", tt.expectedStatus, w.Code)
			}
		})
	}
}

// TestJiraWebhookPreservesRawBody asserts the gateway buffers the exact request
// body into payload["_raw_body"] (TASK-333) so downstream body-HMAC verification
// runs over the bytes Jira signed, and that JSON still decodes from the buffer.
func TestJiraWebhookPreservesRawBody(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)

	var captured map[string]interface{}
	server.Router().RegisterWebhookHandler("jira", func(payload map[string]interface{}) {
		captured = payload
	})

	// Non-canonical formatting (whitespace + key order) that json.Marshal would
	// not reproduce — proves the raw bytes are preserved verbatim.
	rawBody := `{ "webhookEvent":  "jira:issue_created", "issue": {"key":"PROJ-9"} }`
	req := httptest.NewRequest(http.MethodPost, "/webhooks/jira", strings.NewReader(rawBody))
	req.Header.Set("X-Hub-Signature", "sha256=deadbeef")
	w := httptest.NewRecorder()

	server.handleJiraWebhook(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if captured == nil {
		t.Fatal("webhook was not routed to the registered handler")
	}
	if got := captured["_raw_body"]; got != rawBody {
		t.Errorf("_raw_body = %q, want exact request body %q", got, rawBody)
	}
	if got := captured["_signature"]; got != "sha256=deadbeef" {
		t.Errorf("_signature = %q, want propagated header", got)
	}
	// JSON still decoded from the buffered bytes.
	if got := captured["webhookEvent"]; got != "jira:issue_created" {
		t.Errorf("decoded webhookEvent = %q, want jira:issue_created", got)
	}
}

// TestAsanaWebhookPreservesRawBody asserts the gateway buffers the exact request
// body into payload["_raw_body"] (TASK-333) for body-HMAC verification, and that
// JSON still decodes from the buffer.
func TestAsanaWebhookPreservesRawBody(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)

	var captured map[string]interface{}
	server.Router().RegisterWebhookHandler("asana", func(payload map[string]interface{}) {
		captured = payload
	})

	rawBody := `{ "events":  [ {"action":"changed"} ] }`
	req := httptest.NewRequest(http.MethodPost, "/webhooks/asana", strings.NewReader(rawBody))
	req.Header.Set("X-Hook-Signature", "abc123")
	w := httptest.NewRecorder()

	server.handleAsanaWebhook(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if captured == nil {
		t.Fatal("webhook was not routed to the registered handler")
	}
	if got := captured["_raw_body"]; got != rawBody {
		t.Errorf("_raw_body = %q, want exact request body %q", got, rawBody)
	}
	if got := captured["_signature"]; got != "abc123" {
		t.Errorf("_signature = %q, want propagated header", got)
	}
	if _, ok := captured["events"]; !ok {
		t.Error("decoded payload missing 'events' — JSON did not decode from buffer")
	}
}

func TestLinearWebhookTableDriven(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)

	tests := []struct {
		name           string
		method         string
		payload        string
		expectedStatus int
	}{
		{
			name:           "GET method not allowed",
			method:         http.MethodGet,
			payload:        "",
			expectedStatus: http.StatusMethodNotAllowed,
		},
		{
			name:           "PUT method not allowed",
			method:         http.MethodPut,
			payload:        "",
			expectedStatus: http.StatusMethodNotAllowed,
		},
		{
			name:           "DELETE method not allowed",
			method:         http.MethodDelete,
			payload:        "",
			expectedStatus: http.StatusMethodNotAllowed,
		},
		{
			name:           "PATCH method not allowed",
			method:         http.MethodPatch,
			payload:        "",
			expectedStatus: http.StatusMethodNotAllowed,
		},
		{
			name:           "valid POST with issue create",
			method:         http.MethodPost,
			payload:        `{"action": "create", "type": "Issue", "data": {"id": "123"}}`,
			expectedStatus: http.StatusOK,
		},
		{
			name:           "valid POST with issue update",
			method:         http.MethodPost,
			payload:        `{"action": "update", "type": "Issue", "data": {"id": "123"}}`,
			expectedStatus: http.StatusOK,
		},
		{
			name:           "valid POST with comment create",
			method:         http.MethodPost,
			payload:        `{"action": "create", "type": "Comment", "data": {"body": "test"}}`,
			expectedStatus: http.StatusOK,
		},
		{
			name:           "invalid JSON",
			method:         http.MethodPost,
			payload:        "not json at all",
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "empty payload",
			method:         http.MethodPost,
			payload:        "",
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "malformed JSON",
			method:         http.MethodPost,
			payload:        `{"action": "create", "type":}`,
			expectedStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, "/webhooks/linear", strings.NewReader(tt.payload))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()

			server.handleLinearWebhook(w, req)

			if w.Code != tt.expectedStatus {
				t.Errorf("Expected status %d, got %d", tt.expectedStatus, w.Code)
			}
		})
	}
}

func TestServerStartAlreadyRunning(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 19091}
	server := NewServer(config)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	// Start server in background
	go func() {
		_ = server.Start(ctx)
	}()

	// Give it time to start
	time.Sleep(50 * time.Millisecond)

	// Try to start again - should fail
	ctx2, cancel2 := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel2()

	err := server.Start(ctx2)
	if err == nil {
		t.Error("Expected error when starting already running server")
	}
	if err != nil && !strings.Contains(err.Error(), "already running") {
		t.Errorf("Expected 'already running' error, got: %v", err)
	}
}

func TestServerShutdownNotRunning(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)

	// Shutdown without starting - should be no-op
	err := server.Shutdown()
	if err != nil {
		t.Errorf("Shutdown on non-running server should not error: %v", err)
	}
}

func TestNewServerWithAuth(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	authConfig := &AuthConfig{
		Type:  AuthTypeAPIToken,
		Token: "test-token",
	}

	server := NewServerWithAuth(config, authConfig)

	if server == nil {
		t.Fatal("NewServerWithAuth returned nil")
	}
	if server.auth == nil {
		t.Error("Server auth not initialized")
	}
	if server.config != config {
		t.Error("Server config not set correctly")
	}
}

func TestNewServerWithAuth_NilAuth(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}

	server := NewServerWithAuth(config, nil)

	if server == nil {
		t.Fatal("NewServerWithAuth returned nil")
	}
	if server.auth != nil {
		t.Error("Server auth should be nil when authConfig is nil")
	}
}

func TestAPIEndpointsRequireAuth(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 19092}
	authConfig := &AuthConfig{
		Type:  AuthTypeAPIToken,
		Token: "secret-api-token",
	}
	server := NewServerWithAuth(config, authConfig)

	// Start server
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	go func() {
		_ = server.Start(ctx)
	}()

	// Wait for server to start
	time.Sleep(100 * time.Millisecond)

	// Test endpoints
	tests := []struct {
		name           string
		endpoint       string
		authHeader     string
		expectedStatus int
	}{
		{
			name:           "status without auth returns 401",
			endpoint:       "/api/v1/status",
			authHeader:     "",
			expectedStatus: http.StatusUnauthorized,
		},
		{
			name:           "status with valid auth returns 200",
			endpoint:       "/api/v1/status",
			authHeader:     "Bearer secret-api-token",
			expectedStatus: http.StatusOK,
		},
		{
			name:           "tasks without auth returns 401",
			endpoint:       "/api/v1/tasks",
			authHeader:     "",
			expectedStatus: http.StatusUnauthorized,
		},
		{
			name:           "tasks with valid auth returns 200",
			endpoint:       "/api/v1/tasks",
			authHeader:     "Bearer secret-api-token",
			expectedStatus: http.StatusOK,
		},
		{
			name:           "health is public (no auth required)",
			endpoint:       "/health",
			authHeader:     "",
			expectedStatus: http.StatusOK,
		},
	}

	client := &http.Client{Timeout: 5 * time.Second}
	baseURL := "http://127.0.0.1:19092"

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, baseURL+tt.endpoint, nil)
			if err != nil {
				t.Fatalf("Failed to create request: %v", err)
			}
			if tt.authHeader != "" {
				req.Header.Set("Authorization", tt.authHeader)
			}

			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("Request failed: %v", err)
			}
			defer func() { _ = resp.Body.Close() }()

			if resp.StatusCode != tt.expectedStatus {
				t.Errorf("Status = %d, want %d", resp.StatusCode, tt.expectedStatus)
			}
		})
	}
}

func TestWebhooksDoNotRequireBearerAuth(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 19093}
	authConfig := &AuthConfig{
		Type:  AuthTypeAPIToken,
		Token: "secret-api-token",
	}
	server := NewServerWithAuth(config, authConfig)

	// Start server
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	go func() {
		_ = server.Start(ctx)
	}()

	// Wait for server to start
	time.Sleep(100 * time.Millisecond)

	// Webhooks should NOT require bearer auth (they use signature validation instead)
	webhooks := []string{
		"/webhooks/linear",
		"/webhooks/github",
		"/webhooks/jira",
		"/webhooks/asana",
	}

	client := &http.Client{Timeout: 5 * time.Second}
	baseURL := "http://127.0.0.1:19093"

	for _, endpoint := range webhooks {
		t.Run(endpoint, func(t *testing.T) {
			// Send valid JSON payload without bearer token
			payload := `{"action": "test", "type": "test"}`
			req, err := http.NewRequest(http.MethodPost, baseURL+endpoint, strings.NewReader(payload))
			if err != nil {
				t.Fatalf("Failed to create request: %v", err)
			}
			req.Header.Set("Content-Type", "application/json")

			resp, err := client.Do(req)
			if err != nil {
				t.Fatalf("Request failed: %v", err)
			}
			defer func() { _ = resp.Body.Close() }()

			// Should return 200 OK, not 401 Unauthorized
			if resp.StatusCode == http.StatusUnauthorized {
				t.Errorf("Webhook %s should not require bearer auth", endpoint)
			}
		})
	}
}

// mockAutopilotProvider is a test double for AutopilotProvider.
type mockAutopilotProvider struct {
	environment  string
	activePRs    []*AutopilotPRState
	failureCount int
	autoRelease  bool
}

func (m *mockAutopilotProvider) GetEnvironment() string            { return m.environment }
func (m *mockAutopilotProvider) GetActivePRs() []*AutopilotPRState { return m.activePRs }
func (m *mockAutopilotProvider) GetFailureCount() int              { return m.failureCount }
func (m *mockAutopilotProvider) IsAutoReleaseEnabled() bool        { return m.autoRelease }

func TestHandleAutopilotNoProvider(t *testing.T) {
	server := NewServer(&Config{Host: "127.0.0.1", Port: 9090})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/autopilot", nil)
	w := httptest.NewRecorder()

	server.handleAutopilot(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("Expected status 200, got %d", w.Code)
	}

	var response map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&response); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	if response["enabled"] != false {
		t.Errorf("Expected enabled=false without provider, got %v", response["enabled"])
	}
	if response["environment"] != "" {
		t.Errorf("Expected empty environment, got %v", response["environment"])
	}
	prs, ok := response["activePRs"].([]interface{})
	if !ok {
		t.Fatal("activePRs should be an array")
	}
	if len(prs) != 0 {
		t.Errorf("Expected empty activePRs, got %d", len(prs))
	}
}

func TestHandleAutopilotWithProvider(t *testing.T) {
	server := NewServer(&Config{Host: "127.0.0.1", Port: 9090})
	server.SetAutopilotProvider(&mockAutopilotProvider{
		environment:  "stage",
		failureCount: 2,
		autoRelease:  true,
		activePRs: []*AutopilotPRState{
			{
				PRNumber:   42,
				PRURL:      "https://github.com/test/repo/pull/42",
				Stage:      "waiting_ci",
				CIStatus:   "pending",
				BranchName: "pilot/GH-100",
			},
			{
				PRNumber:   43,
				PRURL:      "https://github.com/test/repo/pull/43",
				Stage:      "merging",
				CIStatus:   "success",
				Error:      "",
				BranchName: "pilot/GH-101",
			},
		},
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/autopilot", nil)
	w := httptest.NewRecorder()

	server.handleAutopilot(w, req)

	if w.Code != http.StatusOK {
		t.Errorf("Expected status 200, got %d", w.Code)
	}
	if w.Header().Get("Content-Type") != "application/json" {
		t.Error("Expected Content-Type application/json")
	}

	var response map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&response); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	if response["enabled"] != true {
		t.Errorf("Expected enabled=true, got %v", response["enabled"])
	}
	if response["environment"] != "stage" {
		t.Errorf("Expected environment=stage, got %v", response["environment"])
	}
	if response["autoRelease"] != true {
		t.Errorf("Expected autoRelease=true, got %v", response["autoRelease"])
	}
	if response["failureCount"] != float64(2) {
		t.Errorf("Expected failureCount=2, got %v", response["failureCount"])
	}

	prs, ok := response["activePRs"].([]interface{})
	if !ok {
		t.Fatal("activePRs should be an array")
	}
	if len(prs) != 2 {
		t.Fatalf("Expected 2 active PRs, got %d", len(prs))
	}

	pr0 := prs[0].(map[string]interface{})
	if pr0["number"] != float64(42) {
		t.Errorf("Expected PR number=42, got %v", pr0["number"])
	}
	if pr0["stage"] != "waiting_ci" {
		t.Errorf("Expected stage=waiting_ci, got %v", pr0["stage"])
	}
	if pr0["branchName"] != "pilot/GH-100" {
		t.Errorf("Expected branchName=pilot/GH-100, got %v", pr0["branchName"])
	}
}

func TestHandleAutopilotEmptyPRs(t *testing.T) {
	server := NewServer(&Config{Host: "127.0.0.1", Port: 9090})
	server.SetAutopilotProvider(&mockAutopilotProvider{
		environment:  "dev",
		failureCount: 0,
		autoRelease:  false,
		activePRs:    []*AutopilotPRState{},
	})

	req := httptest.NewRequest(http.MethodGet, "/api/v1/autopilot", nil)
	w := httptest.NewRecorder()

	server.handleAutopilot(w, req)

	var response map[string]interface{}
	if err := json.NewDecoder(w.Body).Decode(&response); err != nil {
		t.Fatalf("Failed to decode response: %v", err)
	}

	if response["enabled"] != true {
		t.Errorf("Expected enabled=true, got %v", response["enabled"])
	}
	prs := response["activePRs"].([]interface{})
	if len(prs) != 0 {
		t.Errorf("Expected 0 active PRs, got %d", len(prs))
	}
}

func TestSetAutopilotProvider(t *testing.T) {
	server := NewServer(&Config{Host: "127.0.0.1", Port: 9090})

	if server.autopilotProvider != nil {
		t.Error("Expected nil autopilot provider initially")
	}

	provider := &mockAutopilotProvider{environment: "prod"}
	server.SetAutopilotProvider(provider)

	if server.autopilotProvider == nil {
		t.Error("Expected autopilot provider to be set")
	}
}

func TestAsanaWebhookTableDriven(t *testing.T) {
	config := &Config{Host: "127.0.0.1", Port: 9090}
	server := NewServer(config)

	tests := []struct {
		name           string
		method         string
		payload        string
		hookSecret     string
		signature      string
		expectedStatus int
		expectedHeader string
	}{
		{
			name:           "handshake returns X-Hook-Secret",
			method:         http.MethodPost,
			payload:        "",
			hookSecret:     "asana-webhook-secret-123",
			signature:      "",
			expectedStatus: http.StatusOK,
			expectedHeader: "asana-webhook-secret-123",
		},
		{
			name:           "GET method not allowed",
			method:         http.MethodGet,
			payload:        "",
			hookSecret:     "",
			signature:      "",
			expectedStatus: http.StatusMethodNotAllowed,
		},
		{
			name:           "PUT method not allowed",
			method:         http.MethodPut,
			payload:        "",
			hookSecret:     "",
			signature:      "",
			expectedStatus: http.StatusMethodNotAllowed,
		},
		{
			name:           "DELETE method not allowed",
			method:         http.MethodDelete,
			payload:        "",
			hookSecret:     "",
			signature:      "",
			expectedStatus: http.StatusMethodNotAllowed,
		},
		{
			name:           "valid POST with task event",
			method:         http.MethodPost,
			payload:        `{"events": [{"action": "added", "resource": {"gid": "123", "resource_type": "task"}}]}`,
			hookSecret:     "",
			signature:      "sha256=abc123",
			expectedStatus: http.StatusOK,
		},
		{
			name:           "valid POST with task changed event",
			method:         http.MethodPost,
			payload:        `{"events": [{"action": "changed", "resource": {"gid": "456", "resource_type": "task"}}]}`,
			hookSecret:     "",
			signature:      "",
			expectedStatus: http.StatusOK,
		},
		{
			name:           "invalid JSON",
			method:         http.MethodPost,
			payload:        "not valid json",
			hookSecret:     "",
			signature:      "",
			expectedStatus: http.StatusBadRequest,
		},
		{
			name:           "empty payload",
			method:         http.MethodPost,
			payload:        "",
			hookSecret:     "",
			signature:      "",
			expectedStatus: http.StatusBadRequest,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(tt.method, "/webhooks/asana", strings.NewReader(tt.payload))
			if tt.hookSecret != "" {
				req.Header.Set("X-Hook-Secret", tt.hookSecret)
			}
			if tt.signature != "" {
				req.Header.Set("X-Hook-Signature", tt.signature)
			}
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()

			server.handleAsanaWebhook(w, req)

			if w.Code != tt.expectedStatus {
				t.Errorf("Expected status %d, got %d", tt.expectedStatus, w.Code)
			}

			if tt.expectedHeader != "" {
				if got := w.Header().Get("X-Hook-Secret"); got != tt.expectedHeader {
					t.Errorf("Expected X-Hook-Secret header %q, got %q", tt.expectedHeader, got)
				}
			}
		})
	}
}
