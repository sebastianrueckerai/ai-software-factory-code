package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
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

// The answer ladder: each answer is checked against its schema and its
// type's own faults (check), so a fault shows at once. Rung 0 repairs without a call what needs no judgement
// (prompts.Tool.Check, an answer's JSON in its text); rung 1 asks the same
// model again, rung 2 the class's bigger model, rung 3 premium
// (policy.AnswerLadder; a purpose whose answers do not climb stays on its
// alias), each with the model's own answer as the assistant's message and
// its refusal after it, so the model corrects rather than thinks again; a
// rung on the model of the rung before it is skipped, and a rung after an
// answer cut at its limit thinks at low depth with the input alone, and
// every call thinksLow names thinks low. A first call its timeout cuts
// counts as a cut answer. The first call that
// fails with neither a gateway refusal nor its timeout is made once more
// on its rung, as a transport error or an upstream 5xx passes. Past the rungs,
// or when a rung finds no time or its call fails, a text over its cap is
// cut at it; otherwise a rung with no time is a context.DeadlineExceeded,
// a failed call is the error, and any other fault is rung 4: a
// *badAnswerError naming the step, the card and the last refusal, which
// the step's caller takes to a human.
//
// answer is that ladder on alias for p forcing tool, each answer checked
// as a want to input.
func (m *SupervisorModel) answer(ctx context.Context, taskID, alias string, timeout time.Duration, p prompts.Prompt, tool prompts.Tool, want reflect.Type, input any) (answered, error) {
	purpose := p.Purpose()
	if alias == "" {
		return answered{}, fmt.Errorf("the policy names no %s model for the task's capability classes", purpose)
	}
	limit, err := m.Budget.OutputLimit()
	if err != nil {
		return answered{}, err
	}
	user, err := json.Marshal(input)
	if err != nil {
		return answered{}, err
	}
	if timeout <= 0 {
		return answered{}, fmt.Errorf("no timeout for the %s call", purpose)
	}
	ladder := append([]string{alias}, policy.AnswerLadder(purpose, alias)...)
	wait, calls, retried := timeout, 0, false
	var more []map[string]any
	var last reply
	var from answered
	for rung := 0; rung < len(ladder); rung++ {
		if rung > 1 && ladder[rung] == ladder[rung-1] {
			continue
		}
		model, low, step := alias, thinksLow(purpose, alias), map[string]any{"model": alias}
		if rung > 0 {
			if d, ok := ctx.Deadline(); ok {
				wait = callTimeout(time.Now(), d, timeout)
			}
			if wait <= 0 {
				late := fmt.Errorf("step %s on card %s: no time for rung %d after %d calls, the last refused for: %s: %w",
					p.Step(), cardOf(ctx, taskID), rung, calls, strings.Join(last.lines(), "; "), context.DeadlineExceeded)
				m.rung(ctx, taskID, p, rung, map[string]any{"model": ladder[rung], "refusal": last.lines(), "outcome": "no time for the call"})
				return m.past(ctx, taskID, p, tool, want, input, last, from, "", late)
			}
			oneMoreCall(ctx, wait)
			model, more = ladder[rung], last.retry(tool.Name)
			low = last.cut || thinksLow(purpose, model)
			step = map[string]any{"model": model, "refusal": last.lines()}
		}
		c, dep, err := m.call(ctx, taskID, model, purpose, wait, p.Text(), user, limit, low, tool, more...)
		var refusal *policy.Refusal
		if err != nil && !retried && ctx.Err() == nil && !errors.As(err, &refusal) && !errors.Is(err, context.DeadlineExceeded) {
			retried = true
			failed := maps.Clone(step)
			failed["outcome"] = "the call failed, asked once more: " + err.Error()
			m.rung(ctx, taskID, p, rung, failed)
			if d, ok := ctx.Deadline(); ok {
				wait = callTimeout(time.Now(), d, timeout)
			}
			if wait > 0 {
				oneMoreCall(ctx, wait)
				c, dep, err = m.call(ctx, taskID, model, purpose, wait, p.Text(), user, limit, low, tool, more...)
			}
		}
		var late answerTimeout
		if rung == 0 && errors.As(err, &late) {
			calls++
			last = reply{cut: true, faults: []prompts.Fault{{Line: err.Error()}}}
			continue
		}
		if err != nil {
			if rung > 0 {
				step["outcome"] = "the call failed: " + err.Error()
				m.rung(ctx, taskID, p, rung, step)
			}
			return m.past(ctx, taskID, p, tool, want, input, last, from, "", err)
		}
		calls++
		last, from = read(c, tool, want, input), answered{Deployment: dep, Model: model, Low: low}
		if len(last.repairs) > 0 {
			step["repair"] = last.repairs
		}
		if rung > 0 || len(last.repairs) > 0 {
			m.rung(ctx, taskID, p, rung, step)
		}
		if len(last.faults) == 0 {
			from.Content = string(last.args)
			return from, nil
		}
	}
	return m.past(ctx, taskID, p, tool, want, input, last, from, fmt.Sprintf("after %d calls, the last on %s", calls, from.Model), nil)
}

