package metrics_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// A project with nothing at all: counts read 0, cohorts read absent.
func TestAnEmptyProjectReportsCountsAtZeroAndCohortsAbsent(t *testing.T) {
	s := freshStore(t)
	r := reportOf(t, s, "sf/empty")
	for name, f := range map[string]factoryd.Figure{
		"lead time": r.LeadTime, "card cycle": r.CardCycle, "per card": r.PerCard,
		"tokens per card": r.TokensPerCard, "change failure": r.ChangeFailure,
		"time to restore": r.TimeToRestore, "interventions": r.Interventions,
		"human blocked": r.HumanBlocked, "review acceptance": r.ReviewAcceptance, "escalated share": r.EscalatedShare,
		"ci duration": r.CIDuration, "cases per card": r.CasesPerCard, "human wait": r.HumanWait,
	} {
		if f != (factoryd.Figure{}) {
			t.Fatalf("%s = %+v, want the zero figure", name, f)
		}
	}
	if r.RevertedRefiled.Has || r.DiffSize.Has || len(r.ModelSpend) != 0 || len(r.ServedBy) != 0 || len(r.ToolMix) != 0 ||
		r.CasesByRung != (factoryd.CasesByRung{}) || r.CaseMoney != (factoryd.CaseMoneyFigure{}) || r.ChatWork != (factoryd.ChatWork{}) {
		t.Fatalf("a cohort is present: refiled %+v diff %+v mixes %v %v %v", r.RevertedRefiled, r.DiffSize, r.ModelSpend, r.ServedBy, r.ToolMix)
	}
	if !r.Deploys.Has || r.Deploys.Value != 0 || !r.Throughput.Has || r.Throughput.Value != 0 ||
		!r.Spend.Has || r.Spend.Value != 0 || !r.Escalations.Has || !r.ToolSpend.Has || r.ToolSpend.Value != 0 {
		t.Fatalf("counts: %+v %+v %+v %+v %+v", r.Deploys, r.Throughput, r.Spend, r.Escalations, r.ToolSpend)
	}
	if r.Repository != "sf/empty" || !r.From.Equal(windowFrom) || !r.To.Equal(windowTo) {
		t.Fatalf("report = %s %v %v, want the asked inclusive dates", r.Repository, r.From, r.To)
	}
}

// Rolls and CI runs without a done card: the card-denominator figures read
// absent, the card-free ones answer.
func TestRollsAndCIRunsWithoutDoneCardsAnswerTheCardFreeFigures(t *testing.T) {
	s := freshStore(t)
	put(t, s, card{id: "n1", repo: "sf/nodone", status: "running"})
	projectRoll(t, s, "sf/nodone", "d-n", "cn", utc(10, 6, 10, 0))
	projectRoll(t, s, "sf/nodone", "d-n2", "cn2", utc(10, 7, 10, 0))
	ciRun(t, s, "sf/nodone", "cn", utc(10, 6, 9, 0), 600000)
	ciRun(t, s, "sf/nodone", "cn2", utc(10, 7, 9, 0), 300000)
	r := reportOf(t, s, "sf/nodone")
	if r.Deploys.Value != 2 || !r.CIDuration.Has || r.CIDuration.Value != 450000 {
		t.Fatalf("deploys %+v ci %+v", r.Deploys, r.CIDuration)
	}
	if r.Throughput.Value != 0 || r.PerCard.Has || r.TokensPerCard.Has || r.Interventions.Has ||
		r.ReviewAcceptance.Has || r.HumanBlocked.Has || r.ChangeFailure.Has || r.EscalatedShare.Has {
		t.Fatalf("card figures: %+v %+v %+v %+v", r.Throughput, r.PerCard, r.TokensPerCard, r.ReviewAcceptance)
	}
}

// Everything inside the window, nothing before it: Prev reads absent for
// medians, zero for counts.
func TestAnEmptyPreviousWindowReadsAbsentForMediansAndZeroForCounts(t *testing.T) {
	s := freshStore(t)
	put(t, s, card{id: "l1", repo: "sf/late", mergeCommit: "cl", created: utc(10, 6, 9, 0), finished: utc(10, 7, 9, 0), files: 4, insertions: 40, deletions: 10})
	merged(t, s, "sf/late", "l1", utc(10, 6, 9, 0))
	projectRoll(t, s, "sf/late", "d-l", "cl", utc(10, 6, 10, 0))
	ciRun(t, s, "sf/late", "cl", utc(10, 6, 9, 0), 120000)
	r := reportOf(t, s, "sf/late")
	if !r.LeadTime.Has || r.LeadTime.Value != float64(time.Hour/time.Millisecond) || r.LeadTime.PrevHas || r.LeadTime.Prev != 0 {
		t.Fatalf("lead = %+v", r.LeadTime)
	}
	if !r.Deploys.Has || r.Deploys.Value != 1 || r.Deploys.Prev != 0 || !r.Deploys.PrevHas {
		t.Fatalf("deploys = %+v", r.Deploys)
	}
	if !r.CardCycle.Has || r.CardCycle.PrevHas || r.CardCycle.Value != 24*hour {
		t.Fatalf("cycle = %+v", r.CardCycle)
	}
	if !r.CIDuration.Has || r.CIDuration.PrevHas || r.CIDuration.Value != 120000 {
		t.Fatalf("ci = %+v", r.CIDuration)
	}
	if !r.DiffSize.Has || r.DiffSize.PrevHas {
		t.Fatalf("diff = %+v", r.DiffSize)
	}
}

