-- each firing of an alert, one that files no card too: alerts keeps the newest
-- start of a series alone. cause tells the causes of a rule's events apart, ''
-- for a rule that clears. waited_at is when the project agent chose to wait for
-- its clear, once for each firing. analysis is the card that looks for the
-- cause of the repetition, on the firing it was filed for.
CREATE TABLE IF NOT EXISTS alert_firings (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    repository text NOT NULL,
    rule text NOT NULL,
    cause text NOT NULL,
    fingerprint text NOT NULL,
    event boolean NOT NULL,
    started_at timestamptz NOT NULL,
    ended_at timestamptz,
    waited_at timestamptz,
    analysis text,
    UNIQUE (fingerprint, started_at)
);
CREATE INDEX IF NOT EXISTS alert_firings_rule ON alert_firings (repository, rule, started_at);