// past is p's answer once no rung fixed last, which from gave: last cut at
// its caps when its every fault is a text over its cap and the cut leaves
// no fault; else failed, the error of a rung's call or its deadline; else
// rung 4, the error naming the step, the card, when and the last refusal.
func (m *SupervisorModel) past(ctx context.Context, taskID string, p prompts.Prompt, tool prompts.Tool, want reflect.Type, input any, last reply, from answered, when string, failed error) (answered, error) {
	if last.long() {
		fixed, faults, repairs := check(tool, want, input, last.args, true)
		if len(faults) == 0 {
			m.rung(ctx, taskID, p, 4, map[string]any{"refusal": last.lines(), "repair": repairs, "outcome": "cut at the cap"})
			from.Content = string(fixed)
			return from, nil
		}
	}
	if failed != nil {
		return answered{}, failed
	}
	m.rung(ctx, taskID, p, 4, map[string]any{"refusal": last.lines(), "outcome": "a human decides"})
	return answered{}, &badAnswerError{p.Step(), last.lines(), fmt.Sprintf("step %s on card %s: no answer of its shape %s: %s", p.Step(), cardOf(ctx, taskID), when, strings.Join(last.lines(), "; "))}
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

// badAnswerError is an answer no rung of the ladder made one of the step's
// type: the step and the last refusal's lines. A step's caller reads it as
// no verdict and takes it to a human, not as a failed call.
type badAnswerError struct {
	step    string
	refusal []string
	msg     string
}

func (e *badAnswerError) Error() string { return e.msg }

// SourceAnswerRepair is the human repair card of a typed step no human
// waits on, filed when no rung of its answer ladder gave an answer of its
// shape (fileAnswerRepair): the step's fallback stands meanwhile.
const SourceAnswerRepair = "answer-repair"

// answerRepairStore is the store side of an answer repair card: its
// filing, the standing card of its step it dedupes on, and the line that
// names a further card on it.
type answerRepairStore interface {
	humanCardStore
	StandingQuestion(ctx context.Context, repository, marker string) (kernel.Task, bool, error)
	AddAskLine(ctx context.Context, taskID, source, line string) error
}

// fileAnswerRepair files the repair card of err, when it is rung 4's
// *badAnswerError, for the step that ran for card t: the card names the
// step, t, the last refusal and fallback, what the step does without the
// answer. One card of the step stands on t's repository while it waits,
// so a fault that misses on every call files once. Another miss adds a
// line naming its card to the standing card's ask, once per card and
// without its refusal; a repeat of the filed miss adds none. A failed
// filing is logged: the step goes on with its fallback either way. The return is the line a step's record names
// the card in, "" for any other err.
func fileAnswerRepair(ctx context.Context, store answerRepairStore, t kernel.Task, err error, fallback string) string {
	var bad *badAnswerError
	if !errors.As(err, &bad) {
		return ""
	}
	const asks = "a human card asks for the step's repair"
	q := AnswerRepairQuestion(bad.step, ShownName(t), bad.refusal, fallback)
	standing, held, err := store.StandingQuestion(ctx, t.Repository, q.Ask)
	if err != nil {
		log.Printf("task %s: the standing repair card of step %s: %v", t.ID, bad.step, err)
		return "the step's repair card could not be filed: " + err.Error()
	}
	if held {
		if !strings.Contains(standing.Objective, q.Info) {
			if err := store.AddAskLine(ctx, standing.ID, SourceAnswerRepair, q.Happened); err != nil {
				log.Printf("task %s: name it on the repair card %s of step %s: %v", t.ID, standing.ID, bad.step, err)
			}
		}
		return asks
	}
	b := HumanCardText(q, "factoryd", false)
	card := kernel.Task{ID: kernel.NewTaskID(), RiskClass: "standard", Source: SourceAnswerRepair, Objective: IssueObjective(b.Title, b.Body)}
	// factoryd's own filing, which no writer's try corrects
	ctx = context.WithValue(ctx, briefTryKey{}, nil)
	if _, _, err := FileHumanCard(ctx, store, nil, kernel.Project{Repository: t.Repository}.Repo(), b, []string{"human"}, card,
		HumanAsk{Q: q, By: "factoryd", Asker: SourceAnswerRepair, Via: ViaFactoryd}); err != nil {
		log.Printf("task %s: file the repair card of step %s: %v", t.ID, bad.step, err)
		return "the step's repair card could not be filed: " + err.Error()
	}
	return asks
}
