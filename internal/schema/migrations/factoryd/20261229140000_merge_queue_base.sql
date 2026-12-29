-- a queue holds the pull requests that merge into one branch of a repository
ALTER TABLE merge_queue ADD COLUMN IF NOT EXISTS base text NOT NULL DEFAULT 'main';
