package engine_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A card parked on a person — waiting-human or waiting-poster — holds no
// work slot: the count frees it at once, the park pulls the next queued
// card into it, and the person's answer resumes the parked card running
// even at a full bound.
func TestParkingOnAPersonFreesItsSlot(t *testing.T) {
	ctx := context.Background()
	base := time.Now()
	card := func(id, status string, issue int64) kernel.Task {
		return kernel.Task{ID: id, Kind: "agent", Track: "direct", Repository: repo,
			Status: status, CreatedAt: base, IssueNumber: issue}
	}
	t.Run("the count drops a card parked on a person", func(t *testing.T) {
		for _, status := range []string{"waiting-human", "waiting-poster"} {
			w := newWorld(t, 2, nil)
			w.task(card("t-run", "running", 1))
			w.task(card("t-w", "running", 2))
			if n, _ := w.pg.CountAdmitted(ctx, repo); n != 2 {
				t.Fatalf("admitted before = %d, want 2", n)
			}
			if err := w.pg.TransitionTask(ctx, "t-w", []string{"running"}, status); err != nil {
				t.Fatal(err)
			}
			if n, _ := w.pg.CountAdmitted(ctx, repo); n != 1 {
				t.Fatalf("admitted with a card %s = %d, want 1 (the parked card frees its slot)", status, n)
			}
		}
	})
	t.Run("the escalation pulls the next queued card", func(t *testing.T) {
		w := newWorld(t, 1, nil)
		w.fj.AddIssue("demo/demo", "poster", "the card's title", "the body", "agent")
		w.task(kernel.Task{ID: "t1", Kind: "agent", Track: "direct", Repository: repo,
			Status: "running", CreatedAt: base, IssueNumber: 1})
		w.task(card("t-q", "queued", 6))
		if err := w.pg.SetAdmitted(ctx, "t1"); err != nil {
			t.Fatal(err)
		}
		b := bounded(w.pg, 1, w.flows, nil, nil)
		if err := b.Start(ctx, "t-q"); err != nil || len(w.flows.started) != 0 {
			t.Fatalf("start at the full bound: %v, starts %v; want none", err, w.flows.started)
		}
		in := factoryd.Stop{Reason: "a question", Kind: factoryd.CaseOther}.Input()
		in.TaskID = "t1"
		enc, err := w.actEnv().ExecuteActivity(factoryd.ActivityOpenTrip, in)
		if err != nil {
			t.Fatal(err)
		}
		var out factoryd.TripOutcome
		if err := enc.Get(&out); err != nil {
			t.Fatal(err)
		}
		// rung 2 hands the question up: the card parks on the person
		if _, err := w.r.HandUpRung2(ctx, "t1", out.CaseID, "", factoryd.RungTwoRecommendation{}, nil); err != nil {
			t.Fatal(err)
		}
		q, _, _ := w.pg.Task(ctx, "t-q")
		if !slices.Equal(w.flows.started, []string{"t-q"}) || q.AdmittedAt == nil {
			t.Fatalf("starts %v, admitted at %v: want the parked card's slot to start the queued one", w.flows.started, q.AdmittedAt)
		}
	})
	t.Run("entering the dependency wait pulls the next queued card", func(t *testing.T) {
		w := newWorld(t, 2, nil)
		w.fj.AddIssue("demo/demo", "poster", "the card's title", "the body", "agent")
		w.task(kernel.Task{ID: "t1", Kind: "agent", Track: "direct", Repository: repo,
			Status: "queued", Gate: factoryd.GateIntake, CreatedAt: base, IssueNumber: 4})
		w.task(kernel.Task{ID: "t-dep", Kind: "agent", Track: "direct", Repository: repo,
			Status: "running", CreatedAt: base, IssueNumber: 3})
		w.task(card("t-q", "queued", 6))
		if err := w.pg.AddTaskDeps(ctx, "t1", []string{"t-dep"}); err != nil {
			t.Fatal(err)
		}
		if err := w.pg.SetAdmitted(ctx, "t1"); err != nil {
			t.Fatal(err)
		}
		b := bounded(w.pg, 2, w.flows, nil, nil)
		if err := b.Start(ctx, "t-q"); err != nil || len(w.flows.started) != 0 {
			t.Fatalf("start at the full bound: %v, starts %v; want none", err, w.flows.started)
		}
		if err := w.runAct(factoryd.ActivityDependencies, "t1"); err != nil {
			t.Fatalf("Dependencies: %v", err)
		}
		if w1, _, _ := w.pg.Task(ctx, "t1"); w1.Status != "waiting-deps" {
			t.Fatalf("the waiting card is %s, want waiting-deps", w1.Status)
		}
		q, _, _ := w.pg.Task(ctx, "t-q")
		if !slices.Equal(w.flows.started, []string{"t-q"}) || q.AdmittedAt == nil {
			t.Fatalf("starts %v, admitted at %v: want the waiting card's slot to start the queued one", w.flows.started, q.AdmittedAt)
		}
	})
	t.Run("the answered card resumes running at a full bound", func(t *testing.T) {
		w := newWorld(t, 1, nil)
		w.task(card("t-wh", "waiting-human", 1))
		w.task(card("t-run", "running", 2))
		if n, _ := w.pg.CountAdmitted(ctx, repo); n != 1 {
			t.Fatalf("admitted = %d, want the bound full at 1", n)
		}
		b := bounded(w.pg, 1, w.flows, nil, nil)
		if err := b.Signal(ctx, "t-wh", "answer", factoryd.TaskSignal{}); err != nil {
			t.Fatal(err)
		}
		if got := w.flows.signals; !slices.Equal(got, []string{"t-wh answer"}) {
			t.Fatalf("signals = %v, want the answered card's workflow", got)
		}
		if err := w.pg.MarkStarted(ctx, "t-wh"); err != nil {
			t.Fatalf("MarkStarted at a full bound: %v", err)
		}
		if t1, _, _ := w.pg.Task(ctx, "t-wh"); t1.Status != "running" {
			t.Fatalf("status = %q, want running: the answer resumes, never re-queues", t1.Status)
		}
	})
}
