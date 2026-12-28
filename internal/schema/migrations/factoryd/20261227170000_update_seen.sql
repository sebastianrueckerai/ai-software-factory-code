-- when the update first saw a version of a unit: it moves to a version only
-- after three days, unless the vulnerability scan asks for the unit. pins name
-- the version exactly, '' where the project's list prints none, and id is their
-- hash. Of a unit whose list prints pins, no version older than main's stays.
CREATE TABLE IF NOT EXISTS update_seen (
    project text NOT NULL,
    id text NOT NULL,
    unit text NOT NULL,
    version text NOT NULL,
    pins text NOT NULL,
    first_seen timestamptz NOT NULL,
    PRIMARY KEY (project, id)
);
