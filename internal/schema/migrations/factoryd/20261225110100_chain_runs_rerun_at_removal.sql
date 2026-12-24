-- chain_runs.rerun_at: the stall ladder no longer re-runs a chain, so
-- nothing reads or writes the column.
ALTER TABLE chain_runs DROP COLUMN IF EXISTS rerun_at;
