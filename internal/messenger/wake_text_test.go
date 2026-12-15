package messenger_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// The marks and the cursor are rows, so a restart changes nothing: what one
// Waker handled stays handled, and what it left blocked still starts.
func TestTheMarksSurviveARestart(t *testing.T) {
	r := wakeNewRig(t, "wake", nil)
	wakeClimb(t, r.s, "sf/wake", "t-1", "Raise the month cap?")
	r.drain(t)
	wakeClimb(t, r.s, "sf/wake", "t-2", "Fund the build?")
	r.drain(t)
	if calls := r.starter.recorded(); len(calls) != 1 {
		t.Fatalf("%d wakes, want the one before the restart", len(calls))
	}
	second := &wakeStarter{}
	w2 := &factoryd.Waker{Store: r.s, Start: second, Now: r.w.Now, Current: r.w.Current}
	r.advance(11 * time.Second)
	if err := w2.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	w2.Drain()
	calls := second.recorded()
	if len(calls) != 1 || !strings.Contains(calls[0].text, "Fund the build?") ||
		strings.Contains(calls[0].text, "Raise the month cap?") {
		t.Fatalf("the restart's wake = %+v, want only the blocked case", calls)
	}
}
