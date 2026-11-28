package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// screenAnswer is the test's answer type, the screening verdict's shape.
type screenAnswer struct {
	Verdict string   `json:"verdict" enum:"clear,suspect"`
	Reasons []string `json:"reasons"`
}

// Faults are what screenAnswer's schema cannot say: a suspect verdict
// names its reasons.
func (a screenAnswer) Faults() []string {
	if a.Verdict == "suspect" && len(a.Reasons) == 0 {
		return []string{"reasons: empty"}
	}
	return nil
}

var screenTool = prompts.AnswerTool(reflect.TypeFor[screenAnswer]())

// typedCall runs the typed call on the plan namer's prompt, forcing the
// screen answer, against ll.
func typedCall(t *testing.T, ll *fakeLiteLLM) (screenAnswer, string, error) {
	t.Helper()
	return answerWith[screenAnswer](context.Background(), testSupervisorModel(ll.srv(t).URL), "t1", "small", time.Minute,
		testPrompt(t, "plan-namer", ""), screenTool, map[string]any{"title": "Count rows"})
}

// A call with an answer tool sends that tool and forces it: no JSON mode,
// and the user message is the input alone, without the JSON-mode lead.
func TestAnswerSendsAForcedTool(t *testing.T) {
	ll := &fakeLiteLLM{arguments: []string{`{"verdict":"clear","reasons":["no link"]}`}}
	if _, _, err := typedCall(t, ll); err != nil {
		t.Fatal(err)
	}
	req := ll.chats[0]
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
	if user := req["messages"].([]any)[1].(map[string]any); user["content"] != `{"title":"Count rows"}` {
		t.Errorf("the user message = %q, want the input JSON alone", user["content"])
	}
}

// The tool call's arguments decode into the answer type, beside the
// deployment that answered.
func TestAnswerReturnsTheParsedStruct(t *testing.T) {
	ll := &fakeLiteLLM{arguments: []string{`{"verdict":"suspect","reasons":["links a lure"]}`}, deployment: "zai/glm-small"}
	got, deployment, err := typedCall(t, ll)
	if err != nil || !reflect.DeepEqual(got, screenAnswer{Verdict: "suspect", Reasons: []string{"links a lure"}}) || deployment != "zai/glm-small" {
		t.Fatalf("answer = %+v from %q, %v; want suspect for links a lure from zai/glm-small", got, deployment, err)
	}
}

// ChatAnswer calls only a step whose profile names an answer type.
func TestChatAnswerNeedsTheStepsAnswerType(t *testing.T) {
	ll := &fakeLiteLLM{}
	_, _, err := ChatAnswer[screenAnswer](context.Background(), testSupervisorModel(ll.srv(t).URL), "t1", "small", time.Minute,
		testPrompt(t, "checkin-gate", nil), map[string]any{})
	if want := "step checkin-gate: its profile names no answer type"; err == nil || err.Error() != want || len(ll.chats) != 0 {
		t.Fatalf("ChatAnswer = %v after %d calls, want %s and no call", err, len(ll.chats), want)
	}
}

