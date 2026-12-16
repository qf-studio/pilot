package gateway

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/qf-studio/pilot/internal/adapters/linear"
	"github.com/qf-studio/pilot/internal/alerts"
	"github.com/qf-studio/pilot/internal/approval"
	"github.com/qf-studio/pilot/internal/budget"
	"github.com/qf-studio/pilot/internal/comms"
	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/ghbudget"
	"github.com/qf-studio/pilot/internal/logging"
	github "github.com/qf-studio/studio-sdk/sdk/integrations/github"
)

// ReadinessChecker is an interface for components that can report their readiness.
// Implement this interface to register health checks with the gateway server.
type ReadinessChecker interface {
	// Name returns a unique identifier for this checker.
	Name() string
	// Ready returns true if the component is ready to accept traffic.
	Ready() bool
}

// livenessState tracks metrics for liveness checks.
type livenessState struct {
	panicCount      atomic.Int64
	lastPanicTime   atomic.Int64 // Unix timestamp
	lastHeartbeat   atomic.Int64 // Unix timestamp
	maxGoroutines   int
	panicWindowSecs int64
}

// AutopilotPRState holds the state of a single PR tracked by autopilot.
// Used by AutopilotProvider to decouple gateway from autopilot package.
type AutopilotPRState struct {
	PRNumber   int
	PRURL      string
	Stage      string
	CIStatus   string
	Error      string
	BranchName string
	// CreatedAt is when the PR entered the autopilot pipeline; zero if unknown.
	CreatedAt time.Time
}

// AutopilotProvider exposes autopilot state to the gateway API.
type AutopilotProvider interface {
	GetEnvironment() string
	GetActivePRs() []*AutopilotPRState
	GetFailureCount() int
	IsAutoReleaseEnabled() bool
}

// AdapterHealthStatus is a point-in-time health snapshot for one adapter
// goroutine, surfaced on /api/v1/status (GH-4314). Defined in gateway
// (rather than importing internal/adapterhealth) to decouple this package
// from the adapter wiring layer, mirroring AutopilotPRState above.
type AdapterHealthStatus struct {
	Name         string `json:"name"`
	Healthy      bool   `json:"healthy"`
	Disabled     bool   `json:"disabled"`
	LastError    string `json:"last_error,omitempty"`
	RestartCount int    `json:"restart_count"`
}

// AdapterHealthSource exposes adapter goroutine health to the gateway API.
type AdapterHealthSource interface {
	AdapterHealthSnapshot() []AdapterHealthStatus
}

// AdmissionStatusSource exposes the dispatcher's admission-pause state to
// /api/v1/status (GH-5862). *executor.Dispatcher implements it.
type AdmissionStatusSource interface {
	AdmissionStatus() executor.AdmissionStatus
}

// AdmissionControlSource pauses and resumes the admission of new tickets for
// one owner (GH-7053): the control routes admission/pause and
// admission/resume. *executor.Dispatcher implements it. PauseAdmissionFor
// reports true when the owner was not paused before the call;
// ResumeAdmissionFor reports true when the owner held a pause (GH-7112).
type AdmissionControlSource interface {
	PauseAdmissionFor(owner string) bool
	ResumeAdmissionFor(owner string) bool
}

// BillingOverrideSource exposes the runtime billing-mode override (GH-6052) to
// /api/v1/billing-mode and /api/v1/status. *executor.Dispatcher implements it.
// SetBillingOverride wraps executor.ErrBillingOverrideInvalid for a request
// that can never succeed as written.
type BillingOverrideSource interface {
	BillingOverride() executor.BillingOverrideStatus
	SetBillingOverride(mode string, until time.Time, setBy string) error
	ClearBillingOverride(setBy string) error
}

// AlertReadSource exposes the active alerts and the in-memory history of
// the last fired alerts to GET /api/v1/alerts (GH-7036). *alerts.Engine
// implements it.
type AlertReadSource interface {
	ActiveAlerts() []alerts.ActiveAlertSnapshot
	GetAlertHistory(limit int) []alerts.AlertHistory
}

// BudgetStatusSource exposes the cost budget of the day and the month with
// the pause state to GET /api/v1/budget (GH-7037). The start code wraps
// *budget.Enforcer and asks for the global scope (empty team and user ids).
type BudgetStatusSource interface {
	BudgetStatus(ctx context.Context) (*budget.Status, error)
}

// RateBudgetSource exposes the GitHub rate-limit window to GET
// /api/v1/budget (GH-7037). *ghbudget.Tracker implements it.
type RateBudgetSource interface {
	Snapshot() ghbudget.State
}

// UpgradeStatus is a point-in-time view of the self-upgrade (GH-7035): the
// in-memory phase of the upgrader joined with the last version check. Defined
// here rather than importing internal/upgrade, mirroring AdapterHealthStatus.
type UpgradeStatus struct {
	// Phase is idle, draining, waiting, installing or awaiting_restart.
	Phase           string
	CurrentVersion  string
	LatestVersion   string // "" while the version check has no answer yet
	UpdateAvailable bool
	ReleasesBehind  int
	DrainStartedAt  time.Time // zero when no drain runs
	MaxWaitUntil    time.Time // zero when no drain runs
	BlockedBy       []string
}

// UpgradeStatusSource exposes the self-upgrade state to /api/v1/status
// (GH-7035). Only polling mode runs a self-upgrade, so gateway mode leaves it
// nil and the answer reads {"state":"off"}.
type UpgradeStatusSource interface {
	UpgradeStatus() UpgradeStatus
}

// RunsInProgressSource exposes to /api/v1/status (GH-7137) the count of the
// runs that this daemon process has in flight (GH-7148): a ticket (one for a
// ticket with its nested sessions and its automatic bootstrap), a chat task,
// question, research or plan run, a web chat turn, and a review of a merged
// pull request; at least the runs in the workers of the dispatcher. A run of
// a different process (a `pilot task` or bootstrap command of the command
// line) and the short classifier and judge calls are not in the number. A
// hosted console with the read token reads it before a config push, which
// starts the daemon again.
type RunsInProgressSource interface {
	RunsInProgress() int
}

// UpgradeRequestResult is the result word of a request to start the
// self-upgrade (GH-7059): the answer of POST /api/v1/control/upgrade.
type UpgradeRequestResult string

const (
	// UpgradeRequestAccepted means the request is queued for the upgrader.
	UpgradeRequestAccepted UpgradeRequestResult = "accepted"
	// UpgradeRequestBusy means an upgrade already waits or runs.
	UpgradeRequestBusy UpgradeRequestResult = "busy"
	// UpgradeRequestNoUpdate means the last version check sees no newer
	// release.
	UpgradeRequestNoUpdate UpgradeRequestResult = "no_update"
	// UpgradeRequestNoVersionCheck means the daemon has no result of a
	// version check (GH-7120): before the first check, or after failed checks
	// only. The daemon cannot tell whether a newer release exists.
	UpgradeRequestNoVersionCheck UpgradeRequestResult = "no_version_check"
	// UpgradeRequestOperatorPause means an operator pause of admission is in
	// force (GH-7105): the self-upgrade waits for the resume, because the
	// restart would end the pause.
	UpgradeRequestOperatorPause UpgradeRequestResult = "operator_pause"
	// UpgradeRequestNotSupported means the daemon runs no self-upgrade: gateway
	// mode, or a Homebrew install, where brew updates the binary (GH-7120).
	UpgradeRequestNotSupported UpgradeRequestResult = "not_supported"
)

