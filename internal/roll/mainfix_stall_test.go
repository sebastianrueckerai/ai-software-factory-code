package roll_test

import (
	"net/http"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A run Forgejo left blocked behind a job its zombie sweep failed is main's
// red after stallGrace without a change.
func TestABlockedRunBehindAFailedJobIsRedAfterTheGrace(t *testing.T) {
	w := mfNewWorld(t)
	w.Run("success", w.Commit("one"), mfJob("check", "success", 1, "ok"))
	stalled := w.Run("blocked", w.Commit("two"), mfJob("check", "failure", 1, "boom"), mfJob("image", "blocked", 1, ""))
	w.Client.HTTP = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	synctest.Test(t, func(t *testing.T) {
		w.Polls(1)
		if _, ok := w.Pause(); ok {
			t.Fatal("a run blocked a moment paused the queue")
		}
		time.Sleep(6 * time.Minute)
		w.Polls(1)
	})
	if _, ok := w.Pause(); !ok || stalled.Jobs[0].Attempt != 2 {
		t.Fatalf("pause %v, attempt %d; want the stalled run worked as a red", ok, stalled.Jobs[0].Attempt)
	}
}

// A stalled run whose pause has a card that ended asks again, as any red run
// does: the red main card that a human closed, and the repair card that merged
// while the stalled run keeps the merge's own run from starting.
func TestAStalledRunWhosePauseHasNoOpenCardAsks(t *testing.T) {
	closed := time.Date(1999, 12, 31, 23, 29, 0, 0, time.UTC) // 31 minutes before the bubble's clock starts
	for name, card := range map[string]kernel.Task{
		"a human closed the card": {Source: kernel.SourceStillRed, Kind: "human", Status: "waiting-human"},
		"the repair card merged":  {Source: kernel.SourceMainFix, Status: "merged"},
	} {
		t.Run(name, func(t *testing.T) {
			w := mfNewWorld(t)
			bad := w.Commit("bad")
			stalled := w.Run("blocked", bad, mfJob("check", "failure", 2, "boom"), mfJob("image", "blocked", 1, ""))
			fix := w.Card(card)
			if _, err := w.S.DB().ExecContext(t.Context(), `UPDATE tasks SET status = CASE WHEN kind = 'human' THEN 'done' ELSE status END, finished_at = $2 WHERE id = $1`, fix.ID, closed); err != nil {
				t.Fatal(err)
			}
			w.PauseOf(stalled, bad, time.Now().Add(-time.Hour), fix.ID, "")
			w.Client.HTTP = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
			synctest.Test(t, func(t *testing.T) {
				w.Polls(1)
				time.Sleep(6 * time.Minute)
				w.Polls(1)
			})
			p, _ := w.Pause()
			if ask := w.Task(p.FixTask); ask.ID == fix.ID || ask.Source != kernel.SourceStillRed || kernel.Final(ask.Status) {
				t.Fatalf("pause %+v on card %+v, want a new open red main card", p, ask)
			}
		})
	}
}

// A runner that dies in silence while the pause has a card already gets the one
// re-run from staging too: the card works on another red, and prod can hold an
// unjudged image. The card stays the pause's. A second death adds no re-run, and
// an ordinary red beside a card at work gets none.
func TestADeadRunnerBesideACardIsReRunFromStagingOnce(t *testing.T) {
	for name, tc := range map[string]struct {
		card   kernel.Task
		status string
		want   []int64
	}{
		"the repair card works":  {kernel.Task{Source: kernel.SourceMainFix, Status: "running"}, "blocked", []int64{2, 2, 2, 2}},
		"the repair card merged": {kernel.Task{Source: kernel.SourceMainFix, Status: "merged"}, "blocked", []int64{2, 2, 2, 2}},
		"a human has the card":   {kernel.Task{Source: kernel.SourceStillRed, Kind: "human", Status: "waiting-human"}, "blocked", []int64{2, 2, 2, 2}},
		"no dead runner":         {kernel.Task{Source: kernel.SourceMainFix, Status: "running"}, "failure", []int64{1, 1, 1, 1}},
	} {
		t.Run(name, func(t *testing.T) {
			w := mfNewWorld(t)
			old := w.Commit("bad")
			red := w.Run("failure", old, mfJob("check", "failure", 2, "boom"))
			fix := w.Card(tc.card)
			w.PauseOf(red, old, time.Now().Add(-time.Hour), fix.ID, "")
			statuses := []string{"success", "success", "failure", tc.status}
			var jobs []forgetest.Job
			for i, job := range []string{"staging", "smoke", "promote", "revert"} {
				j := mfJob(job, statuses[i], 1, "gone\n")
				j.Needs = [][]string{nil, {"staging"}, {"staging", "smoke"}, {"staging", "smoke", "promote"}}[i]
				jobs = append(jobs, j)
			}
			dead := w.Run(tc.status, w.Commit("next"), jobs...)
			w.Client.HTTP = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
			polls := func() (attempts []int64) {
				synctest.Test(t, func(*testing.T) {
					w.Polls(1)
					time.Sleep(90 * time.Second)
					w.Polls(1)
				})
				for _, j := range dead.Jobs {
					attempts = append(attempts, j.Attempt)
				}
				return attempts
			}
			if got := polls(); !slices.Equal(got, tc.want) {
				t.Fatalf("attempts of staging, smoke, promote, revert: %v, want %v", got, tc.want)
			}
			if p, _ := w.Pause(); p.FixTask != fix.ID {
				t.Fatalf("pause %+v, want its card %s", p, fix.ID)
			}
			w.F.Edit(func() {
				for i, status := range statuses {
					dead.Jobs[i].Status = status
				}
				dead.Status = tc.status
			})
			if got := polls(); !slices.Equal(got, tc.want) {
				t.Fatalf("attempts after the second death: %v, want %v", got, tc.want)
			}
		})
	}
}
