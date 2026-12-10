package metrics_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// CI duration is the median run, push to finish, by the push instant.
func TestCIDurationIsTheMedianRun(t *testing.T) {
	s := freshStore(t)
	for i, run := range []struct {
		pushed [3]int
		ms     int64
	}{
		{[3]int{10, 2, 10}, 240000}, {[3]int{10, 6, 9}, 300000}, {[3]int{10, 7, 9}, 330000},
		{[3]int{9, 16, 9}, 200000}, {[3]int{9, 19, 9}, 210000}, {[3]int{9, 22, 9}, 220000},
	} {
		ciRun(t, s, "sf/code", "c"+string(rune('a'+i)), utc(run.pushed[0], run.pushed[1], run.pushed[2], 0), run.ms)
	}
	ciRun(t, s, "sf/other", "co", utc(10, 2, 9, 0), 500000)
	r := reportOf(t, s, "sf/code")
	// window 240, 300, 330 s -> 300; b6 holds 300 and 330 -> 315; previous 200, 210, 220 -> 210
	wantFigure(t, "ci duration", r.CIDuration, factoryd.Figure{Value: 300000, Prev: 210000, Has: true, PrevHas: true,
		Weeks: [7]float64{0, 0, 0, 205000, 220000, 240000, 315000}})
}