// UpgradeRequest is the answer of UpgradeRequestSource.RequestUpgrade: the
// result word and the versions the decision saw.
type UpgradeRequest struct {
	Result         UpgradeRequestResult
	CurrentVersion string
	LatestVersion  string // "" while the version check has no answer yet
}

// UpgradeRequestSource starts the self-upgrade on request (GH-7059): the
// control route upgrade. Only polling mode runs a self-upgrade, so gateway
// mode leaves it nil and the route answers 501.
type UpgradeRequestSource interface {
	RequestUpgrade() UpgradeRequest
}

// TaskRetryResult is the result word of a retry of a GitHub ticket
// (GH-7061): the field result of POST /api/v1/control/tasks/{taskId}/retry.
type TaskRetryResult string

const (
	// TaskRetryApplied means the label gesture is on the issue; the poller
	// or a re-arm probe of the daemon acts at one of its next ticks.
	TaskRetryApplied TaskRetryResult = "gesture applied"
	// TaskRetryUnknownTask means no execution row has the task id.
	TaskRetryUnknownTask TaskRetryResult = "unknown task"
	// TaskRetryInProgress means the last row is queued or running.
	TaskRetryInProgress TaskRetryResult = "in progress"
	// TaskRetryAlreadyDone means the last row is completed.
	TaskRetryAlreadyDone TaskRetryResult = "already done"
	// TaskRetryNotRetriable means the last row has a status with no
	// gesture (superseded, for example). The source may follow the word
	// with ": " and that status.
	TaskRetryNotRetriable TaskRetryResult = "not retriable"
	// TaskRetryIssueClosed means the GitHub issue is closed.
	TaskRetryIssueClosed TaskRetryResult = "issue closed"
	// TaskRetryOpenPullRequest means a pull request is open for the
	// branch of the task.
	TaskRetryOpenPullRequest TaskRetryResult = "open pull request"
	// TaskRetryBudgetUsedUp means the issue has a retry-exhausted label, or
	// the last row failed and the task is at the repick hard cap of the
	// dispatcher (GH-7072).
	TaskRetryBudgetUsedUp TaskRetryResult = "retry budget used up"
	// TaskRetryUnknownProject means the request named a project that has no
	// GitHub poller on the daemon (GH-7072).
	TaskRetryUnknownProject TaskRetryResult = "unknown project"
	// TaskRetryProjectNeeded means the request named no project and rows of
	// the task id are in more than one project; TaskRetryOutcome.Projects
	// lists them (GH-7072).
	TaskRetryProjectNeeded TaskRetryResult = "project needed"
	// TaskRetryRepositoryNotClear means the project path has more than one
	// repository and not exactly one of them holds an open issue of that
	// number with a label of Pilot (GH-7072).
	TaskRetryRepositoryNotClear TaskRetryResult = "repository not clear"
)

// TaskRetryOutcome is the answer of a TaskRetrySource: the result word, the
// label changes made, in order, and for TaskRetryProjectNeeded the projects
// that have rows of the task id.
type TaskRetryOutcome struct {
	Result   TaskRetryResult
	Changes  []string
	Projects []string
}

// TaskRetrySource applies the retry gesture of a GitHub ticket (GH-7061):
// the control route tasks/{taskId}/retry. An error means a call failed in
// the middle; the changes made before it stay. An error that wraps
// ErrTaskRetryStore is a read of the store before any GitHub call; an error
// that wraps a *TaskRetryTriggerOffError left the trigger label off the
// issue. The gesture runs under ctx, the context of the request. Only polling
// mode runs the re-arm probes that read the gesture, so gateway mode leaves
// it nil and the route answers 501.
type TaskRetrySource interface {
	RetryTask(ctx context.Context, taskID, projectPath string) (TaskRetryOutcome, error)
}

// TaskRetryTriggerOffError is the error of a retry gesture whose add of the
// trigger label failed after its removal (GH-7072): the issue is left
// without the trigger label, and a person must add it again.
type TaskRetryTriggerOffError struct {
	Label string
	Err   error
}

func (e *TaskRetryTriggerOffError) Error() string {
	return fmt.Sprintf("the trigger label %s is off the issue: %v", e.Label, e.Err)
}

func (e *TaskRetryTriggerOffError) Unwrap() error { return e.Err }

