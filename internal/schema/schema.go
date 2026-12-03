// Package schema migrates the factory's one database, which factoryd and
// the gateway share: both apply every migration at boot, whichever boots
// first, under one advisory lock.
package schema

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

//go:embed all:migrations
var files embed.FS

// sets are the migration directories in the order they apply; within one,
// files apply in name order.
var sets = []string{"factoryd", "gateway"}

var (
	stampedName  = regexp.MustCompile(`^(\d{14})_[a-z0-9_]+\.sql$`)
	numberedName = regexp.MustCompile(`^(\d{4})_[a-z0-9_]+\.sql$`)
	// lastNumbered are the last numbered names, recorded in
	// schema_migrations before migrations were named by their time
	lastNumbered = map[string]int{"factoryd": 36, "gateway": 10}
)

// nameFault is why name, an entry of set's directory, is no migration's
// name, "" when it is one: <UTC yyyymmddhhmmss>_<slug>.sql, or a number up
// to the set's last numbered name.
func nameFault(set, name string) string {
	if m := stampedName.FindStringSubmatch(name); m != nil {
		if _, err := time.Parse("20060102150405", m[1]); err != nil {
			return m[1] + " is not a time"
		}
		return ""
	}
	if m := numberedName.FindStringSubmatch(name); m != nil {
		if n, _ := strconv.Atoi(m[1]); n > lastNumbered[set] {
			return fmt.Sprintf("numbered past %s/%04d; name it <UTC yyyymmddhhmmss>_<slug>.sql", set, lastNumbered[set])
		}
		return ""
	}
	return "not <UTC yyyymmddhhmmss>_<slug>.sql"
}

// migrations are the entries of fsys's sets in the order they apply, each
// as <set>/<name>. An entry whose name is no migration's is an error, so
// no file applies that the checks of a migration (IsMigration) pass by.
func migrations(fsys fs.FS) ([]string, error) {
	var names []string
	for _, set := range sets {
		entries, err := fs.ReadDir(fsys, "migrations/"+set)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			if f := nameFault(set, e.Name()); f != "" {
				return nil, fmt.Errorf("migration %s/%s: %s", set, e.Name(), f)
			}
			names = append(names, set+"/"+e.Name())
		}
	}
	return names, nil
}

// Migrate applies the policy schema, then every migration not yet recorded
// in schema_migrations, each file with its record in one transaction. It
// logs each migration it applies, or that the schema was up to date. An
// entry of a set whose name is no migration's stops it before it applies
// anything.
func Migrate(ctx context.Context, db *sql.DB) (err error) {
	names, err := migrations(files)
	if err != nil {
		return err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close() // #nosec G104 -- returns the connection to the pool; closing the session also drops its lock
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(hashtext('factory-schema'))`); err != nil {
		return fmt.Errorf("migration lock: %w", err)
	}
	defer func() {
		_, uerr := conn.ExecContext(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock(hashtext('factory-schema'))`)
		err = errors.Join(err, uerr)
	}()
	if _, err := conn.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (
		name text PRIMARY KEY, applied_at timestamptz NOT NULL DEFAULT now())`); err != nil {
		return err
	}
	applied := 0
	// first: a migration may read the ledger or the holds
	if err := policy.Migrate(ctx, db); err != nil {
		return err
	}
	for _, name := range names {
		var done bool
		if err := conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM schema_migrations WHERE name = $1)`, name).Scan(&done); err != nil {
			return err
		}
		if done {
			continue
		}
		text, err := files.ReadFile("migrations/" + name)
		if err != nil {
			return err
		}
		if err := apply(ctx, conn, name, string(text)); err != nil {
			return fmt.Errorf("migrate %s: %w", name, err)
		}
		log.Printf("migration %s applied", name)
		applied++
	}
	if applied == 0 {
		log.Printf("migrations up to date")
	}
	return nil
}

