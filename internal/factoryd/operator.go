package factoryd

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// OperatorModel is the project agent's model (architecture 5.7): one
// streamed, tool-calling completion through the gateway on the account of
// a project's chat task, purpose operator.
type OperatorModel struct {
	GatewayURL string
	Token      string       // the gateway-factoryd token
	HTTP       *http.Client // nil = http.DefaultClient
}

// OperatorTimeout bounds one call, its stream included.
var OperatorTimeout = worker.AnswerTime(OperatorTokens)

// OperatorTokens is the max_tokens of the project agent's calls in a turn
// with no time bound and the most of any (CallTokens), which the gateway
// may clamp further to the task's headroom.
const (
	OperatorTokens = 16384
	// turnCalls is how many calls at their limit a bounded turn holds:
	// two whole calls and the call that ends it.
	turnCalls = 3
	// minCallTokens keeps a call usable in a turn too short for turnCalls:
	// the mean call of a case turn wrote about 2100 tokens.
	minCallTokens = 2048
	// windowTimeout bounds the window ask alone: a metadata GET, not a
	// model call, so it waits none of OperatorTimeout's room.
	windowTimeout = 10 * time.Second
)

// OperatorMessage is one message of the conversation, in the OpenAI chat
// form: an assistant's may carry tool calls, a tool message answers the
// call ToolCallID.
type OperatorMessage struct {
	Role       string         `json:"role"`
	Content    string         `json:"content"`
	ToolCalls  []OperatorCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
	// Cut says an answer stopped at its max_tokens (finish_reason
	// length), and Limit is the output limit the gateway gave the call
	// (gateway.HeaderOutputLimit, 0 when unnamed); a request never
	// carries them.
	Cut   bool `json:"-"`
	Limit int  `json:"-"`
	// Thinking is the reasoning tokens of the call, the usage chunk's
	// reasoning_tokens, 0 when the stream carried none.
	Thinking int `json:"-"`
	// CostEUR is the call's own cost, the usage.cost of the stream's final
	// chunk, 0 when the stream carried none; a request never carries it.
	CostEUR float64 `json:"-"`
}

// OperatorCall is one tool call of an answer; Arguments is its JSON text.
type OperatorCall struct {
	ID, Name, Arguments string
}

func (c OperatorCall) MarshalJSON() ([]byte, error) {
	return json.Marshal(map[string]any{"id": c.ID, "type": "function",
		"function": map[string]string{"name": c.Name, "arguments": c.Arguments}})
}

// StatusError is the gateway's answer with a status outside 200: Code its
// HTTP status, Body the answer's first bytes. A caller tells a model's
// refusal, which a retry cannot change, from a gateway or provider it
// could not reach.
type StatusError struct {
	Code int
	Body string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("status %d: %s", e.Code, e.Body)
}

// Stream is one call of alias on task taskID's account with messages and
// tools, of at most tokens output tokens (CallTokens) and cut after
// callTime(tokens): each piece of the answer's text goes
// to text as it arrives, each piece of its reasoning to think, and the
// answer comes back with its tool calls in their index order. The
// reasoning is never part of the answer. A gateway refusal is a
// *policy.Refusal in the chain; any other status, an unreadable chunk or
// a stream that ends before its [DONE] is an error.
// The call names the chat thread it serves, which its audit row keeps.
// low asks low thinking depth, as a call after one cut at its output
// limit or its timeout does: big's thinking counts toward the limit.
func (m *OperatorModel) Stream(ctx context.Context, taskID, alias, thread string, tokens int, messages []OperatorMessage, tools []OperatorTool, low bool, text, think func(string)) (OperatorMessage, error) {
	return m.call(ctx, policy.PurposeOperator, taskID, thread, callTime(tokens), operatorBody(alias, tokens, messages, tools, low), text, think)
}