// ParseGitHubTaskID returns the issue number of a GitHub task id: "GH-" and
// digits only, a number above 0 (GH-7072). Any other id, a sub-ticket id
// such as "GH-150-1" too, gives false.
func ParseGitHubTaskID(taskID string) (int, bool) {
	digits, ok := strings.CutPrefix(taskID, "GH-")
	if !ok || digits == "" {
		return 0, false
	}
	// strconv.Atoi alone takes a sign ("GH-+12").
	for _, r := range digits {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(digits)
	if err != nil || n <= 0 {
		return 0, false
	}
	return n, true
}

// PollerUpSource exposes per-adapter poller up/down state for the
// pilot_poller_up Prometheus gauge (GH-5588). An AdapterHealthSource that also
// implements it is wired into the exporter automatically.
type PollerUpSource interface {
	PollerUpSnapshot() map[string]bool
}

// Server is the main gateway server handling WebSocket and HTTP connections.
// It provides a control plane for managing Pilot via WebSocket, receives webhooks
// from external services (Linear, GitHub, Jira, Asana), and exposes REST APIs for status
// and task management. Server is safe for concurrent use.
type Server struct {
	config                   *Config
	auth                     *Authenticator
	sessions                 *SessionManager
	router                   *Router
	upgrader                 websocket.Upgrader
	server                   *http.Server
	mu                       sync.RWMutex
	running                  bool
	customHandlers           map[string]http.Handler
	githubWebhookSecret      string            // Secret for GitHub webhook signature validation
	linearWebhookPublicKey   ed25519.PublicKey // Ed25519 public key for Linear webhook signature validation (TASK-295). Nil = verification disabled.
	dashboardFS              fs.FS             // Embedded React frontend (nil if not embedded)
	readinessCheckers        []ReadinessChecker
	liveness                 *livenessState
	prometheusExporter       *PrometheusExporter
	alertsSource             AlertMetricsSource
	alertReadSource          AlertReadSource   // GH-7036: backs GET /api/v1/alerts; nil = alerts off (enabled: false)
	evalSource               EvalMetricsSource // GH-4922: wired into prometheusExporter for pilot_eval_* gauges
	chatSource               ChatMetricsSource // GH-5677: wired into prometheusExporter for pilot_chat_* counters
	autopilotProvider        AutopilotProvider
	adapterHealthSource      AdapterHealthSource
	admissionSource          AdmissionStatusSource  // GH-5862: admission pause on /api/v1/status
	admissionControl         AdmissionControlSource // GH-7053: control routes admission/pause and admission/resume
	billingOverrideSource    BillingOverrideSource  // GH-6052: runtime billing-mode override
	upgradeSource            UpgradeStatusSource    // GH-7035: self-upgrade state on /api/v1/status
	runsInProgressSource     RunsInProgressSource   // GH-7137: runs_in_progress on /api/v1/status; nil = 0
	upgradeRequestSource     UpgradeRequestSource   // GH-7059: control route upgrade; nil = no self-upgrade (501)
	taskRetrySource          TaskRetrySource        // GH-7061: control route tasks/{taskId}/retry; nil = no retry (501)
	budgetStatusSource       BudgetStatusSource     // GH-7037: cost budget on /api/v1/budget; nil = budget off
	rateBudgetSource         RateBudgetSource       // GH-7037: GitHub rate-limit window on /api/v1/budget; nil = no tracker
	dashboardStore           DashboardStore
	dashboardProjectPath     string           // Project path filter for dashboard metrics/queue/history APIs ("" = all projects)
	dashboardStatsWindowDays int              // GH-4735: rolling window (days) for windowed cost/success stats; 0 = use default
	dailyTicketCap           int              // GH-5809: executor.daily_ticket_cap; 0 = unlimited
	dailyTicketCapTimezone   string           // GH-5809: executor.daily_ticket_cap_timezone; "" = UTC
	nowFn                    func() time.Time // test seam for the daily-cap endpoint; nil = time.Now
	logStreamStore           LogStreamStore
	gitGraphPath             string                    // Project path for git graph API (defaults to ".")
	gitGraphFetcher          GitGraphFetcher           // Injected to avoid import cycle with internal/dashboard
	gitGraphProjects         comms.ProjectSource       // Resolves ?project=<name> to a configured path; nil = no per-project graph
	docsProjectPath          string                    // GH-5003: project worktree path backing /api/v1/docs/{tree,file}; "" until SetDocsProjectPath is called
	daemonLogPath            string                    // GH-6998: the log file of this daemon behind /api/v1/daemon-log; "" = no file (503)
	decisionRecorder         approval.DecisionRecorder // GH-4748: backs POST /api/v1/approvals/{requestId}/decision
	learningStore            LearningStore             // GH-6011: backs POST /api/v1/learnings and reject reasons on approval decisions
	learningProjects         comms.ProjectSource       // GH-6011: project registry that validates/keys learnings
	chatAPI                  ChatAPI                   // GH-4835: backs the chat routes; nil = routes not registered (adapters.chat.enabled: false)
	daemonCtx                context.Context           // GH-4835: long-lived ctx stashed by Start(), used to dispatch chat tasks outside the HTTP request lifetime
	version                  string                    // GH-4864: running process's compiled-in version (main.version); "" until SetVersion is called
	commit                   string                    // GH-4864: VCS commit parsed from version (see commitFromVersion), derived by SetVersion
	controlToken             string                    // GH-7052: opens /api/v1/control/; "" = no control routes
	controlOffReason         string                    // GH-7052: why controlToken is "", for the start log
	writeToken               string                    // GH-7083: guards the API routes that change state; "" = off
	apiRoutes                []apiRoute                // GH-7083: each route of the API group, as the last newMux registered it
	ready                    atomic.Bool               // GH-7092: false until the start code has set each source of /api/v1/status; see MarkReady
}

// Config holds gateway server configuration including network binding options.
type Config struct {
	// Host is the network interface to bind to (e.g., "127.0.0.1" or "0.0.0.0").
	Host string `yaml:"host"`
	// Port is the TCP port number to listen on.
	Port int `yaml:"port"`
	// GithubWebhookSecret is the secret for GitHub webhook signature validation.
	// If set, incoming GitHub webhooks must have valid HMAC-SHA256 signatures.
	GithubWebhookSecret string `yaml:"-"` // Set programmatically from adapters config
	// LinearWebhookPublicKey is the Ed25519 public key for Linear webhook
	// signature validation (TASK-295). If non-nil, incoming Linear webhooks
	// without a valid linear-signature header are rejected with 401. If nil,
	// signature verification is skipped and a startup warning is logged.
	LinearWebhookPublicKey ed25519.PublicKey `yaml:"-"` // Set programmatically from adapters config
}

// localhostPrefixes are the allowed origin prefixes for localhost connections.
// Origins must match exactly or be followed by a port (e.g., ":3000").
var localhostPrefixes = []string{
	"http://localhost",
	"http://127.0.0.1",
	"https://localhost",
	"https://127.0.0.1",
}

// isLocalhost checks if the origin is a valid localhost origin.
// Returns true for origins like "http://localhost", "http://localhost:3000",
// but false for "http://localhost.evil.com" (subdomain attack).
func isLocalhost(origin string) bool {
	for _, prefix := range localhostPrefixes {
		if origin == prefix {
			return true
		}
		// Check for port suffix (must start with ":")
		if strings.HasPrefix(origin, prefix+":") {
			return true
		}
	}
	return false
}

// NewServer creates a new gateway server with the given configuration.
// The server is not started until Start is called.
func NewServer(config *Config) *Server {
	return NewServerWithAuth(config, nil)
}

// NewServerWithAuth creates a new gateway server with the given configuration
// and authentication config. Protected API routes will require authentication.
func NewServerWithAuth(config *Config, authConfig *AuthConfig) *Server {
	var auth *Authenticator
	if authConfig != nil {
		auth = NewAuthenticator(authConfig)
	}

	s := &Server{
		config:                 config,
		auth:                   auth,
		sessions:               NewSessionManager(),
		router:                 NewRouter(),
		customHandlers:         make(map[string]http.Handler),
		githubWebhookSecret:    config.GithubWebhookSecret,
		linearWebhookPublicKey: config.LinearWebhookPublicKey,
		readinessCheckers:      make([]ReadinessChecker, 0),
		liveness: &livenessState{
			maxGoroutines:   1000,
			panicWindowSecs: 300, // 5 minutes
		},
		upgrader: websocket.Upgrader{
			ReadBufferSize:  1024,
			WriteBufferSize: 1024,
			CheckOrigin: func(r *http.Request) bool {
				origin := r.Header.Get("Origin")
				// Allow requests with no origin (same-origin, CLI tools, etc.)
				if origin == "" {
					return true
				}
				// Allow localhost origins for development
				// Check for exact match or with port (e.g., :3000)
				if isLocalhost(origin) {
					return true
				}
				// Reject all non-localhost origins for security
				// External sites cannot establish WebSocket connections
				return false
			},
		},
	}
	// Initialize heartbeat
	s.liveness.lastHeartbeat.Store(time.Now().Unix())
	return s
}

// Start starts the gateway server and blocks until the context is cancelled
// or an error occurs. It sets up WebSocket, REST API, and webhook endpoints.
// Returns an error if the server fails to start or is already running.
func (s *Server) Start(ctx context.Context) error {
	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return fmt.Errorf("server already running")
	}
	s.running = true
	s.mu.Unlock()

	// Stash the daemon context so chat dispatch (handleChatMessages) can run
	// task-shaped work past the lifetime of any single HTTP request — see
	// chat.go's doc comments and the daemonCtx field comment.
	s.mu.Lock()
	s.daemonCtx = ctx
	s.mu.Unlock()

	mux := s.newMux()

	addr := fmt.Sprintf("%s:%d", s.config.Host, s.config.Port)
	s.server = &http.Server{
		Addr:         addr,
		Handler:      mux,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 15 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	logging.WithComponent("gateway").Info("Gateway starting", slog.String("addr", addr))

	errCh := make(chan error, 1)
	logging.SafeGo("gateway-server", func() {
		if err := s.server.ListenAndServe(); err != http.ErrServerClosed {
			errCh <- err
		}
	})

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		return s.Shutdown()
	}
}

