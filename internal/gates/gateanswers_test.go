package gates_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// g7Prompt is step's prompt built from the fixture it registers.
func g7Prompt(t *testing.T, step string) prompts.Prompt {
	t.Helper()
	for _, reg := range prompts.Registered() {
		if reg.Step == step {
			p, err := prompts.Build(step, reg.Fixture)
			if err != nil {
				t.Fatal(err)
			}
			return p
		}
	}
	t.Fatalf("step %s is not registered", step)
	var none prompts.Prompt
	return none
}

// g7Model is the rig's model over its gateway, recording its rungs on the card's timeline.
func g7Model(r *rig) *factoryd.SupervisorModel {
	m := r.gateway.supervisor()
	m.Timeline = &factoryd.Timeline{Objects: r.objects}
	return m
}

// g7Messages are the messages of recorded call i.
func g7Messages(r *rig, i int) []map[string]any {
	var out []map[string]any
	for _, m := range r.gateway.asked()[i].body["messages"].([]any) {
		out = append(out, m.(map[string]any))
	}
	return out
}

func TestATypedCallForcesItsAnswerToolAndSendsTheInputAlone(t *testing.T) {
	r := newRig(t, nil)
	r.gateway.answer(`{"name":"Fix counter"}`)
	got, by, err := factoryd.ChatAnswer[factoryd.NameAnswer](t.Context(), g7Model(r), r.task, "small", time.Minute, g7Prompt(t, "plan-namer"), map[string]any{"title": "Count rows"})
	if err != nil || got.Name != "Fix counter" || by.Model != "small" {
		t.Fatalf("answer = %+v from %+v, %v; want Fix counter from small", got, by, err)
	}
	req := r.gateway.asked()[0].body
	tools, _ := req["tools"].([]any)
	if len(tools) != 1 || tools[0].(map[string]any)["function"].(map[string]any)["name"] != "answer" {
		t.Errorf("tools = %v, want the answer tool alone", req["tools"])
	}
	if want := map[string]any{"type": "function", "function": map[string]any{"name": "answer"}}; !reflect.DeepEqual(req["tool_choice"], want) {
		t.Errorf("tool_choice = %v, want %v", req["tool_choice"], want)
	}
	if _, ok := req["response_format"]; ok {
		t.Errorf("the call asks for JSON mode: %v", req["response_format"])
	}
	if user := g7Messages(r, 0)[1]; user["content"] != `{"title":"Count rows"}` {
		t.Errorf("the user message = %q, want the input JSON alone", user["content"])
	}
}
