package metrics_test

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

const killLockHolders = `SELECT pg_terminate_backend(pid) FROM pg_locks
	WHERE locktype = 'advisory' AND granted AND pid <> pg_backend_pid()
	AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`

func TestASecondWorkLockWaitsUntilTheFirstReleases(t *testing.T) {
	db := factorydtest.Store(t, "metrics").DB()
	second, l := linked(t)
	ctx := context.Background()
	first, err := metrics.AcquireWorkLock(ctx, db, 20*time.Millisecond, func() { t.Error("the first waited on a free lock") })
	if err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	got := make(chan *metrics.WorkLock, 1)
	go func() {
		l, err := metrics.AcquireWorkLock(ctx, second, 20*time.Millisecond, func() { close(waited) })
		if err != nil {
			t.Error(err)
		}
		got <- l
	}()
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("the second never reported waiting")
	}
	l.asked(t)
	select {
	case <-got:
		t.Fatal("the second took the lock while the first held it")
	default:
	}
	if err := first.Release(); err != nil {
		t.Fatal(err)
	}
	select {
	case l := <-got:
		if err := l.Release(); err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the second did not take the lock after the release")
	}
}

// work is what Keep pauses and resumes: it records both.
type work struct{ calls chan string }

func (w work) pause()        { w.calls <- "pause" }
func (w work) resume() error { w.calls <- "resume"; return nil }

func (w work) next(t *testing.T) string {
	t.Helper()
	select {
	case c := <-w.calls:
		return c
	case <-time.After(10 * time.Second):
		t.Fatal("Keep neither paused nor resumed the work within 10 s")
		return ""
	}
}

// link is a TCP link to the database that a test cuts and heals. A cut
// ends the client's connections and refuses new ones; the database keeps
// its side of each open while hold is set, as it does for a client whose
// network died.
type link struct {
	mu    sync.Mutex
	down  bool
	hold  bool
	conns []net.Conn
	// sent counts the messages that reached the database
	sent atomic.Int64
}

// asked waits until the client asked the database 6 more times: Keep asks
// at least once each round, for the lock and for the pool, so it went on
// for two rounds and more.
func (l *link) asked(t *testing.T) {
	t.Helper()
	from := l.sent.Load()
	for end := time.Now().Add(10 * time.Second); l.sent.Load() < from+6; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the client asked the database nothing for 10 s")
		}
	}
}

// counted is a connection that counts its writes.
type counted struct {
	net.Conn
	n *atomic.Int64
}

func (c counted) Write(b []byte) (int, error) { c.n.Add(1); return c.Conn.Write(b) }

// linked is the test database reached through a link of its own.
func linked(t *testing.T) (*sql.DB, *link) {
	t.Helper()
	dsn, _ := schematest.Empty(t, "metrics")
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	l := &link{}
	cfg.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.down {
			return nil, errors.New("connection refused")
		}
		server, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		near, far := net.Pipe()
		l.conns = append(l.conns, near)
		t.Cleanup(func() { server.Close() })
		go io.Copy(far, server)
		go func() {
			io.Copy(counted{server, &l.sent}, far)
			l.mu.Lock()
			defer l.mu.Unlock()
			if !l.hold {
				server.Close()
			}
		}()
		return near, nil
	}
	db := stdlib.OpenDB(*cfg)
	t.Cleanup(func() { db.Close() })
	return db, l
}

func (l *link) cut(refuse, hold bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.down, l.hold = refuse, hold
	for _, c := range l.conns {
		c.Close()
	}
	l.conns = nil
}

// refuse lets the open connections stand and refuses new ones.
func (l *link) refuse() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.down = true
}

func (l *link) heal() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.down = false
}

// keep holds the work lock on db and runs Keep on it, with polls every
// 20 ms, until the test ends.
func keep(t *testing.T, db *sql.DB, bound time.Duration, w work) <-chan error {
	t.Helper()
	l, err := metrics.AcquireWorkLock(context.Background(), db, 20*time.Millisecond, func() { t.Error("the lock was not free") })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		done <- l.Keep(ctx, 20*time.Millisecond, bound, w.pause, w.resume)
	}()
	t.Cleanup(func() { cancel(); <-ended; l.Release() })
	return done
}

