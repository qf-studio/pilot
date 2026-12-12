// Package comms provides shared communication handler logic for adapter implementations.
package comms

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/intent"
	"github.com/qf-studio/pilot/internal/logging"
	"github.com/qf-studio/pilot/internal/memory"
	texthelper "github.com/qf-studio/pilot/internal/text"
)

// MemberResolver resolves a platform user to a team member ID for RBAC.
// Each adapter provides a concrete implementation.
type MemberResolver interface {
	// ResolveIdentity maps a sender ID to a team member ID.
	// Returns ("", nil) when no match is found (= skip RBAC).
	ResolveIdentity(senderID string) (string, error)
}

// HandlerConfig holds configuration for creating a shared Handler.
type HandlerConfig struct {
	Messenger      Messenger
	Runner         *executor.Runner
	Projects       ProjectSource
	ProjectPath    string
	RateLimit      *RateLimitConfig
	LLMClassifier  intent.Classifier
	ConvStore      *intent.ConversationStore
	Responder      *Responder
	MemberResolver MemberResolver
	Store          *memory.Store
	IssueCreator   IssueCreator
	// TaskIDPrefix is the adapter-specific prefix for task IDs (e.g., "TG", "SLACK").
	TaskIDPrefix string
	Log          *slog.Logger
	// DailyTurnCap caps agentic web chat turns started per UTC day across all
	// conversations; 0 = unlimited.
	DailyTurnCap int
	// Now overrides the clock for the daily cap (tests); defaults to time.Now.
	Now func() time.Time
}

// Handler implements platform-agnostic message handling with intent dispatch,
// rate limiting, task lifecycle, and progress tracking.
type Handler struct {
	messenger      Messenger
	runner         *executor.Runner
	projects       ProjectSource
	projectPath    string
	rateLimit      *RateLimiter
	llmClassifier  intent.Classifier
	convStore      *intent.ConversationStore
	responder      *Responder
	memberResolver MemberResolver
	store          *memory.Store
	issueCreator   IssueCreator
	cmdHandler     *CommandHandler
	taskIDPrefix   string
	log            *slog.Logger

	// chatSessionReader, when set, replaces store.GetChatSession; tests use
	// it to watch or fail reads of chat_sessions (GH-7021).
	chatSessionReader func(contextID string) (sessionID, projectPath string, found bool, err error)

	activeProject map[string]string       // contextID -> projectPath
	pendingTasks  map[string]*PendingTask // contextID -> pending task
	pendingIssues map[string]*IssueDraft  // contextID -> in-progress issue draft
	runningTasks  map[string]*RunningTask // contextID -> running task
	lastSender    map[string]string       // contextID -> senderID
	mu            sync.Mutex

	chatSessions      map[string]string            // contextID -> Claude chat session id
	pendingIssueCards map[string]*pendingIssueCard // contextID -> issue card awaiting a decision
	chatTurnBusy      map[string]bool              // contextID -> an ExecuteChatTurn is in flight (guarded by mu)

	// Org-wide daily chat-turn cap (guarded by mu). In memory only: a restart
	// resets the count, which is acceptable for a spend guard.
	dailyTurnCap   int
	now            func() time.Time
	chatTurnDay    string // UTC day (2006-01-02) chatTurnCount belongs to
	chatTurnCount  int
	chatCapWarnDay string // UTC day the cap-reached warning was last logged

	// missingPathsOnBase reports which paths are absent from the default branch
	// of the checkout at dir. Defaulted to executor.PathsMissingOnDefaultBranch;
	// tests override it.
	missingPathsOnBase func(ctx context.Context, dir string, paths []string) ([]string, error)
}

// NewHandler creates a shared Handler from the given config.
func NewHandler(cfg *HandlerConfig) *Handler {
	var rl *RateLimiter
	if cfg.RateLimit != nil {
		rl = NewRateLimiter(cfg.RateLimit)
	} else {
		rl = NewRateLimiter(DefaultRateLimitConfig())
	}

	prefix := cfg.TaskIDPrefix
	if prefix == "" {
		prefix = "MSG"
	}

	lg := cfg.Log
	if lg == nil {
		lg = logging.WithComponent("comms.handler")
	}

	now := cfg.Now
	if now == nil {
		now = time.Now
	}

	h := &Handler{
		dailyTurnCap:   cfg.DailyTurnCap,
		now:            now,
		messenger:      cfg.Messenger,
		runner:         cfg.Runner,
		projects:       cfg.Projects,
		projectPath:    cfg.ProjectPath,
		rateLimit:      rl,
		llmClassifier:  cfg.LLMClassifier,
		convStore:      cfg.ConvStore,
		responder:      cfg.Responder,
		memberResolver: cfg.MemberResolver,
		store:          cfg.Store,
		issueCreator:   cfg.IssueCreator,
		taskIDPrefix:   prefix,
		log:            lg,
		activeProject:  make(map[string]string),
		pendingTasks:   make(map[string]*PendingTask),
		pendingIssues:  make(map[string]*IssueDraft),
		runningTasks:   make(map[string]*RunningTask),
		lastSender:     make(map[string]string),

		chatSessions:      make(map[string]string),
		pendingIssueCards: make(map[string]*pendingIssueCard),
		chatTurnBusy:      make(map[string]bool),

		missingPathsOnBase: executor.PathsMissingOnDefaultBranch,
	}

	// Wire command handler — must be built after h exists so callbacks can close over h.
	cmd := NewCommandHandler(cfg.Messenger, cfg.Store)
	cmd.SetStatusQueryFunc(func(contextID string) (pending, running interface{}) {
		// Avoid wrapping typed nil pointers in interface{} — that produces a
		// non-nil interface whose method calls panic (classic Go gotcha).
		if p := h.GetPendingTask(contextID); p != nil {
			pending = p
		}
		if r := h.GetRunningTask(contextID); r != nil {
			running = r
		}
		return pending, running
	})
	cmd.SetActiveProjectFunc(func(contextID string) (name, path string) {
		return h.GetActiveProject(contextID)
	})
	cmd.SetSetProjectFunc(func(contextID, projectName string) error {
		return h.SetActiveProject(contextID, projectName)
	})
	cmd.SetCancelTaskFunc(func(ctx context.Context, contextID string) error {
		return h.CancelTask(ctx, contextID)
	})
	cmd.SetStopTaskFunc(func(ctx context.Context, contextID string) error {
		return h.CancelTask(ctx, contextID)
	})
	if cfg.Projects != nil {
		cmd.SetProjectListFunc(func() []interface{} {
			projs := cfg.Projects.ListProjects()
			out := make([]interface{}, len(projs))
			for i, p := range projs {
				out[i] = p
			}
			return out
		})
	}
	cmd.SetIssueIntakeFunc(func(ctx context.Context, contextID, text string) {
		h.handleIssueIntake(ctx, contextID, "", text)
	})
	h.cmdHandler = cmd

	return h
}

