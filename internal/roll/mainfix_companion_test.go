package roll_test

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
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
	rerun("the second start holds no card", false)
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

// asked counts the re-runs of run that the factory asked Forgejo for.
func (w *mfWorld) asked(run *forgetest.Run) (n int) {
	for _, q := range w.F.Requests() {
		if q.Method == http.MethodPost && q.Path == "/api/v1/repos/"+mfRepo+"/actions/runs/"+itoa(run.ID)+"/rerun" {
			n++
		}
	}
	return n
}

// What gives no new run keeps no repair card from main, which is red since a
// second attempt while the companion moved. A refusal spends the head, whatever
// its status. A Forgejo that fails is asked again at the next poll, and a
// companion that cannot be read asks for nothing.
func TestACompanionThatGivesNoNewRunLeavesTheRepair(t *testing.T) {
	rerun := "POST /api/v1/repos/" + mfRepo + "/actions/runs/{id}/rerun"
	for name, tc := range map[string]struct {
		pattern string
		status  int
		asked   int
	}{
		"Forgejo forbids the re-run": {rerun, http.StatusForbidden, 1},
		"Forgejo refuses with 400":   {rerun, http.StatusBadRequest, 1},
		"Forgejo refuses with 422":   {rerun, http.StatusUnprocessableEntity, 1},
		"Forgejo fails with 500":     {rerun, http.StatusInternalServerError, 3},
		"the companion is away":      {"GET /api/v1/repos/" + mfCompanion + "/branches/main", http.StatusInternalServerError, 0},
	} {
		t.Run(name, func(t *testing.T) {
			w := companionWorld(t)
			red := w.Run("failure", w.Commit("bad"), mfJob("check", "failure", 1, "boom"))
			w.Polls(1)
			w.moveCompanion("mended")
			w.Finish(red, "failure")
			w.F.Fail(tc.pattern, tc.status, `{"message":"no"}`)
			w.Polls(1)
			p, _ := w.Pause()
			if len(w.Issues()) != 1 || w.Task(p.FixTask).Source != kernel.SourceMainFix || p.Rerun || p.Reran {
				t.Fatalf("pause %+v, %d issues; want the repair card at the first poll", p, len(w.Issues()))
			}
			w.Polls(2)
			if n := w.asked(red); n != tc.asked || len(w.Issues()) != 1 {
				t.Fatalf("%d re-runs asked in 3 polls, %d issues; want %d and the one card", n, len(w.Issues()), tc.asked)
			}
			w.wantAttempts("with no new run", red, 2)
		})
	}
}

// A companion that moves before each of three red ends holds the repair for the
// first one alone. The second red end files the card, and the run starts again
// beside it, as it does at the third.
func TestACompanionThatMovesOftenHoldsTheRepairOnce(t *testing.T) {
	w := companionWorld(t)
	red := w.Run("failure", w.Commit("bad"), mfJob("check", "failure", 1, "boom"))
	w.Polls(1) // the failed job's own second attempt
	for i, want := range []struct {
		attempt int64
		issues  int
		holds   bool
	}{{3, 0, true}, {4, 1, false}, {5, 1, false}} {
		w.moveCompanion("move " + itoa(int64(i)))
		w.Finish(red, "failure")
		w.Polls(2)
		w.wantAttempts("red end "+itoa(int64(i+1)), red, want.attempt)
		if p, _ := w.Pause(); len(w.Issues()) != want.issues || p.Rerun != want.holds || !p.Reran || (p.FixTask != "") != (want.issues == 1) {
			t.Fatalf("red end %d: pause %+v, %d issues; want %+v", i+1, p, len(w.Issues()), want)
		}
	}
}

