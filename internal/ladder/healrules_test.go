package ladder_test

import (
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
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

func (w *world) wantState(c cases.Case, status, reason string) {
	w.t.Helper()
	got := w.caseByID(c.ID)
	if got.Status != status || (reason != "" && (got.Resolution == nil || got.Resolution.Reason != reason)) {
		w.t.Fatalf("case %d (%s) = %s %+v, want %s %q", c.ID, c.Kind, got.Status, got.Resolution, status, reason)
	}
}

// A card that moved on to running withdraws the asks it outlived and names a
// human-faced one on the card; a plan question and a merge keep their own
// ends, a case opened seconds ago waits for its face, and a rung waiting on
// the provider or holding a wake stays for its own pass.
func TestTheHealWithdrawsTheAsksOfACardThatMovedOn(t *testing.T) {
	w := newWorld(t)
	w.card("t-run", "waiting-human")
	faced := w.humanCase("t-run", casekinds.CaseSessionCap, askedCap)
	w.exec(`UPDATE cases SET status = 'at_human' WHERE id = $1`, faced.ID)
	w.record("t-run", kernel.EventQuestionAsked, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{
		"case_id": faced.ID, "ask": askedCap, "comment": int64(27001)})
	w.planRevisions("t-run", 1)
	w.planAsk("t-run", "Which database?", 1, 1, "")
	mergeID := w.openMerge("t-run", "abc1479")
	w.record("t-run", kernel.EventApprovalRequested, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{
		"approval": mergeID, "kind": kernel.ApprovalMerge, "pr": int64(1479)})

	w.card("t-trip", "running")
	trip := w.openCase(casekinds.CaseSessionCap, "t-trip", askedCap)
	w.card("t-prov", "in-review")
	prov := w.openCase(casekinds.CaseSessionCap, "t-prov", askedCap)
	w.exec(`UPDATE cases SET opened_at = now() - interval '11 minutes' WHERE id = ANY($1)`, []int64{prov.ID})
	step, err := w.pg.AppendCaseStep(t.Context(), cases.CaseStep{CaseID: prov.ID, Rung: 2, Actor: "factory-chat"})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.pg.WaitCaseStep(t.Context(), step, "waits on the model provider: status 429"); err != nil {
		t.Fatal(err)
	}
	w.card("t-hold", "running")
	held := w.openCase(casekinds.CaseSessionCap, "t-hold", askedCap)
	w.exec(`UPDATE cases SET opened_at = now() - interval '36 minutes' WHERE id = $1`, held.ID)
	wake := time.Now().Add(24 * time.Minute)
	if err := w.pg.SetCaseWake(t.Context(), held.ID, 1, nil, &wake); err != nil {
		t.Fatal(err)
	}

	w.setStatus("t-run", "running")
	w.heal()
	w.wantState(faced, cases.CaseWithdrawn, "the card moved on to running")
	withdrawn := 0
	for _, e := range w.eventRows(kernel.EventQuestionWithdrawn) {
		if e["case_id"] == float64(faced.ID) && e["reason"] == "the card moved on to running" {
			withdrawn++
		}
	}
	if withdrawn != 1 {
		t.Fatalf("question_withdrawn rows naming the faced case = %d, want 1", withdrawn)
	}
	if live := w.openCases("t-run"); len(live) != 2 || live[0].Kind != casekinds.CasePlanQuestion || live[1].Kind != casekinds.CaseMergeApproval {
		t.Fatalf("live cases = %+v, want the plan question and the merge", live)
	}
	w.wantState(trip, cases.CaseOpen, "")
	w.wantState(prov, cases.CaseOpen, "")
	w.wantState(held, cases.CaseOpen, "")

	w.exec(`UPDATE cases SET opened_at = now() - interval '11 minutes' WHERE id = $1`, trip.ID)
	w.setStatus("t-prov", "merged")
	past := time.Now().Add(-time.Minute)
	if err := w.pg.SetCaseWake(t.Context(), held.ID, 3, nil, &past); err != nil {
		t.Fatal(err)
	}
	w.heal()
	w.wantState(trip, cases.CaseWithdrawn, "the card moved on to running")
	w.wantState(prov, cases.CaseWithdrawn, "the card moved on to merged")
	w.wantState(held, cases.CaseWithdrawn, "the card moved on to running")
	for _, e := range w.eventRows(kernel.EventQuestionWithdrawn) {
		if e["case_id"] == float64(trip.ID) {
			t.Fatalf("the trip's case had no face, yet no human's ask was named withdrawn: %+v", e)
		}
	}
}

// A live case of a repository no project names is withdrawn; a registered
// repository's case and a case of no repository stay, and an empty registry
// withdraws nothing.
func TestTheHealWithdrawsTheCasesOfARepositoryThatLeftTheRegistry(t *testing.T) {
	w := newWorld(t)
	open := func(taskID, repository string) cases.Case {
		t.Helper()
		w.card(taskID, "running")
		c, _, err := w.pg.OpenCase(t.Context(), cases.Case{
			TaskID: taskID, Repository: repository, Kind: casekinds.CaseOther, StateKey: taskID, Problem: "the stop"})
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	gone, kept, none := open("t-gone", "sf/gone"), open("t-kept", demoRepo), open("t-none", "")
	withdraw := func(want int, registered ...string) {
		t.Helper()
		n, err := w.pg.WithdrawUnregisteredCases(t.Context(), registered)
		if err != nil || n != want {
			t.Fatalf("WithdrawUnregisteredCases(%v) = %d, %v; want %d", registered, n, err, want)
		}
	}

	withdraw(0)
	w.wantState(gone, cases.CaseOpen, "")

	withdraw(1, demoRepo)
	w.wantState(gone, cases.CaseWithdrawn, "the repository left the registry")
	w.wantState(kept, cases.CaseOpen, "")
	w.wantState(none, cases.CaseOpen, "")
}
