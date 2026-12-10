package metrics_test

import (
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// Deploys are the project rolls a week holds (the last bucket answers, the
// one before is the previous); lead time runs from a card's first merge event
// to the roll of its merge commit, a roll without a commit counts as a deploy
// only.
func TestDeploysCountPerWeekAndLeadTimeRunsFromTheMerge(t *testing.T) {
	s := freshStore(t)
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
	wantFigure(t, "deploys", r.Deploys, factoryd.Figure{Value: 2, Prev: 1, Has: true, PrevHas: true, Weeks: [7]float64{1, 0, 0, 1, 1, 1, 2}})
	// window median of 60 and 61 minutes is 60.5, previous of 30 and 46 is 38
	wantFigure(t, "lead time", r.LeadTime, factoryd.Figure{Value: 60.5 * minute, Prev: 38 * minute, Has: true, PrevHas: true,
		Weeks: [7]float64{21 * minute, 0, 0, 30 * minute, 46 * minute, 60 * minute, 61 * minute}})
}

// Cards done in the window, by created to finished: throughput counts, the
// card cycle is the median, change failure the reverted share. A failed card, a
// chat task and a roll card are no delivered card.
//
//	a  Sep 30 08:00 -> Oct 2 12:00, 52 h, reverted Oct 3
//	b  Oct 1 08:00  -> Oct 2 08:00, 24 h
//	c  Oct 6 08:00  -> Oct 7 20:00, 36 h
//	d  Oct 8 09:00  -> Oct 8 21:00, 12 h, reverted Oct 9
//	e  Sep 18 08:00 -> Sep 20 10:00, 50 h, reverted Sep 22 (previous window)
func TestDoneCardsFeedThroughputCycleAndChangeFailure(t *testing.T) {
	s := freshStore(t)
	put(t, s, card{id: "a", repo: "sf/code", created: utc(9, 30, 8, 0), finished: utc(10, 2, 12, 0), reverted: utc(10, 3, 10, 0)})
	put(t, s, card{id: "b", repo: "sf/code", created: utc(10, 1, 8, 0), finished: utc(10, 2, 8, 0)})
	put(t, s, card{id: "c", repo: "sf/code", created: utc(10, 6, 8, 0), finished: utc(10, 7, 20, 0)})
	put(t, s, card{id: "d", repo: "sf/code", created: utc(10, 8, 9, 0), finished: utc(10, 8, 21, 0), reverted: utc(10, 9, 9, 0)})
	put(t, s, card{id: "e", repo: "sf/code", created: utc(9, 18, 8, 0), finished: utc(9, 20, 10, 0), reverted: utc(9, 22, 9, 0)})
	put(t, s, card{id: "x-failed", repo: "sf/code", status: "failed", created: utc(10, 1, 8, 0), finished: utc(10, 3, 8, 0), reverted: utc(10, 4, 8, 0)})
	put(t, s, card{id: "x-chat", repo: "sf/code", kind: "chat", created: utc(10, 1, 8, 0), finished: utc(10, 3, 8, 0)})
	put(t, s, card{id: "x-roll", repo: "sf/code", source: "roll", created: utc(10, 1, 8, 0), finished: utc(10, 3, 8, 0)})
	put(t, s, card{id: "x-other", repo: "sf/other", created: utc(10, 1, 8, 0), finished: utc(10, 3, 8, 0)})
	r := reportOf(t, s, "sf/code")
	wantFigure(t, "throughput", r.Throughput, factoryd.Figure{Value: 4, Prev: 1, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 1, 0, 2, 2}})
	// the window's median of 12, 24, 36, 52 h is 30 h
	wantFigure(t, "card cycle", r.CardCycle, factoryd.Figure{Value: 30 * hour, Prev: 50 * hour, Has: true, PrevHas: true,
		Weeks: [7]float64{0, 0, 0, 50 * hour, 0, 38 * hour, 24 * hour}})
	wantFigure(t, "change failure", r.ChangeFailure, factoryd.Figure{Value: 0.5, Prev: 1, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 1, 0, 0.5, 0.5}})
}

