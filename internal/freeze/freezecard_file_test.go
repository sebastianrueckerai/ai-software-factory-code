package freeze_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"time"
)

// One hold on the big class with nine frozen cards files one freeze card at once. It names the words, the
// countdown and the count, holds no slot and asks once; a re-arm updates it, a self-resume closes it
// five minutes later, and past waits.provider_limit only the freeze card asks.
func TestAHoldFilesOneFreezeCardThatAnswersTheHoldToItsEnd(t *testing.T) {
	r := newRig(t, "sf/acme")
	r.work("sf/acme", "w", "running", 9, "big")
	r.frozen("sf/acme", "big", 4*time.Hour+59*time.Minute)
	r.check()

	cards := r.freezeCards("waiting-human")
	if len(cards) != 1 || r.f.Issue("sf/acme", cards[0].IssueNumber) == nil {
		t.Fatalf("freeze cards %+v, want one with its issue", cards)
	}
	c := cards[0]
	if c.Kind != "human" || c.AdmittedAt != nil {
		t.Fatalf("card %+v, want a human card that holds no slot", c)
	}
	for _, want := range []string{"Model calls of the big class froze at the provider's limit", "Class: big", words, "in 4h 59m", "9 cards of the class wait"} {
		if !strings.Contains(c.Objective, want) {
			t.Errorf("the face lacks %q:\n%s", want, c.Objective)
		}
	}
	if got := ask(t, r.s, c.ID).Info; !strings.Contains(got, "9 cards of the class wait") {
		t.Errorf("the ask's text lacks the count:\n%s", got)
	}
	if n := r.asks(c.ID); n != 1 {
		t.Fatalf("asks %d, want the filing's one", n)
	}

	// a later reset updates the same card
	r.at(time.Hour)
	r.frozen("sf/acme", "big", 8*time.Hour+59*time.Minute)
	r.check()
	if len(r.freezeCards("waiting-human")) != 1 || issues(r.f, "sf/acme") != 1 {
		t.Fatalf("the re-arm filed a second card")
	}
	if got := r.card(c.ID).Objective; !strings.Contains(got, "in 8h 59m") {
		t.Errorf("the re-arm left the face stale:\n%s", got)
	}

	// a self-resume: the held time on the face, the card closes at five minutes
	r.at(90 * time.Minute)
	r.resumed("sf/acme", "big")
	r.check()
	if got := r.card(c.ID); got.Status != "waiting-human" || !strings.Contains(got.Objective, "the freeze held 1h 30m") {
		t.Fatalf("after the resume the card is %s:\n%s", got.Status, got.Objective)
	}
	r.at(94 * time.Minute)
	r.check()
	if got := r.card(c.ID).Status; got != "waiting-human" {
		t.Fatalf("the card is %s four minutes after the resume, want waiting", got)
	}
	r.at(96 * time.Minute)
	r.check()
	if got := r.card(c.ID).Status; got != "done" || state(r.f, "sf/acme", c.IssueNumber) != "closed" {
		t.Fatalf("the card is %s (issue %s) six minutes after the resume, want closed", got, state(r.f, "sf/acme", c.IssueNumber))
	}

	// a new freeze held past waits.provider_limit (24h): the card asks once on its face and its issue
	r.at(2 * time.Hour)
	r.frozen("sf/acme", "big", 30*time.Hour)
	r.check()
	second := r.freezeCards("waiting-human")
	if len(second) != 1 || second[0].ID == c.ID {
		t.Fatalf("waiting cards %+v, want the new hold's card", second)
	}
	r.at(27 * time.Hour)
	r.check()
	r.check()
	if n := r.count(second[0], "The provider's limit has held the "); n != 1 {
		t.Fatalf("the card asked %d times on its issue, want once", n)
	}
	got := r.card(second[0].ID).Objective
	for _, want := range []string{"Add a second model the class can fall back on", "switch the class's model", "keep waiting"} {
		if !strings.Contains(got, want) {
			t.Errorf("the spoken ask lacks %q:\n%s", want, got)
		}
	}
	if slices.ContainsFunc(r.freezeCards("waiting-human"), func(c2 factoryd.Task) bool { return c2.ID != second[0].ID }) {
		t.Errorf("another freeze card waits")
	}
}
