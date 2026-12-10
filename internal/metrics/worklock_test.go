package metrics_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

const killLockHolders = `SELECT pg_terminate_backend(pid) FROM pg_locks
	WHERE locktype = 'advisory' AND granted AND pid <> pg_backend_pid()
	AND database = (SELECT oid FROM pg_database WHERE datname = current_database())`

func TestASecondWorkLockWaitsUntilTheFirstReleases(t *testing.T) {
	db := pgStore(t, "").DB()
	ctx := context.Background()
	first, err := factoryd.AcquireWorkLock(ctx, db, 20*time.Millisecond, func() { t.Error("the first waited on a free lock") })
	if err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	got := make(chan *factoryd.WorkLock, 1)
	go func() {
		l, err := factoryd.AcquireWorkLock(ctx, db, 20*time.Millisecond, func() { close(waited) })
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

func TestAWorkLockIsFreedWhenItsSessionEnds(t *testing.T) {
	db := pgStore(t, "").DB()
	ctx := context.Background()
	if _, err := factoryd.AcquireWorkLock(ctx, db, 20*time.Millisecond, func() {}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, killLockHolders); err != nil {
		t.Fatal(err)
	}
	second, err := factoryd.AcquireWorkLock(ctx, db, 20*time.Millisecond, func() {})
	if err != nil {
		t.Fatal(err)
	}
	second.Release()
}

func TestWaitingForTheWorkLockEndsWithItsContext(t *testing.T) {
	db := pgStore(t, "").DB()
	first, err := factoryd.AcquireWorkLock(context.Background(), db, 20*time.Millisecond, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer first.Release()
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if _, err := factoryd.AcquireWorkLock(ctx, db, 20*time.Millisecond, func() {}); err != context.DeadlineExceeded {
		t.Fatalf("err = %v, want context.DeadlineExceeded", err)
	}
}

func TestKeepReportsALostWorkLockConnection(t *testing.T) {
	db := pgStore(t, "").DB()
	l, err := factoryd.AcquireWorkLock(context.Background(), db, 20*time.Millisecond, func() {})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(context.Background(), killLockHolders); err != nil {
		t.Fatal(err)
	}
	if err := l.Keep(context.Background(), 20*time.Millisecond); err == nil {
		t.Fatal("Keep returned nil after its connection was terminated")
	}
}

func TestKeepReturnsNilWhenItsContextEnds(t *testing.T) {
	db := pgStore(t, "").DB()
	l, err := factoryd.AcquireWorkLock(context.Background(), db, 20*time.Millisecond, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Release()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := l.Keep(ctx, 20*time.Millisecond); err != nil {
		t.Fatalf("Keep = %v, want nil once its context ended with the connection alive", err)
	}
}
