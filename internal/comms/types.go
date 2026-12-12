// Package comms defines shared communication contracts for adapter implementations.
package comms

import (
	"context"
	"time"
)

// IncomingMessage is the platform-agnostic representation of an inbound user message.
type IncomingMessage struct {
	ContextID  string      // chatID / channelID
	SenderID   string      // user ID (string; adapters convert int64)
	SenderName string      // display name (optional; for logging/notifications)
	Text       string      // normalized message text
	ThreadID   string      // thread context (Slack threadTS, Telegram reply, etc.)
	Platform   string      // source adapter: "telegram", "slack", "discord"
	GuildID    string      // Discord server/guild ID (empty on other platforms)
	Timestamp  time.Time   // message creation time (zero value if unavailable)
	ImagePath  string      // downloaded image path (optional)
	VoiceText  string      // transcribed voice text (optional)
	IsCallback bool        // true when this is a button callback
	CallbackID string      // platform callback ID
	ActionID   string      // button action ID
	Action     string      // chat action on a text message (web only; ActionCreateTickets)
	RawEvent   interface{} // platform-specific escape hatch
}

// DraftsSender is implemented by messengers that can deliver a batch of
// drafted tickets as one structured event (the web console). goal is the
// advisory one-sentence aim of the full set; it may be empty.
type DraftsSender interface {
	SendDrafts(ctx context.Context, contextID, threadID, goal string, drafts []TicketDraft) error
}

// SubagentUpdate reports one sub-agent of a chat turn. TaskID is the Task/Agent
// tool_use id, Phase is "running" or "done", DurationMs is set on done only.
type SubagentUpdate struct {
	TaskID     string
	Text       string
	Phase      string
	DurationMs int64
}

// SubagentSender is implemented by messengers that can show a chat turn's
// sub-agents as structured events (the web console). Others never see them.
type SubagentSender interface {
	SendSubagent(ctx context.Context, contextID, threadID string, u SubagentUpdate) error
}

// ContextCounts is what one chat turn read from and wrote to Navigator.
type ContextCounts struct {
	DocsRead        int
	MemoriesRead    int
	MemoriesCreated int
	// SessionReset is true when the resumed session of the conversation was
	// lost and the turn ran in a fresh session with the full chat prompt.
	SessionReset bool
}

// ContextSender is implemented by messengers that can deliver a turn's
// Navigator read/write counts as one structured event (the web console).
type ContextSender interface {
	SendContext(ctx context.Context, contextID, threadID string, c ContextCounts) error
}

// Messenger is the interface every chat adapter must implement for outbound messaging.
type Messenger interface {
	// SendText sends a plain text message to the given context (channel/chat).
	SendText(ctx context.Context, contextID, threadID, text string) error

	// SendConfirmation sends a task confirmation prompt with approve/reject buttons.
	// Returns a messageRef that can be used to update the message later.
	SendConfirmation(ctx context.Context, contextID, threadID, taskID, desc, project string) (messageRef string, err error)

	// SendProgress updates an existing message (identified by messageRef) with progress info.
	// Returns a new messageRef if the platform creates a new message.
	SendProgress(ctx context.Context, contextID, messageRef, taskID, phase string, progress int, detail string) (newRef string, err error)

	// SendResult sends the final task result (success or failure).
	SendResult(ctx context.Context, contextID, threadID, taskID string, success bool, output, prURL string) error

	// SendChunked sends long content split into platform-appropriate chunks.
	SendChunked(ctx context.Context, contextID, threadID, content, prefix string) error

	// AcknowledgeCallback responds to a button/callback interaction.
	AcknowledgeCallback(ctx context.Context, callbackID string) error

	// MaxMessageLength returns the platform's maximum single-message length.
	MaxMessageLength() int
}

// PendingTask represents a task awaiting user confirmation.
type PendingTask struct {
	TaskID      string
	Description string
	ContextID   string // chatID or channelID
	ThreadID    string // threadTS or empty
	MessageRef  string // platform message ID for later updates
	SenderID    string // user who requested the task (for RBAC)
	CreatedAt   time.Time
}

// GetTaskID satisfies duck-typed interface used by CommandHandler.handleStatus.
func (p *PendingTask) GetTaskID() string { return p.TaskID }

// GetCreatedAt satisfies duck-typed interface used by CommandHandler.handleStatus.
func (p *PendingTask) GetCreatedAt() time.Time { return p.CreatedAt }

// RunningTask represents a task currently being executed.
type RunningTask struct {
	TaskID    string
	ContextID string
	ThreadID  string
	StartedAt time.Time
	Cancel    context.CancelFunc
}

// GetTaskID satisfies duck-typed interface used by CommandHandler.handleStatus.
func (r *RunningTask) GetTaskID() string { return r.TaskID }

// GetStartedAt satisfies duck-typed interface used by CommandHandler.handleStatus.
func (r *RunningTask) GetStartedAt() time.Time { return r.StartedAt }
