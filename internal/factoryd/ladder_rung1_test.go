package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/redact"
	"strings"
	"testing"
	"time"
)

func TestRung1StatementOrderMoneyAndRefusals(t *testing.T) {
	f := CaseFacts{Kind: CaseGateStop, BudgetEUR: 5, SpentEUR: 4, LeftEUR: 1, CeilingEUR: 8,
		PoolLeft: policy.Draw{Sessions: 3, EUR: 6}, CardDrawLeft: policy.Draw{Sessions: 1, EUR: 2},
		Head: "h1", PR: 9, PROpen: true, Checks: "green"}
	got := (assemble(&runnerBase{})).rungStatement(Case{Problem: "PROBLEM"}, f, "DIGEST", []CaseStep{{Rung: 0, Actor: "code", Outcome: "handed_up", Decision: "hand_up", Grounds: "G", Found: "F"}}, 1)
	for _, w := range []string{"budget 5.00", "spent 4.00", "left 1.00", "ceiling 8.00", drawText(f.PoolLeft), drawText(f.CardDrawLeft),
		"This card is in no plan.", "- route_approval: not offered: the newest review of the head did not approve it", "- resume"} {
		if !strings.Contains(got, w) {
			t.Errorf("statement lacks %q:\n%s", w, got)
		}
	}
	at := func(s string) int { return strings.Index(got, s) }
	if !(at("PROBLEM") < at("budget 5.00") && at("budget 5.00") < at("DIGEST") && at("DIGEST") < at("This card is in no plan.") &&
		at("This card is in no plan.") < at("handed_up") && at("handed_up") < at("- route_approval")) {
		t.Errorf("statement parts out of order:\n%s", got)
	}
	for _, rung2 := range []string{"- close", "- raise_ceiling"} {
		if strings.Contains(got, rung2) {
			t.Errorf("rung 1 statement lists %q:\n%s", rung2, got)
		}
	}
}

// At a budget floor, each action the stop keeps off is listed as not offered with
// the stop. The statement also names the answers the card holds there that the
// rung may take, so the check-in's list holds the room alone.
func TestRung1StatementNamesTheAnswersOfAMoneyStop(t *testing.T) {
	floor := CaseFacts{Kind: CaseBudgetFloor, Attempts: 1, SessionCap: 3, AgentTimeS: 600, AgentTimeCapS: 7200, SessionLeastS: 300,
		BudgetEUR: 4, SpentEUR: 4, LeftEUR: 0, FloorEUR: 2, CeilingEUR: 18, MonthLeftEUR: 40,
		PoolLeft: policy.Draw{Sessions: 30, AgentTime: 30 * time.Hour, EUR: 60}, CardDrawLeft: policy.Draw{Sessions: 2, AgentTime: time.Hour, EUR: 4}}
	got := (assemble(&runnerBase{})).rungStatement(Case{Kind: CaseBudgetFloor, Problem: "PROBLEM"}, floor, "DIGEST", nil, 1)
	const answers = " (the card's answers at this stop that the check-in may take: `extend`)\n"
	for _, w := range []string{
		"- resume: not offered: 0.00 EUR is left for a session and an opening needs 2.00 EUR" + answers,
		"- extend\n",
	} {
		if !strings.Contains(got, w) {
			t.Errorf("statement lacks %q:\n%s", w, got)
		}
	}
	// the factory agent takes all three
	got = (assemble(&runnerBase{})).rungStatement(Case{Kind: CaseBudgetFloor, Problem: "PROBLEM"}, floor, "DIGEST", nil, 2)
	if w := "- resume: not offered: 0.00 EUR is left for a session and an opening needs 2.00 EUR (the card's answers at this stop that the factory agent may take: `extend`, `close` and `note`)\n"; !strings.Contains(got, w) {
		t.Errorf("rung 2's statement lacks %q:\n%s", w, got)
	}
}

