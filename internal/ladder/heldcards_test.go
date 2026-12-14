package ladder_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// heldCard files factoryd's card for a stop with no issue, as the roller and
// the release keeper file theirs, and puts its case at rung 2.
func (w *world) heldCard(source, ask string, choices []factoryd.QuestionChoice) (kernel.Task, factoryd.Case) {
	w.t.Helper()
	ctx := w.t.Context()
	card, err := factoryd.EscalateToHuman(ctx, w.pg, w.f, kernel.Repo{Owner: "demo-app", Name: "demo-app"}, factoryd.HumanQuestion{
		Ask: ask, Why: "main stands as it is", Choices: choices}, "factoryd", kernel.Task{SHA: "abcdef1234", Source: source})
	if err != nil {
		w.t.Fatal(err)
	}
	if card.Status != "waiting-agent" || card.IssueNumber != 0 {
		w.t.Fatalf("the held card = %s #%d, want waiting-agent with no issue", card.Status, card.IssueNumber)
	}
	cs := w.openCases(card.ID)
	if len(cs) != 1 || cs[0].Status != factoryd.CaseOpen || cs[0].OwnerRung != 0 {
		w.t.Fatalf("cases = %+v, want one open on rung 0", cs)
	}
	if _, err := w.pg.AppendCaseStep(ctx, factoryd.CaseStep{CaseID: cs[0].ID, Rung: 2, Actor: factoryd.ChatUser, Outcome: factoryd.StepInProgress}); err != nil {
		w.t.Fatal(err)
	}
	return card, cs[0]
}

// A card of a stop whose condition may clear is closed by rung 2 only after
// it cleared: while main is red and the merge queue paused on the card, the
// close is refused naming the hand-up; once the pause is gone it resolves the
// case on rung 2, and the close of the card ends it done, with no issue ever
// filed.
func TestMainStillRedIsClosedByRung2OnlyOnceItsPauseIsGone(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	card, c := w.heldCard(factoryd.SourceStillRed, "main is still red at abcdef1 after the revert #12 merged: a person decides.",
		[]factoryd.QuestionChoice{{Value: factoryd.AnswerClose, Label: "Fixed, close"}})
	if c.Kind != factoryd.CaseRedMain {
		t.Fatalf("the case = %s, want a red main", c.Kind)
	}
	if _, err := w.pg.PauseQueue(ctx, factoryd.QueuePause{Project: demoRepo, RunID: 5, SHA: "abcdef1234", Since: time.Now(), FixTask: card.ID}); err != nil {
		t.Fatal(err)
	}
	act := factoryd.ActInput{TaskID: card.ID, CaseID: c.ID, By: factoryd.ChatUser, Via: factoryd.ViaChat, Rung: 2, Res: factoryd.Resolution{Action: factoryd.ActClose, Note: "Fixed, close"}}
	_, err := w.r.Act(ctx, act)
	if err == nil || !strings.Contains(err.Error(), "main of "+demoRepo+" is red and its merge queue paused on it: hand the case up (`hand_up`) with `close` as the recommendation") {
		t.Fatalf("rung 2's close with the pause standing = %v, want the refusal naming the hand-up", err)
	}
	if got := w.caseByID(c.ID); got.Status != factoryd.CaseOpen {
		t.Fatalf("the case after the refusal = %s, want open", got.Status)
	}
	if err := w.pg.ClearQueuePause(ctx, demoRepo); err != nil {
		t.Fatal(err)
	}
	if _, err := w.r.Act(ctx, act); err != nil {
		t.Fatalf("rung 2's close with main green: %v", err)
	}
	if got := w.caseByID(c.ID); got.Status != factoryd.CaseResolved || got.Resolution == nil || got.Resolution.Rung != 2 || got.Resolution.Action != factoryd.ActClose {
		t.Fatalf("the case = %s %+v, want resolved on rung 2 with close", got.Status, got.Resolution)
	}
	in := &factoryd.Intake{Store: w.pg, Forgejo: w.f, Workflows: w.wf, BotUser: w.fj.BotUser}
	if err := in.CloseCard(ctx, card.ID, factoryd.ChatUser); err != nil {
		t.Fatal(err)
	}
	if ended, _, _ := w.pg.Task(ctx, card.ID); ended.Status != "done" || ended.IssueNumber != 0 || len(w.fj.Repo(demoRepo).Issues) != 0 {
		t.Fatalf("the card = %s #%d, issues %d; want it done with no issue ever filed", ended.Status, ended.IssueNumber, len(w.fj.Repo(demoRepo).Issues))
	}
}

