package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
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
	switch {
	case token == "":
		if reason == "" {
			reason = "no control token"
		}
		return "", reason
	// Decision: the server checks the read auth again, so a caller that
	// sets a control token on a server with no api-token auth still gets
	// no control routes.
	case s.auth == nil || s.auth.config == nil || s.auth.config.Type != AuthTypeAPIToken || s.auth.config.Token == "":
		return "", "auth type is not " + string(AuthTypeAPIToken)
	}
	return token, ""
}

// registerControlRoutes adds the control group to mux when the control
// token is set, and writes the on/off line of the daemon start.
func (s *Server) registerControlRoutes(mux *http.ServeMux) {
	log := logging.WithComponent("gateway")
	token, reason := s.controlRoutesToken()
	if token == "" {
		log.Info("control routes are off", slog.String("reason", reason))
		return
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

	// Decision: the group sits on the main mux, not behind the middleware of
	// the read token, and has its own gate. The read token and the loopback
	// rule of claude-code never open it.
	mux.Handle(controlPrefix, controlAuthGate(token, controlMux))
	log.Info("control routes are on")
}

// controlAuthGate checks the bearer token of a control request in constant
// time against the control token and bounds the request body. No header or
// a wrong token gives 401 and one audit line with the action "refused".
func controlAuthGate(token string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := extractBearerToken(r)
		if got == "" || !secureCompare(got, token) {
			w.Header().Set("WWW-Authenticate", "Bearer")
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			controlAudit(r, "refused", r.URL.Path, http.StatusUnauthorized, "unauthorized")
			return
		}
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, controlMaxBodyBytes)
		}
		next.ServeHTTP(w, r)
	})
}

// readControlBody reads the body of a control request within the limit of
// controlMaxBodyBytes. On a body over the limit it answers 413 and returns
// false; the caller then writes its audit line with that status.
func readControlBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	if r.Body == nil {
		return nil, true
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return nil, false
	}
	return body, true
}

// controlAudit writes the one audit line of a control call. Each control
// handler calls it one time at its end; the gate calls it for a refused
// call, with no actor. extra pairs follow the target, each one its own key
// (GH-7078). No line holds a token or a header other than the actor.
func controlAudit(r *http.Request, action, target string, status int, word string, extra ...slog.Attr) {
	attrs := []any{
		slog.String("action", action),
		slog.String("target", target),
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
	logging.WithComponent(controlAuditComponent).Info("control call", attrs...)
}

// controlActor returns the X-Pilot-Actor value cut to controlActorMaxRunes,
// or "unknown" when the header is absent.
func controlActor(r *http.Request) string {
	actor := r.Header.Get(controlActorHeader)
	if actor == "" {
		return "unknown"
	}
	if runes := []rune(actor); len(runes) > controlActorMaxRunes {
		actor = string(runes[:controlActorMaxRunes])
	}
	return actor
}

// handleControlPing is the control route with no effect: a client checks
// its control token with it. POST /api/v1/control/ping answers {"ok":true}.
func (s *Server) handleControlPing(w http.ResponseWriter, r *http.Request) {
	if _, ok := readControlBody(w, r); !ok {
		controlAudit(r, "ping", "daemon", http.StatusRequestEntityTooLarge, "too_large")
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
	if _, ok := readControlBody(w, r); !ok {
		controlAudit(r, action, owner, http.StatusRequestEntityTooLarge, "too_large")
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
		wasHeld := false
		for _, o := range status.AdmissionStatus().Owners {
			if o == owner {
				wasHeld = true
				break
			}
		}
		control.PauseAdmissionFor(owner)
		if !wasHeld {
			logging.WithComponent("gateway").Warn("admission paused by the operator: the pause stays until a resume call or the next start of the daemon",
				slog.String("owner", owner),
				slog.String("by", controlActor(r)))
		}
	} else {
		control.ResumeAdmissionFor(owner)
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
// limit. accepted gives 202; busy and no_update give 409; a daemon with no
// self-upgrade gives 501 with the result not_supported. The upgrade itself
// runs later in the upgrader goroutine; pilot_status shows its progress.
func (s *Server) handleControlUpgrade(w http.ResponseWriter, r *http.Request) {
	const action = "upgrade_start"
	if _, ok := readControlBody(w, r); !ok {
		controlAudit(r, action, "", http.StatusRequestEntityTooLarge, "too_large")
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
	case UpgradeRequestBusy, UpgradeRequestNoUpdate:
		status = http.StatusConflict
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
	raw, ok := readControlBody(w, r)
	if !ok {
		controlAudit(r, action, requestID, http.StatusRequestEntityTooLarge, "too_large")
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

	status, word := s.decideApproval(w, r, requestID, decisionRequestBody{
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
// project, 409 for each other refusal. "not retriable" may carry ": STATUS".
func taskRetryStatus(result TaskRetryResult) int {
	switch {
	case result == TaskRetryApplied:
		return http.StatusAccepted
	case result == TaskRetryUnknownTask, result == TaskRetryUnknownProject:
		return http.StatusNotFound
	case result == TaskRetryInProgress, result == TaskRetryAlreadyDone,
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
	raw, ok := readControlBody(w, r)
	if !ok {
		controlAudit(r, action, taskID, http.StatusRequestEntityTooLarge, "too_large")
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
	var status int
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
