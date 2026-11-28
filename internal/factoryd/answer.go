package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"reflect"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// ChatAnswer is the direct transport's typed call: alias on p through the
// answer ladder, forcing the answer tool p's profile names, whose
// arguments decode into T, the type the step registered. deployment is
// the one that answered.
func ChatAnswer[T any](ctx context.Context, m *SupervisorModel, taskID, alias string, timeout time.Duration, p prompts.Prompt, input any) (out T, deployment string, err error) {
	tool, ok := p.Answer()
	switch {
	case !ok:
		return out, "", fmt.Errorf("step %s: its profile names no answer type", p.Step())
	case p.AnswerType() != reflect.TypeFor[T]():
		return out, "", fmt.Errorf("step %s answers %s, not %s", p.Step(), p.AnswerType(), reflect.TypeFor[T]())
	}
	return answerWith[T](ctx, m, taskID, alias, timeout, p, tool, input)
}

// answerWith is ChatAnswer's ladder forcing tool, the answer decoded into
// T, whose own Faults, when it has them, join the schema's.
func answerWith[T any](ctx context.Context, m *SupervisorModel, taskID, alias string, timeout time.Duration, p prompts.Prompt, tool prompts.Tool, input any) (out T, deployment string, err error) {
	content, deployment, _, err := m.answer(ctx, taskID, alias, timeout, p, tool, input, func(args []byte) []string {
		var v T
		if err := decodeStrict(args, &v); err != nil {
			return []string{"not one JSON object of the answer's fields: " + err.Error()}
		}
		if f, ok := any(v).(interface{ Faults() []string }); ok {
			return f.Faults()
		}
		return nil
	})
	if err != nil {
		return out, "", err
	}
	if err := decodeStrict([]byte(content), &out); err != nil {
		return out, "", &badAnswerError{fmt.Sprintf("step %s on card %s: its answer does not decode: %v", p.Step(), cardOf(ctx, taskID), err)}
	}
	return out, deployment, nil
}

// decodeStrict decodes args into v, refusing a field v lacks.
func decodeStrict(args []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(args))
	dec.DisallowUnknownFields()
	return dec.Decode(v)
}

// StepAnswerRung is the timeline step of one rung of a typed answer:
// detail {"answer": the step, "rung", "model", "refusal": the lines that
// took the answer there}; rung 0 names its "repair", rung 4 its
// "outcome".
const StepAnswerRung = "answer_rung"

// The answer ladder (Sebastian, 2026-11-28): the decode checks the schema,
// so a fault shows at once. Rung 0 repairs without a call what needs no
// judgement (prompts.Tool.Check, an answer's JSON in its text); rung 1
// asks the same model again, rung 2 the class's bigger model, rung 3
// premium (policy.AnswerLadder), each with the model's own answer as the
// assistant's message and its refusal after it, so the model corrects
// rather than thinks again; a rung on the model of the rung before it is
// skipped, and a rung after an answer cut at its limit thinks at low
// depth. Past rung 3 a text over its cap is cut at it, and any other fault
// is rung 4: a *badAnswerError naming the step, the card and the last
// refusal, which the step's caller takes to a human.
//
// answer is that ladder on alias for p forcing tool; own, when set, adds
// the answer type's faults. content is the answer's arguments as checked,
// deployment the one that answered, low whether a low-depth rung did.
func (m *SupervisorModel) answer(ctx context.Context, taskID, alias string, timeout time.Duration, p prompts.Prompt, tool prompts.Tool, input any, own func([]byte) []string) (content, deployment string, low bool, err error) {
	purpose := p.Purpose()
	if alias == "" {
		return "", "", false, fmt.Errorf("the policy names no %s model for the task's capability classes", purpose)
	}
	limit, err := m.Budget.OutputLimit()
	if err != nil {
		return "", "", false, err
	}
	user, err := json.Marshal(input)
	if err != nil {
		return "", "", false, err
	}
	if timeout <= 0 {
		return "", "", false, fmt.Errorf("no timeout for the %s call", purpose)
	}
	ladder := append([]string{alias}, policy.AnswerLadder(alias)...)
	model, wait, calls := alias, timeout, 0
	var more []map[string]any
	var last reply
	for rung := 0; rung < len(ladder); rung++ {
		if rung > 1 && ladder[rung] == ladder[rung-1] {
			continue
		}
		if rung > 0 {
			if d, ok := ctx.Deadline(); ok {
				wait = callTimeout(time.Now(), d, timeout)
			}
			if wait <= 0 {
				return m.noRung(ctx, taskID, p, last, fmt.Sprintf("no time for rung %d after %d calls", rung, calls))
			}
			oneMoreCall(ctx, wait)
			model, low = ladder[rung], last.cut
			m.rung(ctx, taskID, p, rung, map[string]any{"model": model, "refusal": last.lines()})
			more = last.retry(tool.Name)
		}
		c, dep, err := m.call(ctx, taskID, model, purpose, wait, p.Text(), user, limit, low, tool, more...)
		if err != nil {
			return "", "", false, err
		}
		calls++
		last = read(c, tool, own)
		if len(last.repairs) > 0 {
			m.rung(ctx, taskID, p, 0, map[string]any{"model": model, "repair": last.repairs})
		}
		if len(last.faults) == 0 {
			return string(last.args), dep, low, nil
		}
		deployment = dep
	}
	if last.long() {
		fixed, _, repairs := tool.Check(last.args, true)
		if own == nil || len(own(fixed)) == 0 {
			m.rung(ctx, taskID, p, 4, map[string]any{"refusal": last.lines(), "repair": repairs, "outcome": "cut at the cap"})
			return string(fixed), deployment, low, nil
		}
	}
	return m.noRung(ctx, taskID, p, last, fmt.Sprintf("after %d calls, the last on %s", calls, model))
}

