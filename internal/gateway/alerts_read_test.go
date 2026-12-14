package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/alerts"
	"github.com/qf-studio/pilot/internal/executor/secretpatterns"
)

// fakeAlertSource is an AlertReadSource with the semantics of *alerts.Engine:
// history holds the fired alerts in fire order (oldest first) and
// GetAlertHistory gives the newest limit entries, newest first.
type fakeAlertSource struct {
	active    []alerts.ActiveAlertSnapshot
	history   []alerts.AlertHistory
	lastLimit int
}

func (f *fakeAlertSource) ActiveAlerts() []alerts.ActiveAlertSnapshot { return f.active }

func (f *fakeAlertSource) GetAlertHistory(limit int) []alerts.AlertHistory {
	f.lastLimit = limit
	if limit <= 0 || limit > len(f.history) {
		limit = len(f.history)
	}
	out := make([]alerts.AlertHistory, limit)
	for i := 0; i < limit; i++ {
		out[i] = f.history[len(f.history)-1-i]
	}
	return out
}

var alertsTestNow = time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)

// newAlertsSource gives two active alerts and three history entries.
func newAlertsSource() *fakeAlertSource {
	return &fakeAlertSource{
		active: []alerts.ActiveAlertSnapshot{
			{
				RuleName: "config-error",
				Channels: []string{"slack-ops", "telegram"},
				Alert: alerts.Alert{
					ID: "a1", Type: alerts.AlertTypeServiceUnhealthy, Severity: alerts.SeverityWarning,
					Title: "GitHub token invalid", Message: "verification failed",
					Source: "adapter:github", ProjectPath: "/srv/app",
					Metadata: map[string]string{"adapter": "github"}, CreatedAt: alertsTestNow.Add(-2 * time.Hour),
				},
			},
			{
				RuleName: "usage-limit",
				Channels: []string{"slack-ops"},
				Alert: alerts.Alert{
					ID: "a2", Type: alerts.AlertTypeUsageLimitPause, Severity: alerts.SeverityCritical,
					Title: "Usage limit", Message: "paused",
					Source: "executor", CreatedAt: alertsTestNow.Add(-time.Hour),
				},
			},
		},
		history: []alerts.AlertHistory{
			{AlertID: "h1", RuleName: "config-error", Source: "adapter:github", FiredAt: alertsTestNow.Add(-3 * time.Minute), DeliveredTo: []string{"slack-ops"}},
			{AlertID: "h2", RuleName: "usage-limit", Source: "executor", FiredAt: alertsTestNow.Add(-2 * time.Minute), DeliveredTo: []string{"slack-ops", "telegram"}},
			{AlertID: "h3", RuleName: "config-error", Source: "adapter:linear", FiredAt: alertsTestNow.Add(-time.Minute)},
		},
	}
}

func newAlertsServer(src AlertReadSource) *Server {
	s := NewServer(&Config{Host: "127.0.0.1", Port: 0})
	if src != nil {
		s.SetAlertReadSource(src)
	}
	return s
}

// getAlerts calls the handler and decodes a 200 answer.
func getAlerts(t *testing.T, s *Server, method, query string) (int, string, alertsResponse) {
	t.Helper()
	target := "/api/v1/alerts"
	if query != "" {
		target += "?" + query
	}
	w := httptest.NewRecorder()
	s.handleAlerts(w, httptest.NewRequest(method, target, nil))
	var resp alertsResponse
	if w.Code == http.StatusOK {
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal: %v (body=%s)", err, w.Body.String())
		}
	}
	return w.Code, strings.TrimSpace(w.Body.String()), resp
}

func TestHandleAlertsNilSource(t *testing.T) {
	code, body, resp := getAlerts(t, newAlertsServer(nil), http.MethodGet, "")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", code, body)
	}
	if resp.Enabled {
		t.Error("enabled = true, want false without a source")
	}
	for _, want := range []string{`"active":[]`, `"history":[]`, `"enabled":false`, `"history_scope":"in memory since the last start of the daemon"`} {
		if !strings.Contains(body, want) {
			t.Errorf("body lacks %s: %s", want, body)
		}
	}
}

