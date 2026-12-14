package metrics_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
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
	if want := (factoryd.GateBoundCoverage{Readings: 2, Measured: 1, Identityless: 1}); d.GateBoundCoverage != want {
		t.Fatalf("gate bound coverage = %+v, want %+v", d.GateBoundCoverage, want)
	}
	if want := []factoryd.NamedCount{{Name: "wall_clock", Count: 1}}; !slices.Equal(d.SessionEnds, want) {
		t.Fatalf("session ends = %+v, want %+v", d.SessionEnds, want)
	}
	// the window's one genuine answer judged: a measured zero; the previous window's only row is a hole: unknown
	if want := (factoryd.Figure{Has: true}); d.ReviewsNotReviewed != want {
		t.Fatalf("reviews not reviewed = %+v, want %+v", d.ReviewsNotReviewed, want)
	}
	wantEv := factoryd.ReviewEvidence{
		Answers: factoryd.Figure{Value: 1, Has: true, Prev: 0, PrevHas: true, Weeks: [7]float64{0, 0, 0, 0, 0, 0, 1}},
		Unknown: factoryd.Figure{Has: true, Prev: 1, PrevHas: true, Weeks: [7]float64{0, 0, 0, 1, 0, 0, 0}},
	}
	if d.ReviewEvidence != wantEv {
		t.Fatalf("review evidence = %+v, want %+v", d.ReviewEvidence, wantEv)
	}
	if r.Repository != repo || !r.From.Equal(from) || !r.To.Equal(to) {
		t.Fatalf("report = %s %v %v", r.Repository, r.From, r.To)
	}
	if want := (factoryd.Figure{Value: 1, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 0, 0, 0, 1}}); r.Throughput != want {
		t.Fatalf("throughput = %+v, want %+v", r.Throughput, want)
	}
	e := dMetrics(t, s, "sf/dc-none4").DivideConquer
	if !e.CoveredFrom.IsZero() || e.SessionsPerCard != (factoryd.Figure{}) || len(e.SessionEnds) != 0 ||
		e.GateAboveBound != (factoryd.Figure{}) || e.GateBoundCoverage != (factoryd.GateBoundCoverage{}) ||
		e.ReviewsNotReviewed != (factoryd.Figure{}) || e.ReviewEvidence != (factoryd.ReviewEvidence{}) {
		t.Fatalf("divide conquer without evidence = %+v, want the zero block", e)
	}
}

