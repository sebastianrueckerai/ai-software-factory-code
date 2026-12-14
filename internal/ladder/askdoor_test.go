package ladder_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A human card is written with its ask in one transaction or not at all, and
// a card or plan key that stands answers itself with no second ask.
func TestAHumanCardIsWrittenWithItsAskOrNotAtAll(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	card := kernel.Task{ID: "t-h", Kind: "human", Status: "waiting-human", Repository: demoRepo, IssueNumber: 31, BudgetEUR: 1, Objective: "x"}
	ask := factoryd.HumanAsk{Q: factoryd.HumanQuestion{Ask: "Which?"}, By: "factoryd", Asker: "webhook", Via: factoryd.ViaFactoryd}
	bad := ask
	bad.Facts = map[string]any{"unwritable": make(chan int)}
	if _, _, err := w.pg.CreateHumanCard(ctx, card, bad); err == nil {
		t.Fatal("an ask the store refuses was written")
	}
	if _, ok, err := w.pg.Task(ctx, "t-h"); err != nil || ok {
		t.Fatalf("the card stands after the failed write: %v, %v", ok, err)
	}
	if _, created, err := w.pg.CreateHumanCard(ctx, card, ask); err != nil || !created {
		t.Fatalf("CreateHumanCard = %v, %v", created, err)
	}
	if cs := w.openCases("t-h"); len(cs) != 1 || cs[0].Status != factoryd.CaseOpen {
		t.Fatalf("cases = %+v, want the ask's case open on the rungs", cs)
	}
	second := card
	second.IssueNumber = 32
	if got, created, err := w.pg.CreateHumanCard(ctx, second, ask); err != nil || created || got.IssueNumber != 31 {
		t.Fatalf("the card again = %+v, %v, %v; want the card that stands, on #31", got, created, err)
	}
	if evs, err := w.pg.TaskEvents(ctx, "t-h", 10); err != nil || len(evs) != 1 {
		t.Fatalf("card events = %+v, %v; want its one ask", evs, err)
	}

	plan := kernel.Task{ID: "t-p1", Kind: "human", Status: "waiting-human", Repository: demoRepo, IssueNumber: 41, BudgetEUR: 1, Objective: "y",
		Source: factoryd.SourcePlan, Parent: "t-h", PlanKey: "wf"}
	if _, created, err := w.pg.CreateHumanCard(ctx, plan, ask); err != nil || !created {
		t.Fatalf("plan card = %v, %v", created, err)
	}
	again := plan
	again.ID, again.IssueNumber = "t-p2", 42
	if got, created, err := w.pg.CreateHumanCard(ctx, again, ask); err != nil || created || got.ID != "t-p1" {
		t.Fatalf("plan card again = %+v, %v, %v; want the first card", got, created, err)
	}
}

