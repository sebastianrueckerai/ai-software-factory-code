package acceptance

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
)

// Panel 1, over the scripted Figures port and a real PostgreSQL store. A card that
// crossed on two heads counts once, and a reading at exactly the bound does not
// cross. Readings without a bound measure nothing, worded apart from zero.
func TestDivideConquerLineBounds(t *testing.T) {
	const name = "cards over line bound"
	rig := newDivideRig(t, &accFigures{report: accPanelsReport()})
	holds(t, rig.page(), []string{"Divide and conquer (roadmap 336)"}, nil)
	holds(t, panel(t, rig.page(), name), []string{
		">1 · target 0<",
		"3 readings · 2 measured",
		"TestDivideConquerLineBounds in acceptance",
	}, []string{">— · target 0<", ">0 · target 0<"})
	if last := rig.figures.(*accFigures).asked[len(rig.figures.(*accFigures).asked)-1]; last != "sf/code 2026-09-28T00:00:00Z 2026-10-11T00:00:00Z" {
		t.Fatalf("asked = %q, want the fixture window's dates", last)
	}

	s, _ := divideStore(t)
	card := func(id string, issue int64) { accCard(t, s, id, "sf/code", "", issue) }
	// t-esc crosses on two heads: 301 lines (281 + 20) over the bound 300,
	// then 350; the first head's retry answers id 0
	card("t-esc", 51)
	if id := accReading(t, s, "t-esc", "sf/code", "h1", 300, 281, 20, 51, accDay(1)); id == 0 {
		t.Fatal("the crossed head recorded no row")
	}
	if id := accReading(t, s, "t-esc", "sf/code", "h1", 300, 281, 20, 51, accDay(1)); id != 0 {
		t.Fatalf("the retried head recorded %d, want 0: one head, one row", id)
	}
	accReading(t, s, "t-esc", "sf/code", "h2", 300, 300, 50, 51, accDay(2))
	// t-eq reads exactly 300: the bound is a bound, not a target
	card("t-eq", 52)
	accReading(t, s, "t-eq", "sf/code", "h3", 300, 150, 150, 52, accDay(3))
	card("t-ok", 53)
	accReading(t, s, "t-ok", "sf/code", "h4", 600, 100, 20, 53, accDay(8))
	// a reading that measures nothing: no bound
	card("t-nobound", 54)
	accRecord(t, s, kernel.Event{Repository: "sf/code", TaskID: "t-nobound", IssueNumber: 54, Kind: kernel.EventGateHead,
		Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, IdentityKey: "gate_head t-nobound h5",
		Detail: map[string]any{"gate": factoryd.GateMerge, "head": "h5", "insertions": 400, "deletions": 50}}, accDay(4))
	// outside the window: the day before it crossed (the previous span's),
	// and one at its exclusive end
	card("t-old", 57)
	accReading(t, s, "t-old", "sf/code", "h8", 300, 400, 50, 57, accDay(-1))
	card("t-late", 58)
	accReading(t, s, "t-late", "sf/code", "h9", 300, 400, 50, 58, accDay(14))
	// another gate's reading of the crossed card, and another repository's
	accRecord(t, s, metrics.GateHeadFact{Task: "t-esc", Head: "h10", Gate: factoryd.GateReview, Decision: "auto", Bound: 300, PolicyVersion: 7, Files: 9, Insertions: 400, Deletions: 50}.Event("sf/code", 51), accDay(3))
	accCard(t, s, "t-afar", "sf/other", "", 59)
	accReading(t, s, "t-afar", "sf/other", "o1", 300, 400, 50, 59, accDay(4))

	rig = newDivideRig(t, s)
	dc := rig.report()
	// merge-gate readings in the window: h1, h2, h3, h4, h5 (the retry of h1 and the
	// review-gate h10 add none); h5 has no bound, so 4 measure; only t-esc
	// crosses (301 and 350 over 300; h3 reads exactly 300, h4 120 under 600)
	same(t, "gate_above_bound", dc.GateAboveBound, accFig(1, 1, [7]float64{0, 0, 0, 0, 1, 1, 0}))
	same(t, "gate_bound_coverage", dc.GateBoundCoverage, metrics.GateBoundCoverage{
		Readings: 5, Measured: 4, MissingBound: 1})
	holds(t, panel(t, rig.page(), name), []string{
		">1 · target 0<",
		"5 readings · 4 measured · 1 no bound",
		"TestDivideConquerLineBounds in acceptance",
	}, []string{">— · target 0<", ">0 · target 0<"})
	// the last week holds only t-ok's reading: a measured zero, not a dash
	holds(t, panel(t, rig.pageQuery(accSpan(accDay(7), accDay(13))), name), []string{">0 · target 0<", "1 readings · 1 measured"}, []string{">— · target 0<"})
	// a span no reading covers is unknown
	holds(t, panel(t, rig.pageQuery(accSpan(accDay(100), accDay(106))), name), []string{">— · target 0<", "0 readings · 0 measured"}, []string{">0 · target 0<"})
}

