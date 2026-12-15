package gateway

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/qf-studio/pilot/internal/approval"
	"github.com/qf-studio/pilot/internal/logging"
	"github.com/qf-studio/pilot/internal/memory"
)

// SetDecisionRecorder wires the DecisionRecorder seam (typically *approval.Manager)
// used by POST /api/v1/approvals/{requestId}/decision (GH-4748 / C14 pilot write
// leg). Must be wired at both call sites Telegram/Slack use WithDecisionRecorder —
// gateway-mode and polling-mode in cmd/pilot/main.go — or the endpoint 503s in
// whichever mode is missing it. Until set, decisions cannot be recorded.
func (s *Server) SetDecisionRecorder(r approval.DecisionRecorder) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.decisionRecorder = r
}

// approvalResponse is one entry in GET /api/v1/approvals. ExecutionID, ProjectPath,
// PRNumber, and PRUrl are nullable: the approval_pending row (source of the pending
// list) has no execution linkage until SetApprovalRequestID runs, and that call is
// best-effort (see memory.Store.SetApprovalRequestID), so the join can legitimately
// miss. Project (GH-4773) is distinct from ProjectPath: it comes directly off the
// approval_pending row's own `project` column (the submitter's canonicalized project
// path), not the executions join, so it's populated even when the join misses. Also
// nullable — empty/pre-migration rows carry no project.
//
// GH-5858: Kind is always set (absent metadata = pr_approval, matching the
// console's own fallback); Mode, Reason and Title are nullable and come off the
// persisted request metadata (approval.MetaKind / MetaMode /
// MetaEscalationReason / MetaTaskTitle), so no schema change is needed.
//
// GH-6933: RootTaskID and Iteration are optional and omitted when absent. A
// request for the PR of a fix issue (a fix run after a request for changes,
// a review, a CI failure before the merge or a merge conflict) carries the
// task id of the first issue of the chain and the iteration of the fix issue
// (approval.MetaRootTaskID / MetaIteration), so the console shows every
// review of one piece of work on the first ticket. TaskID stays the fix
// issue's own. A row without them has no such keys, so an older console sees
// the same JSON as before.
type approvalResponse struct {
	RequestID   string    `json:"requestId"`
	ExecutionID *string   `json:"executionId"`
	TaskID      string    `json:"taskId"`
	ProjectPath *string   `json:"projectPath"`
	Project     *string   `json:"project"`
	PRNumber    *int      `json:"prNumber"`
	PRUrl       *string   `json:"prUrl"`
	RequestedAt time.Time `json:"requestedAt"`
	Kind        string    `json:"kind"`
	Mode        *string   `json:"mode"`
	Reason      *string   `json:"reason"`
	Title       *string   `json:"title"`
	RootTaskID  string    `json:"rootTaskId,omitempty"`
	Iteration   int       `json:"iteration,omitempty"`
}

// metaPositiveInt returns the whole number above zero at key in a persisted
// request's metadata, or 0. Metadata read back from the store decodes as JSON,
// so a number is a float64; an int is the shape before the store round trip.
func metaPositiveInt(meta map[string]interface{}, key string) int {
	switch v := meta[key].(type) {
	case int:
		if v > 0 {
			return v
		}
	case float64:
		if v >= 1 && v <= math.MaxInt32 && v == math.Trunc(v) {
			return int(v)
		}
	}
	return 0
}

// metaString returns the trimmed string at key in a persisted request's
// metadata, or nil when absent, not a string, or blank.
func metaString(meta map[string]interface{}, key string) *string {
	v, _ := meta[key].(string)
	v = strings.TrimSpace(v)
	if v == "" {
		return nil
	}
	return &v
}

// approvalKind maps persisted metadata to the wire kind; anything but an
// explicit "decision" is a pr_approval (rows predating GH-5858 carry no kind).
func approvalKind(meta map[string]interface{}) string {
	if k, _ := meta[approval.MetaKind].(string); k == approval.KindDecision {
		return approval.KindDecision
	}
	return approval.KindPRApproval
}

// approvalReason returns the first line of the request's escalation reason:
// the console renders it as a one-line why.
func approvalReason(meta map[string]interface{}) *string {
	r := metaString(meta, approval.MetaEscalationReason)
	if r == nil {
		return nil
	}
	line, _, _ := strings.Cut(*r, "\n")
	line = strings.TrimSpace(line)
	if line == "" {
		return nil
	}
	return &line
}

