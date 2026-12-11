package gates_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// g4Mixed is a rig whose plan holds an invariant c1, c3 and a human c2, with
// the foundation and integration cards merged at the rig's head.
func g4Mixed(t *testing.T) *g4Rig {
	t.Helper()
	g := g4New(t)
	p := g4Criteria()
	p.Criteria = append(p.Criteria, factoryd.PlanCriterion{ID: "c2", Kind: factoryd.CriterionHuman, Claim: "the feature reads well"})
	g.filePlan(p)
	g.base("done", true)
	return g
}

// A criterion the gate left unjudged is settled by a person's confirmation:
// the rows land on the integration card, and the pass closes the plan.
func TestAHumansConfirmationSettlesWhatTheGateLeftUnjudged(t *testing.T) {
	g := g4Mixed(t)
	g.checks("success")
	g.settle(1)
	p := g.pending()
	if got := g.ran(); !strings.Contains(p[0].Reason, "c2 is yours to settle on this card") || !slices.Equal(got, []string{"ran#1"}) {
		t.Fatalf("outcomes %v, pending %+v; want the ask naming c2 the human's", got, p)
	}
	n, err := factoryd.ConfirmDeliveredCriteria(t.Context(), g.pg, g4Plan, "sebastian", "ci / check is green on "+g.head)
	if err != nil || n != 1 {
		t.Fatalf("confirm = %d, %v; want 1, nil", n, err)
	}
	g.settle(1)
	rows, _ := g.pg.CriteriaVerdicts(t.Context(), "t-int")
	met := 0
	for _, row := range rows {
		if row.Verdict == "met" && row.Source == factoryd.CriteriaSourceApprover {
			met++
		}
	}
	if got := g.ran(); met != 1 || g.closed() != 1 || len(g.pending()) != 0 || !slices.Equal(got, []string{"ran#1"}) {
		t.Fatalf("%d confirmed rows, closes %d, pending %+v, outcomes %v; want the confirmation's row and the plan closed", met, g.closed(), g.pending(), got)
	}
}

// A confirmation is refused while a card of the plan is not delivered.
func TestAConfirmationIsRefusedWhileACardIsNotDelivered(t *testing.T) {
	g := g4Mixed(t)
	g.checks("success")
	g.settle(1)
	exec(g.t, g.pg, `UPDATE tasks SET status = 'running' WHERE id = 'card-foundation'`)
	if _, err := factoryd.ConfirmDeliveredCriteria(t.Context(), g.pg, g4Plan, "sebastian", "ci / check is green"); err == nil {
		t.Fatal("confirm = nil, want the refusal for the closed card")
	}
}
