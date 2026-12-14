package ladder_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// gateFacts are a gate stop's facts at its budget floor: the rung answers
// on these.
func gateFacts() factoryd.CaseFacts {
	return factoryd.CaseFacts{Kind: factoryd.CaseGateStop, Gate: "review", Attempts: 1, SessionCap: 3, SessionLeastS: 300,
		AgentTimeS: 0, AgentTimeCapS: 3600, BudgetEUR: 5, SpentEUR: 1, LeftEUR: 4, FloorEUR: 0.3, CeilingEUR: 7,
		MonthLeftEUR: 40, PROpen: true, Head: "c1", Checks: "green",
		CardDrawLeft: policy.Draw{Sessions: 2, AgentTime: time.Hour, EUR: 4}, PoolLeft: policy.Draw{Sessions: 30, AgentTime: 30 * time.Hour, EUR: 60}}
}

// rungAnswer builds one rung answer's tool arguments as one JSON object,
// with the fields over set.
func rungAnswer(t *testing.T, over map[string]any) string {
	t.Helper()
	a := map[string]any{
		"decision":       "resume",
		"reason_kind":    "gate_stop",
		"verdicts":       map[string]any{},
		"note":           "the review passed",
		"recommendation": map[string]any{"action": "extend", "grounds": "nothing stands"},
	}
	for k, v := range over {
		a[k] = v
	}
	raw, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// rungCase opens a gate stop's case on card t-rung and hands it to rung 1,
// whose conversation the gateway fake answers.
func rungCase(t *testing.T, w *world) factoryd.Case {
	t.Helper()
	tcard := w.task("t-rung", "waiting-agent")
	c := w.openCase(factoryd.CaseGateStop, "t-rung", "the review stopped the card")
	if _, err := w.r.Climb(w.t.Context(), tcard, c, gateFacts(), 0, "no resolver fits"); err != nil {
		t.Fatal(err)
	}
	return c
}

// settleUp waits for rung 1's step to end, carries its hand-up over rung 2
// and waits for the face: the rung handed the case to the human.
func settleUp(t *testing.T, w *world, c factoryd.Case) factoryd.CaseStep {
	t.Helper()
	var step factoryd.CaseStep
	await(t, "rung 1's step to end", func() bool {
		s := w.stepsOfRung(c.ID, 1)
		if s.Outcome != factoryd.StepInProgress {
			step = s
		}
		return s.Outcome != factoryd.StepInProgress
	})
	if step.Outcome == factoryd.StepResolved {
		if w.caseByID(c.ID).Status != factoryd.CaseResolved {
			t.Fatalf("the case is %s, want it resolved by the answer", w.caseByID(c.ID).Status)
		}
		return step
	}
	await(t, "rung 2's step", func() bool {
		for _, s := range w.steps(c.ID) {
			if s.Rung == 2 && s.Outcome == factoryd.StepInProgress {
				return true
			}
		}
		return false
	})
	w.rung2Up("t-rung", factoryd.TripOutcome{CaseID: c.ID, Rung: 2})
	await(t, "the face", func() bool { return w.caseByID(c.ID).Status == factoryd.CaseAtHuman })
	return step
}

// rungStep is the case's step of rung rung, once it ended; the wait ends
// only on a result.
func rungStep(t *testing.T, w *world, caseID int64, rung int) factoryd.CaseStep {
	t.Helper()
	await(t, fmt.Sprintf("rung %d's step of case %d", rung, caseID), func() bool {
		for _, s := range w.steps(caseID) {
			if s.Rung == rung && s.Outcome != factoryd.StepInProgress {
				return true
			}
		}
		return false
	})
	return w.stepsOfRung(caseID, rung)
}

// The answer schema derives from the offers: rung 1's decision enum is the
// rungs' table plus hand_up, a handover's model enum is the ladder's
// stronger rung, an extend needs its draw with money, and a field the
// schema does not have is refused. Rung 0's rows take nothing from the
// rungs' answers.
func TestTheAnswerSchemaDerivesFromTheOffers(t *testing.T) {
	f := gateFacts()
	schema := factoryd.AnswerSchema(f, 1)
	decision := enumOf(t, schema, "decision").([]string)
	want := []string{"resume", "continue", "handover", "reverify", "extend", "successor", "replan", factoryd.RungHandUp}
	if len(decision) != len(want) {
		t.Fatalf("rung 1's decision enum = %v, want the offered %v", decision, want)
	}
	for i, d := range want {
		if decision[i] != d {
			t.Fatalf("rung 1's decision enum = %v, want %v", decision, want)
		}
	}
	// an extend's draw: a whole count from one up, with its money named
	draw, _ := enumOf(t, schema, "draw").(map[string]any)
	_, sessions := draw["sessions"]
	_, money := draw["money"]
	if !sessions || !money {
		t.Fatalf("the draw schema = %v, want sessions and money named", draw)
	}
	// the fields the schema holds, and no other
	fields := map[string]bool{}
	for name := range schema["properties"].(map[string]any) {
		fields[name] = true
	}
	for _, name := range []string{"decision", "verdicts", "note", "recommendation"} {
		if !fields[name] {
			t.Fatalf("the schema holds %v, want %s among its fields", fields, name)
		}
	}
	if fields["reason_kind"] {
		t.Fatal("rung 1's schema carries a reason_kind, which only the rungs above answer")
	}
	if fields["extra"] {
		t.Fatal("the schema holds a field the answer never sends")
	}
	if _, ok := enumOf(t, factoryd.AnswerSchema(f, 2), "reason_kind").(map[string]any); !ok {
		t.Fatalf("rung 2's schema holds %v, want reason_kind among its fields", fields)
	}
	// a handover's model enum names the stronger rung alone
	if _, err := factoryd.ParseRungAnswer(f, 1, rungAnswer(t, map[string]any{"decision": "handover"})); err == nil || !strings.Contains(err.Error(), "model") {
		t.Fatalf("a handover without its model = %v, want the model named", err)
	}
	if _, err := factoryd.ParseRungAnswer(f, 1, rungAnswer(t, map[string]any{"decision": "handover", "model": "best"})); err == nil {
		t.Fatal("a model outside the ladder parsed")
	}
	if a, err := factoryd.ParseRungAnswer(f, 1, rungAnswer(t, map[string]any{"decision": "handover", "model": "stronger"})); err != nil || a.Model != "stronger" {
		t.Fatalf("the handover = %+v, %v; want it on the stronger rung", a, err)
	}
	// rung 3's answers are the human's choices: close, the runs and the asks
	human := enumOf(t, factoryd.AnswerSchema(f, 3), "decision").([]string)
	if len(human) < 3 {
		t.Fatalf("rung 3's decision enum = %v, want the human's actions", human)
	}
}

func enumOf(t *testing.T, schema map[string]any, field string) any {
	t.Helper()
	props, _ := schema["properties"].(map[string]any)
	p, _ := props[field].(map[string]any)
	if field == "decision" {
		switch e := p["enum"].(type) {
		case []string:
			return e
		case []any:
			out := make([]string, len(e))
			for i, v := range e {
				out[i], _ = v.(string)
			}
			return out
		}
		return nil
	}
	m, _ := p["properties"].(map[string]any)
	return m
}

// Rung 1 answers once its reads are in: one answer outside the schema is
// refused with the fault named and re-asked on a call whose tools are the
// answer tool alone; a second refusal hands the case up with both
// refusals named and no answer run.
func TestAQuestionIsRepairedOnceAndASecondRefusalHandsUp(t *testing.T) {
	for _, tc := range []struct {
		name         string
		first        string
		second       string
		wantDecision string
		wantInput    string
		wantFound    string
	}{
		{"one refusal is repaired", `"decision": "teleport"`, "", "extend", `decision "teleport" is not offered at this rung`, ""},
		{"a second refusal hands up", `"decision": "teleport"`, `"decision": "warp"`, "", `decision "teleport" is not offered at this rung`, "the rung's answers were refused twice"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			bad := func(decision string) string {
				return rungAnswer(t, map[string]any{"decision": decision})
			}
			w.gw.answer(bad("teleport"))
			if tc.second != "" {
				w.gw.answer(bad("warp"))
			} else {
				w.gw.answer(rungAnswer(t, map[string]any{
					"decision": "extend", "draw": map[string]any{"sessions": 1, "money": true}}))
			}
			c := rungCase(t, w)
			step := rungStep(t, w, c.ID, 1)
			calls := w.gw.asked()
			if len(calls) != 2 {
				t.Fatalf("%d calls, want the refused call and the re-ask", len(calls))
			}
			in := calls[1].last
			if !strings.Contains(in, tc.wantInput) {
				t.Fatalf("the re-ask's input holds %q, want the refusal named; it ends %q", tc.wantInput, tail(in))
			}
			if !strings.Contains(in, "Answer again through the answer tool.") {
				t.Fatalf("the re-ask's input ends %q, want the re-ask's line", tail(in))
			}
			if tc.wantDecision != "" {
				if step.Outcome != factoryd.StepResolved || step.Decision != tc.wantDecision {
					t.Fatalf("rung 1's step is %q on %q, found %q, want it resolved on %q", step.Outcome, step.Decision, step.Found, tc.wantDecision)
				}
				if w.caseByID(c.ID).Status != factoryd.CaseResolved {
					t.Fatalf("the case is %s, want it resolved by the answer", w.caseByID(c.ID).Status)
				}
				return
			}
			if w.caseByID(c.ID).Status == factoryd.CaseOpen {
				settleUp(t, w, c)
			}
			if !strings.Contains(step.Found, tc.wantFound) {
				t.Fatalf("the hand-up's found = %q, want %q", step.Found, tc.wantFound)
			}
			if step.Outcome != factoryd.StepHandedUp || step.Decision != "" {
				t.Fatalf("rung 1's step is %q on %q, want it handed up with no decision", step.Outcome, step.Decision)
			}
		})
	}
}

