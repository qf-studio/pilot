// Package approval provides human approval workflows for task execution stages.
package approval

import (
	"context"
	"errors"
	"time"
)

// Stage represents the execution stage requiring approval
type Stage string

const (
	// StagePreExecution requires approval before task execution starts
	StagePreExecution Stage = "pre_execution"

	// StagePreMerge requires approval before PR merge/auto-merge
	StagePreMerge Stage = "pre_merge"

	// StagePostFailure requires approval to retry or escalate after failure
	StagePostFailure Stage = "post_failure"
)

// Decision represents the user's approval decision
type Decision string

const (
	DecisionApproved Decision = "approved"
	DecisionRejected Decision = "rejected"
	DecisionTimeout  Decision = "timeout"
	// DecisionChangesRequested is a person's "request changes" on a held
	// pull request (GH-6926): the reason is the instruction for a fix run on
	// the same branch. Only the HTTP decision route records it; the chat
	// handlers never produce it.
	DecisionChangesRequested Decision = "changes_requested"
)

// ErrChangesLimitReached is returned by a PRStateWriter when a
// DecisionChangesRequested would start a fix run past the review-feedback
// iteration limit (GH-6926). The writer stores nothing; Manager keeps the
// request pending (a writer error that is neither a lost race nor a missing
// row), so the person can still approve or reject it.
var ErrChangesLimitReached = errors.New("review-fix iteration limit reached")

// Metadata keys the approval package interprets or renders. Callers (autopilot)
// populate them on Request.Metadata; the keys are strings so they survive the
// JSON round-trip through the persisted pending-approval row.
const (
	// MetaEscalationReason is why the request exists (the gate that escalated
	// the PR). Rendered by the chat handlers so the approver sees the real
	// trigger, not just the routine pre-merge gate wording (GH-5599).
	MetaEscalationReason = "escalation_reason"
	// MetaApprovalNote states what approving this request commits the approver
	// to (e.g. "you ran the key-gated check"). Rendered verbatim (GH-5599).
	MetaApprovalNote = "approval_note"
	// MetaFailClosedOnTimeout (bool) makes a timeout resolve as rejected
	// regardless of the stage's default_action: a hold that exists to force a
	// human act must never be released by the clock (GH-5599).
	MetaFailClosedOnTimeout = "fail_closed_on_timeout"
	// MetaKind classifies the request for the console's Review-needed list:
	// KindPRApproval or KindDecision. Absent means KindPRApproval (GH-5858).
	MetaKind = "kind"
	// MetaMode is the autopilot environment (dev/stage/prod) that gated the
	// request (GH-5858).
	MetaMode = "mode"
	// MetaTaskTitle is the title of the task the request is about (for a
	// merge approval, the PR title). Distinct from Request.Title, which is the
	// approval's own headline (GH-5858).
	MetaTaskTitle = "task_title"
	// MetaRootTaskID is the task id (GH-<n>) of the first issue of a chain of
	// fix issues, set only when the PR belongs to a fix issue that continues
	// work that did not ship. The console joins every review of one piece of
	// work to that ticket (GH-6933).
	MetaRootTaskID = "root_task_id"
	// MetaIteration (int) is the autopilot iteration of the fix issue of the
	// PR — the depth of the chain. Set together with MetaRootTaskID (GH-6933).
	MetaIteration = "iteration"
)

// Request kinds carried in Request.Metadata[MetaKind] and emitted as `kind` on
// GET /api/v1/approvals (GH-5858).
const (
	// KindPRApproval is a merge-approval request (the pre-merge gate).
	KindPRApproval = "pr_approval"
	// KindDecision is an approval the executor raises when it cannot decide on
	// its own (destructive-command hold, dropped-column migration, scope question).
	KindDecision = "decision"
)

