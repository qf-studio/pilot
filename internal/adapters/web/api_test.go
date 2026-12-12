package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/qf-studio/pilot/internal/comms"
)

func newTestAPI() (*API, *WebMessenger) {
	m := NewMessenger()
	h := comms.NewHandler(&comms.HandlerConfig{
		Messenger:    m,
		TaskIDPrefix: "WEB",
	})
	return NewAPI(h, m), m
}

func TestAPI_Dispatch_MissingConversationID(t *testing.T) {
	api, _ := newTestAPI()
	_, err := api.Dispatch(context.Background(), DispatchRequest{Text: "hi"})
	if !errors.Is(err, ErrMissingConversationID) {
		t.Fatalf("err = %v, want ErrMissingConversationID", err)
	}
}

func TestAPI_Dispatch_MissingText(t *testing.T) {
	api, _ := newTestAPI()
	_, err := api.Dispatch(context.Background(), DispatchRequest{ConversationID: "c1"})
	if !errors.Is(err, ErrMissingText) {
		t.Fatalf("err = %v, want ErrMissingText", err)
	}
}

func TestAPI_Dispatch_CallbackMissingFields(t *testing.T) {
	api, _ := newTestAPI()
	_, err := api.Dispatch(context.Background(), DispatchRequest{ConversationID: "c1", IsCallback: true})
	if !errors.Is(err, ErrMissingCallbackFields) {
		t.Fatalf("err = %v, want ErrMissingCallbackFields", err)
	}
}

func TestAPI_Dispatch_RejectsApprovalCallback(t *testing.T) {
	api, _ := newTestAPI()

	cases := []DispatchRequest{
		{ConversationID: "c1", IsCallback: true, CallbackID: "cb1", ActionID: "approve"},
		{ConversationID: "c1", IsCallback: true, CallbackID: "cb1", ActionID: "reject"},
		{ConversationID: "c1", IsCallback: true, CallbackID: "approve:req-123", ActionID: "click"},
		{ConversationID: "c1", IsCallback: true, CallbackID: "reject:req-123", ActionID: "click"},
	}
	for _, req := range cases {
		_, err := api.Dispatch(context.Background(), req)
		if !errors.Is(err, ErrApprovalCallback) {
			t.Errorf("req=%+v err = %v, want ErrApprovalCallback", req, err)
		}
	}
}

func TestAPI_Dispatch_ValidTextMessage_ReturnsAcceptTimeSeq(t *testing.T) {
	api, m := newTestAPI()
	ctx := context.Background()

	// Seed one prior event so the accept-time seq is non-zero.
	if err := m.SendText(ctx, "web:c1", "", "prior"); err != nil {
		t.Fatalf("seed SendText error: %v", err)
	}

	seq, err := api.Dispatch(ctx, DispatchRequest{ConversationID: "c1", Text: "hello", Sender: "operator"})
	if err != nil {
		t.Fatalf("Dispatch error: %v", err)
	}
	if seq != 1 {
		t.Fatalf("accept-time seq = %d, want 1 (only the seeded event existed at accept time)", seq)
	}

	// HandleMessage runs on a goroutine — wait for it to land an event
	// (a greeting reply to "hello") before asserting.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		events, _ := m.Events("web:c1", seq)
		if len(events) > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no new event landed after dispatch")
}

func TestAPI_Dispatch_UsesGivenContextNotCancelledOne(t *testing.T) {
	api, m := newTestAPI()

	// requestCtx simulates the inbound HTTP request's own context — a real
	// gateway handler must NOT pass this to Dispatch (see
	// internal/gateway/chat.go's handleChatMessages, which stashes the
	// long-lived daemon context precisely to avoid this). It is genuinely
	// cancelled here (GH-4843 D4: previously this test never cancelled
	// anything, so the "not cancelled one" behavior it claims to cover was
	// never actually exercised).
	requestCtx, cancelRequest := context.WithCancel(context.Background())
	cancelRequest()
	if requestCtx.Err() == nil {
		t.Fatal("test setup bug: requestCtx should already be cancelled")
	}

	// daemonCtx is what a correctly-wired caller actually passes to
	// Dispatch — long-lived and never cancelled by the request lifecycle.
	daemonCtx := context.Background()
	seq, err := api.Dispatch(daemonCtx, DispatchRequest{ConversationID: "c1", Text: "hello"})
	if err != nil {
		t.Fatalf("Dispatch error: %v", err)
	}
	if seq != 0 {
		t.Fatalf("seq = %d, want 0", seq)
	}

	// Dispatch completing (the goroutine landing its event) despite
	// requestCtx already being cancelled proves Dispatch uses only the
	// context explicitly given to it, not some other context the caller
	// happens to also hold.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		events, _ := m.Events("web:c1", 0)
		if len(events) > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("no event landed — dispatch appears to have been affected by the cancelled request context")
}