// noRung is rung 4 of p's answer when no rung fixed last: its step, and
// the error naming the step, the card, when and the last refusal.
func (m *SupervisorModel) noRung(ctx context.Context, taskID string, p prompts.Prompt, last reply, when string) (string, string, bool, error) {
	m.rung(ctx, taskID, p, 4, map[string]any{"refusal": last.lines(), "outcome": "a human decides"})
	return "", "", false, &badAnswerError{fmt.Sprintf("step %s on card %s: no answer of its shape %s: %s", p.Step(), cardOf(ctx, taskID), when, strings.Join(last.lines(), "; "))}
}

// rung records rung n of p's answer on the timeline of the card it runs
// for.
func (m *SupervisorModel) rung(ctx context.Context, taskID string, p prompts.Prompt, n int, detail map[string]any) {
	if m.Timeline == nil {
		return
	}
	card := cardOf(ctx, taskID)
	detail["answer"], detail["rung"] = p.Step(), n
	if err := m.Timeline.Append(ctx, card, StepAnswerRung, detail); err != nil {
		log.Printf("task %s: timeline %s: %v", card, StepAnswerRung, err)
	}
}

// reply is one call's answer as the ladder reads it: its arguments with
// rung 0's repairs made, its faults and repairs, whether it was cut at its
// limit, and what the model said: its tool call's id and raw arguments,
// or its text.
type reply struct {
	args    []byte
	faults  []prompts.Fault
	repairs []string
	cut     bool
	callID  string
	said    string
}

// read is c's answer to tool, checked against tool's schema and by own.
func read(c completion, tool prompts.Tool, own func([]byte) []string) reply {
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
	fixed, faults, repairs := tool.Check(r.args, false)
	r.args, r.faults, r.repairs = fixed, faults, append(r.repairs, repairs...)
	if own != nil && len(faults) == 0 {
		for _, line := range own(fixed) {
			r.faults = append(r.faults, prompts.Fault{Line: line})
		}
	}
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

// retry are the messages a rung puts after the input: r as the model said
// it, its tool call or its text, none for an empty answer, and the refusal
// as the call's result or the next user message.
func (r reply) retry(tool string) []map[string]any {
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

// badAnswerError is an answer no rung of the ladder made one of the step's
// type. A step's caller reads it as no verdict and takes it to a human,
// not as a failed call.
type badAnswerError struct{ msg string }

func (e *badAnswerError) Error() string { return e.msg }
