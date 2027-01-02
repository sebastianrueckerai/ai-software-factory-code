package roll_test

import (
	"net/http"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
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

// A red run that its judge says runs again, a stalled one too, pauses nothing and
// gets no second re-run from the repair of main.
func TestARunThatRunsAgainByItsJudgePausesNothing(t *testing.T) {
	w := mfNewWorld(t)
	w.Read = factoryd.RunGoesOn
	red := w.Run("failure", w.Commit("one"), mfJob("check", "failure", 1, "boom"))
	w.Polls(2)
	stalled := w.Run("blocked", w.Commit("two"), mfJob("check", "failure", 1, "boom"), mfJob("image", "blocked", 1, ""))
	w.Client.HTTP = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	synctest.Test(t, func(*testing.T) {
		w.Polls(1)
		time.Sleep(6 * time.Minute)
		w.Polls(1)
	})
	if p, ok := w.Pause(); ok || red.Jobs[0].Attempt != 1 || stalled.Jobs[0].Attempt != 1 || len(w.Issues()) != 0 {
		t.Fatalf("pause %+v (%v), attempts %d %d, %d issues; want nothing", p, ok, red.Jobs[0].Attempt, stalled.Jobs[0].Attempt, len(w.Issues()))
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

// A run that cannot wait gets the one re-run from staging though a card or a plan's
// revert holds the pause: one that a dead runner left blocked, and one whose image
// stands in prod unjudged, which the job revert did not take back. The pause stays
// as it is. A second red adds no re-run, and an ordinary red gets none.
func TestARunThatCannotWaitIsReRunFromStagingOnce(t *testing.T) {
	works := kernel.Task{Source: kernel.SourceMainFix, Status: "running"}
	merged := kernel.Task{Source: kernel.SourceMainFix, Status: "merged"}
	human := kernel.Task{Source: kernel.SourceStillRed, Kind: "human", Status: "waiting-human"}
	again, not := []int64{2, 2, 2, 2}, []int64{1, 1, 1, 1}
	for name, tc := range map[string]struct {
		card   kernel.Task
		plan   string
		status string // of the job revert and of the run
		prod   string // the newest commit of prod on deploy, before the run's commit
		want   []int64
	}{
		"dead runner, the repair card works":     {works, "", "blocked", "", again},
		"dead runner, the repair card merged":    {merged, "", "blocked", "", again},
		"dead runner, a human has the card":      {human, "", "blocked", "", again},
		"dead runner, a plan's revert":           {works, "t-plan", "blocked", "", again},
		"unjudged prod, the repair card works":   {works, "", "failure", "Roll prod to ", again},
		"unjudged prod, a plan's revert":         {works, "t-plan", "failure", "Roll prod to ", again},
		"prod taken back, the repair card works": {works, "", "failure", "Revert the roll of prod to ", not},
		"prod taken back, a plan's revert":       {works, "t-plan", "failure", "Revert the roll of prod to ", not},
		"prod judged good":                       {works, "", "failure", "Keep prod at ", not},
		"prod never rolled":                      {works, "", "failure", "", not},
	} {
		t.Run(name, func(t *testing.T) {
			w := mfNewWorld(t)
			w.Environments = []kernel.Environment{{Namespace: "demo-prod", Path: "deploy/prod"}}
			old := w.Commit("bad")
			red := w.Run("failure", old, mfJob("check", "failure", 2, "boom"))
			fix := w.Card(tc.card)
			if tc.plan == "" {
				w.PauseOf(red, old, time.Now().Add(-time.Hour), fix.ID, "")
			} else if _, err := w.S.PauseQueueForRevert(t.Context(), cases.QueuePause{Project: mfRepo, RunID: red.ID, SHA: old, Since: time.Now(), RevertTask: fix.ID, Plan: tc.plan}); err != nil {
				t.Fatal(err)
			}
			before, _ := w.Pause()
			statuses := []string{"success", "success", "failure", tc.status}
			var jobs []forgetest.Job
			for i, job := range []string{"staging", "smoke", "promote", "revert"} {
				j := mfJob(job, statuses[i], 1, "gone\n")
				j.Needs = [][]string{nil, {"staging"}, {"staging", "smoke"}, {"staging", "smoke", "promote"}}[i]
				jobs = append(jobs, j)
			}
			next := w.Commit("next")
			run := w.Run(tc.status, next, jobs...)
			if tc.prod != "" {
				w.F.Commit(mfRepo, "deploy", tc.prod+next[:7], map[string]string{"deploy/prod/kustomization.yaml": "digest: x\n"})
			}
			w.Client.HTTP = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
			polls := func() (attempts []int64) {
				synctest.Test(t, func(*testing.T) {
					w.Polls(1)
					time.Sleep(90 * time.Second)
					w.Polls(1)
				})
				for _, j := range run.Jobs {
					attempts = append(attempts, j.Attempt)
				}
				return attempts
			}
			if got := polls(); !slices.Equal(got, tc.want) {
				t.Fatalf("attempts of staging, smoke, promote, revert: %v, want %v", got, tc.want)
			}
			if p, _ := w.Pause(); p.FixTask != before.FixTask || p.Plan != before.Plan || p.RunID != before.RunID {
				t.Fatalf("pause %+v, want it as it was: %+v", p, before)
			}
			w.F.Edit(func() {
				for i, status := range statuses {
					run.Jobs[i].Status = status
				}
				run.Status = tc.status
			})
			if got := polls(); !slices.Equal(got, tc.want) {
				t.Fatalf("attempts after the second red: %v, want %v", got, tc.want)
			}
		})
	}
}
