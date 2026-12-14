package metrics_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func dHold(t *testing.T, s *factoryd.PGStore, repo string, since, at time.Time) {
	t.Helper()
	dRecord(t, s, factoryd.HoldIntervalFact{Repository: repo, HeldSince: since, How: "closed"}.Event(), at)
}

func seedHolds(t *testing.T, s *factoryd.PGStore) {
	t.Helper()
	const repo = "sf/dc13"
	// 1.5 hours on day 2 10:00 to 11:30, and its legacy double: the same interval waits once
	dHold(t, s, repo, dDay(2).Add(10*time.Hour), dDay(2).Add(11*time.Hour+30*time.Minute))
	dRecord(t, s, kernel.Event{Repository: repo, Kind: factoryd.EventProductionReleased, Actor: factoryd.FactoryDecider, Via: factoryd.ViaFactoryd,
		Detail: map[string]any{"how": "closed", "held_since": "2026-09-30T10:00:00Z", "hours": 1.5}}, dDay(2).Add(11*time.Hour+30*time.Minute))
	// 2.25 hours on day 8 09:00 to 11:15 with a half hour nested inside
	dHold(t, s, repo, dDay(8).Add(9*time.Hour), dDay(8).Add(11*time.Hour+15*time.Minute))
	dHold(t, s, repo, dDay(8).Add(10*time.Hour), dDay(8).Add(10*time.Hour+30*time.Minute))
	// the previous window: day -12 08:00 to 09:15 (1.25h), and one ending exactly at the window's start (day -1 23:00, 1h)
	dHold(t, s, repo, dDay(-12).Add(8*time.Hour), dDay(-12).Add(9*time.Hour+15*time.Minute))
	dHold(t, s, repo, dDay(-1).Add(23*time.Hour), dDay(0))
	// one starting at the window's exclusive end, and one whose held_since names no instant
	dHold(t, s, repo, dEnd(), dEnd().Add(time.Hour))
	dRecord(t, s, kernel.Event{Repository: repo, Kind: factoryd.EventProductionReleased, Actor: factoryd.FactoryDecider, Via: factoryd.ViaFactoryd,
		Detail: map[string]any{"how": "closed", "hours": 2}}, dDay(10).Add(8*time.Hour))
	dHold(t, s, "sf/other13", dDay(9).Add(time.Hour), dDay(9).Add(2*time.Hour))
}

// Holds are clipped to the span and unioned: a doubled row and a nested hold wait nothing more, a touching one nothing here.
func TestHoldWaitIsTheUnionOfTheHoldsClippedToEachSpan(t *testing.T) {
	s := pgStore(t, dReset)
	seedHolds(t, s)
	d := dMetrics(t, s, "sf/dc13").DivideConquer
	// window 1.5h + 2.25h = 3.75h; previous 1.25h + 1h = 2.25h; weeks 3 (day -12), 4 (day -1), 5 (day 2), 6 (day 8)
	wantMs := factoryd.Figure{Value: 3.75 * hourMs, Has: true, Prev: 2.25 * hourMs, PrevHas: true,
		Weeks: [7]float64{0, 0, 0, 1.25 * hourMs, 1 * hourMs, 1.5 * hourMs, 2.25 * hourMs}}
	if d.HoldWaitMillis != wantMs {
		t.Fatalf("hold wait milliseconds = %+v, want %+v", d.HoldWaitMillis, wantMs)
	}
	wantH := factoryd.Figure{Value: 3.75, Has: true, Prev: 2.25, PrevHas: true, Weeks: [7]float64{0, 0, 0, 1.25, 1, 1.5, 2.25}}
	if d.HoldWaitHours != wantH {
		t.Fatalf("hold wait hours = %+v, want %+v", d.HoldWaitHours, wantH)
	}
	// six distinct ended holds (the doubled row one of them), one row without a start, none open
	if want := (factoryd.HoldWaitCoverage{Ended: 6, Missing: 1}); d.HoldWaitCoverage != want {
		t.Fatalf("hold wait coverage = %+v, want %+v", d.HoldWaitCoverage, want)
	}
	o := dMetrics(t, s, "sf/other13").DivideConquer
	if want := (factoryd.Figure{Value: hourMs, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 0, 0, 0, hourMs}}); o.HoldWaitMillis != want {
		t.Fatalf("sf/other13 hold wait = %+v, want %+v", o.HoldWaitMillis, want)
	}
}

