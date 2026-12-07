package gateway

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/approval"
	"github.com/qf-studio/pilot/internal/autopilot"
	"github.com/qf-studio/pilot/internal/comms"
	"github.com/qf-studio/pilot/internal/memory"
	"github.com/qf-studio/pilot/internal/testutil"
	github "github.com/qf-studio/studio-sdk/sdk/integrations/github"
)

// --- fake DecisionRecorder for unit tests ---------------------------------

type fakeDecisionRecorder struct {
	calls []fakeDecisionCall
	err   error
}

type fakeDecisionCall struct {
	requestID string
	decision  approval.Decision
	by        string
}

func (f *fakeDecisionRecorder) RecordDecision(_ context.Context, requestID string, decision approval.Decision, by string) error {
	f.calls = append(f.calls, fakeDecisionCall{requestID: requestID, decision: decision, by: by})
	return f.err
}

// --- handleApprovals unit tests --------------------------------------------

func TestHandleApprovals_SeededStoreMatches(t *testing.T) {
	now := time.Now()
	store := &mockDashboardStore{
		pendingApprovals: []*memory.PendingApproval{
			{ID: "req-1", TaskID: "GH-1", CreatedAt: now, ExpiresAt: now.Add(time.Hour)},
		},
		execByApprovalReqID: map[string]*memory.Execution{
			"req-1": {ID: "exec-1", ProjectPath: "/tmp/proj-a", PRUrl: "https://github.com/org/repo/pull/42"},
		},
	}
	s := newTestServerWithDashboard(store)

	req := httpTestRequest(t, http.MethodGet, "/api/v1/approvals", nil)
	w := newTestResponseRecorder()
	s.handleApprovals(w, req)

	if w.status != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.status, w.body.String())
	}
	var got []approvalResponse
	if err := json.Unmarshal(w.body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v (body=%s)", err, w.body.String())
	}
	if len(got) != 1 {
		t.Fatalf("len(got) = %d, want 1", len(got))
	}
	entry := got[0]
	if entry.RequestID != "req-1" {
		t.Errorf("RequestID = %q, want req-1", entry.RequestID)
	}
	if entry.TaskID != "GH-1" {
		t.Errorf("TaskID = %q, want GH-1", entry.TaskID)
	}
	if entry.ExecutionID == nil || *entry.ExecutionID != "exec-1" {
		t.Errorf("ExecutionID = %v, want exec-1", entry.ExecutionID)
	}
	if entry.ProjectPath == nil || *entry.ProjectPath != "/tmp/proj-a" {
		t.Errorf("ProjectPath = %v, want /tmp/proj-a", entry.ProjectPath)
	}
	if entry.PRNumber == nil || *entry.PRNumber != 42 {
		t.Errorf("PRNumber = %v, want 42", entry.PRNumber)
	}
	if entry.PRUrl == nil || *entry.PRUrl != "https://github.com/org/repo/pull/42" {
		t.Errorf("PRUrl = %v, want the seeded PR URL", entry.PRUrl)
	}
}

func TestHandleApprovals_ExpiredExcluded(t *testing.T) {
	now := time.Now()
	store := &mockDashboardStore{
		pendingApprovals: []*memory.PendingApproval{
			{ID: "req-expired", TaskID: "GH-2", CreatedAt: now.Add(-2 * time.Hour), ExpiresAt: now.Add(-time.Hour)},
		},
	}
	s := newTestServerWithDashboard(store)

	req := httpTestRequest(t, http.MethodGet, "/api/v1/approvals", nil)
	w := newTestResponseRecorder()
	s.handleApprovals(w, req)

	var got []approvalResponse
	if err := json.Unmarshal(w.body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("len(got) = %d, want 0 (expired row should be excluded)", len(got))
	}
}

func TestHandleApprovals_ProjectScoped_ExcludesMismatch(t *testing.T) {
	now := time.Now()
	store := &mockDashboardStore{
		pendingApprovals: []*memory.PendingApproval{
			{ID: "req-a", TaskID: "GH-3", CreatedAt: now, ExpiresAt: now.Add(time.Hour)},
			{ID: "req-b", TaskID: "GH-4", CreatedAt: now, ExpiresAt: now.Add(time.Hour)},
		},
		execByApprovalReqID: map[string]*memory.Execution{
			"req-a": {ID: "exec-a", ProjectPath: "/tmp/proj-a"},
			"req-b": {ID: "exec-b", ProjectPath: "/tmp/proj-b"},
		},
	}
	s := newTestServerWithDashboard(store)
	s.dashboardProjectPath = "/tmp/proj-a"

	req := httpTestRequest(t, http.MethodGet, "/api/v1/approvals", nil)
	w := newTestResponseRecorder()
	s.handleApprovals(w, req)

	var got []approvalResponse
	if err := json.Unmarshal(w.body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got) != 1 || got[0].RequestID != "req-a" {
		t.Fatalf("got = %+v, want only req-a", got)
	}
}

func TestHandleApprovals_ProjectScoped_ExcludesUnjoinable(t *testing.T) {
	now := time.Now()
	store := &mockDashboardStore{
		pendingApprovals: []*memory.PendingApproval{
			{ID: "req-orphan", TaskID: "GH-5", CreatedAt: now, ExpiresAt: now.Add(time.Hour)},
		},
	}
	s := newTestServerWithDashboard(store)
	s.dashboardProjectPath = "/tmp/proj-a"

	req := httpTestRequest(t, http.MethodGet, "/api/v1/approvals", nil)
	w := newTestResponseRecorder()
	s.handleApprovals(w, req)

	var got []approvalResponse
	if err := json.Unmarshal(w.body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("len(got) = %d, want 0 (unjoinable row must be excluded under project scoping)", len(got))
	}
}

// TestHandleApprovals_ProjectScoped_UnjoinableRowIncludedViaProjectColumn is
// the GH-4773 regression test for the PR#4752 finding: a row with no
// execution linkage (join misses) must still be included under project
// scoping when its own `project` column matches the scope, instead of being
// dropped entirely.
func TestHandleApprovals_ProjectScoped_UnjoinableRowIncludedViaProjectColumn(t *testing.T) {
	now := time.Now()
	store := &mockDashboardStore{
		pendingApprovals: []*memory.PendingApproval{
			{ID: "req-attributed", TaskID: "GH-6", Project: "/tmp/proj-a", CreatedAt: now, ExpiresAt: now.Add(time.Hour)},
		},
	}
	s := newTestServerWithDashboard(store)
	s.dashboardProjectPath = "/tmp/proj-a"

	req := httpTestRequest(t, http.MethodGet, "/api/v1/approvals", nil)
	w := newTestResponseRecorder()
	s.handleApprovals(w, req)

	var got []approvalResponse
	if err := json.Unmarshal(w.body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got) != 1 || got[0].RequestID != "req-attributed" {
		t.Fatalf("got = %+v, want only req-attributed (included via project column)", got)
	}
	if got[0].Project == nil || *got[0].Project != "/tmp/proj-a" {
		t.Errorf("Project = %v, want /tmp/proj-a", got[0].Project)
	}
	if got[0].ExecutionID != nil {
		t.Errorf("ExecutionID = %v, want nil (no execution linkage)", got[0].ExecutionID)
	}
}

