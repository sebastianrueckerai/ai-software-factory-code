package planning_test

import (
	"context"
	"testing"
)

// A plan of one stage whose cards merged has no stage ahead: the criteria
// pass starts no stage turn, the plan card stays done and its workflow is
// not reopened, pass after pass.
func TestAPlanOfOneStageStartsNoStageTurn(t *testing.T) {
	w := stagesDoneWorld(t)
	for pass := 1; pass <= 2; pass++ {
		w.runner.CriteriaPass(context.Background())
		if got := w.stagesReplans(); len(got) != 0 {
			t.Fatalf("pass %d: replan steps %q, want none", pass, got)
		}
		if p := w.task("t-plan"); p.Status != "done" {
			t.Fatalf("pass %d: plan %s, want done", pass, p.Status)
		}
		if got := w.stagesReopens(); len(got) != 0 {
			t.Fatalf("pass %d: reopens %q, want none", pass, got)
		}
	}
}
