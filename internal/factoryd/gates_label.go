package factoryd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

// StepLabel is the timeline step of a label step's answer: detail
// {"answer": the step, "label", "p" and "bound": the label model's label,
// its probability and the label's bound, "model" and "decided": the alias
// that decided and its label, "outcome": "stands" when the label model
// decided, "by <alias>: <why>" when a chat model did, or why none did}.
const StepLabel = "label"

// labelTimeout bounds one label call: Jev answers in half a second at 32k
// tokens.
const labelTimeout = time.Minute

// labeled is who answered a label step: Model policy.Label at P, or the
// chat alias that answered, with Why it answered; P is the label model's
// probability, 0 when none came.
type labeled struct {
	Model, Why string
	P          float64
}

// line is the card's line of who answered a label step, the part after
// its label: "p 0.91", or "by big: label small p 0.80 below 0.90".
func (l labeled) line() string {
	if l.Model == policy.Label {
		return fmt.Sprintf("p %.2f", l.P)
	}
	return "by " + l.Model + ": " + l.Why
}

// labelWords are the words a line shows a step's labels in, by purpose,
// where its labels are no words a human reads: the screener's yes and no
// are its verdicts, the thin-issue check's thin and not thin. Any other
// label shows as it is.
var labelWords = map[string]map[string]string{policy.PurposeAnswerScreener: {"true": activityio.ScreenClear, "false": ScreenSuspect},
	policy.PurposeThinIssue: {"true": "thin", "false": "not thin"}}

// underBound is p under its bound as a line shows them: at two
// decimals, or at as many more as tell them apart, so the p shown stays
// under the bound shown.
func underBound(p, bound float64) string {
	d := 2
	for strconv.FormatFloat(p, 'f', d, 64) == strconv.FormatFloat(bound, 'f', d, 64) {
		d++
	}
	return fmt.Sprintf("p %.*f below %.*f", d, p, d, bound)
}

// labelAnswer answers p's step, whose answer type T is a label alone, on
// card t's account: the label model's label of choices, asked in their
// order with p's text as the question and input as the state, stands at
// the step's bound or above. Below it, without the label model in the
// policy, or when it fails, the class's chat model answers the same
// question as a typed answer (ChatAnswer, timeout each call), so a
// doubtful label never stands alone, and a request the label model
// cannot read whole goes to it unsent; the step is recorded once it is
// answered or refused, not on a failure the activity retries. Card
// classes that name no such model give a *noChatModelError, which no
// retry changes.
func labelAnswer[T any](ctx context.Context, r *runnerBase, t kernel.Task, timeout time.Duration, p prompts.Prompt, choices []gateway.Choice, input any) (T, labeled, error) {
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
		case errors.Is(err, errLabelTooLong):
			why = err.Error()
		case err != nil:
			why = "label failed: " + err.Error()
		case !slices.ContainsFunc(choices, func(c gateway.Choice) bool { return c.Name == choice }):
			why = fmt.Sprintf("label %q is none of the choices", choice)
		default:
			step["label"], step["p"], step["bound"] = choice, prob, bound
			if prob >= bound {
				step["model"], step["decided"], step["outcome"] = policy.Label, choice, "stands"
				r.record(ctx, t.ID, StepLabel, step)
				out, err := fromLabel[T](field, boolean, choice)
				return out, labeled{Model: policy.Label, P: prob}, err
			}
			why = "label " + cmp.Or(labelWords[purpose][choice], choice) + " " + underBound(prob, bound)
		}
	}
	alias := r.callModel(t, purpose)
	if alias == "" {
		step["outcome"] = why
		r.record(ctx, t.ID, StepLabel, step)
		prob, _ := step["p"].(float64)
		return out, labeled{Why: why, P: prob}, &noChatModelError{purpose}
	}
	out, got, err := ChatAnswer[T](ctx, r.supervisor, t.ID, alias, timeout, p, map[string]any{"state": input})
	prob, _ := step["p"].(float64)
	by := labeled{Model: answeredBy(purpose, alias, got.Model), Why: why, P: prob}
	step["model"], step["outcome"] = by.Model, why+", and "+by.Model+" gave no answer"
	var refused *policy.Refusal
	var bad *BadAnswerError
	switch {
	case err == nil:
		step["decided"], step["outcome"] = toLabel(out, field), by.line()
		r.record(ctx, t.ID, StepLabel, step)
	case errors.As(err, &refused) || errors.As(err, &bad):
		// any other failure is retried, and the retry records the step
		r.record(ctx, t.ID, StepLabel, step)
	}
	return out, by, err
}

