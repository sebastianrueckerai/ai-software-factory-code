-- A card's brief is an item of its own beside the card's row, stored by
-- its own call: the brief each card row of a draft holds moves to the
-- card's brief item, with the row's unchecked stamp, and leaves the row.
-- The row's findings came from one check over the row and its brief,
-- which no text tells apart, so they go with the brief: a write of the
-- brief checks it anew and the row's next put checks the row. A row with
-- no brief loses its "brief empty", which the hand-in names by key.
ALTER TABLE plan_draft_items DROP CONSTRAINT IF EXISTS plan_draft_items_kind_check;
ALTER TABLE plan_draft_items ADD CONSTRAINT plan_draft_items_kind_check CHECK (kind IN ('spec', 'stage', 'criterion', 'card', 'brief'));

INSERT INTO plan_draft_items (task_id, kind, id, pos, body, findings)
SELECT task_id, 'brief', id, pos,
	jsonb_build_object('text', body->>'brief') || CASE WHEN body->'brief_unchecked' = 'true' THEN '{"unchecked": true}'::jsonb ELSE '{}'::jsonb END,
	findings
FROM plan_draft_items WHERE kind = 'card' AND COALESCE(body->>'brief', '') <> ''
ON CONFLICT DO NOTHING;

UPDATE plan_draft_items SET findings = CASE WHEN COALESCE(body->>'brief', '') <> '' THEN '[]'::jsonb
		ELSE COALESCE((SELECT jsonb_agg(f) FROM jsonb_array_elements(findings) f WHERE f <> to_jsonb('plan: card ' || id || ': brief empty')), '[]'::jsonb) END
WHERE kind = 'card';

UPDATE plan_draft_items SET body = body - 'brief' - 'brief_unchecked' WHERE kind = 'card' AND (body ? 'brief' OR body ? 'brief_unchecked');
