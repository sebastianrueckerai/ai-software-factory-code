package roll_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// grFinishFails is a store whose DeleteLiveSession, finish's first write,
// fails its first fails calls: a factoryd that stops inside the end.
type grFinishFails struct {
	*factoryd.PGStore
	fails int
}

func (s *grFinishFails) DeleteLiveSession(ctx context.Context, taskID string) error {
	if s.fails > 0 {
		s.fails--
		return errors.New("factoryd stopped")
	}
	return s.PGStore.DeleteLiveSession(ctx, taskID)
}

// grLinkFails is a store whose SetQueuePauseRevert fails its first fails calls.
type grLinkFails struct {
	*factoryd.PGStore
	fails int
}

func (s *grLinkFails) SetQueuePauseRevert(ctx context.Context, project, id string) error {
	if s.fails > 0 {
		s.fails--
		return errors.New("the database is gone")
	}
	return s.PGStore.SetQueuePauseRevert(ctx, project, id)
}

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

// A red plain revert whose pause is not its plan's (main went red and its pause
// took the place) goes to a person, and nothing is filed.
func TestARedPlainRevertUnderAnotherPauseAsksAPerson(t *testing.T) {
	e := newEndRig(t)
	if err := e.s.ClearQueuePause(t.Context(), grRepo); err != nil {
		t.Fatal(err)
	}
	if ok, err := e.s.PauseQueue(t.Context(), factoryd.QueuePause{Project: grRepo, RunID: 58, SHA: "c1c1", Since: time.Now().Add(-3 * time.Hour), FixTask: "fix1"}); err != nil || !ok {
		t.Fatalf("PauseQueue = %t, %v", ok, err)
	}
	if err := e.s.SetQueuePauseRevert(t.Context(), grRepo, e.rv); err != nil {
		t.Fatal(err)
	}
	pause, _ := e.pause()

	if err := e.red(); err != nil {
		t.Fatal(err)
	}

	if got := e.task(e.rv).Status; got != "in-review" || e.agentCards() != 0 {
		t.Errorf("t-rv %s, agent cards %d; want a person asked and nothing filed", got, e.agentCards())
	}
	if p, _ := e.pause(); p.RevertTask != pause.RevertTask || p.FixTask != "fix1" {
		t.Errorf("pause = %+v, want it as it stood", p)
	}
}

// A hand-over that cannot name the merges fails the plain card at once: a missing
// group_revert step is no state a retry changes. Nothing files, and the pause
// stays on the plain card for its end to lift.
func TestARedPlainRevertWithoutItsStepFailsAtOnce(t *testing.T) {
	e := newEndRig(t)
	e.objs.Put("sessions/p/timeline.jsonl", []byte(`{"step":"replan","origin":"person","by":"sebastian","comment":"the api is wrong","revision":1,"off_main":true}`+"\n"))

	err := e.red()

	if want := fmt.Sprintf("plan #%d's timeline records the merges of revert %s for 0 of its 2 cards", e.planIssue, e.rv); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want %q", err, want)
	}
	var app *temporal.ApplicationError
	if !errors.As(err, &app) || !app.NonRetryable() {
		t.Errorf("error %v is retryable, want a refusal no retry changes", err)
	}
	if p, _ := e.pause(); p.RevertTask != e.rv || e.agentCards() != 0 || e.task(e.rv).Status != "in-review" {
		t.Errorf("pause %+v, agent cards %d; want the pause on the plain card and nothing filed", p, e.agentCards())
	}
}

// A hand-over that stopped before the plain card ended is finished by the retry
// whatever the pause says by then. The retry closes the revert, files nothing and
// asks no one.
func TestARedPlainRevertRetryAfterTheAgentCardEnded(t *testing.T) {
	var failing *grFinishFails
	e := newEndRigOn(t, func(s *factoryd.PGStore) factoryd.Store {
		failing = &grFinishFails{PGStore: s}
		return failing
	})
	failing.fails = 1

	if err := e.red(); err == nil || !strings.Contains(err.Error(), "factoryd stopped") {
		t.Fatalf("error = %v, want the end's", err)
	}
	pause, _ := e.pause()
	if err := e.r.Finish(t.Context(), pause.RevertTask, "failed", "the wall clock cap ran out"); err != nil {
		t.Fatal(err)
	}
	if p, ok := e.pause(); ok || e.task(e.rv).Status != "closing" || e.task(e.rv).ClosingFinal != "closed" {
		t.Fatalf("pause %+v (%t), t-rv %s ending %q; want the pause gone and t-rv at closing with its closed end", p, ok, e.task(e.rv).Status, e.task(e.rv).ClosingFinal)
	}

	if err := e.red(); err != nil {
		t.Fatal(err)
	}

	card := e.task(pause.RevertTask)
	if got, want := e.finalSteps(e.rv), []string{fmt.Sprintf("closed: the plain revert's checks failed: card #%d takes it over", card.IssueNumber)}; !reflect.DeepEqual(got, want) {
		t.Errorf("final steps %q, want %q", got, want)
	}
	if e.agentCards() != 1 || e.task(e.rv).Status != "closed" {
		t.Errorf("agent cards %d, t-rv %s; want the one card and t-rv closed", e.agentCards(), e.task(e.rv).Status)
	}
}

// A hand-over whose link of the pause fails has filed its agent card: the retry
// links that card, files no second one, and ends the plain card.
func TestARedPlainRevertRetryLinksTheSameCard(t *testing.T) {
	var failing *grLinkFails
	e := newEndRigOn(t, func(s *factoryd.PGStore) factoryd.Store {
		failing = &grLinkFails{PGStore: s}
		return failing
	})
	failing.fails = 1
	e.wf.started = nil

	if err := e.red(); err == nil || !strings.Contains(err.Error(), "the database is gone") {
		t.Fatalf("error = %v, want the link's", err)
	}
	if p, _ := e.pause(); p.RevertTask != e.rv || e.agentCards() != 1 || len(e.wf.started) != 1 {
		t.Fatalf("pause %+v, agent cards %d, started %q; want the pause on the plain card and the agent card filed", p, e.agentCards(), e.wf.started)
	}
	filed := e.wf.started[0]

	if err := e.red(); err != nil {
		t.Fatal(err)
	}

	if p, _ := e.pause(); p.RevertTask != filed || e.agentCards() != 1 || !reflect.DeepEqual(e.wf.started, []string{filed}) || e.task(e.rv).Status != "closed" {
		t.Errorf("pause %+v, agent cards %d, started %q, t-rv %s; want the pause on %s, one card and t-rv closed", p, e.agentCards(), e.wf.started, e.task(e.rv).Status, filed)
	}
}
