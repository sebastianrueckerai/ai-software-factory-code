package metrics

import (
	"context"
	"log"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// Passes runs factoryd's periodic passes, each on its own goroutine under a
// bound, so a pass that hangs holds none of the others. It keeps what
// /readyz and factory.pass.late read: each pass's newest end, and whether
// its last run passed its bound. A pass that has not ended yet ages from
// its start.
type Passes struct {
	// Starts holds each pass's first run until the work starts; nil starts
	// them at once.
	Starts *WorkStarts
	mu     sync.Mutex
	ended  map[string]time.Time
	late   map[string]bool
	wakes  map[string]chan struct{}
}

// Run starts pass name on its own goroutine (passLoop) until ctx ends, once
// the work starts, and again after each pause of the work.
func (p *Passes) Run(ctx context.Context, name string, every, bound time.Duration, fn func(context.Context) error) {
	p.RunLive(ctx, name, every, func() time.Duration { return bound }, fn)
}

// RunLive is Run with the bound read anew at the start of every run.
func (p *Passes) RunLive(ctx context.Context, name string, every time.Duration, bound func() time.Duration, fn func(context.Context) error) {
	p.mark(name, time.Now(), false)
	wake := make(chan struct{}, 1)
	p.mu.Lock()
	if p.wakes == nil {
		p.wakes = map[string]chan struct{}{}
	}
	p.wakes[name] = wake
	p.mu.Unlock()
	p.Starts.Loop(ctx, func(ctx context.Context) { p.passLoop(ctx, name, every, wake, bound, fn) })
}

// Wake has pass name run again at once, or right after the run it is in;
// its ticks go on as they were. A pass not started takes none.
func (p *Passes) Wake(name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case p.wakes[name] <- struct{}{}:
	default:
	}
}

// Ages is each pass's time since its newest end at now.
func (p *Passes) Ages(now time.Time) map[string]time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	ages := make(map[string]time.Duration, len(p.ended))
	for name, at := range p.ended {
		ages[name] = now.Sub(at)
	}
	return ages
}

// passLoop runs fn at once, then every `every` and on each wake, each run under a context
// bounded by bound, read at its start. A run past its bound is logged with its name and the
// time over, sets the gauge factory.pass.late{pass} to 1 until a run ends
// within the bound, and is cancelled by the context. Its error is then
// the deadline the bound lines already say, so it is not logged. A run
// never overlaps the one before it: one that ignores its context holds its
// own loop, and the watchdog shows it late at the bound.
func (p *Passes) passLoop(ctx context.Context, name string, every time.Duration, wake <-chan struct{}, bound func() time.Duration, fn func(context.Context) error) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		p.once(ctx, name, bound, fn)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-wake:
		}
	}
}

func (p *Passes) once(ctx context.Context, name string, boundOf func() time.Duration, fn func(context.Context) error) {
	start := time.Now()
	bound := boundOf()
	run, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- fn(run) }()
	var err error
	select {
	case err = <-done:
	case <-run.Done():
		if run.Err() == context.DeadlineExceeded {
			p.setLate(name)
			log.Printf("pass %s: still running at its bound of %s, so its context is cancelled", name, textutil.DurationText(bound))
		}
		err = <-done
	}
	end := time.Now()
	if err != nil && ctx.Err() == nil && run.Err() != context.DeadlineExceeded {
		log.Printf("pass %s: %v", name, err)
	}
	took := end.Sub(start)
	late := took > bound || run.Err() == context.DeadlineExceeded
	if late {
		log.Printf("pass %s: ended %s over its bound of %s", name, (took - bound).Round(time.Millisecond), textutil.DurationText(bound))
	}
	p.mark(name, end, late)
}

func (p *Passes) mark(name string, at time.Time, late bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ended == nil {
		p.ended, p.late = map[string]time.Time{}, map[string]bool{}
	}
	p.ended[name], p.late[name] = at, late
}

func (p *Passes) setLate(name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.late[name] = true
}
