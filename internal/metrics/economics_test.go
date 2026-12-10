package metrics_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

type lifeSpend struct {
	day string
	eur float64
}

// gateReading records one merge-gate reading of head with its counted lines.
func gateReading(t *testing.T, s *factoryd.PGStore, repo, task, head string, ins, del int, at time.Time) {
	t.Helper()
	f := factoryd.GateHeadFact{Task: task, Head: head, Gate: factoryd.GateMerge, Decision: "auto", Bound: 300, PolicyVersion: 7, Files: 9, Insertions: ins, Deletions: del}
	e := f.Event(repo, 1)
	e.At = at
	if _, err := s.Record(context.Background(), e); err != nil {
		t.Fatal(err)
	}
}

// mergedCard is one card of the economics cohort: merged at each instant of
// merges (the first opens its span), its final head read at the last merge
// (no head: no reading), its lifetime ledger rows spend.
func mergedCard(t *testing.T, s *factoryd.PGStore, repo, id, head string, ins, del int, merges []time.Time, spend ...lifeSpend) {
	t.Helper()
	put(t, s, card{id: id, repo: repo, status: "merged", sha: head, created: merges[0], finished: merges[0]})
	for _, at := range merges {
		merged(t, s, repo, id, at)
	}
	if head != "" {
		gateReading(t, s, repo, id, head, ins, del, merges[len(merges)-1])
	}
	for _, row := range spend {
		ledgerRow(t, s, id, row.day, "model", "big", row.eur)
	}
}

func at(m, d, h int) []time.Time { return []time.Time{utc(m, d, h, 0)} }

// EUR per merged line is the cohort's euros over its merged lines; the fixed
// euros per card is the least-squares intercept of euros on lines.
func TestEconomicsFitsEurosOnMergedLines(t *testing.T) {
	s := freshStore(t)
	for _, c := range []struct {
		id       string
		ins, del int
		eur      float64
	}{{"e1", 80, 20, 3}, {"e2", 240, 60, 5}, {"e3", 150, 50, 5}, {"e4", 300, 100, 7}} {
		mergedCard(t, s, "sf/econ", c.id, c.id, c.ins, c.del, at(10, 5, 10), lifeSpend{"2026-10-05", c.eur})
	}
	r := reportOf(t, s, "sf/econ")
	// 20 EUR over 1000 merged lines, all in the last bucket
	wantFigure(t, "eur per merged line", r.DivideConquer.EurPerMergedLine, factoryd.Figure{Value: 0.02, Has: true, Weeks: [7]float64{0, 0, 0, 0, 0, 0, 0.02}})
	// (100,3) (300,5) (200,5) (400,7): means x 250, y 5, Sxy 600, Sxx 50000, slope 0.012, intercept 5 - 0.012 * 250 = 2
	if fit := r.DivideConquer.FixedEurPerCard; !fit.Available || fit.Cards != 4 || !near(fit.EUR, 2) {
		t.Fatalf("fixed eur per card = %+v, want the intercept 2.00 over 4 cards", fit)
	}
	if cov := r.DivideConquer.EconomicsCoverage; cov != (factoryd.EconomicsCoverage{Cards: 4}) {
		t.Fatalf("coverage = %+v, want the four cards and no hole", cov)
	}
}

// Two cards of one line count fit nothing, though the euro per line answers.
func TestEconomicsWithoutVarianceFitsNothing(t *testing.T) {
	s := freshStore(t)
	mergedCard(t, s, "sf/novar", "v1", "v1", 200, 0, at(10, 6, 10), lifeSpend{"2026-10-06", 5})
	mergedCard(t, s, "sf/novar", "v2", "v2", 200, 0, at(10, 6, 11), lifeSpend{"2026-10-06", 9})
	r := reportOf(t, s, "sf/novar")
	if f := r.DivideConquer.EurPerMergedLine; !f.Has || !near(f.Value, 0.035) {
		t.Fatalf("line = %+v, want 14 EUR over 400 lines", f)
	}
	if fit := r.DivideConquer.FixedEurPerCard; fit != (factoryd.Intercept{Cards: 2}) {
		t.Fatalf("fit = %+v, want unavailable over its 2 cards", fit)
	}
}

