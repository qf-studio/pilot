package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/executor/secretpatterns"
)

// daemonLogNow is the clock of the daemon log tests.
var daemonLogNow = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)

// logAt is the time= value of a line written ago before daemonLogNow.
func logAt(ago time.Duration) string {
	return daemonLogNow.Add(-ago).Format("2006-01-02T15:04:05.000Z07:00")
}

// writeDaemonLog writes lines into a daemon.log in a temporary directory.
func writeDaemonLog(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "daemon.log")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("write log: %v", err)
	}
	return path
}

func newDaemonLogServer(path string) *Server {
	s := NewServer(&Config{Host: "127.0.0.1", Port: 0})
	s.SetDaemonLogPath(path)
	s.nowFn = func() time.Time { return daemonLogNow }
	return s
}

// getDaemonLog calls the handler and decodes a 200 answer.
func getDaemonLog(t *testing.T, s *Server, method, query string) (int, string, daemonLogResponse) {
	t.Helper()
	target := "/api/v1/daemon-log"
	if query != "" {
		target += "?" + query
	}
	w := httptest.NewRecorder()
	s.handleDaemonLog(w, httptest.NewRequest(method, target, nil))
	var resp daemonLogResponse
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal: %v (body=%s)", err, w.Body.String())
		}
		if !strings.Contains(w.Body.String(), `"lines":[`) {
			t.Fatalf("lines is not a list: %s", w.Body.String())
		}
	}
	return w.Code, strings.TrimSpace(w.Body.String()), resp
}

// msgsOf returns the msg= value of each line, or the line itself when it has
// no msg= pair.
func msgsOf(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		i := strings.Index(l, "msg=")
		if i < 0 {
			out = append(out, l)
			continue
		}
		rest := l[i+4:]
		if j := strings.IndexByte(rest, ' '); j >= 0 {
			rest = rest[:j]
		}
		out = append(out, rest)
	}
	return out
}

func TestHandleDaemonLogFilters(t *testing.T) {
	path := writeDaemonLog(t,
		"time="+logAt(30*time.Minute)+" level=INFO msg=old component=poller",
		"time="+logAt(14*time.Minute)+" level=INFO msg=a component=poller task_id=GH-1",
		"time="+logAt(13*time.Minute)+` level=WARN msg="merge gate slow" component=autopilot task_id=GH-2`,
		"time="+logAt(12*time.Minute)+" level=ERROR msg=c component=auto task_id=GH-12",
		"time="+logAt(11*time.Minute)+` level=INFO msg="Upgrade Ready" component=upgrade`,
		"time="+logAt(10*time.Minute)+` level=ERROR msg=e component=dispatcher err="said \"no\" twice"`,
		"goroutine 1 [running]:",
		"time="+logAt(9*time.Minute)+" level=DEBUG msg=f component=poller",
	)
	s := newDaemonLogServer(path)

	tests := []struct {
		name          string
		query         string
		wantMsgs      []string
		wantTruncated bool
	}{
		{"no filter gives the last 15 minutes", "",
			[]string{"a", `"merge`, "c", `"Upgrade`, "e", "goroutine 1 [running]:", "f"}, false},
		{"since and until cut the range",
			"since=" + logAt(13*time.Minute) + "&until=" + logAt(11*time.Minute),
			[]string{`"merge`, "c", `"Upgrade`}, false},
		{"level warn gives warn and error", "level=WARN",
			[]string{`"merge`, "c", "e"}, false},
		{"level error drops the line without time", "level=error",
			[]string{"c", "e"}, false},
		{"component matches exactly", "component=auto", []string{"c"}, false},
		{"component autopilot", "component=autopilot", []string{`"merge`}, false},
		{"task matches exactly", "task=GH-1", []string{"a"}, false},
		{"contains in another letter case", "contains=upgrade+ready", []string{`"Upgrade`}, false},
		{"contains finds the line without time", "contains=GOROUTINE", []string{"goroutine 1 [running]:"}, false},
		{"limit 2 keeps the last two", "limit=2", []string{"goroutine 1 [running]:", "f"}, true},
		{"limit above 500 means 500", "limit=9000",
			[]string{"a", `"merge`, "c", `"Upgrade`, "e", "goroutine 1 [running]:", "f"}, false},
		{"quoted value with a space and escaped quotes parses", "contains=twice&component=dispatcher", []string{"e"}, false},
		{"no match", "component=nobody", []string{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, body, resp := getDaemonLog(t, s, http.MethodGet, tt.query)
			if status != http.StatusOK {
				t.Fatalf("status = %d (%s), want 200", status, body)
			}
			if got := msgsOf(resp.Lines); strings.Join(got, "|") != strings.Join(tt.wantMsgs, "|") {
				t.Errorf("msgs = %q\nwant   %q", got, tt.wantMsgs)
			}
			if resp.Truncated != tt.wantTruncated {
				t.Errorf("truncated = %v, want %v", resp.Truncated, tt.wantTruncated)
			}
		})
	}

	t.Run("from and to are the times of the first and last line", func(t *testing.T) {
		_, _, resp := getDaemonLog(t, s, http.MethodGet, "level=warn")
		if want := daemonLogNow.Add(-13 * time.Minute).Format(time.RFC3339Nano); resp.From != want {
			t.Errorf("from = %q, want %q", resp.From, want)
		}
		if want := daemonLogNow.Add(-10 * time.Minute).Format(time.RFC3339Nano); resp.To != want {
			t.Errorf("to = %q, want %q", resp.To, want)
		}
		_, _, empty := getDaemonLog(t, s, http.MethodGet, "component=nobody")
		if empty.From != "" || empty.To != "" {
			t.Errorf("empty answer from/to = %q/%q, want empty", empty.From, empty.To)
		}
	})
}

