// Package schematest gives each test package its own Postgres database on
// the server of FACTORYD_TEST_DATABASE_URL, so packages that migrate and
// wipe tables run in parallel without meeting each other's rows.
package schematest

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// taken is a database's DSN and the run of the test that created it.
type taken struct {
	dsn string
	by  testing.TB
}

var (
	mu    sync.Mutex
	fresh = map[string]taken{}
	sweep sync.Once
)

// dbPrefix names every test database.
const dbPrefix = "factory_test_"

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

// callerDir is the directory of the test file skip frames up.
func callerDir(skip int) string {
	_, file, _, _ := runtime.Caller(skip + 1)
	return filepath.Dir(file)
}

// Scratch is DSN for a database the test drops at its end, for a test
// binary that makes many: a server holds only so many.
func Scratch(t testing.TB, name string) string {
	t.Helper()
	dir := callerDir(1)
	dsn := dsnIn(t, dir, name)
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

// DSN is database factory_test_<name>_<hash of the caller's directory>, dropped and created empty at its
// first use in the test binary, and again when the test of that first use
// runs once more (go test -count). The test fails without
// FACTORYD_TEST_DATABASE_URL.
func DSN(t testing.TB, name string) string {
	t.Helper()
	return dsnIn(t, callerDir(1), name)
}

func dsnIn(t testing.TB, dir, name string) string {
	t.Helper()
	base := os.Getenv("FACTORYD_TEST_DATABASE_URL")
	if base == "" {
		t.Fatal("FACTORYD_TEST_DATABASE_URL not set: run `scripts/pg-test.sh go test ./...` or `make test`")
	}
	mu.Lock()
	defer mu.Unlock()
	if c, ok := fresh[name]; ok && (c.by == t || c.by.Name() != t.Name()) {
		return c.dsn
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
	for _, stmt := range []string{
		`DROP DATABASE IF EXISTS "` + dbName + `" WITH (FORCE)`,
		`CREATE DATABASE "` + dbName + `"`,
		`COMMENT ON DATABASE "` + dbName + `" IS '` + strconv.Itoa(os.Getpid()) + `'`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	u.Path = "/" + dbName
	fresh[name] = taken{u.String(), t}
	return u.String()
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
