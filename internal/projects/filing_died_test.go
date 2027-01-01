package projects_test

import (
	"kernel"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
)

// The card of a pull request the factory opened, whose filing died between its
// issue and its row, is filed on that issue by the next pass.
func TestAPullRequestsCardThatDiedAfterItsIssueFilesNoSecondOne(t *testing.T) {
	r := newTemplateCardRig(t, templateStage15Main())
	r.reg.Timeline.Store, r.reg.Timeline.Events = r.pg, r.pg
	revive := factorydtest.DieBeforeRow(t, r.pg.PGStore, r.fj)
	_, _ = r.reg.TemplateUpdates(t.Context())
	factorydtest.WantStranded(t, r.pg.PGStore, r.fj, templateRepo, kernel.SourceTemplateUpdate)
	revive()
	for range 2 {
		if _, err := r.reg.TemplateUpdates(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	// a factory pull request's card runs outside the work bound, which
	// records no card_created
	if card := factorydtest.WantOneFiling(t, r.pg.PGStore, r.fj, templateRepo, kernel.SourceTemplateUpdate, 0); card.PRNumber != 1 {
		t.Errorf("the card is on pull request #%d, want #1", card.PRNumber)
	}
}
