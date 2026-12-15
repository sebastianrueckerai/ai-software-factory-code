package console

// The console's lookup path over the real Postgres store: the login of a
// member is read, written and touched in console_sessions by factoryd's own
// SQL, so the once-a-minute gate of last_seen is proved end to end and not
// only through the fake (roadmap 164). These tests need a disposable
// Postgres (FACTORYD_TEST_DATABASE_URL); without it schematest skips them.

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// pgStore is a factoryd.PGStore on its own database of the test server,
// migrated by OpenStore and closed with the test.
func pgStore(t *testing.T) *factoryd.PGStore {
	t.Helper()
	s, err := factoryd.OpenStore(context.Background(), schematest.DSN(t, "console_sessions_pg"))
	if err != nil {
		t.Fatalf("OpenStore: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// loginOf runs one member's OAuth login on c: /login, then the callback as
// Forgejo answers it. The console's session store is whatever c.cfg holds —
// the Postgres rows of these tests are written by the real newSession.
func loginOf(t *testing.T, r *rig, c *Console) *http.Cookie {
	t.Helper()
	rec := httptest.NewRecorder()
	c.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("/login = %d", rec.Code)
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	r.fg.mu.Lock()
	r.fg.challenge = loc.Query().Get("code_challenge")
	r.fg.mu.Unlock()
	cbReq := httptest.NewRequest(http.MethodGet, "/auth/callback?code=the-code&state="+url.QueryEscape(loc.Query().Get("state")), nil)
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == loginCookie {
			cbReq.AddCookie(ck)
		}
	}
	cb := httptest.NewRecorder()
	c.ServeHTTP(cb, cbReq)
	if cb.Code != http.StatusSeeOther {
		t.Fatalf("the callback = %d: %s", cb.Code, cb.Body.String())
	}
	for _, ck := range cb.Result().Cookies() {
		if ck.Name == sessionCookie {
			return ck
		}
	}
	t.Fatal("the callback set no session cookie")
	return nil
}

// getOn serves GET /tasks/t-1/timeline with ck on c and returns the status:
// auth reads and touches the session first, then the handler answers 404 for
// a card the fake store does not hold, so the answer says only whether the
// login served.
func getOn(t *testing.T, c *Console, ck *http.Cookie) int {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/tasks/t-1/timeline", nil)
	req.AddCookie(ck)
	rec := httptest.NewRecorder()
	c.ServeHTTP(rec, req)
	return rec.Code
}

// A restart of factoryd is a second Console value over the same Postgres table.
// The cookie keeps working, the row holds the first login's sealed tokens, and
// the restarted console's logout deletes the row.
func TestLoginSurvivesARestartOverPostgres(t *testing.T) {
	store := pgStore(t)
	r := newRig(t)
	r.c.cfg.Sessions = store
	ck := loginOf(t, r, r.c)
	s := r.readSession(t, ck)
	if s == nil {
		t.Fatal("the fresh login does not read back from Postgres")
	}
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(ck.Value)))
	restarted, err := New(r.c.cfg) // the same Config, the same store: factoryd rolled
	if err != nil {
		t.Fatal(err)
	}
	if code := getOn(t, restarted, ck); code != http.StatusNotFound {
		t.Fatalf("a page on the restarted console = %d, want 404 past the session read", code)
	}
	row, ok, err := store.ConsoleSessionByHash(context.Background(), hash)
	if err != nil || !ok {
		t.Fatalf("the restart lost the row: %v, %v", ok, err)
	}
	if row.Login != "sebastian" || row.CSRF != s.csrf {
		t.Fatalf("the row reads back %+v", row)
	}
	if access, err := openToken(r.c.cfg.SessionKey, row.Access, row.Login); err != nil || access != "access-1" {
		t.Fatalf("the stored access token opens to %q, %v; want access-1", access, err)
	}
	// the restarted console ends the login: the row goes.
	logout := post("/logout", url.Values{"csrf": {s.csrf}})
	logout.AddCookie(ck)
	lrec := httptest.NewRecorder()
	restarted.ServeHTTP(lrec, logout)
	if lrec.Code != http.StatusSeeOther {
		t.Fatalf("the restart's logout = %d: %s", lrec.Code, lrec.Body.String())
	}
	if _, ok, _ := store.ConsoleSessionByHash(context.Background(), hash); ok {
		t.Fatal("the logout of the restarted console kept the row")
	}
}
