package metrics_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// Diff size is the median of the window's done cards' files, insertions and
// deletions; a card without a measured diff (0 files) stays out.
func TestDiffSizeIsTheMedianOfMeasuredDoneCards(t *testing.T) {
	s := freshStore(t)
	put(t, s, card{id: "a", repo: "sf/code", created: utc(9, 30, 8, 0), finished: utc(10, 2, 9, 0), files: 3, insertions: 120, deletions: 40})
	put(t, s, card{id: "b", repo: "sf/code", created: utc(10, 7, 8, 0), finished: utc(10, 8, 9, 0), files: 9, insertions: 240, deletions: 95})
	put(t, s, card{id: "unmeasured", repo: "sf/code", created: utc(10, 1, 8, 0), finished: utc(10, 3, 9, 0)})
	put(t, s, card{id: "c", repo: "sf/code", created: utc(9, 19, 8, 0), finished: utc(9, 20, 9, 0), files: 5, insertions: 80, deletions: 20})
	put(t, s, card{id: "o", repo: "sf/other", created: utc(10, 1, 8, 0), finished: utc(10, 3, 9, 0), files: 70, insertions: 7000, deletions: 700})
	r := reportOf(t, s, "sf/code")
	// two measured cards: the medians are the means of 3 and 9, 120 and 240, 40 and 95
	want := factoryd.DiffSize{Files: 6, Insertions: 180, Deletions: 67.5, Prev: [3]float64{5, 80, 20}, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 5, 0, 3, 9}}
	if r.DiffSize != want {
		t.Fatalf("diff size = %+v, want %+v", r.DiffSize, want)
	}
}
