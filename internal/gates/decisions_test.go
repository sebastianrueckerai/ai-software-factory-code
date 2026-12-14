package gates_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func TestOnlyAPersonWaivesOrMeetsACriterion(t *testing.T) {
	r := g3Setup(t, "done")
	for _, by := range []string{factoryd.ChatUser, kernel.FactoryDecider, kernel.CheckinDecider, ""} {
		if err := factoryd.DecideCriterion(t.Context(), r.pg, g3Plan, "c3", "waived", by, "out of scope"); !errors.Is(err, factoryd.ErrNotPerson) {
			t.Errorf("a waiver by %q: %v, want ErrNotPerson", by, err)
		}
		if err := factoryd.DecideCriterion(t.Context(), r.pg, g3Plan, "c2", "met", by, "it reads well"); !errors.Is(err, factoryd.ErrNotPerson) {
			t.Errorf("a met by %q: %v, want ErrNotPerson", by, err)
		}
	}
}

func TestAPersonsDecisionLandsAsAnApproverRowOnTheIntegrationCardAndAMetStandsOnce(t *testing.T) {
	r := g3Setup(t, "done")
	ctx := t.Context()
	if err := factoryd.DecideCriterion(ctx, r.pg, g3Plan, "c3", "waived", "sebastian", "the timeout is the provider's SLA"); err != nil {
		t.Fatalf("waive c3: %v", err)
	}
	if err := factoryd.DecideCriterion(ctx, r.pg, g3Plan, "c2", "met", "sebastian", "I read it, it works"); err != nil {
		t.Fatalf("met on the human criterion: %v", err)
	}
	if err := factoryd.DecideCriterion(ctx, r.pg, g3Plan, "c2", "met", "sebastian", "a second look"); !errors.Is(err, factoryd.ErrCriterionMet) {
		t.Errorf("a second met on the human criterion: %v, want ErrCriterionMet", err)
	}
	want := []factoryd.CriterionVerdict{
		{Criterion: "c2", Verdict: "met", Evidence: "I read it, it works", Kind: factoryd.CriterionHuman, Source: "approver", DecidedBy: "sebastian"},
		{Criterion: "c3", Verdict: "waived", Evidence: "the timeout is the provider's SLA", Kind: factoryd.CriterionInvariant, Source: "approver", DecidedBy: "sebastian"},
	}
	got := g3Rows(r, "t-int")
	if len(got) != 2 {
		t.Fatalf("rows = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i].Criterion != want[i].Criterion || got[i].Verdict != want[i].Verdict || got[i].Evidence != want[i].Evidence ||
			got[i].Kind != want[i].Kind || got[i].Source != want[i].Source || got[i].DecidedBy != want[i].DecidedBy {
			t.Errorf("row %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestAPersonConfirmsOnlyTheHumanKindOfCriterionTheGateJudgesTheRest(t *testing.T) {
	r := g3Setup(t, "done")
	p := g3CriteriaPlan()
	p.Criteria = append(p.Criteria, factoryd.PlanCriterion{ID: "c4", Kind: factoryd.CriterionJudgement, Claim: "the list reads calm", Inputs: "the list page", Prompt: "Calm?"})
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.pg.AddPlanRevision(t.Context(), g3Plan, b, "sha-2"); err != nil {
		t.Fatal(err)
	}
	for cid, want := range map[string]error{"c1": factoryd.ErrNotHuman, "c3": factoryd.ErrNotHuman, "c4": factoryd.ErrNotHuman, "c2": nil} {
		if err := factoryd.DecideCriterion(t.Context(), r.pg, g3Plan, cid, "met", "sebastian", "I read it"); !errors.Is(err, want) {
			t.Errorf("met on %s: %v, want %v", cid, err, want)
		}
	}
}
