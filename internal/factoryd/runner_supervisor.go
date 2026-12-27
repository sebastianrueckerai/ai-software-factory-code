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
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/retry"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// The answer ladder: each answer is checked against its schema and its
// type's own faults (check), so a fault shows at once. Rung 0 repairs without a call what needs no judgement
// (prompts.Tool.Check, an answer's JSON in its text), and each text a fault
// of form lies in is written again on Small (repair); rung 1 asks the same
// model again, rung 2 the class's bigger model, rung 3 premium
// (policy.AnswerLadder; a purpose whose answers do not climb stays on its
// alias), each with the model's own answer as the assistant's message and
// its refusal after it, naming no fault of form, so the model corrects
// rather than thinks again; an answer whose faults are all of form climbs
// no rung, unless a repair call failed short of the deadline, which leaves
// every fault to the rungs, and a rung on the model of the rung before it is skipped, and a rung after an
// answer cut at its limit thinks at low depth with the input alone, and
// every call thinksLow names thinks low. A first call its timeout cuts
// counts as a cut answer. The first call that
// fails with neither a gateway refusal nor its timeout is made once more
// on its rung, as a transport error or an upstream 5xx passes, and again and
// again within the ctx's patience while the model is away (modelAway). Past
// the rungs,
// or when a rung finds no time or its call fails, a text over its cap is
// cut at it; otherwise a rung with no time is a context.DeadlineExceeded,
// a failed call is the error, and any other fault is rung 4: a
// *BadAnswerError naming the step, the card and the last refusal, which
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
		if err != nil && !retried && ctx.Err() == nil && (modelAway(err) || !errors.As(err, &refusal) && !errors.Is(err, context.DeadlineExceeded)) {
			retried = true
			patience, _ := ctx.Value(patienceKey{}).(time.Duration)
			failed := maps.Clone(step)
			failed["outcome"] = "the call failed, asked once more: " + err.Error()
			if patience > 0 {
				failed["outcome"] = fmt.Sprintf("the call failed, asked again for up to %s: %s", textutil.DurationText(patience), err)
			}
			m.rung(ctx, taskID, p, rung, failed)
			by := time.Now().Add(patience)
			d, bounded := ctx.Deadline()
			if bounded {
				wait = callTimeout(time.Now(), d, timeout)
				if last := d.Add(-time.Minute); last.Before(by) {
					by = last
				}
			}
			if wait > 0 {
				oneMoreCall(ctx, patience+wait)
				err = retry.Do(ctx, retry.Waits{By: by, First: 10 * time.Second, Most: time.Minute}, modelAway, func() error {
					if bounded {
						if wait = callTimeout(time.Now(), d, timeout); wait <= 0 {
							return context.DeadlineExceeded
						}
					}
					c, dep, err = m.call(ctx, taskID, model, purpose, wait, p.Text(), user, limit, low, tool, more...)
					return err
				})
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
		last, err = m.repair(ctx, taskID, timeout, tool, want, input, last)
		if err != nil && ctx.Err() == nil && !errors.Is(err, context.DeadlineExceeded) {
			// with no repair the rungs take every fault, form included
			step["repair_failed"], last, err = err.Error(), last.unrepaired(), nil
		}
		if len(last.repairs) > 0 {
			step["repair"] = last.repairs
		}
		if rung > 0 || len(last.repairs) > 0 || step["repair_failed"] != nil {
			m.rung(ctx, taskID, p, rung, step)
		}
		if err != nil {
			return m.past(ctx, taskID, p, tool, want, input, last, from, "", err)
		}
		if len(last.faults) == 0 {
			from.Content = string(last.args)
			return from, nil
		}
		if last.form() {
			break
		}
	}
	return m.past(ctx, taskID, p, tool, want, input, last, from, fmt.Sprintf("after %d calls, the last on %s", calls, from.Model), nil)
}

// patienceKey carries how long a call of ctx is asked again while its model
// is away; none asks once.
type patienceKey struct{}

// ModelPatience is the Patience of the running factory.
const ModelPatience = 6 * time.Minute

