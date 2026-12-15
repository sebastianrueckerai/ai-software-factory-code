package planning_test

import (
	"context"

	"slices"

	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

func TestFilePartRefileOfTheNewestRevisionIsANoopEvenWhenItsHashDrifted(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	questTask(w)
	amend := questRenamed(questPlan(), "links_crud")
	if res, err := questFile(w, questPlan()); err != nil || res.Revision != 1 {
		t.Fatalf("revision 1: %+v (%v)", res, err)
	}
	if res, err := questFile(w, amend); err != nil || len(res.Findings) != 0 || res.Revision != 2 {
		t.Fatalf("the amendment: %+v (%v)", res, err)
	}
	before, _ := w.pg.PlanCatches(ctx, "t-plan")
	res, err := questFile(w, amend)
	if err != nil || len(res.Findings) != 0 || res.Revision != 2 {
		t.Fatalf("the re-file: %+v (%v)", res, err)
	}
	if rev, _, _ := w.pg.PlanRevision(ctx, "t-plan", 0); rev.Revision != 2 {
		t.Fatalf("the re-file landed as revision %d", rev.Revision)
	}
	if catches, _ := w.pg.PlanCatches(ctx, "t-plan"); len(catches) != len(before) {
		t.Fatalf("the re-file wrote records: %+v", catches)
	}
	if evs, _ := w.pg.TaskEventsOfKind(ctx, "t-plan", kernel.EventPlanRevision, 10); len(evs) != 2 {
		t.Fatalf("plan_revision rows %d, want one per filed revision", len(evs))
	}

	if _, err := w.pg.DB().ExecContext(ctx, `UPDATE plan_revisions SET sha256 = 'drifted' WHERE task_id = 't-plan' AND revision = 2`); err != nil {
		t.Fatal(err)
	}
	if res, err := questFile(w, amend); err != nil || len(res.Findings) != 0 || res.Revision != 2 {
		t.Fatalf("the re-file after the hash drifted: %+v (%v)", res, err)
	}
	if rev, _, _ := w.pg.PlanRevision(ctx, "t-plan", 0); rev.Revision != 2 {
		t.Fatalf("the drifted re-file landed as revision %d", rev.Revision)
	}
}

// questRenamed is p with criterion links_crud filed as links_crud_v2.
func questRenamed(p factoryd.Plan, replaces string) factoryd.Plan {
	p.Criteria = slices.Clone(p.Criteria)
	p.Cards = slices.Clone(p.Cards)
	p.Cards[1].Acceptance = slices.Clone(p.Cards[1].Acceptance)
	p.Cards[3].Acceptance = slices.Clone(p.Cards[3].Acceptance)
	p.Criteria[0].ID, p.Criteria[0].Replaces = "links_crud_v2", replaces
	p.Cards[1].Acceptance[0].Criterion = "links_crud_v2"
	p.Cards[3].Acceptance[1].Criterion = "links_crud_v2"
	return p
}