// refused: the database gives a second factoryd no lock.
func refused(t *testing.T, db *sql.DB) {
	t.Helper()
	var got bool
	if err := db.QueryRow(`SELECT pg_try_advisory_xact_lock(hashtext('factory-work'))`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got {
		t.Fatal("a second factoryd took the work lock")
	}
}

// eventually waits until some session holds the lock on the server.
func eventually(t *testing.T, db *sql.DB, held bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		var got bool
		if err := db.QueryRow(`SELECT EXISTS (SELECT FROM pg_locks WHERE locktype = 'advisory' AND granted
			AND database = (SELECT oid FROM pg_database WHERE datname = current_database()))`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got == held {
			return
		}
	}
	t.Fatalf("the lock's state did not become held=%v within 10 s", held)
}

func TestKeepTakesALostLockAgainAndTheWorkRunsOn(t *testing.T) {
	direct := factorydtest.Store(t, "metrics").DB()
	db, l := linked(t)
	w := work{make(chan string, 8)}
	kept := keep(t, db, time.Minute, w)
	for _, lose := range []func(){func() { l.cut(false, false) }, func() { l.cut(false, true) }, func() {
		if _, err := direct.Exec(killLockHolders); err != nil {
			t.Fatal(err)
		}
	}} {
		lose()
		l.asked(t)
		eventually(t, direct, true)
		refused(t, direct)
	}
	select {
	case c := <-w.calls:
		t.Fatalf("Keep called %s: the lock was free at its first try, so no other factoryd worked", c)
	case err := <-kept:
		t.Fatalf("Keep returned %v", err)
	default:
	}
}

// A database that is away pauses the work. The work starts again only once
// the lock is held and the pause has ended.
func TestKeepPausesTheWorkWhileTheDatabaseIsAway(t *testing.T) {
	direct := factorydtest.Store(t, "metrics").DB()
	db, l := linked(t)
	calls, release := make(chan string, 8), make(chan struct{})
	lock, err := metrics.AcquireWorkLock(context.Background(), db, 20*time.Millisecond, func() {})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	starts := 0
	kept := make(chan error, 1)
	go func() {
		kept <- lock.Keep(ctx, 20*time.Millisecond, time.Minute,
			func() { calls <- "pause"; <-release; calls <- "paused" },
			func() error {
				if starts++; starts == 1 {
					return errors.New("temporal is away")
				}
				calls <- "resume"
				return nil
			})
	}()
	w := work{calls}
	l.cut(true, false)
	if got := w.next(t); got != "pause" {
		t.Fatalf("Keep called %s first, want pause", got)
	}
	l.heal()
	eventually(t, direct, true)
	// the lock is proven on while the pause drains, and nothing resumes
	l.asked(t)
	select {
	case got := <-calls:
		t.Fatalf("Keep called %s before the pause had ended", got)
	default:
	}
	refused(t, direct)
	close(release)
	if a, b := w.next(t), w.next(t); a != "paused" || b != "resume" || starts != 2 {
		t.Fatalf("Keep called %s, %s after %d starts, want the pause's end, then the work resumed at the second start", a, b, starts)
	}
	refused(t, direct)
	cancel()
	if err := <-kept; err != nil {
		t.Fatalf("Keep at its context's end = %v, want nil", err)
	}
	if err := lock.Release(); err != nil {
		t.Fatal(err)
	}
	eventually(t, direct, false)
}

// A lock lost again while the pause drains goes to another factoryd: Keep
// ends without waiting for the drain.
func TestKeepSeesAnotherFactorydWhileThePauseDrains(t *testing.T) {
	direct := factorydtest.Store(t, "metrics").DB()
	db, l := linked(t)
	lock, err := metrics.AcquireWorkLock(context.Background(), db, 20*time.Millisecond, func() {})
	if err != nil {
		t.Fatal(err)
	}
	calls, drain := make(chan string, 8), make(chan struct{})
	defer close(drain)
	kept := make(chan error, 1)
	go func() {
		kept <- lock.Keep(t.Context(), 20*time.Millisecond, time.Minute, func() { calls <- "pause"; <-drain }, func() error { calls <- "resume"; return nil })
	}()
	w := work{calls}
	l.cut(true, false)
	if got := w.next(t); got != "pause" {
		t.Fatalf("Keep called %s, want pause", got)
	}
	l.heal()
	eventually(t, direct, true)
	l.cut(true, false)
	other, err := metrics.AcquireWorkLock(context.Background(), direct, 5*time.Millisecond, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Release()
	l.heal()
	select {
	case err := <-kept:
		if err == nil || !strings.Contains(err.Error(), "another factoryd holds the work lock") {
			t.Fatalf("Keep = %v, want the other factoryd named", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Keep waited for the drain while another factoryd held the lock")
	}
}

// The lock's own connection stands while the pool opens none: nothing else
// of factoryd reads the database, so Keep ends at its bound.
func TestKeepEndsWhenThePoolAnswersNothing(t *testing.T) {
	db, l := linked(t)
	db.SetMaxIdleConns(0)
	w := work{make(chan string, 8)}
	kept := keep(t, db, 300*time.Millisecond, w)
	l.refuse()
	select {
	case err := <-kept:
		if err == nil || !strings.Contains(err.Error(), "the database pool answered nothing for 300ms") {
			t.Fatalf("Keep = %v, want the silent pool named", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Keep went on with a pool that answers nothing")
	}
	if len(w.calls) != 0 {
		t.Fatalf("Keep called %s while the lock was held", <-w.calls)
	}
}

func TestKeepEndsWhenAnotherFactorydTookTheLock(t *testing.T) {
	direct := factorydtest.Store(t, "metrics").DB()
	db, l := linked(t)
	w := work{make(chan string, 8)}
	kept := keep(t, db, time.Minute, w)
	l.cut(true, false)
	if got := w.next(t); got != "pause" {
		t.Fatalf("Keep called %s, want pause", got)
	}
	other, err := metrics.AcquireWorkLock(context.Background(), direct, 20*time.Millisecond, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Release()
	l.heal()
	select {
	case err := <-kept:
		if err == nil || !strings.Contains(err.Error(), "another factoryd holds the work lock") {
			t.Fatalf("Keep = %v, want the other factoryd named", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Keep went on while another factoryd held the lock")
	}
	if len(w.calls) != 0 {
		t.Fatalf("Keep called %s without the lock", <-w.calls)
	}
}

func TestKeepEndsAtItsBound(t *testing.T) {
	db, l := linked(t)
	w := work{make(chan string, 8)}
	kept := keep(t, db, 300*time.Millisecond, w)
	l.cut(true, false)
	select {
	case err := <-kept:
		if err == nil || !strings.Contains(err.Error(), "within 300ms") {
			t.Fatalf("Keep = %v, want its bound named", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Keep went on past its bound")
	}
}
