package gates_test

import (
	"context"
	"errors"
	"fmt"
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
		Source: factoryd.SourcePlan, Parent: gateRigPlan, PlanKey: "integ", Objective: "integration", BudgetEUR: 5}); err != nil {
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
		Kind: factoryd.CriterionTest, Source: factoryd.CriteriaSourceGate, DecidedBy: factoryd.FactoryDecider}}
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

func TestTheSuccessorOfTheIntegrationCardRunsTheGateOnItsOwnHead(t *testing.T) {
	r := newGateRig(t, gateRigCriteria(testCriterion("size_bound")), storedCriterion(1, "size_bound"))
	r.rig.card(func(t *kernel.Task) {
		t.Source, t.Parent, t.PlanKey = factoryd.SourceSuccessor, gateRigPlan, "integ"
	})
	r.g5Integration("failed")
	r.cluster.script(proofsRuns(proofLog(passCriterion(t, "size_bound", "Testsize_bound"))))
	res, err := r.gate()
	if err != nil || res.Skipped != "" || len(r.cluster.created()) != 1 {
		t.Fatalf("result = %+v, %v, pods %v; want the gate run in one pod", res, err, r.cluster.created())
	}
	if rows := r.verdicts("t-int"); len(rows) != 1 || rows[0].Criterion != "size_bound" || rows[0].Verdict != "met" {
		t.Fatalf("rows on the integration card = %+v, want size_bound met", rows)
	}
	if rows := r.verdicts("t1"); len(rows) != 0 {
		t.Fatalf("rows on the successor = %+v, want none", rows)
	}
}

func TestAPlanWithoutARunnableCriterionRunsNoSandbox(t *testing.T) {
	const held = "criterion green_login: no stored proof yet"
	tests := testCriterion("green_login")
	for name, tc := range map[string]struct {
		criteria []factoryd.PlanCriterion
		card     []string
		rows     []factoryd.CriterionVerdict
	}{
		"no criteria": {card: []string{"criteria gate: the plan names no criteria"}},
		"only test criteria": {criteria: []factoryd.PlanCriterion{tests}, rows: []factoryd.CriterionVerdict{
			{Criterion: "green_login", Verdict: "unmet", Evidence: held, Kind: factoryd.CriterionTest, Source: factoryd.CriteriaSourceGate, DecidedBy: factoryd.FactoryDecider}}},
		"judgement and human": {criteria: []factoryd.PlanCriterion{
			{ID: "judged", Kind: factoryd.CriterionJudgement, Claim: "c"}, {ID: "human_eye", Kind: factoryd.CriterionHuman, Claim: "c"}},
			rows: []factoryd.CriterionVerdict{{Criterion: "judged", Verdict: "unmet", Evidence: "no verdict: criterion judged: no stored proof yet",
				Kind: factoryd.CriterionJudgement, Source: factoryd.CriteriaSourceJudgement, DecidedBy: factoryd.FactoryDecider}}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newGateRig(t, gateRigCriteria(tc.criteria...))
			res, err := r.gate()
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Findings) != 0 || !slices.Equal(res.Card, tc.card) || len(r.cluster.created()) != 0 {
				t.Fatalf("result = %+v, pods %v; want no finding, the card's %q and no sandbox", res, r.cluster.created(), tc.card)
			}
			if name == "no criteria" && res.Stand != nil {
				t.Fatalf("stand = %+v, want none for a plan without criteria", res.Stand)
			}
			if rows := r.verdicts("t1"); !slices.Equal(rows, tc.rows) {
				t.Fatalf("verdict rows = %+v, want %+v", rows, tc.rows)
			}
			c := r.comments()
			if name == "no criteria" {
				if len(c) != 1 || !strings.Contains(c[0], "no criterion ran") || !strings.Contains(c[0], tc.card[0]) {
					t.Fatalf("comments = %q", c)
				}
			} else if len(c) != 0 {
				t.Fatalf("comments = %q, want none for a plan whose gate ran nothing", c)
			}
			if name == "only test criteria" {
				proofs, _ := r.timelineStep("gate_criteria")["proofs"].([]any)
				if len(proofs) != 1 || proofs[0].(map[string]any)["outcome"] != "" || proofs[0].(map[string]any)["id"] != "green_login" ||
					proofs[0].(map[string]any)["line"] != held {
					t.Fatalf("timeline proofs = %v, want green_login held with no outcome", proofs)
				}
			}
		})
	}
}

func TestTheCriteriaGateRecordsTheHeadItJudged(t *testing.T) {
	for _, tc := range []struct {
		name string
		pr   bool
		want []string
	}{
		{"on the pull request", true, []string{"%d@%s"}},
		{"on main's head", false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newGateRig(t, gateRigCriteria(testCriterion("green_login")))
			pr := int64(0)
			if tc.pr {
				pr = r.pr
			}
			if _, err := run[factoryd.CriteriaResult](t, r.rig, factoryd.ActivityGateCriteria, r.task, pr, r.head, ""); err != nil {
				t.Fatal(err)
			}
			events, err := r.pg.TaskEventsOfKind(t.Context(), "t1", factoryd.EventCriteriaJudged, 10)
			if err != nil {
				t.Fatal(err)
			}
			var got, want []string
			for _, e := range events {
				got = append(got, fmt.Sprintf("%v@%v", e.Detail["pr"], e.Detail["head"]))
			}
			for _, w := range tc.want {
				want = append(want, fmt.Sprintf(w, r.pr, r.head))
			}
			if !slices.Equal(got, want) {
				t.Fatalf("judged records %v, want %v", got, want)
			}
		})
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
				t.Source, t.Parent, t.PlanKey, t.Status = factoryd.SourcePlan, gateRigPlan, "integ", tc.status
			})
			if tc.merge != "" {
				if err := r.pg.SetTaskMergeCommit(t.Context(), "t1", tc.merge); err != nil {
					t.Fatal(err)
				}
			}
			if err := r.pg.PutCriteriaVerdicts(t.Context(), "t1", factoryd.CriteriaSourceGate, factoryd.FactoryDecider,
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