// Each project's rows answer its own report alone.
func TestAProjectReportCountsOnlyItsOwnRepository(t *testing.T) {
	s := spendFixture(t)
	put(t, s, card{id: "o2", repo: "sf/other", created: utc(10, 1, 8, 0), finished: utc(10, 2, 9, 0)})
	alertRow(t, s, "escalation", "o2", utc(10, 2, 10, 0), "")
	projectRoll(t, s, "sf/other", "d-o", "co", utc(10, 2, 12, 0))
	ciRun(t, s, "sf/other", "co", utc(10, 2, 9, 0), 500000)
	r := reportOf(t, s, "sf/other")
	// o1 (done Oct 2, 99 EUR in b5) and o2
	if r.Throughput.Value != 2 || r.Spend.Weeks[5] != 99 || r.Deploys.Weeks[5] != 1 || r.Escalations.Value != 1 ||
		!r.CIDuration.Has || r.CIDuration.Value != 500000 {
		t.Fatalf("sf/other = throughput %v spend %+v deploys %+v escalations %v ci %+v", r.Throughput.Value, r.Spend, r.Deploys, r.Escalations.Value, r.CIDuration)
	}
}

// from == to is one day; a window longer than the spark still answers and the
// report keeps the asked inclusive dates.
func TestWindowEdgesAreOneDayAndNinetyDays(t *testing.T) {
	s := freshStore(t)
	ctx := context.Background()
	put(t, s, card{id: "w1", repo: "sf/code", created: utc(10, 7, 8, 0), finished: utc(10, 8, 10, 0)}) // 26 h
	put(t, s, card{id: "w2", repo: "sf/code", created: utc(8, 1, 8, 0), finished: utc(8, 2, 8, 0)})    // before the spark
	put(t, s, card{id: "w3", repo: "sf/code", created: utc(10, 11, 8, 0), finished: utc(10, 11, 9, 0)})
	put(t, s, card{id: "w4", repo: "sf/code", created: utc(10, 11, 8, 0), finished: utc(10, 12, 9, 0)}) // past the window
	projectRoll(t, s, "sf/code", "d-1", "c1", utc(10, 5, 9, 0))
	projectRoll(t, s, "sf/code", "d-2", "c2", utc(10, 9, 9, 0))
	day := utc(10, 8, 0, 0)
	r, err := s.ProjectMetrics(ctx, "sf/code", day, day)
	if err != nil {
		t.Fatal(err)
	}
	if r.Throughput.Value != 1 || r.CardCycle.Value != 26*hour || r.LeadTime.Has {
		t.Fatalf("one day: throughput %+v cycle %+v lead %+v", r.Throughput, r.CardCycle, r.LeadTime)
	}
	from, to := utc(7, 13, 0, 0), utc(10, 11, 0, 0)
	r, err = s.ProjectMetrics(ctx, "sf/code", from, to)
	if err != nil {
		t.Fatal(err)
	}
	if !r.From.Equal(from) || !r.To.Equal(to) {
		t.Fatalf("window = %v..%v, want the asked inclusive dates", r.From, r.To)
	}
	// 90 days: w1, w2 and w3 are in; w2 lies before the spark but inside the window
	if r.Deploys.Value != 2 || r.Deploys.Prev != 0 || r.Throughput.Value != 3 || r.Throughput.Prev != 0 {
		t.Fatalf("90 days: deploys %+v throughput %+v", r.Deploys, r.Throughput)
	}
}

// Weeks are seven aligned buckets that end where the window does. A fact at
// the spark start opens bucket 0, a fact just before To closes bucket 6, and a
// fact at To belongs to none.
func TestWeekBucketsEndWhereTheWindowEnds(t *testing.T) {
	s := freshStore(t)
	projectRoll(t, s, "sf/buckets", "e-0", "ce-0", utc(8, 24, 0, 0))
	projectRoll(t, s, "sf/buckets", "e-6", "ce-6", utc(10, 11, 23, 59))
	projectRoll(t, s, "sf/buckets", "e-x", "ce-x", utc(10, 12, 0, 0))
	r := reportOf(t, s, "sf/buckets")
	if r.Deploys.Value != 1 || r.Deploys.Weeks != [7]float64{1, 0, 0, 0, 0, 0, 1} {
		t.Fatalf("deploys = %+v", r.Deploys)
	}
}
