package planning_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// scripted is the fake provider's canned answer name, decoded.
func scripted(t *testing.T, name string) any {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "cmd", "fake-provider", "testdata", name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	var v any
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return v
}

// scriptedItems puts each item of the fake provider's canned answer name
// through tool, as its session does, and fails t on a refusal.
func (w *world) scriptedItems(tool, name string) {
	w.t.Helper()
	for _, it := range scripted(w.t, name).([]any) {
		if res := w.draft(tool, it); len(res.Findings) > 0 {
			w.t.Fatalf("%s of %s: %q", tool, name, res.Findings)
		}
	}
}

// The fake provider's two-stage plan goes through the real planner tools
// and hand-ins: the first filing and the cards of stage 1, then the turn
// of stage 2 with its criteria and cards steps, handed in with no finding.
func TestTheScriptedTwoStagePlanFilesBothStages(t *testing.T) {
	w := stagesStart(t, nil)
	handIn := func(step, canned string) {
		t.Helper()
		if res := w.handIn(step, scripted(t, canned)); len(res.Findings) > 0 {
			t.Fatalf("the hand-in of %s: %q", step, res.Findings)
		}
	}
	w.scriptedItems(policy.ToolPutSpec, "put_spec")
	w.scriptedItems(policy.ToolPutStage, "put_stage")
	handIn(stagesStepSpec, "file_spec")
	w.scriptedItems(policy.ToolPutCriterion, "put_criterion")
	handIn(stagesStepCrit, "file_criteria")
	w.scriptedItems(policy.ToolPutCard, "put_card")
	w.scriptedItems(policy.ToolWriteBrief, "write_brief")
	handIn(stagesStepCards, "file_cards")

	w.withCompletion()
	w.stagesMergeByKeys([]string{"load-file", "load-second-line", "load-check"})
	if err := w.runner.Timeline().Append(context.Background(), "t-plan", stagesReplanStep,
		map[string]any{"origin": kernel.ReplanStage, "revision": 1, "stage": "load-more"}); err != nil {
		t.Fatal(err)
	}
	w.startRun("t-plan")
	w.scriptedItems(policy.ToolPutCriterion, "put_criterion_2")
	handIn(stagesStepCrit, "file_criteria")
	w.scriptedItems(policy.ToolPutCard, "put_card_2")
	w.scriptedItems(policy.ToolWriteBrief, "write_brief_2")
	handIn(stagesStepCards, "file_cards")
	if p, rev := w.stagesStored(0); rev != 2 || p.Stage != "load-more" {
		t.Fatalf("revision %d, stage %q; want revision 2 cutting load-more", rev, p.Stage)
	}
}
