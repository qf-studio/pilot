package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/budget"
	"github.com/qf-studio/pilot/internal/ghbudget"
)

// fakeBudgetSource is a BudgetStatusSource with a fixed answer.
type fakeBudgetSource struct {
	status *budget.Status
	err    error
}

func (f *fakeBudgetSource) BudgetStatus(context.Context) (*budget.Status, error) {
	return f.status, f.err
}

// fakeRateSource is a RateBudgetSource with a fixed state.
type fakeRateSource struct{ state ghbudget.State }

func (f *fakeRateSource) Snapshot() ghbudget.State { return f.state }

var budgetTestNow = time.Date(2026, 12, 14, 10, 30, 0, 0, time.UTC)

func newBudgetServer(cost BudgetStatusSource, rate RateBudgetSource) *Server {
	s := NewServer(&Config{Host: "127.0.0.1", Port: 0})
	if cost != nil {
		s.SetBudgetStatusSource(cost)
	}
	if rate != nil {
		s.SetRateBudgetSource(rate)
	}
	return s
}

// getBudget calls the handler and decodes the two objects
// of the answer as raw maps, so a test sees exactly which keys are present.
func getBudget(t *testing.T, s *Server, method string) (int, string, map[string]map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, "/api/v1/budget", nil)
	rec := httptest.NewRecorder()
	s.handleBudget(rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		return rec.Code, body, nil
	}
	var out map[string]map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	return rec.Code, body, out
}

func TestHandleBudget(t *testing.T) {
	activeStatus := &budget.Status{
		Scope:          "all",
		DailySpent:     12.5,
		DailyLimit:     50,
		DailyPercent:   25,
		MonthlySpent:   300,
		MonthlyLimit:   500,
		MonthlyPercent: 60,
		BlockedTasks:   0,
		LastUpdated:    budgetTestNow,
	}
	pausedStatus := &budget.Status{
		Scope:          "api_key",
		DailySpent:     55,
		DailyLimit:     50,
		DailyPercent:   110,
		MonthlySpent:   400,
		MonthlyLimit:   500,
		MonthlyPercent: 80,
		IsPaused:       true,
		PauseReason:    "daily budget exceeded",
		BlockedTasks:   3,
		LastUpdated:    budgetTestNow,
	}

	tests := []struct {
		name       string
		cost       BudgetStatusSource
		rate       RateBudgetSource
		wantCost   map[string]any
		wantRate   map[string]any
		wantStatus int
	}{
		{
			name:       "no source",
			wantStatus: http.StatusOK,
			wantCost:   map[string]any{"enabled": false},
			wantRate:   map[string]any{"have_data": false},
		},
		{
			name:       "cost source gives each field",
			cost:       &fakeBudgetSource{status: activeStatus},
			wantStatus: http.StatusOK,
			wantCost: map[string]any{
				"enabled":         true,
				"scope":           "all",
				"daily_spent":     12.5,
				"daily_limit":     50.0,
				"daily_percent":   25.0,
				"monthly_spent":   300.0,
				"monthly_limit":   500.0,
				"monthly_percent": 60.0,
				"is_paused":       false,
				"blocked_tasks":   0.0,
				"last_updated":    "2026-12-14T10:30:00Z",
			},
			wantRate: map[string]any{"have_data": false},
		},
		{
			name:       "paused budget gives is_paused and the reason",
			cost:       &fakeBudgetSource{status: pausedStatus},
			wantStatus: http.StatusOK,
			wantCost: map[string]any{
				"enabled":         true,
				"scope":           "api_key",
				"daily_spent":     55.0,
				"daily_limit":     50.0,
				"daily_percent":   110.0,
				"monthly_spent":   400.0,
				"monthly_limit":   500.0,
				"monthly_percent": 80.0,
				"is_paused":       true,
				"pause_reason":    "daily budget exceeded",
				"blocked_tasks":   3.0,
				"last_updated":    "2026-12-14T10:30:00Z",
			},
			wantRate: map[string]any{"have_data": false},
		},
		{
			name:       "rate source without data gives only have_data false",
			rate:       &fakeRateSource{state: ghbudget.State{HaveData: false, Remaining: 9, Limit: 10}},
			wantStatus: http.StatusOK,
			wantCost:   map[string]any{"enabled": false},
			wantRate:   map[string]any{"have_data": false},
		},
		{
			name: "rate source with data gives the four values",
			rate: &fakeRateSource{state: ghbudget.State{
				HaveData:     true,
				Remaining:    420,
				Limit:        5000,
				ResetAt:      time.Date(2026, 12, 14, 12, 15, 0, 0, time.FixedZone("CET", 3600)),
				FloorEngaged: true,
			}},
			wantStatus: http.StatusOK,
			wantCost:   map[string]any{"enabled": false},
			wantRate: map[string]any{
				"have_data":     true,
				"remaining":     420.0,
				"limit":         5000.0,
				"reset_at":      "2026-12-14T11:15:00Z",
				"floor_engaged": true,
			},
		},
		{
			name: "rate source with zero remaining keeps remaining",
			rate: &fakeRateSource{state: ghbudget.State{
				HaveData: true, Limit: 5000, ResetAt: budgetTestNow,
			}},
			wantStatus: http.StatusOK,
			wantCost:   map[string]any{"enabled": false},
			wantRate: map[string]any{
				"have_data":     true,
				"remaining":     0.0,
				"limit":         5000.0,
				"reset_at":      "2026-12-14T10:30:00Z",
				"floor_engaged": false,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, body, out := getBudget(t, newBudgetServer(tt.cost, tt.rate), http.MethodGet)
			if code != tt.wantStatus {
				t.Fatalf("status = %d, want %d (body %q)", code, tt.wantStatus, body)
			}
			if len(out) != 2 {
				t.Errorf("answer keys = %v, want cost and github_rate", out)
			}
			assertJSONObject(t, "cost", out["cost"], tt.wantCost)
			assertJSONObject(t, "github_rate", out["github_rate"], tt.wantRate)
		})
	}
}

