package ladder_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/objects"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A dependency stop retries its failed card once: rung 0 files the
// replacement, the failed card's issue closes and the case resolves before
// the human is asked. The replacement's own failure hands the case up: no
// second retry.
func TestADependencyStopRetriesOnceThenHandsUp(t *testing.T) {
	w := newWorldFor(t, func(tree *policy.Tree) {
		p := tree.Projects[demoProject]
		p.Autonomy = policy.AutonomyManual
		p.Escalation = &policy.Escalation{Judgment: policy.JudgmentAutonomousAndAbove}
		tree.Projects[demoProject] = p
	})
	w.repo()
	ctx := w.t.Context()
	failed := w.fj.AddIssue(demoRepo, "sebastian", "the dependency stopped", "the card's work")
	w.task("t-a", "failed", func(c *kernel.Task) { c.Source = factoryd.SourceWebhook; c.IssueNumber = failed.Number })
	w.task("t-b", "waiting-deps", func(c *kernel.Task) { c.Source = factoryd.SourceWebhook })
	if err := w.pg.AddTaskDeps(ctx, "t-b", []string{"t-a"}); err != nil {
		t.Fatal(err)
	}
	in := factoryd.DepFailedReason(factoryd.Dependency{TaskID: "t-a", Issue: failed.Number, Status: "failed"}).Input()
	in.TaskID = "t-b"
	out := w.trip(in)
	if out.Resolution == nil || out.Resolution.Action != factoryd.ActRetry {
		t.Fatalf("the trip = %+v, want rung 0's retry", out)
	}
	again := factoryd.RetryID("t-a")
	card, _, err := w.pg.Task(ctx, again)
	if err != nil || card.Status != "queued" {
		t.Fatalf("the replacement is %s (%v), want it queued", card.Status, err)
	}
	if w.fj.Issue(demoRepo, failed.Number).State != "closed" {
		t.Fatalf("the failed card's issue stands, want it closed")
	}
	filed := w.fj.Issue(demoRepo, card.IssueNumber)
	if filed.State != "open" {
		t.Fatalf("the replacement's issue is %q, want it open", filed.State)
	}
	open, err := w.pg.OpenDependencies(ctx, "t-b")
	if err != nil || len(open) != 1 || open[0].TaskID != again {
		t.Fatalf("the open deps are %+v (%v), want the replacement %s", open, err, again)
	}
	if got := w.caseByID(out.CaseID); got.Status != factoryd.CaseResolved || got.Resolution.By != factoryd.FactoryDecider ||
		got.Resolution.Rung != 0 {
		t.Fatalf("the case is %+v, want it resolved on rung 0 by the factory", got)
	}

	// the replacement fails too: the stop hands up, no second retry
	w.exec(`UPDATE tasks SET status = 'failed', finished_at = clock_timestamp() WHERE id = $1`, again)
	in = factoryd.DepFailedReason(factoryd.Dependency{TaskID: again, Issue: card.IssueNumber, Status: "failed"}).Input()
	in.TaskID = "t-b"
	out = w.trip(in)
	if out.Rung != 2 || out.Resolution != nil {
		t.Fatalf("the second trip = %+v, want the case handed to rung 2", out)
	}
	out = w.rung2Up("t-b", out)
	if r2, ok, _ := w.pg.Task(ctx, factoryd.RetryID(again)); ok {
		t.Fatalf("a second replacement %+v stands, want none", r2)
	}
	if got := w.caseByID(out.CaseID); got.Kind != factoryd.CaseDependencyFailed || got.StateKey != again {
		t.Fatalf("the second case is %s on %q, want the failed dependency on %q", got.Kind, got.StateKey, again)
	}
	step := w.stepsOfRung(out.CaseID, 0)
	if step.Outcome != factoryd.StepHandedUp || !strings.Contains(step.Found, "no resolver fits") {
		t.Fatalf("rung 0's step is %q on %q, want no resolver fits", step.Outcome, step.Found)
	}
}

