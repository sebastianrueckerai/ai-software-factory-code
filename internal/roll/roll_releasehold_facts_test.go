package roll_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func rkPressRig(t *testing.T) *rkRig {
	r := newRkRig(t)
	r.pushRun(rkDemo, 21, rkCommit, "success", rkJobs(21)...)
	return r
}

func rkFact(at time.Time, actor, via string, detail map[string]any) kernel.Event {
	return kernel.Event{At: at, Repository: rkDemo, Kind: factoryd.EventProductionReleased, Actor: actor, Via: via, Detail: detail}
}

func rkFactsAre(got, want []kernel.Event) bool {
	return len(got) == len(want) && !slices.ContainsFunc(want, func(w kernel.Event) bool {
		return !slices.ContainsFunc(got, func(g kernel.Event) bool { return rkEventIs(g, w) })
	})
}

// A repository's holds are recorded with the instant each began: the first
// starts at the plans' first merge and ends naturally. The next ends by
// Deploy now, whose restart opens a third active interval. A project whose
// CI never asks /release is not held at all.
func TestEachHoldIsRecordedFromItsFirstMerge(t *testing.T) {
	ctx := context.Background()
	r := rkPressRig(t)
	r.demoPlan()
	r.openPlan(rkOther, "t-other", 5, rkAt(9, 0))
	start := rkAt(10, 30).Add(500 * time.Millisecond)
	if _, err := r.s.DB().Exec(`UPDATE tasks SET finished_at = $1 WHERE id IN ('t-a', 't-d')`, start); err != nil {
		t.Fatal(err)
	}
	r.at(11, 0)
	r.pass()
	if got := r.row(rkDemo).HeldSince; !got.Equal(start) {
		t.Fatalf("held since %v, want the first merge %v", got, start)
	}
	r.closePlan(rkDemo, "t-plan", rkAt(11, 30))
	r.now = start.Add(90 * time.Minute)
	r.pass()
	r.openPlan(rkDemo, "t-next", 13, rkAt(13, 0))
	r.at(13, 5)
	r.pass()
	if got := r.row(rkDemo).HeldSince; !got.Equal(rkAt(13, 0)) {
		t.Fatalf("held since %v, want 13:00", got)
	}
	r.at(15, 15)
	if commit, err := r.k.DeployNow(ctx, rkDemo, "sebastian", factoryd.ViaButton, "member"); err != nil || commit != rkCommit {
		t.Fatalf("DeployNow = %q, %v; want %s", commit, err, rkCommit)
	}
	r.at(15, 16)
	r.pass()

	want := []kernel.Event{
		rkFact(start.Add(90*time.Minute), "factoryd", factoryd.ViaFactoryd, map[string]any{"how": "closed", "held_since": "2026-10-29T10:30:00.5Z", "hours": 1.5}),
		rkFact(rkAt(15, 15), "sebastian", factoryd.ViaButton, map[string]any{"how": "deploy_now", "held_since": "2026-10-29T13:00:00Z", "hours": 2.25, "commit": rkCommit, "decider": "member"}),
	}
	if got := r.released(rkDemo); !rkFactsAre(got, want) {
		t.Errorf("production_released rows %+v, want %+v", got, want)
	}
	held, err := r.k.Hold(ctx, rkDemo)
	if err != nil || !held.Held() || !held.Since.Equal(rkAt(15, 15)) {
		t.Errorf("hold %+v, %v; want production held since 15:15", held, err)
	}
	if row := r.row(rkDemo); !row.HeldSince.Equal(rkAt(15, 15)) || row.DeployNow != rkCommit {
		t.Errorf("row %+v; want the open interval held since 15:15 at the deployed commit", row)
	}
	if row := r.row(rkOther); !row.HeldSince.IsZero() || !row.AsksAt.IsZero() || len(r.released(rkOther)) != 0 {
		t.Errorf("%s carries row %+v or a fact; want none: a project whose CI never asks /release is not held", rkOther, row)
	}
}

