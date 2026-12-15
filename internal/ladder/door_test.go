package ladder_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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

// has says list holds name.
func has(list []string, name string) bool {
	return slices.Contains(list, name)
}

// TestTheDoorRefusesMoneyBelowItsRungAndAMergeApprovedOrUnreviewed: rung 0
// draws no money, rung 1 raises no spend limit, and rung 2 approves a merge
// neither a second time nor while a gate's review is unread. The same
// answer passes where its rung may take it.
func TestTheDoorRefusesMoneyBelowItsRungAndAMergeApprovedOrUnreviewed(t *testing.T) {
	// 0.50 EUR left prices one session at the card's 1.00 EUR average, so the extend draws money.
	poor := doorFacts()
	poor.LeftEUR = 0.5
	// A ceiling at the budget leaves no room under it: that same draw raises the limit.
	capped := poor
	capped.CeilingEUR = capped.BudgetEUR
	merge := doorFacts()
	merge.Kind, merge.Autonomy = factoryd.CaseMergeApproval, policy.AutonomyFullAuto
	approved := merge
	approved.ApprovedOn = 41
	unread := merge
	unread.UnreadGates = []string{"review"}

	extend := factoryd.Resolution{Action: factoryd.ActExtend, Args: map[string]any{"sessions": 1}}
	approve := factoryd.Resolution{Action: factoryd.ActApproveMerge}
	for _, tc := range []struct {
		name     string
		f        factoryd.CaseFacts
		rung     int
		res      factoryd.Resolution
		wantFree bool
	}{
		{"rung 0 draws money", poor, 0, extend, false},
		{"rung 1 draws money under the limit", poor, 1, extend, true},
		{"rung 1 raises the limit", capped, 1, extend, false},
		{"rung 2 raises the limit", capped, 2, extend, true},
		{"rung 2 approves a merge not approved before", merge, 2, approve, true},
		{"rung 2 approves a merge it approved already", approved, 2, approve, false},
		{"rung 2 approves a merge with a gate unread", unread, 2, approve, false},
	} {
		got := factoryd.ActRefusal(tc.f, factoryd.ActInput{TaskID: "t-door", Rung: tc.rung, Res: tc.res}, "t-door")
		if (got == "") != tc.wantFree {
			t.Errorf("%s: refusal = %q, want it taken: %v", tc.name, got, tc.wantFree)
		}
	}
}