// errLabelTooLong is a label request the label model cannot read whole,
// which is not sent.
var errLabelTooLong = fmt.Errorf("label not asked: the request is over %d bytes, the most the label model reads", gateway.MaxLabelBody)

// noChatModelError is a label step's label that cannot stand while the
// card's classes name no chat model for its purpose to answer it.
type noChatModelError struct{ purpose string }

func (e *noChatModelError) Error() string {
	return "the card's classes name no model for " + e.purpose + ", which answers below the label's bound"
}

// labelField is the one field of p's answer type, the label: a closed
// text whose values are choices' names in their order, or a Boolean of
// the choices true and false. Any other answer keeps a field someone
// reads, which the label model cannot write.
func labelField(p prompts.Prompt, choices []gateway.Choice) (field string, boolean bool, err error) {
	tool, ok := p.Answer()
	if !ok {
		return "", false, NoAnswerType(p)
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

// toLabel is the label in out's label field, a Boolean's true or false.
func toLabel[T any](out T, field string) string {
	var m map[string]any
	b, _ := json.Marshal(out)
	_ = json.Unmarshal(b, &m)
	return fmt.Sprint(m[field])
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
	if len(payload) > gateway.MaxLabelBody {
		return "", 0, errLabelTooLong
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

var (
	askedChoices = []gateway.Choice{
		{Name: "true", Means: "the message asks a question"}, {Name: "false", Means: "the message asks no question"}}
	severalChoices = []gateway.Choice{
		{Name: "true", Means: "the text asks for two or more things"}, {Name: "false", Means: "the text asks for one thing"}}
)

// TextFact is the yes or no of the text fact purpose about text, on task
// taskID's account: whether a human's message asks a question
// (PurposeAskedQuestion), whether an ask names more than one thing
// (PurposeSeveralAsks). It is a label step: the label model's label
// stands at the step's bound or above, and the chat model answers below it.
// A step that fails is an error, never a no.
func (r *gates) TextFact(ctx context.Context, taskID, purpose, text string) (bool, error) {
	t, _, err := r.task(ctx, taskID)
	if err != nil {
		return false, err
	}
	return r.textFact(ctx, t, purpose, text)
}

// taskFacts is the runner's text facts on one task's account, whatever task
// ID a caller names.
type taskFacts struct {
	r *flow
	t kernel.Task
}

func (f taskFacts) TextFact(ctx context.Context, _, purpose, text string) (bool, error) {
	return f.r.textFact(ctx, f.t, purpose, text)
}

func (r *gates) textFact(ctx context.Context, t kernel.Task, purpose, text string) (bool, error) {
	p, err := prompts.Build(purpose, "")
	if err != nil {
		return false, err
	}
	timeout := r.cfg.Policy().Document.Limits.SupervisorTimeout
	in := struct {
		Text string `json:"text"`
	}{text}
	switch purpose {
	case policy.PurposeAskedQuestion:
		v, _, err := labelAnswer[AskedAnswer](ctx, r.runnerBase, t, timeout, p, askedChoices, in)
		return v.Asks, err
	case policy.PurposeSeveralAsks:
		v, _, err := labelAnswer[SeveralAnswer](ctx, r.runnerBase, t, timeout, p, severalChoices, in)
		return v.Several, err
	}
	return false, fmt.Errorf("no text fact is asked under purpose %q", purpose)
}
