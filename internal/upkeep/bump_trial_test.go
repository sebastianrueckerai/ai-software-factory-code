package upkeep_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// bumpBothUnits is an update that lists node and go, with the files of node's move.
var bumpBothUnits = bumpUpdated{units: []factoryd.Move{bumpNodeMove, bumpGoMove}, files: bumpMoved.files}

func bumpTrialIn() factoryd.RoutineRunInput {
	return factoryd.RoutineRunInput{Project: bumpProject, Routine: "weekly-bump"}
}

// mainShort is the first 7 characters of main's head.
func (b *bumpRig) bumpMainShort() string { return b.fj.Branch(bumpRepo, "main")[:7] }

// A trial's card moves its group alone from the current main, with a pull
// request that names the combined one. A second filing finds the card filed
// and runs no lookup.
func TestATrialCardMovesItsGroupAloneOnce(t *testing.T) {
	b := newBumpRig(t, bumpBothUnits)
	f, err := b.runner.BumpTrial(t.Context(), bumpTrialIn(), 4, "node v24.22.2", 2390)
	if err != nil {
		t.Fatal(err)
	}
	card := bumpOnlyCard(t, b)
	want := factoryd.BumpFiled{TaskID: card.ID, Issue: 2, PR: 1, Moves: []factoryd.Move{bumpNodeMove}}
	if f.TaskID != want.TaskID || f.Issue != want.Issue || f.PR != want.PR || !slices.Equal(f.Moves, want.Moves) || f.Skip != "" {
		t.Fatalf("filed %+v, want %+v", f, want)
	}
	if got := bumpField(b.updates, "names"); !slices.Equal(got, []string{"node v24.22.2\n"}) {
		t.Errorf("lookups of %q, want node alone", got)
	}
	if card.Source != factoryd.SourceBump || card.PRNumber != 1 || !slices.Equal(b.wf.started, []string{card.ID}) {
		t.Errorf("card %+v, started %v: want the trial's bump card with its pull request, started", card, b.wf.started)
	}
	pr := bumpPull(t, b, 1)
	if pr.Title != "Move node v24.22.2 → v24.22.3, alone" ||
		!strings.HasPrefix(pr.Body, "The checks of pull request #2390, which moved every unit, failed after one re-run. This pull request moves one unit alone on main "+b.bumpMainShort()+".") {
		t.Errorf("pull request %q %q: want the trial's title and the combined pull request named", pr.Title, pr.Body)
	}
	again, err := b.runner.BumpTrial(t.Context(), bumpTrialIn(), 4, "node v24.22.2", 2390)
	if err != nil || again.TaskID != f.TaskID || again.PR != f.PR || len(b.updates) != 1 || len(bumpCards(t, b)) != 1 || b.fj.Issue(bumpRepo, 2) == nil {
		t.Errorf("a second filing %+v %v, %d lookups, %d cards: want the same card and no second lookup", again, err, len(b.updates), len(bumpCards(t, b)))
	}
	// another run's trial of the same group, and the same run's combined
	// card, are other cards
	other, err := b.runner.BumpTrial(t.Context(), bumpTrialIn(), 5, "node v24.22.2", 2390)
	if err != nil || other.TaskID == f.TaskID {
		t.Errorf("run 5's trial %+v %v: want a card of its own", other, err)
	}
}

// A group the current main no longer moves files no trial card.
func TestATrialOfAGroupMainNoLongerMovesFilesNothing(t *testing.T) {
	b := newBumpRig(t, bumpUpdated{})
	f, err := b.runner.BumpTrial(t.Context(), bumpTrialIn(), 4, "go", 2390)
	if want := "on main " + b.bumpMainShort() + " no unit moved"; err != nil || f.Skip != want || len(bumpCards(t, b)) != 0 || b.fj.Issue(bumpRepo, 1) != nil {
		t.Errorf("filed %+v %v, %d cards: want a skip %q and nothing filed", f, err, len(bumpCards(t, b)), want)
	}
}

// A unit the list printed that the trial does not name is no move of the
// trial: only the one unit moves alone.
func TestATrialMovesOnlyItsUnit(t *testing.T) {
	b := newBumpRig(t, bumpBothUnits)
	f, err := b.runner.BumpTrial(t.Context(), bumpTrialIn(), 4, "go", 2390)
	if err != nil || !slices.Equal(f.Moves, []factoryd.Move{bumpGoMove}) || !slices.Equal(bumpField(b.updates, "names"), []string{"go\n"}) {
		t.Errorf("filed %+v %v, names %q: want go alone", f, err, bumpField(b.updates, "names"))
	}
}