// TestHandleApprovals_ProjectScoped_ProjectColumnMismatchExcluded verifies a
// row whose own project column names a different project than the scope is
// still excluded, even with no execution linkage to contradict it.
func TestHandleApprovals_ProjectScoped_ProjectColumnMismatchExcluded(t *testing.T) {
	now := time.Now()
	store := &mockDashboardStore{
		pendingApprovals: []*memory.PendingApproval{
			{ID: "req-other", TaskID: "GH-7", Project: "/tmp/proj-b", CreatedAt: now, ExpiresAt: now.Add(time.Hour)},
		},
	}
	s := newTestServerWithDashboard(store)
	s.dashboardProjectPath = "/tmp/proj-a"

	req := httpTestRequest(t, http.MethodGet, "/api/v1/approvals", nil)
	w := newTestResponseRecorder()
	s.handleApprovals(w, req)

	var got []approvalResponse
	if err := json.Unmarshal(w.body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("len(got) = %d, want 0 (project column names a different project)", len(got))
	}
}

// TestHandleApprovals_UnscopedMode_EmitsProjectField verifies the GET
// response carries the new `project` JSON field (from approval_pending's own
// column) even when the gateway is not project-scoped.
func TestHandleApprovals_UnscopedMode_EmitsProjectField(t *testing.T) {
	now := time.Now()
	store := &mockDashboardStore{
		pendingApprovals: []*memory.PendingApproval{
			{ID: "req-1", TaskID: "GH-1", Project: "/tmp/proj-a", CreatedAt: now, ExpiresAt: now.Add(time.Hour)},
			{ID: "req-2", TaskID: "GH-2", CreatedAt: now, ExpiresAt: now.Add(time.Hour)}, // legacy, no project
		},
	}
	s := newTestServerWithDashboard(store)

	req := httpTestRequest(t, http.MethodGet, "/api/v1/approvals", nil)
	w := newTestResponseRecorder()
	s.handleApprovals(w, req)

	var got []approvalResponse
	if err := json.Unmarshal(w.body.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	byID := make(map[string]approvalResponse, len(got))
	for _, r := range got {
		byID[r.RequestID] = r
	}
	if p := byID["req-1"].Project; p == nil || *p != "/tmp/proj-a" {
		t.Errorf("req-1.Project = %v, want /tmp/proj-a", p)
	}
	if p := byID["req-2"].Project; p != nil {
		t.Errorf("req-2.Project = %v, want nil (legacy row)", p)
	}
}

func TestHandleApprovals_StoreNil_503(t *testing.T) {
	s := NewServer(&Config{Host: "127.0.0.1", Port: 0})

	req := httpTestRequest(t, http.MethodGet, "/api/v1/approvals", nil)
	w := newTestResponseRecorder()
	s.handleApprovals(w, req)

	if w.status != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", w.status)
	}
}

func TestHandleApprovals_LoadError_500(t *testing.T) {
	store := &mockDashboardStore{loadPendingApprovalsErr: errors.New("boom")}
	s := newTestServerWithDashboard(store)

	req := httpTestRequest(t, http.MethodGet, "/api/v1/approvals", nil)
	w := newTestResponseRecorder()
	s.handleApprovals(w, req)

	if w.status != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", w.status)
	}
}

// --- handleApprovalDecision unit tests --------------------------------------

func decisionServer(store *mockDashboardStore, recorder approval.DecisionRecorder) *Server {
	s := newTestServerWithDashboard(store)
	s.decisionRecorder = recorder
	return s
}

func TestHandleApprovalDecision_Success_Approve(t *testing.T) {
	now := time.Now()
	store := &mockDashboardStore{
		pendingApprovals: []*memory.PendingApproval{
			{ID: "req-1", TaskID: "GH-1", CreatedAt: now, ExpiresAt: now.Add(time.Hour)},
		},
	}
	rec := &fakeDecisionRecorder{}
	s := decisionServer(store, rec)

	body := bytes.NewBufferString(`{"decision":"approve","by":"alice"}`)
	req := httpTestRequestWithPathValue(t, http.MethodPost, "/api/v1/approvals/req-1/decision", body, "requestId", "req-1")
	w := newTestResponseRecorder()
	s.handleApprovalDecision(w, req)

	if w.status != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.status, w.body.String())
	}
	if len(rec.calls) != 1 {
		t.Fatalf("recorder calls = %d, want 1", len(rec.calls))
	}
	call := rec.calls[0]
	if call.requestID != "req-1" || call.decision != approval.DecisionApproved || call.by != "alice" {
		t.Errorf("unexpected recorder call: %+v", call)
	}
	if len(store.deletedApprovalIDs) != 1 || store.deletedApprovalIDs[0] != "req-1" {
		t.Errorf("DeletePendingApproval calls = %v, want [req-1]", store.deletedApprovalIDs)
	}

	var resp decisionResponseBody
	if err := json.Unmarshal(w.body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.RequestID != "req-1" || resp.Decision != "approve" || resp.By != "alice" {
		t.Errorf("unexpected response body: %+v", resp)
	}
}

func TestHandleApprovalDecision_Success_Reject(t *testing.T) {
	now := time.Now()
	store := &mockDashboardStore{
		pendingApprovals: []*memory.PendingApproval{
			{ID: "req-2", TaskID: "GH-2", CreatedAt: now, ExpiresAt: now.Add(time.Hour)},
		},
	}
	rec := &fakeDecisionRecorder{}
	s := decisionServer(store, rec)

	body := bytes.NewBufferString(`{"decision":"reject","by":"bob"}`)
	req := httpTestRequestWithPathValue(t, http.MethodPost, "/api/v1/approvals/req-2/decision", body, "requestId", "req-2")
	w := newTestResponseRecorder()
	s.handleApprovalDecision(w, req)

	if w.status != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.status, w.body.String())
	}
	if len(rec.calls) != 1 || rec.calls[0].decision != approval.DecisionRejected {
		t.Fatalf("unexpected recorder calls: %+v", rec.calls)
	}
}

func TestHandleApprovalDecision_InvalidDecisionValue_400(t *testing.T) {
	store := &mockDashboardStore{}
	rec := &fakeDecisionRecorder{}
	s := decisionServer(store, rec)

	body := bytes.NewBufferString(`{"decision":"maybe","by":"alice"}`)
	req := httpTestRequestWithPathValue(t, http.MethodPost, "/api/v1/approvals/req-1/decision", body, "requestId", "req-1")
	w := newTestResponseRecorder()
	s.handleApprovalDecision(w, req)

	if w.status != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", w.status)
	}
	if len(rec.calls) != 0 {
		t.Errorf("recorder should not be called on invalid decision, got %d calls", len(rec.calls))
	}
}

func TestHandleApprovalDecision_InvalidJSON_400(t *testing.T) {
	store := &mockDashboardStore{}
	rec := &fakeDecisionRecorder{}
	s := decisionServer(store, rec)

	body := bytes.NewBufferString(`not json`)
	req := httpTestRequestWithPathValue(t, http.MethodPost, "/api/v1/approvals/req-1/decision", body, "requestId", "req-1")
	w := newTestResponseRecorder()
	s.handleApprovalDecision(w, req)

	if w.status != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", w.status)
	}
}

func TestHandleApprovalDecision_MissingBy_400(t *testing.T) {
	store := &mockDashboardStore{}
	rec := &fakeDecisionRecorder{}
	s := decisionServer(store, rec)

	body := bytes.NewBufferString(`{"decision":"approve","by":""}`)
	req := httpTestRequestWithPathValue(t, http.MethodPost, "/api/v1/approvals/req-1/decision", body, "requestId", "req-1")
	w := newTestResponseRecorder()
	s.handleApprovalDecision(w, req)

	if w.status != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", w.status)
	}
}

