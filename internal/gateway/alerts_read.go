package gateway

import (
	"net/http"
	"strconv"
	"time"

	"github.com/qf-studio/pilot/internal/alerts"
	"github.com/qf-studio/pilot/internal/executor/secretpatterns"
)

const (
	alertsDefaultLimit    = 50
	alertsMaxLimit        = 200
	alertsMaxMessageRunes = 2000
)

// alertsHistoryScope is the fixed history_scope text of GET /api/v1/alerts:
// the engine keeps its history in memory only, so a restart or an upgrade of
// the daemon empties it (the active alerts come back from the store).
const alertsHistoryScope = "in memory since the last start of the daemon"

// alertsResponse is the body of GET /api/v1/alerts. Active and History are
// never null.
type alertsResponse struct {
	Enabled      bool                `json:"enabled"`
	Active       []activeAlertEntry  `json:"active"`
	History      []alertHistoryEntry `json:"history"`
	HistoryScope string              `json:"history_scope"`
}

// activeAlertEntry is one alert that is active now.
type activeAlertEntry struct {
	ID          string            `json:"id"`
	Rule        string            `json:"rule"`
	Type        string            `json:"type"`
	Severity    string            `json:"severity"`
	Title       string            `json:"title"`
	Message     string            `json:"message"`
	Source      string            `json:"source"`
	ProjectPath string            `json:"project_path"`
	Metadata    map[string]string `json:"metadata"`
	CreatedAt   time.Time         `json:"created_at"`
	Channels    []string          `json:"channels"`
}

// alertHistoryEntry is one fired alert of the in-memory history.
type alertHistoryEntry struct {
	AlertID     string    `json:"alert_id"`
	Rule        string    `json:"rule"`
	Source      string    `json:"source"`
	FiredAt     time.Time `json:"fired_at"`
	DeliveredTo []string  `json:"delivered_to"`
}

// handleAlerts serves GET /api/v1/alerts: the alerts that are active now and
// the last fired alerts, newest first, each text redacted on read (GH-7036).
// Query value limit (1–200, default 50) bounds the history.
func (s *Server) handleAlerts(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	limit := alertsDefaultLimit
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			http.Error(w, "malformed limit", http.StatusBadRequest)
			return
		}
		limit = min(n, alertsMaxLimit)
	}

	s.mu.RLock()
	source := s.alertReadSource
	s.mu.RUnlock()

	resp := alertsResponse{
		Active:       []activeAlertEntry{},
		History:      []alertHistoryEntry{},
		HistoryScope: alertsHistoryScope,
	}
	if source == nil {
		writeJSON(w, resp)
		return
	}
	resp.Enabled = true

	for _, a := range source.ActiveAlerts() {
		metadata := make(map[string]string, len(a.Alert.Metadata))
		for k, v := range a.Alert.Metadata {
			metadata[redactAlertText(k)] = redactAlertText(v)
		}
		channels := append([]string{}, a.Channels...)
		resp.Active = append(resp.Active, activeAlertEntry{
			ID:          a.Alert.ID,
			Rule:        a.RuleName,
			Type:        string(a.Alert.Type),
			Severity:    string(a.Alert.Severity),
			Title:       redactAlertText(a.Alert.Title),
			Message:     cutRunes(redactAlertText(a.Alert.Message), alertsMaxMessageRunes),
			Source:      redactAlertText(a.Alert.Source),
			ProjectPath: a.Alert.ProjectPath,
			Metadata:    metadata,
			CreatedAt:   a.Alert.CreatedAt,
			Channels:    channels,
		})
	}

	// GetAlertHistory gives the newest entries first.
	for _, h := range source.GetAlertHistory(limit) {
		resp.History = append(resp.History, historyEntry(h))
	}
	writeJSON(w, resp)
}

// historyEntry maps one engine history entry to the answer.
func historyEntry(h alerts.AlertHistory) alertHistoryEntry {
	return alertHistoryEntry{
		AlertID:     h.AlertID,
		Rule:        h.RuleName,
		Source:      redactAlertText(h.Source),
		FiredAt:     h.FiredAt,
		DeliveredTo: append([]string{}, h.DeliveredTo...),
	}
}

// redactAlertText masks secret values in one text of an alert: an adapter
// error in a title, a message, a source or a metadata key or value can hold one, and a secret
// registered after the alert fired is masked too.
func redactAlertText(s string) string {
	return string(secretpatterns.RedactBytes([]byte(s)))
}
