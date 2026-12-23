-- When a poll of the CI spawner first saw each Actions job waiting for a
-- runner: Forgejo's job list carries no time, and this is the job's place
-- in the one line of CI jobs and cards that wait for room. A row lives
-- while the job is listed waiting.
CREATE TABLE IF NOT EXISTS ci_job_waits (
	job_id bigint PRIMARY KEY,
	label text NOT NULL,
	since timestamptz NOT NULL
);
