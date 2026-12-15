package proofs_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// proverOf is plan1's prover task, if it has one.
func (r *rig) proverOf() (kernel.Task, bool) {
	r.t.Helper()
	got, ok, err := r.pg.ReportOf(context.Background(), plan1, kernel.SourceProver)
	if err != nil {
		r.t.Fatal(err)
	}
	return got, ok
}

// transition moves task id from one status to another.
func (r *rig) transition(id, from, to string) {
	r.t.Helper()
	if err := r.pg.TransitionTask(context.Background(), id, []string{from}, to); err != nil {
		r.t.Fatal(err)
	}
}

func TestThePassOpensTheProverOnceTheFoundationIsDone(t *testing.T) {
	r, wf := newProverRig(t)
	ctx := context.Background()
	r.seedProver(proverPlan(), "done", policy.ClassCoder)
	r.proverCard("foundation", "running")
	r.proverCard("sizes", "queued")
	r.proverCard("integration", "queued")
	r.runner.CriteriaPass(ctx)
	if _, ok := r.proverOf(); ok || len(wf.starts()) != 0 {
		t.Fatalf("a prover before the foundation is done; started %v", wf.starts())
	}
	r.transition("c-foundation", "running", "done")
	r.runner.CriteriaPass(ctx)
	r.runner.CriteriaPass(ctx)
	got, ok := r.proverOf()
	if !ok || got.Parent != plan1 || !slices.Equal(got.RequiredCapabilities, []string{policy.ClassProver}) || got.Track != policy.TrackDirect ||
		got.SHA != r.mainHead() || got.Status != "queued" || got.Source != kernel.SourceProver {
		t.Fatalf("prover = %+v, %v", got, ok)
	}
	if !slices.Equal(wf.starts(), []string{got.ID}) {
		t.Fatalf("started = %v, want the prover once", wf.starts())
	}
}
