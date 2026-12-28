package ladder_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/taskflow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// A roll whose revert did not merge asks the human at once, with no
// rung's model call, and the human's Merge the revert goes to the roll's
// run; Keep the roll is the human's alone.
func TestARollsRevertThatDidNotMergeGoesToTheHuman(t *testing.T) {
	w := newWorld(t)
	w.task("t-roll", "running", func(t *kernel.Task) { t.Source = kernel.SourceRoll })
	in := taskflow.RollRevertStop("rollout live: factoryd; pull request #77 reverts it and did not merge: the bot's merge failed", false).Input()
	in.TaskID = "t-roll"
	out := w.trip(in)
	if c := w.caseByID(out.CaseID); out.Rung != 3 || c.Status != cases.CaseAtHuman {
		t.Fatalf("outcome %+v, case status %s; want the case at the human", out, c.Status)
	}
	if calls := w.gw.asked(); len(calls) != 0 {
		t.Fatalf("%d model calls, want none: no rung judges a roll's revert", len(calls))
	}
	if _, err := w.r.Act(t.Context(), factoryd.ActInput{TaskID: "t-roll", CaseID: out.CaseID, By: "factory-chat", Rung: 2, Res: cases.Resolution{Action: cases.ActKeepRoll}}); err == nil {
		t.Fatal("rung 2 kept the roll, want the keep refused below the human")
	}
	w.act(factoryd.ActInput{TaskID: "t-roll", CaseID: out.CaseID, By: "sebastian", Rung: 3, Res: cases.Resolution{Action: cases.ActMergeRevert}})
	w.wf.mu.Lock()
	defer w.wf.mu.Unlock()
	if !slices.Contains(w.wf.signalled, "t-roll "+stepnames.SignalCaseResolved) {
		t.Fatalf("signals %v, want the run told of the answer", w.wf.signalled)
	}
}
