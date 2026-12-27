-- Whether the session's pod has its brief: a factoryd that reattaches to a
-- pod without one sends it. A row of a factoryd from before the column
-- counts as briefed.
ALTER TABLE live_sessions ADD COLUMN IF NOT EXISTS briefed boolean NOT NULL DEFAULT true;
