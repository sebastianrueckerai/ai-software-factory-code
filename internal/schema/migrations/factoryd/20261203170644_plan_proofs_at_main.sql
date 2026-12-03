-- a filed proof's run at main, which the file_proofs call runs: result is
-- the run's outcome (failed, passed, missing, skipped, no report, no
-- artifact, timed out or not run), output what the run showed of itself.
ALTER TABLE plan_proofs
	ADD COLUMN IF NOT EXISTS result text NOT NULL DEFAULT '',
	ADD COLUMN IF NOT EXISTS output text NOT NULL DEFAULT '';
