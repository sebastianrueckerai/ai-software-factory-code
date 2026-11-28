package factoryd

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// StepLabel is the timeline step of a label step's answer: detail
// {"answer": the step, "model": the alias that answered, "label" and "p":
// the label model's, "bound", "outcome": "stands", or why the chat model
// answered}.
const StepLabel = "label"

// labelTimeout bounds one label call: Jev answers in half a second at 32k
// tokens.
const labelTimeout = time.Minute

// labeled is who answered a label step: Model policy.Label at P, or the
// class's chat alias, with Why it answered; P is the label model's
// probability, 0 when none came.
type labeled struct {
	Model, Why string
	P          float64
}

// line is the card's line of a step that answered label.
func (l labeled) line(label string) string {
	if l.Model == policy.Label {
		return fmt.Sprintf("%s, p %.2f", label, l.P)
	}
	return label + " by " + l.Model + ": " + l.Why
}

// labelAnswer answers p's step, whose answer type T is a label alone, on
// card t's account: the label model's label of choices, asked in their
// order with p's text as the question and input as the state, stands at
// the step's bound or above. Below it, without the label model in the
// policy, or when it fails, the class's chat model answers the same
// question as a typed answer (ChatAnswer, timeout each call), so a
// doubtful label never stands alone.
func labelAnswer[T any](ctx context.Context, r *Runner, t Task, timeout time.Duration, p prompts.Prompt, choices []gateway.Choice, input any) (T, labeled, error) {
	var out T
	field, boolean, err := labelField(p, choices)
	if err != nil {
		return out, labeled{}, err
	}
	purpose, doc := p.Purpose(), r.cfg.Policy().Document
	step := map[string]any{"answer": p.Step()}
	why := "the policy names no label model for " + purpose
	if _, named := doc.Labels[purpose]; named {
		choice, prob, err := r.supervisor.label(ctx, t.ID, purpose, p.Text(), choices, input)
		bound, _ := doc.LabelBound(purpose, choice)
		switch {
		case err != nil:
			why = "label failed: " + err.Error()
		case !slices.ContainsFunc(choices, func(c gateway.Choice) bool { return c.Name == choice }):
			why = fmt.Sprintf("label %q is none of the choices", choice)
		default:
			step["label"], step["p"], step["bound"] = choice, prob, bound
			if prob >= bound {
				step["model"], step["outcome"] = policy.Label, "stands"
				r.record(ctx, t.ID, StepLabel, step)
				out, err := fromLabel[T](field, boolean, choice)
				return out, labeled{Model: policy.Label, P: prob}, err
			}
			why = fmt.Sprintf("label p %.2f below %.2f", prob, bound)
		}
	}
	alias := r.callModel(t, purpose)
	step["model"], step["outcome"] = alias, why
	r.record(ctx, t.ID, StepLabel, step)
	prob, _ := step["p"].(float64)
	out, _, err = ChatAnswer[T](ctx, r.supervisor, t.ID, alias, timeout, p, map[string]any{"state": input})
	return out, labeled{Model: alias, Why: why, P: prob}, err
}

// labelField is the one field of p's answer type, the label: a closed
// text whose values are choices' names in their order, or a Boolean of
// the choices true and false. Any other answer keeps a field someone
// reads, which the label model cannot write.
func labelField(p prompts.Prompt, choices []gateway.Choice) (field string, boolean bool, err error) {
	tool, ok := p.Answer()
	if !ok {
		return "", false, noAnswerType(p)
	}
	props, _ := tool.Parameters["properties"].(map[string]any)
	if len(props) != 1 {
		return "", false, fmt.Errorf("step %s: its answer holds %d fields, and a label step answers its label alone", p.Step(), len(props))
	}
	var names []string
	for _, c := range choices {
		names = append(names, c.Name)
	}
	for name, s := range props {
		s, _ := s.(map[string]any)
		enum, _ := s["enum"].([]string)
		switch {
		case s["type"] == "boolean" && slices.Equal(names, []string{"true", "false"}):
			return name, true, nil
		case s["type"] == "string" && slices.Equal(enum, names):
			return name, false, nil
		}
		return "", false, fmt.Errorf("step %s: its answer's %s is no label of the choices %v", p.Step(), name, names)
	}
	return "", false, nil
}

// fromLabel is T with its label field set to label, a Boolean's true or
// false.
func fromLabel[T any](field string, boolean bool, label string) (T, error) {
	var out T
	value := strconv.Quote(label)
	if boolean {
		value = label
	}
	err := decodeStrict([]byte(`{"`+field+`":`+value+`}`), &out)
	return out, err
}

// label asks the label model question about input with choices in their
// order, through the gateway's tool door on task taskID's account under
// purpose: the label and its probability.
func (m *SupervisorModel) label(ctx context.Context, taskID, purpose, question string, choices []gateway.Choice, input any) (string, float64, error) {
	state, err := json.Marshal(input)
	if err != nil {
		return "", 0, err
	}
	payload, err := json.Marshal(gateway.LabelIn{Question: question, Choices: choices, Input: state})
	if err != nil {
		return "", 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, labelTimeout)
	defer cancel()
	body, _, err := postDoor(ctx, m.HTTP, m.GatewayURL+"/v1/tools/label", m.Token, taskID, purpose, payload)
	if err != nil {
		return "", 0, err
	}
	var out gateway.LabelOut
	if err := json.Unmarshal(body, &out); err != nil {
		return "", 0, fmt.Errorf("unreadable label: %s", body)
	}
	return out.Choice, out.P, nil
}
