package roll_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

const mfCompanion = "sf/platform"

// companionWorld is a world whose project reads mfCompanion.
func companionWorld(t *testing.T) *mfWorld {
	w := mfNewWorld(t)
	w.F.AddRepo(mfCompanion, map[string]string{"config": "broken\n"})
	w.F.Grant(mfCompanion, w.F.BotUser, "read")
	w.Companions = []policy.Companion{{Repository: mfCompanion}}
	return w
}

func (w *mfWorld) moveCompanion(msg string) {
	w.F.Commit(mfCompanion, "main", msg, map[string]string{"config": msg})
}

// wantAttempts asserts how often each job of run ran.
func (w *mfWorld) wantAttempts(when string, run *forgetest.Run, want ...int64) {
	w.t.Helper()
	var got []int64
	for _, j := range run.Jobs {
		got = append(got, j.Attempt)
	}
	if !slices.Equal(got, want) {
		w.t.Fatalf("%s: attempts %v, want %v", when, got, want)
	}
}

// The repair card of a red main is at work while a human mends the companion
// repository. Each new head of the companion starts the whole red run again
// once: red again changes nothing of the card, and green ends the pause and the
// card.
func TestACompanionThatMovedStartsMainsRedRunAgainOncePerHead(t *testing.T) {
	w := companionWorld(t)
	bad := w.Commit("bad")
	red := w.Run("failure", bad, mfJob("lint", "success", 1, "ok"), mfJob("check", "failure", 2, "boom"))
	fix := w.Card(kernel.Task{Source: kernel.SourceMainFix, Status: "waiting-human"})
	w.PauseOf(red, bad, time.Now().Add(-time.Hour), fix.ID, "")
	ends := func(status string) {
		w.F.Edit(func() { red.Jobs[0].Status, red.Jobs[1].Status, red.Status = "success", status, status })
	}
	rerun := func(when string, want bool) {
		t.Helper()
		if p, ok := w.Pause(); !ok || p.Rerun != want || p.FixTask != fix.ID || p.RunID != red.ID {
			t.Fatalf("%s: pause %+v (%v), want the repair card's, its run again %v", when, p, ok, want)
		}
	}

	w.Polls(2)
	w.wantAttempts("the first read of the companion", red, 1, 2)

	w.moveCompanion("half mended")
	w.Polls(2)
	w.wantAttempts("after the companion moved", red, 2, 3)
	rerun("while it runs", true)

	ends("failure")
	w.Polls(2)
	w.wantAttempts("red again on the same head", red, 2, 3)
	rerun("red again", false)
	if len(w.Issues()) != 1 {
		t.Fatalf("%d issues, want the repair card alone", len(w.Issues()))
	}

	w.moveCompanion("mended")
	w.Polls(1)
	w.wantAttempts("after the next head", red, 3, 4)
	ends("success")
	w.Polls(1)
	if p, ok := w.Pause(); ok {
		t.Fatalf("pause %+v after the green run, want none", p)
	}
	events, err := w.S.IntakeEvents(context.Background(), fix.ID)
	if err != nil || !cases.BotCloseRecorded(events, w.Task(fix.ID)) {
		t.Fatalf("events %+v (%v), want the repair card closed", events, err)
	}
}

// A companion that moves while main's failed jobs run their second time
// starts the run again before any repair card is filed. The card comes once
// main is red with that head too.
func TestACompanionThatMovedComesBeforeTheRepairCard(t *testing.T) {
	w := companionWorld(t)
	red := w.Run("failure", w.Commit("bad"), mfJob("check", "failure", 1, "boom"))
	w.Polls(1)
	w.wantAttempts("the first red", red, 2)
	w.moveCompanion("mended")
	w.Finish(red, "failure")
	w.Polls(1)
	w.wantAttempts("red again after the companion moved", red, 3)
	if len(w.Issues()) != 0 {
		t.Fatalf("%d issues while the run runs again, want none", len(w.Issues()))
	}
	w.Finish(red, "failure")
	w.Polls(1)
	w.wantAttempts("red with the new head", red, 3)
	if p, _ := w.Pause(); len(w.Issues()) != 1 || w.Task(p.FixTask).Source != kernel.SourceMainFix || p.Rerun {
		t.Fatalf("pause %+v, %d issues; want the repair card filed", p, len(w.Issues()))
	}
}

