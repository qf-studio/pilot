package comms

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/memory"
)

// webChatBackend records calls; call n returns outputs[n] and sessions[n]
// (defaults "ok" / "sess-1") after replaying events.
type webChatBackend struct {
	calls    []executor.ExecuteOptions
	events   []executor.BackendEvent
	outputs  []string
	sessions []string
	// usage, when set, supplies tokens, model and reported cost on every result.
	usage *executor.BackendResult
	// err, when set, fails every call.
	err error
	// errs fails call n with errs[n] when that entry is non-nil.
	errs []error
}

func (b *webChatBackend) Name() string      { return "web-chat-fake" }
func (b *webChatBackend) IsAvailable() bool { return true }

func (b *webChatBackend) Execute(_ context.Context, opts executor.ExecuteOptions) (*executor.BackendResult, error) {
	b.calls = append(b.calls, opts)
	idx := len(b.calls) - 1
	for _, ev := range b.events {
		opts.EventHandler(ev)
	}
	if b.err != nil {
		return nil, b.err
	}
	if idx < len(b.errs) && b.errs[idx] != nil {
		return nil, b.errs[idx]
	}
	res := &executor.BackendResult{Success: true, Output: "ok", SessionID: "sess-1"}
	if u := b.usage; u != nil {
		res.TokensInput, res.TokensOutput = u.TokensInput, u.TokensOutput
		res.CacheReadInputTokens, res.CacheCreationInputTokens = u.CacheReadInputTokens, u.CacheCreationInputTokens
		res.ReportedCostUSD, res.Model = u.ReportedCostUSD, u.Model
	}
	if idx < len(b.outputs) {
		res.Output = b.outputs[idx]
	}
	if idx < len(b.sessions) {
		res.SessionID = b.sessions[idx]
	}
	return res, nil
}

type webChatMessenger struct {
	mockMessenger // messages records SendText and SendChunked bodies
	progress      []string
	confirmIDs    []string
	confirmDescs  []string
	// timeline records subagent and context updates and reply chunks in
	// arrival order: "subagent <phase> <id>", "context <docs>/<mems>/<created>"
	// and "text <body>".
	timeline  []string
	durations []int64
	// contexts records every ContextCounts in arrival order.
	contexts []ContextCounts
}

func (m *webChatMessenger) SendSubagent(_ context.Context, _, _ string, u SubagentUpdate) error {
	m.timeline = append(m.timeline, "subagent "+u.Phase+" "+u.TaskID)
	m.durations = append(m.durations, u.DurationMs)
	return nil
}

func (m *webChatMessenger) SendContext(_ context.Context, _, _ string, c ContextCounts) error {
	m.timeline = append(m.timeline, fmt.Sprintf("context %d/%d/%d", c.DocsRead, c.MemoriesRead, c.MemoriesCreated))
	m.contexts = append(m.contexts, c)
	return nil
}

func (m *webChatMessenger) SendChunked(ctx context.Context, c, t, s, p string) error {
	m.timeline = append(m.timeline, "text "+s)
	return m.mockMessenger.SendChunked(ctx, c, t, s, p)
}

func (m *webChatMessenger) SendProgress(_ context.Context, _, _, _, _ string, _ int, detail string) (string, error) {
	m.progress = append(m.progress, detail)
	return "", nil
}

func (m *webChatMessenger) SendConfirmation(_ context.Context, _, _, taskID, desc, _ string) (string, error) {
	m.confirmIDs = append(m.confirmIDs, taskID)
	m.confirmDescs = append(m.confirmDescs, desc)
	return taskID, nil
}

func (m *webChatMessenger) last() string { return m.messages[len(m.messages)-1] }

const validBlock = "```pilot-issue\ntitle: \"feat(comms): add widget\"\nlabels: [enhancement]\nbody: |\n  ## Context\n  Add a widget.\n```"

func newWebChat(b *webChatBackend, ic IssueCreator) (*Handler, *webChatMessenger) {
	msgr := &webChatMessenger{}
	cfg := &HandlerConfig{Messenger: msgr, Runner: executor.NewRunnerWithBackend(b), ProjectPath: "/work/proj"}
	if ic != nil {
		cfg.IssueCreator = ic
	}
	return NewHandler(cfg), msgr
}

