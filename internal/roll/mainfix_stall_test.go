package roll_test

import (
	"net/http"
	"testing"
	"testing/synctest"

	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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

func TestABlockedRunNeedsAFailedJobAndAJobListToStallMain(t *testing.T) {
	for _, c := range []struct {
		name string
		jobs []string
		fail bool
	}{
		{"every job waits", []string{"blocked", "blocked"}, false},
		{"the jobs are not listed", []string{"failure", "blocked"}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := mfNewWorld(t)
			w.Run("success", w.Commit("one"), mfJob("check", "success", 1, "ok"))
			stalled := w.Run("blocked", w.Commit("two"), mfJob("check", c.jobs[0], 1, "boom"), mfJob("image", c.jobs[1], 1, ""))
			if c.fail {
				w.F.Fail(mfListJobs, 500, `{"message":"down"}`)
			}
			w.Client.HTTP = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
			synctest.Test(t, func(t *testing.T) {
				w.Polls(1)
				time.Sleep(6 * time.Minute)
				w.Polls(1)
			})
			if _, ok := w.Pause(); ok || stalled.Jobs[0].Attempt != 1 {
				t.Fatalf("pause %v, attempt %d; want main left alone", ok, stalled.Jobs[0].Attempt)
			}
		})
	}
}

func TestAStalledMainKeepsThePausesStartAndLeavesItsCardAlone(t *testing.T) {
	w := mfNewWorld(t)
	w.Run("success", w.Commit("one"), mfJob("check", "success", 1, "ok"))
	stalled := w.Run("blocked", w.Commit("two"), mfJob("check", "failure", 1, "boom"), mfJob("image", "blocked", 1, ""))
	since := time.Now().Add(-time.Hour).Truncate(time.Second)
	w.PauseOf(stalled, stalled.CommitSHA, since, "", "")
	w.Client.HTTP = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	synctest.Test(t, func(t *testing.T) {
		w.Polls(1)
		time.Sleep(6 * time.Minute)
		w.Polls(1)
		p, _ := w.Pause()
		if !p.Since.Equal(since) || p.FixTask != "" || stalled.Jobs[0].Attempt != 2 {
			t.Fatalf("pause %+v, attempt %d; want the stalled run re-run under the pause's own start", p, stalled.Jobs[0].Attempt)
		}
		fix := w.Card(kernel.Task{Source: factoryd.SourceMainFix, Status: "running"})
		w.PauseOf(stalled, stalled.CommitSHA, since, fix.ID, "")
		before := len(w.Issues())
		w.F.Edit(func() { stalled.Jobs[0].Status = "failure"; stalled.Status = "blocked" })
		w.Polls(1)
		time.Sleep(6 * time.Minute)
		w.Polls(1)
		if len(w.Issues()) != before || stalled.Jobs[0].Attempt != 2 {
			t.Fatalf("a stalled main with a card worked again: %d issues, then %d, attempt %d", before, len(w.Issues()), stalled.Jobs[0].Attempt)
		}
	})
}
