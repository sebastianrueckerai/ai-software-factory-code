package freeze_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A waiting freeze card that never held an ask, filed by an older factoryd, asks once on the pass that
// finds it: a holding face is written again as this factoryd writes it, with the ask the card's age
// owes; a resumed card keeps its text. A second pass asks nothing more.
func TestAFreezeCardThatNeverAskedAsksOnceWhenFound(t *testing.T) {
	r := newRig(t, "sf/acme")
	start, reset := r.base.Add(-time.Hour), r.base.Add(5*time.Hour)
	holding := kernel.Task{ID: "old-holding", Kind: "human", Status: "waiting-human", Source: kernel.SourceFreezeCard, Repository: "sf/acme",
		Objective: "Model calls of the big class froze at the provider's limit\n\nClass: big\n\nThe provider said:\n\n```\n" + words + "\n```\n\nThe class resets at " +
			stamp(reset) + " (in 5h 00m). 1 card of the class waits.\nThe freeze started at " + stamp(start) + ".\n\nThe provider's limit has held the class: raise waits.provider_limit.\n"}
	resumedFace := "Model calls of the small class froze at the provider's limit\n\nClass: small\n\nThe model class resumed on its own at " + stamp(r.base) +
		": the freeze held 1h 00m. The card closes itself at " + stamp(r.base.Add(5*time.Minute)) + ".\n\nThe freeze started at " + stamp(start) +
		".\nThe reset the provider named was " + stamp(reset) + "."
	resumed := kernel.Task{ID: "old-resumed", Kind: "human", Status: "waiting-human", Source: kernel.SourceFreezeCard, Repository: "sf/acme", Objective: resumedFace}
	create(t, r.s, holding, resumed)
	r.work("sf/acme", "w", "running", 3, "big")
	r.check()
	r.check()

	if n := r.asks(holding.ID); n != 1 {
		t.Fatalf("the holding card holds %d asks, want one", n)
	}
	got := r.card(holding.ID).Objective
	for _, want := range []string{"Class: big", words, "3 cards of the class wait", "The freeze started at " + stamp(start) + ".", spokeLead} {
		if !strings.Contains(got, want) {
			t.Errorf("the holding card's new face lacks %q:\n%s", want, got)
		}
	}
	if q := ask(t, r.s, holding.ID); !strings.Contains(q.Info, "3 cards of the class wait") || !strings.Contains(q.Info, spokeLead) {
		t.Errorf("the ask's text lacks the count or the spoken ask:\n%s", q.Info)
	}
	if n := r.asks(resumed.ID); n != 1 || r.card(resumed.ID).Objective != resumedFace {
		t.Fatalf("the resumed card holds %d asks over face\n%s\nwant one ask and its text kept", n, r.card(resumed.ID).Objective)
	}
}

// A card that has asked keeps its ask on the face through a new reset, and a recheck's lapse that the
// probe then meets at the reset the card holds puts the holding face back, the close off. A face that
// fails to write once is made again by the same pass, as the arm standing.
func TestAReArmKeepsTheAskAndALapseMetAtTheSameResetPutsTheHoldingFaceBack(t *testing.T) {
	r := newRig(t, "sf/acme")
	r.frozen("sf/acme", "big", 5*time.Hour)
	r.check()
	card := r.cardOf("sf/acme", "big")
	r.at(31 * time.Minute)
	r.check()
	r.at(40 * time.Minute)
	r.frozen("sf/acme", "big", 9*time.Hour)
	r.check()
	got := r.card(card.ID).Objective
	if !strings.Contains(got, "in 9h 00m") || !strings.Contains(got, spokeLead) || r.count(card, spokeLead) != 1 {
		t.Fatalf("after the re-arm the face is\n%s\nwant the new reset and the ask kept, said once on the issue (%d)", got, r.count(card, spokeLead))
	}

	reset := r.now.Add(9 * time.Hour)
	r.at(50 * time.Minute)
	r.resumed("sf/acme", "big")
	r.check()
	if got := r.card(card.ID).Objective; !strings.Contains(got, "The model class resumed on its own") {
		t.Fatalf("after the resume the face is\n%s", got)
	}
	r.at(52 * time.Minute)
	r.row("sf/acme", "class_frozen", "big", reset, "")
	r.fail("FaceFreezeCard", 1)
	r.check()
	got = r.card(card.ID).Objective
	if strings.Contains(got, "resumed on its own") || !strings.Contains(got, "The class resets at "+stamp(reset)) || r.card(card.ID).Status != "waiting-human" {
		t.Fatalf("after the lapse and the same reset the face is\n%s\nwant the holding face back", got)
	}
	r.at(70 * time.Minute)
	r.check()
	if got := r.card(card.ID).Status; got != "waiting-human" {
		t.Fatalf("the card closed (%s) with its close taken off", got)
	}

	// a failed write of the resumed face fails the pass and is made again by the next
	r.at(80 * time.Minute)
	r.resumed("sf/acme", "big")
	r.fail("FaceFreezeCard", 1)
	if err := r.pass(); err == nil {
		t.Fatalf("the resume whose face write failed reported no error")
	}
	r.check()
	if got := r.card(card.ID).Objective; !strings.Contains(got, "The model class resumed on its own at "+stamp(r.now)) {
		t.Fatalf("the face after the retried resume:\n%s", got)
	}
}
