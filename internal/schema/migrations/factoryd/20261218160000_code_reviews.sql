-- A code review that was filed as a card: when, the card, and every number
-- the comparison examined with its value and base. The newest row of a
-- repository is the base of its next comparison.
CREATE TABLE IF NOT EXISTS code_reviews (
	repository text NOT NULL,
	reviewed_at timestamptz NOT NULL,
	task_id text,
	numbers jsonb NOT NULL,
	PRIMARY KEY (repository, reviewed_at)
);