// StreamTool is Stream whose answer must call one of tools (tool_choice
// required).
func (m *OperatorModel) StreamTool(ctx context.Context, taskID, alias, thread string, tokens int, messages []OperatorMessage, tools []OperatorTool, low bool, text, think func(string)) (OperatorMessage, error) {
	body := operatorBody(alias, tokens, messages, tools, low)
	body["tool_choice"] = "required"
	return m.call(ctx, policy.PurposeOperator, taskID, thread, callTime(tokens), body, text, think)
}

// CallTokens is the max_tokens of a call in a turn bounded to bound, 0
// for a turn with no bound: OperatorTokens, or less, so that a call at its
// limit takes at most 1/turnCalls of the turn, and never under
// minCallTokens.
func CallTokens(bound time.Duration) int {
	if bound <= 0 {
		return OperatorTokens
	}
	return min(OperatorTokens, max(minCallTokens, worker.AnswerTokens(bound/turnCalls)))
}

// callTime is the timeout of a call of tokens output tokens, at most
// OperatorTimeout.
func callTime(tokens int) time.Duration {
	return min(OperatorTimeout, worker.AnswerTime(tokens))
}

// CutByTimeout says err is a call its own timeout cut while the model
// streamed its answer: it thought past its time.
func CutByTimeout(err error) bool {
	var late answerTimeout
	return errors.As(err, &late)
}

// operatorBody is the body of a project agent's call: low sets
// reasoning_effort low.
func operatorBody(alias string, tokens int, messages []OperatorMessage, tools []OperatorTool, low bool) map[string]any {
	body := map[string]any{"model": alias, "messages": messages, "stream": true, "max_tokens": tokens}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	if low {
		body["reasoning_effort"] = thinkingLow
	}
	return body
}

// Window is the alias's served context window from the gateway's
// /model/info poll, asked on task taskID's account with the operator
// purpose; an alias the gateway cannot price is an error, and the caller
// decides how it runs without a window.
func (m *OperatorModel) Window(ctx context.Context, taskID, alias string) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, windowTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.GatewayURL+"/v1/window/"+url.PathEscape(alias), nil) // #nosec G704 -- the host is the configured GatewayURL and the alias a policy class
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+m.Token)
	req.Header.Set(gateway.HeaderFactoryTask, taskID)
	req.Header.Set(gateway.HeaderFactoryPurpose, policy.PurposeOperator)
	client := m.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(req) // #nosec G704 -- the request built above, to GatewayURL
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if res.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("window %s: status %d: %s", alias, res.StatusCode, textutil.Truncate(string(bytes.TrimSpace(body)), 300))
	}
	var served struct {
		Window int `json:"window"`
	}
	if err := json.Unmarshal(body, &served); err != nil {
		return 0, err
	}
	return served.Window, nil
}

// compactTokens bounds a compaction's or a digest's answer, the small
// class's thinking included: at its lowest depth it still thinks on a hard
// ask, up to 2,350 tokens measured, before it writes the summary.
const compactTokens = 8192

// ErrAnsweredNothing is a digest whose answer holds no text.
var ErrAnsweredNothing = errors.New("the small model answered nothing")

// Compact is one compaction call of chat thread thread on chat task
// taskID's account: the cheap alias summarises messages, its answer the
// summary text.
func (m *OperatorModel) Compact(ctx context.Context, taskID, thread string, messages []OperatorMessage) (string, error) {
	answer, err := m.stream(ctx, policy.PurposeCompact, compactTokens, taskID, policy.Small, thread, messages, nil, func(string) {}, nil)
	return answer.Content, err
}

// Digest is one summary call of text under ask on task taskID's account,
// a chat's asked read or a session's digest tool: the cheap alias reads
// the ask and the content as one user message, its answer the summary
// text, bounded like a compaction's.
func (m *OperatorModel) Digest(ctx context.Context, taskID, thread, ask, text string) (string, error) {
	answer, err := m.stream(ctx, policy.PurposeDigest, compactTokens, taskID, policy.Small, thread,
		[]OperatorMessage{{Role: "user", Content: DigestMessage(ask, text)}}, nil, func(string) {}, nil)
	if err == nil && strings.TrimSpace(answer.Content) == "" {
		err = ErrAnsweredNothing
	}
	return answer.Content, err
}

