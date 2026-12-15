// Package schematest gives each test package its own Postgres database on
// the server of FACTORYD_TEST_DATABASE_URL, so packages that migrate and
// wipe tables run in parallel without meeting each other's rows.
package schematest

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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

// Scratch is DSN for a database the test drops at its end, for a test
// binary that makes many: a server holds only so many.
func Scratch(t testing.TB, name string) string {
	t.Helper()
	dir := packageDir(t)
	dsn := create(t, dir, name, false).dsn
	t.Cleanup(func() {
		mu.Lock()
		delete(fresh, name)
		mu.Unlock()
		db, err := sql.Open("pgx", os.Getenv("FACTORYD_TEST_DATABASE_URL"))
		if err != nil {
			t.Error(err)
			return
		}
		defer db.Close()
		if _, err := db.Exec(`DROP DATABASE IF EXISTS "` + databaseName(dir, name) + `" WITH (FORCE)`); err != nil {
			t.Error(err)
		}
	})
	return dsn
}

// DSN is database factory_test_<name>_<hash of the package directory>, dropped and created empty at its
// first use in the test binary, and again when the test of that first use
// runs once more (go test -count). The test fails without
// FACTORYD_TEST_DATABASE_URL.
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
	if _, err := c.db.Exec(`DO $$ DECLARE r record; filled boolean; names text := ''; BEGIN
		FOR r IN SELECT tablename FROM pg_tables WHERE schemaname = 'public' AND tablename <> ALL ('{` + strings.Join(c.seed.tables, ",") + `}') LOOP
			EXECUTE format('SELECT EXISTS (SELECT FROM %I)', r.tablename) INTO filled;
			IF filled THEN names := names || format(', %I', r.tablename); END IF;
		END LOOP;
		IF names <> '' THEN EXECUTE 'TRUNCATE ' || substr(names, 3) || ' CASCADE'; END IF;
		FOR r IN SELECT sequencename FROM pg_sequences WHERE schemaname = 'public' AND last_value IS NOT NULL LOOP
			EXECUTE format('ALTER SEQUENCE %I RESTART', r.sequencename);
		END LOOP; END $$`); err != nil {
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
		if err := db.QueryRow(`SELECT json_agg(t)::text FROM "` + table + `" t`).Scan(&all); err != nil {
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
	if err := db.QueryRow(`SELECT md5(concat_ws(',', ` + strings.Join(parts, ", ") + `))`).Scan(&sum); err != nil {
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
	sweep.Do(func() { dropOrphans(t, db) })
	dbName := databaseName(dir, name)
	if _, err := db.Exec(`DROP DATABASE IF EXISTS "` + dbName + `" WITH (FORCE)`); err != nil {
		t.Fatal(err)
	}
	if migrated {
		fromTemplate(t, db, *u, dbName)
	} else if _, err := db.Exec(`CREATE DATABASE "` + dbName + `"`); err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`COMMENT ON DATABASE "` + dbName + `" IS '` + strconv.Itoa(os.Getpid()) + `'`,
		// No test outlives a crash of the server: commits need not wait for the disk.
		`ALTER DATABASE "` + dbName + `" SET synchronous_commit = off`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	u.Path = "/" + dbName
	c = taken{dsn: u.String(), by: t}
	if migrated {
		if c.db, err = sql.Open("pgx", c.dsn); err != nil {
			t.Fatal(err)
		}
		c.seed = seeded(t, c.db)
	}
	fresh[name] = c
	return c
}

// fromTemplate creates database name as a copy of the template of the
// migrations on disk, building the template first when the server lacks
// it. It works under a lock of the server, so the package binaries of a
// run build the template once, and drops the templates of other
// migrations that no run used for templateIdle and the half-built ones of
// a killed run.
func fromTemplate(t testing.TB, db *sql.DB, server url.URL, name string) {
	t.Helper()
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close() // #nosec G104 -- closing the session also drops its lock
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(hashtext('schematest-template'))`); err != nil {
		t.Fatal(err)
	}
	tpl := templatePrefix + migrationsHash(t)
	rows, err := conn.QueryContext(ctx, `SELECT datname, coalesce(shobj_description(oid, 'pg_database'), '') FROM pg_database WHERE starts_with(datname, $1)`, templatePrefix)
	if err != nil {
		t.Fatal(err)
	}
	built := false
	var stale []string
	for rows.Next() {
		var d, used string
		if err := rows.Scan(&d, &used); err != nil {
			t.Fatal(err)
		}
		at, err := strconv.ParseInt(used, 10, 64)
		switch {
		case d == tpl:
			built = true
		case err != nil || time.Since(time.Unix(at, 0)) > templateIdle:
			stale = append(stale, d)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	_ = rows.Close() // rows.Err above holds any error of the read
	for _, d := range stale {
		if _, err := conn.ExecContext(ctx, `DROP DATABASE IF EXISTS "`+d+`" WITH (FORCE)`); err != nil {
			t.Fatal(err)
		}
	}
	if !built {
		build := tpl + "_build"
		if _, err := conn.ExecContext(ctx, `CREATE DATABASE "`+build+`"`); err != nil {
			t.Fatal(err)
		}
		server.Path = "/" + build
		bdb, err := sql.Open("pgx", server.String())
		if err != nil {
			t.Fatal(err)
		}
		err = schema.Migrate(ctx, bdb)
		bdb.Close() // #nosec G104 -- the rename below waits for the database's sessions to end
		if err != nil {
			t.Fatalf("migrate the template: %v", err)
		}
		if _, err := conn.ExecContext(ctx, `ALTER DATABASE "`+build+`" RENAME TO "`+tpl+`"`); err != nil {
			t.Fatal(err)
		}
	}
	for _, stmt := range []string{
		`CREATE DATABASE "` + name + `" TEMPLATE "` + tpl + `"`,
		`COMMENT ON DATABASE "` + tpl + `" IS '` + strconv.FormatInt(time.Now().Unix(), 10) + `'`,
	} {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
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
			b, err := os.ReadFile(p) // #nosec G304 -- a file of this repository's migrations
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
// is gone: go test runs one binary per package, and the databases a binary
// made outlive it. Without the sweep a run's databases pile up on the
// server, 142 of about 11 MB each in a CI pod's /tmp of 4 GiB. A database
// with no such comment is left alone.
func dropOrphans(t testing.TB, db *sql.DB) {
	t.Helper()
	rows, err := db.Query(`SELECT datname, coalesce(shobj_description(oid, 'pg_database'), '') FROM pg_database WHERE starts_with(datname, $1)`, dbPrefix)
	if err != nil {
		t.Fatal(err)
	}
	var gone []string
	for rows.Next() {
		var name, owner string
		if err := rows.Scan(&name, &owner); err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(owner))
		if err == nil && pid > 0 && syscall.Kill(pid, 0) == syscall.ESRCH {
			gone = append(gone, name)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	_ = rows.Close() // rows.Err above holds any error of the read
	for _, name := range gone {
		if _, err := db.Exec(`DROP DATABASE IF EXISTS "` + name + `" WITH (FORCE)`); err != nil {
			t.Fatal(err)
		}
	}
}
