package freeze_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// Rows that a pass reads together act as the passes that would have read them one by one: a freeze, its
// resume, a new freeze and a second resume read in one pass leave one card on the second resume's face,
// the re-arm said once, and the freeze held from the first row to the last.
func TestFourRowsReadInOnePassActAsFourPasses(t *testing.T) {
	r := newRig(t, "sf/acme")
	r.work("sf/acme", "w", "running", 1, "big")
	r.frozen("sf/acme", "big", 5*time.Hour)
	r.at(time.Minute)
	r.resumed("sf/acme", "big")
	r.at(2 * time.Minute)
	r.frozen("sf/acme", "big", 6*time.Hour)
	r.at(3 * time.Minute)
	r.resumed("sf/acme", "big")
	r.check()
	cards := r.freezeCards("waiting-human")
	if len(cards) != 1 || issues(r.f, "sf/acme") != 1 {
		t.Fatalf("cards %+v over %d issues, want one", cards, issues(r.f, "sf/acme"))
	}
	got := cards[0].Objective
	for _, want := range []string{"The model class resumed on its own at " + stamp(r.base.Add(3*time.Minute)), "the freeze held 0h 03m", "The freeze started at " + stamp(r.base) + "."} {
		if !strings.Contains(got, want) {
			t.Errorf("the face lacks %q:\n%s", want, got)
		}
	}
	if n := r.count(cards[0], "holds the class longer"); n != 1 {
		t.Errorf("the re-arm was said %d times, want once", n)
	}
}

// A second resume of a class whose card already shows its resume leaves the face and the close time of
// the first; a resume dated before the freeze's start shows a freeze held for no time.
func TestASecondResumeLeavesTheFirstsFaceAndAnEarlierOneHeldNoTime(t *testing.T) {
	r := newRig(t, "sf/acme")
	r.frozen("sf/acme", "big", 5*time.Hour)
	r.check()
	card := r.cardOf("sf/acme", "big")
	r.at(10 * time.Minute)
	r.resumed("sf/acme", "big")
	r.check()
	face := r.card(card.ID).Objective
	r.at(12 * time.Minute)
	r.resumed("sf/acme", "big")
	r.check()
	if got := r.card(card.ID).Objective; got != face {
		t.Fatalf("the second resume changed the face:\n%s\nwas\n%s", got, face)
	}
	r.at(15 * time.Minute)
	r.check()
	if got := r.card(card.ID).Status; got != "done" {
		t.Fatalf("the card is %s five minutes after the first resume, want closed", got)
	}

	r2 := newRig(t, "sf/acme")
	r2.at(20 * time.Minute)
	r2.frozen("sf/acme", "big", 5*time.Hour)
	r2.check()
	c2 := r2.cardOf("sf/acme", "big")
	r2.at(10 * time.Minute)
	r2.resumed("sf/acme", "big")
	r2.at(21 * time.Minute)
	r2.check()
	if got := r2.card(c2.ID).Objective; !strings.Contains(got, "the freeze held 0h 00m") {
		t.Fatalf("the face of a resume before the freeze's start:\n%s", got)
	}
}

// A press closes a done card of a repository that names no owner and name, and a refusal inside the reset
// reopens it in the store: the reopen of its issue cannot be made and is owed, which stops no pass.
func TestAReArmOfACardOfNoRepositoryReopensItInTheStore(t *testing.T) {
	r := newRig(t, "sf/acme")
	reset := r.base.Add(5 * time.Hour)
	face, said := factoryd.FreezePressedFace("big", "sebastian", r.base, stamp(reset))
	create(t, r.s, kernel.Task{ID: "pressed", Kind: "human", Status: "done", Source: factoryd.SourceFreezeCard, Repository: "noslash", IssueNumber: 7, Objective: face, Moments: said})
	if _, err := r.s.InsertIntakeEvent(context.Background(), factoryd.IntakeEvent{TaskID: "pressed", Kind: factoryd.IntakeFactoryClosed, Author: "factoryd", CommentID: 7,
		Body: "sebastian's retry press cleared the big class's freeze: the freeze card closes at once."}); err != nil {
		t.Fatal(err)
	}
	r.at(time.Minute)
	r.frozen("noslash", "big", 4*time.Hour)
	if err := r.pass(); err != nil {
		t.Fatalf("the pass = %v, want the owed reopen kept", err)
	}
	if got := r.card("pressed").Status; got != "waiting-human" {
		t.Fatalf("the card is %s, want opened again in the store", got)
	}
}

