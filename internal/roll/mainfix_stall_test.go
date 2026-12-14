package roll_test

import (
	"net/http"
	"testing"
	"testing/synctest"

	"time"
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
