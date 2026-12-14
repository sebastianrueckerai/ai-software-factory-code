package metrics_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
)

func dDone(t *testing.T, s *factoryd.PGStore, id, repo string, issue int64, created time.Time) {
	t.Helper()
	dInsert(t, s, kernel.Task{ID: id, Status: "done", Repository: repo, Source: "api", IssueNumber: issue, CreatedAt: created, SHA: id + "-h"})
}

// Every flow panel reads the window, the equal window before it and seven weekly buckets, and holds to its repository.
func TestFlowPanelsReadTheWindowTheWindowBeforeAndSevenWeeks(t *testing.T) {
	s := pgStore(t, dReset)
	const repo = "sf/dc4"
	dCard(t, s, "c1", repo, "", 81)
	dBound(t, s, "c1", repo, "g1", factoryd.GateMerge, 300, 350, 0, dDay(8))  // window, bucket 6
	dBound(t, s, "c1", repo, "g0", factoryd.GateMerge, 300, 350, 0, dDay(-8)) // previous window, bucket 3
	dEnded(t, s, "se1", factoryd.OutcomeWallClock, "c1", repo, 1, dDay(9))
	dReview(t, s, "c1", repo, "f1", 1, "approve", "", dDay(9))
	// an identity-less over-looking reading in the window (day 2): it measures nothing, the coverage names the hole
	dCard(t, s, "c2", repo, "", 84)
	dRawGate(t, s, "c2", repo, "g8", false,
		map[string]any{"gate": factoryd.GateMerge, "head": "g8", "decision": "auto", "bound": 300, "insertions": 900, "deletions": 900}, dDay(2))
	// an identity-less review row alone in the previous window (day -8, bucket 3): it proves nothing there
	dRawReview(t, s, "c2", repo, "g8", "1", false,
		map[string]any{"pr": 9, "commit": "g8", "round": 1, "model": "big", "verdict": "approve"}, dDay(-8))
	dCard(t, s, "ow1", "sf/other4", "", 82)
	dBound(t, s, "ow1", "sf/other4", "g1", factoryd.GateMerge, 300, 999, 0, dDay(8))
	dEnded(t, s, "oe1", factoryd.OutcomePushed, "ow1", "sf/other4", 1, dDay(9))
	dCard(t, s, "ow2", "sf/other4", "", 85)
	dRawGate(t, s, "ow2", "sf/other4", "g8", false,
		map[string]any{"gate": factoryd.GateMerge, "head": "g8", "decision": "auto", "bound": 300, "insertions": 900, "deletions": 900}, dDay(2))
	dDone(t, s, "c-done", repo, 83, dDay(8))

	from, to := dWindow()
	r := dMetrics(t, s, repo)
	d := r.DivideConquer
	// the earliest keyed fact row is g0; the identity-less rows date nothing
	if !d.CoveredFrom.Equal(dDay(-8)) {
		t.Fatalf("covered from = %v, want %v", d.CoveredFrom, dDay(-8))
	}
	if want := dFigure(1, 1, [7]float64{0, 0, 0, 1, 0, 0, 1}); d.GateAboveBound != want {
		t.Fatalf("gate above bound = %+v, want %+v", d.GateAboveBound, want)
	}
	if want := (metrics.GateBoundCoverage{Readings: 2, Measured: 1, Identityless: 1}); d.GateBoundCoverage != want {
		t.Fatalf("gate bound coverage = %+v, want %+v", d.GateBoundCoverage, want)
	}
	if want := []metrics.NamedCount{{Name: "wall_clock", Count: 1}}; !slices.Equal(d.SessionEnds, want) {
		t.Fatalf("session ends = %+v, want %+v", d.SessionEnds, want)
	}
	// the window's one genuine answer judged: a measured zero; the previous window's only row is a hole: unknown
	if want := (metrics.Figure{Has: true}); d.ReviewsNotReviewed != want {
		t.Fatalf("reviews not reviewed = %+v, want %+v", d.ReviewsNotReviewed, want)
	}
	wantEv := metrics.ReviewEvidence{
		Answers: metrics.Figure{Value: 1, Has: true, Prev: 0, PrevHas: true, Weeks: [7]float64{0, 0, 0, 0, 0, 0, 1}},
		Unknown: metrics.Figure{Has: true, Prev: 1, PrevHas: true, Weeks: [7]float64{0, 0, 0, 1, 0, 0, 0}},
	}
	if d.ReviewEvidence != wantEv {
		t.Fatalf("review evidence = %+v, want %+v", d.ReviewEvidence, wantEv)
	}
	if r.Repository != repo || !r.From.Equal(from) || !r.To.Equal(to) {
		t.Fatalf("report = %s %v %v", r.Repository, r.From, r.To)
	}
	if want := (metrics.Figure{Value: 1, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 0, 0, 0, 1}}); r.Throughput != want {
		t.Fatalf("throughput = %+v, want %+v", r.Throughput, want)
	}
	e := dMetrics(t, s, "sf/dc-none4").DivideConquer
	if !e.CoveredFrom.IsZero() || e.SessionsPerCard != (metrics.Figure{}) || len(e.SessionEnds) != 0 ||
		e.GateAboveBound != (metrics.Figure{}) || e.GateBoundCoverage != (metrics.GateBoundCoverage{}) ||
		e.ReviewsNotReviewed != (metrics.Figure{}) || e.ReviewEvidence != (metrics.ReviewEvidence{}) {
		t.Fatalf("divide conquer without evidence = %+v, want the zero block", e)
	}
}
