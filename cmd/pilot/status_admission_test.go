package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAdmissionPauseLine(t *testing.T) {
	at := time.Date(2026, 10, 26, 14, 5, 0, 0, time.UTC)
	atText := at.Local().Format(time.RFC1123)
	paused := func(resumesAt *time.Time, owners ...string) admissionStatusBody {
		return admissionStatusBody{AdmissionPaused: true, AdmissionPauseOwners: owners, AdmissionResumesAt: resumesAt}
	}
	tests := []struct {
		name string
		st   admissionStatusBody
		want string // the whole line; "" means no line
	}{
		{"not paused", admissionStatusBody{}, ""},
		{"paused with no owner", paused(nil), ""},
		{"operator only", paused(nil, "operator"), "admission paused: operator, until a resume call"},
		{"usage limit only", paused(&at, "usage-limit"), "admission paused: usage limit, resumes at " + atText},
		{"usage limit and operator", paused(&at, "operator", "usage-limit"),
			"admission paused: usage limit (window ends at " + atText + ") and operator; a resume call is necessary for the operator pause"},
		{"usage limit and platform-breaker", paused(&at, "platform-breaker", "usage-limit"),
			"admission paused: usage limit (window ends at " + atText + ") and platform-breaker"},
		{"usage limit and two more owners", paused(&at, "operator", "platform-breaker", "usage-limit"),
			"admission paused: usage limit (window ends at " + atText + ") and operator, platform-breaker; a resume call is necessary for the operator pause"},
		{"operator and self-upgrade", paused(nil, "operator", "self-upgrade"),
			"admission paused: operator, self-upgrade; a resume call is necessary for the operator pause"},
		{"billing-key", paused(nil, "billing-key"), "admission paused: billing-key"},
		{"platform-breaker", paused(nil, "platform-breaker"), "admission paused: platform-breaker"},
		{"usage limit with no resume time and operator", paused(nil, "operator", "usage-limit"),
			"admission paused: operator, usage limit; a resume call is necessary for the operator pause"},
		{"usage limit with no resume time", paused(nil, "usage-limit"), "admission paused: usage limit"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := admissionPauseLine(tt.st); got != tt.want {
				t.Fatalf("line = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFetchAdmissionPauseLine(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"admission_paused":true,"admission_pause_owners":["usage-limit"],"admission_resumes_at":"2026-10-26T14:05:00Z"}`))
	}))
	defer srv.Close()

	if got := fetchAdmissionPauseLine(srv.URL, nil); !strings.HasPrefix(got, "admission paused: usage limit, resumes at ") {
		t.Fatalf("line = %q", got)
	}
	if got := fetchAdmissionPauseLine("http://127.0.0.1:1", nil); got != "" {
		t.Fatalf("unreachable daemon should print nothing, got %q", got)
	}
}

// TestPrintStatusDaemonLines_RunsInProgress covers GH-7137: pilot status
// prints the runs in progress for a body with the key, also with 0, and no
// line for the body of an older daemon without the key.
func TestPrintStatusDaemonLines_RunsInProgress(t *testing.T) {
	tests := []struct {
		name     string
		body     string
		wantLine string // "" means no line
	}{
		{"a body with the key", `{"runs_in_progress":2}`, "Runs in progress: 2"},
		{"a body with the key at 0", `{"runs_in_progress":0}`, "Runs in progress: 0"},
		{"a body without the key", `{"admission_paused":false}`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var st admissionStatusBody
			if err := json.Unmarshal([]byte(tt.body), &st); err != nil {
				t.Fatalf("decode: %v", err)
			}
			var buf bytes.Buffer
			printStatusDaemonLines(&buf, st)
			out := buf.String()
			if tt.wantLine == "" {
				if strings.Contains(out, "Runs in progress") {
					t.Fatalf("output = %q, want no runs line", out)
				}
				return
			}
			if !strings.Contains(out, tt.wantLine+"\n") {
				t.Fatalf("output = %q, want the line %q", out, tt.wantLine)
			}
		})
	}
}
