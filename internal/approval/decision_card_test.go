package approval

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/memory"
)

// cardSettle is how long a "no further update" check waits for a late one.
const cardSettle = 50 * time.Millisecond

// cardSlackClient is a SlackClient double safe for the update goroutine of
// NotifyDecision (GH-7295). When block is set, an update hangs until it closes.
type cardSlackClient struct {
	mu         sync.Mutex
	posts      int
	updates    []mockSlackUpdateCall
	ephemerals []mockSlackEphemeralToUserCall
	block      chan struct{}
	started    chan struct{}
}

func (c *cardSlackClient) PostInteractiveMessage(_ context.Context, _ *SlackInteractiveMessage) (*SlackPostMessageResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.posts++
	// Slack answers with the channel id, not with the name it was sent to.
	return &SlackPostMessageResponse{OK: true, TS: "1700000000.000100", Channel: "C0CARD"}, nil
}

func (c *cardSlackClient) UpdateInteractiveMessage(ctx context.Context, channel, ts string, blocks []interface{}, text string) error {
	if c.block != nil {
		close(c.started)
		select {
		case <-c.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.updates = append(c.updates, mockSlackUpdateCall{Channel: channel, TS: ts, Blocks: blocks, Text: text})
	return nil
}

func (c *cardSlackClient) PostEphemeral(_ context.Context, _, _ string) error { return nil }

func (c *cardSlackClient) PostEphemeralToUser(_ context.Context, channel, user, text string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ephemerals = append(c.ephemerals, mockSlackEphemeralToUserCall{Channel: channel, User: user, Text: text})
	return nil
}

func (c *cardSlackClient) getUpdates() []mockSlackUpdateCall {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]mockSlackUpdateCall(nil), c.updates...)
}

// card is the visible content of one update, as Slack gets it.
func (u mockSlackUpdateCall) card() string {
	var b strings.Builder
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(u.Blocks); err != nil {
		return err.Error()
	}
	return b.String()
}

// cardStateWriter is a PRStateWriter double with a fixed result.
type cardStateWriter struct{ err error }

func (w *cardStateWriter) SetApprovalDecision(context.Context, string, string, string) error {
	return w.err
}

// cardOrderHandler makes the order of NotifyDecision and the end of the waiter
// visible: NotifyDecision first gives a waiter that was already ended the time
// to call CancelRequest. In the correct order nothing calls it.
type cardOrderHandler struct {
	Handler
	notifier  DecisionNotifier
	cancelled chan struct{}
	once      sync.Once
}

func newCardOrderHandler(h Handler) *cardOrderHandler {
	return &cardOrderHandler{Handler: h, notifier: h.(DecisionNotifier), cancelled: make(chan struct{})}
}

func (h *cardOrderHandler) CancelRequest(ctx context.Context, requestID string) error {
	err := h.Handler.CancelRequest(ctx, requestID)
	h.once.Do(func() { close(h.cancelled) })
	return err
}

func (h *cardOrderHandler) NotifyDecision(requestID string, decision Decision, by string) {
	select {
	case <-h.cancelled:
	case <-time.After(100 * time.Millisecond):
	}
	h.notifier.NotifyDecision(requestID, decision, by)
}