// maxChangesReasonBytes caps the instruction of a request_changes decision
// (GH-6926). It is the text of a fix run, so it gets more room than the
// 2 KB reject reason (maxLearningReasonBytes), which stays for approve/reject.
const maxChangesReasonBytes = 8192

// decisionRequestBody is the POST /api/v1/approvals/{requestId}/decision body.
// Decision is "approve", "reject" or "request_changes" (GH-6926).
type decisionRequestBody struct {
	Decision string `json:"decision"`
	By       string `json:"by"`
	// Reason is optional for approve and reject (≤ 2 KB) and is stored with
	// the decision (GH-7078); on a reject of this route a non-empty reason is
	// also written as a console-review learning for the project (GH-6011),
	// never on a reject of the control route. For request_changes it is
	// required (≤ 8 KB): it is the instruction of the fix run, and no
	// learning is written from it.
	Reason string `json:"reason,omitempty"`
}

// decisionOrigin is the route that a decision came through (GH-7078).
type decisionOrigin int

const (
	// originConsole is POST /api/v1/approvals/{requestId}/decision: the
	// console and other clients of the read token.
	originConsole decisionOrigin = iota
	// originControl is POST /api/v1/control/approvals/{requestId}/decision:
	// an MCP client agent with the control token.
	originControl
)

// decisionErrorBody is the JSON body of a 409 that the console must tell
// apart by code (GH-6926).
type decisionErrorBody struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// decisionResponseBody echoes the recorded decision.
type decisionResponseBody struct {
	RequestID string    `json:"requestId"`
	Decision  string    `json:"decision"`
	By        string    `json:"by"`
	DecidedAt time.Time `json:"decidedAt"`
}

// handleApprovals returns pending approval requests (GH-4748 / C14 pilot read leg).
// Pending = rows in approval_pending not yet expired — the same predicate
// TelegramHandler.Rehydrate / SlackHandler.Rehydrate use to decide what to
// re-notify after a restart (internal/approval/telegram.go, .../slack.go).
// Reused here rather than re-derived, per the task's explicit instruction not to
// invent a new pending predicate.
//
// GH-6933: rootTaskId and iteration come off the row's own metadata, written
// at submit time; the handler makes no GitHub call.
func (s *Server) handleApprovals(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	store := s.dashboardStore
	projectPath := s.dashboardProjectPath
	s.mu.RUnlock()

	if store == nil {
		http.Error(w, "dashboard store not configured", http.StatusServiceUnavailable)
		return
	}

	rows, err := store.LoadPendingApprovals()
	if err != nil {
		http.Error(w, "failed to fetch approvals", http.StatusInternalServerError)
		return
	}

	// GH-4773: canonicalize the scope filter the same way the row's own
	// `project` column was canonicalized at submit time (memory.
	// CanonicalizeProjectPath, the #4297 lesson), so the column comparison
	// below is robust regardless of how dashboardProjectPath was sourced.
	scopedProject := ""
	if projectPath != "" {
		scopedProject = memory.CanonicalizeProjectPath(projectPath)
	}

	now := time.Now()
	out := make([]approvalResponse, 0, len(rows))
	for _, row := range rows {
		if row.ExpiresAt.Before(now) {
			continue // expired, not yet pruned — same skip Rehydrate applies
		}

		resp := approvalResponse{
			RequestID:   row.ID,
			TaskID:      row.TaskID,
			RequestedAt: row.CreatedAt,
			Kind:        approvalKind(row.Metadata),
			Mode:        metaString(row.Metadata, approval.MetaMode),
			Reason:      approvalReason(row.Metadata),
			Title:       metaString(row.Metadata, approval.MetaTaskTitle),
		}
		if root := metaString(row.Metadata, approval.MetaRootTaskID); root != nil {
			resp.RootTaskID = *root
			resp.Iteration = metaPositiveInt(row.Metadata, approval.MetaIteration)
		}
		if row.Project != "" {
			proj := row.Project
			resp.Project = &proj
		}

		exec, execErr := store.GetExecutionByApprovalRequestID(row.ID)
		if execErr == nil && exec != nil {
			// GH-4773: prefer the row's own project column when it matches the
			// scope — it's a direct, non-best-effort attribution — but fall
			// back to the join-based check for legacy rows with no project
			// column (row.Project == ""), preserving today's behavior exactly.
			if projectPath != "" && exec.ProjectPath != projectPath && row.Project != scopedProject {
				continue
			}
			execID := exec.ID
			resp.ExecutionID = &execID
			pp := exec.ProjectPath
			resp.ProjectPath = &pp
			if exec.PRUrl != "" {
				prURL := exec.PRUrl
				resp.PRUrl = &prURL
				if n := parsePRNumberFromURL(prURL); n > 0 {
					resp.PRNumber = &n
				}
			}
		} else if projectPath != "" {
			// No execution linkage. GH-4773: previously this always excluded
			// the row (PR#4752 finding — scoped mode dropped it entirely).
			// Now include it when the row's own project column matches the
			// scope directly, since that attribution doesn't depend on the
			// best-effort executions join. Legacy rows with no project column
			// keep the prior exclude-on-unjoinable behavior.
			if row.Project == "" || row.Project != scopedProject {
				continue
			}
		}

		out = append(out, resp)
	}

	writeJSON(w, out)
}