// DigestMessage is a digest call's one message: the ask over the content.
func DigestMessage(ask, text string) string { return ask + "\n\n" + text }

// researchTokens bounds a research loop's answer: the report's cut.
const researchTokens = 2048

// Research is one call of the chat's research loop on chat task taskID's
// account: the mid tier reads messages with the loop's read tools, its
// answer a step's tool calls or the report.
func (m *OperatorModel) Research(ctx context.Context, taskID, thread string, messages []OperatorMessage, tools []OperatorTool) (OperatorMessage, error) {
	return m.stream(ctx, policy.PurposeResearch, researchTokens, taskID, policy.Big, thread, messages, tools, func(string) {}, nil)
}

// VisionAsk is a look's ask when its caller gives none.
const VisionAsk = "Describe this image."

// Vision is one look at image, ask's answer by the vision alias on chat
// task taskID's account, purpose vision; an empty ask asks what the
// image shows. A gateway refusal is a *policy.Refusal in the chain, as
// Stream's.
func (m *OperatorModel) Vision(ctx context.Context, taskID, alias, thread, ask string, image []byte, contentType string) (string, error) {
	parts := []map[string]any{{"type": "text", "text": cmp.Or(ask, VisionAsk)},
		{"type": "image_url", "image_url": map[string]any{"url": "data:" + contentType + ";base64," + base64.StdEncoding.EncodeToString(image)}}}
	answer, err := m.call(ctx, policy.PurposeVision, taskID, thread, OperatorTimeout, map[string]any{
		"model": alias, "stream": true, "max_tokens": OperatorTokens,
		"messages": []map[string]any{{"role": "user", "content": parts}}}, func(string) {}, nil)
	return answer.Content, err
}

// titleTokens bounds a thread naming call's answer (roadmap 304): a
// title is a few words.
const titleTokens = 200

// TitlePrompt is the naming call's system prompt (roadmap 304): the
// answer must work as a thread title in the switcher.
const TitlePrompt = "Answer with the title alone: a few words, a name, not a sentence, in the message's language."

// Title is one naming call of chat thread thread on chat task taskID's
// account (roadmap 304): the cheap alias reads the thread's first
// message's head, its answer is the title before the console cleans it.
func (m *OperatorModel) Title(ctx context.Context, taskID, thread, first string) (string, error) {
	system, err := prompts.Build("title", TitlePrompt)
	if err != nil {
		return "", err
	}
	answer, err := m.stream(ctx, policy.PurposeTitle, titleTokens, taskID, policy.Small, thread,
		[]OperatorMessage{SystemMessage(system), {Role: "user", Content: first}}, nil, func(string) {}, nil)
	return answer.Content, err
}

// SystemMessage is the one way a chat call gets a system message: the
// text of a prompt its step's profile built.
func SystemMessage(p prompts.Prompt) OperatorMessage {
	return OperatorMessage{Role: "system", Content: p.Text()}
}

// stream is Stream for purpose with an answer of at most maxTokens; no
// tools sends none, no thread names none.
func (m *OperatorModel) stream(ctx context.Context, purpose string, maxTokens int, taskID, alias, thread string, messages []OperatorMessage, tools []OperatorTool, text, think func(string)) (OperatorMessage, error) {
	body := map[string]any{"model": alias, "messages": messages, "stream": true, "max_tokens": maxTokens}
	if len(tools) > 0 {
		body["tools"] = tools
	}
	return m.call(ctx, purpose, taskID, thread, OperatorTimeout, body, text, think)
}

// call posts body to the gateway's chat door under purpose on task
// taskID's account and reads its one streamed answer, cut after timeout.
func (m *OperatorModel) call(ctx context.Context, purpose, taskID, thread string, timeout time.Duration, body map[string]any, text, think func(string)) (OperatorMessage, error) {
	answer, err := m.callRaw(ctx, purpose, taskID, thread, timeout, body, text, think)
	if sink, ok := ctx.Value(costSinkKey{}).(*CostSink); ok {
		// the cost the gateway books: a missing, negative or non-finite one
		// adds 0 (the gateway books the hold, which no response states)
		if cost := policy.KnownCost(&answer.CostEUR); cost != nil {
			sink.add(*cost)
		}
	}
	return answer, err
}