// What gives no new run leaves the repair as it is: Forgejo offers no re-run,
// or the companion cannot be read. The refusal spends the head.
func TestACompanionThatGivesNoNewRunLeavesTheRepairCard(t *testing.T) {
	rerun := "POST /api/v1/repos/" + mfRepo + "/actions/runs/{id}/rerun"
	for name, tc := range map[string]struct {
		pattern string
		status  int
		asked   int
	}{
		"Forgejo refuses the re-run": {rerun, http.StatusForbidden, 1},
		"the companion is away":      {"GET /api/v1/repos/" + mfCompanion + "/branches/main", http.StatusInternalServerError, 0},
	} {
		t.Run(name, func(t *testing.T) {
			w := companionWorld(t)
			bad := w.Commit("bad")
			red := w.Run("failure", bad, mfJob("check", "failure", 2, "boom"))
			fix := w.Card(kernel.Task{Source: kernel.SourceMainFix, Status: "failed"})
			running := w.Card(kernel.Task{Source: kernel.SourceMainFix, Status: "running"})
			w.PauseOf(red, bad, time.Now().Add(-time.Hour), running.ID, "")
			w.Polls(1)
			w.moveCompanion("mended")
			w.F.Fail(tc.pattern, tc.status, `{"message":"no"}`)
			w.PauseOf(red, bad, time.Now(), fix.ID, "")
			w.Polls(2)
			asked := 0
			for _, q := range w.F.Requests() {
				if q.Method == http.MethodPost && q.Path == "/api/v1/repos/"+mfRepo+"/actions/runs/"+itoa(red.ID)+"/rerun" {
					asked++
				}
			}
			p, _ := w.Pause()
			if asked != tc.asked || p.Rerun || w.Task(p.FixTask).Source != kernel.SourceStillRed {
				t.Fatalf("%d re-runs asked, pause %+v; want %d and the red main card of the ended repair", asked, p, tc.asked)
			}
		})
	}
}

// A human's answer files the next repair card while main's red run runs again:
// the card waits for that run as the one before it did.
func TestANewRepairCardKeepsTheWaitForMainsRun(t *testing.T) {
	w := companionWorld(t)
	bad := w.Commit("bad")
	red := w.Run("failure", bad, mfJob("check", "failure", 2, "boom"))
	fix := w.Card(kernel.Task{Source: kernel.SourceMainFix, Status: "failed"})
	w.PauseOf(red, bad, time.Now().Add(-time.Hour), fix.ID, "")
	w.Polls(1)
	p, _ := w.Pause()
	w.moveCompanion("mended")
	w.Polls(1)
	card, err := w.Main.RepairMain(context.Background(), w.Task(p.FixTask), "The fix is in the companion.")
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := w.Pause(); card.ID != activityio.SuccessorID(p.FixTask) || got.FixTask != card.ID || !got.Rerun || len(got.Companions) != 1 {
		t.Fatalf("pause %+v, want it to name %s and still wait for main's run", got, card.ID)
	}
}

// A repair card that waited 31 minutes for main's own new run asks no human to
// free it.
func TestARepairCardThatWaitedForMainsRunAsksNobody(t *testing.T) {
	w := companionWorld(t)
	bad := w.Commit("bad")
	red := w.Run("failure", bad, mfJob("check", "failure", 2, "boom"))
	fix := w.Card(kernel.Task{Source: kernel.SourceMainFix, Status: "queued"})
	if err := w.S.SetQueueReason(context.Background(), fix.ID, kernel.QueueMainRuns, true, time.Now().Add(-31*time.Minute)); err != nil {
		t.Fatal(err)
	}
	w.PauseOf(red, bad, time.Now().Add(-time.Hour), fix.ID, "")
	w.Polls(2)
	if len(w.Issues()) != 1 {
		t.Fatalf("%d issues, want the repair card alone", len(w.Issues()))
	}
}