// An adapt card moves its group alone like a trial card, but no bump rule
// closes it at a red check, so its sessions work on it. Its text names the
// move, the trial and the failed check.
func TestAnAdaptCardCarriesTheMoveOnItsBranchAndTheFailedCheck(t *testing.T) {
	b := newBumpRig(t, bumpBothUnits)
	adapt := factoryd.AdaptInput{Group: "node v24.22.2", Trial: 2390, Checks: bumpRed}
	f, err := b.runner.BumpAdapt(t.Context(), bumpTrialIn(), 4, adapt)
	if err != nil {
		t.Fatal(err)
	}
	card := bumpOnlyCard(t, b)
	if f.TaskID != card.ID || f.Issue != 2 || f.PR != 1 || !slices.Equal(f.Moves, []factoryd.Move{bumpNodeMove}) {
		t.Fatalf("filed %+v, want card %s with issue 2, pull request 1 and node's move", f, card.ID)
	}
	if card.Source != factoryd.SourceAdapt || card.PRNumber != 1 || !slices.Equal(b.wf.started, []string{card.ID}) {
		t.Errorf("card %+v, started %v: want the adapt card with its pull request, started", card, b.wf.started)
	}
	pr := bumpPull(t, b, 1)
	if pr.Title != "Adapt the code to node v24.22.2 → v24.22.3" || !strings.Contains(pr.Body, "failed after one re-run") ||
		!strings.Contains(pr.Body, "pull request #2390") || !strings.Contains(pr.Body, "--- FAIL: TestX") {
		t.Errorf("pull request %q %q: want the adapt title, the trial's pull request and the failed check's log", pr.Title, pr.Body)
	}
	trial, err := b.runner.BumpTrial(t.Context(), bumpTrialIn(), 4, "node v24.22.2", 2390)
	if err != nil || trial.TaskID == f.TaskID {
		t.Errorf("the trial card %+v %v has the adapt card's ID", trial, err)
	}
	if again, err := b.runner.BumpAdapt(t.Context(), bumpTrialIn(), 4, adapt); err != nil || again.TaskID != f.TaskID || again.PR != f.PR {
		t.Errorf("a second filing %+v %v: want the same card", again, err)
	}
}