// HandleMessage is the main entry point for processing an incoming message.
// It performs rate limiting, intent detection, and dispatches to the appropriate handler.
//
// This is the shared chokepoint for Telegram/Slack/Discord inbound text.
// Every platform adapter populates IncomingMessage.Text (and optionally
// VoiceText) here, so sanitizing once in this function is equivalent to
// sanitizing at every chat adapter site. See internal/text/sanitize.go
// for the threat model.
func (h *Handler) HandleMessage(ctx context.Context, msg *IncomingMessage) {
	// Strip invisible Unicode format characters before any downstream
	// logic reads the message. This also means confirmation echoes,
	// intent routing, and memory writes all see the cleaned text.
	var textStripped, voiceStripped int
	msg.Text, textStripped = texthelper.SanitizeUntrusted(msg.Text)
	msg.VoiceText, voiceStripped = texthelper.SanitizeUntrusted(msg.VoiceText)
	if textStripped+voiceStripped > 0 {
		h.log.Warn("invisible_unicode_stripped",
			slog.String("source", msg.Platform),
			slog.String("context_id", msg.ContextID),
			slog.String("sender_id", msg.SenderID),
			slog.Int("text_stripped", textStripped),
			slog.Int("voice_stripped", voiceStripped),
		)
	}

	contextID := msg.ContextID
	// Voice messages arrive with Text="" and VoiceText=<transcript>.
	// Route them through the same intent→responder path as regular text.
	text := msg.Text
	if text == "" && msg.VoiceText != "" {
		text = msg.VoiceText
	}

	// Track sender for RBAC
	if msg.SenderID != "" {
		h.mu.Lock()
		h.lastSender[contextID] = msg.SenderID
		h.mu.Unlock()
	}

	// Rate limit check
	if !h.rateLimit.AllowMessage(contextID) {
		h.log.Warn("Message rate limit exceeded", slog.String("context_id", contextID))
		_ = h.messenger.SendText(ctx, contextID, msg.ThreadID, "⚠️ Rate limit exceeded. Please wait before sending more messages.")
		return
	}

	// Web console: agentic chat turns and the pilot-issue confirmation card.
	if msg.Platform == "web" {
		if msg.Action == ActionCreateTickets && !msg.IsCallback {
			h.handleCreateTickets(ctx, contextID, msg.ThreadID, text)
			return
		}
		lowerText := strings.ToLower(strings.TrimSpace(text))
		yes := lowerText == "yes" || lowerText == "y" || lowerText == "confirm" || lowerText == "ok"
		no := lowerText == "no" || lowerText == "n" || lowerText == "cancel" || lowerText == "nope"
		h.mu.Lock()
		_, hasCard := h.pendingIssueCards[contextID]
		h.mu.Unlock()
		switch {
		case msg.IsCallback && hasCard:
			switch msg.ActionID {
			case "execute", "confirm", "yes", "file":
				_ = h.messenger.AcknowledgeCallback(ctx, msg.CallbackID)
				h.handleIssueCardDecision(ctx, contextID, msg.ThreadID, true)
				return
			case "cancel", "no", "discard":
				_ = h.messenger.AcknowledgeCallback(ctx, msg.CallbackID)
				h.handleIssueCardDecision(ctx, contextID, msg.ThreadID, false)
				return
			}
		case !msg.IsCallback && hasCard && (yes || no):
			h.handleIssueCardDecision(ctx, contextID, msg.ThreadID, yes)
			return
		case !msg.IsCallback && !yes && !no && lowerText != "" && !strings.HasPrefix(lowerText, "/") && !intent.IsOperationalQuery(text):
			h.handleChatTurn(ctx, contextID, msg.ThreadID, text)
			return
		}
	}

	// Handle callback (button press) — check pending confirmation
	if msg.IsCallback {
		_ = h.messenger.AcknowledgeCallback(ctx, msg.CallbackID)
		switch msg.ActionID {
		case "execute", "confirm", "yes":
			h.handleConfirmation(ctx, contextID, msg.ThreadID, true)
		case "cancel", "no":
			h.handleConfirmation(ctx, contextID, msg.ThreadID, false)
		default:
			// GH-4431: this shared path only understands execute/cancel task
			// confirmation semantics. An ActionID reaching here that matches
			// neither is a routing bug upstream (e.g. an approval button that
			// should have been intercepted before comms) — reply distinctly
			// instead of silently treating it as a cancel of whatever task
			// happens to be pending, which produced the misleading "No
			// pending task to confirm." for every misrouted click.
			h.log.Warn("unknown callback action_id reached comms",
				slog.String("context_id", contextID),
				slog.String("action_id", msg.ActionID))
			_ = h.messenger.SendText(ctx, contextID, msg.ThreadID, fmt.Sprintf("Unknown action: %s", msg.ActionID))
		}
		return
	}

	// Text-based confirmation shortcuts
	lower := strings.ToLower(strings.TrimSpace(text))
	if lower == "yes" || lower == "y" || lower == "confirm" || lower == "ok" {
		h.handleConfirmation(ctx, contextID, msg.ThreadID, true)
		return
	}
	if lower == "no" || lower == "n" || lower == "cancel" || lower == "nope" {
		h.handleConfirmation(ctx, contextID, msg.ThreadID, false)
		return
	}

	// Detect intent
	detected := h.detectIntent(ctx, contextID, text)

	// Record user message in conversation history
	if h.convStore != nil {
		h.convStore.Add(contextID, "user", TruncateText(text, 500))
	}

	// Dispatch
	switch detected {
	case intent.IntentGreeting:
		h.handleGreeting(ctx, contextID, msg.ThreadID)
	case intent.IntentCommand:
		h.handleCommand(ctx, contextID, msg.ThreadID, text)
	case intent.IntentOperational:
		h.handleOperational(ctx, contextID, msg.ThreadID, text)
	case intent.IntentQuestion:
		h.handleQuestion(ctx, contextID, msg.ThreadID, text)
	case intent.IntentResearch:
		h.handleResearch(ctx, contextID, msg.ThreadID, text)
	case intent.IntentPlanning:
		h.handlePlanning(ctx, contextID, msg.ThreadID, text)
	case intent.IntentChat:
		h.handleChat(ctx, contextID, msg.ThreadID, text)
	case intent.IntentTask:
		h.handleTask(ctx, contextID, msg.ThreadID, text, msg.SenderID)
	case intent.IntentIssueIntake:
		h.handleIssueIntake(ctx, contextID, msg.ThreadID, text)
	default:
		// Unknown intent — clarify rather than auto-creating a task.
		_ = h.messenger.SendText(ctx, contextID, msg.ThreadID, "I didn't quite catch that — try /help, or rephrase your request.")
	}
}

