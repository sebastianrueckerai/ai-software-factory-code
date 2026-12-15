package freeze_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const freezeFace = "Model calls of the %s class froze at the provider's limit\n\nClass: %s\n\nbody"

// neighbour stores an open freeze card of class on repository that no watcher filed.
func (r *rig) neighbour(id, repository, class string) kernel.Task {
	r.t.Helper()
	is := r.f.AddIssue(repository, r.f.BotUser, "neighbour", "body")
	c := kernel.Task{ID: id, Kind: "human", Status: "waiting-human", RiskClass: "standard", Repository: repository, IssueNumber: is.Number,
		Source: kernel.SourceFreezeCard, Author: "factory-agent", Objective: strings.NewReplacer("%s", class).Replace(freezeFace)}
	create(r.t, r.s, c)
	return c
}

// press closes class's card on repository as the retry switch does, naming by.
func (r *rig) press(repository, class, by string) {
	r.t.Helper()
	if err := r.w.CloseOnRetry(context.Background(), repository, class, by); err != nil {
		r.t.Fatalf("CloseOnRetry: %v", err)
	}
}

// The retry press closes the class's own card at once, with no five-minute grace, and no other class's.
// After it a first success keeps the card closed; a first dated refusal reopens the same card, says so
// and asks again; the reopened card closes five minutes after a resume. The first ask keeps its old reset.
func TestARetryPressClosesTheClassesCardAtOnceAndAFirstRefusalReopensIt(t *testing.T) {
	r := newRig(t, "sf/acme")
	r.frozen("sf/acme", "big", 4*time.Hour+59*time.Minute)
	r.check()
	other := r.neighbour("nb", "sf/acme", "bigv2")
	filed := issues(r.f, "sf/acme")
	card := r.freezeCards("waiting-human")[0]
	if card.ID == other.ID {
		card = r.freezeCards("waiting-human")[1]
	}

	r.press("sf/acme", "big", "sebastian")
	if got := r.card(card.ID).Status; got != "done" || state(r.f, "sf/acme", card.IssueNumber) != "closed" {
		t.Fatalf("after the press the card is %s, its issue %s, want done and closed at once", got, state(r.f, "sf/acme", card.IssueNumber))
	}
	if got := r.card(other.ID).Status; got != "waiting-human" {
		t.Errorf("the press of big closed bigv2's card: %s", got)
	}
	want := "sebastian's retry press cleared the big class's freeze: the freeze card closes at once."
	if got := r.said(card); len(got) != 1 || got[0] != want {
		t.Fatalf("comments %q, want the press's one %q", got, want)
	}
	r.press("sf/acme", "big", "sebastian")
	if got := r.said(card); len(got) != 1 {
		t.Errorf("the second press said more: %q", got)
	}

	r.at(time.Minute)
	r.row("sf/acme", "class_resumed", "big", r.now, card.ID)
	r.check()
	if got := r.card(card.ID).Status; got != "done" || issues(r.f, "sf/acme") != filed {
		t.Fatalf("the success left the card %s over %d issues, want done and the same %d", got, issues(r.f, "sf/acme"), filed)
	}

	r.at(2 * time.Minute)
	r.frozen("sf/acme", "big", 8*time.Hour+59*time.Minute)
	r.check()
	got := r.card(card.ID)
	if got.Status != "waiting-human" || !strings.Contains(got.Objective, "in 8h 59m") || issues(r.f, "sf/acme") != filed {
		t.Fatalf("the refusal left the card %s over %d issues:\n%s", got.Status, issues(r.f, "sf/acme"), got.Objective)
	}
	if n := r.count(card, "holds the class again after the retry"); n != 1 || state(r.f, "sf/acme", card.IssueNumber) != "open" {
		t.Errorf("re-arm comments %d, issue %s, want one and open", n, state(r.f, "sf/acme", card.IssueNumber))
	}
	asked := events(t, r.s, card.ID, kernel.EventQuestionAsked)
	if len(asked) != 2 {
		t.Fatalf("asks %d, want the reopened card's second", len(asked))
	}
	first, second := asked[0].Detail["info"].(string), asked[1].Detail["info"].(string)
	if !strings.Contains(first, "in 4h 59m") || strings.Contains(first, "in 8h 59m") || !strings.Contains(second, "in 8h 59m") {
		t.Fatalf("the first ask knows:\n%s\nthe second:\n%s\nwant the old reset in the first and the new alone in the second", first, second)
	}

	r.at(3 * time.Minute)
	r.resumed("sf/acme", "big")
	r.check()
	r.at(8 * time.Minute)
	r.check()
	if got := r.card(card.ID).Status; got != "done" {
		t.Fatalf("the reopened card is %s five minutes after the resume, want closed", got)
	}
}

// A dated refusal at or past the reset of the card the press closed opens a new episode: it files a new
// card and leaves the pressed one done and unsaid, in the same watcher and in one built anew.
func TestADatedRefusalPastThePressedCardsResetFilesANewCard(t *testing.T) {
	for _, restart := range []bool{false, true} {
		r := newRig(t, "sf/acme")
		r.frozen("sf/acme", "big", time.Hour)
		r.check()
		pressed := r.freezeCards("waiting-human")[0]
		r.at(10 * time.Minute)
		r.press("sf/acme", "big", "sebastian")
		r.row("sf/acme", "class_resumed", "big", r.now, pressed.ID)
		r.check()
		if restart {
			r.restart()
		}
		r.at(2 * time.Hour)
		r.frozen("sf/acme", "big", 3*time.Hour)
		r.check()
		waiting := r.freezeCards("waiting-human")
		if len(waiting) != 1 || waiting[0].ID == pressed.ID {
			t.Fatalf("restart %v: waiting cards %+v, want one new card", restart, waiting)
		}
		if got := r.said(pressed); r.card(pressed.ID).Status != "done" || len(got) != 1 {
			t.Errorf("restart %v: the pressed card is %s with comments %q, want done with the press's one", restart, r.card(pressed.ID).Status, got)
		}
	}
}
