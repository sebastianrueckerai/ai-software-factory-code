package freeze_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const freezeFace = "Model calls of the %s class froze at the provider's limit\n\nClass: %s\n\nbody"

// neighbour stores an open freeze card of class on repository that no watcher filed.
func (r *rig) neighbour(id, repository, class string) kernel.Task {
	r.t.Helper()
	is := r.f.AddIssue(repository, r.f.BotUser, "neighbour", "body")
	c := kernel.Task{ID: id, Kind: "human", Status: "waiting-human", RiskClass: "standard", Repository: repository, IssueNumber: is.Number,
		Source: factoryd.SourceFreezeCard, Author: "factory-agent", Objective: strings.NewReplacer("%s", class).Replace(freezeFace)}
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
	asked := events(t, r.s, card.ID, factoryd.EventQuestionAsked)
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

// A restart between the press and the probe's answer loses nothing: a watcher built anew adopts the done
// card as closed, so a success keeps it done and a dated refusal reopens it. A card that ended on a
// self-resume instead gets a new card for a new hold.
func TestARestartAfterAPressLosesNeitherItsSuccessNorItsRefusal(t *testing.T) {
	for _, tc := range []struct {
		name      string
		refusal   bool
		wantState string
		wantCards int
	}{{"a success", false, "done", 1}, {"a dated refusal", true, "waiting-human", 1}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, "sf/acme")
			r.frozen("sf/acme", "big", 5*time.Hour)
			r.check()
			card := r.freezeCards("waiting-human")[0]
			r.press("sf/acme", "big", "sebastian")
			r.restart()
			r.at(time.Minute)
			if tc.refusal {
				r.frozen("sf/acme", "big", 9*time.Hour)
			} else {
				r.row("sf/acme", "class_resumed", "big", r.now, card.ID)
			}
			r.check()
			if got := r.card(card.ID).Status; got != tc.wantState || len(r.freezeCards("waiting-human"))+len(r.freezeCards("done")) != tc.wantCards {
				t.Fatalf("card %s over %d cards, want %s over %d", got, len(r.freezeCards("waiting-human"))+len(r.freezeCards("done")), tc.wantState, tc.wantCards)
			}
		})
	}

	r := newRig(t, "sf/acme")
	r.frozen("sf/acme", "big", 5*time.Hour)
	r.check()
	first := r.freezeCards("waiting-human")[0]
	r.at(time.Hour)
	r.resumed("sf/acme", "big")
	r.check()
	r.at(time.Hour + 6*time.Minute)
	r.check()
	r.restart()
	r.at(2 * time.Hour)
	r.frozen("sf/acme", "big", 3*time.Hour)
	r.check()
	if got := r.freezeCards("waiting-human"); len(got) != 1 || got[0].ID == first.ID || r.card(first.ID).Status != "done" {
		t.Fatalf("waiting cards %+v, the first %s: want a new card for the new hold, the self-resumed one done", got, r.card(first.ID).Status)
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

// A dated refusal inside the reset of the cards the press closed reopens the cards of every repository with
// the re-arm's word and the new reset, and files none; a watcher built anew does the same.
func TestADatedRefusalInsideAPressedResetReopensEveryRepositorysCard(t *testing.T) {
	for _, restart := range []bool{false, true} {
		r := newRig(t, "sf/acme", "sf/other")
		r.frozen("sf/acme", "big", 5*time.Hour)
		r.frozen("sf/other", "big", 5*time.Hour)
		r.check()
		a, o := r.cardOf("sf/acme", "big"), r.cardOf("sf/other", "big")
		r.at(10 * time.Minute)
		r.press("sf/acme", "big", "sebastian")
		r.press("sf/other", "big", "sebastian")
		r.row("sf/acme", "class_resumed", "big", r.now, a.ID)
		r.check()
		if restart {
			r.restart()
		}
		r.at(11 * time.Minute)
		r.row("sf/acme", "class_frozen", "big", r.now.Add(8*time.Hour+59*time.Minute), "")
		r.check()
		for _, c := range []kernel.Task{a, o} {
			got := r.card(c.ID)
			if got.Status != "waiting-human" || !strings.Contains(got.Objective, "in 8h 59m") || r.count(c, "holds the class again after the retry") != 1 {
				t.Fatalf("restart %v: %s's card is %s with %d re-arm comments:\n%s", restart, c.Repository, got.Status, r.count(c, "holds the class again after the retry"), got.Objective)
			}
		}
		if issues(r.f, "sf/acme") != 1 || issues(r.f, "sf/other") != 1 {
			t.Fatalf("restart %v: a card was filed", restart)
		}
	}
}

// The press's row on a card answers every arm before it: a press that closed a card which a webhook ended
// does not arm again, and a watcher built anew reads the press's row as no freeze and leaves the card done.
func TestAPressAnswersTheArmsBeforeItsRow(t *testing.T) {
	r := newRig(t, "sf/acme")
	r.frozen("sf/acme", "big", 5*time.Hour)
	r.check()
	card := r.freezeCards("waiting-human")[0]
	r.at(time.Minute)
	r.press("sf/acme", "big", "sebastian")
	r.row("sf/acme", "class_resumed", "big", r.now, card.ID)
	r.restart()
	r.check()
	r.restart()
	r.at(2 * time.Minute)
	r.check()
	if got := r.card(card.ID).Status; got != "done" || len(r.said(card)) != 1 || issues(r.f, "sf/acme") != 1 {
		t.Fatalf("card %s with comments %q over %d issues, want done, the press's one comment and no new card", got, r.said(card), issues(r.f, "sf/acme"))
	}
}
