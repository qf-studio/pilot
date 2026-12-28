package approval

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/qf-studio/pilot/internal/logging"
	"github.com/qf-studio/pilot/internal/memory"
)

// Manager coordinates approval workflows across multiple channels
type Manager struct {
	config        *Config
	handlers      map[string]Handler // Channel name -> handler
	pending       map[string]*pendingRequest
	cancelled     map[string]struct{} // request IDs cancelled by Cancel; later decisions are ignored (GH-6131)
	ruleEvaluator *RuleEvaluator
	stateWriter   PRStateWriter        // optional; persists decisions for async dispatch
	pendingStore  PendingApprovalStore // optional; persists the pending-approval row before the send (GH-6788)
	mu            sync.RWMutex
	log           *slog.Logger
}

// MergeNotifier is implemented by handlers that can post a merge-completion
// follow-up in the same channel/thread as an earlier approval decision.
// Currently only TelegramHandler implements it — Manager.NotifyMerged skips
// registered handlers that don't (GH-4164).
type MergeNotifier interface {
	NotifyMerged(ctx context.Context, requestID, shortSHA string) error
}

// DecisionNotifier is implemented by handlers that show a decision on the card
// they sent (GH-7295). Manager calls it for every stored decision, whoever made
// it; a handler that does not hold the request ignores the call. It must not
// wait for the chat service.
type DecisionNotifier interface {
	NotifyDecision(requestID string, decision Decision, by string)
}

// decisionCardTimeout bounds one card change started by NotifyDecision.
const decisionCardTimeout = 10 * time.Second

// destinationDescriber is implemented by handlers that can report the
// resolved human-readable destination for a request (channel name/ID or DM
// target) — for logging only, not routing. Currently only SlackHandler
// implements it; handlers that don't are logged with just their Name()
// (unchanged behavior). GH-4808: without this, the "async approval request
// submitted" log line recorded only the handler name ("channel=slack"), so
// diagnosing "where did the ask go" required Slack-side message search
// instead of reading daemon.log.
type destinationDescriber interface {
	ResolvedDestination(req *Request) string
}

// resolvedDestination returns handler's resolved destination for req when it
// implements destinationDescriber, otherwise "" (the caller's log line still
// carries handler.Name()).
func resolvedDestination(handler Handler, req *Request) string {
	dd, ok := handler.(destinationDescriber)
	if !ok {
		return ""
	}
	return dd.ResolvedDestination(req)
}

// ErrRequestCancelled is returned by RecordDecision for a request that was
// cancelled with Cancel (its PR closed): the decision is ignored, not persisted.
var ErrRequestCancelled = errors.New("approval request cancelled")

// pendingRequest tracks an active approval request
type pendingRequest struct {
	Request    *Request
	ResponseCh chan *Response
	Handler    Handler
	CancelFn   context.CancelFunc
}

// NewManager creates a new approval manager.
// If the config contains rules, a RuleEvaluator is automatically initialized.
func NewManager(config *Config) *Manager {
	if config == nil {
		config = DefaultConfig()
	}
	m := &Manager{
		config:    config,
		handlers:  make(map[string]Handler),
		pending:   make(map[string]*pendingRequest),
		cancelled: make(map[string]struct{}),
		log:       logging.WithComponent("approval"),
	}

	// Wire rule evaluator from config rules
	if len(config.Rules) > 0 {
		m.ruleEvaluator = NewRuleEvaluator(config.Rules)
		m.log.Info("Initialized rule evaluator",
			slog.Int("rule_count", len(config.Rules)))
	}

	return m
}

// RegisterHandler registers an approval handler for a channel
func (m *Manager) RegisterHandler(handler Handler) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.handlers[handler.Name()] = handler
	m.log.Debug("Registered approval handler", slog.String("channel", handler.Name()))
}

// IsEnabled returns true if approval workflows are enabled
func (m *Manager) IsEnabled() bool {
	return m.config != nil && m.config.Enabled
}

