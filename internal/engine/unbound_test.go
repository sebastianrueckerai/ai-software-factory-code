package engine_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// A red main's fix-forward card and every card the bound leaves out start
// past a full bound, holding no slot, and a fix-forward keeps the
// dependency and month-cap waits on its row.
func TestAFixForwardCardStartsPastAFullBound(t *testing.T) {
	ctx := context.Background()
	base := time.Now()
	t.Run("the fix-forward starts and holds no slot", func(t *testing.T) {
		w := bench(t)
		w.task(kernel.Task{ID: "t-rev", Kind: "agent", Track: "direct", Repository: repo,
			Status: "in-review", Gate: gateresults.GateChecks, CreatedAt: base, IssueNumber: 4})
		w.task(kernel.Task{ID: "t-fix", Kind: "agent", Track: "direct", Repository: repo,
			Status: "queued", Source: kernel.SourceMainFix, CreatedAt: base, IssueNumber: 5})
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
		w := bench(t)
		w.task(kernel.Task{ID: "t-run", Kind: "agent", Track: "direct", Repository: repo,
			Status: "running", CreatedAt: base, IssueNumber: 1})
		w.task(kernel.Task{ID: "t-roll", Kind: "agent", Track: "direct", Repository: repo,
			Status: "queued", Source: kernel.SourceRoll, CreatedAt: base, IssueNumber: 2})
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
		w := bench(t)
		w.task(kernel.Task{ID: "t-dep", Kind: "agent", Track: "direct", Repository: repo,
			Status: "running", CreatedAt: base, IssueNumber: 2})
		w.task(kernel.Task{ID: "t-fix", Kind: "agent", Track: "direct", Repository: repo,
			Status: "queued", Source: kernel.SourceMainFix, CreatedAt: base, IssueNumber: 5})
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

// While main's red run runs again, since a companion repository moved, neither a
// new repair card nor one that a human answered starts a session: a green run
// ends their work. A red one lets them go on.
func TestARepairCardWaitsWhileMainsRedRunRunsAgain(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, 9, nil)
	for id, status := range map[string]string{"t-new": "queued", "t-answered": "waiting-human"} {
		w.task(kernel.Task{ID: id, Kind: "agent", Track: "direct", Repository: repo, Status: status, Source: kernel.SourceMainFix, CreatedAt: time.Now(), IssueNumber: int64(len(id))})
	}
	if _, err := w.pg.DB().ExecContext(ctx, `UPDATE tasks SET attempts = 1 WHERE id = 't-answered'`); err != nil {
		t.Fatal(err)
	}
	// one slot, which another card holds: a repair card needs none
	b := bounded(w.pg, 1, w.flows, nil, nil)
	w.task(kernel.Task{ID: "t-busy", Kind: "agent", Track: "direct", Repository: repo, Status: "running", Source: kernel.SourceWebhook, CreatedAt: time.Now(), IssueNumber: 1})
	if ok, err := w.pg.PauseQueue(ctx, cases.QueuePause{Project: repo, RunID: 7, SHA: "bad", Since: time.Now(), FixTask: "t-answered"}); err != nil || !ok {
		t.Fatalf("pause = %v, %v", ok, err)
	}
	for _, runs := range []bool{true, false} {
		if err := w.pg.SetPauseCompanions(ctx, repo, nil, runs, true); err != nil {
			t.Fatal(err)
		}
		factoryd.PullQueued(ctx, w.pg, b)
		if woken := slices.Contains(w.flows.signals, "t-answered "+stepnames.SignalSlotFree); woken == runs {
			t.Fatalf("main's run again %v: signals %v", runs, w.flows.signals)
		}
		slot, err := w.r.AdmitResume(ctx, "t-answered", time.Now())
		if err != nil || slot.Granted == runs || slices.Contains(w.flows.started, "t-new") == runs {
			t.Fatalf("main's run again %v: slot %+v, %v, starts %v", runs, slot, err, w.flows.started)
		}
		if !runs {
			continue
		}
		for _, id := range []string{"t-new", "t-answered"} {
			const why = "waits on main: its red run runs again, because a companion repository moved"
			if c, _, _ := w.pg.Task(ctx, id); c.QueueReason != why || !c.QueueFactory || c.Status != "queued" {
				t.Fatalf("%s: %s, reason %q, the factory's %v; want queued for %q", id, c.Status, c.QueueReason, c.QueueFactory, why)
			}
		}
	}
}

// While main is red no build card starts, whether it is new or its
// dependencies just ended, and its row says that it waits on main as the
// factory's own wait. The repair card, a plan, the canary, a report and a card
// that worked before go on. After the pause the new card starts.
func TestARedMainHoldsTheFirstStartOfABuildCard(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t, 9, nil)
	card := func(id, status, track, source string, issue int64) {
		w.task(kernel.Task{ID: id, Kind: "agent", Track: track, Repository: repo, Status: status, Source: source, CreatedAt: time.Now(), IssueNumber: issue})
	}
	card("t-new", "queued", "direct", kernel.SourceWebhook, 2)
	card("t-plan", "queued", "plan", kernel.SourceWebhook, 3)
	card("t-fix", "queued", "direct", kernel.SourceMainFix, 5)
	card("t-freed", "waiting-deps", "direct", kernel.SourceWebhook, 6)
	card("t-back", "waiting-human", "direct", kernel.SourceWebhook, 7)
	card("t-canary", "queued", "direct", kernel.SourceCanary, 8)
	card("t-report", "waiting-human", "direct", kernel.SourceProver, 0)
	if _, err := w.pg.DB().ExecContext(ctx, `UPDATE tasks SET attempts = 1 WHERE id = 't-back'`); err != nil {
		t.Fatal(err)
	}
	if ok, err := w.pg.PauseQueue(ctx, cases.QueuePause{Project: repo, RunID: 7, SHA: "bad", Since: time.Now(), FixTask: "t-fix"}); err != nil || !ok {
		t.Fatalf("pause = %v, %v", ok, err)
	}
	b := bounded(w.pg, 9, w.flows, nil, nil)
	for _, id := range []string{"t-new", "t-plan", "t-fix", "t-canary"} {
		if err := b.Start(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	if got := w.flows.started; !slices.Equal(got, []string{"t-plan", "t-fix", "t-canary"}) {
		t.Fatalf("starts = %v, want the plan, the repair card and the canary", got)
	}
	for id, granted := range map[string]bool{"t-freed": false, "t-back": true, "t-report": true} {
		slot, err := w.r.AdmitResume(ctx, id, time.Now())
		if err != nil || slot.Granted != granted {
			t.Fatalf("%s: slot %+v, %v; want granted %v", id, slot, err, granted)
		}
	}
	const why = "waits on main, which is red: card #5 is on it"
	for _, id := range []string{"t-new", "t-freed"} {
		if c, _, _ := w.pg.Task(ctx, id); c.QueueReason != why || !c.QueueFactory || c.Status != "queued" {
			t.Fatalf("%s: %s, reason %q, the factory's %v; want queued for %q", id, c.Status, c.QueueReason, c.QueueFactory, why)
		}
	}
	if err := w.pg.ClearQueuePause(ctx, repo); err != nil {
		t.Fatal(err)
	}
	if err := b.Start(ctx, "t-new"); err != nil {
		t.Fatal(err)
	}
	if got := w.flows.started; !slices.Contains(got, "t-new") {
		t.Fatalf("starts = %v, want the new card after the pause", got)
	}
}
