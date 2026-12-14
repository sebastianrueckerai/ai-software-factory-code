package roll_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// red asks for the merge of the plain revert card with its checks red.
func (e *endRig) red() error {
	e.t.Helper()
	card := e.task(e.rv)
	pr, err := e.c.PullRequestState(e.t.Context(), "sf", "repo", card.PRNumber)
	if err != nil {
		e.t.Fatal(err)
	}
	return e.r.RequestApproval(e.t.Context(), e.rv, factoryd.ApprovalInput{PR: factoryd.PullRequest{Number: card.PRNumber}, Commit: pr.HeadSHA, RedChecks: true, Factory: true})
}

func (e *endRig) finalSteps(id string) []string {
	e.t.Helper()
	raw, ok := e.objs.Object("sessions/" + id + "/timeline.jsonl")
	if !ok {
		return nil
	}
	var out []string
	for _, line := range strings.Split(string(raw), "\n") {
		var s struct{ Step, State, Reason string }
		if json.Unmarshal([]byte(line), &s) == nil && s.Step == "final" {
			out = append(out, s.State+": "+s.Reason)
		}
	}
	return out
}

// agentCards is the number of agent cards the group revert filed.
func (e *endRig) agentCards() int {
	var n int
	if err := e.s.DB().QueryRow(`SELECT count(*) FROM tasks WHERE source = $1`, kernel.SourceGroupRevert).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// The plain revert's red checks hand its work to an agent card when the pause is
// its plan's. The agent card continues the plain card's branch on its base, the
// pause names the agent card, the plain revert ends closed with no human asked,
// and a retry files nothing more. The agent card's end lifts the pause.
func TestARedPlainRevertHandsOverToTheAgentCard(t *testing.T) {
	e := newEndRig(t)
	plain := e.task(e.rv)
	plainBranch := e.forkBranch("factory/" + e.rv)

	for i := range 2 {
		if err := e.red(); err != nil {
			t.Fatalf("call %d: %v", i+1, err)
		}
	}

	pause, _ := e.pause()
	id := pause.RevertTask
	if id == e.rv || pause.Plan != "p" || !reflect.DeepEqual(pause.Reverts, []string{"c1", "c2"}) {
		t.Fatalf("pause = %+v, want it on the agent card", pause)
	}
	card := e.task(id)
	if card.Source != kernel.SourceGroupRevert || card.SHA != plain.SHA || card.Kind != "agent" || card.Status != "queued" || card.BudgetEUR <= 0 || card.PRNumber != 0 {
		t.Errorf("card = %+v, want the agent card on the plain revert's base %s", card, plain.SHA)
	}
	title := "Revert plan link API from main"
	objective := fmt.Sprintf("Take plan #%d's cards off main: revert these merge commits, newest first, with git revert -m 1 for a merge commit: %s (#%d), %s (#%d). "+
		"The plain revert is on this card's branch; its checks failed: make main build green. Change nothing else.",
		e.planIssue, e.cards[1].MergeCommit, e.cards[1].IssueNumber, e.cards[0].MergeCommit, e.cards[0].IssueNumber)
	if card.Objective != title+"\n\n"+objective {
		t.Errorf("objective = %q, want %q", card.Objective, title+"\n\n"+objective)
	}
	if got := e.forkBranch("factory/" + id); got != plainBranch {
		t.Errorf("factory/%s at %q, want the plain revert's head %s", id, got, plainBranch)
	}
	if got := e.task(e.rv); got.Status != "closed" {
		t.Errorf("t-rv %s, want closed", got.Status)
	}
	if got := e.f.Issue(grRepo, plain.PRNumber).State; got != "closed" {
		t.Errorf("the plain revert's pull request is %s, want it closed", got)
	}
	if got, want := e.finalSteps(e.rv), []string{fmt.Sprintf("closed: the plain revert's checks failed: card #%d takes it over", card.IssueNumber)}; !reflect.DeepEqual(got, want) {
		t.Errorf("final steps %q, want %q", got, want)
	}
	if got := e.agentCards(); got != 1 {
		t.Errorf("agent cards filed %d, want one", got)
	}

	if err := e.r.Finish(t.Context(), id, "failed", "the wall clock cap ran out"); err != nil {
		t.Fatal(err)
	}
	if p, ok := e.pause(); ok {
		t.Errorf("pause = %+v, want it gone", p)
	}
	want := []string{fmt.Sprintf("The revert of plan #%d did not land (card #%d ended failed): its cards stay on main.", e.planIssue, card.IssueNumber)}
	if c := e.planComments(); !reflect.DeepEqual(c, want) {
		t.Errorf("plan comments %q, want %q", c, want)
	}
}
