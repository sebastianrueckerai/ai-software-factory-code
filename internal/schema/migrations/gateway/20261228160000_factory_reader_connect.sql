-- factory_reader may connect to the factory's database, gateway
-- (k8s/database.yaml). CloudNativePG from 1.31 on makes a database that lets no
-- role but its owner connect, so the right that every role had before is granted
-- here by name. GRANT takes the database's name and no expression, so a database
-- of another name, as a test's, keeps what it has.
DO $$
BEGIN
  IF current_database() = 'gateway' AND EXISTS (SELECT FROM pg_roles WHERE rolname = 'factory_reader') THEN
    GRANT CONNECT ON DATABASE gateway TO factory_reader;
  END IF;
END $$;
