package gateway

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/executor"
)

// decodeStatus returns the decoded body of /api/v1/status.
func decodeStatus(t *testing.T, server *Server) map[string]interface{} {
	t.Helper()
	var resp map[string]interface{}
	if err := json.Unmarshal([]byte(getStatusBody(t, server)), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return resp
}

// TestStatusStartingUntilMarkReady covers GH-7092: a new server answers
// "starting": true; after MarkReady it answers "starting": false.
func TestStatusStartingUntilMarkReady(t *testing.T) {
	server := NewServer(&Config{Host: "127.0.0.1", Port: 9090})

	if got, ok := decodeStatus(t, server)["starting"]; !ok || got != true {
		t.Fatalf("starting before MarkReady = %v (present %v), want true", got, ok)
	}
	server.MarkReady()
	if got, ok := decodeStatus(t, server)["starting"]; !ok || got != false {
		t.Fatalf("starting after MarkReady = %v (present %v), want false", got, ok)
	}
	server.MarkReady()
	if got := decodeStatus(t, server)["starting"]; got != false {
		t.Fatalf("starting after a second MarkReady = %v, want false", got)
	}
}

// TestStatusStartingKeepsEachOtherKey covers GH-7092: for the same sources,
// each key of the answer but starting has the same value before and after
// MarkReady.
func TestStatusStartingKeepsEachOtherKey(t *testing.T) {
	tests := []struct {
		name  string
		setup func(s *Server)
	}{
		{"no sources", func(s *Server) {}},
		{"all sources", func(s *Server) {
			s.SetAdapterHealthSource(&mockAdapterHealthSource{statuses: []AdapterHealthStatus{{Name: "github", Healthy: true}}})
			s.SetAdmissionStatusSource(&mockAdmissionSource{status: executor.AdmissionStatus{
				Paused: true, Owners: []string{"usage-limit"},
				UsageLimitResumesAt: time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC),
			}})
			s.SetBillingOverrideSource(newMockBillingOverrideSource())
			s.SetUpgradeStatusSource(&mockUpgradeSource{status: UpgradeStatus{Phase: "idle", CurrentVersion: "v2.339.0"}})
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := NewServer(&Config{Host: "127.0.0.1", Port: 9090})
			server.SetVersion("v2.339.0")
			tt.setup(server)

			before := decodeStatus(t, server)
			server.MarkReady()
			after := decodeStatus(t, server)

			if before["starting"] != true || after["starting"] != false {
				t.Fatalf("starting = %v then %v, want true then false", before["starting"], after["starting"])
			}
			delete(before, "starting")
			delete(after, "starting")
			if !reflect.DeepEqual(before, after) {
				t.Fatalf("keys other than starting changed with MarkReady:\nbefore %v\nafter  %v", before, after)
			}
		})
	}
}
