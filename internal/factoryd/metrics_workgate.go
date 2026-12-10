package factoryd

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"sync"
	"time"
)

// WorkStarts holds what factoryd starts as work, the loops, the passes and
// the Temporal worker, until Open: a factoryd that waits for the previous
// one to end its sessions wires itself, serves its health and starts none
// of it. A nil *WorkStarts starts at once.
type WorkStarts struct {
	mu    sync.Mutex
	steps []func()
	open  bool
}

// Do runs step, in order with the other steps, when the work starts; at once
// when it has.
func (w *WorkStarts) Do(step func()) {
	if w == nil {
		step()
		return
	}
	w.mu.Lock()
	if !w.open {
		w.steps = append(w.steps, step)
		w.mu.Unlock()
		return
	}
	w.mu.Unlock()
	step()
}

// Go is Do with step on a goroutine of its own.
func (w *WorkStarts) Go(step func()) {
	w.Do(func() { go step() })
}

// Open runs every held step in the order it was added, and every later one
// at its call.
func (w *WorkStarts) Open() {
	w.mu.Lock()
	steps := w.steps
	w.steps, w.open = nil, true
	w.mu.Unlock()
	for _, step := range steps {
		step()
	}
}

// Opened is whether Open ran.
func (w *WorkStarts) Opened() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.open
}

// WorkLock is the session-level advisory lock of the factoryd whose work
// runs. Postgres frees it when its connection ends, at a graceful stop
// (Release) or a crash, so no factoryd waits on a dead one.
type WorkLock struct {
	conn *sql.Conn
}

const workLockSQL = `hashtext('factory-work')`

// AcquireWorkLock waits until the lock is free, polling every poll, and
// takes it. waiting is called once, when the lock was taken by another. It
// returns the context's error when ctx ends first. A database error is
// logged and retried: the new factoryd is ready and waits on.
func AcquireWorkLock(ctx context.Context, db *sql.DB, poll time.Duration, waiting func()) (*WorkLock, error) {
	var told bool
	for {
		got, conn, err := tryWorkLock(ctx, db)
		if err == nil && got {
			return &WorkLock{conn: conn}, nil
		}
		if conn != nil {
			conn.Close() // #nosec G104 -- the connection is dropped to try again on a fresh one
		}
		switch {
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case err != nil:
			log.Printf("work lock: %v; trying again in %s", err, poll)
		case !told:
			told = true
			waiting()
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(poll):
		}
	}
}

func tryWorkLock(ctx context.Context, db *sql.DB) (bool, *sql.Conn, error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return false, nil, err
	}
	var got bool
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock(`+workLockSQL+`)`).Scan(&got); err != nil {
		return false, conn, err
	}
	return got, conn, nil
}

// Keep pings the lock's connection every interval until ctx ends. It
// returns the error of a ping that failed: the lock is then lost, and the
// work must stop at once, since the next factoryd may have taken it.
func (l *WorkLock) Keep(ctx context.Context, interval time.Duration) error {
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
			if err := l.conn.PingContext(ctx); err != nil && ctx.Err() == nil {
				return fmt.Errorf("the work lock's connection is gone: %w", err)
			}
		}
	}
}

// Release frees the lock for the next factoryd.
func (l *WorkLock) Release() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := l.conn.ExecContext(ctx, `SELECT pg_advisory_unlock(`+workLockSQL+`)`)
	if cerr := l.conn.Close(); err == nil {
		err = cerr
	}
	return err
}
