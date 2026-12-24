package proofs_test

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/monitor"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

const redMessage = "Failed\nwant 400, got 404"

// stored is a criterion's proof row: its test written at main and run there.
func stored(id, result, output string) gateresults.PlanProof {
	return gateresults.PlanProof{Round: 1, ID: id, Origin: gateresults.ProofOriginCriterion, Criterion: id, Claim: "claim of " + id, Inputs: "inputs of " + id, Expected: "expected of " + id,
		Path: "proofs/" + id + "/" + id + "_test.go", Suite: "./proofs/" + id, Name: "Test" + id, Code: "package " + id, Result: result, Output: output}
}

// holdout is the extra promise key_log's proof row at idx.
func holdout(idx int, id, claim string) gateresults.PlanProof {
	return gateresults.PlanProof{Idx: idx, Round: 1, Origin: gateresults.ProofOriginHoldout, ID: id, Claim: claim, Inputs: "three turns of key 7", Expected: "three log rows",
		State: gateresults.ProofOkayed, Path: "proofs/key_log/key_log_test.go", Suite: "./proofs/key_log", Name: "TestKeyLog", Code: "package key_log"}
}

// judgedPlan is the plan the judgment reads: its cards and their briefs,
// those of stage doors, with stage logs ahead.
func judgedPlan() plans.Plan {
	p := atMainPlan()
	p.Spec = &plans.Spec{Outcome: "the spec of the plan"}
	p.Stage, p.Stages = "doors", []plans.Stage{{ID: "doors", Title: "Doors that open", Summary: "A door opens for its key."}, {ID: "logs", Title: "The key log", Summary: "Each turn of a key is logged.", After: []string{"doors"}}}
	for i := range p.Cards {
		p.Cards[i].Stage = "doors"
	}
	p.Cards[0].Brief = "Lay out internal/server.New"
	return p
}

// judgedRig is a plan at status with its cards and its proofs filed and
// stored, the holdouts first.
func judgedRig(t *testing.T, status string, criteria []gateresults.PlanProof, holdouts ...gateresults.PlanProof) *rig {
	t.Helper()
	ctx := context.Background()
	r := newRig(t, false)
	r.watch()
	r.seedPlan(judgedPlan(), status, holdouts...)
	r.cardOf("c-"+r.task, "sizes", "running")
	if err := r.pg.FilePlanProofs(ctx, r.plan(), append(slices.Clone(criteria), holdouts...)); err != nil {
		t.Fatal(err)
	}
	rows, err := r.pg.PlanProofs(ctx, r.plan())
	if err != nil {
		t.Fatal(err)
	}
	idxs := make([]int, len(rows))
	for i, pp := range rows {
		idxs[i] = pp.Idx
	}
	if err := r.pg.StorePlanProofs(ctx, r.plan(), idxs); err != nil {
		t.Fatal(err)
	}
	return r
}

// fullAuto runs the rig's project at full auto, where the factory agent
// drops an extra promise itself.
func (r *rig) fullAuto() {
	r.t.Helper()
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		r.t.Fatal(err)
	}
	tree, err := policy.ParseTree(files)
	if err != nil {
		r.t.Fatal(err)
	}
	tree.Projects = map[string]policy.ProjectConfig{"repo": {Repository: repoFull, Objects: policy.ObjectsFactory, Autonomy: policy.AutonomyFullAuto}}
	v, _, err := r.pg.RecordPolicy(context.Background(), "full-auto", tree)
	if err != nil {
		r.t.Fatal(err)
	}
	r.cfg.Policy = func() policy.Version { return v }
	r.build()
}

func (r *rig) monitor() *monitor.Monitor {
	return &monitor.Monitor{Store: r.pg, Runner: r.runner, Forgejo: r.f, Policy: func() policy.Tree { return r.cfg.Policy().Tree }}
}

// watch plants the monitor's cursor at the newest event, as its first read
// does: the events after it may raise a flag.
func (r *rig) watch() {
	r.t.Helper()
	if _, err := r.pg.MonitorEvents(context.Background(), 0, nil, 1); err != nil {
		r.t.Fatal(err)
	}
}

// pass is the pass over the open plans, which judges the plan's proofs.
func (r *rig) pass() { r.runner.CriteriaPass(context.Background()) }

// judgedOf is the plan's rows as "id judgment blocker flag".
func (r *rig) judgedOf(t *testing.T) []string {
	t.Helper()
	rows, err := r.pg.PlanProofs(context.Background(), r.plan())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, pp := range rows {
		out = append(out, strings.Join([]string{pp.ID, pp.Judgment, pp.Blocker}, " "))
	}
	return out
}

// judgedEvents are the plan's proofs_judged events.
func (r *rig) judgedEvents(t *testing.T) []kernel.Event {
	t.Helper()
	events, err := r.pg.TaskEventsOfKind(context.Background(), r.plan(), kernel.EventProofsJudged, 50)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(events, func(a, b kernel.Event) int { return cmp.Compare(a.ID, b.ID) })
	return events
}

func detailJSON(e kernel.Event) string {
	b, _ := json.Marshal(e.Detail)
	return string(b)
}

func (r *rig) planTask(t *testing.T) kernel.Task {
	t.Helper()
	p, ok, err := r.pg.Task(context.Background(), r.plan())
	if err != nil || !ok {
		t.Fatalf("the plan: %v, %v", ok, err)
	}
	return p
}

// flagCases are the plan's cases of monitor flag flag, raised by a pass of the monitor.
func (r *rig) flagCases(t *testing.T, flag string) []cases.Case {
	t.Helper()
	ctx := context.Background()
	if err := r.monitor().Pass(ctx); err != nil {
		t.Fatalf("monitor pass: %v", err)
	}
	ofPlan, err := r.pg.CasesOf(ctx, r.plan())
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(ofPlan, func(c cases.Case) bool { return c.Facts["flag"] != flag })
}