// handleApprovalDecision records an approval, a rejection or a request for
// changes through the DecisionRecorder seam (GH-4748 / C14 pilot write leg).
// Delegates to Manager.RecordDecision — the
// same call Telegram/Slack button callbacks make — so in-process waiter cleanup
// (cancelling the goroutine blocked in SubmitApprovalRequest, if one is still
// alive) matches a channel decision exactly; a direct store write would skip that.
// Also deletes the persisted approval_pending row, mirroring the channel handlers'
// own decision path (they own that store via WithStore(); Manager does not), so a
// later Rehydrate() doesn't re-notify a request already decided over HTTP.
//
// Decision integrity (GH-4757 / PR#4752 review): Store.SetApprovalDecision now
// guards its UPDATE atomically (AND approval_decision = ”), so two racing
// decisions — two concurrent POSTs, or a POST racing a Telegram/Slack button
// tap — can never both win. The loser's RecordDecision call returns
// memory.ErrApprovalAlreadyDecided; this handler turns that into 409 rather
// than silently overwriting the winner's decision (both used to get 200).
// A pending row with no execution linkage (SetApprovalRequestID is
// best-effort — see memory.Store.SetApprovalRequestID) makes RecordDecision
// return sql.ErrNoRows; that is aligned with Telegram/Slack channel semantics
// (they treat this as warn-only and still resolve the request — see
// internal/approval/telegram.go:507, slack.go:391) instead of the previous
// 500 that left the pending row undecidable forever over HTTP.
//
// request_changes (GH-6926) asks for a fix run on the same branch with the
// reason as its instruction. It needs a reason (≤ 8 KB), a request of kind
// pr_approval and a recorder that carries the reason
// (approval.ReasonedDecisionRecorder; else 503, nothing recorded). Unlike
// approve/reject, an unlinked request is NOT resolved: with no tracked PR no
// fix run can start, so the answer is 409 changes_not_possible and the
// pending row stays. The review-fix iteration limit
// (approval.ErrChangesLimitReached) is 409 changes_limit_reached, pending row
// kept. No learning is written from the text.
func (s *Server) handleApprovalDecision(w http.ResponseWriter, r *http.Request) {
	requestID := r.PathValue("requestId")
	if requestID == "" {
		http.Error(w, "missing requestId", http.StatusBadRequest)
		return
	}

	var body decisionRequestBody
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid JSON body", http.StatusBadRequest)
		return
	}
	// GH-7078: the prefix mcp: (controlDecisionByPrefix) marks a decision of
	// the control route, which has the control token and an audit line. A
	// caller of this route must not write it, in any case of the letters.
	if strings.HasPrefix(strings.ToLower(strings.TrimSpace(body.By)), controlDecisionByPrefix) {
		http.Error(w, "the caller name prefix mcp: is reserved", http.StatusBadRequest)
		return
	}

	s.decideApproval(w, r, requestID, body, originConsole)
}

