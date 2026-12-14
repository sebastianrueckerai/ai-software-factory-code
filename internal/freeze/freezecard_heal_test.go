package freeze_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// The intake's heal pass leaves a freeze card's recorded close to its watcher: the heal's read
// lists none and the issue stays open, the watcher's read still holds the close, and the
// watcher's own pass finishes it.
func TestTheHealPassLeavesAFreezeCardsCloseToItsWatcher(t *testing.T) {
	r := newRig(t, "sf/acme")
	r.frozen("sf/acme", "big", 5*time.Hour)
	r.check()
	card := r.cardOf("sf/acme", "big")
	r.fault.set(500, on("PATCH", fmtIssue(card)))
	r.press("sf/acme", "big", "sebastian")
	r.row("sf/acme", "class_resumed", "big", r.now, card.ID)
	if state(r.f, "sf/acme", card.IssueNumber) != "open" || r.card(card.ID).Status != "done" {
		t.Fatalf("the press left issue %s over a %s card, want an open issue under a done card",
			state(r.f, "sf/acme", card.IssueNumber), r.card(card.ID).Status)
	}
	comments := len(r.f.Issue("sf/acme", card.IssueNumber).Comments)
	r.backdate(card.ID, 10*time.Minute)

	in := &factoryd.Intake{Store: r.flaky, Forgejo: r.fj, BotUser: "factory-agent"}
	if err := in.HealFactoryCloses(context.Background()); err != nil {
		t.Fatal(err)
	}
	if state(r.f, "sf/acme", card.IssueNumber) != "open" {
		t.Fatal("the heal pass closed the freeze card's issue")
	}
	if n := len(r.f.Issue("sf/acme", card.IssueNumber).Comments); n != comments {
		t.Fatalf("the heal pass left %d comments on the freeze card's issue, want the press's %d alone", n, comments)
	}
	rows, err := r.s.UnconfirmedFactoryCloses(context.Background(), 2*time.Minute, 50)
	if err != nil || len(rows) != 0 {
		t.Fatalf("the heal's read listed %d rows, %v; want none: the freeze card's close is the watcher's", len(rows), err)
	}
	own, err := r.s.UnconfirmedFreezeCloses(context.Background(), 2*time.Minute)
	if err != nil || len(own) != 1 {
		t.Fatalf("the watcher's read = %d rows, %v; want the freeze card's close", len(own), err)
	}

	r.fault.set(0, nil)
	r.check()
	if state(r.f, "sf/acme", card.IssueNumber) != "closed" {
		t.Fatalf("the watcher's pass left the issue %s, want it closed", state(r.f, "sf/acme", card.IssueNumber))
	}
}
