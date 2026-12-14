package acceptance

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
)

// accEconCard inserts a card already merged on its own issue: finished
// when created, its budget deliberately unlike its spend, the spend booked
// as the model rows of the phases models names and the final settlement
// that brings the card's life to final. Its merge and reading are recorded
// at at.
func accEconCard(t *testing.T, s *factoryd.PGStore, db *sql.DB, id string, lines int, budget float64, models []float64, final float64, issue int64, at time.Time) {
	t.Helper()
	task := kernel.Task{ID: id, Status: "merged", Objective: "the divide panels' fixture",
		Repository: "sf/code", Kind: "agent", Source: "api", Track: "direct", BudgetEUR: budget,
		IssueNumber: issue, SHA: "h" + id, CreatedAt: at}
	if err := s.CreateTask(context.Background(), task); err != nil {
		t.Fatal(err)
	}
	for i, eur := range models {
		if _, err := db.Exec(`INSERT INTO ledger (task_id, kind, ref, eur) VALUES ($1, 'model', $2, $3)`,
			id, fmt.Sprintf("phase-%d", i), eur); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.SettleSpendFinal(context.Background(), id, final); err != nil {
		t.Fatal(err)
	}
	accReading(t, s, id, "sf/code", "h"+id, 500, lines, 0, issue, at)
	accMerged(t, s, id, "sf/code", at)
}

// Panels 4 and 5: the window's actual euros over its merged changed lines, and the
// fixed euros per card as the intercept of its fit. Budgets unlike spends and phased
// bookings defeat a budget-based or one-phase reading. Odd cards stay out.
func TestDivideConquerEconomics(t *testing.T) {
	t.Run("fake", func(t *testing.T) {
		rig := newDivideRig(t, &accFigures{report: accPanelsReport()})
		body := rig.page()
		holds(t, body, []string{
			"0.0200 EUR",
			"2.00",
			"4 cards",
			"TestDivideConquerEconomics in acceptance",
		}, nil)
		if n := strings.Count(body, "TestDivideConquerEconomics in acceptance"); n != 2 {
			t.Errorf("proof label prints %d times, want 2", n)
		}
	})

	t.Run("store", func(t *testing.T) {
		s, db := divideStore(t)
		// five cards, 22 EUR over 1100 merged changed lines is 0.0200 EUR.
		// The fit over (lines, euros) (100, 3) (300, 5) (200, 5) (400, 7)
		// (100, 2): means 220 and 4.4, slope 960/68000, intercept
		// 4.4 - 220*960/68000 = 22/17 = 1.29
		accEconCard(t, s, db, "t-econ-1", 100, 9, []float64{1}, 3, 401, accDay(3))
		accEconCard(t, s, db, "t-econ-2", 300, 8, []float64{2, 1}, 5, 402, accDay(3))
		accEconCard(t, s, db, "t-econ-3", 200, 7, nil, 5, 403, accDay(4))
		accEconCard(t, s, db, "t-econ-4", 400, 6, []float64{3}, 7, 404, accDay(4))
		accEconCard(t, s, db, "t-econ-l", 100, 9, nil, 2, 405, accDay(5))
		// the window before: one card, 1 EUR over 100 lines
		accEconCard(t, s, db, "t-econ-p", 100, 9, nil, 1, 406, accDay(-5))
		// a second merge row of e1 fans no card out
		accMerged(t, s, "t-econ-1", "sf/code", accDay(3).Add(2*time.Hour))
		// an unmerged card with spend and a reading, and another
		// repository's merged card, belong to no cohort of this window
		if err := s.CreateTask(context.Background(), kernel.Task{ID: "t-econ-x", Status: "in-review", Objective: "the divide panels' fixture",
			Repository: "sf/code", Kind: "agent", Source: "api", Track: "direct", BudgetEUR: 4, IssueNumber: 407, SHA: "hx"}); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO ledger (task_id, kind, ref, eur) VALUES ('t-econ-x', 'model', 'phase-0', 4)`); err != nil {
			t.Fatal(err)
		}
		accReading(t, s, "t-econ-x", "sf/code", "hx", 300, 500, 0, 407, accDay(6))
		accCard(t, s, "t-econ-o", "sf/other", "ho", 408)
		if _, err := db.Exec(`INSERT INTO ledger (task_id, kind, ref, eur) VALUES ('t-econ-o', 'model', 'phase-0', 6)`); err != nil {
			t.Fatal(err)
		}
		accReading(t, s, "t-econ-o", "sf/other", "ho", 600, 400, 0, 408, accDay(6))
		accMerged(t, s, "t-econ-o", "sf/other", accDay(6))
		// a merged card whose spend no row books is unknown, never free;
		// one with no reading kept no diff statistics
		accCard(t, s, "t-econ-nc", "sf/code", "hnc", 409)
		accReading(t, s, "t-econ-nc", "sf/code", "hnc", 300, 90, 10, 409, accDay(8))
		accMerged(t, s, "t-econ-nc", "sf/code", accDay(8))
		accCard(t, s, "t-econ-nl", "sf/code", "hnl", 410)
		if _, err := db.Exec(`INSERT INTO ledger (task_id, kind, ref, eur) VALUES ('t-econ-nl', 'model', 'phase-0', 5)`); err != nil {
			t.Fatal(err)
		}
		accMerged(t, s, "t-econ-nl", "sf/code", accDay(9))

		rig := newDivideRig(t, s)
		dc := rig.report()
		same(t, "eur_per_merged_line", dc.EurPerMergedLine, accFig(0.02, 0.01, [7]float64{0, 0, 0, 0, 0.01, 0.02, 0}))
		if fit := dc.FixedEurPerCard; !fit.Available || fit.Cards != 5 || math.Abs(fit.EUR-22.0/17) > 1e-9 {
			t.Errorf("fixed_eur_per_card = %+v, want 22/17 over 5 cards", fit)
		}
		same(t, "economics_coverage", dc.EconomicsCoverage, metrics.EconomicsCoverage{Cards: 7, MissingCost: 1, MissingLines: 1})
		body := rig.page()
		holds(t, panel(t, body, "EUR per merged line"), []string{"0.0200 EUR", "7 cards · 1 missing cost · 1 missing lines",
			"TestDivideConquerEconomics in acceptance"}, []string{"0.0182 EUR", "0.0354 EUR"})
		holds(t, panel(t, body, "fixed EUR per card"), []string{"1.29", "TestDivideConquerEconomics in acceptance"}, []string{"unavailable"})

		// a window of two cards that both changed no line: no denominator
		// (an em dash, never zero euros per line), and no variance in
		// their lines, so the fit is unavailable
		accEconCard(t, s, db, "t-econ-z1", 0, 5, nil, 4, 411, accDay(22))
		accEconCard(t, s, db, "t-econ-z2", 0, 5, nil, 6, 412, accDay(23))
		zero := rig.reportAt(accSpan(accDay(21), accDay(27))).DivideConquer
		same(t, "zero-line eur_per_merged_line has", zero.EurPerMergedLine.Has, false)
		same(t, "zero-line fits", zero.FixedEurPerCard, metrics.Intercept{Cards: 2})
		page := rig.pageQuery(accSpan(accDay(21), accDay(27)))
		holds(t, panel(t, page, "EUR per merged line"), []string{">—<", "2 cards"}, []string{"0.0000 EUR"})
		holds(t, panel(t, page, "fixed EUR per card"), []string{"unavailable"}, []string{"0.00"})
		// a window with no merged card at all
		empty := rig.pageQuery(accSpan(accDay(100), accDay(106)))
		holds(t, panel(t, empty, "EUR per merged line"), []string{">—<", "0 cards"}, nil)
		holds(t, panel(t, empty, "fixed EUR per card"), []string{"unavailable"}, nil)
	})
}

// Panel 6: the window's applied cuts, and the groups they left that the window's own end
// saw closed. A group closed after the window's end does not count, so the answer stays
// 2 / 1 after the late closure lands.
func TestDivideConquerCuts(t *testing.T) {
	t.Run("fake", func(t *testing.T) {
		rig := newDivideRig(t, &accFigures{report: accPanelsReport()})
		holds(t, rig.page(), []string{
			">2 / 1<",
			"TestDivideConquerCuts in acceptance",
		}, nil)
	})

	t.Run("store", func(t *testing.T) {
		s, _ := divideStore(t)
		cut := func(plan, card string, issue int64, at time.Time) int64 {
			return accRecord(t, s, metrics.CutFact{Plan: plan, Card: card, Issue: issue,
				Group: plan, Revision: 2, Into: []int64{71, 72}, Session: 5, Spent: 1.5}.Event("sf/code", issue), at)
		}
		group := func(plan, card string, planIssue, issue int64) {
			accPlan(t, s, plan, "sf/code", planIssue)
			accPlanChild(t, s, card, plan, "sf/code", issue)
		}
		group("t-cut-a", "a1", 51, 61)
		group("t-cut-b", "b1", 52, 62)
		group("t-cut-c", "c1", 53, 63)
		group("t-cut-d", "d1", 54, 64)
		group("t-cut-p", "p1", 55, 65)
		cut("t-cut-a", "a1", 61, accDay(1))
		// the retried cut answers id 0: one card, one cut
		if id := cut("t-cut-a", "a1", 61, accDay(2)); id != 0 {
			t.Errorf("retried cut answered id %d, want 0", id)
		}
		cut("t-cut-b", "b1", 62, accDay(3))
		cut("t-cut-p", "p1", 65, accDay(-1))
		// c1's cut is only asked for: the console's replan request, no cut
		accRecord(t, s, kernel.Event{Repository: "sf/code", TaskID: "c1", IssueNumber: 63, Kind: "card_replanned",
			Actor: "sebastian", Via: kernel.ViaButton, Detail: map[string]any{"verdict": "cut"}}, accDay(4))
		// another repository's cut and closed group
		accPlan(t, s, "t-cut-o", "sf/other", 56)
		accPlanChild(t, s, "o1", "t-cut-o", "sf/other", 66)
		accRecord(t, s, metrics.CutFact{Plan: "t-cut-o", Card: "o1", Issue: 66, Group: "t-cut-o", Revision: 2}.Event("sf/other", 66), accDay(2))
		accClosed(t, s, "t-cut-o", "sf/other", accDay(3))
		// a: closed in the window, twice; c and d: closed, never cut; p:
		// closed inside the window before
		accClosed(t, s, "t-cut-a", "sf/code", accDay(5))
		accClosed(t, s, "t-cut-a", "sf/code", accDay(6))
		accClosed(t, s, "t-cut-c", "sf/code", accDay(4))
		accClosed(t, s, "t-cut-d", "sf/code", accDay(4))
		accClosed(t, s, "t-cut-p", "sf/code", accDay(-1).Add(2*time.Hour))

		rig := newDivideRig(t, s)
		want := func(dc metrics.DivideConquer) {
			t.Helper()
			same(t, "cuts", dc.Cuts, accFig(2, 1, [7]float64{0, 0, 0, 0, 1, 2, 0}))
			same(t, "cut_groups_closed", dc.CutGroupsClosed, accFig(1, 1, [7]float64{0, 0, 0, 0, 1, 1, 0}))
			holds(t, panel(t, rig.page(), "cuts / closed cut groups"), []string{">2 / 1<", "TestDivideConquerCuts in acceptance"}, nil)
		}
		want(rig.report())
		// b closes after the window ended: the window's answer stays, as
		// of its own end
		accClosed(t, s, "t-cut-b", "sf/code", accDay(15))
		want(rig.report())
	})
}

// Panel 7: the mean hours a group stayed open from its first child merge to its first
// closure in the window. A duplicate merge and a repeated closure inflate nothing, and
// open groups and groups no merge covers are counted apart.
func TestDivideConquerGroupHours(t *testing.T) {
	t.Run("fake", func(t *testing.T) {
		rig := newDivideRig(t, &accFigures{report: accPanelsReport()})
		holds(t, rig.page(), []string{
			">6.0 hours<",
			"cohort 2",
			"TestDivideConquerGroupHours in acceptance",
		}, nil)
	})

	t.Run("store", func(t *testing.T) {
		s, _ := divideStore(t)
		group := func(plan, repository string, issue int64) {
			accPlan(t, s, plan, repository, issue)
			accPlanChild(t, s, plan+"-c", plan, repository, issue+100)
		}
		// g1 opens two hours before the window and closes two hours into
		// it: 4 hours, the half before the window kept; its child merged
		// twice and a second child merged later
		group("t-group-1", "sf/code", 51)
		accMerged(t, s, "t-group-1-c", "sf/code", accDay(0).Add(-2*time.Hour))
		accMerged(t, s, "t-group-1-c", "sf/code", accDay(0).Add(-time.Hour))
		accPlanChild(t, s, "t-group-1-d", "t-group-1", "sf/code", 161)
		accMerged(t, s, "t-group-1-d", "sf/code", accDay(1))
		accClosed(t, s, "t-group-1", "sf/code", accDay(0).Add(2*time.Hour))
		// g2: 8 hours, its closure recorded again a day later
		group("t-group-2", "sf/code", 52)
		accMerged(t, s, "t-group-2-c", "sf/code", accDay(3))
		accClosed(t, s, "t-group-2", "sf/code", accDay(3).Add(8*time.Hour))
		accClosed(t, s, "t-group-2", "sf/code", accDay(4))
		// g3 is open at the report; g4 closed in the window and no child
		// of it ever merged; g5 is another repository's
		group("t-group-3", "sf/code", 53)
		accMerged(t, s, "t-group-3-c", "sf/code", accDay(5))
		accPlan(t, s, "t-group-4", "sf/code", 54)
		accClosed(t, s, "t-group-4", "sf/code", accDay(6))
		group("t-group-5", "sf/other", 55)
		accMerged(t, s, "t-group-5-c", "sf/other", accDay(1))
		accClosed(t, s, "t-group-5", "sf/other", accDay(2))
		// g6 ran 2 hours in the window before
		group("t-group-6", "sf/code", 56)
		accMerged(t, s, "t-group-6-c", "sf/code", accDay(-9))
		accClosed(t, s, "t-group-6", "sf/code", accDay(-9).Add(2*time.Hour))

		rig := newDivideRig(t, s)
		dc := rig.report()
		// the mean of 4 and 8 hours is 6: 21600000 milliseconds
		same(t, "group_open_milliseconds", dc.GroupOpenMillis, accFig(21.6e6, 7.2e6, [7]float64{0, 0, 0, 7.2e6, 0, 21.6e6, 0}))
		same(t, "group_open_hours", dc.GroupOpenHours, accFig(6, 2, [7]float64{0, 0, 0, 2, 0, 6, 0}))
		same(t, "group_hours_coverage", dc.GroupHoursCoverage, metrics.GroupHoursCoverage{Groups: 2, MissingStart: 1, Open: 1})
		holds(t, panel(t, rig.page(), "group open hours"), []string{
			">6.0 hours<",
			"cohort 2 · open 1 · missing start 1",
			"TestDivideConquerGroupHours in acceptance",
		}, nil)
	})
}

// Panel 8: the milliseconds production waited on hold, the holds' union inside the window.
// Doubled, overlapping, foreign and unusable rows inflate nothing, and a hold still open
// is clipped to the sooner of the report's as-of and the window's end.
func TestDivideConquerProductionHold(t *testing.T) {
	t.Run("fake", func(t *testing.T) {
		rig := newDivideRig(t, &accFigures{report: accPanelsReport()})
		holds(t, rig.page(), []string{
			">3.75 hours<",
			"ended 2",
			"TestDivideConquerProductionHold in acceptance",
		}, nil)
	})

	t.Run("store", func(t *testing.T) {
		s, db := divideStore(t)
		hold := func(repository string, since, until time.Time, roundedHours float64) {
			accRecord(t, s, metrics.HoldIntervalFact{Repository: repository,
				HeldSince: since, How: "closed", Hours: roundedHours}.Event(), until)
		}
		// [d1, d1+1.5h); the same hold once more, written before the
		// identity contract; [d3, d3+2h) and [d3+1h, d3+2.25h), which
		// overlap: the union is 1.5 + 2.25 = 3.75 hours, 13500000
		// milliseconds, whatever the rows' hours say
		hold("sf/code", accDay(1), accDay(1).Add(90*time.Minute), 1)
		accRecord(t, s, kernel.Event{Repository: "sf/code", Kind: kernel.EventProductionReleased,
			Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd,
			Detail: map[string]any{"how": "closed", "held_since": accDay(1).Format(time.RFC3339), "hours": 1.5}},
			accDay(1).Add(90*time.Minute))
		hold("sf/code", accDay(3), accDay(3).Add(2*time.Hour), 9)
		hold("sf/code", accDay(3).Add(time.Hour), accDay(3).Add(135*time.Minute), 9)
		// a day that ended at the window's first instant: all of it the
		// previous window's
		hold("sf/code", accDay(-1), accDay(0), 1)
		hold("sf/other", accDay(6), accDay(6).Add(5*time.Hour), 5)
		accRecord(t, s, kernel.Event{Repository: "sf/code", Kind: kernel.EventProductionReleased,
			Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd,
			Detail: map[string]any{"how": "closed", "held_since": "not a time", "hours": 7}}, accDay(7))

		rig := newDivideRig(t, s)
		dc := rig.report()
		same(t, "hold_wait_milliseconds", dc.HoldWaitMillis, accFig(13.5e6, 86.4e6, [7]float64{0, 0, 0, 0, 86.4e6, 13.5e6, 0}))
		same(t, "hold_wait_hours", dc.HoldWaitHours, accFig(3.75, 24, [7]float64{0, 0, 0, 0, 24, 3.75, 0}))
		same(t, "hold_wait_coverage", dc.HoldWaitCoverage, metrics.HoldWaitCoverage{Ended: 4, Missing: 1})
		holds(t, panel(t, rig.page(), "production hold hours"), []string{
			">3.75 hours<",
			"ended 4 · missing 1",
			"TestDivideConquerProductionHold in acceptance",
		}, nil)

		// a hold the releases clock still holds, since day 10: in the one
		// day of it, the day's 24 hours, not the weeks the clock has run
		open := accDay(10)
		if _, err := db.Exec(`INSERT INTO releases (repository, held_since) VALUES ('sf/code', $1)`, open); err != nil {
			t.Fatal(err)
		}
		oneDay := rig.reportAt(accSpan(open, open)).DivideConquer
		same(t, "one-day hold_wait_milliseconds", oneDay.HoldWaitMillis.Value, 86.4e6)
		same(t, "one-day coverage", oneDay.HoldWaitCoverage, metrics.HoldWaitCoverage{Ended: 4, Open: 1, Missing: 1})
		holds(t, panel(t, rig.pageQuery(accSpan(open, open)), "production hold hours"), []string{">24.0 hours<", "ended 4 · open 1 · missing 1"}, nil)

		// a window that ends after the report is taken: the open hold ends
		// at the report's own as-of, not at the window's end tomorrow
		tomorrow := time.Now().UTC().AddDate(0, 0, 1).Truncate(24 * time.Hour)
		before := time.Now()
		got := rig.reportAt(accSpan(open, tomorrow)).DivideConquer.HoldWaitMillis.Value
		after := time.Now()
		lo, hi := float64(before.Sub(open).Milliseconds())-1, float64(after.Sub(open).Milliseconds())+1
		if got < lo || got > hi {
			t.Errorf("open hold waited %v ms, want the report's as-of, between %v and %v", got, lo, hi)
		}
		if end := float64(tomorrow.AddDate(0, 0, 1).Sub(open).Milliseconds()); got >= end {
			t.Errorf("open hold waited %v ms, not clipped to the report's as-of before the window's end %v", got, end)
		}
	})
}
