package session_test

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/fakemodel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// checkinTask seeds the card row the check-in's figures and digests read:
// a direct agent card of the rig's project, coded for by its class.
func checkinTask(t *testing.T, w *world) kernel.Task {
	t.Helper()
	return w.task(kernel.Task{ID: "t1", Kind: "agent", Status: "running", Objective: "fix the leak",
		Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct",
		RequiredCapabilities: []string{policy.ClassCoder}})
}

// checkinAnswer is one scripted answer of the check-in's conversation: its
// final answer as text, or its final answer in the answer tool's
// arguments, or one tool call. Raw answers a body of the gateway's wire
// format verbatim, header adds response headers beside it.
type checkinAnswer struct {
	text   string
	tool   string
	args   map[string]any
	raw    string
	header http.Header
	delay  time.Duration
}

func answerText(s string) checkinAnswer { return checkinAnswer{text: s} }

func answerArgs(args map[string]any) checkinAnswer {
	return checkinAnswer{tool: factoryd.CheckinAnswerTool, args: args}
}

func answerTool(name string, args map[string]any) checkinAnswer {
	return checkinAnswer{tool: name, args: args}
}

// cutAnswer answers a tool call cut at its limit: its arguments arrive
// malformed, finish_reason names the length and the header the limit.
func cutAnswer(limit string) checkinAnswer {
	h := http.Header{}
	h.Set(gateway.HeaderOutputLimit, limit)
	return checkinAnswer{raw: `{"choices":[{"message":{"content":null,"tool_calls":[{"function":{"name":"answer","arguments":"{\"decision\":\"hand"}}]},"finish_reason":"length"}],"usage":{"cost":0.01}}`, header: h}
}

// malformedAnswer answers one malformed tool call whose arguments carry
// secret and end inside the excerpt's cut.
func malformedAnswer(tool string) checkinAnswer {
	const token = "a1b2c3d4e5f6g7h8i9j0k1l2m3n4o5p6q7r8s9t0"
	return checkinAnswer{tool: tool,
		raw: `{"choices":[{"message":{"content":null,"tool_calls":[{"function":{"name":"` + tool + `","arguments":"{\"path\":\"https://user:pass@host/x ` + token + `"}}]},"finish_reason":"tool_calls"}],"usage":{"cost":0.01}}`}
}

// checkScript scripts the check-in's conversations in order and keeps what
// the gateway received: every call's opening statement, its tools and
// whether it forced one tool.
type checkScript struct {
	mu      sync.Mutex
	answers []checkinAnswer
	calls   int
	inputs  []string   // each call's last message, the statement and the conversation
	tools   [][]string // each call's tool names, in posted order
	forced  []bool     // whether the call forced one tool
	bodies  [][]byte   // each call's request body verbatim
	cards   []string   // each call's X-Factory-Card header
}

// taken is the number of calls the gateway took of the script.
func (s *checkScript) taken() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls
}

// text is the call's last message, the statement and the conversation.
func (s *checkScript) text(call int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.inputs[call]
}

// names are the call's tool names, in posted order.
func (s *checkScript) names(call int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.tools[call]...)
}

// forcedAt says whether the call forced one tool.
func (s *checkScript) forcedAt(call int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.forced[call]
}

// posted is the call's request body verbatim.
func (s *checkScript) posted(call int) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]byte(nil), s.bodies[call]...)
}

// cardOf is the call's X-Factory-Card header.
func (s *checkScript) cardOf(call int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cards[call]
}

