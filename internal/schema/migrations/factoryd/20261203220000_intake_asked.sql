-- An agent's request for information keeps its typed facts beside the
-- composed text for the issue's author: the question, what it tried and
-- what it needs, which the request's case takes as fields.
ALTER TABLE intake_events ADD COLUMN IF NOT EXISTS asked jsonb;
