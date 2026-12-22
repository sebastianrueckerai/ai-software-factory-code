-- The items a planner's draft holds, each stored by its own call: one row
-- per item by kind and id, with the findings of the checks that read it
-- alone. Deleted with the draft.
CREATE TABLE IF NOT EXISTS plan_draft_items (
	task_id text NOT NULL REFERENCES plan_drafts(task_id) ON DELETE CASCADE,
	kind text NOT NULL CHECK (kind IN ('stage', 'criterion', 'card')),
	id text NOT NULL,
	pos int NOT NULL,
	body jsonb NOT NULL,
	findings jsonb NOT NULL DEFAULT '[]',
	at timestamptz NOT NULL DEFAULT now(),
	PRIMARY KEY (task_id, kind, id)
);
-- A cards part filed whole holds the cards the step now puts one by one,
-- and the findings are its hand-in's: the cards step starts from an empty
-- draft on the parts before it.
UPDATE plan_drafts SET plan = plan - 'planner-cards', findings = '[]' WHERE plan ? 'planner-cards';
