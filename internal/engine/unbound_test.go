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

// A red main's fix-forward card and every card the bound leaves out start
// past a full bound, holding no slot, and a fix-forward keeps the
// dependency and month-cap waits on its row.
func TestAFixForwardCardStartsPastAFullBound(t *testing.T) {
	ctx := context.Background()
	base := time.Now()
	t.Run("the fix-forward starts and holds no slot", func(t *testing.T) {
		w := newWorld(t, 1, nil)
		w.task(kernel.Task{ID: "t-rev", Kind: "agent", Track: "direct", Repository: repo,
			Status: "in-review", Gate: factoryd.GateChecks, CreatedAt: base, IssueNumber: 4})
		w.task(kernel.Task{ID: "t-fix", Kind: "agent", Track: "direct", Repository: repo,
			Status: "queued", Source: factoryd.SourceMainFix, CreatedAt: base, IssueNumber: 5})
		b := bounded(w.pg, 1, w.flows, nil, nil)
		if err := b.Start(ctx, "t-fix"); err != nil {
			t.Fatal(err)
		}
		if got := w.flows.started; !slices.Equal(got, []string{"t-fix"}) {
			t.Fatalf("starts = %v, want the fix-forward card started past the full bound", got)
		}
		fix, _, _ := w.pg.Task(ctx, "t-fix")
		if fix.AdmittedAt == nil || !factoryd.IsSlotFree(fix) {
			t.Fatalf("admitted at %v, takesNoSlot %v; want the stamp and a card that takes no slot", fix.AdmittedAt, factoryd.IsSlotFree(fix))
		}
		if n, _ := w.pg.CountAdmitted(ctx, repo); n != 1 {
			t.Fatalf("admitted = %d, want the review card alone", n)
		}
	})
	t.Run("a roll starts and holds no slot", func(t *testing.T) {
		w := newWorld(t, 1, nil)
		w.task(kernel.Task{ID: "t-run", Kind: "agent", Track: "direct", Repository: repo,
			Status: "running", CreatedAt: base, IssueNumber: 1})
		w.task(kernel.Task{ID: "t-roll", Kind: "agent", Track: "direct", Repository: repo,
			Status: "queued", Source: factoryd.SourceRoll, CreatedAt: base, IssueNumber: 2})
		b := bounded(w.pg, 1, w.flows, nil, nil)
		if err := b.Start(ctx, "t-roll"); err != nil {
			t.Fatal(err)
		}
		if got := w.flows.started; !slices.Equal(got, []string{"t-roll"}) {
			t.Fatalf("starts = %v, want the roll: it runs no session and holds no slot", got)
		}
	})
	t.Run("the fix-forward keeps the dependency and month cap waits", func(t *testing.T) {
		budget := &policy.ProjectBudget{MonthEUR: 10}
		w := newWorld(t, 3, func(tree *policy.Tree, _ *factoryd.RunnerConfig) {
			demo := tree.Projects["demo"]
			demo.Budget = budget
			tree.Projects["demo"] = demo
		})
		w.task(kernel.Task{ID: "t-dep", Kind: "agent", Track: "direct", Repository: repo,
			Status: "running", CreatedAt: base, IssueNumber: 2})
		w.task(kernel.Task{ID: "t-fix", Kind: "agent", Track: "direct", Repository: repo,
			Status: "queued", Source: factoryd.SourceMainFix, CreatedAt: base, IssueNumber: 5})
		if err := w.pg.AddTaskDeps(ctx, "t-fix", []string{"t-dep"}); err != nil {
			t.Fatal(err)
		}
		b := bounded(w.pg, 3, w.flows, nil, budget)
		if err := b.Start(ctx, "t-fix"); err != nil {
			t.Fatal(err)
		}
		fix, _, _ := w.pg.Task(ctx, "t-fix")
		if len(w.flows.started) != 0 || fix.QueueReason != "waits on #2" {
			t.Fatalf("starts %v, queue reason %q; want none and waits on #2", w.flows.started, fix.QueueReason)
		}
		if err := w.pg.EndClosed(ctx, "t-dep", []string{"running"}, "closed by hand"); err != nil {
			t.Fatal(err)
		}
		w.task(kernel.Task{ID: "t-spent", Kind: "agent", Track: "direct", Repository: repo,
			Status: "running", CreatedAt: base, IssueNumber: 9})
		if _, err := w.pg.DB().ExecContext(ctx,
			`INSERT INTO ledger (task_id, day, kind, ref, eur) VALUES ('t-spent', $2::date, $1, 'litellm', 10)`,
			policy.KindModel, time.Now().Format("2006-01-02")); err != nil {
			t.Fatal(err)
		}
		if err := b.Start(ctx, "t-fix"); err != nil {
			t.Fatal(err)
		}
		fix, _, _ = w.pg.Task(ctx, "t-fix")
		if len(w.flows.started) != 0 || fix.QueueReason != "project month cap" {
			t.Fatalf("starts %v, queue reason %q; want none and the month cap", w.flows.started, fix.QueueReason)
		}
	})
}