// modelAway says that err ended a call the gateway, LiteLLM or the database
// did not serve: no answer, a passing status, or the gateway's own error, as
// opposed to its refusal.
func modelAway(err error) bool {
	var refusal *policy.Refusal
	if errors.As(err, &refusal) {
		return strings.HasPrefix(refusal.Decision, "error_")
	}
	var status doorStatus
	if errors.As(err, &status) {
		return status.code >= 500 || status.code == http.StatusTooManyRequests
	}
	var sent *url.Error
	return errors.As(err, &sent) && !errors.Is(err, context.DeadlineExceeded)
}

// fieldTries bounds the field repair's calls on one text.
const fieldTries = 3

// repair is last with each text a fault of form lies in (prompts.Fault's
// Field) rewritten by the field repair (repairField) and the whole
// checked again; a text no call fixed keeps the model's words. The error
// is a repair call's, with the texts fixed before it.
func (m *SupervisorModel) repair(ctx context.Context, taskID string, timeout time.Duration, tool prompts.Tool, want reflect.Type, input any, last reply) (reply, error) {
	var fields []string
	asks := map[string]*FieldRepairAsk{}
	for _, f := range last.faults {
		if f.Field == "" {
			continue
		}
		ask, ok := asks[f.Field]
		if !ok {
			ask = &FieldRepairAsk{Field: f.Field}
			asks[f.Field], fields = ask, append(fields, f.Field)
		}
		ask.Faults = append(ask.Faults, f.Line)
		for k, v := range f.Facts {
			if ask.Facts == nil {
				ask.Facts = map[string]any{}
			}
			ask.Facts[k] = v
		}
	}
	if len(fields) == 0 {
		return last, nil
	}
	p, err := prompts.Build("field-repair", "")
	if err != nil {
		return last, err
	}
	dec := json.NewDecoder(bytes.NewReader(last.args))
	dec.UseNumber()
	var tree any
	if dec.Decode(&tree) != nil {
		return last, nil
	}
	var repairs []string
	for _, field := range fields {
		text, set, ok := textAt(tree, field)
		if !ok {
			continue
		}
		ask := asks[field]
		ask.Text = text
		ask.check = func(s string) []prompts.Fault {
			set(s)
			args, err := json.Marshal(tree)
			set(text)
			if err != nil {
				return []prompts.Fault{{Line: err.Error()}}
			}
			_, faults, _ := check(tool, want, input, args, false)
			var out []prompts.Fault
			for _, f := range faults {
				if f.Field == field {
					out = append(out, prompts.Fault{Line: f.Line})
				}
			}
			return out
		}
		var fixed string
		var calls int
		fixed, calls, ok, err = m.repairField(ctx, taskID, timeout, p, *ask)
		if ok {
			set(fixed)
			repairs = append(repairs, fmt.Sprintf("%s rewritten on %s in %d calls", field, policy.Small, calls))
		}
		if err != nil {
			break
		}
	}
	if len(repairs) == 0 {
		return last, err
	}
	args, merr := json.Marshal(tree)
	if merr != nil {
		return last, merr
	}
	last.args, last.faults, _ = check(tool, want, input, args, false)
	last.said, last.repairs = string(last.args), append(last.repairs, repairs...)
	return last, err
}

// repairField is ask's text written again on Small under p, the field
// repair's prompt, and asked again with its refusal while the text fails
// the check of its field's place (FieldRepairAnswer.Faults), up to
// fieldTries calls: the text, the calls made, and false when none passed.
func (m *SupervisorModel) repairField(ctx context.Context, taskID string, timeout time.Duration, p prompts.Prompt, ask FieldRepairAsk) (string, int, bool, error) {
	tool, ok := p.Answer()
	if !ok {
		return "", 0, false, NoAnswerType(p)
	}
	limit, err := m.Budget.OutputLimit()
	if err != nil {
		return "", 0, false, err
	}
	user, err := json.Marshal(ask)
	if err != nil {
		return "", 0, false, err
	}
	want := reflect.TypeFor[FieldRepairAnswer]()
	var more []map[string]any
	for calls := 0; calls < fieldTries; {
		wait := timeout
		if d, ok := ctx.Deadline(); ok {
			wait = callTimeout(time.Now(), d, timeout)
		}
		if wait <= 0 {
			return "", calls, false, fmt.Errorf("step %s on card %s: no time for the field repair of %s: %w", p.Step(), cardOf(ctx, taskID), ask.Field, context.DeadlineExceeded)
		}
		oneMoreCall(ctx, wait)
		c, _, err := m.call(ctx, taskID, policy.Small, p.Purpose(), wait, p.Text(), user, limit, false, tool, more...)
		if err != nil {
			return "", calls, false, err
		}
		calls++
		r := read(c, tool, want, ask)
		var a FieldRepairAnswer
		if len(r.faults) == 0 && json.Unmarshal(r.args, &a) == nil {
			return a.Text, calls, true, nil
		}
		more = r.retry(tool.Name)
	}
	return "", fieldTries, false, nil
}

