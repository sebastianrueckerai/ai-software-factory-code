-- The row whose choice a human row pressed, 0 for typed words: a press
-- answers its own row alone, typed words every row before them
-- (factoryd.Answers).
ALTER TABLE chat_messages ADD COLUMN IF NOT EXISTS presses bigint NOT NULL DEFAULT 0;

-- A human row stored before the column was a press when its words are a
-- choice of an earlier row of its thread: it pressed the newest such row.
WITH pressed AS (
	SELECT u.id, (SELECT c.id FROM chat_messages c
		WHERE c.repository = u.repository AND c.login = u.login AND c.conversation = u.conversation AND c.id < u.id
			AND c.role = 'assistant' AND jsonb_typeof(c.choices) = 'array' AND c.choices ? u.content
		ORDER BY c.id DESC LIMIT 1) AS row
	FROM chat_messages u
	WHERE u.role = 'user' AND u.birth_kind = '' AND u.presses = 0
)
UPDATE chat_messages m SET presses = pressed.row
FROM pressed WHERE m.id = pressed.id AND pressed.row IS NOT NULL;
