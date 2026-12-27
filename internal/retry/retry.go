// Package retry tries a step again while a service it needs restarts.
package retry

import (
	"context"
	"errors"
	"net"
	"time"
)

// Waits is how long a step is tried. The waits between its tries start at
// First and double up to Most, and the last try is at By.
type Waits struct {
	By          time.Time
	First, Most time.Duration
	// Now and Sleep are a test's clock; nil is the real one.
	Now   func() time.Time
	Sleep func(time.Duration)
}

// Do runs try until it succeeds, again refuses its error, By has passed or
// ctx has ended, and returns the last try's error. ctx ends the waits, not
// a try in flight.
func Do(ctx context.Context, w Waits, again func(error) bool, try func() error) error {
	now := w.Now
	if now == nil {
		now = time.Now
	}
	wait := w.First
	for {
		err := try()
		if err == nil || ctx.Err() != nil || !again(err) {
			return err
		}
		left := w.By.Sub(now())
		if left <= 0 {
			return err
		}
		if w.Sleep != nil {
			w.Sleep(min(wait, left))
		} else {
			timer := time.NewTimer(min(wait, left))
			select {
			case <-ctx.Done():
				timer.Stop()
				return err
			case <-timer.C:
			}
		}
		wait = min(2*wait, w.Most)
	}
}

// Unsent: err ended a request before its connection stood, so the other
// side never saw it.
func Unsent(err error) bool {
	var op *net.OpError
	return errors.As(err, &op) && op.Op == "dial"
}
