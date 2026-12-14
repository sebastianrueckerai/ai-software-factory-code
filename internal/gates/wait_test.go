package gates_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const g5ask = "The plan's prover stored no proof yet. Once it does, answer to run the criteria gate again."

// g5Held is the unmet gate row of a test criterion without a stored proof.
func g5Held(id string) factoryd.CriterionVerdict {
	return factoryd.CriterionVerdict{Criterion: id, Verdict: "unmet", Evidence: "criterion " + id + ": no stored proof yet", Kind: factoryd.CriterionTest,
		Source: factoryd.CriteriaSourceGate, DecidedBy: factoryd.FactoryDecider}
}

// g5Sibling files a card of plan1 beside t1.
func (g *gateRig) g5Sibling(id, key, source, status string) {
	g.t.Helper()
	task := kernel.Task{ID: id, Kind: "agent", Track: "direct", Status: status, Repository: repoFull, Source: source, Parent: gateRigPlan, PlanKey: key, Objective: id, BudgetEUR: 5}
	if source == factoryd.SourceProver {
		task.RequiredCapabilities = []string{policy.ClassProver}
	}
	if err := g.pg.CreateTask(context.Background(), task); err != nil {
		g.t.Fatal(err)
	}
}

func TestTheCriteriaGateAsksTheHumanToWaitForAProverThatIsNotDone(t *testing.T) {
	for _, tc := range []struct {
		name       string
		prover     string // the prover's status, "" for none filed
		foundation string // the foundation card's status, "" for a plan without one
		noProver   bool   // a policy that runs no prover
		wait       bool
	}{
		{"a running prover", "running", "", false, true},
		{"a queued prover", "queued", "", false, true},
		{"a prover still to open", "", "", false, true},
		{"a prover still to open after a foundation in review", "", "in-review", false, true},
		{"a prover that failed", "failed", "", false, false},
		{"a policy that runs no prover", "", "", true, false},
		{"a foundation card closed", "", "closed", false, false},
		{"a foundation card failed", "", "failed", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := gateRigCriteria(testCriterion("green_login"), testCriterion("door"))
			if tc.foundation != "" {
				p.Cards = append(p.Cards, factoryd.PlanCard{Key: "found", Role: factoryd.RoleFoundation, Title: "t", Brief: "b"})
			}
			r := newGateRigIn(t, !tc.noProver, p)
			if tc.foundation != "" {
				r.g5Sibling("t-found", "found", factoryd.SourcePlan, tc.foundation)
			}
			if tc.prover != "" {
				r.g5Sibling("t-prove", "", factoryd.SourceProver, tc.prover)
			}
			res, err := r.gate()
			want := ""
			if tc.wait {
				want = g5ask
			}
			if err != nil || res.Escalate != want || len(res.Findings) != 0 {
				t.Fatalf("result = %+v, %v; want the escalation %q and no finding", res, err, want)
			}
			if rows, want := r.verdicts("t1"), []factoryd.CriterionVerdict{g5Held("door"), g5Held("green_login")}; !slices.Equal(rows, want) {
				t.Fatalf("verdict rows = %+v, want %+v", rows, want)
			}
		})
	}
}

func TestTheCriteriaGateThatWaitsRunsNoPodAndNamesTheAskOnItsLine(t *testing.T) {
	r := newGateRigIn(t, true, gateRigCriteria(testCriterion("green_login"), factoryd.PlanCriterion{ID: "all_green", Kind: factoryd.CriterionInvariant, Suite: "./..."}))
	r.g5Sibling("t-prove", "", factoryd.SourceProver, "running")
	res, err := r.gate()
	if err != nil || res.Escalate != g5ask {
		t.Fatalf("result = %+v, %v; want the escalation %q", res, err, g5ask)
	}
	if pods, c := r.cluster.created(), r.comments(); len(pods) != 0 || len(c) != 0 {
		t.Fatalf("pods %v, comments %q; want none", pods, c)
	}
	if rows, want := r.verdicts("t1"), []factoryd.CriterionVerdict{g5Held("green_login")}; !slices.Equal(rows, want) {
		t.Fatalf("verdict rows = %+v, want %+v", rows, want)
	}
	if got := r.timelineStep("gate_criteria")["escalate"]; got != g5ask {
		t.Fatalf("the gate_criteria line's escalate = %v, want %q", got, g5ask)
	}
}