func TestHandleAlertsFields(t *testing.T) {
	code, body, resp := getAlerts(t, newAlertsServer(newAlertsSource()), http.MethodGet, "")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", code, body)
	}
	if !resp.Enabled || resp.HistoryScope != alertsHistoryScope {
		t.Errorf("enabled = %v, history_scope = %q", resp.Enabled, resp.HistoryScope)
	}

	wantActive := []activeAlertEntry{
		{ID: "a1", Rule: "config-error", Type: string(alerts.AlertTypeServiceUnhealthy), Severity: "warning",
			Title: "GitHub token invalid", Message: "verification failed", Source: "adapter:github",
			ProjectPath: "/srv/app", Metadata: map[string]string{"adapter": "github"},
			CreatedAt: alertsTestNow.Add(-2 * time.Hour), Channels: []string{"slack-ops", "telegram"}},
		{ID: "a2", Rule: "usage-limit", Type: string(alerts.AlertTypeUsageLimitPause), Severity: "critical",
			Title: "Usage limit", Message: "paused", Source: "executor", Metadata: map[string]string{},
			CreatedAt: alertsTestNow.Add(-time.Hour), Channels: []string{"slack-ops"}},
	}
	if len(resp.Active) != len(wantActive) {
		t.Fatalf("active = %d entries, want %d", len(resp.Active), len(wantActive))
	}
	for i, want := range wantActive {
		if got := fmt.Sprintf("%+v", resp.Active[i]); got != fmt.Sprintf("%+v", want) {
			t.Errorf("active[%d] = %s\nwant        %+v", i, got, want)
		}
	}
	for _, key := range []string{"id", "rule", "type", "severity", "title", "message", "source", "project_path", "metadata", "created_at", "channels",
		"alert_id", "fired_at", "delivered_to"} {
		if !strings.Contains(body, `"`+key+`":`) {
			t.Errorf("body lacks the field %s: %s", key, body)
		}
	}

	// The history is newest first; an entry without channels is [].
	wantHistory := []alertHistoryEntry{
		{AlertID: "h3", Rule: "config-error", Source: "adapter:linear", FiredAt: alertsTestNow.Add(-time.Minute), DeliveredTo: []string{}},
		{AlertID: "h2", Rule: "usage-limit", Source: "executor", FiredAt: alertsTestNow.Add(-2 * time.Minute), DeliveredTo: []string{"slack-ops", "telegram"}},
		{AlertID: "h1", Rule: "config-error", Source: "adapter:github", FiredAt: alertsTestNow.Add(-3 * time.Minute), DeliveredTo: []string{"slack-ops"}},
	}
	if len(resp.History) != len(wantHistory) {
		t.Fatalf("history = %d entries, want %d", len(resp.History), len(wantHistory))
	}
	for i, want := range wantHistory {
		if got := fmt.Sprintf("%+v", resp.History[i]); got != fmt.Sprintf("%+v", want) {
			t.Errorf("history[%d] = %s\nwant         %+v", i, got, want)
		}
	}
	if !strings.Contains(body, `"delivered_to":[]`) {
		t.Errorf("an empty delivered_to is not []: %s", body)
	}
}

func TestHandleAlertsLimit(t *testing.T) {
	many := newAlertsSource()
	many.history = nil
	for i := 0; i < 250; i++ {
		many.history = append(many.history, alerts.AlertHistory{AlertID: fmt.Sprintf("h%d", i), FiredAt: alertsTestNow.Add(time.Duration(i) * time.Second)})
	}

	tests := []struct {
		name        string
		src         *fakeAlertSource
		query       string
		wantCode    int
		wantBody    string
		wantHistory int
		wantFirst   string
		wantAsked   int
	}{
		{"default", newAlertsSource(), "", http.StatusOK, "", 3, "h3", 50},
		{"limit 1", newAlertsSource(), "limit=1", http.StatusOK, "", 1, "h3", 1},
		{"limit 0", newAlertsSource(), "limit=0", http.StatusBadRequest, "malformed limit", 0, "", 0},
		{"limit negative", newAlertsSource(), "limit=-3", http.StatusBadRequest, "malformed limit", 0, "", 0},
		{"limit not a number", newAlertsSource(), "limit=x", http.StatusBadRequest, "malformed limit", 0, "", 0},
		{"limit 999 is 200", many, "limit=999", http.StatusOK, "", 200, "h249", 200},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.src.lastLimit = 0
			code, body, resp := getAlerts(t, newAlertsServer(tt.src), http.MethodGet, tt.query)
			if code != tt.wantCode {
				t.Fatalf("status = %d, want %d (body=%s)", code, tt.wantCode, body)
			}
			if tt.wantBody != "" && body != tt.wantBody {
				t.Errorf("body = %q, want %q", body, tt.wantBody)
			}
			if code != http.StatusOK {
				return
			}
			if len(resp.History) != tt.wantHistory {
				t.Errorf("history = %d entries, want %d", len(resp.History), tt.wantHistory)
			}
			if len(resp.History) > 0 && resp.History[0].AlertID != tt.wantFirst {
				t.Errorf("first history entry = %s, want %s", resp.History[0].AlertID, tt.wantFirst)
			}
			if tt.src.lastLimit != tt.wantAsked {
				t.Errorf("source asked for %d entries, want %d", tt.src.lastLimit, tt.wantAsked)
			}
		})
	}
}