// The flow panels answer from the same merged cards: crossings count their card once, abandoned heads included.
func TestFlowPanelsAnswerFromTheMergedCardsOfACombinedReport(t *testing.T) {
	s := pgStore(t, dReset)
	const repo = "sf/dc5"
	at := func(day int, d time.Duration) time.Time { return dDay(day).Add(d) }
	h := time.Hour
	reading := func(card, head string, bound, ins, del int, issue int64, when time.Time) {
		dRecord(t, s, factoryd.GateHeadFact{Task: card, Head: head, Gate: factoryd.GateMerge, Decision: "auto",
			Bound: bound, PolicyVersion: 7, Files: 9, Insertions: ins, Deletions: del}.Event(repo, issue), when)
	}
	// cb1: merged day 7 10:00; its abandoned head crossed the bound (700 lines) and was read after the merged head
	dDone(t, s, "cb1", repo, 91, at(7, 0))
	dMerged(t, s, "cb1", repo, at(7, 10*h))
	reading("cb1", "cb1-h", 300, 80, 20, 91, at(7, 10*h+30*time.Minute))
	reading("cb1", "cb1-x", 300, 500, 200, 91, at(9, 9*h))
	dStartedRaw(t, s, "c1a", "cb1", repo, 1, at(7, 2*h))
	dStartedRaw(t, s, "c1b", "cb1", repo, 2, at(7, 3*h))
	dEnded(t, s, "c1a", factoryd.OutcomePushed, "cb1", repo, 1, at(7, 12*h))
	dEnded(t, s, "c1b", factoryd.OutcomeWallClock, "cb1", repo, 2, at(7, 13*h))
	// cb2: 300 lines at bound 300; one session; two reviews, one judged and one never
	dDone(t, s, "cb2", repo, 92, at(7, 0))
	dMerged(t, s, "cb2", repo, at(7, 11*h))
	reading("cb2", "cb2-h", 300, 240, 60, 92, at(7, 11*h+30*time.Minute))
	dStartedRaw(t, s, "c2a", "cb2", repo, 1, at(7, 4*h))
	dReview(t, s, "cb2", repo, "cb2-r1", 1, "approve", "", at(7, 14*h))
	dReview(t, s, "cb2", repo, "cb2-r2", 1, "", "the gateway refused", at(8, 14*h))
	dDone(t, s, "cb3", repo, 93, at(8, 0))
	dMerged(t, s, "cb3", repo, at(8, 10*h))
	reading("cb3", "cb3-h", 600, 150, 50, 93, at(8, 10*h+30*time.Minute))
	dStartedRaw(t, s, "c3a", "cb3", repo, 1, at(8, 2*h))
	dStartedRaw(t, s, "c3b", "cb3", repo, 2, at(8, 3*h))
	dEnded(t, s, "c3a", factoryd.OutcomePushed, "cb3", repo, 1, at(8, 12*h))
	dDone(t, s, "cb4", repo, 94, at(8, 0))
	dMerged(t, s, "cb4", repo, at(8, 11*h))
	reading("cb4", "cb4-h", 600, 300, 100, 94, at(8, 11*h+30*time.Minute))
	dStartedRaw(t, s, "c4a", "cb4", repo, 1, at(8, 5*h))
	// cb5: merged, its reading carries no diff statistics and no identity; no session ever started
	dDone(t, s, "cb5", repo, 95, at(9, 0))
	dMerged(t, s, "cb5", repo, at(9, 11*h))
	dExec(t, s, `INSERT INTO events (at, repository, task_id, kind, actor, via, detail)
		VALUES ($1, $2, 'cb5', 'gate_head', 'factoryd', 'factoryd', $3)`, at(9, 11*h+30*time.Minute), repo,
		`{"gate":"merge","head":"cb5-h","decision":"auto","bound":300,"policy_version":7,"files":9}`)
	dDone(t, s, "cx1", "sf/other5", 96, at(8, 0))
	dMerged(t, s, "cx1", "sf/other5", at(8, 15*h))
	dRecord(t, s, factoryd.GateHeadFact{Task: "cx1", Head: "cx1-h", Gate: factoryd.GateMerge, Decision: "auto", Bound: 300,
		Insertions: 900, Deletions: 100}.Event("sf/other5", 96), at(8, 15*h+30*time.Minute))

	r := dMetrics(t, s, repo)
	d := r.DivideConquer
	// the earliest keyed fact row is cb1's merged-head reading; the identity-less starts date nothing
	if !d.CoveredFrom.Equal(at(7, 10*h+30*time.Minute)) {
		t.Fatalf("covered from = %v, want %v", d.CoveredFrom, at(7, 10*h+30*time.Minute))
	}
	// only cb1 crossed (cb1-x, 700 > 300, day 9, bucket 6); a card counts once; the previous window has no reading
	if want := (factoryd.Figure{Value: 1, Has: true, Weeks: [7]float64{0, 0, 0, 0, 0, 0, 1}}); d.GateAboveBound != want {
		t.Fatalf("gate above bound = %+v, want %+v", d.GateAboveBound, want)
	}
	// starts 2+1+2+1+0 over five cards: cb5's silence after recording began is a measured zero; 6/5 = 1.2
	if want := (factoryd.Figure{Value: 1.2, Has: true, Weeks: [7]float64{0, 0, 0, 0, 0, 0, 1.2}}); d.SessionsPerCard != want {
		t.Fatalf("sessions per card = %+v, want %+v", d.SessionsPerCard, want)
	}
	if want := []factoryd.NamedCount{{Name: "pushed", Count: 2}, {Name: "wall_clock", Count: 1}}; !slices.Equal(d.SessionEnds, want) {
		t.Fatalf("session ends = %+v, want %+v", d.SessionEnds, want)
	}
	if want := (factoryd.Figure{Value: 1, Has: true, Weeks: [7]float64{0, 0, 0, 0, 0, 0, 1}}); d.ReviewsNotReviewed != want {
		t.Fatalf("reviews not reviewed = %+v, want one of two answers", d.ReviewsNotReviewed)
	}
	if len(d.PlansByRounds) != 0 || len(d.PlansByRoundsSpans) != 0 || len(d.CardsByRound) != 0 || len(d.ReplansByOrigin) != 0 || len(d.ReplansByOriginSpans) != 0 {
		t.Fatalf("planning panels = %+v %+v %+v %+v %+v, want none", d.PlansByRounds, d.PlansByRoundsSpans, d.CardsByRound, d.ReplansByOrigin, d.ReplansByOriginSpans)
	}
	if want := (factoryd.Figure{Value: 5, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 0, 0, 0, 5}}); r.Throughput != want {
		t.Fatalf("throughput = %+v, want five done cards of bucket 6", r.Throughput)
	}
	o, err := s.ProjectMetrics(context.Background(), "sf/other5", dDay(0), dDay(13))
	if err != nil {
		t.Fatal(err)
	}
	if want := (factoryd.Figure{Value: 1, Has: true, Weeks: [7]float64{0, 0, 0, 0, 0, 0, 1}}); o.DivideConquer.GateAboveBound != want {
		t.Fatalf("sf/other5 gate above bound = %+v, want its own crossing alone", o.DivideConquer.GateAboveBound)
	}
	if want := (factoryd.Figure{Value: 1, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 0, 0, 0, 1}}); o.Throughput != want {
		t.Fatalf("sf/other5 throughput = %+v", o.Throughput)
	}
}