// newMux builds the main handler of the gateway: the mux of the WebSocket,
// public, API, webhook, custom, dashboard and MCP routes, with the control
// routes in front of it. Start serves it; a test serves
// it with httptest.
func (s *Server) newMux() http.Handler {
	mux := http.NewServeMux()

	// WebSocket endpoint for control plane
	mux.HandleFunc("/ws", s.handleWebSocket)

	// WebSocket endpoint for dashboard log streaming
	mux.HandleFunc("/ws/dashboard", s.handleDashboardWebSocket)

	// Public endpoints (no auth required)
	mux.HandleFunc("/ping", s.handlePing)
	mux.HandleFunc("/health", s.handleHealth)
	mux.HandleFunc("/ready", s.handleReady)
	mux.HandleFunc("/live", s.handleLive)
	mux.HandleFunc("/metrics", s.handleMetrics)

	// Protected API endpoints (auth required when configured). GH-7083:
	// each route goes in through api.handle with its access; a route that
	// changes state is accessWrite, so with a write token in force it
	// answers 403 to the read token. TestWriteTokenGateCoversEachStateRoute
	// walks the list.
	writeToken := s.writeTokenInForce()
	logWriteTokenState(writeToken)
	api := &apiRouteMux{mux: http.NewServeMux(), writeToken: writeToken}
	// GH-7083: status, tasks, autopilot and budget change nothing for any
	// method; the GET filter keeps a POST from reaching them (405).
	api.handle("GET /api/v1/status", s.handleStatus, accessRead)
	api.handle("/api/v1/billing-mode", s.handleBillingMode, accessWriteExceptGET) // GH-6052: GET reads, POST sets
	api.handle("GET /api/v1/tasks", s.handleTasks, accessRead)
	api.handle("GET /api/v1/autopilot", s.handleAutopilot, accessRead)
	api.handle("/api/v1/metrics", s.handleDashboardMetrics, accessRead)
	api.handle("/api/v1/queue", s.handleDashboardQueue, accessRead)
	api.handle("/api/v1/history", s.handleDashboardHistory, accessRead)
	api.handle("/api/v1/logs", s.handleDashboardLogs, accessRead)
	api.handle("/api/v1/daemon-log", s.handleDaemonLog, accessRead) // GH-6998
	api.handle("/api/v1/alerts", s.handleAlerts, accessRead)        // GH-7036
	api.handle("/api/v1/gitgraph", s.handleGitGraph, accessRead)
	api.handle("/api/v1/gitgraph/projects", s.handleGitGraphProjects, accessRead)
	api.handle("GET /api/v1/approvals", s.handleApprovals, accessRead)
	api.handle("POST /api/v1/approvals/{requestId}/decision", s.handleApprovalDecision, accessWrite)
	api.handle("POST /api/v1/learnings", s.handleLearnings, accessWrite)            // GH-6011
	api.handle("GET /api/v1/executions/usage", s.handleExecutionsUsage, accessRead) // GH-5676
	api.handle("GET /api/v1/executions/daily-cap", s.handleDailyCap, accessRead)    // GH-5809
	api.handle("GET /api/v1/budget", s.handleBudget, accessRead)                    // GH-7037
	api.handle("GET /api/v1/briefs/latest", s.handleBriefsLatest, accessRead)       // GH-5791
	api.handle("GET /api/v1/briefs", s.handleBriefs, accessRead)                    // GH-5791
	api.handle("GET /api/v1/executions/{id}", s.handleExecutionRead, accessRead)    // GH-5790
	api.handle("GET /api/v1/executions/{id}/events", s.handleExecutionEvents, accessRead)
	api.handle("GET /api/v1/tasks/{taskId}", s.handleTaskRead, accessRead) // GH-5790
	api.handle("GET /api/v1/tasks/{taskId}/events", s.handleTaskEvents, accessRead)

	// GH-5003 / TASK-466 read leg: docs routes are always-on, unlike chat
	// above — a pure file reader has no side effects, so there's no
	// adapters.chat.enabled-style config gate (founder decision 2026-08-19).
	api.handle("GET /api/v1/docs/tree", s.handleDocsTree, accessRead)
	api.handle("GET /api/v1/docs/file", s.handleDocsFile, accessRead)
	api.handle("GET /api/v1/docs/summary", s.handleDocsSummary, accessRead) // GH-5857
	api.handle("GET /api/v1/docs/search", s.handleDocsSearch, accessRead)   // GH-6973

	// GH-4835: chat routes only exist when a ChatAPI has been wired
	// (adapters.chat.enabled: true at both daemon construction sites). When
	// nil, these paths are simply absent from apiMux, so they 404 like any
	// unmatched route rather than 503ing from inside the handler.
	s.mu.RLock()
	chatEnabled := s.chatAPI != nil
	s.mu.RUnlock()
	if chatEnabled {
		api.handle("POST /api/v1/chat/messages", s.handleChatMessages, accessWrite)
		api.handle("GET /api/v1/chat/conversations/{id}/events", s.handleChatEvents, accessRead)
		api.handle("GET /api/v1/chat/projects", s.handleChatProjects, accessRead)
	}
	s.mu.Lock()
	s.apiRoutes = api.routes
	s.mu.Unlock()
	var apiMux http.Handler = api

	// Apply auth middleware to API routes
	if s.auth != nil {
		mux.Handle("/api/v1/", s.auth.Middleware(apiMux))
	} else {
		mux.Handle("/api/v1/", apiMux)
	}

	// GH-7052, GH-7082: the control group exists only with a control token.
	// Each path under /api/v1/control/ (and the path with no slash at its
	// end) goes to controlRoutesHandler before this mux, see
	// withControlRoutes; without the routes it answers 404 "control routes
	// are off", never the 401 of the read token.
	control := s.controlRoutesHandler()

	// GH-7049: MCP over HTTP exists only with an api-token gateway token.
	// With claude-code or no auth the path is absent and 404s like any
	// unknown path: a browser page can reach a loopback port, and the
	// loopback rule of claude-code would let it in.
	if token, ok, reason := s.mcpHTTPToken(); ok {
		mux.Handle(mcpPath, s.mcpHTTPHandler(apiMux, token))
		logging.WithComponent("gateway").Info("MCP over HTTP is on at " + mcpPath)
	} else {
		logging.WithComponent("gateway").Debug("MCP over HTTP is off", slog.String("reason", reason))
	}

	// Webhook endpoints for adapters (use signature validation, not bearer tokens)
	mux.HandleFunc("/webhooks/linear", s.handleLinearWebhook)
	mux.HandleFunc("/webhooks/github", s.handleGithubWebhook)
	mux.HandleFunc("/webhooks/gitlab", s.handleGitlabWebhook)
	mux.HandleFunc("/webhooks/jira", s.handleJiraWebhook)
	mux.HandleFunc("/webhooks/asana", s.handleAsanaWebhook)
	mux.HandleFunc("/webhooks/azuredevops", s.handleAzureDevOpsWebhook)
	mux.HandleFunc("/webhooks/plane", s.handlePlaneWebhook)

	// Register custom handlers
	s.mu.RLock()
	for path, handler := range s.customHandlers {
		mux.Handle(path, handler)
	}
	s.mu.RUnlock()

	// Serve embedded React dashboard at /dashboard/ if available
	s.serveDashboard(mux)

	return withControlRoutes(mux, control)
}