// A bump card records its red checks once, and its run reads them from a
// card that ended; the factory's close of a card closes its issue as a
// recorded close of the factory, and a card that ended closes nothing.
func TestABumpCardsRedChecksAndItsClose(t *testing.T) {
	b := newBumpRig(t, bumpMoved)
	ctx := t.Context()
	res, err := b.run()
	if err != nil {
		t.Fatal(err)
	}
	id := res.TaskID
	open, err := b.runner.BumpCard(ctx, id)
	if err != nil || kernel.Final(open.Status) || open.Red || open.SpentEUR != 0 {
		t.Fatalf("an open card reads %+v %v", open, err)
	}
	for range 2 {
		if err := b.runner.BumpRed(ctx, id, bumpRed); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(bumpEvents(t, b, id, factoryd.EventBumpRed)); n != 1 {
		t.Errorf("%d bump_red events, want one", n)
	}
	if red, err := b.runner.BumpCard(ctx, id); err != nil || red.Red {
		t.Errorf("the open card reads %+v %v: its red is read once it ended", red, err)
	}
	const why = "No decision came. The factory closes this card."
	if err := b.runner.BumpClose(ctx, id, why); err != nil {
		t.Fatal(err)
	}
	if is := b.fj.Issue(bumpRepo, 2); is.State != "closed" || len(is.Comments) != 1 || is.Comments[0].Body != why {
		t.Errorf("issue #2 %+v, want it closed with the comment", is)
	}
	closes := func() int {
		events, err := b.store.IntakeEvents(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return len(slices.DeleteFunc(events, func(e factoryd.IntakeEvent) bool { return e.Kind != factoryd.IntakeFactoryClosed }))
	}
	if n := closes(); n != 1 {
		t.Errorf("%d recorded closes of the factory, want one", n)
	}
	bumpSetCard(t, b, id, "closed", 0.25)
	if c, err := b.runner.BumpCard(ctx, id); err != nil || c.Status != "closed" || c.SpentEUR != 0.25 || !c.Red || !slices.Equal(c.Checks, bumpRed) {
		t.Errorf("the closed card reads %+v %v", c, err)
	}
	// a card that failed after its red keeps its checks: its run goes on
	bumpSetCard(t, b, id, "failed", 0.25)
	if c, err := b.runner.BumpCard(ctx, id); err != nil || !c.Red || !slices.Equal(c.Checks, bumpRed) || c.Status != "failed" {
		t.Errorf("the failed card reads %+v %v", c, err)
	}
	if err := b.runner.BumpClose(ctx, id, why); err != nil || closes() != 1 || len(b.fj.Issue(bumpRepo, 2).Comments) != 1 {
		t.Errorf("a close of an ended card: %v, %d closes, comments %v", err, closes(), b.fj.Issue(bumpRepo, 2).Comments)
	}
}

// The routine's run of a bump files the combined card and hands its loop
// the card and its bounds. While a run is in flight a later run holds, and
// once it ended a later run files again.
func TestABumpRunInFlightHoldsTheNextRun(t *testing.T) {
	b := newBumpRig(t, bumpMoved)
	ctx := t.Context()
	res, err := b.run()
	if err != nil || res.Bump == nil || res.Outcome != "filed" {
		t.Fatalf("run %+v %v: want the combined card filed with its loop", res, err)
	}
	card := bumpOnlyCard(t, b)
	if res.Bump.Card.TaskID != card.ID || card.Source != factoryd.SourceBump || !res.Bump.Until.After(bumpDue) || res.Bump.BudgetEUR != 5 {
		t.Errorf("loop %+v, card %+v", res.Bump, card)
	}
	// outside an activity, as here, the handover names no execution: the
	// workflow's own activity does
	if runs := bumpRuns(t, b); len(runs) != 1 || runs[0].LoopWorkflowID != "" || runs[0].LoopRunID != "" {
		t.Errorf("runs %+v: want no execution named outside an activity", runs)
	}
	again, err := b.run()
	if err != nil || again.Bump == nil || again.Bump.Card.TaskID != card.ID || !again.Bump.Until.Equal(res.Bump.Until) || len(bumpCards(t, b)) != 1 || len(b.updates) != 1 {
		t.Errorf("a retried run %+v %v: want the same loop and nothing filed twice", again.Bump, err)
	}
	if ran := bumpEvents(t, b, card.ID, factoryd.EventRoutineRan); len(ran) != 1 || ran[0].Detail["poke"] != nil {
		t.Errorf("routine_ran %+v: the filing pokes nobody, the report does", ran)
	}
	bumpSetCard(t, b, card.ID, "closed", 0)
	held, err := b.runAt(bumpDue.Add(time.Hour))
	if want := "held: run 1 still tries the units of #2 alone"; err != nil || held.Outcome != "held" || held.Note != want {
		t.Errorf("the next run %+v %v: want held, %q", held, err, want)
	}
	if _, err := b.store.EndBumpRun(ctx, bumpProject, "weekly-bump", 1, "closed", "", card.ID, card.IssueNumber, 0, nil); err != nil {
		t.Fatal(err)
	}
	if next, err := b.runAt(bumpDue.Add(2 * time.Hour)); err != nil || next.Outcome != "filed" {
		t.Errorf("the run after the end %+v %v: want it filed", next, err)
	}
}

// A bump run whose loop failed ends failed: no card ends it.
func TestAFailedBumpLoopEndsItsRun(t *testing.T) {
	b := newBumpRig(t, bumpMoved)
	if _, err := b.run(); err != nil {
		t.Fatal(err)
	}
	in := factoryd.RoutineRunInput{Project: bumpProject, Routine: "weekly-bump", Trigger: "cron", Due: bumpDue}
	if err := b.runner.RoutineRunFailed(t.Context(), in, "the bump card's read: forgejo 502"); err != nil {
		t.Fatal(err)
	}
	if runs := bumpRuns(t, b); len(runs) != 1 || runs[0].Ended.IsZero() || runs[0].Outcome != "failed" || runs[0].Note != "the bump card's read: forgejo 502" {
		t.Errorf("runs %+v: want it failed with the words", runs)
	}
}

// A run's activity that hands a loop over, at the run's first filing and at
// each later start of its workflow, names the execution it runs in as the
// one that runs the loop, so the heal pass finds that execution again.
func TestTheRunsActivityNamesItsExecution(t *testing.T) {
	b := newBumpRig(t, bumpMoved)
	in := factoryd.RoutineRunInput{Project: bumpProject, Routine: "weekly-bump", Trigger: "cron", Due: bumpDue}
	start := 0
	once := func() factoryd.RoutineRunResult {
		start++
		var ts testsuite.WorkflowTestSuite
		env := ts.NewTestWorkflowEnvironment()
		env.SetStartWorkflowOptions(client.StartWorkflowOptions{ID: "routine/start-" + string(rune('0'+start))})
		env.RegisterWorkflowWithOptions(func(ctx workflow.Context) error {
			ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: time.Minute})
			return workflow.ExecuteActivity(ctx, factoryd.ActivityRoutineRun, in).Get(ctx, nil)
		}, workflow.RegisterOptions{Name: "run"})
		var res factoryd.RoutineRunResult
		env.RegisterActivityWithOptions(b.runner.RoutineRun, activity.RegisterOptions{Name: factoryd.ActivityRoutineRun})
		env.SetOnActivityCompletedListener(func(_ *activity.Info, result converter.EncodedValue, err error) {
			if err == nil {
				_ = result.Get(&res)
			}
		})
		env.ExecuteWorkflow("run")
		if err := env.GetWorkflowError(); err != nil {
			t.Fatal(err)
		}
		return res
	}
	named := func() string { return bumpRuns(t, b)[0].LoopWorkflowID }
	if res := once(); res.Bump == nil || res.Outcome != "filed" || named() != "routine/start-1" {
		t.Fatalf("the first start %+v, named %q: want the card filed and the execution named", res, named())
	}
	for n := 2; n <= 3; n++ {
		if res := once(); res.Outcome != "filed" || res.Bump == nil || named() != "routine/start-"+string(rune('0'+n)) {
			t.Fatalf("start %d %+v, named %q: want the run in flight handed to its loop and named anew", n, res, named())
		}
	}
	if run := bumpRuns(t, b)[0]; run.LoopRunID != "default-test-run-id" || len(bumpCards(t, b)) != 1 || b.fj.Issue(bumpRepo, 1) == nil || b.fj.Issue(bumpRepo, 3) != nil {
		t.Errorf("run %+v, %d cards: want the execution's run id and nothing filed twice", run, len(bumpCards(t, b)))
	}
}