func TestAPI_Events_UnknownConversationIsEmptyNotError(t *testing.T) {
	api, _ := newTestAPI()
	events, latestSeq := api.Events("nope", 0)
	if len(events) != 0 {
		t.Fatalf("got %d events, want 0", len(events))
	}
	if events == nil {
		t.Error("events = nil, want non-nil empty slice (GH-4843 D3)")
	}
	if latestSeq != 0 {
		t.Errorf("latestSeq = %d, want 0", latestSeq)
	}
}

func TestAPI_Events_UsesConversationIDPrefix(t *testing.T) {
	api, m := newTestAPI()
	ctx := context.Background()

	// Write directly on the prefixed contextID, as comms.Handler would.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_ = m.SendText(ctx, "web:c1", "", "hi")
	}()
	wg.Wait()

	events, latestSeq := api.Events("c1", 0)
	if len(events) != 1 || events[0].Text != "hi" {
		t.Fatalf("events = %+v", events)
	}
	if latestSeq != 1 {
		t.Errorf("latestSeq = %d, want 1", latestSeq)
	}
}

// TestAPI_Events_LatestSeqDetectsReset exercises the GH-4843 D2 reset-
// detection contract end to end through API.Events: after a daemon restart
// (simulated here by a fresh WebMessenger with no buffer for the
// conversation), a client polling with a stale `after` cursor greater than
// the server's latestSeq gets an unambiguous signal — latestSeq (0) is less
// than its own cursor — telling it to reset to after=0, entirely from the
// response body.
func TestAPI_Events_LatestSeqDetectsReset(t *testing.T) {
	api, _ := newTestAPI()

	const staleClientCursor = 42
	events, latestSeq := api.Events("c1", staleClientCursor)
	if len(events) != 0 {
		t.Fatalf("got %d events, want 0 (fresh buffer)", len(events))
	}
	if latestSeq >= staleClientCursor {
		t.Fatalf("latestSeq = %d, want < %d (client cursor) so reset is detectable", latestSeq, staleClientCursor)
	}
}

// fakeProjects is a comms.ProjectSource over a fixed list; the first entry is
// the default.
type fakeProjects struct{ list []*comms.ProjectInfo }

func (f fakeProjects) find(k string) *comms.ProjectInfo {
	for _, p := range f.list {
		if p.Name == k || p.Path == k {
			return p
		}
	}
	return nil
}

func (f fakeProjects) GetProjectByName(n string) *comms.ProjectInfo    { return f.find(n) }
func (f fakeProjects) GetProjectByPath(path string) *comms.ProjectInfo { return f.find(path) }

func (f fakeProjects) GetDefaultProject() *comms.ProjectInfo { return f.list[0] }
func (f fakeProjects) ListProjects() []*comms.ProjectInfo    { return f.list }

func newTestAPIWithProjects() (*API, *WebMessenger) {
	m := NewMessenger()
	h := comms.NewHandler(&comms.HandlerConfig{
		Messenger:    m,
		TaskIDPrefix: "WEB",
		ProjectPath:  "/work/alpha",
		Projects: fakeProjects{list: []*comms.ProjectInfo{
			{Name: "alpha", Path: "/work/alpha", Repo: "acme/alpha"},
			{Name: "beta", Path: "/work/beta"},
		}},
	})
	return NewAPI(h, m), m
}

