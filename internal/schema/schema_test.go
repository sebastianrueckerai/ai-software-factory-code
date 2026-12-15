package schema_test

import (
	"bytes"
	"context"
	"database/sql"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// Two binaries booting together (factoryd and the gateway after a roll)
// apply each migration once: one applies them all under the lock, the
// other finds them recorded.
// migrationFiles are the entries of every set's directory, each as <set>/<name>.
func migrationFiles(t *testing.T) []string {
	t.Helper()
	sets, err := os.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, set := range sets {
		entries, err := os.ReadDir(filepath.Join("migrations", set.Name()))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			names = append(names, set.Name()+"/"+e.Name())
		}
	}
	if len(names) == 0 {
		t.Fatal("no migrations")
	}
	return names
}

// Migrate applies every migration to an empty database once, whatever the shape of its SQL,
// while two binaries boot together after a roll: the second finds the schema up to date.
func TestConcurrentMigratorsApplyEachFileOnce(t *testing.T) {
	dsn := schematest.DSN(t, "schema")
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	// an empty database: the rows other packages' tests leave behind would
	// meet a later migration's check on the re-run
	if _, err := db.ExecContext(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = schema.Migrate(ctx, db)
		}()
	}
	wg.Wait()
	log.SetOutput(os.Stderr)
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("migrate = %v", errs)
	}
	names := migrationFiles(t)
	out := buf.String()
	for _, name := range names {
		if n := strings.Count(out, "migration "+name+" applied"); n != 1 {
			t.Fatalf("%s applied %d times, want once:\n%s", name, n, out)
		}
	}
	if n := strings.Count(out, "migrations up to date"); n != 1 {
		t.Fatalf("up to date logged %d times, want once (the second migrator):\n%s", n, out)
	}
	var recorded int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&recorded); err != nil || recorded != len(names) {
		t.Fatalf("recorded = %d, %v; want %d", recorded, err, len(names))
	}
}
