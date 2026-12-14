package ladder_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A new face of a case lands on the newest ask that names the case and replaces what the
// ask suggested: no stale preselected answer, writer or grounds stays on the card.
func TestANewFaceWritesTheNewestAskAndDropsItsOldSuggestion(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.task("t-face", "waiting-human")
	c := w.humanCase("t-face", factoryd.CaseOther, "the importer cannot read the snapshot")
	if _, err := w.pg.Record(ctx, kernel.Event{TaskID: "t-face", Repository: demoRepo, Kind: factoryd.EventQuestionAsked, Actor: factoryd.FactoryDecider,
		Via: factoryd.ViaFactoryd, Detail: map[string]any{"case_id": c.ID, "ask": "asked again"}}); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.SetQuestionProposal(ctx, "t-face", c.ID, "one session fixes it", "the factory agent", map[string]any{"action": factoryd.ActExtend}); err != nil {
		t.Fatal(err)
	}
	asks, err := w.pg.TaskEventsOfKind(ctx, "t-face", factoryd.EventQuestionAsked, 5)
	if err != nil || len(asks) != 2 {
		t.Fatalf("asks %+v, %v; want the two", asks, err)
	}
	marker := []factoryd.AskOffer{{Value: factoryd.ActNote, Label: "Not now", Effect: "marker"}}
	if err := w.pg.SetCaseFace(ctx, c.ID, map[string]any{"offers": marker}); err != nil {
		t.Fatal(err)
	}
	asks, _ = w.pg.TaskEventsOfKind(ctx, "t-face", factoryd.EventQuestionAsked, 5)
	if len(asks) != 2 {
		t.Fatalf("asks %d, want 2", len(asks))
	}
	first, last := asks[0], asks[1]
	if first.ID > last.ID {
		first, last = last, first
	}
	if _, ok := first.Detail["offers"].([]any); ok && len(first.Detail["offers"].([]any)) == 1 && first.Detail["offers"].([]any)[0].(map[string]any)["effect"] == "marker" {
		t.Fatalf("the older ask holds the new face: %+v", first.Detail)
	}
	offers, _ := last.Detail["offers"].([]any)
	if len(offers) != 1 || offers[0].(map[string]any)["effect"] != "marker" {
		t.Fatalf("the newest ask holds offers %+v; want the new face", last.Detail["offers"])
	}
	for _, key := range []string{"preselected", "recommended_by", "recommendation"} {
		if v, ok := last.Detail[key]; ok {
			t.Errorf("the ask keeps %s = %v after a face that suggests nothing", key, v)
		}
	}
}