func apply(ctx context.Context, conn *sql.Conn, name, text string) error {
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() // #nosec G104 -- a no-op after Commit; on an earlier error the tx is abandoned anyway
	for _, stmt := range splitStatements(text) {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (name) VALUES ($1)`, name); err != nil {
		return err
	}
	return tx.Commit()
}

// splitStatements cuts a migration file into the statements to run: it
// drops "--" line comments, then splits on ";" outside single-quoted
// strings and dollar-quoted blocks, and skips empty pieces. A semicolon in
// a comment or a string is no separator; without this the runner turns the
// tail of "-- foo; bar" into a statement (the roll of 655f607 crash-looped
// factoryd at boot on exactly such a fragment).
func splitStatements(text string) []string {
	var stmts []string
	for _, piece := range splitOutsideStrings(stripLineComments(text), ';') {
		if s := strings.TrimSpace(piece); s != "" {
			stmts = append(stmts, s)
		}
	}
	return stmts
}

// stripLineComments removes "--" to end-of-line comments outside string
// literals, dollar-quoted blocks, quoted names and block comments, so a
// -- inside 'a--b' or $tag$...$tag$ stays put.
func stripLineComments(text string) string {
	var b strings.Builder
	b.Grow(len(text))
	for i := 0; i < len(text); {
		if end := quotedEnd(text, i); end > i {
			b.WriteString(text[i:end])
			i = end
			continue
		}
		if strings.HasPrefix(text[i:], "--") {
			if nl := strings.IndexByte(text[i:], '\n'); nl >= 0 {
				i += nl // keep the newline
			} else {
				i = len(text)
			}
			continue
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

// splitOutsideStrings splits text on every byte sep that lies outside a
// string literal, a dollar-quoted block, a quoted name and a block
// comment. Line comments must be stripped before this runs.
func splitOutsideStrings(text string, sep byte) []string {
	var parts []string
	start := 0
	for i := 0; i < len(text); {
		if end := quotedEnd(text, i); end > i {
			i = end
			continue
		}
		if text[i] == sep {
			parts = append(parts, text[start:i])
			start = i + 1
		}
		i++
	}
	return append(parts, text[start:])
}

// quotedEnd is the end of the string literal, dollar-quoted block, quoted
// name or block comment that opens at i, or i when none does. An
// unterminated one ends with the text.
func quotedEnd(text string, i int) int {
	if _, _, end, ok := literalAt(text, i); ok {
		return end
	}
	var closing string
	switch {
	case text[i] == '"':
		closing = `"`
	case strings.HasPrefix(text[i:], "/*"):
		closing = "*/"
	default:
		return i
	}
	if end := strings.Index(text[i+len(closing):], closing); end >= 0 {
		return i + 2*len(closing) + end
	}
	return len(text)
}

// literalAt reports the string literal or dollar-quoted block that opens
// at i: where its content starts and ends, and its end. A quote doubles
// itself, and in an escape string (E and a quote) a backslash escapes the
// next byte. ok is false when none opens at i: a $ or an E inside a word
// opens nothing, nor does a positional parameter like $1. A quote opens a
// string after any byte, as in B'101' or N'x'. An unterminated literal
// ends with the text.
func literalAt(text string, i int) (open, closing, end int, ok bool) {
	if text[i] != '\'' && i > 0 && (isIdentByte(text[i-1]) || text[i-1] == '$') {
		return 0, 0, 0, false
	}
	switch {
	case text[i] == '$':
		j := i + 1
		for j < len(text) && isIdentByte(text[j]) {
			j++
		}
		if j >= len(text) || text[j] != '$' || (j > i+1 && text[i+1] >= '0' && text[i+1] <= '9') {
			return 0, 0, 0, false
		}
		tag := text[i : j+1]
		c := strings.Index(text[j+1:], tag)
		if c < 0 {
			return j + 1, len(text), len(text), true
		}
		return j + 1, j + 1 + c, j + 1 + c + len(tag), true
	case text[i] == '\'' || (text[i]|0x20) == 'e' && i+1 < len(text) && text[i+1] == '\'':
		escapes := text[i] != '\''
		open = i + 1
		if escapes {
			open++
		}
		for j := open; j < len(text); j++ {
			switch {
			case escapes && text[j] == '\\':
				j++
			case text[j] == '\'' && j+1 < len(text) && text[j+1] == '\'':
				j++
			case text[j] == '\'':
				return open, j, j + 1, true
			}
		}
		return open, len(text), len(text), true
	}
	return 0, 0, 0, false
}

func isIdentByte(c byte) bool {
	return c == '_' || (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}
