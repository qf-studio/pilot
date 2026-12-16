package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const controlUpgradePath = controlPrefix + "upgrade"

// fakeUpgradeRequest answers each request with want and counts the calls.
type fakeUpgradeRequest struct {
	mu    sync.Mutex
	want  UpgradeRequest
	calls int
}

func (f *fakeUpgradeRequest) RequestUpgrade() UpgradeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.want
}

func (f *fakeUpgradeRequest) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

// newControlUpgradeGateway serves a gateway with the control token, the
// version v2.339.0 and, when src is not nil, src as the upgrade source, as
// polling mode sets it.
func newControlUpgradeGateway(t *testing.T, src UpgradeRequestSource) *httptest.Server {
	t.Helper()
	s := NewServerWithAuth(&Config{Host: "127.0.0.1", Port: 0}, &AuthConfig{Type: AuthTypeAPIToken, Token: controlTestReadToken})
	s.SetControlToken(controlTestControlToken, "")
	s.SetVersion("v2.339.0")
	if src != nil {
		s.SetUpgradeRequestSource(src)
	}
	srv := httptest.NewServer(s.newMux())
	t.Cleanup(srv.Close)
	return srv
}

// controlUpgradeCall sends method to the upgrade route with the control token.
func controlUpgradeCall(t *testing.T, srv *httptest.Server, method string) (int, string) {
	t.Helper()
	return controlDo(t, method, srv.URL+controlUpgradePath, nil, map[string]string{
		"Authorization":    "Bearer " + controlTestControlToken,
		controlActorHeader: "alice",
	})
}

