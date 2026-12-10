package messenger_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// chatStoreOf is a store on database name with the chat tables empty.
func chatStoreOf(t *testing.T, name string) *factoryd.PGStore {
	t.Helper()
	s := pgStore(t, name, `TRUNCATE tasks, chat_messages, chat_attachments, chat_conversations, chat_proposals, chat_seen, chat_poke_cursor, ledger, events, audit, cap_resets RESTART IDENTITY CASCADE`)
	s.SetSealKey([]byte("0123456789abcdef0123456789abcdef"))
	return s
}

// chatWithConversation is m in thread n.
func chatWithConversation(m factoryd.ChatMessage, n int64) factoryd.ChatMessage {
	m.Conversation = n
	return m
}