// Panels 2 and 3, over the scripted port and over a real store. Starts count once
// per retry, and cards with no start sit the average out. The ends count the
// window's terminal results, and the real session producer's replay adds none.
func TestDivideConquerSessions(t *testing.T) {
	rig := newDivideRig(t, &accFigures{report: accPanelsReport()})
	holds(t, rig.page(), []string{
		"pushed 2 · wall_clock 1",
		"5 cards · 1 missing starts",
	}, nil)
	holds(t, panel(t, rig.page(), "sessions per merged card"), []string{">2.0<"}, nil)

	s, _ := divideStore(t)
	merged := func(id string, issue int64, at time.Time) {
		accCard(t, s, id, "sf/code", "h-"+id, issue)
		accMerged(t, s, id, "sf/code", at)
	}
	start := func(session, card string, attempt int, issue int64, at time.Time) {
		accStarted(t, s, session, card, "sf/code", attempt, issue, at)
	}
	end := func(session, outcome, card string, attempt int, issue int64, at time.Time) int64 {
		return accEnded(t, s, session, outcome, card, "sf/code", attempt, issue, at)
	}
	// s1: one start, a day before the window opened
	merged("s1", 61, accDay(3))
	start("sa", "s1", 1, 61, accDay(-1))
	if id := end("sa", string(factoryd.OutcomePushed), "s1", 1, 61, accDay(2)); id == 0 {
		t.Fatal("the end recorded no row")
	}
	// the reattached run ends the same session again: one session, one end
	if id := end("sa", string(factoryd.OutcomePushed), "s1", 1, 61, accDay(2).Add(3*time.Hour)); id != 0 {
		t.Fatalf("the reattached end recorded %d, want 0", id)
	}
	// s2: three starts, sc's retried; sd ends exactly at the window's end
	merged("s2", 62, accDay(8))
	start("sb", "s2", 1, 62, accDay(3))
	start("sc", "s2", 2, 62, accDay(4))
	if id := accStarted(t, s, "sc", "s2", "sf/code", 2, 62, accDay(4).Add(12*time.Hour)); id != 0 {
		t.Fatalf("the reattached start recorded %d, want 0: one session, one row", id)
	}
	start("sd", "s2", 3, 62, accDay(5))
	end("sb", string(factoryd.OutcomeWallClock), "s2", 1, 62, accDay(5))
	end("sc", string(factoryd.OutcomePushed), "s2", 2, 62, accDay(6))
	end("sd", string(factoryd.OutcomePushed), "s2", 3, 62, accDay(14))
	// a never-started attempt ends inside the window: no session's end
	end("sx", string(factoryd.OutcomeNotStarted), "s2", 4, 62, accDay(7))
	// a session the platform ended inside the window, which writes no start
	// row: no session of the card's, no end of its own and no hole in its
	// starts
	end("sy", string(factoryd.OutcomePlatformKilled), "s2", 4, 62, accDay(7))
	// m1: two starts
	merged("m1", 63, accDay(9))
	start("se", "m1", 1, 63, accDay(7))
	start("sf", "m1", 2, 63, accDay(8))
	// s3: one start
	merged("s3", 65, accDay(10))
	start("sg", "s3", 1, 65, accDay(9))
	// s0: the window before's card, four starts, one end before the window
	merged("s0", 64, accDay(-8))
	for i, id := range []string{"sp1", "sp2", "sp3", "sp4"} {
		start(id, "s0", i+1, 64, accDay(-12+i))
	}
	end("sp1", string(factoryd.OutcomePushed), "s0", 1, 64, accDay(-1))

	rig = newDivideRig(t, s)
	dc := rig.report()
	// window cards s1 s2 m1 s3 hold 1+3+2+1 = 7 starts: 7/4 = 1.75; the
	// window before holds s0's 4. By week s0 is 4, s1 is 1, and s2 m1 s3
	// average (3+2+1)/3 = 2.
	wantPerCard := accFig(1.75, 4, [7]float64{0, 0, 0, 4, 0, 1, 2})
	same(t, "sessions_per_card", dc.SessionsPerCard, wantPerCard)
	same(t, "sessions_coverage", dc.SessionsCoverage, metrics.SessionsCoverage{Cards: 4})
	same(t, "session_ends", dc.SessionEnds, []metrics.NamedCount{{Name: "pushed", Count: 2}, {Name: "wall_clock", Count: 1}})
	holds(t, rig.page(), []string{
		"pushed 2 · wall_clock 1",
		"4 cards",
		"TestDivideConquerSessions in acceptance",
	}, []string{"pushed 3", "wall_clock 2", "not_started", "platform_killed"})

	// the real exported session producer over the seeded store, the one
	// whose reattachment the workflow replays: it records no start the
	// seeded session's identity does not already hold, so neither the
	// session count nor a terminal end moves
	runner := newLedgerRunner(t, &accLedger{PGStore: s}, "", "", accKube{})
	in := factoryd.SessionAnswerInput{TaskID: "s2", SessionID: "sc", Model: "factory/small", Attempt: 2, Since: accDay(4)}
	if ok, err := runner.SessionAnswered(t.Context(), in); err != nil || !ok {
		t.Fatalf("the reattached SessionAnswered = (%v, %v), want (true, nil)", ok, err)
	}
	dc = rig.report()
	same(t, "sessions_per_card after the reattachment", dc.SessionsPerCard, wantPerCard)
	same(t, "session_ends after the reattachment", dc.SessionEnds,
		[]metrics.NamedCount{{Name: "pushed", Count: 2}, {Name: "wall_clock", Count: 1}})
}
