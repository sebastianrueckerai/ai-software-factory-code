-- What a chat timer waits for: a card it names, its time alone, or the
-- human's answer to its thread's ask, whose wake waits until the ask has
-- closed. A timer the release before this column set waits for its time.
ALTER TABLE chat_timers ADD COLUMN IF NOT EXISTS waits_for text NOT NULL DEFAULT 'time'
	CHECK (waits_for IN ('card', 'time', 'human'));
