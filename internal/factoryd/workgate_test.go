package factoryd

import (
	"context"
	"database/sql"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib"
)

func TestWorkStartsHoldsUntilOpenThenRunsInOrder(t *testing.T) {
	w := &WorkStarts{}
	var order []string
	w.Do(func() { order = append(order, "a") })
	w.Do(func() { order = append(order, "b") })
	if len(order) != 0 || w.Opened() {
		t.Fatalf("steps ran before Open: %v", order)
	}
	w.Open()
	if !slices.Equal(order, []string{"a", "b"}) || !w.Opened() {
		t.Fatalf("order after Open = %v, want [a b]", order)
	}
	w.Do(func() { order = append(order, "c") })
	if !slices.Equal(order, []string{"a", "b", "c"}) {
		t.Fatalf("a step added after Open waited: %v", order)
	}
}

func TestWorkStartsGoRunsOnItsOwnGoroutineAfterOpen(t *testing.T) {
	w := &WorkStarts{}
	var ran atomic.Bool
	done := make(chan struct{})
	w.Go(func() { ran.Store(true); close(done) })
	if ran.Load() {
		t.Fatal("a Go step ran before Open")
	}
	w.Open()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the Go step never ran after Open")
	}
}

func TestNilWorkStartsRunsAtOnce(t *testing.T) {
	var w *WorkStarts
	ran := false
	w.Do(func() { ran = true })
	if !ran {
		t.Fatal("a nil WorkStarts held its step")
	}
}

func workLockDB(t *testing.T) *sql.DB {
	t.Helper()
	url := os.Getenv("FACTORYD_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("FACTORYD_TEST_DATABASE_URL not set")
	}
	db, err := sql.Open("pgx", url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestWorkLockSecondWaitsUntilFirstReleases(t *testing.T) {
	db := workLockDB(t)
	ctx := context.Background()
	first, err := AcquireWorkLock(ctx, db, 20*time.Millisecond, func() { t.Error("the first waited on a free lock") })
	if err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	got := make(chan *WorkLock, 1)
	go func() {
		l, err := AcquireWorkLock(ctx, db, 20*time.Millisecond, func() { close(waited) })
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
	select {
	case <-got:
		t.Fatal("the second took the lock while the first held it")
	case <-time.After(200 * time.Millisecond):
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

func TestWorkLockFreedWhenItsConnectionDies(t *testing.T) {
	db := workLockDB(t)
	ctx := context.Background()
	first, err := AcquireWorkLock(ctx, db, 20*time.Millisecond, func() {})
	if err != nil {
		t.Fatal(err)
	}
	if err := first.conn.Close(); err != nil {
		t.Fatal(err)
	}
	// a closed *sql.Conn returns its driver connection to the pool, which
	// keeps the session: end the sessions that hold the lock, as a crash does
	if _, err := db.ExecContext(ctx, `SELECT pg_terminate_backend(pid) FROM pg_locks
		WHERE locktype = 'advisory' AND granted AND pid <> pg_backend_pid()
		AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`); err != nil {
		t.Fatal(err)
	}
	second, err := AcquireWorkLock(ctx, db, 20*time.Millisecond, func() {})
	if err != nil {
		t.Fatal(err)
	}
	second.Release()
}

func TestWorkLockWaitEndsWithItsContext(t *testing.T) {
	db := workLockDB(t)
	first, err := AcquireWorkLock(context.Background(), db, 20*time.Millisecond, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if _, err := AcquireWorkLock(ctx, db, 20*time.Millisecond, func() {}); err != context.DeadlineExceeded {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
}

func TestWorkLockKeepReportsALostConnection(t *testing.T) {
	db := workLockDB(t)
	l, err := AcquireWorkLock(context.Background(), db, 20*time.Millisecond, func() {})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(context.Background(), `SELECT pg_terminate_backend(pid) FROM pg_locks
		WHERE locktype = 'advisory' AND granted AND pid <> pg_backend_pid()
		AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`); err != nil {
		t.Fatal(err)
	}
	if err := l.Keep(context.Background(), 20*time.Millisecond); err == nil {
		t.Fatal("Keep returned nil after its connection was terminated")
	}
}
