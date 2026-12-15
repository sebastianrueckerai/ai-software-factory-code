package upkeep_test

import (
	"context"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// upkeepStore is the package's one Postgres database, emptied: each table
// that holds a row is truncated, but the migrations' own and the cursors
// they seed. A migration a test makes once costs a second under -race.
func upkeepStore(t *testing.T) (*factoryd.PGStore, string) {
	t.Helper()
	dsn := schematest.DSN(t, "upkeep")
	s, err := factoryd.OpenStore(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if _, err := s.DB().ExecContext(context.Background(), `DO $$ DECLARE r record; filled boolean; BEGIN
		FOR r IN SELECT tablename FROM pg_tables WHERE schemaname = 'public'
			AND tablename NOT IN ('schema_migrations', 'backfills', 'freeze_cursor', 'routine_merge_cursor') LOOP
			EXECUTE format('SELECT EXISTS (SELECT 1 FROM %I)', r.tablename) INTO filled;
			IF filled THEN EXECUTE format('TRUNCATE %I RESTART IDENTITY CASCADE', r.tablename); END IF;
		END LOOP; END $$`); err != nil {
		t.Fatal(err)
	}
	return s, dsn
}