// Request represents an approval request
type Request struct {
	ID               string                 // Unique request identifier
	TaskID           string                 // Associated task ID
	Stage            Stage                  // Approval stage
	Title            string                 // Short description
	Description      string                 // Detailed description
	Metadata         map[string]interface{} // Additional context (PR URL, error details, etc.)
	CreatedAt        time.Time              // When request was created
	ExpiresAt        time.Time              // When request expires (timeout)
	Approvers        []string               // Required approvers (user IDs, handles)
	PreferredChannel string                 `json:",omitempty"` // Preferred approval channel (e.g., "telegram", "slack"); falls back to first-available only when unset. When set but not registered, SubmitApprovalRequest fails with a named error instead of silently picking another handler (GH-4380).

	// Project is the canonicalized project path this request was submitted
	// for (memory.CanonicalizeProjectPath — the #4297 cross-project collision
	// lesson: scoping keys on canonicalized paths). Set by the caller
	// (autopilot.Controller, which owns c.projectPath) at submit time; the
	// approval package only carries it through to persistence. Empty for
	// requests submitted with no project context (e.g. tests, single-project
	// setups predating GH-4773). GH-4773.
	Project string

	// ReleasePlan is a human-readable, pre-rendered description of what happens
	// after this request is approved (e.g. "Will release immediately after
	// merge." or "Rides the next release train: 2026-07-11 16:00 CET."),
	// injected verbatim by the caller (autopilot) at request-creation time.
	// The approval package renders it into the approved ack card but never
	// computes it — that would require importing release/config internals,
	// which this package deliberately does not depend on (GH-4164). Empty for
	// stages that don't gate a merge (pre_execution, post_failure).
	ReleasePlan string
}

// Response represents an approval response
type Response struct {
	RequestID   string    // ID of the request being responded to
	Decision    Decision  // The decision made
	ApprovedBy  string    // Who approved/rejected
	Comment     string    // Optional comment
	RespondedAt time.Time // When response was given
}

// PRStateWriter is the storage interface used by the approval package to record
// decisions back onto the execution (PR state) row. The memory.Store satisfies
// this interface; callers may also provide test doubles.
type PRStateWriter interface {
	// SetApprovalDecision persists the approval decision for the execution
	// linked to requestID. Returns sql.ErrNoRows if no matching execution exists.
	SetApprovalDecision(ctx context.Context, requestID string, decision string, by string) error
}

// DecisionRecorder persists an approval decision straight to the PRState/
// executions store, bypassing the in-process ResponseCh. *Manager satisfies
// this via RecordDecision. Callback-driven handlers (e.g. Telegram button
// taps) should call it directly so a decision made after a daemon restart —
// when no goroutine is left waiting on that channel — is not silently lost
// (GH-3825).
type DecisionRecorder interface {
	RecordDecision(ctx context.Context, requestID string, decision Decision, by string) error
}

// ReasonedPRStateWriter is the optional extension of PRStateWriter for a writer
// that also records the free-text reason given with a reject (GH-6305). Manager
// uses it only when a reason is present; any other writer gets the plain call.
type ReasonedPRStateWriter interface {
	SetApprovalDecisionWithReason(ctx context.Context, requestID string, decision string, by string, reason string) error
}

// ReasonedDecisionRecorder is the optional extension of DecisionRecorder for a
// recorder that carries a reject reason through to the PR state (GH-6305).
// *Manager satisfies it via RecordDecisionWithReason.
type ReasonedDecisionRecorder interface {
	RecordDecisionWithReason(ctx context.Context, requestID string, decision Decision, by string, reason string) error
}

// Handler is the interface for approval channel handlers
// Each channel (Telegram, Slack, etc.) implements this interface
type Handler interface {
	// SendApprovalRequest sends an approval request to the channel
	// Returns a channel that receives the response when user responds
	SendApprovalRequest(ctx context.Context, req *Request) (<-chan *Response, error)

	// CancelRequest cancels a pending approval request
	CancelRequest(ctx context.Context, requestID string) error

	// Name returns the handler name (e.g., "telegram", "slack")
	Name() string
}