func TestHandleApprovalDecision_UnknownRequestID_404(t *testing.T) {
	store := &mockDashboardStore{}
	rec := &fakeDecisionRecorder{}
	s := decisionServer(store, rec)

	body := bytes.NewBufferString(`{"decision":"approve","by":"alice"}`)
	req := httpTestRequestWithPathValue(t, http.MethodPost, "/api/v1/approvals/nonexistent/decision", body, "requestId", "nonexistent")
	w := newTestResponseRecorder()
	s.handleApprovalDecision(w, req)

	if w.status != http.StatusNotFound {
		t.Errorf("status = %d, want 404", w.status)
	}
	if len(rec.calls) != 0 {
		t.Errorf("recorder should not be called for unknown requestId, got %d calls", len(rec.calls))
	}
}

func TestHandleApprovalDecision_AlreadyDecided_409(t *testing.T) {
	// Not present in the pending list anymore, but the linked execution
	// already carries a recorded decision -- simulates a double-decide.
	store := &mockDashboardStore{
		execByApprovalReqID: map[string]*memory.Execution{
			"req-done": {ID: "exec-done", ApprovalDecision: "approved"},
		},
	}
	rec := &fakeDecisionRecorder{}
	s := decisionServer(store, rec)

	body := bytes.NewBufferString(`{"decision":"approve","by":"alice"}`)
	req := httpTestRequestWithPathValue(t, http.MethodPost, "/api/v1/approvals/req-done/decision", body, "requestId", "req-done")
	w := newTestResponseRecorder()
	s.handleApprovalDecision(w, req)

	if w.status != http.StatusConflict {
		t.Errorf("status = %d, want 409", w.status)
	}
	if len(rec.calls) != 0 {
		t.Errorf("recorder should not be called for already-decided requestId, got %d calls", len(rec.calls))
	}
}

func TestHandleApprovalDecision_RecorderNil_503(t *testing.T) {
	store := &mockDashboardStore{}
	s := decisionServer(store, nil)

	body := bytes.NewBufferString(`{"decision":"approve","by":"alice"}`)
	req := httpTestRequestWithPathValue(t, http.MethodPost, "/api/v1/approvals/req-1/decision", body, "requestId", "req-1")
	w := newTestResponseRecorder()
	s.handleApprovalDecision(w, req)

	if w.status != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", w.status)
	}
}

func TestHandleApprovalDecision_StoreNil_503(t *testing.T) {
	s := NewServer(&Config{Host: "127.0.0.1", Port: 0})
	s.decisionRecorder = &fakeDecisionRecorder{}

	body := bytes.NewBufferString(`{"decision":"approve","by":"alice"}`)
	req := httpTestRequestWithPathValue(t, http.MethodPost, "/api/v1/approvals/req-1/decision", body, "requestId", "req-1")
	w := newTestResponseRecorder()
	s.handleApprovalDecision(w, req)

	if w.status != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", w.status)
	}
}

func TestHandleApprovalDecision_RecordDecisionError_500(t *testing.T) {
	now := time.Now()
	store := &mockDashboardStore{
		pendingApprovals: []*memory.PendingApproval{
			{ID: "req-err", TaskID: "GH-9", CreatedAt: now, ExpiresAt: now.Add(time.Hour)},
		},
	}
	rec := &fakeDecisionRecorder{err: errors.New("boom")}
	s := decisionServer(store, rec)

	body := bytes.NewBufferString(`{"decision":"approve","by":"alice"}`)
	req := httpTestRequestWithPathValue(t, http.MethodPost, "/api/v1/approvals/req-err/decision", body, "requestId", "req-err")
	w := newTestResponseRecorder()
	s.handleApprovalDecision(w, req)

	if w.status != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", w.status)
	}
	// Cleanup must not run if the recorder itself failed.
	if len(store.deletedApprovalIDs) != 0 {
		t.Errorf("DeletePendingApproval should not run after a RecordDecision error, got %v", store.deletedApprovalIDs)
	}
}

// TestHandleApprovalDecision_RaceLoss_409 simulates the loser of a decision
// race: the request is still listed pending (findPendingApproval succeeds),
// but by the time RecordDecision runs, Store.SetApprovalDecision's atomic
// guard has already rejected the write because another decider won first.
// The handler must surface 409 (not the previous last-writer-wins 200) and
// still clean up the now-stale pending row (GH-4757 acceptance criterion 1).
func TestHandleApprovalDecision_RaceLoss_409(t *testing.T) {
	now := time.Now()
	store := &mockDashboardStore{
		pendingApprovals: []*memory.PendingApproval{
			{ID: "req-race", TaskID: "GH-10", CreatedAt: now, ExpiresAt: now.Add(time.Hour)},
		},
	}
	rec := &fakeDecisionRecorder{err: memory.ErrApprovalAlreadyDecided}
	s := decisionServer(store, rec)

	body := bytes.NewBufferString(`{"decision":"approve","by":"alice"}`)
	req := httpTestRequestWithPathValue(t, http.MethodPost, "/api/v1/approvals/req-race/decision", body, "requestId", "req-race")
	w := newTestResponseRecorder()
	s.handleApprovalDecision(w, req)

	if w.status != http.StatusConflict {
		t.Errorf("status = %d, want 409 (body=%s)", w.status, w.body.String())
	}
	if len(store.deletedApprovalIDs) != 1 || store.deletedApprovalIDs[0] != "req-race" {
		t.Errorf("DeletePendingApproval calls = %v, want [req-race] (stale pending row must still be cleaned up)", store.deletedApprovalIDs)
	}
}

// TestHandleApprovalDecision_UnlinkedRequest_ResolvesInsteadOf500 covers the
// second integrity gap: a pending row with no execution linkage (
// SetApprovalRequestID never ran) makes Store.SetApprovalDecision return
// sql.ErrNoRows. The handler must align with Telegram/Slack channel
// semantics — warn-log and still resolve the request — instead of the
// previous 500 that left the row undecidable forever over HTTP
// (GH-4757 acceptance criterion 2).
func TestHandleApprovalDecision_UnlinkedRequest_ResolvesInsteadOf500(t *testing.T) {
	now := time.Now()
	store := &mockDashboardStore{
		pendingApprovals: []*memory.PendingApproval{
			{ID: "req-unlinked", TaskID: "GH-11", CreatedAt: now, ExpiresAt: now.Add(time.Hour)},
		},
		// No execByApprovalReqID entry for "req-unlinked" — mirrors GET
		// listing it with executionId: null.
	}
	rec := &fakeDecisionRecorder{err: sql.ErrNoRows}
	s := decisionServer(store, rec)

	body := bytes.NewBufferString(`{"decision":"reject","by":"bob"}`)
	req := httpTestRequestWithPathValue(t, http.MethodPost, "/api/v1/approvals/req-unlinked/decision", body, "requestId", "req-unlinked")
	w := newTestResponseRecorder()
	s.handleApprovalDecision(w, req)

	if w.status != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.status, w.body.String())
	}
	if len(store.deletedApprovalIDs) != 1 || store.deletedApprovalIDs[0] != "req-unlinked" {
		t.Errorf("DeletePendingApproval calls = %v, want [req-unlinked]", store.deletedApprovalIDs)
	}
	var resp decisionResponseBody
	if err := json.Unmarshal(w.body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.RequestID != "req-unlinked" || resp.Decision != "reject" || resp.By != "bob" {
		t.Errorf("unexpected response body: %+v", resp)
	}
}

// --- composed / integration test: real store + real manager + real mux ----

