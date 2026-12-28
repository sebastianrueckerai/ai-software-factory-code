package engine_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// A card's end hands its freed slot to the queue's line: the cards that
// wait for a slot, the longest waiting first, then the rest in filing
// order, the issue number breaking a same-second tie, and the pull
// stops at the bound with the refusal on the row it left.
func TestAnEndHandsTheFreedSlotToTheOldestQueuedCard(t *testing.T) {
	ctx := context.Background()
	base := time.Now()
	card := func(id string, issue int64, at time.Time) kernel.Task {
		return kernel.Task{ID: id, Kind: "agent", Track: "direct", Repository: repo,
			Status: "queued", CreatedAt: at, IssueNumber: issue}
	}
	t.Run("the end pulls the next queued card", func(t *testing.T) {
		w := newWorld(t, 1, nil)
		w.task(kernel.Task{ID: "t-done", Kind: "agent", Track: "direct", Repository: repo,
			Status: "running", CreatedAt: base, IssueNumber: 1})
		w.task(card("t-q", 2, base.Add(time.Minute)))
		if err := w.runAct(stepnames.ActivityFinish, "t-done", "done", ""); err != nil {
			t.Fatalf("Finish: %v", err)
		}
		if got := w.flows.started; !slices.Equal(got, []string{"t-q"}) {
			t.Fatalf("starts = %v, want the freed slot to start the queued card", got)
		}
		q, _, _ := w.pg.Task(ctx, "t-q")
		if q.AdmittedAt == nil {
			t.Fatal("the pulled card carries no admission stamp")
		}
	})
	t.Run("a same-second burst is admitted in issue order", func(t *testing.T) {
		w := newWorld(t, 1, nil)
		same := base.Truncate(time.Second)
		w.task(kernel.Task{ID: "t-done", Kind: "agent", Track: "direct", Repository: repo,
			Status: "running", CreatedAt: same.Add(-time.Minute), IssueNumber: 1})
		w.task(card("t-aaa", 652, same)) // its id sorts first, its issue last
		w.task(card("t-zzz", 651, same))
		listed, err := w.pg.QueuedLine(ctx)
		if err != nil || len(listed) != 2 || listed[0].ID != "t-zzz" {
			t.Fatalf("queue order %v (%v), want t-zzz first: the issue number breaks the tie", listed, err)
		}
		if err := w.runAct(stepnames.ActivityFinish, "t-done", "done", ""); err != nil {
			t.Fatalf("Finish: %v", err)
		}
		if got := w.flows.started; !slices.Equal(got, []string{"t-zzz"}) {
			t.Fatalf("starts = %v, want the smaller issue number of the same second", got)
		}
		later, _, _ := w.pg.Task(ctx, "t-aaa")
		if later.AdmittedAt != nil {
			t.Fatal("the same-second card with the larger issue took the only slot")
		}
	})
	t.Run("the line puts the cards that wait for a slot first, the longest waiting first", func(t *testing.T) {
		w := newWorld(t, 1, nil)
		w.task(card("t-dep", 2, base))                      // filed first, waits on a dependency
		w.task(card("t-late", 3, base.Add(time.Minute)))    // waits for a slot since base+3m
		w.task(card("t-early", 4, base.Add(2*time.Minute))) // waits for a slot since base+2m
		w.task(card("t-fresh", 5, base.Add(-time.Minute)))  // never refused yet
		for id, r := range map[string]struct {
			why string
			at  time.Duration
		}{"t-dep": {"waits on #9", 0}, "t-late": {"work bound 1 of 1", 3 * time.Minute}, "t-early": {"work bound 1 of 1", 2 * time.Minute}} {
			if err := w.pg.SetQueueReason(ctx, id, r.why, false, base.Add(r.at)); err != nil {
				t.Fatal(err)
			}
		}
		listed, err := w.pg.QueuedLine(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, q := range listed {
			ids = append(ids, q.ID)
		}
		if want := []string{"t-early", "t-late", "t-fresh", "t-dep"}; !slices.Equal(ids, want) {
			t.Fatalf("line %v, want %v", ids, want)
		}
	})
	t.Run("a card waits for a slot from when its dependency cleared, not from its filing", func(t *testing.T) {
		w := newWorld(t, 1, nil)
		w.task(card("t-dep", 2, base))                   // filed first, on its dependency from base
		w.task(card("t-slot", 3, base.Add(time.Minute))) // filed after it, waits for a slot from base+1h
		for _, r := range []struct {
			id, why string
			at      time.Duration
		}{{"t-dep", "waits on #9", 0}, {"t-slot", "work bound 1 of 1", time.Hour}, {"t-dep", "work bound 1 of 1", 2 * time.Hour}} {
			if err := w.pg.SetQueueReason(ctx, r.id, r.why, false, base.Add(r.at)); err != nil {
				t.Fatal(err)
			}
		}
		listed, err := w.pg.QueuedLine(ctx)
		if err != nil || len(listed) != 2 || listed[0].ID != "t-slot" || !listed[1].QueueSince.Equal(base.Add(2*time.Hour).Truncate(time.Microsecond)) {
			t.Fatalf("line %v (%v), want t-slot first and t-dep waiting since its dependency cleared at base+2h", listed, err)
		}
	})
	t.Run("the pull stops at the bound", func(t *testing.T) {
		w := newWorld(t, 1, nil)
		w.task(kernel.Task{ID: "t-done", Kind: "agent", Track: "direct", Repository: repo,
			Status: "running", CreatedAt: base, IssueNumber: 1})
		w.task(card("t-q1", 2, base.Add(time.Minute)))
		w.task(card("t-q2", 3, base.Add(2*time.Minute)))
		if err := w.runAct(stepnames.ActivityFinish, "t-done", "done", ""); err != nil {
			t.Fatalf("Finish: %v", err)
		}
		if got := w.flows.started; !slices.Equal(got, []string{"t-q1"}) {
			t.Fatalf("starts = %v, want the oldest queued card alone", got)
		}
		q2, _, _ := w.pg.Task(ctx, "t-q2")
		if q2.AdmittedAt != nil || q2.QueueReason != "work bound 1 of 1" {
			t.Fatalf("the third card: admitted %v, reason %q; want unstamped at the bound's reason", q2.AdmittedAt, q2.QueueReason)
		}
	})
}