func TestDispatch_ProjectIDSetsActiveProject(t *testing.T) {
	api, m := newTestAPIWithProjects()

	seq, err := api.Dispatch(context.Background(), DispatchRequest{ConversationID: "c1", Text: "hello", ProjectID: "beta"})
	if err != nil {
		t.Fatalf("Dispatch error: %v", err)
	}
	if got := api.ActiveProjectID("c1"); got != "beta" {
		t.Errorf("ActiveProjectID = %q, want beta", got)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if events, _ := m.Events("web:c1", seq); len(events) > 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("message was not dispatched after selecting the project")
}

func TestDispatch_UnknownProjectRejected(t *testing.T) {
	api, m := newTestAPIWithProjects()

	_, err := api.Dispatch(context.Background(), DispatchRequest{ConversationID: "c1", Text: "hello", ProjectID: "nope"})
	if !errors.Is(err, ErrUnknownProject) {
		t.Fatalf("err = %v, want ErrUnknownProject", err)
	}

	time.Sleep(50 * time.Millisecond)
	if events, latest := m.Events("web:c1", 0); len(events) != 0 || latest != 0 {
		t.Errorf("events = %d, latest = %d; want no message dispatched", len(events), latest)
	}
}

func TestAPI_ProjectsListsSource(t *testing.T) {
	api, _ := newTestAPIWithProjects()
	want := []ProjectSummary{
		{ID: "alpha", Name: "alpha", Path: "/work/alpha", Repo: "acme/alpha", Default: true},
		{ID: "beta", Name: "beta", Path: "/work/beta"},
	}
	if got := api.Projects(); !reflect.DeepEqual(got, want) {
		t.Errorf("Projects() = %+v, want %+v", got, want)
	}

	bare, _ := newTestAPI()
	if got := bare.Projects(); got == nil || len(got) != 0 {
		t.Errorf("Projects() without a source = %#v, want empty non-nil slice", got)
	}
}

// gateMessenger blocks every SendText until release is closed, signalling on
// entered first, so a test can hold comms.Handler.HandleMessage mid-flight.
type gateMessenger struct {
	*WebMessenger
	entered chan struct{}
	release chan struct{}
}

func (g *gateMessenger) SendText(ctx context.Context, contextID, threadID, text string) error {
	select {
	case g.entered <- struct{}{}:
	default:
	}
	<-g.release
	return g.WebMessenger.SendText(ctx, contextID, threadID, text)
}

// TestAPI_Wait_JoinsDispatchedHandler pins GH-5929: Wait must not report done
// while a dispatched HandleMessage goroutine is still running, and must report
// done once it returns. It runs the real comms.Handler; only the messenger is
// gated.
func TestAPI_Wait_JoinsDispatchedHandler(t *testing.T) {
	wm := NewMessenger()
	gate := &gateMessenger{WebMessenger: wm, entered: make(chan struct{}, 1), release: make(chan struct{})}
	h := comms.NewHandler(&comms.HandlerConfig{Messenger: gate, TaskIDPrefix: "WEB"})
	api := NewAPI(h, wm)

	if !api.Wait(time.Second) {
		t.Fatal("Wait with nothing dispatched = false, want true")
	}

	if _, err := api.Dispatch(context.Background(), DispatchRequest{ConversationID: "c1", Text: "hello"}); err != nil {
		t.Fatalf("Dispatch error: %v", err)
	}
	select {
	case <-gate.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("handler never reached the messenger")
	}

	if api.Wait(50 * time.Millisecond) {
		t.Fatal("Wait = true while HandleMessage is still in flight")
	}

	close(gate.release)
	if !api.Wait(5 * time.Second) {
		t.Fatal("Wait = false after HandleMessage was released")
	}
	if events, _ := wm.Events("web:c1", 0); len(events) == 0 {
		t.Error("no event recorded by the time Wait returned")
	}
}

// TestAPI_Wait_RacingDispatch runs Dispatch and Wait concurrently from a zero
// counter, the pattern sync.WaitGroup forbids (GH-5940). Under -race it fails
// on a WaitGroup-based Wait; here every Dispatch that returned must be joined.
func TestAPI_Wait_RacingDispatch(t *testing.T) {
	api, wm := newTestAPI()

	const n = 20
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(2)
		go func(i int) {
			defer wg.Done()
			if _, err := api.Dispatch(context.Background(), DispatchRequest{ConversationID: fmt.Sprintf("race-%d", i), Text: "hello"}); err != nil {
				t.Errorf("Dispatch error: %v", err)
			}
		}(i)
		go func() {
			defer wg.Done()
			api.Wait(time.Millisecond)
		}()
	}
	wg.Wait()

	if !api.Wait(10 * time.Second) {
		t.Fatal("Wait = false after every Dispatch returned")
	}
	for i := 0; i < n; i++ {
		if events, _ := wm.Events(fmt.Sprintf("web:race-%d", i), 0); len(events) == 0 {
			t.Errorf("conversation race-%d: no event by the time Wait returned", i)
		}
	}
}