// Handler builds the main mux of the gateway, as Start serves it. A test
// outside this package serves it with httptest.
func (s *Server) Handler() http.Handler {
	return s.newMux()
}

// RegisterHandler registers a custom HTTP handler for a path.
// Must be called before Start(). The handler will be registered when the server starts.
func (s *Server) RegisterHandler(path string, handler http.Handler) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.customHandlers[path] = handler
}

// SetMetricsSource sets the metrics source for the Prometheus /metrics endpoint.
// Must be called before Start().
func (s *Server) SetMetricsSource(source MetricsSource) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prometheusExporter = NewPrometheusExporter(source)
	s.prometheusExporter.SetBuildInfo(s.version, s.commit)
	if ps, ok := s.adapterHealthSource.(PollerUpSource); ok {
		s.prometheusExporter.SetPollerSource(ps)
	}
	if s.alertsSource != nil {
		s.prometheusExporter.SetAlertsSource(s.alertsSource)
	}
	if s.evalSource != nil {
		s.prometheusExporter.SetEvalSource(s.evalSource)
	}
	if s.chatSource != nil {
		s.prometheusExporter.SetChatSource(s.chatSource)
	}
	s.prometheusExporter.SetDailyCapDispatched(s.dailyCapDispatchedToday)
}

// dailyCapDispatchedToday backs pilot_daily_ticket_cap_dispatched_today
// (GH-5808). It takes the read lock, so it must be called from a scrape, not
// from a path already holding s.mu.
func (s *Server) dailyCapDispatchedToday() (n int, ok bool, err error) {
	win, status, msg := s.dailyTicketUsage()
	switch status {
	case 0:
		return win.count, true, nil
	case http.StatusServiceUnavailable: // no store wired: the gauge is simply off
		return 0, false, nil
	default:
		return 0, false, errors.New(msg)
	}
}

// SetVersion records the running process's compiled-in version (GH-4864) so
// it can be surfaced on /health, /api/v1/status, and the pilot_build_info
// Prometheus gauge — the only truthful source that a hot restart
// (syscall.Exec, no PID change) actually took effect, since disk-binary
// version and ps-based uptime are both blind to it. Safe to call before or
// after SetMetricsSource.
func (s *Server) SetVersion(version string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.version = version
	s.commit = commitFromVersion(version)
	if s.prometheusExporter != nil {
		s.prometheusExporter.SetBuildInfo(s.version, s.commit)
	}
}

// SetAlertsMetricsSource wires an alert metrics source into the Prometheus exporter.
// Safe to call before or after SetMetricsSource.
func (s *Server) SetAlertsMetricsSource(source AlertMetricsSource) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.alertsSource = source
	if s.prometheusExporter != nil {
		s.prometheusExporter.SetAlertsSource(source)
	}
}

// SetAlertReadSource wires the alert engine into GET /api/v1/alerts
// (GH-7036). Call it at both daemon construction sites when the engine is
// not nil; without it the route answers enabled: false.
func (s *Server) SetAlertReadSource(source AlertReadSource) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.alertReadSource = source
}

// SetEvalMetricsSource wires an eval metrics source (typically the same
// *memory.Store passed to SetDashboardStore) into the Prometheus exporter
// (GH-4922). Safe to call before or after SetMetricsSource.
func (s *Server) SetEvalMetricsSource(source EvalMetricsSource) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.evalSource = source
	if s.prometheusExporter != nil {
		s.prometheusExporter.SetEvalSource(source)
	}
}

// SetChatMetricsSource wires the chat turn totals (typically the same
// *memory.Store passed to SetDashboardStore) into the Prometheus exporter
// (GH-5677). Safe to call before or after SetMetricsSource.
func (s *Server) SetChatMetricsSource(source ChatMetricsSource) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.chatSource = source
	if s.prometheusExporter != nil {
		s.prometheusExporter.SetChatSource(source)
	}
}

// SetAutopilotProvider sets the autopilot provider for the /api/v1/autopilot endpoint.
// Must be called before Start().
func (s *Server) SetAutopilotProvider(p AutopilotProvider) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.autopilotProvider = p
}

// SetAdapterHealthSource wires adapter goroutine health into the
// /api/v1/status endpoint (GH-4314), so an adapter panic/restart/disable is
// an observable ops signal rather than a silent degrade.
func (s *Server) SetAdapterHealthSource(source AdapterHealthSource) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.adapterHealthSource = source
	if s.prometheusExporter != nil {
		if ps, ok := source.(PollerUpSource); ok {
			s.prometheusExporter.SetPollerSource(ps)
		}
	}
}

// SetAdmissionStatusSource wires the dispatcher's admission-pause state into
// /api/v1/status (GH-5862). Call it at both daemon construction sites.
func (s *Server) SetAdmissionStatusSource(source AdmissionStatusSource) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.admissionSource = source
}

// SetAdmissionControlSource wires the dispatcher's admission pause into the
// control routes admission/pause and admission/resume (GH-7053). Call it next
// to SetAdmissionStatusSource, with the same dispatcher.
func (s *Server) SetAdmissionControlSource(source AdmissionControlSource) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.admissionControl = source
}

// SetBillingOverrideSource wires the dispatcher's runtime billing-mode override
// into /api/v1/billing-mode and /api/v1/status (GH-6052). Call it next to
// SetAdmissionStatusSource.
func (s *Server) SetBillingOverrideSource(source BillingOverrideSource) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.billingOverrideSource = source
}

// SetBudgetStatusSource wires the cost budget into GET /api/v1/budget
// (GH-7037). Call it at both daemon construction sites when the enforcer is
// not nil; without it the route answers cost.enabled false.
func (s *Server) SetBudgetStatusSource(source BudgetStatusSource) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.budgetStatusSource = source
}

