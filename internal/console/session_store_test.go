package console

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// sessionRow reads the console_sessions row of hash as it stands, an
// expired one too.
func (r *rig) sessionRow(t *testing.T, hash string) (factoryd.ConsoleSession, bool) {
	t.Helper()
	var row factoryd.ConsoleSession
	var expiry sql.NullTime
	err := r.pg.DB().QueryRow(`SELECT id_hash, login, csrf, access, refresh, token_expiry, expires_at FROM console_sessions WHERE id_hash = $1`, hash).
		Scan(&row.IDHash, &row.Login, &row.CSRF, &row.Access, &row.Refresh, &expiry, &row.ExpiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return row, false
	}
	if err != nil {
		t.Fatal(err)
	}
	row.TokenExpiry = expiry.Time
	return row, true
}

// sessionRows counts the console_sessions rows.
func (r *rig) sessionRows(t *testing.T) int {
	t.Helper()
	var n int
	if err := r.pg.DB().QueryRow(`SELECT count(*) FROM console_sessions`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// spySessions is the store's sessions with its reads and token updates
// counted, and fail reads answered with an error before it reads again.
type spySessions struct {
	Sessions
	mu     sync.Mutex
	reads  int
	tokens int
	fail   int
}

func (f *spySessions) ConsoleSessionByHash(ctx context.Context, hash string) (factoryd.ConsoleSession, bool, error) {
	f.mu.Lock()
	f.reads++
	failing := f.fail > 0
	if failing {
		f.fail--
	}
	f.mu.Unlock()
	if failing {
		return factoryd.ConsoleSession{}, false, errors.New("the database is down")
	}
	return f.Sessions.ConsoleSessionByHash(ctx, hash)
}

func (f *spySessions) UpdateConsoleSessionTokens(ctx context.Context, login, access, refresh string, expiry time.Time) error {
	f.mu.Lock()
	f.tokens++
	f.mu.Unlock()
	return f.Sessions.UpdateConsoleSessionTokens(ctx, login, access, refresh, expiry)
}

// spy puts a spySessions over the rig's sessions.
func (r *rig) spySessions() *spySessions {
	spy := &spySessions{Sessions: r.c.cfg.Sessions}
	r.c.cfg.Sessions = spy
	return spy
}

func TestExpiredSessionRowIsRefusedAndDeleted(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	hash := sessionIDHash(ck.Value)
	if _, ok := r.sessionRow(t, hash); !ok {
		t.Fatal("the fresh login left no row")
	}
	if _, err := r.pg.DB().Exec(`UPDATE console_sessions SET expires_at = now() - interval '1 minute' WHERE id_hash = $1`, hash); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(ck)
	s, err := r.c.session(req)
	if err != nil {
		t.Fatalf("the session read: %v", err)
	}
	if s != nil {
		t.Fatal("an expired row answered a session")
	}
	if _, ok := r.sessionRow(t, hash); ok {
		t.Fatal("the expired row stayed after its read")
	}
	if rec := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck); rec.Code != http.StatusSeeOther {
		t.Fatalf("GET / with the expired cookie = %d, want 303 to /login", rec.Code)
	}
}

func TestSessionRowHoldsTheHashNotTheIDAndNoClearToken(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	sum := sha256.Sum256([]byte(ck.Value))
	hash := hex.EncodeToString(sum[:])
	row, ok := r.sessionRow(t, hash)
	if !ok {
		t.Fatalf("no row under the SHA-256 hex of the cookie: the table has %d rows", r.sessionRows(t))
	}
	if row.IDHash != hash {
		t.Errorf("id_hash = %q, want %q", row.IDHash, hash)
	}
	var joined bytes.Buffer
	for _, v := range []string{row.IDHash, row.Login, row.CSRF, row.Access, row.Refresh} {
		joined.WriteString(v)
	}
	if strings.Contains(joined.String(), ck.Value) {
		t.Error("the raw cookie id appears in the row")
	}
	if row.Access == "access-1" || strings.Contains(row.Access, "access-1") {
		t.Errorf("the access token is stored in clear: %q", row.Access)
	}
	if row.Refresh == "refresh-1" || strings.Contains(row.Refresh, "refresh-1") {
		t.Errorf("the refresh token is stored in clear: %q", row.Refresh)
	}
	if access, err := openToken(r.c.cfg.SessionKey, row.Access, row.Login); err != nil || access != "access-1" {
		t.Errorf("the stored access token opens to %q, %v; want access-1", access, err)
	}
	if refresh, err := openToken(r.c.cfg.SessionKey, row.Refresh, row.Login); err != nil || refresh != "refresh-1" {
		t.Errorf("the stored refresh token opens to %q, %v; want refresh-1", refresh, err)
	}
	other := append([]byte(nil), r.c.cfg.SessionKey...)
	other[len(other)-1] ^= 1
	if _, err := openToken(other, row.Access, row.Login); err == nil {
		t.Error("another session key decrypts the stored token")
	}
}

// A store that fails once costs that one request a 503 and keeps the
// login: the next request answers 200, and an open stream outlives a
// heartbeat whose session read failed.
func TestAStoreFailureKeepsTheLogin(t *testing.T) {
	was := heartbeat
	heartbeat = 20 * time.Millisecond
	t.Cleanup(func() { heartbeat = was })
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	spy := r.spySessions()
	failOnce := func() {
		spy.mu.Lock()
		spy.fail = 1
		spy.mu.Unlock()
	}
	failOnce()
	if rec := r.do(httptest.NewRequest(http.MethodGet, "/tasks/new", nil), ck); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /tasks/new on a failing store = %d, want 503", rec.Code)
	}
	if rec := r.do(httptest.NewRequest(http.MethodGet, "/tasks/new", nil), ck); rec.Code != http.StatusOK {
		t.Fatalf("GET /tasks/new after the failure = %d, want 200", rec.Code)
	}
	if _, ok := r.sessionRow(t, sessionIDHash(ck.Value)); !ok {
		t.Fatal("the failed read deleted the row")
	}
	_, br := streamOf(t, r, "")
	if got := nextMessage(t, br); !slices.Equal(got, pinged) {
		t.Fatalf("a live session's stream sent %q, want the heartbeat", got)
	}
	failOnce()
	// a heartbeat already under way may still arrive; the second read the
	// session after the failure was set
	for pings := 0; pings < 2; {
		switch got := nextMessage(t, br); {
		case slices.Equal(got, pinged):
			pings++
		case len(got) > 0 && (got[0] == "event: counters" || got[0] == "event: board"):
		default:
			t.Fatalf("after a failed session read the stream sent %q", got)
		}
	}
	spy.mu.Lock()
	left := spy.fail
	spy.mu.Unlock()
	if left != 0 {
		t.Fatal("no heartbeat read the session while the store failed")
	}
}

