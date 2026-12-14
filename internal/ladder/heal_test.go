package ladder_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

var now = time.Now()

// The heal withdraws the live cases of a card that ended, and leaves the
// monitor flag's case for the flag's own pass.
func TestTheHealWithdrawsTheCasesOfAnEndedCard(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	w.task("t-ended", "done", func(t *kernel.Task) { t.Source = "" })
	plain := w.openCase(factoryd.CaseOther, "t-ended", "a stop the card outlived")
	flag := w.openCase(factoryd.CaseMonitorFlag, "t-ended", "checks stay red")
	w.task("t-live", "waiting-agent", func(t *kernel.Task) { t.Source = "" })
	live := w.openCase(factoryd.CaseOther, "t-live", "a stop on a live card")
	report, err := w.pg.ReconcileCases(ctx, demoRepo)
	if err != nil || report.Withdrawn != 1 {
		t.Fatalf("the heal = %+v, %v; want one withdrawal", report, err)
	}
	if got := w.caseByID(plain.ID); got.Status != factoryd.CaseWithdrawn || got.Resolution == nil || got.Resolution.Reason != "card ended done" {
		t.Fatalf("the plain case is %+v, want it withdrawn because the card ended", got)
	}
	if got := w.caseByID(flag.ID); got.Status != factoryd.CaseOpen {
		t.Fatalf("the flag's case is %s, want it left for the flag's own pass", got.Status)
	}
	if got := w.caseByID(live.ID); got.Status != factoryd.CaseOpen {
		t.Fatalf("the live card's case is %s, want it standing", got.Status)
	}
}

// A merge case resolves with the approval's decision: an approval the events
// writer missed before the table, on a card that ended since. The factory's
// denial decides no merge: it withdraws the case with no step.
func TestTheHealDecidesAMergeCaseOnItsApproval(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	w.task("t-merge", "waiting-agent", func(t *kernel.Task) { t.Source = "" })
	approveID := w.openMerge("t-merge", "abc1479")
	w.backdateApproval(approveID)
	report, err := w.pg.ReconcileCases(ctx, demoRepo)
	if err != nil || report.Opened != 1 {
		t.Fatalf("the heal = %+v, %v; want the merge's case opened", report, err)
	}
	merge := w.caseByID(mergeID(t, w, approveID))
	if merge.Kind != factoryd.CaseMergeApproval || merge.StateKey != "pr:1479@abc1479" || merge.Status != factoryd.CaseOpen ||
		merge.OwnerRung != 0 || merge.Facts["approval"] != float64(approveID) || merge.NextWakeAt == nil || merge.NextWakeAt.After(now) {
		t.Fatalf("the opened case is %+v, want the merge ask open at rung 0 and due", merge)
	}
	w.exec(`UPDATE approval_requests SET status = 'approved', decided_by = 'sebastian', decided_at = now(),
		decision_note = $2 WHERE id = $1`, approveID, factoryd.ConsoleApproved)
	w.exec(`UPDATE tasks SET status = 'done', finished_at = now() WHERE id = 't-merge'`)
	report, err = w.pg.ReconcileCases(ctx, demoRepo)
	if err != nil || report.Resolved != 1 {
		t.Fatalf("the heal = %+v, %v; want one resolution", report, err)
	}
	if got := w.caseByID(merge.ID); got.Status != factoryd.CaseResolved || got.Resolution == nil ||
		got.Resolution.By != "sebastian" || got.Resolution.Action != factoryd.ActApproveMerge {
		t.Fatalf("the merge case is %+v, want it resolved by the approval", got)
	}

	// the factory's denial decides no merge
	w.task("t-merge2", "waiting-agent", func(t *kernel.Task) { t.Source = "" })
	denyID := w.openMerge("t-merge2", "abc1480")
	w.backdateApproval(denyID)
	if report, err := w.pg.ReconcileCases(ctx, demoRepo); err != nil || report.Opened != 1 {
		t.Fatalf("the heal = %+v, %v; want the second merge's case opened", report, err)
	}
	merge2 := w.caseByID(mergeID(t, w, denyID))
	w.exec(`UPDATE approval_requests SET status = 'denied', decided_by = $2, decided_at = now(),
		decision_note = $3 WHERE id = $1`, denyID, factoryd.FactoryDecider, leftQueue)
	report, err = w.pg.ReconcileCases(ctx, demoRepo)
	if err != nil || report.Withdrawn != 1 {
		t.Fatalf("the heal = %+v, %v; want one withdrawal", report, err)
	}
	if got := w.caseByID(merge2.ID); got.Status != factoryd.CaseWithdrawn || got.Resolution == nil ||
		got.Resolution.Action != "withdraw" || got.Resolution.Reason != leftQueue {
		t.Fatalf("the denied merge case is %+v, want it withdrawn by the queue's leave", got)
	}
}