// The combined card's bound is two hours before the routine's next run,
// and the trials' bound is the run's day or that instant when it comes
// first, so a hold never reaches a later week.
func TestABumpRunEndsBeforeTheNextRunIsDue(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		schedule []policy.Trigger
		// next is the next scheduled hour, 0 when the routine has no cron
		cronHour int
		weekday  time.Weekday
	}{
		"weekly":  {[]policy.Trigger{{Cron: "0 6 * * 1"}}, 6, time.Monday},
		"daily":   {[]policy.Trigger{{Cron: "0 6 * * *"}}, 6, -1},
		"merges":  {[]policy.Trigger{{Merges: 20}}, 0, -1},
		"cronish": {[]policy.Trigger{{Merges: 20}, {Cron: "0 6 * * 1"}}, 6, time.Monday},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBumpRigTree(t, bumpMain(), func(tree *policy.Tree) {
				p := tree.Projects[bumpProject]
				routines := slices.Clone(p.Routines)
				for i := range routines {
					if routines[i].Name == "weekly-bump" {
						routines[i].Schedule = c.schedule
					}
				}
				p.Routines = routines
				tree.Projects[bumpProject] = p
			}, bumpMoved)
			res, err := b.run()
			if err != nil || res.Bump == nil {
				t.Fatalf("run %+v %v", res, err)
			}
			started := bumpRuns(t, b)[0].Started
			day := started.Add(24 * time.Hour)
			if c.cronHour == 0 {
				if !res.Bump.Until.Equal(day) || !res.Bump.CardUntil.Equal(day) {
					t.Errorf("bounds until %v, card until %v, want both a day after %v", res.Bump.Until, res.Bump.CardUntil, started)
				}
				return
			}
			due := res.Bump.CardUntil.Add(2 * time.Hour).In(berlin)
			if due.Hour() != c.cronHour || due.Minute() != 0 || (c.weekday >= 0 && due.Weekday() != c.weekday) || !due.After(started) {
				t.Fatalf("card until %v: want two hours before a scheduled 06:00 after %v", res.Bump.CardUntil, started)
			}
			// no scheduled time falls between the start and the one chosen
			for at := due.AddDate(0, 0, -1); at.After(started); at = at.AddDate(0, 0, -1) {
				if (c.weekday < 0 || at.Weekday() == c.weekday) && at.After(started) {
					t.Errorf("the scheduled time %v lies between the start %v and the card's bound %v", at, started, due)
				}
			}
			if want := bumpMinTime(day, res.Bump.CardUntil); !res.Bump.Until.Equal(want) {
				t.Errorf("until %v, want the earlier of a day after the start %v and the card's bound %v", res.Bump.Until, day, res.Bump.CardUntil)
			}
		})
	}
}

func bumpMinTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}
