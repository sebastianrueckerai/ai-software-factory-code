package schematest

import (
	"database/sql"
	"strings"
	"testing"
)

// run is one run of a test of name, as go test -count gives each run a new t.
type run struct {
	testing.TB
	name string
}

func (r *run) Name() string { return r.name }

// A database stays for every test of the binary, and is created empty again
// when the test that first took it runs again: the next round of -count.
func TestDSNIsEmptyAgainInTheNextRunOfItsTest(t *testing.T) {
	first := &run{t, "TestOwner"}
	db, err := sql.Open("pgx", DSN(first, "schematest_rounds"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE marks (id int PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	has := func(tb testing.TB) bool {
		db, err := sql.Open("pgx", DSN(tb, "schematest_rounds"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var ok bool
		if err := db.QueryRow(`SELECT to_regclass('marks') IS NOT NULL`).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !has(first) {
		t.Fatal("the same run of the test lost its table")
	}
	if !has(&run{t, "TestOther"}) {
		t.Fatal("another test of the binary lost the table")
	}
	db.Close()
	if has(&run{t, "TestOwner"}) {
		t.Fatal("the next run of the test that took the database found the table of the run before")
	}
}

func TestDatabaseNameIsScopedToThePackageDirectory(t *testing.T) {
	a := databaseName("/repo/internal/factoryd", "factoryd")
	b := databaseName("/repo/internal/factoryd/pg", "factoryd")
	if a == b {
		t.Fatalf("two directories share %q", a)
	}
	if again := databaseName("/repo/internal/factoryd", "factoryd"); again != a {
		t.Fatalf("same directory gave %q then %q", a, again)
	}
	for _, n := range []string{a, b} {
		if !strings.HasPrefix(n, "factory_test_factoryd_") || len(n) != len("factory_test_factoryd_")+8 {
			t.Fatalf("name %q is not factory_test_factoryd_<8 hex>", n)
		}
	}
}

func TestDatabaseNameStaysWithinPostgresLimit(t *testing.T) {
	n := databaseName("/repo/x", strings.Repeat("n", 100))
	if len(n) != 63 {
		t.Fatalf("len(%q) = %d, want 63", n, len(n))
	}
	if other := databaseName("/repo/y", strings.Repeat("n", 100)); other == n {
		t.Fatal("the hash was truncated away")
	}
}