func TestARepositoryNoHoldTouchedWaitedAMeasuredZero(t *testing.T) {
	s := pgStore(t, dReset)
	d := dMetrics(t, s, "sf/dc-none13").DivideConquer
	if d.HoldWaitMillis != (factoryd.Figure{Has: true, PrevHas: true}) || d.HoldWaitCoverage != (factoryd.HoldWaitCoverage{}) {
		t.Fatalf("hold wait without holds = %+v %+v", d.HoldWaitMillis, d.HoldWaitCoverage)
	}
}

// A hold still on ends at the report's captured as-of, or at the span's own end when that comes sooner.
func TestAHoldStillOnEndsAtTheReportsAsOfOrTheSpansEnd(t *testing.T) {
	s := pgStore(t, dReset)
	seedHolds(t, s)
	dExec(t, s, `INSERT INTO releases (repository, held_since) VALUES ('sf/dc13', $1)`, dDay(12).Add(12*time.Hour))
	o := dMetrics(t, s, "sf/dc13").DivideConquer
	// the open hold runs day 12 12:00 to the window's end day 14: 36h, all in bucket 6 and the window
	wantMs := factoryd.Figure{Value: 3.75*hourMs + 36*hourMs, Has: true, Prev: 2.25 * hourMs, PrevHas: true,
		Weeks: [7]float64{0, 0, 0, 1.25 * hourMs, 1 * hourMs, 1.5 * hourMs, 2.25*hourMs + 36*hourMs}}
	if o.HoldWaitMillis != wantMs {
		t.Fatalf("hold wait with the open hold = %+v, want %+v", o.HoldWaitMillis, wantMs)
	}
	if want := (factoryd.HoldWaitCoverage{Ended: 6, Open: 1, Missing: 1}); o.HoldWaitCoverage != want {
		t.Fatalf("coverage with the open hold = %+v, want %+v", o.HoldWaitCoverage, want)
	}
	// a window running past now: the open hold ends at the as-of, which falls between the two clock reads
	asofFrom := time.Now().UTC().Truncate(time.Hour).AddDate(0, 0, -1)
	t1 := time.Now().UTC().Truncate(time.Microsecond)
	future, err := s.ProjectMetrics(context.Background(), "sf/dc13", asofFrom, asofFrom.AddDate(0, 0, 13))
	t2 := time.Now().UTC()
	if err != nil {
		t.Fatal(err)
	}
	lo, hi := float64(t1.Sub(asofFrom))/float64(time.Millisecond), float64(t2.Sub(asofFrom))/float64(time.Millisecond)
	if v := future.DivideConquer.HoldWaitMillis.Value; v < lo || v > hi {
		t.Fatalf("hold wait of the window past now = %v, want within [%.0f, %.0f]", v, lo, hi)
	}
	// the window before it ends at asofFrom, before now: the open hold fills its whole fourteen days
	if got, want := future.DivideConquer.HoldWaitMillis.Prev, 14*24*hourMs; got != want {
		t.Fatalf("previous hold wait = %v, want %v", got, want)
	}
}

// Overlapping holds wait their union: one that outlasts an earlier one extends it, two from the same start wait the longer.
// Holds from one start are one fact, so the longer one of day 4 is a legacy row.
func TestOverlappingHoldsWaitTheirUnion(t *testing.T) {
	s := pgStore(t, dReset)
	const repo = "sf/dc-overlap"
	// day 3 10:00-12:00 and 11:00-13:30: 3.5h; day 4 08:00-09:00 and 08:00-10:00: 2h
	dHold(t, s, repo, dDay(3).Add(10*time.Hour), dDay(3).Add(12*time.Hour))
	dHold(t, s, repo, dDay(3).Add(11*time.Hour), dDay(3).Add(13*time.Hour+30*time.Minute))
	dHold(t, s, repo, dDay(4).Add(8*time.Hour), dDay(4).Add(9*time.Hour))
	dRecord(t, s, kernel.Event{Repository: repo, Kind: factoryd.EventProductionReleased, Actor: factoryd.FactoryDecider, Via: factoryd.ViaFactoryd,
		Detail: map[string]any{"how": "closed", "held_since": "2026-10-02T08:00:00Z", "hours": 2}}, dDay(4).Add(10*time.Hour))
	d := dMetrics(t, s, repo).DivideConquer
	want := factoryd.Figure{Value: 5.5 * hourMs, Has: true, PrevHas: true, Weeks: [7]float64{5: 5.5 * hourMs}}
	if d.HoldWaitMillis != want {
		t.Fatalf("hold wait = %+v, want %+v", d.HoldWaitMillis, want)
	}
}
