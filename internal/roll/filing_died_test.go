package roll_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A roll's filing that died between its issue and its row is followed by one
// that takes that issue: one issue, one card, one roll request.
func TestARollThatDiedAfterItsIssueFilesNoSecondOne(t *testing.T) {
	w := newRtWorld(t)
	sha := w.push("Keys are no longer blocked", map[string]string{"main.go": "package main // v2\n"}, "success", true)
	w.publishCommit(sha, w.pins.with(1, "att-1", "factory-gateway"))
	revive := factorydtest.DieBeforeRow(t, w.store.PGStore, w.f)
	w.polls(1)
	factorydtest.WantStranded(t, w.store.PGStore, w.f, rtCode, kernel.SourceRoll)
	revive()
	w.polls(2)
	// a roll runs outside the work bound, which records no card_created
	card := factorydtest.WantOneFiling(t, w.store.PGStore, w.f, rtCode, kernel.SourceRoll, 0)
	if card.SHA != sha || len(w.rolls()) != 1 {
		t.Errorf("the card rolls %s, %d requests; want %s and one", card.SHA, len(w.rolls()), sha)
	}
}

// The same for the card that does the work of a reverted card again.
func TestARefileThatDiedAfterItsIssueFilesNoSecondOne(t *testing.T) {
	r, _ := refileRig(t, nil)
	revive := factorydtest.DieBeforeRow(t, r.s, r.f)
	_ = r.pass.Run(t.Context())
	if got := factorydtest.StrandedIssues(r.f, grRepo); len(got) != 1 {
		t.Fatalf("%d issues after the dead filing, want its one", len(got))
	}
	revive()
	r.run()
	r.run()
	if _, err := r.s.DB().ExecContext(t.Context(), `DELETE FROM tasks WHERE id = 't-orig'`); err != nil {
		t.Fatal(err)
	}
	factorydtest.WantOneFiling(t, r.s, r.f, grRepo, kernel.SourceWebhook, 1)
}

// A red main card whose row stands while the pause still names the card before
// it, as after a death between the two, is the card the next poll names.
func TestARedMainCardThatDiedBeforeThePauseNamesItIsFiledOnce(t *testing.T) {
	w := mfNewWorld(t)
	bad := w.Commit("bad")
	red := w.Run("failure", bad, mfJob("check", "failure", 1, "boom"))
	fix := w.Card(kernel.Task{Source: kernel.SourceMainFix, Status: "failed"})
	since := time.Now().Add(-time.Hour)
	w.PauseOf(red, bad, since, fix.ID, "")
	w.Polls(1)
	first, _ := w.Pause()
	w.PauseOf(red, bad, since, fix.ID, "")
	w.Polls(1)
	again, _ := w.Pause()
	var cards int
	if err := w.S.DB().QueryRowContext(t.Context(), `SELECT count(*) FROM tasks WHERE source = $1`, kernel.SourceStillRed).Scan(&cards); err != nil {
		t.Fatal(err)
	}
	if cards != 1 || first.FixTask == fix.ID || again.FixTask != first.FixTask {
		t.Errorf("%d red main cards, the pause names %s and then %s; want one card, named twice", cards, first.FixTask, again.FixTask)
	}
}