// Every way a card comes to ask leaves it a live case; the door refuses the
// face of a case no rung judged and an ask with no words.
func TestEveryAskingCardHoldsALiveCase(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	holds := func(name, taskID, status string) {
		t.Helper()
		cs := w.openCases(taskID)
		if len(cs) != 1 || cs[0].Status != status || (status == factoryd.CaseOpen) != (cs[0].OwnerRung != 3) {
			t.Errorf("%s: live cases of %s = %+v, want one %s", name, taskID, cs, status)
		}
	}
	if got, created, err := w.pg.CreateHumanCard(ctx, kernel.Task{ID: "t-human", Kind: "human", Repository: demoRepo, BudgetEUR: 1,
		Objective: "Renew the certificate", Source: factoryd.SourceWebhook},
		factoryd.HumanAsk{Q: factoryd.IssueQuestion("Renew the certificate", "It expires Friday.", "alice", true), By: "factoryd",
			Asker: factoryd.SourceWebhook, Via: factoryd.ViaFactoryd}); err != nil || !created || got.Status != "waiting-agent" {
		t.Fatalf("CreateHumanCard = %+v, %v, %v", got, created, err)
	}
	holds("a human card", "t-human", factoryd.CaseOpen)

	w.task("t-words", "running", func(t *kernel.Task) { t.IssueNumber = 62 })
	w.ask("t-words", map[string]any{"ask": "Which store?", "question": "Which store?", "source": "agent", "reason": factoryd.AgentAsks + "Which store?"})
	holds("an agent's ask by its words", "t-words", factoryd.CaseOpen)

	w.task("t-named", "running", func(t *kernel.Task) { t.IssueNumber = 63 })
	named := w.openCase(factoryd.CaseAgentEscalate, "t-named", "Which store?")
	face := map[string]any{"ask": "Which store?", "case_id": named.ID, "source": "agent"}
	refusal := fmt.Sprintf("case %d (agent_escalate) has no rung 1 or rung 2 step and no exception: the case climbs first", named.ID)
	_, err := w.pg.Record(ctx, kernel.Event{Repository: demoRepo, TaskID: "t-named", Kind: factoryd.EventQuestionAsked,
		Actor: factoryd.FactoryDecider, Via: factoryd.ViaFactoryd, Detail: face})
	if err == nil || err.Error() != refusal {
		t.Fatalf("the face of a case no rung judged = %v, want %q", err, refusal)
	}
	holds("a case whose face the door refused", "t-named", factoryd.CaseOpen)
	if _, err := w.pg.AppendCaseStep(ctx, factoryd.CaseStep{CaseID: named.ID, Rung: 2, Actor: factoryd.ChatUser, Outcome: factoryd.StepHandedUp}); err != nil {
		t.Fatal(err)
	}
	w.ask("t-named", face)
	holds("an ask that names its case at a rung, handed up", "t-named", factoryd.CaseAtHuman)

	w.task("t-mute", "running", func(t *kernel.Task) { t.IssueNumber = 66 })
	if _, err := w.pg.Record(ctx, kernel.Event{Repository: demoRepo, TaskID: "t-mute", Kind: factoryd.EventQuestionAsked,
		Actor: factoryd.FactoryDecider, Via: factoryd.ViaFactoryd, Detail: map[string]any{"source": "agent"}}); err == nil {
		t.Error("an ask with no words was recorded")
	}
	if _, _, err := w.pg.CreateHumanCard(ctx, kernel.Task{ID: "t-mute-human", Kind: "human", Repository: demoRepo, IssueNumber: 67, BudgetEUR: 1, Objective: "x"},
		factoryd.HumanAsk{Q: factoryd.HumanQuestion{}, By: "factoryd", Asker: factoryd.SourceWebhook, Via: factoryd.ViaFactoryd}); err == nil {
		t.Error("a human card was filed with an ask of no words")
	}
}

// The judgment budget's card, the factory's month cap card and the chat's
// escalation reach the human at their opening, with no wake.
func TestTheThreeAsksAtOnceReachTheHumanThroughTheDoor(t *testing.T) {
	w := newWorld(t)
	for _, tc := range []struct {
		task, source, via string
		kind              factoryd.CaseKind
		rungs             []int
	}{
		{"h-budget", factoryd.SourceChatBudget, factoryd.ViaFactoryd, factoryd.CaseJudgmentBudget, []int{3}},
		{"h-cap", factoryd.SourceMonthCap, factoryd.ViaFactoryd, factoryd.CaseFactoryMonthCap, []int{3}},
		{"h-chat", "agent", factoryd.ViaChat, factoryd.CaseHumanCard, []int{2, 3}},
	} {
		if err := w.pg.CreateTask(t.Context(), kernel.Task{ID: tc.task, Kind: "human", Status: "waiting-human", Objective: "x",
			Repository: demoRepo, Track: "direct", Source: tc.source}); err != nil {
			t.Fatal(err)
		}
		w.record(tc.task, factoryd.EventQuestionAsked, factoryd.FactoryDecider, tc.via,
			map[string]any{"ask": "Raise it?", "source": tc.source, "recommendation": "raise it", "why": "the work stands"})
		open := w.openCases(tc.task)
		if len(open) != 1 || open[0].Kind != tc.kind || open[0].Status != factoryd.CaseAtHuman || open[0].OwnerRung != 3 || open[0].NextWakeAt != nil {
			t.Fatalf("%s's case = %+v, want %s at the human on rung 3 with no wake", tc.task, open, tc.kind)
		}
		var rungs []int
		for _, st := range w.steps(open[0].ID) {
			rungs = append(rungs, st.Rung)
		}
		if !slices.Equal(rungs, tc.rungs) {
			t.Fatalf("%s's steps are of rungs %v, want %v", tc.task, rungs, tc.rungs)
		}
	}
}
