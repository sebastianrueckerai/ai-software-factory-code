-- A card's code memory: the exploration step's map of the repository and
-- the places of the code the card's work touches, each with its excerpt.
-- head is the commit the exploration read, "" for a memory no exploration
-- filed. The plan draft held the map before: it moves here.
CREATE TABLE IF NOT EXISTS code_memories (
	task_id text PRIMARY KEY REFERENCES tasks(id),
	head text NOT NULL DEFAULT '',
	memory jsonb NOT NULL,
	at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO code_memories (task_id, head, memory)
	SELECT task_id, COALESCE(plan->'map'->>'head', ''), (plan->'map'->'answer') || '{"memory": []}'::jsonb
	FROM plan_drafts WHERE plan ? 'map'
	ON CONFLICT (task_id) DO NOTHING;
UPDATE plan_drafts SET plan = plan - 'map' WHERE plan ? 'map';
DELETE FROM plan_drafts WHERE plan = '{}'::jsonb AND findings = '[]'::jsonb;