// SetRateBudgetSource wires the GitHub rate-limit tracker into GET
// /api/v1/budget (GH-7037); without it the route answers
// github_rate.have_data false.
func (s *Server) SetRateBudgetSource(source RateBudgetSource) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rateBudgetSource = source
}

// MarkReady says that the start code has set each source of /api/v1/status
// (GH-7092). Until it is called the answer holds "starting": true, so a client
// can tell "the daemon does not know yet" from "admission is open". The mark is
// for the state answer only: no route refuses a call because of it.
func (s *Server) MarkReady() {
	s.ready.Store(true)
}

// SetUpgradeStatusSource wires the self-upgrade state into /api/v1/status
// (GH-7035). Polling mode calls it next to the self-upgrade goroutine.
func (s *Server) SetUpgradeStatusSource(source UpgradeStatusSource) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.upgradeSource = source
}

// SetRunsInProgressSource wires the count of the runs that this daemon
// process has in flight into /api/v1/status (GH-7137, GH-7148). Call it at both daemon
// construction sites, before MarkReady.
func (s *Server) SetRunsInProgressSource(source RunsInProgressSource) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runsInProgressSource = source
}

// SetUpgradeRequestSource wires the start of the self-upgrade into the
// control route upgrade (GH-7059). Polling mode calls it next to
// SetUpgradeStatusSource; gateway mode never does.
func (s *Server) SetUpgradeRequestSource(source UpgradeRequestSource) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.upgradeRequestSource = source
}

// SetTaskRetrySource wires the retry gesture of a GitHub ticket into the
// control route tasks/{taskId}/retry (GH-7061). Only polling mode calls it;
// gateway mode never does.
func (s *Server) SetTaskRetrySource(source TaskRetrySource) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.taskRetrySource = source
}

// SetGitGraphPath sets the project path used by the /api/v1/gitgraph endpoint.
// Defaults to "." if not set.
func (s *Server) SetGitGraphPath(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gitGraphPath = path
}

// SetGitGraphProjects sets the project registry that resolves the
// /api/v1/gitgraph?project=<name> query and backs /api/v1/gitgraph/projects.
// With a nil source any ?project= value is answered 404. The docs routes
// (resolveDocsAgentRoot) read the same registry to resolve ?project= by name
// or configured path (GH-7077). Must be called at
// BOTH daemon construction sites next to SetGitGraphPath.
func (s *Server) SetGitGraphProjects(src comms.ProjectSource) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gitGraphProjects = src
}

// SetGitGraphFetcher sets the function used to fetch git graph data.
// Must be called before Start() for the /api/v1/gitgraph endpoint to work.
func (s *Server) SetGitGraphFetcher(f GitGraphFetcher) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gitGraphFetcher = f
}

// SetDocsProjectPath sets the project worktree path backing
// GET /api/v1/docs/tree and GET /api/v1/docs/file (GH-5003 / TASK-466 read
// leg). Mirrors SetGitGraphPath: must be called at BOTH daemon construction
// sites (cmd/pilot/main.go's gateway mode and polling mode) — a contract
// wired only one way silently doesn't exist in the other (the GH-4784
// class; pilot#4835 §wiring is the precedent). Unlike dashboard/gitgraph
// scoping, this is never cleared to "" for an "all projects" view — the
// docs routes always resolve a single filesystem `.agent/` tree, so callers
// must pass the actual project directory.
func (s *Server) SetDocsProjectPath(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.docsProjectPath = path
}

// SetDaemonLogPath sets the log file of this daemon that
// GET /api/v1/daemon-log reads (GH-6998). An empty path (the log goes to the
// terminal only, or logging.dashboard_log is off) makes the route answer 503.
// Must be called at BOTH daemon construction sites next to
// SetDocsProjectPath.
func (s *Server) SetDaemonLogPath(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.daemonLogPath = path
}

// Shutdown gracefully shuts down the server with a 30-second timeout.
// It waits for active connections to complete before returning.
func (s *Server) Shutdown() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.running {
		return nil
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	s.running = false
	return s.server.Shutdown(ctx)
}

// handleWebSocket handles WebSocket connections for the control plane
func (s *Server) handleWebSocket(w http.ResponseWriter, r *http.Request) {
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		logging.WithComponent("gateway").Error("WebSocket upgrade error", slog.Any("error", err))
		return
	}

	session := s.sessions.Create(conn)
	defer s.sessions.Remove(session.ID)

	logging.WithComponent("gateway").Info("New WebSocket session", slog.String("session_id", session.ID))

	for {
		_, message, err := conn.ReadMessage()
		if err != nil {
			if websocket.IsUnexpectedCloseError(err, websocket.CloseGoingAway, websocket.CloseAbnormalClosure) {
				logging.WithComponent("gateway").Warn("WebSocket error", slog.Any("error", err))
			}
			break
		}

		s.router.HandleMessage(session, message)
	}
}

// handlePing is a lightweight health check that returns "pong" without
// touching the database or any external service.
func (s *Server) handlePing(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte("pong"))
}

// handleHealth returns server health status
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	s.mu.RLock()
	v := s.version
	s.mu.RUnlock()

	_ = json.NewEncoder(w).Encode(map[string]string{
		"status":  "healthy",
		"version": v,
	})
}

// handleReady returns readiness status for Kubernetes readiness probes.
// Returns 200 when all registered readiness checks pass, 503 otherwise.
func (s *Server) handleReady(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	// Update heartbeat to show main loop is responsive
	s.liveness.lastHeartbeat.Store(time.Now().Unix())

	checks := make(map[string]bool)
	allReady := true

	s.mu.RLock()
	for _, checker := range s.readinessCheckers {
		ready := checker.Ready()
		checks[checker.Name()] = ready
		if !ready {
			allReady = false
		}
	}
	s.mu.RUnlock()

	response := map[string]interface{}{
		"ready":  allReady,
		"checks": checks,
	}

	if !allReady {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	_ = json.NewEncoder(w).Encode(response)
}

// handleLive returns liveness status for Kubernetes liveness probes.
// Returns 200 when the process is alive and not deadlocked, 503 otherwise.
func (s *Server) handleLive(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	checks := make(map[string]interface{})
	alive := true

	// Check 1: Goroutine count
	goroutineCount := runtime.NumGoroutine()
	goroutineOK := goroutineCount < s.liveness.maxGoroutines
	checks["goroutines"] = map[string]interface{}{
		"count": goroutineCount,
		"max":   s.liveness.maxGoroutines,
		"ok":    goroutineOK,
	}
	if !goroutineOK {
		alive = false
	}

	// Check 2: Recent panics
	now := time.Now().Unix()
	panicCount := s.liveness.panicCount.Load()
	lastPanic := s.liveness.lastPanicTime.Load()
	recentPanics := lastPanic > 0 && (now-lastPanic) < s.liveness.panicWindowSecs
	panicOK := !recentPanics
	checks["panics"] = map[string]interface{}{
		"count":          panicCount,
		"recent":         recentPanics,
		"window_seconds": s.liveness.panicWindowSecs,
		"ok":             panicOK,
	}
	if !panicOK {
		alive = false
	}

	// Check 3: Main loop responsiveness (heartbeat freshness)
	lastHeartbeat := s.liveness.lastHeartbeat.Load()
	heartbeatAge := now - lastHeartbeat
	heartbeatOK := heartbeatAge < 60 // Less than 60 seconds old
	checks["heartbeat"] = map[string]interface{}{
		"last_seconds_ago": heartbeatAge,
		"ok":               heartbeatOK,
	}
	if !heartbeatOK {
		alive = false
	}

	response := map[string]interface{}{
		"alive":  alive,
		"checks": checks,
	}

	if !alive {
		w.WriteHeader(http.StatusServiceUnavailable)
	}
	_ = json.NewEncoder(w).Encode(response)
}

// RegisterReadinessChecker adds a readiness checker to the server.
// Readiness checks are evaluated when /ready endpoint is called.
func (s *Server) RegisterReadinessChecker(checker ReadinessChecker) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.readinessCheckers = append(s.readinessCheckers, checker)
}

