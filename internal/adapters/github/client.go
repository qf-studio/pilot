package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/qf-studio/pilot/internal/adapters/redact"
	"github.com/qf-studio/pilot/internal/executor/secretpatterns"
)

const (
	githubAPIURL     = "https://api.github.com"
	githubGraphQLURL = "https://api.github.com/graphql"
)

// RateLimitError is returned by doRequest when GitHub signals a rate limit via
// a 403 or 429 response. It carries the parsed Retry-After duration so the
// retry loop can honor it without regexing the error string.
type RateLimitError struct {
	StatusCode int
	RetryAfter time.Duration
	Message    string
}

func (e *RateLimitError) Error() string {
	return fmt.Sprintf("API error (status %d): %s", e.StatusCode, e.Message)
}

// APIError is returned by doRequest for a non-2xx response that is not an
// auth failure or a rate limit. Its text matches the plain
// "API error (status N): msg" form the string-based helpers (isNotFoundError,
// isRetryableError) already read; callers that need the code use errors.As.
type APIError struct {
	StatusCode int
	Message    string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("API error (status %d): %s", e.StatusCode, e.Message)
}

// AuthError is returned by doRequest when GitHub rejects the token itself
// (401 Unauthorized) — as opposed to a 403 which can mean rate-limited or
// forbidden-but-authenticated. Callers use errors.As to distinguish a dead/
// revoked token from other failures (GH-3718).
type AuthError struct {
	Message string
}

func (e *AuthError) Error() string {
	return fmt.Sprintf("API error (status %d): %s", http.StatusUnauthorized, e.Message)
}

// parseRetryAfterHeader reads Retry-After and X-RateLimit-Reset headers and
// returns the delay duration. Returns 0 when neither header is present.
func parseRetryAfterHeader(h http.Header) time.Duration {
	if v := h.Get("Retry-After"); v != "" {
		if secs, err := strconv.Atoi(v); err == nil && secs > 0 {
			return time.Duration(secs) * time.Second
		}
	}
	if v := h.Get("X-RateLimit-Reset"); v != "" {
		if unix, err := strconv.ParseInt(v, 10, 64); err == nil {
			if d := time.Until(time.Unix(unix, 0)); d > 0 {
				return d
			}
		}
	}
	return 0
}

// GraphQLRequest is a GitHub GraphQL API request body.
type GraphQLRequest struct {
	Query     string                 `json:"query"`
	Variables map[string]interface{} `json:"variables,omitempty"`
}

// GraphQLResponse is a GitHub GraphQL API response envelope.
type GraphQLResponse struct {
	Data   json.RawMessage `json:"data"`
	Errors []GraphQLError  `json:"errors,omitempty"`
}

// GraphQLError is a single error from a GraphQL response.
type GraphQLError struct {
	Message string        `json:"message"`
	Type    string        `json:"type,omitempty"`
	Path    []interface{} `json:"path,omitempty"`
}

// String renders a GraphQLError with its type/path when present, for diagnostics.
func (e GraphQLError) String() string {
	s := e.Message
	if e.Type != "" {
		s = e.Type + ": " + s
	}
	if len(e.Path) > 0 {
		parts := make([]string, len(e.Path))
		for i, p := range e.Path {
			parts[i] = fmt.Sprintf("%v", p)
		}
		s += " (path: " + strings.Join(parts, ".") + ")"
	}
	return s
}

// PartialGraphQLError is returned by ExecuteGraphQLTolerant when the response
// contains only tolerable per-node errors (NOT_FOUND, FORBIDDEN). Data has been
// unmarshalled into result; callers can inspect the dropped-node details via Errors.
type PartialGraphQLError struct {
	Errors []GraphQLError
}

func (e *PartialGraphQLError) Error() string {
	msgs := make([]string, len(e.Errors))
	for i, ge := range e.Errors {
		msgs[i] = ge.String()
	}
	return "graphql partial error: " + strings.Join(msgs, "; ")
}

// isTolerable reports whether a GraphQL error type is a per-node access error
// safe to skip on a partial board page. Only NOT_FOUND and FORBIDDEN qualify;
// empty Type, RATE_LIMITED, auth, and syntax errors are all fatal.
func isTolerable(errType string) bool {
	return errType == "NOT_FOUND" || errType == "FORBIDDEN"
}

// TokenFunc resolves the GitHub API token to use for a single request. It is
// called on every request (not cached by Client) so a long-lived Client
// picks up a rotated credential — e.g. a GitHub App installation token
// refreshed by github.TokenSource — without being rebuilt (GH-4747).
// Implementations should do their own caching/memoization when resolution
// isn't free; resolveGitHubToken's App-auth branch, for example, mints
// through a TokenSource that only hits the network within a few minutes of
// actual expiry, so calling it on every request costs a mutex check, not a
// network round trip.
type TokenFunc func(ctx context.Context) (string, error)

// StaticToken wraps a fixed token string in a TokenFunc. Used by NewClient/
// NewClientWithBaseURL so callers with nothing to rotate (App auth inactive)
// get byte-identical behavior to the pre-GH-4747 static-token Client.
func StaticToken(token string) TokenFunc {
	return func(ctx context.Context) (string, error) {
		return token, nil
	}
}

// Client is a GitHub API client
type Client struct {
	tokenFunc       TokenFunc
	invalidateToken func() // optional; see NewClientWithTokenFuncAndInvalidate
	httpClient      *http.Client
	baseURL         string       // For testing - defaults to githubAPIURL
	retryOpts       RetryOptions // Retry config for doRequest; overridable in tests
}

// NewClient creates a new GitHub client with a fixed token, resolved once at
// construction and reused for the client's lifetime. For a client that must
// survive longer than the token's validity (e.g. an hourly-rotating GitHub
// App installation token), use NewClientWithTokenFunc instead.
func NewClient(token string) *Client {
	return newClient(StaticToken(token), githubAPIURL, DefaultRetryOptions())
}

// NewClientWithBaseURL creates a new GitHub client with a custom base URL (for testing).
// Retry is disabled by default so unit tests fail fast; set client.retryOpts to enable.
func NewClientWithBaseURL(token, baseURL string) *Client {
	return newClient(StaticToken(token), baseURL, RetryOptions{MaxRetries: 0})
}

// NewClientWithTokenFunc creates a GitHub client that resolves its token via
// fn on every request instead of capturing one fixed value at construction
// time (GH-4747). Use this for any client held beyond a single call —
// pollers, PR/issue clients, autopilot's step-log client — so a refreshed
// GitHub App installation token propagates without rebuilding the client.
func NewClientWithTokenFunc(fn TokenFunc) *Client {
	return newClient(fn, githubAPIURL, DefaultRetryOptions())
}

// NewClientWithTokenFuncAndBaseURL is NewClientWithTokenFunc with a custom
// base URL, for pointing tests at a fake server. Retry is disabled by
// default, matching NewClientWithBaseURL.
func NewClientWithTokenFuncAndBaseURL(fn TokenFunc, baseURL string) *Client {
	return newClient(fn, baseURL, RetryOptions{MaxRetries: 0})
}

// NewClientWithTokenFuncAndInvalidate is NewClientWithTokenFunc plus an
// invalidate callback the Client calls when GitHub answers a request with
// 401 (GH-4754): the credential fn resolves may have been revoked early
// (App private-key rotation, installation suspend/reinstall) and would
// otherwise keep being served verbatim by fn — which only reacts to its own
// cached expiry, not to GitHub's live verdict — until that cache naturally
// expires. invalidate discards it so the single retry this triggers
// re-resolves through fn with a fresh mint. Pass nil when fn has nothing to
// invalidate (static tokens, PAT/env/gh-CLI fallbacks), in which case a 401
// behaves exactly as before this ticket: no retry.
func NewClientWithTokenFuncAndInvalidate(fn TokenFunc, invalidate func()) *Client {
	c := newClient(fn, githubAPIURL, DefaultRetryOptions())
	c.invalidateToken = invalidate
	return c
}

func newClient(fn TokenFunc, baseURL string, retryOpts RetryOptions) *Client {
	return &Client{
		tokenFunc: fn,
		baseURL:   baseURL,
		retryOpts: retryOpts,
		httpClient: &http.Client{
			Timeout: 30 * time.Second,
		},
	}
}

// resolveToken calls the client's TokenFunc. Extracted so every request path
// (REST, GraphQL, the raw job-logs request) resolves the token identically
// and none of them can drift into caching a value themselves — the whole
// point of GH-4747 is that no request holds onto a token past its own call.
func (c *Client) resolveToken(ctx context.Context) (string, error) {
	token, err := c.tokenFunc(ctx)
	if err != nil {
		return "", fmt.Errorf("resolve github token: %w", err)
	}
	return token, nil
}

// doWithAuthRetry runs op and, if it terminates with an *AuthError (401) and
// the Client has an invalidate callback wired, discards the cached
// credential and runs op exactly one more time so the retry resolves a
// freshly minted token instead of replaying the same revoked one (GH-4754).
// Every request path — REST via doRequest, GraphQL via executeGraphQLCore,
// and the raw job-logs request in GetJobLogs — routes its single HTTP
// attempt (or its own internal WithRetryVoid loop, which already treats 401
// as non-retryable and returns immediately) through this so a 401 gets
// exactly one auth-retry regardless of entry point.
func (c *Client) doWithAuthRetry(op func() error) error {
	err := op()
	if c.invalidateToken == nil {
		return err
	}
	var authErr *AuthError
	if !errors.As(err, &authErr) {
		return err
	}
	c.invalidateToken()
	return op()
}

