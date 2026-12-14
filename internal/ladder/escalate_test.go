package ladder_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// An escalation keeps the card it belongs to: the card's id and its given
// labels, with the human hand and the waiting state on the issue.
func TestAnEscalationKeepsTheCardItBelongsTo(t *testing.T) {
	w := newWorld(t)
	w.repo()
	got, err := factoryd.EscalateToHuman(w.t.Context(), w.pg, w.f, kernel.Repo{Owner: "demo-app", Name: "demo-app"},
		factoryd.HumanQuestion{Ask: "Handle it?", Why: "w", Info: "i"}, "sebastian",
		kernel.Task{ID: "t-given", Source: factoryd.SourceChat, Repository: demoRepo}, "bug")
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "t-given" {
		t.Fatalf("the card is %s, want the given id kept", got.ID)
	}
	labels := w.fj.Repo(demoRepo).Issues[0].Labels
	if !slices.Equal(labels, []string{"human", "bug", "state/waiting-human"}) {
		t.Fatalf("the issue's labels are %v, want the given labels between the human hand and the waiting state", labels)
	}
	card, _, err := w.pg.Task(w.t.Context(), "t-given")
	if err != nil || card.IssueNumber != w.fj.Repo(demoRepo).Issues[0].Number {
		t.Fatalf("the card's row names issue %d (%v), want the filed issue", card.IssueNumber, err)
	}
}

// A card of the factory's own is asked in place: its source and its head
// ride with the question, and the row is factoryd's own.
func TestTheFactorysOwnCardIsAskedInPlace(t *testing.T) {
	w := newWorld(t)
	got, err := factoryd.EscalateToHuman(w.t.Context(), w.pg, w.f, kernel.Repo{Owner: "demo-app", Name: "demo-app"},
		factoryd.HumanQuestion{
			Ask: "The chain is pending. Re-run it?", Why: "pending past the bound", Info: "a re-run moves it",
			Choices: []factoryd.QuestionChoice{{Value: factoryd.AnswerRerunAgain, Label: "Re-run again"}, {Value: factoryd.AnswerDismiss, Label: "Dismiss"}},
		}, "the chain poller", kernel.Task{Source: factoryd.SourceChainStall, SHA: "c2c2"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Source != factoryd.SourceChainStall || got.SHA != "c2c2" || !strings.Contains(got.Objective, "\nThe factory asks. ") ||
		strings.Contains(got.Objective, "agent asked") {
		t.Fatalf("the card = %+v", got)
	}
	if rows := w.eventRows(factoryd.EventQuestionAsked); len(rows) != 1 {
		t.Fatalf("%d question rows, want the factoryd one", len(rows))
	}
}
