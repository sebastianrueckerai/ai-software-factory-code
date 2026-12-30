package digest_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// ladderCase stores case c of the card, opened an hour before its filing unless c says when, with
// its steps in order, and answers its id.
func (g *digestWorld) ladderCase(c cases.Case, steps ...cases.CaseStep) int64 {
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

// A card's digest raises each flag on the shape of its life the flag names
// and none on the near miss beside it: the monitor opens a case for each
// flag, so a missed flag leaves a stuck card unseen and a false one asks a
// human for nothing.
func TestADigestFlagsEachPatternAndNotItsNearMiss(t *testing.T) {
	handedUp := func(rung int) cases.CaseStep { return cases.CaseStep{Rung: rung, Outcome: cases.StepHandedUp} }
	for _, tc := range []struct {
		name   string
		change func(*kernel.Task)
		seed   func(g *digestWorld) []carddigest.DigestFlag
	}{
		// k1's answer at minute 10 was tried by the session at 11 that ran and the same
		// state came back; k3's at 30 only by sessions whose agent never ran, which judge
		// no answer
		{"an answer that changed nothing", nil, func(g *digestWorld) []carddigest.DigestFlag {
			resolved, later := g.at(10), g.at(30)
			g.ladderCase(cases.Case{Kind: casekinds.CaseAgentEscalate, StateKey: "k1", Status: cases.CaseResolved, ResolvedAt: &resolved})
			g.ladderCase(cases.Case{Kind: casekinds.CaseAgentEscalate, StateKey: "k2", Status: cases.CaseWithdrawn})
			g.ladderCase(cases.Case{Kind: casekinds.CaseAgentEscalate, StateKey: "k1", Status: cases.CaseAtHuman, OpenedAt: g.at(30)},
				cases.CaseStep{Rung: 2, Outcome: cases.StepHandedUp})
			g.ladderCase(cases.Case{Kind: casekinds.CaseAgentEscalate, StateKey: "k2", Status: cases.CaseOpen})
			g.ladderCase(cases.Case{Kind: casekinds.CaseAgentTimeCap, StateKey: "k3", Status: cases.CaseResolved, ResolvedAt: &later})
			g.ladderCase(cases.Case{Kind: casekinds.CaseAgentTimeCap, StateKey: "k3", Status: cases.CaseOpen, OpenedAt: g.at(50)})
			g.session(11, 20, 1, "escalate")
			g.spend(g.at(12), 0.05)
			g.session(31, 40, 2, string(activityio.OutcomeNotStarted))
			g.session(41, 45, 3, "escalate")
			g.refusedCall(g.at(42), policy.RefusedProjectCap)
			return []carddigest.DigestFlag{{Name: "answer_changed_nothing", Detail: "k1"}}
		}},
		{"three sessions without a push, the policy's bound", nil, func(g *digestWorld) []carddigest.DigestFlag {
			for i := range 3 {
				g.session(5+10*i, 10+10*i, i+1, "no_push")
				g.spend(g.at(6+10*i), 0.05)
			}
			return []carddigest.DigestFlag{{Name: "session_no_push", Detail: "session 1"}}
		}},
		{"two sessions without a push", nil, func(g *digestWorld) []carddigest.DigestFlag {
			for i := range 2 {
				g.session(5+10*i, 10+10*i, i+1, "no_push")
				g.spend(g.at(6+10*i), 0.05)
			}
			return nil
		}},
		{"a check-in cut before its decision", nil, func(g *digestWorld) []carddigest.DigestFlag {
			g.line(10, "checkin", map[string]any{"round": 1, "record": sessionfacts.CheckInRecord{Moment: sessionfacts.CheckInGate, ToolCalls: 3}})
			return []carddigest.DigestFlag{{Name: "checkin_cut", Detail: carddigest.ClockText(g.at(10))}}
		}},
		// a check-in at a session's start that gave no answer in its time
		// lets the session go on unjudged and raises no flag: no human is
		// asked about a check the factory could not finish
		{"a start check-in that gave no answer", nil, func(g *digestWorld) []carddigest.DigestFlag {
			g.line(10, "checkin", map[string]any{"round": 1, "decision": sessionfacts.CheckHandover, "reason": "check-in time cap reached after 10m0s",
				"record": sessionfacts.CheckInRecord{Moment: sessionfacts.CheckInGate, Decision: sessionfacts.CheckHandover, ReasonKind: sessionfacts.CheckTimeCap,
					Reason: "check-in time cap reached after 10m0s"}})
			return nil
		}},
		{"an opened proof red on two heads", nil, func(g *digestWorld) []carddigest.DigestFlag {
			for i, commit := range []string{"aaaaaaa1", "bbbbbbb2"} {
				g.line(10+i, "gate_criteria", map[string]any{"commit": commit, "proofs": []map[string]any{
					{"id": "t_a", "kind": "test", "outcome": "failed", "met": false, "line": "TestA failed", "state": "open"}}})
			}
			return []carddigest.DigestFlag{{Name: "opened_proof_red_twice", Detail: "t_a"}}
		}},
		{"an opened proof that ran red on one of three heads: its file was missing from one, the pod died on the other", nil, func(g *digestWorld) []carddigest.DigestFlag {
			for i, p := range []map[string]any{
				{"outcome": "", "not_run": true, "line": "its open proof is not at proofs/a_test.go"},
				{"outcome": "failed", "line": "TestA failed"},
				{"outcome": "no report", "not_run": true, "line": "the proofs pod ended early"}} {
				p["id"], p["kind"], p["met"], p["state"] = "t_a", "test", false, "open"
				g.line(10+i, "gate_criteria", map[string]any{"commit": fmt.Sprint("aaaaaaa", i), "proofs": []map[string]any{p}})
			}
			return nil
		}},
		{"two carried tests not found on two heads, a third written on the second", nil, func(g *digestWorld) []carddigest.DigestFlag {
			gone := func(id, name string) map[string]any {
				return map[string]any{"id": id, "kind": "test", "suite": "./...", "name": name, "outcome": "missing", "not_found": true, "met": false}
			}
			for i, third := range []map[string]any{gone("c", "TestC"), {"id": "c", "kind": "test", "suite": "./...", "name": "TestC", "outcome": "failed", "met": false}} {
				g.line(10+i, "gate_criteria", map[string]any{"commit": fmt.Sprint("aaaaaaa", i), "proofs": []map[string]any{gone("b", "links_b"), gone("a", "has_a"), third}})
			}
			return []carddigest.DigestFlag{{Name: "opened_proof_red_twice", Detail: "a: no test has_a was found in ./...; b: no test links_b was found in ./..."}}
		}},
		{"a carried test not found on two heads, with what its newest run ended with", nil, func(g *digestWorld) []carddigest.DigestFlag {
			for i, said := range []string{"DONE 0 tests", "faq can never run here; rename it"} {
				g.line(10+i, "gate_criteria", map[string]any{"commit": fmt.Sprint("aaaaaaa", i), "proofs": []map[string]any{
					{"id": "c", "kind": "test", "suite": "./x", "name": "faq", "outcome": "missing", "not_found": true, "met": false, "message": said}}})
			}
			return []carddigest.DigestFlag{{Name: "opened_proof_red_twice", Detail: "c: no test faq was found in ./x, and its run ended with: faq can never run here, rename it"}}
		}},
		{"a carried test not found on two heads whose name a replan changed since", nil, func(g *digestWorld) []carddigest.DigestFlag {
			for i, name := range []string{"faq", "faq", "TestFaq"} {
				g.line(10+i, "gate_criteria", map[string]any{"commit": fmt.Sprint("aaaaaaa", i), "proofs": []map[string]any{
					{"id": "c", "kind": "test", "suite": "./x", "name": name, "outcome": "missing", "not_found": true, "met": false}}})
			}
			return nil
		}},
		{"a carried test not found on two runs of one head, one that failed on two heads, one not found on two heads and then there", nil, func(g *digestWorld) []carddigest.DigestFlag {
			carried := func(id, outcome string, notFound bool) map[string]any {
				return map[string]any{"id": id, "kind": "test", "suite": "./x", "name": "Test" + id, "outcome": outcome, "not_found": notFound, "met": outcome == "passed"}
			}
			for i, line := range []struct {
				commit string
				proofs []map[string]any
			}{
				{"aaaaaaa1", []map[string]any{carried("same", "missing", true), carried("red", "failed", false), carried("late", "missing", true)}},
				{"bbbbbbb2", []map[string]any{carried("same", "missing", false), carried("red", "failed", false), carried("late", "missing", true)}},
				{"aaaaaaa1", []map[string]any{carried("same", "missing", true), carried("red", "failed", false), carried("late", "passed", false)}},
			} {
				g.line(10+i, "gate_criteria", map[string]any{"commit": line.commit, "proofs": line.proofs})
			}
			return nil
		}},
		{"a push between them", nil, func(g *digestWorld) []carddigest.DigestFlag {
			for i, outcome := range []string{"no_push", "pushed", "no_push", "no_push"} {
				g.session(5+10*i, 10+10*i, i+1, outcome)
				g.spend(g.at(6+10*i), 0.05)
			}
			return nil
		}},
		{"a failed dependency", nil, func(g *digestWorld) []carddigest.DigestFlag {
			g.task(kernel.Task{ID: "t7", Kind: "agent", Repository: "sf/app", IssueNumber: 7, Status: "failed"})
			g.task(kernel.Task{ID: "t8", Kind: "agent", Repository: "sf/app", IssueNumber: 8, Status: "done"})
			g.depends(cardID, "t8", "t7")
			return []carddigest.DigestFlag{{Name: "dependency_failed", Detail: "#7"}}
		}},
		{"an open case after the end", func(c *kernel.Task) { c.Status = "done" }, func(g *digestWorld) []carddigest.DigestFlag {
			g.ladderCase(cases.Case{Kind: casekinds.CaseSessionCap, StateKey: "k1", Status: cases.CaseAtHuman}, handedUp(2))
			return []carddigest.DigestFlag{{Name: "issue_open_after_end", Detail: "session_cap"}}
		}},
		{"a case at the human no rung judged", nil, func(g *digestWorld) []carddigest.DigestFlag {
			judged := g.ladderCase(cases.Case{Kind: casekinds.CaseOther, StateKey: "k7", Status: cases.CaseAtHuman, Problem: "p"},
				handedUp(0), cases.CaseStep{Rung: 3, Outcome: cases.StepInProgress})
			g.ladderCase(cases.Case{Kind: casekinds.CaseOther, StateKey: "k8", Status: cases.CaseAtHuman, Problem: "p"}, handedUp(2))
			g.ladderCase(cases.Case{Kind: casekinds.CaseOther, StateKey: "k9", Status: cases.CaseOpen, Problem: "p"})
			return []carddigest.DigestFlag{{Name: "faced_unjudged", Detail: fmt.Sprint(judged)}}
		}},
		{"a judgment budget case at the human", nil, func(g *digestWorld) []carddigest.DigestFlag {
			g.ladderCase(cases.Case{Kind: casekinds.CaseJudgmentBudget, StateKey: "k1", Status: cases.CaseAtHuman, Problem: "p"})
			return nil
		}},
		{"a case at the human no rung could judge", nil, func(g *digestWorld) []carddigest.DigestFlag {
			g.ladderCase(cases.Case{Kind: casekinds.CaseOther, StateKey: "k1", Status: cases.CaseAtHuman, Problem: "p"},
				cases.CaseStep{Rung: 0, Outcome: cases.StepHandedUp, Found: "not judged: the model provider refused: the model refused the call (400)"})
			return nil
		}},
		{"a case at the human rung 2 handed up", nil, func(g *digestWorld) []carddigest.DigestFlag {
			g.ladderCase(cases.Case{Kind: casekinds.CaseOther, StateKey: "k1", Status: cases.CaseAtHuman, Problem: "p"}, handedUp(0), handedUp(2))
			return nil
		}},
		{"the flag's own case at the human no rung judged", nil, func(g *digestWorld) []carddigest.DigestFlag {
			g.ladderCase(cases.Case{Kind: casekinds.CaseMonitorFlag, StateKey: "faced_unjudged|7", Status: cases.CaseAtHuman, Problem: "p",
				Facts: map[string]any{"flag": "faced_unjudged", "detail": "7"}})
			return nil
		}},
		{"a budget no event moved", func(c *kernel.Task) { c.BudgetEUR = 7 }, func(g *digestWorld) []carddigest.DigestFlag {
			return []carddigest.DigestFlag{{Name: "budget_moved_no_event", Detail: "7.00 EUR not 5.00 EUR"}}
		}},
		{"a successor's budget, copied from its card", func(c *kernel.Task) { c.Source, c.BudgetEUR = kernel.SourceSuccessor, 7 }, nil},
		{"a retry's budget, copied from the card it replaces", func(c *kernel.Task) { c.Source, c.BudgetEUR = kernel.SourcePlan, 7 }, func(g *digestWorld) []carddigest.DigestFlag {
			g.event(0, kernel.EventCardCreated, kernel.FactoryDecider, map[string]any{"by": "sebastian", "issue": 1410, "plan": "t1344", "replaces": "t1300"})
			return nil
		}},
		{"a filing budget the policy no longer gives", func(c *kernel.Task) { c.BudgetEUR = 7 }, func(g *digestWorld) []carddigest.DigestFlag {
			g.event(0, kernel.EventCardCreated, kernel.FactoryDecider, map[string]any{"by": "sebastian", "issue": 1410, "budget_eur": 7.0})
			return nil
		}},
		{"a budget no event moved from its filing", func(c *kernel.Task) { c.BudgetEUR = 9 }, func(g *digestWorld) []carddigest.DigestFlag {
			g.event(0, kernel.EventCardCreated, kernel.FactoryDecider, map[string]any{"by": "sebastian", "issue": 1410, "budget_eur": 7.0})
			return []carddigest.DigestFlag{{Name: "budget_moved_no_event", Detail: "9.00 EUR not 7.00 EUR"}}
		}},
		{"a human card, which spends no budget", func(c *kernel.Task) { c.Kind, c.BudgetEUR = "human", 0 }, nil},
		{"a budget a fund and an extend moved", func(c *kernel.Task) { c.BudgetEUR = 7.5 }, func(g *digestWorld) []carddigest.DigestFlag {
			g.event(5, kernel.EventCardFunded, "sebastian", map[string]any{"amount_eur": 2.0})
			g.event(6, kernel.EventCardExtended, "sebastian", map[string]any{"sessions": 1, "amount_eur": 0.5})
			return nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newDigest(t, 15, tc.change)
			var want []carddigest.DigestFlag
			if tc.seed != nil {
				want = tc.seed(g)
			}
			if got := g.digest().Flags; !slices.Equal(got, want) {
				t.Fatalf("Flags = %v, want %v", got, want)
			}
		})
	}
}
