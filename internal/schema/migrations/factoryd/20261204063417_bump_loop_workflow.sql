-- The workflow execution that runs the loop of a bump run, by its workflow id and its run id: the run's activity
-- writes them when it hands the loop over. The heal pass reads them to start the loop again when its execution
-- ended without ending the run. '' on a run filed before this column, and on one that files no bump card.
ALTER TABLE routine_runs ADD COLUMN IF NOT EXISTS loop_workflow_id text NOT NULL DEFAULT '';
ALTER TABLE routine_runs ADD COLUMN IF NOT EXISTS loop_run_id text NOT NULL DEFAULT '';