// Two requests of one login whose token runs out refresh it once. The one that
// waits takes the tokens the other wrote, so Forgejo never sees a refresh token
// twice, and the login holds.
func TestConcurrentRefreshesOfOneLoginGrantOnce(t *testing.T) {
	r := newRig(t)
	r.fg.expiresIn = 30 // under the one-minute margin
	ck, _ := r.loggedIn(t)
	r.fg.expiresIn = 3600
	sessions := []*session{r.readSession(t, ck), r.readSession(t, ck)}
	grants := len(r.fg.grants)
	errs := make([]error, len(sessions))
	var wg sync.WaitGroup
	for i, s := range sessions {
		wg.Go(func() {
			errs[i] = r.c.as(context.Background(), s, http.MethodGet, "/api/v1/user", nil, http.StatusOK, nil)
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("session %d: %v", i+1, err)
		}
	}
	if n := len(r.fg.grants) - grants; n != 1 {
		t.Fatalf("%d refresh grants reached Forgejo, want 1: %v", n, r.fg.grants[grants:])
	}
	for i, s := range sessions {
		if s.access != "access-2" {
			t.Errorf("session %d holds %q, want access-2", i+1, s.access)
		}
	}
	if calls := r.fg.calls[len(r.fg.calls)-2:]; calls[0] != "GET /api/v1/user Bearer access-2" || calls[1] != calls[0] {
		t.Errorf("the two calls went out as %q, want both with access-2", calls)
	}
	if access, refresh := r.tokens(t, ck); access != "access-2" || refresh != "refresh-2" {
		t.Fatalf("the row holds %q/%q, want access-2/refresh-2", access, refresh)
	}
}
