package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/qf-studio/pilot/internal/executor"
)

const (
	controlAdmissionPausePath  = controlPrefix + "admission/pause"
	controlAdmissionResumePath = controlPrefix + "admission/resume"
)

// fakeAdmissionControl is an admission source that records the owner of
// each call and keeps the owners in a set, as the dispatcher does.
type fakeAdmissionControl struct {
	mu     sync.Mutex
	owners map[string]bool
	calls  []string
}

func (f *fakeAdmissionControl) PauseAdmissionFor(owner string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.owners == nil {
		f.owners = map[string]bool{}
	}
	f.owners[owner] = true
	f.calls = append(f.calls, "pause:"+owner)
}

func (f *fakeAdmissionControl) ResumeAdmissionFor(owner string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.owners, owner)
	f.calls = append(f.calls, "resume:"+owner)
}

func (f *fakeAdmissionControl) AdmissionStatus() executor.AdmissionStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	var owners []string
	for _, o := range []string{executor.AdmissionPauseOwnerOperator, executor.AdmissionPauseOwnerUsageLimit, "evil"} {
		if f.owners[o] {
			owners = append(owners, o)
		}
	}
	return executor.AdmissionStatus{Paused: len(f.owners) > 0, Owners: owners}
}

// admissionSources is what a test gateway gets from the start code.
type admissionSources interface {
	AdmissionStatusSource
	AdmissionControlSource
}

// newControlAdmissionGateway serves a gateway with the control token and,
// when src is not nil, src as the admission status and control source, as
// both start sites set them.
func newControlAdmissionGateway(t *testing.T, src admissionSources) *httptest.Server {
	t.Helper()
	s := NewServerWithAuth(&Config{Host: "127.0.0.1", Port: 0}, &AuthConfig{Type: AuthTypeAPIToken, Token: controlTestReadToken})
	s.SetControlToken(controlTestControlToken, "")
	if src != nil {
		s.SetAdmissionStatusSource(src)
		s.SetAdmissionControlSource(src)
	}
	srv := httptest.NewServer(s.newMux())
	t.Cleanup(srv.Close)
	return srv
}

// controlAdmissionCall posts to an admission route with the control token.
func controlAdmissionCall(t *testing.T, srv *httptest.Server, path string, body io.Reader) (int, string) {
	t.Helper()
	return controlDo(t, http.MethodPost, srv.URL+path, body, map[string]string{
		"Authorization":    "Bearer " + controlTestControlToken,
		controlActorHeader: "alice",
	})
}

// decodeControlAdmission decodes the answer of an admission route.
func decodeControlAdmission(t *testing.T, body string) controlAdmissionResponse {
	t.Helper()
	var got controlAdmissionResponse
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("answer %q is not JSON: %v", body, err)
	}
	return got
}

// TestControlAdmissionPauseResume runs the routes against a real dispatcher:
// a pause, a second pause with no change, then a resume.
func TestControlAdmissionPauseResume(t *testing.T) {
	d := executor.NewDispatcher(nil, nil, nil)
	srv := newControlAdmissionGateway(t, d)

	steps := []struct {
		name       string
		path       string
		wantPaused bool
		wantOwners []string
		wantText   string
	}{
		{name: "pause", path: controlAdmissionPausePath, wantPaused: true, wantOwners: []string{"operator"}},
		{name: "second pause changes nothing", path: controlAdmissionPausePath, wantPaused: true, wantOwners: []string{"operator"}},
		{name: "resume", path: controlAdmissionResumePath, wantPaused: false, wantOwners: []string{}, wantText: `"owners":[]`},
		{name: "resume with no pause", path: controlAdmissionResumePath, wantPaused: false, wantOwners: []string{}, wantText: `"owners":[]`},
	}
	for _, st := range steps {
		code, body := controlAdmissionCall(t, srv, st.path, nil)
		if code != http.StatusOK {
			t.Fatalf("%s: POST %s = %d (%q), want 200", st.name, st.path, code, body)
		}
		got := decodeControlAdmission(t, body)
		if got.Paused != st.wantPaused || !reflect.DeepEqual(got.Owners, st.wantOwners) {
			t.Fatalf("%s: answer = %+v, want paused %v owners %v", st.name, got, st.wantPaused, st.wantOwners)
		}
		if st.wantText != "" && !strings.Contains(body, st.wantText) {
			t.Fatalf("%s: answer %q has no %s", st.name, body, st.wantText)
		}
		adm := d.AdmissionStatus()
		if adm.Paused != st.wantPaused {
			t.Fatalf("%s: dispatcher paused = %v, want %v", st.name, adm.Paused, st.wantPaused)
		}
	}
}

