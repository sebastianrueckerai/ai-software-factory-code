package digest_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// ladderCase stores case c of the card, opened an hour before its filing unless c says when, with
// its steps in order, and answers its id.
func (g *digestWorld) ladderCase(c factoryd.Case, steps ...factoryd.CaseStep) int64 {
	g.t.Helper()
	c.TaskID = cardID
	if c.OpenedAt.IsZero() {
		c.OpenedAt = g.at(-60)
	}
	id := g.caseRow(c)
	for _, st := range steps {
		st.CaseID = id
		g.caseStep(st)
	}
	return id
}

func TestADigestFlagsAFindingConfirmedTwice(t *testing.T) {
	g := newDigest(t, 45, nil)
	g.line(10, "model_review", map[string]any{"verdict": "concerns", "findings": []string{findingA, findingB}, "round": 1})
	g.line(12, "checkin", map[string]any{"round": 1, "decision": factoryd.CheckHandover,
		"verdicts": map[string]factoryd.CheckVerdict{findingA: {State: factoryd.CheckConfirmed}, findingB: {State: factoryd.CheckConfirmed}},
		"record":   factoryd.CheckInRecord{Moment: factoryd.CheckInGate, Decision: factoryd.CheckHandover}})
	g.line(30, "checkin", map[string]any{"round": 1, "decision": factoryd.RungHandUp,
		"verdicts": map[string]factoryd.CheckVerdict{findingA: {State: factoryd.CheckConfirmed}, findingB: {State: factoryd.CheckDropped}},
		"record":   factoryd.CheckInRecord{Moment: factoryd.CheckInGate, Decision: factoryd.RungHandUp}})
	d := g.digest()
	if want := []factoryd.DigestFlag{{Name: "finding_confirmed_twice", Detail: idA}}; !slices.Equal(d.Flags, want) {
		t.Fatalf("Flags = %v, want %v", d.Flags, want)
	}
	if s := d.Steps[3]; s.Outcome != "confirmed "+idA+", dropped "+idB+", hand_up" || !slices.Equal(s.Findings, []string{idA}) {
		t.Fatalf("second check-in = %+v, want A confirmed and B dropped, findings [A]", s)
	}
}

// The review's findings and the check-in's confirmations of them are two steps: a finding the model
// review raised and the check-in confirmed once is not confirmed twice, with a money ask open
// beside them or not. The second confirmation is the flag (the control that the test can fail).
func TestADigestCountsAReviewsFindingAndOneConfirmationOnceNotTwice(t *testing.T) {
	g := newDigest(t, 25, nil)
	g.line(10, "model_review", map[string]any{"verdict": "concerns", "findings": []string{findingA}, "round": 1})
	g.ladderCase(factoryd.Case{Kind: factoryd.CaseSessionCap, StateKey: "k1", Status: factoryd.CaseOpen,
		Money: &factoryd.CaseMoney{Kind: string(factoryd.CaseSessionCap), BudgetEUR: 5, SpentEUR: 4}})
	checkin := func(m int) {
		g.line(m, "checkin", map[string]any{"round": 1, "decision": factoryd.CheckHandover,
			"verdicts": map[string]factoryd.CheckVerdict{findingA: {State: factoryd.CheckConfirmed}},
			"record":   factoryd.CheckInRecord{Moment: factoryd.CheckInGate, Decision: factoryd.CheckHandover}})
	}
	checkin(12)
	if got := g.digest().Flags; len(got) != 0 {
		t.Fatalf("one review finding, one confirmation: Flags = %v, want none", got)
	}
	checkin(14)
	if got, want := g.digest().Flags, []factoryd.DigestFlag{{Name: "finding_confirmed_twice", Detail: idA}}; !slices.Equal(got, want) {
		t.Fatalf("two confirmations: Flags = %v, want %v", got, want)
	}
}

