package digest_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func TestADigestNamesThePlanOfASuccessorsParent(t *testing.T) {
	g := bareDigest(t, 15)
	g.task(kernel.Task{ID: "t1344", Kind: "agent", Repository: "sf/app", IssueNumber: 1344, Track: policy.TrackPlan})
	if err := g.pg.SetPlanName(t.Context(), "t1344", "session-metrics"); err != nil {
		t.Fatal(err)
	}
	if _, err := g.pg.AddPlanRevision(t.Context(), "t1344", mustJSON(factoryd.Plan{Summary: "s", Cards: []factoryd.PlanCard{{Key: "k1", Role: factoryd.RoleFeature}}}), "r1"); err != nil {
		t.Fatal(err)
	}
	g.card(func(c *kernel.Task) { c.Source, c.Parent, c.PlanKey = factoryd.SourceSuccessor, "t1344", "k1" })
	if h := g.digest().Head; h.Plan != 1344 || h.PlanName != "session-metrics" {
		t.Fatalf("Head = %+v, want plan #1344 session-metrics", h)
	}
}

func TestADigestWithoutATimelineRendersTheEventsAlone(t *testing.T) {
	g := newDigest(t, 35, func(c *kernel.Task) { c.Status, c.SpentEUR = "waiting-human", 1 })
	g.event(30, factoryd.EventTaskStatus, factoryd.FactoryDecider, map[string]any{"status": "waiting-human", "gate": ""})
	g.event(30, factoryd.EventQuestionAsked, factoryd.FactoryDecider, map[string]any{"question": "Which file should change?", "comment": 27003,
		"source": "agent", "reason": "Which file should change?"})
	want := "#1410 · budget 5.00 spent 1.00 holds 0.00 EUR · waiting-human\n" +
		"   1 +0:00   filed by webhook       → direct card\n" +
		"   2 +0:30   ask                    → agent_escalate: Which file should change?\n" +
		"flags: none\n"
	d := g.digest()
	if got := d.Render(); got != want {
		t.Fatalf("Render =\n%s\nwant\n%s", got, want)
	}
	// the same log as a human reads it: the ask's kind gone
	life := []factoryd.LifeLine{
		{Text: "Filed by webhook: direct card."},
		{Text: "It asked: Which file should change?"},
	}
	got := d.Life()
	for i := range got {
		got[i].At = time.Time{}
	}
	if !slices.Equal(got, life) {
		t.Fatalf("Life =\n%+v\nwant\n%+v", got, life)
	}
}

// A raise of the ceiling is a step of its own, which names the ceiling it
// raised to, and an extend that bought agent time says so beside its
// sessions; an extend without agent time reads as it always did.
func TestADigestReadsTheCeilingAndTheAgentTime(t *testing.T) {
	g := newDigest(t, 15, func(c *kernel.Task) { c.BudgetEUR = 5.5 })
	g.event(1, factoryd.EventCardFunded, "sebastian", map[string]any{"ceiling_eur": 9.0, "amount_eur": 0.0, "from_eur": 5.0, "to_eur": 5.0})
	g.event(2, factoryd.EventCardExtended, "sebastian", map[string]any{"sessions": 1, "agent_time_s": 1800, "amount_eur": 0.0})
	g.event(3, factoryd.EventCardExtended, "sebastian", map[string]any{"sessions": 2, "agent_time_s": 0, "amount_eur": 0.5})
	want := "#1410 · budget 5.50 spent 0.00 holds 0.00 EUR · slot held · running\n" +
		"   1 +0:00   filed by webhook       → direct card\n" +
		"   2 +0:01   ceiling by sebastian   → raised to 9.00 EUR\n" +
		"   3 +0:02   extended by sebastian  → 1 session, 30 minutes of agent time, 0.00 EUR\n" +
		"   4 +0:03   extended by sebastian  → 2 sessions, 0.50 EUR\n" +
		"flags: none\n"
	if got := g.digest().Render(); got != want {
		t.Fatalf("Render =\n%s\nwant\n%s", got, want)
	}
}

func TestADigestSkipsAStepKindItDoesNotKnow(t *testing.T) {
	g := newDigest(t, 15, nil)
	g.line(5, "zebra", map[string]any{"stripes": 3})
	g.line(10, "model_review", map[string]any{"verdict": "approve", "round": 1})
	d := g.digest()
	var kinds []string
	for _, s := range d.Steps {
		kinds = append(kinds, s.Kind)
	}
	if want := []string{"filed", "review"}; !slices.Equal(kinds, want) {
		t.Fatalf("step kinds = %v, want %v", kinds, want)
	}
	if d.Steps[1].Ref.Step != "2" {
		t.Fatalf("review ref = %+v, want timeline line 2", d.Steps[1].Ref)
	}
}

