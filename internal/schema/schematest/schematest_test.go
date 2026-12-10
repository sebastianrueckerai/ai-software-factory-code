package schematest

import (
	"database/sql"
	"os"
	"os/exec"
	"strconv"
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

// A database whose comment names a process that is gone is dropped; one of a
// live process and one without the comment stay. DSN comments its database
// with the binary's own process.
func TestTheSweepDropsOnlyTheDatabasesOfGoneProcesses(t *testing.T) {
	db, err := sql.Open("pgx", DSN(t, "schematest_sweep"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var owner string
	if err := db.QueryRow(`SELECT shobj_description(oid, 'pg_database') FROM pg_database WHERE datname = current_database()`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if owner != strconv.Itoa(os.Getpid()) {
		t.Fatalf("DSN's database names owner %q, want this binary %d", owner, os.Getpid())
	}

	ended := exec.Command("true")
	if err := ended.Run(); err != nil {
		t.Fatal(err)
	}
	made := map[string]string{
		dbPrefix + "sweep_gone":    strconv.Itoa(ended.Process.Pid),
		dbPrefix + "sweep_live":    strconv.Itoa(os.Getppid()),
		dbPrefix + "sweep_unowned": "",
	}
	for name, owner := range made {
		for _, stmt := range []string{`DROP DATABASE IF EXISTS "` + name + `"`, `CREATE DATABASE "` + name + `"`} {
			if _, err := db.Exec(stmt); err != nil {
				t.Fatal(err)
			}
		}
		if owner != "" {
			if _, err := db.Exec(`COMMENT ON DATABASE "` + name + `" IS '` + owner + `'`); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() { db.Exec(`DROP DATABASE IF EXISTS "` + name + `"`) })
	}

	dropOrphans(t, db)

	for name, want := range map[string]bool{
		dbPrefix + "sweep_gone":                        false,
		dbPrefix + "sweep_live":                        true,
		dbPrefix + "sweep_unowned":                     true,
		databaseName(callerDir(0), "schematest_sweep"): true,
	} {
		var there bool
		if err := db.QueryRow(`SELECT EXISTS (SELECT FROM pg_database WHERE datname = $1)`, name).Scan(&there); err != nil {
			t.Fatal(err)
		}
		if there != want {
			t.Errorf("%s there = %v, want %v", name, there, want)
		}
	}
}
