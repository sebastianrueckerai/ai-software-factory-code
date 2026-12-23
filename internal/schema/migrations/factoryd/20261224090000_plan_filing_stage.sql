-- A plan's filing rows name the stage that filed a card where they named
-- its round, with the same number. A filing of origin round gets origin
-- stage.
UPDATE events SET detail = (detail - 'round') || jsonb_build_object('stage', detail->'round')
WHERE kind = 'plan_replanned' AND detail ? 'round';
UPDATE events SET detail = detail || jsonb_build_object('origin', 'stage')
WHERE kind = 'plan_replanned' AND detail->>'origin' = 'round';
