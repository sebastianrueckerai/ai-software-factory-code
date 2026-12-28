package engine_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// updateBench is a project whose update routine may spend budget in a day,
// with room for three cards at once, and an update card adder.
func updateBench(t *testing.T, budget float64) (*world, factoryd.BoundedWorkflows, func(id, status string, issue int64, priority int)) {
	w := bench(t)
	base := time.Now().Add(-time.Hour)
	b := factoryd.BoundedWorkflows{Workflows: w.flows, Store: w.pg, Updates: w.pg, Policy: func() policy.Tree {
		tree := demoTree(3, nil)
		p := tree.Projects["demo"]
		p.Routines = []policy.Routine{{Name: "update", Files: policy.FilesPullRequest, Pass: policy.PassUpdate, BudgetEUR: budget}}
		tree.Projects["demo"] = p
		return tree
	}}
	return w, b, func(id, status string, issue int64, priority int) {
		w.task(kernel.Task{ID: id, Kind: "agent", Track: "direct", Repository: repo, Status: status, Source: kernel.SourceBump, Priority: priority,
			CreatedAt: base.Add(time.Duration(issue) * time.Minute), IssueNumber: issue})
	}
}

func (w *world) set(query string, args ...any) {
	w.t.Helper()
	if _, err := w.pg.DB().ExecContext(w.t.Context(), query, args...); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) reason(id string) string {
	w.t.Helper()
	t, _, err := w.pg.Task(w.t.Context(), id)
	if err != nil {
		w.t.Fatal(err)
	}
	return t.QueueReason
}

