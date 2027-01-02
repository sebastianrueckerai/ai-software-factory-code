package projects_test

import (
	"errors"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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

// A refused commit whose card stands while its alert names none, as after a
// death between the two, gets no second card.
func TestARefusedCommitWhoseAlertLostItsCardFilesNoSecondOne(t *testing.T) {
	rig := newPolicyRig(t)
	alarm := policyAlarm(rig)
	raise := func() kernel.Task {
		t.Helper()
		if err := alarm.Raise(t.Context(), "c9c9c9c9c9c9c9c9", errors.New("refused"), policy.Version{ID: 12, Commit: "c8"}, true); err != nil {
			t.Fatal(err)
		}
		return policyConfigCard(t, rig)
	}
	first := raise()
	if _, err := rig.store.DB().ExecContext(t.Context(), `UPDATE alerts SET task_id = NULL`); err != nil {
		t.Fatal(err)
	}
	if again := raise(); again.ID != first.ID {
		t.Errorf("the second raise's card is %s, want %s", again.ID, first.ID)
	}
}
