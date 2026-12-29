package ladder_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// doorFacts are a running card's facts with room: every rung's answer the
// table may offer is on offer.
func doorFacts() cases.CaseFacts {
	return cases.CaseFacts{Kind: casekinds.CaseGateStop, Gate: "review", Attempts: 1, SessionCap: 3, SessionLeastS: 300,
		AgentTimeS: 300, AgentTimeCapS: 3600, BudgetEUR: 5, SpentEUR: 1, LeftEUR: 4, FloorEUR: 0.3, CeilingEUR: 7, MonthLeftEUR: 40,
		PROpen: true, Head: "c1", PR: 9, Checks: "green", Findings: []string{"a1"},
		CardDrawLeft: policy.Draw{Sessions: 2, AgentTime: time.Hour, EUR: 4}, PoolLeft: policy.Draw{Sessions: 30, AgentTime: 30 * time.Hour, EUR: 60}}
}

// offeredNames are the names of the actions the table offers rung on f.
func offeredNames(f cases.CaseFacts, rung int) []string {
	var out []string
	for _, a := range factoryd.Offered(f, rung) {
		out = append(out, a.Name)
	}
	return out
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
	merge.Kind, merge.Autonomy = casekinds.CaseMergeApproval, policy.AutonomyFullAuto
	approved := merge
	approved.ApprovedOn = 41
	unread := merge
	unread.UnreadGates = []string{"review"}
	raw, err := json.Marshal(factoryd.MergeSpec{RiskClass: "migration", Kept: "A migration of it drops a table."})
	if err != nil {
		t.Fatal(err)
	}
	ask, err := factoryd.RequestCase(kernel.ApprovalRequest{TaskID: "t-door", Kind: kernel.ApprovalMerge, PRNumber: 9, Spec: raw})
	if err != nil {
		t.Fatal(err)
	}
	kept := merge
	kept.AtCase(ask)

	extend := cases.Resolution{Action: cases.ActExtend, Args: map[string]any{"sessions": 1}}
	approve := cases.Resolution{Action: cases.ActApproveMerge}
	for _, tc := range []struct {
		name     string
		f        cases.CaseFacts
		rung     int
		res      cases.Resolution
		wantFree bool
	}{
		{"rung 0 draws money", poor, 0, extend, false},
		{"rung 1 draws money under the limit", poor, 1, extend, true},
		{"rung 1 raises the limit", capped, 1, extend, false},
		{"rung 2 raises the limit", capped, 2, extend, true},
		{"rung 2 approves a merge not approved before", merge, 2, approve, true},
		{"rung 2 approves a merge it approved already", approved, 2, approve, false},
		{"rung 2 approves a merge with a gate unread", unread, 2, approve, false},
		{"rung 2 approves a merge that the change itself keeps with a human", kept, 2, approve, false},
	} {
		got := factoryd.ActRefusal(tc.f, factoryd.ActInput{TaskID: "t-door", Rung: tc.rung, Res: tc.res}, "t-door")
		if (got == "") != tc.wantFree {
			t.Errorf("%s: refusal = %q, want it taken: %v", tc.name, got, tc.wantFree)
		}
	}
}