func newCardStore(t *testing.T) *memory.Store {
	t.Helper()
	store, err := memory.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func cardRequest(id, channel string) *Request {
	return &Request{
		ID: id, TaskID: "GH-7295", Stage: StagePreMerge, Title: "Merge the PR",
		PreferredChannel: channel,
		CreatedAt:        time.Now(),
		ExpiresAt:        time.Now().Add(time.Hour),
	}
}

// restartedSlack sends req, then returns the handler and manager of a new
// process that share only the store and the Slack workspace with the old one.
func restartedSlack(t *testing.T, client *cardSlackClient, store *memory.Store, req *Request) (*SlackHandler, *Manager) {
	t.Helper()
	ctx := context.Background()
	if _, err := sendWithRow(ctx, store, NewSlackHandler(client, "#approvals").WithStore(store), req); err != nil {
		t.Fatalf("send: %v", err)
	}
	h, m := newSlackProcess(client, store)
	if err := h.Rehydrate(ctx); err != nil {
		t.Fatalf("Rehydrate: %v", err)
	}
	if client.posts != 1 {
		t.Fatalf("posted messages = %d, want 1: Rehydrate must not post", client.posts)
	}
	return h, m
}

func newSlackProcess(client SlackClient, store *memory.Store) (*SlackHandler, *Manager) {
	h := NewSlackHandler(client, "#approvals").WithStore(store)
	m := newPendingStoreManager(store, h).WithStateWriter(&cardStateWriter{})
	h.WithDecisionRecorder(m)
	return h, m
}

// oneSlackUpdate waits for the update of the card and fails on a second one,
// on a wrong message, and on a card without all of want.
func oneSlackUpdate(t *testing.T, client *cardSlackClient, want ...string) mockSlackUpdateCall {
	t.Helper()
	waitFor(t, "the update of the card", func() bool { return len(client.getUpdates()) > 0 })
	time.Sleep(cardSettle)
	updates := client.getUpdates()
	if len(updates) != 1 {
		t.Fatalf("card updates = %d, want exactly 1: %+v", len(updates), updates)
	}
	u := updates[0]
	if u.Channel != "C0CARD" || u.TS != "1700000000.000100" {
		t.Errorf("updated message = (%q, %q), want the sent card (C0CARD, 1700000000.000100)", u.Channel, u.TS)
	}
	for _, w := range want {
		if !strings.Contains(u.card(), w) {
			t.Errorf("card = %q, want it to contain %q", u.card(), w)
		}
	}
	return u
}

func TestSlackHandler_DecisionCard_RestartThenClick(t *testing.T) {
	client := &cardSlackClient{}
	req := cardRequest("card-click", "slack")
	h, _ := restartedSlack(t, client, newCardStore(t), req)

	if !h.HandleInteraction(context.Background(), "approve", "approve:"+req.ID, "U1", "alice", "", "") {
		t.Fatal("click not handled")
	}
	oneSlackUpdate(t, client, "APPROVED", "alice")
}

func TestSlackHandler_DecisionCard_RestartThenAPIDecision(t *testing.T) {
	client := &cardSlackClient{}
	store := newCardStore(t)
	req := cardRequest("card-api", "slack")
	_, m := restartedSlack(t, client, store, req)

	if err := m.RecordDecision(context.Background(), req.ID, DecisionApproved, "api-user"); err != nil {
		t.Fatalf("RecordDecision: %v", err)
	}
	u := oneSlackUpdate(t, client, "APPROVED", "api-user")
	if strings.Contains(u.card(), "CANCELLED") {
		t.Errorf("card = %q, must not say CANCELLED", u.card())
	}
	rows, err := store.LoadPendingApprovals()
	if err != nil {
		t.Fatalf("LoadPendingApprovals: %v", err)
	}
	if len(rows) != 0 {
		t.Errorf("pending rows after the decision = %d, want 0", len(rows))
	}
}

func TestSlackHandler_DecisionCard_RestartThenEnd(t *testing.T) {
	tests := []struct {
		name string
		end  func(*SlackHandler, *Request) error
		want string
	}{
		{"expiry", func(h *SlackHandler, req *Request) error {
			h.mu.Lock()
			h.pending[req.ID].Request.ExpiresAt = time.Now().Add(-time.Minute)
			h.mu.Unlock()
			_, err := h.PruneExpired(context.Background())
			return err
		}, "EXPIRED"},
		{"cancel", func(h *SlackHandler, req *Request) error {
			return h.CancelRequest(context.Background(), req.ID)
		}, "CANCELLED"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := &cardSlackClient{}
			req := cardRequest("card-end-"+tt.name, "slack")
			h, _ := restartedSlack(t, client, newCardStore(t), req)
			if err := tt.end(h, req); err != nil {
				t.Fatalf("%s: %v", tt.name, err)
			}
			oneSlackUpdate(t, client, tt.want)
		})
	}
}

// The waiting goroutine of SubmitApprovalRequest calls CancelRequest when it
// ends: the decision must be on the card first, and be the only update.
func TestSlackHandler_DecisionCard_APIDecisionUpdatesOnce(t *testing.T) {
	client := &cardSlackClient{}
	store := newCardStore(t)
	h := NewSlackHandler(client, "#approvals").WithStore(store)
	m := newPendingStoreManager(store, newCardOrderHandler(h)).WithStateWriter(&cardStateWriter{})

	id, err := m.SubmitApprovalRequest(context.Background(), cardRequest("card-once", "slack"))
	if err != nil {
		t.Fatalf("SubmitApprovalRequest: %v", err)
	}
	if err := m.RecordDecision(context.Background(), id, DecisionApproved, "api-user"); err != nil {
		t.Fatalf("RecordDecision: %v", err)
	}
	oneSlackUpdate(t, client, "APPROVED", "api-user")
}