// decideApproval validates and records one decision and writes the answer.
// It is the shared body of handleApprovalDecision and
// handleControlApprovalDecision (GH-7060), so both routes have the same
// rules, status codes and JSON bodies. It returns the status it wrote and a
// short word for the audit line of the control route; the word never holds
// the reason text.
//
// Decision (GH-7078): a reject reason becomes a console-review learning
// only for originConsole. The executor puts those learnings into the prompt
// of each later run of the project as rules to obey; an MCP client agent
// reads ticket and pull request text of third persons, so a reason that it
// copies from there would be an instruction in each later prompt. For
// originControl the reason is stored with the decision only.
func (s *Server) decideApproval(w http.ResponseWriter, r *http.Request, requestID string, body decisionRequestBody, origin decisionOrigin) (int, string) {
	var decision approval.Decision
	switch body.Decision {
	case "approve":
		decision = approval.DecisionApproved
	case "reject":
		decision = approval.DecisionRejected
	case "request_changes":
		decision = approval.DecisionChangesRequested
	default:
		http.Error(w, `decision must be "approve", "reject" or "request_changes"`, http.StatusBadRequest)
		return http.StatusBadRequest, "bad_request"
	}
	if strings.TrimSpace(body.By) == "" {
		http.Error(w, "missing by", http.StatusBadRequest)
		return http.StatusBadRequest, "bad_request"
	}
	body.Reason = strings.TrimSpace(body.Reason)
	if decision == approval.DecisionChangesRequested {
		if body.Reason == "" {
			http.Error(w, "request_changes needs a reason", http.StatusBadRequest)
			return http.StatusBadRequest, "bad_request"
		}
		if len(body.Reason) > maxChangesReasonBytes {
			http.Error(w, "reason exceeds 8192 bytes", http.StatusBadRequest)
			return http.StatusBadRequest, "bad_request"
		}
	} else if len(body.Reason) > maxLearningReasonBytes {
		http.Error(w, "reason exceeds 2048 bytes", http.StatusBadRequest)
		return http.StatusBadRequest, "bad_request"
	}

	s.mu.RLock()
	store := s.dashboardStore
	recorder := s.decisionRecorder
	s.mu.RUnlock()

	if recorder == nil {
		http.Error(w, "decision recorder not configured", http.StatusServiceUnavailable)
		return http.StatusServiceUnavailable, "unavailable"
	}
	if store == nil {
		http.Error(w, "dashboard store not configured", http.StatusServiceUnavailable)
		return http.StatusServiceUnavailable, "unavailable"
	}

	pending, err := findPendingApproval(store, requestID)
	if err != nil {
		http.Error(w, "failed to look up approval", http.StatusInternalServerError)
		return http.StatusInternalServerError, "lookup_failed"
	}
	if pending == nil {
		// Not currently pending — tell "never existed"/"expired" (404) apart from
		// "already decided" (409) using the execution row's recorded decision.
		exec, execErr := store.GetExecutionByApprovalRequestID(requestID)
		if execErr == nil && exec != nil && exec.ApprovalDecision != "" {
			http.Error(w, "approval already decided", http.StatusConflict)
			return http.StatusConflict, "already_decided"
		}
		http.Error(w, "unknown approval request", http.StatusNotFound)
		return http.StatusNotFound, "not_found"
	}

	changes := decision == approval.DecisionChangesRequested
	if changes && approvalKind(pending.Metadata) != approval.KindPRApproval {
		http.Error(w, "request_changes is valid only for a pr_approval request", http.StatusBadRequest)
		return http.StatusBadRequest, "bad_request"
	}

	now := time.Now()
	var recErr error
	rr, reasoned := recorder.(approval.ReasonedDecisionRecorder)
	switch {
	case changes && !reasoned:
		// The text is the whole point of the decision: never record it
		// without the text.
		http.Error(w, "decision recorder cannot carry a reason", http.StatusServiceUnavailable)
		return http.StatusServiceUnavailable, "unavailable"
	case reasoned && (changes || body.Reason != ""):
		// GH-6305: the reject reason also goes onto the PR state so the daemon
		// can say it in the PR comment it leaves. GH-6926: for request_changes
		// it is the instruction of the fix run. GH-7078: an approve reason is
		// kept there too, as the record of why.
		recErr = rr.RecordDecisionWithReason(r.Context(), requestID, decision, body.By, body.Reason)
	default:
		recErr = recorder.RecordDecision(r.Context(), requestID, decision, body.By)
	}
	switch {
	case recErr == nil:
		// Recorded successfully — fall through to cleanup + 200 below.
	case errors.Is(recErr, memory.ErrApprovalAlreadyDecided):
		// Lost the race: the atomic guard in Store.SetApprovalDecision
		// rejected this write because another decider (a concurrent POST, or
		// a Telegram/Slack button tap) already recorded a decision first —
		// the recorded value never flips. Clean up the now-stale pending row
		// (idempotent if the winner already did) and report the conflict.
		if delErr := store.DeletePendingApproval(requestID); delErr != nil {
			logging.WithComponent("gateway").Warn("failed to delete persisted approval after losing decision race",
				slog.String("request_id", requestID), slog.Any("error", delErr))
		}
		http.Error(w, "approval already decided", http.StatusConflict)
		return http.StatusConflict, "already_decided"
	case errors.Is(recErr, approval.ErrChangesLimitReached):
		// GH-6926: nothing was stored and the request stays pending, so the
		// person can still approve or reject it.
		writeJSONStatus(w, http.StatusConflict, decisionErrorBody{
			Code:    "changes_limit_reached",
			Message: "the review-fix iteration limit is reached for this pull request; approve or reject it",
		})
		return http.StatusConflict, "changes_limit_reached"
	case changes && errors.Is(recErr, sql.ErrNoRows):
		// GH-6926: no execution row carries this request, so no tracked PR
		// can take a fix run. Unlike approve/reject, do not resolve it: keep
		// the pending row so the person can still approve or reject it.
		writeJSONStatus(w, http.StatusConflict, decisionErrorBody{
			Code:    "changes_not_possible",
			Message: "no tracked pull request is linked to this approval request; approve or reject it",
		})
		return http.StatusConflict, "changes_not_possible"
	case errors.Is(recErr, sql.ErrNoRows):
		// Unlinked request: no execution row carries this approval_request_id
		// (SetApprovalRequestID never landed the linkage), so there is
		// nothing to persist a decision onto. Warn and still resolve the
		// request — matching how Telegram/Slack treat this exact failure —
		// rather than 500ing forever with no channel button left to clear it.
		logging.WithComponent("gateway").Warn("HTTP decision on unlinked approval request — resolving without execution persistence",
			slog.String("request_id", requestID), slog.String("decision", body.Decision), slog.String("by", body.By))
	default:
		http.Error(w, "failed to record decision", http.StatusInternalServerError)
		return http.StatusInternalServerError, "record_failed"
	}

	if decision == approval.DecisionRejected && body.Reason != "" && origin == originConsole {
		exec, _ := store.GetExecutionByApprovalRequestID(requestID)
		s.recordRejectLearning(requestID, pending, exec, body.Reason, body.By)
	}

	if err := store.DeletePendingApproval(requestID); err != nil {
		logging.WithComponent("gateway").Warn("failed to delete persisted approval after HTTP decision",
			slog.String("request_id", requestID), slog.Any("error", err))
	}

	writeJSON(w, decisionResponseBody{
		RequestID: requestID,
		Decision:  body.Decision,
		By:        body.By,
		DecidedAt: now,
	})
	return http.StatusOK, "ok"
}

