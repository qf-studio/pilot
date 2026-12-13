package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"
)

// mockUpgradeSource implements UpgradeStatusSource for tests.
type mockUpgradeSource struct{ status UpgradeStatus }

func (m *mockUpgradeSource) UpgradeStatus() UpgradeStatus { return m.status }

// getStatusBody calls handleStatus and returns the raw JSON body.
func getStatusBody(t *testing.T, server *Server) string {
	t.Helper()
	w := httptest.NewRecorder()
	server.handleStatus(w, httptest.NewRequest(http.MethodGet, "/api/v1/status", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d", w.Code)
	}
	return w.Body.String()
}

// decodeUpgrade returns the "upgrade" object of a status body, as raw JSON and decoded.
func decodeUpgrade(t *testing.T, body string) (json.RawMessage, map[string]interface{}) {
	t.Helper()
	var resp map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	raw, ok := resp["upgrade"]
	if !ok {
		t.Fatalf("status body has no upgrade key: %s", body)
	}
	var up map[string]interface{}
	if err := json.Unmarshal(raw, &up); err != nil {
		t.Fatalf("decode upgrade: %v", err)
	}
	return raw, up
}

func TestStatusUpgrade_NoSourceIsOff(t *testing.T) {
	server := NewServer(&Config{Host: "127.0.0.1", Port: 9090})

	raw, _ := decodeUpgrade(t, getStatusBody(t, server))
	if got := string(raw); got != `{"state":"off"}` {
		t.Errorf("upgrade = %s, want exactly {\"state\":\"off\"}", got)
	}
}

func TestStatusUpgrade_WithSource(t *testing.T) {
	drainStart := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	maxWaitUntil := drainStart.Add(30*time.Minute + 6*time.Hour)

	tests := []struct {
		name          string
		status        UpgradeStatus
		wantState     string
		wantLatest    string
		wantBehind    float64
		wantDrain     string
		wantMaxWait   string
		wantBlockedBy []interface{}
		wantRawBlock  string // substring the raw JSON must hold
	}{
		{
			name:          "idle with no update",
			status:        UpgradeStatus{Phase: "idle", CurrentVersion: "v2.339.0", LatestVersion: "v2.339.0"},
			wantState:     "idle",
			wantLatest:    "v2.339.0",
			wantBlockedBy: []interface{}{},
			wantRawBlock:  `"blocked_by":[]`,
		},
		{
			name:          "idle before the first version check",
			status:        UpgradeStatus{Phase: "idle", CurrentVersion: "v2.339.0"},
			wantState:     "idle",
			wantLatest:    "",
			wantBlockedBy: []interface{}{},
			wantRawBlock:  `"blocked_by":[]`,
		},
		{
			name: "idle with an update is available",
			status: UpgradeStatus{Phase: "idle", CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0",
				UpdateAvailable: true, ReleasesBehind: 1},
			wantState:     "available",
			wantLatest:    "v2.340.0",
			wantBehind:    1,
			wantBlockedBy: []interface{}{},
			wantRawBlock:  `"blocked_by":[]`,
		},
		{
			name: "draining has the times and the ids",
			status: UpgradeStatus{Phase: "draining", CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0",
				UpdateAvailable: true, ReleasesBehind: 1, DrainStartedAt: drainStart, MaxWaitUntil: maxWaitUntil,
				BlockedBy: []string{"GH-1", "GH-2"}},
			wantState:     "draining",
			wantLatest:    "v2.340.0",
			wantBehind:    1,
			wantDrain:     "2026-12-13T09:00:00Z",
			wantMaxWait:   "2026-12-13T15:30:00Z",
			wantBlockedBy: []interface{}{"GH-1", "GH-2"},
			wantRawBlock:  `"blocked_by":["GH-1","GH-2"]`,
		},
		{
			name: "waiting has the times and the ids",
			status: UpgradeStatus{Phase: "waiting", CurrentVersion: "v2.339.0", LatestVersion: "v2.341.0",
				UpdateAvailable: true, ReleasesBehind: 2, DrainStartedAt: drainStart, MaxWaitUntil: maxWaitUntil,
				BlockedBy: []string{"GH-2"}},
			wantState:     "waiting",
			wantLatest:    "v2.341.0",
			wantBehind:    2,
			wantDrain:     "2026-12-13T09:00:00Z",
			wantMaxWait:   "2026-12-13T15:30:00Z",
			wantBlockedBy: []interface{}{"GH-2"},
			wantRawBlock:  `"blocked_by":["GH-2"]`,
		},
		{
			name: "installing is not available even with an update",
			status: UpgradeStatus{Phase: "installing", CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0",
				UpdateAvailable: true, ReleasesBehind: 1},
			wantState:     "installing",
			wantLatest:    "v2.340.0",
			wantBehind:    1,
			wantBlockedBy: []interface{}{},
			wantRawBlock:  `"blocked_by":[]`,
		},
		{
			name: "awaiting restart",
			status: UpgradeStatus{Phase: "awaiting_restart", CurrentVersion: "v2.339.0", LatestVersion: "v2.340.0",
				UpdateAvailable: true, ReleasesBehind: 1},
			wantState:     "awaiting_restart",
			wantLatest:    "v2.340.0",
			wantBehind:    1,
			wantBlockedBy: []interface{}{},
			wantRawBlock:  `"blocked_by":[]`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := NewServer(&Config{Host: "127.0.0.1", Port: 9090})
			server.SetUpgradeStatusSource(&mockUpgradeSource{status: tt.status})

			raw, up := decodeUpgrade(t, getStatusBody(t, server))

			want := map[string]interface{}{
				"state":            tt.wantState,
				"current_version":  "v2.339.0",
				"latest_version":   tt.wantLatest,
				"releases_behind":  tt.wantBehind,
				"drain_started_at": tt.wantDrain,
				"max_wait_until":   tt.wantMaxWait,
				"blocked_by":       tt.wantBlockedBy,
			}
			if !reflect.DeepEqual(up, want) {
				t.Errorf("upgrade = %v, want %v", up, want)
			}
			if !strings.Contains(string(raw), tt.wantRawBlock) {
				t.Errorf("upgrade JSON = %s, want it to hold %s", raw, tt.wantRawBlock)
			}
		})
	}
}

