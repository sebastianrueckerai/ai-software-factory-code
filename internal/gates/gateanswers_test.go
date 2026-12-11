package gates_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// g7Prompt is step's prompt built from the fixture it registers.
func g7Prompt(t *testing.T, step string) prompts.Prompt {
	t.Helper()
	for _, reg := range prompts.Registered() {
		if reg.Step == step {
			p, err := prompts.Build(step, reg.Fixture)
			if err != nil {
				t.Fatal(err)
			}
			return p
		}
	}
	t.Fatalf("step %s is not registered", step)
	var none prompts.Prompt
	return none
}

// g7Model is the rig's model over its gateway, recording its rungs on the card's timeline.
func g7Model(r *rig) *factoryd.SupervisorModel {
	m := r.gateway.supervisor()
	m.Timeline = &factoryd.Timeline{Objects: r.objects}
	return m
}

// g7CardEdit asks the card editor on alias for a card with one choice.
func g7CardEdit(t *testing.T, r *rig, alias string) (factoryd.CardEditAnswer, error) {
	t.Helper()
	out, _, err := factoryd.ChatAnswer[factoryd.CardEditAnswer](t.Context(), g7Model(r), r.task, alias, time.Minute, g7Prompt(t, "card-editor"),
		map[string]any{"choices": []map[string]any{{"label": "Try again"}}})
	return out, err
}

// g7Screen asks the answer screener on alias.
func g7Screen(t *testing.T, r *rig, alias string) (factoryd.ScreenedAnswer, error) {
	t.Helper()
	out, _, err := factoryd.ChatAnswer[factoryd.ScreenedAnswer](t.Context(), g7Model(r), r.task, alias, time.Minute, g7Prompt(t, "answer-screener"),
		map[string]any{"answer": "the log says X"})
	return out, err
}

// g7Models are the aliases the gateway was asked, call by call.
func g7Models(r *rig) []string {
	var out []string
	for _, c := range r.gateway.asked() {
		out = append(out, c.model)
	}
	return out
}

// g7Messages are the messages of recorded call i.
func g7Messages(r *rig, i int) []map[string]any {
	var out []map[string]any
	for _, m := range r.gateway.asked()[i].body["messages"].([]any) {
		out = append(out, m.(map[string]any))
	}
	return out
}

// g7Refusal is the last message of recorded call i: the refusal a rung answers.
func g7Refusal(r *rig, i int) string {
	msgs := g7Messages(r, i)
	s, _ := msgs[len(msgs)-1]["content"].(string)
	return s
}

// g7Rungs are the answer_rung steps of the card's timeline.
func g7Rungs(r *rig) []map[string]any {
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(r.timeline()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["step"] == factoryd.StepAnswerRung {
			out = append(out, m)
		}
	}
	return out
}

// g7Headline is a card edit whose headline is s.
func g7Headline(s string) string {
	return fmt.Sprintf(`{"headline":%q,"summary":"The card was to count the skipped rows.","effects":["A new session tries the fix."]}`, s)
}

const g7Fixed = "The counter still skips rows."

// g7Long is "word " 22 times, 110 runes, then "abcd efgh ijklmnopqr": 130 runes, past the
// headline's slack of 121.
var g7Long = strings.Repeat("word ", 22) + "abcd efgh ijklmnopqr"

func TestATypedCallForcesItsAnswerToolAndSendsTheInputAlone(t *testing.T) {
	r := newRig(t, nil)
	r.gateway.answer(`{"name":"Fix counter"}`)
	got, by, err := factoryd.ChatAnswer[factoryd.NameAnswer](t.Context(), g7Model(r), r.task, "small", time.Minute, g7Prompt(t, "plan-namer"), map[string]any{"title": "Count rows"})
	if err != nil || got.Name != "Fix counter" || by.Model != "small" {
		t.Fatalf("answer = %+v from %+v, %v; want Fix counter from small", got, by, err)
	}
	req := r.gateway.asked()[0].body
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
	if user := g7Messages(r, 0)[1]; user["content"] != `{"title":"Count rows"}` {
		t.Errorf("the user message = %q, want the input JSON alone", user["content"])
	}
}

func TestRepeatedMissesClimbTheModelsToPremium(t *testing.T) {
	r := newRig(t, nil)
	miss := g7Headline(strings.Repeat("a", 130))
	r.gateway.answer(miss, miss, miss, g7Headline(g7Fixed))
	got, err := g7CardEdit(t, r, "small")
	if err != nil || got.Headline != g7Fixed || !slices.Equal(g7Models(r), []string{"small", "small", "big", "premium"}) {
		t.Fatalf("answer = %+v, %v on %v; want premium's headline after small, small and big", got, err, g7Models(r))
	}
	var rungs []any
	for _, s := range g7Rungs(r) {
		rungs = append(rungs, []any{s["rung"], s["model"]})
	}
	if want := []any{[]any{1.0, "small"}, []any{2.0, "big"}, []any{3.0, "premium"}}; !reflect.DeepEqual(rungs, want) {
		t.Fatalf("rungs = %v, want %v", rungs, want)
	}
}