// mutation pin: remove the call of RedactBytes -> this test fails.
func TestHandleAlertsRedactsOnRead(t *testing.T) {
	secretpatterns.ResetSecretValuesForTest()
	t.Cleanup(secretpatterns.ResetSecretValuesForTest)

	const secret = "late-registered-fake-alert-secret"
	tests := []struct {
		name string
		set  func(a *alerts.Alert)
		get  func(e activeAlertEntry) string
	}{
		{"message", func(a *alerts.Alert) { a.Message = "adapter error: token=" + secret + " rejected" },
			func(e activeAlertEntry) string { return e.Message }},
		{"metadata value", func(a *alerts.Alert) { a.Metadata = map[string]string{"error": "auth " + secret} },
			func(e activeAlertEntry) string { return e.Metadata["error"] }},
		{"title", func(a *alerts.Alert) { a.Title = "bad key " + secret },
			func(e activeAlertEntry) string { return e.Title }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			secretpatterns.ResetSecretValuesForTest()
			src := newAlertsSource()
			tt.set(&src.active[0].Alert)
			// Registered after the alert fired: the engine did not mask it.
			secretpatterns.RegisterSecretValues(secret)

			code, body, resp := getAlerts(t, newAlertsServer(src), http.MethodGet, "")
			if code != http.StatusOK {
				t.Fatalf("status = %d, want 200 (body=%s)", code, body)
			}
			if strings.Contains(body, secret) {
				t.Fatalf("answer holds the secret: %s", body)
			}
			if got := tt.get(resp.Active[0]); !strings.Contains(got, secretpatterns.Redacted) {
				t.Errorf("%s = %q, want the mask %q", tt.name, got, secretpatterns.Redacted)
			}
		})
	}
}

// mutation pin: the real *alerts.Engine stops satisfying AlertReadSource or GetAlertHistory stops giving the newest entries first -> this test fails
func TestHandleAlertsRealEngineNewestFirst(t *testing.T) {
	var _ AlertReadSource = (*alerts.Engine)(nil)

	config := &alerts.AlertConfig{
		Enabled: true,
		Rules: []alerts.AlertRule{
			{Name: "config-error", Type: alerts.AlertTypeServiceUnhealthy, Enabled: true, Severity: alerts.SeverityWarning},
		},
	}
	engine := alerts.NewEngine(config, alerts.WithDispatcher(alerts.NewDispatcher(config)))
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := engine.Start(ctx); err != nil {
		t.Fatalf("start the engine: %v", err)
	}
	t.Cleanup(engine.Stop)

	sources := []string{"adapter:github", "adapter:linear", "adapter:slack"}
	for _, source := range sources {
		engine.ProcessEvent(alerts.Event{Type: alerts.EventTypeConfigError, Source: source, Error: source + " verification failed", Timestamp: time.Now()})
	}
	engine.Flush(10 * time.Second)

	code, body, resp := getAlerts(t, newAlertsServer(engine), http.MethodGet, "")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", code, body)
	}
	if !resp.Enabled {
		t.Error("enabled = false, want true with the engine wired")
	}
	if len(resp.Active) != len(sources) {
		t.Errorf("active = %d entries, want %d (body=%s)", len(resp.Active), len(sources), body)
	}
	if len(resp.History) != len(sources) {
		t.Fatalf("history = %d entries, want %d (body=%s)", len(resp.History), len(sources), body)
	}
	for i, h := range resp.History {
		if want := sources[len(sources)-1-i]; h.Source != want {
			t.Errorf("history[%d].source = %q, want %q (newest first)", i, h.Source, want)
		}
	}
}