// The moments' schema comes from their answer types: the decision closed
// to the ask's decisions and the only required field, the findings a
// gate's alone; a session's whole schema is the sessionAnswer's.
func TestMomentAnswerSchemaFromTheGenerator(t *testing.T) {
	for name, ask := range map[string]*CheckInAsk{
		"session cuttable":   {Moment: CheckInSession, Replan: true, Trip: &TripReport{Detector: "repetition"}},
		"session uncut":      {Moment: CheckInSession, Trip: &TripReport{Detector: "repetition"}},
		"gate with findings": {Moment: CheckInGate, Findings: []CheckFinding{{Text: "the handler grows a second cache layer without a test", Source: "review"}}},
		"dead":               {Moment: CheckInDead},
	} {
		s := momentAnswerSchema(ask)
		props := s["properties"].(map[string]any)
		if got := props["decision"].(map[string]any)["enum"].([]string); !slices.Equal(got, askDecisions(ask)) {
			t.Errorf("%s: decision enum = %v, want %v", name, got, askDecisions(ask))
		}
		if !reflect.DeepEqual(s["required"], []string{"decision"}) || s["additionalProperties"] != false {
			t.Errorf("%s: required %v, additionalProperties %v; want decision alone and false", name, s["required"], s["additionalProperties"])
		}
		if _, ok := props["findings"]; ok != (ask.Moment == CheckInGate) {
			t.Errorf("%s: findings present %v, want %v", name, ok, ask.Moment == CheckInGate)
		}
	}
	ask := &CheckInAsk{Moment: CheckInDead}
	want := map[string]any{"type": "object", "additionalProperties": false, "required": []string{"decision"}, "properties": map[string]any{
		"decision": map[string]any{"type": "string", "enum": []string{CheckHandover, RungHandUp},
			"description": "continue: the session runs on with your guidance. handover: the session stops and the next one starts from your note. hand_up: only a human can act."},
		"guidance": map[string]any{"type": "string", "description": "the exact instruction the agent takes next"},
		"reason_kind": map[string]any{"type": "string", "enum": []string{"", CheckGoalConflict, CheckSpend, CheckPolicyClass, CheckAccess},
			"description": "why only a human can act"},
		"reason":   map[string]any{"type": "string", "description": "one sentence with the state of the work"},
		"handover": map[string]any{"type": "string", "description": "the note the next session starts from"},
	}}
	if got := momentAnswerSchema(ask); !reflect.DeepEqual(got, want) {
		t.Errorf("the dead moment's schema =\n%#v\nwant\n%#v", got, want)
	}
}

// ladderModel is a model on ll that records its rungs on a timeline of
// objects.
func ladderModel(t *testing.T, ll *fakeLiteLLM, objects *fakeObjectStore) *SupervisorModel {
	m := testSupervisorModel(ll.srv(t).URL)
	m.Timeline = &Timeline{Objects: objects}
	return m
}

// caseBrief runs the case writer's typed call on small against ll.
func caseBrief(t *testing.T, ll *fakeLiteLLM, objects *fakeObjectStore) (CaseBriefAnswer, error) {
	t.Helper()
	out, _, err := ChatAnswer[CaseBriefAnswer](context.Background(), ladderModel(t, ll, objects), "t1", "small", time.Minute,
		testPrompt(t, "case-brief-writer", caseBriefFacts{}), map[string]any{"problem": "the check-in found a fault"})
	return out, err
}

// screening runs a typed call of the screen answer on alias against ll.
func screening(t *testing.T, ll *fakeLiteLLM, alias string) (screenAnswer, error) {
	t.Helper()
	out, _, err := answerWith[screenAnswer](context.Background(), testSupervisorModel(ll.srv(t).URL), "t1", alias, time.Minute,
		testPrompt(t, "plan-namer", ""), screenTool, map[string]any{"answer": "the log says X"})
	return out, err
}

// messages are the messages of recorded call i.
func messages(ll *fakeLiteLLM, i int) []map[string]any {
	var out []map[string]any
	for _, m := range ll.chats[i]["messages"].([]any) {
		out = append(out, m.(map[string]any))
	}
	return out
}

// refusal is the last message of recorded call i: the refusal a rung
// answers.
func refusal(ll *fakeLiteLLM, i int) string {
	msgs := messages(ll, i)
	s, _ := msgs[len(msgs)-1]["content"].(string)
	return s
}

// asked are the aliases the recorded calls asked.
func asked(ll *fakeLiteLLM) []string {
	var out []string
	for _, c := range ll.chats {
		out = append(out, c["model"].(string))
	}
	return out
}

