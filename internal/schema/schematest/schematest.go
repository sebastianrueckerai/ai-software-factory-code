// Package schematest gives each test package its own Postgres database on
// the server of FACTORYD_TEST_DATABASE_URL, so packages that migrate and
// wipe tables run in parallel without meeting each other's rows.
package schematest

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema"
)

// taken is a database's DSN and the run of the test that created it; for
// a migrated one also its pool and the rows the migrations seeded.
type taken struct {
	dsn  string
	by   testing.TB
	db   *sql.DB
	seed seed
}

// seed is the tables the migrations filled and their rows, as JSON.
type seed struct {
	tables []string
	rows   []string
	sum    string
}

var (
	mu    sync.Mutex
	fresh = map[string]taken{}
	sweep sync.Once
)

const (
	// Lock names the advisory lock of the server under which a binary makes
	// and sweeps databases.
	Lock = "schematest-template"
	// dbPrefix names every test database.
	dbPrefix = "factory_test_"
	// templatePrefix names the migrated templates, one per hash of the
	// migrations.
	templatePrefix = "factory_template_"
	// templateIdle is how long a template of other migrations stays unused
	// before a run drops it.
	templateIdle = time.Hour
)

// databaseName is the database of name for tests in the package directory
// dir: the directory's hash keeps two packages that pick the same name
// apart. Postgres cuts identifiers at 63 bytes; the name gives way, not the hash.
func databaseName(dir, name string) string {
	sum := sha256.Sum256([]byte(dir))
	hash := hex.EncodeToString(sum[:4])
	if room := 63 - len(dbPrefix) - len(hash) - 1; len(name) > room {
		name = name[:room]
	}
	return dbPrefix + name + "_" + hash
}

// packageDir is the directory of the package under test: go test runs
// each package's binary there, so a helper package gets its caller's.
func packageDir(t testing.TB) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// DSN is database factory_test_<name>_<hash of the package directory>, or
// factory_test_<process>_<name>_<hash> while a live run of the same package
// holds that one. It is dropped and created empty at its first use in the
// test binary, and again when the test of that first use runs once more (go
// test -count). The test fails without FACTORYD_TEST_DATABASE_URL.
func DSN(t testing.TB, name string) string {
	t.Helper()
	return create(t, packageDir(t), name, false).dsn
}