// ---------- intent detection ----------

func (h *Handler) detectIntent(ctx context.Context, contextID, text string) intent.Intent {
	text = strings.TrimSpace(text)

	// Fast path: commands
	if strings.HasPrefix(text, "/") {
		return intent.IntentCommand
	}

	// Fast path: issue intake requests (before operational/question to avoid misclassification).
	if intent.IsIssueIntakeRequest(text) {
		return intent.IntentIssueIntake
	}

	// Fast path: operational queries (live daemon/queue state) — must precede
	// the greeting and IsClearQuestion checks because phrases like
	// "what's in the queue?" match IsClearQuestion's "what's in" prefix.
	if intent.IsOperationalQuery(text) {
		return intent.IntentOperational
	}

	// Fast path: greeting-prefixed messages (e.g. "Hello! How is it going?")
	// Must be checked before IsClearQuestion so that greetings with trailing
	// questions don't get misclassified as codebase questions.
	if intent.StartsWithGreeting(text) {
		return intent.IntentGreeting
	}

	// Fast path: clear questions
	if intent.IsClearQuestion(text) {
		return intent.IntentQuestion
	}

	// LLM classification if available
	if h.llmClassifier != nil {
		classifyCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()

		var history []intent.ConversationMessage
		if h.convStore != nil {
			history = h.convStore.Get(contextID)
		}

		detected, err := h.llmClassifier.Classify(classifyCtx, history, text)
		if err != nil {
			h.log.Debug("LLM classification failed, using regex", slog.Any("error", err))
			return intent.DetectIntent(text)
		}

		h.log.Debug("LLM classified intent",
			slog.String("context_id", contextID),
			slog.String("intent", string(detected)),
			slog.String("text", TruncateText(text, 50)))
		return detected
	}

	return intent.DetectIntent(text)
}

// ---------- intent handlers ----------

func (h *Handler) handleGreeting(ctx context.Context, contextID, threadID string) {
	if h.responder != nil {
		_ = h.messenger.SendText(ctx, contextID, threadID, h.responder.Greeting())
		return
	}
	_ = h.messenger.SendText(ctx, contextID, threadID, "👋 Hello! I'm Pilot — send me a task, question, or say /help.")
}

func (h *Handler) handleCommand(ctx context.Context, contextID, threadID, text string) {
	if h.cmdHandler == nil {
		_ = h.messenger.SendText(ctx, contextID, threadID, "I didn't quite catch that — try /help, or rephrase your request.")
		return
	}
	h.cmdHandler.HandleCommand(ctx, contextID, threadID, text)
}

func (h *Handler) handleOperational(ctx context.Context, contextID, threadID, text string) {
	if h.store == nil {
		h.handleQuestion(ctx, contextID, threadID, text)
		return
	}

	running, err := h.store.GetActiveExecutions()
	if err != nil {
		_ = h.messenger.SendText(ctx, contextID, threadID, "❌ Failed to fetch queue status")
		return
	}

	queued, err := h.store.GetQueuedTasks(10)
	if err != nil {
		_ = h.messenger.SendText(ctx, contextID, threadID, "❌ Failed to fetch queue status")
		return
	}

	_ = h.messenger.SendText(ctx, contextID, threadID, formatQueueSummary(running, queued))
}

