-- The kind of the imager's refusal of a park, so the advice to the human
-- follows it, not the refusal's words. '' on a park no wake refused, and
-- on one the release before this column woke.
ALTER TABLE image_parks ADD COLUMN IF NOT EXISTS refused_kind text NOT NULL DEFAULT ''
	CHECK (refused_kind IN ('', 'closed', 'undeclared', 'build_failed'));