func send(h *Handler, platform, text string) {
	h.HandleMessage(context.Background(), &IncomingMessage{ContextID: "web:conv-1", Platform: platform, Text: text, SenderID: "u1"})
}

func callback(h *Handler, action string) {
	h.HandleMessage(context.Background(), &IncomingMessage{ContextID: "web:conv-1", Platform: "web", IsCallback: true, ActionID: action, SenderID: "u1"})
}

func isChatTurn(o executor.ExecuteOptions) bool {
	return reflect.DeepEqual(o.AllowedTools, executor.ChatReadOnlyTools)
}

// cardHandler returns a handler with an issue card pending.
func cardHandler(t *testing.T, ic *mockIssueCreator) (*Handler, *webChatMessenger) {
	t.Helper()
	h, msgr := newWebChat(&webChatBackend{outputs: []string{"Draft:\n\n" + validBlock}}, ic)
	send(h, "web", "file an issue")
	if len(msgr.confirmIDs) != 1 {
		t.Fatalf("setup: confirmations = %d, want 1", len(msgr.confirmIDs))
	}
	return h, msgr
}

func TestWebChat_PlainTextRunsChatTurn(t *testing.T) {
	b := &webChatBackend{outputs: []string{"the router is in gateway"}}
	h, msgr := newWebChat(b, nil)
	send(h, "web", "where is the router?")
	if len(b.calls) != 1 || !isChatTurn(b.calls[0]) {
		t.Fatalf("backend calls = %d, want 1 chat turn", len(b.calls))
	}
	if len(msgr.messages) != 1 || msgr.messages[0] != "the router is in gateway" {
		t.Errorf("messages = %q, want the backend output", msgr.messages)
	}
}

func TestWebChat_NonWebPlatformUnchanged(t *testing.T) {
	b := &webChatBackend{}
	h, _ := newWebChat(b, nil)
	send(h, "telegram", "where is the router?")
	for i, c := range b.calls {
		if isChatTurn(c) {
			t.Fatalf("telegram text ran a chat turn (call %d)", i)
		}
	}
}

func TestWebChat_OperationalQueryKeepsOldPath(t *testing.T) {
	store, err := memory.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("memory.NewStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	b := &webChatBackend{}
	msgr := &webChatMessenger{}
	h := NewHandler(&HandlerConfig{Messenger: msgr, Runner: executor.NewRunnerWithBackend(b), ProjectPath: "/work/proj", Store: store})
	send(h, "web", "queue status")
	for i, c := range b.calls {
		if isChatTurn(c) {
			t.Fatalf("operational query ran a chat turn (call %d)", i)
		}
	}
	if len(msgr.messages) != 1 || msgr.messages[0] != "📋 Queue is empty" {
		t.Errorf("messages = %q, want the operational queue reply", msgr.messages)
	}
}

func TestWebChat_SlashCommandBypassesChatTurn(t *testing.T) {
	b := &webChatBackend{}
	h, _ := newWebChat(b, nil)
	send(h, "web", "/status")
	if len(b.calls) != 0 {
		t.Fatalf("backend calls = %d, want 0", len(b.calls))
	}
}

func TestWebChat_SecondTurnResumes(t *testing.T) {
	b := &webChatBackend{}
	h, _ := newWebChat(b, nil)
	send(h, "web", "first")
	send(h, "web", "second")
	if len(b.calls) != 2 || b.calls[0].ResumeSessionID != "" || b.calls[1].ResumeSessionID != "sess-1" {
		t.Fatalf("resume ids wrong: %d calls", len(b.calls))
	}
}

func TestWebChat_SessionIdChangeIsStored(t *testing.T) {
	b := &webChatBackend{sessions: []string{"sess-1", "sess-2", "sess-2"}}
	h, _ := newWebChat(b, nil)
	for _, text := range []string{"one", "two", "three"} {
		send(h, "web", text)
	}
	if b.calls[1].ResumeSessionID != "sess-1" || b.calls[2].ResumeSessionID != "sess-2" {
		t.Errorf("resume ids = %q, %q; want sess-1, sess-2", b.calls[1].ResumeSessionID, b.calls[2].ResumeSessionID)
	}
}

// TestWebChat_SessionResetReachesTheContextEvent covers GH-7013: the second
// turn resumes sess-1; when that session is lost the turn runs fresh, the
// context event says SessionReset and the new session id is stored.
func TestWebChat_SessionResetReachesTheContextEvent(t *testing.T) {
	lost := &executor.ClaudeCodeError{Type: executor.ErrorTypeSessionNotFound, Message: "gone"}
	tests := []struct {
		name        string
		errs        []error
		sessions    []string
		wantReset   bool
		wantSession string
	}{
		{name: "lost session", errs: []error{nil, lost}, sessions: []string{"sess-1", "", "sess-new"}, wantReset: true, wantSession: "sess-new"},
		{name: "resumed session", sessions: []string{"sess-1", "sess-1"}, wantReset: false, wantSession: "sess-1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := &webChatBackend{errs: tt.errs, sessions: tt.sessions}
			h, msgr := newWebChat(b, nil)
			send(h, "web", "first")
			send(h, "web", "second")
			if len(msgr.contexts) != 2 {
				t.Fatalf("context events = %d, want 2", len(msgr.contexts))
			}
			if msgr.contexts[0].SessionReset {
				t.Error("first turn: SessionReset = true, want false")
			}
			if got := msgr.contexts[1].SessionReset; got != tt.wantReset {
				t.Errorf("second turn: SessionReset = %v, want %v", got, tt.wantReset)
			}
			h.mu.Lock()
			got := h.chatSessions["web:conv-1"]
			h.mu.Unlock()
			if got != tt.wantSession {
				t.Errorf("stored session = %q, want %q", got, tt.wantSession)
			}
		})
	}
}

