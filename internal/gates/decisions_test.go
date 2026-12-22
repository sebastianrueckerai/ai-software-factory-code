package gates_test

import (
	"errors"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

func TestOnlyAPersonWaivesOrMeetsACriterion(t *testing.T) {
	r := g3Setup(t, "done")
	for _, by := range []string{kernel.ChatUser, kernel.FactoryDecider, kernel.CheckinDecider, ""} {
		if err := factoryd.DecideCriterion(t.Context(), r.pg, g3Plan, "c3", "waived", by, "out of scope"); !errors.Is(err, factoryd.ErrNotPerson) {
			t.Errorf("a waiver by %q: %v, want ErrNotPerson", by, err)
		}
		if err := factoryd.DecideCriterion(t.Context(), r.pg, g3Plan, "c2", "met", by, "it reads well"); !errors.Is(err, factoryd.ErrNotPerson) {
			t.Errorf("a met by %q: %v, want ErrNotPerson", by, err)
		}
	}
}

// The rows of a staged plan stand on the integration card of the stage it
// cuts: a human's waiver lands on stage two's card, the card of stage one
// keeps its own rows, and only stage two's card answers the criteria.
func TestTheRunningStagesIntegrationCardHoldsTheRows(t *testing.T) {
	r := newRig(t, nil)
	p := g3CriteriaPlan()
	p.OrderWhy, p.Stage = "Two builds on one.", "two"
	p.Stages = []plans.Stage{{ID: "one", Title: "One", Summary: "The first block."}, {ID: "two", Title: "Two", Summary: "The second block."}}
	for i := range p.Cards {
		p.Cards[i].Stage = "one"
	}
	p.Cards = append(p.Cards, plans.PlanCard{Key: "integration-2", Role: kernel.RoleIntegration, Title: "Integration of two", Directories: []string{"a"}, Stage: "two"})
	g3Seed(r, p, "done")
	g3Card(r, "card-foundation", "foundation", "done")
	g3Card(r, "t-int", "integration", "done")
	g3Merge(r, "t-int")
	g3Card(r, "t-int2", "integration-2", "done")
	g3Merge(r, "t-int2")
	if k, err := factoryd.IntegrationCard(t.Context(), r.pg, g3Plan, p); err != nil || k.ID != "t-int2" {
		t.Fatalf("the integration card %s (%v), want stage two's t-int2", k.ID, err)
	}
	if factoryd.CriteriaCard(p, "integration") || !factoryd.CriteriaCard(p, "integration-2") {
		t.Fatalf("criteria cards: stage one's %v, stage two's %v; want stage two's alone", factoryd.CriteriaCard(p, "integration"), factoryd.CriteriaCard(p, "integration-2"))
	}
	if err := factoryd.DecideCriterion(t.Context(), r.pg, g3Plan, "c3", "waived", "sebastian", "out of scope"); err != nil {
		t.Fatal(err)
	}
	two, _ := r.pg.CriteriaVerdicts(t.Context(), "t-int2")
	one, _ := r.pg.CriteriaVerdicts(t.Context(), "t-int")
	if len(two) != 1 || two[0].Criterion != "c3" || two[0].Verdict != "waived" || len(one) != 0 {
		t.Fatalf("rows on stage two's card %+v, on stage one's %+v; want the waiver on two's alone", two, one)
	}
}
