package metrics_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
)

// Deploys are the project rolls a week holds (the last bucket answers, the
// one before is the previous); lead time runs from a card's first merge event
// to the roll of its merge commit, a roll without a commit counts as a deploy
// only.
func TestDeploysCountPerWeekAndLeadTimeRunsFromTheMerge(t *testing.T) {
	s := factorydtest.Store(t, "metrics")
	lead := func(id string, month, day, mins int) {
		merge := utc(month, day, 9, 0)
		put(t, s, card{id: id, repo: "sf/code", mergeCommit: "mc-" + id, created: merge, finished: merge})
		merged(t, s, "sf/code", id, merge)
		projectRoll(t, s, "sf/code", "d-"+id, "mc-"+id, merge.Add(time.Duration(mins)*time.Minute))
	}
	lead("m0", 8, 25, 21)                                         // b0
	lead("m1", 9, 20, 30)                                         // b3, previous window
	lead("m2", 9, 25, 46)                                         // b4, previous window
	lead("m3", 10, 1, 60)                                         // b5
	lead("m4", 10, 7, 61)                                         // b6
	projectRoll(t, s, "sf/code", "d-bare", "", utc(10, 8, 12, 0)) // b6, no commit
	r := reportOf(t, s, "sf/code")
	same(t, "deploys", r.Deploys, metrics.Figure{Value: 2, Prev: 1, Has: true, PrevHas: true, Weeks: [7]float64{1, 0, 0, 1, 1, 1, 2}})
	// window median of 60 and 61 minutes is 60.5, previous of 30 and 46 is 38
	same(t, "lead time", r.LeadTime, metrics.Figure{Value: 60.5 * minute, Prev: 38 * minute, Has: true, PrevHas: true,
		Weeks: [7]float64{21 * minute, 0, 0, 30 * minute, 46 * minute, 60 * minute, 61 * minute}})
}