// TestControlUpgradeResults: each result word gives its status, its fields
// and one audit line with the action upgrade_start; no source gives 501.
func TestControlUpgradeResults(t *testing.T) {
	readLog := captureControlLog(t)

	tests := []struct {
		name       string
		source     *fakeUpgradeRequest // nil = no source (gateway mode)
		wantStatus int
		wantBody   controlUpgradeResponse
		wantAudit  []string
	}{
		{
			name:       "accepted",
			source:     &fakeUpgradeRequest{want: UpgradeRequest{Result: UpgradeRequestAccepted, CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0"}},
			wantStatus: http.StatusAccepted,
			wantBody:   controlUpgradeResponse{Result: "accepted", CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0"},
			wantAudit:  []string{"action=upgrade_start", "target=v2.340.0", "by=alice", `outcome="202 accepted"`},
		},
		{
			name:       "busy",
			source:     &fakeUpgradeRequest{want: UpgradeRequest{Result: UpgradeRequestBusy, CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0"}},
			wantStatus: http.StatusConflict,
			wantBody:   controlUpgradeResponse{Result: "busy", CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0"},
			wantAudit:  []string{"action=upgrade_start", "target=v2.340.0", `outcome="409 busy"`},
		},
		{
			name:       "no update",
			source:     &fakeUpgradeRequest{want: UpgradeRequest{Result: UpgradeRequestNoUpdate, CurrentVersion: "v2.340.0", LatestVersion: "v2.340.0"}},
			wantStatus: http.StatusConflict,
			wantBody:   controlUpgradeResponse{Result: "no_update", CurrentVersion: "v2.340.0", LatestVersion: "v2.340.0"},
			wantAudit:  []string{"action=upgrade_start", "target=v2.340.0", `outcome="409 no_update"`},
		},
		{
			name:       "operator pause",
			source:     &fakeUpgradeRequest{want: UpgradeRequest{Result: UpgradeRequestOperatorPause, CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0"}},
			wantStatus: http.StatusConflict,
			wantBody:   controlUpgradeResponse{Result: "operator_pause", CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0"},
			wantAudit:  []string{"action=upgrade_start", "target=v2.340.0", "by=alice", `outcome="409 operator_pause"`},
		},
		{
			// GH-7120: no result of a version check is not "no update".
			name:       "no version check",
			source:     &fakeUpgradeRequest{want: UpgradeRequest{Result: UpgradeRequestNoVersionCheck, CurrentVersion: "v2.339.0"}},
			wantStatus: http.StatusServiceUnavailable,
			wantBody:   controlUpgradeResponse{Result: "no_version_check", CurrentVersion: "v2.339.0", LatestVersion: ""},
			wantAudit:  []string{"action=upgrade_start", `target=""`, "by=alice", `outcome="503 no_version_check"`},
		},
		{
			// GH-7120: a Homebrew install has a source but no self-upgrade;
			// the answer is the 501 of a daemon with no source.
			name:       "not supported by the source",
			source:     &fakeUpgradeRequest{want: UpgradeRequest{Result: UpgradeRequestNotSupported, CurrentVersion: "v2.339.0"}},
			wantStatus: http.StatusNotImplemented,
			wantBody:   controlUpgradeResponse{Result: "not_supported", CurrentVersion: "v2.339.0", LatestVersion: ""},
			wantAudit:  []string{"action=upgrade_start", `target=""`, "by=alice", `outcome="501 not_supported"`},
		},
		{
			name:       "no source",
			wantStatus: http.StatusNotImplemented,
			wantBody:   controlUpgradeResponse{Result: "not_supported", CurrentVersion: "v2.339.0", LatestVersion: ""},
			wantAudit:  []string{"action=upgrade_start", `target=""`, "by=alice", `outcome="501 not_supported"`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var srv *httptest.Server
			if tt.source != nil {
				srv = newControlUpgradeGateway(t, tt.source)
			} else {
				srv = newControlUpgradeGateway(t, nil)
			}
			before := len(controlAuditLines(readLog()))

			code, body := controlUpgradeCall(t, srv, http.MethodPost)
			if code != tt.wantStatus {
				t.Fatalf("POST %s = %d (%q), want %d", controlUpgradePath, code, body, tt.wantStatus)
			}
			var got controlUpgradeResponse
			if err := json.Unmarshal([]byte(body), &got); err != nil {
				t.Fatalf("answer %q is not JSON: %v", body, err)
			}
			if got != tt.wantBody {
				t.Errorf("answer = %+v, want %+v", got, tt.wantBody)
			}
			for _, field := range []string{`"result":`, `"current_version":`, `"latest_version":`} {
				if !strings.Contains(body, field) {
					t.Errorf("answer %q has no field %s", body, field)
				}
			}
			if tt.source != nil && tt.source.callCount() != 1 {
				t.Errorf("source got %d request(s), want 1", tt.source.callCount())
			}

			lines := controlAuditLines(readLog())[before:]
			if len(lines) != 1 {
				t.Fatalf("call wrote %d audit lines, want 1:\n%s", len(lines), strings.Join(lines, "\n"))
			}
			for _, p := range tt.wantAudit {
				if !strings.Contains(lines[0], p) {
					t.Errorf("audit line has no %q:\n%s", p, lines[0])
				}
			}
		})
	}
}

// TestControlUpgradeMethod: only POST reaches the route; GET gives 405 and
// never asks the source.
func TestControlUpgradeMethod(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		wantStatus int
		wantCalls  int
	}{
		{name: "GET", method: http.MethodGet, wantStatus: http.StatusMethodNotAllowed},
		{name: "PUT", method: http.MethodPut, wantStatus: http.StatusMethodNotAllowed},
		{name: "POST", method: http.MethodPost, wantStatus: http.StatusAccepted, wantCalls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := &fakeUpgradeRequest{want: UpgradeRequest{Result: UpgradeRequestAccepted}}
			srv := newControlUpgradeGateway(t, src)
			code, body := controlUpgradeCall(t, srv, tt.method)
			if code != tt.wantStatus {
				t.Fatalf("%s %s = %d (%q), want %d", tt.method, controlUpgradePath, code, body, tt.wantStatus)
			}
			if got := src.callCount(); got != tt.wantCalls {
				t.Errorf("source got %d request(s), want %d", got, tt.wantCalls)
			}
		})
	}
}

// TestControlUpgradeAuth: the read token never starts an upgrade.
func TestControlUpgradeAuth(t *testing.T) {
	src := &fakeUpgradeRequest{want: UpgradeRequest{Result: UpgradeRequestAccepted}}
	srv := newControlUpgradeGateway(t, src)
	code, _ := controlDo(t, http.MethodPost, srv.URL+controlUpgradePath, nil, map[string]string{
		"Authorization": "Bearer " + controlTestReadToken,
	})
	if code != http.StatusUnauthorized {
		t.Fatalf("POST with the read token = %d, want 401", code)
	}
	if got := src.callCount(); got != 0 {
		t.Errorf("source got %d request(s), want 0", got)
	}
}
