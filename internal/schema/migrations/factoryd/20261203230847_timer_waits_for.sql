-- What a chat timer waits for: a card it names, its time alone, or the
-- human's answer to its thread's open ask, whose wake waits while the
-- thread holds an open ask. A timer the release before this column set
-- waits for its time.
ALTER TABLE chat_timers ADD COLUMN IF NOT EXISTS waits_for text NOT NULL DEFAULT 'time'
	CHECK (waits_for IN ('card', 'time', 'human'));
-- The task ids of the cards a wake's row is about, as the Waker passed
-- them; NULL on every other row and on a wake the release before this
-- column wrote.
ALTER TABLE chat_messages ADD COLUMN IF NOT EXISTS cards jsonb;
