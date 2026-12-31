package roll_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const rkEndNote = "No plan is open on main any more, so production goes ahead. Closing this issue."

// endedRig is endedHold with run 21 of main a success, its promote job
// being 212, and the plan of the hold closed at 11:30.
func endedRig(t *testing.T) (*rkRig, int64) {
	r := newRkRig(t)
	n := r.endedHold(rkCommit)
	r.pushRun(rkDemo, 21, rkCommit, "success", rkJobs(21)...)
	return r, n
}

func (r *rkRig) issueEnded(n int64, notes ...string) bool {
	state, comments := r.issueState(rkDemo, n)
	return state == "closed" && slices.Equal(comments, notes)
}

// When the plan of the hold has closed, the pass ends the hold, closes the
// ask with the end note, records what it released, and runs the promote job
// of the told commit again, once. Own's repository is the roller's: its
// hold ends, nothing of its is run again.
func TestAHoldEndsAndTheToldPromoteJobRunsAgain(t *testing.T) {
	r, n := endedRig(t)
	r.openPlan(rkCode, "t-code", 7, rkAt(9, 40))
	if _, err := r.s.PutReleaseHold(context.Background(), rkCode, rkAt(9, 40), time.Time{}, time.Time{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	r.closePlan(rkCode, "t-code", rkAt(11, 30))
	r.pass()
	if got := r.reruns(rkDemo); !slices.Equal(got, []int64{212}) {
		t.Errorf("job re-runs %v, want only run 21's promote job", got)
	}
	if got, want := r.row(rkDemo), (factoryd.Release{Repository: rkDemo, AsksAt: rkAt(9, 0)}); !rkSame(got, want) {
		t.Errorf("row %+v, want %+v", got, want)
	}
	if !r.issueEnded(n, rkEndNote) {
		state, comments := r.issueState(rkDemo, n)
		t.Errorf("issue #%d %s with %q; want it closed with the end note", n, state, comments)
	}
	rows := append(r.released(rkDemo), r.released(rkCode)...)
	if len(rows) != 2 {
		t.Fatalf("production_released rows %+v, want one per ended hold", rows)
	}
	for _, want := range []kernel.Event{
		{At: rkAt(18, 0), Repository: rkDemo, Kind: kernel.EventProductionReleased, Actor: "factoryd", Via: kernel.ViaFactoryd,
			Detail: map[string]any{"how": "closed", "held_since": "2026-10-29T10:00:00Z", "hours": 8.0}},
		{At: rkAt(18, 0), Repository: rkCode, Kind: kernel.EventProductionReleased, Actor: "factoryd", Via: kernel.ViaFactoryd,
			Detail: map[string]any{"how": "closed", "held_since": "2026-10-29T09:40:00Z", "hours": rkAt(18, 0).Sub(rkAt(9, 40)).Hours()}},
	} {
		i := slices.IndexFunc(rows, func(e kernel.Event) bool { return e.Repository == want.Repository })
		if i < 0 || !rkEventIs(rows[i], want) {
			t.Errorf("rows %+v, want one %+v", rows, want)
		}
	}
	r.at(18, 1)
	r.pass()
	if got := r.reruns(rkDemo); len(got) != 1 || len(r.released(rkDemo)) != 1 {
		t.Errorf("job re-runs %v, %d rows after a second pass; want nothing more", got, len(r.released(rkDemo)))
	}
}

// The end of a hold promotes no run that is red, which a repair or main's next
// commit answers, and none whose roll of prod was taken back, though it is green:
// a newer run overtook it. A roll that another run had taken back says nothing.
// The hold ends all the same, and nothing is left told.
func TestTheEndOfAHoldPromotesOnlyARunThatMayStillGoToProd(t *testing.T) {
	short := rkCommit[:7]
	for name, tc := range map[string]struct {
		status, deploy string
		want           []int64
	}{
		"a red run":                       {"failure", "Revert the roll of prod to " + short, nil},
		"a red run that never rolled":     {"failure", "", nil},
		"a green run that was taken back": {"success", "Revert the roll of prod to " + short, nil},
		"another run was taken back":      {"success", "Revert the roll of prod to 1234567", []int64{212}},
		"prod runs an earlier commit":     {"success", "Keep prod at 1234567", []int64{212}},
	} {
		for _, told := range []string{rkCommit, ""} {
			t.Run(name+", told "+told, func(t *testing.T) {
				r := newRkRig(t)
				r.endedHold(told)
				r.pushRun(rkDemo, 21, rkCommit, tc.status, rkJobs(21)...)
				if tc.deploy != "" {
					r.f.Commit(rkDemo, "deploy", tc.deploy, map[string]string{"deploy/prod/kustomization.yaml": "digest: x\n"})
				}
				r.pass()
				if got := r.reruns(rkDemo); !slices.Equal(got, tc.want) {
					t.Errorf("job re-runs %v, want %v", got, tc.want)
				}
				if row := r.row(rkDemo); row.ToldHeld != "" || !row.HeldSince.IsZero() {
					t.Errorf("row %+v, want the hold ended and nothing told", row)
				}
			})
		}
	}
}