func TestWebChat_ProgressForwarded(t *testing.T) {
	b := &webChatBackend{events: []executor.BackendEvent{{
		Type: executor.EventTypeToolUse, ToolName: "Read", ToolInput: map[string]interface{}{"file_path": "internal/comms/handler.go"},
	}}}
	h, msgr := newWebChat(b, nil)
	send(h, "web", "look")
	if len(msgr.progress) != 1 || !strings.HasPrefix(msgr.progress[0], "Read ") {
		t.Fatalf("progress = %q, want one line starting with \"Read \"", msgr.progress)
	}
}

func subagentTurnEvents() []executor.BackendEvent {
	return []executor.BackendEvent{
		{Type: executor.EventTypeToolUse, ToolName: "Task", ToolUseID: "toolu_1", ToolInput: map[string]interface{}{"description": "map the executor"}},
		{Type: executor.EventTypeToolUse, ToolName: "Read", ToolInput: map[string]interface{}{"file_path": ".agent/DEVELOPMENT-README.md"}},
		{Type: executor.EventTypeToolResult, ToolUseID: "toolu_1"},
	}
}

func TestWebChat_SubagentAndContextBeforeReply(t *testing.T) {
	b := &webChatBackend{events: subagentTurnEvents(), outputs: []string{"the executor lives in internal/executor"}}
	h, msgr := newWebChat(b, nil)
	send(h, "web", "map it")
	want := []string{
		"subagent running toolu_1",
		"subagent done toolu_1",
		"context 1/0/0",
		"text the executor lives in internal/executor",
	}
	if !reflect.DeepEqual(msgr.timeline, want) {
		t.Fatalf("timeline = %q, want %q", msgr.timeline, want)
	}
	if got := msgr.durations[1]; got < 0 {
		t.Errorf("done DurationMs = %d, want >= 0", got)
	}
}

// A turn whose backend ran and then failed still closes with one context
// event, counted from the reads and sub-agent rows that went out before the
// failure, and the failure notice follows it.
func TestWebChat_ContextEventWhenBackendRanThenFailed(t *testing.T) {
	b := &webChatBackend{events: subagentTurnEvents(), err: errors.New("boom")}
	h, msgr := newWebChat(b, nil)
	send(h, "web", "map it")
	want := []string{
		"subagent running toolu_1",
		"subagent done toolu_1",
		"context 1/0/0",
	}
	if !reflect.DeepEqual(msgr.timeline, want) {
		t.Fatalf("timeline = %q, want %q", msgr.timeline, want)
	}
	if got := msgr.last(); !strings.HasPrefix(got, "Chat turn failed: ") || !strings.Contains(got, "boom") {
		t.Errorf("last message = %q, want the failure notice", got)
	}
}

