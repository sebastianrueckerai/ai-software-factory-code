-- A card's brief is an item of its own beside the card's row, stored by
-- its own call: the brief each card row of a draft holds moves to the
-- card's brief item, with the row's unchecked stamp, and leaves the row.
ALTER TABLE plan_draft_items DROP CONSTRAINT IF EXISTS plan_draft_items_kind_check;
ALTER TABLE plan_draft_items ADD CONSTRAINT plan_draft_items_kind_check CHECK (kind IN ('spec', 'stage', 'criterion', 'card', 'brief'));

INSERT INTO plan_draft_items (task_id, kind, id, pos, body)
SELECT task_id, 'brief', id, pos,
	jsonb_build_object('text', body->>'brief') || CASE WHEN body->'brief_unchecked' = 'true' THEN '{"unchecked": true}'::jsonb ELSE '{}'::jsonb END
FROM plan_draft_items WHERE kind = 'card' AND COALESCE(body->>'brief', '') <> ''
ON CONFLICT DO NOTHING;

UPDATE plan_draft_items SET body = body - 'brief' - 'brief_unchecked' WHERE kind = 'card' AND (body ? 'brief' OR body ? 'brief_unchecked');
