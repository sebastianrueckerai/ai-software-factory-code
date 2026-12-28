package schema_test

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

const readerRole = "factory_reader"

// readerDB is a scratch database with every migration applied while
// factory_reader exists, so the reader's migration granted what it grants.
func readerDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("pgx", schematest.DSN(t, "schema_reader"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DO $$ BEGIN
		IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = '` + readerRole + `') THEN
			CREATE ROLE factory_reader LOGIN;
		END IF;
	END $$`); err != nil {
		t.Fatal(err)
	}
	if err := schema.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	return db
}

// factory_reader reads a project's name and cannot read its pull token, as
// the database answers the role itself.
func TestFactoryReaderCannotReadATokenColumn(t *testing.T) {
	readerDB(t).Close() // #nosec G104 -- the role connects below
	u, err := url.Parse(schematest.DSN(t, "schema_reader"))
	if err != nil {
		t.Fatal(err)
	}
	// A query parameter wins over the authority's user, as in libpq, so the role goes
	// there and the authority's user goes.
	q := u.Query()
	q.Set("user", readerRole)
	u.RawQuery, u.User = q.Encode(), nil
	as, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer as.Close() // #nosec G104 -- read only
	var who string
	if err := as.QueryRow(`SELECT current_user`).Scan(&who); err != nil || who != readerRole {
		t.Fatalf("connected as %q, want %s: %v", who, readerRole, err)
	}
	var names int
	if err := as.QueryRow(`SELECT count(name) FROM projects`).Scan(&names); err != nil {
		t.Fatalf("as %s, SELECT name FROM projects: %v", readerRole, err)
	}
	var token string
	err = as.QueryRow(`SELECT pull_token FROM projects`).Scan(&token)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" || !strings.Contains(pgErr.Message, "permission denied") {
		t.Fatalf("as %s, SELECT pull_token FROM projects = %v, want permission denied", readerRole, err)
	}
}

// CloudNativePG from 1.31 on makes a database that lets no role but its owner
// connect. The reader's migrations grant it the connection themselves, and a role
// that nobody named stays out. The grant names the database gateway, so the test
// makes one of that name, marks it as its own, and touches no other.
func TestFactoryReaderConnectsToADatabaseClosedToOthers(t *testing.T) {
	const mark = "made by TestFactoryReaderConnectsToADatabaseClosedToOthers"
	base := os.Getenv("FACTORYD_TEST_DATABASE_URL")
	if base == "" {
		t.Fatal("FACTORYD_TEST_DATABASE_URL not set: run `scripts/pg-test.sh go test ./...` or `make test`")
	}
	// the server's own database, where every run meets on the lock
	server, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() }) // #nosec G104 -- the end of the test
	server.SetMaxOpenConns(1)            // one session holds the lock
	exec := func(db *sql.DB, q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	exec(server, `SELECT pg_advisory_lock(hashtext('`+mark+`'))`) // a run beside this one waits
	var stands, ours bool
	if err := server.QueryRow(`SELECT count(*) > 0, coalesce(bool_or(shobj_description(oid, 'pg_database') = $1), false) FROM pg_database WHERE datname = 'gateway'`, mark).Scan(&stands, &ours); err != nil {
		t.Fatal(err)
	}
	if stands && !ours {
		t.Fatal("the test server has a database gateway that this test did not make: remove it or name another server")
	}
	if stands { // of a run that was killed
		exec(server, `DROP DATABASE gateway WITH (FORCE)`)
	}
	exec(server, `CREATE DATABASE gateway`)
	exec(server, `COMMENT ON DATABASE gateway IS '`+mark+`'`)
	t.Cleanup(func() {
		if _, err := server.Exec(`DROP DATABASE gateway WITH (FORCE)`); err != nil {
			t.Error(err)
		}
	})
	exec(server, `REVOKE CONNECT ON DATABASE gateway FROM PUBLIC`)
	exec(server, `DO $$ DECLARE r text; BEGIN
		FOREACH r IN ARRAY ARRAY['factory_reader', 'factory_stranger'] LOOP
			IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = r) THEN EXECUTE format('CREATE ROLE %I LOGIN', r); END IF;
		END LOOP;
	END $$`)
	may := func(role string) (yes bool) {
		t.Helper()
		if err := server.QueryRow(`SELECT has_database_privilege($1, 'gateway', 'CONNECT')`, role).Scan(&yes); err != nil {
			t.Fatal(err)
		}
		return yes
	}
	if may(readerRole) {
		t.Fatal("the reader may connect before the migrations, so this database is not closed as the operator's is")
	}
	u, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/gateway"
	db, err := sql.Open("pgx", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close() // #nosec G104 -- the database goes after it
	if err := schema.Migrate(context.Background(), db); err != nil {
		t.Fatal(err)
	}
	if !may(readerRole) || may("factory_stranger") {
		t.Errorf("after the migrations the reader may connect: %v, another role: %v; want the reader alone", may(readerRole), may("factory_stranger"))
	}
}

// credentialName matches the columns whose name says credential.
var credentialName = regexp.MustCompile(`(?i)token|secret|password|key|access|refresh|csrf`)

// denied is the columns the migration leaves factory_reader unreadable on
// purpose, as table.column: the credentials, and the columns that carry one
// under another name (a chat message's proposal and tool_calls hold the
// press capability, chat_tokens.sealed the encrypted chat token). The
// migration alone decides what the role reads, so the test reads that from
// the database's grants, and this list names what is unreadable by decision
// and not by omission.
var denied = []string{
	"chat_messages.proposal",
	"chat_messages.token",
	"chat_messages.tool_calls",
	"chat_proposals.token",
	"chat_tokens.hash",
	"chat_tokens.sealed",
	"console_sessions.access",
	"console_sessions.csrf",
	"console_sessions.refresh",
	"console_sessions.token_expiry",
	"live_sessions.message_token",
	"project_mirrors.token",
	"projects.chat_token",
	"projects.gate_token",
	"projects.git_token",
	"projects.merge_token",
	"projects.pull_token",
}

// credentialValue is a column name that says it holds a credential, and
// readableHashes are the readable columns of that name that hold a hash:
// a hash is not a credential.
var (
	credentialValue = regexp.MustCompile(`(?i)token|secret|password|csrf|credential|private|sealed`)
	readableHashes  = []string{"projects.read_token_hash", "projects.hook_secret_hash"}
)

// Every column of the schema is decided for factory_reader: the role reads
// it, the deny list names it, or its table is console_sessions, which gets
// no grant at all. A credential column nobody decided and a column the role
// should read but cannot each fail the test. A table the test adds, as a
// later migration would, fails it too, which proves the guard bites.
func TestEveryCredentialColumnIsDecided(t *testing.T) {
	db := readerDB(t)
	defer db.Close() // #nosec G104 -- the schema is read and one scratch table made
	// undecided are the credential columns neither read nor denied, and
	// the other columns the role cannot read
	undecided := func() (credential, unreadable, exposed []string) {
		rows, err := db.Query(`SELECT table_name, column_name, data_type,
			has_column_privilege($1, 'public.' || table_name, column_name, 'SELECT')
			FROM information_schema.columns WHERE table_schema = 'public' ORDER BY table_name, ordinal_position`, readerRole)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close() // #nosec G104 -- rows.Err below holds any error of the read
		for rows.Next() {
			var table, column, dataType string
			var readable bool
			if err := rows.Scan(&table, &column, &dataType, &readable); err != nil {
				t.Fatal(err)
			}
			name := table + "." + column
			switch on := slices.Contains(denied, name); {
			case readable && on:
				t.Errorf("%s is on the deny list and readable by %s", name, readerRole)
			case readable && (dataType == "text" || dataType == "bytea") && credentialValue.MatchString(column) && !slices.Contains(readableHashes, name):
				exposed = append(exposed, name)
			case !readable && on, !readable && table == "console_sessions": // decided: denied, or no grant at all
			case !readable && credentialName.MatchString(column):
				credential = append(credential, name)
			case !readable:
				unreadable = append(unreadable, name)
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return credential, unreadable, exposed
	}
	if credential, unreadable, exposed := undecided(); len(credential) > 0 || len(unreadable) > 0 || len(exposed) > 0 {
		t.Errorf("credential columns neither readable by %s nor on the deny list: %s\nother columns it cannot read: %s\nreadable text or bytea columns named like a credential and not on the list of hashes: %s",
			readerRole, strings.Join(credential, ", "), strings.Join(unreadable, ", "), strings.Join(exposed, ", "))
	}
	var gone string
	if err := db.QueryRow(`SELECT coalesce(string_agg(d, ', '), '') FROM unnest($1::text[]) d WHERE NOT EXISTS (
		SELECT FROM information_schema.columns WHERE table_schema = 'public' AND table_name || '.' || column_name = d)`, denied).Scan(&gone); err != nil {
		t.Fatal(err)
	}
	if gone != "" {
		t.Errorf("the deny list names columns that are gone: %s", gone)
	}
	// a table a later migration adds is the role's to read at once, as the
	// migrating role's default grants it, so its credential column is
	// exposed
	if _, err := db.Exec(`CREATE TABLE t (id int, api_token text)`); err != nil {
		t.Fatal(err)
	}
	credential, unreadable, exposed := undecided()
	if len(credential) > 0 || len(unreadable) > 0 || !slices.Equal(exposed, []string{"t.api_token"}) {
		t.Errorf("after a table with an api_token column: undecided credential %v and other unreadable %v, want none; exposed %v, want [t.api_token]", credential, unreadable, exposed)
	}
	if _, err := db.Exec(`DROP TABLE t`); err != nil {
		t.Fatal(err)
	}
	// a table-wide grant covers a column added later, so a readable column
	// named like a credential is what a later migration adds unnoticed
	if _, err := db.Exec(`ALTER TABLE tasks ADD COLUMN api_token text`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := db.Exec(`ALTER TABLE tasks DROP COLUMN api_token`); err != nil {
			t.Error(err)
		}
	}()
	if _, _, exposed := undecided(); !slices.Equal(exposed, []string{"tasks.api_token"}) {
		t.Errorf("after a readable tasks.api_token: exposed %v, want [tasks.api_token]", exposed)
	}
}
