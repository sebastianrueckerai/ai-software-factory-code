package freeze_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// oneHumanCard runs pass, which files the human card of source on repo, dead
// between the card's issue and its row, again alive, and once more after the
// loss of the card's card_created row: one card, one issue and one row.
func oneHumanCard(t *testing.T, s *factoryd.PGStore, f *forgetest.Forgejo, repo, source string, pass func() error) {
	t.Helper()
	revive := factorydtest.DieBeforeRow(t, s, f)
	_ = pass()
	factorydtest.WantStranded(t, s, f, repo, source)
	revive()
	again := func() {
		t.Helper()
		if err := pass(); err != nil {
			t.Fatal(err)
		}
		factorydtest.WantOneFiling(t, s, f, repo, source, 1)
	}
	again()
	exec(t, s, `DELETE FROM events WHERE kind = $1`, kernel.EventCardCreated)
	again()
	again()
}

func TestAMonthCapCardWhoseFilingDiedIsFiledOnce(t *testing.T) {
	r := newMonthRig(t, 10)
	r.spend(10, r.start)
	oneHumanCard(t, r.s, r.f, capRepo, kernel.SourceMonthCap, func() error {
		// the filing may have died before the alert got its card
		exec(t, r.s, `UPDATE alerts SET task_id = NULL`)
		return r.check()
	})
}

func TestAChatBudgetCardWhoseFilingDiedIsFiledOnce(t *testing.T) {
	c := newChatBudget(t)
	chat := c.chat(t, 50, 49.96)
	oneHumanCard(t, c.s, c.f, "sf/linkshort", kernel.SourceChatBudget, func() error { return c.cards.File(context.Background(), c.p, chat) })
}

func TestAnOutageCardWhoseFilingDiedIsFiledOnce(t *testing.T) {
	o := newOutage(t)
	o.now = o.wait("status 429: rate limited", o.ask("t-1", 12)).Add(17 * time.Minute)
	oneHumanCard(t, o.s, o.f, "sf/acme", kernel.SourceProviderOutage, func() error { return o.cards.Check(context.Background()) })
}

// The freeze's watcher starts anew before each pass, as after a death.
func TestAFreezeCardWhoseFilingDiedIsFiledOnce(t *testing.T) {
	r := newRig(t, "sf/acme")
	r.work("sf/acme", "t-held", "running", 1, "big")
	r.frozen("sf/acme", "big", 2*time.Hour)
	oneHumanCard(t, r.s, r.f, "sf/acme", kernel.SourceFreezeCard, func() error {
		r.restart()
		return r.w.Check(context.Background())
	})
}