// A review deadlock offers its exits, and a plain gate stop offers the
// re-run beside the replan and the end: the answers' keys are what the
// human and the rungs above decide on.
func TestAReviewDeadlockOffersTheExits(t *testing.T) {
	f := factoryd.CaseFacts{Attempts: 1, SessionCap: 3, AgentTimeCapS: 3600, BudgetEUR: 5, SpentEUR: 1, LeftEUR: 4,
		FloorEUR: 0.3, CeilingEUR: 7, PROpen: true, Head: "c1", Checks: "green",
		CardDrawLeft: policy.Draw{Sessions: 2, AgentTime: time.Hour, EUR: 4}, PoolLeft: policy.Draw{Sessions: 30, AgentTime: 30 * time.Hour, EUR: 60}}
	keys := func(c factoryd.Case) []string {
		var out []string
		for _, a := range factoryd.FaceOf(c, factoryd.Facts{CaseFacts: f, Card: kernel.Task{ID: "t1", IssueNumber: 3}}).Answers {
			out = append(out, a.Key())
		}
		return out
	}
	exits := []string{factoryd.ActExtend, factoryd.ActReverify + "/overrule", factoryd.ActSuccessor, factoryd.ActClose}
	for name, c := range map[string]factoryd.Case{
		"the findings deadlock": {Kind: factoryd.CaseFindingsRepeated},
		"the review concerns":   {Kind: factoryd.CaseGateStop, Facts: map[string]any{"gate": factoryd.ActivityModelReview, factoryd.FactReviewRefused: true}},
	} {
		if got := keys(c); !slices.Equal(got, exits) {
			t.Fatalf("%s offers %v, want the exits %v", name, got, exits)
		}
	}
	plain := factoryd.Case{Kind: factoryd.CaseGateStop, Facts: map[string]any{"reason": "check-in: gate: the checks need a hand"}}
	if got, wantKeys := keys(plain), []string{factoryd.ActReverify, factoryd.ActContinue, factoryd.ActReplan, factoryd.ActClose}; !slices.Equal(got, wantKeys) {
		t.Fatalf("a plain gate stop offers %v, want %v", got, wantKeys)
	}
}

// A stop on a conflicted head names what fixes it, and a budget floor on a
// branch whose work is gone says the work is lost and the next session
// starts from main; a branch never read and a card that ran no session
// lose nothing.
func TestAConflictedHeadNamesTheFixAndABudgetFloorSaysWhenTheWorkIsLost(t *testing.T) {
	conflict := factoryd.CaseFacts{Kind: factoryd.CaseSessionCap, Head: "h2", PR: 9, PROpen: true, Attempts: 3, SessionCap: 3,
		MergeConflict: "the branch conflicts with its base",
		Findings:      []string{"a1"}, AuditFindings: []string{"a1"}, FindingTexts: map[string]string{"a1": "the migration runs outside its transaction"}}
	face := factoryd.FaceOf(factoryd.Case{Kind: factoryd.CaseSessionCap}, factoryd.Facts{CaseFacts: conflict})
	if want := "1 finding is open. The pull request no longer merges into main. Only a session that merges main into its branch fixes that."; face.Story.Left != want {
		t.Fatalf("the conflicted head's story = %q, want %q", face.Story.Left, want)
	}

	lost := factoryd.CaseFacts{Kind: factoryd.CaseBudgetFloor, BudgetEUR: 5, SpentEUR: 4.83, LeftEUR: 0.17, FloorEUR: 0.3, Attempts: 2, BranchRead: true}
	face = factoryd.FaceOf(factoryd.Case{Kind: factoryd.CaseBudgetFloor}, factoryd.Facts{CaseFacts: lost})
	if said := face.Story.Left + face.Story.View + face.Story.Reason; !strings.Contains(said, "is lost") || !strings.Contains(said, "from main") {
		t.Fatalf("the spent floor's face = %+v, want the lost work named", face.Story)
	}
	unread := factoryd.CaseFacts{Kind: factoryd.CaseBudgetFloor, BudgetEUR: 5, SpentEUR: 4.83, LeftEUR: 0.17, FloorEUR: 0.3, Attempts: 2}
	face = factoryd.FaceOf(factoryd.Case{Kind: factoryd.CaseBudgetFloor}, factoryd.Facts{CaseFacts: unread})
	if strings.Contains(face.Story.Left+face.Story.View+face.Story.Reason, "work is lost") {
		t.Fatalf("a branch never read says %+v, want no lost work", face.Story)
	}
}

