package roll_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// heldRig is endedRig with the plan open again, 12:00, and run 21 the head
// of main.
func heldRig(t *testing.T) (*rkRig, int64) {
	r, n := endedRig(t)
	r.reopenPlan("t-plan")
	r.at(12, 0)
	return r, n
}

// Deploy now writes the commit, the clock's restart, the cleared ask and the
// ended hold's fact together, closes the standing ask with a note, and the
// next pass runs the promote job of the released commit's run again while
// the plan is open. It refuses a repository nothing holds, and a repository
// whose main has no push run.
func TestDeployNowReleasesMainAndRunsThePromoteAgain(t *testing.T) {
	ctx := context.Background()
	r, n := heldRig(t)
	commit, err := r.k.DeployNow(ctx, rkDemo, "sebastian", kernel.ViaButton, "member")
	if err != nil || commit != rkCommit {
		t.Fatalf("DeployNow = %q, %v; want %s", commit, err, rkCommit)
	}
	want := factoryd.Release{Repository: rkDemo, AsksAt: rkAt(9, 0), HeldSince: rkAt(12, 0), ToldHeld: rkCommit, DeployNow: rkCommit}
	if got := r.row(rkDemo); !rkSame(got, want) {
		t.Errorf("row %+v, want %+v", got, want)
	}
	note := "sebastian chose Deploy now: main at commit 9d9d9d9 goes to production. Closing this issue."
	if !r.issueEnded(n, note) {
		state, comments := r.issueState(rkDemo, n)
		t.Errorf("issue #%d %s with %q; want it closed with %q", n, state, comments, note)
	}
	rows := r.released(rkDemo)
	wantRow := kernel.Event{At: rkAt(12, 0), Repository: rkDemo, Kind: kernel.EventProductionReleased, Actor: "sebastian", Via: kernel.ViaButton,
		Detail: map[string]any{"how": "deploy_now", "held_since": "2026-10-29T10:00:00Z", "hours": 2.0, "commit": rkCommit, "decider": "member"}}
	if len(rows) != 1 || !rkEventIs(rows[0], wantRow) {
		t.Errorf("rows %+v, want %+v", rows, wantRow)
	}

	r.at(12, 1)
	r.pass()
	if got := r.reruns(rkDemo); !slices.Equal(got, []int64{212}) || r.row(rkDemo).ToldHeld != "" {
		t.Errorf("job re-runs %v, told held %q; want run 21's promote job run again while the plan is open", got, r.row(rkDemo).ToldHeld)
	}
	if got := r.row(rkDemo).AskedAt; !got.IsZero() {
		t.Errorf("AskedAt %v, want no ask", got)
	}

	if _, err := r.k.DeployNow(ctx, rkOther, "sebastian", kernel.ViaButton, "member"); !errors.Is(err, factoryd.ErrNotHeld) {
		t.Errorf("DeployNow(%s) = %v, want ErrNotHeld", rkOther, err)
	}
}

// Deploy now refuses while main's newest push run concluded red, failure or
// cancelled: nothing is written, closed or recorded. A run still running is
// taken.
func TestDeployNowRefusesARedMain(t *testing.T) {
	for _, status := range []string{"failure", "cancelled", "running"} {
		t.Run(status, func(t *testing.T) {
			r, n := heldRig(t)
			r.pushRun(rkDemo, 22, "e2e2e2e2e2", status, rkJobs(22)...)
			commit, err := r.k.DeployNow(context.Background(), rkDemo, "sebastian", kernel.ViaButton, "member")
			if status == "running" {
				if err != nil || commit != "e2e2e2e2e2" {
					t.Fatalf("DeployNow = %q, %v; want the running head e2e2e2e2e2 taken", commit, err)
				}
				return
			}
			var red factoryd.ErrMainRed
			if !errors.As(err, &red) || red.Commit != "e2e2e2e2e2" || commit != "" {
				t.Fatalf("DeployNow = %q, %v; want ErrMainRed of e2e2e2e2e2", commit, err)
			}
			if got := r.row(rkDemo); got.DeployNow != "" || !got.HeldSince.Equal(rkAt(10, 0)) {
				t.Errorf("row %+v, want the hold since 10:00 with no Deploy now", got)
			}
			if state, comments := r.issueState(rkDemo, n); state == "closed" || len(comments) != 0 || len(r.released(rkDemo)) != 0 {
				t.Errorf("issue %s with %q, %d rows; want the ask open and nothing recorded", state, comments, len(r.released(rkDemo)))
			}
		})
	}
}

// A Deploy now outlives a move of main while the plan is open. The next pass
// runs the promote job of the released commit's newest run, and waits while
// that run runs.
func TestDeployNowOutlivesAMoveOfMain(t *testing.T) {
	for _, c := range []struct {
		name   string
		status string // of run 21, the released commit's; "" for a run Forgejo no longer lists
		reruns []int64
		told   string
	}{
		{"the released run done", "success", []int64{212}, ""},
		{"the released run running", "running", nil, rkCommit},
		{"the released run not read", "", nil, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, _ := heldRig(t)
			if _, err := r.k.DeployNow(context.Background(), rkDemo, "sebastian", kernel.ViaButton, "member"); err != nil {
				t.Fatal(err)
			}
			repo := r.f.Repo(rkDemo)
			r.f.Edit(func() {
				repo.Actions.Runs = nil
			})
			r.pushRun(rkDemo, 22, "e2e2e2e2e2", "running", rkJobs(22)...)
			if c.status != "" {
				r.pushRun(rkDemo, 21, rkCommit, c.status, rkJobs(21)...)
			}
			r.at(12, 1)
			r.pass()
			if got := r.reruns(rkDemo); !slices.Equal(got, c.reruns) || r.row(rkDemo).ToldHeld != c.told {
				t.Errorf("job re-runs %v, told held %q; want %v and %q", got, r.row(rkDemo).ToldHeld, c.reruns, c.told)
			}
		})
	}
}