// A pull request that no longer merges into main is said right after the
// problem, with Forgejo's refusal, and route_approval and reverify are
// listed as not offered for it.
func TestRung1StatementSaysThePullRequestNoLongerMerges(t *testing.T) {
	f := rungFacts
	f.ReviewApproved, f.MergeConflict = true, "the branch conflicts with its base: status 409"
	got := (assemble(&runnerBase{})).rungStatement(Case{Kind: CaseGateStop, Problem: "PROBLEM"}, f, "DIGEST", nil, 1)
	said := "The pull request does not merge into main: the branch conflicts with its base: status 409. Neither reverify nor route_approval clears it:" +
		" the card needs a session that merges main into the branch, which `extend` buys, or the card closes as superseded."
	refusal := func(name string) string {
		return "- " + name + ": not offered: the pull request no longer merges into main (Forgejo refused to merge main into c1), so `" + name +
			"` only runs the gates into the same refusal at the merge queue: the card needs a session that merges main into the branch, which `extend` buys," +
			" or the card closes as superseded when main already carries its work\n"
	}
	for _, w := range []string{"PROBLEM\n" + said + "\n", refusal(ActRouteApproval), refusal(ActReverify), "- extend\n"} {
		if !strings.Contains(got, w) {
			t.Errorf("statement lacks %q:\n%s", w, got)
		}
	}
}

// A case that opened on a merge conflict whose pull request's head moved since says
// the conflict no longer stands and offers the reverify. A conflict that stands or
// is unknown says nothing of it.
func TestRung1StatementSaysAConflictNoLongerStands(t *testing.T) {
	cleared := "The merge conflict standing when this case opened no longer stands: the pull request's head moved since.\n"
	f := rungFacts
	f.ReviewApproved = true
	opened := Case{Kind: CaseGateStop, Problem: "PROBLEM", Facts: map[string]any{"merge_conflict": "the branch conflicts with its base"}}
	got := (assemble(&runnerBase{})).rungStatement(opened, f, "DIGEST", nil, 1)
	if !strings.Contains(got, "PROBLEM\n"+cleared) || !strings.Contains(got, "- reverify\n") {
		t.Errorf("cleared conflict: statement lacks %q right after the problem, or the reverify:\n%s", cleared, got)
	}
	standing := f
	standing.MergeConflict = "the branch conflicts with its base"
	if got := (assemble(&runnerBase{})).rungStatement(opened, standing, "DIGEST", nil, 1); strings.Contains(got, cleared) {
		t.Errorf("standing conflict: statement says it no longer stands:\n%s", got)
	}
	if got := (assemble(&runnerBase{})).rungStatement(Case{Kind: CaseGateStop, Problem: "PROBLEM"}, f, "DIGEST", nil, 1); strings.Contains(got, cleared) {
		t.Errorf("no conflict at the opening: statement says one no longer stands:\n%s", got)
	}
	unread := f
	unread.Partial = []string{"timeline"}
	if got := (assemble(&runnerBase{})).rungStatement(opened, unread, "DIGEST", nil, 1); strings.Contains(got, cleared) {
		t.Errorf("unread timeline: statement says the conflict no longer stands:\n%s", got)
	}
}

func TestRung1StatementCutsAndScrubs(t *testing.T) {
	found := "clone failed https://user:pass@host/x and Authorization: Bearer abc123 " + strings.Repeat("x", 400)
	got := (assemble(&runnerBase{})).rungStatement(Case{}, CaseFacts{}, "D", []CaseStep{{Rung: 1, Actor: "checkin", Found: found}}, 1)
	for _, bad := range []string{"user:pass", "abc123"} {
		if strings.Contains(got, bad) {
			t.Errorf("statement leaks %q:\n%s", bad, got)
		}
	}
	if !strings.Contains(got, "https://[redacted]@host") || !strings.Contains(got, "Bearer [redacted]") {
		t.Errorf("statement does not show both masked:\n%s", got)
	}
	if strings.Contains(got, strings.Repeat("x", 301)) {
		t.Errorf("found text not cut at 300")
	}
}

