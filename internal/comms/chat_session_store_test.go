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

func TestWebChat_NilStoreBehavesAsBefore(t *testing.T) {
	b := &webChatBackend{}
	h := newStoredWebChat(nil, b)
	if h.store != nil {
		t.Fatal("handler has a store, want nil")
	}
	setProject(t, h, "alpha")
	send(h, "web", "first")
	send(h, "web", "second")
	if len(b.calls) != 2 || b.calls[0].ResumeSessionID != "" || b.calls[1].ResumeSessionID != "sess-1" {
		t.Fatalf("resume ids wrong: %d calls", len(b.calls))
	}

	// A restart with no store starts fresh.
	b2 := &webChatBackend{}
	send(newStoredWebChat(nil, b2), "web", "third")
	if len(b2.calls) != 1 || b2.calls[0].ResumeSessionID != "" {
		t.Errorf("resume after restart = %q, want empty", b2.calls[0].ResumeSessionID)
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
