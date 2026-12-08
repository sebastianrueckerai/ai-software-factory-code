package factoryd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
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
	Tone    string   `json:"tone,omitempty" enum:"plain,sharp"`
}

// Faults are what screenAnswer's schema cannot say: a suspect verdict
// names its reasons.
func (a screenAnswer) Faults(any) []string {
	if a.Verdict == "suspect" && len(a.Reasons) == 0 {
		return []string{"reasons: empty"}
	}
	return nil
}

var screenTool = prompts.AnswerTool(reflect.TypeFor[screenAnswer]())

// typedCall runs the typed call on the plan namer's prompt, forcing the
// screen answer, against ll.
func typedCall(t *testing.T, ll *fakeLiteLLM) (screenAnswer, answered, error) {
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
// deployment and the alias that answered.
func TestAnswerReturnsTheParsedStruct(t *testing.T) {
	ll := &fakeLiteLLM{arguments: []string{`{"verdict":"suspect","reasons":["links a lure"]}`}, deployment: "zai/glm-small"}
	got, by, err := typedCall(t, ll)
	if err != nil || !reflect.DeepEqual(got, screenAnswer{Verdict: "suspect", Reasons: []string{"links a lure"}}) || by.Deployment != "zai/glm-small" || by.Model != "small" {
		t.Fatalf("answer = %+v from %+v, %v; want suspect for links a lure from small on zai/glm-small", got, by, err)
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
			"description": "handover: the session stops and the next one starts from your note. hand_up: only a human can act."},
		"guidance": map[string]any{"type": "string", "description": "on continue, the exact instruction the agent takes next. Without it, the session runs on as it is. On replan, the parts of the cut."},
		"reason_kind": map[string]any{"type": "string", "enum": []string{"", CheckGoalConflict, CheckSpend, CheckPolicyClass, CheckAccess},
			"description": "On hand_up only. goal_conflict: the goal contradicts the plan. " +
				"spend_above_policy: the next session costs more than the card may spend. " +
				"change_needs_human_approval: the change touches a human-only path. access_factory_lacks: the factory lacks needed access."},
		"reason":   map[string]any{"type": "string", "description": "why you decided, in one sentence. A hand_up and a replan need it. A human reads it on a hand_up, the planner on a replan, and the agent on a continue after its cut request."},
		"handover": map[string]any{"type": "string", "description": "the note the next session starts from. A handover needs it."},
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

// cardEdit runs the card editor's typed call on small against ll, for a
// card with one choice.
func cardEdit(t *testing.T, ll *fakeLiteLLM, objects *fakeObjectStore) (CardEditAnswer, error) {
	t.Helper()
	out, _, err := ChatAnswer[CardEditAnswer](context.Background(), ladderModel(t, ll, objects), "t1", "small", time.Minute,
		testPrompt(t, "card-editor", cardEditFacts{}), map[string]any{"choices": []editChoice{{Label: "Try again"}}})
	return out, err
}

// screening runs a typed call of the screen answer on alias against ll.
func screening(t *testing.T, ll *fakeLiteLLM, alias string) (screenAnswer, error) {
	t.Helper()
	out, _, err := answerWith[screenAnswer](context.Background(), testSupervisorModel(ll.srv(t).URL), "t1", alias, time.Minute,
		testPrompt(t, "plan-namer", ""), screenTool, map[string]any{"answer": "the log says X"})
	return out, err
}

// The schema's faults and the type's own join one refusal: a suspect
// verdict with no reasons and a tone off its set names both, the schema's
// first.
func TestAnswerRefusalCarriesTheSchemasAndTheTypesFaults(t *testing.T) {
	ll := &fakeLiteLLM{arguments: []string{`{"verdict":"suspect","reasons":[],"tone":"loud"}`, `{"verdict":"suspect","reasons":["the link"]}`}}
	got, err := screening(t, ll, "small")
	if err != nil || !slices.Equal(got.Reasons, []string{"the link"}) {
		t.Fatalf("answer = %+v, %v; want rung 1's", got, err)
	}
	if want := "\ntone: loud is not one of plain, sharp\nreasons: empty"; !strings.HasSuffix(refusal(ll, 1), want) {
		t.Errorf("rung 1's refusal = %q, want it to end in %q", refusal(ll, 1), want)
	}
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

// headline writes an edit with headline s and a summary that fits.
func headline(s string) string {
	return fmt.Sprintf(`{"headline":%q,"summary":"The card was to count the skipped rows.","effects":["A new session tries the fix."]}`, s)
}

// The card editor's headline caps at 110, and its slack of a tenth,
// rounded down, at 121: 121 passes as it is; 122 is past it and goes to
// rung 1, the same model, with its own answer as the assistant's tool call
// and the refusal as that call's result. The retry fits, which ends the
// ladder.
func TestAnswerPastTheSlackGoesToRungOne(t *testing.T) {
	atSlack := strings.Repeat("a", 121)
	got, err := cardEdit(t, &fakeLiteLLM{arguments: []string{headline(atSlack)}}, &fakeObjectStore{})
	if err != nil || got.Headline != atSlack {
		t.Fatalf("a headline of 121 = %q, %v; want it as it is", got.Headline, err)
	}
	past, fits := headline(strings.Repeat("a", 122)), headline("The counter still skips rows.")
	ll, objects := &fakeLiteLLM{arguments: []string{past, fits}}, &fakeObjectStore{}
	got, err = cardEdit(t, ll, objects)
	if err != nil || got.Headline != "The counter still skips rows." || !slices.Equal(asked(ll), []string{"small", "small"}) {
		t.Fatalf("answer = %+v, %v on %v; want the retry's headline on small twice", got, err, asked(ll))
	}
	msgs := messages(ll, 1)
	call := msgs[2]["tool_calls"].([]any)[0].(map[string]any)
	if len(msgs) != 4 || msgs[2]["role"] != "assistant" || call["function"].(map[string]any)["arguments"] != past ||
		msgs[3]["role"] != "tool" || msgs[3]["tool_call_id"] != call["id"] || !strings.Contains(refusal(ll, 1), "\nheadline: 122 characters, at most 110") {
		t.Fatalf("rung 1's messages = %v, want the answer as the assistant's call and the refusal as its result", msgs)
	}
	steps := rungSteps(objects)
	if len(steps) != 1 || steps[0]["rung"] != 1.0 || steps[0]["model"] != "small" || steps[0]["answer"] != "card-editor" ||
		!reflect.DeepEqual(steps[0]["refusal"], []any{"headline: 122 characters, at most 110"}) {
		t.Fatalf("rung steps = %v, want rung 1 on small with its refusal", steps)
	}
}

// A step whose answers miss on rungs 1 and 2 reaches premium on rung 3:
// small, small again, big, premium.
func TestAnswerRungsClimbToPremium(t *testing.T) {
	miss := headline(strings.Repeat("a", 130))
	ll, objects := &fakeLiteLLM{arguments: []string{miss, miss, miss, headline("The counter still skips rows.")}}, &fakeObjectStore{}
	got, err := cardEdit(t, ll, objects)
	if err != nil || got.Headline != "The counter still skips rows." || !slices.Equal(asked(ll), []string{"small", "small", "big", "premium"}) {
		t.Fatalf("answer = %+v, %v on %v; want premium's headline after small, small and big", got, err, asked(ll))
	}
	var rungs []any
	for _, s := range rungSteps(objects) {
		rungs = append(rungs, []any{s["rung"], s["model"]})
	}
	if want := []any{[]any{1.0, "small"}, []any{2.0, "big"}, []any{3.0, "premium"}}; !reflect.DeepEqual(rungs, want) {
		t.Fatalf("rungs = %v, want %v", rungs, want)
	}
}

// longHeadline is "word " 22 times, 110 runes, then "abcd efgh
// ijklmnopqr": 130 runes, past the slack of 121.
var longHeadline = strings.Repeat("word ", 22) + "abcd efgh ijklmnopqr"

// Three misses on headline past rung 3 cut it at its cap at a word
// boundary: the 22 words without their last space, 109 runes.
func TestAnswerCutsALongTextAfterRungThree(t *testing.T) {
	miss := headline(longHeadline)
	ll, objects := &fakeLiteLLM{arguments: []string{miss, miss, miss, miss}}, &fakeObjectStore{}
	got, err := cardEdit(t, ll, objects)
	if want := strings.TrimSpace(strings.Repeat("word ", 22)); err != nil || got.Headline != want || len(ll.chats) != 4 {
		t.Fatalf("answer = %+v, %v after %d calls; want headline %q", got, err, len(ll.chats), want)
	}
	steps := rungSteps(objects)
	if last := steps[len(steps)-1]; len(steps) != 4 || last["rung"] != 4.0 || last["outcome"] != "cut at the cap" {
		t.Fatalf("rung steps = %v, want rung 4 cutting the text", steps)
	}
}

// A rung whose call fails keeps the answer before it a cut fixes: a
// headline of 130 runes on small, then rung 1's call and its one retry
// refused with a 503, is cut at its cap of 110, and rung 1's steps name the
// failures. A failed rung after an answer no cut fixes is the call's
// error, as a failed first call is.
func TestAnswerCutsALongTextWhenARungFails(t *testing.T) {
	miss := headline(longHeadline)
	failed := []int{0, http.StatusServiceUnavailable, http.StatusServiceUnavailable}
	ll, objects := &fakeLiteLLM{arguments: []string{miss}, statuses: failed}, &fakeObjectStore{}
	got, err := cardEdit(t, ll, objects)
	if want := strings.TrimSpace(strings.Repeat("word ", 22)); err != nil || got.Headline != want || len(ll.chats) != 3 {
		t.Fatalf("answer = %+v, %v after %d calls; want headline %q", got, err, len(ll.chats), want)
	}
	steps := rungSteps(objects)
	if len(steps) != 3 || steps[0]["rung"] != 1.0 || !strings.HasPrefix(steps[0]["outcome"].(string), "the call failed, asked once more: ") ||
		steps[1]["rung"] != 1.0 || !strings.HasPrefix(steps[1]["outcome"].(string), "the call failed: ") ||
		steps[2]["rung"] != 4.0 || steps[2]["outcome"] != "cut at the cap" {
		t.Fatalf("rung steps = %v, want rung 1's two failures and rung 4's cut", steps)
	}
	ll = &fakeLiteLLM{arguments: []string{headline("")}, statuses: failed}
	_, err = cardEdit(t, ll, &fakeObjectStore{})
	var bad *badAnswerError
	if err == nil || errors.As(err, &bad) || len(ll.chats) != 3 {
		t.Fatalf("err = %v after %d calls, want rung 1's failed call", err, len(ll.chats))
	}
}

// A call that fails without a gateway refusal is made once more on its
// rung, and the ladder goes on from there: rung 0's answer with a blank
// headline, rung 1's call refused with a 503, rung 1 again on small fits.
// The failure is a step of rung 1. A second failure is the call's error.
func TestAnswerAsksAFailedCallOnceMoreOnItsRung(t *testing.T) {
	miss, fits := headline(""), headline("The counter still skips rows.")
	ll, objects := &fakeLiteLLM{arguments: []string{miss, "", fits}, statuses: []int{0, http.StatusServiceUnavailable}}, &fakeObjectStore{}
	got, err := cardEdit(t, ll, objects)
	if err != nil || got.Headline != "The counter still skips rows." || !slices.Equal(asked(ll), []string{"small", "small", "small"}) {
		t.Fatalf("answer = %+v, %v on %v; want rung 1's retry on small", got, err, asked(ll))
	}
	if msgs := messages(ll, 2); len(msgs) != 4 || !strings.HasSuffix(refusal(ll, 2), "\nheadline: empty") {
		t.Fatalf("the retry's messages = %v, want rung 1's", msgs)
	}
	steps := rungSteps(objects)
	if len(steps) != 2 || steps[0]["rung"] != 1.0 || !strings.HasPrefix(steps[0]["outcome"].(string), "the call failed, asked once more: status 503") ||
		steps[1]["rung"] != 1.0 || steps[1]["outcome"] != nil {
		t.Fatalf("rung steps = %v, want rung 1's failure and its retry", steps)
	}
	ll = &fakeLiteLLM{arguments: []string{miss}, statuses: []int{0, http.StatusServiceUnavailable, http.StatusServiceUnavailable}}
	var bad *badAnswerError
	if _, err = cardEdit(t, ll, &fakeObjectStore{}); err == nil || errors.As(err, &bad) || len(ll.chats) != 3 {
		t.Fatalf("err = %v after %d calls, want the retry's failed call after 3", err, len(ll.chats))
	}
}

// A repair rung 0 makes to a rung's answer is that rung's: rung 1's answer
// with a key one letter off names its rename on rung 1's step.
func TestAnswerLogsARungsRepairOnItsRung(t *testing.T) {
	ll, objects := &fakeLiteLLM{arguments: []string{headline(strings.Repeat("a", 122)),
		`{"headlin":"The counter still skips rows.","summary":"The card was to count the skipped rows.","effects":["A new session tries the fix."]}`}}, &fakeObjectStore{}
	got, err := cardEdit(t, ll, objects)
	if err != nil || got.Headline != "The counter still skips rows." {
		t.Fatalf("answer = %+v, %v; want the renamed headline", got, err)
	}
	steps := rungSteps(objects)
	if len(steps) != 1 || steps[0]["rung"] != 1.0 || !reflect.DeepEqual(steps[0]["repair"], []any{"headlin renamed to headline"}) ||
		!reflect.DeepEqual(steps[0]["refusal"], []any{"headline: 122 characters, at most 110"}) {
		t.Fatalf("rung steps = %v, want rung 1 with its refusal and its repair", steps)
	}
}

// A value inside its slack passes the doors as the ladder passed it: a
// review's summary of 550 runes beside its 11 findings of 1100 stand whole.
func TestTheDoorsKeepAnAnswerInsideTheSlack(t *testing.T) {
	summary := strings.Repeat("s", 550)
	var texts []string
	for i := range 11 {
		texts = append(texts, fmt.Sprintf("f%02d.go: %s", i, strings.Repeat("x", 1092)))
	}
	review, _ := json.Marshal(map[string]any{"verdict": "concerns", "summary": summary, "findings": texts, "strict_improvement": false})
	r, _, _ := newGateRunner(t, gateTask, &gateForgejo{diff: "diff --git a/Makefile b/Makefile\n+check:\n"})
	ll := &fakeLiteLLM{arguments: []string{string(review)}}
	r.supervisor = testSupervisorModel(ll.srv(t).URL)
	val, err := execActivity(t, r, ActivityModelReview, "t1", PullRequest{Number: 9}, "c1", GateResults{})
	if rv := getInto[Review](t, val, err); rv.Summary != summary || !slices.Equal(rv.Findings, texts) || len(ll.chats) != 1 {
		t.Fatalf("review of %d calls = %d-byte summary and %d findings, want the answer whole", len(ll.chats), len(rv.Summary), len(rv.Findings))
	}
}

// Misses that no cut fixes reach a human: the answer screener on big, with
// no label model in the policy, asks
// big twice and premium once, then its suspect verdict asks a human, the
// reason naming the step, the card and the last refusal.
func TestAnswerAHumanDecidesWhatNoRungFixes(t *testing.T) {
	r, store, _ := newGateRunner(t, gateTask, &gateForgejo{})
	ll := &fakeLiteLLM{arguments: []string{`{"clear":"maybe"}`, `{"clear":"maybe"}`, `{"clear":"maybe"}`}}
	r.supervisor = testSupervisorModel(ll.srv(t).URL)
	val, err := execActivity(t, r, ActivityScreenAnswer, "t1", "the log says X", "What does the log say?", int64(7))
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

// answerRepairs is the store side of the answer repair cards: the cards
// filed, each standing while it waits, as PGStore.StandingQuestion reads
// them.
type answerRepairs struct {
	filed []Task
	// lines are the lines added to each card's ask, by card id
	lines map[string][]string
}

func (c *answerRepairs) AddAskLine(ctx context.Context, taskID, source, line string) error {
	if source != SourceAnswerRepair {
		return fmt.Errorf("an ask line from %s, want %s", source, SourceAnswerRepair)
	}
	if c.lines == nil {
		c.lines = map[string][]string{}
	}
	if !slices.Contains(c.lines[taskID], line) {
		c.lines[taskID] = append(c.lines[taskID], line)
	}
	return nil
}

func (c *answerRepairs) CreateHumanCard(ctx context.Context, t Task, ask HumanAsk) (Task, bool, error) {
	c.filed = append(c.filed, t)
	return t, true, nil
}

func (c *answerRepairs) TaskByIssue(ctx context.Context, repository string, issueNumber int64) (Task, bool, error) {
	return Task{}, false, nil
}

func (c *answerRepairs) StandingQuestion(ctx context.Context, repository, marker string) (Task, bool, error) {
	for _, t := range c.filed {
		if t.Repository == repository && slices.Contains(humanCardWaits, t.Status) && strings.Contains(t.Objective, marker) {
			return t, true, nil
		}
	}
	return Task{}, false, nil
}
