package gates_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func TestAMergeRefusesAPlanRevisionThatDropsTheCard(t *testing.T) {
	r := newRig(t, nil)
	g2Green(r)
	if err := r.pg.CreateTask(t.Context(), kernel.Task{ID: "t-plan", Kind: "agent", Track: "direct", Status: "done", Repository: repoFull, Objective: "the plan", Source: "api", BudgetEUR: 5}); err != nil {
		t.Fatal(err)
	}
	for i, rev := range []string{
		`{"summary":"one","cards":[{"key":"integration"}]}`,
		`{"summary":"two","cards":[{"key":"integration"},{"key":"ui"}]}`,
		`{"summary":"three","cards":[{"key":"integration"}]}`,
	} {
		if _, err := r.pg.AddPlanRevision(t.Context(), "t-plan", json.RawMessage(rev), fmt.Sprintf("s%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	r.card(func(task *kernel.Task) {
		task.Source, task.Parent, task.PlanKey, task.PlanRevision = kernel.SourcePlan, "t-plan", "ui", 2
	})
	res, err := g2Merge(t, r, "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if res.Merged || !strings.Contains(res.Refusal, "the plan's revision 3 drops the card ui") || g2Merged(r) {
		t.Fatalf("result = %+v, merged %v; want the dropped card's refusal", res, g2Merged(r))
	}
}
