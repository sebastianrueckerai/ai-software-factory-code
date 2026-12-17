package gates_test

import (
	"errors"
	"strings"
	"testing"

	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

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
				[]gateresults.CriterionVerdict{{Criterion: "green_login", Verdict: "met", Evidence: "before", Kind: plans.CriterionTest}}); err != nil {
				t.Fatal(err)
			}
			pr := int64(0)
			if tc.onPR {
				pr = r.pr
			}
			_, err := run[gateresults.CriteriaResult](t, r.rig, stepnames.ActivityGateCriteria, r.task, pr, r.head, "")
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