func (h *Handler) handleQuestion(ctx context.Context, contextID, threadID, question string) {
	_ = h.messenger.SendText(ctx, contextID, threadID, "🔍 Looking into that...")

	// Fast path: retrieval-grounded LLM answer (~2-4s, cites real file paths).
	if h.responder != nil {
		projectPath := h.getActiveProjectPath(contextID)
		var history []intent.ConversationMessage
		if h.convStore != nil {
			history = h.convStore.Get(contextID)
		}
		answer, tooBroad, err := h.responder.Answer(ctx, history, question, projectPath)
		if err != nil {
			h.log.Warn("responder.Answer failed, falling back to executor", slog.Any("error", err))
		} else if !tooBroad {
			if answer == "" {
				answer = "I couldn't find a clear answer to that question."
			}
			_ = h.messenger.SendChunked(ctx, contextID, threadID, answer, "")
			if h.convStore != nil {
				h.convStore.Add(contextID, "assistant", TruncateText(answer, 500))
			}
			return
		}
		// tooBroad → fall through to executor for a broader search.
	}

	if h.runner == nil {
		_ = h.messenger.SendText(ctx, contextID, threadID, "I couldn't answer that question.")
		return
	}

	questionCtx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()

	prompt := fmt.Sprintf(`Answer this question about the codebase. DO NOT make any changes, only read and analyze.

Question: %s

IMPORTANT: Be concise. Limit your exploration to 5-10 files max. Provide a brief, direct answer.
If the question is too broad, ask for clarification instead of exploring everything.`, question)

	taskID := fmt.Sprintf("Q-%d", time.Now().Unix())
	questionProjectPath := h.getActiveProjectPath(contextID)
	task := &executor.Task{
		ID:               taskID,
		Title:            "Question: " + TruncateText(question, 40),
		Description:      prompt,
		ProjectPath:      questionProjectPath,
		LocalMode:        true,
		CreatePR:         false,
		Verbose:          false,
		IsCanary:         h.isCanaryProject(questionProjectPath),
		SkipQualityGates: true, // GH-4876: read-only Q&A, nothing to lint/test
	}

	h.log.Debug("Answering question", slog.String("task_id", taskID), slog.String("context_id", contextID))
	result, err := h.runner.Execute(questionCtx, task)

	if err != nil {
		if questionCtx.Err() == context.DeadlineExceeded {
			_ = h.messenger.SendText(ctx, contextID, threadID, "⏱ Question timed out. Try asking something more specific.")
		} else {
			_ = h.messenger.SendText(ctx, contextID, threadID, "❌ Sorry, I couldn't answer that question. Try rephrasing it.")
		}
		return
	}

	answer := CleanInternalSignals(result.Output)
	if answer == "" {
		answer = "I couldn't find a clear answer to that question."
	}

	_ = h.messenger.SendChunked(ctx, contextID, threadID, answer, "")
}

func (h *Handler) handleResearch(ctx context.Context, contextID, threadID, query string) {
	_ = h.messenger.SendText(ctx, contextID, threadID, "🔬 Researching...")

	taskID := fmt.Sprintf("RES-%d", time.Now().Unix())
	researchProjectPath := h.getActiveProjectPath(contextID)
	task := &executor.Task{
		ID:    taskID,
		Title: "Research: " + TruncateText(query, 40),
		Description: fmt.Sprintf(`Research and analyze: %s

Provide findings in a structured format with:
- Executive summary
- Key findings
- Relevant code/files if applicable
- Recommendations

DO NOT make any code changes. This is a read-only research task.`, query),
		ProjectPath:      researchProjectPath,
		LocalMode:        true,
		CreatePR:         false,
		IsCanary:         h.isCanaryProject(researchProjectPath),
		SkipQualityGates: true, // GH-4876: read-only research, nothing to lint/test
	}

	researchCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	h.log.Info("Executing research", slog.String("task_id", taskID), slog.String("context_id", contextID))
	result, err := h.runner.Execute(researchCtx, task)

	if err != nil {
		if researchCtx.Err() == context.DeadlineExceeded {
			_ = h.messenger.SendText(ctx, contextID, threadID, "⏱ Research timed out. Try a more specific query.")
		} else {
			_ = h.messenger.SendText(ctx, contextID, threadID, fmt.Sprintf("❌ Research failed: %s", err.Error()))
		}
		return
	}

	content := CleanInternalSignals(result.Output)
	if content == "" {
		_ = h.messenger.SendText(ctx, contextID, threadID, "Research completed but produced no output.")
		return
	}

	_ = h.messenger.SendChunked(ctx, contextID, threadID, content, "")
}

func (h *Handler) handlePlanning(ctx context.Context, contextID, threadID, request string) {
	_ = h.messenger.SendText(ctx, contextID, threadID, "📐 Drafting plan...")

	taskID := fmt.Sprintf("PLAN-%d", time.Now().Unix())
	planProjectPath := h.getActiveProjectPath(contextID)
	task := &executor.Task{
		ID:    taskID,
		Title: "Plan: " + TruncateText(request, 40),
		Description: fmt.Sprintf(`Create an implementation plan for: %s

Explore the codebase and propose a detailed plan. Include:
1. Summary of approach
2. Files to modify/create
3. Step-by-step implementation phases
4. Potential risks or considerations

DO NOT make any code changes. Only explore and plan.`, request),
		ProjectPath:      planProjectPath,
		CreatePR:         false,
		IsCanary:         h.isCanaryProject(planProjectPath),
		SkipQualityGates: true, // GH-4876: read-only planning, nothing to lint/test
	}

	planTimeout := 2 * time.Minute
	if h.runner.Config() != nil && h.runner.Config().PlanningTimeout > 0 {
		planTimeout = h.runner.Config().PlanningTimeout
	}
	planCtx, cancel := context.WithTimeout(ctx, planTimeout)
	defer cancel()

	h.log.Info("Creating plan", slog.String("task_id", taskID), slog.String("context_id", contextID))
	result, err := h.runner.Execute(planCtx, task)

	if err != nil {
		if planCtx.Err() == context.DeadlineExceeded {
			_ = h.messenger.SendText(ctx, contextID, threadID, "⏱ Planning timed out. Try a simpler request.")
		} else {
			_ = h.messenger.SendText(ctx, contextID, threadID, fmt.Sprintf("❌ Planning failed: %s", err.Error()))
		}
		return
	}

	planContent := CleanInternalSignals(result.Output)
	if planContent == "" {
		_ = h.messenger.SendText(ctx, contextID, threadID, "Planning completed but produced no output.")
		return
	}

	// Store plan as pending task for execution
	h.mu.Lock()
	h.pendingTasks[contextID] = &PendingTask{
		TaskID:      taskID,
		Description: fmt.Sprintf("## Implementation Plan\n\n%s\n\n## Original Request\n\n%s", planContent, request),
		ContextID:   contextID,
		ThreadID:    threadID,
		SenderID:    h.lastSender[contextID],
		CreatedAt:   time.Now(),
	}
	h.mu.Unlock()

	// Send plan with confirmation prompt
	summary := TruncateText(planContent, h.messenger.MaxMessageLength()-100)
	_, err = h.messenger.SendConfirmation(ctx, contextID, threadID, taskID, summary, h.getActiveProjectPath(contextID))
	if err != nil {
		h.log.Warn("Failed to send plan confirmation, falling back to text", slog.Any("error", err))
		_ = h.messenger.SendChunked(ctx, contextID, threadID, planContent, "📋 Implementation Plan")
		_ = h.messenger.SendText(ctx, contextID, threadID, "Reply yes to execute or no to cancel.")
	}
}

