package factoryd

import (
	"testing"
)

func chatStore(t *testing.T) *PGStore {
	t.Helper()
	s := pgStore(t, "factoryd_chat", "")
	s.SetSealKey([]byte("0123456789abcdef0123456789abcdef"))
	if _, err := s.db.ExecContext(t.Context(), `TRUNCATE tasks, chat_messages, chat_attachments, chat_conversations, chat_proposals, chat_seen, ledger, events, audit, cap_resets CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	return s
}
