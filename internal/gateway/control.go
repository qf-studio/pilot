package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/logging"
)

const (
	// controlPrefix is the prefix of the control routes on the main mux
	// (GH-7052): routes that change the state of the daemon.
	controlPrefix = "/api/v1/control/"

	// controlMaxBodyBytes bounds the body of a control request. A control
	// call names an action and a target; 64 KB leaves room for any of them.
	controlMaxBodyBytes = 64 << 10

	// controlActorHeader names the actor of a control call for the audit
	// line. It is a label, not a credential: the bearer token is the check.
	controlActorHeader = "X-Pilot-Actor"

	// controlActorMaxRunes cuts the actor value of the audit line.
	controlActorMaxRunes = 80

	// controlTargetMaxRunes cuts the target of the audit line (GH-7082): a
	// path of a caller can be of any length.
	controlTargetMaxRunes = 200

	// controlAuditComponent is the component of each audit line.
	controlAuditComponent = "gateway.control"
)

// SetControlToken sets the control token of the gateway and the reason for
// the log when it is empty. It must be called before Start: newMux reads it
// when it registers the routes. An empty token leaves every path under
// /api/v1/control/ absent. Both daemon start sites call it through
// config.(*Config).NewGatewayServer.
func (s *Server) SetControlToken(token, offReason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.controlToken = token
	s.controlOffReason = offReason
}

// controlRoutesToken returns the control token when the control routes may
// exist, or "" and the reason for the log. The reason never holds a token.
func (s *Server) controlRoutesToken() (token, reason string) {
	s.mu.RLock()
	token, reason = s.controlToken, s.controlOffReason
	s.mu.RUnlock()
	if token == "" {
		if reason == "" {
			reason = "no control token"
		}
		return "", reason
	}
	// Decision: the server checks the read auth and the rules of the token
	// again (GH-7082), so a caller that sets a control token by another path
	// than config.GatewayControlToken still gets no control routes when a
	// rule does not hold.
	switch {
	case s.auth == nil || s.auth.config == nil || s.auth.config.Type != AuthTypeAPIToken:
		return "", "auth type is not " + string(AuthTypeAPIToken)
	case s.auth.config.Token == "":
		return "", ControlOffNoReadToken
	case token == s.auth.config.Token:
		return "", ControlOffEqualsReadToken
	case strings.TrimSpace(token) != token:
		return "", ControlOffSpace
	}
	return token, ""
}

// Reasons of the off line of the control routes that the config check and
// the server check share (GH-7082).
const (
	ControlOffNoReadToken     = "no read token"
	ControlOffEqualsReadToken = "control token equals the read token"
	ControlOffSpace           = "control token has a space at its start or end"
)

// controlRoutesOffBody is the answer to each request under the control path
// when the control routes are off (GH-7082).
const controlRoutesOffBody = `{"error":"control routes are off"}`

// controlRoutesHandler returns the handler of each request whose clean path
// is /api/v1/control or under /api/v1/control/, and writes the on/off line
// of the daemon start. With the routes on it is the gate in front of the
// control mux; with them off it answers 404 with controlRoutesOffBody.
func (s *Server) controlRoutesHandler() http.Handler {
	log := logging.WithComponent("gateway")
	token, reason := s.controlRoutesToken()
	if token == "" {
		log.Info("control routes are off", slog.String("reason", reason))
		return http.HandlerFunc(controlRoutesOff)
	}

	controlMux := http.NewServeMux()
	// Each control route is registered for POST only: the mux answers 405
	// to another method.
	controlMux.HandleFunc("POST "+controlPrefix+"ping", s.handleControlPing)
	controlMux.HandleFunc("POST "+controlPrefix+"admission/pause", s.handleControlAdmissionPause)
	controlMux.HandleFunc("POST "+controlPrefix+"admission/resume", s.handleControlAdmissionResume)
	controlMux.HandleFunc("POST "+controlPrefix+"upgrade", s.handleControlUpgrade)
	controlMux.HandleFunc("POST "+controlPrefix+"approvals/{requestId}/decision", s.handleControlApprovalDecision)
	controlMux.HandleFunc("POST "+controlPrefix+"tasks/{taskId}/retry", s.handleControlTaskRetry)

	log.Info("control routes are on")
	return controlAuthGate(token, controlMux)
}

