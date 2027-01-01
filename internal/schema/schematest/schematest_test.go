package schematest_test

import (
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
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
	db, err := sql.Open("pgx", schematest.DSN(first, "schematest_rounds"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`CREATE TABLE marks (id int PRIMARY KEY)`); err != nil {
		t.Fatal(err)
	}
	has := func(tb testing.TB) bool {
		db, err := sql.Open("pgx", schematest.DSN(tb, "schematest_rounds"))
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

// Empty's databases are copies of one migrated template: a second one
// holds the same tables and the same migration records, stamped when the
// template was migrated. A call empties what the test before wrote and
// gives the rows the migrations seeded back. The next run keeps the copy
// while its schema is the template's, and copies afresh once it is not.
func TestEmptyCopiesOneMigratedTemplate(t *testing.T) {
	open := func(name string) *sql.DB {
		_, db := schematest.Empty(t, name)
		return db
	}
	read := func(db *sql.DB, query string) (s string) {
		if err := db.QueryRow(query).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	const shape = `SELECT (SELECT string_agg(tablename, ',' ORDER BY tablename) FROM pg_tables WHERE schemaname = 'public')
		|| (SELECT string_agg(name || applied_at::text, ',' ORDER BY name) FROM schema_migrations)`
	const state = `SELECT concat_ws(';', (SELECT count(*) FROM tasks), (SELECT json_agg(c) FROM freeze_cursor c),
		(SELECT string_agg(name, ',' ORDER BY name) FROM projects))`
	first, second := open("schematest_first"), open("schematest_second")
	if a, b := read(first, shape), read(second, shape); a != b || !strings.Contains(a, "tasks") {
		t.Fatalf("the copies differ or miss the tasks table:\n%.300s\n%.300s", a, b)
	}
	seeded := read(first, state)
	if _, err := first.Exec(`INSERT INTO tasks (id, budget_eur, spent_eur, status, repository, track) VALUES ('t1', 5, 0, 'running', 'o/app', 'direct');
		UPDATE freeze_cursor SET cursor = cursor + 7; DELETE FROM projects`); err != nil {
		t.Fatal(err)
	}
	open("schematest_first")
	if got := read(first, state); got != seeded || !strings.HasPrefix(got, "0;") {
		t.Fatalf("after Empty: %s, want %s", got, seeded)
	}
	const oid = `SELECT oid::text FROM pg_database WHERE datname = current_database()`
	copied := read(first, oid)
	if _, err := first.Exec(`INSERT INTO tasks (id, budget_eur, spent_eur, status, repository, track) VALUES ('t2', 5, 0, 'running', 'o/app', 'direct')`); err != nil {
		t.Fatal(err)
	}
	_, next := schematest.Empty(&run{t, t.Name()}, "schematest_first")
	if got, at := read(next, state), read(next, oid); at != copied || got != seeded {
		t.Fatalf("the next run: database %s with %s, want %s kept with %s", at, got, copied, seeded)
	}
	if _, err := next.Exec(`ALTER TABLE tasks ADD COLUMN schematest_extra int`); err != nil {
		t.Fatal(err)
	}
	_, last := schematest.Empty(&run{t, t.Name()}, "schematest_first")
	if at, extra := read(last, oid), read(last, `SELECT count(*)::text FROM information_schema.columns WHERE column_name = 'schematest_extra'`); at == copied || extra != "0" {
		t.Fatalf("after a schema change: database %s (was %s), %s extra columns", at, copied, extra)
	}
}

// A database's name carries the hash of its package directory, and a long name gives way to
// Postgres's 63 bytes, not the hash.
func TestDatabaseNameKeepsThePackageHash(t *testing.T) {
	name := func(n string) string {
		u, err := url.Parse(schematest.DSN(t, n))
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimPrefix(u.Path, "/")
	}
	short, long := name("schematest_name"), name(strings.Repeat("n", 100))
	hash := regexp.MustCompile(`_[0-9a-f]{8}$`)
	if !regexp.MustCompile(`^factory_test_([0-9]+_)?schematest_name_[0-9a-f]{8}$`).MatchString(short) {
		t.Fatalf("name %q is not factory_test_schematest_name_<8 hex>", short)
	}
	if len(long) != 63 || !hash.MatchString(long) || long[len(long)-8:] != short[len(short)-8:] {
		t.Fatalf("long name %q (%d bytes), want 63 bytes ending in the hash of %q", long, len(long), short)
	}
}

// A second run of a package beside a live one gets databases of its own and leaves those of the first. They
// end with it: the next binary's sweep drops them, also the copies of the template.
func TestASecondRunOfAPackageTakesItsOwnDatabases(t *testing.T) {
	dsn, copied := schematest.Empty(t, "schematest_copied")
	plain, err := sql.Open("pgx", schematest.DSN(t, "schematest_plain"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { plain.Close() })
	if os.Getenv("SCHEMATEST_BESIDE_CHILD") != "" {
		t.Logf("took %s", dsn)
		return
	}
	for _, db := range []*sql.DB{copied, plain} {
		if _, err := db.Exec(`CREATE TABLE marks (id int)`); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if _, err := copied.Exec(`DROP TABLE marks`); err != nil {
			t.Error(err)
		}
	})
	beside := func() (pid int) {
		child := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1", "-test.v")
		child.Env = append(os.Environ(), "SCHEMATEST_BESIDE_CHILD=1")
		out, err := child.CombinedOutput()
		if name := fmt.Sprintf("/factory_test_%d_schematest_copied_", child.Process.Pid); err != nil || !strings.Contains(string(out), name) {
			t.Fatalf("%v\n%s\nwant a run that took %s", err, out, name)
		}
		return child.Process.Pid
	}
	first := beside()
	beside()
	for _, db := range []*sql.DB{copied, plain} {
		var marks bool
		var left int
		if err := db.QueryRow(`SELECT to_regclass('marks') IS NOT NULL, (SELECT count(*) FROM pg_database WHERE starts_with(datname, $1))`,
			fmt.Sprintf("factory_test_%d_", first)).Scan(&marks, &left); err != nil {
			t.Fatal(err)
		}
		if !marks || left != 0 {
			t.Errorf("after two runs beside this one: its table stands %v, %d databases of the ended run stand; want true and 0", marks, left)
		}
	}
}

// The first DSN of a test binary drops every database whose comment names a process that is
// gone; one of a live process and one without the comment stay. So does one that a live process takes over
// from a gone one while the sweep waits for its turn. DSN comments its database with the binary's own
// process. Every name carries this process, as several runs share a server.
func TestTheSweepDropsOnlyTheDatabasesOfGoneProcesses(t *testing.T) {
	if os.Getenv("SCHEMATEST_SWEEP_CHILD") != "" {
		db, err := sql.Open("pgx", schematest.DSN(t, fmt.Sprintf("schematest_sweep_%d", os.Getpid())))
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
		return
	}
	db, err := sql.Open("pgx", os.Getenv("FACTORYD_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() }) // after the drops below
	ended := exec.Command("true")
	if err := ended.Run(); err != nil {
		t.Fatal(err)
	}
	turn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := turn.ExecContext(t.Context(), `SELECT pg_advisory_lock(hashtext('`+schematest.Lock+`'))`); err != nil {
		t.Fatal(err)
	}
	prefix := fmt.Sprintf("factory_test_sweep_%d_", os.Getpid())
	made := map[string]string{
		prefix + "gone":    strconv.Itoa(ended.Process.Pid),
		prefix + "taken":   strconv.Itoa(ended.Process.Pid),
		prefix + "live":    strconv.Itoa(os.Getpid()),
		prefix + "unowned": "",
	}
	for name, owner := range made {
		if _, err := db.Exec(`CREATE DATABASE "` + name + `"`); err != nil {
			t.Fatal(err)
		}
		if owner != "" {
			if _, err := db.Exec(`COMMENT ON DATABASE "` + name + `" IS '` + owner + `'`); err != nil {
				t.Fatal(err)
			}
		}
		t.Cleanup(func() {
			if _, err := db.Exec(`DROP DATABASE IF EXISTS "` + name + `"`); err != nil {
				t.Error(err)
			}
		})
	}
	child := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1")
	child.Env = append(os.Environ(), "SCHEMATEST_SWEEP_CHILD=1", "PGAPPNAME="+prefix)
	ends := make(chan error, 1)
	var out []byte
	go func() {
		var err error
		out, err = child.CombinedOutput()
		ends <- err
	}()
	for waits := false; !waits; time.Sleep(20 * time.Millisecond) {
		select {
		case err := <-ends:
			t.Fatalf("the sweep ran beside a binary that had the turn: %v\n%s", err, out)
		default:
		}
		if err := db.QueryRow(`SELECT EXISTS (SELECT FROM pg_stat_activity WHERE application_name = $1 AND wait_event = 'advisory')`, prefix).Scan(&waits); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`COMMENT ON DATABASE "` + prefix + `taken" IS '` + strconv.Itoa(os.Getpid()) + `'`); err != nil {
		t.Fatal(err)
	}
	if _, err := turn.ExecContext(t.Context(), `SELECT pg_advisory_unlock_all()`); err != nil {
		t.Fatal(err)
	}
	if err := <-ends; err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for name, want := range map[string]bool{prefix + "gone": false, prefix + "taken": true, prefix + "live": true, prefix + "unowned": true} {
		var there bool
		if err := db.QueryRow(`SELECT EXISTS (SELECT FROM pg_database WHERE datname = $1)`, name).Scan(&there); err != nil {
			t.Fatal(err)
		}
		if there != want {
			t.Errorf("%s there = %v, want %v", name, there, want)
		}
	}
}