// TestControlAdmissionOtherOwner: a pause of the usage-limit owner is in
// place. The operator routes add and remove only the operator owner.
func TestControlAdmissionOtherOwner(t *testing.T) {
	d := executor.NewDispatcher(nil, nil, nil)
	d.PauseAdmissionFor(executor.AdmissionPauseOwnerUsageLimit)
	srv := newControlAdmissionGateway(t, d)

	steps := []struct {
		name       string
		path       string
		wantOwners []string
	}{
		{name: "operator pause adds a second owner", path: controlAdmissionPausePath, wantOwners: []string{"operator", "usage-limit"}},
		{name: "operator resume leaves the usage-limit owner", path: controlAdmissionResumePath, wantOwners: []string{"usage-limit"}},
		{name: "second operator resume leaves the usage-limit owner", path: controlAdmissionResumePath, wantOwners: []string{"usage-limit"}},
	}
	for _, st := range steps {
		code, body := controlAdmissionCall(t, srv, st.path, nil)
		if code != http.StatusOK {
			t.Fatalf("%s: POST %s = %d (%q), want 200", st.name, st.path, code, body)
		}
		got := decodeControlAdmission(t, body)
		if !got.Paused || !reflect.DeepEqual(got.Owners, st.wantOwners) {
			t.Fatalf("%s: answer = %+v, want paused true owners %v", st.name, got, st.wantOwners)
		}
	}
	if adm := d.AdmissionStatus(); !adm.Paused || !reflect.DeepEqual(adm.Owners, []string{"usage-limit"}) {
		t.Fatalf("dispatcher after the routes = %+v, want paused by usage-limit only", adm)
	}
}

// TestControlAdmissionOwnerFromBody: an owner in the request body never
// changes the owner of the call.
func TestControlAdmissionOwnerFromBody(t *testing.T) {
	cases := []struct {
		name string
		path string
		body string
		want string
	}{
		{name: "pause with owner evil", path: controlAdmissionPausePath, body: `{"owner":"evil"}`, want: "pause:operator"},
		{name: "pause with owner usage-limit", path: controlAdmissionPausePath, body: `{"owner":"usage-limit"}`, want: "pause:operator"},
		{name: "resume with owner usage-limit", path: controlAdmissionResumePath, body: `{"owner":"usage-limit"}`, want: "resume:operator"},
		{name: "resume with owner in a query and the body", path: controlAdmissionResumePath + "?owner=usage-limit", body: `{"owner":"usage-limit"}`, want: "resume:operator"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeAdmissionControl{}
			f.PauseAdmissionFor(executor.AdmissionPauseOwnerUsageLimit)
			f.calls = nil
			srv := newControlAdmissionGateway(t, f)

			code, body := controlAdmissionCall(t, srv, tc.path, strings.NewReader(tc.body))
			if code != http.StatusOK {
				t.Fatalf("POST %s = %d (%q), want 200", tc.path, code, body)
			}
			if !reflect.DeepEqual(f.calls, []string{tc.want}) {
				t.Fatalf("source calls = %v, want [%s]", f.calls, tc.want)
			}
			got := decodeControlAdmission(t, body)
			if !got.Paused {
				t.Fatalf("answer = %+v: the usage-limit pause is gone", got)
			}
			for _, o := range got.Owners {
				if o == "evil" {
					t.Fatalf("answer = %+v: the owner of the body was used", got)
				}
			}
		})
	}
}