// Issue represents a GitHub issue
type Issue struct {
	ID          int64     `json:"id"`
	NodeID      string    `json:"node_id"` // GraphQL global node ID
	Number      int       `json:"number"`
	Title       string    `json:"title"`
	Body        string    `json:"body"`
	State       string    `json:"state"`
	Labels      []Label   `json:"labels"`
	Assignee    *User     `json:"assignee"`
	Assignees   []User    `json:"assignees"`
	User        User      `json:"user"` // Issue author
	HTMLURL     string    `json:"html_url"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	PullRequest *struct{} `json:"pull_request,omitempty"` // Non-nil when item is a PR (GitHub Issues API returns both)
}

// Label represents a GitHub label
type Label struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Color       string `json:"color"`
}

// User represents a GitHub user
type User struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
	Email string `json:"email,omitempty"`
}

// Repository represents a GitHub repository
type Repository struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	FullName string `json:"full_name"`
	Owner    User   `json:"owner"`
	HTMLURL  string `json:"html_url"`
	CloneURL string `json:"clone_url"`
	SSHURL   string `json:"ssh_url"`
}

// Comment represents a GitHub issue comment
type Comment struct {
	ID        int64     `json:"id"`
	Body      string    `json:"body"`
	User      User      `json:"user"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// IssueEvent represents one entry of a GitHub issue's timeline (the
// `/issues/{number}/events` endpoint) — labeled/unlabeled/closed/reopened
// and others. GH-5139: this is how a genuine "operator relabeled or reopened
// this issue" gesture is distinguished from "the label/open-state merely
// still happens to be set" — an Issue's plain State/Labels fields (fetched
// via GetIssue) carry no timestamp for when they last changed.
type IssueEvent struct {
	ID        int64     `json:"id"`
	Event     string    `json:"event"` // "labeled", "unlabeled", "closed", "reopened", ...
	CreatedAt time.Time `json:"created_at"`
	// Label is only populated by GitHub for "labeled"/"unlabeled" events.
	Label *Label `json:"label,omitempty"`
	// Actor is who performed the action (GH-6177): the daemon's own retry path
	// labels as the authenticated token's login.
	Actor *User `json:"actor,omitempty"`
}

// TimelineEvent represents one entry of a GitHub issue's Timeline API (the
// `/issues/{number}/timeline` endpoint) — a superset of IssueEvent's classic
// Events API that additionally surfaces comments, cross-references, and,
// critically, an "edited" event for body/title edits. GH-5381: the classic
// Events API (ListIssueEvents/IssueEvent above) never emits "edited" at all
// (confirmed live during the GH-5376 incident), so a genuine operator
// body-edit re-arm gesture is only observable via this endpoint. Actor is
// who performed the action, letting callers tell a bot's own edit (e.g. an
// autopilot-meta footer write) apart from a deliberate operator edit.
type TimelineEvent struct {
	Event     string    `json:"event"`
	CreatedAt time.Time `json:"created_at"`
	Actor     *User     `json:"actor,omitempty"`
	Label     *Label    `json:"label,omitempty"`
}

// doRequest performs an HTTP request to the GitHub API with automatic retry on
// transient errors (429, 5xx, network failures). The request body is buffered
// once before the retry loop so it can be replayed on each attempt.
func (c *Client) doRequest(ctx context.Context, method, path string, body interface{}, result interface{}) error {
	return c.doRequestAccept(ctx, method, path, "application/vnd.github+json", body, result)
}

// doRequestAccept is doRequest with a caller-chosen Accept header. When result
// is a *string the response body is stored verbatim instead of JSON-decoded,
// which is how the raw diff media type is read.
func (c *Client) doRequestAccept(ctx context.Context, method, path, accept string, body interface{}, result interface{}) error {
	var bodyBytes []byte
	if body != nil {
		var err error
		bodyBytes, err = json.Marshal(body)
		if err != nil {
			return fmt.Errorf("failed to marshal request body: %w", err)
		}
	}

	return c.doWithAuthRetry(func() error {
		return WithRetryVoid(ctx, func() error {
			var bodyReader io.Reader
			if bodyBytes != nil {
				bodyReader = bytes.NewReader(bodyBytes)
			}

			req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, bodyReader)
			if err != nil {
				return fmt.Errorf("failed to create request: %w", err)
			}

			token, err := c.resolveToken(ctx)
			if err != nil {
				return err
			}
			req.Header.Set("Accept", accept)
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
			if bodyBytes != nil {
				req.Header.Set("Content-Type", "application/json")
			}

			resp, err := c.httpClient.Do(req)
			if err != nil {
				return fmt.Errorf("failed to execute request: %w", redact.Error(err, token))
			}
			defer func() { _ = resp.Body.Close() }()

			respBody, err := io.ReadAll(resp.Body)
			if err != nil {
				return fmt.Errorf("failed to read response: %w", err)
			}

			if resp.StatusCode < 200 || resp.StatusCode >= 300 {
				msg := redact.Text(string(respBody), token)
				if resp.StatusCode == http.StatusUnauthorized {
					return &AuthError{Message: msg}
				}
				if resp.StatusCode == http.StatusTooManyRequests {
					return &RateLimitError{
						StatusCode: http.StatusTooManyRequests,
						RetryAfter: parseRetryAfterHeader(resp.Header),
						Message:    msg,
					}
				}
				if resp.StatusCode == http.StatusForbidden {
					msgLower := strings.ToLower(msg)
					isRateLimit := resp.Header.Get("X-RateLimit-Remaining") == "0" ||
						strings.Contains(msgLower, "secondary rate limit") ||
						strings.Contains(msgLower, "rate limit exceeded")
					if isRateLimit {
						return &RateLimitError{
							StatusCode: http.StatusForbidden,
							RetryAfter: parseRetryAfterHeader(resp.Header),
							Message:    msg,
						}
					}
				}
				return &APIError{StatusCode: resp.StatusCode, Message: msg}
			}

			if raw, ok := result.(*string); ok {
				*raw = string(respBody)
				return nil
			}
			if result != nil && len(respBody) > 0 {
				if err := json.Unmarshal(respBody, result); err != nil {
					return fmt.Errorf("failed to parse response: %w", err)
				}
			}

			return nil
		}, c.retryOpts)
	})
}

// GetIssue fetches an issue by owner, repo, and number
func (c *Client) GetIssue(ctx context.Context, owner, repo string, number int) (*Issue, error) {
	path := fmt.Sprintf("/repos/%s/%s/issues/%d", owner, repo, number)
	var issue Issue
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &issue); err != nil {
		return nil, err
	}
	return &issue, nil
}

// ListIssueComments returns all comments on an issue or PR.
func (c *Client) ListIssueComments(ctx context.Context, owner, repo string, number int) ([]*Comment, error) {
	path := fmt.Sprintf("/repos/%s/%s/issues/%d/comments", owner, repo, number)
	var comments []*Comment
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &comments); err != nil {
		return nil, err
	}
	return comments, nil
}

// SecretScanningAlert is one GitHub secret-scanning alert. It decodes only the
// fields needed to route the alert to a person. The API's "secret" field (the
// live credential) is deliberately absent, so it can never be logged, stored or
// put in an event (GH-6264).
type SecretScanningAlert struct {
	Number                 int       `json:"number"`
	SecretType             string    `json:"secret_type"`
	SecretTypeDisplayName  string    `json:"secret_type_display_name"`
	CreatedAt              time.Time `json:"created_at"`
	UpdatedAt              time.Time `json:"updated_at"`
	HTMLURL                string    `json:"html_url"`
	PushProtectionBypassed bool      `json:"push_protection_bypassed"`
}

// maxSecretScanningPages caps ListSecretScanningAlerts pagination (100 per page).
const maxSecretScanningPages = 50

// ListSecretScanningAlerts returns a repository's secret-scanning alerts in the
// given state ("open", "resolved"; empty means all), paginated at 100 per page.
// A 403 or 404 comes back as *APIError: the token lacks the permission
// (secret_scanning_alerts: read for a GitHub App, security_events or repo scope
// for a token) or scanning is off for the repository.
func (c *Client) ListSecretScanningAlerts(ctx context.Context, owner, repo, state string) ([]*SecretScanningAlert, error) {
	alerts, _, err := c.ListSecretScanningAlertsCapped(ctx, owner, repo, state)
	return alerts, err
}

// ListSecretScanningAlertsCapped is ListSecretScanningAlerts that also reports
// whether pagination stopped at the page cap with more alerts left (checked
// with one probe request past the cap), so the returned list is partial
// (GH-6273, GH-6279).
func (c *Client) ListSecretScanningAlertsCapped(ctx context.Context, owner, repo, state string) ([]*SecretScanningAlert, bool, error) {
	const perPage = 100

	var alerts []*SecretScanningAlert
	// One page past the cap is only a probe: a repo with exactly the capped
	// number of alerts is complete, so the list is partial only when that extra
	// page holds more (GH-6279).
	for page := 1; page <= maxSecretScanningPages+1; page++ {
		path := fmt.Sprintf("/repos/%s/%s/secret-scanning/alerts?", owner, repo)
		if state != "" {
			path += "state=" + url.QueryEscape(state) + "&"
		}
		path += fmt.Sprintf("per_page=%d&page=%d", perPage, page)
		var batch []*SecretScanningAlert
		if err := c.doRequest(ctx, http.MethodGet, path, nil, &batch); err != nil {
			return nil, false, err
		}
		if page > maxSecretScanningPages {
			return alerts, len(batch) > 0, nil
		}
		alerts = append(alerts, batch...)
		if len(batch) < perPage {
			return alerts, false, nil
		}
	}
	return alerts, false, nil // unreachable: the probe page returns
}

