package ladder_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// holdWorld is the world with two agent cards: t-held, the queued card
// under hold, and t-run, its running release card when named.
func holdWorld(t *testing.T, w *world, release string) {
	t.Helper()
	ctx := w.t.Context()
	for _, k := range []kernel.Task{
		{ID: "t-held", Status: "queued", IssueNumber: 1960, Kind: "agent", Repository: demoRepo, Track: policy.TrackDirect},
		{ID: "t-run", Status: "running", IssueNumber: 2062, Kind: "agent", Repository: demoRepo, Track: policy.TrackDirect},
	} {
		if err := w.pg.CreateTask(ctx, k); err != nil {
			t.Fatal(err)
		}
	}
	hold := kernel.CardHold{Reason: "needs the finished pg split", By: "sebastian"}
	if release != "" {
		hold.Release = release
	}
	if ok, err := w.pg.SetCardHold(ctx, "t-held", hold); err != nil || !ok {
		t.Fatalf("SetCardHold = %v, %v; want the hold taken", ok, err)
	}
}

// bound is the world's workflows bound: the admission the pull runs.
func bound(w *world) factoryd.BoundedWorkflows {
	return factoryd.BoundedWorkflows{Workflows: w.wf, Store: w.pg, Policy: func() policy.Tree { return w.tree }}
}

// A held card is not admitted while the queued cards filed after it are:
// bound.Start records its hold's line as its queue reason and starts the
// others; the hold outlives the pull.
func TestAHeldCardIsNotAdmittedWhileOtherQueuedCardsRun(t *testing.T) {
	w := newWorld(t)
	holdWorld(t, w, "")
	ctx := w.t.Context()
	now := time.Now()
	late := kernel.Task{ID: "t-q2", Status: "queued", IssueNumber: 2, Kind: "agent", Repository: demoRepo, Track: policy.TrackDirect, CreatedAt: now}
	if err := w.pg.CreateTask(ctx, late); err != nil {
		t.Fatal(err)
	}
	b := bound(w)
	if err := b.Start(ctx, "t-held"); err != nil {
		t.Fatalf("the held card's start = %v, want it passed with no error", err)
	}
	if err := b.Start(ctx, "t-q2"); err != nil {
		t.Fatal(err)
	}
	started := w.wf.started
	if len(started) != 1 || started[0] != "t-q2" {
		t.Fatalf("the pull started %v, want the queued card alone", started)
	}
	held, _, err := w.pg.Task(ctx, "t-held")
	if err != nil || held.Hold == nil || held.QueueReason == "" {
		t.Fatalf("the held card is %+v (%v), want the hold standing with its queue reason", held.Hold, err)
	}
	if !strings.Contains(held.QueueReason, "pg split") {
		t.Fatalf("the card's queue reason is %q, want the hold's line", held.QueueReason)
	}
}

// The release card's merge ends the hold on the next pull and starts the
// card: the hold ends with the factory's row, and the card starts.
func TestTheReleaseCardsMergeEndsTheHoldAndStartsTheCard(t *testing.T) {
	w := newWorld(t)
	holdWorld(t, w, "t-run")
	ctx := w.t.Context()
	merged := time.Now()
	w.exec(`UPDATE tasks SET status = 'merged', finished_at = $1 WHERE id = 't-run'`, merged)
	if err := bound(w).Start(ctx, "t-held"); err != nil {
		t.Fatal(err)
	}
	held, _, err := w.pg.Task(ctx, "t-held")
	if err != nil || held.Hold != nil || held.AdmittedAt == nil {
		t.Fatalf("the held card is %+v (%v), want it admitted with no hold", held.Hold, err)
	}
	if len(w.wf.started) != 1 || w.wf.started[0] != "t-held" {
		t.Fatalf("the pull started %v, want the held card", w.wf.started)
	}
	if rows := w.eventRows("card_hold_ended"); len(rows) != 1 {
		t.Fatalf("%d card_hold_ended rows, want the factory's", len(rows))
	}
}

// A hold pressed on a card between sessions signals the session's run, so
// the card stops when its session ends.
func TestAHoldBetweenSessionsSignalsTheSession(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	w.task("t-mid", "running", func(c *kernel.Task) { c.IssueNumber = 8 })
	got, err := w.r.HoldCard(ctx, "t-mid", "", "out of the way until the split lands", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Held {
		t.Fatalf("HoldCard = %+v, want it held", got)
	}
	if len(w.wf.signalled) != 1 || !strings.Contains(w.wf.signalled[0], "t-mid") {
		t.Fatalf("the runs signalled %v, want the held card's", w.wf.signalled)
	}
}

// Rung answers on a held case are refused naming the hold, and the table
// offers the held card's case no start.
func TestRungAnswersOnAHeldCaseAreRefusedNamingTheHold(t *testing.T) {
	w := newWorldFor(t, func(tree *policy.Tree) {
		p := tree.Projects[demoProject]
		p.Autonomy = policy.AutonomyManual
		p.Escalation = &policy.Escalation{Judgment: policy.JudgmentAutonomousAndAbove}
		tree.Projects[demoProject] = p
	})
	w.repo()
	ctx := w.t.Context()
	issue := w.fj.AddIssue(demoRepo, "sebastian", "the review stopped the card", "work")
	w.task("t-hold2", "running", func(c *kernel.Task) { c.IssueNumber = issue.Number })
	if ok, err := w.pg.SetCardHold(ctx, "t-hold2", kernel.CardHold{Reason: "out of the way until the split lands", By: "sebastian"}); err != nil || !ok {
		t.Fatalf("SetCardHold = %v, %v", ok, err)
	}
	out := w.trip(factoryd.TripInput{TaskID: "t-hold2", Reason: "the review stopped the card", Kind: factoryd.CaseGateStop})
	if out.Rung != 2 {
		t.Fatalf("the trip = %+v, want the case at rung 2", out)
	}
	// rung 2's answer on the held case: the hold refuses the start
	if _, err := w.pg.AppendCaseStep(ctx, factoryd.CaseStep{CaseID: out.CaseID, Rung: 2,
		Actor: factoryd.ChatUser, Outcome: factoryd.StepInProgress}); err != nil {
		t.Fatal(err)
	}
	_, err := w.r.Act(ctx, factoryd.ActInput{TaskID: "t-hold2", CaseID: out.CaseID, By: factoryd.ChatUser, Via: factoryd.ViaFactoryd, Rung: 2,
		Res: factoryd.Resolution{Action: factoryd.ActResume}})
	if err == nil || !strings.Contains(err.Error(), "hold") {
		t.Fatalf("a resume on a held card's case = %v, want the hold named", err)
	}
}