func TestTelegramHandler_DecisionCard_APIDecisionUpdatesOnce(t *testing.T) {
	client := &mockTelegramClient{}
	h := NewTelegramHandler(client, "123", 0)
	m := newPendingStoreManager(newCardStore(t), newCardOrderHandler(h)).WithStateWriter(&cardStateWriter{})

	id, err := m.SubmitApprovalRequest(context.Background(), cardRequest("card-tg-once", "telegram"))
	if err != nil {
		t.Fatalf("SubmitApprovalRequest: %v", err)
	}
	if err := m.RecordDecision(context.Background(), id, DecisionApproved, "api-user"); err != nil {
		t.Fatalf("RecordDecision: %v", err)
	}
	waitFor(t, "the edit of the card", func() bool { return len(client.getEditedMessages()) > 0 })
	time.Sleep(cardSettle)
	edits := client.getEditedMessages()
	if len(edits) != 1 {
		t.Fatalf("card edits = %d, want exactly 1: %+v", len(edits), edits)
	}
	if edits[0].MessageID != 1 || !strings.Contains(edits[0].Text, "APPROVED") || !strings.Contains(edits[0].Text, "api-user") {
		t.Errorf("edit = %+v, want message 1 with APPROVED and api-user", edits[0])
	}
}

func TestTelegramHandler_DecisionCard_MergedFollowsAPIDecision(t *testing.T) {
	client := &mockTelegramClient{}
	h := NewTelegramHandler(client, "123", 0)
	m := newPendingStoreManager(newCardStore(t), h).WithStateWriter(&cardStateWriter{})
	ctx := context.Background()

	id, err := m.SubmitApprovalRequest(ctx, cardRequest("card-tg-merged", "telegram"))
	if err != nil {
		t.Fatalf("SubmitApprovalRequest: %v", err)
	}
	if err := m.RecordDecision(ctx, id, DecisionApproved, "api-user"); err != nil {
		t.Fatalf("RecordDecision: %v", err)
	}
	if err := h.NotifyMerged(ctx, id, "abc1234"); err != nil {
		t.Fatalf("NotifyMerged: %v", err)
	}
	sent := client.getSentMessages()
	if len(sent) != 2 || !strings.Contains(sent[1].Text, "Merged abc1234") {
		t.Fatalf("sent messages = %+v, want the request and the merge message", sent)
	}
}

func TestSlackHandler_DecisionCard_HangingUpdateDoesNotBlock(t *testing.T) {
	client := &cardSlackClient{block: make(chan struct{}), started: make(chan struct{})}
	req := cardRequest("card-hang", "slack")
	_, m := restartedSlack(t, client, newCardStore(t), req)

	done := make(chan error, 1)
	go func() { done <- m.RecordDecision(context.Background(), req.ID, DecisionApproved, "api-user") }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("RecordDecision: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("RecordDecision waits for the update of the card")
	}
	select {
	case <-client.started:
	case <-time.After(5 * time.Second):
		t.Fatal("the update of the card never started")
	}
	close(client.block)
	oneSlackUpdate(t, client, "APPROVED")
}

func TestSlackHandler_DecisionCard_ClickUpdatesOnce(t *testing.T) {
	client := &cardSlackClient{}
	h, m := newSlackProcess(client, newCardStore(t))

	id, err := m.SubmitApprovalRequest(context.Background(), cardRequest("card-click-once", "slack"))
	if err != nil {
		t.Fatalf("SubmitApprovalRequest: %v", err)
	}
	if !h.HandleInteraction(context.Background(), "reject", "reject:"+id, "U1", "alice", "", "") {
		t.Fatal("click not handled")
	}
	oneSlackUpdate(t, client, "REJECTED", "alice")
}

