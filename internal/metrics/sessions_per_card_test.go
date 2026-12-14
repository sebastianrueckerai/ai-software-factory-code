package metrics_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func dHeadCard(t *testing.T, s *factoryd.PGStore, id, repo string, issue int64) {
	t.Helper()
	task := kernel.Task{ID: id, Status: "in-review", Objective: "the divide panels' fixture", Repository: repo,
		Kind: "agent", Source: "api", Track: "direct", BudgetEUR: 5, IssueNumber: issue, SHA: "h-" + id}
	if err := s.InsertTask(context.Background(), task, ""); err != nil {
		t.Fatal(err)
	}
}

// Mean lifetime distinct named starts per card whose first merge lands in the span; repeated rows count once.
func TestSessionsPerCardAveragesLifetimeDistinctStartsOfFirstMergedCards(t *testing.T) {
	s := pgStore(t, dReset)
	const repo = "sf/dc2"
	to := dEnd()
	// s1: first merge day 3 (a later merge day 10 is ignored), sessions sa, sb
	dHeadCard(t, s, "s1", repo, 61)
	dMerged(t, s, "s1", repo, dDay(3))
	dMerged(t, s, "s1", repo, dDay(10))
	dStartedRaw(t, s, "sa", "s1", repo, 1, dDay(1))
	dStartedRaw(t, s, "sa", "s1", repo, 1, dDay(1).Add(12*time.Hour))
	dStarted(t, s, "sb", "s1", repo, 2, dDay(2))
	if id := dEnded(t, s, "sa", factoryd.OutcomePushed, "s1", repo, 1, dDay(3).Add(2*time.Hour)); id == 0 {
		t.Fatal("the end recorded no row")
	}
	if id := dEnded(t, s, "sa", factoryd.OutcomePushed, "s1", repo, 1, dDay(3).Add(3*time.Hour)); id != 0 {
		t.Fatalf("the reattached end recorded %d, want 0: one session, one end", id)
	}
	dEnded(t, s, "sb", factoryd.OutcomeWallClock, "s1", repo, 2, dDay(4))
	// s2: merged day 8, sessions sc (a reattachment's second row) and sd; sc's end lands past the window
	dHeadCard(t, s, "s2", repo, 62)
	dMerged(t, s, "s2", repo, dDay(8))
	dStartedRaw(t, s, "sc", "s2", repo, 1, dDay(8))
	dStartedRaw(t, s, "sc", "s2", repo, 1, dDay(8).Add(time.Hour))
	dStarted(t, s, "sd", "s2", repo, 2, dDay(9))
	dEnded(t, s, "sc", factoryd.OutcomePushed, "s2", repo, 1, to)
	// s3: merged day 4, sessions se, sf; a not_started end before the window is no end and no start
	dHeadCard(t, s, "s3", repo, 63)
	dMerged(t, s, "s3", repo, dDay(4))
	dStarted(t, s, "se", "s3", repo, 1, dDay(4))
	dStarted(t, s, "sf", "s3", repo, 2, dDay(5))
	dEnded(t, s, "se", factoryd.OutcomePushed, "s3", repo, 1, dDay(4).Add(5*time.Hour))
	dEnded(t, s, "sn", factoryd.OutcomeNotStarted, "s3", repo, 3, dDay(-8))
	// s4: merged day 6, no start ever; a not_started end inside the window inflates nothing
	dHeadCard(t, s, "s4", repo, 64)
	dMerged(t, s, "s4", repo, dDay(6))
	dEnded(t, s, "sx", factoryd.OutcomeNotStarted, "s4", repo, 1, dDay(7))
	// s5: merged exactly at the window's last instant (still inside), three starts from before the spark
	dHeadCard(t, s, "s5", repo, 65)
	dMerged(t, s, "s5", repo, dDay(13))
	for _, sess := range []string{"sl1", "sl2", "sl3"} {
		dStarted(t, s, sess, "s5", repo, 1, dDay(-58))
	}
	// s9: one start; s10: three; s11: two
	dHeadCard(t, s, "s9", repo, 66)
	dMerged(t, s, "s9", repo, dDay(9))
	dStarted(t, s, "si", "s9", repo, 1, dDay(9))
	dHeadCard(t, s, "s10", repo, 67)
	dMerged(t, s, "s10", repo, dDay(10))
	for i, sess := range []string{"sj1", "sj2", "sj3"} {
		dStarted(t, s, sess, "s10", repo, i+1, dDay(10).Add(time.Duration(i)*time.Hour))
	}
	dHeadCard(t, s, "s11", repo, 68)
	dMerged(t, s, "s11", repo, dDay(11))
	dStarted(t, s, "sk1", "s11", repo, 1, dDay(11))
	dStarted(t, s, "sk2", "s11", repo, 2, dDay(11).Add(time.Hour))
	// s6: merged in the previous window with one start
	dHeadCard(t, s, "s6", repo, 69)
	dMerged(t, s, "s6", repo, dDay(-8))
	dStarted(t, s, "sp", "s6", repo, 1, dDay(-12))
	// s7: merged exactly at the exclusive end: in no cohort; a running session gains no end
	dHeadCard(t, s, "s7", repo, 70)
	dMerged(t, s, "s7", repo, to)
	dStarted(t, s, "sq", "s7", repo, 1, to)
	dStarted(t, s, "s-ongo", "s7", repo, 2, dDay(12))
	// s8: a roll card is no cohort; o1: another repository's card
	dCard(t, s, "s8", repo, factoryd.SourceRoll, 71)
	dMerged(t, s, "s8", repo, dDay(7))
	dStarted(t, s, "sr1", "s8", repo, 1, dDay(7))
	dStarted(t, s, "sr2", "s8", repo, 2, dDay(7))
	dCard(t, s, "o1", "sf/other2", "", 72)
	dMerged(t, s, "o1", "sf/other2", dDay(7).Add(time.Hour))
	dStarted(t, s, "so1", "o1", "sf/other2", 1, dDay(7).Add(2*time.Hour))
	dEnded(t, s, "so1", factoryd.OutcomePushed, "o1", "sf/other2", 1, dDay(7).Add(3*time.Hour))

	r := dMetrics(t, s, repo)
	// window cards s1 2, s2 2, s3 2, s4 0, s5 3, s9 1, s10 3, s11 2 = 15 starts over 8 cards = 1.875.
	// Previous: s6 alone, 1. Buckets: s6 merged Sep 20 -> 3 (1/1); s1 (Sep 30), s3 (Oct 2), s4 (Oct 4) ->
	// bucket 5, (2+2+0)/3; s2 (Oct 6), s5 (Oct 11), s9, s10, s11 -> bucket 6, (2+3+1+3+2)/5 = 2.2.
	want := factoryd.Figure{Value: 1.875, Prev: 1, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 1, 0, 4.0 / 3, 2.2}}
	if got := r.DivideConquer.SessionsPerCard; got != want {
		t.Fatalf("sessions per card = %+v, want %+v", got, want)
	}
	if cov := r.DivideConquer.SessionsCoverage; cov != (factoryd.SessionsCoverage{Cards: 8}) {
		t.Fatalf("sessions coverage = %+v, want the eight cards alone", cov)
	}
	// ends of the window: sa and se pushed, sb wall_clock; sc ends outside, not_started ends count nowhere
	ends := r.DivideConquer.SessionEnds
	if len(ends) != 2 || ends[0] != (factoryd.NamedCount{Name: string(factoryd.OutcomePushed), Count: 2}) ||
		ends[1] != (factoryd.NamedCount{Name: string(factoryd.OutcomeWallClock), Count: 1}) {
		t.Fatalf("session ends = %+v, want pushed 2 and wall_clock 1", ends)
	}
}

