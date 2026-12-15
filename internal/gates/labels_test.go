package gates_test

import (
	"maps"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// g7LabelRig is the rig under a policy that names the label model, at the default bound 0.7,
// for each purpose in named.
func g7LabelRig(t *testing.T, named ...string) *rig {
	t.Helper()
	return newRig(t, func(tr *policy.Tree) {
		tr.Document.Prices.Label.EURPerMillionInputTokens = 1
		tr.Document.Labels = map[string]policy.LabelStep{}
		for _, p := range named {
			tr.Document.Labels[p] = policy.LabelStep{}
		}
	})
}

func TestALabelBelowTheBoundFallsToTheSmallChatModelAndKeepsBothAnswers(t *testing.T) {
	r := g7LabelRig(t, policy.PurposeAskedQuestion)
	r.gateway.label(`{"choice":"true","p":0.5}`)
	r.gateway.answer(`{"asks":false}`)
	got, err := r.runner.TextFact(t.Context(), r.task, policy.PurposeAskedQuestion, "Fund it?")
	if err != nil || got {
		t.Fatalf("fact = %v, %v, want false from the chat model", got, err)
	}
	calls := r.gateway.asked()
	if len(r.gateway.labelCalls()) != 1 || len(calls) != 1 || calls[0].purpose != policy.PurposeAskedQuestion || calls[0].model != policy.Small {
		t.Fatalf("%d label and %d chat calls %+v, want one each, the chat call on small under the purpose", len(r.gateway.labelCalls()), len(calls), calls)
	}
	want := map[string]any{"answer": policy.PurposeAskedQuestion, "label": "true", "p": 0.5, "bound": 0.7,
		"model": policy.Small, "decided": "false", "outcome": "by small: label true p 0.50 below 0.70"}
	step := r.timelineStep(factoryd.StepLabel)
	delete(step, "time")
	delete(step, "step")
	if !maps.Equal(step, want) {
		t.Fatalf("label step %v, want %v", step, want)
	}
}
