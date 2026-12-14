package planning_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func TestRequestPlanFilesAWorkflowOnlyCardForAHumanAndAWorkflowPlanForAHuman(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	p := questPlan()
	p.Cards = append(slices.Clone(p.Cards), factoryd.PlanCard{Key: "workflows", Role: factoryd.RoleFeature, Title: "The workflow files", Why: "So the factory's own rules hold.",
		Summary: "It writes the workflow files the factory runs.", Brief: "Write the release workflow.",
		Directories: []string{".forgejo/"}, Acceptance: []factoryd.PlanItem{{Criterion: "all_green", Text: "the workflow runs"}}})
	p.Cards[2].DependsOn = []string{"foundation", "links-api", "workflows"}
	questTask(w)
	questRun(w)
	if res, err := questFile(w, p); err != nil || len(res.Findings) != 0 || res.Revision != 1 {
		t.Fatalf("revision 1: %+v (%v)", res, err)
	}
	questConfirmFirst(w)
	card := w.cardsByKey()["workflows"]
	if card.Kind != "human" || card.Status != "waiting-agent" || card.Track != "" || card.SHA != "" {
		t.Fatalf("the workflow-only card = %+v, want a human card waiting on no branch", card)
	}
	ev, err := w.pg.TaskEventsOfKind(ctx, card.ID, kernel.EventQuestionAsked, 5)
	if err != nil || len(ev) != 1 {
		t.Fatalf("the human card's asks %+v (%v), want one", ev, err)
	}
	if why, _ := ev[0].Detail["why"].(string); !strings.Contains(why, "push rule") || len(factoryd.AskOffers(ev[0].Detail)) != 3 {
		t.Fatalf("the ask %+v, want the push rule's why and three choices", ev[0].Detail)
	}
	if got := questDeps(w, "redirects"); !slices.Contains(got, card.ID) {
		t.Fatalf("redirects waits on %v, want the human card's id", got)
	}
}