func (h *Handler) handleChat(ctx context.Context, contextID, threadID, message string) {
	// Fast path: direct-LLM responder (skips executor and worktree entirely).
	if h.responder != nil {
		var history []intent.ConversationMessage
		if h.convStore != nil {
			history = h.convStore.Get(contextID)
		}
		response, err := h.responder.Chat(ctx, history, message)
		if err != nil {
			h.log.Warn("responder.Chat failed", slog.Any("error", err))
			_ = h.messenger.SendText(ctx, contextID, threadID, "Sorry, I couldn't process that. Try rephrasing?")
			return
		}
		if response == "" {
			response = "I'm not sure how to respond to that. Could you rephrase?"
		}
		maxLen := h.messenger.MaxMessageLength()
		if maxLen > 0 && len(response) > maxLen {
			response = response[:maxLen-3] + "..."
		}
		_ = h.messenger.SendText(ctx, contextID, threadID, response)
		if h.convStore != nil {
			h.convStore.Add(contextID, "assistant", TruncateText(response, 500))
		}
		return
	}

	// Fallback: executor path (unchanged behavior when bot is disabled).
	_ = h.messenger.SendText(ctx, contextID, threadID, "💬 Thinking...")

	taskID := fmt.Sprintf("CHAT-%d", time.Now().Unix())
	chatProjectPath := h.getActiveProjectPath(contextID)
	task := &executor.Task{
		ID:    taskID,
		Title: "Chat: " + TruncateText(message, 30),
		Description: fmt.Sprintf(`You are Pilot, an AI assistant for the codebase at %s.

The user wants to have a conversation (not execute a task).
Respond helpfully and conversationally. You can reference project knowledge but DO NOT make code changes.

Be concise - this is a chat conversation, not a report. Keep response under 500 words.

User message: %s`, chatProjectPath, message),
		ProjectPath:      chatProjectPath,
		LocalMode:        true,
		CreatePR:         false,
		SkipQualityGates: true, // GH-4876: read-only chat, nothing to lint/test
		IsCanary:         h.isCanaryProject(chatProjectPath),
	}

	chatCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()

	h.log.Debug("Chat response", slog.String("task_id", taskID), slog.String("context_id", contextID))
	result, err := h.runner.Execute(chatCtx, task)

	if err != nil {
		if chatCtx.Err() == context.DeadlineExceeded {
			_ = h.messenger.SendText(ctx, contextID, threadID, "⏱ Took too long to respond. Try a simpler question.")
		} else {
			_ = h.messenger.SendText(ctx, contextID, threadID, "Sorry, I couldn't process that. Try rephrasing?")
		}
		return
	}

	response := CleanInternalSignals(result.Output)
	if response == "" {
		response = "I'm not sure how to respond to that. Could you rephrase?"
	}

	// Truncate to fit platform limit
	maxLen := h.messenger.MaxMessageLength()
	if maxLen > 0 && len(response) > maxLen {
		response = response[:maxLen-3] + "..."
	}

	_ = h.messenger.SendText(ctx, contextID, threadID, response)

	// Record in conversation history
	if h.convStore != nil {
		h.convStore.Add(contextID, "assistant", TruncateText(response, 500))
	}
}

func (h *Handler) handleTask(ctx context.Context, contextID, threadID, description, senderID string) {
	// Task rate limit
	if !h.rateLimit.AllowTask(contextID) {
		h.log.Warn("Task rate limit exceeded", slog.String("context_id", contextID))
		_ = h.messenger.SendText(ctx, contextID, threadID,
			"⚠️ Task rate limit exceeded. You've submitted too many tasks recently. Please wait before submitting more.")
		return
	}

	// Check for existing pending task
	h.mu.Lock()
	if existing, exists := h.pendingTasks[contextID]; exists {
		h.mu.Unlock()
		_ = h.messenger.SendText(ctx, contextID, threadID,
			fmt.Sprintf("⚠️ You already have a pending task: %s\n\nReply yes to execute or no to cancel.", existing.TaskID))
		return
	}
	h.mu.Unlock()

	taskID := fmt.Sprintf("%s-%d", h.taskIDPrefix, time.Now().Unix())

	h.mu.Lock()
	h.pendingTasks[contextID] = &PendingTask{
		TaskID:      taskID,
		Description: description,
		ContextID:   contextID,
		ThreadID:    threadID,
		SenderID:    senderID,
		CreatedAt:   time.Now(),
	}
	h.mu.Unlock()

	_, err := h.messenger.SendConfirmation(ctx, contextID, threadID, taskID, description, h.getActiveProjectPath(contextID))
	if err != nil {
		h.log.Warn("Failed to send task confirmation", slog.Any("error", err))
		_ = h.messenger.SendText(ctx, contextID, threadID,
			fmt.Sprintf("📋 Task %s\n\n%s\n\nReply yes to execute or no to cancel.",
				taskID, TruncateText(description, 500)))
	}
}