// rungSteps are the answer_rung steps on t1's timeline.
func rungSteps(objects *fakeObjectStore) []map[string]any {
	b, _ := objects.Get(context.Background(), "sessions/t1/timeline.jsonl")
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["step"] == StepAnswerRung {
			out = append(out, m)
		}
	}
	return out
}

// left writes a left line of n runes after a happened line that fits.
func left(s string) string {
	return fmt.Sprintf(`{"happened":"The check-in found a fault.","left":%q}`, s)
}

// The case writer's left caps at 87: 93 is within a tenth over (95.7) and
// passes as it is; 98 is past it and goes to rung 1, the same model, with
// its own answer as the assistant's tool call and the refusal as that
// call's result. The retry fits, which ends the ladder.
func TestAnswerPastTheSlackGoesToRungOne(t *testing.T) {
	ninetyThree := strings.Repeat("a", 93)
	got, err := caseBrief(t, &fakeLiteLLM{arguments: []string{left(ninetyThree)}}, &fakeObjectStore{})
	if err != nil || got.Left != ninetyThree {
		t.Fatalf("a left of 93 = %q, %v; want it as it is", got.Left, err)
	}
	ninetyEight, fits := left(strings.Repeat("a", 98)), left("The fix waits for its review.")
	ll, objects := &fakeLiteLLM{arguments: []string{ninetyEight, fits}}, &fakeObjectStore{}
	got, err = caseBrief(t, ll, objects)
	if err != nil || got.Left != "The fix waits for its review." || !slices.Equal(asked(ll), []string{"small", "small"}) {
		t.Fatalf("answer = %+v, %v on %v; want the retry's left on small twice", got, err, asked(ll))
	}
	msgs := messages(ll, 1)
	call := msgs[2]["tool_calls"].([]any)[0].(map[string]any)
	if len(msgs) != 4 || msgs[2]["role"] != "assistant" || call["function"].(map[string]any)["arguments"] != ninetyEight ||
		msgs[3]["role"] != "tool" || msgs[3]["tool_call_id"] != call["id"] || !strings.Contains(refusal(ll, 1), "\nleft: 98 characters, at most 87") {
		t.Fatalf("rung 1's messages = %v, want the answer as the assistant's call and the refusal as its result", msgs)
	}
	steps := rungSteps(objects)
	if len(steps) != 1 || steps[0]["rung"] != 1.0 || steps[0]["model"] != "small" || steps[0]["answer"] != "case-brief-writer" ||
		!reflect.DeepEqual(steps[0]["refusal"], []any{"left: 98 characters, at most 87"}) {
		t.Fatalf("rung steps = %v, want rung 1 on small with its refusal", steps)
	}
}

// A small step whose answers miss on rungs 1 and 2 reaches premium on
// rung 3: small, small again, big, premium.
func TestAnswerRungsClimbToPremium(t *testing.T) {
	miss := left(strings.Repeat("a", 98))
	ll, objects := &fakeLiteLLM{arguments: []string{miss, miss, miss, left("The fix waits for its review.")}}, &fakeObjectStore{}
	got, err := caseBrief(t, ll, objects)
	if err != nil || got.Left != "The fix waits for its review." || !slices.Equal(asked(ll), []string{"small", "small", "big", "premium"}) {
		t.Fatalf("answer = %+v, %v on %v; want premium's left after small, small and big", got, err, asked(ll))
	}
	var rungs []any
	for _, s := range rungSteps(objects) {
		rungs = append(rungs, []any{s["rung"], s["model"]})
	}
	if want := []any{[]any{1.0, "small"}, []any{2.0, "big"}, []any{3.0, "premium"}}; !reflect.DeepEqual(rungs, want) {
		t.Fatalf("rungs = %v, want %v", rungs, want)
	}
}