// k1's answer at minute 10 was tried by the session at 11 that ran; k3's
// at 30 by the sessions at 31 and 41, whose agent never ran, which judge
// no answer.
func TestADigestFlagsAnswerChangedNothing(t *testing.T) {
	g := newDigest(t, 55, nil)
	resolved, later := g.at(10), g.at(30)
	g.ladderCase(factoryd.Case{Kind: factoryd.CaseAgentEscalate, StateKey: "k1", Status: factoryd.CaseResolved, ResolvedAt: &resolved})
	g.ladderCase(factoryd.Case{Kind: factoryd.CaseAgentEscalate, StateKey: "k2", Status: factoryd.CaseWithdrawn})
	g.ladderCase(factoryd.Case{Kind: factoryd.CaseAgentEscalate, StateKey: "k1", Status: factoryd.CaseAtHuman, OpenedAt: g.at(30)},
		factoryd.CaseStep{Rung: 2, Outcome: factoryd.StepHandedUp})
	g.ladderCase(factoryd.Case{Kind: factoryd.CaseAgentEscalate, StateKey: "k2", Status: factoryd.CaseOpen})
	g.ladderCase(factoryd.Case{Kind: factoryd.CaseAgentTimeCap, StateKey: "k3", Status: factoryd.CaseResolved, ResolvedAt: &later})
	g.ladderCase(factoryd.Case{Kind: factoryd.CaseAgentTimeCap, StateKey: "k3", Status: factoryd.CaseOpen, OpenedAt: g.at(50)})
	g.session(11, 20, 1, "escalate")
	g.spend(g.at(12), 0.05)
	g.session(31, 40, 2, string(factoryd.OutcomeNotStarted))
	g.session(41, 45, 3, "escalate")
	g.refusedCall(g.at(42), policy.RefusedProjectCap)
	if got, want := g.digest().Flags, []factoryd.DigestFlag{{Name: "answer_changed_nothing", Detail: "k1"}}; !slices.Equal(got, want) {
		t.Fatalf("Flags = %v, want %v", got, want)
	}
}