// ---------- direct task API ----------

// DirectTaskOpts provides options for direct task execution via ExecuteDirectTask.
type DirectTaskOpts struct {
	ForcePR   *bool  // nil = auto-detect, true = force PR, false = no PR
	ImagePath string // path to image file for image analysis tasks
}

// ExecuteDirectTask creates and executes a task directly, bypassing intent detection
// and the confirmation flow. Used by adapter command handlers (/run, /nopr, /pr, images).
func (h *Handler) ExecuteDirectTask(ctx context.Context, contextID, threadID, taskID, description string, opts *DirectTaskOpts) {
	createPR := h.shouldCreatePR(description)
	var imagePath string

	if opts != nil {
		if opts.ForcePR != nil {
			createPR = *opts.ForcePR
		}
		imagePath = opts.ImagePath
	}

	h.executeTaskCore(ctx, contextID, threadID, taskID, description, createPR, imagePath)
}

func (h *Handler) shouldCreatePR(description string) bool {
	detectEphemeral := true
	if h.runner.Config() != nil && h.runner.Config().DetectEphemeral != nil {
		detectEphemeral = *h.runner.Config().DetectEphemeral
	}
	if detectEphemeral && intent.IsEphemeralTask(description) {
		return false
	}
	return true
}

// ---------- confirmation & execution ----------

func (h *Handler) handleConfirmation(ctx context.Context, contextID, threadID string, confirmed bool) {
	h.mu.Lock()
	pending, exists := h.pendingTasks[contextID]
	if exists {
		delete(h.pendingTasks, contextID)
	}
	h.mu.Unlock()

	if !exists {
		_ = h.messenger.SendText(ctx, contextID, threadID, "No pending task to confirm.")
		return
	}

	if !confirmed {
		_ = h.messenger.SendText(ctx, contextID, threadID, fmt.Sprintf("❌ Task %s cancelled.", pending.TaskID))
		return
	}

	h.executeTask(ctx, contextID, threadID, pending.TaskID, pending.Description)
}

func (h *Handler) executeTask(ctx context.Context, contextID, threadID, taskID, description string) {
	createPR := h.shouldCreatePR(description)
	h.executeTaskCore(ctx, contextID, threadID, taskID, description, createPR, "")
}

// buildChatTask builds the executor task for a chat-filed request. Under
// createPR the base branch comes from the active project's branch_from /
// default_branch, like the GitHub polling path (GH-5695); empty lets the
// worktree manager detect origin/HEAD instead of assuming "main".
func (h *Handler) buildChatTask(contextID, taskID, description string, createPR bool, imagePath string) *executor.Task {
	branch := ""
	baseBranch := ""
	projectPath := h.getActiveProjectPath(contextID)
	if createPR {
		branch = fmt.Sprintf("pilot/%s", taskID)
		if h.projects != nil {
			baseBranch = h.projects.GetProjectByPath(projectPath).ResolveBaseBranch()
		}
	}

	return &executor.Task{
		ID:          taskID,
		Title:       TruncateText(description, 50),
		Description: description,
		ProjectPath: projectPath,
		Verbose:     false,
		Branch:      branch,
		BaseBranch:  baseBranch,
		CreatePR:    createPR,
		MemberID:    h.resolveMemberID(contextID),
		ImagePath:   imagePath,
		IsCanary:    h.isCanaryProject(projectPath),
		// GH-5808: a chat-filed task is not a ticket; the daily ticket cap
		// neither counts nor holds it.
		SourceAdapter: executor.TaskSourceAdapterChat,
	}
}