// IsStageEnabled checks if a specific stage requires approval
func (m *Manager) IsStageEnabled(stage Stage) bool {
	if !m.IsEnabled() {
		return false
	}

	switch stage {
	case StagePreExecution:
		return m.config.PreExecution != nil && m.config.PreExecution.Enabled
	case StagePreMerge:
		return m.config.PreMerge != nil && m.config.PreMerge.Enabled
	case StagePostFailure:
		return m.config.PostFailure != nil && m.config.PostFailure.Enabled
	default:
		return false
	}
}

// SetRuleEvaluator configures rule-based approval triggers
func (m *Manager) SetRuleEvaluator(re *RuleEvaluator) {
	m.ruleEvaluator = re
}

// ShouldRequireApproval checks if any rule requires approval for the given context.
// Returns the matching rule or nil if no rule triggers.
func (m *Manager) ShouldRequireApproval(ruleCtx RuleContext) *Rule {
	if m.ruleEvaluator == nil {
		return nil
	}
	return m.ruleEvaluator.Evaluate(ruleCtx)
}

// getStageConfig returns the configuration for a specific stage
func (m *Manager) getStageConfig(stage Stage) *StageConfig {
	switch stage {
	case StagePreExecution:
		return m.config.PreExecution
	case StagePreMerge:
		return m.config.PreMerge
	case StagePostFailure:
		return m.config.PostFailure
	default:
		return nil
	}
}

// checkRuleTriggers evaluates rule-based triggers from request metadata.
// Returns the matching rule or nil.
func (m *Manager) checkRuleTriggers(req *Request) *Rule {
	if m.ruleEvaluator == nil || req.Metadata == nil {
		return nil
	}

	// Build rule context from request metadata
	ruleCtx := RuleContext{
		TaskID: req.TaskID,
	}

	if v, ok := req.Metadata["consecutive_failures"]; ok {
		if n, ok := v.(int); ok {
			ruleCtx.ConsecutiveFailures = n
		}
	}

	if v, ok := req.Metadata["total_spend_cents"]; ok {
		if n, ok := v.(int); ok {
			ruleCtx.TotalSpendCents = n
		}
	}

	if v, ok := req.Metadata["complexity"]; ok {
		if s, ok := v.(string); ok {
			ruleCtx.Complexity = s
		}
	}

	if v, ok := req.Metadata["changed_files"]; ok {
		if files, ok := v.([]string); ok {
			ruleCtx.ChangedFiles = files
		}
	}

	// Only evaluate rules for the request's stage
	return m.ruleEvaluator.EvaluateForStage(ruleCtx, req.Stage)
}

// CancelPending cancels all pending approval requests for a task
func (m *Manager) CancelPending(ctx context.Context, taskID string) {
	m.mu.Lock()
	toCancel := make([]*pendingRequest, 0)
	for id, pr := range m.pending {
		if pr.Request.TaskID == taskID {
			toCancel = append(toCancel, pr)
			// Remove under the lock before cancelling (mirrors RecordDecision) so
			// the waiter goroutine sees wasPending == false and does not record a
			// "system" timeout decision for a request that was cancelled, not expired.
			delete(m.pending, id)
		}
	}
	m.mu.Unlock()

	for _, pr := range toCancel {
		pr.CancelFn()
		_ = pr.Handler.CancelRequest(ctx, pr.Request.ID)
		m.log.Debug("Cancelled pending approval",
			slog.String("request_id", pr.Request.ID),
			slog.String("task_id", taskID))
	}
}

