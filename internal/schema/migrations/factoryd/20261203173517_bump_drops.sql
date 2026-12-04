-- A group the trial loop of a routine of pass bump dropped: the version it did not take, the version main keeps,
-- the run and the pull request that tried it alone, the checks that failed after their one re-run, each with its
-- log's last lines, and when. One row for each group and version: a later drop of the same version replaces it.
CREATE TABLE IF NOT EXISTS bump_drops (
  project text NOT NULL,
  routine text NOT NULL,
  grp text NOT NULL,
  version text NOT NULL,
  from_version text NOT NULL,
  run integer NOT NULL,
  pr bigint NOT NULL,
  checks jsonb NOT NULL,
  dropped_at timestamptz NOT NULL,
  PRIMARY KEY (project, routine, grp, version)
);