// controlRoutesOff answers a request under the control path of a daemon
// with no control routes: 404 and a JSON body that names the cause, with no
// audit line, as the routes do not exist.
func controlRoutesOff(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, controlRoutesOffBody+"\n")
}

// withControlRoutes puts control in front of mux for each path whose clean
// form is /api/v1/control or under /api/v1/control/; each other path goes
// to mux.
//
// Decision (GH-7082): the split comes before the main mux, not as a pattern
// of it. The main mux answers a path that is not clean (a double slash) and
// the path with no slash at its end with a redirect before any handler, so
// such a call got no token check and no audit line, and a caller with no
// token learned that the routes are on. The split also sits before the
// middleware of the read token: with the routes off, the control token
// gets the 404 of absent routes, never the 401 of the read token.
func withControlRoutes(mux, control http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isControlPath(r.URL.Path) {
			control.ServeHTTP(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// isControlPath reports whether the clean form of p is the control path or
// a path under it.
func isControlPath(p string) bool {
	clean := cleanControlPath(p)
	return clean == strings.TrimSuffix(controlPrefix, "/") || strings.HasPrefix(clean, controlPrefix)
}

// cleanControlPath is the clean form of p as http.ServeMux builds it: one
// leading slash, no double slash, no dot part, and a slash at the end kept.
func cleanControlPath(p string) string {
	if p == "" {
		return "/"
	}
	if p[0] != '/' {
		p = "/" + p
	}
	np := path.Clean(p)
	if p[len(p)-1] == '/' && np != "/" {
		np += "/"
	}
	return np
}

// controlAuditKey is the context key of the audit mark of a control call.
type controlAuditKey struct{}

// controlAuditMark records that a handler wrote the audit line of a call.
// The handler runs in the goroutine of the gate, so no lock is needed.
type controlAuditMark struct{ written bool }

// controlStatusWriter keeps the status that the handler wrote, for the
// audit line of the gate.
type controlStatusWriter struct {
	http.ResponseWriter
	status int
}

func (w *controlStatusWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *controlStatusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// Unwrap lets http.ResponseController reach the writer of the server.
func (w *controlStatusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// statusCode is the written status; a handler that wrote nothing gave 200.
func (w *controlStatusWriter) statusCode() int {
	if w.status == 0 {
		return http.StatusOK
	}
	return w.status
}

// controlAuthGate checks the bearer token of a control request in constant
// time against the control token and bounds the request body. No header or
// a wrong token gives 401 and one Warn audit line with the action
// "refused", within the rate limit of controlRefusedLog.
//
// Decision (GH-7082): the gate is the one place for the audit of a call that
// no handler audits. A call with a good token whose path the control mux
// does not know (404), whose method is wrong (405) or whose path is not
// clean (404, never a redirect) gets one line with the action "unknown";
// a handler that wrote its own line sets the mark, so a known route still
// has exactly one line.
func controlAuthGate(token string, next http.Handler) http.Handler {
	return &controlGate{token: token, next: next, refused: newControlRefusedLog(time.Now)}
}

// controlGate is the handler of controlAuthGate.
type controlGate struct {
	token   string
	next    http.Handler
	refused *controlRefusedLog
}

func (g *controlGate) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	got := extractBearerToken(r)
	if got == "" || !secureCompare(got, g.token) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		g.refused.log(r)
		return
	}
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, controlMaxBodyBytes)
	}
	mark := &controlAuditMark{}
	r = r.WithContext(context.WithValue(r.Context(), controlAuditKey{}, mark))
	sw := &controlStatusWriter{ResponseWriter: w}
	if cleanControlPath(r.URL.Path) == r.URL.Path {
		g.next.ServeHTTP(sw, r)
	} else {
		http.NotFound(sw, r)
	}
	if !mark.written {
		status := sw.statusCode()
		controlAudit(r, "unknown", r.URL.Path, status, controlStatusWord(status))
	}
}

// controlStatusWord is the outcome word of a status: its text in lower case
// with "_" for each space, for example not_found.
func controlStatusWord(status int) string {
	text := http.StatusText(status)
	if text == "" {
		return "unknown"
	}
	return strings.ReplaceAll(strings.ToLower(text), " ", "_")
}

// controlRefusedLog writes the audit line of a refused call, at most
// controlRefusedPerSecond lines in each second for the whole gate. The
// first refused call after a second in which the limit was passed first
// writes one line "refused calls dropped from the log" with the count.
type controlRefusedLog struct {
	mu          sync.Mutex
	now         func() time.Time
	windowStart time.Time
	inWindow    int
	dropped     int
}

// controlRefusedPerSecond is the limit of refused lines in one second
// (GH-7082): a caller with no token cannot flood the daemon log.
const controlRefusedPerSecond = 10

func newControlRefusedLog(now func() time.Time) *controlRefusedLog {
	return &controlRefusedLog{now: now}
}

// log writes the line of the refused call r, or counts it as dropped.
func (l *controlRefusedLog) log(r *http.Request) {
	l.mu.Lock()
	now := l.now()
	dropped := 0
	if l.windowStart.IsZero() || now.Sub(l.windowStart) >= time.Second || now.Before(l.windowStart) {
		dropped, l.dropped = l.dropped, 0
		l.windowStart, l.inWindow = now, 0
	}
	write := l.inWindow < controlRefusedPerSecond
	if write {
		l.inWindow++
	} else {
		l.dropped++
	}
	l.mu.Unlock()

	if dropped > 0 {
		logging.WithComponent(controlAuditComponent).Warn("refused calls dropped from the log",
			slog.Int("count", dropped))
	}
	if write {
		controlAudit(r, "refused", r.URL.Path, http.StatusUnauthorized, "unauthorized")
	}
}

// readControlBody reads the body of a control request within the limit of
// controlMaxBodyBytes. On an error it answers and returns the status and
// the audit word for the line of the caller: 413 too_large only for a body
// over the limit, 400 bad_body for each other read error (a client that
// stopped, a broken connection). status 0 means the body was read.
func readControlBody(w http.ResponseWriter, r *http.Request) (body []byte, status int, word string) {
	if r.Body == nil {
		return nil, 0, ""
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return nil, http.StatusRequestEntityTooLarge, "too_large"
		}
		http.Error(w, "request body could not be read", http.StatusBadRequest)
		return nil, http.StatusBadRequest, "bad_body"
	}
	return body, 0, ""
}