func TestSlackHandler_DecisionCard_WriterErrorKeepsRequest(t *testing.T) {
	client := &cardSlackClient{}
	store := newCardStore(t)
	h, m := newSlackProcess(client, store)
	writerErr := errors.New("disk full")
	m.WithStateWriter(&cardStateWriter{err: writerErr})

	id, err := m.SubmitApprovalRequest(context.Background(), cardRequest("card-writer", "slack"))
	if err != nil {
		t.Fatalf("SubmitApprovalRequest: %v", err)
	}
	if err := m.RecordDecision(context.Background(), id, DecisionApproved, "api-user"); !errors.Is(err, writerErr) {
		t.Fatalf("RecordDecision err = %v, want %v", err, writerErr)
	}
	time.Sleep(cardSettle)
	if updates := client.getUpdates(); len(updates) != 0 {
		t.Errorf("card updates = %+v, want none", updates)
	}
	h.mu.Lock()
	_, handlerPending := h.pending[id]
	h.mu.Unlock()
	m.mu.RLock()
	_, managerPending := m.pending[id]
	m.mu.RUnlock()
	if !handlerPending || !managerPending {
		t.Errorf("pending in handler = %v, in manager = %v, want both", handlerPending, managerPending)
	}
	m.Cancel(context.Background(), id)
}

func TestDecisionCard_ChangesRequested(t *testing.T) {
	slack := &cardSlackClient{}
	req := cardRequest("card-changes", "slack")
	_, m := restartedSlack(t, slack, newCardStore(t), req)
	if err := m.RecordDecision(context.Background(), req.ID, DecisionChangesRequested, "api-user"); err != nil {
		t.Fatalf("RecordDecision: %v", err)
	}
	oneSlackUpdate(t, slack, "CHANGES REQUESTED", "api-user")

	text := NewTelegramHandler(&mockTelegramClient{}, "123", 0).formatResponseMessage(req, DecisionChangesRequested, "api-user")
	if !strings.Contains(text, "CHANGES REQUESTED") || !strings.Contains(text, "api-user") {
		t.Errorf("Telegram text = %q, want CHANGES REQUESTED and api-user", text)
	}
}

func TestSlackHandler_DecisionCard_RowWithoutMessageID(t *testing.T) {
	client := &cardSlackClient{}
	store := newCardStore(t)
	req := cardRequest("card-old-row", "slack")
	if err := store.InsertPendingApproval(pendingApprovalRow(req)); err != nil {
		t.Fatalf("InsertPendingApproval: %v", err)
	}
	h, _ := newSlackProcess(client, store)
	log, buf := newCapturingLogger()
	h.log = log
	if err := h.Rehydrate(context.Background()); err != nil {
		t.Fatalf("Rehydrate: %v", err)
	}

	if !h.HandleInteraction(context.Background(), "approve", "approve:"+req.ID, "U1", "alice", "", "") {
		t.Fatal("click not handled")
	}
	if updates := client.getUpdates(); len(updates) != 0 {
		t.Errorf("card updates = %+v, want none", updates)
	}
	warned := false
	for _, line := range strings.Split(buf.String(), "\n") {
		if strings.Contains(line, "level=WARN") && strings.Contains(line, "request_id="+req.ID) {
			warned = true
		}
	}
	if !warned {
		t.Errorf("log = %q, want a warning with the request id", buf.String())
	}
	if len(client.ephemerals) != 1 {
		t.Fatalf("ephemeral messages = %+v, want 1", client.ephemerals)
	}
	e := client.ephemerals[0]
	if e.Channel != "#approvals" || e.User != "U1" || !strings.Contains(e.Text, "approved") || !strings.Contains(e.Text, "alice") {
		t.Errorf("ephemeral = %+v, want the result for U1 in #approvals", e)
	}
}

func TestSlackHandler_DecisionCard_EscapesDeciderAndTitle(t *testing.T) {
	client := &cardSlackClient{}
	req := cardRequest("card-escape", "slack")
	req.Title = "Fix a < b & c"
	_, m := restartedSlack(t, client, newCardStore(t), req)

	if err := m.RecordDecision(context.Background(), req.ID, DecisionApproved, "<!channel>"); err != nil {
		t.Fatalf("RecordDecision: %v", err)
	}
	u := oneSlackUpdate(t, client, "&lt;!channel&gt;", "Fix a &lt; b &amp; c")
	if !strings.Contains(u.Text, "&lt;!channel&gt;") {
		t.Errorf("fallback text = %q, want the escaped name", u.Text)
	}
	if strings.Contains(u.card()+u.Text, "<!channel>") {
		t.Errorf("card = %q, text = %q: the raw mention reached Slack", u.card(), u.Text)
	}
}
