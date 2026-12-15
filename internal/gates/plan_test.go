package gates_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// g5Integration files the plan's integration card t-int, a plan-filed card of status.
func (g *gateRig) g5Integration(status string) {
	g.t.Helper()
	if err := g.pg.CreateTask(context.Background(), kernel.Task{ID: "t-int", Kind: "agent", Track: "direct", Status: status, Repository: repoFull,
		Source: kernel.SourcePlan, Parent: gateRigPlan, PlanKey: "integ", Objective: "integration", BudgetEUR: 5}); err != nil {
		g.t.Fatal(err)
	}
}

func TestADeltaCardRunsTheGateAndItsRowsLandOnTheIntegrationCard(t *testing.T) {
	r := newGateRig(t, gateRigCriteria(testCriterion("size_bound")), storedCriterion(1, "size_bound"))
	r.card("delta1", "in-review")
	r.g5Integration("in-review")
	r.cluster.script(proofsRuns(proofLog(passCriterion(t, "size_bound", "Testsize_bound"))))
	res, err := r.gate()
	if err != nil || res.Skipped != "" || len(res.Findings) != 0 || len(r.cluster.created()) != 1 {
		t.Fatalf("result = %+v, %v, pods %v; want one pod and no finding", res, err, r.cluster.created())
	}
	want := []factoryd.CriterionVerdict{{Criterion: "size_bound", Verdict: "met", Evidence: "blind: criterion size_bound: Testsize_bound in ./proofs/size_bound passed",
		Kind: factoryd.CriterionTest, Source: factoryd.CriteriaSourceGate, DecidedBy: kernel.FactoryDecider}}
	if rows := r.verdicts("t-int"); !slices.Equal(rows, want) {
		t.Fatalf("rows on the integration card = %+v, want %+v", rows, want)
	}
	if rows := r.verdicts("t1"); len(rows) != 0 {
		t.Fatalf("rows on the delta card = %+v, want none", rows)
	}
	if proofs, _ := r.timelineStep("gate_criteria")["proofs"].([]any); len(proofs) != 1 {
		t.Fatalf("the delta card's line proofs = %v, want size_bound's", proofs)
	}
}

func TestTheCriteriaGateWritesNoRowForACardThatEndedUndelivered(t *testing.T) {
	for _, tc := range []struct {
		name, status, merge string
		onPR                bool
		writes              bool
	}{
		{"closed", "closed", "", true, false},
		{"failed", "failed", "", true, false},
		{"done with nothing merged", "done", "", true, false},
		{"open", "in-review", "", true, true},
		{"done and merged", "done", "m9", true, true},
		{"closed, the run on main", "closed", "", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newGateRig(t, gateRigCriteria(testCriterion("green_login")))
			r.rig.card(func(t *kernel.Task) {
				t.Source, t.Parent, t.PlanKey, t.Status = kernel.SourcePlan, gateRigPlan, "integ", tc.status
			})
			if tc.merge != "" {
				if err := r.pg.SetTaskMergeCommit(t.Context(), "t1", tc.merge); err != nil {
					t.Fatal(err)
				}
			}
			if err := r.pg.PutCriteriaVerdicts(t.Context(), "t1", factoryd.CriteriaSourceGate, kernel.FactoryDecider,
				[]factoryd.CriterionVerdict{{Criterion: "green_login", Verdict: "met", Evidence: "before", Kind: factoryd.CriterionTest}}); err != nil {
				t.Fatal(err)
			}
			pr := int64(0)
			if tc.onPR {
				pr = r.pr
			}
			_, err := run[factoryd.CriteriaResult](t, r.rig, factoryd.ActivityGateCriteria, r.task, pr, r.head, "")
			rows := r.verdicts("t1")
			wrote := len(rows) == 1 && rows[0].Evidence != "before"
			var app *temporal.ApplicationError
			refused := errors.As(err, &app) && app.NonRetryable() && strings.Contains(err.Error(), factoryd.ErrCardEnded.Error())
			if wrote != tc.writes || (err == nil) != tc.writes || (!tc.writes && !refused) {
				t.Fatalf("rows %+v, err %v; want written %v, a terminal refusal otherwise", rows, err, tc.writes)
			}
		})
	}
}