// Three misses on left past rung 3 cut it at its cap at a word boundary:
// 17 words of 4 letters and "ab" make 87 characters, and a space follows.
func TestAnswerCutsALongTextAfterRungThree(t *testing.T) {
	long := strings.Repeat("word ", 17) + "ab cdefgh ijk"
	miss := left(long)
	ll, objects := &fakeLiteLLM{arguments: []string{miss, miss, miss, miss}}, &fakeObjectStore{}
	got, err := caseBrief(t, ll, objects)
	if want := strings.Repeat("word ", 17) + "ab"; err != nil || got.Left != want || len(ll.chats) != 4 {
		t.Fatalf("answer = %+v, %v after %d calls; want left %q", got, err, len(ll.chats), want)
	}
	steps := rungSteps(objects)
	if last := steps[len(steps)-1]; len(steps) != 4 || last["rung"] != 4.0 || last["outcome"] != "cut at the cap" {
		t.Fatalf("rung steps = %v, want rung 4 cutting the text", steps)
	}
}

// Misses that no cut fixes reach a human: the answer screener on big, with
// no label model in the policy, asks big twice and premium once, then its
// suspect verdict asks a human, the reason naming the step, the card and
// the last refusal.
func TestAnswerAHumanDecidesWhatNoRungFixes(t *testing.T) {
	r, store, _ := newGateRunner(t, gateTask, &gateForgejo{})
	ll := &fakeLiteLLM{arguments: []string{`{"clear":"maybe"}`, `{"clear":"maybe"}`, `{"clear":"maybe"}`}}
	r.supervisor = testSupervisorModel(ll.srv(t).URL)
	val, err := execActivity(t, r, ActivityScreenAnswer, "t1", "the log says X", int64(7))
	res := getInto[ScreenResult](t, val, err)
	want := screeningNoVerdict + "step answer-screener on card t1: no answer of its shape after 3 calls, the last on premium: clear: not true or false"
	if res.Verdict != ScreenSuspect || !slices.Equal(res.Reasons, []string{want}) || !slices.Equal(asked(ll), []string{"big", "big", "premium"}) {
		t.Fatalf("result = %+v on %v, want suspect for %q after big, big, premium", res, asked(ll), want)
	}
	if a := store.alertRows(); len(a) != 1 || a[0].Kind != AlertScreening || !reflect.DeepEqual(a[0].Detail["reasons"], []string{want}) {
		t.Fatalf("alerts = %+v, want the screening alert a human answers", a)
	}
}

// A step on premium asks premium once more, then a human.
func TestAnswerOnPremiumRetriesOnce(t *testing.T) {
	ll := &fakeLiteLLM{content: `{"verdict":"maybe","reasons":["x"]}`}
	_, err := screening(t, ll, "premium")
	var bad *badAnswerError
	if !errors.As(err, &bad) || !slices.Equal(asked(ll), []string{"premium", "premium"}) {
		t.Fatalf("answer = %v on %v, want no answer after premium twice", err, asked(ll))
	}
}

// reasones, one letter from the one missing key reasons, is renamed
// without a call; reasns, one letter from two missing keys, goes to rung
// 1 as an unknown field.
func TestAnswerRenamesAKeyOneLetterOff(t *testing.T) {
	ll := &fakeLiteLLM{arguments: []string{`{"verdict":"clear","reasones":["no link"]}`}}
	got, err := screening(t, ll, "big")
	if err != nil || !slices.Equal(got.Reasons, []string{"no link"}) || len(ll.chats) != 1 {
		t.Fatalf("answer = %+v, %v after %d calls; want reasons renamed and one call", got, err, len(ll.chats))
	}
	type twin struct {
		Reasons []string `json:"reasons"`
		Reasins []string `json:"reasins"`
	}
	ll = &fakeLiteLLM{arguments: []string{`{"reasns":["x"]}`, `{"reasons":["x"],"reasins":["y"]}`}}
	_, _, err = answerWith[twin](context.Background(), testSupervisorModel(ll.srv(t).URL), "t1", "small", time.Minute,
		testPrompt(t, "plan-namer", ""), prompts.AnswerTool(reflect.TypeFor[twin]()), map[string]any{})
	if err != nil || len(ll.chats) != 2 || !strings.Contains(refusal(ll, 1), "\nunknown field \"reasns\"") {
		t.Fatalf("answer %v after %d calls, refusal %q; want rung 1 naming reasns", err, len(ll.chats), refusal(ll, 1))
	}
}

