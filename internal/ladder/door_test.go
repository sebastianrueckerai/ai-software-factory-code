package ladder_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// doorFacts are a running card's facts with room: every rung's answer the
// table may offer is on offer.
func doorFacts() factoryd.CaseFacts {
	return factoryd.CaseFacts{Kind: factoryd.CaseGateStop, Gate: "review", Attempts: 1, SessionCap: 3, SessionLeastS: 300,
		AgentTimeS: 300, AgentTimeCapS: 3600, BudgetEUR: 5, SpentEUR: 1, LeftEUR: 4, FloorEUR: 0.3, CeilingEUR: 7, MonthLeftEUR: 40,
		PROpen: true, Head: "c1", PR: 9, Checks: "green", Findings: []string{"a1"},
		CardDrawLeft: policy.Draw{Sessions: 2, AgentTime: time.Hour, EUR: 4}, PoolLeft: policy.Draw{Sessions: 30, AgentTime: 30 * time.Hour, EUR: 60}}
}

// offeredNames are the names of the actions the table offers rung on f.
func offeredNames(f factoryd.CaseFacts, rung int) []string {
	var out []string
	for _, a := range factoryd.Offered(f, rung) {
		out = append(out, a.Name)
	}
	return out
}

// TestTheTableOffersTheFactsActions: the rungs' table offers what the case's
// rung and facts offer — the runs and the asks below the human, the human's
// closes and withdrawals at rung 3, a handover at the cap to rung 1 alone
// while a draw bound holds a session, and no handover, extend or replan to a
// report's card.
func TestTheTableOffersTheFactsActions(t *testing.T) {
	atCap := doorFacts()
	atCap.Attempts, atCap.LeftEUR = 3, 1
	human := []string{factoryd.ActReverify, factoryd.ActExtend, factoryd.ActSuccessor, factoryd.ActReplan, factoryd.ActClose, factoryd.ActNote}
	for _, tc := range []struct {
		name string
		f    factoryd.CaseFacts
		rung int
		want []string
	}{
		{"a running stop at rung 3", atCap, 3, human},
		{"a running stop at rung 1", doorFacts(), 1, []string{factoryd.ActResume, factoryd.ActContinue, factoryd.ActHandover, factoryd.ActReverify, factoryd.ActExtend, factoryd.ActSuccessor, factoryd.ActReplan}},
		{"a running stop at rung 2", doorFacts(), 2, []string{factoryd.ActResume, factoryd.ActContinue, factoryd.ActHandover, factoryd.ActReverify, factoryd.ActExtend, factoryd.ActSuccessor, factoryd.ActReplan, factoryd.ActClose, factoryd.ActNote}},
	} {
		if got := offeredNames(tc.f, tc.rung); !slices.Equal(got, tc.want) {
			t.Fatalf("%s: the table offers %v, want %v", tc.name, got, tc.want)
		}
	}
	// a handover at the cap: rung 1 alone, while the draw bound holds a session
	f := doorFacts()
	f.Kind, f.Attempts, f.SessionCap = factoryd.CaseSessionCap, 3, 3
	if got := offeredNames(f, 1); !has(got, factoryd.ActHandover) {
		t.Fatalf("the cap's rung 1 offers %v, want the handover on it", got)
	}
	if got := offeredNames(f, 3); has(got, factoryd.ActHandover) {
		t.Fatalf("the cap's rung 3 offers %v, want no handover to the human", got)
	}
	// a report's card takes no handover, extend or replan
	report := doorFacts()
	report.Gate, report.Report = factoryd.ActivityRunReport, true
	for _, not := range []string{factoryd.ActHandover, factoryd.ActExtend, factoryd.ActReplan} {
		if has(offeredNames(report, 2), not) {
			t.Fatalf("a report's card offers %s, want it off", not)
		}
	}
}

// TestActRefusesAnActionTheTableDoesNotOffer: the door refuses what the
// case may not take and names what it would take instead; through Act the
// refusal is the answer's error.
func TestActRefusesAnActionTheTableDoesNotOffer(t *testing.T) {
	w := newWorldFor(t, func(tree *policy.Tree) {
		p := tree.Projects[demoProject]
		p.Autonomy = policy.AutonomyManual
		p.Escalation = &policy.Escalation{Judgment: policy.JudgmentAutonomousAndAbove}
		tree.Projects[demoProject] = p
	})
	w.repo()
	ctx := w.t.Context()
	issue := w.fj.AddIssue(demoRepo, "sebastian", "the review stopped the card", "work")
	w.task("t-door", "waiting-agent", func(c *kernel.Task) { c.IssueNumber = issue.Number })
	out := w.trip(factoryd.TripInput{TaskID: "t-door", Reason: "the review stopped the card", Kind: factoryd.CaseGateStop})
	if out.Rung != 2 {
		t.Fatalf("the trip = %+v, want the case at rung 2", out)
	}
	out = w.rung2Up("t-door", out)
	// an unoffered action names the take
	_, err := w.r.Act(ctx, factoryd.ActInput{TaskID: "t-door", CaseID: out.CaseID, By: "sebastian", Via: factoryd.ViaChat, Rung: 3,
		Res: factoryd.Resolution{Action: factoryd.ActHandover, Note: "take it"}})
	var refused factoryd.ErrActRefused
	if !errors.As(err, &refused) || !strings.Contains(string(refused), "the human may take") {
		t.Fatalf("a handover at the human = %v, want the refusal naming what the case takes", err)
	}
	// below the floor names the missing money
	f := doorFacts()
	f.LeftEUR, f.FloorEUR = 0.2, 0.3
	resume, _ := factoryd.ActionByName(factoryd.ActResume)
	if got := resume.Applies(f, factoryd.Resolution{Action: factoryd.ActResume}); !strings.Contains(got, "0.20 EUR") {
		t.Fatalf("a resume below the floor = %q, want the missing money named", got)
	}
	// a session running: resume waits for it to end
	f = doorFacts()
	f.Running = true
	if got := resume.Applies(f, factoryd.Resolution{Action: factoryd.ActResume}); !strings.Contains(got, "a session is running") {
		t.Fatalf("a resume beside a session = %q, want the wait named", got)
	}
}