// ListIssueEvents returns an issue's timeline events (labeled, unlabeled,
// closed, reopened, ...), oldest first. Single page at the max per_page
// (100) — GH-5139's only caller probes a specific, individually-cancelled
// task's issue, a rare/manual code path rather than a hot poll loop, so
// full pagination for issues with >100 lifecycle events is not pursued;
// document the limitation at the call site if it ever matters in practice.
func (c *Client) ListIssueEvents(ctx context.Context, owner, repo string, number int) ([]*IssueEvent, error) {
	path := fmt.Sprintf("/repos/%s/%s/issues/%d/events?per_page=100", owner, repo, number)
	var events []*IssueEvent
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &events); err != nil {
		return nil, err
	}
	return events, nil
}

// ListIssueTimeline returns an issue's Timeline API entries, oldest first —
// see TimelineEvent's doc comment for why this exists alongside
// ListIssueEvents rather than replacing it (only this endpoint emits
// "edited"). Single page at the max per_page (100), same rationale as
// ListIssueEvents: this is a re-arm probe call gated behind repickBackoff,
// not a hot poll loop.
func (c *Client) ListIssueTimeline(ctx context.Context, owner, repo string, number int) ([]*TimelineEvent, error) {
	path := fmt.Sprintf("/repos/%s/%s/issues/%d/timeline?per_page=100", owner, repo, number)
	var events []*TimelineEvent
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &events); err != nil {
		return nil, err
	}
	return events, nil
}

// doTextRequest is doRequest for every method that posts free text to GitHub
// (comments, issues, PRs, releases, check runs). GH-6263, GH-6272: a registered
// secret value or secret shape never reaches a public text field, so the
// payload is masked here, in one place, instead of at each call site.
func (c *Client) doTextRequest(ctx context.Context, method, path string, payload, result any) error {
	return c.doRequest(ctx, method, path, redactTextPayload(payload), result)
}

// textPayloadKeys are the free-text keys of a map[string]string payload.
var textPayloadKeys = map[string]bool{"body": true, "title": true, "commit_title": true}

// redactTextPayload returns payload with the free-text fields masked. It copies
// the typed inputs, so the caller's struct is left as it was.
func redactTextPayload(payload any) any {
	switch p := payload.(type) {
	case map[string]string:
		out := make(map[string]string, len(p))
		for k, v := range p {
			// Only the free-text keys: merge_method, event and state are fixed
			// vocabulary and stay as sent.
			if textPayloadKeys[k] {
				v = secretpatterns.Redact(v)
			}
			out[k] = v
		}
		return out
	case *IssueInput:
		if p == nil {
			return p
		}
		cp := *p
		cp.Title, cp.Body = secretpatterns.Redact(cp.Title), secretpatterns.Redact(cp.Body)
		return &cp
	case *PullRequestInput:
		if p == nil {
			return p
		}
		cp := *p
		cp.Title, cp.Body = secretpatterns.Redact(cp.Title), secretpatterns.Redact(cp.Body)
		return &cp
	case *ReleaseInput:
		if p == nil {
			return p
		}
		cp := *p
		cp.Name, cp.Body = secretpatterns.Redact(cp.Name), secretpatterns.Redact(cp.Body)
		return &cp
	case *CommitStatus:
		if p == nil {
			return p
		}
		cp := *p
		cp.Description = secretpatterns.Redact(cp.Description)
		return &cp
	case *CheckRun:
		if p == nil {
			return p
		}
		cp := *p // Name is the check's identity, not free text: left as it is
		if p.Output != nil {
			out := *p.Output
			out.Title, out.Summary, out.Text = secretpatterns.Redact(out.Title), secretpatterns.Redact(out.Summary), secretpatterns.Redact(out.Text)
			cp.Output = &out
		}
		return &cp
	}
	return payload
}

// AddComment adds a comment to an issue
func (c *Client) AddComment(ctx context.Context, owner, repo string, number int, body string) (*Comment, error) {
	path := fmt.Sprintf("/repos/%s/%s/issues/%d/comments", owner, repo, number)
	var comment Comment
	if err := c.doTextRequest(ctx, http.MethodPost, path, map[string]string{"body": body}, &comment); err != nil {
		return nil, err
	}
	return &comment, nil
}

// AddLabels adds labels to an issue
func (c *Client) AddLabels(ctx context.Context, owner, repo string, number int, labels []string) error {
	path := fmt.Sprintf("/repos/%s/%s/issues/%d/labels", owner, repo, number)
	reqBody := map[string][]string{"labels": labels}
	return c.doRequest(ctx, http.MethodPost, path, reqBody, nil)
}

// RemoveLabel removes a label from an issue. A 404 of the API returns nil:
// the label is not on the issue, the end state the caller wants. GitHub
// answers that 404 with a JSON body, so the check reads the status of the
// typed APIError, not the error text (GH-7072).
func (c *Client) RemoveLabel(ctx context.Context, owner, repo string, number int, label string) error {
	// GitHub API is case-sensitive for label names in URL path, normalize to lowercase
	path := fmt.Sprintf("/repos/%s/%s/issues/%d/labels/%s", owner, repo, number, strings.ToLower(label))
	err := c.doRequest(ctx, http.MethodDelete, path, nil, nil)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound {
		return nil
	}
	return err
}

// UpdateIssueState updates an issue's state (open/closed)
func (c *Client) UpdateIssueState(ctx context.Context, owner, repo string, number int, state string) error {
	path := fmt.Sprintf("/repos/%s/%s/issues/%d", owner, repo, number)
	reqBody := map[string]string{"state": state}
	return c.doRequest(ctx, http.MethodPatch, path, reqBody, nil)
}

// GetRepository fetches repository info
func (c *Client) GetRepository(ctx context.Context, owner, repo string) (*Repository, error) {
	path := fmt.Sprintf("/repos/%s/%s", owner, repo)
	var repository Repository
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &repository); err != nil {
		return nil, err
	}
	return &repository, nil
}