// criteria stores the criteria verdict rows of the card, dated at the minute of each.
func (g *digestWorld) criteria(source, by string, minute int, rows ...factoryd.CriterionVerdict) {
	g.t.Helper()
	if err := g.pg.PutCriteriaVerdicts(g.t.Context(), cardID, source, by, rows); err != nil {
		g.t.Fatal(err)
	}
	exec(g.t, g.pg, `UPDATE criteria_verdicts SET created_at = $2 WHERE task_id = $1 AND source = $3`, cardID, g.at(minute), source)
}

func TestADigestReadsEveryStepKind(t *testing.T) {
	g := newDigest(t, 25, func(c *kernel.Task) { c.Status, c.PRNumber, c.BudgetEUR = "done", 12, 6.5 })
	g.task(kernel.Task{ID: "t9", Kind: "agent", Repository: "sf/app", IssueNumber: 1409, Status: "done"})
	g.depends(cardID, "t9")
	g.event(1, factoryd.EventDependencySet, "sebastian", map[string]any{"depends_on": "t9", "removed": false})
	g.event(2, factoryd.EventTaskStatus, factoryd.FactoryDecider, map[string]any{"status": "queued", "gate": factoryd.GateIntake})
	g.event(3, factoryd.EventTaskStatus, factoryd.FactoryDecider, map[string]any{"status": "running", "gate": factoryd.GateSession})
	g.event(4, factoryd.EventTaskStatus, factoryd.FactoryDecider, map[string]any{"status": "running", "gate": factoryd.GateChecks})
	g.event(5, factoryd.EventCardFunded, "sebastian", map[string]any{"amount_eur": 1.0})
	g.event(6, factoryd.EventCardExtended, "sebastian", map[string]any{"sessions": 2, "amount_eur": 0.5})
	g.line(7, "checks", map[string]any{"commit": "f00dfeed1234", "state": "failure", "findings": []string{"vet: x unused"}})
	g.line(8, "audit", map[string]any{"commit": "f00dfeed1234", "verdict": factoryd.AuditFindings,
		"findings": []factoryd.AuditFinding{{Item: "Token in a log line", Why: "leaks"}}})
	g.line(9, "handover", map[string]any{"handover": "Fix the vet finding first.\nThen rerun.", "session": "s-1"})
	g.line(10, "escalated", map[string]any{"reason": "the agent asks", "comment": 27009})
	g.event(11, factoryd.EventApprovalRequested, factoryd.FactoryDecider, map[string]any{"approval": 3, "kind": factoryd.ApprovalMerge, "pr": 12})
	g.event(12, factoryd.EventCardRetried, "sebastian", map[string]any{"replacement": 1411})
	g.event(13, factoryd.EventCardReplanned, "sebastian", map[string]any{"comment": 27010})
	g.event(14, factoryd.EventCut, factoryd.FactoryDecider, map[string]any{"plan": "t1344", "revision": 3, "into": []any{1412.0, 1413.0}, "session": 2})
	g.event(15, factoryd.EventSessionGranted, "sebastian", map[string]any{"comment": 27011})
	g.event(16, factoryd.EventPlanQuestionAnswered, "sebastian", map[string]any{"revision": 2, "index": 0, "answer": "Keep the table"})
	g.event(17, factoryd.EventTaskStatus, factoryd.FactoryDecider, map[string]any{"status": "merged", "gate": factoryd.GateMerge})
	g.event(18, factoryd.EventTaskStatus, factoryd.FactoryDecider, map[string]any{"status": "done", "gate": ""})
	g.event(18, factoryd.EventTaskEnded, factoryd.FactoryDecider, map[string]any{"state": "done"})
	g.criteria(factoryd.FinderReview, factoryd.FactoryDecider, 19,
		factoryd.CriterionVerdict{Criterion: "C1", Verdict: "met"}, factoryd.CriterionVerdict{Criterion: "C2"})
	g.criteria(factoryd.FinderApprover, "sebastian", 20, factoryd.CriterionVerdict{Criterion: "C2", Verdict: "met"})
	want := "#1410 · budget 6.50 spent 0.00 holds 0.00 EUR · done\n" +
		"   1 +0:00   filed by webhook       → depends on #1409 (done)\n" +
		"   2 +0:01   dependency by sebastian → depends on #1409\n" +
		"   3 +0:02   status                 → queued, intake\n" +
		"   4 +0:03   status                 → running, session\n" +
		"   5 +0:05   funded by sebastian    → 1.00 EUR\n" +
		"   6 +0:06   extended by sebastian  → 2 sessions, 0.50 EUR\n" +
		"   7 +0:07   checks                 → failure at f00dfee, findings 4285c299662c\n" +
		"   8 +0:08   audit                  → findings d095c64ba7a3\n" +
		"   9 +0:09   handover               → Fix the vet finding first.\n" +
		"  10 +0:11   approval               → merge, pull request #12\n" +
		"  11 +0:12   retried by sebastian   → as #1411\n" +
		"  12 +0:13   replanned by sebastian → asked for a new plan\n" +
		"  13 +0:14   cut by factoryd        → revision 3 into #1412, #1413 at session 2\n" +
		"  14 +0:15   granted by sebastian   → one more session\n" +
		"  15 +0:16   answer by sebastian    → Keep the table\n" +
		"  16 +0:17   merged                 → pull request #12\n" +
		"  17 +0:18   ended                  → done\n" +
		"  18 +0:19   criteria by review     → C1 met, C2 undecided\n" +
		"  19 +0:20   criteria by sebastian  → C2 met\n" +
		"flags: none\n"
	d := g.digest()
	if got := d.Render(); got != want {
		t.Fatalf("Render =\n%s\nwant\n%s", got, want)
	}
	// the same log as a human reads it: words, a count for the finding
	// ids, no hash, a writer's words apart
	life := []factoryd.LifeLine{
		{Text: "Filed by webhook: depends on #1409 (done)."},
		{Text: "Made to wait by sebastian: depends on #1409."},
		{Text: "Status: queued, intake."},
		{Text: "Status: running, session."},
		{Text: "Money added by sebastian: 1.00 EUR."},
		{Text: "More allowed by sebastian: 2 sessions, 0.50 EUR."},
		{Text: "The checks: failure, 1 finding."},
		{Text: "The security audit: 1 finding."},
		{Text: "Handed over:", Quote: "Fix the vet finding first."},
		{Text: "Asked to approve: merge, pull request #12."},
		{Text: "Tried again by sebastian: as #1411."},
		{Text: "Sent back to the planner by sebastian: asked for a new plan."},
		{Text: "Cut into cards by the factory: revision 3 into #1412, #1413 at session 2."},
		{Text: "Granted by sebastian: one more session."},
		{Text: "Answered by sebastian:", Quote: "Keep the table"},
		{Text: "Merged: pull request #12."},
		{Text: "Ended: done."},
		{Text: "The promises by review: C1 met, C2 undecided."},
		{Text: "The promises by sebastian: C2 met."},
	}
	got := d.Life()
	for i := range got {
		got[i].At = time.Time{}
	}
	if !slices.Equal(got, life) {
		t.Fatalf("Life =\n%+v\nwant\n%+v", got, life)
	}
}