// RecordPanic records a panic event for liveness tracking.
// Call this from panic recovery handlers to track system health.
func (s *Server) RecordPanic() {
	s.liveness.panicCount.Add(1)
	s.liveness.lastPanicTime.Store(time.Now().Unix())
}

// Heartbeat updates the heartbeat timestamp to show the main loop is responsive.
// Call this periodically from long-running loops.
func (s *Server) Heartbeat() {
	s.liveness.lastHeartbeat.Store(time.Now().Unix())
}

// handleStatus returns current Pilot status
func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	s.mu.RLock()
	v := s.version
	ahSource := s.adapterHealthSource
	admSource := s.admissionSource
	billingSource := s.billingOverrideSource
	upgSource := s.upgradeSource
	runsSource := s.runsInProgressSource
	s.mu.RUnlock()

	resp := map[string]interface{}{
		"version":  v,
		"running":  s.running,
		"sessions": s.sessions.Count(),
		// GH-7092: true until MarkReady; while true the admission and
		// billing keys are not final.
		"starting": !s.ready.Load(),
	}
	if ahSource != nil {
		resp["adapters"] = ahSource.AdapterHealthSnapshot()
	}
	resp["admission_paused"] = false
	resp["admission_pause_owners"] = []string{}
	if admSource != nil {
		adm := admSource.AdmissionStatus()
		resp["admission_paused"] = adm.Paused
		if adm.Owners != nil {
			resp["admission_pause_owners"] = adm.Owners
		}
		if !adm.UsageLimitResumesAt.IsZero() {
			resp["admission_resumes_at"] = adm.UsageLimitResumesAt
		}
	}

	if billingSource != nil {
		st := billingSource.BillingOverride()
		resp["billing_mode"] = st.Mode
		resp["billing_mode_source"] = st.Source
		resp["billing_mode_until"] = formatBillingUntil(st.Until)
		resp["billing_config_mode"] = st.ConfigMode
	}

	resp["upgrade"] = upgradeStatusBody(upgSource)

	// GH-7137: the runs in progress of the whole daemon, in each answer and
	// with no dashboard scope rule; 0 when no source is set.
	runsInProgress := 0
	if runsSource != nil {
		runsInProgress = runsSource.RunsInProgress()
	}
	resp["runs_in_progress"] = runsInProgress

	_ = json.NewEncoder(w).Encode(resp)
}

// upgradeStatusBody builds the "upgrade" object of /api/v1/status (GH-7035).
// With no source it is {"state":"off"}. The state is "available" when the
// upgrader is idle and the version check sees a newer release; else it is the
// phase. Times are RFC 3339 texts, "" when no drain runs; blocked_by is never
// null.
func upgradeStatusBody(source UpgradeStatusSource) map[string]interface{} {
	if source == nil {
		return map[string]interface{}{"state": "off"}
	}
	st := source.UpgradeStatus()
	state := st.Phase
	if state == "" {
		state = "idle"
	}
	if state == "idle" && st.UpdateAvailable {
		state = "available"
	}
	blockedBy := st.BlockedBy
	if blockedBy == nil {
		blockedBy = []string{}
	}
	return map[string]interface{}{
		"state":            state,
		"current_version":  st.CurrentVersion,
		"latest_version":   st.LatestVersion,
		"releases_behind":  st.ReleasesBehind,
		"drain_started_at": formatBillingUntil(st.DrainStartedAt),
		"max_wait_until":   formatBillingUntil(st.MaxWaitUntil),
		"blocked_by":       blockedBy,
	}
}

// handleTasks returns current tasks
func (s *Server) handleTasks(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	// Return placeholder for now - tasks would come from executor/memory integration
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"tasks": []interface{}{},
	})
}

// handleAutopilot returns current autopilot state including active PRs.
func (s *Server) handleAutopilot(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	s.mu.RLock()
	provider := s.autopilotProvider
	s.mu.RUnlock()

	if provider == nil {
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"enabled":      false,
			"environment":  "",
			"autoRelease":  false,
			"activePRs":    []interface{}{},
			"failureCount": 0,
		})
		return
	}

	prs := provider.GetActivePRs()
	activePRs := make([]map[string]interface{}, 0, len(prs))
	for _, pr := range prs {
		activePRs = append(activePRs, map[string]interface{}{
			"number":     pr.PRNumber,
			"url":        pr.PRURL,
			"stage":      pr.Stage,
			"ciStatus":   pr.CIStatus,
			"error":      pr.Error,
			"branchName": pr.BranchName,
		})
	}

	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"enabled":      true,
		"environment":  provider.GetEnvironment(),
		"autoRelease":  provider.IsAutoReleaseEnabled(),
		"activePRs":    activePRs,
		"failureCount": provider.GetFailureCount(),
	})
}

// Router returns the server's message router for registering handlers.
func (s *Server) Router() *Router {
	return s.router
}

// handleLinearWebhook receives webhooks from Linear.
//
// TASK-295: if linearWebhookPublicKey is configured, the body's Ed25519
// signature (sent in the linear-signature header, hex-encoded) is verified
// before JSON parsing. Requests without a valid signature are rejected 401.
// If the public key is not configured, verification is skipped and the
// request is processed as before (logged at WARN so operators notice).
func (s *Server) handleLinearWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Read raw body — required for Ed25519 verification (signature covers the
	// exact bytes sent, before JSON parsing normalizes them).
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Failed to read request body", http.StatusBadRequest)
		return
	}

	signature := r.Header.Get("linear-signature")

	if s.linearWebhookPublicKey != nil {
		if verr := linear.VerifyLinearSignature(s.linearWebhookPublicKey, signature, body); verr != nil {
			logging.WithComponent("gateway").Warn("Linear webhook signature verification failed",
				slog.String("error", verr.Error()),
				slog.String("remote_addr", r.RemoteAddr),
			)
			http.Error(w, "Invalid signature", http.StatusUnauthorized)
			return
		}
	} else {
		// Public key not configured — log once-per-request at WARN so the
		// operator notices that they are running with verification disabled.
		// Pilot won't refuse the request (development & migration friendliness),
		// but the audit trail makes the gap visible.
		logging.WithComponent("gateway").Warn("Linear webhook signature verification SKIPPED — linearWebhookPublicKey not configured. Set adapters.linear.webhook_public_key to enable Ed25519 verification (TASK-295).")
	}

	var payload map[string]interface{}
	if err := json.Unmarshal(body, &payload); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	logging.WithComponent("gateway").Info("Received Linear webhook", slog.Any("type", payload["type"]))

	// Route to Linear adapter
	s.router.HandleWebhook("linear", payload)

	w.WriteHeader(http.StatusOK)
}

