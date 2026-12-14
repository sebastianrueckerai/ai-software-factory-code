package routines_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// An agent routine files an agent card on the project's direct track,
// queued and started, at the policy's default budget, its issue labelled
// routine, its body naming the routine and run; under tell inbox the poke
// says what was filed.
func TestARunFilesAnAgentCard(t *testing.T) {
	tr := bumpAsHuman(t)
	audit := mustRoutine(t, tr, codeProject, "audit")
	audit.Brief = "routines/audit.md"
	tr.Briefs = map[string]string{"routines/audit.md": "Hunt bugs in the code changed since the last audit.\n"}
	w := newWorld(t, withRoutines(tr, codeProject, audit), nil)
	w.repo()
	res, err := w.run(codeProject, "audit", "merges", at)
	if err != nil {
		t.Fatal(err)
	}
	card := w.oneCard()
	if res.Outcome != "filed" || res.TaskID != card.ID || res.Issue == 0 {
		t.Fatalf("the run %+v, want it filed on the card with its issue", res)
	}
	if card.Kind != "agent" || card.Status != "queued" || card.Source != kernel.SourceRoutine || card.Track != "direct" ||
		card.BudgetEUR != 2 || card.IssueNumber == 0 || card.Author != "" {
		t.Fatalf("the card %+v, want it queued on the direct track at the default budget", card)
	}
	if !strings.Contains(card.Objective, "Hunt bugs in the code changed since the last audit.") {
		t.Errorf("the card's body does not carry the brief:\n%s", card.Objective)
	}
	issues := w.fj.Repo("sf/" + codeProject).Issues
	if !strings.HasSuffix(issues[0].Body, factoryd.RoutineProvenance+"audit · run 1") {
		t.Errorf("the issue does not name the routine and run:\n%s", issues[0].Body)
	}
	if len(issues) != 1 || issues[0].Number != card.IssueNumber || !slices.Equal(issues[0].Labels, []string{"routine", "state/queued"}) {
		t.Fatalf("the issues %+v, want the card's issue labelled routine and state/queued", issues)
	}
	if !slices.Equal(w.wf.started, []string{card.ID}) {
		t.Errorf("the runs started %+v, want the card's", w.wf.started)
	}
	if runs := w.runs(codeProject, "audit"); len(runs) != 1 || runs[0].TaskID != card.ID || runs[0].Outcome != "filed" || !runs[0].Ended.IsZero() {
		t.Fatalf("the run rows %+v, want run 1 filed and open", runs)
	}
	ev := w.events()
	if len(ev) != 1 || ev[0].detail["poke"] == nil || !strings.Contains(ev[0].detail["poke"].(string), "Filed #") {
		t.Fatalf("the run's events %+v, want the poke that says what was filed", ev)
	}
	if _, ok := ev[0].detail["schedule"]; !ok {
		t.Errorf("the event carries no schedule line: %+v", ev[0].detail)
	}
}