// Zero merged lines make the euro per line undefined, never infinite or zero.
func TestEconomicsWithZeroMergedLinesIsUndefined(t *testing.T) {
	s := freshStore(t)
	mergedCard(t, s, "sf/zero", "z1", "z1", 0, 0, at(10, 6, 10), lifeSpend{"2026-10-06", 2})
	mergedCard(t, s, "sf/zero", "z2", "z2", 0, 0, at(10, 6, 11), lifeSpend{"2026-10-06", 4})
	r := reportOf(t, s, "sf/zero")
	if f := r.DivideConquer.EurPerMergedLine; f.Has || f.Value != 0 || f.PrevHas {
		t.Fatalf("line = %+v, want undefined", f)
	}
	if fit := r.DivideConquer.FixedEurPerCard; fit != (factoryd.Intercept{Cards: 2}) {
		t.Fatalf("fit = %+v, want unavailable over 2 cards", fit)
	}
}

// A card the ledger holds no row for is unknown cost, named in the coverage.
// A card with no reading is unknown lines. The measured cards answer.
func TestEconomicsNamesEveryHole(t *testing.T) {
	s := freshStore(t)
	mergedCard(t, s, "sf/holes", "n1", "n1", 100, 0, at(10, 6, 10))
	r := reportOf(t, s, "sf/holes")
	if f := r.DivideConquer.EurPerMergedLine; f.Has || f.Value != 0 {
		t.Fatalf("missing-cost line = %+v, want undefined, not a zero cost", f)
	}
	if cov := r.DivideConquer.EconomicsCoverage; cov != (factoryd.EconomicsCoverage{Cards: 1, MissingCost: 1}) {
		t.Fatalf("coverage = %+v, want the costless card named", cov)
	}
	if fit := r.DivideConquer.FixedEurPerCard; fit != (factoryd.Intercept{}) {
		t.Fatalf("fit = %+v, want none", fit)
	}
	mergedCard(t, s, "sf/holes", "n2", "", 0, 0, at(10, 7, 10), lifeSpend{"2026-10-07", 1})
	mergedCard(t, s, "sf/holes", "n3", "n3", 30, 20, at(10, 7, 11), lifeSpend{"2026-10-07", 1})
	r = reportOf(t, s, "sf/holes")
	if f := r.DivideConquer.EurPerMergedLine; !f.Has || !near(f.Value, 1.0/50) {
		t.Fatalf("line = %+v, want the measured card alone (1 EUR over 50 lines)", f)
	}
	if cov := r.DivideConquer.EconomicsCoverage; cov != (factoryd.EconomicsCoverage{Cards: 3, MissingCost: 1, MissingLines: 1}) {
		t.Fatalf("coverage = %+v, want every hole named", cov)
	}
	if fit := r.DivideConquer.FixedEurPerCard; fit != (factoryd.Intercept{Cards: 1}) {
		t.Fatalf("fit = %+v, want unavailable over the one measured card", fit)
	}
}

// A fit keeps its sign when euros fall with lines.
func TestEconomicsKeepsANegativeIntercept(t *testing.T) {
	s := freshStore(t)
	mergedCard(t, s, "sf/neg", "g1", "g1", 100, 0, at(10, 6, 10), lifeSpend{"2026-10-06", 1})
	mergedCard(t, s, "sf/neg", "g2", "g2", 300, 0, at(10, 6, 11), lifeSpend{"2026-10-06", 5})
	r := reportOf(t, s, "sf/neg")
	// slope 4 / 200 = 0.02, intercept 1 - 0.02 * 100 = -1
	if fit := r.DivideConquer.FixedEurPerCard; !fit.Available || fit.Cards != 2 || !near(fit.EUR, -1) {
		t.Fatalf("fit = %+v, want -1.00 over 2 cards", fit)
	}
}

// A reading of an abandoned head recorded after the merge does not replace
// the merged head's reading.
func TestEconomicsReadsTheMergedHeadNotALaterOne(t *testing.T) {
	s := freshStore(t)
	mergedCard(t, s, "sf/conflict", "c1", "c1-merged", 80, 20, at(10, 6, 10), lifeSpend{"2026-10-06", 4})
	gateReading(t, s, "sf/conflict", "c1", "c1-abandoned", 500, 200, utc(10, 7, 10, 0))
	r := reportOf(t, s, "sf/conflict")
	if f := r.DivideConquer.EurPerMergedLine; !f.Has || !near(f.Value, 4.0/100) {
		t.Fatalf("line = %+v, want 4 EUR over 100 lines, not 700", f)
	}
	if cov := r.DivideConquer.EconomicsCoverage; cov != (factoryd.EconomicsCoverage{Cards: 1}) {
		t.Fatalf("coverage = %+v, want the merged card alone", cov)
	}
}