// Cancel cancels the approval request requestID because the thing it gates is
// gone (GH-6131: its PR was closed without merge; GH-7295: its PR needs a new
// decision) and remembers it, so a later RecordDecision for the id (a stale
// Slack/Telegram click) is ignored instead of being persisted onto the
// execution row. Safe for an unknown id, and for a
// request that is no longer in the pending map (e.g. rehydrated after a
// restart): every registered handler is asked to withdraw it.
func (m *Manager) Cancel(ctx context.Context, requestID string) {
	if requestID == "" {
		return
	}
	m.mu.Lock()
	m.cancelled[requestID] = struct{}{}
	pr, wasPending := m.pending[requestID]
	if wasPending {
		delete(m.pending, requestID)
	}
	handlers := make([]Handler, 0, len(m.handlers))
	for _, h := range m.handlers {
		handlers = append(handlers, h)
	}
	m.mu.Unlock()

	if wasPending {
		pr.CancelFn()
		handlers = []Handler{pr.Handler}
	}
	for _, h := range handlers {
		if err := h.CancelRequest(ctx, requestID); err != nil {
			m.log.Warn("failed to withdraw cancelled approval request",
				slog.String("request_id", requestID),
				slog.String("channel", h.Name()),
				slog.Any("error", err))
		}
	}
	m.log.Info("approval request cancelled",
		slog.String("request_id", requestID),
		slog.Bool("was_pending", wasPending))
}

// IsCancelled reports whether requestID was cancelled with Cancel.
func (m *Manager) IsCancelled(requestID string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.cancelled[requestID]
	return ok
}

// GetPendingRequests returns all pending approval requests
func (m *Manager) GetPendingRequests() []*Request {
	m.mu.RLock()
	defer m.mu.RUnlock()

	requests := make([]*Request, 0, len(m.pending))
	for _, pr := range m.pending {
		requests = append(requests, pr.Request)
	}
	return requests
}

// WithStateWriter attaches a PRStateWriter so that RecordDecision and
// SubmitApprovalRequest can persist decisions to the execution store.
// Returns m to allow builder-style chaining.
func (m *Manager) WithStateWriter(w PRStateWriter) *Manager {
	m.stateWriter = w
	return m
}

// WithPendingStore attaches the pending-approval store so SubmitApprovalRequest
// writes the request's row before the handler sends the message (GH-6788).
// Returns m to allow builder-style chaining.
func (m *Manager) WithPendingStore(store PendingApprovalStore) *Manager {
	m.pendingStore = store
	return m
}

// pendingApprovalRow builds the persisted row of req. Every field comes from
// the request, none from the sent message, so the row can be written before
// the send.
func pendingApprovalRow(req *Request) *memory.PendingApproval {
	return &memory.PendingApproval{
		ID:               req.ID,
		TaskID:           req.TaskID,
		Stage:            string(req.Stage),
		Title:            req.Title,
		Description:      req.Description,
		Metadata:         req.Metadata,
		Approvers:        req.Approvers,
		PreferredChannel: req.PreferredChannel,
		Project:          req.Project,
		CreatedAt:        req.CreatedAt,
		ExpiresAt:        req.ExpiresAt,
	}
}