// newAPIKeyPreflightRunner builds a Runner whose api_key billing mode has no
// key, so a chat turn fails at the billing preflight. Building it publishes
// api_key as the process-wide billing mode; the previous mode is put back on
// cleanup so later tests in the package do not inherit it.
func newAPIKeyPreflightRunner(t *testing.T) *executor.Runner {
	t.Helper()
	prev := executor.ProcessBillingModeForTest()
	t.Cleanup(func() { executor.SetProcessBillingMode(prev) })
	t.Setenv("PILOT_TEST_CHAT_UNSET_BILLING_KEY", "")
	runner, err := executor.NewRunnerWithConfig(&executor.BackendConfig{
		Type: executor.BackendTypeClaudeCode,
		ClaudeCode: &executor.ClaudeCodeConfig{
			Billing: &executor.BillingConfig{Mode: executor.BillingModeAPIKey, APIKeyEnv: "PILOT_TEST_CHAT_UNSET_BILLING_KEY"},
		},
	})
	if err != nil {
		t.Fatalf("NewRunnerWithConfig: %v", err)
	}
	return runner
}

// A turn that ended at the billing preflight never ran the backend and gets
// no context event.
func TestWebChat_NoContextEventWhenBackendDidNotRun(t *testing.T) {
	runner := newAPIKeyPreflightRunner(t)
	msgr := &webChatMessenger{}
	h := NewHandler(&HandlerConfig{Messenger: msgr, Runner: runner, ProjectPath: "/work/proj"})
	send(h, "web", "map it")
	for _, e := range msgr.timeline {
		if strings.HasPrefix(e, "context ") {
			t.Fatalf("timeline = %q, want no context event when the backend did not run", msgr.timeline)
		}
	}
	if len(msgr.messages) != 1 || !strings.HasPrefix(msgr.messages[0], "Chat turn failed: ") {
		t.Errorf("messages = %q, want one failure notice", msgr.messages)
	}
}

// mutation pin: the billing-preflight runner helper drops its t.Cleanup that restores the process billing mode -> this test fails
func TestWebChat_PreflightRunnerRestoresProcessBillingMode(t *testing.T) {
	prev := executor.ProcessBillingModeForTest()
	executor.SetProcessBillingMode(executor.BillingModeSubscription)
	t.Cleanup(func() { executor.SetProcessBillingMode(prev) })

	t.Run("preflight", func(t *testing.T) {
		newAPIKeyPreflightRunner(t)
		if got := executor.ProcessBillingModeForTest(); got != executor.BillingModeAPIKey {
			t.Fatalf("process billing mode inside the test = %q, want %q", got, executor.BillingModeAPIKey)
		}
	})
	if got := executor.ProcessBillingModeForTest(); got != executor.BillingModeSubscription {
		t.Errorf("process billing mode after the test = %q, want %q restored", got, executor.BillingModeSubscription)
	}
}

func TestWebChat_PlainMessengerGetsOnlyReplyText(t *testing.T) {
	b := &webChatBackend{events: subagentTurnEvents(), outputs: []string{"the answer"}}
	msgr := &mockMessenger{}
	h := NewHandler(&HandlerConfig{Messenger: msgr, Runner: executor.NewRunnerWithBackend(b), ProjectPath: "/work/proj"})
	send(h, "web", "map it")
	if !reflect.DeepEqual(msgr.messages, []string{"the answer"}) {
		t.Fatalf("messages = %q, want only the reply", msgr.messages)
	}
}

func TestWebChat_IssueBlockPresentsCard(t *testing.T) {
	ic := &mockIssueCreator{url: "https://github.com/o/r/issues/1"}
	_, msgr := cardHandler(t, ic)
	if len(msgr.messages) != 1 || strings.Contains(msgr.messages[0], "pilot-issue") {
		t.Fatalf("messages = %q, want one text without the block", msgr.messages)
	}
	if id := msgr.confirmIDs[0]; !strings.HasPrefix(id, "issue-") || len(id) != len("issue-")+8 {
		t.Errorf("taskID = %q, want issue-<8 hex>", id)
	}
	if !strings.Contains(msgr.confirmDescs[0], "feat(comms): add widget") || len(ic.calls) != 0 {
		t.Errorf("desc = %q, CreateIssue calls = %d", msgr.confirmDescs[0], len(ic.calls))
	}
}

