package gateway

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/qf-studio/pilot/internal/budget"
	"github.com/qf-studio/pilot/internal/logging"
)

// budgetResponse is the body of GET /api/v1/budget.
type budgetResponse struct {
	Cost       budgetCostEntry `json:"cost"`
	GitHubRate githubRateEntry `json:"github_rate"`
}

// budgetCostEntry is the cost budget: {"enabled":false} without a source,
// else enabled true and the fields of budget.Status.
type budgetCostEntry struct {
	Enabled bool `json:"enabled"`
	*budget.Status
}

// githubRateEntry is the GitHub rate-limit window: {"have_data":false} until
// the tracker has seen a response with rate-limit headers.
type githubRateEntry struct {
	HaveData bool `json:"have_data"`
	*githubRateWindow
}

// githubRateWindow holds the values of a known rate-limit window.
type githubRateWindow struct {
	Remaining    int    `json:"remaining"`
	Limit        int    `json:"limit"`
	ResetAt      string `json:"reset_at"`
	FloorEngaged bool   `json:"floor_engaged"`
}

// handleBudget serves GET /api/v1/budget: the cost budget of the day and the
// month with the pause state, and the GitHub rate-limit window (GH-7037).
// It takes no query value.
func (s *Server) handleBudget(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	s.mu.RLock()
	costSource := s.budgetStatusSource
	rateSource := s.rateBudgetSource
	s.mu.RUnlock()

	var resp budgetResponse
	if costSource != nil {
		status, err := costSource.BudgetStatus(r.Context())
		if err != nil {
			// The error can name the store; it goes to the log only.
			logging.WithComponent("gateway").Warn("budget status failed", slog.Any("error", err))
			http.Error(w, "budget status not available", http.StatusInternalServerError)
			return
		}
		resp.Cost = budgetCostEntry{Enabled: status != nil, Status: status}
	}
	if rateSource != nil {
		if st := rateSource.Snapshot(); st.HaveData {
			resp.GitHubRate = githubRateEntry{
				HaveData: true,
				githubRateWindow: &githubRateWindow{
					Remaining:    st.Remaining,
					Limit:        st.Limit,
					ResetAt:      st.ResetAt.UTC().Format(time.RFC3339),
					FloorEngaged: st.FloorEngaged,
				},
			}
		}
	}
	writeJSON(w, resp)
}
