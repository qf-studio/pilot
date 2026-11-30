package approval

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/memory"
)

// GH-6788: the Manager writes the pending-approval row before the send.

// callLog records the order of store and handler calls across test doubles.
type callLog struct {
	mu    sync.Mutex
	calls []string
}

func (l *callLog) add(call string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, call)
}

func (l *callLog) get() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.calls...)
}

// orderedStore is a PendingApprovalStore that records each call in log.
type orderedStore struct {
	log       *callLog
	insertErr error
	mu        sync.Mutex
	inserted  []*memory.PendingApproval
}

func (s *orderedStore) InsertPendingApproval(a *memory.PendingApproval) error {
	s.log.add("insert:" + a.ID)
	if s.insertErr != nil {
		return s.insertErr
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := *a
	s.inserted = append(s.inserted, &cp)
	return nil
}

func (s *orderedStore) DeletePendingApproval(id string) error {
	s.log.add("delete:" + id)
	return nil
}

func (s *orderedStore) LoadPendingApprovals() ([]*memory.PendingApproval, error) {
	return nil, nil
}

func (s *orderedStore) PrunePendingApprovals(time.Time, []string) (int64, error) {
	return 0, nil
}

func (s *orderedStore) PrunePendingApprovalsOutside(time.Time, []string) (int64, error) {
	return 0, nil
}

func (s *orderedStore) insertedRows() []*memory.PendingApproval {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*memory.PendingApproval(nil), s.inserted...)
}

// orderedHandler is a Handler that records its send in log and returns sendErr.
type orderedHandler struct {
	name    string
	log     *callLog
	sendErr error
}

func (h *orderedHandler) Name() string { return h.name }

func (h *orderedHandler) SendApprovalRequest(_ context.Context, req *Request) (<-chan *Response, error) {
	h.log.add("send:" + req.ID)
	if h.sendErr != nil {
		return nil, h.sendErr
	}
	return make(chan *Response, 1), nil
}

func (h *orderedHandler) CancelRequest(context.Context, string) error { return nil }

// sendWithRow mirrors Manager.SubmitApprovalRequest for handler tests: it
// writes the request's row, then sends through the handler.
func sendWithRow(ctx context.Context, store PendingApprovalStore, h Handler, req *Request) (<-chan *Response, error) {
	if err := store.InsertPendingApproval(pendingApprovalRow(req)); err != nil {
		return nil, err
	}
	return h.SendApprovalRequest(ctx, req)
}

func newPendingStoreManager(store PendingApprovalStore, h Handler) *Manager {
	config := DefaultConfig()
	config.Enabled = true
	config.PreMerge.Enabled = true
	config.PreMerge.Timeout = time.Hour
	m := NewManager(config).WithPendingStore(store)
	m.RegisterHandler(h)
	return m
}

func TestSubmitApprovalRequest_PersistsBeforeSend(t *testing.T) {
	log := &callLog{}
	store := &orderedStore{log: log}
	m := newPendingStoreManager(store, &orderedHandler{name: DefaultChannelName, log: log})

	createdAt := time.Now().Add(-time.Minute).Truncate(time.Second)
	req := &Request{
		ID:               "persist-first",
		TaskID:           "GH-6788",
		Stage:            StagePreMerge,
		Title:            "Merge PR",
		Description:      "the description",
		Metadata:         map[string]interface{}{"pr_number": 6788},
		Approvers:        []string{"U1", "U2"},
		PreferredChannel: DefaultChannelName,
		Project:          "/work/pilot",
		CreatedAt:        createdAt,
	}
	if _, err := m.SubmitApprovalRequest(context.Background(), req); err != nil {
		t.Fatalf("SubmitApprovalRequest: %v", err)
	}

	if got, want := log.get(), []string{"insert:persist-first", "send:persist-first"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("calls = %v, want %v", got, want)
	}
	rows := store.insertedRows()
	if len(rows) != 1 {
		t.Fatalf("inserted %d rows, want 1", len(rows))
	}
	want := &memory.PendingApproval{
		ID:               "persist-first",
		TaskID:           "GH-6788",
		Stage:            string(StagePreMerge),
		Title:            "Merge PR",
		Description:      "the description",
		Metadata:         map[string]interface{}{"pr_number": 6788},
		Approvers:        []string{"U1", "U2"},
		PreferredChannel: DefaultChannelName,
		Project:          "/work/pilot",
		CreatedAt:        createdAt,
		ExpiresAt:        req.ExpiresAt,
	}
	if req.ExpiresAt.IsZero() {
		t.Fatal("request ExpiresAt not set by SubmitApprovalRequest")
	}
	if !reflect.DeepEqual(rows[0], want) {
		t.Errorf("row = %+v, want %+v", rows[0], want)
	}
}

