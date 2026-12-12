package memory

import (
	"database/sql"
	"errors"
	"time"
)

// ChatSessionTTL is how long a stored web chat session is kept after its last
// turn (GH-7014). Claude Code prunes old transcripts on its own schedule; an
// older row would mostly point at a lost session, which the chat turn then
// runs again fresh (GH-7013).
const ChatSessionTTL = 30 * 24 * time.Hour

// GetChatSession returns the stored Claude session id and project path of a
// web chat conversation. found is false when no row exists.
func (s *Store) GetChatSession(contextID string) (sessionID, projectPath string, found bool, err error) {
	err = s.db.QueryRow(`
		SELECT session_id, project_path FROM chat_sessions WHERE context_id = ?
	`, contextID).Scan(&sessionID, &projectPath)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", "", false, nil
		}
		return "", "", false, err
	}
	return sessionID, projectPath, true, nil
}

// SetChatSession stores the session of a conversation, replacing an earlier
// row, and deletes every row older than ChatSessionTTL. updated_at is RFC 3339
// text in UTC, so the expiry compare is a plain text compare.
func (s *Store) SetChatSession(contextID, sessionID, projectPath string) error {
	now := time.Now().UTC()
	return s.withRetry("SetChatSession", func() error {
		_, err := s.db.Exec(`
			INSERT INTO chat_sessions (context_id, session_id, project_path, updated_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT (context_id) DO UPDATE SET
				session_id = excluded.session_id,
				project_path = excluded.project_path,
				updated_at = excluded.updated_at
		`, contextID, sessionID, projectPath, now.Format(time.RFC3339))
		if err != nil {
			return err
		}
		_, err = s.db.Exec(`DELETE FROM chat_sessions WHERE updated_at < ?`,
			now.Add(-ChatSessionTTL).Format(time.RFC3339))
		return err
	})
}

// ClearChatSession deletes the stored session of a conversation.
func (s *Store) ClearChatSession(contextID string) error {
	return s.withRetry("ClearChatSession", func() error {
		_, err := s.db.Exec(`DELETE FROM chat_sessions WHERE context_id = ?`, contextID)
		return err
	})
}
