package planning_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

func TestPGStorePlanDraftIsTheTasksOneRowAndAStoredRevisionDeletesIt(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	w.create(factoryd.Task{ID: "t-plan", Status: "running", Kind: "agent", Repository: "sf/r", BudgetEUR: 1, Track: "plan", IssueNumber: 20})
	if _, ok, err := w.pg.PlanDraft(ctx, "t-plan"); err != nil || ok {
		t.Fatalf("a draft before any filing: %v, %v", ok, err)
	}
	for _, d := range []struct {
		plan     string
		findings []string
	}{{`{"summary":"one"}`, []string{"a", "b"}}, {`{"summary":"two"}`, []string{"c"}}} {
		if err := w.pg.SetPlanDraft(ctx, "t-plan", json.RawMessage(d.plan), d.findings); err != nil {
			t.Fatal(err)
		}
	}
	d, ok, err := w.pg.PlanDraft(ctx, "t-plan")
	if err != nil || !ok || !slices.Equal(d.Findings, []string{"c"}) || !strings.Contains(string(d.Plan), `"two"`) || strings.Contains(string(d.Plan), `"one"`) {
		t.Fatalf("draft %+v, %v, %v; want the second filing's alone", d, ok, err)
	}
	if _, ok, _ := w.pg.PlanRevision(ctx, "t-plan", 0); ok {
		t.Fatal("a draft is a revision")
	}
	if cards, err := w.pg.PlanCards(ctx, "t-plan"); err != nil || len(cards) != 0 {
		t.Fatalf("a draft opened cards %v, %v", cards, err)
	}
	if n, err := w.pg.AddPlanRevision(ctx, "t-plan", json.RawMessage(`{"summary":"three"}`), "s3"); err != nil || n != 1 {
		t.Fatalf("revision %d, %v", n, err)
	}
	if _, ok, _ := w.pg.PlanDraft(ctx, "t-plan"); ok {
		t.Fatal("the draft outlived the revision")
	}
	if err := w.pg.DeletePlanDraft(ctx, "t-plan"); err != nil {
		t.Fatalf("deleting no draft: %v", err)
	}
}

func TestFilePartKeepsTheRefusedPlanAsADraftTheNextRefusalReplacesAndTheStoredRevisionDeletes(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	questTask(w)
	over := questPlan()
	over.Cards[1].Rung = "huge"
	res, err := questFile(w, over)
	finding := "plan: card links-api: rung huge: want cheap, frontier or none"
	if err != nil || !slices.Equal(res.Findings, []string{finding}) {
		t.Fatalf("findings %q (%v)", res.Findings, err)
	}
	d, ok, _ := w.pg.PlanDraft(ctx, "t-plan")
	if !ok || !slices.Equal(d.Findings, []string{finding}) || !strings.Contains(string(d.Plan), `"huge"`) {
		t.Fatalf("draft %+v, %v", d, ok)
	}
	if _, ok, _ := w.pg.PlanRevision(ctx, "t-plan", 0); ok {
		t.Fatal("a refused plan is a revision")
	}

	other := questPlan()
	other.Cards[0].Rung = "huge"
	if res, err := questFileCards(w, other); err != nil || len(res.Findings) != 1 {
		t.Fatalf("the second refusal: %+v (%v)", res, err)
	}
	if d, _, _ := w.pg.PlanDraft(ctx, "t-plan"); len(d.Findings) != 1 || strings.Contains(d.Findings[0], "links-api") || !strings.Contains(d.Findings[0], "foundation") {
		t.Fatalf("the second refusal did not replace the draft: %+v", d)
	}

	if res, err := questFileCards(w, questPlan()); err != nil || res.Revision != 1 {
		t.Fatalf("filed %+v, %v", res, err)
	}
	if _, ok, _ := w.pg.PlanDraft(ctx, "t-plan"); ok {
		t.Fatal("the draft outlived the stored revision")
	}
}

func TestFilePartAnAcceptedRefileOfTheNewestRevisionDropsTheDraft(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	questTask(w)
	if res, err := questFile(w, questPlan()); err != nil || res.Revision != 1 {
		t.Fatalf("revision 1: %+v, %v", res, err)
	}
	over := questPlan()
	over.Cards[1].Rung = "huge"
	if res, err := questFile(w, over); err != nil || len(res.Findings) != 1 {
		t.Fatalf("the refusal: %+v (%v)", res, err)
	}
	if _, ok, _ := w.pg.PlanDraft(ctx, "t-plan"); !ok {
		t.Fatal("no draft after the refusal")
	}
	if res, err := questFile(w, questPlan()); err != nil || res.Revision != 1 {
		t.Fatalf("the re-file: %+v, %v", res, err)
	}
	if _, ok, _ := w.pg.PlanDraft(ctx, "t-plan"); ok {
		t.Fatal("the draft outlived the accepted re-file")
	}
}