func TestApprovalsAPI_Composed(t *testing.T) {
	store, err := memory.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("memory.NewStore: %v", err)
	}
	defer func() { _ = store.Close() }()

	mgr := approval.NewManager(approval.DefaultConfig()).WithStateWriter(store)

	const execID = "exec-composed-1"
	const reqID = "req-composed-1"
	if err := store.SaveExecution(&memory.Execution{
		ID:                execID,
		TaskID:            "GH-4748",
		ProjectPath:       "/tmp/composed-proj",
		Status:            "running",
		ApprovalRequestID: reqID,
	}); err != nil {
		t.Fatalf("SaveExecution: %v", err)
	}
	if err := store.InsertPendingApproval(&memory.PendingApproval{
		ID:        reqID,
		TaskID:    "GH-4748",
		Stage:     "pre_merge",
		Title:     "Composed test approval",
		ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatalf("InsertPendingApproval: %v", err)
	}

	config := &Config{Host: "127.0.0.1", Port: 19094}
	authConfig := &AuthConfig{Type: AuthTypeAPIToken, Token: "composed-secret"}
	server := NewServerWithAuth(config, authConfig)
	server.SetDashboardStore(store)
	server.SetDecisionRecorder(mgr)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	go func() { _ = server.Start(ctx) }()
	time.Sleep(100 * time.Millisecond)

	client := &http.Client{Timeout: 5 * time.Second}
	baseURL := "http://127.0.0.1:19094"

	// 1. Auth rejected without a bearer token, on both endpoints.
	getReq, _ := http.NewRequest(http.MethodGet, baseURL+"/api/v1/approvals", nil)
	getResp, err := client.Do(getReq)
	if err != nil {
		t.Fatalf("GET (no auth): %v", err)
	}
	_ = getResp.Body.Close()
	if getResp.StatusCode != http.StatusUnauthorized {
		t.Errorf("GET no-auth status = %d, want 401", getResp.StatusCode)
	}

	postReq, _ := http.NewRequest(http.MethodPost, baseURL+"/api/v1/approvals/"+reqID+"/decision",
		bytes.NewBufferString(`{"decision":"approve","by":"alice"}`))
	postResp, err := client.Do(postReq)
	if err != nil {
		t.Fatalf("POST (no auth): %v", err)
	}
	_ = postResp.Body.Close()
	if postResp.StatusCode != http.StatusUnauthorized {
		t.Errorf("POST no-auth status = %d, want 401", postResp.StatusCode)
	}

	// 2. GET with a valid token returns the seeded pending entry.
	getReq2, _ := http.NewRequest(http.MethodGet, baseURL+"/api/v1/approvals", nil)
	getReq2.Header.Set("Authorization", "Bearer composed-secret")
	getResp2, err := client.Do(getReq2)
	if err != nil {
		t.Fatalf("GET (auth): %v", err)
	}
	defer func() { _ = getResp2.Body.Close() }()
	if getResp2.StatusCode != http.StatusOK {
		t.Fatalf("GET auth status = %d, want 200", getResp2.StatusCode)
	}
	var listed []approvalResponse
	if err := json.NewDecoder(getResp2.Body).Decode(&listed); err != nil {
		t.Fatalf("decode GET body: %v", err)
	}
	if len(listed) != 1 || listed[0].RequestID != reqID {
		t.Fatalf("listed = %+v, want single entry with RequestID %q", listed, reqID)
	}
	if listed[0].ExecutionID == nil || *listed[0].ExecutionID != execID {
		t.Errorf("listed[0].ExecutionID = %v, want %q", listed[0].ExecutionID, execID)
	}

	// 3. POST with a valid token records a decision, persisting identically
	// to a channel decision (assert approval_decision/_at/_by columns).
	postReq2, _ := http.NewRequest(http.MethodPost, baseURL+"/api/v1/approvals/"+reqID+"/decision",
		bytes.NewBufferString(`{"decision":"approve","by":"alice"}`))
	postReq2.Header.Set("Authorization", "Bearer composed-secret")
	postReq2.Header.Set("Content-Type", "application/json")
	postResp2, err := client.Do(postReq2)
	if err != nil {
		t.Fatalf("POST (auth): %v", err)
	}
	_ = postResp2.Body.Close()
	if postResp2.StatusCode != http.StatusOK {
		t.Fatalf("POST auth status = %d, want 200", postResp2.StatusCode)
	}

	exec, err := store.GetExecution(execID)
	if err != nil {
		t.Fatalf("GetExecution after decision: %v", err)
	}
	if exec.ApprovalDecision != "approved" {
		t.Errorf("ApprovalDecision = %q, want approved", exec.ApprovalDecision)
	}
	if exec.ApprovalDecisionBy != "alice" {
		t.Errorf("ApprovalDecisionBy = %q, want alice", exec.ApprovalDecisionBy)
	}
	if exec.ApprovalDecisionAt == nil {
		t.Error("ApprovalDecisionAt should be set after the decision")
	}

	// 4. Double-decide on the same requestId returns 404 or 409.
	postReq3, _ := http.NewRequest(http.MethodPost, baseURL+"/api/v1/approvals/"+reqID+"/decision",
		bytes.NewBufferString(`{"decision":"approve","by":"alice"}`))
	postReq3.Header.Set("Authorization", "Bearer composed-secret")
	postReq3.Header.Set("Content-Type", "application/json")
	postResp3, err := client.Do(postReq3)
	if err != nil {
		t.Fatalf("POST (double-decide): %v", err)
	}
	_ = postResp3.Body.Close()
	if postResp3.StatusCode != http.StatusNotFound && postResp3.StatusCode != http.StatusConflict {
		t.Errorf("double-decide status = %d, want 404 or 409", postResp3.StatusCode)
	}
}

// --- small test helpers ------------------------------------------------

// newTestResponseRecorder avoids importing net/http/httptest just for a
// minimal ResponseWriter; kept local so this file has no new dependencies
// beyond what the rest of the package already uses.
type testResponseRecorder struct {
	status int
	body   *bytes.Buffer
	header http.Header
}

func newTestResponseRecorder() *testResponseRecorder {
	return &testResponseRecorder{status: http.StatusOK, body: &bytes.Buffer{}, header: http.Header{}}
}

func (r *testResponseRecorder) Header() http.Header { return r.header }
func (r *testResponseRecorder) Write(b []byte) (int, error) {
	return r.body.Write(b)
}
func (r *testResponseRecorder) WriteHeader(statusCode int) { r.status = statusCode }

func httpTestRequest(t *testing.T, method, target string, body *bytes.Buffer) *http.Request {
	t.Helper()
	var b *bytes.Buffer
	if body == nil {
		b = &bytes.Buffer{}
	} else {
		b = body
	}
	req, err := http.NewRequest(method, target, b)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	return req
}

func httpTestRequestWithPathValue(t *testing.T, method, target string, body *bytes.Buffer, key, value string) *http.Request {
	t.Helper()
	req := httpTestRequest(t, method, target, body)
	req.SetPathValue(key, value)
	return req
}

// --- GH-5858: kind / mode / reason / title wire contract -------------------

var updateApprovalsFixture = flag.Bool("update-approvals-fixture", false,
	"rewrite testdata/approvals_wire_contract.json from the handler output")

const approvalsFixturePath = "testdata/approvals_wire_contract.json"