// A project's update cards run one at a time, the highest priority first,
// then the oldest: a card waits on the one ahead until that one merged or
// ended. An ordinary card waits on none of them.
func TestAProjectsUpdateCardsStartOneAtATime(t *testing.T) {
	ctx := context.Background()
	w, b, card := updateBench(t, 0)
	card("t-1", "queued", 1, 0)
	card("t-2", "queued", 2, 2)
	card("t-3", "queued", 3, 0)
	w.task(kernel.Task{ID: "t-4", Kind: "agent", Track: "direct", Repository: repo, Status: "queued", Source: kernel.SourceWebhook, IssueNumber: 4})
	start := func() {
		t.Helper()
		for _, id := range []string{"t-1", "t-2", "t-3", "t-4"} {
			if err := b.Start(ctx, id); err != nil {
				t.Fatal(err)
			}
		}
	}
	start()
	if got := w.flows.started; !slices.Equal(got, []string{"t-2", "t-4"}) || w.reason("t-1") != "waits on #2" || w.reason("t-3") != "waits on #2" {
		t.Fatalf("starts %v, reasons %q and %q; want #2 and the ordinary card, the rest on #2", got, w.reason("t-1"), w.reason("t-3"))
	}
	w.set(`UPDATE tasks SET status = 'in-review' WHERE id = 't-2'`)
	w.flows.started = nil
	if err := b.Start(ctx, "t-1"); err != nil || len(w.flows.started) != 0 || w.reason("t-1") != "waits on #2" {
		t.Fatalf("%v: starts %v, reason %q; want #1 behind the card in review", err, w.flows.started, w.reason("t-1"))
	}
	w.set(`UPDATE tasks SET status = 'merged', finished_at = now() WHERE id = 't-2'`)
	for _, id := range []string{"t-3", "t-1"} {
		if err := b.Start(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if got := w.flows.started; !slices.Equal(got, []string{"t-1"}) || w.reason("t-3") != "waits on #1" {
		t.Fatalf("after the merge: starts %v, #3 %q; want the older #1 and #3 behind it", got, w.reason("t-3"))
	}
}

// A card a human holds keeps no other update card from its turn.
func TestAHeldUpdateCardIsAheadOfNoOne(t *testing.T) {
	w, b, card := updateBench(t, 0)
	card("t-1", "queued", 1, 0)
	card("t-2", "queued", 2, 0)
	w.set(`UPDATE tasks SET hold_at = now(), hold_reason = 'wait' WHERE id = 't-1'`)
	if err := b.Start(context.Background(), "t-2"); err != nil || !slices.Equal(w.flows.started, []string{"t-2"}) {
		t.Fatalf("%v: starts %v, reason %q; want #2", err, w.flows.started, w.reason("t-2"))
	}
}

// The update cards that started in the last 24 hours bound the next one by
// what they spent.
func TestTheUpdateBudgetBoundsARollingDay(t *testing.T) {
	for _, tc := range []struct {
		name  string
		spent float64
		age   time.Duration
		want  string
	}{
		{"spent", 40, 23 * time.Hour, "update budget"},
		{"a cent below", 39.99, 23 * time.Hour, ""},
		{"spent the day before", 40, 25 * time.Hour, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, b, card := updateBench(t, 40)
			card("t-1", "queued", 1, 0)
			card("t-2", "queued", 2, 0)
			w.set(`INSERT INTO ledger (task_id, kind, ref, eur) VALUES ('t-1', 'model', 'small', $1)`, tc.spent)
			w.set(`UPDATE tasks SET status = 'done', finished_at = now(), admitted_at = $1, spent_eur = $2 WHERE id = 't-1'`, time.Now().Add(-tc.age), tc.spent)
			if err := b.Start(context.Background(), "t-2"); err != nil {
				t.Fatal(err)
			}
			if started := len(w.flows.started) == 1; started != (tc.want == "") || w.reason("t-2") != tc.want {
				t.Fatalf("starts %v, reason %q, want %q", w.flows.started, w.reason("t-2"), tc.want)
			}
		})
	}
}

// Queued update cards count in no queue: the cap and the refill read the
// work a human or the planner filed.
func TestQueuedUpdateCardsCountInNoQueue(t *testing.T) {
	w, _, card := updateBench(t, 0)
	for i := range 20 {
		card("t-u"+string(rune('a'+i)), "queued", int64(i+1), 0)
	}
	w.task(kernel.Task{ID: "t-w", Kind: "agent", Track: "direct", Repository: repo, Status: "queued", Source: kernel.SourceWebhook, IssueNumber: 30})
	if n, err := w.pg.CountQueue(t.Context(), repo); err != nil || n != 1 {
		t.Fatalf("the queue counts %d (%v), want the one ordinary card", n, err)
	}
}

// The next part of the cluster waits until the move before it was judged:
// its card stays in review through the judgment. A part's
// queued cards take no place in the queue, like a unit's.
func TestAPartsCardHoldsTheNextOneUntilItWasJudged(t *testing.T) {
	ctx := context.Background()
	w, b, _ := updateBench(t, 0)
	for i, id := range []string{"t-1", "t-2"} {
		w.task(kernel.Task{ID: id, Kind: "agent", Track: "direct", Repository: repo, Status: "queued", Source: kernel.SourcePart, IssueNumber: int64(i + 1)})
	}
	if n, err := w.pg.CountQueue(ctx, repo); err != nil || n != 0 {
		t.Errorf("the queue counts %d (%v), want no card of a part", n, err)
	}
	for _, status := range []string{"running", "in-review"} {
		w.set(`UPDATE tasks SET status = $1 WHERE id = 't-1'`, status)
		if err := b.Start(ctx, "t-2"); err != nil || len(w.flows.started) != 0 || w.reason("t-2") != "waits on #1" {
			t.Fatalf("%v: with #1 %s: starts %v, reason %q; want #2 behind it", err, status, w.flows.started, w.reason("t-2"))
		}
	}
	w.set(`UPDATE tasks SET status = 'done', finished_at = now() WHERE id = 't-1'`)
	if err := b.Start(ctx, "t-2"); err != nil || !slices.Equal(w.flows.started, []string{"t-2"}) {
		t.Fatalf("%v: starts %v, reason %q; want #2 once #1 is done", err, w.flows.started, w.reason("t-2"))
	}
}
