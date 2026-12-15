package console

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

var rigStores sync.Map // test name to *factoryd.PGStore

// rigStore is the package's one Postgres database, emptied for the test:
// every table that holds a row is truncated, but the migrations' own and
// the cursors they seed, and every sequence they own that moved starts
// again at 1. A test that asks again, or a subtest of a test that asked,
// gets the same store as it stands.
func rigStore(t *testing.T) *factoryd.PGStore {
	t.Helper()
	for name := t.Name(); ; {
		if s, ok := rigStores.Load(name); ok {
			return s.(*factoryd.PGStore)
		}
		i := strings.LastIndex(name, "/")
		if i < 0 {
			break
		}
		name = name[:i]
	}
	s, err := factoryd.OpenStore(context.Background(), schematest.DSN(t, "console"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		rigStores.Delete(t.Name())
		s.Close()
	})
	if _, err := s.DB().ExecContext(context.Background(), `DO $$ DECLARE r record; filled boolean; BEGIN
		FOR r IN SELECT tablename FROM pg_tables WHERE schemaname = 'public'
			AND tablename NOT IN ('schema_migrations', 'backfills', 'freeze_cursor', 'routine_merge_cursor') LOOP
			EXECUTE format('SELECT EXISTS (SELECT 1 FROM %I)', r.tablename) INTO filled;
			IF filled THEN EXECUTE format('TRUNCATE %I CASCADE', r.tablename); END IF;
		END LOOP;
		FOR r IN SELECT q.schemaname, q.sequencename FROM pg_sequences q
			JOIN pg_class s ON s.relname = q.sequencename AND s.relkind = 'S'
			JOIN pg_depend d ON d.objid = s.oid AND d.deptype IN ('a', 'i')
			JOIN pg_class o ON o.oid = d.refobjid
			WHERE q.schemaname = 'public' AND q.last_value IS NOT NULL
			AND o.relname NOT IN ('schema_migrations', 'backfills', 'freeze_cursor', 'routine_merge_cursor') LOOP
			EXECUTE format('ALTER SEQUENCE %I.%I RESTART', r.schemaname, r.sequencename);
		END LOOP; END $$`); err != nil {
		t.Fatal(err)
	}
	rigStores.Store(t.Name(), s)
	return s
}