// SubmitApprovalRequest dispatches an approval request without blocking.
// It sends the request through the appropriate handler and returns the
// request ID immediately. The decision is later recorded via RecordDecision
// (called externally, e.g. from a Telegram callback) or by the background
// goroutine when the handler's response channel fires.
//
// Decision retrieval: RecordDecision persists the outcome to the executions
// table via PRStateWriter. Callers should poll PRState.ApprovalDecision on
// subsequent ticks rather than awaiting a channel (see controller.handleAwaitApproval).
func (m *Manager) SubmitApprovalRequest(ctx context.Context, req *Request) (string, error) {
	stageEnabled := m.IsStageEnabled(req.Stage)
	ruleFired := false
	if !stageEnabled {
		if rule := m.checkRuleTriggers(req); rule != nil {
			ruleFired = true
			m.log.Info("rule-triggered async approval",
				slog.String("rule", rule.Name),
				slog.String("task_id", req.TaskID))
		}
	}
	if !stageEnabled && !ruleFired {
		m.log.Debug("async submit: auto-approved (stage disabled)",
			slog.String("task_id", req.TaskID),
			slog.String("stage", string(req.Stage)))
		return req.ID, nil
	}

	stageConfig := m.getStageConfig(req.Stage)
	if stageConfig == nil {
		stageConfig = &StageConfig{
			Timeout:       m.config.DefaultTimeout,
			DefaultAction: m.config.DefaultAction,
		}
	}

	timeout := stageConfig.Timeout
	if timeout == 0 {
		timeout = m.config.DefaultTimeout
	}
	req.ExpiresAt = time.Now().Add(timeout)

	if len(req.Approvers) == 0 {
		req.Approvers = stageConfig.approversFor(req.PreferredChannel)
	}

	m.mu.RLock()
	var handler Handler
	preferredMissing := false
	if req.PreferredChannel != "" {
		// GH-4772: normalize aliases (e.g. the autopilot config value
		// "github-review" -> the GitHubHandler's registered Name()
		// "github") before lookup, so an alias never hits the hard-error
		// path below just because it doesn't literally match a handler's
		// Name(). GH-4380 semantics are unchanged: a channel that's still
		// unresolvable after normalization is a hard error, never a silent
		// fallback.
		if h, ok := m.handlers[NormalizeChannelName(req.PreferredChannel)]; ok {
			handler = h
		} else {
			preferredMissing = true
		}
	} else {
		// GH-5760: an empty channel belongs to the default channel handler —
		// the same rule ownsChannel applies on Rehydrate — never to whatever
		// handler Go's map iteration yields first. If it is not registered,
		// handler stays nil and the fail-closed branch below rejects it.
		handler = m.handlers[DefaultChannelName]
	}
	m.mu.RUnlock()

	// GH-4380: a request with an explicit PreferredChannel must go through
	// that channel or fail loudly — never a silent, nondeterministic fallback
	// to whatever handler wins Go's map iteration order. The old "WARN + pick
	// any registered handler" behavior is how a request configured for Slack
	// (approval_source: slack) silently landed on Telegram with a Slack-shaped
	// destination in req.Approvers, producing a per-tick "chat not found" 400
	// instead of a single actionable error.
	if preferredMissing {
		return "", fmt.Errorf("approval channel %q is not registered (check adapters.%s.enabled + credentials, and adapters.%s.approval.enabled)",
			req.PreferredChannel, req.PreferredChannel, req.PreferredChannel)
	}

	// GH-5756: fail closed. The stage is enabled (or a rule fired) but nothing
	// can deliver the ask. Returning success here sent nothing and kept no
	// pending entry, so the controller waited out the timeout and then applied
	// default_action — with `approved`, a merge ask that reached no human
	// approved the PR. Surface it as a submit error instead; the controller's
	// submit-failure path alerts once and does not merge.
	if handler == nil {
		m.mu.RLock()
		names := make([]string, 0, len(m.handlers))
		for name := range m.handlers {
			names = append(names, name)
		}
		m.mu.RUnlock()
		sort.Strings(names)
		registered := "none"
		if len(names) > 0 {
			registered = strings.Join(names, ", ")
		}
		if len(names) > 0 && req.PreferredChannel == "" {
			m.log.Warn("no default-channel approval handler registered for request without a channel — failing closed",
				slog.String("task_id", req.TaskID),
				slog.String("stage", string(req.Stage)),
				slog.String("default_channel", DefaultChannelName),
				slog.Any("registered_handlers", names))
			return "", fmt.Errorf("approval request for stage %q has no channel and the default channel %q is not registered (registered handlers: %s)",
				req.Stage, DefaultChannelName, registered)
		}
		m.log.Warn("no approval handler registered for enabled stage — failing closed",
			slog.String("task_id", req.TaskID),
			slog.String("stage", string(req.Stage)),
			slog.Any("registered_handlers", names))
		return "", fmt.Errorf("no approval handler registered for stage %q (registered handlers: %s; check adapters.<name>.enabled + credentials, and adapters.<name>.approval.enabled)",
			req.Stage, registered)
	}

	// GH-6788: write the pending-approval row before the send, so a crash
	// between the send and the write can't leave a live message that no
	// restarted daemon rehydrates. The console handler is skipped: its row is
	// the request itself, it inserts it and fails on an insert error.
	persisted := false
	if m.pendingStore != nil && handler.Name() != consoleChannelName {
		if err := m.pendingStore.InsertPendingApproval(pendingApprovalRow(req)); err != nil {
			m.log.Warn("failed to persist pending approval",
				slog.String("request_id", req.ID), slog.Any("error", err))
		} else {
			persisted = true
		}
	}

	dispatchCtx, cancel := context.WithTimeout(context.Background(), timeout)

	responseCh, err := handler.SendApprovalRequest(dispatchCtx, req)
	if err != nil {
		cancel()
		if persisted {
			if derr := m.pendingStore.DeletePendingApproval(req.ID); derr != nil {
				m.log.Warn("failed to delete pending approval after failed send",
					slog.String("request_id", req.ID), slog.Any("error", derr))
			}
		}
		return "", fmt.Errorf("failed to send approval request: %w", err)
	}

	m.mu.Lock()
	m.pending[req.ID] = &pendingRequest{
		Request:    req,
		ResponseCh: make(chan *Response, 1),
		Handler:    handler,
		CancelFn:   cancel,
	}
	m.mu.Unlock()

	defaultAction := stageConfig.DefaultAction
	if req.FailsClosedOnTimeout() && defaultAction != DecisionRejected {
		// GH-5599: a hold that exists to force a human act (live-smoke
		// Not-verified) must never be released by the clock, even when the
		// stage is configured with default_action: approved.
		m.log.Warn("async approval timeout fails closed — overriding default_action",
			slog.String("request_id", req.ID),
			slog.String("task_id", req.TaskID),
			slog.String("configured_default_action", string(defaultAction)),
			slog.String("effective_default_action", string(DecisionRejected)))
		defaultAction = DecisionRejected
	}
	logging.SafeGo("approval-manager", func() {
		defer cancel()
		select {
		case resp, ok := <-responseCh:
			if ok && resp != nil {
				m.mu.Lock()
				_, wasPending := m.pending[req.ID]
				if wasPending {
					delete(m.pending, req.ID)
				}
				m.mu.Unlock()
				// Skip write if RecordDecision already handled this request.
				if wasPending && m.stateWriter != nil {
					if werr := m.stateWriter.SetApprovalDecision(context.Background(), req.ID, string(resp.Decision), resp.ApprovedBy); werr != nil {
						m.log.Warn("async: failed to persist decision",
							slog.String("request_id", req.ID), slog.Any("error", werr))
					}
				}
				if wasPending {
					m.log.Info("async approval response recorded",
						slog.String("request_id", req.ID),
						slog.String("decision", string(resp.Decision)),
						slog.String("by", resp.ApprovedBy))
				}
			}
		case <-dispatchCtx.Done():
			_ = handler.CancelRequest(context.Background(), req.ID)
			m.mu.Lock()
			_, wasPending := m.pending[req.ID]
			if wasPending {
				delete(m.pending, req.ID)
			}
			m.mu.Unlock()
			if errors.Is(dispatchCtx.Err(), context.Canceled) {
				// Cancelled (CancelPending / RecordDecision), not expired: only a
				// real deadline writes the default decision.
				m.log.Debug("async approval cancelled, no timeout decision recorded",
					slog.String("request_id", req.ID))
				return
			}
			// Skip write if RecordDecision already resolved this request.
			if wasPending {
				if m.stateWriter != nil {
					if werr := m.stateWriter.SetApprovalDecision(context.Background(), req.ID, string(defaultAction), "system"); werr != nil {
						m.log.Warn("async: failed to persist timeout decision",
							slog.String("request_id", req.ID), slog.Any("error", werr))
					}
				}
				m.log.Warn("async approval timed out",
					slog.String("request_id", req.ID),
					slog.String("default_action", string(defaultAction)))
			}
		}
	})

	m.log.Info("async approval request submitted",
		slog.String("request_id", req.ID),
		slog.String("task_id", req.TaskID),
		slog.String("channel", handler.Name()),
		slog.String("destination", resolvedDestination(handler, req)),
		slog.Duration("timeout", timeout))

	return req.ID, nil
}

