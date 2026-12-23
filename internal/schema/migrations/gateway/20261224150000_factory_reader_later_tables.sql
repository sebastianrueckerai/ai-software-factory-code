-- factory_reader reads every table a later migration adds, as it reads the
-- tables of its own migration: the migrating role grants it SELECT on each
-- new table by default. A table that holds a credential takes the grant
-- back in its own migration. The three tables added since that migration
-- get the grant here, which a database migrated in one run already holds.
DO $$
BEGIN
  IF EXISTS (SELECT FROM pg_roles WHERE rolname = 'factory_reader') THEN
    ALTER DEFAULT PRIVILEGES IN SCHEMA public GRANT SELECT ON TABLES TO factory_reader;
    GRANT SELECT ON plan_draft_items, plan_intent, ci_job_waits TO factory_reader;
  END IF;
END $$;