// Two audit findings of one item in one file, at lines a run apart, are one
// finding of the card. The step lists each id once, sorted.
func TestADigestCountsAnAuditFindingOnce(t *testing.T) {
	g := newDigest(t, 15, nil)
	g.line(1, "audit", map[string]any{"commit": "f00dfeed1234", "verdict": factoryd.AuditFindings, "findings": []factoryd.AuditFinding{
		{Item: "secrets", File: "a.go", Line: 154, Why: "a literal"}, {Item: "secrets", File: "a.go", Line: 155, Why: "the literal"},
		{Item: "network egress", File: "b.go", Line: 9, Why: "a new host"}}})
	d := g.digest()
	audit := d.Steps[len(d.Steps)-1]
	if want := []string{"99f3acc590cc", "e60f60b44189"}; audit.Kind != "audit" || !slices.Equal(audit.Findings, want) ||
		audit.Outcome != "findings 99f3acc590cc e60f60b44189" {
		t.Fatalf("audit step = %+v, want the findings %v", audit, want)
	}
}

// An audit finding has one id wherever it stands: the audit step, a check-in's
// verdict on its text and the step's detail all name factoryd.FindingID of the text,
// with a path's capitals folded like every finding's words.
func TestAnAuditFindingHasTheCheckInsID(t *testing.T) {
	g := newDigest(t, 15, nil)
	g.line(10, "audit", map[string]any{"commit": "f00dfeed1234", "verdict": factoryd.AuditFindings,
		"findings": []factoryd.AuditFinding{{Item: "policy and workflow files", File: "CODEOWNERS", Line: 1, Why: "w"}}})
	g.line(12, "checkin", map[string]any{"round": 1, "decision": factoryd.CheckHandover,
		"verdicts": map[string]factoryd.CheckVerdict{"policy and workflow files at CODEOWNERS": {State: factoryd.CheckConfirmed}},
		"record":   factoryd.CheckInRecord{Moment: factoryd.CheckInGate, Decision: factoryd.CheckHandover}})
	want := []string{"86e1569746b6"}
	auditStep := 0
	for i, s := range g.digest().Steps {
		if s.Kind == "audit" {
			auditStep = i + 1
		}
		if (s.Kind == "audit" || s.Kind == "checkin") && !slices.Equal(s.Findings, want) {
			t.Errorf("%s step names %v, want %v", s.Kind, s.Findings, want)
		}
	}
	detail, err := g.r.CardStep(t.Context(), cardID, auditStep, "card", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, "- 86e1569746b6 ") {
		t.Fatalf("detail = %q, want the finding's id 86e1569746b6", detail)
	}
}
