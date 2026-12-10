package factoryd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/sealed"
)

func consoleSessionStore(t *testing.T) *PGStore {
	t.Helper()
	s := pgStore(t, "factoryd_console_sessions", `TRUNCATE console_sessions`)
	return s
}

// The console's own sealing, which its store's test needs without an
// import of the console (which would be a cycle): the session key the
// console takes from CONSOLE_SESSION_KEY, its fixed label and the row's
// id hash as additional data. A row this test writes is a row the console
// reads back, and one the console writes is one it opens here.
const consoleTokenKeyLabel = "console-session-tokens-v1"

var consoleTestSessionKey = []byte("0123456789abcdef0123456789abcdef")

// sealConsoleToken seals tok as the console does (internal/sealed).
func sealConsoleToken(t *testing.T, tok, login string) string {
	t.Helper()
	sealedTok, err := sealed.Seal(consoleTestSessionKey, consoleTokenKeyLabel, tok, login)
	if err != nil {
		t.Fatal(err)
	}
	return sealedTok
}

// openConsoleToken is sealConsoleToken's inverse.
func openConsoleToken(t *testing.T, sealedTok, login string) string {
	t.Helper()
	tok, err := sealed.Open(consoleTestSessionKey, consoleTokenKeyLabel, sealedTok, login)
	if err != nil {
		t.Fatalf("the stored token does not decrypt under the session key: %v", err)
	}
	return tok
}

