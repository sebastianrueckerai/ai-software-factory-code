package freeze_test

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// pressedAndRefrozen leaves the card of sf/acme closed by the press, then re-armed by a dated refusal
// inside its reset whose reopen of the issue Forgejo failed with code on the way: the card waits in the
// store and its issue stays closed with the reopen owed.
func pressedAndRefrozen(t *testing.T, code int) (*rig, factoryd.Task, *int) {
	r := newRig(t, "sf/acme")
	r.frozen("sf/acme", "big", 5*time.Hour)
	r.check()
	card := r.cardOf("sf/acme", "big")
	r.at(time.Minute)
	r.press("sf/acme", "big", "sebastian")
	r.row("sf/acme", "class_resumed", "big", r.now, card.ID)
	r.check()
	patches := 0
	r.fault.set(code, counted(&patches, on("PATCH", fmtIssue(card))))
	r.at(2 * time.Minute)
	r.frozen("sf/acme", "big", 9*time.Hour)
	_ = r.pass()
	return r, card, &patches
}

func fmtIssue(c factoryd.Task) string { return "/issues/" + strconv.FormatInt(c.IssueNumber, 10) }

// A reopen of the issue that Forgejo does not take is owed: the card waits in the store, and every pass
// opens the issue again until Forgejo takes it, with the press's comment before the re-arm's. A refusal
// that is no gone issue keeps the card and is tried each pass.
func TestAReopenForgejoDoesNotTakeIsOwedToTheNextPass(t *testing.T) {
	for _, code := range []int{500, 403} {
		r, card, patches := pressedAndRefrozen(t, code)
		if got := r.card(card.ID).Status; got != "waiting-human" || state(r.f, "sf/acme", card.IssueNumber) != "closed" {
			t.Fatalf("code %d: card %s over a %s issue, want waiting over a closed one", code, got, state(r.f, "sf/acme", card.IssueNumber))
		}
		before := *patches
		r.at(3 * time.Minute)
		_ = r.pass()
		if *patches != before+1 {
			t.Fatalf("code %d: %d reopens tried by the next pass, want one", code, *patches-before)
		}
		r.fault.set(0, nil)
		r.at(4 * time.Minute)
		r.check()
		if state(r.f, "sf/acme", card.IssueNumber) != "open" || r.count(card, "holds the class again after the retry") != 1 {
			t.Fatalf("code %d: issue %s with %d re-arm comments, want open with one", code, state(r.f, "sf/acme", card.IssueNumber), r.count(card, "holds the class again after the retry"))
		}
		said := r.said(card)
		if len(said) != 2 || !strings.Contains(said[0], "retry press cleared") || !strings.Contains(said[1], "holds the class again") {
			t.Fatalf("code %d: comments %q, want the press's then the re-arm's", code, said)
		}
	}
}

// A reopen whose issue is gone for good ends the card, by the arm that made the reopen or by a later
// pass that finds it owed, and files a card in its place for the freeze that stands.
func TestAReopenWhoseIssueIsGoneEndsTheCardAndFilesAReplacement(t *testing.T) {
	r, card, _ := pressedAndRefrozen(t, 404)
	if got := r.card(card.ID); got.Status != "done" || !strings.Contains(got.Objective, refusedHead) {
		t.Fatalf("the card is %s after a gone issue:\n%s", got.Status, got.Objective)
	}
	if got := r.freezeCards("waiting-human"); len(got) != 1 || got[0].ID == card.ID || !strings.Contains(got[0].Objective, "in 9h 00m") {
		t.Fatalf("waiting cards %+v, want one replacement holding the new reset", got)
	}

	// the same, found owed by a later pass: the arm's call failed with a 500, the next fails with a 404
	r2, card2, _ := pressedAndRefrozen(t, 500)
	r2.fault.set(404, on("PATCH", fmtIssue(card2)))
	r2.at(3 * time.Minute)
	r2.check()
	if got := r2.card(card2.ID); got.Status != "done" || !strings.Contains(got.Objective, refusedHead) {
		t.Fatalf("the owed reopen's card is %s:\n%s", got.Status, got.Objective)
	}
	if got := r2.freezeCards("waiting-human"); len(got) != 1 || got[0].ID == card2.ID {
		t.Fatalf("waiting cards %+v, want one replacement", got)
	}
}

// A human's close of the issue wins over a reopen owed: the close's record stands on the issue, so the
// reopen is settled with no call to Forgejo and the issue stays closed.
func TestAHumansCloseWinsOverAnOwedReopen(t *testing.T) {
	r, card, patches := pressedAndRefrozen(t, 500)
	r.humanCloses(r.card(card.ID), "sebastian closed this card.", false)
	r.fault.set(0, nil)
	before := *patches
	r.at(0) // the close is younger than two minutes: no pass reads it as a close the webhook missed
	r.check()
	r.fault.set(500, counted(patches, func(req *http.Request) bool { return req.Method == http.MethodPatch }))
	r.check()
	if *patches != before || state(r.f, "sf/acme", card.IssueNumber) != "closed" {
		t.Fatalf("%d reopen calls, issue %s, want none and closed", *patches-before, state(r.f, "sf/acme", card.IssueNumber))
	}
}

// A card whose issue a human closed through the console, with no webhook to end its row, ends two
// minutes later by the record of the close: the card is done and the issue closed. An arm to the reset
// of that card stays quiet, and an arm to a new reset files a new card.
func TestAHumansCloseOfTheIssueEndsTheCardAndQuietsItsReset(t *testing.T) {
	r := newRig(t, "sf/acme")
	r.work("sf/acme", "w", "running", 1, "big")
	r.frozen("sf/acme", "big", 5*time.Hour)
	r.check()
	card := r.cardOf("sf/acme", "big")
	r.humanCloses(card, "sebastian closed this card.", false)
	r.at(time.Minute)
	r.check()
	if got := r.card(card.ID).Status; got != "waiting-human" {
		t.Fatalf("the card is %s a minute after the close, want waiting until the webhook's two minutes pass", got)
	}
	r.at(5 * time.Minute)
	r.check()
	if got := r.card(card.ID).Status; got != "done" || state(r.f, "sf/acme", card.IssueNumber) != "closed" {
		t.Fatalf("the card is %s over a %s issue, want done and closed", got, state(r.f, "sf/acme", card.IssueNumber))
	}
	r.at(6 * time.Minute)
	r.row("sf/acme", "class_frozen", "big", r.base.Add(5*time.Hour), "")
	r.check()
	if got := r.freezeCards("waiting-human"); len(got) != 0 {
		t.Fatalf("an arm to the closed card's reset filed %+v, want it quiet", got)
	}
	r.at(7 * time.Minute)
	r.frozen("sf/acme", "big", 9*time.Hour)
	r.check()
	if got := r.freezeCards("waiting-human"); len(got) != 1 || got[0].ID == card.ID {
		t.Fatalf("an arm to a new reset filed %+v, want one new card", got)
	}
}
