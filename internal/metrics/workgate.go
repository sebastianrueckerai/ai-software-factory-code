package metrics

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"
)

// WorkStarts holds what factoryd starts as work, the loops, the passes and
// the Temporal worker, until Open: a factoryd that waits for the previous
// one to end its sessions wires itself, serves its health and starts none
// of it. Pause ends the loops again, and the next Open starts them anew. A
// nil *WorkStarts starts at once.
type WorkStarts struct {
	mu      sync.Mutex
	steps   []func()
	loops   []workLoop
	open    bool
	cancels []context.CancelFunc
	running sync.WaitGroup
	// work ends with the next Pause, end ends it
	work context.Context
	end  context.CancelFunc
	// ended: End ran, and no Open starts the work again
	ended bool
}

type workKey struct{}

// Context is ctx carrying the work that runs until the next Pause, which
// Detached reads.
func (w *WorkStarts) Context(ctx context.Context) context.Context {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.carry(ctx)
}

// carry is Context; the caller holds w.mu.
func (w *WorkStarts) carry(ctx context.Context) context.Context {
	if w.work == nil {
		w.work, w.end = context.WithCancel(context.Background())
	}
	return context.WithValue(ctx, workKey{}, w.work)
}

// Admit is ctx for one request of the running work: it carries the work,
// and a Pause ends it. false, with no context, while no work runs.
func (w *WorkStarts) Admit(ctx context.Context) (context.Context, context.CancelFunc, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.open {
		return nil, nil, false
	}
	ctx, cancel := context.WithCancel(w.carry(ctx))
	stop := context.AfterFunc(w.work, cancel)
	return ctx, func() { stop(); cancel() }, true
}

// detached has a caller's values and the work's end.
type detached struct {
	context.Context
	values context.Context
}

func (d detached) Value(key any) any { return d.values.Value(key) }

// Detached is ctx for what outlives its caller: ctx's end does not end it,
// and the end of the work that ctx carries does. It is
// context.WithoutCancel for a ctx that carries none.
func Detached(ctx context.Context) context.Context {
	values := context.WithoutCancel(ctx)
	if work, ok := ctx.Value(workKey{}).(context.Context); ok {
		return detached{work, values}
	}
	return values
}

type workLoop struct {
	ctx  context.Context
	step func(ctx context.Context)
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

// Loop is Do for a step that runs on its own goroutine and returns once its
// context has ended, by ctx or by a Pause. The Open after a Pause runs it
// again.
func (w *WorkStarts) Loop(ctx context.Context, step func(ctx context.Context)) {
	if w == nil {
		go step(ctx)
		return
	}
	w.Do(func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		l := workLoop{ctx, step}
		w.loops = append(w.loops, l)
		if w.open {
			w.start(l)
		}
	})
}

// start runs l on its own goroutine; the caller holds w.mu.
func (w *WorkStarts) start(l workLoop) {
	ctx, cancel := context.WithCancel(w.carry(l.ctx))
	w.cancels = append(w.cancels, cancel)
	w.running.Go(func() { l.step(ctx) })
}

// Pause holds the steps to come, ends the loops, the requests admitted and
// what they detached, and waits until each loop has returned.
func (w *WorkStarts) Pause() {
	w.mu.Lock()
	w.open = false
	for _, cancel := range w.cancels {
		cancel()
	}
	w.cancels = nil
	if w.end != nil {
		w.end()
		if !w.ended {
			w.work, w.end = nil, nil
		}
	}
	w.mu.Unlock()
	w.running.Wait()
}

// End is the last Pause, before this factoryd hands on the work lock: no
// Open starts the work again. It waits up to wait for the loops.
func (w *WorkStarts) End(wait time.Duration) {
	w.mu.Lock()
	w.ended = true
	w.carry(context.Background())
	w.mu.Unlock()
	done := make(chan struct{})
	go func() {
		w.Pause()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(wait):
		log.Printf("end the work: a loop still runs after %s", wait)
	}
}

// Open starts the loops a Pause ended, then runs every held step in the
// order it was added, and every later one at its call. After End it does
// nothing.
func (w *WorkStarts) Open() {
	w.mu.Lock()
	if w.ended {
		w.mu.Unlock()
		return
	}
	steps := w.steps
	w.steps, w.open = nil, true
	for _, l := range w.loops {
		w.start(l)
	}
	w.mu.Unlock()
	for _, step := range steps {
		step()
	}
}

// Opened is whether the work runs: Open ran, and no Pause since.
func (w *WorkStarts) Opened() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.open
}

// WorkLock is the session-level advisory lock of the factoryd whose work
// runs. Postgres frees it when its connection ends, at a graceful stop
// (Release), a crash or a switchover of the database, so no factoryd waits
// on a dead one.
type WorkLock struct {
	db   *sql.DB
	mu   sync.Mutex // guards conn and self
	conn *sql.Conn
	self lockSession
}

// lockSession is the database's session that took the lock: its process
// and that process's start, as the database writes it. A process id alone
// can be another session's after a switchover.
type lockSession struct {
	pid   int
	start string
}

const workLockSQL = `hashtext('factory-work')`

// errLockTaken: another session holds the work lock.
var errLockTaken = errors.New("another factoryd holds the work lock")

// lockAnswer bounds each question to the database about the lock.
const lockAnswer = 5 * time.Second