// mutation pin: the source of an active alert or of a history entry is sent without redactAlertText -> this test fails
func TestHandleAlertsRedactsSource(t *testing.T) {
	secretpatterns.ResetSecretValuesForTest()
	t.Cleanup(secretpatterns.ResetSecretValuesForTest)

	const secret = "late-registered-fake-source-secret"
	src := newAlertsSource()
	src.active[0].Alert.Source = "adapter:" + secret
	src.history[2].Source = "adapter:" + secret
	secretpatterns.RegisterSecretValues(secret)

	code, body, resp := getAlerts(t, newAlertsServer(src), http.MethodGet, "")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", code, body)
	}
	if strings.Contains(body, secret) {
		t.Fatalf("answer holds the secret: %s", body)
	}
	if got := resp.Active[0].Source; !strings.Contains(got, secretpatterns.Redacted) {
		t.Errorf("active source = %q, want the mask %q", got, secretpatterns.Redacted)
	}
	if got := resp.History[0].Source; !strings.Contains(got, secretpatterns.Redacted) {
		t.Errorf("history source = %q, want the mask %q", got, secretpatterns.Redacted)
	}
}

// mutation pin: a metadata key is copied without redactAlertText -> this test fails
func TestHandleAlertsRedactsMetadataKey(t *testing.T) {
	secretpatterns.ResetSecretValuesForTest()
	t.Cleanup(secretpatterns.ResetSecretValuesForTest)

	const secret = "late-registered-fake-key-secret"
	src := newAlertsSource()
	src.active[0].Alert.Metadata = map[string]string{"token " + secret: "rejected"}
	secretpatterns.RegisterSecretValues(secret)

	code, body, resp := getAlerts(t, newAlertsServer(src), http.MethodGet, "")
	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", code, body)
	}
	if strings.Contains(body, secret) {
		t.Fatalf("answer holds the secret: %s", body)
	}
	want := "token " + secretpatterns.Redacted
	if got, ok := resp.Active[0].Metadata[want]; !ok || got != "rejected" {
		t.Errorf("metadata = %v, want the key %q with the value rejected", resp.Active[0].Metadata, want)
	}
}

func TestHandleAlertsCutsLongMessage(t *testing.T) {
	tests := []struct {
		name      string
		message   string
		wantRunes int
	}{
		{"5000 characters", strings.Repeat("é", 5000), 2000},
		{"2000 characters stay", strings.Repeat("a", 2000), 2000},
		{"short message stays", "short", 5},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src := newAlertsSource()
			src.active[0].Alert.Message = tt.message
			_, body, resp := getAlerts(t, newAlertsServer(src), http.MethodGet, "")
			if len(resp.Active) == 0 {
				t.Fatalf("no active alert: %s", body)
			}
			got := resp.Active[0].Message
			if n := len([]rune(got)); n != tt.wantRunes {
				t.Errorf("message has %d runes, want %d", n, tt.wantRunes)
			}
			if !strings.HasPrefix(tt.message, got) {
				t.Error("the cut message is not the start of the message")
			}
		})
	}
}

func TestHandleAlertsMethod(t *testing.T) {
	tests := []struct {
		method string
		want   int
	}{
		{http.MethodGet, http.StatusOK},
		{http.MethodPost, http.StatusMethodNotAllowed},
		{http.MethodDelete, http.StatusMethodNotAllowed},
	}
	for _, tt := range tests {
		t.Run(tt.method, func(t *testing.T) {
			code, body, _ := getAlerts(t, newAlertsServer(newAlertsSource()), tt.method, "")
			if code != tt.want {
				t.Errorf("status = %d, want %d (body=%s)", code, tt.want, body)
			}
		})
	}
}