// CreateCommitStatus creates a status for a specific commit SHA
// The context parameter allows multiple statuses per commit (e.g., "ci/build", "pilot/execution")
func (c *Client) CreateCommitStatus(ctx context.Context, owner, repo, sha string, status *CommitStatus) (*CommitStatus, error) {
	path := fmt.Sprintf("/repos/%s/%s/statuses/%s", owner, repo, sha)
	var result CommitStatus
	if err := c.doTextRequest(ctx, http.MethodPost, path, status, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// CreateCheckRun creates a check run for the GitHub Checks API
// Requires a GitHub App token with checks:write permission
func (c *Client) CreateCheckRun(ctx context.Context, owner, repo string, checkRun *CheckRun) (*CheckRun, error) {
	path := fmt.Sprintf("/repos/%s/%s/check-runs", owner, repo)
	var result CheckRun
	if err := c.doTextRequest(ctx, http.MethodPost, path, checkRun, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// UpdateCheckRun updates an existing check run
func (c *Client) UpdateCheckRun(ctx context.Context, owner, repo string, checkRunID int64, checkRun *CheckRun) (*CheckRun, error) {
	path := fmt.Sprintf("/repos/%s/%s/check-runs/%d", owner, repo, checkRunID)
	var result CheckRun
	if err := c.doTextRequest(ctx, http.MethodPatch, path, checkRun, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// CreatePullRequest creates a new pull request
func (c *Client) CreatePullRequest(ctx context.Context, owner, repo string, input *PullRequestInput) (*PullRequest, error) {
	path := fmt.Sprintf("/repos/%s/%s/pulls", owner, repo)
	var result PullRequest
	if err := c.doTextRequest(ctx, http.MethodPost, path, input, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// RequestReviewers requests reviewers for a pull request.
// reviewers are individual GitHub usernames, teamReviewers are team slugs.
func (c *Client) RequestReviewers(ctx context.Context, owner, repo string, number int, reviewers, teamReviewers []string) error {
	if len(reviewers) == 0 && len(teamReviewers) == 0 {
		return nil
	}
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/requested_reviewers", owner, repo, number)
	body := map[string][]string{}
	if len(reviewers) > 0 {
		body["reviewers"] = reviewers
	}
	if len(teamReviewers) > 0 {
		body["team_reviewers"] = teamReviewers
	}
	return c.doRequest(ctx, http.MethodPost, path, body, nil)
}

// GetPullRequest fetches a pull request by number
func (c *Client) GetPullRequest(ctx context.Context, owner, repo string, number int) (*PullRequest, error) {
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d", owner, repo, number)
	var result PullRequest
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// ClosePullRequest closes a pull request without merging.
// Used by autopilot to close failed PRs so the sequential poller can unblock.
func (c *Client) ClosePullRequest(ctx context.Context, owner, repo string, number int) error {
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d", owner, repo, number)
	payload := map[string]string{"state": "closed"}
	return c.doRequest(ctx, http.MethodPatch, path, payload, nil)
}

// AddPRComment adds a comment to a pull request (issue comment API)
// For review comments on specific lines, use CreatePRReviewComment instead
func (c *Client) AddPRComment(ctx context.Context, owner, repo string, number int, body string) (*PRComment, error) {
	// PRs use the issues API for general comments
	path := fmt.Sprintf("/repos/%s/%s/issues/%d/comments", owner, repo, number)
	reqBody := map[string]string{"body": body}
	var result PRComment
	if err := c.doTextRequest(ctx, http.MethodPost, path, reqBody, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// ListIssues lists issues for a repository with optional filters
// Note: Labels are filtered case-insensitively in Go code after fetching,
// because GitHub API label queries are case-sensitive.
func (c *Client) ListIssues(ctx context.Context, owner, repo string, opts *ListIssuesOptions) ([]*Issue, error) {
	const perPage = 100
	const maxPages = 50

	// Build query parameters (pagination is added per-page below).
	// Note: We intentionally skip passing labels to the API because GitHub's
	// label query is case-sensitive. Instead, we filter in code after fetching.
	params := []string{}
	var filterLabels []string
	if opts != nil {
		filterLabels = opts.Labels // Save for post-fetch filtering
		if opts.State != "" {
			params = append(params, "state="+opts.State)
		}
		if opts.Sort != "" {
			params = append(params, "sort="+opts.Sort)
		}
		if !opts.Since.IsZero() {
			params = append(params, "since="+opts.Since.Format(time.RFC3339))
		}
	}
	baseQuery := strings.Join(params, "&")

	// Paginate (GitHub defaults to 30/page, caps at 100). Without this the
	// candidate set was silently truncated to the first ~30 issues, breaking the
	// oldest-first dispatch contract on repos with more open issues. TASK-346 (C6).
	var issues []*Issue
	for page := 1; page <= maxPages; page++ {
		path := fmt.Sprintf("/repos/%s/%s/issues?per_page=%d&page=%d", owner, repo, perPage, page)
		if baseQuery != "" {
			path += "&" + baseQuery
		}
		var batch []*Issue
		if err := c.doRequest(ctx, http.MethodGet, path, nil, &batch); err != nil {
			return nil, err
		}
		issues = append(issues, batch...)
		if len(batch) < perPage {
			break
		}
	}

	// Filter by labels case-insensitively
	if len(filterLabels) > 0 {
		var filtered []*Issue
		for _, issue := range issues {
			hasAllLabels := true
			for _, wantLabel := range filterLabels {
				if !HasLabel(issue, wantLabel) {
					hasAllLabels = false
					break
				}
			}
			if hasAllLabels {
				filtered = append(filtered, issue)
			}
		}
		return filtered, nil
	}

	return issues, nil
}

// HasLabel checks if an issue has a specific label (case-insensitive)
func HasLabel(issue *Issue, labelName string) bool {
	for _, label := range issue.Labels {
		if strings.EqualFold(label.Name, labelName) {
			return true
		}
	}
	return false
}

// MergePullRequest merges a pull request
// method can be "merge", "squash", or "rebase" (use MergeMethod* constants)
// commitTitle is optional - if empty, GitHub uses the default
// expectedHeadSHA is optional - when set, the body holds sha and GitHub
// refuses the merge with status 409 (an *APIError) when the head of the pull
// request is no longer that commit (GH-6988)
func (c *Client) MergePullRequest(ctx context.Context, owner, repo string, number int, method, commitTitle, expectedHeadSHA string) error {
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/merge", owner, repo, number)

	body := map[string]string{
		"merge_method": method,
	}
	if commitTitle != "" {
		body["commit_title"] = commitTitle
	}
	if expectedHeadSHA != "" {
		body["sha"] = expectedHeadSHA
	}

	return c.doTextRequest(ctx, http.MethodPut, path, body, nil)
}

// GetCombinedStatus gets combined status for a commit SHA
// Returns the combined state of all statuses for the commit
func (c *Client) GetCombinedStatus(ctx context.Context, owner, repo, sha string) (*CombinedStatus, error) {
	path := fmt.Sprintf("/repos/%s/%s/commits/%s/status", owner, repo, sha)

	var status CombinedStatus
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &status); err != nil {
		return nil, err
	}

	return &status, nil
}

// ListCheckRuns lists check runs for a commit SHA
// Returns check runs from GitHub Actions and other check suites
func (c *Client) ListCheckRuns(ctx context.Context, owner, repo, sha string) (*CheckRunsResponse, error) {
	path := fmt.Sprintf("/repos/%s/%s/commits/%s/check-runs", owner, repo, sha)

	var result CheckRunsResponse
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &result); err != nil {
		return nil, err
	}

	return &result, nil
}

// ApprovePullRequest creates an approval review on a PR
// body is the optional review comment
func (c *Client) ApprovePullRequest(ctx context.Context, owner, repo string, number int, body string) error {
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/reviews", owner, repo, number)

	payload := map[string]string{
		"event": ReviewEventApprove,
	}
	if body != "" {
		payload["body"] = body
	}

	return c.doTextRequest(ctx, http.MethodPost, path, payload, nil)
}

// IssueInput is the input for creating a new issue
type IssueInput struct {
	Title  string   `json:"title"`
	Body   string   `json:"body"`
	Labels []string `json:"labels,omitempty"`
}

// CreateIssue creates a new issue in a repository
func (c *Client) CreateIssue(ctx context.Context, owner, repo string, input *IssueInput) (*Issue, error) {
	path := fmt.Sprintf("/repos/%s/%s/issues", owner, repo)
	var issue Issue
	if err := c.doTextRequest(ctx, http.MethodPost, path, input, &issue); err != nil {
		return nil, err
	}
	return &issue, nil
}

// GetBranch fetches information about a branch
func (c *Client) GetBranch(ctx context.Context, owner, repo, branch string) (*Branch, error) {
	path := fmt.Sprintf("/repos/%s/%s/branches/%s", owner, repo, url.PathEscape(branch))
	var result Branch
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// ListBranches returns every branch whose name starts with prefix, via
// GET /repos/{o}/{r}/git/matching-refs/heads/{prefix}.
//
// Decision: a single request, no page loop. The matching-refs endpoint ignores
// per_page and page and returns the full list every time (verified live
// 2026-10-20: per_page=1 and page=2 both return all refs, no Link header), so
// paging would re-fetch the identical list up to the cap and multiply every
// branch. Names are de-duplicated anyway so a repeated entry can never be
// processed twice.
func (c *Client) ListBranches(ctx context.Context, owner, repo, prefix string) ([]BranchRef, error) {
	path := fmt.Sprintf("/repos/%s/%s/git/matching-refs/heads/%s", owner, repo, prefix)
	var batch []struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &batch); err != nil {
		return nil, err
	}

	seen := make(map[string]struct{}, len(batch))
	all := make([]BranchRef, 0, len(batch))
	for _, r := range batch {
		name := strings.TrimPrefix(r.Ref, "refs/heads/")
		// matching-refs is a prefix match on the ref; re-check so a
		// server that ignores the prefix can never widen the result.
		if !strings.HasPrefix(name, prefix) {
			continue
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		all = append(all, BranchRef{Name: name, SHA: r.Object.SHA})
	}
	return all, nil
}

// ListPullRequests lists pull requests for a repository.
// state can be "open", "closed", or "all".
// Results are paginated at 100 per page (GitHub default is 30). A safety cap
// of 50 pages (5 000 PRs) prevents runaway loops on very large repos.
func (c *Client) ListPullRequests(ctx context.Context, owner, repo, state string) ([]*PullRequest, error) {
	const perPage = 100
	const maxPages = 50

	var all []*PullRequest
	for page := 1; page <= maxPages; page++ {
		path := fmt.Sprintf("/repos/%s/%s/pulls?state=%s&per_page=%d&page=%d", owner, repo, state, perPage, page)
		var batch []*PullRequest
		if err := c.doRequest(ctx, http.MethodGet, path, nil, &batch); err != nil {
			return nil, err
		}
		all = append(all, batch...)
		if len(batch) < perPage {
			break
		}
	}
	return all, nil
}

// CreateRelease creates a new release
func (c *Client) CreateRelease(ctx context.Context, owner, repo string, input *ReleaseInput) (*Release, error) {
	path := fmt.Sprintf("/repos/%s/%s/releases", owner, repo)
	var result Release
	if err := c.doTextRequest(ctx, http.MethodPost, path, input, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// CreateGitTag creates a lightweight git tag via the GitHub API.
// This creates only the tag ref, not a GitHub Release — letting GoReleaser
// handle the full release creation with binary assets on tag push.
func (c *Client) CreateGitTag(ctx context.Context, owner, repo, tag, sha string) error {
	path := fmt.Sprintf("/repos/%s/%s/git/refs", owner, repo)
	body := map[string]string{
		"ref": "refs/tags/" + tag,
		"sha": sha,
	}
	return c.doRequest(ctx, http.MethodPost, path, body, nil)
}

// GetLatestRelease gets the latest published release
// Returns nil, nil if no releases exist
func (c *Client) GetLatestRelease(ctx context.Context, owner, repo string) (*Release, error) {
	path := fmt.Sprintf("/repos/%s/%s/releases/latest", owner, repo)
	var result Release
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &result); err != nil {
		// 404 means no releases exist - return nil, nil
		if isNotFoundError(err) {
			return nil, nil
		}
		return nil, err
	}
	return &result, nil
}

// GetReleaseByTag fetches a release by its tag name.
// Returns nil, nil if no release exists for the given tag (404).
func (c *Client) GetReleaseByTag(ctx context.Context, owner, repo, tag string) (*Release, error) {
	path := fmt.Sprintf("/repos/%s/%s/releases/tags/%s", owner, repo, tag)
	var result Release
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &result); err != nil {
		if isNotFoundError(err) {
			return nil, nil
		}
		return nil, err
	}
	return &result, nil
}

// UpdateRelease updates an existing release (e.g. to enrich the body with a summary).
func (c *Client) UpdateRelease(ctx context.Context, owner, repo string, releaseID int64, input *ReleaseInput) (*Release, error) {
	path := fmt.Sprintf("/repos/%s/%s/releases/%d", owner, repo, releaseID)
	var result Release
	if err := c.doTextRequest(ctx, http.MethodPatch, path, input, &result); err != nil {
		return nil, err
	}
	return &result, nil
}

// ListReleases lists releases for a repository (newest first)
func (c *Client) ListReleases(ctx context.Context, owner, repo string, perPage int) ([]*Release, error) {
	path := fmt.Sprintf("/repos/%s/%s/releases?per_page=%d", owner, repo, perPage)
	var result []*Release
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &result); err != nil {
		return nil, err
	}
	return result, nil
}

// ListTags lists repository tags (newest first)
func (c *Client) ListTags(ctx context.Context, owner, repo string, perPage int) ([]*Tag, error) {
	path := fmt.Sprintf("/repos/%s/%s/tags?per_page=%d", owner, repo, perPage)
	var result []*Tag
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &result); err != nil {
		return nil, err
	}
	return result, nil
}

// GetTagForSHA returns the tag name if a tag exists at the given SHA, or empty string if none.
// Paginates exhaustively (100 per page, up to 50 pages = 5 000 tags) so a SHA beyond the
// first 20 newest tags is still found. Used to detect if a commit has already been tagged.
func (c *Client) GetTagForSHA(ctx context.Context, owner, repo, sha string) (string, error) {
	const perPage = 100
	const maxPages = 50
	for page := 1; page <= maxPages; page++ {
		path := fmt.Sprintf("/repos/%s/%s/tags?per_page=%d&page=%d", owner, repo, perPage, page)
		var batch []*Tag
		if err := c.doRequest(ctx, http.MethodGet, path, nil, &batch); err != nil {
			return "", err
		}
		for _, tag := range batch {
			if tag.Commit.SHA == sha {
				return tag.Name, nil
			}
		}
		if len(batch) < perPage {
			break
		}
	}
	return "", nil
}

// GetPRCommits returns all commits in a pull request
func (c *Client) GetPRCommits(ctx context.Context, owner, repo string, prNumber int) ([]*Commit, error) {
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/commits?per_page=100", owner, repo, prNumber)
	var result []*Commit
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &result); err != nil {
		return nil, err
	}
	return result, nil
}

// CompareCommits compares two commits and returns commits between them
func (c *Client) CompareCommits(ctx context.Context, owner, repo, base, head string) ([]*Commit, error) {
	path := fmt.Sprintf("/repos/%s/%s/compare/%s...%s", owner, repo, base, head)
	var result struct {
		Commits []*Commit `json:"commits"`
	}
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &result); err != nil {
		return nil, err
	}
	return result.Commits, nil
}

// CompareDiff returns the unified diff of base...head as GitHub renders it
// (media type application/vnd.github.diff).
func (c *Client) CompareDiff(ctx context.Context, owner, repo, base, head string) (string, error) {
	path := fmt.Sprintf("/repos/%s/%s/compare/%s...%s", owner, repo, base, head)
	var diff string
	if err := c.doRequestAccept(ctx, http.MethodGet, path, "application/vnd.github.diff", nil, &diff); err != nil {
		return "", err
	}
	return diff, nil
}

// GetCommitFirstParent returns the SHA of a commit's first parent, which for a
// squash or merge-commit merge is the base branch tip the PR landed on.
func (c *Client) GetCommitFirstParent(ctx context.Context, owner, repo, sha string) (string, error) {
	path := fmt.Sprintf("/repos/%s/%s/commits/%s", owner, repo, sha)
	var result struct {
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
	}
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &result); err != nil {
		return "", err
	}
	if len(result.Parents) == 0 {
		return "", fmt.Errorf("commit %s has no parent", sha)
	}
	return result.Parents[0].SHA, nil
}

// ClosingIssueNumbers returns the numbers of the issues in owner/repo that a
// pull request closes (GitHub's closingIssuesReferences), in GitHub's order.
// Issues from other repositories are left out.
func (c *Client) ClosingIssueNumbers(ctx context.Context, owner, repo string, prNumber int) ([]int, error) {
	const query = `query($owner: String!, $repo: String!, $pr: Int!) {
  repository(owner: $owner, name: $repo) {
    pullRequest(number: $pr) {
      closingIssuesReferences(first: 10) {
        nodes { number repository { nameWithOwner } }
      }
    }
  }
}`
	var result struct {
		Repository struct {
			PullRequest struct {
				ClosingIssuesReferences struct {
					Nodes []struct {
						Number     int `json:"number"`
						Repository struct {
							NameWithOwner string `json:"nameWithOwner"`
						} `json:"repository"`
					} `json:"nodes"`
				} `json:"closingIssuesReferences"`
			} `json:"pullRequest"`
		} `json:"repository"`
	}
	vars := map[string]interface{}{"owner": owner, "repo": repo, "pr": prNumber}
	if err := c.ExecuteGraphQL(ctx, query, vars, &result); err != nil {
		return nil, err
	}
	var nums []int
	for _, n := range result.Repository.PullRequest.ClosingIssuesReferences.Nodes {
		if strings.EqualFold(n.Repository.NameWithOwner, owner+"/"+repo) {
			nums = append(nums, n.Number)
		}
	}
	return nums, nil
}

// CompareStatus returns GitHub's relationship of head to base for base...head:
// one of "ahead", "behind", "identical", or "diverged". It is the cheapest way
// to ask "is base an ancestor of head?" — base...head is "ahead" when head
// contains base plus more commits, and "identical" when they are the same
// commit. Used to detect a commit already covered by an existing release tag.
func (c *Client) CompareStatus(ctx context.Context, owner, repo, base, head string) (string, error) {
	path := fmt.Sprintf("/repos/%s/%s/compare/%s...%s", owner, repo, base, head)
	var result struct {
		Status string `json:"status"`
	}
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &result); err != nil {
		return "", err
	}
	return result.Status, nil
}

// GetJobLogs fetches the logs for a GitHub Actions job (check run).
// Uses GET /repos/{owner}/{repo}/actions/jobs/{job_id}/logs which returns
// a 302 redirect to a log download URL. Returns the raw log text.
// GH-1567: Used to include CI error logs in autopilot fix issues.
func (c *Client) GetJobLogs(ctx context.Context, owner, repo string, jobID int64) (string, error) {
	path := fmt.Sprintf("/repos/%s/%s/actions/jobs/%d/logs", owner, repo, jobID)

	var logs string
	err := c.doWithAuthRetry(func() error {
		body, err := c.getJobLogsOnce(ctx, path)
		if err != nil {
			return err
		}
		logs = body
		return nil
	})
	return logs, err
}

// getJobLogsOnce performs a single, non-retried GetJobLogs request. Split
// out so GetJobLogs can wrap it in doWithAuthRetry (GH-4754): a 401 here
// means the App-minted token behind c.tokenFunc was revoked early, and
// without the wrapper's invalidate-and-retry-once this endpoint would keep
// resending the same revoked token every poll until it naturally expired.
func (c *Client) getJobLogsOnce(ctx context.Context, path string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.baseURL+path, nil)
	if err != nil {
		return "", fmt.Errorf("failed to create request: %w", err)
	}

	token, err := c.resolveToken(ctx)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("failed to execute request: %w", redact.Error(err, token))
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("failed to read log response: %w", err)
	}

	if resp.StatusCode == http.StatusUnauthorized {
		return "", &AuthError{Message: redact.Text(string(body), token)}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("API error (status %d) fetching job logs", resp.StatusCode)
	}

	return string(body), nil
}

// GetWorkflowRunIDForJob fetches a single GitHub Actions job by ID and
// returns the workflow run ID it belongs to.
// Uses GET /repos/{owner}/{repo}/actions/jobs/{job_id} (delegates to
// GetWorkflowJob in jobs.go) and extracts .run_id.
// GH-4532: autopilot's rerun-failed-jobs flow only has the job ID from a
// failing check run, but RerunFailedJobs operates on the run, not the job.
func (c *Client) GetWorkflowRunIDForJob(ctx context.Context, owner, repo string, jobID int64) (int64, error) {
	job, err := c.GetWorkflowJob(ctx, owner, repo, jobID)
	if err != nil {
		return 0, err
	}
	return job.RunID, nil
}

// RerunFailedJobs re-runs only the failed jobs in a workflow run, leaving
// jobs that already succeeded untouched.
// Uses POST /repos/{owner}/{repo}/actions/runs/{run_id}/rerun-failed-jobs,
// which returns 201 Created with an empty body on success.
// GH-4532: lets autopilot recover a run with a flaky/transient job failure
// without re-running the entire workflow.
func (c *Client) RerunFailedJobs(ctx context.Context, owner, repo string, runID int64) error {
	path := fmt.Sprintf("/repos/%s/%s/actions/runs/%d/rerun-failed-jobs", owner, repo, runID)
	return c.doRequest(ctx, http.MethodPost, path, nil, nil)
}

// isNotFoundError checks if error is a 404 not found error
func isNotFoundError(err error) bool {
	if err == nil {
		return false
	}
	errStr := err.Error()
	return len(errStr) >= 21 && errStr[:21] == "API error (status 404"
}

// isUnprocessableError checks if error is a 422 unprocessable entity error
func isUnprocessableError(err error) bool {
	if err == nil {
		return false
	}
	errStr := err.Error()
	return len(errStr) >= 21 && errStr[:21] == "API error (status 422"
}

// UpdateRef creates or updates a branch ref to point at the given SHA.
// Uses PATCH /repos/{owner}/{repo}/git/refs/heads/{branch} with force=true.
// If the ref does not exist, falls back to creating it via POST.
func (c *Client) UpdateRef(ctx context.Context, owner, repo, branch, sha string) error {
	path := fmt.Sprintf("/repos/%s/%s/git/refs/heads/%s", owner, repo, url.PathEscape(branch))
	body := map[string]interface{}{
		"sha":   sha,
		"force": true,
	}
	err := c.doRequest(ctx, http.MethodPatch, path, body, nil)
	if err == nil {
		return nil
	}
	// If the ref doesn't exist yet, create it
	if isUnprocessableError(err) || isNotFoundError(err) {
		createPath := fmt.Sprintf("/repos/%s/%s/git/refs", owner, repo)
		createBody := map[string]string{
			"ref": "refs/heads/" + branch,
			"sha": sha,
		}
		return c.doRequest(ctx, http.MethodPost, createPath, createBody, nil)
	}
	return err
}

// DeleteBranch deletes a branch from the repository.
// GitHub API: DELETE /repos/{owner}/{repo}/git/refs/heads/{branch}
// Returns nil on success, or if the branch was already deleted (404/422).
func (c *Client) DeleteBranch(ctx context.Context, owner, repo, branch string) error {
	path := fmt.Sprintf("/repos/%s/%s/git/refs/heads/%s", owner, repo, url.PathEscape(branch))
	err := c.doRequest(ctx, http.MethodDelete, path, nil, nil)
	// 404 = branch doesn't exist, 422 = branch already deleted
	// Both are success cases for cleanup
	if isNotFoundError(err) || isUnprocessableError(err) {
		return nil
	}
	return err
}

// ListPullRequestReviews lists all reviews for a pull request
func (c *Client) ListPullRequestReviews(ctx context.Context, owner, repo string, number int) ([]*PullRequestReview, error) {
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/reviews", owner, repo, number)
	var result []*PullRequestReview
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &result); err != nil {
		return nil, err
	}
	return result, nil
}

// PRFile represents a file changed in a pull request.
type PRFile struct {
	Filename  string `json:"filename"`
	Status    string `json:"status"` // "added", "removed", "modified", "renamed"
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
}

// ListPullRequestFiles returns the list of files changed in a pull request.
func (c *Client) ListPullRequestFiles(ctx context.Context, owner, repo string, number int) ([]*PRFile, error) {
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/files", owner, repo, number)
	var result []*PRFile
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &result); err != nil {
		return nil, err
	}
	return result, nil
}

