package gates_test

import (
	"maps"
	"net/http"
	"strings"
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

func TestALabelAtOrAboveTheBoundStandsWithoutAChatCall(t *testing.T) {
	for name, tc := range map[string]struct {
		purpose, answer, question string
		want                      bool
	}{
		"a question":   {policy.PurposeAskedQuestion, `{"choice":"true","p":0.9}`, "ask a question", true},
		"on the bound": {policy.PurposeSeveralAsks, `{"choice":"false","p":0.7}`, "more than one thing", false},
		"several asks": {policy.PurposeSeveralAsks, `{"choice":"true","p":0.95}`, "more than one thing", true},
		"no question":  {policy.PurposeAskedQuestion, `{"choice":"false","p":0.8}`, "ask a question", false},
	} {
		r := g7LabelRig(t, tc.purpose)
		r.gateway.label(tc.answer)
		got, err := r.runner.TextFact(t.Context(), r.task, tc.purpose, "Fund it?")
		if err != nil || got != tc.want {
			t.Fatalf("%s: fact = %v, %v, want %v", name, got, err, tc.want)
		}
		labels := r.gateway.labelCalls()
		if len(labels) != 1 || string(labels[0].Input) != `{"text":"Fund it?"}` || len(r.gateway.asked()) != 0 ||
			len(labels[0].Choices) != 2 || !strings.Contains(labels[0].Question, tc.question) {
			t.Fatalf("%s: label calls %+v, %d chat calls, want one with the text alone and no chat", name, labels, len(r.gateway.asked()))
		}
		if step := r.timelineStep(factoryd.StepLabel); step["answer"] != tc.purpose || step["model"] != "label" || step["outcome"] != "stands" {
			t.Fatalf("%s: label step %v, want the label model standing for %s", name, step, tc.purpose)
		}
	}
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

func TestAFailedTextFactIsAnErrorAndANonFactPurposeAsksNothing(t *testing.T) {
	r := g7LabelRig(t)
	r.gateway.reply(g7BadGateway())
	if got, err := r.runner.TextFact(t.Context(), r.task, policy.PurposeAskedQuestion, "x"); err == nil || got {
		t.Fatalf("a failed chat call gave %v, %v, want an error", got, err)
	}
	if _, err := r.runner.TextFact(t.Context(), r.task, policy.PurposeTrack, "x"); err == nil {
		t.Fatal("a purpose that is no text fact gave no error")
	}
}

func g7BadGateway() reply { return reply{status: http.StatusBadGateway} }