// controlAudit writes the one audit line of a control call. Each control
// handler calls it one time at its end; the gate calls it for a refused
// call, with no actor, and for a call that no handler audited. extra pairs
// follow the target, each one its own key (GH-7078). No line holds a token
// or a header other than the actor. The target is cut to
// controlTargetMaxRunes.
//
// The line of a refused call is a Warn line, so it stays with the log level
// warn; the line of an accepted call is an Info line (GH-7082).
func controlAudit(r *http.Request, action, target string, status int, word string, extra ...slog.Attr) {
	if mark, ok := r.Context().Value(controlAuditKey{}).(*controlAuditMark); ok {
		mark.written = true
	}
	attrs := []any{
		slog.String("action", action),
		slog.String("target", cutRunes(target, controlTargetMaxRunes)),
	}
	for _, a := range extra {
		attrs = append(attrs, a)
	}
	if action != "refused" {
		attrs = append(attrs, slog.String("by", controlActor(r)))
	}
	attrs = append(attrs,
		slog.String("remote_addr", r.RemoteAddr),
		slog.String("outcome", fmt.Sprintf("%d %s", status, word)),
	)
	log := logging.WithComponent(controlAuditComponent)
	if action == "refused" {
		log.Warn("control call", attrs...)
		return
	}
	log.Info("control call", attrs...)
}

// controlActor returns the X-Pilot-Actor value cut to controlActorMaxRunes,
// or "unknown" when the header is absent.
func controlActor(r *http.Request) string {
	actor := r.Header.Get(controlActorHeader)
	if actor == "" {
		return "unknown"
	}
	return cutRunes(actor, controlActorMaxRunes)
}