// HasApprovalReview reports whether an open PR carries a current approval.
// Returns (hasApproval, approverLogin, error).
//
// Only the latest review from each user is considered, and it counts only when
// it is APPROVED on the PR's current head SHA. A PR that is not open never
// resolves, and an approval submitted on an older commit (head moved since) is
// ignored: it covers code the reviewer never saw.
func (c *Client) HasApprovalReview(ctx context.Context, owner, repo string, number int) (bool, string, error) {
	pr, err := c.GetPullRequest(ctx, owner, repo, number)
	if err != nil {
		return false, "", err
	}
	if pr.State != "open" {
		slog.Info("ignoring approval: PR is not open",
			slog.String("owner", owner), slog.String("repo", repo), slog.Int("number", number),
			slog.String("state", pr.State), slog.String("head_sha", pr.Head.SHA))
		return false, "", nil
	}

	reviews, err := c.ListPullRequestReviews(ctx, owner, repo, number)
	if err != nil {
		return false, "", err
	}

	// Track latest review per user, preserving first-seen order so the
	// returned approver is deterministic.
	latestReviews := make(map[string]*PullRequestReview)
	var logins []string
	for _, review := range reviews {
		if _, seen := latestReviews[review.User.Login]; !seen {
			logins = append(logins, review.User.Login)
		}
		latestReviews[review.User.Login] = review
	}

	for _, login := range logins {
		review := latestReviews[login]
		if review.State != ReviewStateApproved {
			continue
		}
		if review.CommitID != pr.Head.SHA {
			slog.Info("ignoring stale approval: head moved since review",
				slog.String("owner", owner), slog.String("repo", repo), slog.Int("number", number),
				slog.String("approver", login),
				slog.String("review_commit_id", review.CommitID), slog.String("head_sha", pr.Head.SHA))
			continue
		}
		return true, login, nil
	}

	return false, "", nil
}