func tail(s string) string {
	if len(s) > 300 {
		return s[len(s)-300:]
	}
	return s
}

// A hand_up answer keeps its recommendation: the rung hands up, the face
// carries the recommendation's action with its grounds, and a
// recommendation no rung above takes is refused by the schema.
func TestAHandedUpAnswerCarriesItsRecommendation(t *testing.T) {
	w := newWorld(t)
	w.gw.answer(rungAnswer(t, map[string]any{"decision": factoryd.RungHandUp,
		"recommendation": map[string]any{"action": "close", "grounds": "the stop stands"}}))
	c := rungCase(t, w)
	step := settleUp(t, w, c)
	if step.Decision != "close" || !strings.Contains(step.Grounds, "the stop stands") {
		t.Fatalf("rung 1's step ends on %q with grounds %q, want the recommendation close with its grounds", step.Decision, step.Grounds)
	}
	face := w.faceOf(c)
	if face["preselected"] == nil || face["recommended_by"] == nil {
		t.Fatalf("the face %+v, want the recommendation preselected and its author named", face)
	}
	if _, err := factoryd.ParseRungAnswer(gateFacts(), 1, rungAnswer(t, map[string]any{
		"decision": factoryd.RungHandUp, "recommendation": map[string]any{"action": "withdraw", "grounds": "g"}})); err == nil {
		t.Fatal("a hand_up recommending withdraw, which no rung above takes, parsed")
	}
}