// A close of the issue that Forgejo does not take is owed by the pass that finds it older than two
// minutes, which tells the failure and stops nothing; the next pass that Forgejo answers closes the issue.
func TestACloseForgejoDidNotTakeIsMadeAgainOnceItIsTwoMinutesOld(t *testing.T) {
	r := newRig(t, "sf/acme")
	r.frozen("sf/acme", "big", 5*time.Hour)
	r.check()
	card := r.cardOf("sf/acme", "big")
	r.fault.set(500, on("PATCH", fmtIssue(card)))
	r.press("sf/acme", "big", "sebastian")
	r.row("sf/acme", "class_resumed", "big", r.now, card.ID)
	if state(r.f, "sf/acme", card.IssueNumber) != "open" || r.card(card.ID).Status != "done" {
		t.Fatalf("the press left issue %s over a %s card, want an open issue under a done card", state(r.f, "sf/acme", card.IssueNumber), r.card(card.ID).Status)
	}
	r.backdate(card.ID, 10*time.Minute)
	r.at(time.Minute)
	if err := r.pass(); err != nil {
		t.Fatalf("the pass over a close Forgejo refuses = %v, want it logged and kept", err)
	}
	if state(r.f, "sf/acme", card.IssueNumber) != "open" {
		t.Fatalf("the issue closed while Forgejo failed")
	}
	r.fault.set(0, nil)
	r.check()
	if state(r.f, "sf/acme", card.IssueNumber) != "closed" {
		t.Fatalf("the issue stands %s after Forgejo answered, want closed", state(r.f, "sf/acme", card.IssueNumber))
	}
}

// A human's close that ends the card with a store that fails reports it and loses nothing: the next pass
// ends the card. A Forgejo that fails the factory's own close afterwards leaves it to a later pass.
func TestAHumansCloseThatTheStoreOrForgejoFailsOnIsMadeAgain(t *testing.T) {
	r := newRig(t, "sf/acme")
	r.frozen("sf/acme", "big", 5*time.Hour)
	r.check()
	card := r.cardOf("sf/acme", "big")
	r.humanCloses(card, "sebastian closed this card.", false)
	r.at(5 * time.Minute)
	r.fail("EndFreezeCard", 1)
	if err := r.pass(); !errors.Is(err, errInjected) || r.card(card.ID).Status != "waiting-human" {
		t.Fatalf("the pass = %v over a %s card, want the failure and the card still waiting", err, r.card(card.ID).Status)
	}
	r.fault.set(500, on("PATCH", fmtIssue(card)))
	r.check()
	if r.card(card.ID).Status != "done" {
		t.Fatalf("the card is %s, want ended by the human's close", r.card(card.ID).Status)
	}
	r.fault.set(0, nil)
	r.check()
	if state(r.f, "sf/acme", card.IssueNumber) != "closed" {
		t.Fatalf("the issue stands %s, want closed", state(r.f, "sf/acme", card.IssueNumber))
	}
}

// A given-up card that the store cannot end reports the failure and is given up by the next pass,
// whether a re-arm or the card's own ask found its issue gone.
func TestAGiveUpThatTheStoreFailsOnIsMadeByTheNextPass(t *testing.T) {
	for _, viaAsk := range []bool{false, true} {
		r := newRig(t, "sf/acme")
		r.frozen("sf/acme", "big", 5*time.Hour)
		r.check()
		card := r.cardOf("sf/acme", "big")
		r.fault.set(404, onIssue(card.IssueNumber))
		r.fail("EndFreezeCard", 1)
		if viaAsk {
			r.at(31 * time.Minute)
		} else {
			r.at(10 * time.Minute)
			r.frozen("sf/acme", "big", 9*time.Hour)
		}
		if err := r.pass(); !errors.Is(err, errInjected) {
			t.Fatalf("via ask %v: the pass = %v, want the store's failure", viaAsk, err)
		}
		r.at(35 * time.Minute)
		r.check()
		if got := r.card(card.ID); got.Status != "done" || !strings.Contains(got.Objective, refusedHead) {
			t.Fatalf("via ask %v: the card is %s after the next pass:\n%s", viaAsk, got.Status, got.Objective)
		}
	}
}

// A switch over a watcher with no policy reader cannot tell which cards the class froze: its press ends
// nothing and says so.
func TestAPressOverAWatcherWithNoPolicyReaderEndsNothing(t *testing.T) {
	r := newSwitchRig(t, "sf/acme")
	r.frozen("sf/acme", "big", 5*time.Hour)
	r.check()
	card := r.cardOf("sf/acme", "big")
	r.w.Current = nil
	err := r.sw.RetryFreeze(context.Background(), card.ID, "sebastian", factoryd.ViaButton)
	if err == nil || !strings.Contains(err.Error(), "no policy reader") || r.card(card.ID).Status != "waiting-human" || len(resumeRows(t, r.rig)) != 0 {
		t.Fatalf("the press = %v, rows %q, want the refusal and nothing moved", err, resumeRows(t, r.rig))
	}
}
