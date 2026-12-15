package proofs_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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

func TestTheProverStartsPastTheWorkBound(t *testing.T) {
	r, wf := newProverRig(t)
	ctx := context.Background()
	p := proverPlan()
	p.Cards = p.Cards[1:]
	r.seedProver(p, "done", policy.ClassCoder)
	r.proverCard("sizes", "queued")
	r.proverCard("integration", "queued")
	if err := r.pg.CreateTask(ctx, kernel.Task{ID: "t-busy", Status: "running", Repository: r.repo, Kind: "agent", Source: "webhook", Track: policy.TrackDirect,
		IssueNumber: 9}); err != nil {
		t.Fatal(err)
	}
	before, _ := r.pg.CountAdmitted(ctx, r.repo)
	r.cfg.Workflows = factoryd.BoundedWorkflows{Workflows: wf, Store: r.pg, Policy: func() policy.Tree {
		return policy.Tree{Projects: map[string]policy.ProjectConfig{"repo": {Repository: r.repo, WorkInProgress: 1}}}
	}}
	r.build()
	r.runner.CriteriaPass(ctx)
	got, ok := r.proverOf()
	if !ok || got.IssueNumber != 0 || !slices.Equal(wf.starts(), []string{got.ID}) {
		t.Fatalf("prover %+v (%v), starts %v; want it started with no issue", got, ok, wf.starts())
	}
	if n, _ := r.pg.CountAdmitted(ctx, r.repo); n != before {
		t.Fatalf("admitted = %d, want %d: the prover takes no slot", n, before)
	}
}