// decisionEnum is the answer tool's decision enum as the call posted it.
func (s *checkScript) decisionEnum(t *testing.T, call int) []string {
	t.Helper()
	var body struct {
		Tools []struct {
			Function struct {
				Name       string `json:"name"`
				Parameters struct {
					Properties map[string]struct {
						Enum []string `json:"enum"`
					} `json:"properties"`
				} `json:"parameters"`
			} `json:"function"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(s.posted(call), &body); err != nil {
		t.Fatalf("the call's body is not JSON: %v", err)
	}
	for _, tool := range body.Tools {
		if tool.Function.Name == factoryd.CheckinAnswerTool {
			return tool.Function.Parameters.Properties["decision"].Enum
		}
	}
	t.Fatalf("call %d posts no answer tool:\n%s", call, s.posted(call))
	return nil
}

// answerSchema is the answer tool's schema as the call posted it.
func (s *checkScript) answerSchema(t *testing.T, call int) map[string]any {
	t.Helper()
	var body struct {
		Tools []struct {
			Function struct {
				Name       string         `json:"name"`
				Parameters map[string]any `json:"parameters"`
			} `json:"function"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(s.posted(call), &body); err != nil {
		t.Fatalf("the call's body is not JSON: %v", err)
	}
	for _, tool := range body.Tools {
		if tool.Function.Name == factoryd.CheckinAnswerTool {
			return tool.Function.Parameters
		}
	}
	t.Fatalf("call %d posts no answer tool:\n%s", call, s.posted(call))
	return nil
}

// bodyMap is the call's request body as its JSON object.
func (s *checkScript) bodyMap(t *testing.T, call int) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(s.posted(call), &body); err != nil {
		t.Fatalf("the call's body is not JSON: %v", err)
	}
	return body
}

// start installs the script as the world gateway's answers.
func (s *checkScript) start(w *world) {
	w.gw.answer = func(ww http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages   []struct{ Content string }                 `json:"messages"`
			Tools      []struct{ Function struct{ Name string } } `json:"tools"`
			ToolChoice map[string]any                             `json:"tool_choice"`
		}
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &body); err != nil {
			http.Error(ww, err.Error(), http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		s.calls++
		s.inputs = append(s.inputs, body.Messages[len(body.Messages)-1].Content)
		var names []string
		for _, tool := range body.Tools {
			names = append(names, tool.Function.Name)
		}
		s.tools = append(s.tools, names)
		s.forced = append(s.forced, body.ToolChoice != nil)
		s.cards = append(s.cards, r.Header.Get(gateway.HeaderFactoryCard))
		s.bodies = append(s.bodies, raw)
		s.mu.Unlock()
		if s.calls > len(s.answers) {
			http.Error(ww, `{"error":{"message":"no answer scripted"}}`, http.StatusInternalServerError)
			return
		}
		ans := s.answers[s.calls-1]
		if ans.delay > 0 {
			time.Sleep(ans.delay)
		}
		for k, v := range ans.header {
			ww.Header()[k] = v
		}
		ww.Header().Set("Content-Type", "application/json")
		switch {
		case ans.raw != "":
			_, _ = io.WriteString(ww, ans.raw)
		case ans.tool != "":
			fakemodel.Answer(ww, false, s.calls, ans.tool, ans.args, "")
		default:
			fakemodel.Answer(ww, false, s.calls, "", nil, ans.text)
		}
	}
}

// seedRecord puts a parent session's record the check-in's tail reads.
func seedRecord(t *testing.T, w *world, session string, lines ...string) {
	t.Helper()
	var b []byte
	for _, l := range lines {
		b = append(b, l...)
		b = append(b, '\n')
	}
	w.store.Put("sessions/t1/"+session+".jsonl", b)
}

// podEvidence answers the pod's workspace and evidence reads the way the
// worker's own checks do: a key "<name> <args>" holds the body of the
// answer, a body starting !ERR is the read's refusal.
func podEvidence(w *world, answers map[string]string) {
	w.worker.OnTool(func(name string, args map[string]any) (int, string) {
		key := name
		for _, k := range []string{"path", "pattern", "line", "ref", "query"} {
			if v, ok := args[k]; ok {
				key += fmt.Sprintf(" %v:%v", k, v)
			}
		}
		out, ok := answers[key]
		if !ok {
			return http.StatusBadRequest, fmt.Sprintf("%s %v: nothing to read", name, args)
		}
		if rest, isErr := strings.CutPrefix(out, "!ERR "); isErr {
			return http.StatusBadRequest, rest
		}
		return http.StatusOK, `{"output":` + strconv.Quote(out) + `,"cut":false}`
	})
}

// doneLine is the worker's end line of a session whose work needs no push.
func doneLine() string { return resultLine(true, "done") + "\n" }

// waitFor waits for a trip's conversation to take total scripted answers:
// short sleeps that never race the conversation's own due clock past the
// answer, for the trip's events bring it in fake time.
func waitFor(w *world, script *checkScript, total int) error {
	for i := 0; script.taken() < total; i++ {
		if i == 300000 {
			return fmt.Errorf("the conversation took %d of %d scripted answers", script.taken(), total)
		}
		time.Sleep(time.Millisecond)
	}
	return nil
}

// tripCommands is the pod log's head that trips the repetition detector:
// a file change, then count commands without one.
func tripCommands(count int) string {
	return changeLine() + commands(1, count)
}

// tripRepetition waits for the conversation the staged commands' trip opens;
// note, when not "", is the delivered guidance the keeper waits for before
// it stages the worker's end line.
func tripRepetition(w *world, script *checkScript, note, logs string) func() error {
	return func() error {
		if err := waitFor(w, script, len(script.answers)); err != nil {
			return err
		}
		if note != "" {
			if _, err := waitNote(w, note, 0); err != nil {
				return err
			}
		}
		if logs != "" {
			w.moreLog("t1", logs)
		}
		return nil
	}
}

// waitBrief waits for the session's brief push, which precedes its loop.
func waitBrief(w *world) error {
	for i := 0; i < 3000; i++ {
		if len(w.worker.Briefs()) > 0 {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return fmt.Errorf("the session's brief never reached the worker")
}

// changeLine is the worker's word that it wrote a file: it keeps the
// supervisor's quiet watch off a session the test feeds events to.
func changeLine() string {
	return envLine(harness.Event{Kind: harness.EventFileChange, Detail: map[string]any{"path": "a.go"},
		Time: time.Now()}) + "\n"
}

// waitPod waits for the session's pod to start, so a keeper may stage its
// log.
func waitPod(w *world) error {
	for i := 0; i < 3000; i++ {
		if len(w.podsOf("factory-agents-t1")) > 0 {
			return nil
		}
		time.Sleep(time.Millisecond)
	}
	return fmt.Errorf("the session's pod never started")
}
