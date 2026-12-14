package roll_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// The hold's clock starts at the plan's first merge and the keeper holds
// the factory's own repository without an ask of /release. A project whose
// CI never asks /release is not held at all.
func TestTheClockStartsAtTheFirstMerge(t *testing.T) {
	r := newRkRig(t)
	r.demoPlan()
	r.openPlan(rkOther, "t-other", 5, rkAt(9, 0))
	r.openPlan(rkCode, "t-code", 7, rkAt(9, 40))
	r.pass()
	if got, want := r.row(rkDemo), (factoryd.Release{Repository: rkDemo, AsksAt: rkAt(9, 0), HeldSince: rkAt(10, 0)}); !rkSame(got, want) {
		t.Errorf("%s's row %+v, want %+v: the clock starts at the first merge", rkDemo, got, want)
	}
	if got, want := r.row(rkCode), (factoryd.Release{Repository: rkCode, HeldSince: rkAt(9, 40)}); !rkSame(got, want) {
		t.Errorf("%s's row %+v, want %+v: Own is held with no ask of /release", rkCode, got, want)
	}
	if got := r.row(rkOther); !got.HeldSince.IsZero() {
		t.Errorf("%s's row %+v, want none: its CI never asked /release", rkOther, got)
	}
	if got := r.asks(rkDemo); len(got) != 0 {
		t.Errorf("asks %+v, want none an hour into the hold", got)
	}
}