func TestWebChat_FileCallbackCreatesIssue(t *testing.T) {
	ic := &mockIssueCreator{url: "https://github.com/o/r/issues/42"}
	h, msgr := cardHandler(t, ic)
	callback(h, "file")
	if len(ic.calls) != 1 {
		t.Fatalf("CreateIssue calls = %d, want 1", len(ic.calls))
	}
	c := ic.calls[0]
	if c.projectPath != "/work/proj" || !strings.HasSuffix(c.draft.Body, "\n\n## Refs\n- Filed from Pilot Console chat conv-1") {
		t.Errorf("projectPath = %q, body = %q", c.projectPath, c.draft.Body)
	}
	if !reflect.DeepEqual(c.draft.Labels, []string{"enhancement", "pilot"}) {
		t.Errorf("labels = %v", c.draft.Labels)
	}
	if !strings.Contains(msgr.last(), ic.url) {
		t.Errorf("last message = %q, want the URL", msgr.last())
	}
}

func TestWebChat_DiscardCallbackCreatesNothing(t *testing.T) {
	ic := &mockIssueCreator{}
	h, msgr := cardHandler(t, ic)
	callback(h, "discard")
	if len(ic.calls) != 0 || msgr.last() != "Issue draft discarded." {
		t.Errorf("calls = %d, last = %q", len(ic.calls), msgr.last())
	}
}

func TestWebChat_YesTextConfirmsCard(t *testing.T) {
	ic := &mockIssueCreator{url: "https://github.com/o/r/issues/7"}
	h, _ := cardHandler(t, ic)
	send(h, "web", "yes")
	if len(ic.calls) != 1 {
		t.Fatalf("CreateIssue calls = %d, want 1", len(ic.calls))
	}
}

func TestWebChat_MalformedBlockSendsError(t *testing.T) {
	bad := "```pilot-issue\ntitle: add stuff\nbody: do it\n```"
	h, msgr := newWebChat(&webChatBackend{outputs: []string{bad}}, &mockIssueCreator{})
	send(h, "web", "file it")
	if len(msgr.confirmIDs) != 0 || len(msgr.messages) != 1 || !strings.HasPrefix(msgr.messages[0], "The issue draft was not valid") {
		t.Errorf("confirms = %d, messages = %q", len(msgr.confirmIDs), msgr.messages)
	}
}

func TestWebChat_NoIssueCreatorShowsDraft(t *testing.T) {
	h, msgr := newWebChat(&webChatBackend{outputs: []string{"Draft:\n\n" + validBlock}}, nil)
	send(h, "web", "file it")
	if len(msgr.confirmIDs) != 0 || !strings.Contains(msgr.last(), "GitHub is not configured") {
		t.Errorf("confirms = %d, last = %q", len(msgr.confirmIDs), msgr.last())
	}
}

func TestWebChat_PartialAppendsNote(t *testing.T) {
	b := &webChatBackend{
		outputs: []string{"half an answer"},
		events:  []executor.BackendEvent{{Type: executor.EventTypeResult, Raw: `{"subtype":"error_max_turns"}`}},
	}
	h, msgr := newWebChat(b, nil)
	send(h, "web", "dig deep")
	if len(msgr.messages) != 1 || !strings.HasSuffix(msgr.messages[0], "(Stopped early: turn limit or timeout.)") {
		t.Fatalf("messages = %q, want text ending with the partial note", msgr.messages)
	}
}

