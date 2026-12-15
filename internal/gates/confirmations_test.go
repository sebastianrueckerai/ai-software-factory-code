package gates_test

import (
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