// Each red run of main's commit starts again, since the head counts once for
// all of them. A green one does not.
func TestACompanionThatMovedStartsEachRedRunOfTheCommit(t *testing.T) {
	w := companionWorld(t)
	bad := w.Commit("bad")
	older := w.Run("failure", bad, mfJob("check", "failure", 2, "boom"))
	green := w.Run("success", bad, mfJob("docs", "success", 1, "ok"))
	newer := w.Run("failure", bad, mfJob("images", "failure", 2, "boom"))
	fix := w.Card(kernel.Task{Source: kernel.SourceMainFix, Status: "waiting-human"})
	w.PauseOf(newer, bad, time.Now().Add(-time.Hour), fix.ID, "")
	w.Polls(1)
	w.moveCompanion("mended")
	w.Polls(2)
	w.wantAttempts("the older red run", older, 3)
	w.wantAttempts("the green run", green, 1)
	w.wantAttempts("the newer red run", newer, 3)
}

// A run that Forgejo left blocked is not over, so nothing starts it again, and
// the companion's head still counts for the next red run.
func TestABlockedRunDoesNotStartAgainForACompanion(t *testing.T) {
	w := companionWorld(t)
	bad := w.Commit("bad")
	stalled := w.Run("blocked", bad, mfJob("check", "failure", 2, "boom"), mfJob("image", "blocked", 1, ""))
	fix := w.Card(kernel.Task{Source: kernel.SourceMainFix, Status: "waiting-human"})
	w.PauseOf(stalled, bad, time.Now().Add(-time.Hour), fix.ID, "")
	old := w.F.Branch(mfCompanion, "main")
	w.Client.HTTP = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
	synctest.Test(t, func(t *testing.T) {
		w.Polls(1)
		time.Sleep(6 * time.Minute)
		w.Polls(1)
		w.moveCompanion("mended")
		w.Polls(1)
	})
	p, _ := w.Pause()
	if n := w.asked(stalled); n != 0 || p.FixTask != fix.ID || p.Rerun || p.Companions[mfCompanion] != old {
		t.Fatalf("%d re-runs asked, pause %+v; want none, and the head %s judged still", n, p, old)
	}
}

// The answer that files the next repair card and the poll that starts main's
// run again write the pause at the same time: the card stands on it and the
// wait too, whichever writes last.
func TestAnAnswerAndAPollBothKeepTheirWriteOnThePause(t *testing.T) {
	for name, tc := range map[string]struct {
		during string                                      // the request in whose answer the other one runs whole
		first  func(w *mfWorld, answer func() error) error // the one that is under way
		other  func(w *mfWorld, answer func() error) error
	}{
		"the answer comes while the poll starts the run": {"POST /api/v1/repos/" + mfRepo + "/actions/runs/{id}/rerun",
			func(w *mfWorld, _ func() error) error { w.Polls(1); return nil }, func(_ *mfWorld, answer func() error) error { return answer() }},
		"the poll comes while the answer files the card": {"POST /api/v1/repos/" + mfRepo + "/issues",
			func(_ *mfWorld, answer func() error) error { return answer() }, func(w *mfWorld, _ func() error) error { w.Polls(1); return nil }},
	} {
		t.Run(name, func(t *testing.T) {
			w := companionWorld(t)
			bad := w.Commit("bad")
			red := w.Run("failure", bad, mfJob("check", "failure", 2, "boom"))
			fix := w.Card(kernel.Task{Source: kernel.SourceMainFix, Status: "failed"})
			w.PauseOf(red, bad, time.Now().Add(-time.Hour), fix.ID, "")
			w.Polls(1)
			asks, _ := w.Pause()
			w.moveCompanion("mended")
			answer := func() error {
				_, err := w.Main.RepairMain(context.Background(), w.Task(asks.FixTask), "Try again.")
				return err
			}
			var once sync.Once
			var inner error
			ran := false
			w.F.After(tc.during, func(*http.Request, int) { once.Do(func() { ran = true; inner = tc.other(w, answer) }) })
			if err := tc.first(w, answer); err != nil || inner != nil || !ran {
				t.Fatalf("%v and %v, the second ran %v", err, inner, ran)
			}
			w.wantAttempts("after both", red, 3)
			p, _ := w.Pause()
			if p.FixTask != activityio.SuccessorID(asks.FixTask) || !p.Rerun || !p.Reran || p.Companions[mfCompanion] != w.F.Branch(mfCompanion, "main") {
				t.Fatalf("pause %+v, want the new repair card, the wait for main's run and the companion's head", p)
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
