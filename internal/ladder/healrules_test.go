package ladder_test

import (
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

var issueNo atomic.Int64

func (w *world) heal() factoryd.CaseHealReport {
	w.t.Helper()
	report, err := w.pg.ReconcileCases(w.t.Context(), demoRepo)
	if err != nil {
		w.t.Fatal(err)
	}
	return report
}

func (w *world) card(id, status string, change ...func(*kernel.Task)) {
	w.t.Helper()
	w.task(id, status, append([]func(*kernel.Task){func(t *kernel.Task) { t.Source = ""; t.IssueNumber = issueNo.Add(1) }}, change...)...)
}

func (w *world) planAsk(taskID, question string, revision, index int, kind string) {
	w.t.Helper()
	detail := map[string]any{"question": question, "revision": revision, "index": index}
	if kind != "" {
		detail["kind"] = kind
	}
	w.ask(taskID, detail)
}

func (w *world) planRevisions(taskID string, n int) {
	w.t.Helper()
	for i := range n {
		sha := string(rune('a' + i))
		if _, err := w.pg.AddPlanRevision(w.t.Context(), taskID, json.RawMessage(`{"summary": "`+sha+`"}`), sha); err != nil {
			w.t.Fatal(err)
		}
	}
}

func (w *world) setStatus(id, status string) {
	w.t.Helper()
	w.exec(`UPDATE tasks SET status = $2, finished_at = CASE WHEN $2 IN ('done', 'failed', 'closed', 'merged') THEN now() END WHERE id = $1`, id, status)
}

func (w *world) wantState(c factoryd.Case, status, reason string) {
	w.t.Helper()
	got := w.caseByID(c.ID)
	if got.Status != status || (reason != "" && (got.Resolution == nil || got.Resolution.Reason != reason)) {
		w.t.Fatalf("case %d (%s) = %s %+v, want %s %q", c.ID, c.Kind, got.Status, got.Resolution, status, reason)
	}
}

// A pending merge of an ended card is denied by the heal with no case opened
// for it, and its live case is withdrawn; a plan at rest keeps its wait on a
// failed card.
func TestTheHealDeniesTheMergeOfAnEndedCardAndKeepsAPlansWait(t *testing.T) {
	w := newWorld(t)
	w.card("t-bare", "done")
	bare := w.openMerge("t-bare", "abc1479")
	w.exec(`UPDATE approval_requests SET created_at = now() - interval '2 minutes' WHERE id = $1`, bare)
	w.card("t-live", "in-review")
	liveID := w.openMerge("t-live", "abc1480")
	w.record("t-live", factoryd.EventApprovalRequested, factoryd.FactoryDecider, factoryd.ViaFactoryd, map[string]any{
		"approval": liveID, "kind": factoryd.ApprovalMerge, "pr": int64(1479)})
	live := w.openCases("t-live")[0]
	w.setStatus("t-live", "done")
	w.card("t-direct", "done")
	direct := w.openCase(factoryd.CaseDependencyFailed, "t-direct", "A dependency failed: #5")
	handed, err := w.pg.AppendCaseStep(t.Context(), factoryd.CaseStep{CaseID: direct.ID, Rung: 2, Actor: factoryd.ChatUser, Outcome: factoryd.StepInProgress})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.pg.EndCaseStep(t.Context(), factoryd.CaseStep{ID: handed, Outcome: factoryd.StepHandedUp, Decision: "ask"}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.pg.AppendCaseStep(t.Context(), factoryd.CaseStep{CaseID: direct.ID, Rung: 3, Actor: factoryd.FactoryDecider, Outcome: factoryd.StepInProgress}); err != nil {
		t.Fatal(err)
	}
	w.card("t-plan", "done", func(t *kernel.Task) { t.Track = "plan" })
	plan := w.humanCase("t-plan", factoryd.CaseDependencyFailed, "A dependency failed: #5")

	w.heal()
	for _, id := range []int64{bare, liveID} {
		var status, by, note string
		if err := w.queryRow(`SELECT status, decided_by, decision_note FROM approval_requests WHERE id = $1`, id).Scan(&status, &by, &note); err != nil {
			t.Fatal(err)
		}
		if status != "denied" || by != factoryd.FactoryDecider || note != "the card ended done" {
			t.Fatalf("request %d = %s by %q (%q), want denied by the factory as the card ended", id, status, by, note)
		}
	}
	if cs, err := w.pg.CasesOf(t.Context(), "t-bare"); err != nil || len(cs) != 0 {
		t.Fatalf("the bare request got cases %+v, %v", cs, err)
	}
	w.wantState(live, factoryd.CaseWithdrawn, "the card ended done")
	w.wantState(direct, factoryd.CaseWithdrawn, "card ended done")
	if steps := w.steps(direct.ID); len(steps) != 2 || steps[0].Outcome != factoryd.StepHandedUp || steps[1].Outcome != factoryd.StepWithdrawn || steps[1].EndedAt == nil {
		t.Fatalf("the withdrawn case's steps = %+v, want the hand-up kept and the open step withdrawn", steps)
	}
	w.wantState(plan, factoryd.CaseAtHuman, "")
	if r := w.heal(); r != (factoryd.CaseHealReport{}) {
		t.Fatalf("a second heal = %+v, want nothing to do", r)
	}
}

// A newer plan revision withdraws the questions of the older one and keeps
// the question it asks again; a plan with no revision row keeps its case.
func TestTheHealWithdrawsThePlanQuestionsANewerRevisionReplaced(t *testing.T) {
	w := newWorld(t)
	w.card("t-rev", "waiting-human", func(t *kernel.Task) { t.Track = "plan" })
	w.planRevisions("t-rev", 2)
	w.planAsk("t-rev", "Which database?", 1, 1, "")
	w.planAsk("t-rev", "Does the spec hold?", 1, 2, factoryd.QuestionConfirmation)
	w.planAsk("t-rev", "Which cache?", 2, 1, "")
	w.planAsk("t-rev", "Which database?", 2, 2, "")
	open := w.openCases("t-rev")
	if len(open) != 4 {
		t.Fatalf("four asks opened %d cases", len(open))
	}
	w.card("t-norev", "waiting-human", func(t *kernel.Task) { t.Track = "plan" })
	w.planAsk("t-norev", "Which database?", 1, 1, "")
	norev := w.openCases("t-norev")[0]

	w.heal()
	w.wantState(open[0], factoryd.CaseWithdrawn, "plan revision 2 replaced it")
	w.wantState(open[1], factoryd.CaseWithdrawn, "plan revision 2 replaced it")
	w.wantState(open[2], factoryd.CaseOpen, "")
	w.wantState(open[3], factoryd.CaseOpen, "")
	w.wantState(norev, factoryd.CaseOpen, "")
}

// A card that moved on to running withdraws the asks it outlived and names a
// human-faced one on the card; a plan question and a merge keep their own
// ends, a case opened seconds ago waits for its face, and a rung waiting on
// the provider or holding a wake stays for its own pass.
func TestTheHealWithdrawsTheAsksOfACardThatMovedOn(t *testing.T) {
	w := newWorld(t)
	w.card("t-run", "waiting-human")
	faced := w.humanCase("t-run", factoryd.CaseSessionCap, askedCap)
	w.exec(`UPDATE cases SET status = 'at_human' WHERE id = $1`, faced.ID)
	w.record("t-run", factoryd.EventQuestionAsked, factoryd.FactoryDecider, factoryd.ViaFactoryd, map[string]any{
		"case_id": faced.ID, "ask": askedCap, "comment": int64(27001)})
	w.planRevisions("t-run", 1)
	w.planAsk("t-run", "Which database?", 1, 1, "")
	mergeID := w.openMerge("t-run", "abc1479")
	w.record("t-run", factoryd.EventApprovalRequested, factoryd.FactoryDecider, factoryd.ViaFactoryd, map[string]any{
		"approval": mergeID, "kind": factoryd.ApprovalMerge, "pr": int64(1479)})

	w.card("t-trip", "running")
	trip := w.openCase(factoryd.CaseSessionCap, "t-trip", askedCap)
	w.card("t-prov", "in-review")
	prov := w.openCase(factoryd.CaseSessionCap, "t-prov", askedCap)
	w.exec(`UPDATE cases SET opened_at = now() - interval '11 minutes' WHERE id = ANY($1)`, []int64{prov.ID})
	step, err := w.pg.AppendCaseStep(t.Context(), factoryd.CaseStep{CaseID: prov.ID, Rung: 2, Actor: "factory-chat"})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.pg.WaitCaseStep(t.Context(), step, "waits on the model provider: status 429"); err != nil {
		t.Fatal(err)
	}
	w.card("t-hold", "running")
	held := w.openCase(factoryd.CaseSessionCap, "t-hold", askedCap)
	w.exec(`UPDATE cases SET opened_at = now() - interval '36 minutes' WHERE id = $1`, held.ID)
	wake := time.Now().Add(24 * time.Minute)
	if err := w.pg.SetCaseWake(t.Context(), held.ID, 1, nil, &wake); err != nil {
		t.Fatal(err)
	}

	w.setStatus("t-run", "running")
	w.heal()
	w.wantState(faced, factoryd.CaseWithdrawn, "the card moved on to running")
	withdrawn := 0
	for _, e := range w.eventRows(factoryd.EventQuestionWithdrawn) {
		if e["case_id"] == float64(faced.ID) && e["reason"] == "the card moved on to running" {
			withdrawn++
		}
	}
	if withdrawn != 1 {
		t.Fatalf("question_withdrawn rows naming the faced case = %d, want 1", withdrawn)
	}
	if live := w.openCases("t-run"); len(live) != 2 || live[0].Kind != factoryd.CasePlanQuestion || live[1].Kind != factoryd.CaseMergeApproval {
		t.Fatalf("live cases = %+v, want the plan question and the merge", live)
	}
	w.wantState(trip, factoryd.CaseOpen, "")
	w.wantState(prov, factoryd.CaseOpen, "")
	w.wantState(held, factoryd.CaseOpen, "")

	w.exec(`UPDATE cases SET opened_at = now() - interval '11 minutes' WHERE id = $1`, trip.ID)
	w.setStatus("t-prov", "merged")
	past := time.Now().Add(-time.Minute)
	if err := w.pg.SetCaseWake(t.Context(), held.ID, 3, nil, &past); err != nil {
		t.Fatal(err)
	}
	w.heal()
	w.wantState(trip, factoryd.CaseWithdrawn, "the card moved on to running")
	w.wantState(prov, factoryd.CaseWithdrawn, "the card moved on to merged")
	w.wantState(held, factoryd.CaseWithdrawn, "the card moved on to running")
	for _, e := range w.eventRows(factoryd.EventQuestionWithdrawn) {
		if e["case_id"] == float64(trip.ID) {
			t.Fatalf("the trip's case had no face, yet no human's ask was named withdrawn: %+v", e)
		}
	}
}

// A closed plan's ask to close it stands at the human until the plan's close
// row ends it: the factory's close withdraws it, a human's resolves it.
func TestAClosedPlansAskStandsUntilItsCloseRowEndsIt(t *testing.T) {
	const words = "Closed by sebastian: the panels moved to the next plan."
	w := newWorld(t)
	held := func(id string) factoryd.Case {
		w.card(id, "closed", func(t *kernel.Task) { t.Track = "plan" })
		return w.humanCase(id, factoryd.CasePlanHeld, "the plan holds production with open promises")
	}
	byFactory, byHuman := held("t-hf"), held("t-hh")
	w.heal()
	w.wantState(byFactory, factoryd.CaseAtHuman, "")
	w.record("t-hf", factoryd.EventPlanClosed, factoryd.FactoryDecider, factoryd.ViaFactoryd, map[string]any{"criteria": 1, "words": words})
	w.record("t-hh", factoryd.EventPlanClosed, "sebastian", factoryd.ViaConsole, map[string]any{"criteria": 1, "words": words})
	w.wantState(byFactory, factoryd.CaseWithdrawn, factoryd.HeldPlanSettled)
	got := w.caseByID(byHuman.ID)
	if got.Status != factoryd.CaseResolved || got.Resolution.By != "sebastian" || got.Resolution.Rung != 3 ||
		got.Resolution.Action != factoryd.AnswerDropAndEnd || got.Resolution.Reason != words {
		t.Fatalf("the human's close left the held ask %s %+v, want resolved as their drop", got.Status, got.Resolution)
	}
}
