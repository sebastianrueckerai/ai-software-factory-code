-- when the update first saw a version of a unit: it moves to a version only
-- after three days, unless the vulnerability scan asks for the unit
CREATE TABLE IF NOT EXISTS update_seen (
    project text NOT NULL,
    unit text NOT NULL,
    version text NOT NULL,
    first_seen timestamptz NOT NULL,
    PRIMARY KEY (project, unit, version)
);
