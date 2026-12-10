package factoryd

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"strings"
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
	if steps != 5 {
		t.Fatalf("%d label steps, want the sizing, the answer screener, the thin-issue check and the two text facts", steps)
	}
}

// A step whose answer keeps a text field is no label step: it is refused
// before any call.
func TestLabelAnswerRefusesATextAnswer(t *testing.T) {
	ll := &fakeLiteLLM{labels: []string{`{"choice":"met","p":0.91}`}}
	r, _, _, _ := soloRig(t, trackCard())
	r.supervisor = testSupervisorModel(ll.srv(t).URL)
	p := testPrompt(t, "judgement", judgementFacts{"Does the page read calm?"})
	_, _, err := labelAnswer[JudgementAnswer](context.Background(), r.runnerBase, trackCard(), time.Minute, p,
		[]gateway.Choice{{Name: "met"}, {Name: "unmet"}}, map[string]any{"artifact": "x"})
	if want := "step judgement: its answer holds 2 fields, and a label step answers its label alone"; err == nil || err.Error() != want ||
		len(ll.labelCalls)+len(ll.chats) != 0 {
		t.Fatalf("labelAnswer = %v after %d label and %d chat calls, want %q and no call", err, len(ll.labelCalls), len(ll.chats), want)
	}
}

// factRig runs the card t1 with a gateway ll under a policy that names the
// label model for the purposes in named at their default bound 0.7.
func factRig(t *testing.T, ll *fakeLiteLLM, named ...string) (*Runner, *fakeObjectStore) {
	t.Helper()
	objects := &fakeObjectStore{}
	r, _, _ := newTestRunner(t, trackCard(), newFakeKube(), objects)
	r.supervisor = testSupervisorModel(ll.srv(t).URL)
	r.supervisor.Timeline = r.timeline
	v := r.cfg.Policy()
	v.Document.Labels = map[string]policy.LabelStep{}
	for _, p := range named {
		v.Document.Labels[p] = policy.LabelStep{}
	}
	r.cfg.Policy = func() policy.Version { return v }
	return r, objects
}

// A label at or above the bound stands alone, whatever the chat model would
// say. Each makes one label call under the purpose with the text as the whole
// input and no chat call, and the step is on the timeline.
func TestTextFactStandsAtTheBound(t *testing.T) {
	for name, tc := range map[string]struct {
		purpose, answer, question string
		want                      bool
	}{
		"a question":   {policy.PurposeAskedQuestion, `{"choice":"true","p":0.9}`, "ask a question", true},
		"on the bound": {policy.PurposeSeveralAsks, `{"choice":"false","p":0.7}`, "more than one thing", false},
		"several asks": {policy.PurposeSeveralAsks, `{"choice":"true","p":0.95}`, "more than one thing", true},
		"no question":  {policy.PurposeAskedQuestion, `{"choice":"false","p":0.8}`, "ask a question", false},
	} {
		ll := &fakeLiteLLM{labels: []string{tc.answer}}
		r, objects := factRig(t, ll, tc.purpose)
		got, err := r.TextFact(t.Context(), "t1", tc.purpose, "Fund it?")
		if err != nil || got != tc.want {
			t.Fatalf("%s: fact = %v, %v, want %v", name, got, err, tc.want)
		}
		if len(ll.labelCalls) != 1 || ll.labelPurposes[0] != tc.purpose || string(ll.labelCalls[0].Input) != `{"text":"Fund it?"}` || len(ll.chats) != 0 ||
			len(ll.labelCalls[0].Choices) != 2 || !strings.Contains(ll.labelCalls[0].Question, tc.question) {
			t.Fatalf("%s: label calls %+v, %d chat calls, want one under %s with the text alone and no chat", name, ll.labelCalls, len(ll.chats), tc.purpose)
		}
		if step := timelineStep(t, objects, "t1", StepLabel); step["answer"] != tc.purpose || step["model"] != "label" || step["outcome"] != "stands" {
			t.Fatalf("%s: label step %v, want the label model standing for %s", name, step, tc.purpose)
		}
	}
}

// A label under the bound never stands alone: Jev's true at 0.5 under 0.7
// goes to the chat model, which says false and wins, on the small alias under
// the purpose. The step keeps each model's answer as its own: the label
// model's true at 0.5, and small's false, which decided.
func TestTextFactBelowTheBoundFallsToTheChatModel(t *testing.T) {
	ll := &fakeLiteLLM{labels: []string{`{"choice":"true","p":0.5}`}, content: `{"asks":false}`}
	r, objects := factRig(t, ll, policy.PurposeAskedQuestion)
	got, err := r.TextFact(t.Context(), "t1", policy.PurposeAskedQuestion, "Fund it?")
	if err != nil || got {
		t.Fatalf("fact = %v, %v, want false from the chat model", got, err)
	}
	if len(ll.labelCalls) != 1 || len(ll.chats) != 1 || ll.purposes[0] != policy.PurposeAskedQuestion || ll.chats[0]["model"] != policy.Small {
		t.Fatalf("%d label and %d chat calls under %v on %v, want one each on small", len(ll.labelCalls), len(ll.chats), ll.purposes, ll.chats)
	}
	want := map[string]any{"answer": policy.PurposeAskedQuestion, "label": "true", "p": 0.5, "bound": 0.7,
		"model": policy.Small, "decided": "false", "outcome": "by small: label true p 0.50 below 0.70"}
	step := timelineStep(t, objects, "t1", StepLabel)
	delete(step, "time")
	delete(step, "step")
	if !maps.Equal(step, want) {
		t.Fatalf("label step %v, want %v", step, want)
	}
}

// A purpose the policy leaves out of its labels asks no label model: the chat
// model answers alone.
func TestTextFactWithoutALabelEntryAsksTheChatModel(t *testing.T) {
	ll := &fakeLiteLLM{content: `{"several":true}`}
	r, _ := factRig(t, ll)
	got, err := r.TextFact(t.Context(), "t1", policy.PurposeSeveralAsks, "Fund it? Park it?")
	if err != nil || !got || len(ll.labelCalls) != 0 || len(ll.chats) != 1 || ll.purposes[0] != policy.PurposeSeveralAsks {
		t.Fatalf("fact = %v, %v after %d label and %d chat calls, want true from one chat call", got, err, len(ll.labelCalls), len(ll.chats))
	}
}

// A failed step is an error and a purpose that is no text fact asks nothing.
func TestTextFactFailsLoudly(t *testing.T) {
	ll := &fakeLiteLLM{status: http.StatusBadGateway}
	r, _ := factRig(t, ll)
	if got, err := r.TextFact(t.Context(), "t1", policy.PurposeAskedQuestion, "x"); err == nil || got {
		t.Fatalf("a failed chat call gave %v, %v, want an error", got, err)
	}
	if _, err := r.TextFact(t.Context(), "t1", policy.PurposeTrack, "x"); err == nil {
		t.Fatal("a purpose that is no text fact gave no error")
	}
}