// handleGithubWebhook receives webhooks from GitHub
func (s *Server) handleGithubWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// GitHub sends event type in header
	eventType := r.Header.Get("X-GitHub-Event")
	signature := r.Header.Get("X-Hub-Signature-256")

	// Read raw body first (required for HMAC signature validation)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Failed to read request body", http.StatusBadRequest)
		return
	}

	// Validate webhook signature if secret is configured
	if s.githubWebhookSecret != "" {
		if !github.VerifyWebhookSignature(body, signature, s.githubWebhookSecret) {
			logging.WithComponent("gateway").Warn("GitHub webhook signature verification failed",
				slog.String("event_type", eventType))
			http.Error(w, "Invalid signature", http.StatusUnauthorized)
			return
		}
	}

	var payload map[string]interface{}
	if err := json.Unmarshal(body, &payload); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	// Add metadata to payload for handler
	payload["_event_type"] = eventType
	payload["_signature"] = signature

	logging.WithComponent("gateway").Info("Received GitHub webhook", slog.String("event_type", eventType))

	// Route to GitHub adapter
	s.router.HandleWebhook("github", payload)

	w.WriteHeader(http.StatusOK)
}

// handleJiraWebhook receives webhooks from Jira
func (s *Server) handleJiraWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Jira may send signature in header (if configured)
	signature := r.Header.Get("X-Hub-Signature")

	// Read the raw body once. Body-HMAC verification (TASK-333) must run over
	// the exact bytes Jira signed; decoding into a map and re-marshaling would
	// not reproduce them. Decode from the buffered bytes after stashing them.
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Failed to read request body", http.StatusBadRequest)
		return
	}

	var payload map[string]interface{}
	if err := json.Unmarshal(body, &payload); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	// Add metadata to payload for handler
	payload["_signature"] = signature
	payload["_raw_body"] = string(body)

	webhookEvent, _ := payload["webhookEvent"].(string)
	logging.WithComponent("gateway").Info("Received Jira webhook", slog.String("event", webhookEvent))

	// Route to Jira adapter
	s.router.HandleWebhook("jira", payload)

	w.WriteHeader(http.StatusOK)
}

// handleGitlabWebhook receives webhooks from GitLab
func (s *Server) handleGitlabWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// GitLab sends event type in header and uses simple token auth
	eventType := r.Header.Get("X-Gitlab-Event")
	token := r.Header.Get("X-Gitlab-Token")

	var payload map[string]interface{}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	// Add metadata to payload for handler
	payload["_event_type"] = eventType
	payload["_token"] = token

	logging.WithComponent("gateway").Info("Received GitLab webhook", slog.String("event_type", eventType))

	// Route to GitLab adapter
	s.router.HandleWebhook("gitlab", payload)

	w.WriteHeader(http.StatusOK)
}

// handleAsanaWebhook receives webhooks from Asana
func (s *Server) handleAsanaWebhook(w http.ResponseWriter, r *http.Request) {
	// Asana webhook handshake: respond with X-Hook-Secret header
	if hookSecret := r.Header.Get("X-Hook-Secret"); hookSecret != "" {
		logging.WithComponent("gateway").Info("Received Asana webhook handshake")
		w.Header().Set("X-Hook-Secret", hookSecret)
		w.WriteHeader(http.StatusOK)
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Asana sends signature in X-Hook-Signature header
	signature := r.Header.Get("X-Hook-Signature")

	// Read the raw body once. Body-HMAC verification (TASK-333) must run over
	// the exact bytes Asana signed; decoding into a map and re-marshaling would
	// not reproduce them. Decode from the buffered bytes after stashing them.
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Failed to read request body", http.StatusBadRequest)
		return
	}

	var payload map[string]interface{}
	if err := json.Unmarshal(body, &payload); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	// Add metadata to payload for handler
	payload["_signature"] = signature
	payload["_raw_body"] = string(body)

	logging.WithComponent("gateway").Info("Received Asana webhook")

	// Route to Asana adapter
	s.router.HandleWebhook("asana", payload)

	w.WriteHeader(http.StatusOK)
}

// handleAzureDevOpsWebhook receives webhooks from Azure DevOps service hooks
func (s *Server) handleAzureDevOpsWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Azure DevOps service hooks use basic auth for webhook secret verification
	// The secret is passed in the Authorization header or as a query parameter
	var secret string
	if user, pass, ok := r.BasicAuth(); ok {
		secret = user + ":" + pass
	}

	var payload map[string]interface{}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	// Add metadata to payload for handler
	payload["_secret"] = secret

	logging.WithComponent("gateway").Info("Received Azure DevOps webhook")

	// Route to Azure DevOps adapter
	s.router.HandleWebhook("azuredevops", payload)

	w.WriteHeader(http.StatusOK)
}

// handlePlaneWebhook receives webhooks from Plane.so
func (s *Server) handlePlaneWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	// Plane sends event metadata in headers
	eventType := r.Header.Get("X-Plane-Event")
	signature := r.Header.Get("X-Plane-Signature")
	deliveryID := r.Header.Get("X-Plane-Delivery")

	// Read raw body (needed for signature verification downstream)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "Failed to read request body", http.StatusBadRequest)
		return
	}

	var payload map[string]interface{}
	if err := json.Unmarshal(body, &payload); err != nil {
		http.Error(w, "Invalid JSON", http.StatusBadRequest)
		return
	}

	// Add metadata to payload for handler
	payload["_event_type"] = eventType
	payload["_signature"] = signature
	payload["_delivery_id"] = deliveryID
	payload["_raw_body"] = string(body)

	logging.WithComponent("gateway").Info("Received Plane webhook",
		slog.String("event_type", eventType),
		slog.String("delivery_id", deliveryID))

	// Route to Plane adapter
	s.router.HandleWebhook("plane", payload)

	w.WriteHeader(http.StatusOK)
}

// handleMetrics returns metrics in Prometheus text format
func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	exporter := s.prometheusExporter
	s.mu.RUnlock()

	if exporter == nil {
		http.Error(w, "Metrics not configured", http.StatusServiceUnavailable)
		return
	}

	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	if err := exporter.WritePrometheus(w); err != nil {
		http.Error(w, "Failed to write metrics", http.StatusInternalServerError)
		return
	}
}