// findPendingApproval returns the approval_pending row for requestID, or nil if not
// found or already expired — mirroring the Rehydrate() predicate (see
// handleApprovals doc). A small linear scan over LoadPendingApprovals is
// intentional: the pending set is operator-facing ("needs you") and expected to
// stay small, matching how Rehydrate itself walks the full set.
func findPendingApproval(store DashboardStore, requestID string) (*memory.PendingApproval, error) {
	rows, err := store.LoadPendingApprovals()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	for _, row := range rows {
		if row.ID != requestID {
			continue
		}
		if row.ExpiresAt.Before(now) {
			return nil, nil
		}
		return row, nil
	}
	return nil, nil
}

// parsePRNumberFromURL extracts a PR number from a GitHub PR URL (".../pull/123").
// Returns 0 if the URL doesn't contain one. Deliberately duplicated from
// internal/executor.parsePRNumberFromURL rather than imported, to avoid pulling
// the executor package into gateway for one helper.
func parsePRNumberFromURL(url string) int {
	idx := strings.LastIndex(url, "/pull/")
	if idx < 0 {
		return 0
	}
	numStr := strings.TrimSpace(url[idx+len("/pull/"):])
	if slashIdx := strings.Index(numStr, "/"); slashIdx >= 0 {
		numStr = numStr[:slashIdx]
	}
	n, err := strconv.Atoi(numStr)
	if err != nil {
		return 0
	}
	return n
}
