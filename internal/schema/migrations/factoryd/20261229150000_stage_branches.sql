-- the branch that the cards of a plan's running stage merge into: main_at is when main last came into it, null while
-- the branch does not exist yet; ended_at when the stage merged into main or the plan gave it up; deleted_at when the
-- branch was gone from the repository; made the commits, space-separated, that the factory itself made on it: its merges
-- of main and its reverts; dropping while a replan takes the whole branch away, which waits for the cards that work
-- on it. A plan runs one stage at a time
CREATE TABLE IF NOT EXISTS stage_branches (
	branch text PRIMARY KEY,
	repository text NOT NULL,
	plan text NOT NULL REFERENCES tasks(id),
	main_at timestamptz,
	ended_at timestamptz,
	deleted_at timestamptz,
	made text NOT NULL DEFAULT '',
	dropping boolean NOT NULL DEFAULT false,
	CONSTRAINT stage_branches_live EXCLUDE USING btree (plan WITH =) WHERE (ended_at IS NULL)
);
-- the card that merges its stage's branch into main
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS integration boolean NOT NULL DEFAULT false;
