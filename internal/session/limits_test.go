package session_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"go.temporal.io/sdk/log"
	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// drive runs one RunSession to its end while do, inside the same synctest
// bubble, keeps pace with it in fake time: it sleeps, polls the worker
// fake and writes what the session's next tick reads. An error of do fails
// the run.
func (w *world) drive(in factoryd.SessionInput, do func() error, parts ...string) (factoryd.SessionResult, error) {
	var res factoryd.SessionResult
	var err error
	synctest.Test(w.t, func(t *testing.T) {
		done := make(chan struct{})
		defer close(done)
		go w.runPod(t, done, in.TaskID, parts)
		fed := make(chan error, 1)
		go func() {
			defer func() {
				if p := recover(); p != nil {
					fed <- fmt.Errorf("the session's keeper failed: %v", p)
				}
			}()
			fed <- do()
		}()
		var suite testsuite.WorkflowTestSuite
		suite.SetLogger(log.NewStructuredLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
		env := suite.NewTestActivityEnvironment()
		w.runner.RegisterActivities(env)
		val, execErr := env.ExecuteActivity(factoryd.ActivityRunSession, in)
		doErr := <-fed
		if execErr == nil {
			execErr = val.Get(&res)
		}
		if doErr != nil {
			execErr = doErr
		}
		err = execErr
	})
	return res, err
}

// tick is the session loop's pace: the pinned policy's 300 s no-progress
// detector over three.
const tick = 15 * time.Second

// waitNote polls the worker's posts in fake time until one from from on
// holds part, and returns its index. The session's wall clock ends it long
// before the polls do.
func waitNote(w *world, part string, from int) (int, error) {
	for i := 0; i < 200; i++ {
		posts := w.worker.Posts()
		for j := from; j < len(posts); j++ {
			if strings.Contains(posts[j], part) {
				return j, nil
			}
		}
		time.Sleep(tick)
	}
	return 0, fmt.Errorf("no message holding %q reached the worker", part)
}

// quietTicks runs n ticks and fails when a message reaches the worker in
// them: a note that stays due comes again, a sent one does not.
func quietTicks(w *world, n int) error {
	base := len(w.worker.Posts())
	for i := 0; i < n; i++ {
		time.Sleep(tick)
		if got := w.worker.Posts(); len(got) != base {
			return fmt.Errorf("the worker got another message in the quiet ticks:\n%q", got[base:])
		}
	}
	return nil
}

// The budget warning of a 2.00 EUR card at 1.80 spent, and at 2.20 spent
// on a 2.50 EUR budget after a raise: the pinned policy's 80 percent warn
// share and 0.40 EUR gate reserve leave 0.00 and hold what is left.
const (
	budgetNote = "factoryd: 90 percent of this card's budget is spent, 0.00 of 2.00 EUR are left for its calls (the model review and the audit hold 0.20 EUR of it). Finish what runs and end the session with your last message, so the factory pushes your work."
	raisedNote = "factoryd: 88 percent of this card's budget is spent, 0.00 of 2.50 EUR are left for its calls (the model review and the audit hold 0.30 EUR of it). Finish what runs and end the session with your last message, so the factory pushes your work."
	// the card raised 200 minutes of agent time; the session's window to
	// the card's cap, the activity's own 8 minutes less the 5 the session
	// was given and the pod's start took, cut it to a few, and the line
	// names the share of the minutes beside it
	roomHead = "factoryd: the card got 200 more minutes of agent time; this session may use "
	roomTail = " of the minutes. Go on with the work in this session."
	roomNote = "factoryd: the card got 0.50 EUR. Go on with the work in this session."
	timeNote = "factoryd: 1 minutes of agent time are left. Finish what runs and end the session with your last message, so the factory pushes your work."
)

// notesOf is the worker's message posts holding one of the notes, without
// the brief.
func notesOf(posts []string) (notes []string) {
	for _, p := range posts {
		if !strings.HasPrefix(p, "POST /message") {
			continue
		}
		for _, note := range []string{budgetNote, raisedNote, roomHead, roomNote, timeNote} {
			if strings.Contains(p, note) {
				notes = append(notes, p)
				break
			}
		}
	}
	return notes
}

// A card past its warn share gets one budget note at the first tick it is
// due. A raise that puts the card under its share takes the sent note
// back, and the spend crossing the new share brings it again, with the
// new numbers.
func TestABudgetNoteComesOnceAndAgainAfterARaiseAndTheCrossing(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "fix it", Repository: repo,
		SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	if _, err := w.pg.SettleSpend(ctx, "t1", 1.8); err != nil {
		t.Fatalf("SettleSpend: %v", err)
	}
	res, err := w.drive(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"},
		func() error {
			i1, err := waitNote(w, budgetNote, 0)
			if err != nil {
				return err
			}
			if _, _, err := w.pg.RaiseTaskBudget(ctx, "t1", 0.5); err != nil {
				return err
			}
			// the raise is told at its own tick, and only then does the
			// crossing at the new budget find the note taken back
			i2, err := waitNote(w, roomNote, i1+1)
			if err != nil {
				return err
			}
			if _, err := w.pg.SettleSpend(ctx, "t1", 2.2); err != nil {
				return err
			}
			if _, err := waitNote(w, raisedNote, i2+1); err != nil {
				return err
			}
			if err := quietTicks(w, 10); err != nil {
				return err
			}
			w.moreLog("t1", resultLine(true, "done")+"\n")
			return nil
		}, commands(0, 1))
	if err != nil {
		t.Fatalf("RunSession: %v", err)
		_ = res
	}
	notes := notesOf(w.worker.Posts())
	if len(notes) != 3 || !strings.Contains(notes[0], budgetNote) ||
		!strings.Contains(notes[1], roomNote) || !strings.Contains(notes[2], raisedNote) {
		t.Fatalf("notes = %d, want the note, the raise told, and the one the crossing brought back:\n%q", len(notes), w.worker.Posts())
	}
	for _, step := range w.worker.Steps() {
		if step != "limit-note" {
			t.Fatalf("a note left as %q, want limit-note", step)
		}
	}
}

// A note the worker refused stays due: it comes with the next tick, and
// the first one the worker takes ends it.
func TestAnUnsentNoteComesAgainUntilTheWorkerTakesIt(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "fix it", Repository: repo,
		SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	if _, err := w.pg.SettleSpend(ctx, "t1", 1.8); err != nil {
		t.Fatalf("SettleSpend: %v", err)
	}
	res, err := w.drive(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"},
		func() error {
			// the brief is delivered first; from then on the worker takes
			// nothing until the note is due
			ib, err := waitNote(w, "POST /brief", 0)
			if err != nil {
				return err
			}
			w.worker.Answer(500)
			i1, err := waitNote(w, budgetNote, ib+1)
			if err != nil {
				return err
			}
			i2, err := waitNote(w, budgetNote, i1+1)
			if err != nil {
				return err
			}
			w.worker.Answer(204)
			if _, err := waitNote(w, budgetNote, i2+1); err != nil {
				return err
			}
			_ = i2
			if err := quietTicks(w, 10); err != nil {
				return err
			}
			w.moreLog("t1", resultLine(true, "done")+"\n")
			return nil
		}, commands(0, 1))
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	_ = res
	notes := notesOf(w.worker.Posts())
	if len(notes) != 3 {
		t.Fatalf("the note reached the worker %d times, want the two refusals and the one it took:\n%q", len(notes), w.worker.Posts())
	}
}

// A raise of the card's agent time during the session lengthens it past its
// old deadline and is told in one room line; where the session's window to
// the card's cap cuts the raise, the line names the share of the minutes
// beside it.
func TestARaiseIsToldInTheRoomLineWithTheShareTheWindowLeaves(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "fix it", Repository: repo,
		SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	if _, err := w.pg.SettleSpend(ctx, "t1", 1.8); err != nil {
		t.Fatalf("SettleSpend: %v", err)
	}
	res, err := w.drive(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small",
		Remaining: 5 * time.Minute, RoomExtra: time.Minute},
		func() error {
			started := time.Now()
			i1, err := waitNote(w, budgetNote, 0)
			if err != nil {
				return err
			}
			if err := w.pg.SetTaskUsage(ctx, "t1", kernel.TaskUsage{ExtraTime: 200 * time.Minute}); err != nil {
				return err
			}
			// a busy worker prints events, which keeps the supervisor's
			// no-progress detector quiet while the raise lands
			var midRun *factoryd.LiveSession
			for i := 0; i < 200; i++ {
				if i == 100 {
					if l, ok, e := w.pg.LiveSession(ctx, "t1"); e == nil && ok {
						midRun = &l
					}
				}
				posts := w.worker.Posts()
				found := false
				for j := i1 + 1; j < len(posts); j++ {
					if strings.Contains(posts[j], roomHead) && strings.Contains(posts[j], roomTail) {
						found = true
						break
					}
				}
				if found {
					break
				}
				if i%6 == 5 {
					w.moreLog("t1", commands(1+i, 1))
				}
				time.Sleep(tick)
			}
			if posts := w.worker.Posts(); !slices.ContainsFunc(posts, func(p string) bool { return strings.Contains(p, roomHead) }) {
				if midRun != nil {
					return fmt.Errorf("the raise was never told; live deadline %v added %v: %q", midRun.Deadline, midRun.TimeAdded, posts)
				}
				return fmt.Errorf("the raise was never told: %q", posts)
			}
			// the raise lengthens the session: the window gives it 2 of the
			// minutes, so it works on past its old 5-minute deadline
			for i := 0; time.Since(started) < 5*time.Minute+30*time.Second; i++ {
				w.moreLog("t1", commands(300+i, 1))
				time.Sleep(tick)
			}
			w.moreLog("t1", resultLine(true, "done")+"\n")
			return nil
		}, commands(0, 1))
	if err != nil {
		t.Fatalf("RunSession: %v; posts %q", err, w.worker.Posts())
	}
	if res.Outcome == factoryd.OutcomeWallClock {
		t.Fatalf("the session ended at its old deadline despite the raise: %+v", res)
	}
	posts := w.worker.Posts()
	var rooms []string
	for _, p := range posts {
		if strings.Contains(p, roomHead) {
			rooms = append(rooms, p)
		}
	}
	if len(rooms) != 1 || !strings.Contains(rooms[0], roomHead) || !strings.Contains(rooms[0], roomTail) {
		t.Fatalf("the room line reached the worker %d times, want once, cut with its share:\n%q", len(rooms), posts)
	}
	notes := notesOf(posts)
	if len(notes) != 2 || !strings.Contains(notes[0], budgetNote) || !strings.Contains(notes[1], roomHead) {
		t.Fatalf("notes = %q, want the budget note and the room line alone", notes)
	}
}