// TestAPI_Wait_TimeoutLeaksNoGoroutines pins GH-5940: a Wait that times out on
// a hung handler must not leave a goroutine parked behind it.
func TestAPI_Wait_TimeoutLeaksNoGoroutines(t *testing.T) {
	wm := NewMessenger()
	gate := &gateMessenger{WebMessenger: wm, entered: make(chan struct{}, 1), release: make(chan struct{})}
	h := comms.NewHandler(&comms.HandlerConfig{Messenger: gate, TaskIDPrefix: "WEB"})
	api := NewAPI(h, wm)

	if _, err := api.Dispatch(context.Background(), DispatchRequest{ConversationID: "c1", Text: "hello"}); err != nil {
		t.Fatalf("Dispatch error: %v", err)
	}
	select {
	case <-gate.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("handler never reached the messenger")
	}

	before := runtime.NumGoroutine()
	const waits = 50
	for i := 0; i < waits; i++ {
		if api.Wait(time.Millisecond) {
			t.Fatal("Wait = true while HandleMessage is still in flight")
		}
	}
	// Each leaked waiter would add one goroutine; allow slack for runtime noise.
	if after := runtime.NumGoroutine(); after-before > waits/2 {
		t.Errorf("goroutines grew from %d to %d across %d timed-out Waits", before, after, waits)
	}

	close(gate.release)
	if !api.Wait(5 * time.Second) {
		t.Fatal("Wait = false after HandleMessage was released")
	}
}

func TestAPI_Dispatch_CreateTicketsValidation(t *testing.T) {
	api, m := newTestAPIWithProjects()
	tests := []struct {
		name string
		req  DispatchRequest
		want error
	}{
		{"unknown action", DispatchRequest{ConversationID: "c1", Text: "r", ProjectID: "beta", Action: "delete_all"}, ErrUnknownAction},
		{"action with callback", DispatchRequest{ConversationID: "c1", IsCallback: true, CallbackID: "x", ActionID: "y", ProjectID: "beta", Action: comms.ActionCreateTickets}, ErrUnknownAction},
		{"missing report", DispatchRequest{ConversationID: "c1", ProjectID: "beta", Action: comms.ActionCreateTickets}, ErrMissingText},
		{"missing project", DispatchRequest{ConversationID: "c1", Text: "r", Action: comms.ActionCreateTickets}, ErrMissingProject},
		{"report over 64 KB", DispatchRequest{ConversationID: "c1", Text: strings.Repeat("x", comms.MaxDraftReportBytes+1), ProjectID: "beta", Action: comms.ActionCreateTickets}, ErrReportTooLarge},
		{"unknown project", DispatchRequest{ConversationID: "c1", Text: "r", ProjectID: "nope", Action: comms.ActionCreateTickets}, ErrUnknownProject},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := api.Dispatch(context.Background(), tt.req); !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
		})
	}
	time.Sleep(50 * time.Millisecond)
	if events, latest := m.Events("web:c1", 0); len(events) != 0 || latest != 0 {
		t.Errorf("events = %d, latest = %d; want nothing dispatched", len(events), latest)
	}
}

func TestMessenger_SendDraftsAppendsOneDraftsEvent(t *testing.T) {
	m := NewMessenger()
	d := comms.TicketDraft{ID: "d1", Title: "fix(x): y", Labels: []string{}, Deps: []string{}, Kind: comms.DraftKindEpic}
	if err := m.SendDrafts(context.Background(), "web:c1", "", "", []comms.TicketDraft{d}); err != nil {
		t.Fatal(err)
	}
	events, _ := m.Events("web:c1", 0)
	if len(events) != 1 || events[0].Type != EventDrafts || len(events[0].Drafts) != 1 || events[0].Drafts[0].ID != "d1" {
		t.Fatalf("events = %+v, want one drafts event", events)
	}
}

