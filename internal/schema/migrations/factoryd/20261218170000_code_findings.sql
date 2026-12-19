-- The findings of the deep analyses that were filed as cards: one row per
-- identity, with the card that carries it and when a run last saw it.
CREATE TABLE IF NOT EXISTS code_findings (
	repository text NOT NULL,
	identity text NOT NULL,
	rule text NOT NULL,
	file text NOT NULL,
	first_seen timestamptz NOT NULL,
	last_seen timestamptz NOT NULL,
	task_id text,
	PRIMARY KEY (repository, identity)
);