// A card with missing or partial start evidence sits the average out and is counted in the coverage.
func TestACardWithMissingOrPartialStartEvidenceSitsOutTheAverage(t *testing.T) {
	s := pgStore(t, dReset)
	const repo = "sf/dc5"
	dHeadCard(t, s, "e1", repo, 91)
	dMerged(t, s, "e1", repo, dDay(2))
	dStarted(t, s, "ea1", "e1", repo, 1, dDay(2))
	dStarted(t, s, "ea2", "e1", repo, 2, dDay(2))
	dEnded(t, s, "ea1", factoryd.OutcomePushed, "e1", repo, 1, dDay(2).Add(3*time.Hour))
	dHeadCard(t, s, "e2", repo, 92)
	dMerged(t, s, "e2", repo, dDay(3))
	dStarted(t, s, "eb1", "e2", repo, 1, dDay(3))
	dStarted(t, s, "eb2", "e2", repo, 2, dDay(3))
	dHeadCard(t, s, "e4", repo, 94)
	dMerged(t, s, "e4", repo, dDay(5))
	dStarted(t, s, "ed1", "e4", repo, 1, dDay(5))
	// e5: its end names a session no start row names: partial, sits out, the end stays an end
	dHeadCard(t, s, "e5", repo, 95)
	dMerged(t, s, "e5", repo, dDay(6))
	dStarted(t, s, "ee1", "e5", repo, 1, dDay(6))
	dEnded(t, s, "ee2", factoryd.OutcomePushed, "e5", repo, 2, dDay(6).Add(2*time.Hour))
	// e6 merged before the repository's first named start (e1's): missing evidence
	dHeadCard(t, s, "e6", repo, 96)
	dMerged(t, s, "e6", repo, dDay(1))
	// e7 merged after recording began, started nothing: a measured zero inside the average
	dHeadCard(t, s, "e7", repo, 97)
	dMerged(t, s, "e7", repo, dDay(7))
	// e8 merged in the previous window; its start row sits inside the window: lifetime starts count
	dHeadCard(t, s, "e8", repo, 98)
	dMerged(t, s, "e8", repo, dDay(-8))
	dStarted(t, s, "eh1", "e8", repo, 1, dDay(4))
	// another repository's complete card
	dHeadCard(t, s, "e9", "sf/other9", 99)
	dMerged(t, s, "e9", "sf/other9", dDay(5))
	dStarted(t, s, "ei1", "e9", "sf/other9", 1, dDay(5))
	dStarted(t, s, "ei2", "e9", "sf/other9", 2, dDay(5))
	dEnded(t, s, "ei1", factoryd.OutcomePushed, "e9", "sf/other9", 1, dDay(5).Add(time.Hour))

	r := dMetrics(t, s, repo)
	// evidenced window cards: e1 2, e2 2, e4 1, e7 0 -> 5/4 = 1.25. Previous: e8's 1. Bucket 3: e8 (Sep 20) = 1;
	// bucket 5 (Sep 28..Oct 4): e1 (Sep 30), e2 (Oct 1), e4 (Oct 3) = 5/3; bucket 6: e7 (Oct 5) = 0.
	want := factoryd.Figure{Value: 1.25, Prev: 1, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 1, 0, 5.0 / 3, 0}}
	if got := r.DivideConquer.SessionsPerCard; got != want {
		t.Fatalf("sessions per card = %+v, want %+v", got, want)
	}
	if cov := r.DivideConquer.SessionsCoverage; cov != (factoryd.SessionsCoverage{Cards: 6, MissingStarts: 1, PartialStarts: 1}) {
		t.Fatalf("sessions coverage = %+v, want six cards, one missing, one partial", cov)
	}
	ends := r.DivideConquer.SessionEnds
	if len(ends) != 1 || ends[0] != (factoryd.NamedCount{Name: string(factoryd.OutcomePushed), Count: 2}) {
		t.Fatalf("session ends = %+v, want the two pushed ends", ends)
	}
	o := dMetrics(t, s, "sf/other9")
	if got := o.DivideConquer.SessionsPerCard; got != (factoryd.Figure{Value: 2, Has: true, Weeks: [7]float64{0, 0, 0, 0, 0, 2, 0}}) {
		t.Fatalf("other repository sessions per card = %+v, want 2 alone", got)
	}
	if o.DivideConquer.SessionsCoverage != (factoryd.SessionsCoverage{Cards: 1}) {
		t.Fatalf("other repository coverage = %+v", o.DivideConquer.SessionsCoverage)
	}
}

