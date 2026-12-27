package metrics_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
)

func TestWorkStartsHoldStepsUntilOpenThenRunThemInOrder(t *testing.T) {
	w := &metrics.WorkStarts{}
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

// A pause waits for the loops' ends, holds what is added meanwhile, and the
// next Open starts each loop once more and no Do step twice.
func TestWorkStartsPauseEndsTheLoopsAndOpenStartsThemAgain(t *testing.T) {
	w := &metrics.WorkStarts{}
	events := make(chan string, 16)
	loop := func(name string) func(context.Context) {
		return func(ctx context.Context) {
			events <- name + " starts"
			<-ctx.Done()
			events <- name + " ends"
		}
	}
	took := func(n int) []string {
		var got []string
		for range n {
			got = append(got, <-events)
		}
		slices.Sort(got)
		return got
	}
	w.Do(func() { events <- "step" })
	w.Loop(t.Context(), loop("a"))
	w.Open()
	if got := took(2); !slices.Equal(got, []string{"a starts", "step"}) {
		t.Fatalf("Open ran %v", got)
	}
	w.Pause()
	if len(events) != 1 || <-events != "a ends" || w.Opened() {
		t.Fatal("Pause returned before the loop had ended, or the work still counts as running")
	}
	w.Loop(t.Context(), loop("b"))
	if len(events) != 0 {
		t.Fatalf("a loop added in the pause ran: %s", <-events)
	}
	w.Open()
	if got := took(2); !slices.Equal(got, []string{"a starts", "b starts"}) || !w.Opened() {
		t.Fatalf("the second Open ran %v, want each loop once", got)
	}
	w.Pause()
	if got := took(2); !slices.Equal(got, []string{"a ends", "b ends"}) || len(events) != 0 {
		t.Fatalf("the second Pause ended %v", got)
	}
}

// A pause ends the requests admitted before it and what they detached, and
// admits none. What a request detached outlives the request alone.
func TestAPauseEndsWhatTheWorkAdmitted(t *testing.T) {
	type key struct{}
	w := &metrics.WorkStarts{}
	if _, _, ok := w.Admit(t.Context()); ok {
		t.Fatal("a request was admitted before the work started")
	}
	w.Open()
	req, end, ok := w.Admit(context.WithValue(t.Context(), key{}, "v"))
	if !ok {
		t.Fatal("no request is admitted while the work runs")
	}
	tail := metrics.Detached(metrics.Detached(req))
	child, stop := context.WithCancel(tail)
	defer stop()
	end()
	if req.Err() == nil || tail.Err() != nil || child.Err() != nil || tail.Value(key{}) != "v" {
		t.Fatalf("after the request: its context %v, its tail %v with %v, want the tail alone to go on", req.Err(), tail.Err(), tail.Value(key{}))
	}
	req, end, _ = w.Admit(t.Context())
	defer end()
	w.Pause()
	<-req.Done()
	<-child.Done()
	if _, _, ok := w.Admit(t.Context()); ok || tail.Err() == nil {
		t.Fatalf("after the pause: admitted %v, the tail's end %v", ok, tail.Err())
	}
	w.Open()
	if again, end, ok := w.Admit(t.Context()); !ok || again.Err() != nil {
		t.Fatal("the work that started again admits no request")
	} else {
		end()
	}
	if ctx := metrics.Detached(t.Context()); ctx.Done() != nil {
		t.Fatal("a context of no work ends")
	}
}