func TestStatusUpgrade_ExistingKeysUnchanged(t *testing.T) {
	keysAndValues := func(t *testing.T, server *Server) map[string]interface{} {
		t.Helper()
		var resp map[string]interface{}
		if err := json.Unmarshal([]byte(getStatusBody(t, server)), &resp); err != nil {
			t.Fatalf("decode: %v", err)
		}
		delete(resp, "upgrade")
		return resp
	}

	tests := []struct {
		name  string
		setup func(s *Server)
	}{
		{name: "bare server", setup: func(s *Server) {}},
		{name: "with adapters and admission", setup: func(s *Server) {
			s.SetAdapterHealthSource(&mockAdapterHealthSource{statuses: []AdapterHealthStatus{{Name: "github", Healthy: true}}})
			s.SetAdmissionStatusSource(&mockAdmissionSource{})
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			without := NewServer(&Config{Host: "127.0.0.1", Port: 9090})
			without.SetVersion("v2.339.0")
			tt.setup(without)

			with := NewServer(&Config{Host: "127.0.0.1", Port: 9090})
			with.SetVersion("v2.339.0")
			tt.setup(with)
			with.SetUpgradeStatusSource(&mockUpgradeSource{status: UpgradeStatus{
				Phase: "draining", CurrentVersion: "v2.339.0", BlockedBy: []string{"GH-1"},
			}})

			a, b := keysAndValues(t, without), keysAndValues(t, with)
			if !reflect.DeepEqual(a, b) {
				keys := func(m map[string]interface{}) []string {
					var ks []string
					for k := range m {
						ks = append(ks, k)
					}
					sort.Strings(ks)
					return ks
				}
				t.Errorf("status keys differ with an upgrade source:\nwithout: %v %v\nwith:    %v %v", keys(a), a, keys(b), b)
			}
		})
	}
}