// handleControlPing is the control route with no effect: a client checks
// its control token with it. POST /api/v1/control/ping answers {"ok":true}.
func (s *Server) handleControlPing(w http.ResponseWriter, r *http.Request) {
	if _, status, word := readControlBody(w, r); status != 0 {
		controlAudit(r, "ping", "daemon", status, word)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	controlAudit(r, "ping", "daemon", http.StatusOK, "ok")
}

// controlAdmissionResponse is the answer of admission/pause and
// admission/resume: the admission state after the call.
type controlAdmissionResponse struct {
	Paused bool     `json:"paused"`
	Owners []string `json:"owners"`
}

// handleControlAdmissionPause pauses the admission of new tickets for the
// operator owner. POST /api/v1/control/admission/pause (GH-7053).
func (s *Server) handleControlAdmissionPause(w http.ResponseWriter, r *http.Request) {
	s.handleControlAdmission(w, r, "admission_pause", true)
}

// handleControlAdmissionResume ends the pause of the operator owner only. A
// pause of another owner stays: the answer is then 200 with paused true and
// that owner in the list. POST /api/v1/control/admission/resume (GH-7053).
func (s *Server) handleControlAdmissionResume(w http.ResponseWriter, r *http.Request) {
	s.handleControlAdmission(w, r, "admission_resume", false)
}

// handleControlAdmission is the body of both admission routes. The owner is
// always executor.AdmissionPauseOwnerOperator.
//
// Decision: the request body is read only for its size limit and never
// parsed. An owner from the caller would let a resume end the pause of the
// self-upgrade, the usage limit, the billing key or the platform breaker.
func (s *Server) handleControlAdmission(w http.ResponseWriter, r *http.Request, action string, pause bool) {
	const owner = executor.AdmissionPauseOwnerOperator
	if _, status, word := readControlBody(w, r); status != 0 {
		controlAudit(r, action, owner, status, word)
		return
	}

	s.mu.RLock()
	control, status := s.admissionControl, s.admissionSource
	s.mu.RUnlock()
	if status == nil {
		status, _ = control.(AdmissionStatusSource)
	}
	if control == nil || status == nil {
		http.Error(w, "admission control not available", http.StatusServiceUnavailable)
		controlAudit(r, action, owner, http.StatusServiceUnavailable, "unavailable")
		return
	}

	if pause {
		// GH-7112: the source decides a new pause under its own lock, so of
		// two pause calls at the same moment only one writes the Warn line.
		if control.PauseAdmissionFor(owner) {
			logging.WithComponent("gateway").Warn("admission paused by the operator: the pause stays until a resume call, a crash or a hand restart of the daemon; the self-upgrade waits while it is in force",
				slog.String("owner", owner),
				slog.String("by", controlActor(r)))
		}
	} else {
		_ = control.ResumeAdmissionFor(owner)
	}

	st := status.AdmissionStatus()
	resp := controlAdmissionResponse{Paused: st.Paused, Owners: st.Owners}
	if resp.Owners == nil {
		resp.Owners = []string{}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
	controlAudit(r, action, owner, http.StatusOK, "ok")
}

// controlUpgradeResponse is the answer of the route upgrade (GH-7059).
type controlUpgradeResponse struct {
	Result         UpgradeRequestResult `json:"result"`
	CurrentVersion string               `json:"current_version"`
	LatestVersion  string               `json:"latest_version"`
}

// handleControlUpgrade asks the daemon to start the self-upgrade. POST
// /api/v1/control/upgrade (GH-7059). The body is read only for its size
// limit. accepted gives 202; busy, no_update and operator_pause (GH-7105)
// give 409; no_version_check (GH-7120: the daemon has no result of a version
// check yet) gives 503; a daemon with no self-upgrade (gateway mode, or a
// Homebrew install since GH-7120) gives 501 with the result not_supported.
// The upgrade itself runs later in the upgrader goroutine; pilot_status
// shows its progress.
func (s *Server) handleControlUpgrade(w http.ResponseWriter, r *http.Request) {
	const action = "upgrade_start"
	if _, status, word := readControlBody(w, r); status != 0 {
		controlAudit(r, action, "", status, word)
		return
	}

	s.mu.RLock()
	source, version := s.upgradeRequestSource, s.version
	s.mu.RUnlock()

	req := UpgradeRequest{Result: UpgradeRequestNotSupported, CurrentVersion: version}
	if source != nil {
		req = source.RequestUpgrade()
	}

	var status int
	switch req.Result {
	case UpgradeRequestAccepted:
		status = http.StatusAccepted
	case UpgradeRequestBusy, UpgradeRequestNoUpdate, UpgradeRequestOperatorPause:
		status = http.StatusConflict
	case UpgradeRequestNoVersionCheck:
		status = http.StatusServiceUnavailable
	case UpgradeRequestNotSupported:
		status = http.StatusNotImplemented
	default:
		status = http.StatusInternalServerError
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(controlUpgradeResponse(req))
	controlAudit(r, action, req.LatestVersion, status, string(req.Result))
}

// controlDecisionBody is the body of the control route of a decision
// (GH-7060). It has no field by: the caller name is fixed by the route.
type controlDecisionBody struct {
	Decision string `json:"decision"`
	Reason   string `json:"reason,omitempty"`
}

// controlDecisionByPrefix is the prefix of the caller name of a decision
// over the control route; the rest is the actor of the audit line. The
// existing decision route refuses a caller name with it (GH-7078). It is
// lower case: that route compares it with the lower-cased name.
const controlDecisionByPrefix = "mcp:"

// handleControlApprovalDecision decides an approval request. POST
// /api/v1/control/approvals/{requestId}/decision (GH-7060). The rules, the
// status codes and the answers are those of handleApprovalDecision: both
// call decideApproval, this route with originControl, so a reject reason
// is stored with the decision and never written as a review learning
// (GH-7078).
//
// Decision: the caller name is "mcp:" and the actor of the audit line, not
// a value of the body. A field by in the body is ignored, so the model of an
// agent cannot name a person as the decider. The reason text never goes
// into the audit line.
//
// Decision (GH-7078): the audit line has the request id as target and the
// decision as its own pair, and a request id with white space is refused
// before the decision: the line has one reading.
func (s *Server) handleControlApprovalDecision(w http.ResponseWriter, r *http.Request) {
	const action = "approval_decision"
	requestID := r.PathValue("requestId")
	raw, status, word := readControlBody(w, r)
	if status != 0 {
		controlAudit(r, action, requestID, status, word)
		return
	}
	if requestID == "" {
		http.Error(w, "missing requestId", http.StatusBadRequest)
		controlAudit(r, action, requestID, http.StatusBadRequest, "bad_request")
		return
	}
	if strings.IndexFunc(requestID, unicode.IsSpace) >= 0 {
		http.Error(w, "invalid request id", http.StatusBadRequest)
		controlAudit(r, action, requestID, http.StatusBadRequest, "bad_request")
		return
	}

	var in controlDecisionBody
	if err := json.Unmarshal(raw, &in); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		controlAudit(r, action, requestID, http.StatusBadRequest, "bad_request")
		return
	}

	// Only a known decision word goes into the line: any other value is
	// text of the caller.
	var decisionPair []slog.Attr
	switch in.Decision {
	case "approve", "reject", "request_changes":
		decisionPair = append(decisionPair, slog.String("decision", in.Decision))
	}

	status, word = s.decideApproval(w, r, requestID, decisionRequestBody{
		Decision: in.Decision,
		By:       controlDecisionByPrefix + controlActor(r),
		Reason:   in.Reason,
	}, originControl)
	controlAudit(r, action, requestID, status, word, decisionPair...)
}

// controlTaskRetryBody is the optional body of the control route of a
// retry (GH-7061).
type controlTaskRetryBody struct {
	Project string `json:"project,omitempty"`
}

// controlTaskRetryResponse is the answer of the control route of a retry.
// Changes is never null. Projects is set for the result "project needed".
type controlTaskRetryResponse struct {
	Result   TaskRetryResult `json:"result"`
	Changes  []string        `json:"changes"`
	Projects []string        `json:"projects,omitempty"`
	Error    string          `json:"error,omitempty"`
}

// ErrTaskRetryStore marks an error of a TaskRetrySource that comes from the
// read of the last execution row, before any call to GitHub (GH-7067): the
// route answers 500 with its own text, not 502 "a call to GitHub failed".
var ErrTaskRetryStore = errors.New("reading the task store failed")

// taskRetryTriggerOffResult is the result word and the audit outcome of a
// gesture that left the trigger label off the issue (GH-7072).
const taskRetryTriggerOffResult TaskRetryResult = "trigger label off"

// taskRetryBadIDText is the 400 text of a task id that is not "GH-" and a
// number (GH-7072).
const taskRetryBadIDText = "retry covers GitHub tickets only (GH- and a number)"

// taskRetryStatus maps a result word of TaskRetrySource to the status of
// the answer: 202 for the applied gesture, 404 for an unknown task or
// project, 409 for each other refusal. "not retriable" may carry ": STATUS";
// "in progress" may carry ": HINT" (GH-7087: a stale pilot-in-progress).
func taskRetryStatus(result TaskRetryResult) int {
	switch {
	case result == TaskRetryApplied:
		return http.StatusAccepted
	case result == TaskRetryUnknownTask, result == TaskRetryUnknownProject:
		return http.StatusNotFound
	case result == TaskRetryInProgress, strings.HasPrefix(string(result), string(TaskRetryInProgress)+":"),
		result == TaskRetryAlreadyDone,
		result == TaskRetryIssueClosed, result == TaskRetryOpenPullRequest,
		result == TaskRetryBudgetUsedUp, result == TaskRetryProjectNeeded,
		result == TaskRetryRepositoryNotClear,
		result == TaskRetryNotRetriable, strings.HasPrefix(string(result), string(TaskRetryNotRetriable)+":"):
		return http.StatusConflict
	default:
		return http.StatusInternalServerError
	}
}

// handleControlTaskRetry applies the retry gesture of a GitHub ticket. POST
// /api/v1/control/tasks/{taskId}/retry (GH-7061), optional body
// {"project": PATH}. The task id is "GH-" and a number (ParseGitHubTaskID).
//
// Decision: the body field project, when it is given, decides the project,
// also on a daemon with the dashboard scope of one project (GH-7072). A
// retry changes labels on a real issue: the scope rule of the read routes
// would act on the same number in the wrong project. With no body project
// the scope path is used; the source answers "unknown project" (404) for a
// project with no GitHub poller and "project needed" (409) when no project
// is given and rows of the task are in more than one project.
//
// Decision: the answer says that the gesture is on the issue, not that the
// ticket is queued: the poller and the re-arm probes act at their next tick.
// The error text of the source is never in the answer (a GitHub error can
// hold a URL); the answer has a short fixed text and the changes made.
func (s *Server) handleControlTaskRetry(w http.ResponseWriter, r *http.Request) {
	const action = "task_retry"
	taskID := r.PathValue("taskId")
	raw, status, word := readControlBody(w, r)
	if status != 0 {
		controlAudit(r, action, taskID, status, word)
		return
	}
	if _, ok := ParseGitHubTaskID(taskID); !ok {
		http.Error(w, taskRetryBadIDText, http.StatusBadRequest)
		controlAudit(r, action, taskID, http.StatusBadRequest, "bad_request")
		return
	}
	var in controlTaskRetryBody
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			http.Error(w, "invalid JSON body", http.StatusBadRequest)
			controlAudit(r, action, taskID, http.StatusBadRequest, "bad_request")
			return
		}
	}

	s.mu.RLock()
	source, projectPath := s.taskRetrySource, s.dashboardProjectPath
	s.mu.RUnlock()
	if in.Project != "" {
		projectPath = in.Project
	}

	resp := controlTaskRetryResponse{Changes: []string{}}
	if source == nil {
		resp.Result = "not supported"
		status = http.StatusNotImplemented
	} else {
		out, err := source.RetryTask(r.Context(), taskID, projectPath)
		if out.Changes != nil {
			resp.Changes = out.Changes
		}
		resp.Result = out.Result
		resp.Projects = out.Projects
		status = taskRetryStatus(out.Result)
		if err != nil {
			logging.WithComponent(controlAuditComponent).Warn("task retry stopped on an error",
				slog.String("task_id", taskID), slog.Int("changes", len(resp.Changes)), slog.Any("error", err))
			resp.Result = "error"
			resp.Projects = nil
			var triggerOff *TaskRetryTriggerOffError
			switch {
			case errors.Is(err, ErrTaskRetryStore):
				resp.Error = "the execution store did not answer; no label was changed"
				status = http.StatusInternalServerError
			case errors.As(err, &triggerOff):
				resp.Result = taskRetryTriggerOffResult
				resp.Error = "a call to GitHub failed; the trigger label is OFF the issue; add it by hand (" + triggerOff.Label + "); the changes listed were made"
				status = http.StatusBadGateway
			default:
				resp.Error = "a call to GitHub failed; the changes listed were made"
				status = http.StatusBadGateway
			}
		}
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(resp)
	controlAudit(r, action, taskID, status, string(resp.Result))
}