// A platform_killed end is the cluster's: it counts in neither the ends nor the partial-start coverage.
func TestAPlatformKilledEndCountsInNeitherPanel(t *testing.T) {
	s := pgStore(t, dReset)
	const repo = "sf/dc-pk"
	dHeadCard(t, s, "k1", repo, 11)
	dMerged(t, s, "k1", repo, dDay(2))
	dStarted(t, s, "ka", "k1", repo, 1, dDay(1))
	dEnded(t, s, "ka", factoryd.OutcomePushed, "k1", repo, 1, dDay(2))
	dEnded(t, s, "kb", factoryd.OutcomePlatformKilled, "k1", repo, 2, dDay(2).Add(time.Hour)) // no start row
	r := dMetrics(t, s, repo)
	if cov := r.DivideConquer.SessionsCoverage; cov != (factoryd.SessionsCoverage{Cards: 1}) {
		t.Fatalf("sessions coverage = %+v, want the card whole", cov)
	}
	if got := r.DivideConquer.SessionsPerCard.Value; got != 1 {
		t.Fatalf("sessions per card = %v, want 1", got)
	}
	ends := r.DivideConquer.SessionEnds
	if len(ends) != 1 || ends[0] != (factoryd.NamedCount{Name: string(factoryd.OutcomePushed), Count: 1}) {
		t.Fatalf("session ends = %+v, want pushed 1 alone", ends)
	}
}

// A window longer than the spark's reach has a previous window that starts before the spark.
func TestSessionsPerCardOfALongWindowReadsAPreviousWindowBeforeTheSpark(t *testing.T) {
	s := pgStore(t, dReset)
	const repo = "sf/dc-long"
	// window Sep 8..Oct 11 (34 days), previous Aug 5..Sep 8, spark from Aug 24
	dHeadCard(t, s, "L1", repo, 1)
	dMerged(t, s, "L1", repo, dDay(-49)) // Aug 10
	for _, sess := range []string{"l1a", "l1b", "l1c"} {
		dStarted(t, s, sess, "L1", repo, 1, dDay(-50))
	}
	dHeadCard(t, s, "L2", repo, 2)
	dMerged(t, s, "L2", repo, dDay(0))
	dStarted(t, s, "l2a", "L2", repo, 1, dDay(-1))
	r, err := s.ProjectMetrics(context.Background(), repo, dDay(-20), dDay(13))
	if err != nil {
		t.Fatal(err)
	}
	// previous: L1's three starts; window: L2's one (bucket 5); L1 is before the spark's weeks
	want := factoryd.Figure{Value: 1, Prev: 3, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 0, 0, 1, 0}}
	if got := r.DivideConquer.SessionsPerCard; got != want {
		t.Fatalf("sessions per card = %+v, want %+v", got, want)
	}
}
