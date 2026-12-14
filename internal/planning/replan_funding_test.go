package planning_test

import (
	"context"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// replanBudget runs the world under a policy whose default and plan budgets
// are eur.
func (x *replanFx) budget(eur float64) {
	x.t.Helper()
	v := x.version
	v.Document.Budget.TaskDefaultEUR, v.Document.Budget.PlanEUR = eur, eur
	x.cfg.Policy = func() policy.Version { return v }
	x.build()
}

// money sets plan p's budget, spent and held euros.
func (x *replanFx) money(budget, spent, held float64) {
	x.t.Helper()
	x.exec(`UPDATE tasks SET budget_eur = $1, spent_eur = $2 WHERE id = 'p'`, budget, spent)
	if held > 0 {
		x.exec(`INSERT INTO holds (task_id, kind, eur, expires_at) VALUES ('p', 'model', $1, now() + interval '1 hour')`, held)
	}
}

func (x *replanFx) fundings() []kernel.Event {
	x.t.Helper()
	es, err := x.pg.TaskEventsOfKind(context.Background(), "p", factoryd.EventCardFunded, 10)
	if err != nil {
		x.t.Fatal(err)
	}
	return es
}

func TestReplanChildFundsThePlannerNetOfItsHolds(t *testing.T) {
	x := replanWorld(t, "done", 1)
	x.budget(5)
	x.money(5, 4.5, 0.4)
	x.child("c", "w")
	got := x.fundings()
	if len(got) != 1 || got[0].Detail["amount_eur"] != 4.9 || factoryd.Cents(x.task("p").BudgetEUR) != 990 {
		t.Fatalf("fundings %+v, budget %v; want one of 4.90 EUR, the budget 9.90", got, x.task("p").BudgetEUR)
	}
}

func TestReplanChildFundsThePlannerUpToTheDefaultBudgetOnce(t *testing.T) {
	x := replanWorld(t, "done", 1)
	x.budget(5)
	x.money(10, 8, 0)
	x.child("c", "w")
	x.child("c", "w")
	got := x.fundings()
	if len(got) != 1 || got[0].Detail["amount_eur"] != 3.0 || got[0].Detail["reason"] != "the planner's session" ||
		got[0].Actor != factoryd.FactoryDecider || got[0].Via != factoryd.ViaFactoryd || x.task("p").BudgetEUR != 13 {
		t.Fatalf("fundings %+v, budget %v; want one of 3.00 EUR by factoryd, the budget 13", got, x.task("p").BudgetEUR)
	}
}
