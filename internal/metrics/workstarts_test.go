package metrics_test

import (
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

func TestWorkStartsHoldStepsUntilOpenThenRunThemInOrder(t *testing.T) {
	w := &factoryd.WorkStarts{}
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

func TestWorkStartsGoRunsItsStepOnItsOwnGoroutineAfterOpen(t *testing.T) {
	w := &factoryd.WorkStarts{}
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

func TestANilWorkStartsRunsAStepAtOnce(t *testing.T) {
	var w *factoryd.WorkStarts
	ran := false
	w.Do(func() { ran = true })
	if !ran {
		t.Fatal("a nil WorkStarts held its step")
	}
}