func TestMessenger_SendDraftsGoalAndPhaseJSON(t *testing.T) {
	tests := []struct {
		name    string
		goal    string
		phase   *comms.DraftPhase
		want    []string
		notWant []string
	}{
		{
			name:  "goal and phases",
			goal:  "Ship the widget.",
			phase: &comms.DraftPhase{Number: 2, Name: "Build"},
			want:  []string{`"goal":"Ship the widget."`, `"phase":{"number":2,"name":"Build"}`},
		},
		{
			name:    "empty goal and nil phases",
			notWant: []string{`"goal"`, `"phase"`},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := NewMessenger()
			d := comms.TicketDraft{ID: "d1", Title: "fix(x): y", Labels: []string{}, Deps: []string{}, Kind: comms.DraftKindTicket, Phase: tt.phase}
			if err := m.SendDrafts(context.Background(), "web:c1", "", tt.goal, []comms.TicketDraft{d}); err != nil {
				t.Fatal(err)
			}
			events, _ := m.Events("web:c1", 0)
			if len(events) != 1 {
				t.Fatalf("events = %+v, want one drafts event", events)
			}
			raw, err := json.Marshal(events[0])
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range tt.want {
				if !strings.Contains(string(raw), w) {
					t.Errorf("JSON = %s, want %s", raw, w)
				}
			}
			for _, w := range tt.notWant {
				if strings.Contains(string(raw), w) {
					t.Errorf("JSON = %s, want no %s", raw, w)
				}
			}
		})
	}
}

func TestMessenger_SendSubagentDurationOnlyOnDone(t *testing.T) {
	m := NewMessenger()
	ctx := context.Background()
	if err := m.SendSubagent(ctx, "web:c1", "", comms.SubagentUpdate{TaskID: "toolu_1", Text: "map", Phase: "running"}); err != nil {
		t.Fatal(err)
	}
	if err := m.SendSubagent(ctx, "web:c1", "", comms.SubagentUpdate{TaskID: "toolu_1", Text: "map", Phase: "done", DurationMs: 1234}); err != nil {
		t.Fatal(err)
	}
	events, _ := m.Events("web:c1", 0)
	if len(events) != 2 || events[0].Type != EventSubagent || events[1].Type != EventSubagent {
		t.Fatalf("events = %+v, want two subagent events", events)
	}
	running, err := json.Marshal(events[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(running), "durationMs") || !strings.Contains(string(running), `"taskId":"toolu_1"`) {
		t.Errorf("running JSON = %s, want taskId and no durationMs", running)
	}
	done, err := json.Marshal(events[1])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(done), `"durationMs":1234`) {
		t.Errorf("done JSON = %s, want durationMs 1234", done)
	}
}

// TestMessenger_SendContextSessionReset covers GH-7013: the key sessionReset
// is on the context event of a reset turn only.
func TestMessenger_SendContextSessionReset(t *testing.T) {
	tests := []struct {
		name    string
		reset   bool
		wantKey bool
	}{
		{name: "reset turn", reset: true, wantKey: true},
		{name: "normal turn", reset: false, wantKey: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := NewMessenger()
			if err := m.SendContext(context.Background(), "web:conv-1", "", comms.ContextCounts{SessionReset: tt.reset}); err != nil {
				t.Fatal(err)
			}
			events, _ := m.Events("web:conv-1", 0)
			if len(events) != 1 {
				t.Fatalf("events = %d, want 1", len(events))
			}
			b, err := json.Marshal(events[0])
			if err != nil {
				t.Fatal(err)
			}
			if tt.wantKey && !strings.Contains(string(b), `"sessionReset":true`) {
				t.Errorf("JSON = %s, want \"sessionReset\":true", b)
			}
			if !tt.wantKey && strings.Contains(string(b), "sessionReset") {
				t.Errorf("JSON = %s, want no sessionReset key", b)
			}
		})
	}
}

func TestMessenger_SendContextSerializesZeroCounts(t *testing.T) {
	m := NewMessenger()
	if err := m.SendContext(context.Background(), "web:conv-1", "", comms.ContextCounts{}); err != nil {
		t.Fatal(err)
	}
	events, _ := m.Events("web:conv-1", 0)
	if len(events) != 1 || events[0].Type != EventContext || events[0].TaskID != "chat-conv-1" {
		t.Fatalf("events = %+v, want one context event with taskId chat-conv-1", events)
	}
	b, err := json.Marshal(events[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"docsRead":0`, `"memoriesRead":0`, `"memoriesCreated":0`} {
		if !strings.Contains(string(b), key) {
			t.Errorf("JSON = %s, want %s", b, key)
		}
	}
}
