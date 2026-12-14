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

// admit writes why it refused a card on the card, and the time of the
// first refusal with that reason: a repeat keeps the time, a new reason
// restarts it, and the admission clears both.
func TestAdmitRecordsTheRefusalAndClearsItOnAdmission(t *testing.T) {
	ctx := context.Background()
	base := time.Now()
	w := newWorld(t, 1, func(tree *policy.Tree, _ *factoryd.RunnerConfig) {
		demo := tree.Projects["demo"]
		demo.Budget = &policy.ProjectBudget{MonthEUR: 10}
		tree.Projects["demo"] = demo
	})
	w.task(kernel.Task{ID: "t-run", Kind: "agent", Track: "direct", Repository: repo, Status: "running", CreatedAt: base, IssueNumber: 1})
	w.task(kernel.Task{ID: "t-dep", Kind: "agent", Track: "direct", Repository: repo, Status: "running", CreatedAt: base, IssueNumber: 7})
	w.task(kernel.Task{ID: "t-q", Kind: "agent", Track: "direct", Repository: repo, Status: "queued", CreatedAt: base, IssueNumber: 9})
	if err := w.pg.AddTaskDeps(ctx, "t-q", []string{"t-dep"}); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 11, 4, 9, 0, 0, 0, time.UTC)
	clock := t0
	spend := 0.0
	b := bounded(w.pg, 1, w.flows, func() time.Time { return clock }, &policy.ProjectBudget{MonthEUR: 10})
	same := func(got, want *time.Time) bool {
		return got == nil && want == nil || got != nil && want != nil && got.Equal(*want)
	}
	start := func(after time.Duration, reason string, since *time.Time) {
		t.Helper()
		clock = t0.Add(after)
		if err := b.Start(ctx, "t-q"); err != nil {
			t.Fatal(err)
		}
		q, _, _ := w.pg.Task(ctx, "t-q")
		if q.QueueReason != reason || !same(q.QueueSince, since) {
			t.Fatalf("at +%v: queue reason %q since %v, want %q since %v", after, q.QueueReason, q.QueueSince, reason, since)
		}
	}
	at := func(d time.Duration) *time.Time { v := t0.Add(d); return &v }
	_ = spend

	start(0, "waits on #7", at(0))
	start(time.Hour, "waits on #7", at(0))
	if err := w.pg.EndClosed(ctx, "t-dep", []string{"running"}, "closed by hand"); err != nil {
		t.Fatal(err)
	}
	start(3*time.Hour, "work bound 1 of 1", at(3*time.Hour))
	start(4*time.Hour, "work bound 1 of 1", at(3*time.Hour))
	w.task(kernel.Task{ID: "t-run2", Kind: "agent", Track: "direct", Repository: repo, Status: "running", CreatedAt: base, IssueNumber: 2})
	start(4*time.Hour+30*time.Minute, "work bound 2 of 1", at(3*time.Hour))
	if got := w.flows.started; len(got) != 0 {
		t.Fatalf("starts = %v, want none while a reason holds the card", got)
	}
	for _, id := range []string{"t-run", "t-run2"} {
		if err := w.pg.EndClosed(ctx, id, []string{"running"}, "closed by hand"); err != nil {
			t.Fatal(err)
		}
	}
	start(5*time.Hour, "", nil)
	if got := w.flows.started; !slices.Equal(got, []string{"t-q"}) {
		t.Fatalf("starts %v, want the card started once nothing holds it", got)
	}
	q, _, _ := w.pg.Task(ctx, "t-q")
	if q.AdmittedAt == nil || q.QueueReason != "" {
		t.Fatalf("admitted at %v with reason %q; want the stamp and the reason cleared", q.AdmittedAt, q.QueueReason)
	}
}
