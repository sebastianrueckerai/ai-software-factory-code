package roll_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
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
		{At: rkAt(18, 0), Repository: rkDemo, Kind: factoryd.EventProductionReleased, Actor: "factoryd", Via: factoryd.ViaFactoryd,
			Detail: map[string]any{"how": "closed", "held_since": "2026-10-29T10:00:00Z", "hours": 8.0}},
		{At: rkAt(18, 0), Repository: rkCode, Kind: factoryd.EventProductionReleased, Actor: "factoryd", Via: factoryd.ViaFactoryd,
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

// The hold's end closes its ask first: a close that fails leaves the hold
// as it stood, and the next pass ends it.
func TestAHoldEndsOnceItsAskClosed(t *testing.T) {
	r, n := endedRig(t)
	r.s.intakeErr = errors.New("the database is gone")
	if err := r.k.Pass(context.Background()); err == nil || !strings.Contains(r.logs.String(), "release keeper: sf/demo-app: the database is gone") {
		t.Fatalf("Pass = %v, log %q; want the failed close returned and logged", err, r.logs.String())
	}
	if got := r.row(rkDemo).HeldSince; !got.Equal(rkAt(10, 0)) || len(r.released(rkDemo)) != 0 || len(r.reruns(rkDemo)) != 0 {
		t.Fatalf("held since %v, %d rows, job re-runs %v; want the hold as it stood", got, len(r.released(rkDemo)), r.reruns(rkDemo))
	}
	if state, _ := r.issueState(rkDemo, n); state == "closed" {
		t.Fatal("issue closed, want it open")
	}
	r.s.intakeErr = nil
	r.at(18, 1)
	r.pass()
	if got, want := r.row(rkDemo), (factoryd.Release{Repository: rkDemo, AsksAt: rkAt(9, 0)}); !rkSame(got, want) {
		t.Errorf("row %+v, want %+v", got, want)
	}
	rows := r.released(rkDemo)
	if len(rows) != 1 || rows[0].Detail["hours"] != rkAt(18, 1).Sub(rkAt(10, 0)).Hours() || !r.issueEnded(n, rkEndNote) || !slices.Equal(r.reruns(rkDemo), []int64{212}) {
		t.Errorf("rows %+v, job re-runs %v; want the hold ended once", rows, r.reruns(rkDemo))
	}
}

// An ask whose issue Forgejo refuses to close for good does not keep the
// hold: the refusal is logged, the hold ends, and the told promote job runs
// again. The ask ends closed in the store for the first sentence of its
// close, so the next hold files its own ask after its hours.
func TestAHoldEndsThoughItsAskCannotClose(t *testing.T) {
	r, n := endedRig(t)
	r.refuse(fmt.Sprintf("PATCH /api/v1/repos/%s/issues/%d", rkDemo, n), http.StatusNotFound)
	r.pass()
	if got, want := r.row(rkDemo), (factoryd.Release{Repository: rkDemo, AsksAt: rkAt(9, 0)}); !rkSame(got, want) {
		t.Errorf("row %+v, want %+v: the hold ended", got, want)
	}
	if len(r.released(rkDemo)) != 1 || !slices.Equal(r.reruns(rkDemo), []int64{212}) {
		t.Errorf("%d rows, job re-runs %v; want the release recorded and run 21's promote job run again", len(r.released(rkDemo)), r.reruns(rkDemo))
	}
	if !strings.Contains(r.logs.String(), "release keeper: sf/demo-app: Forgejo refused the ask's close for good: ") {
		t.Errorf("log %q, want the refused close said", r.logs.String())
	}
	const why = "No plan is open on main any more, so production goes ahead."
	got := r.taskOf("t-ask")
	if got.Status != "closed" || got.ClosingReason != why || got.FinishedAt == nil {
		t.Fatalf("ask %s for %q finished %v, want closed for %q", got.Status, got.ClosingReason, got.FinishedAt, why)
	}
	r.closeCard("t-ask", rkAt(18, 0))
	r.openPlan(rkDemo, "t-next", 13, rkAt(18, 30))
	r.at(18, 31)
	r.pass()
	r.now = rkAt(18, 30).Add(factoryd.HoldAskAfter)
	r.pass()
	card, ok, _ := r.s.ChainCard(context.Background(), rkDemo, factoryd.SourceProductionHeld)
	if !ok || card.ID == "t-ask" || card.Status != "waiting-agent" {
		t.Errorf("newest ask %s %s, want a new ask of the next hold waiting for its face", card.ID, card.Status)
	}
}

// The promote job is run again only for the commit the job was told held
// at, and only once the run of that commit has finished.
func TestThePromoteRunsAgainOnlyForTheToldCommit(t *testing.T) {
	ctx := context.Background()
	t.Run("a newer commit", func(t *testing.T) {
		r := newRkRig(t)
		r.endedHold(rkCommit)
		r.pushRun(rkDemo, 22, "e2e2e2e2e2", "success", rkJobs(22)...)
		r.pushRun(rkDemo, 21, rkCommit, "success", rkJobs(21)...)
		r.pass()
		if got := r.reruns(rkDemo); len(got) != 0 || r.row(rkDemo).ToldHeld != "" {
			t.Errorf("job re-runs %v, told held %q; want none and cleared: run 22 asks itself", got, r.row(rkDemo).ToldHeld)
		}
	})
	t.Run("a running run", func(t *testing.T) {
		r := newRkRig(t)
		r.endedHold(rkCommit)
		r.pushRun(rkDemo, 21, rkCommit, "running", rkJobs(21)...)
		r.pass()
		if got := r.reruns(rkDemo); len(got) != 0 || r.row(rkDemo).ToldHeld != rkCommit {
			t.Fatalf("job re-runs %v, told held %q; want none and kept while run 21 runs", got, r.row(rkDemo).ToldHeld)
		}
		repo := r.f.Repo(rkDemo)
		r.f.Edit(func() {
			for _, run := range repo.Actions.Runs {
				run.Status = "success"
			}
		})
		for _, at := range []int{1, 2} {
			r.at(18, at)
			r.pass()
		}
		if got := r.reruns(rkDemo); !slices.Equal(got, []int64{212}) || r.row(rkDemo).ToldHeld != "" {
			t.Errorf("job re-runs %v, told held %q; want run 21's promote job once, then cleared", got, r.row(rkDemo).ToldHeld)
		}
	})
	for _, c := range []struct {
		name   string
		status int
		log    string
	}{
		{"no re-run in Forgejo", http.StatusNotFound, "release keeper: sf/demo-app: job 212 of sf/demo-app: forgejo offers no re-run"},
		{"a re-run Forgejo refuses", http.StatusUnprocessableEntity, "release keeper: sf/demo-app: forgejo POST /api/v1/repos/sf/demo-app/actions/jobs/212/rerun: forgejo: refused"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, _ := endedRig(t)
			r.refuse("POST /api/v1/repos/sf/demo-app/actions/jobs/212/rerun", c.status)
			r.pass()
			if r.row(rkDemo).ToldHeld != "" {
				t.Errorf("told held %q, want one try, then cleared", r.row(rkDemo).ToldHeld)
			}
			if !strings.Contains(r.logs.String(), c.log) {
				t.Errorf("log %q, want the refused re-run said", r.logs.String())
			}
		})
	}
	t.Run("a re-run that fails", func(t *testing.T) {
		r, _ := endedRig(t)
		r.asked("sf/zed", rkAt(9, 0))
		r.openPlan("sf/zed", "t-zed", 9, rkAt(11, 0))
		r.refuse("POST /api/v1/repos/sf/demo-app/actions/jobs/212/rerun", http.StatusInternalServerError)
		if err := r.k.Pass(ctx); err == nil || !strings.HasPrefix(err.Error(), "sf/demo-app: ") {
			t.Errorf("Pass = %v, want sf/demo-app's failed re-run", err)
		}
		if got := r.row("sf/zed").HeldSince; !got.Equal(rkAt(11, 0)) {
			t.Errorf("sf/zed's clock %v, want 11:00: one repository's error stops no other", got)
		}
		if r.row(rkDemo).ToldHeld != rkCommit {
			t.Errorf("told held %q, want it kept for the next pass", r.row(rkDemo).ToldHeld)
		}
	})
	// a failed ask record leaves ToldHeld unwritten: the hold's end runs the
	// promote job of main's newest commit again, which asks again
	t.Run("told held unknown", func(t *testing.T) {
		r := newRkRig(t)
		r.endedHold("")
		r.pushRun(rkDemo, 21, rkCommit, "success", rkJobs(21)...)
		r.pass()
		r.at(18, 1)
		r.pass()
		if got := r.reruns(rkDemo); !slices.Equal(got, []int64{212}) {
			t.Errorf("job re-runs %v, want run 21's promote job once at the hold's end", got)
		}
	})
}