// GetPullRequestComments returns line-level review comments on a pull request.
// These are inline code annotations, distinct from top-level review bodies returned by ListPullRequestReviews.
// Uses: GET /repos/{owner}/{repo}/pulls/{number}/comments
func (c *Client) GetPullRequestComments(ctx context.Context, owner, repo string, number int) ([]*PRReviewComment, error) {
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/comments?per_page=100", owner, repo, number)
	var result []*PRReviewComment
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &result); err != nil {
		return nil, err
	}
	return result, nil
}

// ExecuteGraphQL executes a GitHub GraphQL query or mutation.
// Posts to baseURL+"/graphql" (testable via NewClientWithBaseURL).
// result is unmarshalled from response.data if non-nil.
// Transient transport errors (5xx, network) and GraphQL-level rate limits
// (HTTP 200 + RATE_LIMITED / "was submitted too quickly") are retried via
// c.retryOpts, matching the behaviour of doRequest.
// Any GraphQL error (regardless of type) aborts the call; use
// ExecuteGraphQLTolerant for board pagination that must survive per-node
// NOT_FOUND/FORBIDDEN errors.
func (c *Client) ExecuteGraphQL(ctx context.Context, query string, variables map[string]interface{}, result interface{}) error {
	return c.executeGraphQLCore(ctx, query, variables, result, false)
}

// ExecuteGraphQLTolerant is like ExecuteGraphQL but tolerates per-node
// NOT_FOUND/FORBIDDEN errors in partial responses. When all errors are tolerable
// it unmarshals Data into result and returns *PartialGraphQLError so the caller
// can log/count the dropped nodes. A single non-tolerable error (e.g. RATE_LIMITED,
// empty Type, auth, syntax) causes the whole call to fail exactly as ExecuteGraphQL
// would, without unmarshalling Data.
func (c *Client) ExecuteGraphQLTolerant(ctx context.Context, query string, variables map[string]interface{}, result interface{}) error {
	return c.executeGraphQLCore(ctx, query, variables, result, true)
}

// executeGraphQLCore is the shared implementation for ExecuteGraphQL and
// ExecuteGraphQLTolerant. When tolerant=false any error in the response is
// fatal (strict mode). When tolerant=true, a response whose errors are all
// NOT_FOUND/FORBIDDEN has its data unmarshalled and a *PartialGraphQLError
// is returned; a single non-tolerable error makes the whole call fatal.
func (c *Client) executeGraphQLCore(ctx context.Context, query string, variables map[string]interface{}, result interface{}, tolerant bool) error {
	reqBody := GraphQLRequest{Query: query, Variables: variables}
	bodyBytes, err := json.Marshal(reqBody)
	if err != nil {
		return fmt.Errorf("marshal graphql request: %w", err)
	}

	endpoint := c.baseURL + "/graphql"

	return c.doWithAuthRetry(func() error {
		return WithRetryVoid(ctx, func() error {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
			if err != nil {
				return fmt.Errorf("create graphql request: %w", err)
			}
			token, err := c.resolveToken(ctx)
			if err != nil {
				return err
			}
			req.Header.Set("Authorization", "Bearer "+token)
			req.Header.Set("Content-Type", "application/json")

			resp, err := c.httpClient.Do(req)
			if err != nil {
				return fmt.Errorf("graphql request failed: %w", redact.Error(err, token))
			}
			defer func() { _ = resp.Body.Close() }()

			respBody, err := io.ReadAll(resp.Body)
			if err != nil {
				return fmt.Errorf("read graphql response: %w", err)
			}

			if resp.StatusCode == http.StatusUnauthorized {
				return &AuthError{Message: redact.Text(string(respBody), token)}
			}
			if resp.StatusCode != http.StatusOK {
				return fmt.Errorf("graphql API error (status %d): %s", resp.StatusCode, redact.Text(string(respBody), token))
			}

			var gqlResp GraphQLResponse
			if err := json.Unmarshal(respBody, &gqlResp); err != nil {
				return fmt.Errorf("parse graphql response: %w", err)
			}

			if len(gqlResp.Errors) > 0 {
				// TASK-357 (board low): aggregate ALL errors (message + type + path), not
				// just Errors[0]. GitHub Projects V2 frequently returns several per-node
				// errors at once, and surfacing only the first made board flows hard to
				// diagnose.
				//
				// In tolerant mode: if all errors are NOT_FOUND/FORBIDDEN, unmarshal
				// the good data and return *PartialGraphQLError. Any non-tolerable error
				// (including mixed tolerable+fatal) makes the whole response fatal.
				if tolerant {
					allTolerable := true
					for _, ge := range gqlResp.Errors {
						if !isTolerable(ge.Type) {
							allTolerable = false
							break
						}
					}
					if allTolerable {
						if result != nil && len(gqlResp.Data) > 0 {
							if err := json.Unmarshal(gqlResp.Data, result); err != nil {
								return fmt.Errorf("unmarshal graphql data: %w", err)
							}
						}
						return &PartialGraphQLError{Errors: gqlResp.Errors}
					}
				}

				msgs := make([]string, len(gqlResp.Errors))
				for i, ge := range gqlResp.Errors {
					msgs[i] = ge.String()
				}
				return fmt.Errorf("graphql error: %s", strings.Join(msgs, "; "))
			}

			if result != nil && len(gqlResp.Data) > 0 {
				if err := json.Unmarshal(gqlResp.Data, result); err != nil {
					return fmt.Errorf("unmarshal graphql data: %w", err)
				}
			}

			return nil
		}, c.retryOpts)
	})
}

