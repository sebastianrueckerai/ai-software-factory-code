-- The open asks of a human are read on every board: the ask rows have
-- their own index.
CREATE INDEX IF NOT EXISTS chat_messages_ask_idx ON chat_messages (repository, login, id) WHERE kind = 'ask';
