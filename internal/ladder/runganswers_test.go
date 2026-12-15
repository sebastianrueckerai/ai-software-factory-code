package ladder_test

import (
	"encoding/json"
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
