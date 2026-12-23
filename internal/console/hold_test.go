package console

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/roll"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

type deployCall struct{ repository, by, via, decider string }

// holdRig is a rig whose project sf/code is held 7 h 30 min by plan #12
// (3 of 5 merged); the returned slice records each Deploy now.
func holdRig(t *testing.T) (*rig, *[]deployCall) {
	t.Helper()
	r := newRig(t)
	r.repoWriters["sf/code"] = []string{"sebastian", "morgan"}
	r.forgetWriters()
	r.c.cfg.Hold = func(_ context.Context, repository string) (roll.Hold, error) {
		if repository != "sf/code" {
			return roll.Hold{}, nil
		}
		return roll.Hold{Since: time.Now().Add(-7*time.Hour - 30*time.Minute), Groups: []gateresults.Group{
			{Plan: "t-pl", Issue: 12, Children: map[string]int{"merged": 2, "done": 1, "queued": 2}}}}, nil
	}
	calls := &[]deployCall{}
	r.c.cfg.DeployNow = func(_ context.Context, repository, by, via, decider string) (string, error) {
		*calls = append(*calls, deployCall{repository, by, via, decider})
		return "9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d", nil
	}
	return r, calls
}

type replanCall struct {
	id, by, comment string
	offMain         bool
}

// holdAskRig is holdRig with the ask t-ask (#77) as the release keeper
// files it for the plan t-pl (#12), the plan card itself, and a Replan
// recorder.
func holdAskRig(t *testing.T) (*rig, rigEvents, *[]deployCall, *[]replanCall) {
	t.Helper()
	r, deploys := holdRig(t)
	replans := &[]replanCall{}
	r.c.cfg.Replan = func(_ context.Context, id, by, comment string, offMain bool) (string, error) {
		*replans = append(*replans, replanCall{id, by, comment, offMain})
		if offMain {
			return "Card #90 reverts the merged cards, then the planner replans.", nil
		}
		return "The planner replans on top of what is merged.", nil
	}
	r.replaceCards(t, holdAsk(),
		cardfaces.BoardTask{Task: kernel.Task{ID: "t-pl", Kind: "agent", Status: "done", Track: policy.TrackPlan, Process: "spec",
			Repository: "sf/code", IssueNumber: 12, Objective: "A plan."}})
	return r, r.events, deploys, replans
}

// A change request on a plan at rest, its cards filed, is its replan with
// the human's words as the note: no planner reads the issue any more. The
// words join the plan's intent once, as the replan's comment. The plan's
// own card offers the replan beside its close.
func TestAChangeRequestOnAPlanAtRestReplansIt(t *testing.T) {
	r, events, _, replans := holdAskRig(t)
	_, s := r.loggedIn(t)
	a := actor{s: s, repository: "sf/code", via: kernel.ViaButton, decider: "member"}
	before := events.count()
	said, err := r.c.doRequestChanges(t.Context(), a, "t-pl", "Quote the labels in the layout criterion.")
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "the answer", said, "The planner replans on top of what is merged.")
	equal(t, "the replans", *replans, []replanCall{{"t-pl", "sebastian", "Quote the labels in the layout criterion.", false}})
	if rows := events.all()[before:]; len(rows) < 1 || rows[0].Kind != kernel.EventIntentAdded || fmt.Sprint(rows[0].Detail) != fmt.Sprint(map[string]any{"kind": "comment", "seq": 1}) {
		t.Fatalf("the rows %+v; want intent_added of the comment first", rows)
	}
	checkRows(t, events, before+1, wantRow{kind: kernel.EventCardReplanned, repo: "sf/code", taskID: "t-pl",
		detail: map[string]any{"comment": "Quote the labels in the layout criterion."}})
	intent, err := r.pg.PlanIntent(t.Context(), "t-pl")
	if err != nil || len(intent) != 1 || intent[0].Kind != plans.IntentComment || intent[0].Author != "sebastian" || intent[0].Text != "Quote the labels in the layout criterion." {
		t.Fatalf("the intent %+v (%v); want the change request once, as sebastian's comment", intent, err)
	}
	var keys []string
	for _, m := range factoryd.MoreOf(kernel.Task{ID: "t-pl", Kind: "agent", Status: "done", Track: policy.TrackPlan, IssueNumber: 12}, cases.Facts{}) {
		keys = append(keys, m.Key())
	}
	if !slices.Contains(keys, cases.ActReplan+"/"+cases.VariantHeld) || !slices.Contains(keys, cases.ActClose) {
		t.Errorf("the plan card's actions = %v, want its replan and its close", keys)
	}
}

// holdAsk is the ask t-ask (#77) as the release keeper files it for the
// plan t-pl (#12).
func holdAsk() cardfaces.BoardTask {
	q := &cases.HumanQuestion{Ask: "Production has waited 7 hours. Wait, deploy anyway, or replan?", Choices: []cases.QuestionChoice{
		{Value: factoryd.AnswerHoldWait, Label: "Wait"},
		{Value: cases.ActDeployNow, Label: "Deploy anyway"},
		{Value: factoryd.AnswerReplanOnTop + ":t-pl", Label: "Replan plan #12 on top"},
		{Value: factoryd.AnswerTakeOffMain + ":t-pl", Label: "Take plan #12 off main and replan"}}}
	return cardfaces.BoardTask{Task: kernel.Task{ID: "t-ask", Kind: "human", Status: "waiting-human", Source: kernel.SourceProductionHeld,
		Repository: "sf/code", IssueNumber: 77, Objective: "needs you: production is held"}, Escalation: q.Ask, Question: q}
}

// A held card queued back from a wait offers the release of a started card
// only once a session of it ran: a card that waited on a case before its
// first session has no saved work to go on from.
func TestTheReleaseOfAHeldCardSaysStartedOnlyAfterASession(t *testing.T) {
	waited := time.Date(2026, 12, 23, 9, 0, 0, 0, time.UTC)
	held := &kernel.CardHold{Reason: "out of the way"}
	for _, tc := range []struct {
		name     string
		attempts int
		want     string
	}{
		{"never ran a session", 0, cases.AnswerRelease},
		{"ran one session", 1, cases.AnswerRelease + "/" + cases.VariantStarted},
	} {
		task := kernel.Task{ID: "t-q", Kind: "agent", Status: "queued", Track: policy.TrackDirect, ResumedAt: &waited, Hold: held}
		task.Usage.Attempts = tc.attempts
		var keys []string
		for _, m := range factoryd.MoreOf(task, cases.Facts{}) {
			keys = append(keys, m.Key())
		}
		if len(keys) == 0 || keys[0] != tc.want {
			t.Errorf("%s: the actions = %v, want %s first", tc.name, keys, tc.want)
		}
	}
}
