package ladder_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const askedCap = "Card 1410 asks: grant one more session?"

// ask records a card's question row as Escalate writes it.
func (w *world) ask(taskID string, detail map[string]any) {
	w.t.Helper()
	w.record(taskID, factoryd.EventQuestionAsked, factoryd.FactoryDecider, factoryd.ViaFactoryd, detail)
}

func (w *world) record(taskID, kind, actor, via string, detail map[string]any) {
	w.t.Helper()
	if _, err := w.pg.Record(w.t.Context(), kernel.Event{Repository: demoRepo, TaskID: taskID, IssueNumber: w.issueOf(taskID),
		Kind: kind, Actor: actor, Via: via, Detail: detail}); err != nil {
		w.t.Fatalf("Record %s: %v", kind, err)
	}
}

func (w *world) issueOf(taskID string) int64 {
	w.t.Helper()
	task, _, err := w.pg.Task(w.t.Context(), taskID)
	if err != nil {
		w.t.Fatal(err)
	}
	return task.IssueNumber
}

func capAskRow(comment int64) map[string]any {
	return map[string]any{"question": askedCap, "ask": askedCap, "comment": comment, "case_kind": string(factoryd.CaseSessionCap),
		"reason": factoryd.CapReached + "\nlast: the review asked for changes", "why": "the card used its 3 sessions",
		"choices": []string{"Grant one session", "Leave it waiting"}}
}

func (w *world) caseOf(taskID string, status string) []factoryd.Case {
	w.t.Helper()
	cs, err := w.pg.CasesOf(w.t.Context(), taskID)
	if err != nil {
		w.t.Fatal(err)
	}
	var out []factoryd.Case
	for _, c := range cs {
		if c.Status == status {
			out = append(out, c)
		}
	}
	return out
}

// An ask opens its case once, however often the card asks again, and the
// asks of a card that has no row open nothing.
func TestAnAskOpensOneCaseThatAnAskAgainOnlyAddsAStepTo(t *testing.T) {
	w := newWorld(t)
	w.task("t-ask", "waiting-human", func(t *kernel.Task) { t.IssueNumber = 1410; t.BudgetEUR = 5 })
	w.ask("t-ask", capAskRow(27001))
	open := w.openCases("t-ask")
	if len(open) != 1 {
		t.Fatalf("one ask opened %d cases, want 1", len(open))
	}
	c := open[0]
	if c.Kind != factoryd.CaseSessionCap || c.Status != factoryd.CaseOpen || c.OwnerRung != 0 || c.NextWakeAt == nil || c.CommentID != 0 {
		t.Fatalf("the case = %+v, want a session cap case open on rung 0, due to climb, with no face", c)
	}
	if steps := w.steps(c.ID); len(steps) != 0 {
		t.Fatalf("steps = %+v, want none before its face", steps)
	}

	w.ask("t-ask", map[string]any{"question": factoryd.CapReached, "comment": int64(27002), "case_kind": string(factoryd.CaseOther),
		"reason": factoryd.HealedReason, "asked_again": factoryd.AgainRestart})
	w.ask("t-ask", capAskRow(27003))
	if n := len(w.openCases("t-ask")); n != 1 {
		t.Fatalf("an ask again left %d live cases, want the one", n)
	}
	var found []string
	for _, s := range w.steps(c.ID) {
		found = append(found, s.Found)
	}
	if want := []string{"asked again after a restart"}; !slices.Equal(found, want) {
		t.Fatalf("steps found %q, want %q", found, want)
	}

	w.ask("t-gone", map[string]any{"question": "Is it gone?"})
	if cs, err := w.pg.CasesOf(t.Context(), "t-gone"); err != nil || len(cs) != 0 {
		t.Fatalf("a card with no row got cases %+v, %v", cs, err)
	}
}