// approvalsContractStore seeds one merge approval (the metadata shape the
// autopilot controller submits), one executor decision with a multi-line
// reason, and one legacy row that predates the fields.
func approvalsContractStore() *mockDashboardStore {
	created := time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC)
	expires := time.Now().Add(time.Hour)
	return &mockDashboardStore{
		pendingApprovals: []*memory.PendingApproval{
			{
				ID: "pr-42-1", TaskID: "GH-100", CreatedAt: created, ExpiresAt: expires,
				Metadata: map[string]interface{}{
					"pr_url":                         "https://github.com/org/repo/pull/42",
					"pr_title":                       "feat: add widget",
					"pr_number":                      float64(42),
					approval.MetaKind:                approval.KindPRApproval,
					approval.MetaMode:                "prod",
					approval.MetaTaskTitle:           "feat: add widget",
					approval.MetaEscalationReason:    "live smoke not verified",
					approval.MetaFailClosedOnTimeout: true,
				},
			},
			{
				ID: "dec-1", TaskID: "GH-101", CreatedAt: created.Add(time.Minute), ExpiresAt: expires,
				Metadata: map[string]interface{}{
					approval.MetaKind:             approval.KindDecision,
					approval.MetaMode:             "prod",
					approval.MetaTaskTitle:        "drop legacy column",
					approval.MetaEscalationReason: "destructive action: migration drops a column\nsecond line is detail",
				},
			},
			{
				ID: "legacy-1", TaskID: "GH-102", CreatedAt: created.Add(2 * time.Minute), ExpiresAt: expires,
			},
		},
		execByApprovalReqID: map[string]*memory.Execution{
			"pr-42-1": {ID: "exec-42", ProjectPath: "/tmp/proj-a", PRUrl: "https://github.com/org/repo/pull/42"},
		},
	}
}

func getApprovalsBody(t *testing.T, store *mockDashboardStore) []byte {
	t.Helper()
	s := newTestServerWithDashboard(store)
	w := newTestResponseRecorder()
	s.handleApprovals(w, httpTestRequest(t, http.MethodGet, "/api/v1/approvals", nil))
	if w.status != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.status, w.body.String())
	}
	return w.body.Bytes()
}

func TestHandleApprovals_KindModeReasonTitle_ExactJSON(t *testing.T) {
	body := getApprovalsBody(t, approvalsContractStore())

	want := `[` +
		`{"requestId":"pr-42-1","executionId":"exec-42","taskId":"GH-100","projectPath":"/tmp/proj-a","project":null,` +
		`"prNumber":42,"prUrl":"https://github.com/org/repo/pull/42","requestedAt":"2026-10-26T09:00:00Z",` +
		`"kind":"pr_approval","mode":"prod","reason":"live smoke not verified","title":"feat: add widget"},` +
		`{"requestId":"dec-1","executionId":null,"taskId":"GH-101","projectPath":null,"project":null,` +
		`"prNumber":null,"prUrl":null,"requestedAt":"2026-10-26T09:01:00Z",` +
		`"kind":"decision","mode":"prod","reason":"destructive action: migration drops a column","title":"drop legacy column"},` +
		// Legacy row: absent metadata = pr_approval with null mode/reason/title.
		`{"requestId":"legacy-1","executionId":null,"taskId":"GH-102","projectPath":null,"project":null,` +
		`"prNumber":null,"prUrl":null,"requestedAt":"2026-10-26T09:02:00Z",` +
		`"kind":"pr_approval","mode":null,"reason":null,"title":null}` +
		`]`
	if got := strings.TrimSpace(string(body)); got != want {
		t.Errorf("approvals JSON mismatch\n got: %s\nwant: %s", got, want)
	}
}

// TestHandleApprovals_WireContractFixture compares the handler output with the
// fixture the console decodes in its internal/approvals client tests. The
// fixture is generated from this handler, never hand-edited:
//
//	go test ./internal/gateway -run TestHandleApprovals_WireContractFixture -update-approvals-fixture
func TestHandleApprovals_WireContractFixture(t *testing.T) {
	body := getApprovalsBody(t, approvalsContractStore())
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, body, "", "  "); err != nil {
		t.Fatalf("indent: %v", err)
	}
	pretty.WriteByte('\n')

	if *updateApprovalsFixture {
		if err := os.MkdirAll(filepath.Dir(approvalsFixturePath), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(approvalsFixturePath, pretty.Bytes(), 0o644); err != nil {
			t.Fatalf("write fixture: %v", err)
		}
	}
	want, err := os.ReadFile(approvalsFixturePath)
	if err != nil {
		t.Fatalf("read fixture (regenerate with -update-approvals-fixture): %v", err)
	}
	if !bytes.Equal(pretty.Bytes(), want) {
		t.Errorf("fixture out of date (regenerate with -update-approvals-fixture)\n got: %s\nwant: %s", pretty.Bytes(), want)
	}
}

// --- GH-6290: requests stored by the console approval handler ---------------

// consoleApprovalFixture is a real store + manager + ConsoleHandler behind the
// approval routes: the request is stored the way a hosted tenant's controller
// stores it, with nothing delivered anywhere else.
type consoleApprovalFixture struct {
	server *Server
	store  *memory.Store
	ks     *memory.KnowledgeStore
	mgr    *approval.Manager
}

const consoleFixtureProject = "/work/console-proj"