func TestExtractPilotIssueBlock(t *testing.T) {
	tests := []struct {
		name, reply, wantErr, wantText string
		wantFound                      bool
		wantLabels                     []string
	}{
		{name: "no block", reply: "just prose", wantText: "just prose"},
		{name: "valid block", reply: "Draft.\n\n" + validBlock + "\n", wantFound: true, wantText: "Draft.", wantLabels: []string{"enhancement", "pilot"}},
		{name: "missing body", reply: "```pilot-issue\ntitle: \"fix(a): b\"\n```", wantFound: true, wantErr: "body is empty"},
		{name: "title without type", reply: "```pilot-issue\ntitle: add stuff\nbody: hi\n```", wantFound: true, wantErr: "conventional-commit"},
		{name: "pilot label kept once", reply: "```pilot-issue\ntitle: \"fix: b\"\nlabels: [pilot]\nbody: hi\n```", wantFound: true, wantLabels: []string{"pilot"}},
		{name: "invalid yaml", reply: "```pilot-issue\ntitle: [unclosed\n```", wantFound: true, wantErr: "invalid YAML"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text, draft, found, err := extractPilotIssueBlock(tt.reply)
			if found != tt.wantFound || (err == nil) != (tt.wantErr == "") || (err != nil && !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("found = %v, err = %v; want found %v, err %q", found, err, tt.wantFound, tt.wantErr)
			}
			if tt.wantText != "" && text != tt.wantText {
				t.Errorf("text = %q, want %q", text, tt.wantText)
			}
			if tt.wantLabels != nil && !reflect.DeepEqual(draft.Labels, tt.wantLabels) {
				t.Errorf("labels = %v, want %v", draft.Labels, tt.wantLabels)
			}
		})
	}
}

// blockingChatBackend blocks every Execute until release is closed, signalling
// started once the first call is in flight.
type blockingChatBackend struct {
	mu      sync.Mutex
	calls   int
	started chan struct{}
	release chan struct{}
}

func newBlockingChatBackend() *blockingChatBackend {
	return &blockingChatBackend{started: make(chan struct{}, 8), release: make(chan struct{})}
}

func (b *blockingChatBackend) Name() string      { return "web-chat-blocking" }
func (b *blockingChatBackend) IsAvailable() bool { return true }

func (b *blockingChatBackend) Execute(_ context.Context, _ executor.ExecuteOptions) (*executor.BackendResult, error) {
	b.mu.Lock()
	b.calls++
	b.mu.Unlock()
	b.started <- struct{}{}
	select {
	case <-b.release:
	case <-time.After(2 * time.Second): // a missing lock lets the 2nd turn through
	}
	return &executor.BackendResult{Success: true, Output: "done", SessionID: "sess-1"}, nil
}

func (b *blockingChatBackend) callCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
}

const busyText = "A turn is already running for this conversation. Wait for it to finish."

// lockedMessenger serialises message recording so a concurrent turn and the
// test goroutine can both send.
type lockedMessenger struct {
	webChatMessenger
	mu sync.Mutex
}

func (m *lockedMessenger) SendText(ctx context.Context, c, t, s string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.webChatMessenger.SendText(ctx, c, t, s)
}

func (m *lockedMessenger) SendChunked(ctx context.Context, c, t, s, p string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.webChatMessenger.SendChunked(ctx, c, t, s, p)
}

func (m *lockedMessenger) snapshot() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.messages...)
}

func TestWebChat_TurnLockRejectsConcurrentTurn(t *testing.T) {
	b := newBlockingChatBackend()
	msgr := &lockedMessenger{}
	h := NewHandler(&HandlerConfig{Messenger: msgr, Runner: executor.NewRunnerWithBackend(b), ProjectPath: "/work/proj"})

	done := make(chan struct{})
	go func() {
		send(h, "web", "first question")
		close(done)
	}()
	<-b.started

	send(h, "web", "second question")
	if got := msgr.snapshot(); len(got) != 1 || got[0] != busyText {
		t.Fatalf("messages while busy = %q, want only the busy text", got)
	}
	if n := b.callCount(); n != 1 {
		t.Fatalf("backend calls = %d, want 1", n)
	}

	close(b.release)
	<-done

	send(h, "web", "third question")
	if n := b.callCount(); n != 2 {
		t.Errorf("backend calls after release = %d, want 2", n)
	}
}

func TestWebChat_TurnLockClearedAfterTurn(t *testing.T) {
	b := &webChatBackend{}
	h, _ := newWebChat(b, nil)
	send(h, "web", "first")
	send(h, "web", "second")
	if len(b.calls) != 2 {
		t.Fatalf("backend calls = %d, want 2 (lock must clear after a turn)", len(b.calls))
	}
	h.mu.Lock()
	busy := h.chatTurnBusy["web:conv-1"]
	h.mu.Unlock()
	if busy {
		t.Error("chatTurnBusy still set after the turn finished")
	}
}

