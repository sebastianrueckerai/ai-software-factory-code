-- a coding session's file_repro filing: the command of a card an alert
-- filed, and whether its test builds the state before the fix, or the
-- fault the agent fixed without reproducing it.
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS agent_repro_command text NOT NULL DEFAULT '';
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS agent_repro_in_test boolean NOT NULL DEFAULT false;
ALTER TABLE tasks ADD COLUMN IF NOT EXISTS agent_not_reproduced text NOT NULL DEFAULT '';
