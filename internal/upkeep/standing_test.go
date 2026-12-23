package upkeep_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// A question stands while its human card waits, then while the agent card
// its hand-over filed lives, whatever that card's text says since. Another
// agent card whose text names the question holds none, nor does the
// hand-over's card once it ended.
func TestAQuestionStandsOnTheAgentCardItsHandOverFiled(t *testing.T) {
	s := factorydtest.Store(t, "upkeep")
	ctx := t.Context()
	const repo, marker = "sf/standing", "rolls failed since the last one merged"
	card := func(id, kind, status, objective string) kernel.Task {
		task := kernel.Task{ID: id, Kind: kind, Status: status, Repository: repo, RiskClass: "standard", Objective: objective, BudgetEUR: 2}
		if kind == "agent" {
			task.Track = policy.TrackDirect
		}
		if err := s.CreateTask(ctx, task); err != nil {
			t.Fatal(err)
		}
		return task
	}
	standing := func(want string) {
		t.Helper()
		got, ok, err := s.StandingQuestion(ctx, repo, marker)
		if err != nil || ok != (want != "") || got.ID != want {
			t.Fatalf("the standing card = %q (%v, %v), want %q", got.ID, ok, err, want)
		}
	}
	human := card("t-human", "human", "waiting-human", "Two "+marker+"\n\nRoll again, or revert?")
	card("t-stray", "agent", "running", "Find out why two "+marker)
	standing(human.ID)
	agent := card("t-agent", "agent", "running", "Pin the base image the roll pulls")
	if _, err := s.InsertIntakeEvent(ctx, kernel.IntakeEvent{TaskID: human.ID, Kind: factoryd.IntakeHandover, Author: "alice", Body: agent.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.TransitionTask(ctx, human.ID, cases.HumanCardWaits, "done"); err != nil {
		t.Fatal(err)
	}
	standing(agent.ID)
	if err := s.TransitionTask(ctx, agent.ID, []string{"running"}, "done"); err != nil {
		t.Fatal(err)
	}
	standing("")
}
