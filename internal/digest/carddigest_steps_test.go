package digest_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
)

// criteria stores the criteria verdict rows of the card, dated at the minute of each.
func (g *digestWorld) criteria(source, by string, minute int, rows ...gateresults.CriterionVerdict) {
	g.t.Helper()
	if err := g.pg.PutCriteriaVerdicts(g.t.Context(), cardID, source, by, rows); err != nil {
		g.t.Fatal(err)
	}
	exec(g.t, g.pg, `UPDATE criteria_verdicts SET created_at = $2 WHERE task_id = $1 AND source = $3`, cardID, g.at(minute), source)
}

// A replan pressed on the card carries its note, so its line says what
// the planner was asked.
func TestADigestReplanCarriesItsNote(t *testing.T) {
	g := newDigest(t, 5, nil)
	g.event(1, kernel.EventCardReplanned, "controller", map[string]any{"comment": "deploy/smoke.sh must not demand ADMIN_TOKEN:\nremove the check."})
	steps := g.digest().Folded()
	i := slices.IndexFunc(steps, func(s carddigest.DigestStep) bool { return s.Kind == "replanned" })
	if i < 0 || steps[i].Message != "deploy/smoke.sh must not demand ADMIN_TOKEN: remove the check." {
		t.Fatalf("steps %+v, want the replan's with its note on one line", steps)
	}
}

func TestADigestReadsEveryStepKind(t *testing.T) {
	g := newDigest(t, 25, func(c *kernel.Task) { c.Status, c.PRNumber, c.BudgetEUR = "done", 12, 6.5 })
	g.task(kernel.Task{ID: "t9", Kind: "agent", Repository: "sf/app", IssueNumber: 1409, Status: "done"})
	g.depends(cardID, "t9")
	g.event(1, kernel.EventDependencySet, "sebastian", map[string]any{"depends_on": "t9", "removed": false})
	g.event(2, kernel.EventTaskStatus, kernel.FactoryDecider, map[string]any{"status": "queued", "gate": gateresults.GateIntake})
	g.event(3, kernel.EventTaskStatus, kernel.FactoryDecider, map[string]any{"status": "running", "gate": gateresults.GateSession})
	g.event(4, kernel.EventTaskStatus, kernel.FactoryDecider, map[string]any{"status": "running", "gate": gateresults.GateChecks})
	g.event(5, kernel.EventCardFunded, "sebastian", map[string]any{"amount_eur": 1.0})
	g.event(6, kernel.EventCardExtended, "sebastian", map[string]any{"sessions": 2, "amount_eur": 0.5})
	g.line(7, "checks", map[string]any{"commit": "f00dfeed1234", "state": "failure", "findings": []string{"vet: x unused"}})
	g.line(8, "audit", map[string]any{"commit": "f00dfeed1234", "verdict": gateresults.AuditFindings,
		"findings": []gateresults.AuditFinding{{Item: "Token in a log line", Why: "leaks"}}})
	g.line(9, "handover", map[string]any{"handover": "Fix the vet finding first.\nThen rerun.", "session": "s-1"})
	g.line(10, "escalated", map[string]any{"reason": "the agent asks", "comment": 27009})
	g.event(11, kernel.EventApprovalRequested, kernel.FactoryDecider, map[string]any{"approval": 3, "kind": kernel.ApprovalMerge, "pr": 12})
	g.event(12, kernel.EventCardRetried, "sebastian", map[string]any{"replacement": 1411})
	g.event(13, kernel.EventCardReplanned, "sebastian", map[string]any{"comment": 27010})
	g.event(14, kernel.EventCut, kernel.FactoryDecider, map[string]any{"plan": "t1344", "revision": 3, "into": []any{1412.0, 1413.0}, "session": 2})
	g.event(15, kernel.EventSessionGranted, "sebastian", map[string]any{"comment": 27011})
	g.event(16, kernel.EventPlanQuestionAnswered, "sebastian", map[string]any{"revision": 2, "index": 0, "answer": "Keep the table"})
	g.event(17, kernel.EventTaskStatus, kernel.FactoryDecider, map[string]any{"status": "merged", "gate": gateresults.GateMerge})
	g.event(18, kernel.EventTaskStatus, kernel.FactoryDecider, map[string]any{"status": "done", "gate": ""})
	g.event(18, kernel.EventTaskEnded, kernel.FactoryDecider, map[string]any{"state": "done"})
	g.criteria(factoryd.FinderReview, kernel.FactoryDecider, 19,
		gateresults.CriterionVerdict{Criterion: "C1", Verdict: "met"}, gateresults.CriterionVerdict{Criterion: "C2"})
	g.criteria(factoryd.FinderApprover, "sebastian", 20, gateresults.CriterionVerdict{Criterion: "C2", Verdict: "met"})
	// one step for each row of the card's life, in order, a status move into
	// another gate of the same status folded into its first and the
	// escalated line no step of its own
	want := []struct {
		minute int
		kind   string
	}{{0, "filed"}, {1, "dependency"}, {2, "status"}, {3, "status"}, {5, "funded"}, {6, "extended"}, {7, "checks"}, {8, "audit"},
		{9, "handover"}, {11, "approval"}, {12, "retried"}, {13, "replanned"}, {14, "cut"}, {15, "granted"}, {16, "answer"},
		{17, "merged"}, {18, "ended"}, {19, "criteria"}, {20, "criteria"}}
	d := g.digest()
	steps := d.Folded()
	if len(steps) != len(want) {
		t.Fatalf("%d steps, want %d:\n%s", len(steps), len(want), d.Render())
	}
	for i, w := range want {
		if s := steps[i]; s.Kind != w.kind || !s.At.Equal(g.at(w.minute)) {
			t.Errorf("step %d = %s at %v, want %s at %v", i+1, s.Kind, s.At, w.kind, g.at(w.minute))
		}
	}
	if len(d.Flags) != 0 {
		t.Errorf("flags %v, want none", d.Flags)
	}
}

// Each answer a review finding got is a step of the card, by its answerer,
// so every reader of the card sees that the session refuted a finding or a
// human overruled it before the next review rules.
func TestADigestShowsTheAnswersOfAReviewFinding(t *testing.T) {
	g := newDigest(t, 10, func(c *kernel.Task) { c.Status, c.PRNumber = "running", 12 })
	const finding = "cmd/fake-provider/main.go: nothing addresses the card."
	id := carddigest.FindingID(finding)
	g.line(1, "model_review", map[string]any{"verdict": "concerns", "findings": []string{finding}, "round": 1})
	g.line(2, factoryd.StepFindingAnswer, map[string]any{"finding": id, "text": finding, "answer": factoryd.FindingRefuted, "by": gateresults.ByAgent,
		"why": "The load test's models go to the scripted provider.", "read": []string{"record 3: the tool read, its result: model_alias_target: scripted"}})
	g.line(3, factoryd.StepFindingAnswer, map[string]any{"finding": id, "text": finding, "answer": factoryd.FindingOverruled, "by": "sebastian", "why": "The premise is wrong."})
	text := g.digest().Render()
	for _, want := range []string{"finding_answer by agent → refuted " + id, "finding_answer by sebastian → overruled " + id} {
		if !strings.Contains(text, want) {
			t.Errorf("the digest lacks %q:\n%s", want, text)
		}
	}
}
