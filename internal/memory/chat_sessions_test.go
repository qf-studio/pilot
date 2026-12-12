package memory

import (
	"testing"
	"time"
)

func newChatSessionStore(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func chatSessionUpdatedAt(t *testing.T, s *Store, contextID string) string {
	t.Helper()
	var at string
	if err := s.db.QueryRow(`SELECT updated_at FROM chat_sessions WHERE context_id = ?`, contextID).Scan(&at); err != nil {
		t.Fatalf("read updated_at: %v", err)
	}
	return at
}

func TestChatSession_SetGetClear(t *testing.T) {
	s := newChatSessionStore(t, t.TempDir())

	if _, _, found, err := s.GetChatSession("web:unknown"); err != nil || found {
		t.Fatalf("get unknown: found=%v err=%v, want no row", found, err)
	}

	if err := s.SetChatSession("web:c1", "sess-1", "/work/a"); err != nil {
		t.Fatalf("SetChatSession: %v", err)
	}
	sid, path, found, err := s.GetChatSession("web:c1")
	if err != nil || !found || sid != "sess-1" || path != "/work/a" {
		t.Fatalf("get = %q, %q, %v, %v; want sess-1, /work/a, true, nil", sid, path, found, err)
	}
	at := chatSessionUpdatedAt(t, s, "web:c1")
	parsed, err := time.Parse(time.RFC3339, at)
	if err != nil || parsed.Location() != time.UTC {
		t.Fatalf("updated_at = %q (err %v), want RFC 3339 UTC", at, err)
	}

	// Push the time back so the second set visibly changes it.
	old := time.Now().UTC().Add(-time.Hour).Format(time.RFC3339)
	if _, err := s.db.Exec(`UPDATE chat_sessions SET updated_at = ? WHERE context_id = ?`, old, "web:c1"); err != nil {
		t.Fatalf("backdate: %v", err)
	}
	if err := s.SetChatSession("web:c1", "sess-2", "/work/a"); err != nil {
		t.Fatalf("second SetChatSession: %v", err)
	}
	if sid, _, _, _ := s.GetChatSession("web:c1"); sid != "sess-2" {
		t.Errorf("session after second set = %q, want sess-2", sid)
	}
	if at := chatSessionUpdatedAt(t, s, "web:c1"); at <= old {
		t.Errorf("updated_at after second set = %q, want later than %q", at, old)
	}

	if err := s.ClearChatSession("web:c1"); err != nil {
		t.Fatalf("ClearChatSession: %v", err)
	}
	if _, _, found, err := s.GetChatSession("web:c1"); err != nil || found {
		t.Errorf("get after clear: found=%v err=%v, want no row", found, err)
	}
}

func TestChatSession_ExpiryOnSet(t *testing.T) {
	tests := []struct {
		name     string
		age      time.Duration
		wantKept bool
	}{
		{name: "31 days old is deleted", age: 31 * 24 * time.Hour, wantKept: false},
		{name: "29 days old stays", age: 29 * 24 * time.Hour, wantKept: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := newChatSessionStore(t, t.TempDir())
			at := time.Now().UTC().Add(-tt.age).Format(time.RFC3339)
			if _, err := s.db.Exec(`INSERT INTO chat_sessions (context_id, session_id, project_path, updated_at) VALUES (?, ?, ?, ?)`,
				"web:old", "sess-old", "/work/a", at); err != nil {
				t.Fatalf("insert: %v", err)
			}
			if err := s.SetChatSession("web:other", "sess-new", "/work/a"); err != nil {
				t.Fatalf("SetChatSession: %v", err)
			}
			_, _, found, err := s.GetChatSession("web:old")
			if err != nil {
				t.Fatalf("GetChatSession: %v", err)
			}
			if found != tt.wantKept {
				t.Errorf("old row found = %v, want %v", found, tt.wantKept)
			}
		})
	}
}

func TestChatSession_MigrationIdempotent(t *testing.T) {
	dir := t.TempDir()
	s1, err := NewStore(dir)
	if err != nil {
		t.Fatalf("NewStore (first open): %v", err)
	}
	if err := s1.SetChatSession("web:c1", "sess-1", "/work/a"); err != nil {
		t.Fatalf("SetChatSession: %v", err)
	}
	_ = s1.Close()

	s2 := newChatSessionStore(t, dir)
	if err := s2.migrate(); err != nil {
		t.Fatalf("migrate again: %v", err)
	}
	if sid, _, found, err := s2.GetChatSession("web:c1"); err != nil || !found || sid != "sess-1" {
		t.Errorf("row after reopen = %q, %v, %v; want sess-1 kept", sid, found, err)
	}
}