func newConsoleApprovalFixture(t *testing.T) *consoleApprovalFixture {
	t.Helper()
	store, err := memory.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("memory.NewStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	ks := memory.NewKnowledgeStore(store.DB())
	if err := ks.InitSchema(); err != nil {
		t.Fatalf("InitSchema: %v", err)
	}

	cfg := approval.DefaultConfig()
	cfg.Enabled = true
	cfg.PreMerge.Enabled = true
	cfg.PreMerge.Timeout = time.Hour
	mgr := approval.NewManager(cfg).WithStateWriter(store)
	mgr.RegisterHandler(approval.NewConsoleHandler().WithStore(store))

	s := NewServer(&Config{Host: "127.0.0.1", Port: 9090})
	s.SetDashboardStore(store)
	s.SetDecisionRecorder(mgr)
	s.SetLearningStore(ks, fakeProjects{list: []*comms.ProjectInfo{{Name: "console-proj", Path: consoleFixtureProject}}})
	return &consoleApprovalFixture{server: s, store: store, ks: ks, mgr: mgr}
}

// submit stores one pre_merge request through the console channel, linked to
// an execution row so a decision persists.
func (f *consoleApprovalFixture) submit(t *testing.T, reqID string) {
	t.Helper()
	if err := f.store.SaveExecution(&memory.Execution{
		ID:                "exec-" + reqID,
		TaskID:            "GH-" + reqID,
		ProjectPath:       consoleFixtureProject,
		Status:            "running",
		ApprovalRequestID: reqID,
	}); err != nil {
		t.Fatalf("SaveExecution: %v", err)
	}
	if _, err := f.mgr.SubmitApprovalRequest(context.Background(), &approval.Request{
		ID:               reqID,
		TaskID:           "GH-" + reqID,
		Stage:            approval.StagePreMerge,
		Title:            "Merge PR " + reqID,
		PreferredChannel: "console",
		Project:          consoleFixtureProject,
		CreatedAt:        time.Now(),
	}); err != nil {
		t.Fatalf("SubmitApprovalRequest: %v", err)
	}
}

func (f *consoleApprovalFixture) decide(t *testing.T, reqID, body string) *testResponseRecorder {
	t.Helper()
	req := httpTestRequestWithPathValue(t, http.MethodPost, "/api/v1/approvals/"+reqID+"/decision",
		bytes.NewBufferString(body), "requestId", reqID)
	w := newTestResponseRecorder()
	f.server.handleApprovalDecision(w, req)
	return w
}

func (f *consoleApprovalFixture) listed(t *testing.T) []approvalResponse {
	t.Helper()
	w := newTestResponseRecorder()
	f.server.handleApprovals(w, httpTestRequest(t, http.MethodGet, "/api/v1/approvals", nil))
	if w.status != http.StatusOK {
		t.Fatalf("GET status = %d, want 200 (body=%s)", w.status, w.body.String())
	}
	var out []approvalResponse
	if err := json.Unmarshal(w.body.Bytes(), &out); err != nil {
		t.Fatalf("decode GET body: %v", err)
	}
	return out
}

func TestConsoleApproval_ListedAndApproved_SecondDecision409(t *testing.T) {
	f := newConsoleApprovalFixture(t)
	f.submit(t, "req-console-1")

	got := f.listed(t)
	if len(got) != 1 || got[0].RequestID != "req-console-1" || got[0].TaskID != "GH-req-console-1" {
		t.Fatalf("listed = %+v, want the console request", got)
	}

	if w := f.decide(t, "req-console-1", `{"decision":"approve","by":"alice"}`); w.status != http.StatusOK {
		t.Fatalf("approve status = %d, want 200 (body=%s)", w.status, w.body.String())
	}
	exec, err := f.store.GetExecution("exec-req-console-1")
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	if exec.ApprovalDecision != "approved" || exec.ApprovalDecisionBy != "alice" {
		t.Errorf("decision = %q by %q, want approved by alice", exec.ApprovalDecision, exec.ApprovalDecisionBy)
	}
	if got := f.listed(t); len(got) != 0 {
		t.Errorf("listed after decision = %+v, want none", got)
	}

	if w := f.decide(t, "req-console-1", `{"decision":"reject","by":"bob"}`); w.status != http.StatusConflict {
		t.Errorf("second decision status = %d, want 409 (body=%s)", w.status, w.body.String())
	}
	exec, _ = f.store.GetExecution("exec-req-console-1")
	if exec.ApprovalDecision != "approved" {
		t.Errorf("decision flipped to %q by the second POST, want approved", exec.ApprovalDecision)
	}
}

func TestConsoleApproval_RejectWithReasonWritesLearning(t *testing.T) {
	f := newConsoleApprovalFixture(t)
	f.submit(t, "req-console-2")

	if w := f.decide(t, "req-console-2", `{"decision":"reject","by":"bob","reason":"use the existing helper"}`); w.status != http.StatusOK {
		t.Fatalf("reject status = %d, want 200 (body=%s)", w.status, w.body.String())
	}
	exec, err := f.store.GetExecution("exec-req-console-2")
	if err != nil {
		t.Fatalf("GetExecution: %v", err)
	}
	if exec.ApprovalDecision != "rejected" || exec.ApprovalDecisionBy != "bob" {
		t.Errorf("decision = %q by %q, want rejected by bob", exec.ApprovalDecision, exec.ApprovalDecisionBy)
	}

	learnings, err := f.ks.QueryBySource(memory.MemoryTypeLearning, memory.SourceConsoleReview, "console-proj", 10)
	if err != nil {
		t.Fatalf("QueryBySource: %v", err)
	}
	if len(learnings) != 1 {
		t.Fatalf("learnings = %d, want 1", len(learnings))
	}
	m := learnings[0]
	if !containsTag(m.Tags, "review_reject") || !strings.HasSuffix(m.Content, "\nuse the existing helper") {
		t.Errorf("learning tags=%v content=%q, want a review_reject carrying the reason", m.Tags, m.Content)
	}

	if w := f.decide(t, "req-console-2", `{"decision":"reject","by":"bob","reason":"use the existing helper"}`); w.status != http.StatusConflict {
		t.Errorf("second decision status = %d, want 409", w.status)
	}
}

// newReasonRoutingFixture is the console fixture with the Manager's state writer
// swapped for a MultiControllerStateWriter over a real autopilot Controller that
// tracks one PR awaiting approval — so a POSTed decision travels the whole route
// (handler → Manager → writer → Controller → PRState).
func newReasonRoutingFixture(t *testing.T, reqID string) (*consoleApprovalFixture, *autopilot.Controller) {
	t.Helper()
	f := newConsoleApprovalFixture(t)
	f.submit(t, reqID)

	stateStore, err := autopilot.NewStateStore(f.store.DB())
	if err != nil {
		t.Fatalf("NewStateStore: %v", err)
	}
	if err := stateStore.SavePRState("owner/repo", &autopilot.PRState{
		PRNumber:          91,
		IssueNumber:       90,
		Stage:             autopilot.StageAwaitApproval,
		ApprovalRequestID: reqID,
		CreatedAt:         time.Now(),
	}); err != nil {
		t.Fatalf("SavePRState: %v", err)
	}
	ghClient := github.NewClientWithBaseURL(testutil.FakeGitHubToken, "http://127.0.0.1:1")
	c := autopilot.NewController(autopilot.DefaultConfig(), ghClient, f.mgr, "owner", "repo")
	c.SetStateStore(stateStore)
	if _, err := c.RestoreState(); err != nil {
		t.Fatalf("RestoreState: %v", err)
	}
	f.mgr.WithStateWriter(autopilot.NewMultiControllerStateWriter(c))
	return f, c
}

// mutation pin: gateway routing of the reject reason (ReasonedDecisionRecorder branch in handleApprovalDecision, Manager.RecordDecisionWithReason, MultiControllerStateWriter.SetApprovalDecisionWithReason) -> this test fails
func TestHandleApprovalDecision_RejectReasonReachesPRState(t *testing.T) {
	f, c := newReasonRoutingFixture(t, "req-reason-1")

	w := f.decide(t, "req-reason-1", `{"decision":"reject","by":"bob","reason":"touches the billing path"}`)
	if w.status != http.StatusOK {
		t.Fatalf("reject status = %d, want 200 (body=%s)", w.status, w.body.String())
	}
	pr, ok := c.GetPRState(91)
	if !ok {
		t.Fatal("PR 91 is not tracked by the controller")
	}
	if pr.ApprovalDecision != "rejected" || pr.ApprovalDecisionBy != "bob" {
		t.Errorf("decision = %q by %q, want rejected by bob", pr.ApprovalDecision, pr.ApprovalDecisionBy)
	}
	if pr.ApprovalDecisionReason != "touches the billing path" {
		t.Errorf("ApprovalDecisionReason = %q, want the reason from the POST body", pr.ApprovalDecisionReason)
	}
}

// --- request_changes (GH-6926) ---------------------------------------------

// fakeReasonedRecorder is fakeDecisionRecorder plus the reasoned entry point
// the handler needs for request_changes.
type fakeReasonedRecorder struct {
	fakeDecisionRecorder
	reasons []string
}

func (f *fakeReasonedRecorder) RecordDecisionWithReason(ctx context.Context, requestID string, decision approval.Decision, by string, reason string) error {
	f.reasons = append(f.reasons, reason)
	return f.RecordDecision(ctx, requestID, decision, by)
}

func pendingStore(reqID string, meta map[string]interface{}) *mockDashboardStore {
	now := time.Now()
	return &mockDashboardStore{
		pendingApprovals: []*memory.PendingApproval{
			{ID: reqID, TaskID: "GH-" + reqID, CreatedAt: now, ExpiresAt: now.Add(time.Hour), Metadata: meta},
		},
	}
}

func postDecision(t *testing.T, s *Server, reqID string, body []byte) *testResponseRecorder {
	t.Helper()
	req := httpTestRequestWithPathValue(t, http.MethodPost, "/api/v1/approvals/"+reqID+"/decision",
		bytes.NewBuffer(body), "requestId", reqID)
	w := newTestResponseRecorder()
	s.handleApprovalDecision(w, req)
	return w
}

func decisionJSON(t *testing.T, decision, by, reason string) []byte {
	t.Helper()
	b, err := json.Marshal(decisionRequestBody{Decision: decision, By: by, Reason: reason})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return b
}

func TestHandleApprovalDecision_RequestChanges_RecordsReasonAndDeletesPending(t *testing.T) {
	store := pendingStore("req-rc", nil)
	rec := &fakeReasonedRecorder{}
	s := decisionServer(store, rec)

	w := postDecision(t, s, "req-rc", decisionJSON(t, "request_changes", "alice", "  rename the flag to --dry-run  "))
	if w.status != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.status, w.body.String())
	}
	if len(rec.calls) != 1 || rec.calls[0].decision != approval.DecisionChangesRequested || rec.calls[0].by != "alice" {
		t.Fatalf("recorder calls = %+v, want one changes_requested by alice", rec.calls)
	}
	if len(rec.reasons) != 1 || rec.reasons[0] != "rename the flag to --dry-run" {
		t.Errorf("reasons = %q, want the trimmed reason through RecordDecisionWithReason", rec.reasons)
	}
	if len(store.deletedApprovalIDs) != 1 || store.deletedApprovalIDs[0] != "req-rc" {
		t.Errorf("DeletePendingApproval calls = %v, want [req-rc]", store.deletedApprovalIDs)
	}
	var resp decisionResponseBody
	if err := json.Unmarshal(w.body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.Decision != "request_changes" || resp.By != "alice" || resp.RequestID != "req-rc" {
		t.Errorf("response = %+v, want request_changes echoed", resp)
	}
}

