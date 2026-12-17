package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// ChatAnswer is the direct transport's typed call: alias on p through the
// answer ladder, forcing the answer tool p's profile names, whose
// arguments decode into T, the type the step registered. by is who
// answered: its deployment and its alias.
func ChatAnswer[T any](ctx context.Context, m *SupervisorModel, taskID, alias string, timeout time.Duration, p prompts.Prompt, input any) (out T, by answered, err error) {
	tool, ok := p.Answer()
	switch {
	case !ok:
		return out, by, fmt.Errorf("step %s: its profile names no answer type", p.Step())
	case p.AnswerType() != reflect.TypeFor[T]():
		return out, by, fmt.Errorf("step %s answers %s, not %s", p.Step(), p.AnswerType(), reflect.TypeFor[T]())
	}
	return answerWith[T](ctx, m, taskID, alias, timeout, p, tool, input)
}

// answerWith is ChatAnswer's ladder forcing tool, the answer decoded into
// T.
func answerWith[T any](ctx context.Context, m *SupervisorModel, taskID, alias string, timeout time.Duration, p prompts.Prompt, tool prompts.Tool, input any) (out T, by answered, err error) {
	a, err := m.answer(ctx, taskID, alias, timeout, p, tool, reflect.TypeFor[T](), input)
	if err != nil {
		return out, answered{}, err
	}
	return out, a, json.Unmarshal([]byte(a.Content), &out)
}

// answerFaults is an answer type's check beside its schema: the faults of
// the answer to input that the schema cannot say.
type answerFaults interface{ Faults(input any) []string }

// check reads args, an answer to input, against tool's schema, cut at its
// caps when cut, and as a want: one fault list of the schema's and want's
// own (answerFaults), and the schema's repairs.
func check(tool prompts.Tool, want reflect.Type, input any, args []byte, cut bool) ([]byte, []prompts.Fault, []string) {
	fixed, faults, repairs := tool.Check(args, cut)
	v := reflect.New(want)
	if err := decodeStrict(fixed, v.Interface()); err != nil {
		if len(faults) == 0 {
			faults = append(faults, prompts.Fault{Line: "not one JSON object of the answer's fields: " + err.Error()})
		}
		return fixed, faults, repairs
	}
	if own, ok := v.Elem().Interface().(answerFaults); ok {
		for _, line := range own.Faults(input) {
			faults = append(faults, prompts.Fault{Line: line})
		}
	}
	return fixed, faults, repairs
}

