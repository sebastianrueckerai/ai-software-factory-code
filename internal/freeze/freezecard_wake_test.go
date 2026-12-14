package freeze_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// wakes is how many class_woken rows the events table holds.
func wakes(t *testing.T, r *rig) int {
	t.Helper()
	var n int
	if err := r.s.DB().QueryRowContext(context.Background(), `SELECT count(*) FROM events WHERE kind = $1`, factoryd.EventClassWoken).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// A resume that held five minutes with no new freeze wakes the running cards of its class, in every
// repository and no other class's, and records the wake once: the probe that met the lapse was served, so
// the cards would otherwise sleep to their resets. A wake that fails for one card wakes the rest; a
// watcher with no Signal records the wake and wakes none; a resume of less than five minutes wakes nobody.
func TestAResumeThatHeldFiveMinutesWakesTheClassesRunningCardsOnce(t *testing.T) {
	r := newRig(t, "sf/acme", "sf/other")
	r.work("sf/acme", "a", "running", 2, "big")
	r.work("sf/other", "o", "running", 1, "big")
	r.work("sf/acme", "q", "queued", 1, "big")
	r.work("sf/acme", "s", "running", 1, "small")
	r.frozen("sf/acme", "big", 5*time.Hour)
	r.check()
	r.at(10 * time.Minute)
	r.resumed("sf/acme", "big")
	r.signalIn = func(id string) error {
		if id == "a0" {
			return errors.New("signal refused")
		}
		return nil
	}
	r.at(14 * time.Minute)
	r.check()
	if got := r.woken(); len(got) != 0 || wakes(t, r) != 0 {
		t.Fatalf("woken %q and %d wakes recorded four minutes after the resume, want none", got, wakes(t, r))
	}
	r.at(15 * time.Minute)
	r.check()
	if got := r.woken(); !slices.Equal(got, []string{"a0", "a1", "o0"}) || wakes(t, r) != 1 {
		t.Fatalf("woken %q with %d wakes recorded, want the three running big cards, one wake recorded", got, wakes(t, r))
	}
	r.at(20 * time.Minute)
	r.check()
	r.restart()
	r.check()
	if got := r.woken(); len(got) != 3 || wakes(t, r) != 1 {
		t.Fatalf("woken %q with %d wakes after more passes and a restart, want none made again", got, wakes(t, r))
	}

	r2 := newRig(t, "sf/acme")
	r2.work("sf/acme", "a", "running", 2, "big")
	r2.frozen("sf/acme", "big", 5*time.Hour)
	r2.check()
	r2.at(10 * time.Minute)
	r2.resumed("sf/acme", "big")
	r2.w.Signal = nil
	r2.at(16 * time.Minute)
	r2.check()
	if wakes(t, r2) != 1 || len(r2.woken()) != 0 {
		t.Fatalf("a watcher with no Signal made %d wakes and woke %q, want one recorded and none woken", wakes(t, r2), r2.woken())
	}
}

// A read that fails while a resume's wake is due loses nothing: the pass reports it and the next pass
// wakes the cards and records the wake.
func TestAFailedReadOfTheFrozenCardsLosesNoWake(t *testing.T) {
	r := newRig(t, "sf/acme")
	r.work("sf/acme", "a", "running", 1, "big")
	r.frozen("sf/acme", "big", 5*time.Hour)
	r.check()
	r.at(10 * time.Minute)
	r.resumed("sf/acme", "big")
	r.at(16 * time.Minute)
	r.fail("ListFrozenCards", 1)
	if err := r.pass(); !errors.Is(err, errInjected) || !strings.Contains(err.Error(), "wake the big class's frozen cards") {
		t.Fatalf("the pass = %v, want the wake's failure", err)
	}
	r.check()
	if got := r.woken(); !slices.Equal(got, []string{"a0"}) || wakes(t, r) != 1 {
		t.Fatalf("woken %q with %d wakes, want the card woken once and the wake recorded", got, wakes(t, r))
	}
}

// A watcher built with no policy reader cannot tell which cards a class's hold freezes, so its pass
// refuses and moves nothing.
func TestAWatcherWithNoPolicyReaderRefusesItsPass(t *testing.T) {
	r := newRig(t, "sf/acme")
	r.frozen("sf/acme", "big", 5*time.Hour)
	r.w.Current = nil
	err := r.pass()
	if err == nil || !strings.Contains(err.Error(), "no policy reader") || len(r.freezeCards("waiting-human")) != 0 {
		t.Fatalf("the pass = %v with cards %+v, want the refusal and no card", err, r.freezeCards("waiting-human"))
	}
}

// A row naming no repository files nothing and stops no other repository's card; a waiting card of a
// repository that is no owner/name, when it is due to ask, makes the pass report it; and a freeze whose
// reset already passed files a card that counts down from zero.
func TestARowOfNoRepositoryStopsNoOtherAndAPastResetCountsFromZero(t *testing.T) {
	r := newRig(t, "sf/acme")
	r.frozen("noslash", "big", 5*time.Hour)
	r.frozen("sf/acme", "big", -time.Hour)
	if err := r.pass(); err != nil {
		t.Fatalf("the pass over a row of no repository = %v, want it kept for the others", err)
	}
	cards := r.freezeCards("waiting-human")
	if len(cards) != 1 || cards[0].Repository != "sf/acme" || !strings.Contains(cards[0].Objective, "(in 0h 00m)") {
		t.Fatalf("cards %+v, want sf/acme's one counting from zero", cards)
	}

	r2 := newRig(t, "sf/acme")
	start := stamp(r2.base.Add(-time.Hour))
	create(t, r2.s, kernel.Task{ID: "bad", Kind: "human", Status: "waiting-human", Source: factoryd.SourceFreezeCard, Repository: "noslash", IssueNumber: 1,
		Objective: "Model calls of the big class froze at the provider's limit\n\nClass: big\n\nThe class resets at " + stamp(r2.base.Add(5*time.Hour)) +
			" (in 5h 00m). 1 card of the class waits.\nThe freeze started at " + start + ".\n"})
	if err := r2.pass(); err == nil || !strings.Contains(err.Error(), "repository") {
		t.Fatalf("the pass over a card of no repository = %v, want the error that names it", err)
	}
}
