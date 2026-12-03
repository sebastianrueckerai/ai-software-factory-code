-- the agent session and the step of a tool call's audit row: the gate reads
-- whether a session holds a skill's text (decision skill_read or
-- skill_handed), and the reading of tool instructions counts them per step
ALTER TABLE audit ADD COLUMN IF NOT EXISTS session text NOT NULL DEFAULT '';
ALTER TABLE audit ADD COLUMN IF NOT EXISTS step text NOT NULL DEFAULT '';
