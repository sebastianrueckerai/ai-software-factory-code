-- the agent session of a tool call's audit row: the gate reads whether a
-- session holds a skill's text (decision skill_read or skill_handed)
ALTER TABLE audit ADD COLUMN IF NOT EXISTS session text NOT NULL DEFAULT '';
