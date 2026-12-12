package comms

import (
	"errors"
	"testing"

	"github.com/qf-studio/pilot/internal/executor"
	"github.com/qf-studio/pilot/internal/memory"
)

// GH-7014: the session of a web conversation is stored in chat_sessions, so a
// NEW handler on the same store (a daemon restart) resumes it.

const storedConv = "web:conv-1"

func newSessionStore(t *testing.T) *memory.Store {
	t.Helper()
	store, err := memory.NewStore(t.TempDir())
	if err != nil {
		t.Fatalf("memory.NewStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// newStoredWebChat is one daemon process: a handler on store with the
// projects alpha (default) and beta.
func newStoredWebChat(store *memory.Store, b *webChatBackend) *Handler {
	cfg := &HandlerConfig{
		Messenger: &webChatMessenger{}, Runner: executor.NewRunnerWithBackend(b),
		ProjectPath: "/work/alpha",
		Projects: stubProjects{list: []*ProjectInfo{
			{Name: "alpha", Path: "/work/alpha"},
			{Name: "beta", Path: "/work/beta"},
		}},
	}
	if store != nil {
		cfg.Store = store
	}
	return NewHandler(cfg)
}

func storedRow(t *testing.T, store *memory.Store) (sessionID, projectPath string, found bool) {
	t.Helper()
	sessionID, projectPath, found, err := store.GetChatSession(storedConv)
	if err != nil {
		t.Fatalf("GetChatSession: %v", err)
	}
	return sessionID, projectPath, found
}

func setProject(t *testing.T, h *Handler, name string) {
	t.Helper()
	if err := h.SetActiveProject(storedConv, name); err != nil {
		t.Fatalf("SetActiveProject(%s): %v", name, err)
	}
}

func TestWebChat_SessionSurvivesRestart(t *testing.T) {
	store := newSessionStore(t)
	send(newStoredWebChat(store, &webChatBackend{sessions: []string{"sess-1"}}), "web", "first")
	if sid, path, found := storedRow(t, store); !found || sid != "sess-1" || path != "/work/alpha" {
		t.Fatalf("row after first turn = %q, %q, %v; want sess-1, /work/alpha", sid, path, found)
	}

	b := &webChatBackend{}
	send(newStoredWebChat(store, b), "web", "second")
	if len(b.calls) != 1 || b.calls[0].ResumeSessionID != "sess-1" {
		t.Fatalf("resume after restart = %+v, want sess-1", b.calls)
	}
}

func TestWebChat_FirstMessageAfterRestartKeepsSession(t *testing.T) {
	store := newSessionStore(t)
	h1 := newStoredWebChat(store, &webChatBackend{sessions: []string{"sess-1"}})
	setProject(t, h1, "beta")
	send(h1, "web", "first")

	b := &webChatBackend{sessions: []string{"sess-2"}}
	h2 := newStoredWebChat(store, b)
	setProject(t, h2, "beta")
	if sid, _, found := storedRow(t, store); !found || sid != "sess-1" {
		t.Fatalf("row after SetActiveProject = %q, %v; want sess-1 kept", sid, found)
	}
	send(h2, "web", "second")
	if len(b.calls) != 1 || b.calls[0].ResumeSessionID != "sess-1" {
		t.Fatalf("resume = %+v, want sess-1", b.calls)
	}
	if sid, path, found := storedRow(t, store); !found || sid != "sess-2" || path != "/work/beta" {
		t.Errorf("row after turn = %q, %q, %v; want sess-2, /work/beta", sid, path, found)
	}
}

func TestWebChat_ProjectChangeClearsStoredSession(t *testing.T) {
	store := newSessionStore(t)
	h1 := newStoredWebChat(store, &webChatBackend{sessions: []string{"sess-1"}})
	setProject(t, h1, "alpha")
	send(h1, "web", "first")

	b := &webChatBackend{sessions: []string{"sess-2"}}
	h2 := newStoredWebChat(store, b)
	setProject(t, h2, "beta")
	if _, _, found := storedRow(t, store); found {
		t.Fatal("row of the old project still exists after the project change")
	}
	send(h2, "web", "second")
	if len(b.calls) != 1 || b.calls[0].ResumeSessionID != "" {
		t.Fatalf("resume = %+v, want empty", b.calls)
	}
	if sid, path, _ := storedRow(t, store); sid != "sess-2" || path != "/work/beta" {
		t.Errorf("row after turn = %q, %q; want sess-2, /work/beta", sid, path)
	}
}

func TestWebChat_StoredSessionOfOtherProjectIsNotUsed(t *testing.T) {
	store := newSessionStore(t)
	b := &webChatBackend{sessions: []string{"sess-new"}}
	h := newStoredWebChat(store, b)
	setProject(t, h, "alpha")
	if err := store.SetChatSession(storedConv, "sess-old", "/work/beta"); err != nil {
		t.Fatalf("SetChatSession: %v", err)
	}
	send(h, "web", "question")
	if len(b.calls) != 1 || b.calls[0].ResumeSessionID != "" {
		t.Fatalf("resume = %q, want empty", b.calls[0].ResumeSessionID)
	}
	if sid, path, _ := storedRow(t, store); sid != "sess-new" || path != "/work/alpha" {
		t.Errorf("row after turn = %q, %q; want sess-new, /work/alpha", sid, path)
	}
}

// watchReads makes every chat_sessions read of h go through reader (or the
// store when reader is nil) and returns the read count.
func watchReads(h *Handler, reader func(string) (string, string, bool, error)) *int {
	n := new(int)
	h.chatSessionReader = func(contextID string) (string, string, bool, error) {
		*n++
		if reader != nil {
			return reader(contextID)
		}
		return h.store.GetChatSession(contextID)
	}
	return n
}

// mutation pin: the nil-store test watches for a chat_sessions read instead of only checking h.store != nil -> this test fails
func TestWebChat_NilStoreBehavesAsBefore(t *testing.T) {
	stale := func(string) (string, string, bool, error) { return "sess-old", "/work/beta", true, nil }
	b := &webChatBackend{}
	h := newStoredWebChat(nil, b)
	if h.store != nil {
		t.Fatal("handler has a store, want nil")
	}
	reads := watchReads(h, stale)
	setProject(t, h, "alpha")
	send(h, "web", "first")
	send(h, "web", "second")
	if len(b.calls) != 2 || b.calls[0].ResumeSessionID != "" || b.calls[1].ResumeSessionID != "sess-1" {
		t.Fatalf("resume ids wrong: %d calls", len(b.calls))
	}

	// A restart with no store starts fresh.
	b2 := &webChatBackend{}
	h2 := newStoredWebChat(nil, b2)
	reads2 := watchReads(h2, stale)
	send(h2, "web", "third")
	if len(b2.calls) != 1 || b2.calls[0].ResumeSessionID != "" {
		t.Errorf("resume after restart = %q, want empty", b2.calls[0].ResumeSessionID)
	}
	if *reads != 0 || *reads2 != 0 {
		t.Errorf("chat_sessions reads = %d and %d, want none without a store", *reads, *reads2)
	}
}

// mutation pin: storedChatSession returns early on a nil store, before any read -> this test fails
func TestWebChat_NilStoreReadsNoRow(t *testing.T) {
	h := newStoredWebChat(nil, &webChatBackend{})
	reads := watchReads(h, func(string) (string, string, bool, error) { return "sess-old", "/work/beta", true, nil })
	if sid, path, found := h.storedChatSession(storedConv); found || sid != "" || path != "" {
		t.Errorf("storedChatSession = %q, %q, %v; want no row", sid, path, found)
	}
	if got := h.getActiveProjectPath(storedConv); got != "/work/alpha" {
		t.Errorf("getActiveProjectPath = %q, want the default /work/alpha", got)
	}
	setProject(t, h, "beta")
	if *reads != 0 {
		t.Errorf("chat_sessions reads = %d, want none without a store", *reads)
	}
}

// mutation pin: SetActiveProject reads activeProject and chatSessions again after the store read -> this test fails
func TestWebChat_SetActiveProjectKeepsSessionWrittenDuringRead(t *testing.T) {
	tests := []struct {
		name string
		// gap runs between the store read of SetActiveProject and its lock.
		gap         func(t *testing.T, h *Handler)
		project     string
		wantSession string
		wantPath    string
	}{
		{
			name: "another request set the project and a turn ran",
			gap: func(t *testing.T, h *Handler) {
				setProject(t, h, "beta")
				send(h, "web", "question")
			},
			project: "beta", wantSession: "sess-gap", wantPath: "/work/beta",
		},
		{
			name: "a turn ran on the default project",
			gap: func(t *testing.T, h *Handler) {
				send(h, "web", "question")
			},
			project: "alpha", wantSession: "sess-gap", wantPath: "/work/alpha",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newSessionStore(t)
			h := newStoredWebChat(store, &webChatBackend{sessions: []string{"sess-gap"}})
			inGap := false
			watchReads(h, func(contextID string) (string, string, bool, error) {
				sid, path, found, err := store.GetChatSession(contextID)
				if !inGap {
					inGap = true
					tt.gap(t, h)
					inGap = false
				}
				return sid, path, found, err
			})
			setProject(t, h, tt.project)
			if sid, path, found := storedRow(t, store); !found || sid != tt.wantSession || path != tt.wantPath {
				t.Errorf("row = %q, %q, %v; want %s, %s kept", sid, path, found, tt.wantSession, tt.wantPath)
			}
			if got := h.chatSessions[storedConv]; got != tt.wantSession {
				t.Errorf("chat session in memory = %q, want %s kept", got, tt.wantSession)
			}
		})
	}
}

// mutation pin: a failed chat_sessions read makes SetActiveProject delete the stored row -> this test fails
func TestWebChat_SetActiveProjectReadErrorKeepsRow(t *testing.T) {
	store := newSessionStore(t)
	if err := store.SetChatSession(storedConv, "sess-1", "/work/beta"); err != nil {
		t.Fatalf("SetChatSession: %v", err)
	}
	b := &webChatBackend{sessions: []string{"sess-2"}}
	h := newStoredWebChat(store, b)
	watchReads(h, func(string) (string, string, bool, error) { return "", "", false, errors.New("database is locked") })
	setProject(t, h, "beta")
	if sid, path, found := storedRow(t, store); !found || sid != "sess-1" || path != "/work/beta" {
		t.Fatalf("row after a failed read = %q, %q, %v; want sess-1, /work/beta kept", sid, path, found)
	}

	// The next read works: the turn resumes the kept session.
	h.chatSessionReader = nil
	send(h, "web", "question")
	if len(b.calls) != 1 || b.calls[0].ResumeSessionID != "sess-1" {
		t.Errorf("resume = %+v, want sess-1", b.calls)
	}
}

// mutation pin: handleCreateTickets reads the chat_sessions row through getActiveProjectPath -> this test fails
func TestCreateTickets_ReadsNoChatSessionRow(t *testing.T) {
	store := newSessionStore(t)
	if err := store.SetChatSession(storedConv, "sess-1", "/work/beta"); err != nil {
		t.Fatalf("SetChatSession: %v", err)
	}
	b := &webChatBackend{outputs: []string{twoDraftsReply}, sessions: []string{"drafts-sess"}}
	h, msgr := newDraftsChat(t, b, 0, nil, store)
	reads := watchReads(h, nil)
	createTickets(h, "conv-1", "report")
	if len(msgr.drafts) != 1 {
		t.Fatalf("drafts events = %d, want 1", len(msgr.drafts))
	}
	if *reads != 0 {
		t.Errorf("chat_sessions reads = %d, want none for a drafting turn", *reads)
	}
	if sid, path, found := storedRow(t, store); !found || sid != "sess-1" || path != "/work/beta" {
		t.Errorf("row = %q, %q, %v; want sess-1, /work/beta untouched", sid, path, found)
	}
}

// mutation pin: the create_tickets request of the web API (SetActiveProject, then the drafting turn) treats the stored row like a normal project change -> this test fails
func TestCreateTickets_AfterRestartSetProjectLikeProjectChange(t *testing.T) {
	tests := []struct {
		name      string
		project   string
		wantFound bool
	}{
		{name: "same project keeps the row", project: "beta", wantFound: true},
		{name: "other project clears the row", project: "alpha", wantFound: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newSessionStore(t)
			if err := store.SetChatSession(storedConv, "sess-1", "/work/beta"); err != nil {
				t.Fatalf("SetChatSession: %v", err)
			}
			b := &webChatBackend{outputs: []string{twoDraftsReply}, sessions: []string{"drafts-sess"}}
			h := newStoredWebChat(store, b)
			reads := watchReads(h, nil)
			// The order of internal/adapters/web/api.go Dispatch.
			setProject(t, h, tt.project)
			createTickets(h, "conv-1", "report")
			if len(b.calls) != 1 || b.calls[0].ResumeSessionID != "" {
				t.Fatalf("drafting calls = %+v, want one fresh turn", b.calls)
			}
			if *reads != 1 {
				t.Errorf("chat_sessions reads = %d, want 1 (SetActiveProject only)", *reads)
			}
			sid, _, found := storedRow(t, store)
			if found != tt.wantFound || (found && sid != "sess-1") {
				t.Errorf("row = %q, %v; want found=%v with sess-1", sid, found, tt.wantFound)
			}
		})
	}
}

func TestWebChat_FailedTurnKeepsStoredSession(t *testing.T) {
	store := newSessionStore(t)
	send(newStoredWebChat(store, &webChatBackend{sessions: []string{"sess-1"}}), "web", "first")

	b := &webChatBackend{err: errors.New("backend down")}
	send(newStoredWebChat(store, b), "web", "second")
	if len(b.calls) != 1 || b.calls[0].ResumeSessionID != "sess-1" {
		t.Fatalf("resume = %+v, want sess-1", b.calls)
	}
	if sid, path, found := storedRow(t, store); !found || sid != "sess-1" || path != "/work/alpha" {
		t.Errorf("row after failed turn = %q, %q, %v; want sess-1, /work/alpha", sid, path, found)
	}
}

func TestWebChat_ActiveProjectFromStoredRowOnlyForWeb(t *testing.T) {
	tests := []struct {
		name      string
		contextID string
		want      string
	}{
		{name: "web context gets the stored project", contextID: "web:conv-9", want: "/work/beta"},
		{name: "telegram context keeps the default", contextID: "123456789", want: "/work/alpha"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newSessionStore(t)
			if err := store.SetChatSession(tt.contextID, "sess-1", "/work/beta"); err != nil {
				t.Fatalf("SetChatSession: %v", err)
			}
			h := newStoredWebChat(store, &webChatBackend{})
			if got := h.getActiveProjectPath(tt.contextID); got != tt.want {
				t.Errorf("getActiveProjectPath = %q, want %q", got, tt.want)
			}
		})
	}
}
