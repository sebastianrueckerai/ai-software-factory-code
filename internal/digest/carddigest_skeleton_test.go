package digest_test

import (
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// sha256 of each lowercased text, by sha256sum.
const (
	findingA = "metricDivideReplans lacks e.repository = $1"
	findingB = "metricDividePlansByRounds lacks e.repository = $1"
	idA      = "d13e822977d1"
	idB      = "e190a5db3b2b"
)

// skeleton is the render skeleton's card: plan #1344's card on #1402, pushed once, reviewed with two
// findings the check-in confirmed, stopped at its session cap, granted one more session by sebastian
// that pushed nothing twice, now at the merge approval with a budget floor ask open. Its project flags
// two sessions in a row without a push.
func skeleton(t *testing.T) *digestWorld {
	g := bareDigest(t, 700)
	g.setTree(func(tr *policy.Tree) {
		tr.Projects["app"] = policy.ProjectConfig{Repository: "sf/app", Objects: policy.ObjectsFactory, Waits: &policy.Waits{NoPushSessions: 2}}
	})
	g.task(kernel.Task{ID: "t1344", Kind: "agent", Repository: "sf/app", IssueNumber: 1344, Status: "running", Track: policy.TrackPlan})
	if err := g.pg.SetPlanName(t.Context(), "t1344", "session-metrics"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.pg.AddPlanRevision(t.Context(), "t1344", mustJSON(factoryd.Plan{}), "r1"); err != nil {
		t.Fatal(err)
	}
	g.task(kernel.Task{ID: "t1402", Kind: "agent", Repository: "sf/app", IssueNumber: 1402, Status: "done"})
	g.card(func(c *kernel.Task) {
		c.Source, c.Parent, c.PlanRevision = factoryd.SourcePlan, "t1344", 2
		c.Status, c.Gate, c.SpentEUR = "in-review", factoryd.GateApproval, 4.92
	})
	g.depends(cardID, "t1402")
	first := g.session(41, 55, 1, "pushed")
	g.line(55, "pushed", map[string]any{"session": first, "branch": "factory/t1410", "commit": "a1b2c3d4e5f6a7b8"})
	// 0.19 + 22 x 0.01 = 0.41 over 23 rows inside [+41, +55); the rows at +40 and +55 lie outside
	g.spend(g.at(40), 0.50)
	g.spend(g.at(42), 0.19)
	for i := range 22 {
		g.spend(g.at(43).Add(time.Duration(i)*20*time.Second), 0.01)
	}
	g.spend(g.at(55), 0.07)
	g.line(58, "model_review", map[string]any{"pr": 12, "commit": "a1b2c3d4e5f6a7b8", "model": "factory/big", "verdict": "concerns",
		"summary": "two reads miss the repository", "findings": []string{findingA, findingB}, "round": 1})
	g.line(62, "checkin", map[string]any{"round": 1, "decision": factoryd.CheckHandover,
		"verdicts": map[string]factoryd.CheckVerdict{findingA: {State: factoryd.CheckConfirmed}, findingB: {State: factoryd.CheckConfirmed}},
		"record":   factoryd.CheckInRecord{Moment: factoryd.CheckInGate, Decision: factoryd.CheckHandover, ToolCalls: 4}})
	g.event(130, factoryd.EventQuestionAsked, factoryd.FactoryDecider, map[string]any{"question": "Card 1410 asks: grant one more session?",
		"comment": 27001, "case_kind": string(factoryd.CaseSessionCap), "reason": "the card used its sessions"})
	g.event(580, factoryd.EventQuestionAnswered, "sebastian", map[string]any{"answer": "Grant one session", "comment": 27002})
	g.session(581, 590, 4, "no_push")
	g.session(600, 610, 5, "no_push")
	g.spend(g.at(582), 0.10)
	g.spend(g.at(601), 0.20)
	floor := g.caseRow(factoryd.Case{TaskID: cardID, Kind: factoryd.CaseBudgetFloor, StateKey: "k-floor", Status: factoryd.CaseAtHuman,
		Money: &factoryd.CaseMoney{Kind: string(factoryd.CaseBudgetFloor), BudgetEUR: 5, SpentEUR: 4.92}})
	g.caseStep(factoryd.CaseStep{CaseID: floor, Rung: 2, Outcome: factoryd.StepHandedUp})
	return g
}

func TestADigestRendersTheSkeleton(t *testing.T) {
	d := skeleton(t).digest()
	want := "#1410 · plan #1344 session-metrics · budget 5.00 spent 4.92 holds 0.00 EUR · in-review, approval\n" +
		"   1 +0:00   filed by planner       → revision 2, depends on #1402 (done)\n" +
		"   2 +0:41   session 1 small        → pushed a1b2c3d, 0.41 EUR, 23 calls\n" +
		"   3 +0:58   review                 → concerns, findings " + idA + " " + idB + "\n" +
		"   4 +1:02   checkin gate           → confirmed " + idA + " " + idB + ", handover\n" +
		"   5 +2:10   ask                    → session_cap: Card 1410 asks: grant one more session?\n" +
		"   6 +9:40   answer by sebastian    → Grant one session\n" +
		"   7 +9:41   session 4 small        → no push ×2, 0.30 EUR, 2 calls\n" +
		"flags: grant_bought_nothing(session 4), session_no_push(session 4)\n"
	if got := d.Render(); got != want {
		t.Fatalf("Render =\n%s\nwant\n%s", got, want)
	}
	life := []factoryd.LifeLine{
		{Text: "Filed by the planner: revision 2, depends on #1402 (done)."},
		{Text: "Session 1 on small: pushed its work, 0.41 EUR in 23 calls."},
		{Text: "The model review: concerns, 2 findings."},
		{Text: "The check-in at the gate: confirmed 2, handover."},
		{Text: "It asked: Card 1410 asks: grant one more session?"},
		{Text: "Answered by sebastian:", Quote: "Grant one session"},
		{Text: "Session 4 on small: no push, 2 times, 0.30 EUR in 2 calls."},
	}
	got := d.Life()
	for i := range got {
		got[i].At = time.Time{}
	}
	if !slices.Equal(got, life) {
		t.Fatalf("Life =\n%+v\nwant\n%+v", got, life)
	}
	if got := factoryd.FindingID("  MetricDivideReplans\tLACKS   e.repository = $1 "); got != idA {
		t.Fatalf("FindingID of the spaced, upper-case text = %s, want %s", got, idA)
	}
	ask := d.Steps[4]
	if ask.Kind != "ask" || ask.Ref != (factoryd.DigestRef{Comment: "27001", Case: "1", Event: "1"}) {
		t.Fatalf("step 5 = %+v, want the ask with comment 27001 of case 1, event 1", ask)
	}
	if s := d.Steps[1]; s.Ref.Session != "s-1-41" || s.CostEUR < 0.4099 || s.CostEUR > 0.4101 {
		t.Fatalf("step 2 = %+v, want session s-1-41 at 0.41 EUR", s)
	}
}

func TestADigestFoldsConsecutiveIdenticalSteps(t *testing.T) {
	d := skeleton(t).digest()
	if len(d.Steps) != 8 {
		t.Fatalf("Steps = %d, want 8", len(d.Steps))
	}
	folded := d.Folded()
	if len(folded) != 7 {
		t.Fatalf("Folded = %d steps, want 7: %+v", len(folded), folded)
	}
	last := folded[6]
	if last.Kind != "session" || last.Actor != "4 small" || last.Count != 2 || last.N != 7 || last.Ref.Session != "s-4-581" {
		t.Fatalf("folded last = %+v, want session s-4-581, step 7, count 2", last)
	}
	for _, s := range folded[:6] {
		if s.Count != 1 {
			t.Fatalf("folded step %d count = %d, want 1", s.N, s.Count)
		}
	}
}