func TestHandleApprovalDecision_ReasonLimits(t *testing.T) {
	tests := []struct {
		name     string
		decision string
		reason   string
		want     int
	}{
		{"request_changes without reason", "request_changes", "", http.StatusBadRequest},
		{"request_changes with blank reason", "request_changes", "   \n\t ", http.StatusBadRequest},
		{"request_changes 8000 bytes", "request_changes", strings.Repeat("a", 8000), http.StatusOK},
		{"request_changes 8192 bytes", "request_changes", strings.Repeat("a", 8192), http.StatusOK},
		{"request_changes 8193 bytes", "request_changes", strings.Repeat("a", 8193), http.StatusBadRequest},
		{"approve 2049 bytes", "approve", strings.Repeat("a", 2049), http.StatusBadRequest},
		{"reject 2049 bytes", "reject", strings.Repeat("a", 2049), http.StatusBadRequest},
		{"reject 2048 bytes", "reject", strings.Repeat("a", 2048), http.StatusOK},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := pendingStore("req-len", nil)
			rec := &fakeReasonedRecorder{}
			s := decisionServer(store, rec)

			w := postDecision(t, s, "req-len", decisionJSON(t, tt.decision, "alice", tt.reason))
			if w.status != tt.want {
				t.Fatalf("status = %d, want %d (body=%s)", w.status, tt.want, w.body.String())
			}
			if tt.want != http.StatusOK && len(rec.calls) != 0 {
				t.Errorf("recorder called on a refused body: %+v", rec.calls)
			}
		})
	}
}

func TestHandleApprovalDecision_UnknownDecisionNamesThreeValues(t *testing.T) {
	s := decisionServer(pendingStore("req-x", nil), &fakeReasonedRecorder{})
	w := postDecision(t, s, "req-x", decisionJSON(t, "maybe", "alice", ""))
	if w.status != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.status)
	}
	for _, v := range []string{`"approve"`, `"reject"`, `"request_changes"`} {
		if !strings.Contains(w.body.String(), v) {
			t.Errorf("400 text %q does not name %s", w.body.String(), v)
		}
	}
}

func TestHandleApprovalDecision_RequestChanges_DecisionKind400(t *testing.T) {
	store := pendingStore("req-kind", map[string]interface{}{approval.MetaKind: approval.KindDecision})
	rec := &fakeReasonedRecorder{}
	s := decisionServer(store, rec)

	w := postDecision(t, s, "req-kind", decisionJSON(t, "request_changes", "alice", "do it differently"))
	if w.status != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (body=%s)", w.status, w.body.String())
	}
	if len(rec.calls) != 0 || len(store.deletedApprovalIDs) != 0 {
		t.Errorf("calls=%+v deleted=%v, want nothing recorded or deleted", rec.calls, store.deletedApprovalIDs)
	}
}

func TestHandleApprovalDecision_RequestChanges_RecorderWithoutReason503(t *testing.T) {
	store := pendingStore("req-plain", nil)
	rec := &fakeDecisionRecorder{}
	s := decisionServer(store, rec)

	w := postDecision(t, s, "req-plain", decisionJSON(t, "request_changes", "alice", "add a test"))
	if w.status != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 (body=%s)", w.status, w.body.String())
	}
	if len(rec.calls) != 0 || len(store.deletedApprovalIDs) != 0 {
		t.Errorf("calls=%+v deleted=%v, want nothing recorded or deleted", rec.calls, store.deletedApprovalIDs)
	}
}

func TestHandleApprovalDecision_RequestChanges_Conflicts(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		wantCode string
	}{
		{"iteration limit", fmt.Errorf("record decision: %w", approval.ErrChangesLimitReached), "changes_limit_reached"},
		{"no execution row", fmt.Errorf("record decision: %w", sql.ErrNoRows), "changes_not_possible"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := pendingStore("req-409", nil)
			rec := &fakeReasonedRecorder{fakeDecisionRecorder: fakeDecisionRecorder{err: tt.err}}
			s := decisionServer(store, rec)

			w := postDecision(t, s, "req-409", decisionJSON(t, "request_changes", "alice", "split the migration"))
			if w.status != http.StatusConflict {
				t.Fatalf("status = %d, want 409 (body=%s)", w.status, w.body.String())
			}
			var body decisionErrorBody
			if err := json.Unmarshal(w.body.Bytes(), &body); err != nil {
				t.Fatalf("409 body is not JSON: %v (%s)", err, w.body.String())
			}
			if body.Code != tt.wantCode || body.Message == "" {
				t.Errorf("409 body = %+v, want code %s with a message", body, tt.wantCode)
			}
			if len(store.deletedApprovalIDs) != 0 {
				t.Errorf("DeletePendingApproval calls = %v, want none: the request stays pending", store.deletedApprovalIDs)
			}
		})
	}
}

// The whole route (handler → Manager → MultiControllerStateWriter →
// Controller): the text lands on the PR state, the pending row goes, and no
// learning is written from it.
func TestHandleApprovalDecision_RequestChangesReachesPRStateWithoutLearning(t *testing.T) {
	f, c := newReasonRoutingFixture(t, "req-rc-route")
	pr, ok := c.GetPRState(91)
	if !ok {
		t.Fatal("PR 91 is not tracked by the controller")
	}
	pr.BranchName = "pilot/GH-90"

	w := f.decide(t, "req-rc-route", `{"decision":"request_changes","by":"bob","reason":"keep the old flag as an alias"}`)
	if w.status != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", w.status, w.body.String())
	}
	if pr.ApprovalDecision != string(approval.DecisionChangesRequested) || pr.ApprovalDecisionBy != "bob" ||
		pr.ApprovalDecisionReason != "keep the old flag as an alias" {
		t.Errorf("PR state = %q/%q/%q, want changes_requested/bob/the text",
			pr.ApprovalDecision, pr.ApprovalDecisionBy, pr.ApprovalDecisionReason)
	}
	if got := f.listed(t); len(got) != 0 {
		t.Errorf("listed after decision = %+v, want none", got)
	}
	learnings, err := f.ks.QueryBySource(memory.MemoryTypeLearning, memory.SourceConsoleReview, "console-proj", 10)
	if err != nil {
		t.Fatalf("QueryBySource: %v", err)
	}
	if len(learnings) != 0 {
		t.Errorf("learnings = %d, want none from a request_changes text", len(learnings))
	}
}