func TestHandleBudgetSourceError(t *testing.T) {
	const secretErr = "open /var/lib/pilot/state.db: database is locked"
	tests := []struct {
		name string
		rate RateBudgetSource
	}{
		{name: "without rate source"},
		{name: "with rate source", rate: &fakeRateSource{state: ghbudget.State{HaveData: true, Limit: 5000}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newBudgetServer(&fakeBudgetSource{err: errors.New(secretErr)}, tt.rate)
			code, body, _ := getBudget(t, s, http.MethodGet)
			if code != http.StatusInternalServerError {
				t.Fatalf("status = %d, want 500 (body %q)", code, body)
			}
			if !strings.Contains(body, "budget status not available") {
				t.Errorf("body = %q, want the text budget status not available", body)
			}
			if strings.Contains(body, secretErr) || strings.Contains(body, "database is locked") {
				t.Errorf("body holds the error text: %q", body)
			}
		})
	}
}

func TestHandleBudgetMethod(t *testing.T) {
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
		t.Run(method, func(t *testing.T) {
			s := newBudgetServer(&fakeBudgetSource{status: &budget.Status{}}, nil)
			code, body, _ := getBudget(t, s, method)
			if code != http.StatusMethodNotAllowed {
				t.Errorf("status = %d, want 405 (body %q)", code, body)
			}
		})
	}
}

// assertJSONObject compares a decoded JSON object with the wanted keys and
// values: a missing key, an extra key and a different value each fail.
func assertJSONObject(t *testing.T, name string, got, want map[string]any) {
	t.Helper()
	for k, wv := range want {
		gv, ok := got[k]
		if !ok {
			t.Errorf("%s: key %q missing (got %v)", name, k, got)
			continue
		}
		if gv != wv {
			t.Errorf("%s.%s = %v (%T), want %v (%T)", name, k, gv, gv, wv, wv)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("%s: extra key %q = %v", name, k, got[k])
		}
	}
}