// CostSink adds up the cost of every model call made under the context it
// came with (WithCostSink): a turn's own calls, whichever method made them.
// Only a known cost counts (policy.KnownCost); a call that states none, or
// that a cancel or a timeout cut before its usage chunk, adds 0.
type CostSink struct {
	mu  sync.Mutex
	eur float64
}

type costSinkKey struct{}

// WithCostSink is ctx with a new sink that every call of an OperatorModel
// under it adds its usage.cost to.
func WithCostSink(ctx context.Context) (context.Context, *CostSink) {
	s := &CostSink{}
	return context.WithValue(ctx, costSinkKey{}, s), s
}

func (s *CostSink) add(eur float64) {
	s.mu.Lock()
	s.eur += eur
	s.mu.Unlock()
}

// Total is the cost added so far.
func (s *CostSink) Total() float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.eur
}

// callRaw is call without the cost sink. A call its timeout cuts after
// its stream carried reasoning or words is an answerTimeout, the model
// thinking past its time; one cut with nothing streamed is a provider that
// does not answer. Its usage, which would count the tokens, comes only at
// the stream's end, so what streamed is the measure.
func (m *OperatorModel) callRaw(parent context.Context, purpose, taskID, thread string, timeout time.Duration, body map[string]any, text, think func(string)) (_ OperatorMessage, err error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return OperatorMessage{}, err
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	streamed := false
	defer func() {
		switch {
		case err == nil || parent.Err() != nil || ctx.Err() != context.DeadlineExceeded:
		case streamed:
			err = answerTimeout(timeout)
		default:
			err = fmt.Errorf("the model sent nothing within %s: %w", textutil.DurationText(timeout), err)
		}
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.GatewayURL+"/v1/chat/completions", bytes.NewReader(payload)) // #nosec G704 -- the host is the configured GatewayURL; a caller's words ride only the body
	if err != nil {
		return OperatorMessage{}, err
	}
	req.Header.Set("Authorization", "Bearer "+m.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(gateway.HeaderFactoryTask, taskID)
	req.Header.Set(gateway.HeaderFactoryPurpose, purpose)
	if thread != "" {
		req.Header.Set(gateway.HeaderFactoryThread, thread)
	}
	setCard(ctx, req)
	client := m.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(req) // #nosec G704 -- the request built above, to GatewayURL
	if err != nil {
		return OperatorMessage{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
		if err := gatewayRefused(res.Header, body); err != nil {
			return OperatorMessage{}, err
		}
		return OperatorMessage{}, &StatusError{Code: res.StatusCode, Body: textutil.Truncate(string(bytes.TrimSpace(body)), 300)}
	}
	answer := OperatorMessage{Role: "assistant"}
	answer.Limit, _ = strconv.Atoi(res.Header.Get(gateway.HeaderOutputLimit))
	calls := map[int]*OperatorCall{}
	sc := bufio.NewScanner(res.Body)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		if err := ctx.Err(); err != nil {
			return answer, err
		}
		data, ok := strings.CutPrefix(sc.Text(), "data:")
		if !ok {
			continue
		}
		if data = strings.TrimSpace(data); data == "[DONE]" {
			// the gateway books the call as its answer ends, after [DONE]:
			// read to the end, so a ledger read after the call finds it
			_, _ = io.Copy(io.Discard, res.Body)
			for _, i := range slices.Sorted(maps.Keys(calls)) {
				c := calls[i]
				c.ID = cmp.Or(c.ID, "call_"+strconv.Itoa(i))
				answer.ToolCalls = append(answer.ToolCalls, *c)
			}
			return answer, nil
		}
		var chunk struct {
			Choices []struct {
				FinishReason string `json:"finish_reason"`
				Delta        struct {
					Content   string `json:"content"`
					Reasoning string `json:"reasoning_content"`
					ToolCalls []struct {
						Index    int    `json:"index"`
						ID       string `json:"id"`
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"delta"`
			} `json:"choices"`
			Usage *struct {
				Cost    *float64 `json:"cost"`
				Details struct {
					Reasoning int `json:"reasoning_tokens"`
				} `json:"completion_tokens_details"`
			} `json:"usage"`
			Error *struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return answer, fmt.Errorf("unreadable chunk: %s", textutil.Truncate(data, 300))
		}
		if chunk.Error != nil {
			return answer, errors.New("the stream failed: " + chunk.Error.Message)
		}
		if chunk.Usage != nil && chunk.Usage.Cost != nil {
			answer.CostEUR = *chunk.Usage.Cost
		}
		if chunk.Usage != nil {
			answer.Thinking = max(answer.Thinking, chunk.Usage.Details.Reasoning)
		}
		for _, ch := range chunk.Choices {
			streamed = streamed || ch.Delta.Content != "" || ch.Delta.Reasoning != "" || len(ch.Delta.ToolCalls) > 0
			answer.Cut = answer.Cut || ch.FinishReason == "length"
			if d := ch.Delta.Content; d != "" {
				answer.Content += d
				text(d)
			}
			if d := ch.Delta.Reasoning; d != "" && think != nil {
				think(d)
			}
			for _, d := range ch.Delta.ToolCalls {
				c := calls[d.Index]
				if c == nil {
					c = &OperatorCall{}
					calls[d.Index] = c
				}
				c.ID = cmp.Or(d.ID, c.ID)
				c.Name = cmp.Or(d.Function.Name, c.Name)
				c.Arguments += d.Function.Arguments
			}
		}
	}
	if err := sc.Err(); err != nil {
		return answer, err
	}
	return answer, errors.New("the stream ended before [DONE]")
}

// webTimeout bounds one web tool call: the gateway's connector holds its
// own, shorter bound against the provider.
const webTimeout = 2 * time.Minute

// WebTools is the chat's web door client (the web plan, phase 3): one
// search's findings, one fetched page, each through the gateway on the
// chat task's account under the chat block's caps. A gateway refusal is
// a *policy.Refusal in the chain, as the operator's.
type WebTools struct {
	GatewayURL string
	Token      string       // the gateway-factoryd token
	HTTP       *http.Client // nil = http.DefaultClient
}

// Search returns the web's findings for query, at most limit pages, as
// the door answers them: titles, urls and snippets in the raw.
func (w *WebTools) Search(ctx context.Context, taskID, query string, limit int) (string, error) {
	return w.call(ctx, taskID, policy.ToolWebSearch, struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}{query, limit})
}

// Scrape returns the page at url as the door answers it: the page's text.
func (w *WebTools) Scrape(ctx context.Context, taskID, url string) (string, error) {
	return w.call(ctx, taskID, policy.ToolWebScrape, struct {
		URL string `json:"url"`
	}{url})
}

// call posts one tool call to the chat tool door on task taskID's
// account and answers its plain text.
func (w *WebTools) call(ctx context.Context, taskID, tool string, args any) (string, error) {
	payload, err := json.Marshal(args)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, webTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.GatewayURL+"/v1/tools/"+url.PathEscape(tool), bytes.NewReader(payload)) // #nosec G704 -- the host is the configured GatewayURL and the tool a policy constant
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+w.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(gateway.HeaderFactoryTask, taskID)
	client := w.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	res, err := client.Do(req) // #nosec G704 -- the request built above, to GatewayURL
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 128<<10))
	if res.StatusCode != http.StatusOK {
		if err := gatewayRefused(res.Header, body); err != nil {
			return "", err
		}
		return "", &StatusError{Code: res.StatusCode, Body: textutil.Truncate(string(bytes.TrimSpace(body)), 300)}
	}
	return string(body), nil
}