// A request that no controller tracks cannot take a fix run: 409
// changes_not_possible, and the request stays listed.
func TestHandleApprovalDecision_RequestChangesUntrackedPR409(t *testing.T) {
	f, _ := newReasonRoutingFixture(t, "req-rc-tracked")
	f.submit(t, "req-rc-untracked")

	w := f.decide(t, "req-rc-untracked", `{"decision":"request_changes","by":"bob","reason":"anything"}`)
	if w.status != http.StatusConflict || !strings.Contains(w.body.String(), "changes_not_possible") {
		t.Fatalf("status = %d body=%s, want 409 changes_not_possible", w.status, w.body.String())
	}
	listed := false
	for _, a := range f.listed(t) {
		if a.RequestID == "req-rc-untracked" {
			listed = true
		}
	}
	if !listed {
		t.Error("untracked request is no longer pending after the refused request_changes")
	}
}

// --- GH-6933: the first ticket of a chain of fix issues ---------------------

func TestHandleApprovals_FixChainRootFields(t *testing.T) {
	created := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	expires := time.Now().Add(time.Hour)
	store := &mockDashboardStore{
		pendingApprovals: []*memory.PendingApproval{
			{
				ID: "pr-43-1", TaskID: "GH-20", CreatedAt: created, ExpiresAt: expires,
				Metadata: map[string]interface{}{
					approval.MetaKind:       approval.KindPRApproval,
					approval.MetaTaskTitle:  "fix(review): address review feedback on PR #42",
					approval.MetaRootTaskID: "GH-12",
					approval.MetaIteration:  1,
				},
			},
			{
				// The shape after a restart: the store decodes the number as float64.
				ID: "pr-44-1", TaskID: "GH-30", CreatedAt: created.Add(time.Minute), ExpiresAt: expires,
				Metadata: map[string]interface{}{
					approval.MetaRootTaskID: "GH-12",
					approval.MetaIteration:  float64(2),
				},
			},
			{
				ID: "pr-45-1", TaskID: "GH-12", CreatedAt: created.Add(2 * time.Minute), ExpiresAt: expires,
				Metadata: map[string]interface{}{
					approval.MetaKind:      approval.KindPRApproval,
					approval.MetaTaskTitle: "feat: widget",
				},
			},
		},
	}
	body := string(getApprovalsBody(t, store))

	want := `[` +
		`{"requestId":"pr-43-1","executionId":null,"taskId":"GH-20","projectPath":null,"project":null,` +
		`"prNumber":null,"prUrl":null,"requestedAt":"2026-12-07T09:00:00Z",` +
		`"kind":"pr_approval","mode":null,"reason":null,"title":"fix(review): address review feedback on PR #42",` +
		`"rootTaskId":"GH-12","iteration":1},` +
		`{"requestId":"pr-44-1","executionId":null,"taskId":"GH-30","projectPath":null,"project":null,` +
		`"prNumber":null,"prUrl":null,"requestedAt":"2026-12-07T09:01:00Z",` +
		`"kind":"pr_approval","mode":null,"reason":null,"title":null,` +
		`"rootTaskId":"GH-12","iteration":2},` +
		`{"requestId":"pr-45-1","executionId":null,"taskId":"GH-12","projectPath":null,"project":null,` +
		`"prNumber":null,"prUrl":null,"requestedAt":"2026-12-07T09:02:00Z",` +
		`"kind":"pr_approval","mode":null,"reason":null,"title":"feat: widget"}` +
		`]`
	if got := strings.TrimSpace(body); got != want {
		t.Errorf("approvals JSON mismatch\n got: %s\nwant: %s", got, want)
	}
}

func TestHandleApprovals_NoChainMetadata_NoKeys(t *testing.T) {
	body := string(getApprovalsBody(t, approvalsContractStore()))
	for _, key := range []string{`"rootTaskId"`, `"iteration"`} {
		if strings.Contains(body, key) {
			t.Errorf("raw body has %s for rows without chain metadata:\n%s", key, body)
		}
	}
}

func TestMetaPositiveInt(t *testing.T) {
	tests := []struct {
		name string
		v    interface{}
		want int
	}{
		{"int", 3, 3},
		{"whole float64", float64(3), 3},
		{"fraction", 1.5, 0},
		{"zero", float64(0), 0},
		{"negative", float64(-2), 0},
		{"negative int", -2, 0},
		{"string", "3", 0},
		{"nil", nil, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			meta := map[string]interface{}{approval.MetaIteration: tt.v}
			if got := metaPositiveInt(meta, approval.MetaIteration); got != tt.want {
				t.Errorf("metaPositiveInt(%v) = %d, want %d", tt.v, got, tt.want)
			}
		})
	}
}

// TestHandleApprovals_FixChainRoot_IterationNotWholeOmitted: a stored
// iteration that is no whole number above zero is left out, the root stays.
func TestHandleApprovals_FixChainRoot_IterationNotWholeOmitted(t *testing.T) {
	body := string(getApprovalsBody(t, pendingStore("pr-46-1", map[string]interface{}{
		approval.MetaRootTaskID: "GH-12",
		approval.MetaIteration:  1.5,
	})))
	if !strings.Contains(body, `"rootTaskId":"GH-12"`) {
		t.Errorf("raw body lacks rootTaskId:\n%s", body)
	}
	if strings.Contains(body, `"iteration"`) {
		t.Errorf("raw body has iteration for a value that is no whole number:\n%s", body)
	}
}

// TestConsoleApproval_FixChainRootSurvivesStore submits a request with the
// metadata the controller writes (an int iteration) through a real store and
// lists it: the store round trip turns the number into a float64, and the
// answer carries the same values.
func TestConsoleApproval_FixChainRootSurvivesStore(t *testing.T) {
	f := newConsoleApprovalFixture(t)
	if _, err := f.mgr.SubmitApprovalRequest(context.Background(), &approval.Request{
		ID:               "req-chain-1",
		TaskID:           "GH-20",
		Stage:            approval.StagePreMerge,
		Title:            "Merge PR 43",
		PreferredChannel: "console",
		Project:          consoleFixtureProject,
		CreatedAt:        time.Now(),
		Metadata: map[string]interface{}{
			approval.MetaRootTaskID: "GH-12",
			approval.MetaIteration:  3,
		},
	}); err != nil {
		t.Fatalf("SubmitApprovalRequest: %v", err)
	}
	rows, err := f.store.LoadPendingApprovals()
	if err != nil || len(rows) != 1 {
		t.Fatalf("LoadPendingApprovals = %d rows, err %v", len(rows), err)
	}
	if _, ok := rows[0].Metadata[approval.MetaIteration].(float64); !ok {
		t.Fatalf("stored iteration is %T, want float64 (the shape after a restart)", rows[0].Metadata[approval.MetaIteration])
	}

	w := newTestResponseRecorder()
	f.server.handleApprovals(w, httpTestRequest(t, http.MethodGet, "/api/v1/approvals", nil))
	body := w.body.String()
	if !strings.Contains(body, `"rootTaskId":"GH-12","iteration":3`) {
		t.Errorf("raw body lacks the chain fields:\n%s", body)
	}
}
