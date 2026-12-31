-- projects.read_token_hash, host_key_hash, staging_hash: a project's
-- repository holds no Actions secret of the factory's any more, so nothing
-- reads or writes the columns.
ALTER TABLE projects DROP COLUMN IF EXISTS read_token_hash, DROP COLUMN IF EXISTS host_key_hash, DROP COLUMN IF EXISTS staging_hash;
