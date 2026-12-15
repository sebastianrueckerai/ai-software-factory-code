package acceptance

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
)

// TestDivideConquerReviewCoverage proves panel 9: the model reviews that answered not reviewed.
// It runs the Runner's ModelReview against a fake Forgejo and gateway and counts only genuine answers.
func TestDivideConquerReviewCoverage(t *testing.T) {
	t.Run("fake", func(t *testing.T) {
		rig := newDivideRig(t, &accFigures{report: accPanelsReport()})
		holds(t, rig.page(), []string{
			">2 of 3 · target 0<",
			"1 unknown",
			"TestDivideConquerReviewCoverage in acceptance",
		}, nil)
	})

	t.Run("store", func(t *testing.T) {
		s, db := divideStore(t)
		accDriveReviews(t, s, db)
		rig := newDivideRig(t, s)
		today := time.Now().UTC().Truncate(24 * time.Hour)
		span := accSpan(today.AddDate(0, 0, -6), today)
		dc := rig.reportAt(span).DivideConquer
		same(t, "reviews_not_reviewed", dc.ReviewsNotReviewed, metrics.Figure{Value: 3, Has: true, Weeks: [7]float64{6: 3}})
		same(t, "review answers", dc.ReviewEvidence.Answers, metrics.Figure{Value: 5, Has: true, Weeks: [7]float64{6: 5}})
		same(t, "review unknown", dc.ReviewEvidence.Unknown, metrics.Figure{Value: 1, Has: true, Weeks: [7]float64{6: 1}})
		holds(t, panel(t, rig.pageQuery(span), "not reviewed answers"),
			[]string{">3 of 5 · target 0<", "1 unknown", "TestDivideConquerReviewCoverage in acceptance"}, nil)
		// a span no review covers is unknown, not a measured zero
		holds(t, panel(t, rig.pageQuery(accSpan(accDay(100), accDay(106))), "not reviewed answers"), []string{">— · target 0<"}, nil)
	})
}