// SearchPRsForIssue returns all PRs that reference the given issue number using the
// GitHub Search API. It searches for PRs in the specified repo that mention #issueNumber.
func (c *Client) SearchPRsForIssue(ctx context.Context, owner, repo string, issueNumber int) ([]*PullRequest, error) {
	q := fmt.Sprintf("repo:%s/%s is:pr #%d", owner, repo, issueNumber)
	path := fmt.Sprintf("/search/issues?q=%s&per_page=100", url.QueryEscape(q))

	var result struct {
		Items []struct {
			ID          int64  `json:"id"`
			Number      int    `json:"number"`
			Title       string `json:"title"`
			State       string `json:"state"`
			HTMLURL     string `json:"html_url"`
			PullRequest *struct {
				MergedAt string `json:"merged_at"`
			} `json:"pull_request"`
		} `json:"items"`
	}
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &result); err != nil {
		return nil, fmt.Errorf("search PRs for issue #%d: %w", issueNumber, err)
	}

	prs := make([]*PullRequest, 0, len(result.Items))
	for _, item := range result.Items {
		pr := &PullRequest{
			ID:      item.ID,
			Number:  item.Number,
			Title:   item.Title,
			State:   item.State,
			HTMLURL: item.HTMLURL,
		}
		if item.PullRequest != nil && item.PullRequest.MergedAt != "" {
			pr.MergedAt = item.PullRequest.MergedAt
			pr.Merged = true
		}
		prs = append(prs, pr)
	}
	return prs, nil
}

// SearchOpenPRsForIssue returns open PRs that reference the given issue number.
// The returned PullRequest values include the User (author) field so callers can
// distinguish Pilot-bot PRs from human recovery PRs.
func (c *Client) SearchOpenPRsForIssue(ctx context.Context, owner, repo string, issueNumber int) ([]*PullRequest, error) {
	q := fmt.Sprintf("repo:%s/%s is:pr is:open #%d", owner, repo, issueNumber)
	path := fmt.Sprintf("/search/issues?q=%s&per_page=100", url.QueryEscape(q))

	var result struct {
		Items []struct {
			ID      int64  `json:"id"`
			Number  int    `json:"number"`
			Title   string `json:"title"`
			State   string `json:"state"`
			HTMLURL string `json:"html_url"`
			User    *User  `json:"user"`
		} `json:"items"`
	}
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &result); err != nil {
		return nil, fmt.Errorf("search open PRs for issue #%d: %w", issueNumber, err)
	}

	prs := make([]*PullRequest, 0, len(result.Items))
	for _, item := range result.Items {
		prs = append(prs, &PullRequest{
			ID:      item.ID,
			Number:  item.Number,
			Title:   item.Title,
			State:   item.State,
			HTMLURL: item.HTMLURL,
			User:    item.User,
		})
	}
	return prs, nil
}

// GetAuthenticatedUser returns the GitHub user associated with the current token.
func (c *Client) GetAuthenticatedUser(ctx context.Context) (*User, error) {
	var user User
	if err := c.doRequest(ctx, http.MethodGet, "/user", nil, &user); err != nil {
		return nil, fmt.Errorf("get authenticated user: %w", err)
	}
	return &user, nil
}

// Verify confirms the client's token is valid by calling GetAuthenticatedUser.
// tokenSource names where the token was resolved from (e.g. "config",
// "env GITHUB_TOKEN", "gh CLI") and is included in the returned error so a
// dead token can be diagnosed without re-deriving the resolution chain
// (GH-3718). Pass "" when the source is unknown.
func (c *Client) Verify(ctx context.Context, tokenSource string) error {
	_, err := c.GetAuthenticatedUser(ctx)
	if err == nil {
		return nil
	}
	if instErr := c.verifyInstallation(ctx); instErr == nil {
		return nil
	}
	if tokenSource != "" {
		return fmt.Errorf("github token invalid (source: %s): %w", tokenSource, err)
	}
	return fmt.Errorf("github token invalid: %w", err)
}

func (c *Client) verifyInstallation(ctx context.Context) error {
	var result struct {
		TotalCount int `json:"total_count"`
	}
	return c.doRequest(ctx, http.MethodGet, "/installation/repositories?per_page=1", nil, &result)
}

// SearchMergedPRsForIssue checks if any merged PRs exist that reference the given
// issue number in their title (e.g. "GH-123" pattern). Uses the GitHub Search API.
// Returns true if at least one merged PR is found.
func (c *Client) SearchMergedPRsForIssue(ctx context.Context, owner, repo string, issueNumber int) (bool, error) {
	q := fmt.Sprintf("repo:%s/%s GH-%d in:title is:pr is:merged", owner, repo, issueNumber)
	path := fmt.Sprintf("/search/issues?q=%s&per_page=1", url.QueryEscape(q))

	var result struct {
		TotalCount int `json:"total_count"`
	}
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &result); err != nil {
		return false, fmt.Errorf("search merged PRs for issue %d: %w", issueNumber, err)
	}
	return result.TotalCount > 0, nil
}

// FindMergedPRByBranch looks up PRs by head branch via the strongly-consistent REST API
// (no Search API indexing lag). Returns true if any PR on that branch is merged.
// GH-2341: bypasses Search API lag that allowed duplicate dispatch of recently-merged issues.
func (c *Client) FindMergedPRByBranch(ctx context.Context, owner, repo, branch string) (bool, error) {
	head := fmt.Sprintf("%s:%s", owner, branch)
	path := fmt.Sprintf("/repos/%s/%s/pulls?head=%s&state=closed&per_page=10",
		owner, repo, url.QueryEscape(head))

	var prs []*PullRequest
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &prs); err != nil {
		return false, fmt.Errorf("list PRs by branch %s: %w", branch, err)
	}
	for _, pr := range prs {
		if pr.MergedAt != "" || pr.Merged {
			return true, nil
		}
	}
	return false, nil
}

// FindOpenPRByBranch looks up OPEN PRs by head branch via the strongly-consistent
// REST API (no Search API indexing lag). Returns true if any open PR exists on
// that branch. TASK-341: counterpart to FindMergedPRByBranch for the
// PR-created-but-not-yet-merged window, so a re-dispatch no-op can be classified
// as awaiting-merge rather than pilot-blocked.
func (c *Client) FindOpenPRByBranch(ctx context.Context, owner, repo, branch string) (bool, error) {
	head := fmt.Sprintf("%s:%s", owner, branch)
	path := fmt.Sprintf("/repos/%s/%s/pulls?head=%s&state=open&per_page=10",
		owner, repo, url.QueryEscape(head))

	var prs []*PullRequest
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &prs); err != nil {
		return false, fmt.Errorf("list open PRs by branch %s: %w", branch, err)
	}
	// The server filters by head=owner:branch&state=open, so a matching PR has
	// state=="open" and head.ref==branch. Re-check both rather than trusting the
	// array length, mirroring FindMergedPRByBranch's field inspection.
	for _, pr := range prs {
		if pr.State == "open" && pr.Head.Ref == branch {
			return true, nil
		}
	}
	return false, nil
}

// SearchOpenSubIssues counts open issues in a repo whose body contains "Parent: GH-{parentNum}".
// Uses the GitHub Search API to find sub-issues referencing the given parent.
func (c *Client) SearchOpenSubIssues(ctx context.Context, owner, repo string, parentNum int) (int, error) {
	q := fmt.Sprintf(`repo:%s/%s "Parent: GH-%d" is:issue is:open`, owner, repo, parentNum)
	path := fmt.Sprintf("/search/issues?q=%s&per_page=1", url.QueryEscape(q))

	var result struct {
		TotalCount int `json:"total_count"`
	}
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &result); err != nil {
		return 0, fmt.Errorf("search open sub-issues for parent %d: %w", parentNum, err)
	}
	return result.TotalCount, nil
}