// One fact is kept per actual hold through the public paths alone, however
// often passes and presses repeat. A pass that finds a hold already ended
// writes no second row, and each new hold or Deploy now restart is its own
// interval.
func TestOneFactIsKeptPerHoldHoweverOftenPassesRepeat(t *testing.T) {
	ctx := context.Background()
	r := rkPressRig(t)
	r.demoPlan()
	r.openPlan(rkDemo, "t-zplan", 15, rkAt(10, 45))
	for m := 0; m < 3; m++ {
		r.at(11, m)
		r.pass()
	}
	if got := r.row(rkDemo).HeldSince; !got.Equal(rkAt(10, 0)) || len(r.released(rkDemo)) != 0 || len(r.asks(rkDemo)) != 0 {
		t.Fatalf("held since %v, %d facts, %d asks; want one clock at 10:00, no fact, no ask", got, len(r.released(rkDemo)), len(r.asks(rkDemo)))
	}
	r.closePlan(rkDemo, "t-plan", rkAt(17, 0))
	r.closePlan(rkDemo, "t-zplan", rkAt(17, 30))
	r.at(18, 0)
	r.pass()
	r.at(18, 1)
	r.pass()
	if n := len(r.released(rkDemo)); n != 1 {
		t.Fatalf("%d facts after the hold's end and a pass after it; want one", n)
	}
	r.openPlan(rkDemo, "t-next", 13, rkAt(18, 30))
	r.at(18, 31)
	r.pass()
	r.at(20, 30)
	if _, err := r.k.DeployNow(ctx, rkDemo, "sebastian", factoryd.ViaButton, "member"); err != nil {
		t.Fatal(err)
	}
	r.at(20, 45)
	if _, err := r.k.DeployNow(ctx, rkDemo, "sebastian", factoryd.ViaButton, "member"); err != nil {
		t.Fatal(err)
	}
	if got, want := r.row(rkDemo), (factoryd.Release{Repository: rkDemo, AsksAt: rkAt(9, 0), HeldSince: rkAt(20, 45), DeployNow: rkCommit}); !rkSame(got, want) {
		t.Fatalf("row %+v, want %+v: Deploy now restarted the clock", got, want)
	}
	r.closePlan(rkDemo, "t-next", rkAt(20, 50))
	r.at(21, 0)
	r.pass()
	r.at(21, 1)
	r.pass()

	want := []kernel.Event{
		rkFact(rkAt(18, 0), "factoryd", factoryd.ViaFactoryd, map[string]any{"how": "closed", "held_since": "2026-10-29T10:00:00Z", "hours": 8.0}),
		rkFact(rkAt(20, 30), "sebastian", factoryd.ViaButton, map[string]any{"how": "deploy_now", "held_since": "2026-10-29T18:30:00Z", "hours": 2.0, "commit": rkCommit, "decider": "member"}),
		rkFact(rkAt(20, 45), "sebastian", factoryd.ViaButton, map[string]any{"how": "deploy_now", "held_since": "2026-10-29T20:30:00Z", "hours": 0.25, "commit": rkCommit, "decider": "member"}),
		rkFact(rkAt(21, 0), "factoryd", factoryd.ViaFactoryd, map[string]any{"how": "closed", "held_since": "2026-10-29T20:45:00Z", "hours": 0.25}),
	}
	if got := r.released(rkDemo); !rkFactsAre(got, want) {
		t.Errorf("production_released rows %+v, want one per hold %+v", got, want)
	}
	if got, want := r.row(rkDemo), (factoryd.Release{Repository: rkDemo, AsksAt: rkAt(9, 0)}); !rkSame(got, want) {
		t.Errorf("row %+v, want %+v: the last hold ended with the repository unheld", got, want)
	}
}

// The production_released row and the releases change land together, and a
// write the store refuses is returned, never logged away. A refused pass
// ends nothing and the next pass ends it, and a refused press changes
// nothing and the next press lands its own interval once.
func TestARefusedFactWriteLeavesTheHoldStanding(t *testing.T) {
	ctx := context.Background()
	r := rkPressRig(t)
	r.demoPlan()
	r.at(11, 0)
	r.pass()
	if got := r.row(rkDemo).HeldSince; !got.Equal(rkAt(10, 0)) {
		t.Fatalf("held since %v, want the first merge 10:00", got)
	}
	r.closePlan(rkDemo, "t-plan", rkAt(17, 0))
	r.refuseFacts()
	r.at(18, 0)
	if err := r.k.Pass(ctx); err == nil || !strings.Contains(err.Error(), "production_released") {
		t.Fatalf("pass = %v, want the refused fact as the pass's error", err)
	}
	if got, want := r.row(rkDemo), (factoryd.Release{Repository: rkDemo, AsksAt: rkAt(9, 0), HeldSince: rkAt(10, 0)}); !rkSame(got, want) {
		t.Fatalf("row %+v, want %+v: the refused fact left the hold standing", got, want)
	}
	r.allowFacts()
	r.at(18, 5)
	r.pass()
	want := []kernel.Event{rkFact(rkAt(18, 5), "factoryd", factoryd.ViaFactoryd,
		map[string]any{"how": "closed", "held_since": "2026-10-29T10:00:00Z", "hours": (8*time.Hour + 5*time.Minute).Hours()})}
	if got := r.released(rkDemo); !rkFactsAre(got, want) {
		t.Fatalf("facts %+v, want the retried end once %+v", got, want)
	}
	if got, want := r.row(rkDemo), (factoryd.Release{Repository: rkDemo, AsksAt: rkAt(9, 0)}); !rkSame(got, want) {
		t.Fatalf("row %+v, want %+v: the retry ended the hold", got, want)
	}

	r.openPlan(rkDemo, "t-next", 13, rkAt(18, 30))
	r.at(18, 31)
	r.pass()
	r.refuseFacts()
	r.at(20, 30)
	commit, err := r.k.DeployNow(ctx, rkDemo, "sebastian", factoryd.ViaButton, "member")
	if err == nil || !strings.Contains(err.Error(), "production_released") || commit != "" {
		t.Fatalf("DeployNow = %q, %v; want no commit and the refused fact as the press's error", commit, err)
	}
	if got, want := r.row(rkDemo), (factoryd.Release{Repository: rkDemo, AsksAt: rkAt(9, 0), HeldSince: rkAt(18, 30)}); !rkSame(got, want) {
		t.Fatalf("row %+v, want %+v: the refused press changed nothing", got, want)
	}
	r.allowFacts()
	r.at(20, 40)
	if commit, err := r.k.DeployNow(ctx, rkDemo, "sebastian", factoryd.ViaButton, "member"); err != nil || commit != rkCommit {
		t.Fatalf("DeployNow = %q, %v; want %s", commit, err, rkCommit)
	}
	want = append(want, rkFact(rkAt(20, 40), "sebastian", factoryd.ViaButton,
		map[string]any{"how": "deploy_now", "held_since": "2026-10-29T18:30:00Z", "hours": (2*time.Hour + 10*time.Minute).Hours(), "commit": rkCommit, "decider": "member"}))
	if got := r.released(rkDemo); !rkFactsAre(got, want) {
		t.Fatalf("facts %+v, want one row per hold %+v", got, want)
	}
	if got, want := r.row(rkDemo), (factoryd.Release{Repository: rkDemo, AsksAt: rkAt(9, 0), HeldSince: rkAt(20, 40), DeployNow: rkCommit}); !rkSame(got, want) {
		t.Fatalf("row %+v, want %+v: the retried press restarted the clock at the commit", got, want)
	}
}