// A cap's case asks the human to lift the cap, and no rung answers it.
func TestTheCapRowsSayAHumanLiftsTheCap(t *testing.T) {
	w := newWorld(t)
	w.repo()
	capIssue := w.fj.AddIssue(demoRepo, "sebastian", "the cap is reached", "the card's work")
	w.task("t-cap", "waiting-agent", func(c *kernel.Task) { c.IssueNumber = capIssue.Number })
	for _, kind := range []factoryd.CaseKind{factoryd.CaseDayCap, factoryd.CaseMonthCap, factoryd.CaseProjectCap} {
		out := w.trip(factoryd.TripInput{TaskID: "t-cap", Reason: "the cap is reached", Kind: kind})
		if out.Rung != 2 {
			t.Fatalf("%s's trip = %+v, want the case at rung 2", kind, out)
		}
		out = w.rung2Up("t-cap", out)
		if out.Rung != 3 || out.Comment == 0 {
			t.Fatalf("%s's trip after rung 2 = %+v (steps %+v, comments %+v), want the face at the human", kind, out, w.steps(out.CaseID), w.fj.Repo(demoRepo).Issues[capIssue.Number-1].Comments)
		}
		is := w.fj.Repo(demoRepo).Issues[capIssue.Number-1]
		if out.Comment == 0 || len(is.Comments) == 0 {
			t.Fatalf("%s's face posted nothing on #%d, want the cap's ask", kind, capIssue.Number)
		}
		body := is.Comments[len(is.Comments)-1].Body
		if !strings.Contains(body, "Reset") || !strings.Contains(body, "status panel") || !strings.Contains(body, "or end the card?") {
			t.Fatalf("%s's face body = %q, want the lift named and the two answers", kind, body)
		}
	}
}

// A partly read set takes nothing: with the card's timeline unread, rung 0
// hands the case up and its step names the read the routing row needed; no
// routing ran.
func TestRungZeroTakesNothingOnFactsReadPartly(t *testing.T) {
	w := newWorldFor(t, func(tree *policy.Tree) {
		p := tree.Projects[demoProject]
		p.Autonomy = policy.AutonomyManual
		p.Escalation = &policy.Escalation{Judgment: policy.JudgmentAutonomousAndAbove}
		tree.Projects[demoProject] = p
	})
	ctx := w.t.Context()
	w.repo()
	w.obj = unreadObjects{w.obj, "sessions/t1/timeline.jsonl"}
	w.r = w.build(w.pg, w.kube)
	partIssue := w.fj.AddIssue(demoRepo, "sebastian", "the session cap stopped the card", "the card's work")
	w.task("t1", "waiting-agent", func(c *kernel.Task) { c.IssueNumber = partIssue.Number })
	if _, err := w.pg.Record(ctx, kernel.Event{TaskID: "t1", Repository: demoRepo, Kind: factoryd.EventGateHead,
		Actor: "the checks", Via: factoryd.ViaFactoryd, Detail: map[string]any{"head": "h2"}}); err != nil {
		t.Fatal(err)
	}
	out := w.trip(factoryd.TripInput{TaskID: "t1", Reason: factoryd.CapReached + "\nlast: no session produced a result",
		Head: "h2", Kind: factoryd.CaseSessionCap})
	if out.Comment != 0 && w.caseByID(out.CaseID).Status == factoryd.CaseResolved {
		t.Fatalf("the trip = %+v, want no rung 0 resolution", out)
	}
	if out.Resolution != nil || out.Rung != 2 {
		t.Fatalf("the trip = %+v, want rung 0 to take nothing and the case at rung 2", out)
	}
	out = w.rung2Up("t1", out)
	c := w.caseByID(out.CaseID)
	if c.Status != factoryd.CaseAtHuman {
		t.Fatalf("the case is %s, want it at the human", c.Status)
	}
	step := w.stepsOfRung(c.ID, 0)
	if step.Found != "facts read partly: timeline, which route_approval and rerun_checks would read" || step.Outcome != factoryd.StepHandedUp {
		t.Fatalf("rung 0's step is %q on %q, want the unread timeline named", step.Outcome, step.Found)
	}
}

// unreadObjects is the object store with the one key unread.
type unreadObjects struct {
	objects.ObjectStore
	key string
}

func (u unreadObjects) Get(ctx context.Context, key string) ([]byte, error) {
	if key == u.key {
		return nil, fmt.Errorf("the store answers 500")
	}
	return u.ObjectStore.Get(ctx, key)
}

var (
	_ = policy.AutonomyManual
	_ = objects.ObjectStore(nil)
)