// TestDivideConquerPlanning proves panels 10 to 12. The store case seeds plan filings through
// their fact payloads and asserts rounds, refiled cards and unknown buckets for every name.
func TestDivideConquerPlanning(t *testing.T) {
	t.Run("fake", func(t *testing.T) {
		rig := newDivideRig(t, &accFigures{report: accPanelsReport()})
		body := rig.page()
		holds(t, body, []string{
			"1 round:1 / 2 rounds:1",
			"first 4 · later 3 · 1 round:4 / 2 rounds:2 / 3 rounds:1",
			"person:1 / cut:1 / round:1 / unknown:2",
			"TestDivideConquerPlanning in acceptance",
		}, nil)
		if n := strings.Count(body, "TestDivideConquerPlanning in acceptance"); n != 3 {
			t.Errorf("proof label prints %d times, want 3", n)
		}
		// the scripted later-round total is what its detail adds up to
		r := accPanelsReport().DivideConquer
		var detail float64
		for _, nf := range r.CardsByRound[1:] {
			detail += nf.Figure.Value
		}
		if detail != r.CardsLaterRounds.Value {
			t.Errorf("per-round detail adds to %v, the total says %v", detail, r.CardsLaterRounds.Value)
		}
	})

	t.Run("store", func(t *testing.T) {
		s, _ := divideStore(t)
		filing := func(plan string, revision int, origin string, card int64, key string, round int, at time.Time) {
			extra := map[string]any{}
			if round > 0 {
				extra["round"] = round
			}
			accRecord(t, s, metrics.PlanFilingFact{Plan: plan, Revision: revision, Origin: origin, Card: card, Key: key}.
				Event("sf/code", 80, extra), at)
		}
		plan := func(id string, issue int64) { accPlan(t, s, id, "sf/code", issue) }
		// P1: revision 1 files k1 and k2, revision 2 (a person's, still
		// round 1) k3 and refiles k1, revision 3 (a cut's, round 2) k4 and
		// k5; a legacy double of revision 3 naming round 7 came first.
		// Three revisions, two rounds; closed twice.
		plan("t-plan-1", 81)
		filing("t-plan-1", 1, "", 0, "", 1, accDay(1))
		filing("t-plan-1", 1, "", 91, "k1", 1, accDay(1))
		filing("t-plan-1", 1, "", 92, "k2", 1, accDay(1))
		filing("t-plan-1", 2, kernel.ReplanPerson, 0, "", 1, accDay(2))
		filing("t-plan-1", 2, kernel.ReplanPerson, 93, "k3", 1, accDay(2))
		filing("t-plan-1", 2, kernel.ReplanPerson, 91, "k1", 1, accDay(2))
		accRecord(t, s, kernel.Event{Repository: "sf/code", TaskID: "t-plan-1", IssueNumber: 81, Kind: kernel.EventPlanReplanned,
			Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: map[string]any{"revision": 3, "origin": "", "round": 7}},
			accDay(3).Add(8*time.Hour))
		filing("t-plan-1", 3, kernel.ReplanCut, 0, "", 2, accDay(3).Add(9*time.Hour))
		filing("t-plan-1", 3, kernel.ReplanCut, 94, "k4", 2, accDay(3).Add(9*time.Hour))
		filing("t-plan-1", 3, kernel.ReplanCut, 95, "k5", 2, accDay(3).Add(9*time.Hour))
		accClosed(t, s, "t-plan-1", "sf/code", accDay(3).Add(12*time.Hour))
		accClosed(t, s, "t-plan-1", "sf/code", accDay(4))
		// P2: round 1, closed on day 5; a third round filed on day 9, after
		// the closure, counts as filings and a replan but not as its rounds
		plan("t-plan-2", 82)
		filing("t-plan-2", 1, "", 0, "", 1, accDay(1))
		filing("t-plan-2", 1, "", 96, "q1", 1, accDay(1))
		accClosed(t, s, "t-plan-2", "sf/code", accDay(5))
		filing("t-plan-2", 2, kernel.ReplanRound, 0, "", 3, accDay(9))
		filing("t-plan-2", 2, kernel.ReplanRound, 97, "z1", 3, accDay(9))
		// P3: filed before rounds — a card with no round, a legacy
		// revision row of an unrecognised origin — closed on day 8; its
		// canonical replacement arrives on day 20, after the window
		plan("t-plan-3", 83)
		filing("t-plan-3", 1, "", 98, "u1", 0, accDay(4))
		accRecord(t, s, kernel.Event{Repository: "sf/code", TaskID: "t-plan-3", IssueNumber: 83, Kind: kernel.EventPlanReplanned,
			Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: map[string]any{"revision": 1, "origin": "legacy"}}, accDay(6))
		accClosed(t, s, "t-plan-3", "sf/code", accDay(8))
		filing("t-plan-3", 1, kernel.ReplanCut, 0, "", 4, accDay(20))
		// P0: the window before's plan, three rounds, whose card o1 was
		// first filed then and refiled on day 2 of this window
		plan("t-plan-0", 80)
		filing("t-plan-0", 1, "", 0, "", 3, accDay(-6))
		filing("t-plan-0", 1, "", 99, "o1", 1, accDay(-5))
		filing("t-plan-0", 2, kernel.ReplanRound, 99, "o1", 2, accDay(2))
		accClosed(t, s, "t-plan-0", "sf/code", accDay(-4))
		// P4 closes after the window and P5 is another repository's
		plan("t-plan-4", 84)
		filing("t-plan-4", 1, "", 0, "", 2, accDay(-40))
		accClosed(t, s, "t-plan-4", "sf/code", accDay(15))
		accPlan(t, s, "t-plan-5", "sf/other", 85)
		accRecord(t, s, metrics.PlanFilingFact{Plan: "t-plan-5", Revision: 1, Origin: kernel.ReplanCut, Card: 100, Key: "x1"}.
			Event("sf/other", 85, map[string]any{"round": 5}), accDay(3))
		accClosed(t, s, "t-plan-5", "sf/other", accDay(3))

		rig := newDivideRig(t, s)
		dc := rig.report()
		named := func(name string, value, prev float64, weeks [7]float64) metrics.NamedFigure {
			return metrics.NamedFigure{Name: name, Figure: accFig(value, prev, weeks)}
		}
		same(t, "plans_by_rounds", dc.PlansByRounds, []metrics.NamedCount{{Name: "1", Count: 1}, {Name: "2", Count: 1}, {Name: "unknown", Count: 1}})
		same(t, "plans_by_rounds_spans", dc.PlansByRoundsSpans, []metrics.NamedFigure{
			named("1", 1, 0, [7]float64{5: 1}), named("2", 1, 0, [7]float64{5: 1}),
			named("3", 0, 1, [7]float64{4: 1}), named("unknown", 1, 0, [7]float64{6: 1})})
		same(t, "cards_by_round", dc.CardsByRound, []metrics.NamedFigure{
			named("1", 4, 1, [7]float64{4: 1, 5: 4}), named("2", 2, 0, [7]float64{5: 2}),
			named("3", 1, 0, [7]float64{6: 1}), named("unknown", 1, 0, [7]float64{5: 1})})
		same(t, "cards_first_round", dc.CardsFirstRound, accFig(4, 1, [7]float64{4: 1, 5: 4}))
		same(t, "cards_later_rounds", dc.CardsLaterRounds, accFig(3, 0, [7]float64{5: 2, 6: 1}))
		same(t, "replans_by_origin", dc.ReplansByOrigin, []metrics.NamedCount{
			{Name: "unknown", Count: 3}, {Name: "cut", Count: 1}, {Name: "person", Count: 1}, {Name: "round", Count: 1}})
		same(t, "replans_by_origin_spans", dc.ReplansByOriginSpans, []metrics.NamedFigure{
			named("cut", 1, 0, [7]float64{5: 1}), named("person", 1, 0, [7]float64{5: 1}),
			named("round", 1, 0, [7]float64{6: 1}), named("unknown", 3, 1, [7]float64{4: 1, 5: 3})})
		body := rig.page()
		holds(t, panel(t, body, "plans by rounds"), []string{"1 round:1 / 2 rounds:1 / 3 rounds:0 / unknown:1", "TestDivideConquerPlanning in acceptance"}, nil)
		holds(t, panel(t, body, "first / later round cards"), []string{"first 4 · later 3 · 1 round:4 / 2 rounds:2 / 3 rounds:1 / unknown:1"}, nil)
		holds(t, panel(t, body, "replans by origin"), []string{"cut:1 / person:1 / round:1 / unknown:3"}, nil)
	})
}
