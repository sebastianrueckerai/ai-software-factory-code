package roll_test

import (
	"context"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

func TestARedMainFilesNothingWhileAPlanPausesTheQueue(t *testing.T) {
	for _, c := range []struct {
		name string
		hide bool
	}{
		{"the plan's pause is read", false},
		{"the plan's pause comes after the read", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := mfNewWorld(t)
			w.Run("success", w.Commit("one"), mfJob("check", "success", 1, "ok"))
			red := w.Run("failure", w.Commit("two"), mfJob("check", "failure", 1, "boom"))
			if _, err := w.S.PauseQueueForRevert(context.Background(), factoryd.QueuePause{Project: mfRepo, RunID: 1, SHA: "x", Since: time.Now(), RevertTask: "t-rev", Plan: "plan-x"}); err != nil {
				t.Fatal(err)
			}
			if c.hide {
				reads := 0
				w.Hook().onQueuePause = func() (bool, error) { reads++; return reads == 1, nil }
			}
			w.Polls(2)
			p, _ := w.Pause()
			if p.Plan != "plan-x" || p.FixTask != "" || red.Jobs[0].Attempt != 1 || len(w.Issues()) != 0 {
				t.Fatalf("pause %+v, attempt %d, %d issues; want the plan's pause alone and nothing filed", p, red.Jobs[0].Attempt, len(w.Issues()))
			}
		})
	}
}