// FieldRepairAnswer is the field repair's answer: the field's text again.
type FieldRepairAnswer struct {
	Text string `json:"text" desc:"the field's new text, every fault fixed"`
}

// Faults are the faults of the text in the place of the field the
// FieldRepairAsk input names.
func (a FieldRepairAnswer) Faults(input any) []prompts.Fault {
	if ask, ok := input.(FieldRepairAsk); ok && ask.check != nil {
		return ask.check(a.Text)
	}
	return nil
}

// FieldRepairAsk is the field repair's input: the path of the field, its
// text, the lines of its faults and the facts that keep its meaning;
// check is the faults of a text in the field's place, as the answer's own
// check finds them.
type FieldRepairAsk struct {
	Field  string         `json:"field"`
	Text   string         `json:"text"`
	Faults []string       `json:"faults"`
	Facts  map[string]any `json:"facts,omitempty"`
	check  func(string) []prompts.Fault
}

// textAt is the text at path in v, a decoded answer, path as the check
// names a field ("effects[1].effect"), and the set that puts another text
// in its place; false when path leads to no text.
func textAt(v any, path string) (string, func(string), bool) {
	var set func(any)
	for _, part := range strings.Split(path, ".") {
		name, rest, _ := strings.Cut(part, "[")
		obj, ok := v.(map[string]any)
		if !ok {
			return "", nil, false
		}
		v, set = obj[name], func(x any) { obj[name] = x }
		for rest != "" {
			n, after, _ := strings.Cut(rest, "]")
			i, err := strconv.Atoi(n)
			list, ok := v.([]any)
			if err != nil || !ok || i < 0 || i >= len(list) {
				return "", nil, false
			}
			v, set = list[i], func(x any) { list[i] = x }
			rest = strings.TrimPrefix(after, "[")
		}
	}
	s, ok := v.(string)
	return s, func(t string) { set(t) }, ok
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
	return answered{}, &BadAnswerError{p.Step(), last.lines(), fmt.Sprintf("step %s on card %s: no answer of its shape %s: %s", p.Step(), cardOf(ctx, taskID), when, strings.Join(last.lines(), "; "))}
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

// SupervisorModel is factoryd's model client: every call it makes (the
// session supervisor, the gate supervisor, the model review) goes to the
// gateway on the task's account, like an agent's. It presents the
// gateway-factoryd token with the task and the purpose; the gateway admits
// only the alias the task's class names for the purpose, clamps the answer
// limit to the free headroom, holds that worst case, books the call's
// cost to the task and audits it with the purpose as its kind.
type SupervisorModel struct {
	GatewayURL string
	Token      string // the gateway-factoryd token
	Budget     worker.TokenBudget
	HTTP       *http.Client // nil = http.DefaultClient
	// Patience is how long a call of a review or an audit, without which a
	// human must judge the head, is asked again while its model is away; 0
	// asks once more.
	Patience time.Duration
	// Timeline receives a typed answer's rungs on the task it calls for;
	// nil records none.
	Timeline *Timeline
}

// Chat is one call of alias through the gateway on the task's account for
// the purpose p's profile names, forcing the answer tool of p's step: its
// arguments are the content. p's text is the system prompt and input,
// compact JSON, the user message, cut after timeout (the task's
// limits.supervisor_timeout: a reasoning model thinks before it answers);
// deployment is the one that answered, as the gateway names it. A gateway
// refusal is a *policy.Refusal in the chain; alias "" (the policy names
// none) makes no call. The answer takes the answer ladder (answer): an
// answer that does not fit the tool's schema is asked again, each call
// under its own timeout, a minute clear of ctx's deadline, and one no rung
// fixes is a *BadAnswerError; a call its timeout cut is an answerTimeout.
func (m *SupervisorModel) Chat(ctx context.Context, taskID, alias string, timeout time.Duration, p prompts.Prompt, input any) (content, deployment string, err error) {
	a, err := m.chat(ctx, taskID, alias, timeout, p, input)
	return a.Content, a.Deployment, err
}

// chat is Chat with the alias that answered and whether a rung at low
// thinking depth did, which a gate records as its model.
func (m *SupervisorModel) chat(ctx context.Context, taskID, alias string, timeout time.Duration, p prompts.Prompt, input any) (answered, error) {
	tool, ok := p.Answer()
	if !ok {
		return answered{}, NoAnswerType(p)
	}
	return m.answer(ctx, taskID, alias, timeout, p, tool, p.AnswerType(), input)
}

// call is one call of Chat asking limit output tokens, low at low
// thinking depth, more after the input, cut after timeout.
func (m *SupervisorModel) call(ctx context.Context, taskID, alias, purpose string, timeout time.Duration, system string, user []byte, limit int, low bool, answer prompts.Tool, more ...map[string]any) (completion, string, error) {
	payload, err := chatPayload(alias, system, user, limit, low, answer, more...)
	if err != nil {
		return completion{}, "", err
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	c, deployment, err := postChat(callCtx, m.HTTP, m.GatewayURL, m.Token, taskID, purpose, payload)
	if err != nil && ctx.Err() == nil && callCtx.Err() == context.DeadlineExceeded {
		return completion{}, "", answerTimeout(timeout)
	}
	return c, deployment, err
}

// CheckinGateway is the production checkinChat: the gateway's chat
// completions under Purpose, checkin where it names none, streamed at the
// request's Tokens as the project agent's calls are, so a call its caller
// cuts stops at the provider and is booked at what it spent. The answer's
// first tool call is read beside its text, or of an answer cut at its
// limit the limit alone. The cost is the one the gateway books, the
// stream's usage chunk.
type CheckinGateway struct {
	URL, Token, Purpose string
	HTTP                *http.Client
}

func (g *CheckinGateway) Call(ctx context.Context, taskID, alias string, in CheckinRequest) (CheckinResponse, error) {
	body := map[string]any{
		"model":      alias,
		"messages":   []map[string]string{{"role": "system", "content": in.System}, {"role": "user", "content": in.Input}},
		"stream":     true,
		"max_tokens": in.Tokens,
	}
	if len(in.Tools) > 0 {
		body["tools"] = in.Tools
	}
	if in.ToolChoice != nil {
		body["tool_choice"] = in.ToolChoice
	}
	if in.Low {
		body["reasoning_effort"] = thinkingLow
	}
	m := OperatorModel{GatewayURL: g.URL, Token: g.Token, HTTP: g.HTTP}
	out, err := m.callRaw(ctx, cmp.Or(g.Purpose, policy.PurposeCheckin), taskID, "", callTime(in.Tokens), body, func(string) {}, nil)
	if err != nil {
		return CheckinResponse{}, err
	}
	if out.Cut {
		return CheckinResponse{UsageEUR: out.CostEUR, Cut: cmp.Or(out.Limit, in.Tokens), Thinking: out.Thinking}, nil
	}
	resp := CheckinResponse{Text: out.Content, UsageEUR: out.CostEUR}
	if len(out.ToolCalls) > 0 {
		resp.ToolName = out.ToolCalls[0].Name
		if args := out.ToolCalls[0].Arguments; args != "" {
			if err := json.Unmarshal([]byte(args), &resp.ToolArgs); err != nil {
				if resp.ToolName != CheckinAnswerTool {
					resp.ToolErr, resp.ToolRaw = err.Error(), args
					return resp, nil
				}
				// a malformed answer reaches the parser as text, so it gets
				// its repair round and then fails the check-in
				// (checkin_unreadable)
				resp.ToolName, resp.ToolArgs, resp.Text = "", nil, args
			}
		}
	}
	return resp, nil
}