func TestHumanOnly(t *testing.T) {
	ci := func(kind string) Case {
		return Case{Kind: CaseCheckinHuman, Facts: map[string]any{"reason_kind": kind}}
	}
	// a card with nothing left whose next session needs 5 EUR to open, its
	// start and its time left: a room of 1 draws the 5 EUR from the pool,
	// and at a spend limit of 0 the 5 EUR the limit rises by too
	floor := Case{Kind: CaseBudgetFloor}
	for _, c := range []struct {
		name string
		c    Case
		pool float64
		want bool
	}{
		{"plan_question", Case{Kind: CasePlanQuestion}, 0, false},
		{"plan_confirmation", Case{Kind: CasePlanConfirmation}, 0, false},
		{"goal_conflict", ci(CheckGoalConflict), 0, true},
		{"policy_class", Case{Kind: CasePolicyClass}, 0, true},
		{"access", ci(CheckAccess), 0, true},
		{"spend above policy", ci(CheckSpend), 0, false},
		{"month_cap", Case{Kind: CaseMonthCap}, 0, true},
		{"project_cap", Case{Kind: CaseProjectCap}, 0, true},
		{"day_cap", Case{Kind: CaseDayCap}, 0, true},
		{"merge_approval", Case{Kind: CaseMergeApproval}, 0, false},
		{"gate_stop", Case{Kind: CaseGateStop}, 0, false},
		{"a case the door would refuse at the human", Case{Kind: CaseMonitorFlag, Facts: map[string]any{"flag": "faced_unjudged"}}, 0, true},
		{"another monitor flag", Case{Kind: CaseMonitorFlag, Facts: map[string]any{"flag": "checkin_cut"}}, 0, false},
		{"floor beyond pool", floor, 4, true},
		{"floor within pool", floor, 60, false},
		{"floor equal to pool", floor, 5, false},
		{"floor and the limit's raise beyond pool", floor, -5, true},
		{"floor and the limit's raise within pool", floor, -10, false},
	} {
		f := CaseFacts{FloorEUR: 5, SessionCap: 1, AgentTimeCapS: 3600, CeilingEUR: 18,
			PoolLeft: policy.Draw{Sessions: 5, AgentTime: 5 * time.Hour, EUR: c.pool}}
		if c.pool < 0 {
			f.CeilingEUR, f.PoolLeft.EUR = 0, -c.pool
		}
		got, why := humanOnly(c.c, f)
		if got != c.want || got == (why == "") {
			t.Errorf("%s: humanOnly = %v %q, want %v with a reason iff true", c.name, got, why, c.want)
		}
	}
}

// Rung 1's human-only check, the statement, the face and the issue comment name one
// amount on a budget floor: what a room of 1 adds. The rungs read it from the live
// facts, whatever the case stored when it opened.
func TestTheRungsWeighTheBoardsAmount(t *testing.T) {
	c := Case{Kind: CaseBudgetFloor, Money: &CaseMoney{Kind: "budget"}}
	f := CaseFacts{Kind: CaseBudgetFloor, BudgetEUR: 5.7, SpentEUR: 5.36, LeftEUR: 0.34, ReserveEUR: 0.4, FloorEUR: 0.6, CeilingEUR: 18, MonthLeftEUR: 41.2,
		Attempts: 2, SessionCap: 3, AgentTimeCapS: 7200, LastSession: &LastSessionFacts{CostEUR: 2.62},
		PoolLeft: policy.Draw{Sessions: 30, AgentTime: 30 * time.Hour, EUR: 2}}
	if got, why := humanOnly(c, f); !got || why != "a room of 1 session's worth draws 2.74 EUR from the pool, which holds 30 sessions, 30 hours of agent time and 2.00 EUR" {
		t.Errorf("humanOnly = %v %q, want the human for 2.74 EUR against the pool's 2.00", got, why)
	}
	if got := (assemble(&runnerBase{})).rungStatement(c, f, "D", nil, 1); !strings.Contains(got, "; a room of 1 session's worth needs 2.74 EUR more.\n") {
		t.Errorf("the statement names no 2.74 EUR:\n%s", got)
	}
	if why, want := FaceOf(c, Facts{CaseFacts: f}).Why, "The card has 0.34 EUR left, the review and the audit need 0.40 EUR for themselves, and the card needs 2.74 EUR more to pay its next session."; why != want {
		t.Errorf("the face's why is %q, want %q", why, want)
	}
	opened := func(f CaseFacts) Case {
		var facts map[string]any
		b, _ := json.Marshal(f)
		_ = json.Unmarshal(b, &facts)
		return Case{Kind: CaseBudgetFloor, Facts: facts, Money: tripMoney(CaseBudgetFloor, f)}
	}
	const press = "Press “Give more room”, “End the card” or “Not now” on the board"
	if next := tripNext(opened(f)); !strings.HasPrefix(next, press) {
		t.Errorf("the issue's last line = %q, want it to start %q", next, press)
	}
	f.CeilingEUR = f.BudgetEUR
	if next := tripNext(opened(f)); !strings.HasPrefix(next, press) || Cents(RoomFor(f, 1, true).Limit) != 274 {
		t.Errorf("at the spend limit the issue's last line = %q and the limit rises by %v, want it to start %q and 2.74", next, RoomFor(f, 1, true).Limit, press)
	}
}