func (h *Handler) executeTaskCore(ctx context.Context, contextID, threadID, taskID, description string, createPR bool, imagePath string) {
	// Send starting message
	prNote := ""
	if !createPR {
		prNote = " (no PR)"
	}
	detail := fmt.Sprintf("🚀 Starting %s%s...", taskID, prNote)
	msgRef, err := h.messenger.SendProgress(ctx, contextID, "", taskID, "Starting"+prNote, 0, "Initializing...")
	if err != nil {
		h.log.Warn("Failed to send progress start", slog.Any("error", err))
		_ = h.messenger.SendText(ctx, contextID, threadID, detail)
	}

	// Track running task
	taskCtx, taskCancel := context.WithCancel(ctx)
	h.mu.Lock()
	h.runningTasks[contextID] = &RunningTask{
		TaskID:    taskID,
		ContextID: contextID,
		ThreadID:  threadID,
		StartedAt: time.Now(),
		Cancel:    taskCancel,
	}
	h.mu.Unlock()

	defer func() {
		h.mu.Lock()
		delete(h.runningTasks, contextID)
		h.mu.Unlock()
		taskCancel()
	}()

	task := h.buildChatTask(contextID, taskID, description, createPR, imagePath)

	// Progress callback with throttling (named callback for parallel-safe execution)
	callbackName := fmt.Sprintf("comms-%s", taskID)
	if msgRef != "" && h.runner != nil {
		var lastPhase string
		var lastProgress int
		var lastUpdate time.Time

		h.runner.AddProgressCallback(callbackName, func(tid, phase string, progress int, message string) {
			if tid != taskID {
				return
			}
			now := time.Now()
			phaseChanged := phase != lastPhase
			progressChanged := progress-lastProgress >= 15
			timeElapsed := now.Sub(lastUpdate) >= 3*time.Second
			if !phaseChanged && !progressChanged && !timeElapsed {
				return
			}
			lastPhase = phase
			lastProgress = progress
			lastUpdate = now

			newRef, _ := h.messenger.SendProgress(ctx, contextID, msgRef, taskID, phase, progress, message)
			if newRef != "" {
				msgRef = newRef
			}
		})
	}

	// Chat tasks bypass the dispatcher; without Begin, execution_events writes have no parent row.
	lifecycle := executor.NewExecutionLifecycle(h.store)
	execID, lifeErr := lifecycle.Begin(task, executor.ExecStatusRunning)
	if lifeErr != nil {
		if errors.Is(lifeErr, executor.ErrClaimLost) {
			_ = h.messenger.SendText(ctx, contextID, threadID, fmt.Sprintf("⚠️ %s is already being executed by another Pilot process.", taskID))
			if h.runner != nil {
				h.runner.RemoveProgressCallback(callbackName)
			}
			return
		}
		h.log.Warn("Failed to record execution start; running without an audit trail",
			slog.String("task_id", taskID), slog.Any("error", lifeErr))
	}

	// Execute
	h.log.Info("Executing task",
		slog.String("task_id", taskID),
		slog.String("context_id", contextID))
	startedAt := time.Now()
	result, err := h.runner.Execute(taskCtx, task)

	// Remove named progress callback
	if h.runner != nil {
		h.runner.RemoveProgressCallback(callbackName)
	}

	if execID != "" && lifeErr == nil {
		if _, finErr := lifecycle.Finish(execID, result, err, time.Since(startedAt)); finErr != nil {
			h.log.Warn("Failed to record execution finish",
				slog.String("task_id", taskID), slog.Any("error", finErr))
		}
	}

	if err != nil {
		_ = h.messenger.SendResult(ctx, contextID, threadID, taskID, false, err.Error(), "")
		return
	}

	output := CleanInternalSignals(result.Output)
	h.sendTaskResult(ctx, contextID, threadID, taskID, result, output)
}

// sendTaskResult renders a finished ExecutionResult to chat. A declined task
// (GH-4964: DECLINED marker or explicit no_op+reason exit signal — never the
// bare mandatory exit signal) is not a failure and must not render as ❌ via
// SendResult's success=false path; it gets its own "no changes needed"
// message via SendChunked, which — unlike SendText — carries threadID so
// Slack replies land in the originating thread (ThreadTS) instead of the
// channel root; Telegram/Discord ignore threadID harmlessly.
func (h *Handler) sendTaskResult(ctx context.Context, contextID, threadID, taskID string, result *executor.ExecutionResult, output string) {
	if result.Declined {
		reason := result.DeclinedReason
		if reason == "" {
			reason = "no reason provided"
		}
		_ = h.messenger.SendChunked(ctx, contextID, threadID, fmt.Sprintf("⏸ No changes needed: %s", reason), "")
		return
	}
	_ = h.messenger.SendResult(ctx, contextID, threadID, taskID, result.Success, output, result.PRUrl)
}

// ---------- project management ----------

func (h *Handler) getActiveProjectPath(contextID string) string {
	path, ok := h.memoryActiveProjectPath(contextID)
	if ok {
		return path
	}
	// GH-7014: after a restart a web conversation keeps the project of its
	// stored chat session. The query runs outside the lock.
	if !isWebContext(contextID) {
		return path
	}
	if _, stored, found := h.storedChatSession(contextID); found {
		h.mu.Lock()
		defer h.mu.Unlock()
		if cur, ok := h.activeProject[contextID]; ok {
			return cur
		}
		h.activeProject[contextID] = stored
		return stored
	}
	return path
}

// memoryActiveProjectPath returns the active path of a conversation from
// memory, or the default path with set false. It reads no chat_sessions row
// (GH-7021).
func (h *Handler) memoryActiveProjectPath(contextID string) (path string, set bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if path, ok := h.activeProject[contextID]; ok {
		return path, true
	}
	return h.projectPath, false
}

// isWebContext reports whether a context id belongs to the web chat; only
// those conversations have a stored chat session (GH-7014).
func isWebContext(contextID string) bool {
	return strings.HasPrefix(contextID, "web:")
}

// storedChatSession reads the chat_sessions row of a conversation. A nil store
// or a read error reports no row; the error is logged.
func (h *Handler) storedChatSession(contextID string) (sessionID, projectPath string, found bool) {
	sessionID, projectPath, found, _ = h.readStoredChatSession(contextID)
	return sessionID, projectPath, found
}

// readStoredChatSession is storedChatSession that also returns the read error,
// so a caller can tell "no row" from "the row was not read" (GH-7021). A nil
// store reads nothing and reports no row without an error.
func (h *Handler) readStoredChatSession(contextID string) (sessionID, projectPath string, found bool, err error) {
	if h.store == nil {
		return "", "", false, nil
	}
	read := h.store.GetChatSession
	if h.chatSessionReader != nil {
		read = h.chatSessionReader
	}
	sessionID, projectPath, found, err = read(contextID)
	if err != nil {
		h.log.Warn("failed to read chat session", slog.String("context_id", contextID), slog.Any("error", err))
		return "", "", false, err
	}
	return sessionID, projectPath, found, nil
}

// clearStoredChatSession deletes the chat_sessions row of a conversation; an
// error is logged and never fails the caller.
func (h *Handler) clearStoredChatSession(contextID string) {
	if h.store == nil {
		return
	}
	if err := h.store.ClearChatSession(contextID); err != nil {
		h.log.Warn("failed to clear chat session", slog.String("context_id", contextID), slog.Any("error", err))
	}
}