// Empty is DSN's database made migrated, as a copy of a template the run
// migrates once for every package, and emptied at each call: every table
// the migrations left empty is truncated, every other gets back the rows
// they seeded, and every sequence restarts. It answers the DSN and a pool
// on it that the binary shares, which no test closes. A test that alters
// the schema restores it.
func Empty(t testing.TB, name string) (string, *sql.DB) {
	t.Helper()
	c := create(t, packageDir(t), name, true)
	// #nosec G202 -- the names are the test database's own tables, read from its catalog
	wipe := `DO $$ DECLARE r record; filled boolean; names text := ''; BEGIN
		FOR r IN SELECT tablename FROM pg_tables WHERE schemaname = 'public' AND tablename <> ALL ('{` + strings.Join(c.seed.tables, ",") + `}') LOOP
			EXECUTE format('SELECT EXISTS (SELECT FROM %I)', r.tablename) INTO filled;
			IF filled THEN names := names || format(', %I', r.tablename); END IF;
		END LOOP;
		IF names <> '' THEN EXECUTE 'TRUNCATE ' || substr(names, 3) || ' CASCADE'; END IF;
		FOR r IN SELECT sequencename FROM pg_sequences WHERE schemaname = 'public' AND last_value IS NOT NULL LOOP
			EXECUTE format('ALTER SEQUENCE %I RESTART', r.sequencename);
		END LOOP; END $$`
	// a turn a test before left running can hold a table the wipe waits for,
	// and wait for one the wipe holds: Postgres ends one of the two, and the
	// wipe runs again
	var err error
	for range 5 {
		var pe *pgconn.PgError
		if _, err = c.db.Exec(wipe); !errors.As(err, &pe) || pe.Code != "40P01" {
			break
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	if sum := c.seed.read(t, c.db); sum != c.seed.sum {
		c.seed.restore(t, c.db)
	}
	return c.dsn, c.db
}

// seeded reads the tables the migrations filled in db, and their rows.
func seeded(t testing.TB, db *sql.DB) seed {
	t.Helper()
	var s seed
	rows, err := db.Query(`SELECT tablename FROM pg_tables WHERE schemaname = 'public'
		AND (xpath('/row/e/text()', query_to_xml(format('SELECT EXISTS (SELECT FROM %I) AS e', tablename), false, true, '')))[1]::text = 'true'
		ORDER BY tablename`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatal(err)
		}
		s.tables = append(s.tables, table)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	_ = rows.Close() // rows.Err above holds any error of the read
	for _, table := range s.tables {
		var all string
		if err := db.QueryRow(`SELECT json_agg(t)::text FROM "` + table + `" t`).Scan(&all); err != nil { // #nosec G202 -- the name is a table of the test database's own catalog
			t.Fatal(err)
		}
		s.rows = append(s.rows, all)
	}
	s.sum = s.read(t, db)
	return s
}

// read is a sum of the rows of the seeded tables in db.
func (s seed) read(t testing.TB, db *sql.DB) string {
	t.Helper()
	parts := make([]string, len(s.tables))
	for i, table := range s.tables {
		parts[i] = `(SELECT json_agg(t)::text FROM "` + table + `" t)`
	}
	var sum string
	if err := db.QueryRow(`SELECT md5(concat_ws(',', ` + strings.Join(parts, ", ") + `))`).Scan(&sum); err != nil { // #nosec G202 -- the names are the test database's own tables, read from its catalog
		t.Fatal(err)
	}
	return sum
}

// restore gives the seeded tables of db back their seeded rows.
func (s seed) restore(t testing.TB, db *sql.DB) {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after the commit
	if _, err := tx.Exec(`TRUNCATE "` + strings.Join(s.tables, `", "`) + `" CASCADE`); err != nil {
		t.Fatal(err)
	}
	for i, table := range s.tables {
		// #nosec G202 -- a table of the test database's own catalog
		if _, err := tx.Exec(`INSERT INTO "`+table+`" SELECT * FROM json_populate_recordset(NULL::"`+table+`", $1)`, s.rows[i]); err != nil {
			t.Fatalf("restore %s: %v", table, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// create is the database of name for tests in dir, made at its first use
// in the binary and again in the next run of that use's test, as a copy of
// the migrated template when migrated is set.
func create(t testing.TB, dir, name string, migrated bool) taken {
	t.Helper()
	base := os.Getenv("FACTORYD_TEST_DATABASE_URL")
	if base == "" {
		t.Fatal("FACTORYD_TEST_DATABASE_URL not set: run `scripts/pg-test.sh go test ./...` or `make test`")
	}
	mu.Lock()
	defer mu.Unlock()
	c, ok := fresh[name]
	if ok && (c.by == t || c.by.Name() != t.Name()) {
		if migrated != (c.db != nil) {
			t.Fatalf("database %s is taken both by DSN and by Empty", name)
		}
		return c
	}
	if ok && c.db != nil {
		c.db.Close() // #nosec G104 -- the database is dropped next
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("FACTORYD_TEST_DATABASE_URL: %v", err)
	}
	db, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// One binary at a time sweeps, makes its database and names itself as the owner. A sweep beside that would
	// read the owner of a run before, which is gone, and drop the database that this binary has just made.
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close() // #nosec G104 -- db.Close then ends the session, and with it the lock
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(hashtext('`+Lock+`'))`); err != nil {
		t.Fatal(err)
	}
	sweep.Do(func() { dropOrphans(t, conn) })
	dbName, owner := databaseName(dir, name), strconv.Itoa(os.Getpid())
	var holder string
	if err := conn.QueryRowContext(ctx, `SELECT coalesce(max(split_part(shobj_description(oid, 'pg_database'), ' ', 1)), '') FROM pg_database WHERE datname = $1`, dbName).Scan(&holder); err != nil {
		t.Fatal(err)
	}
	if holder != "" && !gone(holder) { // another run of this package goes on beside this one
		dbName = databaseName(dir, owner+"_"+name)
	}
	if migrated {
		owner += " " + fromTemplate(t, conn, *u, dbName)
	} else {
		for _, stmt := range []string{`DROP DATABASE IF EXISTS "` + dbName + `" WITH (FORCE)`, `CREATE DATABASE "` + dbName + `"`} {
			if _, err := conn.ExecContext(ctx, stmt); err != nil {
				t.Fatalf("%s: %v", stmt, err)
			}
		}
	}
	for _, stmt := range []string{
		`COMMENT ON DATABASE "` + dbName + `" IS '` + owner + `'`,
		// No test outlives a crash of the server: commits need not wait for the disk.
		`ALTER DATABASE "` + dbName + `" SET synchronous_commit = off`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	u.Path = "/" + dbName
	c = taken{dsn: u.String(), by: t}
	if migrated {
		if c.db, err = sql.Open("pgx", c.dsn); err != nil {
			t.Fatal(err)
		}
		c.seed = tmpl.seed
	}
	fresh[name] = c
	return c
}

// tmpl is the migrated template as the binary first read it: its name,
// the rows its migrations seeded and a fingerprint of its schema.
var tmpl struct {
	name, schema string
	seed         seed
}

// fromTemplate makes database name a copy of the template of the
// migrations on disk and answers the template's name. It builds the
// template when the server lacks it, and keeps a copy that an earlier run
// left when the copy's process is gone and its schema is the template's:
// a DROP DATABASE waits for the server's disk. create holds Lock, so the
// package binaries of a run build the template once. It also drops the
// templates and copies of other migrations that no run used for
// templateIdle, and the half-built template of a killed run.
func fromTemplate(t testing.TB, conn *sql.Conn, server url.URL, name string) string {
	t.Helper()
	ctx := context.Background()
	exec := func(stmt string) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	open := func(name string) *sql.DB {
		t.Helper()
		server.Path = "/" + name
		d, err := sql.Open("pgx", server.String())
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	tpl := templatePrefix + migrationsHash(t)
	rows, err := conn.QueryContext(ctx, `SELECT datname, coalesce(shobj_description(oid, 'pg_database'), '') FROM pg_database
		WHERE starts_with(datname, $1) OR starts_with(datname, $2)`, templatePrefix, dbPrefix)
	if err != nil {
		t.Fatal(err)
	}
	built, kept := false, ""
	var stale []string
	for rows.Next() {
		var d, comment string
		if err := rows.Scan(&d, &comment); err != nil {
			t.Fatal(err)
		}
		owner, from, copied := strings.Cut(comment, " ")
		at, err := strconv.ParseInt(comment, 10, 64)
		switch {
		case d == tpl:
			built = true
		case copied && d == name && from == tpl && gone(owner):
			kept = d
		case copied && from != tpl && gone(owner):
			stale = append(stale, d)
		case strings.HasPrefix(d, templatePrefix) && (err != nil || time.Since(time.Unix(at, 0)) > templateIdle):
			stale = append(stale, d)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	_ = rows.Close() // rows.Err above holds any error of the read
	for _, d := range stale {
		exec(`DROP DATABASE IF EXISTS "` + d + `" WITH (FORCE)`)
	}
	if !built {
		build := tpl + "_build"
		exec(`CREATE DATABASE "` + build + `"`)
		bdb := open(build)
		err := schema.Migrate(ctx, bdb)
		bdb.Close() // #nosec G104 -- the rename below waits for the database's sessions to end
		if err != nil {
			t.Fatalf("migrate the template: %v", err)
		}
		exec(`ALTER DATABASE "` + build + `" RENAME TO "` + tpl + `"`)
	}
	if tmpl.name != tpl {
		tdb := open(tpl)
		tmpl.name, tmpl.schema, tmpl.seed = tpl, fingerprint(t, tdb), seeded(t, tdb)
		tdb.Close() // #nosec G104 -- a copy needs the template without sessions
	}
	exec(`COMMENT ON DATABASE "` + tpl + `" IS '` + strconv.FormatInt(time.Now().Unix(), 10) + `'`)
	if kept != "" {
		kdb := open(kept)
		same := fingerprint(t, kdb) == tmpl.schema
		kdb.Close() // #nosec G104 -- read only
		if same {
			return tpl
		}
	}
	exec(`DROP DATABASE IF EXISTS "` + name + `" WITH (FORCE)`)
	exec(`CREATE DATABASE "` + name + `" TEMPLATE "` + tpl + `"`)
	return tpl
}

// gone reports whether the process of pid has ended, or is this one.
func gone(pid string) bool {
	n, err := strconv.Atoi(pid)
	return err == nil && n > 0 && (n == os.Getpid() || syscall.Kill(n, 0) == syscall.ESRCH)
}

// fingerprint is a hash of db's schema: its columns, constraints and
// indexes.
func fingerprint(t testing.TB, db *sql.DB) string {
	t.Helper()
	var sum string
	if err := db.QueryRow(`SELECT md5(coalesce(string_agg(x, ',' ORDER BY x), '')) FROM (
		SELECT table_name || '.' || column_name || ' ' || data_type || ' ' || is_nullable || ' ' || coalesce(column_default, '') AS x
			FROM information_schema.columns WHERE table_schema = 'public'
		UNION ALL SELECT conrelid::regclass::text || ' ' || conname || ' ' || pg_get_constraintdef(oid) FROM pg_constraint WHERE connamespace = 'public'::regnamespace
		UNION ALL SELECT indexdef FROM pg_indexes WHERE schemaname = 'public') s`).Scan(&sum); err != nil {
		t.Fatal(err)
	}
	return sum
}

// migrationsHash is a hash of the migrations' files on disk.
func migrationsHash(t testing.TB) string {
	t.Helper()
	_, file, _, _ := runtime.Caller(0)
	internal := filepath.Dir(filepath.Dir(filepath.Dir(file)))
	h := sha256.New()
	for _, root := range []string{"schema/migrations", "policy/schema.sql"} {
		if err := filepath.WalkDir(filepath.Join(internal, root), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(p) // #nosec G304 G122 -- a file of this repository's migrations
			if err != nil {
				return err
			}
			h.Write([]byte(p[len(internal):] + "\x00"))
			h.Write(b)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

// dropOrphans drops every test database whose comment names a process that
// is gone, but for a copy of the template under its folder's name, which the
// next run keeps: go test runs one binary per package, and the databases a binary
// made outlive it. Without the sweep a run's databases pile up on the
// server, 142 of about 11 MB each in a CI pod's /tmp of 4 GiB. A database
// with no such comment is left alone. create holds Lock.
func dropOrphans(t testing.TB, conn *sql.Conn) {
	t.Helper()
	ctx := context.Background()
	rows, err := conn.QueryContext(ctx, `SELECT datname, coalesce(shobj_description(oid, 'pg_database'), '') FROM pg_database WHERE starts_with(datname, $1)`, dbPrefix)
	if err != nil {
		t.Fatal(err)
	}
	var orphans []string
	for rows.Next() {
		var name, owner string
		if err := rows.Scan(&name, &owner); err != nil {
			t.Fatal(err)
		}
		pid, _, copied := strings.Cut(owner, " ")
		if gone(pid) && (!copied || strings.HasPrefix(name, dbPrefix+pid+"_")) {
			orphans = append(orphans, name)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	_ = rows.Close() // rows.Err above holds any error of the read
	for _, name := range orphans {
		if _, err := conn.ExecContext(ctx, `DROP DATABASE IF EXISTS "`+name+`" WITH (FORCE)`); err != nil {
			t.Fatal(err)
		}
	}
}