// A refused call hands up with the refusal scrubbed: the gateway's
// decision names the provider limit, and no secret of the call stands in
// the step's found.
func TestARefusedCallNamesTheProvider(t *testing.T) {
	w := newWorld(t)
	w.gw.refused(429, "provider_limit", "post https://user:pass@host/x: Authorization: Bearer abc123def456")
	c := rungCase(t, w)
	step := settleUp(t, w, c)
	if !strings.Contains(step.Found, "provider refused") {
		t.Fatalf("the hand-up's found = %q, want the provider's refusal named", step.Found)
	}
	if strings.Contains(step.Found, "user:pass") || strings.Contains(step.Found, "abc123def456") {
		t.Fatalf("the hand-up's found = %q, want the call's secret scrubbed", step.Found)
	}
}

// The time and call cap end a question handed up, naming the cap; a cap
// wait buys no rung turn, and the forced answer tool is the last call
// alone, forced, with its repair past the cap once.
func TestTheCapsEndAQuestionHandedUp(t *testing.T) {
	t.Run("the time cap", func(t *testing.T) {
		w := newWorldFor(t, func(tree *policy.Tree) {
			tree.Document.Limits.CheckinTime = 30 * time.Millisecond
		})
		w.gw.answer(rungAnswer(t, map[string]any{"decision": "teleport"}), rungAnswer(t, map[string]any{
			"decision": "extend", "draw": map[string]any{"sessions": 1, "money": true}}))
		w.gw.slow(20 * time.Millisecond)
		c := rungCase(t, w)
		step := rungStep(t, w, c.ID, 1)
		if !strings.Contains(step.Found, "time cap") {
			t.Fatalf("the hand-up's found = %q, want the time cap named", step.Found)
		}
	})
	t.Run("the call cap forces the answer alone on the last call", func(t *testing.T) {
		w := newWorldFor(t, func(tree *policy.Tree) {
			tree.Document.Limits.CheckinCalls = 2
		})
		// the first call reads a tool, the second is the cap's last: the
		// answer tool alone, forced
		w.gw.toolCall("card_facts")
		w.gw.answer(rungAnswer(t, map[string]any{"decision": "extend",
			"draw": map[string]any{"sessions": 1, "money": true}}))
		c := rungCase(t, w)
		step := rungStep(t, w, c.ID, 1)
		if step.Outcome != factoryd.StepResolved {
			t.Fatalf("rung 1's step is %q, found %q, want the answer of the forced call run", step.Outcome, step.Found)
		}
		calls := w.gw.asked()
		if len(calls) != 2 {
			t.Fatalf("%d calls, want the rung's two", len(calls))
		}
		if len(calls[0].tools) < 2 || calls[0].forced != "" {
			t.Fatalf("the first call's tools = %v forced %q, want the evidence tools and no force", calls[0].tools, calls[0].forced)
		}
		if len(calls[1].tools) != 1 || calls[1].tools[0] != "answer" || calls[1].forced != "answer" {
			t.Fatalf("the last call's tools = %v forced %q, want the answer tool alone, forced", calls[1].tools, calls[1].forced)
		}
	})
	t.Run("a bad answer of the forced call is repaired past the cap once", func(t *testing.T) {
		w := newWorldFor(t, func(tree *policy.Tree) {
			tree.Document.Limits.CheckinCalls = 2
		})
		w.gw.toolCall("card_facts")
		w.gw.answer(rungAnswer(t, map[string]any{"decision": "teleport"}), rungAnswer(t, map[string]any{
			"decision": "extend", "draw": map[string]any{"sessions": 1, "money": true}}))
		c := rungCase(t, w)
		step := rungStep(t, w, c.ID, 1)
		if got := w.gw.asked(); len(got) != 3 {
			t.Fatalf("%d calls, want the rung's two and the repair", len(got))
		}
		if step.Outcome != factoryd.StepResolved || step.Decision != "extend" {
			t.Fatalf("rung 1's step is %q on %q, want the repair's answer run", step.Outcome, step.Decision)
		}
	})
}
