package engine_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// A card back from a wait takes its slot again at the bound, over it, and
// keeps the time of its first admission; the fresh queued card waits at
// the bound's reason while the resumes hold it.
func TestACardBackFromAWaitTakesItsSlotBack(t *testing.T) {
	ctx := context.Background()
	base := time.Now()
	w := bench(t)
	w.task(kernel.Task{ID: "t-run", Kind: "agent", Track: "direct", Repository: repo,
		Status: "running", CreatedAt: base, IssueNumber: 1})
	w.task(kernel.Task{ID: "t-appr", Kind: "agent", Track: "direct", Repository: repo,
		Status: "in-review", Gate: gateresults.GateApproval, CreatedAt: base, IssueNumber: 2})
	if err := w.pg.SetGate(ctx, "t-appr", gateresults.GateApproval, base); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.SetAdmitted(ctx, "t-appr"); err != nil {
		t.Fatal(err)
	}
	w.task(kernel.Task{ID: "t-deps", Kind: "agent", Track: "direct", Repository: repo,
		Status: "waiting-deps", Gate: gateresults.GateDependencies, CreatedAt: base, IssueNumber: 3})
	if err := w.pg.SetAdmitted(ctx, "t-deps"); err != nil {
		t.Fatal(err)
	}
	appr, _, _ := w.pg.Task(ctx, "t-appr")
	first := *appr.AdmittedAt
	deps, _, _ := w.pg.Task(ctx, "t-deps")
	depsFirst := *deps.AdmittedAt
	w.task(kernel.Task{ID: "t-q", Kind: "agent", Track: "direct", Repository: repo,
		Status: "queued", CreatedAt: base, IssueNumber: 4})
	count := func(step string, want int) {
		t.Helper()
		if n, err := w.pg.CountAdmitted(ctx, repo); err != nil || n != want {
			t.Fatalf("%s: admitted = %d (err %v), want %d", step, n, err, want)
		}
	}
	count("the two waits", 1)
	b := bounded(w.pg, 1, w.flows, nil, nil)
	if err := b.Signal(ctx, "t-appr", stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian"}); err != nil {
		t.Fatal(err)
	}
	if got := w.flows.signals; !slices.Equal(got, []string{"t-appr approved"}) {
		t.Fatalf("signals = %v, want the approval through the bound", got)
	}
	if err := w.pg.SetGate(ctx, "t-appr", gateresults.GateMergeQueue, time.Now()); err != nil {
		t.Fatal(err)
	}
	count("the approved card in its turn", 2)
	if err := w.pg.MarkStarted(ctx, "t-deps"); err != nil {
		t.Fatal(err)
	}
	count("the dependency done", 3)
	if c, _, _ := w.pg.Task(ctx, "t-appr"); c.AdmittedAt == nil || !c.AdmittedAt.Equal(first) {
		t.Fatalf("t-appr is %s, admitted at %v; want its first admission %v", c.Status, c.AdmittedAt, first)
	}
	if c, _, _ := w.pg.Task(ctx, "t-deps"); c.AdmittedAt == nil || !c.AdmittedAt.Equal(depsFirst) {
		t.Fatalf("t-deps is %s, admitted at %v; want its first admission %v", c.Status, c.AdmittedAt, depsFirst)
	}
	if d, _, _ := w.pg.Task(ctx, "t-deps"); d.Status != "running" {
		t.Fatalf("the resumed card is %s, want running", d.Status)
	}
	if err := b.Start(ctx, "t-q"); err != nil {
		t.Fatal(err)
	}
	if q, _, _ := w.pg.Task(ctx, "t-q"); len(w.flows.started) != 0 || q.QueueReason != "work bound 3 of 1" {
		t.Fatalf("starts %v, queue reason %q: want the queued card out at work bound 3 of 1", w.flows.started, q.QueueReason)
	}
}
