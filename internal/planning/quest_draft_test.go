package planning_test

import (
	"context"
	"slices"
	"strings"
	"testing"
)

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
