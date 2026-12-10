-- A card's track decides its budget, time and line bound, and the card
-- size goes. track_open marks a card whose filer named no track: the track
-- step decides it before the first session. A card block's size line is
-- taken out of every card's stored text, as the card block now refuses
-- it. The size column stays until the release before this one is gone.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS track_open boolean NOT NULL DEFAULT false;
UPDATE tasks SET objective = regexp_replace(objective, '(```card\n(?:[^`\n]*\n)*?)size: *[a-z]*\n', '\1', 'g')
	WHERE objective ~ '```card\n(?:[^`\n]*\n)*?size:';
