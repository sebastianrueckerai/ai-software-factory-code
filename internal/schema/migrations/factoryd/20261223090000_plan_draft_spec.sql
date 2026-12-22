-- A planner's draft holds what every step stores as items, one call
-- each: the spec, the criteria and the cards. handed names the steps of
-- the run whose hand-in passed and take_off the cards a passed revert
-- takes off main; no step files a whole part into plan any more, which a
-- removal drops once this release has rolled. A part whose hand-in
-- passed becomes the items it held, a draft on a revision gets that
-- revision's spec and criteria beside the cards it copied, and a refused
-- part is left behind: its step runs again on what the draft holds.
ALTER TABLE plan_draft_items DROP CONSTRAINT IF EXISTS plan_draft_items_kind_check;
ALTER TABLE plan_draft_items ADD CONSTRAINT plan_draft_items_kind_check CHECK (kind IN ('spec', 'stage', 'criterion', 'card'));
ALTER TABLE plan_drafts ADD COLUMN IF NOT EXISTS handed text[] NOT NULL DEFAULT '{}';
ALTER TABLE plan_drafts ADD COLUMN IF NOT EXISTS take_off jsonb NOT NULL DEFAULT '[]';

CREATE TEMPORARY TABLE draft_parts ON COMMIT DROP AS
SELECT task_id, base, plan,
	plan ? 'planner-spec' AND (findings = '[]' OR plan ? 'planner-criteria' OR plan ? 'planner-cards') AS spec_ok,
	plan ? 'planner-criteria' AND (findings = '[]' OR plan ? 'planner-cards') AS criteria_ok,
	plan ? 'planner-revert' AND (findings = '[]' OR plan ? 'planner-replan') AS revert_ok
FROM plan_drafts;

INSERT INTO plan_draft_items (task_id, kind, id, pos, body)
SELECT task_id, 'spec', 'spec', 1,
	CASE WHEN jsonb_typeof(plan->'planner-spec'->'spec') = 'object' THEN plan->'planner-spec'->'spec' ELSE '{}' END
	|| jsonb_build_object('summary', COALESCE(plan->'planner-spec'->'summary', '""'))
	|| CASE WHEN jsonb_typeof(plan->'planner-spec'->'questions') = 'array' THEN jsonb_build_object('questions', plan->'planner-spec'->'questions') ELSE '{}' END
FROM draft_parts WHERE base = 0 AND spec_ok
ON CONFLICT DO NOTHING;

INSERT INTO plan_draft_items (task_id, kind, id, pos, body)
SELECT d.task_id, 'criterion', c.value->>'id', c.ord, c.value
FROM draft_parts d, jsonb_array_elements(CASE WHEN jsonb_typeof(d.plan->'planner-criteria'->'criteria') = 'array' THEN d.plan->'planner-criteria'->'criteria' ELSE '[]' END) WITH ORDINALITY AS c(value, ord)
WHERE d.base = 0 AND d.criteria_ok
ON CONFLICT DO NOTHING;

INSERT INTO plan_draft_items (task_id, kind, id, pos, body)
SELECT d.task_id, 'spec', 'spec', 1,
	CASE WHEN jsonb_typeof(r.plan->'spec') = 'object' THEN r.plan->'spec' ELSE '{}' END || jsonb_build_object('summary', COALESCE(r.plan->'summary', '""'))
FROM draft_parts d JOIN plan_revisions r ON r.task_id = d.task_id AND r.revision = d.base
WHERE d.base > 0
ON CONFLICT DO NOTHING;

INSERT INTO plan_draft_items (task_id, kind, id, pos, body)
SELECT d.task_id, 'criterion', c.value->>'id', c.ord, c.value
FROM draft_parts d JOIN plan_revisions r ON r.task_id = d.task_id AND r.revision = d.base,
	jsonb_array_elements(CASE WHEN jsonb_typeof(r.plan->'criteria') = 'array' THEN r.plan->'criteria' ELSE '[]' END) WITH ORDINALITY AS c(value, ord)
WHERE d.base > 0
ON CONFLICT DO NOTHING;

UPDATE plan_drafts p SET
	handed = ARRAY(SELECT s FROM unnest(ARRAY[
		CASE WHEN d.spec_ok AND d.base = 0 THEN 'planner-spec' END,
		CASE WHEN d.criteria_ok AND d.base = 0 THEN 'planner-criteria' END,
		CASE WHEN d.revert_ok THEN 'planner-revert' END]) AS s WHERE s IS NOT NULL),
	take_off = CASE WHEN d.revert_ok AND jsonb_typeof(d.plan->'planner-revert'->'cards') = 'array' THEN d.plan->'planner-revert'->'cards' ELSE '[]' END
FROM draft_parts d WHERE d.task_id = p.task_id;

DO $$
BEGIN
	ALTER TABLE plan_drafts ALTER COLUMN plan SET DEFAULT '{}';
END $$;
