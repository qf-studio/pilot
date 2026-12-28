package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/approval"
	"github.com/qf-studio/pilot/internal/memory"
	"github.com/qf-studio/pilot/internal/testutil"
	github "github.com/qf-studio/studio-sdk/sdk/integrations/github"
)

// cardRecordingSlackClient records the content of every card update.
type cardRecordingSlackClient struct {
	fakeRestartSlackClient
	mu    sync.Mutex
	cards []string
}

func (c *cardRecordingSlackClient) UpdateInteractiveMessage(_ context.Context, _, ts string, blocks []interface{}, _ string) error {
	raw, err := json.Marshal(blocks)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cards = append(c.cards, ts+" "+string(raw))
	return nil
}

func (c *cardRecordingSlackClient) getCards() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.cards...)
}

// TestResetApprovalForReescalation_DecisionCard_CancelsRestoredRequest: after a
// restart the manager does not hold the request, only the handler does. A
// re-escalation must still withdraw it, refuse a late decision on it, and leave
// the new request open for one (GH-7295).
func TestResetApprovalForReescalation_DecisionCard_CancelsRestoredRequest(t *testing.T) {
	store, err := memory.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("memory.NewStore: %v", err)
	}
	defer func() { _ = store.Close() }()
	stateStore, err := NewStateStore(store.DB())
	if err != nil {
		t.Fatalf("NewStateStore: %v", err)
	}
	if err := store.SaveExecution(&memory.Execution{
		ID: "exec-gh7295", TaskID: "GH-7295", ProjectPath: "/tmp/gh7295-proj",
		Status: "running", CreatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("SaveExecution: %v", err)
	}

	cfg := DefaultConfig()
	cfg.ApprovalSource = ApprovalSourceSlack
	approvalCfg := &approval.Config{
		Enabled:        true,
		DefaultTimeout: time.Hour,
		DefaultAction:  approval.DecisionRejected,
		PreMerge: &approval.StageConfig{
			Enabled: true, Timeout: time.Hour, DefaultAction: approval.DecisionRejected,
		},
	}
	client := &cardRecordingSlackClient{}
	ctx := context.Background()

	newProcess := func() (*Controller, *approval.Manager, *approval.SlackHandler) {
		mgr := approval.NewManager(approvalCfg).WithPendingStore(store)
		h := approval.NewSlackHandler(client, "#approvals").WithStore(store)
		h.WithDecisionRecorder(mgr)
		mgr.RegisterHandler(h)
		c := NewController(cfg, github.NewClient(testutil.FakeGitHubToken), mgr, "owner", "repo")
		c.SetMemoryStore(store)
		c.SetStateStore(stateStore)
		mgr.WithStateWriter(c)
		return c, mgr, h
	}

	c1, _, _ := newProcess()
	c1.mu.Lock()
	c1.activePRs[42] = &PRState{
		PRNumber: 42, PRURL: "https://github.com/owner/repo/pull/42", PRTitle: "fix: a card",
		IssueNumber: 7295, Stage: StageAwaitApproval, CreatedAt: time.Now(),
	}
	c1.mu.Unlock()
	if err := c1.ProcessPR(ctx, 42, nil); err != nil {
		t.Fatalf("tick before the restart: %v", err)
	}

	c2, mgr2, h2 := newProcess()
	if err := h2.Rehydrate(ctx); err != nil {
		t.Fatalf("Rehydrate: %v", err)
	}
	if _, err := c2.RestoreState(); err != nil {
		t.Fatalf("RestoreState: %v", err)
	}
	c2.mu.RLock()
	pr := c2.activePRs[42]
	c2.mu.RUnlock()
	if pr == nil || pr.ApprovalRequestID == "" {
		t.Fatalf("restored PR = %+v, want one with a request", pr)
	}
	oldID := pr.ApprovalRequestID

	c2.resetApprovalForReescalation(ctx, pr)

	cards := client.getCards()
	if len(cards) != 1 || !strings.HasPrefix(cards[0], "1234.5678 ") || !strings.Contains(cards[0], "CANCELLED") {
		t.Fatalf("cards = %q, want one update of 1234.5678 with CANCELLED", cards)
	}
	if err := mgr2.RecordDecision(ctx, oldID, approval.DecisionApproved, "late"); !errors.Is(err, approval.ErrRequestCancelled) {
		t.Fatalf("decision on the old id: err = %v, want ErrRequestCancelled", err)
	}

	if err := c2.ProcessPR(ctx, 42, nil); err != nil {
		t.Fatalf("tick after the re-escalation: %v", err)
	}
	got, ok := c2.GetPRState(42)
	if !ok || got.ApprovalRequestID == "" || got.ApprovalRequestID == oldID {
		t.Fatalf("PR after the re-escalation = %+v, want a new request", got)
	}
	if err := mgr2.RecordDecision(ctx, got.ApprovalRequestID, approval.DecisionApproved, "alice"); err != nil {
		t.Fatalf("decision on the new request: %v", err)
	}
	if got, _ = c2.GetPRState(42); got.ApprovalDecision != string(approval.DecisionApproved) {
		t.Fatalf("decision of the PR = %q, want approved", got.ApprovalDecision)
	}
}
