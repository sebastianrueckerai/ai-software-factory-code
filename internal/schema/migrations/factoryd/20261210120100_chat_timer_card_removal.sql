-- A chat timer waits for its time or the human's answer, and a thread
-- holds one timer per card, which the timer's add replaces in place: the
-- newest of each thread and card stays.
UPDATE chat_timers SET waits_for = 'time' WHERE waits_for = 'card';
DELETE FROM chat_timers t WHERE t.task_id IS NOT NULL AND EXISTS (
	SELECT 1 FROM chat_timers n WHERE n.repository = t.repository AND n.login = t.login
		AND n.conversation = t.conversation AND n.task_id = t.task_id AND n.id > t.id);
ALTER TABLE chat_timers DROP CONSTRAINT IF EXISTS chat_timers_waits_for_check;
ALTER TABLE chat_timers ADD CONSTRAINT chat_timers_waits_for_check CHECK (waits_for IN ('time', 'human'));
CREATE UNIQUE INDEX IF NOT EXISTS chat_timers_thread_card ON chat_timers (repository, login, conversation, task_id);