// An answer ends the newest live ask of its card and no other; a comment
// ends one case; a withdrawn ask ends withdrawn; an answer that names its
// case ends that case.
func TestAnAnswerEndsTheOneAskItAnswersAndAWithdrawalEndsItsOwn(t *testing.T) {
	w := newWorld(t)
	w.task("t-ans", "waiting-human", func(t *kernel.Task) { t.IssueNumber = 1410; t.BudgetEUR = 5 })
	w.ask("t-ans", capAskRow(27001))
	w.ask("t-ans", map[string]any{"question": factoryd.AgentAsks + "which file?", "ask": factoryd.AgentAsks + "which file?",
		"comment": int64(27002), "source": "agent", "reason": factoryd.AgentAsks + "which file?"})
	open := w.openCases("t-ans")
	if len(open) != 2 {
		t.Fatalf("two asks opened %d cases, want 2", len(open))
	}
	older, newer := open[0], open[1]

	w.record("t-ans", factoryd.EventQuestionAnswered, "sebastian", factoryd.ViaWebhook, map[string]any{"answer": "the shared one", "comment": int64(27050)})
	if got := w.caseByID(newer.ID); got.Status != factoryd.CaseResolved || got.Resolution == nil || got.Resolution.By != "sebastian" || got.Resolution.Rung != 3 {
		t.Fatalf("the newer ask = %+v, want it resolved by sebastian's answer on rung 3", got)
	}
	if got := w.caseByID(older.ID); got.Status == factoryd.CaseResolved {
		t.Fatalf("one answer comment ended both asks")
	}

	w.record("t-ans", factoryd.EventQuestionAnswered, "sebastian", factoryd.ViaChat, map[string]any{
		"action": factoryd.ActReplan, "case_id": older.ID, "comment": int64(27051)})
	if got := w.caseByID(older.ID); got.Status != factoryd.CaseResolved || got.Resolution == nil || got.Resolution.Action != factoryd.ActReplan {
		t.Fatalf("the answer naming the older case left it %+v", got)
	}

	w.task("t-wd", "waiting-human", func(t *kernel.Task) { t.IssueNumber = 1411 })
	w.ask("t-wd", capAskRow(27060))
	wd := w.openCases("t-wd")[0]
	w.record("t-wd", factoryd.EventQuestionWithdrawn, factoryd.FactoryDecider, factoryd.ViaFactoryd, map[string]any{
		"case_id": wd.ID, "reason": "the wait ended"})
	if got := w.caseByID(wd.ID); got.Status != factoryd.CaseWithdrawn {
		t.Fatalf("a withdrawn ask left its case %s, want withdrawn", got.Status)
	}
}

// A merge case follows its approval: a newer request supersedes the older
// one, a merge or a denial ends it, a refused merge reopens it, and an
// undone decision opens the same case again, due now.
func TestAMergeCaseFollowsItsApprovalThroughEveryWayOutOfPending(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.task("t-mg", "waiting-human", func(t *kernel.Task) { t.IssueNumber = 1412 })
	file := func(head string) int64 {
		id := w.openMerge("t-mg", head)
		w.record("t-mg", factoryd.EventApprovalRequested, factoryd.FactoryDecider, factoryd.ViaFactoryd, map[string]any{
			"approval": id, "kind": factoryd.ApprovalMerge, "pr": int64(1479), "class": "standard", "factory": false, "red_checks": true})
		return id
	}
	only := func() factoryd.Case {
		t.Helper()
		open := w.openCases("t-mg")
		if len(open) != 1 {
			t.Fatalf("live cases = %d, want 1", len(open))
		}
		return open[0]
	}
	file("h1")
	first := only()
	b := file("h2")
	second := only()
	if got := w.caseByID(first.ID); got.Status != factoryd.CaseWithdrawn || got.Resolution == nil || got.Resolution.Reason != "superseded by a newer request" {
		t.Fatalf("the superseded case = %+v, want withdrawn as superseded", got)
	}
	if second.StateKey != "pr:1479@h2" || second.Follows != first.ID {
		t.Fatalf("the second case = %+v, want pr:1479@h2 following %d", second, first.ID)
	}

	w.record("t-mg", factoryd.EventQuestionAnswered, "sebastian", factoryd.ViaWebhook, map[string]any{"comment": int64(27009)})
	if got := w.caseByID(second.ID); got.Status != factoryd.CaseOpen {
		t.Fatalf("a comment answer ended the merge case: %+v", got)
	}

	if err := w.pg.ResolveApprovals(ctx, "t-mg", factoryd.ApprovalMerge, "approved", "sebastian", "merged by factory-merge at h2"); err != nil {
		t.Fatal(err)
	}
	if got := w.caseByID(second.ID); got.Status != factoryd.CaseResolved || got.Resolution.Action != factoryd.ActApproveMerge {
		t.Fatalf("the merged case = %+v, want resolved approve", got)
	}
	if err := w.pg.ReopenApproval(ctx, "t-mg", factoryd.ApprovalMerge, "waiting: Forgejo refused the merge"); err != nil {
		t.Fatal(err)
	}
	third := only()
	if third.StateKey != "pr:1479@h2" || third.Follows != second.ID {
		t.Fatalf("the reopened case = %+v, want pr:1479@h2 following %d", third, second.ID)
	}

	if err := w.pg.DecideApproval(ctx, b, factoryd.ApprovalMerge, "denied", "sebastian", "changes requested: no"); err != nil {
		t.Fatal(err)
	}
	if got := w.caseByID(third.ID); got.Status != factoryd.CaseResolved || got.Resolution.Action != factoryd.ActDenyMerge {
		t.Fatalf("the denied case = %+v, want resolved deny", got)
	}
	if err := w.pg.UndecideApproval(ctx, b, "the signal failed"); err != nil {
		t.Fatal(err)
	}
	again := only()
	if again.ID != third.ID || again.OwnerRung != 0 || again.Resolution != nil || again.NextWakeAt == nil {
		t.Fatalf("the undone case = %+v, want case %d open again at rung 0 and due", again, third.ID)
	}
	steps := w.steps(again.ID)
	if len(steps) != 1 || steps[0].Actor != factoryd.FactoryDecider || steps[0].Outcome != factoryd.StepHandedUp || steps[0].Found != "approval undone: the signal failed" {
		t.Fatalf("steps = %+v, want one hand-up by factoryd naming the undone approval", steps)
	}
}