func TestRung1StatementWeighsTheCaseKind(t *testing.T) {
	got := (assemble(&runnerBase{})).rungStatement(Case{Kind: CaseMonitorFlag}, CaseFacts{Head: "h1", PR: 9, PROpen: true}, "D", nil, 1)
	if !strings.Contains(got, "\n- settle\n") || strings.Contains(got, "\n- reverify\n") {
		t.Errorf("monitor flag statement:\n%s", got)
	}
}

func TestRung1StatementScrubsDigestAndProblem(t *testing.T) {
	secret := "https://user:pass@host and Authorization: Bearer abc123"
	got := (assemble(&runnerBase{})).rungStatement(Case{Problem: "P " + secret}, CaseFacts{}, "D "+secret, nil, 1)
	if strings.Contains(got, "user:pass") || strings.Contains(got, "abc123") {
		t.Errorf("statement leaks:\n%s", got)
	}
}

func TestRung1StatementScrubsBeforeItCuts(t *testing.T) {
	found := strings.Repeat("x", 285) + " https://user:pass@host/x"
	got := (assemble(&runnerBase{})).rungStatement(Case{}, CaseFacts{}, "D", []CaseStep{{Rung: 1, Found: found}}, 1)
	if strings.Contains(got, "user") || strings.Contains(got, "pass") {
		t.Errorf("cut straddles a secret:\n%s", got)
	}
}

func TestHumanOnlyPoolUnread(t *testing.T) {
	got, why := humanOnly(Case{Kind: CaseBudgetFloor, Money: &CaseMoney{Kind: "budget"}}, CaseFacts{Partial: []string{"pool"}})
	if !got || !strings.Contains(why, "pool could not be read") {
		t.Errorf("humanOnly = %v %q", got, why)
	}
}

func TestRungZeroIgnoresAnUnreadSiblings(t *testing.T) {
	r := assemble(&runnerBase{})
	_, found, _ := r.rungZero(context.Background(), Task{}, Case{Kind: CaseSessionCap}, CaseFacts{Partial: []string{"siblings", "timeline"}}, nil)
	if found != "facts read partly: timeline, which route_approval and rerun_checks would read" {
		t.Errorf("found = %q", found)
	}
}

func TestDigestTextScrubsBeforeItCuts(t *testing.T) {
	const secret = "hunter2-configured-secret"
	scrub := redact.New(secret)
	for _, in := range []string{
		strings.Repeat("x", 105) + " https://user:pass@host/x",
		strings.Repeat("x", 105) + " " + secret,
	} {
		got := digestText(scrub, in)
		for _, bad := range []string{"user", "pass", "hunter2", "configured"} {
			if strings.Contains(got, bad) {
				t.Errorf("digest text of %q leaks %q across the cut: %q", in, bad, got)
			}
		}
	}
}

func TestRetryRefusalCutsTheEndReason(t *testing.T) {
	const lead = "policy version 7: risk class forbidden is forbidden to agents: "
	got := retryRefusal(DepFact{Issue: 20, Status: "failed", Why: lead + strings.Repeat("x", 100) + "\nsecond line"})
	if want := "dependency #20 ended for good: " + lead + strings.Repeat("x", 120-len(lead)) + "…"; got != want {
		t.Errorf("retryRefusal = %q, want %q", got, want)
	}
}

func TestDigestTextScrubsAnUnreadableDigest(t *testing.T) {
	got := DigestText(redact.New("hunter2-configured-secret"), CardDigest{}, errors.New("dial https://user:pass@host: hunter2-configured-secret"))
	if strings.Contains(got, "user:pass") || strings.Contains(got, "hunter2") {
		t.Errorf("DigestText = %q", got)
	}
}

// The monitor opens the case of a refused check-in as of any event flag:
// its state is the check-in's place in the card's life.
func TestFlagCaseOpensForARefusedCheckin(t *testing.T) {
	d := CardDigest{Head: DigestHead{Status: "running"}}
	state, facts, ok := flagCase(d, DigestFlag{Name: "checkin_refused", Detail: "+0:12"})
	if !ok || state != "+0:12" || len(facts) != 0 {
		t.Fatalf("flagCase = %q, %v, %v, want the flag's detail as its state", state, facts, ok)
	}
}
