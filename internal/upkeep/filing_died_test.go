package upkeep_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// filingEvents are the card_created rows a filing of source writes: none for
// a card outside the work bound.
func filingEvents(source string) int {
	if plans.IsUnbound(kernel.Task{Source: source}) {
		return 0
	}
	return 1
}

// A routine's run that died between its card's issue and the card's row files
// the card on that issue when the run goes on, and a run that died after the
// row files none.
func TestARoutinesRunThatDiedInItsFilingFilesOneCard(t *testing.T) {
	w := newWorld(t, fixtureTree(t), nil)
	w.repo()
	repo := "sf/" + codeProject
	revive := factorydtest.DieBeforeRow(t, w.pg.PGStore, w.fj)
	if _, err := w.run(codeProject, "audit", "merges", at); err == nil {
		t.Fatal("the run ended well, want it dead in its filing")
	}
	factorydtest.WantStranded(t, w.pg.PGStore, w.fj, repo, kernel.SourceRoutine)
	revive()
	res, err := w.run(codeProject, "audit", "merges", at)
	card := factorydtest.WantOneFiling(t, w.pg.PGStore, w.fj, repo, kernel.SourceRoutine, 1)
	if err != nil || res.TaskID != card.ID || res.Issue != card.IssueNumber {
		t.Fatalf("the run %+v (%v), want card %s on #%d", res, err, card.ID, card.IssueNumber)
	}
	w.exec(`UPDATE routine_runs SET task_id = '', issue_number = 0, outcome = '' WHERE task_id = $1`, card.ID)
	if res, err := w.run(codeProject, "audit", "merges", at); err != nil || res.TaskID != card.ID {
		t.Fatalf("the run after a death past the row %+v (%v), want card %s again", res, err, card.ID)
	}
	factorydtest.WantOneFiling(t, w.pg.PGStore, w.fj, repo, kernel.SourceRoutine, 1)
}

// The same for the update card of a unit.
func TestAnUpdatesFilingThatDiedAfterItsIssueFilesNoSecondOne(t *testing.T) {
	b := newBumpRig(t, bumpUpdated{units: []upkeep.Move{bumpGoMove}})
	revive := factorydtest.DieBeforeRow(t, b.store.PGStore, b.fj)
	if _, err := b.run(); err == nil {
		t.Fatal("the run ended well, want it dead in its filing")
	}
	factorydtest.WantStranded(t, b.store.PGStore, b.fj, bumpRepo, kernel.SourceBump)
	revive()
	if _, err := b.run(); err != nil {
		t.Fatal(err)
	}
	factorydtest.WantOneFiling(t, b.store.PGStore, b.fj, bumpRepo, kernel.SourceBump, filingEvents(kernel.SourceBump))
}

// The same for a canary card.
func TestACanaryThatDiedAfterItsIssueFilesNoSecondOne(t *testing.T) {
	r, pass := canaryRig(t, "sf-1-talos-1.13.4", "sf-1")
	revive := factorydtest.DieBeforeRow(t, r.pg.PGStore, r.fj)
	if err := r.runner.CanaryPass(t.Context()); err == nil {
		t.Fatal("the pass ended well, want it dead in its filing")
	}
	factorydtest.WantStranded(t, r.pg.PGStore, r.fj, canaryRepo, kernel.SourceCanary)
	revive()
	pass()
	pass()
	factorydtest.WantOneFiling(t, r.pg.PGStore, r.fj, canaryRepo, kernel.SourceCanary, filingEvents(kernel.SourceCanary))
}

// The same for the card that removes an unused image, filed again at the next
// day's check.
func TestAnImagesRemovalThatDiedAfterItsIssueFilesNoSecondOne(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerBothImages, Edit: imagerBothPinned}, func(r *imagerRig) {
		imagerBothRows(r, 60, 60)
		revive := factorydtest.DieBeforeRow(r.T, r.Store.PGStore, r.Forge)
		r.Pass()
		factorydtest.WantStranded(r.T, r.Store.PGStore, r.Forge, imagerDemoRepo, kernel.SourceImageRemoval)
		revive()
		imagerAt(r, 25*time.Hour)
		r.Pass()
		events := filingEvents(kernel.SourceImageRemoval)
		if r.Imager.Timeline == nil {
			events = 0
		}
		factorydtest.WantOneFiling(r.T, r.Store.PGStore, r.Forge, imagerDemoRepo, kernel.SourceImageRemoval, events)
	})
}

// FilingID gives a fact's filing one id while its card is missing or lives,
// and the next once that card has ended; other facts get other ids.
func TestFilingIDFollowsTheCardOfItsFact(t *testing.T) {
	w := newWorld(t, fixtureTree(t), nil)
	id := func(parts ...string) string {
		t.Helper()
		got, err := factoryd.FilingID(t.Context(), w.pg, parts...)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	first := id("roll", "sf/a", "c1")
	if id("roll", "sf/a", "c1") != first || id("roll", "sf/a", "c2") == first || id("roll", "sf/ac1") == first {
		t.Fatal("the id of a fact changes, or two facts share one")
	}
	if err := w.pg.CreateTask(t.Context(), kernel.Task{ID: first, Kind: "agent", Status: "queued", Track: policy.TrackDirect, Repository: "sf/a", Objective: "o", BudgetEUR: 1}); err != nil {
		t.Fatal(err)
	}
	if got := id("roll", "sf/a", "c1"); got != first {
		t.Errorf("with its card open the fact's id is %s, want %s", got, first)
	}
	w.exec(`UPDATE tasks SET status = 'failed', finished_at = now() WHERE id = $1`, first)
	if got := id("roll", "sf/a", "c1"); got == first {
		t.Error("with its card failed the fact keeps the failed card's id")
	}
}

// A routine's run that files a human card and died before it noted that card
// answers the same card when it goes on, with one card_created row.
func TestARoutinesHumanCardIsFiledOnceByARunThatDied(t *testing.T) {
	w := newWorld(t, bumpAsHuman(t), nil)
	w.repo()
	first, err := w.run(codeProject, "weekly-bump", "", at)
	if err != nil || first.TaskID == "" {
		t.Fatalf("the run %+v (%v), want a card", first, err)
	}
	w.exec(`UPDATE routine_runs SET task_id = '', issue_number = 0, outcome = '' WHERE task_id = $1`, first.TaskID)
	again, err := w.run(codeProject, "weekly-bump", "", at)
	if err != nil || again.TaskID != first.TaskID || w.oneCard().Kind != "human" {
		t.Fatalf("the run after a death %+v (%v), want card %s alone", again, err, first.TaskID)
	}
	var rows int
	if err := w.pg.DB().QueryRowContext(t.Context(), `SELECT count(*) FROM events WHERE kind = $1`, kernel.EventCardCreated).Scan(&rows); err != nil || rows != 1 {
		t.Errorf("%d card_created rows (%v), want one", rows, err)
	}
}