// decodeStrict decodes args into v, refusing a field v lacks.
func decodeStrict(args []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// StepAnswerRung is the timeline step of one rung of a typed answer:
// detail {"answer": the step, "rung", "model", "refusal": the lines that
// took the answer there, "repair": rung 0's fixes made to the rung's
// answer}; a rung whose call failed or found no time names it in its
// "outcome", and so does rung 4.
const StepAnswerRung = "answer_rung"

// answered is a typed answer as the ladder gave it: its arguments as
// checked, the deployment and the alias that answered, and whether a
// low-depth rung did.
type answered struct {
	Content, Deployment, Model string
	Low                        bool
}

// thinksLow is whether a call of purpose on alias asks low thinking
// depth from the start: a review or a brief on big at its own depth spends
// its whole output limit on reasoning on most calls and writes no answer.
func thinksLow(purpose, alias string) bool {
	return alias == policy.Big && (purpose == policy.PurposeReview || purpose == policy.PurposeBrief)
}

// answeredBy is the alias of answers, the aliases that answered a step's
// calls on alias under purpose, highest on its ladder: alias when none
// climbed.
func answeredBy(purpose, alias string, answers ...string) string {
	ladder, at := policy.AnswerLadder(purpose, alias), 0
	for _, a := range answers {
		at = max(at, slices.Index(ladder, a))
	}
	return ladder[at]
}

// reply is one call's answer as the ladder reads it: its arguments with
// rung 0's repairs made, its faults and repairs, whether it was cut at its
// limit or its timeout, and what the model said: its tool call's id and raw arguments,
// or its text.
type reply struct {
	args    []byte
	faults  []prompts.Fault
	repairs []string
	cut     bool
	callID  string
	said    string
}

// read is c's answer to tool, checked as a want to input.
func read(c completion, tool prompts.Tool, want reflect.Type, input any) reply {
	msg := c.Choices[0].Message
	r := reply{cut: c.cut(), said: msg.Content}
	switch {
	case r.cut:
		r.faults = []prompts.Fault{{Line: "cut at the output limit"}}
		return r
	case len(msg.ToolCalls) > 0:
		call := msg.ToolCalls[0]
		r.args, r.said = []byte(call.Function.Arguments), call.Function.Arguments
		if json.Valid(r.args) {
			r.callID = cmp.Or(call.ID, "call_answer")
		}
	default:
		js, ok := proseJSON(msg.Content)
		if !ok {
			r.faults = []prompts.Fault{{Line: "answered in text, not through the answer tool"}}
			return r
		}
		r.args, r.repairs = js, []string{"the answer's JSON taken from its text"}
	}
	fixed, faults, repairs := check(tool, want, input, r.args, false)
	r.args, r.faults, r.repairs = fixed, faults, append(r.repairs, repairs...)
	return r
}

// lines are r's refusal lines.
func (r reply) lines() []string {
	out := make([]string, len(r.faults))
	for i, f := range r.faults {
		out[i] = f.Line
	}
	return out
}

// long: every fault of r is a text over its cap, which a cut fixes.
func (r reply) long() bool {
	for _, f := range r.faults {
		if !f.Long {
			return false
		}
	}
	return len(r.faults) > 0
}

// retry are the messages a rung puts after the input: none for a cut
// answer, which holds nothing to fix, else r as the model said it, its
// tool call or its text, none for an empty answer, and the refusal as the
// call's result or the next user message.
func (r reply) retry(tool string) []map[string]any {
	if r.cut {
		return nil
	}
	refusal := tool + ": your answer breaks the tool's schema: call " + tool + " again with each line below fixed and the rest as it was\n" + strings.Join(r.lines(), "\n")
	if r.callID != "" {
		return []map[string]any{
			{"role": "assistant", "content": nil, "tool_calls": []any{map[string]any{"id": r.callID, "type": "function",
				"function": map[string]any{"name": tool, "arguments": r.said}}}},
			{"role": "tool", "tool_call_id": r.callID, "content": refusal},
		}
	}
	var out []map[string]any
	if strings.TrimSpace(r.said) != "" {
		out = append(out, map[string]any{"role": "assistant", "content": r.said})
	}
	return append(out, map[string]any{"role": "user", "content": refusal})
}

// proseJSON is the first JSON object text holds, fenced or bare.
func proseJSON(text string) ([]byte, bool) {
	for i := strings.IndexByte(text, '{'); i >= 0; {
		dec := json.NewDecoder(strings.NewReader(text[i:]))
		var v map[string]any
		if dec.Decode(&v) == nil {
			return []byte(text[i : i+int(dec.InputOffset())]), true
		}
		next := strings.IndexByte(text[i+1:], '{')
		if next < 0 {
			break
		}
		i += next + 1
	}
	return nil, false
}

// BadAnswerError is an answer no rung of the ladder made one of the step's
// type: the step and the last refusal's lines. A step's caller reads it as
// no verdict and takes it to a human, not as a failed call.
type BadAnswerError struct {
	step    string
	refusal []string
	msg     string
}

func (e *BadAnswerError) Error() string { return e.msg }

// AnswerRepairStore is the store side of an answer repair card: its
// filing, the standing card of its step it dedupes on, and the line that
// names a further card on it.
type AnswerRepairStore interface {
	HumanCardStore
	StandingQuestion(ctx context.Context, repository, marker string) (kernel.Task, bool, error)
	AddAskLine(ctx context.Context, taskID, source, line string) error
}

// FileAnswerRepair files the repair card of err, when it is rung 4's
// *BadAnswerError, for the step that ran for card t: the card names the
// step, t, the last refusal and fallback, what the step does without the
// answer. One card of the step stands on t's repository while it waits,
// so a fault that misses on every call files once. Another miss adds a
// line naming its card to the standing card's ask, once per card and
// without its refusal; a repeat of the filed miss adds none. A failed
// filing is logged: the step goes on with its fallback either way. The return is the line a step's record names
// the card in, "" for any other err.
func FileAnswerRepair(ctx context.Context, store AnswerRepairStore, t kernel.Task, err error, fallback string) string {
	var bad *BadAnswerError
	if !errors.As(err, &bad) {
		return ""
	}
	const asks = "a human card asks for the step's repair"
	q := AnswerRepairQuestion(bad.step, cases.ShownName(t), bad.refusal, fallback)
	standing, held, err := store.StandingQuestion(ctx, t.Repository, q.Ask)
	if err != nil {
		log.Printf("task %s: the standing repair card of step %s: %v", t.ID, bad.step, err)
		return "the step's repair card could not be filed: " + err.Error()
	}
	if held {
		if !strings.Contains(standing.Objective, q.Info) {
			if err := store.AddAskLine(ctx, standing.ID, kernel.SourceAnswerRepair, q.Happened); err != nil {
				log.Printf("task %s: name it on the repair card %s of step %s: %v", t.ID, standing.ID, bad.step, err)
			}
		}
		return asks
	}
	b := HumanCardText(q, "factoryd", false)
	card := kernel.Task{ID: kernel.NewTaskID(), RiskClass: "standard", Source: kernel.SourceAnswerRepair, Objective: alerts.IssueObjective(b.Title, b.Body)}
	ctx = brief.WithoutTry(ctx)
	if _, _, err := FileHumanCard(ctx, store, nil, kernel.Project{Repository: t.Repository}.Repo(), b, []string{"human"}, card,
		cases.HumanAsk{Q: q, By: "factoryd", Asker: kernel.SourceAnswerRepair, Via: kernel.ViaFactoryd}); err != nil {
		log.Printf("task %s: file the repair card of step %s: %v", t.ID, bad.step, err)
		return "the step's repair card could not be filed: " + err.Error()
	}
	return asks
}
