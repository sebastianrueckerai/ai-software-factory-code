package console

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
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

// The merge card compares an opened proof with the test the plan holds its
// pull request to: an earlier card merged v2 of the stored v1, so a pull
// request that leaves v2 as it is shows it unchanged, and one that makes it
// v3 shows v3 beside v2.
func TestTheMergeCardShowsAnOpenedProofBesideTheMergedTest(t *testing.T) {
	plan, _ := json.Marshal(plans.Plan{Summary: "s", Cards: []plans.PlanCard{{Key: "integration", Role: kernel.RoleIntegration, Title: "Integration"}}})
	r := newRig(t)
	card := kernel.Task{ID: "t-int", Kind: "agent", Status: "in-review", Repository: "sf/code", IssueNumber: 5, PRNumber: 9,
		Parent: "t-plan", Source: kernel.SourcePlan, PlanKey: "integration"}
	r.replaceCards(t, cardfaces.BoardTask{Task: kernel.Task{ID: "t-plan", Kind: "agent", Status: "done", Process: "spec", Objective: "o",
		Repository: "sf/code", IssueNumber: 3}}, cardfaces.BoardTask{Task: card})
	r.plan(t, "t-plan", plan, "sha-1")
	if _, err := r.pg.PutPlanProofs(t.Context(), "t-plan", 1, []gateresults.PlanProof{{Idx: 1, Round: 1, ID: "one_write", Origin: gateresults.ProofOriginHoldout,
		State: gateresults.ProofOpened, Claim: "c", Path: "proofs/a_test.go", Suite: "./proofs", Name: "TestA", Code: "v1"}}); err != nil {
		t.Fatal(err)
	}
	_, s := r.loggedIn(t)
	r.fg.pullHead, r.fg.pullBase = "head", "base"
	for head, want := range map[string]proofView{
		"v2": {Original: "v2"},
		"v3": {Original: "v2", Repository: "v3", Changed: true},
	} {
		r.fg.rawAt = map[string]string{"base proofs/a_test.go": "v2", "head proofs/a_test.go": head}
		got, err := r.c.openedProofsOf(t.Context(), actor{s: s}, card, "sf/code", 9, "head")
		if err != nil || len(got) != 1 || got[0].Original != want.Original || got[0].Repository != want.Repository || got[0].Changed != want.Changed || got[0].Missing {
			t.Errorf("the proof at %s = %+v, %v; want %+v", head, got, err, want)
		}
	}
}
