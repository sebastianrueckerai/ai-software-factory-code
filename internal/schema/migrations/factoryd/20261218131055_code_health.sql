-- What the code-health pass stores per repository: the file changes of the
-- main branch's first-parent history, and the numbers a measure run reports
-- for a commit.
CREATE TABLE IF NOT EXISTS code_changes (
	repository text NOT NULL,
	commit text NOT NULL,
	committed_at timestamptz NOT NULL,
	path text NOT NULL,
	previous_path text,
	added integer NOT NULL,
	deleted integer NOT NULL,
	PRIMARY KEY (repository, commit, path)
);
CREATE INDEX IF NOT EXISTS code_changes_repository_committed_at ON code_changes (repository, committed_at);
CREATE INDEX IF NOT EXISTS code_changes_repository_path ON code_changes (repository, path);
CREATE TABLE IF NOT EXISTS code_numbers (
	repository text NOT NULL,
	commit text NOT NULL,
	measured_at timestamptz NOT NULL,
	metric text NOT NULL,
	path text NOT NULL,
	value double precision NOT NULL,
	unit text NOT NULL DEFAULT '',
	better text NOT NULL DEFAULT '' CHECK (better IN ('', 'lower', 'higher')),
	PRIMARY KEY (repository, commit, metric, path)
);
CREATE INDEX IF NOT EXISTS code_numbers_repository_metric_measured_at ON code_numbers (repository, metric, measured_at);