// The retry of a failed dependency names its replacement, and the case
// ends only once the replacement was filed; route approval names what it
// checked, and refuses on checks the head does not have.
func TestARetryNamesItsReplacementAndRouteApprovalNamesWhatItChecked(t *testing.T) {
	w := newWorldFor(t, func(tree *policy.Tree) {
		p := tree.Projects[demoProject]
		p.Autonomy = policy.AutonomyManual
		p.Escalation = &policy.Escalation{Judgment: policy.JudgmentAutonomousAndAbove}
		tree.Projects[demoProject] = p
	})
	w.repo()
	ctx := w.t.Context()
	failedIssue := w.fj.AddIssue(demoRepo, "sebastian", "the dependency stopped", "work")
	w.task("t-a", "failed", func(c *kernel.Task) { c.Source = factoryd.SourceWebhook; c.IssueNumber = failedIssue.Number })
	w.task("t-b", "waiting-deps", func(c *kernel.Task) { c.Source = factoryd.SourceWebhook })
	if err := w.pg.AddTaskDeps(ctx, "t-b", []string{"t-a"}); err != nil {
		t.Fatal(err)
	}
	// the first stop's rung 0 retry, then the replacement's own failure,
	// whose case waits on the human: the case the Act answers
	in := factoryd.DepFailedReason(factoryd.Dependency{TaskID: "t-a", Issue: failedIssue.Number, Status: "failed"}).Input()
	in.TaskID = "t-b"
	w.trip(in)
	again := factoryd.RetryID("t-a")
	replacement, _, err := w.pg.Task(ctx, again)
	if err != nil || replacement.Status != "queued" {
		t.Fatalf("the replacement is %+v (%v), want it queued", replacement, err)
	}
	w.exec(`UPDATE tasks SET status = 'failed', finished_at = clock_timestamp() WHERE id = $1`, again)
	in = factoryd.DepFailedReason(factoryd.Dependency{TaskID: again, Issue: replacement.IssueNumber, Status: "failed"}).Input()
	in.TaskID = "t-b"
	out := w.trip(in)
	if out.Rung != 2 {
		t.Fatalf("the second stop's trip = %+v, want the case at rung 2", out)
	}
	out = w.rung2Up("t-b", out)
	got, err := w.r.Act(ctx, factoryd.ActInput{TaskID: "t-b", CaseID: out.CaseID, By: "sebastian", Via: factoryd.ViaChat, Rung: 3,
		Res: factoryd.Resolution{Action: factoryd.ActRetry, Args: map[string]any{"task_id": again}, Note: "try again"}})
	if err != nil {
		t.Fatal(err)
	}
	second := factoryd.RetryID(again)
	r2, _, err := w.pg.Task(ctx, second)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Did) != 1 || got.Did[0].Action != factoryd.ActRetry ||
		got.Did[0].Args["replacement"] != r2.IssueNumber {
		t.Fatalf("the did rows are %+v, want the retry naming replacement #%d", got.Did, r2.IssueNumber)
	}
	if got.Case.Status != factoryd.CaseResolved {
		t.Fatalf("the case is %s, want it resolved once the replacement was filed", got.Case.Status)
	}

	// route approval names what it checked, and refuses what the head lacks
	green := factoryd.CaseFacts{Kind: factoryd.CaseGateStop, Head: "c1", PR: 9, PROpen: true, Checks: "green", ReviewApproved: true}
	route := factoryd.Resolution{Action: factoryd.ActRouteApproval}
	applies, _ := factoryd.ActionByName(factoryd.ActRouteApproval)
	if why := applies.Applies(green, route); why != "" {
		t.Fatalf("route approval on green checks and an approved review = %q, want it to pass", why)
	}
	blocked := green
	blocked.Checks = "red"
	if why := applies.Applies(blocked, route); !strings.Contains(why, "checks") {
		t.Fatalf("route approval on red checks = %q, want the checks named", why)
	}
}

// has says list holds name.
func has(list []string, name string) bool {
	return slices.Contains(list, name)
}
