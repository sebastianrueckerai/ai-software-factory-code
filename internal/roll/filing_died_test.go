package roll_test

import (
	"kernel"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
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