// UpdatePullRequestBranch updates the PR branch with the latest base branch.
// Uses GitHub API: PUT /repos/{owner}/{repo}/pulls/{number}/update-branch
// Returns nil on success, error if the branch cannot be automatically updated (true conflict).
func (c *Client) UpdatePullRequestBranch(ctx context.Context, owner, repo string, number int) error {
	path := fmt.Sprintf("/repos/%s/%s/pulls/%d/update-branch", owner, repo, number)
	body := map[string]interface{}{}
	return c.doRequest(ctx, http.MethodPut, path, body, nil)
}

// GetIssueNodeID fetches the GraphQL node ID for a given issue number via the REST API.
func (c *Client) GetIssueNodeID(ctx context.Context, owner, repo string, number int) (string, error) {
	path := fmt.Sprintf("/repos/%s/%s/issues/%d", owner, repo, number)
	var issue struct {
		NodeID string `json:"node_id"`
	}
	if err := c.doRequest(ctx, http.MethodGet, path, nil, &issue); err != nil {
		return "", fmt.Errorf("get issue node ID for %s/%s#%d: %w", owner, repo, number, err)
	}
	if issue.NodeID == "" {
		return "", fmt.Errorf("issue %s/%s#%d returned empty node_id", owner, repo, number)
	}
	return issue.NodeID, nil
}

// IssueEditInfo is GH-5398's real body/title-edit evidence: GitHub's
// lastEditedAt/editor fields, only available via GraphQL. LastEditedAt is
// nil when the issue has never been edited since creation. EditorLogin is
// the login of whoever made the most recent edit ("" when LastEditedAt is
// nil, or when GitHub omits editor for some other reason).
type IssueEditInfo struct {
	LastEditedAt *time.Time
	EditorLogin  string
}

// GetIssueLastEdit queries lastEditedAt/editor for an issue via GraphQL.
// GH-5398: the classic Events API (ListIssueEvents) never emits an "edited"
// event for a body/title edit at all, and neither does the Timeline API
// (`/issues/{n}/timeline`) — verified read-only against real issues with
// confirmed GraphQL userContentEdits history and zero matching Timeline
// "edited" entries at those timestamps (the GH-5381 fix that introduced the
// Timeline lookup was built on an incorrect assumption about what that
// endpoint surfaces). lastEditedAt/editor are the only fields GitHub
// actually populates for this.
func (c *Client) GetIssueLastEdit(ctx context.Context, owner, repo string, number int) (*IssueEditInfo, error) {
	const query = `query($owner: String!, $repo: String!, $number: Int!) {
		repository(owner: $owner, name: $repo) {
			issue(number: $number) {
				lastEditedAt
				editor { login }
			}
		}
	}`

	var result struct {
		Repository struct {
			Issue struct {
				LastEditedAt *time.Time `json:"lastEditedAt"`
				Editor       *struct {
					Login string `json:"login"`
				} `json:"editor"`
			} `json:"issue"`
		} `json:"repository"`
	}

	if err := c.ExecuteGraphQL(ctx, query, map[string]interface{}{
		"owner": owner, "repo": repo, "number": number,
	}, &result); err != nil {
		return nil, fmt.Errorf("query last edit for %s/%s#%d: %w", owner, repo, number, err)
	}

	info := &IssueEditInfo{LastEditedAt: result.Repository.Issue.LastEditedAt}
	if result.Repository.Issue.Editor != nil {
		info.EditorLogin = result.Repository.Issue.Editor.Login
	}
	return info, nil
}

// LinkSubIssue links a child issue to a parent issue using the addSubIssue GraphQL mutation.
// Both issue numbers are resolved to node IDs first.
func (c *Client) LinkSubIssue(ctx context.Context, owner, repo string, parentNum, childNum int) error {
	parentID, err := c.GetIssueNodeID(ctx, owner, repo, parentNum)
	if err != nil {
		return fmt.Errorf("resolve parent node ID: %w", err)
	}
	childID, err := c.GetIssueNodeID(ctx, owner, repo, childNum)
	if err != nil {
		return fmt.Errorf("resolve child node ID: %w", err)
	}

	const mutation = `mutation($parentID: ID!, $childID: ID!) {
		addSubIssue(input: {issueId: $parentID, subIssueId: $childID}) {
			issue { id }
			subIssue { id }
		}
	}`

	variables := map[string]interface{}{
		"parentID": parentID,
		"childID":  childID,
	}
	return c.ExecuteGraphQL(ctx, mutation, variables, nil)
}

// GetOpenSubIssueNumbers queries native GitHub sub-issues for a parent issue and returns:
//   - numbers: issue numbers of sub-issues in OPEN state
//   - hasNativeLinks: true when the parent has at least one native sub-issue link (totalCount > 0)
//   - error: any API or parsing error
//
// GH-3780: callers use the individual numbers to cross-check each open child against the
// local execution ledger (e.g. no_op reclassification) instead of trusting GitHub's
// open/closed state alone — GetOpenSubIssueCount only exposes the aggregate count.
func (c *Client) GetOpenSubIssueNumbers(ctx context.Context, owner, repo string, parentNum int) (numbers []int, hasNativeLinks bool, err error) {
	parentID, err := c.GetIssueNodeID(ctx, owner, repo, parentNum)
	if err != nil {
		return nil, false, fmt.Errorf("resolve parent node ID: %w", err)
	}

	const query = `query($issueID: ID!) {
		node(id: $issueID) {
			... on Issue {
				subIssues(first: 100) {
					totalCount
					nodes {
						number
						state
					}
				}
			}
		}
	}`

	var result struct {
		Node struct {
			SubIssues struct {
				TotalCount int `json:"totalCount"`
				Nodes      []struct {
					Number int    `json:"number"`
					State  string `json:"state"`
				} `json:"nodes"`
			} `json:"subIssues"`
		} `json:"node"`
	}

	if err := c.ExecuteGraphQL(ctx, query, map[string]interface{}{"issueID": parentID}, &result); err != nil {
		return nil, false, fmt.Errorf("query sub-issues for %s/%s#%d: %w", owner, repo, parentNum, err)
	}

	if result.Node.SubIssues.TotalCount == 0 {
		return nil, false, nil
	}

	for _, n := range result.Node.SubIssues.Nodes {
		if n.State == "OPEN" {
			numbers = append(numbers, n.Number)
		}
	}
	return numbers, true, nil
}

// GetOpenSubIssueCount queries native GitHub sub-issues for a parent issue and returns:
//   - count: number of sub-issues in OPEN state
//   - hasNativeLinks: true when the parent has at least one native sub-issue link (totalCount > 0)
//   - error: any API or parsing error
func (c *Client) GetOpenSubIssueCount(ctx context.Context, owner, repo string, parentNum int) (count int, hasNativeLinks bool, err error) {
	parentID, err := c.GetIssueNodeID(ctx, owner, repo, parentNum)
	if err != nil {
		return 0, false, fmt.Errorf("resolve parent node ID: %w", err)
	}

	const query = `query($issueID: ID!) {
		node(id: $issueID) {
			... on Issue {
				subIssues(first: 100) {
					totalCount
					nodes {
						state
					}
				}
			}
		}
	}`

	var result struct {
		Node struct {
			SubIssues struct {
				TotalCount int `json:"totalCount"`
				Nodes      []struct {
					State string `json:"state"`
				} `json:"nodes"`
			} `json:"subIssues"`
		} `json:"node"`
	}

	if err := c.ExecuteGraphQL(ctx, query, map[string]interface{}{"issueID": parentID}, &result); err != nil {
		return 0, false, fmt.Errorf("query sub-issues for %s/%s#%d: %w", owner, repo, parentNum, err)
	}

	if result.Node.SubIssues.TotalCount == 0 {
		return 0, false, nil
	}

	openCount := 0
	for _, n := range result.Node.SubIssues.Nodes {
		if n.State == "OPEN" {
			openCount++
		}
	}
	return openCount, true, nil
}

// SearchOpenPilotIssuesWithSubIssues returns issue numbers for open issues labeled "pilot"
// in the given repo that have at least one sub-issue (subIssuesSummary.total > 0).
// limit controls the maximum number of issues fetched from the API via the GraphQL first argument.
func (c *Client) SearchOpenPilotIssuesWithSubIssues(ctx context.Context, owner, repo string, limit int) ([]int, error) {
	const query = `query($owner: String!, $repo: String!, $first: Int!) {
		repository(owner: $owner, name: $repo) {
			issues(first: $first, states: [OPEN], labels: ["pilot"]) {
				nodes {
					number
					subIssuesSummary {
						total
						completed
					}
				}
			}
		}
	}`

	var result struct {
		Repository struct {
			Issues struct {
				Nodes []struct {
					Number           int `json:"number"`
					SubIssuesSummary struct {
						Total     int `json:"total"`
						Completed int `json:"completed"`
					} `json:"subIssuesSummary"`
				} `json:"nodes"`
			} `json:"issues"`
		} `json:"repository"`
	}

	variables := map[string]interface{}{
		"owner": owner,
		"repo":  repo,
		"first": limit,
	}

	if err := c.ExecuteGraphQL(ctx, query, variables, &result); err != nil {
		return nil, fmt.Errorf("search pilot issues with sub-issues for %s/%s: %w", owner, repo, err)
	}

	var numbers []int
	for _, node := range result.Repository.Issues.Nodes {
		if node.SubIssuesSummary.Total > 0 {
			numbers = append(numbers, node.Number)
		}
	}
	return numbers, nil
}