func TestASecondFailureOfTheRetryIsTheCallsError(t *testing.T) {
	r := newRig(t, nil)
	r.gateway.reply(reply{args: g7Headline("")}, reply{status: http.StatusServiceUnavailable}, reply{status: http.StatusServiceUnavailable})
	_, err := g7CardEdit(t, r, "small")
	if err == nil || strings.Contains(err.Error(), "no answer of its shape") || len(r.gateway.asked()) != 3 {
		t.Fatalf("err = %v after %d calls, want the retry's failed call after 3", err, len(r.gateway.asked()))
	}
}

func TestAnAnswerInProseGoesToRungOneAsTheModelsText(t *testing.T) {
	r := newRig(t, nil)
	r.gateway.reply(reply{content: "clear, nothing to flag"}, reply{args: `{"clear":true}`})
	if _, err := g7Screen(t, r, "big"); err != nil || len(r.gateway.asked()) != 2 {
		t.Fatalf("answer %v after %d calls, want the retry's", err, len(r.gateway.asked()))
	}
	msgs := g7Messages(r, 1)
	if len(msgs) != 4 || msgs[2]["role"] != "assistant" || msgs[2]["content"] != "clear, nothing to flag" || msgs[3]["role"] != "user" ||
		!strings.Contains(g7Refusal(r, 1), "\nanswered in text, not through the answer tool") {
		t.Fatalf("rung 1's messages = %v, want the text and the refusal", msgs)
	}
}

func TestAReplyCutAtTheOutputLimitRetriesWithThinkingOffAndTheInputAlone(t *testing.T) {
	r := newRig(t, nil)
	r.gateway.reply(reply{finish: "length"}, reply{args: `{"clear":true}`})
	if _, err := g7Screen(t, r, "big"); err != nil || len(r.gateway.asked()) != 2 {
		t.Fatalf("answer %v after %d calls, want the retry's", err, len(r.gateway.asked()))
	}
	first, second := r.gateway.asked()[0].body, r.gateway.asked()[1].body
	if first["reasoning_effort"] != nil || second["reasoning_effort"] != "low" || !reflect.DeepEqual(g7Messages(r, 1), g7Messages(r, 0)) {
		t.Fatalf("reasoning_effort %v then %v, messages %v; want thinking off on rung 1 with rung 0's messages",
			first["reasoning_effort"], second["reasoning_effort"], g7Messages(r, 1))
	}
}

func TestAnAnswerInsideItsSlackPassesTheDoorsWhole(t *testing.T) {
	r := newRig(t, nil)
	summary := strings.Repeat("s", 550)
	var texts []string
	for i := range 11 {
		texts = append(texts, fmt.Sprintf("f%02d.go: %s", i, strings.Repeat("x", 1092)))
	}
	review, _ := json.Marshal(map[string]any{"verdict": "concerns", "summary": summary, "findings": texts, "strict_improvement": false})
	r.fj.AddStatus(repoFull, r.head, "pr / check", "success")
	r.gateway.answer(string(review))
	rv, err := run[factoryd.Review](t, r, factoryd.ActivityModelReview, r.task, r.pull(), r.head, factoryd.GateResults{}, []factoryd.Review(nil), 0)
	if err != nil || rv.Summary != summary || !slices.Equal(rv.Findings, texts) || len(r.gateway.asked()) != 1 {
		t.Fatalf("review of %d calls = %d-byte summary and %d findings, %v; want the answer whole", len(r.gateway.asked()), len(rv.Summary), len(rv.Findings), err)
	}
}

func TestAStepNoRungFixesAsksAHuman(t *testing.T) {
	r := newRig(t, nil)
	r.gateway.answer(`{"clear":"maybe"}`, `{"clear":"maybe"}`, `{"clear":"maybe"}`)
	res, err := run[factoryd.ScreenResult](t, r, factoryd.ActivityScreenAnswer, r.task, "the log says X", "What does the log say?", int64(7))
	want := "step answer-screener on card t1: no answer of its shape after 3 calls, the last on premium: clear: not true or false"
	if err != nil || res.Verdict != factoryd.ScreenSuspect || len(res.Reasons) != 1 || !strings.HasSuffix(res.Reasons[0], want) || !slices.Equal(g7Models(r), []string{"big", "big", "premium"}) {
		t.Fatalf("result = %+v, %v on %v, want suspect for ...%q after big, big, premium", res, err, g7Models(r), want)
	}
	var kind string
	if err := queryRow(t, r.pg.DB(), `SELECT kind FROM alerts ORDER BY id DESC LIMIT 1`).Scan(&kind); err != nil || kind != string(factoryd.AlertScreening) {
		t.Fatalf("alert kind %q, %v; want the screening alert a human answers", kind, err)
	}
}