// A plain reply on a cap's issue ends no cap ask; an answer that carries its
// action does, and a row naming another card's case ends nothing there.
func TestAReplyAloneLeavesACapAskLiveAndAnActionEndsIt(t *testing.T) {
	w := newWorld(t)
	kinds := []struct {
		task string
		kind factoryd.CaseKind
	}{{"t-at", factoryd.CaseAgentTimeCap}, {"t-sc", factoryd.CaseSessionCap}, {"t-dc", factoryd.CaseDayCap}}
	live := map[string]factoryd.Case{}
	for n, k := range kinds {
		w.task(k.task, "waiting-human", func(t *kernel.Task) { t.IssueNumber = int64(1600 + n) })
		row := capAskRow(int64(28100 + n))
		row["case_kind"] = string(k.kind)
		w.ask(k.task, row)
		live[k.task] = w.openCases(k.task)[0]
		w.record(k.task, factoryd.EventQuestionAnswered, "sebastian", factoryd.ViaWebhook, map[string]any{"comment": int64(28150 + n)})
		if got := w.caseByID(live[k.task].ID); got.Status != factoryd.CaseOpen || got.Resolution != nil {
			t.Fatalf("%s: a reply alone left the ask %+v, want it live", k.kind, got)
		}
	}
	w.record("t-at", factoryd.EventQuestionAnswered, "sebastian", factoryd.ViaChat, map[string]any{
		"action": factoryd.ActExtend, "agent_time_s": 1800, "comment": int64(28210)})
	w.record("t-sc", factoryd.EventSessionGranted, "sebastian", factoryd.ViaButton, map[string]any{"comment": int64(28211)})
	if got := w.caseByID(live["t-at"].ID); got.Status != factoryd.CaseResolved || got.Resolution.Action != factoryd.ActExtend {
		t.Fatalf("the agent-time cap = %+v, want resolved by the extend", got)
	}
	if got := w.caseByID(live["t-sc"].ID); got.Status != factoryd.CaseResolved || got.Resolution.By != "sebastian" {
		t.Fatalf("the session cap = %+v, want resolved by the grant", got)
	}
	if got := w.caseByID(live["t-dc"].ID); got.Status != factoryd.CaseOpen {
		t.Fatalf("the day cap = %+v, want it live: no row of its own", got)
	}

	other := live["t-dc"]
	w.record("t-at", factoryd.EventQuestionAnswered, "sebastian", factoryd.ViaChat, map[string]any{"action": factoryd.ActContinue, "case_id": other.ID})
	w.record("t-at", factoryd.EventQuestionWithdrawn, factoryd.FactoryDecider, factoryd.ViaFactoryd, map[string]any{"case_id": other.ID, "reason": "the wait ended"})
	if got := w.caseByID(other.ID); got.Status != factoryd.CaseOpen || got.Resolution != nil {
		t.Fatalf("a row of another card ended its case: %+v", got)
	}
}