// A reverted card an alert refiled at the revert instant is refiled; the other
// reverts are bare. The weeks count reverts by their instant; a reverted card
// that is no done card counts nowhere.
func TestRevertedCardsSplitIntoRefiledAndBare(t *testing.T) {
	s := freshStore(t)
	put(t, s, card{id: "a", repo: "sf/code", created: utc(9, 30, 8, 0), finished: utc(10, 2, 12, 0), reverted: utc(10, 3, 10, 0), fingerprint: "fp-a"})
	alertRow(t, s, "alert", "a", utc(10, 3, 10, 0), "fp-a")
	put(t, s, card{id: "d", repo: "sf/code", created: utc(10, 8, 9, 0), finished: utc(10, 8, 21, 0), reverted: utc(10, 9, 9, 0), fingerprint: "fp-d"})
	alertRow(t, s, "alert", "d", utc(10, 8, 9, 0), "fp-d") // raised before the revert: no refile
	put(t, s, card{id: "e", repo: "sf/code", created: utc(9, 18, 8, 0), finished: utc(9, 20, 10, 0), reverted: utc(9, 22, 9, 0)})
	put(t, s, card{id: "x", repo: "sf/code", status: "failed", created: utc(10, 1, 8, 0), finished: utc(10, 3, 8, 0), reverted: utc(10, 4, 8, 0)})
	r := reportOf(t, s, "sf/code")
	want := factoryd.RevertedRefiled{Reverted: 1, Refiled: 1, Prev: [2]float64{1, 0}, Has: true, Weeks: [7]float64{0, 0, 0, 0, 1, 1, 1}}
	if r.RevertedRefiled != want {
		t.Fatalf("reverted/refiled = %+v, want %+v", r.RevertedRefiled, want)
	}
}

// Time to restore is an alert to the done fix card of its fingerprint; an
// empty fingerprint pairs with nothing and a fix that is not done yet has
// restored nothing.
func TestTimeToRestoreRunsFromTheAlertToTheDoneFix(t *testing.T) {
	s := freshStore(t)
	put(t, s, card{id: "origin", repo: "sf/code", created: utc(9, 1, 8, 0), finished: utc(9, 2, 8, 0)})
	alertRow(t, s, "alert", "origin", utc(10, 6, 8, 0), "fp-1")
	put(t, s, card{id: "fix-1", repo: "sf/code", fingerprint: "fp-1", created: utc(10, 6, 9, 0), finished: utc(10, 6, 21, 0)})
	alertRow(t, s, "alert", "origin", utc(10, 7, 8, 0), "")
	put(t, s, card{id: "fix-bare", repo: "sf/code", created: utc(10, 7, 9, 0), finished: utc(10, 7, 10, 0)})
	alertRow(t, s, "alert", "origin", utc(10, 7, 9, 0), "fp-3")
	put(t, s, card{id: "fix-3", repo: "sf/code", status: "merged", fingerprint: "fp-3", created: utc(10, 7, 9, 30), finished: utc(10, 7, 12, 0)})
	alertRow(t, s, "alert", "origin", utc(9, 15, 8, 0), "fp-p")
	put(t, s, card{id: "fix-p", repo: "sf/code", fingerprint: "fp-p", created: utc(9, 15, 9, 0), finished: utc(9, 20, 10, 0)})
	r := reportOf(t, s, "sf/code")
	// 13 h in the window; 122 h in the previous window
	wantFigure(t, "time to restore", r.TimeToRestore, factoryd.Figure{Value: 13 * hour, Prev: 122 * hour, Has: true, PrevHas: true,
		Weeks: [7]float64{0, 0, 0, 122 * hour, 0, 0, 13 * hour}})
}