// PreMergeTimeout returns the effective timeout for the pre-merge approval stage.
func (m *Manager) PreMergeTimeout() time.Duration {
	if m.config == nil {
		return 24 * time.Hour
	}
	if m.config.PreMerge != nil && m.config.PreMerge.Timeout > 0 {
		return m.config.PreMerge.Timeout
	}
	if m.config.DefaultTimeout > 0 {
		return m.config.DefaultTimeout
	}
	return 24 * time.Hour
}

// PreMergeDefaultAction returns the default decision on timeout for the pre-merge stage.
func (m *Manager) PreMergeDefaultAction() Decision {
	if m.config == nil {
		return DecisionRejected
	}
	if m.config.PreMerge != nil && m.config.PreMerge.DefaultAction != "" {
		return m.config.PreMerge.DefaultAction
	}
	return m.config.DefaultAction
}

// NotifyMerged forwards a merge-completion follow-up for requestID to every
// registered handler that implements MergeNotifier. Best-effort: a handler
// failure is logged, not returned, so a Telegram/Slack hiccup can never fail
// the caller's merge-transition handling (GH-4164).
func (m *Manager) NotifyMerged(ctx context.Context, requestID, shortSHA string) {
	m.mu.RLock()
	handlers := make([]Handler, 0, len(m.handlers))
	for _, h := range m.handlers {
		handlers = append(handlers, h)
	}
	m.mu.RUnlock()

	for _, h := range handlers {
		notifier, ok := h.(MergeNotifier)
		if !ok {
			continue
		}
		if err := notifier.NotifyMerged(ctx, requestID, shortSHA); err != nil {
			m.log.Warn("merge follow-up notification failed",
				slog.String("request_id", requestID),
				slog.String("channel", h.Name()),
				slog.Any("error", err))
		}
	}
}