// A reading without insertions and deletions is unknown lines, not a zero.
func TestEconomicsReadingWithoutStatisticsIsMissingLines(t *testing.T) {
	s := freshStore(t)
	mergedCard(t, s, "sf/nostat", "ns1", "ns1", 0, 0, at(10, 6, 10), lifeSpend{"2026-10-06", 3})
	exec(t, s, `UPDATE events SET detail = detail - 'insertions' - 'deletions' WHERE task_id = 'ns1' AND kind = 'gate_head'`)
	r := reportOf(t, s, "sf/nostat")
	if f := r.DivideConquer.EurPerMergedLine; f.Has || f.Value != 0 {
		t.Fatalf("line = %+v, want undefined, not a zero-line reading", f)
	}
	if cov := r.DivideConquer.EconomicsCoverage; cov != (factoryd.EconomicsCoverage{Cards: 1, MissingLines: 1}) {
		t.Fatalf("coverage = %+v, want the card named as missing lines", cov)
	}
}

// A project with no merged card has no cohort, no fit and no hole.
func TestEconomicsOfAnEmptyProjectIsEmpty(t *testing.T) {
	r := reportOf(t, freshStore(t), "sf/econ-empty")
	if r.DivideConquer.EurPerMergedLine != (factoryd.Figure{}) || r.DivideConquer.FixedEurPerCard != (factoryd.Intercept{}) ||
		r.DivideConquer.EconomicsCoverage != (factoryd.EconomicsCoverage{}) {
		t.Fatalf("empty = %+v %+v %+v", r.DivideConquer.EurPerMergedLine, r.DivideConquer.FixedEurPerCard, r.DivideConquer.EconomicsCoverage)
	}
}

// A card belongs to the span its first merge opens, and a re-merge puts it in
// none. A card's euros are its whole ledger life; a card without a merge never
// enters, and the spend figure reads the window's ledger rows alone.
func TestEconomicsWindowsFollowTheFirstMerge(t *testing.T) {
	s := freshStore(t)
	gateReading(t, s, "sf/win", "w-cur", "w-cur-a", 150, 50, utc(10, 5, 9, 0)) // the abandoned head, read first
	// first merge Oct 5 (the last bucket), re-merged Oct 6; the final head reads 100 lines
	mergedCard(t, s, "sf/win", "w-cur", "w-cur-b", 60, 40, []time.Time{utc(10, 5, 10, 0), utc(10, 6, 9, 0)}, lifeSpend{"2026-10-06", 3})
	// first merge Sep 20 (previous window), re-merged inside the window: the previous window's card alone
	mergedCard(t, s, "sf/win", "w-prev", "w-prev", 240, 60, []time.Time{utc(9, 20, 10, 0), utc(10, 7, 10, 0)}, lifeSpend{"2026-09-21", 5})
	// first merge Sep 1 (bucket 1); the Oct 20 row is lifetime spend past the window
	mergedCard(t, s, "sf/win", "w-week", "w-week", 350, 50, at(9, 1, 10), lifeSpend{"2026-09-02", 4}, lifeSpend{"2026-10-20", 3})
	// done and read and spent, never merged: no cohort
	put(t, s, card{id: "w-unmerged", repo: "sf/win", created: utc(10, 6, 9, 0), finished: utc(10, 8, 10, 0)})
	gateReading(t, s, "sf/win", "w-unmerged", "w-unmerged", 150, 50, utc(10, 8, 10, 0))
	ledgerRow(t, s, "w-unmerged", "2026-10-08", "model", "big", 2)
	mergedCard(t, s, "sf/other", "o-cur", "o-cur", 30, 20, at(10, 6, 10), lifeSpend{"2026-10-06", 1})
	r := reportOf(t, s, "sf/win")
	dc := r.DivideConquer
	// window 3 EUR over 100 lines; previous 5 over 300; Sep 1's 4 + 3 over 400 in bucket 1
	wantFigure(t, "eur per merged line", dc.EurPerMergedLine, factoryd.Figure{Value: 0.03, Prev: 5.0 / 300, Has: true, PrevHas: true,
		Weeks: [7]float64{0, 7.0 / 400, 0, 5.0 / 300, 0, 0, 0.03}})
	if fit := dc.FixedEurPerCard; fit != (factoryd.Intercept{Cards: 1}) {
		t.Fatalf("fit = %+v, want unavailable over its 1 card", fit)
	}
	if cov := dc.EconomicsCoverage; cov != (factoryd.EconomicsCoverage{Cards: 1}) {
		t.Fatalf("coverage = %+v, want w-cur alone", cov)
	}
	// a week figure answers the last bucket and compares the one before: Oct 6 3 + Oct 8 2 = 5 in b6, b5 empty; Sep 21 5 sits in b4, Sep 2 4 in b1
	wantFigure(t, "spend", r.Spend, factoryd.Figure{Value: 5, Has: true, PrevHas: true, Weeks: [7]float64{0, 4, 0, 0, 5, 0, 5}})
	ro := reportOf(t, s, "sf/other")
	if f := ro.DivideConquer.EurPerMergedLine; !f.Has || !near(f.Value, 1.0/50) || f.PrevHas || f.Prev != 0 {
		t.Fatalf("sf/other line = %+v, want 1 EUR over 50 lines, no prev", f)
	}
	wantFigure(t, "sf/other spend", ro.Spend, factoryd.Figure{Value: 1, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 0, 0, 0, 1}})
}

