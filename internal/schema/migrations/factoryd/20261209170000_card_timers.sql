-- A chat timer that names a card is bound to it whatever it waits for,
-- and a thread holds one timer per card: the newest of each thread and
-- card stays. A timer that waited for its card waits for its time.
UPDATE chat_timers SET waits_for = 'time' WHERE waits_for = 'card';
DELETE FROM chat_timers t WHERE t.task_id IS NOT NULL AND EXISTS (
	SELECT 1 FROM chat_timers n WHERE n.repository = t.repository AND n.login = t.login
		AND n.conversation = t.conversation AND n.task_id = t.task_id AND n.id > t.id);
