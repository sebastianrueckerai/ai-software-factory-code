package freeze_test

import (
	"strings"
	"testing"
	"time"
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