// Config holds approval workflow configuration
type Config struct {
	Enabled bool `yaml:"enabled"`

	// Stage-specific configurations
	PreExecution *StageConfig `yaml:"pre_execution"`
	PreMerge     *StageConfig `yaml:"pre_merge"`
	PostFailure  *StageConfig `yaml:"post_failure"`

	// Rule-based conditional triggers
	Rules []Rule `yaml:"rules"`

	// Default timeout for all stages (can be overridden per-stage)
	DefaultTimeout time.Duration `yaml:"default_timeout"`

	// Default action when timeout occurs
	DefaultAction Decision `yaml:"default_action"` // "approved" or "rejected"
}

// StageConfig holds configuration for a specific approval stage
type StageConfig struct {
	Enabled   bool     `yaml:"enabled"`
	Approvers []string `yaml:"approvers"` // User IDs/handles who can approve (all channels)
	// ApproversByChannel holds per-channel approver lists keyed by channel
	// name in config spelling ("slack", "telegram", "github-review"); keys are
	// normalized with NormalizeChannelName at lookup. A matching entry wins
	// over the flat Approvers list, because Slack and Telegram user IDs are
	// different identity systems (GH-5753).
	ApproversByChannel map[string][]string `yaml:"approvers_by_channel"`
	Timeout            time.Duration       `yaml:"timeout"`        // Timeout for this stage
	DefaultAction      Decision            `yaml:"default_action"` // Action on timeout
	RequireAll         bool                `yaml:"require_all"`    // Require all approvers (vs any one)
}

// Rule defines a conditional approval trigger
type Rule struct {
	Name      string    `yaml:"name"`
	Condition Condition `yaml:"condition"`
	Stage     Stage     `yaml:"stage"` // Which stage to trigger
	Enabled   bool      `yaml:"enabled"`
}

// Condition defines the trigger condition for a rule
type Condition struct {
	Type      string `yaml:"type"`      // "consecutive_failures", "spend_threshold", "file_pattern", "complexity"
	Threshold int    `yaml:"threshold"` // Numeric threshold (e.g., 3 failures, 5000 cents)
	Pattern   string `yaml:"pattern"`   // For file_pattern type
}

// RuleContext provides runtime context for rule evaluation
type RuleContext struct {
	TaskID              string
	ConsecutiveFailures int
	TotalSpendCents     int
	ChangedFiles        []string
	Complexity          string // "trivial", "simple", "medium", "complex"
}

// DefaultConfig returns default approval configuration (disabled by default)
func DefaultConfig() *Config {
	return &Config{
		Enabled:        false,
		DefaultTimeout: 1 * time.Hour,
		DefaultAction:  DecisionRejected,
		PreExecution: &StageConfig{
			Enabled:       false,
			Timeout:       1 * time.Hour,
			DefaultAction: DecisionRejected,
		},
		PreMerge: &StageConfig{
			Enabled:       false,
			Timeout:       24 * time.Hour,
			DefaultAction: DecisionRejected,
		},
		PostFailure: &StageConfig{
			Enabled:       false,
			Timeout:       1 * time.Hour,
			DefaultAction: DecisionRejected,
		},
	}
}

// FailsClosedOnTimeout reports whether req must resolve as rejected on timeout
// regardless of the configured default_action (MetaFailClosedOnTimeout).
func (r *Request) FailsClosedOnTimeout() bool {
	if r == nil {
		return false
	}
	v, _ := r.Metadata[MetaFailClosedOnTimeout].(bool)
	return v
}

// approvalContextLines returns the escalation reason and approval note carried
// on req.Metadata (empty strings when absent), for the chat handlers to render.
func approvalContextLines(req *Request) (reason, note string) {
	reason, _ = req.Metadata[MetaEscalationReason].(string)
	note, _ = req.Metadata[MetaApprovalNote].(string)
	return reason, note
}