// Deploy now on a held production card, which has no issue, resolves its
// case on rung 2 and releases production once.
func TestADeployNowResolvesTheHeldProductionCardWithNoIssue(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	var asked []string
	w.r.DeployNow = func(_ context.Context, repository, by, via, decider string) (string, error) {
		asked = append(asked, repository+" "+by+" "+via)
		return "9d9d9d9", nil
	}
	card, c := w.heldCard(factoryd.SourceProductionHeld, "Deploys of demo-app to production wait for an open plan. How should they go on?",
		[]factoryd.QuestionChoice{{Value: factoryd.ActDeployNow, Label: "Deploy anyway"}})
	if _, err := w.r.Act(ctx, factoryd.ActInput{TaskID: card.ID, CaseID: c.ID, By: factoryd.ChatUser, Via: factoryd.ViaChat, Rung: 2,
		Res: factoryd.Resolution{Action: factoryd.ActDeployNow, Note: "Deploy anyway"}}); err != nil {
		t.Fatalf("rung 2's deploy_now: %v", err)
	}
	if len(asked) != 1 {
		t.Fatalf("DeployNow ran %v, want once", asked)
	}
	if got := w.caseByID(c.ID); got.Status != factoryd.CaseResolved || got.Resolution.Rung != 2 || got.Resolution.By != factoryd.ChatUser {
		t.Fatalf("the case = %s %+v, want resolved on rung 2 by the project agent", got.Status, got.Resolution)
	}
	if held, _, _ := w.pg.Task(ctx, card.ID); held.IssueNumber != 0 || len(w.fj.Repo(demoRepo).Issues) != 0 {
		t.Fatalf("the card = #%d with %d issues filed, want none", held.IssueNumber, len(w.fj.Repo(demoRepo).Issues))
	}
}

// A held card files its issue only when its case faces the human, once, with
// the agent's finding and recommendation, and then waits on that issue.
func TestAHeldCardFilesItsIssueOnlyWhenItFacesTheHuman(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.repo()
	card, c := w.heldCard(factoryd.SourceStillRed, "main is still red at abcdef1 after the revert #12 merged: a person decides.",
		[]factoryd.QuestionChoice{{Value: factoryd.AnswerClose, Label: "Fixed, close"}})
	if _, err := w.r.HandUpRung2(ctx, card.ID, c.ID, "the revert merged and main's run 5 is red at abcdef1",
		factoryd.RungTwoRecommendation{Action: factoryd.ActClose, Grounds: "fix main, then close"}, nil); err != nil {
		t.Fatal(err)
	}
	faced, _, _ := w.pg.Task(ctx, card.ID)
	if faced.Status != "waiting-human" || faced.IssueNumber == 0 || len(w.fj.Repo(demoRepo).Issues) != 1 {
		t.Fatalf("the card = %s #%d with %d issues, want waiting-human on the one issue filed", faced.Status, faced.IssueNumber, len(w.fj.Repo(demoRepo).Issues))
	}
	body := w.fj.Issue(demoRepo, faced.IssueNumber)
	if !strings.Contains(body.Body, "> the revert merged and main's run 5 is red at abcdef1") || !strings.Contains(body.Body, "fix main, then close") {
		t.Fatalf("the issue = %q, want the agent's finding and recommendation", body.Body)
	}
	if got := w.caseByID(c.ID); got.Status != factoryd.CaseAtHuman {
		t.Fatalf("the case = %s, want it at the human", got.Status)
	}
	asks := w.rows(card.ID, factoryd.EventQuestionAsked)
	if len(asks) != 2 || asks[0].Detail["held"] != nil || asks[0].IssueNumber != faced.IssueNumber || asks[1].Detail["held"] != true {
		t.Fatalf("asks = %+v, want the face's row, unheld, on the issue, and the held row before it", asks)
	}
}

// A card its filer routed to a human is handed to an agent by a human alone:
// rung 2's go is refused naming the hand-up, a human's go resolves the case.
func TestOnlyAHumanHandsAHeldRoutineCardToAnAgent(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	card, c := w.heldCard(factoryd.SourceRoutine, "Weekly docs: bump the pins?",
		[]factoryd.QuestionChoice{{Value: factoryd.AnswerGo, Label: "Have the factory do it"}, {Value: factoryd.AnswerClose, Label: "Done"}})
	_, err := w.r.Act(ctx, factoryd.ActInput{TaskID: card.ID, CaseID: c.ID, By: factoryd.ChatUser, Via: factoryd.ViaChat, Rung: 2,
		Res: factoryd.Resolution{Action: factoryd.AnswerGo, Note: "Have the factory do it"}})
	if err == nil || !strings.Contains(err.Error(), "only a human hands it to an agent: hand the case up (`hand_up`) with `go` as the recommendation") {
		t.Fatalf("rung 2's go = %v, want the refusal naming the hand-up", err)
	}
	if _, err := w.r.Act(ctx, factoryd.ActInput{TaskID: card.ID, CaseID: c.ID, By: "sebastian", Via: factoryd.ViaConsole, Rung: 3,
		Res: factoryd.Resolution{Action: factoryd.AnswerGo, Note: "Have the factory do it"}}); err != nil {
		t.Fatalf("the human's go: %v", err)
	}
	if got := w.caseByID(c.ID); got.Status != factoryd.CaseResolved || got.Resolution.Rung != 3 || got.Resolution.By != "sebastian" || got.Resolution.Action != factoryd.AnswerGo {
		t.Fatalf("the case = %s %+v, want resolved by sebastian's go on rung 3", got.Status, got.Resolution)
	}
}