// Requires a disposable Postgres (FACTORYD_TEST_DATABASE_URL). A row one store writes reads
// back on another over the same table. An expired row is refused and deleted by its read.
// last_seen moves at most once a minute. The token update writes every row of the login and
// no other. The purge takes the expired rows.
func TestPGStoreConsoleSessions(t *testing.T) {
	s, ctx := consoleSessionStore(t), context.Background()
	// the id_hash is the SHA-256 hex of a cookie id, as the console stores
	// it: the raw id appears nowhere in the row.
	id := "kR7Qp2zXwYvB4mNcT1sLdAeFgHjKlMnOpQrStUvWxYz"
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(id)))
	clearAccess, clearRefresh := "ghp_access_1234567890", "gho_refresh_0987654321"
	now := time.Now().UTC().Truncate(time.Microsecond)
	// The row was written an hour ago, so the minute gate below can pass.
	at := now.Add(-time.Hour)
	if err := s.SaveConsoleSession(ctx, ConsoleSession{IDHash: hash, Login: "sebastian", CSRF: "tok",
		Access: sealConsoleToken(t, clearAccess, "sebastian"), Refresh: sealConsoleToken(t, clearRefresh, "sebastian"),
		TokenExpiry: at.Add(2 * time.Hour), CreatedAt: at, LastSeen: at, ExpiresAt: at.Add(13 * time.Hour)}); err != nil {
		t.Fatalf("SaveConsoleSession: %v", err)
	}
	other := pgStore(t, "factoryd_console_sessions", "")
	row, ok, err := other.ConsoleSessionByHash(ctx, hash)
	if err != nil || !ok {
		t.Fatalf("the other store's read = %v, %v: want the row", ok, err)
	}
	if row.Login != "sebastian" || row.CSRF != "tok" ||
		!within(row.TokenExpiry, at.Add(2*time.Hour)) || !within(row.ExpiresAt, at.Add(13*time.Hour)) {
		t.Fatalf("the row reads back as %+v, written at %s", row, at)
	}
	// the tokens travel to and from the store sealed, never in clear, and
	// open back to what the human got from Forgejo.
	if row.Access == clearAccess || strings.Contains(row.Access, clearAccess) ||
		row.Refresh == clearRefresh || strings.Contains(row.Refresh, clearRefresh) {
		t.Fatalf("the row holds a clear token: %q / %q", row.Access, row.Refresh)
	}
	if got := openConsoleToken(t, row.Access, "sebastian"); got != clearAccess {
		t.Fatalf("the stored access token opens to %q, want %q", got, clearAccess)
	}
	if got := openConsoleToken(t, row.Refresh, "sebastian"); got != clearRefresh {
		t.Fatalf("the stored refresh token opens to %q, want %q", got, clearRefresh)
	}
	// the raw cookie id is nowhere in the row, and the key is its hash.
	if row.IDHash != hash {
		t.Fatalf("id_hash = %q, want the SHA-256 hex %q", row.IDHash, hash)
	}
	var joined bytes.Buffer
	for _, v := range []string{row.IDHash, row.Login, row.CSRF, row.Access, row.Refresh} {
		joined.WriteString(v)
	}
	if strings.Contains(joined.String(), id) {
		t.Fatal("the row holds the raw cookie id")
	}
	// last_seen moves at most once a minute. The touch takes the value the
	// caller read and moves the column to the database's now(), the next
	// time its owner may touch again; a second touch on the same read finds
	// the row saying something else and holds — whatever either clock says.
	var before time.Time
	if err := other.db.QueryRowContext(ctx, `SELECT now()`).Scan(&before); err != nil {
		t.Fatalf("the database's clock: %v", err)
	}
	moved, err := other.TouchConsoleSession(ctx, hash, row.LastSeen)
	if err != nil {
		t.Fatalf("TouchConsoleSession: %v", err)
	}
	if !moved {
		t.Fatal("last_seen did not move on the value the caller read")
	}
	seen, _, _ := other.ConsoleSessionByHash(ctx, hash)
	if seen.LastSeen.Before(before) || seen.LastSeen.After(before.Add(time.Second)) {
		t.Fatalf("last_seen after the touch = %s, want the database's now() around %s", seen.LastSeen, before)
	}
	if moved, err := other.TouchConsoleSession(ctx, hash, row.LastSeen); err != nil || moved {
		t.Fatalf("a second touch on the same read = %v, %v: want it held", moved, err)
	}
	if row2, _, _ := other.ConsoleSessionByHash(ctx, hash); !within(row2.LastSeen, seen.LastSeen) {
		t.Fatalf("the held touch moved last_seen anyway: %s then %s", seen.LastSeen, row2.LastSeen)
	}
	// a minute of quiet, and the row's owner touches it again.
	if moved, err := other.TouchConsoleSession(ctx, hash, seen.LastSeen); err != nil || !moved {
		t.Fatalf("the touch a minute later = %v, %v: want the move", moved, err)
	}
	// a second login of sebastian and a login of another human.
	twin := fmt.Sprintf("%x", sha256.Sum256([]byte("twin-cookie-id")))
	stranger := fmt.Sprintf("%x", sha256.Sum256([]byte("stranger-cookie-id")))
	for h, login := range map[string]string{twin: "sebastian", stranger: "ana"} {
		if err := s.SaveConsoleSession(ctx, ConsoleSession{IDHash: h, Login: login, CSRF: "t",
			Access: sealConsoleToken(t, clearAccess, login), Refresh: sealConsoleToken(t, clearRefresh, login),
			TokenExpiry: at.Add(time.Hour), CreatedAt: at, LastSeen: at, ExpiresAt: at.Add(13 * time.Hour)}); err != nil {
			t.Fatalf("the row of %s: %v", login, err)
		}
	}
	newAccess, newRefresh := "ghp_access_refreshed_2", "gho_refresh_rotated_2"
	if err := other.UpdateConsoleSessionTokens(ctx, "sebastian", sealConsoleToken(t, newAccess, "sebastian"), sealConsoleToken(t, newRefresh, "sebastian"), at.Add(2*time.Hour)); err != nil {
		t.Fatalf("UpdateConsoleSessionTokens: %v", err)
	}
	if row, _, _ := other.ConsoleSessionByHash(ctx, twin); openConsoleToken(t, row.Refresh, "sebastian") != newRefresh || !within(row.TokenExpiry, at.Add(2*time.Hour)) {
		t.Fatal("the second row of the login kept its old pair")
	}
	if row, _, _ := other.ConsoleSessionByHash(ctx, stranger); openConsoleToken(t, row.Refresh, "ana") != clearRefresh || !within(row.TokenExpiry, at.Add(time.Hour)) {
		t.Fatal("the update of sebastian reached the row of ana")
	}
	row, _, _ = other.ConsoleSessionByHash(ctx, hash)
	if row.Access == newAccess || strings.Contains(row.Access, newAccess) {
		t.Fatalf("the refreshed access token reached the row in clear: %q", row.Access)
	}
	if got := openConsoleToken(t, row.Access, "sebastian"); got != newAccess {
		t.Fatalf("the refreshed access token opens to %q, want %q", got, newAccess)
	}
	if got := openConsoleToken(t, row.Refresh, "sebastian"); got != newRefresh {
		t.Fatalf("the refreshed refresh token opens to %q, want %q", got, newRefresh)
	}
	if !within(row.TokenExpiry, at.Add(2*time.Hour)) {
		t.Fatalf("the refreshed expiry did not reach the row: %s", row.TokenExpiry)
	}
	// logout deletes the row.
	if err := other.DeleteConsoleSession(ctx, hash); err != nil {
		t.Fatalf("DeleteConsoleSession: %v", err)
	}
	if _, ok, err := other.ConsoleSessionByHash(ctx, hash); err != nil || ok {
		t.Fatalf("the deleted row still reads: %v, %v", ok, err)
	}
	// an expired row is refused and deleted by its read.
	expired := fmt.Sprintf("%x", sha256.Sum256([]byte("expired-cookie-id")))
	if err := s.SaveConsoleSession(ctx, ConsoleSession{IDHash: expired, Login: "sebastian", CSRF: "t",
		CreatedAt: at.Add(-13 * time.Hour), LastSeen: at.Add(-13 * time.Hour), ExpiresAt: at.Add(-time.Minute)}); err != nil {
		t.Fatalf("the expired row: %v", err)
	}
	if _, ok, err := s.ConsoleSessionByHash(ctx, expired); err != nil || ok {
		t.Fatalf("the expired row answered %v (%v)", ok, err)
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM console_sessions WHERE id_hash = $1`, expired).Scan(&n); err != nil || n != 0 {
		t.Fatalf("the expired row stayed: %d read, %v", n, err)
	}
	// the purge takes every row expired before now; the read above already
	// swept its own row, so a second expired row proves the sweep.
	gone := fmt.Sprintf("%x", sha256.Sum256([]byte("gone-cookie-id")))
	if err := s.SaveConsoleSession(ctx, ConsoleSession{IDHash: gone, Login: "s", CSRF: "t",
		CreatedAt: at, LastSeen: at, ExpiresAt: now.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	live := fmt.Sprintf("%x", sha256.Sum256([]byte("live-cookie-id")))
	if err := s.SaveConsoleSession(ctx, ConsoleSession{IDHash: live, Login: "s", CSRF: "t", ExpiresAt: now.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.PurgeConsoleSessions(ctx, time.Now()); err != nil || got < 1 {
		t.Fatalf("PurgeConsoleSessions = %d, %v: want the expired row gone", got, err)
	}
	if _, ok, _ := s.ConsoleSessionByHash(ctx, live); !ok {
		t.Fatal("the purge took a live row")
	}
}

// Pins what the driver gives back for console_sessions' columns, which decides how a touch
// must be guarded: a timestamptz comes back as Go's local wall clock of the stored instant,
// so a comparison with the column is exact while one with a second clock is not.
func TestPGStoreConsoleSessionColumnTypes(t *testing.T) {
	s, ctx := consoleSessionStore(t), context.Background()
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte("column-types")))
	at := time.Now().UTC().Truncate(time.Microsecond)
	if err := s.SaveConsoleSession(ctx, ConsoleSession{IDHash: hash, Login: "s", CSRF: "t",
		CreatedAt: at, LastSeen: at, ExpiresAt: at.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	var colType string
	if err := s.db.QueryRowContext(ctx, `SELECT data_type FROM information_schema.columns
		WHERE table_name = 'console_sessions' AND column_name = 'last_seen'`).Scan(&colType); err != nil {
		t.Fatal(err)
	}
	if colType != "timestamp with time zone" {
		t.Fatalf("last_seen is %s, want timestamp with time zone", colType)
	}
	row, ok, err := s.ConsoleSessionByHash(ctx, hash)
	if err != nil || !ok {
		t.Fatalf("the read = %v, %v", ok, err)
	}
	if !within(row.LastSeen, at) {
		t.Fatalf("last_seen reads back %s, written %s", row.LastSeen, at)
	}
	// the equality a touch guards on holds across a save and a read, even
	// though the driver hands back a local time: the compare-and-set below
	// moves the row, and a stale value does not.
	if moved, err := s.TouchConsoleSession(ctx, hash, at.UTC().Truncate(time.Microsecond)); err != nil || !moved {
		t.Fatalf("the touch on the value written = %v, %v: want the move", moved, err)
	}
	_, err = s.db.ExecContext(ctx, `UPDATE console_sessions SET last_seen = $2 WHERE id_hash = $1`, hash, at)
	if err != nil {
		t.Fatal(err)
	}
	fresh, _, _ := s.ConsoleSessionByHash(ctx, hash)
	if moved, err := s.TouchConsoleSession(ctx, hash, at.Add(-time.Second)); err != nil || moved {
		t.Fatalf("a touch on a value the row does not hold = %v, %v: want it held", moved, err)
	}
	if row2, _, _ := s.ConsoleSessionByHash(ctx, hash); !within(row2.LastSeen, fresh.LastSeen) {
		t.Fatalf("the stale touch moved the row: %s then %s", fresh.LastSeen, row2.LastSeen)
	}
}

// within reports whether got names want to the microsecond: Postgres keeps
// a timestamptz to the microsecond, Go reads it back as a local time.
func within(got, want time.Time) bool { return got.Sub(want).Abs() < time.Microsecond }
