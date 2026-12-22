-- A plan's intent: a human's own words, as they were written. The plan's
-- request, a human's answers, change requests, replan notes and messages
-- to its planner, in their order. Rows are only added: the store has no update
-- and no delete. ref names where the words came from, once per plan.
CREATE TABLE IF NOT EXISTS plan_intent (
	task_id text NOT NULL REFERENCES tasks(id),
	seq int NOT NULL,
	kind text NOT NULL CHECK (kind IN ('request', 'answer', 'comment', 'message')),
	author text NOT NULL,
	text text NOT NULL,
	ref text NOT NULL DEFAULT '',
	at timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (task_id, seq),
	UNIQUE (task_id, ref)
);
-- The intent question asks a human whether a change past what was asked
-- stays: its label and its change lines. A confirmation's intent is
-- inside when the check found its revision inside what was asked.
ALTER TABLE plan_questions ADD COLUMN IF NOT EXISTS intent text NOT NULL DEFAULT '';
ALTER TABLE plan_questions ADD COLUMN IF NOT EXISTS change jsonb NOT NULL DEFAULT '[]'::jsonb;