// A card with no budget gets no budget note, and its agent time warns at
// the pinned policy's coding share of the span: nothing before it, the
// wrap-up note at the first tick past it.
func TestTheTimeNoteComesAtTheCodingShareAndWhatHasNoBudgetWarnsNot(t *testing.T) {
	w := newWorld(t)
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "fix it", Repository: repo,
		SHA: "abc123", BudgetEUR: 0, Track: "direct"})
	res, err := w.drive(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"},
		func() error {
			var last int
			for i := 0; i < 60; i++ {
				posts := w.worker.Posts()
				for j := last; j < len(posts); j++ {
					if strings.Contains(posts[j], timeNote) {
						if err := quietTicks(w, 20); err != nil {
							return err
						}
						w.moreLog("t1", resultLine(true, "done")+"\n")
						return nil
					}
				}
				if i%6 == 5 {
					w.moreLog("t1", commands(1+i, 1))
				}
				last = len(posts)
				time.Sleep(tick)
			}
			return fmt.Errorf("no time note in 900 fake seconds: %q", w.worker.Posts())
		}, commands(0, 1))
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	_ = res
	notes := notesOf(w.worker.Posts())
	if len(notes) != 1 || !strings.Contains(notes[0], timeNote) {
		t.Fatalf("notes = %q, want the time note alone", notes)
	}
}
