package engine_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A signal to a card over the bound is not lost: the card stays queued and
// its workflow reconciles from the forge once a slot frees. A close passes
// the bound, and the slot-free wake passes only while a slot is free.
func TestSignalsPassOrStayAtTheBound(t *testing.T) {
	ctx := context.Background()
	base := time.Now()
	w := newWorld(t, 1, nil)
	w.task(kernel.Task{ID: "t-run", Kind: "agent", Track: "direct", Repository: repo,
		Status: "running", CreatedAt: base, IssueNumber: 1})
	w.task(kernel.Task{ID: "t-q", Kind: "agent", Track: "direct", Repository: repo,
		Status: "queued", CreatedAt: base.Add(time.Minute), IssueNumber: 2})
	b := bounded(w.pg, 1, w.flows, nil, nil)

	// an answer to a queued card over the bound is refused, the card kept
	if err := b.Signal(ctx, "t-q", "answer", factoryd.TaskSignal{Author: "ana", Body: "too big"}); err != nil {
		t.Fatal(err)
	}
	if got := w.flows.signals; len(got) != 0 {
		t.Fatalf("signals = %v, want none over the bound", got)
	}
	if q, _, _ := w.pg.Task(ctx, "t-q"); q.Status != "queued" || q.AdmittedAt != nil {
		t.Fatalf("the card moved: %+v", q)
	}

	// a close passes the bound: the card its dependencies or its budget may
	// keep queued for good must not lose it
	if err := b.Signal(ctx, "t-q", factoryd.SignalIssueClosed, factoryd.TaskSignal{Author: "sebastian"}); err != nil {
		t.Fatal(err)
	}
	if got := w.flows.signals; !slices.Equal(got, []string{"t-q issue_closed"}) {
		t.Fatalf("signals = %v, want the close delivered over the bound", got)
	}
	if q, _, _ := w.pg.Task(ctx, "t-q"); q.AdmittedAt != nil {
		t.Fatalf("the close took a slot: %+v", q)
	}

	// the slot-free wake passes only while a slot is free
	w2 := newWorld(t, 2, nil)
	w2.task(kernel.Task{ID: "t-run", Kind: "agent", Track: "direct", Repository: repo,
		Status: "running", CreatedAt: base, IssueNumber: 3})
	w2.task(kernel.Task{ID: "t-q", Kind: "agent", Track: "direct", Repository: repo,
		Status: "queued", CreatedAt: base.Add(time.Minute), IssueNumber: 4})
	b2 := bounded(w2.pg, 2, w2.flows, nil, nil)
	if err := b2.Start(ctx, "t-q"); err != nil {
		t.Fatal(err)
	}
	if n, _ := w2.pg.CountAdmitted(ctx, repo); n != 2 {
		t.Fatalf("admitted = %d, want the bound full at 2", n)
	}
	if err := b2.Signal(ctx, "t-q", factoryd.SignalSlotFree, factoryd.TaskSignal{}); err != nil || len(w2.flows.signals) != 0 {
		t.Fatalf("slot free at a full bound: %v, signals %v; want none", err, len(w2.flows.signals))
	}
	if err := w2.pg.EndClosed(ctx, "t-run", []string{"running"}, "closed by hand"); err != nil {
		t.Fatal(err)
	}
	if err := b2.Signal(ctx, "t-q", factoryd.SignalSlotFree, factoryd.TaskSignal{}); err != nil {
		t.Fatal(err)
	}
	if got := w2.flows.signals; len(got) != 1 {
		t.Fatalf("signals = %v, want the slot-free wake delivered once a slot is free", got)
	}
}