// A prose answer goes to rung 1 as the assistant's text with the refusal
// as the next user message; a prose answer that holds the tool's JSON,
// fenced or bare, is taken without a call.
func TestAnswerInProseGoesToRungOne(t *testing.T) {
	ll := &fakeLiteLLM{contents: []string{"clear, nothing to flag", `{"verdict":"clear","reasons":["no link"]}`}}
	if _, err := screening(t, ll, "big"); err != nil || len(ll.chats) != 2 {
		t.Fatalf("answer %v after %d calls, want the retry's", err, len(ll.chats))
	}
	msgs := messages(ll, 1)
	if len(msgs) != 4 || msgs[2]["role"] != "assistant" || msgs[2]["content"] != "clear, nothing to flag" || msgs[3]["role"] != "user" ||
		!strings.Contains(refusal(ll, 1), "\nanswered in text, not through the answer tool") {
		t.Fatalf("rung 1's messages = %v, want the text and the refusal", msgs)
	}
	for _, text := range []string{"Here it is: {\"verdict\":\"clear\",\"reasons\":[\"no link\"]} as asked.", "```json\n{\"verdict\":\"clear\",\"reasons\":[\"no link\"]}\n```"} {
		ll := &fakeLiteLLM{content: text}
		if got, err := screening(t, ll, "big"); err != nil || got.Verdict != "clear" || len(ll.chats) != 1 {
			t.Fatalf("%q: answer %+v, %v after %d calls; want its JSON", text, got, err, len(ll.chats))
		}
	}
}

// A reply cut at the output limit with no tool call goes to rung 1 with
// thinking off (reasoning_effort low), no empty assistant message before
// its refusal.
func TestAnswerCutAtTheOutputLimitRetriesWithThinkingOff(t *testing.T) {
	ll := &fakeLiteLLM{finishes: []string{"length"}, contents: []string{"", `{"verdict":"clear","reasons":["no link"]}`}}
	if _, err := screening(t, ll, "big"); err != nil || len(ll.chats) != 2 {
		t.Fatalf("answer %v after %d calls, want the retry's", err, len(ll.chats))
	}
	if ll.chats[0]["reasoning_effort"] != nil || ll.chats[1]["reasoning_effort"] != "low" || len(messages(ll, 1)) != 3 ||
		!strings.Contains(refusal(ll, 1), "\ncut at the output limit") {
		t.Fatalf("reasoning_effort %v then %v, messages %v; want thinking off on rung 1 with the cut named",
			ll.chats[0]["reasoning_effort"], ll.chats[1]["reasoning_effort"], messages(ll, 1))
	}
}

// A suspect verdict needs its reasons: an empty list is reasons: empty;
// a clear verdict needs none.
func TestAnswerEmptyReasonsOfASuspectVerdict(t *testing.T) {
	ll := &fakeLiteLLM{arguments: []string{`{"verdict":"suspect","reasons":[]}`, `{"verdict":"suspect","reasons":["asks for a token"]}`}}
	if _, err := screening(t, ll, "big"); err != nil || len(ll.chats) != 2 || !strings.Contains(refusal(ll, 1), "\nreasons: empty") {
		t.Fatalf("answer %v after %d calls; want rung 1 naming reasons: empty", err, len(ll.chats))
	}
	ll = &fakeLiteLLM{arguments: []string{`{"verdict":"clear","reasons":[]}`}}
	if _, err := screening(t, ll, "big"); err != nil || len(ll.chats) != 1 {
		t.Fatalf("a clear verdict without reasons: %v after %d calls", err, len(ll.chats))
	}
}