// A plan's question opens its case at rung 0 with no step, due at its row;
// a stored answer ends that question's case alone, an answer row with no
// stored answer ends nothing, and a confirmation the factory settled opens
// its case with no wake.
func TestAPlansQuestionsEachHoldTheirOwnCase(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.task("t-plan", "waiting-human", func(t *kernel.Task) { t.IssueNumber = 1413 })
	rev, err := w.pg.AddPlanRevision(ctx, "t-plan", json.RawMessage(`{"summary": "one"}`), "s1")
	if err != nil {
		t.Fatal(err)
	}
	qs := []factoryd.PlanQuestion{
		{Text: "Which database?", Choices: []string{"Postgres", "SQLite"}, Recommended: "Postgres", Grounds: "it is shared"},
		{Text: "Which queue?", Choices: []string{"NATS", "none"}, Recommended: "none", Grounds: "one process"},
		{Text: "Which cache?", Choices: []string{"none", "Redis"}, Recommended: "none", Grounds: "no hot path"},
	}
	if _, err := w.pg.PutPlanQuestions(ctx, "t-plan", rev, qs); err != nil {
		t.Fatal(err)
	}
	for i, q := range qs {
		w.ask("t-plan", map[string]any{"question": q.Text, "choices": q.Choices, "recommended": q.Recommended,
			"grounds": q.Grounds, "revision": rev, "index": i + 1})
	}
	open := w.openCases("t-plan")
	if len(open) != 3 {
		t.Fatalf("three questions opened %d cases", len(open))
	}
	first := open[0]
	if first.Kind != factoryd.CasePlanQuestion || first.OwnerRung != 0 || first.NextWakeAt == nil || len(w.steps(first.ID)) != 0 {
		t.Fatalf("the first question's case = %+v, want a plan question at rung 0, due, with no step", first)
	}

	w.record("t-plan", factoryd.EventPlanQuestionAnswered, "sebastian", factoryd.ViaButton, map[string]any{"revision": rev, "index": 2, "answer": "none"})
	if n := len(w.openCases("t-plan")); n != 3 {
		t.Fatalf("an answer row with no stored answer left %d live cases, want 3", n)
	}
	if err := w.pg.AnswerPlanQuestion(ctx, "t-plan", rev, 2, "", "none", "sebastian"); err != nil {
		t.Fatal(err)
	}
	w.record("t-plan", factoryd.EventPlanQuestionAnswered, "sebastian", factoryd.ViaButton, map[string]any{"revision": rev, "index": 2, "answer": "none"})
	left := w.openCases("t-plan")
	if len(left) != 2 || left[0].Problem != "Which database?" || left[1].Problem != "Which cache?" ||
		left[0].Facts["recommended"] != "Postgres" || left[1].Facts["grounds"] != "no hot path" {
		t.Fatalf("live cases after question 2 = %+v, want questions 1 and 3 with the planner's recommendation", left)
	}

	if _, _, err := w.pg.PutPlanConfirmation(ctx, "t-plan", rev, factoryd.PlanQuestion{Text: "Confirmation of revision 1"}); err != nil {
		t.Fatal(err)
	}
	w.ask("t-plan", map[string]any{"question": "Confirmation of revision 1", "revision": rev, "index": 4,
		"kind": factoryd.QuestionConfirmation, "settled": "the same plan as revision 0, confirmed there"})
	var settled *factoryd.Case
	for _, c := range w.openCases("t-plan") {
		if c.Kind == factoryd.CasePlanConfirmation {
			settled = &c
		}
	}
	if settled == nil || settled.NextWakeAt != nil {
		t.Fatalf("the settled confirmation's case = %+v, want it open with no wake", settled)
	}
}