func TestHandleDaemonLogParsesQuotedValues(t *testing.T) {
	tests := []struct {
		name string
		line string
		want daemonLogRecord
	}{
		{"quoted message with component inside",
			"time=2026-12-10T11:50:00.000Z level=WARN msg=\"x component=fake\" component=poller task_id=GH-9",
			daemonLogRecord{time: daemonLogNow.Add(-10 * time.Minute), hasTime: true, level: 4, hasLevel: true, component: "poller", task: "GH-9"}},
		{"quoted component with a space",
			`time=2026-12-10T11:50:00.000Z level=INFO msg=m component="merge gate" task_id="GH \"7\""`,
			daemonLogRecord{time: daemonLogNow.Add(-10 * time.Minute), hasTime: true, hasLevel: true, component: "merge gate", task: `GH "7"`}},
		{"no time at the start", "panic: boom component=x", daemonLogRecord{}},
		{"time that does not parse", "time=yesterday level=INFO component=x", daemonLogRecord{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseDaemonLogLine([]byte(tt.line))
			if !got.time.Equal(tt.want.time) || got.hasTime != tt.want.hasTime || got.level != tt.want.level ||
				got.hasLevel != tt.want.hasLevel || got.component != tt.want.component || got.task != tt.want.task {
				t.Errorf("parse = %+v\nwant    %+v", got, tt.want)
			}
		})
	}
}

func TestHandleDaemonLogBadRequests(t *testing.T) {
	s := newDaemonLogServer(writeDaemonLog(t, "time="+logAt(time.Minute)+" level=INFO msg=a"))
	tests := []struct {
		name     string
		method   string
		query    string
		wantCode int
		wantBody string
	}{
		{"limit 0", http.MethodGet, "limit=0", http.StatusBadRequest, "malformed limit"},
		{"limit x", http.MethodGet, "limit=x", http.StatusBadRequest, "malformed limit"},
		{"bad since", http.MethodGet, "since=yesterday", http.StatusBadRequest, "malformed time"},
		{"bad until", http.MethodGet, "until=2026-12-10", http.StatusBadRequest, "malformed time"},
		{"bad level", http.MethodGet, "level=fatal", http.StatusBadRequest, "malformed level"},
		{"contains too long", http.MethodGet, "contains=" + strings.Repeat("a", 201), http.StatusBadRequest, "contains must have at most 200 characters"},
		{"post", http.MethodPost, "", http.StatusMethodNotAllowed, "method not allowed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, body, _ := getDaemonLog(t, s, tt.method, tt.query)
			if status != tt.wantCode || body != tt.wantBody {
				t.Errorf("answer = %d %q, want %d %q", status, body, tt.wantCode, tt.wantBody)
			}
		})
	}
}

