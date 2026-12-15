package console

// fakeSessions is the in-memory console_sessions for the tests: rows by
// id hash, shared between two Console values the way one Postgres table
// is shared across a restart (roadmap 164). Its rows hold the tokens as
// the console stored them: sealed, never in clear.

import (
	"bytes"
	"context"
	"crypto/sha256"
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

type fakeSessions struct {
	mu  sync.Mutex
	now func() time.Time
	// rows are the table's rows by id hash.
	rows map[string]factoryd.ConsoleSession
	// saved, reads, deleted, touched and purged count the calls; tokens
	// counts the token updates.
	saved   int
	reads   int
	deleted []string
	touched int
	tokens  int
	purged  int
	// fail is how many reads ConsoleSessionByHash answers with an error
	// before it answers again.
	fail int
}

func newFakeSessions() *fakeSessions {
	return &fakeSessions{rows: map[string]factoryd.ConsoleSession{}, now: time.Now}
}

func (f *fakeSessions) SaveConsoleSession(_ context.Context, sess factoryd.ConsoleSession) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rows == nil {
		f.rows = map[string]factoryd.ConsoleSession{}
	}
	f.saved++
	f.rows[sess.IDHash] = sess
	return nil
}

func (f *fakeSessions) ConsoleSessionByHash(_ context.Context, hash string) (factoryd.ConsoleSession, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reads++
	if f.fail > 0 {
		f.fail--
		return factoryd.ConsoleSession{}, false, errors.New("the database is down")
	}
	row, ok := f.rows[hash]
	if !ok {
		return factoryd.ConsoleSession{}, false, nil
	}
	if f.now().After(row.ExpiresAt) {
		delete(f.rows, hash)
		return factoryd.ConsoleSession{}, false, nil
	}
	return row, true, nil
}

func (f *fakeSessions) DeleteConsoleSession(_ context.Context, hash string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.rows, hash)
	f.deleted = append(f.deleted, hash)
	return nil
}

func (f *fakeSessions) TouchConsoleSession(_ context.Context, hash string, seenAt time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.touched++
	row, ok := f.rows[hash]
	if !ok {
		return false, nil
	}
	// as the Postgres store does: the row moves when it still says the value
	// its owner read, to the fake's now(); a row whose last_seen already
	// moved is one seen within the minute and holds.
	if !row.LastSeen.Equal(seenAt) {
		return false, nil
	}
	row.LastSeen = f.now()
	f.rows[hash] = row
	return true, nil
}

func (f *fakeSessions) UpdateConsoleSessionTokens(_ context.Context, login, access, refresh string, expiry time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for hash, row := range f.rows {
		if row.Login == login {
			row.Access, row.Refresh, row.TokenExpiry = access, refresh, expiry
			f.rows[hash] = row
		}
	}
	f.tokens++
	return nil
}

func (f *fakeSessions) PurgeConsoleSessions(_ context.Context, at time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var n int64
	for hash, row := range f.rows {
		if row.ExpiresAt.Before(at) {
			delete(f.rows, hash)
			n++
		}
	}
	f.purged++
	return n, nil
}

// row reads the stored row of the hash under the fake's lock.
func (f *fakeSessions) row(hash string) (factoryd.ConsoleSession, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.rows[hash]
	return row, ok
}

func TestExpiredSessionRowIsRefusedAndDeleted(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	hash := sessionIDHash(ck.Value)
	row, ok := r.sessions.row(hash)
	if !ok {
		t.Fatal("the fresh login left no row")
	}
	r.sessions.mu.Lock()
	row.ExpiresAt = time.Now().Add(-time.Minute)
	r.sessions.rows[hash] = row
	r.sessions.mu.Unlock()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(ck)
	s, err := r.c.session(req)
	if err != nil {
		t.Fatalf("the session read: %v", err)
	}
	if s != nil {
		t.Fatal("an expired row answered a session")
	}
	if _, ok := r.sessions.row(hash); ok {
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
	row, ok := r.sessions.row(hash)
	if !ok {
		t.Fatalf("no row under the SHA-256 hex of the cookie: the table has %d rows", len(r.sessions.rows))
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
	failOnce := func() {
		r.sessions.mu.Lock()
		r.sessions.fail = 1
		r.sessions.mu.Unlock()
	}
	failOnce()
	if rec := r.do(httptest.NewRequest(http.MethodGet, "/tasks/new", nil), ck); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("GET /tasks/new on a failing store = %d, want 503", rec.Code)
	}
	if rec := r.do(httptest.NewRequest(http.MethodGet, "/tasks/new", nil), ck); rec.Code != http.StatusOK {
		t.Fatalf("GET /tasks/new after the failure = %d, want 200", rec.Code)
	}
	if _, ok := r.sessions.row(sessionIDHash(ck.Value)); !ok {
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
	r.sessions.mu.Lock()
	left := r.sessions.fail
	r.sessions.mu.Unlock()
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