// TestControlAdmissionNoSource: a daemon with no dispatcher answers 503.
func TestControlAdmissionNoSource(t *testing.T) {
	readLog := captureControlLog(t)
	srv := newControlAdmissionGateway(t, nil)

	cases := []struct {
		name   string
		path   string
		action string
	}{
		{name: "pause", path: controlAdmissionPausePath, action: "admission_pause"},
		{name: "resume", path: controlAdmissionResumePath, action: "admission_resume"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := len(controlAuditLines(readLog()))
			code, body := controlAdmissionCall(t, srv, tc.path, nil)
			if code != http.StatusServiceUnavailable {
				t.Fatalf("POST %s = %d (%q), want 503", tc.path, code, body)
			}
			if strings.TrimSpace(body) != "admission control not available" {
				t.Fatalf("POST %s body = %q, want admission control not available", tc.path, body)
			}
			lines := controlAuditLines(readLog())[before:]
			if len(lines) != 1 || !strings.Contains(lines[0], "action="+tc.action) || !strings.Contains(lines[0], `outcome="503 unavailable"`) {
				t.Fatalf("audit lines = %q, want one %s line with 503", lines, tc.action)
			}
		})
	}
}

// TestControlAdmissionAuditLine: each call writes one audit line with its
// action and the target operator; only the start of a pause writes the Warn
// line.
func TestControlAdmissionAuditLine(t *testing.T) {
	readLog := captureControlLog(t)
	srv := newControlAdmissionGateway(t, executor.NewDispatcher(nil, nil, nil))
	const warn = "admission paused by the operator: the pause stays until a resume call, a crash or a hand restart of the daemon; the self-upgrade waits while it is in force"

	steps := []struct {
		name     string
		path     string
		header   map[string]string
		want     int
		wantPart []string
		wantWarn int
	}{
		{
			name:     "pause",
			path:     controlAdmissionPausePath,
			want:     http.StatusOK,
			wantPart: []string{"action=admission_pause", "target=operator", "by=alice", `outcome="200 ok"`},
			wantWarn: 1,
		},
		{
			name:     "second pause",
			path:     controlAdmissionPausePath,
			want:     http.StatusOK,
			wantPart: []string{"action=admission_pause", "target=operator", `outcome="200 ok"`},
		},
		{
			name:     "resume",
			path:     controlAdmissionResumePath,
			want:     http.StatusOK,
			wantPart: []string{"action=admission_resume", "target=operator", "by=alice", `outcome="200 ok"`},
		},
		{
			name:     "pause after the resume",
			path:     controlAdmissionPausePath,
			want:     http.StatusOK,
			wantPart: []string{"action=admission_pause", "target=operator", `outcome="200 ok"`},
			wantWarn: 1,
		},
		{
			name:     "pause with the read token",
			path:     controlAdmissionPausePath,
			header:   map[string]string{"Authorization": "Bearer " + controlTestReadToken},
			want:     http.StatusUnauthorized,
			wantPart: []string{"action=refused", "target=" + controlAdmissionPausePath, `outcome="401 unauthorized"`},
		},
	}
	for _, st := range steps {
		t.Run(st.name, func(t *testing.T) {
			log := readLog()
			beforeAudit, beforeWarn := len(controlAuditLines(log)), strings.Count(log, warn)
			var code int
			var body string
			if st.header != nil {
				code, body = controlDo(t, http.MethodPost, srv.URL+st.path, nil, st.header)
			} else {
				code, body = controlAdmissionCall(t, srv, st.path, nil)
			}
			if code != st.want {
				t.Fatalf("POST %s = %d (%q), want %d", st.path, code, body, st.want)
			}
			log = readLog()
			lines := controlAuditLines(log)[beforeAudit:]
			if len(lines) != 1 {
				t.Fatalf("call wrote %d audit lines, want 1:\n%s", len(lines), strings.Join(lines, "\n"))
			}
			for _, p := range st.wantPart {
				if !strings.Contains(lines[0], p) {
					t.Errorf("audit line has no %q:\n%s", p, lines[0])
				}
			}
			if got := strings.Count(log, warn) - beforeWarn; got != st.wantWarn {
				t.Fatalf("call wrote %d Warn lines, want %d:\n%s", got, st.wantWarn, log)
			}
			if st.wantWarn > 0 && !strings.Contains(log, "level=WARN") {
				t.Fatalf("pause line is not a Warn line:\n%s", log)
			}
		})
	}
}