// AcquireWorkLock waits until the lock is free, polling every poll, and
// takes it. waiting is called once, when the lock was taken by another. It
// returns the context's error when ctx ends first. A database error is
// logged and retried: the new factoryd is ready and waits on.
func AcquireWorkLock(ctx context.Context, db *sql.DB, poll time.Duration, waiting func()) (*WorkLock, error) {
	l := &WorkLock{db: db}
	var told bool
	for {
		err := l.take(ctx)
		switch {
		case err == nil:
			return l, nil
		case ctx.Err() != nil:
			return nil, ctx.Err()
		case !errors.Is(err, errLockTaken):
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

// take takes the lock on a new connection. The session that held it for
// this WorkLock before can outlive its connection in the database, so take
// ends that one first. errLockTaken says that another session was seen
// holding the lock; any other error leaves open who holds it.
func (l *WorkLock) take(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, lockAnswer)
	defer cancel()
	l.mu.Lock()
	defer l.mu.Unlock()
	drop(l.conn)
	l.conn = nil
	conn, err := l.db.Conn(ctx)
	if err != nil {
		return err
	}
	kept := false
	defer func() {
		if !kept {
			drop(conn)
		}
	}()
	if l.self.pid != 0 {
		if _, err := conn.ExecContext(ctx, `SELECT pg_terminate_backend(pid, 2000) FROM pg_stat_activity WHERE pid = $1 AND backend_start::text = $2`,
			l.self.pid, l.self.start); err != nil {
			return err
		}
	}
	var got bool
	var self lockSession
	if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock(`+workLockSQL+`), pid, backend_start::text FROM pg_stat_activity WHERE pid = pg_backend_pid()`).
		Scan(&got, &self.pid, &self.start); err != nil {
		return err
	}
	if got {
		kept, l.conn, l.self = true, conn, self
		return nil
	}
	var taken bool
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM pg_locks WHERE locktype = 'advisory' AND granted AND objsubid = 1
		AND database = (SELECT oid FROM pg_database WHERE datname = current_database())
		AND (classid::bigint << 32) | objid::bigint = `+workLockSQL+`)`).Scan(&taken); err != nil {
		return err
	}
	if taken {
		return errLockTaken
	}
	return errors.New("the work lock went free as it was asked for")
}

// drop closes conn's connection, so the pool never hands out a session that
// may hold the lock.
func drop(conn *sql.Conn) {
	if conn == nil {
		return
	}
	conn.Raw(func(any) error { return driver.ErrBadConn }) // #nosec G104 -- ErrBadConn is how a caller has the pool close the connection
	conn.Close()                                           // #nosec G104 -- the connection is gone
}

func (l *WorkLock) ping(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, lockAnswer)
	defer cancel()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn == nil {
		return errors.New("no session holds it")
	}
	return l.conn.PingContext(ctx)
}

// Keep proves every interval that the lock is held, until ctx ends. When
// it cannot, it takes the lock again. A first try that takes it leaves the
// work running: the lock was free, so no other factoryd works. Otherwise
// Keep calls pause, which ends the work, and proves on; once it holds the
// lock and pause has returned, it calls resume, again when resume fails.
// It returns an error, and the process must end at once, when another
// factoryd holds the lock, when the work has not started again within
// bound, or when the pool that the work reads through answered nothing for
// bound.
func (l *WorkLock) Keep(ctx context.Context, interval, bound time.Duration, pause func(), resume func() error) error {
	var silent time.Time // since when the pool answers nothing
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(interval):
		}
		pool := make(chan error, 1)
		go func() {
			ctx, cancel := context.WithTimeout(ctx, lockAnswer)
			defer cancel()
			pool <- l.db.PingContext(ctx)
		}()
		if err := l.ping(ctx); err != nil && ctx.Err() == nil {
			log.Printf("work lock: its connection is gone: %v", err)
			if err := l.retake(ctx, interval, bound, pause, resume); err != nil {
				return err
			}
		}
		err := <-pool
		switch {
		case ctx.Err() != nil:
			return nil
		case err == nil:
			silent = time.Time{}
		case silent.IsZero():
			silent = time.Now()
			log.Printf("work lock: the database pool does not answer: %v", err)
		case time.Since(silent) >= bound:
			return fmt.Errorf("the database pool answered nothing for %s: %w", bound, err)
		}
	}
}

// retake is Keep's way back from a lost lock.
func (l *WorkLock) retake(ctx context.Context, poll, bound time.Duration, pause func(), resume func() error) error {
	end := time.NewTimer(bound)
	defer end.Stop()
	var paused chan struct{}
	for ended := false; ; {
		err := l.ping(ctx)
		if err != nil {
			err = l.take(ctx)
		}
		held := err == nil
		if held && paused == nil {
			log.Printf("work lock: taken again at once, so the work ran on")
			return nil
		}
		if held && ended {
			if err = resume(); err == nil {
				log.Printf("work lock: held again, and the work started again")
				return nil
			}
		}
		switch {
		case ctx.Err() != nil:
			return nil
		case errors.Is(err, errLockTaken):
			return err
		case err != nil:
			log.Printf("work lock: %v; trying again in %s", err, poll)
		}
		if paused == nil {
			paused = make(chan struct{})
			go func() {
				defer close(paused)
				pause()
			}()
		}
		again := time.NewTimer(poll)
		drained := paused
		if ended {
			drained = nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-end.C:
			return fmt.Errorf("the work did not start again within %s of the lost work lock: %w", bound, cmp.Or(err, errors.New("it had not ended")))
		case <-drained:
			ended = true
		case <-again.C:
		}
		again.Stop()
	}
}

// Release frees the lock for the next factoryd; one that is lost already
// is free.
func (l *WorkLock) Release() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conn == nil {
		return nil
	}
	_, err := l.conn.ExecContext(ctx, `SELECT pg_advisory_unlock(`+workLockSQL+`)`)
	if cerr := l.conn.Close(); err == nil {
		err = cerr
	}
	return err
}
