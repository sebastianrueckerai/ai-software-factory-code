-- factory_reader reads live_sessions by its columns, so a new column needs
-- its own grant.
DO $$
BEGIN
  IF EXISTS (SELECT FROM pg_roles WHERE rolname = 'factory_reader') THEN
    GRANT SELECT (briefed) ON live_sessions TO factory_reader;
  END IF;
END $$;
