package metrics_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
)

// Each project's rows answer its own report alone.
func TestAProjectReportCountsOnlyItsOwnRepository(t *testing.T) {
	s := world(t)
	put(t, s, card{id: "o2", repo: "sf/other", created: utc(10, 1, 8, 0), finished: utc(10, 2, 9, 0)})
	alertRow(t, s, "escalation", "o2", "", utc(10, 2, 10, 0))
	projectRoll(t, s, "sf/other", "d-o", "co", utc(10, 2, 12, 0))
	ciRun(t, s, "sf/other", "co", utc(10, 2, 9, 0), 500000)
	r := reportOf(t, s, "sf/other")
	// o1 (done Oct 2, 99 EUR in b5) and o2
	if r.Throughput.Value != 2 || r.Spend.Weeks[5] != 99 || r.Deploys.Weeks[5] != 1 || r.Escalations.Value != 1 ||
		!r.CIDuration.Has || r.CIDuration.Value != 500000 {
		t.Fatalf("sf/other = throughput %v spend %+v deploys %+v escalations %v ci %+v", r.Throughput.Value, r.Spend, r.Deploys, r.Escalations.Value, r.CIDuration)
	}
}

// Weeks are seven aligned buckets that end where the window does. A fact at
// the spark start opens bucket 0, a fact just before To closes bucket 6, and a
// fact at To belongs to none.
func TestWeekBucketsEndWhereTheWindowEnds(t *testing.T) {
	s := factorydtest.Store(t, "metrics")
	projectRoll(t, s, "sf/buckets", "e-0", "ce-0", utc(8, 24, 0, 0))
	projectRoll(t, s, "sf/buckets", "e-6", "ce-6", utc(10, 11, 23, 59))
	projectRoll(t, s, "sf/buckets", "e-x", "ce-x", utc(10, 12, 0, 0))
	r := reportOf(t, s, "sf/buckets")
	if r.Deploys.Value != 1 || r.Deploys.Weeks != [7]float64{1, 0, 0, 0, 0, 0, 1} {
		t.Fatalf("deploys = %+v", r.Deploys)
	}
}
