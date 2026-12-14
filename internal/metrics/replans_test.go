package metrics_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

var wantReplansByOrigin = []factoryd.NamedCount{{Name: "cut", Count: 3}, {Name: "person", Count: 3}, {Name: "round", Count: 1}, {Name: "unknown", Count: 1}}

var wantReplanSpans = []factoryd.NamedFigure{
	dNamed("cut", 3, 0, [7]float64{0, 0, 0, 0, 0, 1, 2}),
	dNamed("person", 3, 0, [7]float64{0, 0, 0, 0, 0, 1, 2}),
	dNamed("round", 1, 1, [7]float64{0, 0, 0, 1, 0, 0, 1}),
	dNamed("unknown", 1, 0, [7]float64{0, 0, 0, 0, 0, 0, 1}),
}

// One replan per plan revision, at its original row, named by the canonical revision-level row the span saw.
func TestReplansCountOncePerRevisionByTheOriginTheSpanSaw(t *testing.T) {
	s := pgStore(t, dReset)
	seedPlans(t, s)
	d := dMetrics(t, s, "sf/dc9").DivideConquer
	// person: plan-1 (legacy row day 2, named by its canonical row), plan-5 (legacy day 8; its card row suppresses nothing),
	// plan-9 (legacy day 11; the canonical row exactly at the window's end suppresses nothing).
	// cut: plan-3 revision 3 (three rows, one replan, day 5), plan-6 (day 8), plan-10 (day 7; another repository's row neither wins nor suppresses).
	// round: plan-4 revision 2 (day 8) and, in the previous window, plan-3 revision 2 (day -12). unknown: plan-4's legacy revision 3 (day 7).
	if !slices.Equal(d.ReplansByOrigin, wantReplansByOrigin) {
		t.Fatalf("replans by origin = %+v, want %+v", d.ReplansByOrigin, wantReplansByOrigin)
	}
	if !slices.Equal(d.ReplansByOriginSpans, wantReplanSpans) {
		t.Fatalf("replans by origin spans = %+v, want %+v", d.ReplansByOriginSpans, wantReplanSpans)
	}
}

func TestReplansOfAnEarlierWindowAndOfAWeekAnswerTheirOwnSpan(t *testing.T) {
	s := pgStore(t, dReset)
	seedPlans(t, s)
	from, to := dWindow()
	rp, err := s.ProjectMetrics(context.Background(), "sf/dc9", from.AddDate(0, 0, -14), to.AddDate(0, 0, -14))
	if err != nil {
		t.Fatal(err)
	}
	if want := []factoryd.NamedCount{{Name: "round", Count: 1}}; !slices.Equal(rp.DivideConquer.ReplansByOrigin, want) {
		t.Fatalf("previous replans = %+v, want %+v", rp.DivideConquer.ReplansByOrigin, want)
	}
	// days 1..7: the cut twice (plan-3 day 5, plan-10 day 7), the person once (plan-1 day 2), the unknown once (plan-4 day 7)
	rw, err := s.ProjectMetrics(context.Background(), "sf/dc9", dDay(1), dDay(7))
	if err != nil {
		t.Fatal(err)
	}
	want := []factoryd.NamedCount{{Name: "cut", Count: 2}, {Name: "person", Count: 1}, {Name: "unknown", Count: 1}}
	if !slices.Equal(rw.DivideConquer.ReplansByOrigin, want) {
		t.Fatalf("weekly replans = %+v, want %+v", rw.DivideConquer.ReplansByOrigin, want)
	}
}

func TestEachOriginHoldsOneReplanBesideAnEqualPrevious(t *testing.T) {
	s := pgStore(t, dReset)
	seedOrigins(t, s)
	d := dMetrics(t, s, "sf/dc-origin").DivideConquer
	// a revision filing two cards is one replan; the console's request, retained cards and key-only rows add none
	want := []factoryd.NamedCount{{Name: "cut", Count: 1}, {Name: "person", Count: 1}, {Name: "round", Count: 1}, {Name: "unknown", Count: 1}}
	if !slices.Equal(d.ReplansByOrigin, want) {
		t.Fatalf("replans by origin = %+v, want %+v", d.ReplansByOrigin, want)
	}
	wantSpans := []factoryd.NamedFigure{
		dNamed("cut", 1, 1, [7]float64{0, 0, 0, 0, 1, 0, 1}),
		dNamed("person", 1, 1, [7]float64{0, 0, 0, 1, 0, 1, 0}),
		dNamed("round", 1, 1, [7]float64{0, 0, 0, 1, 0, 0, 1}),
		dNamed("unknown", 1, 0, [7]float64{0, 0, 0, 0, 0, 0, 1}),
	}
	if !slices.Equal(d.ReplansByOriginSpans, wantSpans) {
		t.Fatalf("replans by origin spans = %+v, want %+v", d.ReplansByOriginSpans, wantSpans)
	}
	from, to := dWindow()
	prev, err := s.ProjectMetrics(context.Background(), "sf/dc-origin", from.AddDate(0, 0, -14), to.AddDate(0, 0, -14))
	if err != nil {
		t.Fatal(err)
	}
	wantPrev := []factoryd.NamedCount{{Name: "cut", Count: 1}, {Name: "person", Count: 1}, {Name: "round", Count: 1}}
	if !slices.Equal(prev.DivideConquer.ReplansByOrigin, wantPrev) {
		t.Fatalf("previous replans = %+v, want %+v", prev.DivideConquer.ReplansByOrigin, wantPrev)
	}
}

