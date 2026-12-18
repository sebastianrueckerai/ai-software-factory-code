package factoryd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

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
// completions under Purpose, checkin where it names none, unstreamed, the answer's first tool
// call read beside its text, or of an answer cut at its limit the limit
// alone. The cost is the response's own figure when the upstream echoes
// one — the ledger books the true cost.
type CheckinGateway struct {
	URL, Token, Purpose string
	HTTP                *http.Client
}

func (g *CheckinGateway) Call(ctx context.Context, taskID, alias string, in CheckinRequest) (CheckinResponse, error) {
	body := map[string]any{
		"model":    alias,
		"messages": []map[string]string{{"role": "system", "content": in.System}, {"role": "user", "content": in.Input}},
		"stream":   false,
	}
	if len(in.Tools) > 0 {
		body["tools"] = in.Tools
	}
	if in.ToolChoice != nil {
		body["tool_choice"] = in.ToolChoice
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return CheckinResponse{}, err
	}
	out, _, err := postChat(ctx, g.HTTP, g.URL, g.Token, taskID, cmp.Or(g.Purpose, policy.PurposeCheckin), payload)
	if err != nil {
		return CheckinResponse{}, err
	}
	if out.cut() {
		return CheckinResponse{UsageEUR: out.Usage.Cost, Cut: out.limit(0)}, nil
	}
	msg := out.Choices[0].Message
	resp := CheckinResponse{Text: msg.Content, UsageEUR: out.Usage.Cost}
	if len(msg.ToolCalls) > 0 {
		resp.ToolName = msg.ToolCalls[0].Function.Name
		if args := msg.ToolCalls[0].Function.Arguments; args != "" {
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
