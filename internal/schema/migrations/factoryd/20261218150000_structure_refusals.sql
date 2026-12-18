-- The refusals of structure rules that a card met: in a session's failed checks and in a red CI run.
CREATE TABLE IF NOT EXISTS structure_refusals (
    id bigserial PRIMARY KEY,
    task_id text NOT NULL,
    repository text NOT NULL,
    rule text NOT NULL,
    source text NOT NULL CHECK (source IN ('session', 'ci')),
    commit text NOT NULL DEFAULT '',
    seen_at timestamptz NOT NULL,
    text text NOT NULL
);
CREATE INDEX IF NOT EXISTS structure_refusals_task_rule ON structure_refusals (task_id, rule);
CREATE INDEX IF NOT EXISTS structure_refusals_repository_seen ON structure_refusals (repository, seen_at);
