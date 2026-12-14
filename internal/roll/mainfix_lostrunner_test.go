package roll_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// mfLostMain is main red at one commit whose one failed job, check, lost its
// runner, with a card waiting at the merge queue's head.
func mfLostMain(t *testing.T, log string) (*mfWorld, *forgetest.Run, kernel.Task) {
	w := mfNewWorld(t)
	w.Run("success", w.Commit("one"), mfJob("check", "success", 1, "ok"))
	red := w.Run("failure", w.Commit("two"), mfJob("check", "failure", 1, log), mfJob("image", "success", 1, "ok"))
	w.Status(red.CommitSHA, "ci / check (push)", "failure", red, 0)
	w.Status(red.CommitSHA, "ci / image (push)", "success", red, 1)
	return w, red, w.Head()
}

func TestAJobThatLostItsRunnerIsReRunWithoutACardUntilTheReRunEnds(t *testing.T) {
	w, red, head := mfLostMain(t, mfRunnerLost)
	w.Polls(1)
	pause, ok := w.Pause()
	if !ok || pause.FixTask != "" || red.Jobs[0].Attempt != 2 || red.Jobs[1].Attempt != 1 || len(w.Issues()) != 1 {
		t.Fatalf("pause %+v (%v), attempts %d %d, %d issues; want the lost job re-run once and no card", pause, ok, red.Jobs[0].Attempt, red.Jobs[1].Attempt, len(w.Issues()))
	}
	w.F.Edit(func() { red.Jobs[0].Status = "running"; red.Status = "running" })
	w.Polls(2)
	if p, _ := w.Pause(); p.FixTask != "" || p.RevertTask != "" || red.Jobs[0].Attempt != 2 {
		t.Fatalf("pause %+v, attempt %d: a pause with the re-run running holds with no second re-run and no revert", p, red.Jobs[0].Attempt)
	}
	w.Finish(red, "success")
	w.Polls(1)
	if p, ok := w.Pause(); ok || w.WF.signals[len(w.WF.signals)-1] != head.ID+" "+factoryd.SignalQueueTurn {
		t.Fatalf("pause %+v (%v), signals %q; want it ended and the head woken", p, ok, w.WF.signals)
	}
}

func TestAReRunThatLostItsRunnerTooFilesAHumanCardThatEndsWithTheRed(t *testing.T) {
	w, red, _ := mfLostMain(t, mfRunnerLost)
	w.Polls(1)
	w.Finish(red, "failure", mfRunnerLost, mfRunnerLost)
	w.Status(red.CommitSHA, "ci / check (push)", "failure", red, 0)
	w.Polls(1)
	pause, _ := w.Pause()
	card := w.Task(pause.FixTask)
	if card.Source != factoryd.SourceRerun || card.Kind != "human" || red.Jobs[0].Attempt != 2 {
		t.Fatalf("pause %+v, card %+v, attempt %d; want the human re-run card and no second re-run", pause, card, red.Jobs[0].Attempt)
	}
	for _, want := range []string{"ci / check (push)", "its runner", "re-run"} {
		if !strings.Contains(card.Objective, want) {
			t.Fatalf("objective lacks %q: %q", want, card.Objective)
		}
	}
	w.Age(mfBound + time.Hour)
	w.Polls(2)
	if p, _ := w.Pause(); p.RevertTask != "" || p.FixTask != card.ID || len(w.Pulls()) != 0 {
		t.Fatalf("pause %+v, %d pull requests; want no revert past the bound for a lost runner", p, len(w.Pulls()))
	}
	w.Finish(red, "success")
	w.Polls(1)
	if _, ok := w.Pause(); ok {
		t.Fatal("the human's re-run turned the run green, the pause stands")
	}
	evs, err := w.S.IntakeEvents(context.Background(), card.ID)
	if err != nil || len(evs) == 0 || evs[len(evs)-1].Kind != factoryd.IntakeFactoryClosed || !strings.Contains(evs[len(evs)-1].Body, "the merge queue's pause has ended. Closing this issue.") {
		t.Fatalf("intake events %+v (%v), want the card's close recorded", evs, err)
	}
}

func TestAReRunThatFailsAStepFilesTheFixCardAndTheBoundRevertsIt(t *testing.T) {
	w, red, _ := mfLostMain(t, mfRunnerLost)
	w.Polls(1)
	w.Finish(red, "failure", mfRunnerLost, "2026-01-01T00:05:00.0000000Z go test: FAIL\n")
	w.Status(red.CommitSHA, "ci / check (push)", "failure", red, 0)
	w.Polls(1)
	pause, _ := w.Pause()
	if card := w.Task(pause.FixTask); card.Source != factoryd.SourceMainFix {
		t.Fatalf("card %+v, want the fix-forward card", card)
	}
	w.Age(mfBound + time.Minute)
	w.Polls(1)
	if p, _ := w.Pause(); p.RevertTask == "" || len(w.Pulls()) != 1 {
		t.Fatalf("pause %+v, %d pull requests; want the revert past the bound", p, len(w.Pulls()))
	}
}

func TestEachKindOfLostRunnerIsToldFromAFailedStep(t *testing.T) {
	const stamp = "2026-01-01T00:00:00.0000000Z "
	dind := stamp + "\u2699\ufe0f [runner]: failed to inspect exec: Cannot connect to the Docker daemon at tcp://127.0.0.1:2376\\nCannot connect\n"
	for _, c := range []struct {
		name, log string
		card      bool
		in        string
	}{
		{"the docker daemon restarted", dind, true, "Cannot connect to the Docker daemon"},
		{"the runner killed with a silent log", "2025-12-31T20:00:00.0000000Z tick 1\n2025-12-31T20:00:01.0000000Z tick 2\n", true, "Forgejo failed it at "},
		{"the log empty", "", true, "its log is empty, its runner lost before the job's first line."},
		{"a step that exited", stamp + "\u2699\ufe0f [runner]: exitcode '1': failure\\nstep failed\n", false, ""},
		{"a step that timed out", stamp + "\u2699\ufe0f [runner]: context deadline exceeded\n", false, ""},
		{"a log that ended just now", "2026-01-01T00:00:00.0000000Z tick 1\n", false, ""},
		{"a log with no timestamp", "boom\n", false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			w, red, _ := mfLostMain(t, c.log)
			w.Polls(1)
			w.Finish(red, "failure", c.log, c.log)
			w.Status(red.CommitSHA, "ci / check (push)", "failure", red, 0)
			w.Polls(1)
			pause, _ := w.Pause()
			card := w.Task(pause.FixTask)
			if (card.Source == factoryd.SourceRerun) != c.card || c.card && !strings.Contains(card.Objective, c.in) {
				t.Fatalf("card %+v; want a re-run card %v naming %q", card, c.card, c.in)
			}
		})
	}
}
