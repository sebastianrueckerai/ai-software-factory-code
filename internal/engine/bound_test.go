package engine_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The work bound holds a queued card's start: over its project's bound, on
// an open dependency, at the month cap or with no issue yet it stays queued
// holding no slot with why on its row; under them it is stamped admitted
// before its start; a card past its start and a card already admitted
// start as their own heal.
func TestTheWorkBoundHoldsAQueuedCardsStart(t *testing.T) {
	ctx := context.Background()
	card := func(id, status string, at time.Time, issue int64) kernel.Task {
		return kernel.Task{ID: id, Kind: "agent", Track: "direct", Repository: repo,
			Status: status, CreatedAt: at, IssueNumber: issue}
	}
	base := time.Now()
	t.Run("over the bound", func(t *testing.T) {
		w := bench(t)
		w.task(card("t-run", "running", base, 1))
		w.task(card("t-q", "queued", base.Add(time.Minute), 2))
		b := bounded(w.pg, 1, w.flows, nil, nil)
		if err := b.Start(ctx, "t-q"); err != nil {
			t.Fatal(err)
		}
		if got := w.flows.started; len(got) != 0 {
			t.Fatalf("starts = %v, want none over the bound", got)
		}
		q, _, _ := w.pg.Task(ctx, "t-q")
		if q.AdmittedAt != nil || q.QueueReason != "work bound 1 of 1" {
			t.Fatalf("admitted at %v, reason %q; want unstamped at the bound's reason", q.AdmittedAt, q.QueueReason)
		}
		if n, _ := w.pg.CountAdmitted(ctx, repo); n != 1 {
			t.Fatalf("admitted = %d, want the running card alone: the queued card holds no slot", n)
		}
	})
	t.Run("under the bound", func(t *testing.T) {
		w := bench(t)
		w.task(card("t-run", "running", base, 1))
		w.task(card("t-q", "queued", base.Add(time.Minute), 2))
		b := bounded(w.pg, 2, w.flows, nil, nil)
		if err := b.Start(ctx, "t-q"); err != nil {
			t.Fatal(err)
		}
		if got := w.flows.started; !slices.Equal(got, []string{"t-q"}) {
			t.Fatalf("starts = %v, want t-q", got)
		}
		q, _, _ := w.pg.Task(ctx, "t-q")
		if q.AdmittedAt == nil {
			t.Fatal("an admitted card carries no stamp")
		}
		// the heal start of an admitted card goes through and keeps its stamp
		if err := b.Start(ctx, "t-q"); err != nil {
			t.Fatal(err)
		}
		if got := w.flows.started; !slices.Equal(got, []string{"t-q", "t-q"}) {
			t.Fatalf("starts = %v, want the heal start too", got)
		}
		again, _, _ := w.pg.Task(ctx, "t-q")
		if !again.AdmittedAt.Equal(*q.AdmittedAt) {
			t.Fatal("the stamp moved on a second start")
		}
	})
	t.Run("a running card restarts as its own heal", func(t *testing.T) {
		w := bench(t)
		w.task(card("t-run", "running", base, 1))
		b := bounded(w.pg, 1, w.flows, nil, nil)
		if err := b.Start(ctx, "t-run"); err != nil {
			t.Fatal(err)
		}
		if got := w.flows.started; !slices.Equal(got, []string{"t-run"}) {
			t.Fatalf("starts = %v, want the heal of the running card", got)
		}
	})
	t.Run("on an open dependency", func(t *testing.T) {
		w := bench(t)
		w.task(card("t-dep", "running", base, 2))
		w.task(card("t-q", "queued", base.Add(time.Minute), 3))
		if err := w.pg.AddTaskDeps(ctx, "t-q", []string{"t-dep"}); err != nil {
			t.Fatal(err)
		}
		b := bounded(w.pg, 3, w.flows, nil, nil)
		if err := b.Start(ctx, "t-q"); err != nil {
			t.Fatal(err)
		}
		if got := w.flows.started; len(got) != 0 {
			t.Fatalf("starts = %v, want none while the dependency is open", got)
		}
		q, _, _ := w.pg.Task(ctx, "t-q")
		if q.AdmittedAt != nil || q.QueueReason != "waits on #2" {
			t.Fatalf("admitted at %v, reason %q; want unstamped at waits on #2", q.AdmittedAt, q.QueueReason)
		}
		// a dependency that ended closed admits the card: its workflow asks
		// a person what to do, which needs it started
		w.task(card("t-dep2", "running", base, 4))
		if err := w.pg.AddTaskDeps(ctx, "t-q", []string{"t-dep2"}); err != nil {
			t.Fatal(err)
		}
		if err := w.pg.EndClosed(ctx, "t-dep2", []string{"running"}, "closed by hand"); err != nil {
			t.Fatal(err)
		}
		if err := b.Start(ctx, "t-q"); err != nil {
			t.Fatal(err)
		}
		if got := w.flows.started; !slices.Equal(got, []string{"t-q"}) {
			t.Fatalf("starts = %v, want the card started with its closed dependency", got)
		}
	})
	t.Run("on its own plan, which failed", func(t *testing.T) {
		w := bench(t)
		plan := card("t-plan", "failed", base, 2)
		plan.Track = "plan"
		w.task(plan)
		q := card("t-q", "queued", base.Add(time.Minute), 3)
		q.Parent, q.PlanKey, q.Source = "t-plan", "ui", kernel.SourcePlan
		w.task(q)
		if err := w.pg.AddTaskDeps(ctx, "t-q", []string{"t-plan"}); err != nil {
			t.Fatal(err)
		}
		if err := bounded(w.pg, 3, w.flows, nil, nil).Start(ctx, "t-q"); err != nil {
			t.Fatal(err)
		}
		if got, _, _ := w.pg.Task(ctx, "t-q"); len(w.flows.started) != 0 || got.QueueReason != "waits on #2, the plan, which failed: the plan's card asks" {
			t.Fatalf("starts %v, reason %q; want none, waiting on the failed plan's case", w.flows.started, got.QueueReason)
		}
	})
	t.Run("at the month cap", func(t *testing.T) {
		budget := &policy.ProjectBudget{MonthEUR: 10}
		w := bench(t)
		w.task(card("t-q", "queued", base, 1))
		b := bounded(w.pg, 2, w.flows, nil, budget)
		w.task(card("t-spent", "done", base, 9))
		if _, err := w.pg.DB().ExecContext(ctx,
			`INSERT INTO ledger (task_id, kind, ref, eur) VALUES ('t-spent', $1, 'litellm', 10)`,
			policy.KindModel); err != nil {
			t.Fatal(err)
		}
		if err := b.Start(ctx, "t-q"); err != nil {
			t.Fatal(err)
		}
		if got := w.flows.started; len(got) != 0 {
			t.Fatalf("starts = %v, want none at the month budget", got)
		}
		q, _, _ := w.pg.Task(ctx, "t-q")
		if q.QueueReason != "project month cap" {
			t.Fatalf("reason %q, want project month cap", q.QueueReason)
		}
	})
	t.Run("a card with no issue yet is not admitted nor listed", func(t *testing.T) {
		w := bench(t)
		w.task(card("t-half", "queued", base, 0))
		b := bounded(w.pg, 2, w.flows, nil, nil)
		if err := b.Start(ctx, "t-half"); err != nil {
			t.Fatal(err)
		}
		if got := w.flows.started; len(got) != 0 {
			t.Fatalf("starts = %v, want none for a card with no issue", got)
		}
		if listed, err := w.pg.ListQueuedByRepository(ctx, repo); err != nil || len(listed) != 0 {
			t.Fatalf("queued of %s = %v (%v); want the half-made card unlisted", repo, listed, err)
		}
		q, _, _ := w.pg.Task(ctx, "t-half")
		if q.AdmittedAt != nil {
			t.Fatal("a half-filed card was stamped admitted")
		}
		// once its issue is filed the pull starts it
		if _, err := w.pg.DB().ExecContext(ctx, `UPDATE tasks SET issue_number = 7 WHERE id = 't-half'`); err != nil {
			t.Fatal(err)
		}
		if err := b.Start(ctx, "t-half"); err != nil {
			t.Fatal(err)
		}
		if got := w.flows.started; !slices.Equal(got, []string{"t-half"}) {
			t.Fatalf("starts = %v, want the card once its issue is filed", got)
		}
	})
}
