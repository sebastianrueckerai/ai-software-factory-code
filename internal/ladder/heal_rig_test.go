package ladder_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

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
	id, err := w.pg.OpenApproval(w.t.Context(), kernel.ApprovalRequest{
		Kind: kernel.ApprovalMerge, TaskID: taskID, Project: demoRepo, PRNumber: 1479, Spec: spec})
	if err != nil {
		w.t.Fatal(err)
	}
	return id
}
