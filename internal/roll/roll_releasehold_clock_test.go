package roll_test

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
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

// Hold answers what holds production now: the clock's start as the first
// merge until a pass wrote it, a Deploy now's window, and nothing for a
// repository whose CI never asks.
func TestHoldNamesWhatHoldsProduction(t *testing.T) {
	ctx := context.Background()
	r := newRkRig(t)
	r.demoPlan()
	r.openPlan(rkOther, "t-other", 5, rkAt(9, 0))
	h, err := r.k.Hold(ctx, rkDemo)
	if err != nil || !h.Since.Equal(rkAt(10, 0)) || len(h.Groups) != 1 || h.Groups[0].Plan != "t-plan" {
		t.Fatalf("Hold before a pass = %+v, %v; want plan t-plan since 10:00", h, err)
	}
	if _, err := r.s.PutReleaseHold(ctx, rkDemo, rkAt(9, 30), time.Time{}, time.Time{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	if h, err := r.k.Hold(ctx, rkDemo); err != nil || !h.Since.Equal(rkAt(9, 30)) {
		t.Errorf("Hold = %+v, %v; want the row's clock 09:30", h, err)
	}
	if h, err := r.k.Hold(ctx, rkOther); err != nil || !reflect.DeepEqual(h, factoryd.Hold{}) {
		t.Errorf("Hold(%s) = %+v, %v; want zero: its CI never asked", rkOther, h, err)
	}
	r.openPlan(rkCode, "t-code", 7, rkAt(9, 40))
	if h, err := r.k.Hold(ctx, rkCode); err != nil || !h.Since.Equal(rkAt(9, 40)) || !h.Held() {
		t.Errorf("Hold(own) = %+v, %v; want held since 09:40", h, err)
	}
	if err := r.s.SetDeployNow(ctx, rkDemo, rkCommit, rkAt(11, 30), kernel.Event{}); err != nil {
		t.Fatal(err)
	}
	if h, err := r.k.Hold(ctx, rkDemo); err != nil || h.DeployNow != rkCommit || !h.DeployAt.Equal(rkAt(11, 30)) {
		t.Errorf("Hold with a standing window = %+v, %v; want %s pressed at 11:30", h, err, rkCommit)
	}
	if err := r.s.ClearDeployNow(ctx, rkDemo, rkCommit); err != nil {
		t.Fatal(err)
	}
	if h, err := r.k.Hold(ctx, rkDemo); err != nil || h.DeployNow != "" || !h.DeployAt.IsZero() {
		t.Errorf("Hold after the window spent = %+v, %v; want no release standing", h, err)
	}
}

// A time the pass writes reads back equal: Postgres keeps microseconds, so
// a nanosecond time reads back cut and one cut to them reads back whole.
func TestReleaseTimesKeepMicroseconds(t *testing.T) {
	ctx := context.Background()
	r := newRkRig(t)
	at := time.Date(2026, 10, 29, 16, 0, 0, 123456789, time.UTC)
	for _, c := range []struct {
		repository string
		write      time.Time
		equal      bool
	}{{"sf/nano", at, false}, {"sf/micro", at.Truncate(time.Microsecond), true}} {
		if _, err := r.s.PutReleaseHold(ctx, c.repository, c.write, c.write, time.Time{}, time.Time{}); err != nil {
			t.Fatal(err)
		}
		got := r.row(c.repository).AskedAt
		if got.Equal(c.write) != c.equal || !got.Equal(at.Truncate(time.Microsecond)) {
			t.Errorf("%s: wrote %s, read %s; want it equal %v, cut to microseconds", c.repository, c.write.Format(time.RFC3339Nano), got.Format(time.RFC3339Nano), c.equal)
		}
	}
}