func TestHandler_ActiveProjectReturnsInfo(t *testing.T) {
	h := NewHandler(&HandlerConfig{
		Messenger:   &webChatMessenger{},
		ProjectPath: "/work/alpha",
		Projects: stubProjects{list: []*ProjectInfo{
			{Name: "alpha", Path: "/work/alpha", Repo: "acme/alpha"},
			{Name: "beta", Path: "/work/beta"},
		}},
	})
	if p := h.ActiveProject("web:c1"); p == nil || p.Name != "alpha" || p.Repo != "acme/alpha" {
		t.Fatalf("default ActiveProject = %+v, want alpha", p)
	}
	if err := h.SetActiveProject("web:c1", "beta"); err != nil {
		t.Fatalf("SetActiveProject: %v", err)
	}
	if p := h.ActiveProject("web:c1"); p == nil || p.Name != "beta" {
		t.Errorf("ActiveProject after switch = %+v, want beta", p)
	}
	if p := NewHandler(&HandlerConfig{Messenger: &webChatMessenger{}}).ActiveProject("web:c1"); p != nil {
		t.Errorf("ActiveProject without a project source = %+v, want nil", p)
	}
}

type stubProjects struct{ list []*ProjectInfo }

func (s stubProjects) find(k string) *ProjectInfo {
	for _, p := range s.list {
		if p.Name == k || p.Path == k {
			return p
		}
	}
	return nil
}

func (s stubProjects) GetProjectByName(n string) *ProjectInfo    { return s.find(n) }
func (s stubProjects) GetProjectByPath(path string) *ProjectInfo { return s.find(path) }

func (s stubProjects) GetDefaultProject() *ProjectInfo { return s.list[0] }
func (s stubProjects) ListProjects() []*ProjectInfo    { return s.list }

const untrackedRefsBlock = "```pilot-issue\ntitle: \"fix(comms): cite paths\"\nlabels: [pilot]\nbody: |\n  ## Context\n  See `internal/comms/handler.go:10` and `.agent/DEVELOPMENT-README.md` for background.\n```"

func TestWebChat_IssueCardUntrackedRefsRewrittenToPlainText(t *testing.T) {
	h, msgr := newWebChat(&webChatBackend{outputs: []string{untrackedRefsBlock}}, &mockIssueCreator{})
	var gotDir string
	var gotPaths []string
	h.missingPathsOnBase = func(_ context.Context, dir string, paths []string) ([]string, error) {
		gotDir, gotPaths = dir, paths
		return []string{".agent/DEVELOPMENT-README.md"}, nil
	}
	send(h, "web", "file an issue")

	if gotDir != "/work/proj" || !reflect.DeepEqual(gotPaths, []string{"internal/comms/handler.go", ".agent/DEVELOPMENT-README.md"}) {
		t.Errorf("seam called with dir=%q paths=%q", gotDir, gotPaths)
	}
	if len(msgr.confirmIDs) != 1 {
		t.Fatalf("confirmations = %d, want the card still presented", len(msgr.confirmIDs))
	}
	h.mu.Lock()
	body := h.pendingIssueCards["web:conv-1"].Draft.Body
	h.mu.Unlock()
	if !strings.Contains(body, "`internal/comms/handler.go:10`") {
		t.Errorf("tracked ref lost its backticks: %q", body)
	}
	if strings.Contains(body, "`.agent/DEVELOPMENT-README.md`") || !strings.Contains(body, " .agent/DEVELOPMENT-README.md ") {
		t.Errorf("untracked ref not rewritten to plain text: %q", body)
	}
	want := "1 reference(s) not on the default branch were rewritten as plain text: .agent/DEVELOPMENT-README.md"
	if !strings.Contains(strings.Join(msgr.messages, "\n"), want) {
		t.Errorf("messages = %q, want one containing %q", msgr.messages, want)
	}
}

func TestWebChat_IssueCardProbeErrorFailsOpen(t *testing.T) {
	h, msgr := newWebChat(&webChatBackend{outputs: []string{untrackedRefsBlock}}, &mockIssueCreator{})
	h.missingPathsOnBase = func(context.Context, string, []string) ([]string, error) {
		return nil, errors.New("fetch failed")
	}
	send(h, "web", "file an issue")

	if len(msgr.confirmIDs) != 1 {
		t.Fatalf("confirmations = %d, want the card still presented", len(msgr.confirmIDs))
	}
	h.mu.Lock()
	body := h.pendingIssueCards["web:conv-1"].Draft.Body
	h.mu.Unlock()
	if !strings.Contains(body, "`.agent/DEVELOPMENT-README.md`") || !strings.Contains(body, "`internal/comms/handler.go:10`") {
		t.Errorf("body changed on probe error: %q", body)
	}
	for _, m := range msgr.messages {
		if strings.Contains(m, "rewritten as plain text") {
			t.Errorf("unexpected rewrite notice on probe error: %q", m)
		}
	}
}