func TestHandleDaemonLogFile(t *testing.T) {
	tests := []struct {
		name     string
		path     string
		wantCode int
		wantBody string
	}{
		{"no log path", "", http.StatusServiceUnavailable, "daemon log file not configured"},
		{"log off", "off", http.StatusServiceUnavailable, "daemon log file not configured"},
		{"file does not exist", filepath.Join(t.TempDir(), "missing.log"), http.StatusOK, `{"lines":[],"truncated":false,"from":"","to":""}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, body, _ := getDaemonLog(t, newDaemonLogServer(tt.path), http.MethodGet, "")
			if status != tt.wantCode || body != tt.wantBody {
				t.Errorf("answer = %d %q, want %d %q", status, body, tt.wantCode, tt.wantBody)
			}
		})
	}
}

func TestHandleDaemonLogCutsLongLine(t *testing.T) {
	long := "time=" + logAt(time.Minute) + " level=INFO msg=" + strings.Repeat("é", 5000)
	s := newDaemonLogServer(writeDaemonLog(t, long))
	_, _, resp := getDaemonLog(t, s, http.MethodGet, "")
	if len(resp.Lines) != 1 {
		t.Fatalf("lines = %d, want 1", len(resp.Lines))
	}
	if n := len([]rune(resp.Lines[0])); n != 2000 {
		t.Errorf("line has %d runes, want 2000", n)
	}
	if !strings.HasPrefix(long, resp.Lines[0]) {
		t.Errorf("the cut line is not the start of the line")
	}
}

// mutation pin: remove the call of RedactBytes on the read path -> this test
// fails.
func TestHandleDaemonLogRedactsOnRead(t *testing.T) {
	secretpatterns.ResetSecretValuesForTest()
	t.Cleanup(secretpatterns.ResetSecretValuesForTest)

	const secret = "late-registered-fake-secret-value"
	path := writeDaemonLog(t, "time="+logAt(time.Minute)+" level=ERROR msg=fail url=https://x.test/?k="+secret)
	// Registered after the line is in the file: the writer did not mask it.
	secretpatterns.RegisterSecretValues(secret)

	s := newDaemonLogServer(path)
	tests := []struct {
		name  string
		query string
		want  int
	}{
		{"no filter", "", 1},
		{"contains cannot probe the secret", "contains=" + secret, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, body, resp := getDaemonLog(t, s, http.MethodGet, tt.query)
			if strings.Contains(body, secret) {
				t.Fatalf("answer holds the secret: %s", body)
			}
			if len(resp.Lines) != tt.want {
				t.Fatalf("lines = %d, want %d", len(resp.Lines), tt.want)
			}
			if tt.want > 0 && !strings.Contains(resp.Lines[0], secretpatterns.Redacted) {
				t.Errorf("line = %q, want the mask %q", resp.Lines[0], secretpatterns.Redacted)
			}
		})
	}
}

// mutation pin: read from the start of the file in place of the last range
// -> this test fails.
func TestHandleDaemonLogLargeFileStartsAtFullLine(t *testing.T) {
	early := "time=" + logAt(10*time.Minute) + " level=INFO msg=early-line-before-the-range"
	middle := "time=" + logAt(5*time.Minute) + " level=INFO msg=middle-line-cut-by-the-range"
	last := "time=" + logAt(time.Minute) + " level=INFO msg=last"
	path := writeDaemonLog(t, early, middle, last)

	tests := []struct {
		name     string
		rangeLen int64
		wantMsgs []string
	}{
		// The range starts inside the middle line: it is dropped.
		{"range starts inside a line", int64(len(last) + 1 + 10), []string{"last"}},
		// The range starts right after a newline: that line is full.
		{"range starts at a line", int64(len(middle) + 1 + len(last) + 1), []string{"middle-line-cut-by-the-range", "last"}},
		// The range holds only a part of the last line: nothing is full.
		{"range inside the last line", 5, []string{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			old := daemonLogReadRange
			daemonLogReadRange = tt.rangeLen
			t.Cleanup(func() { daemonLogReadRange = old })

			_, _, resp := getDaemonLog(t, newDaemonLogServer(path), http.MethodGet, "")
			if got := msgsOf(resp.Lines); strings.Join(got, "|") != strings.Join(tt.wantMsgs, "|") {
				t.Errorf("msgs = %q, want %q", got, tt.wantMsgs)
			}
			if !resp.Truncated {
				t.Errorf("truncated = false, want true: the range cut the search before since")
			}
		})
	}
}