func TestSubmitApprovalRequest_SendFailureDeletesRow(t *testing.T) {
	log := &callLog{}
	store := &orderedStore{log: log}
	sendErr := errors.New("chat not found")
	m := newPendingStoreManager(store, &orderedHandler{name: DefaultChannelName, log: log, sendErr: sendErr})

	_, err := m.SubmitApprovalRequest(context.Background(), &Request{ID: "send-fails", Stage: StagePreMerge})
	if !errors.Is(err, sendErr) {
		t.Fatalf("err = %v, want wrapped %v", err, sendErr)
	}
	if got, want := log.get(), []string{"insert:send-fails", "send:send-fails", "delete:send-fails"}; !reflect.DeepEqual(got, want) {
		t.Errorf("calls = %v, want %v", got, want)
	}
	if got := m.GetPendingRequests(); len(got) != 0 {
		t.Errorf("pending requests = %d, want 0", len(got))
	}
}

func TestSubmitApprovalRequest_NoHandlerWritesNoRow(t *testing.T) {
	log := &callLog{}
	store := &orderedStore{log: log}
	// The only handler is not the default channel: a request without a
	// channel fails closed before any write.
	m := newPendingStoreManager(store, &orderedHandler{name: "slack", log: log})

	if _, err := m.SubmitApprovalRequest(context.Background(), &Request{ID: "no-handler", Stage: StagePreMerge}); err == nil {
		t.Fatal("expected an error for a stage with no handler")
	}
	if _, err := m.SubmitApprovalRequest(context.Background(), &Request{ID: "no-channel", Stage: StagePreMerge, PreferredChannel: "github"}); err == nil {
		t.Fatal("expected an error for an unregistered preferred channel")
	}
	if got := log.get(); len(got) != 0 {
		t.Errorf("calls = %v, want none", got)
	}
}

func TestSubmitApprovalRequest_ConsoleHandlerNoManagerInsert(t *testing.T) {
	log := &callLog{}
	store := &orderedStore{log: log}
	m := newPendingStoreManager(store, NewConsoleHandler().WithStore(store))

	req := &Request{ID: "console-1", Stage: StagePreMerge, PreferredChannel: consoleChannelName}
	if _, err := m.SubmitApprovalRequest(context.Background(), req); err != nil {
		t.Fatalf("SubmitApprovalRequest: %v", err)
	}
	if got, want := log.get(), []string{"insert:console-1"}; !reflect.DeepEqual(got, want) {
		t.Errorf("calls = %v, want %v (the console handler's own insert only)", got, want)
	}
}

func TestSubmitApprovalRequest_InsertErrorStillSends(t *testing.T) {
	log := &callLog{}
	store := &orderedStore{log: log, insertErr: errors.New("database is locked")}
	m := newPendingStoreManager(store, &orderedHandler{name: DefaultChannelName, log: log})

	id, err := m.SubmitApprovalRequest(context.Background(), &Request{ID: "insert-fails", Stage: StagePreMerge})
	if err != nil {
		t.Fatalf("SubmitApprovalRequest: %v", err)
	}
	if id != "insert-fails" {
		t.Errorf("id = %q, want insert-fails", id)
	}
	if got, want := log.get(), []string{"insert:insert-fails", "send:insert-fails"}; !reflect.DeepEqual(got, want) {
		t.Errorf("calls = %v, want %v", got, want)
	}
	if got := len(m.GetPendingRequests()); got != 1 {
		t.Errorf("pending requests = %d, want 1", got)
	}
}
