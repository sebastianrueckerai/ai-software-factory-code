package console

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// The close press on the criteria card is refused while the plan's pull
// request is open and unmerged: the press answers 409, the card stays
// open in review, and no criteria verdict is recorded on it.
func TestCardDoesNotCloseBeforeMerge(t *testing.T) {
	plan, _ := json.Marshal(plans.Plan{Summary: "The criteria gate", Criteria: []plans.PlanCriterion{
		{ID: "confirm_lead", Kind: plans.CriterionTest, Suite: "./internal/console", Name: "TestConfirmationLead"},
		{ID: "guide_sentence", Kind: plans.CriterionTest, Suite: "./internal/factoryd", Name: "TestGuideAsksOneSentence"},
	}, Cards: []plans.PlanCard{
		{Key: "integration", Role: kernel.RoleIntegration, Title: "Integration"},
	}})
	r := newRig(t)
	r.replaceCards(t,
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-plan", Kind: "agent", Status: "done", Process: "spec", Objective: "The criteria gate",
			Repository: "sf/code", IssueNumber: 3}},
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-int", Kind: "agent", Status: "in-review", Repository: "sf/code", IssueNumber: 5, PRNumber: 12,
			Parent: "t-plan", Source: kernel.SourcePlan, PlanKey: "integration"}})
	r.plan(t, "t-plan", plan, "sha-1")
	ck, s := r.loggedIn(t)
	press := r.do(post("/tasks/t-int/resolve", url.Values{"csrf": {s.csrf}, "project": {"ai-software-factory-code"}, "action": {cases.ActClose}}), ck)
	if press.Code != http.StatusConflict {
		t.Errorf("the close press on the open criteria card: %d %q; want 409", press.Code, press.Body)
	}
	if k := r.task(t, "t-int"); k.Status != "in-review" {
		t.Errorf("the criteria card did not stay open in review: %+v", k)
	}
	rows, err := r.pg.CriteriaVerdicts(t.Context(), "t-int")
	if err != nil || len(rows) != 0 {
		t.Errorf("the refused press recorded %d criteria verdicts: %+v, %v", len(rows), rows, err)
	}
}