// A duplicate observation or a canonical row arriving after a span's end rewrites that span's origin answer no more.
func TestLaterEvidenceRewritesNoEarlierOriginAnswer(t *testing.T) {
	s := pgStore(t, dReset)
	seedOrigins(t, s)
	from, to := dWindow()
	prevFrom, prevTo := from.AddDate(0, 0, -14), to.AddDate(0, 0, -14)
	read := func() (cur, prev factoryd.DivideConquer) {
		c, err := s.ProjectMetrics(context.Background(), "sf/dc-origin", from, to)
		if err != nil {
			t.Fatal(err)
		}
		p, err := s.ProjectMetrics(context.Background(), "sf/dc-origin", prevFrom, prevTo)
		if err != nil {
			t.Fatal(err)
		}
		return c.DivideConquer, p.DivideConquer
	}
	curBefore, prevBefore := read()
	// previous report's spans: spark starts day -49; person day -12 and round day -11 fall in bucket 5, cut day -6 in bucket 6
	wantPrevSpans := []factoryd.NamedFigure{
		dNamed("cut", 1, 0, [7]float64{0, 0, 0, 0, 0, 0, 1}),
		dNamed("person", 1, 0, [7]float64{0, 0, 0, 0, 0, 1, 0}),
		dNamed("round", 1, 0, [7]float64{0, 0, 0, 0, 0, 1, 0}),
	}
	if !slices.Equal(prevBefore.ReplansByOriginSpans, wantPrevSpans) {
		t.Fatalf("previous spans = %+v, want %+v", prevBefore.ReplansByOriginSpans, wantPrevSpans)
	}
	// op-early-person's revision seen again on day 12 naming another origin, a canonical row there, and another repository's row on op-unknown
	dRawReplan(t, s, "op-early-person", "sf/dc-origin", 441, map[string]any{"revision": 2, "origin": factoryd.ReplanCut}, dDay(12))
	dFiling(t, s, "op-early-person", "sf/dc-origin", 2, factoryd.ReplanRound, 0, "", map[string]any{"round": 9, "cards": []int64{}}, dDay(12))
	if id := dRecord(t, s, kernel.Event{Repository: "sf/other-origin", TaskID: "op-unknown", IssueNumber: 438,
		Kind: factoryd.EventPlanReplanned, Actor: factoryd.FactoryDecider, Via: factoryd.ViaFactoryd,
		Detail:      map[string]any{"revision": 2, "origin": factoryd.ReplanPerson},
		IdentityKey: factoryd.IdentityKey(factoryd.EventPlanReplanned, "op-unknown", "2")}, dDay(13)); id == 0 {
		t.Fatal("the other repository's row recorded nothing")
	}
	curAfter, prevAfter := read()
	if !slices.Equal(curAfter.ReplansByOrigin, curBefore.ReplansByOrigin) || !slices.Equal(curAfter.ReplansByOriginSpans, curBefore.ReplansByOriginSpans) {
		t.Fatalf("window replans moved: %+v %+v", curAfter.ReplansByOrigin, curAfter.ReplansByOriginSpans)
	}
	if !slices.Equal(prevAfter.ReplansByOrigin, prevBefore.ReplansByOrigin) || !slices.Equal(prevAfter.ReplansByOriginSpans, prevBefore.ReplansByOriginSpans) {
		t.Fatalf("previous replans moved: %+v %+v", prevAfter.ReplansByOrigin, prevAfter.ReplansByOriginSpans)
	}
	if want := []factoryd.NamedCount{{Name: "cut", Count: 1}, {Name: "person", Count: 1}, {Name: "round", Count: 1}}; !slices.Equal(prevAfter.ReplansByOrigin, want) {
		t.Fatalf("previous replans after the late rows = %+v, want %+v", prevAfter.ReplansByOrigin, want)
	}
}
