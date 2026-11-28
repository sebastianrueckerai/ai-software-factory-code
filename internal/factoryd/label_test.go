package factoryd

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// The label model writes no text: every step that runs under a label
// purpose answers one field, a closed text or a Boolean, and the label
// purposes are the policy's.
func TestLabelStepsAnswerTheLabelAlone(t *testing.T) {
	steps := 0
	for _, reg := range prompts.Registered() {
		p, err := prompts.Build(reg.Step, reg.Fixture)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(policy.LabelPurposes, p.Purpose()) {
			continue
		}
		steps++
		tool, ok := p.Answer()
		props, _ := tool.Parameters["properties"].(map[string]any)
		if !ok || len(props) != 1 {
			t.Errorf("step %s answers %v, want its label alone", reg.Step, props)
		}
		for name, s := range props {
			s := s.(map[string]any)
			if _, closed := s["enum"]; s["type"] != "boolean" && !closed {
				t.Errorf("step %s: its %s is a text someone reads", reg.Step, name)
			}
		}
	}
	if steps != 3 {
		t.Fatalf("%d label steps, want the sizing, the answer screener and the thin-issue check", steps)
	}
}

// A step whose answer keeps a text field is no label step: it is refused
// before any call.
func TestLabelAnswerRefusesATextAnswer(t *testing.T) {
	ll := &fakeLiteLLM{labels: []string{`{"choice":"met","p":0.91}`}}
	r, _, _ := newTestRunner(t, sizingCard(), newFakeKube(), &fakeObjectStore{})
	r.supervisor = testSupervisorModel(ll.srv(t).URL)
	p := testPrompt(t, "judgement", judgementFacts{"Does the page read calm?"})
	_, _, err := labelAnswer[JudgementAnswer](context.Background(), r, sizingCard(), time.Minute, p,
		[]gateway.Choice{{Name: "met"}, {Name: "unmet"}}, map[string]any{"artifact": "x"})
	if want := "step judgement: its answer holds 2 fields, and a label step answers its label alone"; err == nil || err.Error() != want ||
		len(ll.labelCalls)+len(ll.chats) != 0 {
		t.Fatalf("labelAnswer = %v after %d label and %d chat calls, want %q and no call", err, len(ll.labelCalls), len(ll.chats), want)
	}
}