func TestADigestFlagsTheOtherPatterns(t *testing.T) {
	handedUp := func(rung int) factoryd.CaseStep { return factoryd.CaseStep{Rung: rung, Outcome: factoryd.StepHandedUp} }
	for _, tc := range []struct {
		name   string
		change func(*kernel.Task)
		seed   func(g *digestWorld) []factoryd.DigestFlag
	}{
		{"a check-in cut before its decision", nil, func(g *digestWorld) []factoryd.DigestFlag {
			g.line(10, "checkin", map[string]any{"round": 1, "record": factoryd.CheckInRecord{Moment: factoryd.CheckInGate, ToolCalls: 3}})
			return []factoryd.DigestFlag{{Name: "checkin_cut", Detail: "+0:10"}}
		}},
		{"a push between them", nil, func(g *digestWorld) []factoryd.DigestFlag {
			for i, outcome := range []string{"no_push", "pushed", "no_push", "no_push"} {
				g.session(5+10*i, 10+10*i, i+1, outcome)
				g.spend(g.at(6+10*i), 0.05)
			}
			return nil
		}},
		{"a failed dependency", nil, func(g *digestWorld) []factoryd.DigestFlag {
			g.task(kernel.Task{ID: "t7", Kind: "agent", Repository: "sf/app", IssueNumber: 7, Status: "failed"})
			g.task(kernel.Task{ID: "t8", Kind: "agent", Repository: "sf/app", IssueNumber: 8, Status: "done"})
			g.depends(cardID, "t8", "t7")
			return []factoryd.DigestFlag{{Name: "dependency_failed", Detail: "#7"}}
		}},
		{"an open case after the end", func(c *kernel.Task) { c.Status = "done" }, func(g *digestWorld) []factoryd.DigestFlag {
			g.ladderCase(factoryd.Case{Kind: factoryd.CaseSessionCap, StateKey: "k1", Status: factoryd.CaseAtHuman}, handedUp(2))
			return []factoryd.DigestFlag{{Name: "issue_open_after_end", Detail: "session_cap"}}
		}},
		{"a case at the human no rung judged", nil, func(g *digestWorld) []factoryd.DigestFlag {
			judged := g.ladderCase(factoryd.Case{Kind: factoryd.CaseOther, StateKey: "k7", Status: factoryd.CaseAtHuman, Problem: "p"},
				handedUp(0), factoryd.CaseStep{Rung: 3, Outcome: factoryd.StepInProgress})
			g.ladderCase(factoryd.Case{Kind: factoryd.CaseOther, StateKey: "k8", Status: factoryd.CaseAtHuman, Problem: "p"}, handedUp(2))
			g.ladderCase(factoryd.Case{Kind: factoryd.CaseOther, StateKey: "k9", Status: factoryd.CaseOpen, Problem: "p"})
			return []factoryd.DigestFlag{{Name: "faced_unjudged", Detail: fmt.Sprint(judged)}}
		}},
		{"a judgment budget case at the human", nil, func(g *digestWorld) []factoryd.DigestFlag {
			g.ladderCase(factoryd.Case{Kind: factoryd.CaseJudgmentBudget, StateKey: "k1", Status: factoryd.CaseAtHuman, Problem: "p"})
			return nil
		}},
		{"a case at the human no rung could judge", nil, func(g *digestWorld) []factoryd.DigestFlag {
			g.ladderCase(factoryd.Case{Kind: factoryd.CaseOther, StateKey: "k1", Status: factoryd.CaseAtHuman, Problem: "p"},
				factoryd.CaseStep{Rung: 0, Outcome: factoryd.StepHandedUp, Found: "not judged: the model provider refused: the model refused the call (400)"})
			return nil
		}},
		{"a case at the human rung 2 handed up", nil, func(g *digestWorld) []factoryd.DigestFlag {
			g.ladderCase(factoryd.Case{Kind: factoryd.CaseOther, StateKey: "k1", Status: factoryd.CaseAtHuman, Problem: "p"}, handedUp(0), handedUp(2))
			return nil
		}},
		{"the flag's own case at the human no rung judged", nil, func(g *digestWorld) []factoryd.DigestFlag {
			g.ladderCase(factoryd.Case{Kind: factoryd.CaseMonitorFlag, StateKey: "faced_unjudged|7", Status: factoryd.CaseAtHuman, Problem: "p",
				Facts: map[string]any{"flag": "faced_unjudged", "detail": "7"}})
			return nil
		}},
		{"a budget no event moved", func(c *kernel.Task) { c.BudgetEUR = 7 }, func(g *digestWorld) []factoryd.DigestFlag {
			return []factoryd.DigestFlag{{Name: "budget_moved_no_event", Detail: "7.00 EUR not 5.00 EUR"}}
		}},
		{"a successor's budget, copied from its card", func(c *kernel.Task) { c.Source, c.BudgetEUR = factoryd.SourceSuccessor, 7 }, nil},
		{"a retry's budget, copied from the card it replaces", func(c *kernel.Task) { c.Source, c.BudgetEUR = factoryd.SourcePlan, 7 }, func(g *digestWorld) []factoryd.DigestFlag {
			g.event(0, factoryd.EventCardCreated, factoryd.FactoryDecider, map[string]any{"by": "sebastian", "issue": 1410, "plan": "t1344", "replaces": "t1300"})
			return nil
		}},
		{"a filing budget the policy no longer gives", func(c *kernel.Task) { c.BudgetEUR = 7 }, func(g *digestWorld) []factoryd.DigestFlag {
			g.event(0, factoryd.EventCardCreated, factoryd.FactoryDecider, map[string]any{"by": "sebastian", "issue": 1410, "budget_eur": 7.0})
			return nil
		}},
		{"a budget no event moved from its filing", func(c *kernel.Task) { c.BudgetEUR = 9 }, func(g *digestWorld) []factoryd.DigestFlag {
			g.event(0, factoryd.EventCardCreated, factoryd.FactoryDecider, map[string]any{"by": "sebastian", "issue": 1410, "budget_eur": 7.0})
			return []factoryd.DigestFlag{{Name: "budget_moved_no_event", Detail: "9.00 EUR not 7.00 EUR"}}
		}},
		{"a human card, which spends no budget", func(c *kernel.Task) { c.Kind, c.BudgetEUR = "human", 0 }, nil},
		{"a budget a fund and an extend moved", func(c *kernel.Task) { c.BudgetEUR = 7.5 }, func(g *digestWorld) []factoryd.DigestFlag {
			g.event(5, factoryd.EventCardFunded, "sebastian", map[string]any{"amount_eur": 2.0})
			g.event(6, factoryd.EventCardExtended, "sebastian", map[string]any{"sessions": 1, "amount_eur": 0.5})
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newDigest(t, 15, tc.change)
			var want []factoryd.DigestFlag
			if tc.seed != nil {
				want = tc.seed(g)
			}
			if got := g.digest().Flags; !slices.Equal(got, want) {
				t.Fatalf("Flags = %v, want %v", got, want)
			}
		})
	}
}