func sendTo(h *Handler, conv, text string) {
	h.HandleMessage(context.Background(), &IncomingMessage{ContextID: "web:" + conv, Platform: "web", Text: text, SenderID: "u1"})
}

func newCappedChat(b *webChatBackend, cap int, clock *time.Time) (*Handler, *webChatMessenger) {
	msgr := &webChatMessenger{}
	h := NewHandler(&HandlerConfig{
		Messenger: msgr, Runner: executor.NewRunnerWithBackend(b), ProjectPath: "/work/proj",
		DailyTurnCap: cap, Now: func() time.Time { return *clock },
	})
	return h, msgr
}

func TestDailyTurnCap_RejectsThirdTurnAcrossConversations(t *testing.T) {
	clock := time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC)
	b := &webChatBackend{}
	h, msgr := newCappedChat(b, 2, &clock)
	before := ChatTurnsRejectedTotal()

	sendTo(h, "a", "first question")
	sendTo(h, "b", "second question")
	if len(b.calls) != 2 {
		t.Fatalf("backend calls = %d, want 2 before the cap", len(b.calls))
	}
	sendTo(h, "a", "third question")

	if len(b.calls) != 2 {
		t.Errorf("backend calls = %d, want 2: the third turn must not reach the backend", len(b.calls))
	}
	if got := msgr.last(); got != DailyChatLimitMessage {
		t.Errorf("last message = %q, want %q", got, DailyChatLimitMessage)
	}
	if got := ChatTurnsRejectedTotal() - before; got != 1 {
		t.Errorf("rejected counter delta = %d, want 1", got)
	}
}

func TestDailyTurnCap_ResetsAtUTCMidnight(t *testing.T) {
	clock := time.Date(2026, 10, 14, 23, 59, 0, 0, time.UTC)
	b := &webChatBackend{}
	h, msgr := newCappedChat(b, 2, &clock)

	sendTo(h, "a", "one")
	sendTo(h, "b", "two")
	sendTo(h, "a", "three") // rejected
	if len(b.calls) != 2 {
		t.Fatalf("backend calls = %d, want 2 before midnight", len(b.calls))
	}

	clock = time.Date(2026, 10, 15, 0, 0, 1, 0, time.UTC)
	sendTo(h, "b", "four")
	if len(b.calls) != 3 {
		t.Fatalf("backend calls = %d, want 3: the fourth turn must run after 00:00 UTC", len(b.calls))
	}
	if got := msgr.last(); got == DailyChatLimitMessage {
		t.Errorf("fourth turn answered with the limit text")
	}
}

func TestDailyTurnCap_ZeroIsUnlimited(t *testing.T) {
	clock := time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC)
	b := &webChatBackend{}
	h, _ := newCappedChat(b, 0, &clock)
	for i := 0; i < 5; i++ {
		sendTo(h, "a", "question")
	}
	if len(b.calls) != 5 {
		t.Errorf("backend calls = %d, want 5 with cap 0", len(b.calls))
	}
}

func TestDailyTurnCap_NonSessionMessagesNotCounted(t *testing.T) {
	clock := time.Date(2026, 10, 14, 9, 0, 0, 0, time.UTC)
	b := &webChatBackend{}
	h, msgr := newCappedChat(b, 1, &clock)

	// A slash command never starts a session, so it neither counts nor is blocked.
	sendTo(h, "a", "/help")
	sendTo(h, "a", "a real question")
	if len(b.calls) != 1 {
		t.Fatalf("backend calls = %d, want 1: /help must not consume the cap", len(b.calls))
	}
	sendTo(h, "a", "/help")
	for _, m := range msgr.messages[len(msgr.messages)-1:] {
		if m == DailyChatLimitMessage {
			t.Errorf("/help was blocked by the cap")
		}
	}
}