// The criteria pass resolves a rerun request on every pass; with none
// pending it decides nothing, so the plan's criteria case stays live until
// its own request is decided.
func TestAResolveWithNothingDecidedLeavesThePlansCriteriaCase(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.task("t-crit", "done", func(t *kernel.Task) { t.IssueNumber = 1414; t.Track = "plan" })
	spec, err := json.Marshal(factoryd.CriteriaSpec{Task: "t-crit"})
	if err != nil {
		t.Fatal(err)
	}
	id, err := w.pg.OpenApproval(ctx, factoryd.ApprovalRequest{Kind: factoryd.ApprovalCriteria, TaskID: "t-crit", Project: demoRepo, Spec: spec,
		Reason: "criteria not met once every card of the plan ended: c1"})
	if err != nil {
		t.Fatal(err)
	}
	w.record("t-crit", factoryd.EventApprovalRequested, factoryd.FactoryDecider, factoryd.ViaFactoryd, map[string]any{"approval": id, "kind": factoryd.ApprovalCriteria})
	open := w.openCases("t-crit")
	if len(open) != 1 || open[0].Kind != factoryd.CasePlanCriteria {
		t.Fatalf("cases = %+v, want the plan's criteria case", open)
	}
	if err := w.pg.ResolveApprovals(ctx, "t-crit", factoryd.ApprovalCriteriaRerun, "approved", factoryd.FactoryDecider, "every criterion has a verdict row"); err != nil {
		t.Fatal(err)
	}
	if got := w.caseByID(open[0].ID); got.Status != factoryd.CaseOpen || got.Resolution != nil {
		t.Fatalf("the case after a rerun resolve with none pending = %+v, want it open", got)
	}
	if err := w.pg.ResolveApprovals(ctx, "t-crit", factoryd.ApprovalCriteria, "approved", "sebastian", "granted one card"); err != nil {
		t.Fatal(err)
	}
	if got := w.caseByID(open[0].ID); got.Status != factoryd.CaseResolved || got.Resolution.Action != factoryd.ActAnswerCriteria || got.Resolution.By != "sebastian" {
		t.Fatalf("the case after its request's decision = %+v, want resolved by sebastian", got)
	}
}

// The identical re-file's confirmation opens its case and the factory's
// answer resolves it in the same filing, at rung 0, with no human asked.
func TestAnIdenticalPlanRefileResolvesItsConfirmationCase(t *testing.T) {
	w := newWorld(t)
	w.cfg.Timeline = &factoryd.Timeline{Objects: w.obj, Events: w.pg, Store: w.pg}
	w.r = w.build(w.pg, w.kube)
	ctx := t.Context()
	w.task("t-refile", "waiting-human", func(t *kernel.Task) { t.IssueNumber = 1415; t.Track = "plan" })
	plan := factoryd.Plan{Summary: "the plan", Criteria: []factoryd.PlanCriterion{{ID: "all_green", Kind: factoryd.CriterionInvariant, Promise: "The existing tests stay green.", Suite: "./..."}}}
	raw, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	for n, sha := range []string{"s1", "s2"} {
		if got, err := w.pg.AddPlanRevision(ctx, "t-refile", raw, sha); err != nil || got != n+1 {
			t.Fatalf("AddPlanRevision %d: %d, %v", n+1, got, err)
		}
	}
	if _, _, err := w.pg.PutPlanConfirmation(ctx, "t-refile", 1, factoryd.PlanQuestion{Text: "Confirmation of revision 1"}); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.AnswerPlanQuestion(ctx, "t-refile", 1, 1, factoryd.DecisionConfirm, "", "sebastian"); err != nil {
		t.Fatal(err)
	}
	task, _, err := w.pg.Task(ctx, "t-refile")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.r.AskConfirmation(ctx, task, 2, plan); err != nil {
		t.Fatalf("AskConfirmation: %v", err)
	}
	cs, err := w.pg.CasesOf(ctx, "t-refile")
	if err != nil || len(cs) != 1 {
		t.Fatalf("CasesOf = %+v, %v; want the confirmation's one case", cs, err)
	}
	c := cs[0]
	if c.Kind != factoryd.CasePlanConfirmation || c.Status != factoryd.CaseResolved || c.Resolution == nil || c.Resolution.By != factoryd.FactoryDecider ||
		c.Resolution.Rung != 0 || c.Resolution.Args["answer"] != "the same plan as revision 1, confirmed there" || c.Resolution.Args["decision"] != factoryd.DecisionConfirm {
		t.Fatalf("case = %+v, resolution %+v; want the confirmation resolved at rung 0 by the factory's answer", c, c.Resolution)
	}
	if open, err := w.pg.OpenPlanQuestions(ctx, "t-refile", 2); err != nil || open != 0 {
		t.Fatalf("OpenPlanQuestions = %d, %v; want none", open, err)
	}
}