// A request younger than a minute is its approval_requested event's case; an
// aged one with none gets its case at the heal, once.
func TestAYoungMergeApprovalWaitsForItsEvent(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	w.task("t-missing", "in-review", func(t *kernel.Task) { t.Source = "" })
	id := w.openMerge("t-missing", "abc1481")
	w.exec(`UPDATE approval_requests SET created_at = now() - interval '30 seconds' WHERE id = $1`, id)
	if report, err := w.pg.ReconcileCases(ctx, demoRepo); err != nil || report.Opened != 0 {
		t.Fatalf("the heal = %+v, %v; want the young request left to its event", report, err)
	}
	w.backdateApproval(id)
	if report, err := w.pg.ReconcileCases(ctx, demoRepo); err != nil || report.Opened != 1 {
		t.Fatalf("the heal = %+v, %v; want the aged request's case opened", report, err)
	}
	merge := w.caseByID(mergeID(t, w, id))
	if merge.Status != factoryd.CaseOpen || merge.OwnerRung != 0 {
		t.Fatalf("the opened case is %+v, want it open at rung 0", merge)
	}
	if report, err := w.pg.ReconcileCases(ctx, demoRepo); err != nil || report.Opened != 0 {
		t.Fatalf("the third heal = %+v, %v; want no second case", report, err)
	}
}

// backdateApproval makes the approval older than the heal's minute: the
// events writer's race window.
func (w *world) backdateApproval(id int64) {
	w.exec(`UPDATE approval_requests SET created_at = now() - interval '2 minutes' WHERE id = $1`, id)
}

// mergeID is the live merge case the heal opened for approval id.
func mergeID(t *testing.T, w *world, approval int64) int64 {
	t.Helper()
	var id int64
	if err := w.pg.DB().QueryRowContext(t.Context(),
		`SELECT id FROM cases WHERE facts->>'approval' = $1 AND kind = 'merge_approval' AND status = 'open'`, fmt.Sprint(approval)).Scan(&id); err != nil {
		t.Fatalf("the merge case for approval %d: %v", approval, err)
	}
	return id
}

// openMerge files a merge approval with no approval_requested event, as one
// older than the cases table: the events writer missed it.
func (w *world) openMerge(taskID, head string) int64 {
	w.t.Helper()
	spec, err := json.Marshal(factoryd.MergeSpec{RiskClass: "standard", HeadSHA: head, RedChecks: true})
	if err != nil {
		w.t.Fatal(err)
	}
	id, err := w.pg.OpenApproval(w.t.Context(), factoryd.ApprovalRequest{
		Kind: factoryd.ApprovalMerge, TaskID: taskID, Project: demoRepo, PRNumber: 1479, Spec: spec})
	if err != nil {
		w.t.Fatal(err)
	}
	return id
}

// leftQueue is the reason a card that left the merge queue red withdraws its case with.
const leftQueue = "the checks are still red after the merge queue's turns"