// notifyDecision shows a stored decision on the card of the request, through
// every registered handler that implements DecisionNotifier (GH-7295).
func (m *Manager) notifyDecision(requestID string, decision Decision, by string) {
	m.mu.RLock()
	notifiers := make([]DecisionNotifier, 0, len(m.handlers))
	for _, h := range m.handlers {
		if n, ok := h.(DecisionNotifier); ok {
			notifiers = append(notifiers, n)
		}
	}
	m.mu.RUnlock()

	for _, n := range notifiers {
		n.NotifyDecision(requestID, decision, by)
	}
}

// RecordDecision records the outcome of a pending approval request.
// It persists the decision via the state writer (if configured) and cancels
// any background goroutine waiting on this request. Safe to call from
// handler callbacks (e.g. Telegram button taps).
//
// Writer outcomes (GH-4777, GH-5803, GH-5888):
//   - success: the handlers show the decision on the card (DecisionNotifier),
//     then the pending entry is dropped and the waiter cancelled.
//   - memory.ErrApprovalAlreadyDecided (lost race) or sql.ErrNoRows (unlinked
//     request: SetApprovalRequestID never landed): the same cleanup runs, then
//     the error is returned. The row can never accept this decision, so the
//     channel button must not stay armed nor the waiter live until the stage
//     timeout.
//   - request cancelled with Cancel: ErrRequestCancelled, nothing persisted.
//   - any other writer error (persistence failure): the entry stays pending so
//     the decision can be retried, and the error is returned.
func (m *Manager) RecordDecision(ctx context.Context, requestID string, decision Decision, by string) error {
	return m.RecordDecisionWithReason(ctx, requestID, decision, by, "")
}

