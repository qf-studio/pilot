package autopilot

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/qf-studio/studio-sdk/sdk/integrations/github"

	"github.com/qf-studio/pilot/internal/testutil"
)

// TestBotLogin_Controller: with the login of the config the controller never
// asks GitHub for it, and the guard for a recovery pull request of a person
// (GH-3417) works with the token of an app, which gets a 403 from GET /user.
func TestBotLogin_Controller(t *testing.T) {
	const appLogin = "my-pilot-app[bot]"
	tests := []struct {
		name         string
		botLogin     string
		prAuthor     string
		wantUserCall bool
		wantRetry    bool
	}{
		{"recovery pull request of a person", appLogin, "alice", false, false},
		{"own pull request", appLogin, appLogin, false, true},
		{"own pull request in another letter case", " My-Pilot-App[bot] ", appLogin, false, true},
		{"empty login: GitHub is asked", " ", "alice", true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var userCalls int
			var retryAdded bool
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.URL.Path == "/user":
					userCalls++
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
				case r.URL.Path == "/repos/owner/repo/issues/10" && r.Method == http.MethodGet:
					_ = json.NewEncoder(w).Encode(github.Issue{Number: 10, State: "open"})
				case strings.HasPrefix(r.URL.Path, "/search/issues"):
					_ = json.NewEncoder(w).Encode(map[string]any{
						"total_count": 1,
						"items": []map[string]any{{
							"number": 99, "state": "open",
							"html_url": "https://github.com/owner/repo/pull/99",
							"user":     map[string]any{"login": tt.prAuthor},
						}},
					})
				case r.URL.Path == "/repos/owner/repo/issues/10/labels" && r.Method == http.MethodPost:
					var body struct {
						Labels []string `json:"labels"`
					}
					_ = json.NewDecoder(r.Body).Decode(&body)
					for _, l := range body.Labels {
						retryAdded = retryAdded || l == github.LabelRetryReady
					}
					_, _ = w.Write([]byte(`[]`))
				default:
					w.WriteHeader(http.StatusOK)
				}
			}))
			defer srv.Close()

			c := NewController(DefaultConfig(), github.NewClientWithBaseURL(testutil.FakeGitHubToken, srv.URL), nil, "owner", "repo")
			c.SetBotLogin(tt.botLogin)
			c.notifyExternalClose(context.Background(), &PRState{PRNumber: 42, IssueNumber: 10})

			if got := userCalls > 0; got != tt.wantUserCall {
				t.Errorf("%d requests to /user, want a request: %v", userCalls, tt.wantUserCall)
			}
			if retryAdded != tt.wantRetry {
				t.Errorf("%s added = %v, want %v", github.LabelRetryReady, retryAdded, tt.wantRetry)
			}
		})
	}

	t.Run("an empty login keeps the one that is set", func(t *testing.T) {
		c := NewController(DefaultConfig(), github.NewClient(testutil.FakeGitHubToken), nil, "owner", "repo")
		c.SetBotLogin("svc-account")
		c.SetBotLogin("")
		if c.isTrustedReviewer("SVC-Account") {
			t.Error("a review of the login of the config must not count as the review of a person")
		}
	})
}