// isCanaryProject reports whether path belongs to a canary-configured
// project (GH-4240/GH-4648), so chat-triggered Task construction can stamp
// IsCanary at intake the same way cmd/pilot's handleIssueGeneric does for
// the poller-driven adapters. An unregistered path (or a nil project
// source) correctly resolves to non-canary.
func (h *Handler) isCanaryProject(path string) bool {
	if h.projects == nil {
		return false
	}
	proj := h.projects.GetProjectByPath(path)
	return proj != nil && proj.Canary
}

// SetActiveProject sets the active project for a context by name.
func (h *Handler) SetActiveProject(contextID, projectName string) error {
	if h.projects == nil {
		return fmt.Errorf("no projects configured")
	}
	proj := h.projects.GetProjectByName(projectName)
	if proj == nil {
		return fmt.Errorf("project '%s' not found", projectName)
	}
	h.mu.Lock()
	prev, ok := h.activeProject[contextID]
	sess, hadSess := h.chatSessions[contextID]
	h.mu.Unlock()
	// GH-7014: after a restart activeProject is empty; the project of the
	// stored chat session is then the earlier path, so the first message of
	// the console (which sends projectId on every message) keeps the session.
	// The query runs outside the lock.
	var readErr error
	if !ok && isWebContext(contextID) {
		_, prev, ok, readErr = h.readStoredChatSession(contextID)
	}
	h.mu.Lock()
	// GH-7021: a turn may run while the lock is released for the read. When
	// it set the path, that path is the earlier one; when it stored a new
	// session without setting a path, it ran on the default path.
	if cur, set := h.activeProject[contextID]; set {
		prev, ok, readErr = cur, true, nil
	} else if now, has := h.chatSessions[contextID]; has != hadSess || now != sess {
		prev, ok, readErr = h.projectPath, true, nil
	}
	// Only drop the chat session when the project changes, or when there is
	// no earlier path at all.
	drop := !ok || prev != proj.Path
	if drop {
		delete(h.chatSessions, contextID)
	}
	h.activeProject[contextID] = proj.Path
	h.mu.Unlock()
	// GH-7021: a failed read keeps the row, since it was never read; a row of
	// another project is still never resumed (resumeChatSession checks it).
	if drop && readErr == nil && isWebContext(contextID) {
		h.clearStoredChatSession(contextID)
	}
	return nil
}

// ActiveProject returns the ProjectInfo for the conversation's active path, or
// nil when there is no project source or the path matches no project.
func (h *Handler) ActiveProject(contextID string) *ProjectInfo {
	if h.projects == nil {
		return nil
	}
	return h.projects.GetProjectByPath(h.getActiveProjectPath(contextID))
}

// ProjectSource returns the handler's project source (nil when none).
func (h *Handler) ProjectSource() ProjectSource { return h.projects }

// GetActiveProject returns (name, path) for the active project in a given context.
func (h *Handler) GetActiveProject(contextID string) (string, string) {
	path := h.getActiveProjectPath(contextID)
	if h.projects != nil {
		if proj := h.projects.GetProjectByPath(path); proj != nil {
			return proj.Name, proj.Path
		}
	}
	return "", path
}

// ---------- RBAC ----------

func (h *Handler) resolveMemberID(contextID string) string {
	if h.memberResolver == nil {
		return ""
	}

	h.mu.Lock()
	senderID := h.lastSender[contextID]
	h.mu.Unlock()

	if senderID == "" {
		return ""
	}

	memberID, err := h.memberResolver.ResolveIdentity(senderID)
	if err != nil {
		h.log.Warn("failed to resolve identity",
			slog.String("sender_id", senderID),
			slog.Any("error", err))
		return ""
	}
	return memberID
}

// ---------- state accessors (for CommandHandler wiring) ----------

// GetPendingTask returns the pending task for a context, if any.
func (h *Handler) GetPendingTask(contextID string) *PendingTask {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.pendingTasks[contextID]
}

// GetRunningTask returns the running task for a context, if any.
func (h *Handler) GetRunningTask(contextID string) *RunningTask {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.runningTasks[contextID]
}

// CancelTask cancels any pending or running task for a context.
func (h *Handler) CancelTask(ctx context.Context, contextID string) error {
	h.mu.Lock()
	pending, hasPending := h.pendingTasks[contextID]
	if hasPending {
		delete(h.pendingTasks, contextID)
	}
	running, hasRunning := h.runningTasks[contextID]
	if hasRunning {
		running.Cancel()
		delete(h.runningTasks, contextID)
	}
	h.mu.Unlock()

	if hasPending {
		_ = h.messenger.SendText(ctx, contextID, pending.ThreadID, fmt.Sprintf("❌ Cancelled pending task %s", pending.TaskID))
		return nil
	}
	if hasRunning {
		_ = h.messenger.SendText(ctx, contextID, running.ThreadID, fmt.Sprintf("🛑 Stopping task %s", running.TaskID))
		return nil
	}
	return fmt.Errorf("no task to cancel")
}

// ---------- cleanup ----------

// CleanupLoop runs a background goroutine that removes expired pending tasks.
// Call with go h.CleanupLoop(ctx) and track with a WaitGroup externally.
func (h *Handler) CleanupLoop(ctx context.Context) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			h.cleanupExpiredTasks(ctx)
		}
	}
}

func (h *Handler) cleanupExpiredTasks(ctx context.Context) {
	h.mu.Lock()
	type expiredTask struct{ contextID, threadID string }
	var expired []expiredTask
	for id, task := range h.pendingTasks {
		if time.Since(task.CreatedAt) > 5*time.Minute {
			expired = append(expired, expiredTask{contextID: id, threadID: task.ThreadID})
		}
	}
	for _, e := range expired {
		delete(h.pendingTasks, e.contextID)
	}
	h.mu.Unlock()

	for _, e := range expired {
		_ = h.messenger.SendText(ctx, e.contextID, e.threadID, "⏰ Pending task expired (5 min timeout). Send a new request.")
	}
}