// RecordDecisionWithReason is RecordDecision plus the free-text reason given
// with a reject (GH-6305). The reason reaches the PR state only when the
// writer implements ReasonedPRStateWriter and reason is non-empty; every other
// path behaves exactly as RecordDecision.
func (m *Manager) RecordDecisionWithReason(ctx context.Context, requestID string, decision Decision, by string, reason string) error {
	if m.IsCancelled(requestID) {
		m.log.Info("approval decision ignored: request was cancelled (PR closed)",
			slog.String("request_id", requestID),
			slog.String("decision", string(decision)),
			slog.String("by", by))
		return ErrRequestCancelled
	}
	var writerErr error
	if m.stateWriter != nil {
		var err error
		if rw, ok := m.stateWriter.(ReasonedPRStateWriter); ok && reason != "" {
			err = rw.SetApprovalDecisionWithReason(ctx, requestID, string(decision), by, reason)
		} else {
			err = m.stateWriter.SetApprovalDecision(ctx, requestID, string(decision), by)
		}
		if err != nil {
			writerErr = fmt.Errorf("record decision: %w", err)
		}
	}

	// GH-5803/GH-5888: only a lost race (another decider already recorded) or
	// an unlinked request (no row to update) means the waiter can be dropped.
	// Any other writer error is a persistence failure — keep the pending entry
	// (and its waiter) so the decision can be retried.
	//
	// GH-6926: a "request changes" with no row is refused, not resolved: the
	// pull request is not tracked, so no fix run can start. The request stays
	// pending (entry, waiter and card), so a person can still approve or
	// reject it.
	if writerErr != nil && errors.Is(writerErr, sql.ErrNoRows) && decision == DecisionChangesRequested {
		m.log.Warn("request changes refused for an unlinked request — keeping the request pending",
			slog.String("request_id", requestID),
			slog.String("by", by),
			slog.Any("error", writerErr))
		return writerErr
	}
	if writerErr != nil &&
		!errors.Is(writerErr, memory.ErrApprovalAlreadyDecided) &&
		!errors.Is(writerErr, sql.ErrNoRows) {
		m.log.Warn("failed to persist approval decision — keeping request pending for retry",
			slog.String("request_id", requestID),
			slog.String("decision", string(decision)),
			slog.String("by", by),
			slog.Any("error", writerErr))
		return writerErr
	}

	// GH-7295: before the waiter ends — it calls CancelRequest, which would
	// put CANCELLED on the card of a decided request.
	if writerErr == nil {
		m.notifyDecision(requestID, decision, by)
	}

	m.mu.Lock()
	pr, exists := m.pending[requestID]
	if exists {
		delete(m.pending, requestID)
	}
	m.mu.Unlock()

	if exists {
		// Cancel the background goroutine waiting on the handler response.
		pr.CancelFn()
		if errors.Is(writerErr, sql.ErrNoRows) {
			m.log.Warn("approval decision for unlinked request — waiter cleaned up without applying decision",
				slog.String("request_id", requestID),
				slog.String("decision", string(decision)),
				slog.String("by", by),
				slog.Any("error", writerErr))
		} else if writerErr != nil {
			// Only ErrApprovalAlreadyDecided reaches here (see above).
			m.log.Info("approval decision race lost — waiter cleaned up without applying decision",
				slog.String("request_id", requestID),
				slog.String("decision", string(decision)),
				slog.String("by", by),
				slog.Any("error", writerErr))
		} else {
			m.log.Info("approval decision recorded",
				slog.String("request_id", requestID),
				slog.String("decision", string(decision)),
				slog.String("by", by))
		}
	}

	return writerErr
}

// approversFor resolves the stage's approver list for a channel (GH-5753):
// the per-channel entry (keys normalized with NormalizeChannelName, so the
// "github-review" config spelling matches) wins, otherwise the flat
// Approvers list — the pre-GH-5753 behavior — applies. An empty channel
// always uses the flat list.
func (sc *StageConfig) approversFor(channel string) []string {
	if channel != "" {
		want := NormalizeChannelName(channel)
		for key, list := range sc.ApproversByChannel {
			if len(list) > 0 && NormalizeChannelName(key) == want {
				return list
			}
		}
	}
	return sc.Approvers
}