// The economics compose with the rest of the report: four measured cards and
// one whose reading carries no statistics, all merged in the last week.
func TestEconomicsComposeWithThroughputAndSpend(t *testing.T) {
	s := freshStore(t)
	mergedCard(t, s, "sf/dc5", "cb1", "cb1-h", 80, 20, at(10, 5, 10), lifeSpend{"2026-10-05", 3})
	gateReading(t, s, "sf/dc5", "cb1", "cb1-abandoned", 500, 200, utc(10, 5, 12, 0)) // read after the merge, 700 lines
	mergedCard(t, s, "sf/dc5", "cb2", "cb2-h", 240, 60, at(10, 6, 10), lifeSpend{"2026-10-05", 5})
	mergedCard(t, s, "sf/dc5", "cb3", "cb3-h", 150, 50, at(10, 6, 11), lifeSpend{"2026-10-06", 5})
	mergedCard(t, s, "sf/dc5", "cb4", "cb4-h", 300, 100, at(10, 6, 12), lifeSpend{"2026-10-06", 7})
	mergedCard(t, s, "sf/dc5", "cb5", "cb5-h", 0, 0, at(10, 7, 10), lifeSpend{"2026-10-07", 2})
	exec(t, s, `UPDATE events SET detail = detail - 'insertions' - 'deletions' WHERE task_id = 'cb5' AND kind = 'gate_head'`)
	mergedCard(t, s, "sf/other5", "cx1", "cx1-h", 900, 100, at(10, 6, 10), lifeSpend{"2026-10-06", 50})
	r := reportOf(t, s, "sf/dc5")
	d := r.DivideConquer
	// 20 EUR over the merged heads' 1000 lines (cb5 on neither side) in the last bucket
	wantFigure(t, "eur per merged line", d.EurPerMergedLine, factoryd.Figure{Value: 0.02, Has: true, Weeks: [7]float64{0, 0, 0, 0, 0, 0, 0.02}})
	// the four measured cards (100,3) (300,5) (200,5) (400,7) give the intercept 2.00; the abandoned head's 700 lines never enter
	if fit := d.FixedEurPerCard; !fit.Available || fit.Cards != 4 || !near(fit.EUR, 2) {
		t.Fatalf("fixed eur per card = %+v, want 2.00 over 4 cards", fit)
	}
	if cov := d.EconomicsCoverage; cov != (factoryd.EconomicsCoverage{Cards: 5, MissingLines: 1}) {
		t.Fatalf("coverage = %+v, want five merged cards, cb5's statistics absent", cov)
	}
	// 3 + 5 + 5 + 7 + 2 = 22 ledger euros in the window, cb5's included
	wantFigure(t, "spend", r.Spend, factoryd.Figure{Value: 22, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 0, 0, 0, 22}})
	wantFigure(t, "throughput", r.Throughput, factoryd.Figure{Has: true, PrevHas: true, Weeks: [7]float64{}})
	ro := reportOf(t, s, "sf/other5")
	if f := ro.DivideConquer.EurPerMergedLine; !f.Has || !near(f.Value, 0.05) || f.PrevHas || f.Prev != 0 {
		t.Fatalf("sf/other5 line = %+v, want 50 EUR over 1000 lines", f)
	}
	wantFigure(t, "sf/other5 spend", ro.Spend, factoryd.Figure{Value: 50, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 0, 0, 0, 50}})
}
